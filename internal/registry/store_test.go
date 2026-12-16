package registry

import (
	"archive/tar"
	"bytes"
	"compress/gzip"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"testing/fstest"
	"time"
)

type tarEntry struct {
	name string
	data []byte
	link bool
}

func tarball(t *testing.T, entries ...tarEntry) []byte {
	t.Helper()
	var buf bytes.Buffer
	zw := gzip.NewWriter(&buf)
	tw := tar.NewWriter(zw)
	_ = tw.WriteHeader(&tar.Header{Typeflag: tar.TypeDir, Name: "registry-main/", Mode: 0o755})
	for _, e := range entries {
		h := &tar.Header{Typeflag: tar.TypeReg, Name: e.name, Mode: 0o644, Size: int64(len(e.data))}
		if e.link {
			h.Typeflag, h.Linkname, h.Size = tar.TypeSymlink, "/etc/passwd", 0
		}
		if err := tw.WriteHeader(h); err != nil {
			t.Fatal(err)
		}
		if !e.link {
			_, _ = tw.Write(e.data)
		}
	}
	_ = tw.Close()
	_ = zw.Close()
	return buf.Bytes()
}

func treeEntries(m fstest.MapFS) []tarEntry {
	if _, ok := m["registry.json"]; ok {
		var x Index
		if err := json.Unmarshal(m["registry.json"].Data, &x); err == nil && strings.HasPrefix(x.Stats, "https://raw.githubusercontent.com/") {
			x.Stats = ""
			m["registry.json"] = &fstest.MapFile{Data: WrittenIndex(x)}
		}
	}
	var out []tarEntry
	for p, f := range m {
		out = append(out, tarEntry{name: "registry-main/" + p, data: f.Data})
	}
	slices.SortFunc(out, func(a, b tarEntry) int { return strings.Compare(a.name, b.name) })
	return out
}

type registryServer struct {
	*httptest.Server
	hits    atomic.Int32
	archive atomic.Value
	etag    atomic.Value
	cut     atomic.Bool
}

func serveRegistry(t *testing.T) *registryServer {
	t.Helper()
	rs := &registryServer{}
	rs.etag.Store(`"one"`)
	rs.Server = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		rs.hits.Add(1)
		etag := rs.etag.Load().(string)
		if r.Header.Get("If-None-Match") == etag {
			w.WriteHeader(http.StatusNotModified)
			return
		}
		data, _ := rs.archive.Load().([]byte)
		w.Header().Set("ETag", etag)
		if rs.cut.Load() {
			w.Header().Set("Content-Length", "100000")
			_, _ = w.Write(data[:len(data)/2])
			return
		}
		_, _ = w.Write(data)
	}))
	t.Cleanup(rs.Close)
	return rs
}

func storeOpts(t *testing.T) func() Options {
	o := Options{Reader: true, Own: shipped(t)}
	return func() Options { return o }
}

func TestARefreshReadsANewArchiveAndAnUnchangedOneIsA304(t *testing.T) {
	rs := serveRegistry(t)
	rs.archive.Store(tarball(t, treeEntries(validTree(t))...))
	dir := t.TempDir()
	s := OpenStore(dir, "v1.16.0", nil, storeOpts(t))
	if v := s.View(); !v.FromRelease || len(v.Copy.Sites) != 0 {
		t.Fatalf("before any refresh: %+v", v)
	}
	s.RefreshNow(rs.URL)
	v := s.View()
	if v.Err != "" || v.FromRelease || len(v.Copy.Sites) == 0 || len(v.Copy.Rules) == 0 || v.Copy.NotRead != 0 {
		t.Fatalf("after a refresh: err %q, sites %d, rules %d, not read %d", v.Err, len(v.Copy.Sites), len(v.Copy.Rules), v.Copy.NotRead)
	}
	first := v.FetchedAt
	s.now = func() time.Time { return first.Add(time.Hour) }
	s.RefreshNow(rs.URL)
	if v := s.View(); !v.FetchedAt.Equal(first.Add(time.Hour)) || len(v.Copy.Sites) == 0 {
		t.Errorf("a 304 sets fetched_at and keeps the copy: %v", v.FetchedAt)
	}
	if rs.hits.Load() != 2 {
		t.Errorf("hits = %d", rs.hits.Load())
	}
	again := OpenStore(dir, "v1.16.0", nil, storeOpts(t))
	if v := again.View(); v.FromRelease || len(v.Copy.Sites) == 0 {
		t.Error("a start reads the copy on disk")
	}
}

func TestAnArchiveWithALinkAnEscapeOrABigFileIsKeptOutWhole(t *testing.T) {
	good := treeEntries(validTree(t))
	for name, bad := range map[string]tarEntry{
		"link":     {name: "registry-main/sites/x.json", link: true},
		"escape":   {name: "registry-main/../sites/x.json", data: []byte("{}")},
		"absolute": {name: "/sites/x.json", data: []byte("{}")},
		"too big":  {name: "registry-main/sites/x.json", data: bytes.Repeat([]byte(" "), maxEntry+1)},
	} {
		t.Run(name, func(t *testing.T) {
			rs := serveRegistry(t)
			rs.archive.Store(tarball(t, good...))
			s := OpenStore(t.TempDir(), "v1.16.0", nil, storeOpts(t))
			s.RefreshNow(rs.URL)
			before := len(s.View().Copy.Sites)
			rs.etag.Store(`"two"`)
			rs.archive.Store(tarball(t, append(slices.Clone(good), bad)...))
			s.RefreshNow(rs.URL)
			v := s.View()
			if v.Err == "" || len(v.Copy.Sites) != before {
				t.Errorf("err %q, sites %d, want the copy kept and an error", v.Err, len(v.Copy.Sites))
			}
		})
	}
}

func TestOneBadFileAmongGoodOnesIsLeftOutAlone(t *testing.T) {
	rs := serveRegistry(t)
	tree := validTree(t)
	tree["apps/broken.json"] = &fstest.MapFile{Data: []byte("{\n")}
	rs.archive.Store(tarball(t, treeEntries(tree)...))
	s := OpenStore(t.TempDir(), "v1.16.0", nil, storeOpts(t))
	s.RefreshNow(rs.URL)
	v := s.View()
	if v.Err != "" || v.Copy.NotRead != 1 || len(v.Copy.Apps) == 0 {
		t.Errorf("err %q, not read %d, apps %d", v.Err, v.Copy.NotRead, len(v.Copy.Apps))
	}
}

func TestACutFetchKeepsTheOldCopy(t *testing.T) {
	rs := serveRegistry(t)
	rs.archive.Store(tarball(t, treeEntries(validTree(t))...))
	dir := t.TempDir()
	s := OpenStore(dir, "v1.16.0", nil, storeOpts(t))
	s.RefreshNow(rs.URL)
	disk, _ := os.ReadFile(filepath.Join(dir, "registry.tar.gz"))
	rs.etag.Store(`"two"`)
	rs.cut.Store(true)
	s.RefreshNow(rs.URL)
	v := s.View()
	after, _ := os.ReadFile(filepath.Join(dir, "registry.tar.gz"))
	if v.Err == "" || len(v.Copy.Sites) == 0 || !bytes.Equal(disk, after) {
		t.Errorf("err %q, sites %d, file kept %v", v.Err, len(v.Copy.Sites), bytes.Equal(disk, after))
	}
}

func TestWithTheNetworkOffTheReleaseCopyIsRead(t *testing.T) {
	s := OpenStore(t.TempDir(), "v1.16.0", validTree(t), storeOpts(t))
	s.RefreshNow("http://127.0.0.1:1/")
	v := s.View()
	if !v.FromRelease || len(v.Copy.Sites) == 0 || v.Err != "GitHub unreachable" {
		t.Errorf("from release %v, sites %d, err %q", v.FromRelease, len(v.Copy.Sites), v.Err)
	}
}

func TestACopyAnotherVersionFetchedIsDropped(t *testing.T) {
	rs := serveRegistry(t)
	rs.archive.Store(tarball(t, treeEntries(validTree(t))...))
	dir := t.TempDir()
	OpenStore(dir, "v1.16.0", nil, storeOpts(t)).RefreshNow(rs.URL)
	s := OpenStore(dir, "v1.17.0", validTree(t), storeOpts(t))
	if !s.View().FromRelease {
		t.Error("a newer version read the older one's copy")
	}
	for _, f := range []string{"registry.tar.gz", "meta.json"} {
		if _, err := os.Stat(filepath.Join(dir, f)); !os.IsNotExist(err) {
			t.Errorf("%s kept", f)
		}
	}
	s.RefreshNow(rs.URL)
	if rs.hits.Load() != 2 {
		t.Error("the etag went with the copy: the next refresh asks for the whole archive")
	}
}

func TestNothingIsAskedUnlessARefreshIs(t *testing.T) {
	rs := serveRegistry(t)
	rs.archive.Store(tarball(t, treeEntries(validTree(t))...))
	dir := t.TempDir()
	s := OpenStore(dir, "v1.16.0", nil, storeOpts(t))
	_ = s.View()
	_ = s.Due()
	s.Reread()
	time.Sleep(50 * time.Millisecond)
	if rs.hits.Load() != 0 {
		t.Errorf("hits = %d without a refresh", rs.hits.Load())
	}
	s.RefreshNow(rs.URL)
	if s.Due() {
		t.Error("a check just made is not due")
	}
	s.now = func() time.Time { return time.Now().Add(11 * time.Minute) }
	if !s.Due() {
		t.Error("a check over ten minutes old is due")
	}
}

func TestVotesOlderThanSevenDaysAreNotShown(t *testing.T) {
	s := OpenStore(t.TempDir(), "v1.16.0", nil, storeOpts(t))
	s.stats = Stats{Format: 1, At: time.Now().Add(-8 * 24 * time.Hour), Votes: map[string]Vote{"rules/names": {Up: 3}}}
	if s.View().Votes != nil {
		t.Error("old votes shown")
	}
	s.stats.At = time.Now().Add(-time.Hour)
	if s.View().Votes["rules/names"].Up != 3 {
		t.Error("fresh votes not shown")
	}
}

func TestANewCopyIsInUseBeforeItsStatsAnswer(t *testing.T) {
	release := make(chan struct{})
	var asked atomic.Bool
	stats := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		asked.Store(true)
		<-release
	}))
	t.Cleanup(func() { close(release); stats.Close() })
	rs := serveRegistry(t)
	tree := validTree(t)
	var x Index
	_ = json.Unmarshal(tree["registry.json"].Data, &x)
	x.Stats = stats.URL + "/stats.json"
	tree["registry.json"] = &fstest.MapFile{Data: WrittenIndex(x)}
	var packed []tarEntry
	for p, f := range tree {
		packed = append(packed, tarEntry{name: "registry-main/" + p, data: f.Data})
	}
	rs.archive.Store(tarball(t, packed...))
	o := Options{Reader: true, Own: shipped(t), Home: stats.URL}
	s := OpenStore(t.TempDir(), "v1.16.0", nil, func() Options { return o })
	s.client = stats.Client()
	s.Refresh(rs.URL)
	for i := 0; i < 100 && (s.View().FromRelease || s.View().Refreshing); i++ {
		time.Sleep(20 * time.Millisecond)
	}
	if v := s.View(); v.FromRelease || v.Refreshing || len(v.Copy.Sites) == 0 {
		t.Errorf("the copy waits on its stats: from release %v, refreshing %v", v.FromRelease, v.Refreshing)
	}
	for i := 0; i < 100 && !asked.Load(); i++ {
		time.Sleep(20 * time.Millisecond)
	}
	if !asked.Load() {
		t.Error("the stats were never asked")
	}
}

func TestTheStatsAreAskedAgainWhenTheArchiveIsUnchanged(t *testing.T) {
	var asked atomic.Int32
	stats := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		n := asked.Add(1)
		_ = json.NewEncoder(w).Encode(Stats{Format: 1, At: time.Now(), Votes: map[string]Vote{"rules/names": {Up: int(n)}}})
	}))
	t.Cleanup(stats.Close)
	rs := serveRegistry(t)
	tree := validTree(t)
	var x Index
	_ = json.Unmarshal(tree["registry.json"].Data, &x)
	x.Stats = stats.URL + "/stats.json"
	tree["registry.json"] = &fstest.MapFile{Data: WrittenIndex(x)}
	var packed []tarEntry
	for p, f := range tree {
		packed = append(packed, tarEntry{name: "registry-main/" + p, data: f.Data})
	}
	rs.archive.Store(tarball(t, packed...))
	o := Options{Reader: true, Own: shipped(t), Home: stats.URL}
	s := OpenStore(t.TempDir(), "v1.16.0", nil, func() Options { return o })
	s.client = stats.Client()
	s.RefreshNow(rs.URL)
	s.RefreshNow(rs.URL)
	if n := asked.Load(); n != 2 || s.View().Votes["rules/names"].Up != 2 {
		t.Errorf("stats asked %d times, votes %+v", n, s.View().Votes)
	}
}

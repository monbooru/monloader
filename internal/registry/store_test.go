package registry

import (
	"archive/tar"
	"bytes"
	"compress/gzip"
	"crypto/ed25519"
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"io"
	"log"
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

	"github.com/monbooru/monloader/internal/shared/manifest"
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
	s := OpenStore(dir, "v1.16.0", storeOpts(t))
	if v := s.View(); v.Fetched || len(v.Copy.Sites) != 0 {
		t.Fatalf("before any refresh: %+v", v)
	}
	s.RefreshNow(rs.URL)
	v := s.View()
	if v.Err != "" || !v.Fetched || len(v.Copy.Sites) == 0 || len(v.Copy.Rules) == 0 || v.Copy.NotRead != 0 {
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
	again := OpenStore(dir, "v1.16.0", storeOpts(t))
	if v := again.View(); !v.Fetched || len(v.Copy.Sites) == 0 {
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
			s := OpenStore(t.TempDir(), "v1.16.0", storeOpts(t))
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

func TestAnArchiveWithNoRegistryJSONUnderItsTopFolderIsRefused(t *testing.T) {
	rs := serveRegistry(t)
	rs.archive.Store(tarball(t, treeEntries(validTree(t))...))
	dir := t.TempDir()
	s := OpenStore(dir, "v1.16.0", storeOpts(t))
	s.RefreshNow(rs.URL)
	disk, _ := os.ReadFile(filepath.Join(dir, "registry.tar.gz"))
	before := len(s.View().Copy.Sites)
	var flat []tarEntry
	for p, f := range validTree(t) {
		flat = append(flat, tarEntry{name: p, data: f.Data})
		if p != "registry.json" {
			flat = append(flat, tarEntry{name: "examples/" + p, data: f.Data})
		}
	}
	var buf bytes.Buffer
	zw := gzip.NewWriter(&buf)
	tw := tar.NewWriter(zw)
	for _, e := range flat {
		_ = tw.WriteHeader(&tar.Header{Typeflag: tar.TypeReg, Name: e.name, Mode: 0o644, Size: int64(len(e.data))})
		_, _ = tw.Write(e.data)
	}
	_ = tw.Close()
	_ = zw.Close()
	rs.etag.Store(`"two"`)
	rs.archive.Store(buf.Bytes())
	s.RefreshNow(rs.URL)
	v := s.View()
	after, _ := os.ReadFile(filepath.Join(dir, "registry.tar.gz"))
	if v.Err != "the archive holds no registry.json under its top folder" || len(v.Copy.Sites) != before || !bytes.Equal(disk, after) {
		t.Errorf("err %q, sites %d of %d, file kept %v", v.Err, len(v.Copy.Sites), before, bytes.Equal(disk, after))
	}
}

func TestAnArchiveAddressThatIsNotHTTPIsRefusedAndAFailureIsLogged(t *testing.T) {
	logs := captureLog(t)
	s := OpenStore(t.TempDir(), "v1.16.0", storeOpts(t))
	s.RefreshNow("file:///tmp/registry.tar.gz")
	if got := s.View().Err; got != "archive_url must start with https:// or http://" {
		t.Errorf("a file address: %q", got)
	}
	s.RefreshNow("http://127.0.0.1:1/")
	if !strings.Contains(logs.String(), "registry: the refresh failed: Get \"http://127.0.0.1:1/\": dial tcp 127.0.0.1:1") {
		t.Errorf("the log lacks the cause: %s", logs)
	}
}

func TestOneBadFileAmongGoodOnesIsLeftOutAlone(t *testing.T) {
	rs := serveRegistry(t)
	tree := validTree(t)
	tree["apps/broken.json"] = &fstest.MapFile{Data: []byte("{\n")}
	rs.archive.Store(tarball(t, treeEntries(tree)...))
	s := OpenStore(t.TempDir(), "v1.16.0", storeOpts(t))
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
	s := OpenStore(dir, "v1.16.0", storeOpts(t))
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

func TestWithTheNetworkOffNothingIsListed(t *testing.T) {
	s := OpenStore(t.TempDir(), "v1.16.0", storeOpts(t))
	s.RefreshNow("http://127.0.0.1:1/")
	v := s.View()
	if v.Fetched || len(v.Copy.Sites) != 0 || v.Err != "127.0.0.1 unreachable" {
		t.Errorf("fetched %v, sites %d, err %q", v.Fetched, len(v.Copy.Sites), v.Err)
	}
}

func TestACopyAnotherVersionFetchedIsKept(t *testing.T) {
	rs := serveRegistry(t)
	rs.archive.Store(tarball(t, treeEntries(validTree(t))...))
	dir := t.TempDir()
	OpenStore(dir, "v1.16.0", storeOpts(t)).RefreshNow(rs.URL)
	s := OpenStore(dir, "v1.17.0", storeOpts(t))
	if v := s.View(); !v.Fetched || len(v.Copy.Sites) == 0 {
		t.Error("a newer version dropped the older one's copy")
	}
	s.RefreshNow(rs.URL)
	if v := s.View(); rs.hits.Load() != 2 || len(v.Copy.Sites) == 0 || v.Err != "" {
		t.Errorf("the etag stays with the copy: hits %d, err %q", rs.hits.Load(), v.Err)
	}
}

func TestNothingIsAskedUnlessARefreshIs(t *testing.T) {
	rs := serveRegistry(t)
	rs.archive.Store(tarball(t, treeEntries(validTree(t))...))
	dir := t.TempDir()
	s := OpenStore(dir, "v1.16.0", storeOpts(t))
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

func TestACheckThatGotNoAnswerIsDueAgainAfterAMinute(t *testing.T) {
	rs := serveRegistry(t)
	rs.archive.Store(tarball(t, treeEntries(validTree(t))...))
	s := OpenStore(t.TempDir(), "v1.16.0", storeOpts(t))
	start := time.Now()
	s.now = func() time.Time { return start }
	s.RefreshNow("http://127.0.0.1:1/")
	if s.Due() {
		t.Error("a check is due again at once")
	}
	s.now = func() time.Time { return start.Add(61 * time.Second) }
	if !s.Due() {
		t.Fatal("a check that got no answer is not due a minute later")
	}
	s.RefreshNow(rs.URL)
	s.now = func() time.Time { return start.Add(3 * time.Minute) }
	if s.Due() {
		t.Error("a check the registry answered is due again before ten minutes")
	}
	s.client = &http.Client{Transport: roundTripFunc(func(r *http.Request) (*http.Response, error) {
		return &http.Response{StatusCode: http.StatusServiceUnavailable, Status: "503 Service Unavailable", Body: io.NopCloser(strings.NewReader("")), Request: r}, nil
	})}
	s.now = func() time.Time { return start.Add(12 * time.Minute) }
	s.RefreshNow(rs.URL)
	s.now = func() time.Time { return start.Add(15 * time.Minute) }
	if s.Due() {
		t.Error("an error answer is asked again before ten minutes")
	}
}

func TestVotesOlderThanSevenDaysAreNotShown(t *testing.T) {
	s := OpenStore(t.TempDir(), "v1.16.0", storeOpts(t))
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
	s := OpenStore(t.TempDir(), "v1.16.0", func() Options { return o })
	s.client = stats.Client()
	s.Refresh(rs.URL)
	for i := 0; i < 100 && (!s.View().Fetched || s.View().Refreshing); i++ {
		time.Sleep(20 * time.Millisecond)
	}
	if v := s.View(); !v.Fetched || v.Refreshing || len(v.Copy.Sites) == 0 {
		t.Errorf("the copy waits on its stats: fetched %v, refreshing %v", v.Fetched, v.Refreshing)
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
	s := OpenStore(t.TempDir(), "v1.16.0", func() Options { return o })
	s.client = stats.Client()
	s.RefreshNow(rs.URL)
	s.RefreshNow(rs.URL)
	if n := asked.Load(); n != 2 || s.View().Votes["rules/names"].Up != 2 {
		t.Errorf("stats asked %d times, votes %+v", n, s.View().Votes)
	}
}

func signManifest(t *testing.T, priv ed25519.PrivateKey, at time.Time, files map[string][]byte, withdrawn ...manifest.Withdrawn) (body, sig []byte) {
	t.Helper()
	m := manifest.Manifest{Format: 1, At: at, Files: map[string]string{}, Withdrawn: withdrawn}
	for p, data := range files {
		sum := sha256.Sum256(data)
		m.Files[p] = hex.EncodeToString(sum[:])
	}
	body, err := json.Marshal(m)
	if err != nil {
		t.Fatal(err)
	}
	return body, []byte(base64.StdEncoding.EncodeToString(ed25519.Sign(priv, body)) + "\n")
}

type signedServer struct {
	*httptest.Server
	body, sig atomic.Value
}

func serveSigned(t *testing.T) *signedServer {
	t.Helper()
	ss := &signedServer{}
	ss.Server = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/monbooru/registry/signed/manifest.json":
			_, _ = w.Write(ss.body.Load().([]byte))
		case "/monbooru/registry/signed/manifest.sig":
			_, _ = w.Write(ss.sig.Load().([]byte))
		default:
			http.NotFound(w, r)
		}
	}))
	t.Cleanup(ss.Close)
	return ss
}

func TestTheSignedBranchIsReadOnlyForARegistryOnGitHub(t *testing.T) {
	for home, want := range map[string]string{
		DefaultHome:                           "https://raw.githubusercontent.com/monbooru/registry/signed/",
		"https://github.com/someone/fork/":    "https://raw.githubusercontent.com/someone/fork/signed/",
		"https://forge.example/x/registry":    "",
		"https://github.com/monbooru":         "",
		"http://github.com/monbooru/registry": "",
	} {
		if got := SignedBase("https://raw.githubusercontent.com", home); got != want {
			t.Errorf("%s: %q, want %q", home, got, want)
		}
	}
}

func TestASignedManifestIsKeptOnlyWhenItChecks(t *testing.T) {
	pub, priv, _ := ed25519.GenerateKey(rand.Reader)
	_, other, _ := ed25519.GenerateKey(rand.Reader)
	tree := validTree(t)
	rs := serveRegistry(t)
	rs.archive.Store(tarball(t, treeEntries(tree)...))
	ss := serveSigned(t)
	entry := map[string][]byte{
		"plugins/simple-edit.json":         tree["plugins/simple-edit.json"].Data,
		"taggers/wd/model.json":            tree["taggers/wd/model.json"].Data,
		"taggers/wd/dispatch_default.json": tree["taggers/wd/dispatch_default.json"].Data,
	}
	at := time.Now().UTC().Truncate(time.Second)
	good, goodSig := signManifest(t, priv, at, entry)
	ss.body.Store(good)
	ss.sig.Store(goodSig)
	dir := t.TempDir()
	signing := func() Signing { return Signing{Base: SignedBase(ss.URL, DefaultHome), Key: pub} }
	s := OpenStore(dir, "v1.16.0", storeOpts(t))
	s.Sign(signing)
	if v := s.View(); v.Signed.Manifest != nil {
		t.Fatal("a manifest is held before any refresh")
	}
	s.RefreshNow(rs.URL)
	v := s.View()
	if !bytes.Equal(v.Signed.Manifest, good) || !v.Manifest.At.Equal(at) {
		t.Fatalf("a good manifest is not kept: %s", v.Signed.Manifest)
	}
	if b, ok := v.Bundle(KindPlugins, "simple-edit"); !ok || len(b.Files) != 1 || !bytes.Equal(b.Files["plugins/simple-edit.json"], entry["plugins/simple-edit.json"]) {
		t.Errorf("the plugin's bundle: %v %v", ok, b.Files)
	}
	if b, ok := v.Bundle(KindTaggers, "wd"); !ok || len(b.Files) != 2 || b.Files["taggers/wd/dispatch_default.json"] == nil {
		t.Errorf("the tagger's bundle: %v %v", ok, b.Files)
	}
	if _, ok := v.Bundle(KindPlugins, "py-plugin"); ok {
		t.Error("an entry the manifest does not list has a bundle")
	}

	for name, serve := range map[string]func() ([]byte, []byte){
		"another key": func() ([]byte, []byte) { return signManifest(t, other, at.Add(time.Hour), entry) },
		"older":       func() ([]byte, []byte) { return signManifest(t, priv, at.Add(-time.Hour), entry) },
		"tampered": func() ([]byte, []byte) {
			body, sig := signManifest(t, priv, at.Add(time.Hour), entry)
			return bytes.Replace(body, []byte(`"format":1`), []byte(`"format":1 `), 1), sig
		},
		"no signature": func() ([]byte, []byte) {
			body, _ := signManifest(t, priv, at.Add(time.Hour), entry)
			return body, []byte("x")
		},
	} {
		body, sig := serve()
		ss.body.Store(body)
		ss.sig.Store(sig)
		s.RefreshNow(rs.URL)
		if v := s.View(); !bytes.Equal(v.Signed.Manifest, good) {
			t.Errorf("%s: the last good manifest is not the one held", name)
		}
		if data, _ := os.ReadFile(filepath.Join(dir, "manifest.json")); !bytes.Equal(data, good) {
			t.Errorf("%s: the manifest on disk changed", name)
		}
	}

	again := OpenStore(dir, "v1.16.0", storeOpts(t))
	again.Sign(signing)
	if !bytes.Equal(again.View().Signed.Manifest, good) {
		t.Error("a start does not read the manifest on disk")
	}
	otherKey := OpenStore(dir, "v1.16.0", storeOpts(t))
	otherKey.Sign(func() Signing { return Signing{Key: other.Public().(ed25519.PublicKey)} })
	if otherKey.View().Signed.Manifest != nil {
		t.Error("a manifest on disk is held without checking")
	}
}

func TestABundleNeedsEveryFileOfTheEntryListedAsItIs(t *testing.T) {
	pub, priv, _ := ed25519.GenerateKey(rand.Reader)
	tree := validTree(t)
	cp, _ := Read(tree, Options{Reader: true, Own: shipped(t)})
	model := tree["taggers/wd/model.json"].Data
	dispatch := tree["taggers/wd/dispatch_default.json"].Data
	plugin := tree["plugins/simple-edit.json"].Data
	view := func(files map[string][]byte, withdrawn ...manifest.Withdrawn) View {
		body, sig := signManifest(t, priv, time.Now(), files, withdrawn...)
		signed := manifest.Signed{Manifest: body, Signature: strings.TrimSpace(string(sig))}
		m, err := manifest.Verify(pub, signed)
		if err != nil {
			t.Fatal(err)
		}
		return View{Copy: cp, Signed: signed, Manifest: m}
	}
	all := map[string][]byte{"taggers/wd/model.json": model, "taggers/wd/dispatch_default.json": dispatch, "plugins/simple-edit.json": plugin}
	if _, ok := view(all).Bundle(KindTaggers, "wd"); !ok {
		t.Error("every file listed")
	}
	if _, ok := view(map[string][]byte{"taggers/wd/model.json": model}).Bundle(KindTaggers, "wd"); ok {
		t.Error("a file of the copy the manifest does not list")
	}
	if _, ok := view(map[string][]byte{"taggers/wd/model.json": model, "taggers/wd/dispatch_default.json": dispatch, "taggers/wd/profile_default.json": dispatch}).Bundle(KindTaggers, "wd"); ok {
		t.Error("a file the manifest lists and the copy lacks")
	}
	if _, ok := view(map[string][]byte{"plugins/simple-edit.json": append([]byte(" "), plugin...)}).Bundle(KindPlugins, "simple-edit"); ok {
		t.Error("other bytes than the copy's")
	}
	if _, ok := view(all, manifest.Withdrawn{Kind: KindPlugins, Name: "simple-edit"}).Bundle(KindPlugins, "simple-edit"); ok {
		t.Error("a withdrawn plugin")
	}
	if _, ok := (View{Copy: cp}).Bundle(KindPlugins, "simple-edit"); ok {
		t.Error("no manifest held")
	}
}

func captureLog(t *testing.T) *bytes.Buffer {
	t.Helper()
	var buf bytes.Buffer
	log.SetOutput(&buf)
	t.Cleanup(func() { log.SetOutput(os.Stderr) })
	return &buf
}

func TestAManifestMoreThanAWeekOldIsNotKeptAndAStaleOneHeldVouchesForNothing(t *testing.T) {
	pub, priv, _ := ed25519.GenerateKey(rand.Reader)
	tree := validTree(t)
	rs := serveRegistry(t)
	rs.archive.Store(tarball(t, treeEntries(tree)...))
	ss := serveSigned(t)
	entry := map[string][]byte{"plugins/simple-edit.json": tree["plugins/simple-edit.json"].Data}
	serve := func(at time.Time) []byte {
		body, sig := signManifest(t, priv, at, entry)
		ss.body.Store(body)
		ss.sig.Store(sig)
		return body
	}
	base := time.Date(2026, 12, 1, 12, 0, 0, 0, time.UTC)
	clock := base
	dir := t.TempDir()
	s := OpenStore(dir, "v1.16.0", storeOpts(t))
	s.now = func() time.Time { return clock }
	s.Sign(func() Signing { return Signing{Base: SignedBase(ss.URL, DefaultHome), Key: pub} })
	logs := captureLog(t)
	stale := func() int { return strings.Count(logs.String(), "more than 7 days old") }

	serve(base.Add(-8 * 24 * time.Hour))
	s.RefreshNow(rs.URL)
	if v := s.View(); v.Signed.Manifest != nil {
		t.Fatal("a manifest eight days old is kept")
	}
	if _, err := os.Stat(filepath.Join(dir, "manifest.json")); err == nil {
		t.Error("a manifest eight days old is written")
	}
	if n := stale(); n != 1 {
		t.Errorf("a refresh logged staleness %d times:\n%s", n, logs)
	}

	good := serve(base.Add(-24 * time.Hour))
	s.RefreshNow(rs.URL)
	v := s.View()
	if !bytes.Equal(v.Signed.Manifest, good) || v.Stale {
		t.Fatalf("a manifest a day old is not kept, or is stale: %v", v.Stale)
	}
	if _, ok := v.Bundle(KindPlugins, "simple-edit"); !ok {
		t.Fatal("a fresh manifest vouches for nothing")
	}

	clock = base.Add(10 * 24 * time.Hour)
	serve(base.Add(24 * time.Hour))
	logs.Reset()
	s.RefreshNow(rs.URL)
	v = s.View()
	if !bytes.Equal(v.Signed.Manifest, good) {
		t.Error("the last good manifest is not the one held")
	}
	if !v.Stale {
		t.Error("a manifest held ten days is not stale")
	}
	if _, ok := v.Bundle(KindPlugins, "simple-edit"); ok {
		t.Error("a stale manifest still vouches")
	}
	if n := stale(); n != 1 {
		t.Errorf("a refresh logged staleness %d times:\n%s", n, logs)
	}
}

func TestOnlyANewerManifestKeptIsPassedOn(t *testing.T) {
	pub, priv, _ := ed25519.GenerateKey(rand.Reader)
	tree := validTree(t)
	rs := serveRegistry(t)
	rs.archive.Store(tarball(t, treeEntries(tree)...))
	ss := serveSigned(t)
	serve := func(at time.Time) []byte {
		body, sig := signManifest(t, priv, at, nil)
		ss.body.Store(body)
		ss.sig.Store(sig)
		return body
	}
	s := OpenStore(t.TempDir(), "v1.16.0", storeOpts(t))
	s.Sign(func() Signing { return Signing{Base: SignedBase(ss.URL, DefaultHome), Key: pub} })
	var passed [][]byte
	s.OnSigned(func(sg manifest.Signed) { passed = append(passed, sg.Manifest) })
	now := time.Now().UTC().Truncate(time.Second)

	first := serve(now.Add(-time.Hour))
	s.RefreshNow(rs.URL)
	s.RefreshNow(rs.URL)
	serve(now.Add(-2 * time.Hour))
	s.RefreshNow(rs.URL)
	serve(now.Add(-8 * 24 * time.Hour))
	s.RefreshNow(rs.URL)
	second := serve(now)
	s.RefreshNow(rs.URL)
	if len(passed) != 2 || !bytes.Equal(passed[0], first) || !bytes.Equal(passed[1], second) {
		t.Errorf("passed %d manifests, want the two newer ones", len(passed))
	}
}

func TestStatsReadBackAtStartKeepOnlyHTTPSLinks(t *testing.T) {
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, "meta.json"), []byte(`{"version": "v1.16.0"}`), 0o644); err != nil {
		t.Fatal(err)
	}
	stats := `{"format": 1, "at": "` + time.Now().UTC().Format(time.RFC3339) + `", "votes": {"rules/a": {"up": 2, "url": "javascript:alert(1)"}, "rules/b": {"up": 1, "url": "https://github.com/monbooru/registry/pull/3"}}}`
	if err := os.WriteFile(filepath.Join(dir, "stats.json"), []byte(stats), 0o644); err != nil {
		t.Fatal(err)
	}
	v := OpenStore(dir, "v1.16.0", storeOpts(t)).View()
	if v.Votes["rules/a"].URL != "" || v.Votes["rules/a"].Up != 2 || v.Votes["rules/b"].URL != "https://github.com/monbooru/registry/pull/3" {
		t.Errorf("votes = %+v", v.Votes)
	}
}

func TestAFailedRefreshNamesTheHostItAsked(t *testing.T) {
	down := func(*http.Request) (*http.Response, error) { return nil, errors.New("dial: refused") }
	notFound := func(r *http.Request) (*http.Response, error) {
		return &http.Response{StatusCode: http.StatusNotFound, Status: "404 Not Found", Body: io.NopCloser(strings.NewReader("")), Request: r}, nil
	}
	for _, c := range []struct {
		url  string
		rt   func(*http.Request) (*http.Response, error)
		want string
	}{
		{DefaultArchive, down, "GitHub unreachable"},
		{DefaultArchive, notFound, "GitHub answered 404 Not Found"},
		{"https://git.example.org/registry/archive/main.tar.gz", down, "git.example.org unreachable"},
		{"https://git.example.org/registry/archive/main.tar.gz", notFound, "git.example.org answered 404 Not Found"},
	} {
		s := OpenStore(t.TempDir(), "v1.16.0", storeOpts(t))
		s.client = &http.Client{Transport: roundTripFunc(c.rt)}
		s.RefreshNow(c.url)
		if got := s.View().Err; got != c.want {
			t.Errorf("%s: %q, want %q", c.url, got, c.want)
		}
	}
}

type roundTripFunc func(*http.Request) (*http.Response, error)

func (f roundTripFunc) RoundTrip(r *http.Request) (*http.Response, error) { return f(r) }

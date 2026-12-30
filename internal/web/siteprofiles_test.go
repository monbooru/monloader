package web

import (
	"context"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/monbooru/monloader/internal/config"
	"github.com/monbooru/monloader/internal/mapping/mappingtest"
	"github.com/monbooru/monloader/internal/queue"
)

type registryHost struct {
	up      atomic.Bool
	hits    atomic.Int32
	archive []byte
	url     string
}

func newRegistryHost(t *testing.T) *registryHost {
	t.Helper()
	h := &registryHost{archive: archiveOf(t, registryTree(t, "", ""))}
	ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		h.hits.Add(1)
		switch {
		case !h.up.Load():
			http.Error(w, "down", http.StatusBadGateway)
		case r.Header.Get("If-None-Match") == `"one"`:
			w.WriteHeader(http.StatusNotModified)
		default:
			w.Header().Set("ETag", `"one"`)
			_, _ = w.Write(h.archive)
		}
	}))
	t.Cleanup(ts.Close)
	h.url = ts.URL
	return h
}

func (h *registryHost) server(t *testing.T, profiles, state string) *Server {
	t.Helper()
	srv := newWebServerIn(t, "http://127.0.0.1:1", "", profiles, state)
	mustUpdate(t, srv, func(c *config.Config) { c.Registry.ArchiveURL, c.Registry.CheckOnOpen = h.url, false })
	return srv
}

func fastProfileRetries(t *testing.T) {
	t.Helper()
	lo, hi := profilesRetryMin, profilesRetryMax
	profilesRetryMin, profilesRetryMax = 5*time.Millisecond, 10*time.Millisecond
	t.Cleanup(func() { profilesRetryMin, profilesRetryMax = lo, hi })
}

func fetchProfiles(t *testing.T, srv *Server) {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	srv.FetchProfiles(ctx)
	if ctx.Err() != nil {
		t.Fatal("the profiles never came")
	}
}

func TestTheFirstStartFetchesTheSiteProfiles(t *testing.T) {
	fastProfileRetries(t)
	host, profiles, state := newRegistryHost(t), filepath.Join(t.TempDir(), "profiles"), t.TempDir()
	srv := host.server(t, profiles, state)
	if srv.mapper.Synced() {
		t.Fatal("a new config has profiles")
	}
	time.AfterFunc(40*time.Millisecond, func() { host.up.Store(true) })
	fetchProfiles(t, srv)
	if got := srv.mapper.SyncedSites(); !slices.Equal(got, []string{"onlyhere", "safebooru"}) || host.hits.Load() < 2 {
		t.Errorf("after %d requests, the profiles are %v", host.hits.Load(), got)
	}

	asked := host.hits.Load()
	again := host.server(t, profiles, state)
	fetchProfiles(t, again)
	if len(again.mapper.SyncedSites()) != 2 || host.hits.Load() != asked {
		t.Errorf("the next start asks again: %d profiles, %d requests more", len(again.mapper.SyncedSites()), host.hits.Load()-asked)
	}

	was := Version
	Version = "v9.9.9"
	t.Cleanup(func() { Version = was })
	fetchProfiles(t, host.server(t, profiles, state))
	if n := host.hits.Load() - asked; n != 1 {
		t.Errorf("a new version asks %d times", n)
	}
}

func TestACopyHeldGivesTheProfilesWithNoNetwork(t *testing.T) {
	state := t.TempDir()
	dir := filepath.Join(state, "registry")
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	for name, data := range map[string][]byte{"registry.tar.gz": archiveOf(t, registryTree(t, "", "")), "meta.json": []byte(`{"version": "v1.15.1"}`)} {
		if err := os.WriteFile(filepath.Join(dir, name), data, 0o644); err != nil {
			t.Fatal(err)
		}
	}
	srv := newWebServerIn(t, "http://127.0.0.1:1", "", filepath.Join(t.TempDir(), "profiles"), state)
	if !srv.mapper.Synced() || !srv.mapper.SyncDue(Version) {
		t.Errorf("synced %v, due %v: an older version's copy is taken, then asked for again", srv.mapper.Synced(), srv.mapper.SyncDue(Version))
	}
}

func TestDownloadsWaitForTheSiteProfiles(t *testing.T) {
	host, profiles, state := newRegistryHost(t), filepath.Join(t.TempDir(), "profiles"), t.TempDir()
	srv := host.server(t, profiles, state)
	ts := newTestServer(t, srv)
	if !srv.queue.Held() {
		t.Fatal("the queue runs with no site profile")
	}
	for _, path := range []string{"/", "/queue", "/watches"} {
		if _, body := get(t, ts, path); !strings.Contains(body, "Downloads wait for the site profiles") || !strings.Contains(body, "being fetched from the registry") || !strings.Contains(body, "Download without them") || strings.Contains(body, "Try now") || strings.Contains(body, "MD5 lookup is off") {
			t.Errorf("%s does not say what downloads wait for", path)
		}
	}
	srv.reg.RefreshNow(host.url)
	srv.profiles.retryAt(time.Now().Add(5*time.Minute + 30*time.Second))
	if _, body := get(t, ts, "/internal/profiles-wait"); !strings.Contains(body, "Registry answered 502 Bad Gateway, next try in 5m.") || !strings.Contains(body, "Try now") {
		t.Errorf("after a failed fetch: %s", body)
	}
	if _, body := get(t, ts, "/sites"); !strings.Contains(body, "The site profiles are missing") {
		t.Error("the Sites page does not say the profiles are missing")
	}

	srv.queue.Hold()
	srv.queue.Release()
	if !srv.queue.Held() {
		t.Error("the end of a gallery-dl switch starts the downloads")
	}

	host.up.Store(true)
	readBody(t, postForm(t, ts, srv, "/internal/profiles-wait/try", url.Values{}))
	for i := 0; i < 100 && srv.queue.Held(); i++ {
		time.Sleep(10 * time.Millisecond)
	}
	if srv.queue.Held() || !srv.mapper.Synced() {
		t.Fatalf("held %v, synced %v after the profiles came", srv.queue.Held(), srv.mapper.Synced())
	}
	if _, body := get(t, ts, "/internal/profiles-wait"); strings.TrimSpace(body) != "" {
		t.Errorf("the banner stays: %s", body)
	}
	if _, body := get(t, ts, "/sites"); strings.Contains(body, "are missing") {
		t.Error("the Sites page still says the profiles are missing")
	}
}

func TestDownloadsRunWithoutTheProfilesWhenAsked(t *testing.T) {
	host, profiles, state := newRegistryHost(t), filepath.Join(t.TempDir(), "profiles"), t.TempDir()
	srv := host.server(t, profiles, state)
	ts := newTestServer(t, srv)
	if body := readBody(t, postForm(t, ts, srv, "/internal/profiles-wait/without", url.Values{})); strings.TrimSpace(body) != "" {
		t.Errorf("the banner stays: %s", body)
	}
	if srv.queue.Held() {
		t.Error("the queue waits still")
	}

	again := host.server(t, profiles, state)
	ts = newTestServer(t, again)
	if again.queue.Held() || again.mapper.Synced() {
		t.Errorf("after a restart: held %v, synced %v", again.queue.Held(), again.mapper.Synced())
	}
	for _, path := range []string{"/sites", "/registry?view=sites"} {
		if _, body := get(t, ts, path); !strings.Contains(body, "The site profiles are missing") {
			t.Errorf("%s forgets that the profiles are missing", path)
		}
	}
	host.up.Store(true)
	fetchProfiles(t, again)
	if !again.mapper.Synced() || again.queue.Held() {
		t.Errorf("synced %v, held %v once the registry is back", again.mapper.Synced(), again.queue.Held())
	}
}

func TestAConfigThatCannotBeWrittenStillDownloads(t *testing.T) {
	host, root := newRegistryHost(t), t.TempDir()
	if err := os.WriteFile(filepath.Join(root, "registry"), nil, 0o644); err != nil {
		t.Fatal(err)
	}
	srv := host.server(t, filepath.Join(root, "profiles"), root)
	ts := newTestServer(t, srv)
	if body := readBody(t, postForm(t, ts, srv, "/internal/profiles-wait/without", url.Values{})); strings.TrimSpace(body) != "" || srv.queue.Held() {
		t.Errorf("held %v, the banner: %s", srv.queue.Held(), body)
	}
	host.up.Store(true)
	fetchProfiles(t, srv)
	if !srv.mapper.Synced() || srv.reg.View().Err != "" {
		t.Errorf("synced %v, the registry says %q", srv.mapper.Synced(), srv.reg.View().Err)
	}
	asked := host.hits.Load()
	srv.reg.Reread()
	srv.reg.RefreshNow(host.url)
	if v := srv.reg.View(); len(v.Copy.Sites) == 0 || host.hits.Load() != asked+1 {
		t.Errorf("%d sites after a reread and a refresh", len(v.Copy.Sites))
	}
}

func TestAnMD5WaitsForTheSiteProfiles(t *testing.T) {
	srv := newRegistryHost(t).server(t, filepath.Join(t.TempDir(), "profiles"), t.TempDir())
	ts := newTestServer(t, srv)
	const a, b = "0123456789abcdef0123456789abcdef", "fedcba9876543210fedcba9876543210"
	for _, add := range []string{a, b + " https://example.com/1"} {
		if body := readBody(t, postForm(t, ts, srv, "/", url.Values{"url": {add}})); strings.Contains(body, "lookup") {
			t.Errorf("%s: %s", add, body)
		}
	}
	if _, n := srv.queue.List(queue.ListOptions{}); n != 3 {
		t.Errorf("%d jobs wait, want 3", n)
	}
}

func TestAFailedSyncOfANewVersionHoldsNothing(t *testing.T) {
	host := newRegistryHost(t)
	profiles := filepath.Join(t.TempDir(), "profiles")
	mappingtest.Seed(t, profiles)
	was := Version
	Version = "v9.9.9"
	t.Cleanup(func() { Version = was })
	srv := host.server(t, profiles, t.TempDir())
	srv.reg.RefreshNow(host.url)
	if srv.queue.Held() || len(srv.mapper.SyncedSites()) < 60 || !srv.mapper.SyncDue(Version) {
		t.Errorf("held %v, %d profiles, due %v", srv.queue.Held(), len(srv.mapper.SyncedSites()), srv.mapper.SyncDue(Version))
	}
	if _, body := get(t, newTestServer(t, srv), "/queue"); strings.Contains(body, "Downloads wait") {
		t.Error("the queue page says downloads wait")
	}
}

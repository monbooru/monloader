package web

import (
	"context"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"sync/atomic"
	"testing"
	"time"

	"github.com/monbooru/monloader/internal/config"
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

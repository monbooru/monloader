package main

import (
	"context"
	"fmt"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"time"
	_ "time/tzdata"

	"github.com/monbooru/moncore/app"
	appconfig "github.com/monbooru/moncore/app/config"
	"github.com/monbooru/moncore/app/shell"
	"github.com/monbooru/moncore/logx"
	"github.com/monbooru/monloader/internal/config"
	"github.com/monbooru/monloader/internal/gdl"
	"github.com/monbooru/monloader/internal/mapping"
	"github.com/monbooru/monloader/internal/monbooru"
	"github.com/monbooru/monloader/internal/pipeline"
	"github.com/monbooru/monloader/internal/ptr"
	"github.com/monbooru/monloader/internal/queue"
	"github.com/monbooru/monloader/internal/similarity"
	"github.com/monbooru/monloader/internal/sitestate"
	internalweb "github.com/monbooru/monloader/internal/web"
	"github.com/monbooru/monwire"
)

func main() { app.Run(describe()) }

func describe() *app.App[config.Config] {
	return &app.App[config.Config]{
		Name:           appName,
		Build:          app.Build{Version: internalweb.Version, Package: internalweb.Package},
		DefaultDesktop: defaultDesktop == "true",
		Port:           monwire.PortMonloader,
		Settings:       config.File(),
		DesktopSeed:    desktopSeed,
		HostSeed:       hostSeed,
		Before: func(st *app.Start) error {
			dir := stateDir(st)
			if err := os.MkdirAll(dir, 0o755); err != nil {
				return fmt.Errorf("creating the state directory %s: %v", dir, err)
			}
			return nil
		},
		ListenFailed: func(st *app.Start) {
			if st.Fresh && st.Container {
				logx.Warnf("monloader wrote %s with default settings meant for the docker image.", st.ConfigPath)
				logx.Warnf("edit server.bind_address (and monbooru.api_url once monbooru runs), then run it again. docs: %s", internalweb.DocURL)
			}
		},
		Serve: serve,
	}
}

// Outside the desktop profile, state sits beside the config: the container
// has one volume.
func stateDir(st *app.Start) string {
	if st.Desktop {
		return st.Layout.DataDir
	}
	return filepath.Dir(st.ConfigPath)
}

func serve(st *app.Start, provider *appconfig.Provider[config.Config]) (*app.Running, error) {
	state := stateDir(st)
	cfg := provider.Current()
	if st.Desktop {
		ptrFolder(provider, st.ConfigPath, state)
		cfg = provider.Current()
	}

	mapper, err := mapping.New(provider, filepath.Join(filepath.Dir(st.ConfigPath), "profiles"))
	if err != nil {
		return nil, fmt.Errorf("loading mappings: %v", err)
	}

	lists := gdl.ListsFrom(mapper)
	runner := gdl.New(provider, lists)
	managedRoot := gdl.ManagedRoot(state)
	runner.SetManagedRoot(managedRoot)
	if err := gdl.WriteManagedConfig(cfg, lists); err != nil {
		logx.Warnf("could not write the managed gallery-dl config: %v", err)
	}

	bootCtx, bootCancel := context.WithTimeout(context.Background(), 30*time.Second)
	catalog := gdl.ProbeCatalog(bootCtx, runner, cfg, managedRoot)
	mapper.UseExtractorHosts(catalog.ExampleHosts)
	bootCancel()
	switch {
	case catalog.Version() == "":
		// The binary actually run: a broken managed install shadows a
		// bundled one that works.
		logx.Warnf("gallery-dl not available at %q; downloads will fail until it is installed", gdl.EffectiveBinary(cfg, managedRoot))
	case catalog.Managed():
		logx.Infof("gallery-dl %s (managed install, bundled %s), %d extractors", catalog.Version(), catalog.BundledVersion(), len(catalog.Extractors()))
	default:
		logx.Infof("gallery-dl %s, %d extractors", catalog.Version(), len(catalog.Extractors()))
	}

	client := monbooru.New(provider)
	workRoot := resolveWorkRoot(st.Desktop)
	clearWorkRoot(workRoot)
	siteState := sitestate.New()

	var closers []func()
	ptrCtx, ptrCancel := context.WithCancel(context.Background())
	closers = append(closers, ptrCancel)
	ptrEngine := ptr.NewEngine(cfg.PTR)
	ptrEngine.Start(ptrCtx)

	sim := similarity.New(provider, mapper.CanonicalPostURL, mapper.PostURLFor)
	proc := pipeline.New(runner, mapper, client, provider, workRoot, siteState, ptrEngine, sim)

	q := queue.New(proc, cfg.Downloader.Concurrency, 0)
	q.SetRetention(cfg.Downloader.HistoryRetention())
	q.SetSuccessRetention(cfg.Downloader.SuccessRetention())
	q.SetLookupBudget(cfg.Lookup.ScheduledDailyBudget)
	if qs, err := queue.OpenStore(state); err != nil {
		logx.Warnf("queue history store unavailable, falling back to in-memory only: %v", err)
	} else {
		q.UseStore(qs)
		proc.UseBooks(qs)
		closers = append(closers, func() { _ = qs.Close() })
	}
	profile := shell.Desktop{Active: st.Desktop, LogDir: st.Layout.LogDir}
	srv, err := internalweb.NewServer(provider, st.ConfigPath, state, workRoot, q, client, runner, mapper, catalog, siteState, ptrEngine, sim, profile, st.Build.Label())
	if err != nil {
		return nil, fmt.Errorf("creating web server: %v", err)
	}

	closers = append(closers, srv.EndWaits)

	// After the server, which holds the queue while no site profile is here.
	q.Start()
	watchCtx, stopWatches := context.WithCancel(context.Background())
	closers = append(closers, stopWatches)
	go q.RunWatches(watchCtx, func() bool { return provider.Current().Monbooru.Held() })

	offerCtx, stopOffer := context.WithCancel(context.Background())
	closers = append(closers, stopOffer)
	return &app.Running{
		Server: srv,
		HTTP: func(h *http.Server) {
			// The whole request, unlike monbooru: no body here is larger than 8 MiB.
			h.ReadTimeout = 30 * time.Second
			// No WriteTimeout: a ?wait=N enqueue or a push to monbooru runs
			// for many seconds.
			h.IdleTimeout = 120 * time.Second
		},
		Note: " (work dir " + workRoot + ")",
		// After Serve: monbooru checks /health here before it approves.
		Serving: func() {
			go srv.FetchProfiles(offerCtx)
			go srv.OfferAtStart(offerCtx)
			go srv.Installs.PassManifestAtStart(offerCtx)
			go srv.Installs.CheckManifestDaily(offerCtx)
		},
		// Before the drain: a ?wait parked on a queued job would hold it for
		// the whole grace, and a container stop kills at about that much.
		Stopping: func() {
			stopWatches()
			q.Stop()
		},
		Close: func() {
			q.Close()
			if !stopPTR(ptrEngine.Disable, ptrStopWait) {
				logx.Warnf("ptr: not stopped after %s, exiting without it", ptrStopWait)
			}
			for i := len(closers) - 1; i >= 0; i-- {
				closers[i]()
			}
		},
	}, nil
}

const ptrStopWait = 5 * time.Second

func stopPTR(disable func(), timeout time.Duration) bool {
	stopped := make(chan struct{})
	go func() {
		disable()
		close(stopped)
	}()
	select {
	case <-stopped:
		return true
	case <-time.After(timeout):
		return false
	}
}

var workMount = "/work"

// Probed, never created: a root run outside the container would otherwise
// make /work at the filesystem root.
func resolveWorkRoot(desktopMode bool) string {
	// /work is a container convention; on a workstation it would be
	// somebody else's directory. So is a fixed name under a shared /tmp,
	// which another local user could pre-create and read or swap files in.
	if !desktopMode && app.InContainer(appName) {
		if fi, err := os.Stat(workMount); err == nil && fi.IsDir() {
			if f, err := os.CreateTemp(workMount, ".probe"); err == nil {
				name := f.Name()
				f.Close()
				os.Remove(name)
				return workMount
			}
		}
		// The image's /tmp is its own writable layer, shared with no one.
		return filepath.Join(os.TempDir(), "monloader-work")
	}
	if dir, err := os.UserCacheDir(); err == nil {
		return filepath.Join(dir, "monloader", "work")
	}
	if dir, err := os.MkdirTemp("", "monloader-work-"); err == nil {
		return dir
	}
	return filepath.Join(os.TempDir(), "monloader-work")
}

// Without the queue store job ids restart at 1, so a crashed run's leftover
// job dir would be bundled into a new job. Only the contents this app made
// go: /work may be a tmpfs mount and the root may hold someone else's files.
func clearWorkRoot(root string) {
	entries, err := os.ReadDir(root)
	if err != nil {
		return
	}
	for _, e := range entries {
		if strings.HasPrefix(e.Name(), "job-") || strings.HasPrefix(e.Name(), "debug-") {
			_ = os.RemoveAll(filepath.Join(root, e.Name()))
		}
	}
}

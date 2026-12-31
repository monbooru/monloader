// Package installer sends the registry's themes, taggers, plugins and models
// where they run, and says whether one can go there.
package installer

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"path/filepath"
	"slices"
	"time"

	appconfig "github.com/monbooru/moncore/app/config"
	"github.com/monbooru/moncore/desktop"
	"github.com/monbooru/moncore/logx"
	"github.com/monbooru/monloader/internal/config"
	"github.com/monbooru/monloader/internal/monbooru"
	"github.com/monbooru/monloader/internal/registry"
	"github.com/monbooru/monwire/install"
	wireregistry "github.com/monbooru/monwire/registry"
)

// FreeMargin is the space a download must leave free beside it.
const FreeMargin = 64 << 20

const (
	// installsSince is the first monbooru that takes installs, the least one
	// that answers can be: a build ahead of its release says the one before.
	installsSince = "v2.0.0"
	NeedsInstalls = "Installing into monbooru needs monbooru " + installsSince + "."
)

const StepChecking = "checking"

type Installer struct {
	Conf     *appconfig.Provider[config.Config]
	Client   *monbooru.Client
	Store    *registry.Store
	WorkRoot string
	// Fetches is the client of an install's download, nil for the default.
	Fetches *http.Client
	Paired  func() bool
	Web     func() string

	RetryMin, RetryMax time.Duration
}

// tooOld says whether the plugin needs a later monbooru than the one that
// answered.
func TooOld(p registry.Plugin, st install.View) bool {
	return registry.Older(st.Version, p.Monbooru) && registry.Older(installsSince, p.Monbooru)
}

func (in *Installer) DownloadDir() string { return filepath.Join(in.WorkRoot, "registry") }

// State asks the paired monbooru what it holds; banner says why
// installs of the view's kind cannot go there, empty when they can.
func (in *Installer) State(ctx context.Context, view string) (install.View, string) {
	if !in.Paired() {
		switch view {
		case registry.KindThemes:
			return install.View{}, "No monbooru is paired: themes install into monloader only."
		case registry.KindTaggers:
			return install.View{}, "Pair a monbooru to install taggers into its workers."
		}
		return install.View{}, "Pair a monbooru to install plugins."
	}
	ctx, cancel := context.WithTimeout(ctx, 4*time.Second)
	defer cancel()
	st, err := in.Client.Install(ctx)
	switch {
	case errors.Is(err, monbooru.ErrNoInstall):
		return st, NeedsInstalls
	case errors.Is(err, monbooru.ErrTokenRefused):
		return st, "monbooru refused monloader's token. Pair again in Settings."
	case err != nil:
		logx.Warnf("registry: asking monbooru what it holds: %v", err)
		return st, "monbooru does not answer."
	case !st.Allowed:
		return st, "The installs switch is off in monbooru: Settings > Plugins and themes, monloader's row."
	}
	return st, ""
}

// sendBundle passes the signed manifest before an install, when one held
// lists the entry; a monbooru without the route installs from its lists.
func (in *Installer) sendBundle(ctx context.Context, b wireregistry.Bundle, held bool) error {
	if !held {
		return nil
	}
	if err := in.Client.PutManifest(ctx, b); err != nil && !errors.Is(err, monbooru.ErrNoManifest) {
		return err
	}
	return nil
}

// PassManifest sends the paired monbooru a newer signed manifest with no
// files, so it turns off what the manifest withdraws; a refusal is only
// logged, and a monbooru without the route is left alone.
func (in *Installer) PassManifest(signed wireregistry.Signed) {
	if !in.Paired() {
		return
	}
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	switch err := in.Client.PutManifest(ctx, wireregistry.Bundle{Signed: signed, Files: map[string][]byte{}}); {
	case errors.Is(err, monbooru.ErrNoManifest):
		logx.Debugf("registry: %v", err)
	case err != nil:
		logx.Warnf("registry: passing the signed manifest to monbooru: %v", err)
	default:
		logx.Infof("registry: passed the signed manifest to monbooru")
	}
}

// PassManifestAtStart sends the paired monbooru the fresh signed manifest
// held, once, when monbooru says it takes one. It retries while monbooru
// cannot be reached.
func (in *Installer) PassManifestAtStart(ctx context.Context) {
	v := in.Store.View()
	if v.Signed.Manifest == nil || v.Stale || !in.Paired() {
		return
	}
	wait := in.RetryMin
	for {
		askCtx, cancel := context.WithTimeout(ctx, 10*time.Second)
		st, err := in.Client.Install(askCtx)
		cancel()
		var unreached *url.Error
		switch {
		case err == nil && st.Signed:
			in.PassManifest(v.Signed)
			return
		case !errors.As(err, &unreached):
			return
		}
		logx.Debugf("registry: monbooru not reached yet: %v", err)
		if !sleepCtx(ctx, wait) {
			return
		}
		wait = min(wait*2, in.RetryMax)
	}
}

// CheckManifestDaily asks for the signed manifest once a day while monbooru
// holds a plugin installed from the registry, so a withdrawal reaches it.
func (in *Installer) CheckManifestDaily(ctx context.Context) {
	for {
		in.CheckManifest(ctx)
		if !sleepCtx(ctx, manifestTick) {
			return
		}
	}
}

func (in *Installer) CheckManifest(ctx context.Context) {
	if !in.Conf.Current().Registry.CheckDaily || !in.Paired() || !in.Store.ManifestDue(manifestEvery) {
		return
	}
	askCtx, cancel := context.WithTimeout(ctx, 30*time.Second)
	defer cancel()
	st, err := in.Client.Install(askCtx)
	if err != nil || !st.Signed || !slices.ContainsFunc(st.Plugins, func(p install.Plugin) bool { return p.SHA256 != "" }) {
		return
	}
	in.Store.RefreshManifest(askCtx)
}

const manifestEvery, manifestTick = 24 * time.Hour, time.Hour

func sleepCtx(ctx context.Context, d time.Duration) bool {
	t := time.NewTimer(d)
	defer t.Stop()
	select {
	case <-ctx.Done():
		return false
	case <-t.C:
		return true
	}
}

// onWorker asks monbooru what it holds and finds the worker in it.
func (in *Installer) onWorker(ctx context.Context, view, name string) (install.View, install.Worker, error) {
	st, banner := in.State(ctx, view)
	if banner != "" {
		return st, install.Worker{}, errors.New(banner)
	}
	i := slices.IndexFunc(st.Workers, func(w install.Worker) bool { return w.Name == name })
	if i < 0 {
		return st, install.Worker{}, fmt.Errorf("monbooru has no worker %s", name)
	}
	return st, st.Workers[i], nil
}

// workRoom refuses size bytes the work folder has no room for.
func (in *Installer) workRoom(size int64) error {
	if _, free, err := desktop.DiskUsage(in.WorkRoot); err == nil && int64(free) < size+FreeMargin {
		return fmt.Errorf("the work folder has %d MiB free, %d MiB are needed", free>>20, (size+FreeMargin)>>20)
	}
	return nil
}

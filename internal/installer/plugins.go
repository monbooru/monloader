package installer

import (
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"path"
	"slices"

	"github.com/monbooru/moncore/logx"
	"github.com/monbooru/monloader/internal/registry"
	"github.com/monbooru/monloader/internal/sets"
	"github.com/monbooru/monwire/install"
	wireregistry "github.com/monbooru/monwire/registry"
	"github.com/monbooru/monwire/worker"
)

// PluginStand is where a plugin stands in monbooru.
type PluginStand struct {
	Stand
	Installed bool
	// Archive says it was installed from an archive, which is offered no
	// update.
	Archive bool
	have    install.Plugin
	build   install.PluginAsset
	bundle  wireregistry.Bundle
	held    bool
}

// PluginOn says whether monbooru can be sent the registry's build of the
// plugin, or its update when it is installed, and why not.
func PluginOn(v registry.View, st install.View, name string) PluginStand {
	on := PluginStand{}
	if i := slices.IndexFunc(st.Plugins, func(x install.Plugin) bool { return x.Name == name }); i >= 0 {
		on.Installed, on.have, on.Archive = true, st.Plugins[i], st.Plugins[i].SHA256 == ""
	}
	p := v.Copy.Plugins[name]
	a, built := p.Assets[st.Platform]
	on.build = install.PluginAsset(a)
	on.bundle, on.held = v.Bundle(registry.KindPlugins, name)
	switch {
	case !on.Installed && !p.Installable():
		on.Stand = ByHand
	case !on.Installed && TooOld(p, st):
		on.Stand = NeedsMonbooru
	case !st.Signed:
		on.Stand = OldMonbooru
	case !on.held:
		on.Stand = Unsigned
	case !built:
		on.Stand = NoBuild
	case !on.Installed:
	case !on.Archive && on.have.SHA256 == a.SHA256:
		on.Stand = Current
	case PluginUp(on.have.State) && p.Format != registry.PluginFormat:
		on.Stand = MustStop
	case TooOld(p, st):
		on.Stand = NeedsMonbooru
	}
	return on
}

func (on PluginStand) refusal(v registry.View, st install.View, name string) error {
	switch on.Stand {
	case Ready, Current:
		return nil
	case MustStop:
		return fmt.Errorf("%s is %s: stop it first", name, on.have.State)
	case NeedsMonbooru:
		return fmt.Errorf("%s needs monbooru %s", name, v.Copy.Plugins[name].Monbooru)
	}
	switch {
	case st.Signed && v.OutOfDate(registry.KindPlugins, name):
		return errOutOfDate
	case on.Installed && !on.Archive:
		return fmt.Errorf("%s has no update the registry signed", name)
	}
	return fmt.Errorf("%s has no build the registry signed", name)
}

// Plugin sends the registry's build the signed manifest lists; monbooru checks
// it against the same list. A plugin installed from an archive is only updated to a
// build the registry signed.
func (in *Installer) Plugin(ctx context.Context, name string, report registry.Report) error {
	st, banner := in.State(ctx, registry.KindPlugins)
	if banner != "" {
		return errors.New(banner)
	}
	v := in.Store.View()
	if v.Manifest.IsWithdrawn(registry.KindPlugins, name) {
		return fmt.Errorf("%s: %w", name, wireregistry.ErrWithdrawn)
	}
	on := PluginOn(v, st, name)
	if err := on.refusal(v, st, name); err != nil || on.Stand == Current {
		return err
	}
	if !registry.PluginAssetURL(on.build.URL, in.Web(), registry.DefaultHome) {
		return fmt.Errorf("%s is not a release download of the registry", on.build.URL)
	}
	if err := in.workRoom(on.build.Size); err != nil {
		return err
	}
	if err := in.sendBundle(ctx, on.bundle, on.held); err != nil {
		return err
	}
	in.passToHolders(ctx, v.Copy.Plugins[name], st, on.bundle.Files)
	path, err := registry.Download{Dir: in.DownloadDir(), Client: in.Fetches}.Fetch(ctx, on.build.URL, on.build.Size, on.build.SHA256, report)
	if err != nil {
		return err
	}
	f, err := os.Open(path)
	if err != nil {
		return err
	}
	defer func() { _ = f.Close() }()
	report("sending", 0)
	return in.Client.PutPlugin(ctx, name, on.build.Size, &sendProgress{r: f, size: on.build.Size, report: func(pct int) { report("sending", pct) }})
}

// UnsignedWhy says why an entry monbooru's own lists lack is not offered
// from the manifest held.
func UnsignedWhy(v registry.View, kind, name string) string {
	if v.OutOfDate(kind, name) {
		return errOutOfDate.Error()
	}
	return "not yet signed by the registry"
}

// PluginUp says whether monbooru runs the plugin's program, whose files it
// does not remove then.
func PluginUp(state install.State) bool {
	return state == install.Running || state == install.Starting
}

// OtherModel says whether the worker lists or holds the model with other
// files, or as another kind or scale, than declared.
func OtherModel(running, declared worker.CatalogEntry) bool {
	return running.Kind != declared.Kind || running.Scale != declared.Scale || len(running.Files) != len(declared.Files) || len(missingFiles(running, declared)) > 0
}

// carries says whether the worker took each of files, by registry path, for
// the model.
func carries(running worker.CatalogEntry, files map[string][]byte) bool {
	for p, data := range files {
		if running.Registry[path.Base(p)] != sets.Hash(data) {
			return false
		}
	}
	return true
}

func holdsModel(w install.Worker, declared worker.CatalogEntry) bool {
	return slices.ContainsFunc(w.Models, func(m install.Model) bool {
		return m.Name == declared.Name && worker.Kind(m.Kind) == declared.Kind && m.State == install.Installed
	})
}

// passToHolders gives a plugin's file to the workers that run one of its models
// without it, so they keep the model once another plugin that declares it is withdrawn.
// A changed model, or one on a worker that would have to start, waits for its update.
func (in *Installer) passToHolders(ctx context.Context, plugin registry.Plugin, st install.View, files map[string][]byte) {
	for _, w := range st.Workers {
		if w.State != install.WorkerOnline {
			continue
		}
		for _, m := range plugin.Models {
			entry := m.ModelFile().Entry(m.Name)
			running, listed := CatalogEntry(w, m.Name)
			if !holdsModel(w, entry) || listed && (len(running.Registry) == 0 || OtherModel(running, entry) || carries(running, files)) {
				continue
			}
			if err := in.Client.UpdateRegistry(ctx, w.Name, m.Name); err != nil {
				logx.Warnf("registry: passing the file that declares %s to %s: %v", m.Name, w.Name, err)
			}
			break
		}
	}
}

// PluginModel puts a model the plugin declares on the worker, or brings
// the copy there to what the registry declares now: monbooru sends the worker
// the plugin's file with the signed manifest, then the model's files go.
func (in *Installer) PluginModel(ctx context.Context, plugin, name, workerName string, report registry.Report) error {
	st, w, err := in.onWorker(ctx, registry.KindPlugins, workerName)
	if err != nil {
		return err
	}
	v := in.Store.View()
	if v.Manifest.IsWithdrawn(registry.KindPlugins, plugin) {
		return fmt.Errorf("%s: %w", plugin, wireregistry.ErrWithdrawn)
	}
	models := v.Copy.Plugins[plugin].Models
	mi := slices.IndexFunc(models, func(m worker.PluginModel) bool { return m.Name == name })
	bundle, held := v.Bundle(registry.KindPlugins, plugin)
	if mi < 0 || !held || !st.Signed {
		return errors.New(UnsignedWhy(v, registry.KindPlugins, plugin))
	}
	entry := models[mi].ModelFile().Entry(name)
	files := entry.Files
	running, listed := CatalogEntry(w, name)
	holds := holdsModel(w, entry)
	if listed && holds && OtherModel(running, entry) {
		files = missingFiles(running, entry)
	}
	if err := in.canFetch(entry.Gated, files); err != nil {
		return err
	}
	if err := in.Client.PutManifest(ctx, bundle); err != nil {
		return err
	}
	if w.State == install.WorkerAsleep {
		report("waking "+w.Name, 0)
	}
	if (listed || holds) && !carries(running, bundle.Files) {
		report("sending the registry file", 0)
		if err := in.Client.UpdateRegistry(ctx, w.Name, name); err != nil {
			return err
		}
	}
	if holds && !listed {
		// Only now does the worker say which files it lacks.
		_, now, err := in.onWorker(ctx, registry.KindPlugins, workerName)
		if err != nil {
			return err
		}
		running, _ = CatalogEntry(now, name)
		if files = missingFiles(running, entry); len(files) == 0 {
			logx.Infof("registry: %s on %s is what %s declares", name, workerName, plugin)
			return nil
		}
	}
	if err := in.sendModelFiles(ctx, w, name, entry.Gated, files, report); err != nil {
		return err
	}
	logx.Infof("registry: installed %s, which %s runs, on %s", name, plugin, workerName)
	return nil
}

type sendProgress struct {
	r          io.Reader
	sent, size int64
	report     func(pct int)
}

func (p *sendProgress) Read(b []byte) (int, error) {
	n, err := p.r.Read(b)
	if n > 0 && p.size > 0 {
		p.sent += int64(n)
		p.report(int(min(p.sent*100/p.size, 100)))
	}
	return n, err
}

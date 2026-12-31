package installer

import (
	"context"
	"errors"
	"fmt"
	"os"
	"slices"
	"strings"

	"github.com/monbooru/moncore/logx"
	"github.com/monbooru/monloader/internal/monbooru"
	"github.com/monbooru/monloader/internal/registry"
	"github.com/monbooru/monloader/internal/sets"
	"github.com/monbooru/monwire/install"
	wireregistry "github.com/monbooru/monwire/registry"
	"github.com/monbooru/monwire/worker"
)

// TaggerStand is where a tagger stands on a worker.
type TaggerStand struct {
	Stand
	Installed bool
	// Listed says whether the worker's own list has it, Running being its line there.
	Listed  bool
	Running worker.CatalogEntry
	// Entry is what an install sends: the registry's when Signed says the
	// manifest vouches for it, the worker's own otherwise.
	Entry  worker.CatalogEntry
	Signed bool
	bundle wireregistry.Bundle
	held   bool
}

// TaggerOn says whether the worker can be sent the tagger, or its update when
// it is installed there, and why not.
func (in *Installer) TaggerOn(v registry.View, st install.View, w install.Worker, name string) TaggerStand {
	t := TaggerStand{Installed: slices.ContainsFunc(w.Models, func(m install.Model) bool {
		return m.Name == name && m.State == install.Installed
	})}
	t.Running, t.Listed = CatalogEntry(w, name)
	t.bundle, t.held = v.Bundle(registry.KindTaggers, name)
	of, inCopy := v.Copy.Taggers[name]
	t.Entry = t.Running
	if t.Signed = t.held && st.Signed && inCopy; t.Signed {
		t.Entry = of.Entry(name)
	}
	t.Stand = in.taggerStand(t, w, name)
	return t
}

func (in *Installer) taggerStand(t TaggerStand, w install.Worker, name string) Stand {
	noToken := in.Conf.Current().Registry.HFToken == ""
	if t.Installed {
		switch {
		case !t.Signed:
			return Unsigned
		case !t.Listed || !registryChanged(t.Running, name, t.bundle.Files) && len(t.Running.Differs) == 0 && !t.Running.Legacy:
			return Current
		case workerStand(w) != Ready:
			return workerStand(w)
		case t.Entry.Gated && noToken && len(missingFiles(t.Running, t.Entry)) > 0:
			return NeedsToken
		}
		return Ready
	}
	// An asleep worker's list may be out of date.
	entry := t.Running
	if t.Signed && (!t.Listed || w.State == install.WorkerAsleep) {
		entry = t.Entry
	}
	switch {
	case OldWorker(w) || slices.ContainsFunc(entry.Files, func(f worker.CatalogFile) bool { return f.SHA256 == "" }):
		return OldMonworker
	case !t.Listed && !t.Signed:
		return Unsigned
	case workerStand(w) != Ready:
		return workerStand(w)
	case entry.Gated && noToken:
		return NeedsToken
	case w.FreeBytes != nil && *w.FreeBytes < filesSize(entry.Files)+FreeMargin:
		return NoSpace
	}
	return Ready
}

func workerStand(w install.Worker) Stand {
	switch {
	case w.State == install.WorkerOffline:
		return Offline
	case w.State == install.WorkerPaused:
		return Paused
	case !w.Writable && w.State != install.WorkerAsleep:
		return ReadOnly
	}
	return Ready
}

func (t TaggerStand) refusal(v registry.View, st install.View, name, workerName string) error {
	switch t.Stand {
	case Unsigned:
		switch {
		case st.Signed && v.OutOfDate(registry.KindTaggers, name):
			return errOutOfDate
		case t.Installed:
			return fmt.Errorf("%s on %s has no update the registry signed", name, workerName)
		}
		return fmt.Errorf("%s does not list %s", workerName, name)
	case OldMonworker:
		return fmt.Errorf("%s needs monworker v1.1.0", workerName)
	case Offline:
		return fmt.Errorf("%s is offline", workerName)
	case Paused:
		return fmt.Errorf("%s is paused in monbooru", workerName)
	case ReadOnly:
		return fmt.Errorf("%s is read-only", workerName)
	case NoSpace:
		return fmt.Errorf("%s has no space for %s", workerName, name)
	case NeedsToken:
		return errNeedsToken
	}
	return nil
}

// Tagger fetches the files the worker lists for the model, sends each to
// monbooru, then asks it to check the model; one installed is updated.
func (in *Installer) Tagger(ctx context.Context, name, workerName string, report registry.Report) error {
	st, w, err := in.onWorker(ctx, registry.KindTaggers, workerName)
	if err != nil {
		return err
	}
	v := in.Store.View()
	if v.Manifest.IsWithdrawn(registry.KindTaggers, name) {
		return fmt.Errorf("%s: %w", name, wireregistry.ErrWithdrawn)
	}
	t := in.TaggerOn(v, st, w, name)
	switch err := t.refusal(v, st, name, workerName); {
	case err != nil:
		return err
	case t.Stand == Current:
		return nil
	case t.Installed:
		return in.updateTagger(ctx, w, name, t, report)
	}
	if err := in.canFetch(t.Entry.Gated, t.Entry.Files); err != nil {
		return err
	}
	if err := in.sendBundle(ctx, t.bundle, t.held); err != nil {
		return err
	}
	files := t.Entry.Files
	if t.Listed && t.Signed {
		if files, err = in.lackedFiles(ctx, w, name, t.Entry, report); err != nil {
			return err
		}
	}
	if err := in.sendModelFiles(ctx, w, name, t.Entry.Gated, files, report); err != nil {
		return err
	}
	logx.Infof("registry: installed %s on %s", name, workerName)
	return nil
}

// lackedFiles sends the registry's files to a worker that already lists the tagger,
// then names the model files it lacks or holds with other bytes: all of them when
// the worker names none but still misses some.
func (in *Installer) lackedFiles(ctx context.Context, w install.Worker, name string, entry worker.CatalogEntry, report registry.Report) ([]worker.CatalogFile, error) {
	if w.State == install.WorkerAsleep {
		report("waking "+w.Name, 0)
	}
	report("sending the registry files", 0)
	if err := in.Client.UpdateRegistry(ctx, w.Name, name); err != nil {
		return nil, err
	}
	_, now, err := in.onWorker(ctx, registry.KindTaggers, w.Name)
	if err != nil {
		return nil, err
	}
	running, _ := CatalogEntry(now, name)
	if missing := missingFiles(running, entry); len(missing) > 0 || running.Command == "" {
		return missing, nil
	}
	return entry.Files, nil
}

// updateTagger brings an installed tagger to the copy's registry files:
// monbooru sends the worker the bundle it is given, then the model files
// the new model.json lists that the worker does not hold go as an install's.
func (in *Installer) updateTagger(ctx context.Context, w install.Worker, name string, t TaggerStand, report registry.Report) error {
	missing := missingFiles(t.Running, t.Entry)
	if err := in.canFetch(t.Entry.Gated, missing); err != nil {
		return err
	}
	if err := in.Client.PutManifest(ctx, t.bundle); err != nil {
		return err
	}
	// The worker runs the files it holds with the new registry files from the
	// moment it has them, so what replaces them is here first.
	for k := range missing {
		if _, err := in.fetchModelFile(ctx, t.Entry.Gated, missing, k, report); err != nil {
			return err
		}
	}
	if w.State == install.WorkerAsleep {
		report("waking "+w.Name, 0)
	}
	report("sending the registry files", 0)
	if err := in.Client.UpdateRegistry(ctx, w.Name, name); err != nil {
		return err
	}
	if err := in.sendModelFiles(ctx, w, name, t.Entry.Gated, missing, report); err != nil {
		return err
	}
	logx.Infof("registry: updated %s on %s", name, w.Name)
	return nil
}

// registryChanged says whether the worker runs the tagger with other registry
// files than the copy's, files by registry path; a worker that does not
// report them shows no change.
func registryChanged(e worker.CatalogEntry, name string, files map[string][]byte) bool {
	if len(e.Registry) == 0 {
		return false
	}
	for p, data := range files {
		if e.Registry[strings.TrimPrefix(p, registry.KindTaggers+"/"+name+"/")] != sets.Hash(data) {
			return true
		}
	}
	return false
}

func filesSize(files []worker.CatalogFile) int64 {
	var size int64
	for _, f := range files {
		size += f.Size
	}
	return size
}

// canFetch refuses files the work folder has no room for, or that are not
// Hugging Face files, and a gated model's while no token is set.
func (in *Installer) canFetch(gated bool, files []worker.CatalogFile) error {
	if len(files) > 0 && gated && in.Conf.Current().Registry.HFToken == "" {
		return errNeedsToken
	}
	if err := in.workRoom(filesSize(files)); err != nil {
		return err
	}
	for _, f := range files {
		if !registry.ModelFileURL(f.URL) {
			return fmt.Errorf("%s: %s is not a Hugging Face file", f.Filename, f.URL)
		}
	}
	return nil
}

func CatalogEntry(w install.Worker, name string) (worker.CatalogEntry, bool) {
	i := slices.IndexFunc(w.Catalog, func(e worker.CatalogEntry) bool { return e.Name == name })
	if i < 0 {
		return worker.CatalogEntry{}, false
	}
	return w.Catalog[i], true
}

// OldWorker says whether the worker takes no model file: its list gives none a
// sha256. An asleep worker's list may be out of date, so the install wakes it and
// monbooru refuses one that is still old.
func OldWorker(w install.Worker) bool {
	return w.State != install.WorkerAsleep && len(w.Catalog) > 0 && !slices.ContainsFunc(w.Catalog, func(e worker.CatalogEntry) bool {
		return slices.ContainsFunc(e.Files, func(f worker.CatalogFile) bool { return f.SHA256 != "" })
	})
}

// missingFiles are the files next lists that running lacks or lists with
// another sha256, or that its worker says differ from its own list.
func missingFiles(running, next worker.CatalogEntry) []worker.CatalogFile {
	var missing []worker.CatalogFile
	for _, f := range next.Files {
		if slices.Contains(running.Differs, f.Filename) || !slices.ContainsFunc(running.Files, func(h worker.CatalogFile) bool { return h.Filename == f.Filename && h.SHA256 == f.SHA256 }) {
			missing = append(missing, f)
		}
	}
	return missing
}

// fetchModelFile downloads files[k], or finds it in the work folder.
func (in *Installer) fetchModelFile(ctx context.Context, gated bool, files []worker.CatalogFile, k int, report registry.Report) (string, error) {
	d := registry.Download{Dir: in.DownloadDir(), Client: in.Fetches}
	if gated {
		d.Token = in.Conf.Current().Registry.HFToken
	}
	f := files[k]
	path, err := d.Fetch(ctx, f.URL, f.Size, f.SHA256, func(_ string, pct int) {
		report(fmt.Sprintf("downloading %s (%d/%d)", f.Filename, k+1, len(files)), pct)
	})
	if err != nil {
		return "", fmt.Errorf("%s: %w", f.Filename, err)
	}
	return path, nil
}

func (in *Installer) sendModelFiles(ctx context.Context, w install.Worker, name string, gated bool, files []worker.CatalogFile, report registry.Report) error {
	for k, f := range files {
		path, err := in.fetchModelFile(ctx, gated, files, k, report)
		if err != nil {
			return err
		}
		if w.State == install.WorkerAsleep {
			report("waking "+w.Name, 0)
		}
		file, err := os.Open(path)
		if err != nil {
			return err
		}
		step := fmt.Sprintf("sending %s (%d/%d)", f.Filename, k+1, len(files))
		report(step, 0)
		err = in.Client.PutModelFile(ctx, w.Name, name, f.Filename, f.Size, &sendProgress{r: file, size: f.Size, report: func(pct int) { report(step, pct) }})
		_ = file.Close()
		var ie *monbooru.InstallError
		if errors.As(err, &ie) && ie.Code == worker.CodeBadHash {
			_ = os.Remove(path)
			return errors.New("checksum mismatch")
		}
		if err != nil {
			return fmt.Errorf("%s: %w", f.Filename, err)
		}
	}
	report(StepChecking, 95)
	ok, reason, err := in.Client.CheckModel(ctx, w.Name, name)
	if err != nil {
		return err
	}
	if !ok {
		return errors.New(reason)
	}
	return nil
}

package web

import (
	"archive/tar"
	"bytes"
	"cmp"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"maps"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"time"

	"github.com/monbooru/monloader/internal/monbooru"
	"github.com/monbooru/monloader/internal/registry"
	"github.com/monbooru/monloader/internal/shared/contract"
	"github.com/monbooru/monloader/internal/shared/desktop"
	"github.com/monbooru/monloader/internal/shared/fsx"
	"github.com/monbooru/monloader/internal/shared/logx"
	"github.com/monbooru/monloader/internal/shared/manifest"
	"github.com/monbooru/monloader/internal/shared/plugin"
	"github.com/monbooru/monloader/internal/shared/webui"
	"github.com/monbooru/monloader/internal/shared/worker"
)

// freeMargin is the space a download must leave free beside it.
const freeMargin = 64 << 20

const (
	targetMonloader = "monloader"
	targetMonbooru  = "monbooru"
)

const (
	// installsSince is the first monbooru that takes installs, the least one
	// that answers can be: a build ahead of its release says the one before.
	installsSince = "v2.0.0"
	needsInstalls = "Installing into monbooru needs monbooru " + installsSince + "."
	installsOff   = "Installs into monbooru are turned off in the options."
)

// tooOld says whether the plugin needs a later monbooru than the one that
// answered.
func tooOld(p registry.Plugin, st monbooru.InstallState) bool {
	return registry.Older(st.Version, p.Monbooru) && registry.Older(installsSince, p.Monbooru)
}

func (s *Server) downloadDir() string { return filepath.Join(s.workRoot, "registry") }

// installState asks the paired monbooru what it holds; banner says why
// installs of the view's kind cannot go there, empty when they can.
func (s *Server) installState(ctx context.Context, view string) (monbooru.InstallState, string) {
	if !s.hasPairedToken(contract.AppMonbooru) {
		switch view {
		case registry.KindThemes:
			return monbooru.InstallState{}, "No monbooru is paired: themes install into monloader only."
		case registry.KindTaggers:
			return monbooru.InstallState{}, "Pair a monbooru to install taggers into its workers."
		}
		return monbooru.InstallState{}, "Pair a monbooru to install plugins."
	}
	ctx, cancel := context.WithTimeout(ctx, 4*time.Second)
	defer cancel()
	st, err := s.client.Install(ctx)
	switch {
	case errors.Is(err, monbooru.ErrNoInstall):
		return st, needsInstalls
	case err != nil:
		logx.Warnf("registry: asking monbooru what it holds: %v", err)
		return st, "monbooru does not answer."
	case !st.Allowed:
		return st, "The installs switch is off in monbooru: Settings -> Plugins, monloader's row."
	}
	return st, ""
}

type appCell struct {
	Target      string
	State       string
	Warn        bool
	Action      string
	ActionLabel string
	Confirm     string
	// ConfirmNote is the lines under Confirm in its dialog.
	ConfirmNote string
	// Remove takes out what is installed, after RemoveConfirm.
	Remove        string
	RemoveConfirm string
	// RemoveNote is what its dialog says besides the files that go.
	RemoveNote string
	// Link is where the entry is got by hand, when it does not install.
	Link string
	// Source is where the code of one that installs can be read.
	Source string
	// StateTitle is the state's title when it says more than the state.
	StateTitle string
	// JobID names the cell's queued or running job, whose poll moves it.
	JobID int
	// Options points to the options dialog, where what the cell lacks is set.
	Options         bool
	Warning         string
	StateLink       string
	Open, OpenLabel string
	Disable         string
	// Use makes an installed theme the one monloader shows.
	Use string
	// Workers are those that can take Sends, the models an install brings:
	// its dialog names the one there is, or asks which.
	Workers []monbooru.InstallWorker
	Sends   string
}

func (c appCell) Acts() bool {
	return c.Link != "" || c.Source != "" || c.Options || c.Action != "" || c.Remove != "" || c.Open != "" || c.Disable != "" || c.Use != ""
}

func (c appCell) StateOut() bool { return !strings.HasPrefix(c.StateLink, "/") }

func (s *Server) monbooruSettings(query url.Values, section string) string {
	base := s.monbooruWebBase()
	if base == "" {
		return ""
	}
	if len(query) > 0 {
		return base + "/settings?" + query.Encode() + "#" + section
	}
	return base + "/settings#" + section
}

// OK is the button of the cell's dialog.
func (c appCell) OK() string {
	if strings.HasPrefix(c.ActionLabel, "update") {
		return "Update"
	}
	return "Install"
}

type installRow struct {
	registryRow
	Cells []appCell
	// Models are the models a plugin declares.
	Models []pluginModel
	// Off greys an entry this monbooru is too old for.
	Off bool
	// Preview says a theme holds the sheet its preview is drawn from.
	Preview bool
}

func cssSum(css []byte) string {
	h := sha256.Sum256(css)
	return hex.EncodeToString(h[:])
}

func (s *Server) jobFor(kind, name, target string) (registry.Job, bool) {
	jobs := s.transfers.Jobs()
	for i := len(jobs) - 1; i >= 0; i-- {
		j := jobs[i]
		if j.Kind == kind && j.Name == name && j.Target == target {
			return j, true
		}
	}
	return registry.Job{}, false
}

const stepChecking = "checking"

func jobState(j registry.Job) string {
	switch {
	case j.State == registry.JobQueued:
		return "queued"
	case j.Step == stepChecking:
		return stepChecking + "..."
	}
	return fmt.Sprintf("%s %d%%", j.Step, j.Percent)
}

// jobCell is a job's state in its cell while it is queued or running, or
// its failure until the next click.
func (s *Server) jobCell(c *appCell, kind, name string) bool {
	j, ok := s.jobFor(kind, name, c.Target)
	if !ok {
		return false
	}
	switch j.State {
	case registry.JobQueued, registry.JobRunning:
		c.State, c.JobID = jobState(j), j.ID
	case registry.JobFailed:
		c.State, c.Warn = "failed: "+j.Reason, true
		return false
	default:
		return false
	}
	c.Action = ""
	return true
}

func installAction(kind, name, target, label string) (string, string) {
	q := url.Values{"kind": {kind}, "name": {name}, "target": {target}}
	if label == "update" {
		q.Set("update", "1")
	}
	return "/registry/install?" + q.Encode(), label
}

func removeAction(kind, name, target string) string {
	return "/registry/remove?" + url.Values{"kind": {kind}, "name": {name}, "target": {target}}.Encode()
}

// withdrawnState says how a cell reads an entry registry.json or the signed
// manifest withdraws, empty when neither does.
func withdrawnState(v registry.View, kind, name string) string {
	if reason := v.Copy.Index.IsWithdrawn(kind, name); reason != "" {
		return "withdrawn: " + reason
	}
	if v.Manifest.IsWithdrawn(kind, name) {
		return "withdrawn"
	}
	return ""
}

// offNote says what monbooru does with an installed entry the manifest it
// takes withdraws: reason is the one its install state gives the entry, off
// whether the manifest held withdraws it and monbooru says signed.
func offNote(reason string, off bool) string {
	switch {
	case reason == contract.ReasonWithdrawn:
		return "; monbooru turned it off"
	case off:
		return "; monbooru turns it off"
	}
	return ""
}

// unsignedState says why an entry monbooru's own lists lack is not offered
// from the manifest held.
func unsignedState(v registry.View, kind, name string) string {
	if v.OutOfDate(kind, name) {
		return errOutOfDate.Error()
	}
	return "not yet signed by the registry"
}

var errOutOfDate = errors.New("the registry's signed list is out of date")

// rowNames are the copy's entries of kind and those withdrawn, which stay
// listed where they are installed even once the copy drops their file.
func rowNames[T any](entries map[string]T, v registry.View, kind string) []string {
	names := slices.Collect(maps.Keys(entries))
	add := func(name string) {
		if _, ok := entries[name]; !ok && !slices.Contains(names, name) && registry.ValidName(kind, name) {
			names = append(names, name)
		}
	}
	for _, w := range v.Copy.Index.Withdrawn {
		if w.Kind == kind {
			add(w.Name)
		}
	}
	for _, w := range v.Manifest.Withdrawn {
		if w.Kind == kind {
			add(w.Name)
		}
	}
	return names
}

// themeTargets are the apps a theme installs into: monbooru only while
// installs into it are offered and no banner says why they cannot go there.
func (s *Server) themeTargets(banner string) []string {
	if s.cfg.Current().Registry.Install && banner == "" {
		return []string{targetMonloader, targetMonbooru}
	}
	return []string{targetMonloader}
}

func (s *Server) themeRows(v registry.View, st monbooru.InstallState, banner string) []installRow {
	local, _ := webui.ListThemes(builtinThemes, s.themesDir())
	active := s.themes.ActiveIn(local).Name
	var rows []installRow
	for _, name := range rowNames(v.Copy.Themes, v, registry.KindThemes) {
		t := v.Copy.Themes[name]
		gone := withdrawnState(v, registry.KindThemes, name)
		kept := false
		row := installRow{registryRow: registryRow{Name: name, Description: t.Description, By: t.By, Pick: slices.Contains(v.Copy.Index.Picks.Themes, name), Link: registry.HTTPSLink(t.Source)}}
		row.Up, row.Down, row.Stars, row.VoteURL = vote(v, registry.KindThemes, name)
		row.Preview = t.CSS != ""
		want := cssSum([]byte(t.CSS))
		for _, target := range s.themeTargets(banner) {
			c := appCell{Target: target}
			use := func() {
				if target == targetMonbooru {
					c.Open, c.OpenLabel = s.monbooruSettings(nil, "themes"), "use ↗"
				} else {
					c.Use = "/settings/theme?" + url.Values{"theme": {name}}.Encode()
				}
			}
			disable := func() {
				if target == targetMonbooru {
					c.Open, c.OpenLabel = s.monbooruSettings(nil, "themes"), "disable ↗"
				} else {
					c.Disable = "/settings/theme"
				}
			}
			have, inUse, builtin := "", false, false
			var edited []string
			switch target {
			case targetMonloader:
				builtin = slices.ContainsFunc(builtinThemes, func(b webui.Theme) bool { return b.Name == name })
				if data, err := os.ReadFile(filepath.Join(s.themesDir(), name, "theme.css")); err == nil {
					have = cssSum(data)
					edited = webui.ThemeEdited(filepath.Join(s.themesDir(), name))
				}
				inUse = active == name
			case targetMonbooru:
				if i := slices.IndexFunc(st.Themes, func(x contract.InstallTheme) bool { return x.Name == name }); i >= 0 {
					have, inUse, builtin, edited = st.Themes[i].SHA256, st.Themes[i].Active, st.Themes[i].Builtin, st.Themes[i].Edited
				}
			}
			switch {
			case gone != "":
				if have == "" || builtin {
					break
				}
				kept = true
				c.State, c.Warn = gone, true
				if inUse {
					c.State += ", in use"
				} else {
					c.Remove, c.RemoveConfirm = removeAction(registry.KindThemes, name, target), "Remove theme "+name+" from "+target+"?"
				}
			case s.jobCell(&c, registry.KindThemes, name):
			case builtin && inUse:
				c.State = "in use"
				disable()
			case builtin:
				c.State = "built in"
				use()
			case t.Link:
				c.State = "link"
			case have == "":
				c.Action, c.ActionLabel = installAction(registry.KindThemes, name, target, "install")
			case inUse:
				c.State = "in use"
				disable()
				if have != want {
					c.updateTheme(name, target, edited)
				}
			default:
				c.State = "installed"
				use()
				if have != want {
					c.updateTheme(name, target, edited)
				}
				c.Remove, c.RemoveConfirm = removeAction(registry.KindThemes, name, target), "Remove theme "+name+" from "+target+"?"
			}
			row.Cells = append(row.Cells, c)
		}
		if gone != "" && !kept {
			continue
		}
		rows = append(rows, row)
	}
	return rows
}

// updateTheme offers the update, which replaces the folder whole: it asks
// first when the folder holds files its install did not write as they are.
func (c *appCell) updateTheme(name, target string, edited []string) {
	c.Action, c.ActionLabel = installAction(registry.KindThemes, name, target, "update")
	if len(edited) > 0 {
		c.Confirm = "Update theme " + name + " in " + target + "?"
		c.ConfirmNote = "Its folder is replaced whole. These files were not installed from the registry as they are, and are lost: " + strings.Join(edited, ", ") + "."
	}
}

// sendBundle passes the signed manifest before an install, when one held
// lists the entry; a monbooru without the route installs from its lists.
func (s *Server) sendBundle(ctx context.Context, b manifest.Bundle, held bool) error {
	if !held {
		return nil
	}
	if err := s.client.PutManifest(ctx, b); err != nil && !errors.Is(err, monbooru.ErrNoManifest) {
		return err
	}
	return nil
}

// passManifest sends the paired monbooru a newer signed manifest with no
// files, so it turns off what the manifest withdraws; a refusal is only
// logged, and a monbooru without the route is left alone.
func (s *Server) passManifest(signed manifest.Signed) {
	if !s.hasPairedToken(contract.AppMonbooru) {
		return
	}
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	switch err := s.client.PutManifest(ctx, manifest.Bundle{Signed: signed, Files: map[string][]byte{}}); {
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
func (s *Server) PassManifestAtStart(ctx context.Context) {
	v := s.reg.View()
	if v.Signed.Manifest == nil || v.Stale || !s.hasPairedToken(contract.AppMonbooru) {
		return
	}
	wait := offerRetryMin
	for {
		askCtx, cancel := context.WithTimeout(ctx, 10*time.Second)
		st, err := s.client.Install(askCtx)
		cancel()
		var unreached *url.Error
		switch {
		case err == nil && st.Signed:
			s.passManifest(v.Signed)
			return
		case !errors.As(err, &unreached):
			return
		}
		logx.Debugf("registry: monbooru not reached yet: %v", err)
		if !sleepCtx(ctx, wait) {
			return
		}
		wait = min(wait*2, offerRetryMax)
	}
}

const manifestEvery, manifestTick = 24 * time.Hour, time.Hour

// CheckManifestDaily asks for the signed manifest once a day while monbooru
// holds a plugin installed from the registry, so a withdrawal reaches it.
func (s *Server) CheckManifestDaily(ctx context.Context) {
	for {
		s.checkManifest(ctx)
		if !sleepCtx(ctx, manifestTick) {
			return
		}
	}
}

func (s *Server) checkManifest(ctx context.Context) {
	if !s.cfg.Current().Registry.CheckDaily || !s.hasPairedToken(contract.AppMonbooru) || !s.reg.ManifestDue(manifestEvery) {
		return
	}
	askCtx, cancel := context.WithTimeout(ctx, 30*time.Second)
	defer cancel()
	st, err := s.client.Install(askCtx)
	if err != nil || !st.Signed || !slices.ContainsFunc(st.Plugins, func(p contract.InstallPlugin) bool { return p.SHA256 != "" }) {
		return
	}
	s.reg.RefreshManifest(askCtx)
}

func catalogEntry(w monbooru.InstallWorker, name string) (worker.CatalogEntry, bool) {
	i := slices.IndexFunc(w.Catalog, func(e worker.CatalogEntry) bool { return e.Name == name })
	if i < 0 {
		return worker.CatalogEntry{}, false
	}
	return w.Catalog[i], true
}

func (s *Server) taggerRows(v registry.View, st monbooru.InstallState, banner string) []installRow {
	var rows []installRow
	for _, name := range rowNames(v.Copy.Taggers, v, registry.KindTaggers) {
		t := v.Copy.Taggers[name]
		gone := withdrawnState(v, registry.KindTaggers, name)
		if gone != "" && banner != "" {
			continue
		}
		row := installRow{registryRow: registryRow{Name: name, Description: t.Description, By: t.By, Pick: slices.Contains(v.Copy.Index.Picks.Taggers, name)}}
		for _, f := range t.Files {
			row.Size += f.Size
		}
		row.Up, row.Down, row.Stars, row.VoteURL = vote(v, registry.KindTaggers, name)
		if banner == "" {
			var signed *worker.CatalogEntry
			bundle, held := v.Bundle(registry.KindTaggers, name)
			var vouched map[string][]byte
			if held && st.Signed {
				e := t.Entry(name)
				signed, vouched = &e, bundle.Files
			}
			unsigned := ""
			if st.Signed && !held {
				unsigned = unsignedState(v, registry.KindTaggers, name)
			}
			kept := false
			off := st.Signed && v.Manifest.IsWithdrawn(registry.KindTaggers, name)
			for _, w := range st.Workers {
				c := s.taggerCell(w, name, signed, vouched, unsigned, gone, off)
				kept = kept || c.State != ""
				row.Cells = append(row.Cells, c)
			}
			if gone != "" && !kept {
				continue
			}
		}
		rows = append(rows, row)
	}
	return rows
}

// registryChanged says whether the worker runs the tagger with other registry
// files than the copy's, files by registry path; a worker that does not
// report them shows no change.
func registryChanged(e worker.CatalogEntry, name string, files map[string][]byte) bool {
	if len(e.Registry) == 0 {
		return false
	}
	for p, data := range files {
		h := sha256.Sum256(data)
		if e.Registry[strings.TrimPrefix(p, registry.KindTaggers+"/"+name+"/")] != hex.EncodeToString(h[:]) {
			return true
		}
	}
	return false
}

// oldWorker says whether the worker takes no model file: its list gives none
// a sha256. An asleep worker's list is the one it gave when last up, and it
// may have been updated since: the install wakes it, and monbooru then refuses
// one that is still old.
func oldWorker(w monbooru.InstallWorker) bool {
	return w.State != contract.WorkerAsleep && len(w.Catalog) > 0 && !slices.ContainsFunc(w.Catalog, func(e worker.CatalogEntry) bool {
		return slices.ContainsFunc(e.Files, func(f worker.CatalogFile) bool { return f.SHA256 != "" })
	})
}

// taggerCell reads the worker's list, else signed: the registry's entry when
// monbooru takes what the manifest lists, unsigned saying why when the
// manifest held does not vouch for it, vouched the copy's files it vouches
// for. A withdrawn tagger, gone, shows only where it is installed, off when
// monbooru turns it off.
func (s *Server) taggerCell(w monbooru.InstallWorker, name string, signed *worker.CatalogEntry, vouched map[string][]byte, unsigned, gone string, off bool) appCell {
	c := appCell{Target: w.Name}
	old := oldWorker(w)
	i := slices.IndexFunc(w.Models, func(m contract.InstallModel) bool { return m.Name == name })
	if gone != "" {
		if i >= 0 {
			c.State, c.Warn = gone+offNote(w.Models[i].Reason, off), true
			if !old {
				c.Remove, c.RemoveConfirm = removeAction(registry.KindTaggers, name, w.Name), "Remove "+name+" from "+w.Name+"? Once no worker holds it, its thresholds and galleries go too."
			}
		}
		return c
	}
	if s.jobCell(&c, registry.KindTaggers, name) {
		return c
	}
	entry, listed := catalogEntry(w, name)
	if signed != nil && (!listed || w.State == contract.WorkerAsleep) {
		entry, listed = *signed, true
	}
	switch {
	case i >= 0 && w.Models[i].State == contract.InstallInstalled:
		if c.State == "" {
			c.State = "installed"
			if w.Models[i].Enabled {
				c.State = "installed, enabled"
			} else if c.Open = s.monbooruSettings(nil, "tagger-config-summary-"+name); c.Open != "" {
				c.OpenLabel = "turn on ↗"
			}
		}
		e, ok := catalogEntry(w, name)
		if e.Legacy {
			c.State += " · legacy"
			c.StateTitle = c.State + ": runs on monworker's legacy copy of its files, which a later monworker drops. Its update moves it to the registry's files."
		}
		switch {
		case !ok || vouched == nil || !registryChanged(e, name, vouched) && len(e.Differs) == 0 && !e.Legacy:
		case w.State == contract.WorkerOffline || w.State == contract.WorkerPaused || !w.Writable && w.State != contract.WorkerAsleep:
		case signed.Gated && len(missingFiles(e, *signed)) > 0 && s.cfg.Current().Registry.HFToken == "":
			c.State, c.Options = c.State+"; its update needs a Hugging Face token", true
		default:
			c.Action, c.ActionLabel = installAction(registry.KindTaggers, name, w.Name, "update")
			if w.State == contract.WorkerAsleep {
				c.Confirm, c.ConfirmNote = "Update "+name+" on "+w.Name+"?", w.Name+" is started for the update and billed while it runs."
			}
		}
		if !old {
			c.Remove, c.RemoveConfirm = removeAction(registry.KindTaggers, name, w.Name), "Remove "+name+" from "+w.Name+"? Once no worker holds it, its thresholds and galleries go too."
			if w.Models[i].Enabled {
				c.RemoveConfirm = "Remove " + name + " from " + w.Name + "? If no other worker has it, monbooru turns it off and its thresholds and galleries go too."
			}
		}
		return c
	case old || listed && slices.ContainsFunc(entry.Files, func(f worker.CatalogFile) bool { return f.SHA256 == "" }):
		c.State = "needs monworker v1.1.0"
		return c
	case !listed && unsigned != "":
		c.State = unsigned
		return c
	case !listed:
		c.State = "not in this worker's list"
		return c
	case w.State == contract.WorkerOffline:
		c.State, c.Warn = "offline", true
		return c
	case w.State == contract.WorkerPaused:
		c.State = "paused"
		return c
	case !w.Writable && w.State != contract.WorkerAsleep:
		c.State, c.Warn = "read-only", true
		return c
	}
	if entry.Gated && s.cfg.Current().Registry.HFToken == "" {
		c.State, c.Options = "needs a Hugging Face token", true
		return c
	}
	var size int64
	for _, f := range entry.Files {
		size += f.Size
	}
	if w.FreeBytes != nil && *w.FreeBytes < size+freeMargin {
		c.State, c.Warn = "no space", true
		return c
	}
	label := "install"
	if i >= 0 {
		c.State, c.Warn = w.Models[i].State, true
		if w.Models[i].Reason != "" {
			c.State += " " + w.Models[i].Reason
		}
	}
	if j, ok := s.jobFor(registry.KindTaggers, name, w.Name); ok && j.State == registry.JobFailed {
		label = "retry"
	}
	c.Action, c.ActionLabel = installAction(registry.KindTaggers, name, w.Name, label)
	if w.State == contract.WorkerAsleep {
		c.Confirm, c.ConfirmNote = "Install "+name+" on "+w.Name+"?", w.Name+" is started for the install and billed while it runs."
	}
	return c
}

func (s *Server) installPost(w http.ResponseWriter, r *http.Request) {
	kind, name, target := r.FormValue("kind"), r.FormValue("name"), r.FormValue("target")
	if !s.installsInto(kind) {
		http.NotFound(w, r)
		return
	}
	v := s.reg.View()
	if withdrawnState(v, kind, name) != "" {
		http.NotFound(w, r)
		return
	}
	var run func(context.Context, registry.Report) error
	switch kind {
	case registry.KindThemes:
		t, ok := v.Copy.Themes[name]
		if !ok || t.Link || !slices.Contains(s.themeTargets(""), target) {
			http.NotFound(w, r)
			return
		}
		run = func(ctx context.Context, report registry.Report) error {
			return s.installTheme(ctx, name, t, target, report)
		}
	case registry.KindPlugins:
		if _, ok := v.Copy.Plugins[name]; !ok || target != targetMonbooru {
			http.NotFound(w, r)
			return
		}
		if to := r.FormValue("worker"); to != "" {
			if st, banner := s.installState(r.Context(), kind); banner == "" {
				for _, m := range s.pluginModels(v, st, name) {
					if slices.ContainsFunc(m.free, func(w monbooru.InstallWorker) bool { return w.Name == to }) {
						s.queueModel(name, m.Name, to)
					}
				}
			}
		}
		run = func(ctx context.Context, report registry.Report) error { return s.installPlugin(ctx, name, report) }
	case registry.KindTaggers:
		if _, ok := v.Copy.Taggers[name]; !ok {
			http.NotFound(w, r)
			return
		}
		run = func(ctx context.Context, report registry.Report) error {
			return s.installTagger(ctx, name, target, report)
		}
	default:
		http.NotFound(w, r)
		return
	}
	if r.FormValue("update") != "" {
		s.transfers.AddUpdate(kind, name, target, run)
	} else {
		s.transfers.Add(kind, name, target, run)
	}
	http.Redirect(w, r, s.registryPlace(r, kind).URL(), http.StatusSeeOther)
}

func themeFiles(t registry.Theme) map[string][]byte {
	files := map[string][]byte{"theme.css": []byte(t.CSS)}
	for f, data := range t.Rest {
		files[f] = data
	}
	return files
}

func (s *Server) installTheme(ctx context.Context, name string, t registry.Theme, target string, report registry.Report) error {
	if err := webui.CheckTheme(t.CSS); err != nil {
		return err
	}
	files := themeFiles(t)
	if target == targetMonloader {
		report("writing", 50)
		return writeFolder(s.themesDir(), name, files)
	}
	var buf bytes.Buffer
	tw := tar.NewWriter(&buf)
	for _, f := range slices.Sorted(func(yield func(string) bool) {
		for f := range files {
			if !yield(f) {
				return
			}
		}
	}) {
		if err := tw.WriteHeader(&tar.Header{Typeflag: tar.TypeReg, Name: f, Mode: 0o644, Size: int64(len(files[f]))}); err != nil {
			return err
		}
		if _, err := tw.Write(files[f]); err != nil {
			return err
		}
	}
	if err := tw.Close(); err != nil {
		return err
	}
	report("sending", 50)
	return s.client.PutTheme(ctx, name, buf.Bytes())
}

// installTagger fetches the files the worker lists for the model, sends each
// to monbooru, then asks it to check the model; one installed is updated.
func (s *Server) installTagger(ctx context.Context, name, workerName string, report registry.Report) error {
	st, banner := s.installState(ctx, registry.KindTaggers)
	if banner != "" {
		return errors.New(banner)
	}
	i := slices.IndexFunc(st.Workers, func(w monbooru.InstallWorker) bool { return w.Name == workerName })
	if i < 0 {
		return fmt.Errorf("monbooru has no worker %s", workerName)
	}
	v := s.reg.View()
	if v.Manifest.IsWithdrawn(registry.KindTaggers, name) {
		return fmt.Errorf("%s: %w", name, manifest.ErrWithdrawn)
	}
	bundle, held := v.Bundle(registry.KindTaggers, name)
	if slices.ContainsFunc(st.Workers[i].Models, func(m contract.InstallModel) bool {
		return m.Name == name && m.State == contract.InstallInstalled
	}) {
		return s.updateTagger(ctx, v, st, st.Workers[i], name, bundle, held, report)
	}
	entry, ok := catalogEntry(st.Workers[i], name)
	t, inCopy := v.Copy.Taggers[name]
	migrate := ok && held && st.Signed && inCopy
	if (!ok || st.Workers[i].State == contract.WorkerAsleep || migrate) && held && st.Signed && inCopy {
		entry, ok = t.Entry(name), true
	}
	if !ok && st.Signed && v.OutOfDate(registry.KindTaggers, name) {
		return errOutOfDate
	}
	if !ok {
		return fmt.Errorf("%s does not list %s", workerName, name)
	}
	if err := s.canFetch(entry.Gated, entry.Files); err != nil {
		return err
	}
	if err := s.sendBundle(ctx, bundle, held); err != nil {
		return err
	}
	files := entry.Files
	if migrate {
		var err error
		if files, err = s.lackedFiles(ctx, st.Workers[i], name, entry, report); err != nil {
			return err
		}
	}
	if err := s.sendModelFiles(ctx, st.Workers[i], name, entry.Gated, files, report); err != nil {
		return err
	}
	logx.Infof("registry: installed %s on %s", name, workerName)
	return nil
}

// lackedFiles hands a worker that lists the tagger, as a folder it holds,
// the registry's files of it, then names the files of entry the folder
// lacks or holds with other bytes: all of them when it names none but says
// the folder still misses files, as it does for one that holds none.
func (s *Server) lackedFiles(ctx context.Context, w monbooru.InstallWorker, name string, entry worker.CatalogEntry, report registry.Report) ([]worker.CatalogFile, error) {
	if w.State == contract.WorkerAsleep {
		report("waking "+w.Name, 0)
	}
	report("sending the registry files", 0)
	if err := s.client.UpdateRegistry(ctx, w.Name, name); err != nil {
		return nil, err
	}
	st, banner := s.installState(ctx, registry.KindTaggers)
	if banner != "" {
		return nil, errors.New(banner)
	}
	i := slices.IndexFunc(st.Workers, func(x monbooru.InstallWorker) bool { return x.Name == w.Name })
	if i < 0 {
		return nil, fmt.Errorf("monbooru has no worker %s", w.Name)
	}
	running, _ := catalogEntry(st.Workers[i], name)
	if missing := missingFiles(running, entry); len(missing) > 0 || running.Command == "" {
		return missing, nil
	}
	return entry.Files, nil
}

// updateTagger brings an installed tagger to the copy's registry files:
// monbooru sends the worker the bundle it is given, then the model files
// the new model.json lists that the worker does not hold go as an install's.
func (s *Server) updateTagger(ctx context.Context, v registry.View, st monbooru.InstallState, w monbooru.InstallWorker, name string, bundle manifest.Bundle, held bool, report registry.Report) error {
	t, inCopy := v.Copy.Taggers[name]
	if !inCopy || !held || !st.Signed {
		if st.Signed && v.OutOfDate(registry.KindTaggers, name) {
			return errOutOfDate
		}
		return fmt.Errorf("%s on %s has no update the registry signed", name, w.Name)
	}
	running, _ := catalogEntry(w, name)
	if !registryChanged(running, name, bundle.Files) && len(running.Differs) == 0 && !running.Legacy {
		return nil
	}
	entry := t.Entry(name)
	missing := missingFiles(running, entry)
	if err := s.canFetch(entry.Gated, missing); err != nil {
		return err
	}
	if err := s.client.PutManifest(ctx, bundle); err != nil {
		return err
	}
	// The worker runs the files it holds with the new registry files from the
	// moment it has them, so what replaces them is here first.
	for k := range missing {
		if _, err := s.fetchModelFile(ctx, entry.Gated, missing, k, report); err != nil {
			return err
		}
	}
	if w.State == contract.WorkerAsleep {
		report("waking "+w.Name, 0)
	}
	report("sending the registry files", 0)
	if err := s.client.UpdateRegistry(ctx, w.Name, name); err != nil {
		return err
	}
	if err := s.sendModelFiles(ctx, w, name, entry.Gated, missing, report); err != nil {
		return err
	}
	logx.Infof("registry: updated %s on %s", name, w.Name)
	return nil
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

// canFetch refuses files the work folder has no room for, or that are not
// Hugging Face files, and a gated model's while no token is set.
func (s *Server) canFetch(gated bool, files []worker.CatalogFile) error {
	if len(files) > 0 && gated && s.cfg.Current().Registry.HFToken == "" {
		return errors.New("it needs a Hugging Face token: set one in the options")
	}
	var size int64
	for _, f := range files {
		size += f.Size
	}
	if _, free, err := desktop.DiskUsage(s.workRoot); err == nil && int64(free) < size+freeMargin {
		return fmt.Errorf("the work folder has %d MiB free, %d MiB are needed", free>>20, (size+freeMargin)>>20)
	}
	for _, f := range files {
		if !registry.ModelFileURL(f.URL) {
			return fmt.Errorf("%s: %s is not a Hugging Face file", f.Filename, f.URL)
		}
	}
	return nil
}

// fetchModelFile downloads files[k], or finds it in the work folder.
func (s *Server) fetchModelFile(ctx context.Context, gated bool, files []worker.CatalogFile, k int, report registry.Report) (string, error) {
	d := registry.Download{Dir: s.downloadDir(), Client: s.fetches}
	if gated {
		d.Token = s.cfg.Current().Registry.HFToken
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

// sendModelFiles fetches each file and sends it to the worker, then asks
// monbooru to check the model.
func (s *Server) sendModelFiles(ctx context.Context, w monbooru.InstallWorker, name string, gated bool, files []worker.CatalogFile, report registry.Report) error {
	for k, f := range files {
		path, err := s.fetchModelFile(ctx, gated, files, k, report)
		if err != nil {
			return err
		}
		if w.State == contract.WorkerAsleep {
			report("waking "+w.Name, 0)
		}
		file, err := os.Open(path)
		if err != nil {
			return err
		}
		step := fmt.Sprintf("sending %s (%d/%d)", f.Filename, k+1, len(files))
		report(step, 0)
		err = s.client.PutModelFile(ctx, w.Name, name, f.Filename, f.Size, &sendProgress{r: file, size: f.Size, report: func(pct int) { report(step, pct) }})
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
	report(stepChecking, 95)
	ok, reason, err := s.client.CheckModel(ctx, w.Name, name)
	if err != nil {
		return err
	}
	if !ok {
		return errors.New(reason)
	}
	return nil
}

func (s *Server) removePost(w http.ResponseWriter, r *http.Request) {
	kind, name, target := r.FormValue("kind"), r.FormValue("name"), r.FormValue("target")
	view := kind
	if kind == jobModel {
		view = registry.KindPlugins
	}
	if !s.installsInto(view) {
		http.NotFound(w, r)
		return
	}
	ctx, cancel := context.WithTimeout(r.Context(), 30*time.Second)
	defer cancel()
	var err error
	kept := ""
	switch {
	case kind == registry.KindThemes && target == targetMonloader:
		if err = s.themes.Remove(name); err != nil {
			err = fmt.Errorf("could not remove %s: %w", name, err)
		}
	case kind == registry.KindThemes && target == targetMonbooru && s.cfg.Current().Registry.Install:
		err = s.client.RemoveTheme(ctx, name)
	case kind == registry.KindTaggers:
		err = s.client.RemoveModel(ctx, target, name)
	case kind == jobModel:
		err = s.client.RemoveModel(ctx, target, name)
	case kind == registry.KindPlugins && target == targetMonbooru:
		if st, banner := s.installState(ctx, kind); banner == "" {
			kept = keptModels(s.pluginModels(s.reg.View(), st, name))
		}
		err = s.client.RemovePlugin(ctx, name)
	default:
		http.NotFound(w, r)
		return
	}
	if err != nil {
		s.registryFlash(w, r, "err", err.Error())
		return
	}
	if kind == registry.KindPlugins && s.reg.View().Copy.Plugins[name].Format == registry.PluginFormat {
		msg := strings.TrimSpace("Removed "+name+". "+kept) + " Its tags, data and settings are still in monbooru:"
		if s.monbooruWebBase() == "" {
			s.registryFlash(w, r, "ok", msg+" Settings, Plugins.")
			return
		}
		s.registryFlashTo(w, r, "ok", msg, registry.KindPlugins)
		return
	}
	s.registryFlash(w, r, "ok", strings.TrimSpace("Removed "+name+" from "+target+". "+kept))
}

func (s *Server) disablePost(w http.ResponseWriter, r *http.Request) {
	name := r.FormValue("name")
	if !s.installsInto(registry.KindPlugins) || !registry.ValidName(registry.KindPlugins, name) {
		http.NotFound(w, r)
		return
	}
	ctx, cancel := context.WithTimeout(r.Context(), 30*time.Second)
	defer cancel()
	switch err := s.client.StopPlugin(ctx, name); {
	case errors.Is(err, monbooru.ErrNoStop):
		s.registryFlash(w, r, "err", "This monbooru cannot disable a plugin from here: disable it in its Settings.")
	case err != nil:
		s.registryFlash(w, r, "err", err.Error())
	default:
		s.registryFlash(w, r, "ok", "Disabled "+name+" in monbooru.")
	}
}

func (s *Server) cancelJob(w http.ResponseWriter, r *http.Request) {
	var id int
	if _, err := fmt.Sscan(r.PathValue("id"), &id); err != nil || !s.transfers.Cancel(id) {
		http.NotFound(w, r)
		return
	}
	if inPlace(r) {
		w.Header().Set("HX-Trigger", "registry-changed")
		w.WriteHeader(http.StatusNoContent)
		return
	}
	http.Redirect(w, r, s.registryPlace(r, r.FormValue("view")).URL(), http.StatusSeeOther)
}

// registryStatus is the job list the tab polls while a job runs.
func (s *Server) registryStatus(w http.ResponseWriter, r *http.Request) {
	if s.transfers.Untold() {
		w.Header().Set("HX-Trigger", "registry-changed")
	}
	if !s.transfers.Busy() {
		w.Header().Set("HX-Trigger", "registry-changed")
		w.WriteHeader(http.StatusNoContent)
		return
	}
	s.render(w, "registry_jobs", map[string]any{"Jobs": s.transfers.Jobs(), "Busy": s.transfers.Busy(), "Place": s.registryPlace(r, r.FormValue("view")), "Cells": true})
}

// writeFolder puts files in dir/name, a reader never seeing half of it.
func writeFolder(dir, name string, files map[string][]byte) error {
	return fsx.ReplaceDir(filepath.Join(dir, name), func(tmp string) error {
		for f, data := range files {
			if strings.ContainsAny(f, `/\`) {
				return fmt.Errorf("%q is not a file name", f)
			}
			if err := os.WriteFile(filepath.Join(tmp, f), data, 0o644); err != nil {
				return err
			}
		}
		return os.WriteFile(filepath.Join(tmp, webui.InstalledFile), webui.InstalledRecord(files), 0o644)
	})
}

// pluginRows are the copy's plugins against what monbooru holds and what its
// release lists: a plugin not in Go, or not built, is its repository link.
func (s *Server) pluginRows(v registry.View, st monbooru.InstallState, banner string) []installRow {
	var rows []installRow
	for _, name := range rowNames(v.Copy.Plugins, v, registry.KindPlugins) {
		p := v.Copy.Plugins[name]
		gone := withdrawnState(v, registry.KindPlugins, name)
		i := slices.IndexFunc(st.Plugins, func(x contract.InstallPlugin) bool { return x.Name == name })
		if gone != "" && (banner != "" || i < 0) {
			continue
		}
		row := installRow{registryRow: registryRow{Name: name, Description: p.Description, By: p.By, Pick: slices.Contains(v.Copy.Index.Picks.Plugins, name),
			Link: registry.HTTPSLink(cmp.Or(p.Source, p.Repo))}}
		row.Up, row.Down, row.Stars, row.VoteURL = vote(v, registry.KindPlugins, name)
		if banner != "" {
			row.Off = banner == needsInstalls && p.Format == registry.PluginFormat
			row.Models = declaredModels(p)
			rows = append(rows, row)
			continue
		}
		row.Models = s.pluginModels(v, st, name)
		if gone != "" {
			row.Models = slices.DeleteFunc(row.Models, pluginModel.missing)
		}
		c := appCell{Target: targetMonbooru}
		remove := func() {
			c.Remove, c.RemoveConfirm = removeAction(registry.KindPlugins, name, targetMonbooru), "Remove plugin "+name+" from monbooru?"
			c.RemoveNote = keptModels(row.Models)
			if p.Format == registry.PluginFormat {
				c.RemoveNote = strings.TrimSpace("Its tags, data and settings stay until you remove it in monbooru too. " + c.RemoveNote)
			}
		}
		build, held := registryBuild(v, st, name)
		_, signed := v.Bundle(registry.KindPlugins, name)
		switch {
		case gone != "":
			c.State, c.Warn = gone, true
			if up := st.Plugins[i].State; pluginUp(up) {
				c.State += ", " + up
				c.StateLink = s.monbooruSettings(nil, registry.KindPlugins)
				c.Disable = "/registry/disable?" + url.Values{"name": {name}}.Encode()
			} else {
				remove()
			}
			c.State += offNote(st.Plugins[i].Reason, st.Signed && v.Manifest.IsWithdrawn(registry.KindPlugins, name))
		case s.jobCell(&c, registry.KindPlugins, name):
		case i >= 0:
			failed := c.State
			c.State, c.Warn = st.Plugins[i].State, false
			enable := s.monbooruSettings(url.Values{"enable": {name}}, "plugins")
			switch c.State {
			case contract.InstallWaiting:
				c.State, c.StateLink = "waiting for approval", enable
			case contract.InstallAsksMore:
				c.State, c.StateLink = "asks for more", enable
				if why := st.Plugins[i].Reason; why != "" {
					c.State += ": " + why
				}
			case contract.InstallFailing:
				c.State, c.Warn = "failing "+st.Plugins[i].Reason, true
			case contract.InstallInstalled, contract.InstallStopped:
				c.State = "installed · stopped"
				if enable != "" {
					c.Open, c.OpenLabel = enable, "enable ↗"
				}
			case contract.InstallRunning, contract.InstallStarting:
				c.State, c.Disable = contract.InstallRunning, "/registry/disable?"+url.Values{"name": {name}}.Encode()
			}
			if !pluginUp(st.Plugins[i].State) {
				remove()
			}
			switch have := st.Plugins[i]; {
			case !held || have.SHA256 == "" || have.SHA256 == build.SHA256:
			case pluginUp(have.State) && p.Format != registry.PluginFormat:
				c.State += " · update waits"
			case tooOld(p, st):
				c.State += "; its update needs monbooru " + p.Monbooru
			default:
				c.Action, c.ActionLabel = installAction(registry.KindPlugins, name, targetMonbooru, "update")
				c.confirmPlugin("Update", name, p, row.Models)
				if pluginUp(have.State) {
					c.ConfirmNote = "monbooru stops it for the update and starts it again.\n" + c.ConfirmNote
				}
				if failed != "" {
					c.State, c.Warn = failed, true
				}
			}
		case !p.Installable():
			c.Link = row.Link
			if c.Link == "" {
				c.State = "-"
			}
		case tooOld(p, st):
			c.State, row.Off = "needs monbooru "+p.Monbooru, true
		case !st.Signed:
			c.State = "needs a newer monbooru"
		case !signed:
			c.State = unsignedState(v, registry.KindPlugins, name)
		case !held:
			c.State = "no build for " + st.Platform
		default:
			c.Action, c.ActionLabel = installAction(registry.KindPlugins, name, targetMonbooru, "install")
			c.confirmPlugin("Install", name, p, row.Models)
		}
		for j := range row.Models {
			m := &row.Models[j]
			m.Warn = i >= 0 && m.missing()
			if gone != "" {
				m.Rows = slices.DeleteFunc(m.Rows, func(r modelRow) bool { return !r.held })
			}
			for k := range m.Rows {
				m.Rows[k].Warn = m.Rows[k].Warn || m.Warn && !m.busy
				if gone != "" || tooOld(p, st) || m.missing() && i < 0 && c.Action != "" {
					m.Rows[k].Act = nil
				}
			}
		}
		if p.Installable() && gone == "" {
			c.Source = row.Link
		}
		row.Cells = []appCell{c}
		rows = append(rows, row)
	}
	return rows
}

// registryBuild is the registry's build of a plugin for monbooru's platform,
// when monbooru takes what the manifest held lists.
func registryBuild(v registry.View, st monbooru.InstallState, name string) (contract.PluginAsset, bool) {
	a, built := v.Copy.Plugins[name].Assets[st.Platform]
	_, held := v.Bundle(registry.KindPlugins, name)
	return contract.PluginAsset(a), built && held && st.Signed
}

// pluginUp says whether monbooru runs the plugin's program, whose files it
// does not remove then.
func pluginUp(state string) bool {
	return state == contract.InstallRunning || state == contract.InstallStarting
}

// needsNote is what a contract 2 plugin's Enable asks, a line each, runs
// saying the models it runs.
func needsNote(p registry.Plugin, runs string) string {
	var may, hears []string
	for _, e := range p.Needs.Events {
		hears = append(hears, cmp.Or(plugin.EventWords[e], e))
	}
	for _, g := range plugin.Grants {
		if slices.Contains(p.Needs.Grants, g) {
			may = append(may, plugin.GrantWords[g])
		}
	}
	var models []string
	if runs != "" {
		models = []string{runs}
	}
	var b strings.Builder
	for _, l := range []struct {
		word string
		list []string
	}{{"may", may}, {"runs", models}, {"reacts to", hears}, {"shows", p.Labels}} {
		if len(l.list) > 0 {
			b.WriteString(l.word + ": " + strings.Join(l.list, "; ") + "\n")
		}
	}
	return b.String()
}

const pluginReach = "A plugin is a program: read its source and make sure you trust it before you run it."

// confirmPlugin has the cell's dialog say what a plugin asks for and what it
// adds before it is installed, and which worker gets the models it lacks.
func (c *appCell) confirmPlugin(verb, name string, p registry.Plugin, models []pluginModel) {
	if p.Format == registry.PluginFormat {
		c.Confirm, c.ConfirmNote = verb+" "+name+"?", pluginReach+"\n"+needsNote(p, runsText(models, takers(models)))
		c.askWorkers(models)
		c.Warning = cannotRun(name, models)
		return
	}
	asks := "nothing"
	if n := len(p.Asks); n > 0 {
		asks = p.Asks[n-1]
		if n > 1 {
			asks = strings.Join(p.Asks[:n-1], ", ") + " and " + asks
		}
	}
	c.Confirm, c.ConfirmNote = name+" asks for "+asks+".", pluginReach
	if adds := strings.TrimSuffix(strings.TrimSpace(p.Adds), "."); adds != "" {
		c.Confirm += " It adds " + adds + "."
	}
}

// installPlugin fetches the registry's build of the plugin the signed
// manifest lists, and sends it; monbooru checks it against the same list. One installed from an
// archive is only updated to another build the registry signed.
func (s *Server) installPlugin(ctx context.Context, name string, report registry.Report) error {
	st, banner := s.installState(ctx, registry.KindPlugins)
	if banner != "" {
		return errors.New(banner)
	}
	v := s.reg.View()
	if v.Manifest.IsWithdrawn(registry.KindPlugins, name) {
		return fmt.Errorf("%s: %w", name, manifest.ErrWithdrawn)
	}
	if p := v.Copy.Plugins[name]; tooOld(p, st) {
		return fmt.Errorf("%s needs monbooru %s", name, p.Monbooru)
	}
	bundle, held := v.Bundle(registry.KindPlugins, name)
	a, ok := registryBuild(v, st, name)
	if i := slices.IndexFunc(st.Plugins, func(x contract.InstallPlugin) bool { return x.Name == name }); i >= 0 {
		switch have := st.Plugins[i]; {
		case pluginUp(have.State) && v.Copy.Plugins[name].Format != registry.PluginFormat:
			return fmt.Errorf("%s is %s: stop it first", name, have.State)
		case have.SHA256 == "":
		case ok && a.SHA256 == have.SHA256:
			return nil
		case !ok && v.OutOfDate(registry.KindPlugins, name):
			return errOutOfDate
		case !ok:
			return fmt.Errorf("%s has no update the registry signed", name)
		}
	}
	if !ok && st.Signed && v.OutOfDate(registry.KindPlugins, name) {
		return errOutOfDate
	}
	if !ok {
		return fmt.Errorf("%s has no build the registry signed", name)
	}
	if !registry.PluginAssetURL(a.URL, s.registryWeb(), registry.DefaultHome) {
		return fmt.Errorf("%s is not a release download of the registry", a.URL)
	}
	if _, free, err := desktop.DiskUsage(s.workRoot); err == nil && int64(free) < a.Size+freeMargin {
		return fmt.Errorf("the work folder has %d MiB free, %d MiB are needed", free>>20, (a.Size+freeMargin)>>20)
	}
	if err := s.sendBundle(ctx, bundle, held); err != nil {
		return err
	}
	if held && st.Signed {
		s.passToHolders(ctx, v.Copy.Plugins[name], st, bundle.Files)
	}
	path, err := registry.Download{Dir: s.downloadDir(), Client: s.fetches}.Fetch(ctx, a.URL, a.Size, a.SHA256, report)
	if err != nil {
		return err
	}
	f, err := os.Open(path)
	if err != nil {
		return err
	}
	defer func() { _ = f.Close() }()
	report("sending", 0)
	return s.client.PutPlugin(ctx, name, a.Size, &sendProgress{r: f, size: a.Size, report: func(pct int) { report("sending", pct) }})
}

// sendProgress reports how much of a file monbooru has read.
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

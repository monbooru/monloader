package web

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"maps"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"time"

	"github.com/monbooru/moncore/theme"
	"github.com/monbooru/monloader/internal/installer"
	"github.com/monbooru/monloader/internal/monbooru"
	"github.com/monbooru/monloader/internal/registry"
	"github.com/monbooru/monloader/internal/sets"
	"github.com/monbooru/monwire/install"
	"github.com/monbooru/monwire/plugin"
)

const (
	targetMonloader = "monloader"
	targetMonbooru  = "monbooru"
)

const installsOff = "Installs into monbooru are turned off in the options."

type appCell struct {
	// Target is empty when the line stands for every one of them.
	Target string
	State  string
	// Why is the reason of State, under the description.
	Why string
	// Dim is a state that says nothing is there yet.
	Dim, Warn   bool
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
	Open, OpenLabel string
	Disable         string
	// Use makes an installed theme the one monloader shows.
	Use string
	// Workers are those that can take the models an install brings: its dialog
	// names the one there is, or asks which.
	Workers []install.Worker
}

func (c appCell) Acts() bool {
	return c.Link != "" || c.Options || c.Action != "" || c.Remove != "" || c.Open != "" || c.Disable != "" || c.Use != ""
}

func (c appCell) same(o appCell) bool {
	return c.State == o.State && c.Why == o.Why && c.Warn == o.Warn && c.Options == o.Options
}

// oneLine is a single cell for all when each says the same and none has an
// action of its own.
func oneLine(cells []appCell) []appCell {
	for _, c := range cells {
		own := c
		own.Options = false
		if own.Acts() || c.JobID > 0 || c.State == "" || !c.same(cells[0]) {
			return cells
		}
	}
	if len(cells) < 2 {
		return cells
	}
	one := cells[0]
	one.Target = ""
	return []appCell{one}
}

func (c *appCell) because(why string) {
	if why != "" && c.Why != "" {
		c.Why += "; "
	}
	c.Why += why
}

// withdrawn reads what withdrawnState says.
func (c *appCell) withdrawn(gone string) {
	c.State, c.Why, _ = strings.Cut(gone, ": ")
	c.Warn = true
}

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
	if strings.HasPrefix(c.ActionLabel, "Update") {
		return "Update"
	}
	return "Install"
}

type installRow struct {
	registryRow
	Cells  []appCell
	Models []pluginModel
	// Off greys an entry this monbooru is too old for.
	Off bool
	// Preview says a theme holds the sheet its preview is drawn from.
	Preview bool
}

// placeLine is where an entry, or a model it runs, stands in one place.
type placeLine struct {
	appCell
	// Of is what the line acts on, Dialog the id of what its action asks.
	Of, Dialog string
}

// Lines are the row's places, those of a plugin's models after its own, named
// where it runs several.
func (r installRow) Lines() []placeLine {
	var out []placeLine
	add := func(c appCell, of, dialog string) {
		if c.State != "" || c.Acts() {
			out = append(out, placeLine{c, of, dialog})
		}
	}
	for _, c := range r.Cells {
		add(c, r.Name, "reg-install-"+r.Name)
	}
	for _, m := range r.Models {
		for _, row := range m.Rows {
			c := row.appCell
			switch {
			case len(r.Models) > 1:
				c.StateTitle = cmp.Or(c.StateTitle, c.State) + ": " + m.Name
				c.State += ": " + m.Name
				if c.Why != "" {
					c.Why = m.Name + ": " + c.Why
				}
			case c.State == "installed":
				c.State = "model installed"
			case c.State == "not installed":
				c.State = "no model"
			}
			add(c, m.Name, "")
		}
	}
	return out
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

func jobState(j registry.Job) string {
	switch {
	case j.State == registry.JobQueued:
		return "queued"
	case j.Step == installer.StepChecking:
		return installer.StepChecking + "..."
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
		c.State, c.JobID, c.Dim = jobState(j), j.ID, true
	case registry.JobFailed:
		c.State, c.Why, c.Warn = "failed", j.Reason, true
		return false
	default:
		return false
	}
	c.Action = ""
	return true
}

func installAction(kind, name, target, label string) (string, string) {
	q := url.Values{"kind": {kind}, "name": {name}, "target": {target}}
	if label == "Update" {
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
	case reason == install.ReasonWithdrawn:
		return "monbooru turned it off"
	case off:
		return "monbooru turns it off"
	}
	return ""
}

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
	if s.Conf.Current().Registry.Install && banner == "" {
		return []string{targetMonloader, targetMonbooru}
	}
	return []string{targetMonloader}
}

func (s *Server) themeRows(v registry.View, st install.View, banner string) []installRow {
	local, _ := theme.List(s.Themes.Builtin, s.ThemesDir())
	active := s.Themes.ActiveIn(local).Name
	var rows []installRow
	for _, name := range rowNames(v.Copy.Themes, v, registry.KindThemes) {
		t := v.Copy.Themes[name]
		gone := withdrawnState(v, registry.KindThemes, name)
		kept := false
		row := installRow{registryRow: registryRow{Name: name, Description: t.Description, By: t.By, Pick: slices.Contains(v.Copy.Index.Picks.Themes, name),
			Link: registry.HTTPSLink(t.Source)}}
		if _, listed := v.Copy.Themes[name]; listed && row.Link == "" {
			row.Link = registry.EntryPage(s.registryWeb(), registry.KindThemes, name)
		}
		row.Up, row.Down, row.Stars, row.VoteURL = vote(v, registry.KindThemes, name)
		row.Preview = t.CSS != ""
		want := sets.Hash([]byte(t.CSS))
		for _, target := range s.themeTargets(banner) {
			c := appCell{Target: target}
			use := func() {
				if target == targetMonbooru {
					c.Open, c.OpenLabel = s.monbooruSettings(nil, "themes"), "Use ↗"
				} else {
					c.Use = "/settings/theme?" + url.Values{"theme": {name}}.Encode()
				}
			}
			disable := func() {
				if target == targetMonbooru {
					c.Open, c.OpenLabel = s.monbooruSettings(nil, "themes"), "Disable ↗"
				} else {
					c.Disable = "/settings/theme"
				}
			}
			have, inUse, builtin := "", false, false
			var edited []string
			switch target {
			case targetMonloader:
				builtin = slices.ContainsFunc(s.Themes.Builtin, func(b theme.Theme) bool { return b.Name == name })
				if data, err := os.ReadFile(filepath.Join(s.ThemesDir(), name, "theme.css")); err == nil {
					have = sets.Hash(data)
					edited = theme.Edited(filepath.Join(s.ThemesDir(), name))
				}
				inUse = active == name
			case targetMonbooru:
				if i := slices.IndexFunc(st.Themes, func(x install.Theme) bool { return x.Name == name }); i >= 0 {
					have, inUse, builtin, edited = st.Themes[i].SHA256, st.Themes[i].Active, st.Themes[i].Builtin, st.Themes[i].Edited
				}
			}
			switch {
			case gone != "":
				if have == "" || builtin {
					break
				}
				kept = true
				c.withdrawn(gone)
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
				c.Action, c.ActionLabel = installAction(registry.KindThemes, name, target, "Install")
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
		row.Cells = oneLine(row.Cells)
		rows = append(rows, row)
	}
	return rows
}

// updateTheme offers the update, which replaces the folder whole: it asks
// first when the folder holds files its install did not write as they are.
func (c *appCell) updateTheme(name, target string, edited []string) {
	c.Action, c.ActionLabel = installAction(registry.KindThemes, name, target, "Update")
	if len(edited) > 0 {
		c.Confirm = "Update theme " + name + " in " + target + "?"
		c.ConfirmNote = "Its folder is replaced whole. These files were not installed from the registry as they are, and are lost: " + strings.Join(edited, ", ") + "."
	}
}

func (s *Server) taggerRows(v registry.View, st install.View, banner string) []installRow {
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
		if _, listed := v.Copy.Taggers[name]; listed {
			row.Link = registry.EntryPage(s.registryWeb(), registry.KindTaggers, name)
		}
		row.Up, row.Down, row.Stars, row.VoteURL = vote(v, registry.KindTaggers, name)
		if banner == "" {
			unsigned := ""
			if _, held := v.Bundle(registry.KindTaggers, name); st.Signed && !held {
				unsigned = installer.UnsignedWhy(v, registry.KindTaggers, name)
			}
			kept := false
			off := st.Signed && v.Manifest.IsWithdrawn(registry.KindTaggers, name)
			for _, w := range st.Workers {
				c := s.taggerCell(w, name, s.Installs.TaggerOn(v, st, w, name), unsigned, gone, off)
				kept = kept || c.State != ""
				row.Cells = append(row.Cells, c)
			}
			if gone != "" && !kept {
				continue
			}
			row.Cells = oneLine(row.Cells)
		}
		rows = append(rows, row)
	}
	return rows
}

// taggerCell says where the tagger stands on the worker; unsigned says why the
// manifest does not vouch for it. A withdrawn tagger, gone, shows only where it
// is installed.
func (s *Server) taggerCell(w install.Worker, name string, on installer.TaggerStand, unsigned, gone string, off bool) appCell {
	c := appCell{Target: w.Name}
	old := installer.OldWorker(w)
	i := slices.IndexFunc(w.Models, func(m install.Model) bool { return m.Name == name })
	if gone != "" {
		if i >= 0 {
			c.withdrawn(gone)
			c.because(offNote(w.Models[i].Reason, off))
			if !old {
				c.Remove, c.RemoveConfirm = removeAction(registry.KindTaggers, name, w.Name), "Remove "+name+" from "+w.Name+"? Once no worker holds it, its thresholds and galleries go too."
			}
		}
		return c
	}
	if s.jobCell(&c, registry.KindTaggers, name) {
		return c
	}
	if on.Installed {
		if c.State == "" {
			c.State = "installed"
			if w.Models[i].Enabled {
				c.State = "enabled"
			} else if c.Open = s.monbooruSettings(nil, "tagger-config-summary-"+name); c.Open != "" {
				c.OpenLabel = "Turn on ↗"
			}
		}
		if on.Running.Legacy {
			c.State += " · legacy"
			c.StateTitle = c.State + ": runs on monworker's legacy copy of its files, which a later monworker drops. Its update moves it to the registry's files."
		}
		switch on.Stand {
		case installer.NeedsToken:
			c.because("its update needs a Hugging Face token")
			c.Options = true
		case installer.Ready:
			c.Action, c.ActionLabel = installAction(registry.KindTaggers, name, w.Name, "Update")
			if w.State == install.WorkerAsleep {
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
	}
	c.Dim = true
	switch on.Stand {
	case installer.OldMonworker:
		c.State = "needs monworker v1.1.0"
		return c
	case installer.Unsigned:
		c.State = cmp.Or(unsigned, "not in this worker's list")
		return c
	case installer.Offline:
		c.State = "offline"
		return c
	case installer.Paused:
		c.State = "paused"
		return c
	case installer.ReadOnly:
		c.State, c.Warn = "read-only", true
		return c
	case installer.NeedsToken:
		c.State, c.StateTitle, c.Options = "needs a token", "needs a Hugging Face token", true
		return c
	case installer.NoSpace:
		c.State, c.Warn = "no space", true
		return c
	}
	label := "Install"
	if i >= 0 {
		c.State, c.Why, c.Warn = string(w.Models[i].State), w.Models[i].Reason, true
	}
	if j, ok := s.jobFor(registry.KindTaggers, name, w.Name); ok && j.State == registry.JobFailed {
		label = "Retry"
	}
	c.Action, c.ActionLabel = installAction(registry.KindTaggers, name, w.Name, label)
	if w.State == install.WorkerAsleep {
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
			dir := ""
			if target == targetMonloader {
				dir = s.ThemesDir()
			}
			return s.Installs.Theme(ctx, name, t, dir, report)
		}
	case registry.KindPlugins:
		if _, ok := v.Copy.Plugins[name]; !ok || target != targetMonbooru {
			http.NotFound(w, r)
			return
		}
		if to := r.FormValue("worker"); to != "" {
			if st, banner := s.Installs.State(r.Context(), kind); banner == "" {
				for _, m := range s.pluginModels(v, st, name) {
					if slices.ContainsFunc(m.free, func(w install.Worker) bool { return w.Name == to }) {
						s.queueModel(name, m.Name, to)
					}
				}
			}
		}
		run = func(ctx context.Context, report registry.Report) error { return s.Installs.Plugin(ctx, name, report) }
	case registry.KindTaggers:
		if _, ok := v.Copy.Taggers[name]; !ok {
			http.NotFound(w, r)
			return
		}
		run = func(ctx context.Context, report registry.Report) error {
			return s.Installs.Tagger(ctx, name, target, report)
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
		if err = s.Themes.Remove(name); err != nil {
			err = fmt.Errorf("could not remove %s: %w", name, err)
		}
	case kind == registry.KindThemes && target == targetMonbooru && s.Conf.Current().Registry.Install:
		err = s.client.RemoveTheme(ctx, name)
	case kind == registry.KindTaggers || kind == jobModel:
		err = s.client.RemoveModel(ctx, target, name)
	case kind == registry.KindPlugins && target == targetMonbooru:
		if st, banner := s.Installs.State(ctx, kind); banner == "" {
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
			s.registryFlash(w, r, "ok", msg+" Settings > Plugins and themes.")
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

func (s *Server) registryStatus(w http.ResponseWriter, r *http.Request) {
	if s.transfers.Untold() {
		w.Header().Set("HX-Trigger", "registry-changed")
	}
	if !s.transfers.Busy() {
		w.Header().Set("HX-Trigger", "registry-changed")
		w.WriteHeader(http.StatusNoContent)
		return
	}
	s.RenderTemplate(w, "registry_jobs", map[string]any{"Jobs": s.transfers.Jobs(), "Busy": s.transfers.Busy(), "Place": s.registryPlace(r, r.FormValue("view")), "Cells": true})
}

// pluginRows are the copy's plugins against what monbooru holds and what its
// release lists: a plugin not in Go, or not built, is its repository link.
func (s *Server) pluginRows(v registry.View, st install.View, banner string) []installRow {
	var rows []installRow
	for _, name := range rowNames(v.Copy.Plugins, v, registry.KindPlugins) {
		p := v.Copy.Plugins[name]
		gone := withdrawnState(v, registry.KindPlugins, name)
		i := slices.IndexFunc(st.Plugins, func(x install.Plugin) bool { return x.Name == name })
		if gone != "" && (banner != "" || i < 0) {
			continue
		}
		row := installRow{registryRow: registryRow{Name: name, Description: p.Description, By: p.By, Pick: slices.Contains(v.Copy.Index.Picks.Plugins, name),
			Link: registry.HTTPSLink(cmp.Or(p.Source, p.Repo))}}
		row.Up, row.Down, row.Stars, row.VoteURL = vote(v, registry.KindPlugins, name)
		if banner != "" {
			row.Off = banner == installer.NeedsInstalls && p.Format == registry.PluginFormat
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
		on := installer.PluginOn(v, st, name)
		switch {
		case gone != "":
			c.withdrawn(gone)
			if up := st.Plugins[i].State; installer.PluginUp(up) {
				c.State += ", " + string(up)
				if c.Open = s.monbooruSettings(nil, registry.KindPlugins); c.Open != "" {
					c.OpenLabel = "Settings ↗"
				}
				c.Disable = "/registry/disable?" + url.Values{"name": {name}}.Encode()
			} else {
				remove()
			}
			c.because(offNote(st.Plugins[i].Reason, st.Signed && v.Manifest.IsWithdrawn(registry.KindPlugins, name)))
		case s.jobCell(&c, registry.KindPlugins, name):
		case i >= 0:
			failed := c
			c.Why, c.Warn = "", false
			enable := func() {
				if c.Open = s.monbooruSettings(url.Values{"enable": {name}}, "plugins"); c.Open != "" {
					c.OpenLabel = "Enable ↗"
				}
			}
			switch c.State = string(st.Plugins[i].State); st.Plugins[i].State {
			case install.Waiting:
				c.State = "waiting for approval"
				enable()
			case install.AsksMore:
				c.State, c.Why = "asks for more", st.Plugins[i].Reason
				enable()
			case install.Failing:
				c.State, c.Why, c.Warn = "failing", st.Plugins[i].Reason, true
			case install.Installed, install.Stopped:
				c.State, c.StateTitle = "stopped", "installed, not enabled in monbooru"
				enable()
			case install.Running, install.Starting:
				c.State, c.Disable = string(install.Running), "/registry/disable?"+url.Values{"name": {name}}.Encode()
			}
			if !installer.PluginUp(st.Plugins[i].State) {
				remove()
			}
			switch {
			case on.Archive:
			case on.Stand == installer.MustStop:
				c.State += " · update waits"
			case on.Stand == installer.NeedsMonbooru:
				c.because("its update needs monbooru " + p.Monbooru)
			case on.Stand == installer.Ready:
				c.Action, c.ActionLabel = installAction(registry.KindPlugins, name, targetMonbooru, "Update")
				c.confirmPlugin("Update", name, p, row.Models)
				if installer.PluginUp(st.Plugins[i].State) {
					c.ConfirmNote = "monbooru stops it for the update and starts it again.\n" + c.ConfirmNote
				}
				if failed.State != "" {
					c.State, c.StateTitle, c.Why, c.Warn = failed.State, "", failed.Why, true
				}
			}
		case on.Stand == installer.ByHand:
			c.Link = row.Link
			if c.Link == "" {
				c.State = "-"
			}
		case on.Stand == installer.NeedsMonbooru:
			c.State, row.Off = "needs monbooru "+p.Monbooru, true
		case on.Stand == installer.OldMonbooru:
			c.State = "needs a newer monbooru"
		case on.Stand == installer.Unsigned:
			c.State = installer.UnsignedWhy(v, registry.KindPlugins, name)
		case on.Stand == installer.NoBuild:
			c.State = "no build for " + st.Platform
		default:
			c.Action, c.ActionLabel = installAction(registry.KindPlugins, name, targetMonbooru, "Install")
			c.confirmPlugin("Install", name, p, row.Models)
		}
		c.Dim = c.Dim || i < 0
		for j := range row.Models {
			m := &row.Models[j]
			m.Warn = i >= 0 && m.missing()
			if gone != "" {
				m.Rows = slices.DeleteFunc(m.Rows, func(r modelRow) bool { return !r.held })
			}
			for k := range m.Rows {
				m.Rows[k].Warn = m.Rows[k].Warn || m.Warn && !m.busy
				if gone != "" || installer.TooOld(p, st) || m.missing() && i < 0 && c.Action != "" {
					m.Rows[k].Action = ""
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

// needsNote is what a contract 2 plugin's Enable asks, a line each, runs
// saying the models it runs.
func needsNote(p registry.Plugin, runs string) string {
	var may, hears []string
	for _, e := range p.Needs.Events {
		hears = append(hears, cmp.Or(plugin.Monbooru.EventWords[e], e))
	}
	for _, g := range plugin.Grants {
		if slices.Contains(p.Needs.Grants, g) {
			may = append(may, plugin.Monbooru.GrantWords[g])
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
	c.Confirm, c.ConfirmNote = name+" asks for "+cmp.Or(joinAnd(p.Asks), "nothing")+".", pluginReach
	if adds := strings.TrimSuffix(strings.TrimSpace(p.Adds), "."); adds != "" {
		c.Confirm += " It adds " + adds + "."
	}
}

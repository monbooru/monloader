package web

import (
	"cmp"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"path"
	"slices"
	"strings"

	"github.com/monbooru/monloader/internal/monbooru"
	"github.com/monbooru/monloader/internal/registry"
	"github.com/monbooru/monloader/internal/shared/contract"
	"github.com/monbooru/monloader/internal/shared/logx"
	"github.com/monbooru/monloader/internal/shared/manifest"
	"github.com/monbooru/monloader/internal/shared/webui"
	"github.com/monbooru/monloader/internal/shared/worker"
)

// jobModel is the kind of a job that sends a worker a model a plugin
// declares.
const jobModel = "model"

// pluginModel is a model a plugin declares, as monbooru's workers hold it.
type pluginModel struct {
	Name  string
	Size  int64
	State string
	Warn  bool
	JobID int

	entry worker.CatalogEntry
	// token is a gated model that waits for a Hugging Face token.
	token bool
	// on are the workers that hold it, stale those of them it has to be sent
	// to again, wakes those of stale that start for it, free the ones that
	// could take it while none holds it.
	on, stale, wakes []string
	free             []monbooru.InstallWorker
}

func (m pluginModel) missing() bool { return len(m.on) == 0 }

// declaredModels are the models of a plugin's file, their size and nothing
// of the workers.
func declaredModels(p registry.Plugin) []pluginModel {
	var out []pluginModel
	for _, d := range p.Models {
		m := pluginModel{Name: d.Name, entry: d.ModelFile().Entry(d.Name)}
		for _, f := range d.Files {
			m.Size += f.Size
		}
		out = append(out, m)
	}
	return out
}

// refusesModel says why the worker cannot be sent size bytes of a model now,
// empty when it can.
func refusesModel(w monbooru.InstallWorker, size int64) string {
	switch {
	case w.State == contract.WorkerOffline:
		return "is offline"
	case w.State == contract.WorkerPaused:
		return "is paused"
	case oldWorker(w):
		return "needs monworker v1.1.0"
	case !w.Writable && w.State != contract.WorkerAsleep:
		return "is read-only"
	case w.FreeBytes != nil && *w.FreeBytes < size+freeMargin:
		return "has no space"
	}
	return ""
}

// otherModel says whether the worker lists or holds the model with other
// files, or as another kind or scale, than declared.
func otherModel(running, declared worker.CatalogEntry) bool {
	return running.Kind != declared.Kind || running.Scale != declared.Scale || len(running.Files) != len(declared.Files) || len(missingFiles(running, declared)) > 0
}

// carries says whether the worker took each of files, by registry path, for
// the model.
func carries(running worker.CatalogEntry, files map[string][]byte) bool {
	for p, data := range files {
		sum := sha256.Sum256(data)
		if running.Registry[path.Base(p)] != hex.EncodeToString(sum[:]) {
			return false
		}
	}
	return true
}

// holdsModel says whether the worker has the model ready to run.
func holdsModel(w monbooru.InstallWorker, declared worker.CatalogEntry) bool {
	return slices.ContainsFunc(w.Models, func(m contract.InstallModel) bool {
		return m.Name == declared.Name && m.Kind == declared.Kind && m.State == contract.InstallInstalled
	})
}

// passToHolders gives a plugin's file, which monbooru has, to the workers that
// run one of its models without it: they keep the model in their list once
// another plugin that declares it is withdrawn. A model the file changes waits
// for its own update, and so does one on a worker that would have to start.
func (s *Server) passToHolders(ctx context.Context, plugin registry.Plugin, st monbooru.InstallState, files map[string][]byte) {
	for _, w := range st.Workers {
		if w.State != contract.WorkerOnline {
			continue
		}
		for _, m := range declaredModels(plugin) {
			running, listed := catalogEntry(w, m.Name)
			if !holdsModel(w, m.entry) || listed && (len(running.Registry) == 0 || otherModel(running, m.entry) || carries(running, files)) {
				continue
			}
			if err := s.client.UpdateRegistry(ctx, w.Name, m.Name); err != nil {
				logx.Warnf("registry: passing the file that declares %s to %s: %v", m.Name, w.Name, err)
			}
			break
		}
	}
}

func (s *Server) pluginModels(v registry.View, st monbooru.InstallState, name string) []pluginModel {
	models := declaredModels(v.Copy.Plugins[name])
	taggers := map[string]string{}
	for _, w := range st.Workers {
		taggers[w.Name] = taggerNamed(w, models)
	}
	for i := range models {
		s.placeModel(&models[i], v, st, name, taggers)
	}
	return models
}

// taggerNamed is the first of a plugin's models whose name a tagger has on
// the worker, which then refuses the plugin's file whole.
func taggerNamed(w monbooru.InstallWorker, models []pluginModel) string {
	for _, m := range models {
		if slices.ContainsFunc(w.Models, func(x contract.InstallModel) bool { return x.Name == m.Name && x.Kind != m.entry.Kind }) {
			return m.Name
		}
		if e, ok := catalogEntry(w, m.Name); ok && cmp.Or(e.Kind, worker.KindTagger) != m.entry.Kind {
			return m.Name
		}
	}
	return ""
}

// placeModel reads where m is, taggers naming by worker the model whose name
// a tagger has there.
func (s *Server) placeModel(m *pluginModel, v registry.View, st monbooru.InstallState, plugin string, taggers map[string]string) {
	why := ""
	if _, held := v.Bundle(registry.KindPlugins, plugin); !held || !st.Signed {
		why = unsignedState(v, registry.KindPlugins, plugin)
	} else if m.entry.Gated && s.cfg.Current().Registry.HFToken == "" {
		why, m.token = "it needs a Hugging Face token", true
	}
	var on, trouble, failed, refused, named []string
	changed := "changed in the registry"
	for _, w := range st.Workers {
		j, _ := s.jobFor(jobModel, m.Name, w.Name)
		if j.State == registry.JobQueued || j.State == registry.JobRunning {
			m.State, m.JobID = jobState(j), j.ID
		}
		no, away := refusesModel(w, m.Size), w.State == contract.WorkerOffline || w.State == contract.WorkerPaused
		if tagger := taggers[w.Name]; no == "" && tagger != "" {
			no = "has a tagger named " + tagger
			named = append(named, w.Name+" "+no)
		}
		i := slices.IndexFunc(w.Models, func(x contract.InstallModel) bool { return x.Name == m.Name && x.Kind == m.entry.Kind })
		if i >= 0 && w.Models[i].State == contract.InstallInstalled {
			m.on = append(m.on, w.Name)
			on = append(on, w.Name)
			if away {
				on[len(on)-1] += " (" + w.State + ")"
			}
			running, listed := catalogEntry(w, m.Name)
			if !listed {
				changed = "the plugin it came with was withdrawn"
			}
			if no == "" && why == "" && (!listed || len(running.Registry) > 0 && otherModel(running, m.entry)) {
				m.stale = append(m.stale, w.Name)
				if w.State == contract.WorkerAsleep {
					m.wakes = append(m.wakes, w.Name)
				}
			}
		} else if no == "" {
			m.free = append(m.free, w)
		} else {
			refused = append(refused, w.Name+" "+no)
		}
		switch {
		case away:
		case j.State == registry.JobFailed && !slices.Contains(m.on, w.Name):
			failed = append(failed, "failed on "+w.Name+": "+j.Reason)
		case j.State == registry.JobFailed && slices.Contains(m.stale, w.Name):
			trouble = append(trouble, "failed on "+w.Name+": "+j.Reason)
		case i >= 0 && w.Models[i].State != contract.InstallInstalled:
			trouble = append(trouble, strings.TrimSuffix(w.Models[i].State+" on "+w.Name+": "+w.Models[i].Reason, ": "))
		}
	}
	if len(m.on) > 0 || why != "" || m.JobID != 0 {
		m.free = nil
	}
	m.token = m.token && m.missing()
	if m.missing() {
		trouble = append(trouble, failed...)
	}
	switch {
	case m.JobID != 0:
		return
	case len(m.on) > 0:
		m.State = "on " + strings.Join(on, ", ")
		if len(m.stale) > 0 && len(trouble) == 0 {
			m.State += "; " + changed
		}
	case len(m.free) > 0:
		m.State = strings.Join(append([]string{"on no worker"}, named...), "; ")
	case len(st.Workers) == 0:
		m.State = "on no worker: monbooru has none"
	case why != "":
		m.State = "on no worker: " + why
	default:
		m.State = "on no worker: " + strings.Join(refused, ", ")
	}
	if len(trouble) > 0 {
		m.State, m.Warn = m.State+"; "+strings.Join(trouble, "; "), true
		if len(m.on) == 0 {
			m.State = strings.Join(trouble, "; ")
		}
	}
}

// takers are the workers one of the missing models could go to.
func takers(models []pluginModel) []monbooru.InstallWorker {
	var out []monbooru.InstallWorker
	for _, m := range models {
		for _, w := range m.free {
			if !slices.ContainsFunc(out, func(o monbooru.InstallWorker) bool { return o.Name == w.Name }) {
				out = append(out, w)
			}
		}
	}
	return out
}

func (c *appCell) noteBilled(workerName string) {
	if note := workerName + " is started for it and billed while it runs."; !strings.HasSuffix(c.ConfirmNote, note) {
		c.ConfirmNote = strings.TrimSpace(c.ConfirmNote + "\n" + note)
	}
}

// askWorkers has the cell's dialog ask which worker gets the models that are
// missing, or name it when there is one.
func (c *appCell) askWorkers(models []pluginModel) {
	var names []string
	for _, m := range models {
		if len(m.free) > 0 {
			names = append(names, m.Name)
		}
	}
	c.Workers, c.Sends = takers(models), strings.Join(names, ", ")
	if len(c.Workers) == 1 && c.Workers[0].State == contract.WorkerAsleep {
		c.noteBilled(c.Workers[0].Name)
	}
}

// modelsCell is the action on what a plugin's models lack: sent to a worker
// when none holds them, again where the registry changed them.
func modelsCell(plugin string, models []pluginModel) *appCell {
	var lacking, stale, wakes []string
	var size int64
	var to []string
	for _, m := range models {
		switch {
		case m.JobID != 0:
			return nil
		case len(m.free) > 0:
			lacking = append(lacking, m.Name)
		case len(m.stale) > 0:
			stale = append(stale, m.Name)
			for _, w := range m.stale {
				if !slices.Contains(to, w) {
					to = append(to, w)
				}
			}
			for _, w := range m.wakes {
				if !slices.Contains(wakes, w) {
					wakes = append(wakes, w)
				}
			}
		default:
			continue
		}
		size += m.Size
	}
	names := append(slices.Clone(lacking), stale...)
	if len(names) == 0 {
		return nil
	}
	c := &appCell{Action: "/registry/models?" + url.Values{"plugin": {plugin}}.Encode(), ActionLabel: "install its model"}
	c.ConfirmNote = webui.HumanBytes(size) + ", fetched from Hugging Face."
	if len(lacking) == 0 {
		c.ActionLabel = "update its model"
		c.Confirm = "Update " + strings.Join(names, ", ") + " on " + strings.Join(to, ", ") + "?"
	} else {
		c.askWorkers(models)
		c.Confirm = "Install " + strings.Join(names, ", ") + "?"
		if len(c.Workers) == 1 {
			c.Confirm = "Install " + strings.Join(names, ", ") + " on " + c.Workers[0].Name + "?"
		}
	}
	for _, w := range wakes {
		c.noteBilled(w)
	}
	if len(names) > 1 {
		c.ActionLabel += "s"
	}
	return c
}

// runsText is the models of a plugin in its install dialog: how large each
// is, and where it is or goes.
func runsText(models []pluginModel, to []monbooru.InstallWorker) string {
	var out []string
	for _, m := range models {
		text := m.Name + " (" + webui.HumanBytes(m.Size) + ")"
		switch {
		case m.JobID != 0:
		case len(m.free) == 0:
			text += ", " + m.State
		case len(to) == 1:
			text += ", sent to " + to[0].Name
		}
		out = append(out, text)
	}
	return strings.Join(out, "; ")
}

// keptModels says which of the plugin's models stay on the workers once it
// is removed, and where they are removed.
func keptModels(models []pluginModel) string {
	var out []string
	for _, m := range models {
		if len(m.on) > 0 {
			out = append(out, m.Name+" stays on "+strings.Join(m.on, ", ")+".")
		}
	}
	if it := map[bool]string{true: "it", false: "them"}[len(out) == 1]; len(out) > 0 {
		out = append(out, "To remove "+it+" too, see the worker's row on monbooru's Settings -> Auto-Tagger.")
	}
	return strings.Join(out, " ")
}

// queueModels adds a job for each model no worker holds that the worker to
// could take, and with stale for each copy the registry changed.
func (s *Server) queueModels(plugin string, models []pluginModel, to string, stale bool) (queued bool) {
	for _, m := range models {
		var targets []string
		if slices.ContainsFunc(m.free, func(w monbooru.InstallWorker) bool { return w.Name == to }) {
			targets = []string{to}
		} else if stale {
			targets = m.stale
		}
		for _, w := range targets {
			s.transfers.Add(jobModel, m.Name, w, func(ctx context.Context, report registry.Report) error {
				return s.sendPluginModel(ctx, plugin, m.Name, w, report)
			})
			queued = true
		}
	}
	return queued
}

// modelsPost sends what the plugin's models lack, the missing ones to the
// worker chosen.
func (s *Server) modelsPost(w http.ResponseWriter, r *http.Request) {
	name := r.FormValue("plugin")
	v := s.reg.View()
	if _, ok := v.Copy.Plugins[name]; !ok || !slices.Contains(s.registryViews(), registry.KindPlugins) || withdrawnState(v, registry.KindPlugins, name) != "" {
		http.NotFound(w, r)
		return
	}
	st, banner := s.installState(r.Context(), registry.KindPlugins)
	if banner == "" && !s.queueModels(name, s.pluginModels(v, st, name), r.FormValue("worker"), true) {
		banner = "Nothing to send: the workers changed since this page was drawn."
	}
	if banner != "" {
		s.registryFlash(w, r, "err", banner)
		return
	}
	http.Redirect(w, r, "/registry?view="+registry.KindPlugins, http.StatusSeeOther)
}

// sendPluginModel puts a model the plugin declares on the worker, or brings
// the copy there to what the registry declares now: monbooru sends the worker
// the plugin's file with the signed manifest, then the model's files go.
func (s *Server) sendPluginModel(ctx context.Context, plugin, name, workerName string, report registry.Report) error {
	st, banner := s.installState(ctx, registry.KindPlugins)
	if banner != "" {
		return errors.New(banner)
	}
	wi := slices.IndexFunc(st.Workers, func(w monbooru.InstallWorker) bool { return w.Name == workerName })
	if wi < 0 {
		return fmt.Errorf("monbooru has no worker %s", workerName)
	}
	w := st.Workers[wi]
	v := s.reg.View()
	if v.Manifest.IsWithdrawn(registry.KindPlugins, plugin) {
		return fmt.Errorf("%s: %w", plugin, manifest.ErrWithdrawn)
	}
	models := declaredModels(v.Copy.Plugins[plugin])
	mi := slices.IndexFunc(models, func(m pluginModel) bool { return m.Name == name })
	bundle, held := v.Bundle(registry.KindPlugins, plugin)
	if mi < 0 || !held || !st.Signed {
		return errors.New(unsignedState(v, registry.KindPlugins, plugin))
	}
	entry := models[mi].entry
	files := entry.Files
	running, listed := catalogEntry(w, name)
	holds := holdsModel(w, entry)
	if listed && holds && otherModel(running, entry) {
		files = missingFiles(running, entry)
	}
	if err := s.canFetch(entry.Gated, files); err != nil {
		return err
	}
	if err := s.client.PutManifest(ctx, bundle); err != nil {
		return err
	}
	if w.State == contract.WorkerAsleep {
		report("waking "+w.Name, 0)
	}
	if (listed || holds) && !carries(running, bundle.Files) {
		report("sending the registry file", 0)
		if err := s.client.UpdateRegistry(ctx, w.Name, name); err != nil {
			return err
		}
	}
	if holds && !listed {
		// Only now does the worker say which files it lacks.
		if st, banner = s.installState(ctx, registry.KindPlugins); banner != "" {
			return errors.New(banner)
		}
		if wi = slices.IndexFunc(st.Workers, func(w monbooru.InstallWorker) bool { return w.Name == workerName }); wi < 0 {
			return fmt.Errorf("monbooru has no worker %s", workerName)
		}
		running, _ = catalogEntry(st.Workers[wi], name)
		if files = missingFiles(running, entry); len(files) == 0 {
			logx.Infof("registry: %s on %s is what %s declares", name, workerName, plugin)
			return nil
		}
	}
	if err := s.sendModelFiles(ctx, w, name, entry.Gated, files, report); err != nil {
		return err
	}
	logx.Infof("registry: installed %s, which %s runs, on %s", name, plugin, workerName)
	return nil
}

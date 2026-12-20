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
	Name     string
	Size     int64
	State    string
	Warn     bool
	JobID    int
	On       []heldOn
	Note     string
	Failure  string
	Act, Add *appCell

	entry  worker.CatalogEntry
	cannot string
	// token is a gated model that waits for a Hugging Face token.
	token bool
	// on are the workers that hold it, stale those of them it has to be sent
	// to again, wakes those of stale that start for it, free the ones that
	// could take it while none holds it, more those while one does.
	on, stale, wakes []string
	free, more       []monbooru.InstallWorker
}

type heldOn struct {
	Worker, Away                  string
	Remove, RemoveConfirm, Danger string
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
			held := heldOn{Worker: w.Name}
			if away {
				on[len(on)-1] += " (" + w.State + ")"
				held.Away = w.State
			}
			if !oldWorker(w) {
				held.Remove, held.RemoveConfirm = removeAction(jobModel, m.Name, w.Name), "Remove "+m.Name+" from "+w.Name+"?"
			}
			m.On = append(m.On, held)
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
			if j.State == registry.JobFailed && !slices.Contains(m.stale, w.Name) {
				s.transfers.Forget(jobModel, m.Name, w.Name)
			}
		} else if no == "" {
			m.more = append(m.more, w)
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
	if why != "" || m.JobID != 0 {
		m.more = nil
	}
	if m.missing() {
		m.free, m.more = m.more, nil
	}
	for j := range m.On {
		m.On[j].Danger = "Its files are deleted."
		if len(m.On) == 1 {
			m.On[j].Danger += " " + plugin + " will not run until a worker has it."
		}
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
			m.Note = changed
			m.State += "; " + changed
		}
	case len(m.free) > 0:
		m.State = strings.Join(append([]string{"on no worker"}, named...), "; ")
	case len(st.Workers) == 0:
		m.State, m.cannot = "on no worker: monbooru has none", "monbooru has no worker"
	case why != "":
		m.State, m.cannot = "on no worker: "+why, why
	default:
		m.cannot = strings.Join(refused, ", ")
		m.State = "on no worker: " + m.cannot
	}
	if len(trouble) > 0 {
		m.Failure = strings.Join(trouble, "; ")
		m.State, m.Warn = m.State+"; "+m.Failure, true
		if len(m.on) == 0 {
			m.State = m.Failure
		}
	}
}

func cannotRun(plugin string, models []pluginModel) string {
	var out []string
	for _, m := range models {
		if m.cannot != "" {
			out = append(out, m.Name+" cannot be installed now: "+m.cannot+". "+plugin+" will not run until a worker has it.")
		}
	}
	return strings.Join(out, " ")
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

func (m *pluginModel) acts(plugin string, sends bool) {
	if m.JobID != 0 {
		return
	}
	action := "/registry/models?" + url.Values{"plugin": {plugin}, "model": {m.Name}}.Encode()
	note := webui.HumanBytes(m.Size) + ", fetched from Hugging Face."
	switch {
	case len(m.free) > 0 && !sends:
		m.Act = &appCell{Action: action, ActionLabel: "install", Confirm: "Install " + m.Name + "?", ConfirmNote: note, Workers: m.free, Sends: m.Name}
		if m.Failure != "" {
			m.Act.ActionLabel = "retry"
		}
		if len(m.free) == 1 {
			m.Act.Confirm = "Install " + m.Name + " on " + m.free[0].Name + "?"
			if m.free[0].State == contract.WorkerAsleep {
				m.Act.noteBilled(m.free[0].Name)
			}
		}
	case len(m.stale) > 0:
		m.Act = &appCell{Action: action, ActionLabel: "update", Confirm: "Update " + m.Name + " on " + strings.Join(m.stale, ", ") + "?", ConfirmNote: note}
		for _, w := range m.wakes {
			m.Act.noteBilled(w)
		}
	}
	if len(m.on) > 0 && len(m.more) > 0 {
		m.Add = &appCell{Action: action, ActionLabel: "add to a worker", Confirm: "Install " + m.Name + " on a worker?",
			ConfirmNote: note + " " + strings.Join(m.on, ", ") + " has it already.", Workers: m.more, Sends: m.Name}
		if len(m.more) == 1 {
			m.Add.Confirm = "Install " + m.Name + " on " + m.more[0].Name + "?"
			if m.more[0].State == contract.WorkerAsleep {
				m.Add.noteBilled(m.more[0].Name)
			}
		}
	}
}

// runsText is the models of a plugin in its install dialog: how large each
// is, and where it is or goes.
func runsText(models []pluginModel, to []monbooru.InstallWorker) string {
	var out []string
	for _, m := range models {
		text := m.Name + " (" + webui.HumanBytes(m.Size) + ")"
		switch {
		case m.JobID != 0, m.cannot != "":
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
// could take, and with stale for each copy the registry changed and for one
// more worker to.
func (s *Server) queueModels(plugin string, models []pluginModel, to string, stale bool) (queued bool) {
	isTo := func(w monbooru.InstallWorker) bool { return w.Name == to }
	for _, m := range models {
		var targets []string
		if slices.ContainsFunc(m.free, isTo) || stale && slices.ContainsFunc(m.more, isTo) {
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

// modelsPost sends what the plugin's models lack, or the model named, the
// missing ones to the worker chosen.
func (s *Server) modelsPost(w http.ResponseWriter, r *http.Request) {
	name, model := r.FormValue("plugin"), r.FormValue("model")
	v := s.reg.View()
	if _, ok := v.Copy.Plugins[name]; !ok || !slices.Contains(s.registryViews(), registry.KindPlugins) || withdrawnState(v, registry.KindPlugins, name) != "" {
		http.NotFound(w, r)
		return
	}
	st, banner := s.installState(r.Context(), registry.KindPlugins)
	models := s.pluginModels(v, st, name)
	if model != "" {
		models = slices.DeleteFunc(models, func(m pluginModel) bool { return m.Name != model })
	}
	if banner == "" && !s.queueModels(name, models, r.FormValue("worker"), true) {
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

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
	Rows  []modelRow

	entry  worker.CatalogEntry
	cannot string
	busy   bool
	// on are the workers that hold it, free the ones that could take it while
	// none does.
	on   []string
	free []monbooru.InstallWorker
}

// modelRow is a model on one of the workers: what it is there, and what can
// be done about it or why nothing can.
type modelRow struct {
	Worker, State                 string
	Warn, Options                 bool
	JobID                         int
	Act                           *appCell
	Remove, RemoveConfirm, Danger string

	held bool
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

// placeModel reads what m is on each worker, taggers naming by worker the
// model whose name a tagger has there.
func (s *Server) placeModel(m *pluginModel, v registry.View, st monbooru.InstallState, plugin string, taggers map[string]string) {
	unsigned := ""
	if _, held := v.Bundle(registry.KindPlugins, plugin); !held || !st.Signed {
		unsigned = unsignedState(v, registry.KindPlugins, plugin)
	}
	token := m.entry.Gated && s.cfg.Current().Registry.HFToken == ""
	action := "/registry/models?" + url.Values{"plugin": {plugin}, "model": {m.Name}}.Encode()
	act := func(w monbooru.InstallWorker, label, verb string) *appCell {
		c := &appCell{Action: action, ActionLabel: label, Confirm: verb + " " + m.Name + " on " + w.Name + "?",
			ConfirmNote: webui.HumanBytes(m.Size) + ", fetched from Hugging Face.", Workers: []monbooru.InstallWorker{w}}
		if w.State == contract.WorkerAsleep {
			c.noteBilled(w.Name)
		}
		return c
	}
	var refused []string
	for _, w := range st.Workers {
		row := modelRow{Worker: w.Name}
		no := refusesModel(w, m.Size)
		away := w.State == contract.WorkerOffline || w.State == contract.WorkerPaused
		fixed := away || oldWorker(w) || !w.Writable && w.State != contract.WorkerAsleep
		if tagger := taggers[w.Name]; no == "" && tagger != "" {
			no = "has a tagger named " + tagger
		}
		why := strings.NewReplacer("is paused", "paused in monbooru", "has no space", "no space", "is ", "").Replace(no)
		i := slices.IndexFunc(w.Models, func(x contract.InstallModel) bool { return x.Name == m.Name && x.Kind == m.entry.Kind })
		row.held = i >= 0 && w.Models[i].State == contract.InstallInstalled
		j, _ := s.jobFor(jobModel, m.Name, w.Name)
		failed := j.State == registry.JobFailed
		switch {
		case row.held:
			changed := ""
			switch running, listed := catalogEntry(w, m.Name); {
			case unsigned != "":
			case !listed:
				changed = "the plugin it came with was withdrawn"
			case len(running.Registry) > 0 && otherModel(running, m.entry):
				changed = "changed in the registry"
			}
			row.State = "installed"
			switch {
			case fixed:
				row.State, row.Warn = "installed, "+why, true
			case changed == "":
			case no != "":
				row.State += "; " + changed + ", " + why
			case token:
				row.State, row.Options = row.State+"; its update needs a Hugging Face token", true
			default:
				row.State, row.Act = row.State+"; "+changed, act(w, "update", "Update")
			}
			if failed && changed == "" {
				s.transfers.Forget(jobModel, m.Name, w.Name)
			} else if failed && !away {
				row.State, row.Warn = "failed: "+j.Reason, true
			}
			if !fixed {
				row.Remove, row.RemoveConfirm = removeAction(jobModel, m.Name, w.Name), "Remove "+m.Name+" from "+w.Name+"?"
			}
			m.on = append(m.on, w.Name)
		case away:
			row.State, row.Warn = why, true
		default:
			row.State = "not installed"
			label := "install"
			if failed {
				row.State, row.Warn, label = "failed: "+j.Reason, true, "retry"
			} else if i >= 0 {
				row.State, row.Warn, label = strings.TrimSuffix(w.Models[i].State+": "+w.Models[i].Reason, ": "), true, "retry"
			}
			switch {
			case unsigned != "":
				row.State = unsigned
			case no != "" && row.Warn:
				row.State += ", " + why
			case no != "":
				row.State, row.Warn = why, true
			case token:
				row.State, row.Options = "needs a Hugging Face token", true
			default:
				row.Act = act(w, label, "Install")
				m.free = append(m.free, w)
			}
		}
		if no != "" {
			refused = append(refused, w.Name+" "+no)
		}
		if j.State == registry.JobQueued || j.State == registry.JobRunning {
			m.busy = true
			row = modelRow{Worker: w.Name, State: jobState(j), JobID: j.ID, held: row.held}
		}
		m.Rows = append(m.Rows, row)
	}
	if m.busy || !m.missing() {
		m.free = nil
	}
	for j := range m.Rows {
		m.Rows[j].Danger = "Its files are deleted."
		if len(m.on) == 1 {
			m.Rows[j].Danger += " " + plugin + " will not run until a worker has it."
		}
	}
	switch {
	case m.busy || !m.missing() || len(m.free) > 0:
	case len(st.Workers) == 0:
		m.State, m.cannot = "monbooru has no worker", "monbooru has no worker"
	case unsigned != "":
		m.cannot = unsigned
	case token:
		m.cannot = "it needs a Hugging Face token"
	default:
		m.cannot = strings.Join(refused, ", ")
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

// runsText is the models of a plugin in its install dialog: how large each
// is, and where it is or goes.
func runsText(models []pluginModel, to []monbooru.InstallWorker) string {
	var out []string
	for _, m := range models {
		text := m.Name + " (" + webui.HumanBytes(m.Size) + ")"
		switch {
		case m.busy, m.cannot != "":
		case !m.missing():
			text += ", on " + strings.Join(m.on, ", ")
		case len(to) == 1:
			text += ", sent to " + to[0].Name
		}
		out = append(out, text)
	}
	return strings.Join(out, "; ")
}

// keptModels says which of the plugin's models stay on the workers once it
// is removed.
func keptModels(models []pluginModel) string {
	var out []string
	for _, m := range models {
		if len(m.on) > 0 {
			out = append(out, m.Name+" stays on "+strings.Join(m.on, ", ")+".")
		}
	}
	return strings.Join(out, " ")
}

func (s *Server) queueModel(plugin, model, to string) {
	s.transfers.Add(jobModel, model, to, func(ctx context.Context, report registry.Report) error {
		return s.sendPluginModel(ctx, plugin, model, to, report)
	})
}

func (s *Server) modelsPost(w http.ResponseWriter, r *http.Request) {
	name, model, to := r.FormValue("plugin"), r.FormValue("model"), r.FormValue("worker")
	v := s.reg.View()
	if _, ok := v.Copy.Plugins[name]; !ok || !slices.Contains(s.registryViews(), registry.KindPlugins) || withdrawnState(v, registry.KindPlugins, name) != "" {
		http.NotFound(w, r)
		return
	}
	st, banner := s.installState(r.Context(), registry.KindPlugins)
	queued := false
	for _, m := range s.pluginModels(v, st, name) {
		if banner == "" && (model == "" || m.Name == model) && slices.ContainsFunc(m.Rows, func(row modelRow) bool { return row.Worker == to && row.Act != nil }) {
			s.queueModel(name, m.Name, to)
			queued = true
		}
	}
	if banner == "" && !queued {
		banner = "Nothing to send: the workers changed since this page was drawn."
	}
	if banner != "" {
		s.registryFlash(w, r, "err", banner)
		return
	}
	http.Redirect(w, r, s.registryPlace(r, registry.KindPlugins).URL(), http.StatusSeeOther)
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

package web

import (
	"cmp"
	"context"
	"net/http"
	"net/url"
	"slices"
	"strings"

	"github.com/monbooru/moncore/webui"
	"github.com/monbooru/monloader/internal/installer"
	"github.com/monbooru/monloader/internal/registry"
	"github.com/monbooru/monwire/install"
	"github.com/monbooru/monwire/worker"
)

// jobModel is the kind of a job that sends a worker a model a plugin
// declares.
const jobModel = "model"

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
	free []install.Worker
}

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
func refusesModel(w install.Worker, size int64) string {
	switch {
	case w.State == install.WorkerOffline:
		return "is offline"
	case w.State == install.WorkerPaused:
		return "is paused"
	case installer.OldWorker(w):
		return "needs monworker v1.1.0"
	case !w.Writable && w.State != install.WorkerAsleep:
		return "is read-only"
	case w.FreeBytes != nil && *w.FreeBytes < size+installer.FreeMargin:
		return "has no space"
	}
	return ""
}

func (s *Server) pluginModels(v registry.View, st install.View, name string) []pluginModel {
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
func taggerNamed(w install.Worker, models []pluginModel) string {
	for _, m := range models {
		if slices.ContainsFunc(w.Models, func(x install.Model) bool { return x.Name == m.Name && worker.Kind(x.Kind) != m.entry.Kind }) {
			return m.Name
		}
		if e, ok := installer.CatalogEntry(w, m.Name); ok && cmp.Or(e.Kind, worker.KindTagger) != m.entry.Kind {
			return m.Name
		}
	}
	return ""
}

// placeModel reads what m is on each worker, taggers naming by worker the
// model whose name a tagger has there.
func (s *Server) placeModel(m *pluginModel, v registry.View, st install.View, plugin string, taggers map[string]string) {
	unsigned := ""
	if _, held := v.Bundle(registry.KindPlugins, plugin); !held || !st.Signed {
		unsigned = installer.UnsignedWhy(v, registry.KindPlugins, plugin)
	}
	token := m.entry.Gated && s.Conf.Current().Registry.HFToken == ""
	action := "/registry/models?" + url.Values{"plugin": {plugin}, "model": {m.Name}}.Encode()
	act := func(w install.Worker, label, verb string) *appCell {
		c := &appCell{Action: action, ActionLabel: label, Confirm: verb + " " + m.Name + " on " + w.Name + "?",
			ConfirmNote: webui.HumanBytes(m.Size) + ", fetched from Hugging Face.", Workers: []install.Worker{w}}
		if w.State == install.WorkerAsleep {
			c.noteBilled(w.Name)
		}
		return c
	}
	var refused []string
	for _, w := range st.Workers {
		row := modelRow{Worker: w.Name}
		no := refusesModel(w, m.Size)
		away := w.State == install.WorkerOffline || w.State == install.WorkerPaused
		fixed := away || installer.OldWorker(w) || !w.Writable && w.State != install.WorkerAsleep
		if tagger := taggers[w.Name]; no == "" && tagger != "" {
			no = "has a tagger named " + tagger
		}
		why := strings.NewReplacer("is paused", "paused in monbooru", "has no space", "no space", "is ", "").Replace(no)
		i := slices.IndexFunc(w.Models, func(x install.Model) bool { return x.Name == m.Name && worker.Kind(x.Kind) == m.entry.Kind })
		row.held = i >= 0 && w.Models[i].State == install.Installed
		j, _ := s.jobFor(jobModel, m.Name, w.Name)
		failed := j.State == registry.JobFailed
		switch {
		case row.held:
			changed := ""
			switch running, listed := installer.CatalogEntry(w, m.Name); {
			case unsigned != "":
			case !listed:
				changed = "the plugin it came with was withdrawn"
			case len(running.Registry) > 0 && installer.OtherModel(running, m.entry):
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
				row.State, row.Act = row.State+"; "+changed, act(w, "Update", "Update")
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
			label := "Install"
			if failed {
				row.State, row.Warn, label = "failed: "+j.Reason, true, "Retry"
			} else if i >= 0 {
				row.State, row.Warn, label = strings.TrimSuffix(string(w.Models[i].State)+": "+w.Models[i].Reason, ": "), true, "Retry"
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

func takers(models []pluginModel) []install.Worker {
	var out []install.Worker
	for _, m := range models {
		for _, w := range m.free {
			if !slices.ContainsFunc(out, func(o install.Worker) bool { return o.Name == w.Name }) {
				out = append(out, w)
			}
		}
	}
	return out
}

func (c *appCell) noteBilled(workerName string) {
	c.ConfirmNote = strings.TrimSpace(c.ConfirmNote + "\n" + workerName + " is started for it and billed while it runs.")
}

// askWorkers has the cell's dialog ask which worker gets the models that are
// missing, or name it when there is one.
func (c *appCell) askWorkers(models []pluginModel) {
	c.Workers = takers(models)
	if len(c.Workers) == 1 && c.Workers[0].State == install.WorkerAsleep {
		c.noteBilled(c.Workers[0].Name)
	}
}

// runsText is the models of a plugin in its install dialog: how large each
// is, and where it is or goes.
func runsText(models []pluginModel, to []install.Worker) string {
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
		return s.Installs.PluginModel(ctx, plugin, model, to, report)
	})
}

func (s *Server) modelsPost(w http.ResponseWriter, r *http.Request) {
	name, model, to := r.FormValue("plugin"), r.FormValue("model"), r.FormValue("worker")
	v := s.reg.View()
	if _, ok := v.Copy.Plugins[name]; !ok || !s.installsInto(registry.KindPlugins) || withdrawnState(v, registry.KindPlugins, name) != "" {
		http.NotFound(w, r)
		return
	}
	st, banner := s.Installs.State(r.Context(), registry.KindPlugins)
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

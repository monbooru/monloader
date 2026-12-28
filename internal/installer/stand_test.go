package installer

import (
	"testing"

	"github.com/monbooru/monloader/internal/config"
	"github.com/monbooru/monloader/internal/registry"
	"github.com/monbooru/monloader/internal/sets"
	"github.com/monbooru/monwire/install"
	wireregistry "github.com/monbooru/monwire/registry"
	"github.com/monbooru/monwire/worker"
)

func viewOf(path string) registry.View {
	data := []byte("{}")
	v := registry.View{
		Signed:   wireregistry.Signed{Manifest: []byte("{}")},
		Manifest: wireregistry.Manifest{Files: map[string]string{path: sets.Hash(data)}},
	}
	v.Copy.Files = map[string][]byte{path: data}
	return v
}

func TestATaggersStandAndItsJobAgree(t *testing.T) {
	file := worker.CatalogFile{Filename: "model.onnx", Size: 10, SHA256: "aa"}
	model := worker.ModelFile{Files: []worker.CatalogFile{file}}
	signed := viewOf("taggers/wd/model.json")
	signed.Copy.Taggers = map[string]registry.Tagger{"wd": {ModelFile: model}}
	running := model.Entry("wd")
	changed := running
	changed.Registry = map[string]string{"model.json": "old"}
	unhashed := running
	unhashed.Files = []worker.CatalogFile{{Filename: "model.onnx"}}
	gated := signed
	gatedModel := model
	gatedModel.Gated = true
	gated.Copy.Taggers = map[string]registry.Tagger{"wd": {ModelFile: gatedModel}}
	stale := signed
	stale.Stale = true
	full := int64(5)

	on := func(edit func(*install.Worker), entries ...worker.CatalogEntry) install.Worker {
		w := install.Worker{Name: "local", State: install.WorkerOnline, Writable: true, Catalog: entries}
		if edit != nil {
			edit(&w)
		}
		return w
	}
	held := func(w install.Worker) install.Worker {
		w.Models = []install.Model{{Name: "wd", State: install.Installed}}
		return w
	}
	in := &Installer{Conf: config.NewProvider(&config.Config{})}
	for name, c := range map[string]struct {
		v    registry.View
		w    install.Worker
		want Stand
		err  string
	}{
		"absent":              {signed, on(nil, running), Ready, ""},
		"absent, not listed":  {signed, on(nil), Ready, ""},
		"unlisted, unsigned":  {registry.View{}, on(nil), Unsigned, "local does not list wd"},
		"unlisted, stale":     {stale, on(nil), Unsigned, "the registry's signed list is out of date"},
		"no hashes":           {signed, on(nil, unhashed), OldMonworker, "local needs monworker v1.1.0"},
		"no hashes, asleep":   {signed, on(func(w *install.Worker) { w.State = install.WorkerAsleep }, unhashed), Ready, ""},
		"offline":             {signed, on(func(w *install.Worker) { w.State = install.WorkerOffline }, running), Offline, "local is offline"},
		"paused":              {signed, on(func(w *install.Worker) { w.State = install.WorkerPaused }, running), Paused, "local is paused in monbooru"},
		"read-only":           {signed, on(func(w *install.Worker) { w.Writable = false }, running), ReadOnly, "local is read-only"},
		"full":                {signed, on(func(w *install.Worker) { w.FreeBytes = &full }, running), NoSpace, "local has no space for wd"},
		"gated":               {gated, on(nil), NeedsToken, errNeedsToken.Error()},
		"installed":           {signed, held(on(nil, running)), Current, ""},
		"installed, changed":  {signed, held(on(nil, changed)), Ready, ""},
		"changed, unsigned":   {registry.View{}, held(on(nil, changed)), Unsigned, "wd on local has no update the registry signed"},
		"changed, offline":    {signed, held(on(func(w *install.Worker) { w.State = install.WorkerOffline }, changed)), Offline, "local is offline"},
		"changed, same model": {gated, held(on(nil, changed)), Ready, ""},
	} {
		st := install.View{Signed: true}
		got := in.TaggerOn(c.v, st, c.w, "wd")
		if got.Stand != c.want {
			t.Errorf("%s: stand %d, want %d", name, got.Stand, c.want)
		}
		if err := got.refusal(c.v, st, "wd", "local"); (err == nil) != (c.err == "") || err != nil && err.Error() != c.err {
			t.Errorf("%s: the job says %v, want %q", name, err, c.err)
		}
	}
}

func TestAPluginsStandAndItsJobAgree(t *testing.T) {
	plugin := registry.Plugin{Format: registry.PluginFormat, Language: "go", Monbooru: "v2.1.0", Assets: map[string]registry.Asset{"linux/amd64": {SHA256: "new"}}}
	with := func(edit func(*registry.Plugin)) registry.View {
		v, p := viewOf("plugins/quality.json"), plugin
		if edit != nil {
			edit(&p)
		}
		v.Copy.Plugins = map[string]registry.Plugin{"quality": p}
		return v
	}
	unsigned := with(nil)
	unsigned.Signed.Manifest = nil
	is := func(sha string, state install.State) []install.Plugin {
		return []install.Plugin{{Name: "quality", SHA256: sha, State: state}}
	}
	st := install.View{Version: "v2.1.0", Platform: "linux/amd64", Signed: true}
	for name, c := range map[string]struct {
		v    registry.View
		edit func(*install.View)
		want Stand
		err  string
	}{
		"absent":            {with(nil), nil, Ready, ""},
		"by hand":           {with(func(p *registry.Plugin) { p.Language = "python" }), nil, ByHand, "quality has no build the registry signed"},
		"older monbooru":    {with(nil), func(st *install.View) { st.Version = "v2.0.0" }, NeedsMonbooru, "quality needs monbooru v2.1.0"},
		"no manifest route": {with(nil), func(st *install.View) { st.Signed = false }, OldMonbooru, "quality has no build the registry signed"},
		"not signed":        {unsigned, nil, Unsigned, "quality has no build the registry signed"},
		"no build":          {with(nil), func(st *install.View) { st.Platform = "darwin/arm64" }, NoBuild, "quality has no build the registry signed"},
		"current":           {with(nil), func(st *install.View) { st.Plugins = is("new", install.Running) }, Current, ""},
		"behind":            {with(nil), func(st *install.View) { st.Plugins = is("old", install.Running) }, Ready, ""},
		"behind, contract 1": {with(func(p *registry.Plugin) { p.Format = 1 }), func(st *install.View) { st.Plugins = is("old", install.Running) },
			MustStop, "quality is running: stop it first"},
		"behind, unsigned": {unsigned, func(st *install.View) { st.Plugins = is("old", install.Running) }, Unsigned, "quality has no update the registry signed"},
		"from an archive":  {with(nil), func(st *install.View) { st.Plugins = is("", install.Stopped) }, Ready, ""},
	} {
		st := st
		if c.edit != nil {
			c.edit(&st)
		}
		got := PluginOn(c.v, st, "quality")
		if got.Stand != c.want {
			t.Errorf("%s: stand %d, want %d", name, got.Stand, c.want)
		}
		if err := got.refusal(c.v, st, "quality"); (err == nil) != (c.err == "") || err != nil && err.Error() != c.err {
			t.Errorf("%s: the job says %v, want %q", name, err, c.err)
		}
	}
}

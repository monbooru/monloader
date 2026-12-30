package web

import (
	"bytes"
	"context"
	"fmt"
	"html"
	"net/http"
	"net/http/httptest"
	"net/url"
	"regexp"
	"slices"
	"strings"
	"testing"
	"testing/fstest"
	"time"

	"github.com/monbooru/monloader/internal/config"
	"github.com/monbooru/monloader/internal/registry"
	wireinstall "github.com/monbooru/monwire/install"
	wireregistry "github.com/monbooru/monwire/registry"
	"github.com/monbooru/monwire/worker"
)

func x4Declared(model []byte, scale int) string {
	return fmt.Sprintf(`{"name": "realesrgan-x4", "kind": "upscaler", "scale": %d, "description": "x4", "by": "someone", "files": [{"url": %q, "filename": "model.onnx", "size": %d, "sha256": %q}], "gated": false}`,
		scale, hfFile, len(model), hexSum(model))
}

func x4Entry(t *testing.T, plugin []byte) worker.CatalogEntry {
	t.Helper()
	models, err := worker.PluginModels(plugin)
	if err != nil || len(models) == 0 {
		t.Fatalf("models %v, %v", models, err)
	}
	e := models[0].ModelFile().Entry(models[0].Name)
	e.Registry = map[string]string{"upscale.json": hexSum(plugin)}
	return e
}

var taggerList = []worker.CatalogEntry{{Name: "joytag", Files: []worker.CatalogFile{{URL: hfFile, Filename: "model.onnx", Size: 5, SHA256: strings.Repeat("c", 64)}}}}

func taking(name string) wireinstall.Worker {
	return wireinstall.Worker{Name: name, State: wireinstall.WorkerOnline, Writable: true, Catalog: taggerList}
}

func holding(name string, state wireinstall.State, e worker.CatalogEntry) wireinstall.Worker {
	w := taking(name)
	w.Catalog = append(slices.Clone(w.Catalog), e)
	w.Models = []wireinstall.Model{{Name: e.Name, Kind: string(worker.KindUpscaler), State: state}}
	return w
}

func upscaleWeb(t *testing.T, lang string, plugins []wireinstall.Plugin, workers ...wireinstall.Worker) (*Server, *httptest.Server, *installMonbooru, []byte) {
	t.Helper()
	plugin := pluginFile2("upscale", lang, "v2.0.0")
	if lang != "go" {
		plugin = []byte(strings.Split(string(plugin), `, "repo"`)[0] + "}")
	}
	tree := installTree(t)
	tree["plugins/upscale.json"] = &fstest.MapFile{Data: plugin}
	fake := &installMonbooru{st: wireinstall.View{Allowed: true, Signed: true, Version: "v1.25.1", Platform: "linux_amd64", Plugins: plugins, Workers: workers}}
	srv, ts := signedWeb(t, fake, tree)
	holdManifest(t, srv, map[string][]byte{"plugins/upscale.json": plugin})
	return srv, ts, fake, plugin
}

func modelLine(row string) string {
	_, runs, ok := strings.Cut(row, `<div class="status-dim">runs `)
	if !ok {
		return ""
	}
	runs, _, _ = strings.Cut(runs, "</div>")
	out := []string{"runs", runs}
	for _, l := range linesOf(row) {
		if l.place != targetMonbooru && l.place != "" {
			out = append(out, l.place, l.html())
		}
	}
	text := regexp.MustCompile(`<[^>]*>`).ReplaceAllString(strings.Join(out, " "), " ")
	return strings.Join(strings.Fields(html.UnescapeString(text)), " ")
}

func upscaleRow(t *testing.T, ts *httptest.Server) string {
	t.Helper()
	_, body := get(t, ts, "/registry?view=plugins")
	row := cellOf(body, "upscale")
	if row == "" {
		t.Fatal("no row")
	}

	if i := strings.Index(body, `<dialog id="reg-`); i >= 0 {
		row += body[i : i+strings.Index(body[i:], "</dialog>")]
	}
	return strings.NewReplacer("&#39;", "'", "&#43;", "+").Replace(row)
}

func TestAPluginsRowSaysWhichModelItRunsAndWhereItIs(t *testing.T) {
	entry := x4Entry(t, pluginFile2("upscale", "go", "v2.0.0"))
	old := entry
	old.Files = []worker.CatalogFile{{URL: hfFile, Filename: "model.onnx", Size: 5, SHA256: strings.Repeat("d", 64)}}
	scale := entry
	scale.Scale = 2
	byHand := old
	byHand.Registry = nil
	cut := entry
	cut.Differs = []string{"model.onnx"}
	unlisted := func(w *wireinstall.Worker) { w.Catalog = taggerList }
	with := func(w wireinstall.Worker, f func(*wireinstall.Worker)) wireinstall.Worker {
		f(&w)
		return w
	}
	offline := func(w *wireinstall.Worker) { w.State = wireinstall.WorkerOffline }
	full := func(w *wireinstall.Worker) { w.FreeBytes = new(int64) }
	tagger := with(taking("box"), func(w *wireinstall.Worker) {
		w.Models = []wireinstall.Model{{Name: "realesrgan-x4", State: wireinstall.Installed}}
	})
	listsTagger := with(taking("box"), func(w *wireinstall.Worker) {
		w.Catalog = append(slices.Clone(taggerList), worker.CatalogEntry{Name: "realesrgan-x4"})
	})
	for name, c := range map[string]struct {
		workers []wireinstall.Worker
		line    string
	}{
		"none":                  {nil, " · monbooru has no worker"},
		"one that can":          {[]wireinstall.Worker{taking("box")}, " box no model Install"},
		"on one":                {[]wireinstall.Worker{taking("attic"), holding("box", wireinstall.Installed, entry)}, " attic no model Install box model installed [x]"},
		"on two":                {[]wireinstall.Worker{holding("attic", wireinstall.Installed, entry), holding("box", wireinstall.Installed, entry)}, " attic model installed [x] box model installed [x]"},
		"on one offline":        {[]wireinstall.Worker{with(holding("box", wireinstall.Installed, entry), offline)}, " box installed, offline"},
		"on one read-only":      {[]wireinstall.Worker{with(holding("box", wireinstall.Installed, entry), func(w *wireinstall.Worker) { w.Writable = false })}, " box installed, read-only"},
		"put there by hand":     {[]wireinstall.Worker{holding("box", wireinstall.Installed, byHand)}, " box model installed [x]"},
		"another file":          {[]wireinstall.Worker{holding("box", wireinstall.Installed, old)}, " box model installed Update [x]"},
		"another scale":         {[]wireinstall.Worker{holding("box", wireinstall.Installed, scale)}, " box model installed Update [x]"},
		"an update cut short":   {[]wireinstall.Worker{holding("box", wireinstall.Installed, cut)}, " box model installed Update [x]"},
		"its plugin withdrawn":  {[]wireinstall.Worker{with(holding("box", wireinstall.Installed, entry), unlisted)}, " box model installed Update [x] the plugin it came with was withdrawn"},
		"another file, offline": {[]wireinstall.Worker{with(holding("box", wireinstall.Installed, old), offline)}, " box installed, offline"},
		"another file, full":    {[]wireinstall.Worker{with(holding("box", wireinstall.Installed, old), full)}, " box model installed [x] changed in the registry, no space"},
		"a tagger's name":       {[]wireinstall.Worker{tagger, taking("attic")}, " box has a tagger named realesrgan-x4 attic no model Install"},
		"a listed tagger's":     {[]wireinstall.Worker{listsTagger}, " box has a tagger named realesrgan-x4"},
		"a tagger's and on one": {[]wireinstall.Worker{tagger, holding("attic", wireinstall.Installed, entry)}, " box has a tagger named realesrgan-x4 attic model installed [x]"},
		"failing":               {[]wireinstall.Worker{holding("box", wireinstall.Failing, entry)}, " box failing Retry"},
		"failing and full":      {[]wireinstall.Worker{with(holding("box", wireinstall.Failing, entry), full)}, " box failing no space"},
		"partly sent":           {[]wireinstall.Worker{holding("box", wireinstall.Partial, entry)}, " box partial Retry"},
		"offline":               {[]wireinstall.Worker{with(taking("box"), offline)}, " box offline"},
		"paused and on one": {[]wireinstall.Worker{with(taking("box"), func(w *wireinstall.Worker) { w.State = wireinstall.WorkerPaused }), holding("attic", wireinstall.Installed, entry)},
			" box paused in monbooru attic model installed [x]"},
		"too old": {[]wireinstall.Worker{with(taking("box"), func(w *wireinstall.Worker) {
			w.Catalog = []worker.CatalogEntry{{Name: "joytag", Files: []worker.CatalogFile{{Filename: "m"}}}}
		})}, " box needs monworker v1.1.0"},
		"read-only and full": {[]wireinstall.Worker{with(taking("attic"), func(w *wireinstall.Worker) { w.Writable = false }), with(taking("box"), full)}, " attic read-only box no space"},
	} {
		for _, lang := range []string{"go", "python"} {
			t.Run(name+" "+lang, func(t *testing.T) {
				_, ts, _, _ := upscaleWeb(t, lang, []wireinstall.Plugin{{Name: "upscale", State: wireinstall.Installed}}, c.workers...)
				if line, want := modelLine(upscaleRow(t, ts)), "runs realesrgan-x4 · 5 B"+c.line; line != want {
					t.Errorf("reads %q, want %q", line, want)
				}
			})
		}
	}
}

func TestTheRowWarnsOfAMissingModelOnceThePluginIsInstalled(t *testing.T) {
	const warns = ` o-warn" title="no model">no model</span>`
	_, ts, _, _ := upscaleWeb(t, "go", nil, taking("box"))
	if row := upscaleRow(t, ts); strings.Contains(row, warns) || strings.Contains(row, "/registry/models") || !strings.Contains(row, ">Install<") {
		t.Errorf("not installed, its install sends both: %s", row)
	}
	_, ts, _, _ = upscaleWeb(t, "go", []wireinstall.Plugin{{Name: "upscale", State: wireinstall.Installed}}, taking("box"))
	if row := upscaleRow(t, ts); !strings.Contains(row, warns) || !strings.Contains(row, "/registry/models") {
		t.Errorf("installed: %s", row)
	}
}

func TestAnInstallAsksWhichWorkerGetsTheModel(t *testing.T) {
	entry := x4Entry(t, pluginFile2("upscale", "go", "v2.0.0"))
	asleep := taking("attic")
	asleep.State, asleep.Writable = wireinstall.WorkerAsleep, false
	off := taking("cellar")
	off.State = wireinstall.WorkerOffline
	const choice = `<select id="reg-install-upscale-worker" name="worker" autocomplete="off">`
	const billed = `<div class="field-hint" data-worker-note="attic"`
	for name, c := range map[string]struct {
		workers []wireinstall.Worker
		has     []string
		lacks   []string
	}{
		"one":             {[]wireinstall.Worker{taking("box"), off}, []string{"runs: realesrgan-x4 (5 B), sent to box\n", `name="worker" value="box"`}, []string{choice, "billed"}},
		"one on demand":   {[]wireinstall.Worker{asleep}, []string{"sent to attic\n", "attic is started for it and billed while it runs."}, []string{choice}},
		"on demand first": {[]wireinstall.Worker{asleep, taking("box")}, []string{billed + `>attic is started for it and billed while it runs.</div>`}, []string{"sent to"}},
		"two": {[]wireinstall.Worker{taking("box"), asleep, off}, []string{choice + `<option value="box">box</option><option value="attic">attic</option></select>`, `<label for="reg-install-upscale-worker">Worker</label>`,
			"runs: realesrgan-x4 (5 B)\n", billed + ` hidden>attic is started for it and billed while it runs.</div>`}, []string{"sent to"}},
		"none that can": {[]wireinstall.Worker{off}, []string{"runs: realesrgan-x4 (5 B)\n", "realesrgan-x4 cannot be installed now: cellar is offline. upscale will not run until a worker has it."}, []string{choice, `name="worker"`}},
		"held by one":   {[]wireinstall.Worker{taking("attic"), holding("box", wireinstall.Installed, entry)}, []string{"runs: realesrgan-x4 (5 B), on box\n"}, []string{choice, `name="worker"`}},
	} {
		_, ts, _, _ := upscaleWeb(t, "go", nil, c.workers...)
		row := upscaleRow(t, ts)
		for _, want := range c.has {
			if !strings.Contains(row, want) {
				t.Errorf("%s: lacks %q: %s", name, want, row)
			}
		}
		install := row[strings.Index(row, "<dialog"):]
		for _, no := range c.lacks {
			if strings.Contains(install, no) {
				t.Errorf("%s: has %q: %s", name, no, install)
			}
		}
	}
}

func TestAnInstallWhoseModelNoWorkerCanTakeEndsWithAWarning(t *testing.T) {
	off := taking("box")
	off.State = wireinstall.WorkerOffline
	srv, ts, fake, _ := upscaleWeb(t, "go", nil, off)
	srv.transfers.Add(registry.KindPlugins, "upscale", targetMonbooru, func(context.Context, registry.Report) error {
		fake.mu.Lock()
		fake.st.Plugins = []wireinstall.Plugin{{Name: "upscale", State: wireinstall.Installed}}
		fake.mu.Unlock()
		return nil
	})
	waitJobs(t, srv)
	_, body := get(t, ts, "/registry?view=plugins")
	if !strings.Contains(body, `<div class="flash flash-ok">Installed upscale. Enable it in monbooru: Settings &gt; Plugins and themes.</div>`) ||
		!strings.Contains(body, `<div class="flash flash-warn">realesrgan-x4 cannot be installed now: box is offline. upscale will not run until a worker has it.</div>`) {
		t.Errorf("no warning after the install: %s", truncate(body))
	}
	srv.transfers.Add(registry.KindThemes, "mine", targetMonloader, func(context.Context, registry.Report) error { return nil })
	waitJobs(t, srv)
	if _, body = get(t, ts, "/registry?view=plugins"); strings.Contains(body, "flash-warn") {
		t.Error("a theme's install warns of a plugin's model")
	}
}

func served(t *testing.T, model []byte) *http.Client {
	t.Helper()
	files := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if strings.HasSuffix(r.URL.Path, ".onnx") {
			_, _ = w.Write(model)
			return
		}
		w.WriteHeader(http.StatusNotFound)
	}))
	t.Cleanup(files.Close)
	return toLocal(files)
}

const x4Routes = "/models/realesrgan-x4"

func TestAModelGoesToTheWorkerChosenThenThePlugin(t *testing.T) {
	srv, ts, fake, plugin := upscaleWeb(t, "go", nil, taking("box"), taking("attic"))
	srv.Installs.Fetches = served(t, []byte("hello"))
	postClosed(t, ts, srv, "/registry/install?kind=plugins&name=upscale&target=monbooru", url.Values{"worker": {"attic"}})
	jobs := waitJobs(t, srv)
	if len(jobs) != 2 || jobs[0].Name != "realesrgan-x4" || jobs[0].Target != "attic" || jobs[0].State != registry.JobDone || jobs[1].Name != "upscale" {
		t.Fatalf("jobs = %+v", jobs)
	}
	fake.mu.Lock()
	base := "/api/v1/install/workers/attic" + x4Routes
	if want := []string{"PUT /api/v1/install/manifest", "PUT " + base + "/files/model.onnx", "POST " + base + "/check"}; !slices.Equal(fake.got[:3], want) {
		t.Errorf("monbooru got %v", fake.got)
	}
	if b := sentBundle(t, fake); len(b.Files) != 1 || !bytes.Equal(b.Files["plugins/upscale.json"], plugin) {
		t.Errorf("the bundle: %v", b.Files)
	}
	if string(fake.body[base+"/files/model.onnx"]) != "hello" {
		t.Error("the file sent is not the one downloaded")
	}
	fake.mu.Unlock()
	if _, body := get(t, ts, "/registry?view=plugins"); !strings.Contains(body, "Installed realesrgan-x4 in attic.") {
		t.Errorf("the tab does not say how it went")
	}
}

func TestAPluginInstallsAloneWhereNoWorkerTakesItsModel(t *testing.T) {
	off := taking("box")
	off.State = wireinstall.WorkerOffline
	for name, to := range map[string][]string{"no worker named": nil, "one that went offline": {"box"}, "one that never was": {"nowhere"}} {
		srv, ts, _, _ := upscaleWeb(t, "go", nil, off)
		srv.Installs.Fetches = served(t, nil)
		postClosed(t, ts, srv, "/registry/install?kind=plugins&name=upscale&target=monbooru", url.Values{"worker": to})
		if jobs := waitJobs(t, srv); len(jobs) != 1 || jobs[0].Name != "upscale" {
			t.Errorf("%s: jobs = %+v", name, jobs)
		}
	}
}

func TestItsModelIsInstalledForAPluginThatIsALink(t *testing.T) {
	srv, ts, fake, _ := upscaleWeb(t, "python", nil, taking("box"))
	srv.Installs.Fetches = served(t, []byte("hello"))
	if row := upscaleRow(t, ts); !strings.Contains(row, `action="/registry/models?model=realesrgan-x4&amp;plugin=upscale" hx-post="/registry/models?model=realesrgan-x4&amp;plugin=upscale" hx-confirm="Install realesrgan-x4 on box?" data-confirm-note="5 B, fetched from Hugging Face." data-confirm-ok="Install"`) {
		t.Errorf("the row: %s", row)
	}
	postClosed(t, ts, srv, "/registry/models?plugin=upscale", url.Values{"worker": {"box"}})
	if jobs := waitJobs(t, srv); len(jobs) != 1 || jobs[0].State != registry.JobDone || jobs[0].Target != "box" {
		t.Fatalf("jobs = %+v", jobs)
	}
	fake.mu.Lock()
	defer fake.mu.Unlock()
	if slices.ContainsFunc(fake.got, func(s string) bool { return strings.Contains(s, "/plugins/") }) {
		t.Errorf("monbooru got %v", fake.got)
	}
}

func TestAModelTheRegistryChangedIsSentAgainWhereItIs(t *testing.T) {
	old := x4Entry(t, pluginFile2("upscale", "go", "v2.0.0"))
	current := old
	old.Registry = map[string]string{"upscale.json": strings.Repeat("e", 64)}
	old.Files = []worker.CatalogFile{{URL: hfFile, Filename: "model.onnx", Size: 5, SHA256: strings.Repeat("d", 64)}}
	srv, ts, fake, _ := upscaleWeb(t, "go", []wireinstall.Plugin{{Name: "upscale", State: wireinstall.Running}},
		holding("attic", wireinstall.Installed, current), holding("box", wireinstall.Installed, old), taking("cellar"))
	srv.Installs.Fetches = served(t, []byte("other"))
	if row := upscaleRow(t, ts); !strings.Contains(row, `hx-confirm="Update realesrgan-x4 on box?"`) || !strings.Contains(row, `data-confirm-ok="Update"`) {
		t.Errorf("the row: %s", row)
	}
	postClosed(t, ts, srv, "/registry/models?plugin=upscale", url.Values{"worker": {"box"}})
	if jobs := waitJobs(t, srv); len(jobs) != 1 || jobs[0].Target != "box" || jobs[0].State != registry.JobFailed || !strings.Contains(jobs[0].Reason, "checksum mismatch") {
		t.Fatalf("a wrong file: %+v", jobs)
	}
	fake.mu.Lock()
	base := "/api/v1/install/workers/box" + x4Routes
	if want := []string{"PUT /api/v1/install/manifest", "POST " + base + "/registry"}; !slices.Equal(fake.got, want) {
		t.Errorf("monbooru got %v", fake.got)
	}

	cut := current
	cut.Differs = []string{"model.onnx"}
	fake.st.Workers[1] = holding("box", wireinstall.Installed, cut)
	fake.got = nil
	fake.mu.Unlock()
	if row := upscaleRow(t, ts); !strings.Contains(modelLine(row), "box failed Update [x] model.onnx: checksum mismatch") {
		t.Errorf("after a send that failed: %s", row)
	}
	srv.Installs.Fetches = served(t, []byte("hello"))
	postClosed(t, ts, srv, "/registry/models?plugin=upscale", url.Values{"worker": {"box"}})
	if jobs := waitJobs(t, srv); len(jobs) != 2 || jobs[1].State != registry.JobDone {
		t.Fatalf("jobs = %+v", jobs)
	}
	fake.mu.Lock()
	if want := []string{"PUT /api/v1/install/manifest", "PUT " + base + "/files/model.onnx", "POST " + base + "/check"}; !slices.Equal(fake.got, want) {
		t.Errorf("monbooru got %v", fake.got)
	}
	fake.st.Workers[1] = holding("box", wireinstall.Installed, current)
	fake.mu.Unlock()
	if row := upscaleRow(t, ts); !strings.Contains(modelLine(row), "attic model installed [x] box model installed [x]") || strings.Contains(row, ">Update<") {
		t.Errorf("once sent: %s", row)
	}
}

func TestAModelOnOneWorkerGoesToAnotherAndComesOffEach(t *testing.T) {
	entry := x4Entry(t, pluginFile2("upscale", "go", "v2.0.0"))
	srv, ts, fake, _ := upscaleWeb(t, "go", []wireinstall.Plugin{{Name: "upscale", State: wireinstall.Installed}}, holding("box", wireinstall.Installed, entry), taking("attic"))
	row := upscaleRow(t, ts)
	for _, want := range []string{
		`<form method="POST" action="/registry/remove?kind=model&amp;name=realesrgan-x4&amp;target=box" hx-post="/registry/remove?kind=model&amp;name=realesrgan-x4&amp;target=box" hx-confirm="Remove realesrgan-x4 from box?" data-confirm-ok="Remove" data-confirm-danger="Its files are deleted. upscale will not run until a worker has it.">`,
		`<button type="submit" class="rm" title="Remove realesrgan-x4 from box">[x]</button>`,
		`action="/registry/models?model=realesrgan-x4&amp;plugin=upscale" hx-post="/registry/models?model=realesrgan-x4&amp;plugin=upscale" hx-confirm="Install realesrgan-x4 on attic?" data-confirm-note="5 B, fetched from Hugging Face."`,
		`<input type="hidden" name="worker" value="attic"><button type="submit" class="lnk">Install</button>`,
	} {
		if !strings.Contains(row, want) {
			t.Errorf("lacks %q: %s", want, row)
		}
	}
	if cell := cellFor(row, "monbooru"); strings.Contains(cell, "/registry/models") {
		t.Errorf("the model's actions are in the cell: %s", cell)
	}
	srv.Installs.Fetches = served(t, []byte("hello"))
	postClosed(t, ts, srv, "/registry/models?plugin=upscale&model=realesrgan-x4", url.Values{"worker": {"attic"}})
	if jobs := waitJobs(t, srv); len(jobs) != 1 || jobs[0].Name != "realesrgan-x4" || jobs[0].Target != "attic" {
		t.Fatalf("jobs = %+v", jobs)
	}
	fake.mu.Lock()
	fake.st.Workers[1] = holding("attic", wireinstall.Installed, entry)
	fake.got = nil
	fake.mu.Unlock()
	row = upscaleRow(t, ts)
	if line := modelLine(row); !strings.HasSuffix(line, "box model installed [x] attic model installed [x]") || !strings.Contains(row, `data-confirm-danger="Its files are deleted."`) {
		t.Errorf("on both: %s", line)
	}
	resp := postForm(t, ts, srv, "/registry/remove?kind=model&name=realesrgan-x4&target=box", url.Values{"view": {"plugins"}})
	resp.Body.Close()
	loc, _ := url.Parse(resp.Header.Get("Location"))
	if loc.Query().Get("view") != "plugins" || loc.Query().Get("msg") != "Removed realesrgan-x4 from box." {
		t.Errorf("the remove goes to %s", loc)
	}
	fake.mu.Lock()
	if want := []string{"POST /api/v1/install/workers/box/models/realesrgan-x4/remove"}; !slices.Equal(fake.got, want) {
		t.Errorf("monbooru got %v", fake.got)
	}
	fake.mu.Unlock()
}

func TestAModelOnAnAwayWorkerOffersNoRemove(t *testing.T) {
	entry := x4Entry(t, pluginFile2("upscale", "go", "v2.0.0"))
	for _, state := range []wireinstall.WorkerState{wireinstall.WorkerOffline, wireinstall.WorkerPaused} {
		away := holding("box", wireinstall.Installed, entry)
		away.State = state
		_, ts, _, _ := upscaleWeb(t, "go", []wireinstall.Plugin{{Name: "upscale", State: wireinstall.Installed}}, away)
		row := upscaleRow(t, ts)
		if strings.Contains(row, "kind=model") || strings.Contains(row, "Remove realesrgan-x4 from box") {
			t.Errorf("%s: the model's [x] is offered: %s", state, modelLine(row))
		}
		if line := modelLine(row); !strings.Contains(line, "box installed, "+string(state)) {
			t.Errorf("%s: %s", state, line)
		}
	}
}

func TestASendToOneWorkerLeavesTheOthersTheirButtons(t *testing.T) {
	srv, ts, _, _ := upscaleWeb(t, "go", []wireinstall.Plugin{{Name: "upscale", State: wireinstall.Installed}}, taking("box"), taking("attic"), taking("cellar"))
	srv.Installs.Fetches = served(t, []byte("other"))
	postClosed(t, ts, srv, "/registry/models?plugin=upscale", url.Values{"worker": {"box"}})
	waitJobs(t, srv)
	release := make(chan struct{})
	srv.transfers.Add(jobModel, "realesrgan-x4", "attic", func(_ context.Context, report registry.Report) error {
		report("sending", 40)
		<-release
		return nil
	})
	defer waitJobs(t, srv)
	defer close(release)
	want := "box failed Retry model.onnx: checksum mismatch attic sending 40% cellar no model Install"
	var line string
	for range 200 {
		if line = modelLine(upscaleRow(t, ts)); strings.HasSuffix(line, want) {
			return
		}
		time.Sleep(10 * time.Millisecond)
	}
	t.Errorf("reads %q, want it to end in %q", line, want)
}

func TestAFailureSaysWhyOnTheLineBelow(t *testing.T) {
	failing := holding("box", wireinstall.Failing, x4Entry(t, pluginFile2("upscale", "go", "v2.0.0")))
	failing.Models[0].Reason = "libonnxruntime.so is too old"
	_, ts, _, _ := upscaleWeb(t, "go", []wireinstall.Plugin{{Name: "upscale", State: wireinstall.Installed}}, failing)
	row := upscaleRow(t, ts)
	if !strings.Contains(row, `<div class="reg-why o-warn">box: libonnxruntime.so is too old</div>`) {
		t.Errorf("the failure: %s", row)
	}
	if cell := cellFor(row, "monbooru"); !strings.Contains(cell, `<span class="reg-ln" title="installed, not enabled in monbooru">stopped</span>`) {
		t.Errorf("the cell: %s", cell)
	}
}

func TestAFailureIsForgottenOnceItsWorkerHeldTheModelOrALaterSendWentWell(t *testing.T) {
	entry := x4Entry(t, pluginFile2("upscale", "go", "v2.0.0"))
	srv, ts, fake, _ := upscaleWeb(t, "python", []wireinstall.Plugin{{Name: "upscale", State: wireinstall.Installed}}, taking("box"))
	srv.Installs.Fetches = served(t, []byte("other"))
	postClosed(t, ts, srv, "/registry/models?plugin=upscale", url.Values{"worker": {"box"}})
	waitJobs(t, srv)
	if row := upscaleRow(t, ts); !strings.Contains(modelLine(row), "box failed Retry model.onnx: checksum mismatch") {
		t.Fatalf("after it failed: %s", row)
	}
	for _, w := range []wireinstall.Worker{holding("box", wireinstall.Installed, entry), taking("box")} {
		fake.mu.Lock()
		fake.st.Workers[0] = w
		fake.mu.Unlock()
		if row := upscaleRow(t, ts); strings.Contains(row, "failed") {
			t.Errorf("box with %v: %s", w.Models, row)
		}
	}
	if row := upscaleRow(t, ts); !strings.Contains(row, ">no model</span>") {
		t.Errorf("once removed: %s", row)
	}

	postClosed(t, ts, srv, "/registry/models?plugin=upscale", url.Values{"worker": {"box"}})
	waitJobs(t, srv)
	if row := upscaleRow(t, ts); !strings.Contains(row, ">failed<") {
		t.Fatalf("after it failed again: %s", row)
	}
	srv.transfers.Add(jobModel, "realesrgan-x4", "box", func(context.Context, registry.Report) error { return nil })
	waitJobs(t, srv)
	if row := upscaleRow(t, ts); strings.Contains(row, "failed") || !strings.Contains(row, ">no model</span>") {
		t.Errorf("after a send that went well: %s", row)
	}
}

func TestNothingIsSentForAPluginWithdrawnOrUnsigned(t *testing.T) {
	srv, ts, fake, _ := upscaleWeb(t, "go", []wireinstall.Plugin{{Name: "upscale", State: wireinstall.Installed}}, taking("box"))
	holdManifest(t, srv, map[string][]byte{"plugins/upscale.json": []byte("{}")})
	if row := upscaleRow(t, ts); !strings.Contains(modelLine(row), "box not yet signed by the registry") || strings.Contains(row, "/registry/models") {
		t.Errorf("unsigned: %s", row)
	}
	postClosed(t, ts, srv, "/registry/models?plugin=upscale", url.Values{"worker": {"box"}})
	holdManifest(t, srv, nil, wireregistry.Withdrawn{Kind: registry.KindPlugins, Name: "upscale"})
	if row := upscaleRow(t, ts); !strings.Contains(row, "withdrawn") || strings.Contains(row, "/registry/models") || modelLine(row) != "" {
		t.Errorf("withdrawn: %s", row)
	}
	if resp := postClosed(t, ts, srv, "/registry/models?plugin=upscale", url.Values{"worker": {"box"}}); resp.StatusCode != http.StatusNotFound {
		t.Errorf("a withdrawn plugin's model answers %d", resp.StatusCode)
	}
	if jobs := waitJobs(t, srv); len(jobs) != 0 || len(fake.got) != 0 {
		t.Errorf("jobs %+v, monbooru got %v", jobs, fake.got)
	}
}

func TestAGatedModelWaitsForAToken(t *testing.T) {
	plugin := bytes.Replace(pluginFile2("upscale", "go", "v2.0.0"), []byte(`"gated": false`), []byte(`"gated": true`), 1)
	tree := installTree(t)
	tree["plugins/upscale.json"] = &fstest.MapFile{Data: plugin}
	srv, ts := signedWeb(t, &installMonbooru{st: wireinstall.View{Allowed: true, Signed: true, Platform: "linux_amd64", Workers: []wireinstall.Worker{taking("box")}}}, tree)
	holdManifest(t, srv, map[string][]byte{"plugins/upscale.json": plugin})
	if row := upscaleRow(t, ts); !strings.HasSuffix(modelLine(row), "box needs a token Set token") || strings.Contains(row, "/registry/models") || !strings.Contains(row, ">Set token<") || !strings.Contains(row, ">Install<") {
		t.Errorf("without a token: %s", row)
	}
}

func TestRemovingAPluginSaysItsModelStays(t *testing.T) {
	entry := x4Entry(t, pluginFile2("upscale", "go", "v2.0.0"))
	srv, ts, _, _ := upscaleWeb(t, "go", []wireinstall.Plugin{{Name: "upscale", State: wireinstall.Installed}}, holding("box", wireinstall.Installed, entry))
	const stays = "realesrgan-x4 stays on box."
	if row := html.UnescapeString(upscaleRow(t, ts)); !strings.Contains(row, `hx-confirm="Remove plugin upscale from monbooru?"`) || !strings.Contains(row, "Its files are deleted. Its tags, data and settings stay until you remove it in monbooru too. "+stays) {
		t.Errorf("the confirm: %s", row)
	}
	if row := upscaleRow(t, ts); strings.Contains(row, "Auto-Tagger") {
		t.Errorf("the confirm points to monbooru for what the model line does: %s", row)
	}
	resp := postForm(t, ts, srv, "/registry/remove?kind=plugins&name=upscale&target=monbooru", url.Values{})
	resp.Body.Close()
	if to, _ := url.QueryUnescape(resp.Header.Get("Location")); !strings.HasSuffix(to, "Removed upscale. "+stays+" Its tags, data and settings are still in monbooru: Settings > Plugins and themes.") {
		t.Errorf("the flash: %s", to)
	}

	mustUpdate(t, srv, func(c *config.Config) { c.Monbooru.WebURL = "http://booru.lan" })
	resp = postForm(t, ts, srv, "/registry/remove?kind=plugins&name=upscale&target=monbooru", url.Values{})
	resp.Body.Close()
	loc := resp.Header.Get("Location")
	if q, _ := url.Parse(loc); q.Query().Get("to") != "plugins" || !strings.HasSuffix(q.Query().Get("msg"), "still in monbooru:") {
		t.Fatalf("the flash with monbooru's address: %s", loc)
	}
	if _, body := get(t, ts, loc); !strings.Contains(body, `still in monbooru: <a href="http://booru.lan/settings#plugins" target="_blank" rel="noopener">Settings ↗</a></div>`) {
		t.Errorf("the flash has no link: %s", truncate(body))
	}
	if _, body := get(t, ts, "/registry?view=plugins&kind=ok&msg=x&to=elsewhere"); strings.Contains(body, "Settings ↗</a></div>") {
		t.Error("a link for a section the flash does not name")
	}
}

func TestASendCutShortIsForgottenOnceTheWorkerHoldsTheFile(t *testing.T) {
	entry := x4Entry(t, pluginFile2("upscale", "go", "v2.0.0"))
	srv, ts, fake, _ := upscaleWeb(t, "python", nil, taking("box"))
	srv.Installs.Fetches = served(t, []byte("other"))
	postClosed(t, ts, srv, "/registry/models?plugin=upscale", url.Values{"worker": {"box"}})
	if jobs := waitJobs(t, srv); len(jobs) != 1 || jobs[0].State != registry.JobFailed {
		t.Fatalf("jobs = %+v", jobs)
	}
	fake.mu.Lock()
	fake.st.Workers[0] = holding("box", wireinstall.Installed, entry)
	fake.mu.Unlock()
	if row := upscaleRow(t, ts); !strings.HasSuffix(modelLine(row), "box model installed [x]") {
		t.Errorf("the row: %s", row)
	}
}

func TestAModelWhosePluginWasWithdrawnGetsTheFileAlone(t *testing.T) {
	entry := x4Entry(t, pluginFile2("upscale", "go", "v2.0.0"))
	for name, c := range map[string]struct {
		differs []string
		files   []string
	}{
		"the same bytes":   {nil, nil},
		"one that changed": {[]string{"model.onnx"}, []string{"PUT /files/model.onnx", "POST /check"}},
	} {
		w := holding("box", wireinstall.Installed, entry)
		w.Catalog = taggerList
		srv, ts, fake, _ := upscaleWeb(t, "python", nil, w)
		srv.Installs.Fetches = served(t, []byte("hello"))
		fake.mu.Lock()
		fake.onRegistry = func(st *wireinstall.View) {
			e := entry
			e.Differs = c.differs
			st.Workers[0] = holding("box", wireinstall.Installed, e)
		}
		fake.mu.Unlock()
		postClosed(t, ts, srv, "/registry/models?plugin=upscale", url.Values{"worker": {"box"}})
		if jobs := waitJobs(t, srv); len(jobs) != 1 || jobs[0].State != registry.JobDone {
			t.Fatalf("%s: jobs = %+v", name, jobs)
		}
		fake.mu.Lock()
		want := []string{"PUT /api/v1/install/manifest", "POST /api/v1/install/workers/box" + x4Routes + "/registry"}
		for _, f := range c.files {
			want = append(want, strings.Replace(f, " ", " /api/v1/install/workers/box"+x4Routes, 1))
		}
		if !slices.Equal(fake.got, want) {
			t.Errorf("%s: monbooru got %v, want %v", name, fake.got, want)
		}
		fake.mu.Unlock()
	}
}

func TestAPluginsInstallPassesItsFileWhereItsModelIs(t *testing.T) {
	entry := x4Entry(t, pluginFile2("upscale", "go", "v2.0.0"))
	another := entry
	another.Registry = map[string]string{"other.json": strings.Repeat("e", 64)}
	byHand, changed := another, another
	byHand.Registry = nil
	changed.Scale = 2
	unlisted := holding("unlisted", wireinstall.Installed, entry)
	unlisted.Catalog = taggerList
	srv, ts, fake, _ := upscaleWeb(t, "go", nil, taking("empty"), holding("has", wireinstall.Installed, entry), holding("lacks", wireinstall.Installed, another),
		holding("hand", wireinstall.Installed, byHand), holding("changed", wireinstall.Installed, changed), unlisted,
		holding("off", wireinstall.Installed, another), holding("asleep", wireinstall.Installed, another))
	fake.mu.Lock()
	fake.st.Workers[6].State, fake.st.Workers[7].State = wireinstall.WorkerOffline, wireinstall.WorkerAsleep
	fake.mu.Unlock()
	srv.Installs.Fetches = served(t, nil)
	postClosed(t, ts, srv, "/registry/install?kind=plugins&name=upscale&target=monbooru", url.Values{})
	waitJobs(t, srv)
	fake.mu.Lock()
	defer fake.mu.Unlock()
	want := []string{"PUT /api/v1/install/manifest"}
	for _, w := range []string{"lacks", "unlisted"} {
		want = append(want, "POST /api/v1/install/workers/"+w+x4Routes+"/registry")
	}
	if !slices.Equal(fake.got, want) {
		t.Errorf("monbooru got %v, want %v", fake.got, want)
	}
}

func twoModels() []byte {
	plugin := pluginFile2("upscale", "python", "v2.0.0")
	plugin = []byte(strings.Split(string(plugin), `, "repo"`)[0] + "}")
	plugin = bytes.Replace(plugin, []byte(`"models": [{`), []byte(`"models": [{"name": "another-x2", "kind": "upscaler", "scale": 2, "description": "x2", "by": "someone", "files": [{"url": "`+hfFile+`", "filename": "model.onnx", "size": 5, "sha256": "`+hexSum([]byte("hello"))+`"}], "gated": false}, {`), 1)
	return bytes.Replace(plugin, []byte(`"models": ["realesrgan-x4"]`), []byte(`"models": ["another-x2", "realesrgan-x4"]`), 1)
}

func TestAWorkerThatRefusesThePluginsFileIsOfferedForNoneOfItsModels(t *testing.T) {
	plugin := twoModels()
	box := taking("box")
	box.Models = []wireinstall.Model{{Name: "another-x2", State: wireinstall.Installed}}
	tree := installTree(t)
	tree["plugins/upscale.json"] = &fstest.MapFile{Data: plugin}
	srv, ts := signedWeb(t, &installMonbooru{st: wireinstall.View{Allowed: true, Signed: true, Platform: "linux_amd64", Workers: []wireinstall.Worker{box, taking("attic")}}}, tree)
	holdManifest(t, srv, map[string][]byte{"plugins/upscale.json": plugin})
	row := upscaleRow(t, ts)
	if !strings.Contains(row, `name="worker" value="attic"`) || strings.Contains(row, `value="box"`) || !strings.Contains(row, `title="has a tagger named another-x2: another-x2"`) || !strings.Contains(row, `title="has a tagger named another-x2: realesrgan-x4"`) {
		t.Errorf("the row: %s", row)
	}
}

func TestEachLineOfAPluginWithTwoModelsNamesItsModel(t *testing.T) {
	plugin := twoModels()
	failing := taking("box")
	failing.Models = []wireinstall.Model{{Name: "another-x2", Kind: "upscaler", State: wireinstall.Failing, Reason: "too old"}}
	tree := installTree(t)
	tree["plugins/upscale.json"] = &fstest.MapFile{Data: plugin}
	srv, ts := signedWeb(t, &installMonbooru{st: wireinstall.View{Allowed: true, Signed: true, Platform: "linux_amd64", Workers: []wireinstall.Worker{failing}}}, tree)
	holdManifest(t, srv, map[string][]byte{"plugins/upscale.json": plugin})
	row := upscaleRow(t, ts)
	for _, want := range []string{`>failing: another-x2</span>`, `>not installed: realesrgan-x4</span>`, `>box: another-x2: too old</div>`} {
		if !strings.Contains(row, want) {
			t.Errorf("lacks %s: %s", want, row)
		}
	}
}

func TestAWorkerThatIsAwaySaysSoOverAnOldFailure(t *testing.T) {
	srv, ts, fake, _ := upscaleWeb(t, "python", nil, taking("box"))
	srv.Installs.Fetches = served(t, []byte("other"))
	postClosed(t, ts, srv, "/registry/models?plugin=upscale", url.Values{"worker": {"box"}})
	waitJobs(t, srv)
	if row := upscaleRow(t, ts); !strings.Contains(modelLine(row), "box failed Retry model.onnx: checksum mismatch") {
		t.Errorf("after it failed: %s", row)
	}
	failing := holding("box", wireinstall.Failing, x4Entry(t, pluginFile2("upscale", "go", "v2.0.0")))
	for _, w := range []wireinstall.Worker{taking("box"), failing} {
		for _, state := range []wireinstall.WorkerState{wireinstall.WorkerOffline, wireinstall.WorkerPaused} {
			w.State = state
			fake.mu.Lock()
			fake.st.Workers[0] = w
			fake.mu.Unlock()
			if row := upscaleRow(t, ts); !strings.Contains(modelLine(row), " box "+string(state)) || strings.Contains(row, "fail") {
				t.Errorf("%s: %s", state, row)
			}
		}
	}
}

func TestAnUpdateSaysWhichWorkerItStarts(t *testing.T) {
	old := x4Entry(t, pluginFile2("upscale", "go", "v2.0.0"))
	old.Files = []worker.CatalogFile{{URL: hfFile, Filename: "model.onnx", Size: 5, SHA256: strings.Repeat("d", 64)}}
	asleep := holding("attic", wireinstall.Installed, old)
	asleep.State = wireinstall.WorkerAsleep
	_, ts, _, _ := upscaleWeb(t, "python", nil, holding("box", wireinstall.Installed, old), asleep)
	row := upscaleRow(t, ts)
	if !strings.Contains(row, `hx-confirm="Update realesrgan-x4 on box?" data-confirm-note="5 B, fetched from Hugging Face." data-confirm-ok`) || !strings.Contains(row, `hx-confirm="Update realesrgan-x4 on attic?" data-confirm-note="5 B, fetched from Hugging Face.`+"\nattic is started for it and billed while it runs.") {
		t.Errorf("the row: %s", row)
	}
}

func TestAnAsleepWorkerLastSeenOldIsOfferedTheModel(t *testing.T) {
	entry := x4Entry(t, pluginFile2("upscale", "go", "v2.0.0"))
	attic := taking("attic")
	attic.State = wireinstall.WorkerAsleep
	attic.Catalog = []worker.CatalogEntry{{Name: "joytag", Files: []worker.CatalogFile{{Filename: "m"}}}}
	_, ts, _, _ := upscaleWeb(t, "go", []wireinstall.Plugin{{Name: "upscale", State: wireinstall.Installed}}, holding("box", wireinstall.Installed, entry), attic)
	line := modelLine(upscaleRow(t, ts))
	if strings.Contains(line, "needs monworker") || !strings.Contains(line, "attic no model Install") {
		t.Errorf("the line does not offer the model to attic: %s", line)
	}
}

func TestAWorkerThatCannotTakeAModelAnotherHoldsSaysWhy(t *testing.T) {
	entry := x4Entry(t, pluginFile2("upscale", "go", "v2.0.0"))
	for why, f := range map[string]func(*wireinstall.Worker){
		"offline":            func(w *wireinstall.Worker) { w.State = wireinstall.WorkerOffline },
		"paused in monbooru": func(w *wireinstall.Worker) { w.State = wireinstall.WorkerPaused },
		"read-only":          func(w *wireinstall.Worker) { w.Writable = false },
		"no space":           func(w *wireinstall.Worker) { w.FreeBytes = new(int64) },
		"needs monworker v1.1.0": func(w *wireinstall.Worker) {
			w.Catalog = []worker.CatalogEntry{{Name: "joytag", Files: []worker.CatalogFile{{Filename: "m"}}}}
		},
		"a tagger named realesrgan-x4": func(w *wireinstall.Worker) {
			w.Models = []wireinstall.Model{{Name: "realesrgan-x4", State: wireinstall.Installed}}
		},
	} {
		attic := taking("attic")
		f(&attic)
		_, ts, _, _ := upscaleWeb(t, "go", []wireinstall.Plugin{{Name: "upscale", State: wireinstall.Installed}}, holding("box", wireinstall.Installed, entry), attic)
		if line := modelLine(upscaleRow(t, ts)); !strings.Contains(line, "attic") || !strings.Contains(line, why) {
			t.Errorf("%s: the line does not say it of attic: %s", why, line)
		}
	}
}

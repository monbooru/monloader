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
	"github.com/monbooru/monloader/internal/monbooru"
	"github.com/monbooru/monloader/internal/registry"
	"github.com/monbooru/monloader/internal/shared/contract"
	"github.com/monbooru/monloader/internal/shared/manifest"
	"github.com/monbooru/monloader/internal/shared/worker"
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

func taking(name string) monbooru.InstallWorker {
	return monbooru.InstallWorker{Name: name, State: contract.WorkerOnline, Writable: true, Catalog: taggerList}
}

func holding(name, state string, e worker.CatalogEntry) monbooru.InstallWorker {
	w := taking(name)
	w.Catalog = append(slices.Clone(w.Catalog), e)
	w.Models = []contract.InstallModel{{Name: e.Name, Kind: worker.KindUpscaler, State: state}}
	return w
}

func upscaleWeb(t *testing.T, lang string, plugins []contract.InstallPlugin, workers ...monbooru.InstallWorker) (*Server, *httptest.Server, *installMonbooru, []byte) {
	t.Helper()
	plugin := pluginFile2("upscale", lang, "v1.26.0")
	if lang != "go" {
		plugin = []byte(strings.Split(string(plugin), `, "repo"`)[0] + "}")
	}
	tree := installTree(t)
	tree["plugins/upscale.json"] = &fstest.MapFile{Data: plugin}
	fake := &installMonbooru{st: monbooru.InstallState{Allowed: true, Signed: true, Version: "v1.25.1", Platform: "linux_amd64", Plugins: plugins, Workers: workers}}
	srv, ts := signedWeb(t, fake, tree)
	holdManifest(t, srv, map[string][]byte{"plugins/upscale.json": plugin})
	return srv, ts, fake, plugin
}

func modelLine(row string) string {
	i := strings.Index(row, `<div class="reg-model">`)
	if i < 0 {
		return ""
	}
	line := row[i:]
	line = line[:strings.Index(line, "</td>")]
	line = regexp.MustCompile(`<[^>]*>`).ReplaceAllString(line, " ")
	return strings.ReplaceAll(strings.Join(strings.Fields(html.UnescapeString(line)), " "), " ,", ",")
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
	entry := x4Entry(t, pluginFile2("upscale", "go", "v1.26.0"))
	old := entry
	old.Files = []worker.CatalogFile{{URL: hfFile, Filename: "model.onnx", Size: 5, SHA256: strings.Repeat("d", 64)}}
	scale := entry
	scale.Scale = 2
	byHand := old
	byHand.Registry = nil
	cut := entry
	cut.Differs = []string{"model.onnx"}
	unlisted := func(w *monbooru.InstallWorker) { w.Catalog = taggerList }
	with := func(w monbooru.InstallWorker, f func(*monbooru.InstallWorker)) monbooru.InstallWorker {
		f(&w)
		return w
	}
	offline := func(w *monbooru.InstallWorker) { w.State = contract.WorkerOffline }
	full := func(w *monbooru.InstallWorker) { w.FreeBytes = new(int64) }
	tagger := with(taking("box"), func(w *monbooru.InstallWorker) {
		w.Models = []contract.InstallModel{{Name: "realesrgan-x4", State: contract.InstallInstalled}}
	})
	listsTagger := with(taking("box"), func(w *monbooru.InstallWorker) {
		w.Catalog = append(slices.Clone(taggerList), worker.CatalogEntry{Name: "realesrgan-x4"})
	})
	for name, c := range map[string]struct {
		workers []monbooru.InstallWorker
		line    string
	}{
		"none":                  {nil, " · monbooru has no worker"},
		"one that can":          {[]monbooru.InstallWorker{taking("box")}, ", on: box not installed install"},
		"on one":                {[]monbooru.InstallWorker{taking("attic"), holding("box", contract.InstallInstalled, entry)}, ", on one of: attic not installed install box installed remove"},
		"on two":                {[]monbooru.InstallWorker{holding("attic", contract.InstallInstalled, entry), holding("box", contract.InstallInstalled, entry)}, ", on one of: attic installed remove box installed remove"},
		"on one offline":        {[]monbooru.InstallWorker{with(holding("box", contract.InstallInstalled, entry), offline)}, ", on: box installed, offline"},
		"on one read-only":      {[]monbooru.InstallWorker{with(holding("box", contract.InstallInstalled, entry), func(w *monbooru.InstallWorker) { w.Writable = false })}, ", on: box installed, read-only"},
		"put there by hand":     {[]monbooru.InstallWorker{holding("box", contract.InstallInstalled, byHand)}, ", on: box installed remove"},
		"another file":          {[]monbooru.InstallWorker{holding("box", contract.InstallInstalled, old)}, ", on: box installed; changed in the registry update remove"},
		"another scale":         {[]monbooru.InstallWorker{holding("box", contract.InstallInstalled, scale)}, ", on: box installed; changed in the registry update remove"},
		"an update cut short":   {[]monbooru.InstallWorker{holding("box", contract.InstallInstalled, cut)}, ", on: box installed; changed in the registry update remove"},
		"its plugin withdrawn":  {[]monbooru.InstallWorker{with(holding("box", contract.InstallInstalled, entry), unlisted)}, ", on: box installed; the plugin it came with was withdrawn update remove"},
		"another file, offline": {[]monbooru.InstallWorker{with(holding("box", contract.InstallInstalled, old), offline)}, ", on: box installed, offline"},
		"another file, full":    {[]monbooru.InstallWorker{with(holding("box", contract.InstallInstalled, old), full)}, ", on: box installed; changed in the registry, no space remove"},
		"a tagger's name":       {[]monbooru.InstallWorker{tagger, taking("attic")}, ", on one of: box has a tagger named realesrgan-x4 attic not installed install"},
		"a listed tagger's":     {[]monbooru.InstallWorker{listsTagger}, ", on: box has a tagger named realesrgan-x4"},
		"a tagger's and on one": {[]monbooru.InstallWorker{tagger, holding("attic", contract.InstallInstalled, entry)}, ", on one of: box has a tagger named realesrgan-x4 attic installed remove"},
		"failing":               {[]monbooru.InstallWorker{holding("box", contract.InstallFailing, entry)}, ", on: box failing retry"},
		"failing and full":      {[]monbooru.InstallWorker{with(holding("box", contract.InstallFailing, entry), full)}, ", on: box failing, no space"},
		"partly sent":           {[]monbooru.InstallWorker{holding("box", contract.InstallPartial, entry)}, ", on: box partial retry"},
		"offline":               {[]monbooru.InstallWorker{with(taking("box"), offline)}, ", on: box offline"},
		"paused and on one": {[]monbooru.InstallWorker{with(taking("box"), func(w *monbooru.InstallWorker) { w.State = contract.WorkerPaused }), holding("attic", contract.InstallInstalled, entry)},
			", on one of: box paused in monbooru attic installed remove"},
		"too old": {[]monbooru.InstallWorker{with(taking("box"), func(w *monbooru.InstallWorker) {
			w.Catalog = []worker.CatalogEntry{{Name: "joytag", Files: []worker.CatalogFile{{Filename: "m"}}}}
		})}, ", on: box needs monworker v1.1.0"},
		"read-only and full": {[]monbooru.InstallWorker{with(taking("attic"), func(w *monbooru.InstallWorker) { w.Writable = false }), with(taking("box"), full)}, ", on one of: attic read-only box no space"},
	} {
		for _, lang := range []string{"go", "python"} {
			t.Run(name+" "+lang, func(t *testing.T) {
				_, ts, _, _ := upscaleWeb(t, lang, []contract.InstallPlugin{{Name: "upscale", State: contract.InstallInstalled}}, c.workers...)
				if line, want := modelLine(upscaleRow(t, ts)), "runs realesrgan-x4 · 5 B"+c.line; line != want {
					t.Errorf("reads %q, want %q", line, want)
				}
			})
		}
	}
}

func TestTheRowWarnsOfAMissingModelOnceThePluginIsInstalled(t *testing.T) {
	const warns = `<span class="reg-st o-warn" title="not installed">not installed</span>`
	_, ts, _, _ := upscaleWeb(t, "go", nil, taking("box"))
	if row := upscaleRow(t, ts); strings.Contains(row, warns) || strings.Contains(row, "/registry/models") || !strings.Contains(row, ">install<") {
		t.Errorf("not installed, its install sends both: %s", row)
	}
	_, ts, _, _ = upscaleWeb(t, "go", []contract.InstallPlugin{{Name: "upscale", State: contract.InstallInstalled}}, taking("box"))
	if row := upscaleRow(t, ts); !strings.Contains(row, warns) || !strings.Contains(row, "/registry/models") {
		t.Errorf("installed: %s", row)
	}
}

func TestAnInstallAsksWhichWorkerGetsTheModel(t *testing.T) {
	entry := x4Entry(t, pluginFile2("upscale", "go", "v1.26.0"))
	asleep := taking("attic")
	asleep.State, asleep.Writable = contract.WorkerAsleep, false
	off := taking("cellar")
	off.State = contract.WorkerOffline
	const choice = `<select id="reg-install-upscale-worker" name="worker" autocomplete="off">`
	const billed = `<div class="field-hint" data-worker-note="attic"`
	for name, c := range map[string]struct {
		workers []monbooru.InstallWorker
		has     []string
		lacks   []string
	}{
		"one":             {[]monbooru.InstallWorker{taking("box"), off}, []string{"runs: realesrgan-x4 (5 B), sent to box\n", `name="worker" value="box"`}, []string{choice, "billed"}},
		"one on demand":   {[]monbooru.InstallWorker{asleep}, []string{"sent to attic\n", "attic is started for it and billed while it runs."}, []string{choice}},
		"on demand first": {[]monbooru.InstallWorker{asleep, taking("box")}, []string{billed + `>attic is started for it and billed while it runs.</div>`}, []string{"sent to"}},
		"two": {[]monbooru.InstallWorker{taking("box"), asleep, off}, []string{choice + `<option value="box">box</option><option value="attic">attic</option></select>`, `<label for="reg-install-upscale-worker">Worker</label>`,
			"runs: realesrgan-x4 (5 B)\n", billed + ` hidden>attic is started for it and billed while it runs.</div>`}, []string{"sent to"}},
		"none that can": {[]monbooru.InstallWorker{off}, []string{"runs: realesrgan-x4 (5 B)\n", "realesrgan-x4 cannot be installed now: cellar is offline. upscale will not run until a worker has it."}, []string{choice, `name="worker"`}},
		"held by one":   {[]monbooru.InstallWorker{taking("attic"), holding("box", contract.InstallInstalled, entry)}, []string{"runs: realesrgan-x4 (5 B), on box\n"}, []string{choice, `name="worker"`}},
	} {
		_, ts, _, _ := upscaleWeb(t, "go", nil, c.workers...)
		row := upscaleRow(t, ts)
		for _, want := range c.has {
			if !strings.Contains(row, want) {
				t.Errorf("%s: lacks %q: %s", name, want, row)
			}
		}
		install := row[strings.Index(row, `class="reg-cell"`):]
		for _, no := range c.lacks {
			if strings.Contains(install, no) {
				t.Errorf("%s: has %q: %s", name, no, install)
			}
		}
	}
}

func TestAnInstallWhoseModelNoWorkerCanTakeEndsWithAWarning(t *testing.T) {
	off := taking("box")
	off.State = contract.WorkerOffline
	srv, ts, fake, _ := upscaleWeb(t, "go", nil, off)
	srv.transfers.Add(registry.KindPlugins, "upscale", targetMonbooru, func(context.Context, registry.Report) error {
		fake.mu.Lock()
		fake.st.Plugins = []contract.InstallPlugin{{Name: "upscale", State: contract.InstallInstalled}}
		fake.mu.Unlock()
		return nil
	})
	waitJobs(t, srv)
	_, body := get(t, ts, "/registry?view=plugins")
	if !strings.Contains(body, `<div class="flash flash-ok">Installed upscale. Enable it in monbooru: Settings, Plugins.</div>`) ||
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
	srv.fetches = served(t, []byte("hello"))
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
	off.State = contract.WorkerOffline
	for name, to := range map[string][]string{"no worker named": nil, "one that went offline": {"box"}, "one that never was": {"nowhere"}} {
		srv, ts, _, _ := upscaleWeb(t, "go", nil, off)
		postClosed(t, ts, srv, "/registry/install?kind=plugins&name=upscale&target=monbooru", url.Values{"worker": to})
		if jobs := waitJobs(t, srv); len(jobs) != 1 || jobs[0].Name != "upscale" {
			t.Errorf("%s: jobs = %+v", name, jobs)
		}
	}
}

func TestItsModelIsInstalledForAPluginThatIsALink(t *testing.T) {
	srv, ts, fake, _ := upscaleWeb(t, "python", nil, taking("box"))
	srv.fetches = served(t, []byte("hello"))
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
	old := x4Entry(t, pluginFile2("upscale", "go", "v1.26.0"))
	current := old
	old.Registry = map[string]string{"upscale.json": strings.Repeat("e", 64)}
	old.Files = []worker.CatalogFile{{URL: hfFile, Filename: "model.onnx", Size: 5, SHA256: strings.Repeat("d", 64)}}
	srv, ts, fake, _ := upscaleWeb(t, "go", []contract.InstallPlugin{{Name: "upscale", State: contract.InstallRunning}},
		holding("attic", contract.InstallInstalled, current), holding("box", contract.InstallInstalled, old), taking("cellar"))
	srv.fetches = served(t, []byte("other"))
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
	fake.st.Workers[1] = holding("box", contract.InstallInstalled, cut)
	fake.got = nil
	fake.mu.Unlock()
	if row := upscaleRow(t, ts); !strings.Contains(row, "failed: model.onnx: checksum mismatch") || !strings.Contains(row, ">update<") {
		t.Errorf("after a send that failed: %s", row)
	}
	srv.fetches = served(t, []byte("hello"))
	postClosed(t, ts, srv, "/registry/models?plugin=upscale", url.Values{"worker": {"box"}})
	if jobs := waitJobs(t, srv); len(jobs) != 2 || jobs[1].State != registry.JobDone {
		t.Fatalf("jobs = %+v", jobs)
	}
	fake.mu.Lock()
	if want := []string{"PUT /api/v1/install/manifest", "PUT " + base + "/files/model.onnx", "POST " + base + "/check"}; !slices.Equal(fake.got, want) {
		t.Errorf("monbooru got %v", fake.got)
	}
	fake.st.Workers[1] = holding("box", contract.InstallInstalled, current)
	fake.mu.Unlock()
	if row := upscaleRow(t, ts); !strings.Contains(modelLine(row), "attic installed remove box installed remove") || strings.Contains(row, ">update<") {
		t.Errorf("once sent: %s", row)
	}
}

func TestAModelOnOneWorkerGoesToAnotherAndComesOffEach(t *testing.T) {
	entry := x4Entry(t, pluginFile2("upscale", "go", "v1.26.0"))
	srv, ts, fake, _ := upscaleWeb(t, "go", []contract.InstallPlugin{{Name: "upscale", State: contract.InstallInstalled}}, holding("box", contract.InstallInstalled, entry), taking("attic"))
	row := upscaleRow(t, ts)
	for _, want := range []string{
		`<form method="POST" action="/registry/remove?kind=model&amp;name=realesrgan-x4&amp;target=box" hx-post="/registry/remove?kind=model&amp;name=realesrgan-x4&amp;target=box" hx-confirm="Remove realesrgan-x4 from box?" data-confirm-ok="Remove" data-confirm-danger="Its files are deleted. upscale will not run until a worker has it.">`,
		`<button type="submit" class="chip do" title="Remove realesrgan-x4 from box">remove</button>`,
		`action="/registry/models?model=realesrgan-x4&amp;plugin=upscale" hx-post="/registry/models?model=realesrgan-x4&amp;plugin=upscale" hx-confirm="Install realesrgan-x4 on attic?" data-confirm-note="5 B, fetched from Hugging Face."`,
		`<input type="hidden" name="worker" value="attic"><button type="submit" class="chip do">install</button>`,
	} {
		if !strings.Contains(row, want) {
			t.Errorf("lacks %q: %s", want, row)
		}
	}
	if cell := cellFor(row, "monbooru"); strings.Contains(cell, "/registry/models") {
		t.Errorf("the model's actions are in the cell: %s", cell)
	}
	srv.fetches = served(t, []byte("hello"))
	postClosed(t, ts, srv, "/registry/models?plugin=upscale&model=realesrgan-x4", url.Values{"worker": {"attic"}})
	if jobs := waitJobs(t, srv); len(jobs) != 1 || jobs[0].Name != "realesrgan-x4" || jobs[0].Target != "attic" {
		t.Fatalf("jobs = %+v", jobs)
	}
	fake.mu.Lock()
	fake.st.Workers[1] = holding("attic", contract.InstallInstalled, entry)
	fake.got = nil
	fake.mu.Unlock()
	row = upscaleRow(t, ts)
	if line := modelLine(row); !strings.HasSuffix(line, "box installed remove attic installed remove") || !strings.Contains(row, `data-confirm-danger="Its files are deleted."`) {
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
	entry := x4Entry(t, pluginFile2("upscale", "go", "v1.26.0"))
	for _, state := range []string{contract.WorkerOffline, contract.WorkerPaused} {
		away := holding("box", contract.InstallInstalled, entry)
		away.State = state
		_, ts, _, _ := upscaleWeb(t, "go", []contract.InstallPlugin{{Name: "upscale", State: contract.InstallInstalled}}, away)
		row := upscaleRow(t, ts)
		if strings.Contains(row, "kind=model") || strings.Contains(row, "Remove realesrgan-x4 from box") {
			t.Errorf("%s: the model's [x] is offered: %s", state, modelLine(row))
		}
		if line := modelLine(row); !strings.Contains(line, "box installed, "+state) {
			t.Errorf("%s: %s", state, line)
		}
	}
}

func TestASendToOneWorkerLeavesTheOthersTheirButtons(t *testing.T) {
	srv, ts, _, _ := upscaleWeb(t, "go", []contract.InstallPlugin{{Name: "upscale", State: contract.InstallInstalled}}, taking("box"), taking("attic"), taking("cellar"))
	srv.fetches = served(t, []byte("other"))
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
	want := "box failed: model.onnx: checksum mismatch retry attic sending 40% cellar not installed install"
	var line string
	for range 200 {
		if line = modelLine(upscaleRow(t, ts)); strings.HasSuffix(line, want) {
			return
		}
		time.Sleep(10 * time.Millisecond)
	}
	t.Errorf("reads %q, want it to end in %q", line, want)
}

func TestAFailureHasItsWholeTextInItsTitle(t *testing.T) {
	failing := holding("box", contract.InstallFailing, x4Entry(t, pluginFile2("upscale", "go", "v1.26.0")))
	failing.Models[0].Reason = "libonnxruntime.so is too old"
	_, ts, _, _ := upscaleWeb(t, "go", []contract.InstallPlugin{{Name: "upscale", State: contract.InstallInstalled}}, failing)
	row := upscaleRow(t, ts)
	if !strings.Contains(row, `<span class="reg-st o-warn" title="failing: libonnxruntime.so is too old">failing: libonnxruntime.so is too old</span>`) {
		t.Errorf("the failure: %s", row)
	}
	if cell := cellFor(row, "monbooru"); !strings.Contains(cell, `<span class="reg-st status-dim" title="installed · stopped">installed · stopped</span>`) || !strings.Contains(cell, `<span class="reg-acts">`) {
		t.Errorf("the cell: %s", cell)
	}
}

func TestAFailureIsForgottenOnceItsWorkerHeldTheModelOrALaterSendWentWell(t *testing.T) {
	entry := x4Entry(t, pluginFile2("upscale", "go", "v1.26.0"))
	srv, ts, fake, _ := upscaleWeb(t, "python", []contract.InstallPlugin{{Name: "upscale", State: contract.InstallInstalled}}, taking("box"))
	srv.fetches = served(t, []byte("other"))
	postClosed(t, ts, srv, "/registry/models?plugin=upscale", url.Values{"worker": {"box"}})
	waitJobs(t, srv)
	if row := upscaleRow(t, ts); !strings.Contains(row, "failed: model.onnx: checksum mismatch") {
		t.Fatalf("after it failed: %s", row)
	}
	for _, w := range []monbooru.InstallWorker{holding("box", contract.InstallInstalled, entry), taking("box")} {
		fake.mu.Lock()
		fake.st.Workers[0] = w
		fake.mu.Unlock()
		if row := upscaleRow(t, ts); strings.Contains(row, "failed") {
			t.Errorf("box with %v: %s", w.Models, row)
		}
	}
	if row := upscaleRow(t, ts); !strings.Contains(row, ">not installed</span>") {
		t.Errorf("once removed: %s", row)
	}

	postClosed(t, ts, srv, "/registry/models?plugin=upscale", url.Values{"worker": {"box"}})
	waitJobs(t, srv)
	if row := upscaleRow(t, ts); !strings.Contains(row, "failed: ") {
		t.Fatalf("after it failed again: %s", row)
	}
	srv.transfers.Add(jobModel, "realesrgan-x4", "box", func(context.Context, registry.Report) error { return nil })
	waitJobs(t, srv)
	if row := upscaleRow(t, ts); strings.Contains(row, "failed") || !strings.Contains(row, ">not installed</span>") {
		t.Errorf("after a send that went well: %s", row)
	}
}

func TestNothingIsSentForAPluginWithdrawnOrUnsigned(t *testing.T) {
	srv, ts, fake, _ := upscaleWeb(t, "go", []contract.InstallPlugin{{Name: "upscale", State: contract.InstallInstalled}}, taking("box"))
	holdManifest(t, srv, map[string][]byte{"plugins/upscale.json": []byte("{}")})
	if row := upscaleRow(t, ts); !strings.Contains(modelLine(row), "box not yet signed by the registry") || strings.Contains(row, "/registry/models") {
		t.Errorf("unsigned: %s", row)
	}
	postClosed(t, ts, srv, "/registry/models?plugin=upscale", url.Values{"worker": {"box"}})
	holdManifest(t, srv, nil, manifest.Withdrawn{Kind: registry.KindPlugins, Name: "upscale"})
	if row := upscaleRow(t, ts); !strings.Contains(row, "withdrawn") || strings.Contains(row, "/registry/models") || strings.Contains(row, "reg-model") {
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
	plugin := bytes.Replace(pluginFile2("upscale", "go", "v1.26.0"), []byte(`"gated": false`), []byte(`"gated": true`), 1)
	tree := installTree(t)
	tree["plugins/upscale.json"] = &fstest.MapFile{Data: plugin}
	srv, ts := signedWeb(t, &installMonbooru{st: monbooru.InstallState{Allowed: true, Signed: true, Platform: "linux_amd64", Workers: []monbooru.InstallWorker{taking("box")}}}, tree)
	holdManifest(t, srv, map[string][]byte{"plugins/upscale.json": plugin})
	if row := upscaleRow(t, ts); !strings.HasSuffix(modelLine(row), "box needs a Hugging Face token set token") || strings.Contains(row, "/registry/models") || !strings.Contains(row, ">set token<") || !strings.Contains(row, ">install<") {
		t.Errorf("without a token: %s", row)
	}
}

func TestRemovingAPluginSaysItsModelStays(t *testing.T) {
	entry := x4Entry(t, pluginFile2("upscale", "go", "v1.26.0"))
	srv, ts, _, _ := upscaleWeb(t, "go", []contract.InstallPlugin{{Name: "upscale", State: contract.InstallInstalled}}, holding("box", contract.InstallInstalled, entry))
	const stays = "realesrgan-x4 stays on box."
	if row := html.UnescapeString(upscaleRow(t, ts)); !strings.Contains(row, `hx-confirm="Remove plugin upscale from monbooru?"`) || !strings.Contains(row, "Its files are deleted. Its tags, data and settings stay until you remove it in monbooru too. "+stays) {
		t.Errorf("the confirm: %s", row)
	}
	if row := upscaleRow(t, ts); strings.Contains(row, "Auto-Tagger") {
		t.Errorf("the confirm points to monbooru for what the model line does: %s", row)
	}
	resp := postForm(t, ts, srv, "/registry/remove?kind=plugins&name=upscale&target=monbooru", url.Values{})
	resp.Body.Close()
	if to, _ := url.QueryUnescape(resp.Header.Get("Location")); !strings.HasSuffix(to, "Removed upscale. "+stays+" Its tags, data and settings are still in monbooru: Settings, Plugins.") {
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
	entry := x4Entry(t, pluginFile2("upscale", "go", "v1.26.0"))
	srv, ts, fake, _ := upscaleWeb(t, "python", nil, taking("box"))
	srv.fetches = served(t, []byte("other"))
	postClosed(t, ts, srv, "/registry/models?plugin=upscale", url.Values{"worker": {"box"}})
	if jobs := waitJobs(t, srv); len(jobs) != 1 || jobs[0].State != registry.JobFailed {
		t.Fatalf("jobs = %+v", jobs)
	}
	fake.mu.Lock()
	fake.st.Workers[0] = holding("box", contract.InstallInstalled, entry)
	fake.mu.Unlock()
	if row := upscaleRow(t, ts); !strings.HasSuffix(modelLine(row), "box installed remove") {
		t.Errorf("the row: %s", row)
	}
}

func TestAModelWhosePluginWasWithdrawnGetsTheFileAlone(t *testing.T) {
	entry := x4Entry(t, pluginFile2("upscale", "go", "v1.26.0"))
	for name, c := range map[string]struct {
		differs []string
		files   []string
	}{
		"the same bytes":   {nil, nil},
		"one that changed": {[]string{"model.onnx"}, []string{"PUT /files/model.onnx", "POST /check"}},
	} {
		w := holding("box", contract.InstallInstalled, entry)
		w.Catalog = taggerList
		srv, ts, fake, _ := upscaleWeb(t, "python", nil, w)
		srv.fetches = served(t, []byte("hello"))
		fake.mu.Lock()
		fake.onRegistry = func(st *monbooru.InstallState) {
			e := entry
			e.Differs = c.differs
			st.Workers[0] = holding("box", contract.InstallInstalled, e)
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
	entry := x4Entry(t, pluginFile2("upscale", "go", "v1.26.0"))
	another := entry
	another.Registry = map[string]string{"other.json": strings.Repeat("e", 64)}
	byHand, changed := another, another
	byHand.Registry = nil
	changed.Scale = 2
	unlisted := holding("unlisted", contract.InstallInstalled, entry)
	unlisted.Catalog = taggerList
	srv, ts, fake, _ := upscaleWeb(t, "go", nil, taking("empty"), holding("has", contract.InstallInstalled, entry), holding("lacks", contract.InstallInstalled, another),
		holding("hand", contract.InstallInstalled, byHand), holding("changed", contract.InstallInstalled, changed), unlisted,
		holding("off", contract.InstallInstalled, another), holding("asleep", contract.InstallInstalled, another))
	fake.mu.Lock()
	fake.st.Workers[6].State, fake.st.Workers[7].State = contract.WorkerOffline, contract.WorkerAsleep
	fake.mu.Unlock()
	srv.fetches = served(t, nil)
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

func TestAWorkerThatRefusesThePluginsFileIsOfferedForNoneOfItsModels(t *testing.T) {
	plugin := pluginFile2("upscale", "python", "v1.26.0")
	plugin = []byte(strings.Split(string(plugin), `, "repo"`)[0] + "}")
	plugin = bytes.Replace(plugin, []byte(`"models": [{`), []byte(`"models": [{"name": "another-x2", "kind": "upscaler", "scale": 2, "description": "x2", "by": "someone", "files": [{"url": "`+hfFile+`", "filename": "model.onnx", "size": 5, "sha256": "`+hexSum([]byte("hello"))+`"}], "gated": false}, {`), 1)
	plugin = bytes.Replace(plugin, []byte(`"models": ["realesrgan-x4"]`), []byte(`"models": ["another-x2", "realesrgan-x4"]`), 1)
	box := taking("box")
	box.Models = []contract.InstallModel{{Name: "another-x2", State: contract.InstallInstalled}}
	tree := installTree(t)
	tree["plugins/upscale.json"] = &fstest.MapFile{Data: plugin}
	srv, ts := signedWeb(t, &installMonbooru{st: monbooru.InstallState{Allowed: true, Signed: true, Platform: "linux_amd64", Workers: []monbooru.InstallWorker{box, taking("attic")}}}, tree)
	holdManifest(t, srv, map[string][]byte{"plugins/upscale.json": plugin})
	row := upscaleRow(t, ts)
	if !strings.Contains(row, `name="worker" value="attic"`) || strings.Contains(row, `value="box"`) || strings.Count(row, `title="has a tagger named another-x2"`) != 2 {
		t.Errorf("the row: %s", row)
	}
}

func TestAWorkerThatIsAwaySaysSoOverAnOldFailure(t *testing.T) {
	srv, ts, fake, _ := upscaleWeb(t, "python", nil, taking("box"))
	srv.fetches = served(t, []byte("other"))
	postClosed(t, ts, srv, "/registry/models?plugin=upscale", url.Values{"worker": {"box"}})
	waitJobs(t, srv)
	if row := upscaleRow(t, ts); !strings.Contains(row, ">failed: model.onnx: checksum mismatch<") {
		t.Errorf("after it failed: %s", row)
	}
	failing := holding("box", contract.InstallFailing, x4Entry(t, pluginFile2("upscale", "go", "v1.26.0")))
	for _, w := range []monbooru.InstallWorker{taking("box"), failing} {
		for _, state := range []string{contract.WorkerOffline, contract.WorkerPaused} {
			w.State = state
			fake.mu.Lock()
			fake.st.Workers[0] = w
			fake.mu.Unlock()
			if row := upscaleRow(t, ts); !strings.Contains(modelLine(row), ", on: box "+state) || strings.Contains(row, "fail") {
				t.Errorf("%s: %s", state, row)
			}
		}
	}
}

func TestAnUpdateSaysWhichWorkerItStarts(t *testing.T) {
	old := x4Entry(t, pluginFile2("upscale", "go", "v1.26.0"))
	old.Files = []worker.CatalogFile{{URL: hfFile, Filename: "model.onnx", Size: 5, SHA256: strings.Repeat("d", 64)}}
	asleep := holding("attic", contract.InstallInstalled, old)
	asleep.State = contract.WorkerAsleep
	_, ts, _, _ := upscaleWeb(t, "python", nil, holding("box", contract.InstallInstalled, old), asleep)
	row := upscaleRow(t, ts)
	if !strings.Contains(row, `hx-confirm="Update realesrgan-x4 on box?" data-confirm-note="5 B, fetched from Hugging Face." data-confirm-ok`) || !strings.Contains(row, `hx-confirm="Update realesrgan-x4 on attic?" data-confirm-note="5 B, fetched from Hugging Face.`+"\nattic is started for it and billed while it runs.") {
		t.Errorf("the row: %s", row)
	}
}

func TestAnAsleepWorkerLastSeenOldIsOfferedTheModel(t *testing.T) {
	entry := x4Entry(t, pluginFile2("upscale", "go", "v1.26.0"))
	attic := taking("attic")
	attic.State = contract.WorkerAsleep
	attic.Catalog = []worker.CatalogEntry{{Name: "joytag", Files: []worker.CatalogFile{{Filename: "m"}}}}
	_, ts, _, _ := upscaleWeb(t, "go", []contract.InstallPlugin{{Name: "upscale", State: contract.InstallInstalled}}, holding("box", contract.InstallInstalled, entry), attic)
	line := modelLine(upscaleRow(t, ts))
	if strings.Contains(line, "needs monworker") || !strings.Contains(line, "attic not installed install") {
		t.Errorf("the line does not offer the model to attic: %s", line)
	}
}

func TestAWorkerThatCannotTakeAModelAnotherHoldsSaysWhy(t *testing.T) {
	entry := x4Entry(t, pluginFile2("upscale", "go", "v1.26.0"))
	for why, f := range map[string]func(*monbooru.InstallWorker){
		"offline":            func(w *monbooru.InstallWorker) { w.State = contract.WorkerOffline },
		"paused in monbooru": func(w *monbooru.InstallWorker) { w.State = contract.WorkerPaused },
		"read-only":          func(w *monbooru.InstallWorker) { w.Writable = false },
		"no space":           func(w *monbooru.InstallWorker) { w.FreeBytes = new(int64) },
		"needs monworker v1.1.0": func(w *monbooru.InstallWorker) {
			w.Catalog = []worker.CatalogEntry{{Name: "joytag", Files: []worker.CatalogFile{{Filename: "m"}}}}
		},
		"a tagger named realesrgan-x4": func(w *monbooru.InstallWorker) {
			w.Models = []contract.InstallModel{{Name: "realesrgan-x4", State: contract.InstallInstalled}}
		},
	} {
		attic := taking("attic")
		f(&attic)
		_, ts, _, _ := upscaleWeb(t, "go", []contract.InstallPlugin{{Name: "upscale", State: contract.InstallInstalled}}, holding("box", contract.InstallInstalled, entry), attic)
		if line := modelLine(upscaleRow(t, ts)); !strings.Contains(line, "attic") || !strings.Contains(line, why) {
			t.Errorf("%s: the line does not say it of attic: %s", why, line)
		}
	}
}

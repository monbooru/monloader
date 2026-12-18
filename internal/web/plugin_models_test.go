package web

import (
	"bytes"
	"fmt"
	"net/http"
	"net/http/httptest"
	"net/url"
	"slices"
	"strings"
	"testing"
	"testing/fstest"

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
	with := func(w monbooru.InstallWorker, f func(*monbooru.InstallWorker)) monbooru.InstallWorker {
		f(&w)
		return w
	}
	offline := func(w *monbooru.InstallWorker) { w.State = contract.WorkerOffline }
	const install, update = ">install its model<", ">update its model<"
	for name, c := range map[string]struct {
		workers []monbooru.InstallWorker
		state   string
		action  string
	}{
		"none":                  {nil, "on no worker: monbooru has none", ""},
		"one that can":          {[]monbooru.InstallWorker{taking("box")}, "on no worker", install},
		"on one":                {[]monbooru.InstallWorker{taking("attic"), holding("box", contract.InstallInstalled, entry)}, "on box", ""},
		"on two":                {[]monbooru.InstallWorker{holding("attic", contract.InstallInstalled, entry), holding("box", contract.InstallInstalled, entry)}, "on attic, box", ""},
		"on one offline":        {[]monbooru.InstallWorker{with(holding("box", contract.InstallInstalled, entry), offline)}, "on box (offline)", ""},
		"put there by hand":     {[]monbooru.InstallWorker{holding("box", contract.InstallInstalled, byHand)}, "on box", ""},
		"another file":          {[]monbooru.InstallWorker{holding("box", contract.InstallInstalled, old)}, "on box; changed in the registry", update},
		"another scale":         {[]monbooru.InstallWorker{holding("box", contract.InstallInstalled, scale)}, "on box; changed in the registry", update},
		"another file, offline": {[]monbooru.InstallWorker{with(holding("box", contract.InstallInstalled, old), offline)}, "on box (offline)", ""},
		"failing":               {[]monbooru.InstallWorker{holding("box", contract.InstallFailing, entry)}, "failing on box", install},
		"partly sent":           {[]monbooru.InstallWorker{holding("box", contract.InstallPartial, entry)}, "partial on box", install},
		"offline":               {[]monbooru.InstallWorker{with(taking("box"), offline)}, "on no worker: box is offline", ""},
		"paused":                {[]monbooru.InstallWorker{with(taking("box"), func(w *monbooru.InstallWorker) { w.State = contract.WorkerPaused })}, "on no worker: box is paused", ""},
		"too old": {[]monbooru.InstallWorker{with(taking("box"), func(w *monbooru.InstallWorker) {
			w.Catalog = []worker.CatalogEntry{{Name: "joytag", Files: []worker.CatalogFile{{Filename: "m"}}}}
		})},
			"on no worker: box needs monworker v1.1.0", ""},
		"read-only and full": {[]monbooru.InstallWorker{with(taking("attic"), func(w *monbooru.InstallWorker) { w.Writable = false }), with(taking("box"), func(w *monbooru.InstallWorker) { w.FreeBytes = new(int64) })},
			"on no worker: attic is read-only, box has no space", ""},
	} {
		for _, lang := range []string{"go", "python"} {
			t.Run(name+" "+lang, func(t *testing.T) {
				_, ts, _, _ := upscaleWeb(t, lang, []contract.InstallPlugin{{Name: "upscale", State: contract.InstallInstalled}}, c.workers...)
				row := upscaleRow(t, ts)
				for _, want := range []string{"runs realesrgan-x4 ", "· 5 B</span>", ">" + c.state + "</span>"} {
					if !strings.Contains(row, want) {
						t.Errorf("lacks %q: %s", want, row)
					}
				}
				for _, b := range []string{install, update} {
					if got := strings.Contains(row, b); got != (b == c.action) {
						t.Errorf("offers %s %v: %s", b, got, row)
					}
				}
			})
		}
	}
}

func TestTheRowWarnsOfAMissingModelOnceThePluginIsInstalled(t *testing.T) {
	const warns = `<span class="o-warn">on no worker</span>`
	_, ts, _, _ := upscaleWeb(t, "go", nil, taking("box"))
	if row := upscaleRow(t, ts); strings.Contains(row, warns) || strings.Contains(row, ">install its model<") || !strings.Contains(row, ">install<") {
		t.Errorf("not installed, its install sends both: %s", row)
	}
	_, ts, _, _ = upscaleWeb(t, "go", []contract.InstallPlugin{{Name: "upscale", State: contract.InstallInstalled}}, taking("box"))
	if row := upscaleRow(t, ts); !strings.Contains(row, warns) || !strings.Contains(row, ">install its model<") {
		t.Errorf("installed: %s", row)
	}
}

func TestAnInstallAsksWhichWorkerGetsTheModel(t *testing.T) {
	entry := x4Entry(t, pluginFile2("upscale", "go", "v1.26.0"))
	asleep := taking("attic")
	asleep.State, asleep.Writable = contract.WorkerAsleep, false
	off := taking("cellar")
	off.State = contract.WorkerOffline
	const choice = `<select id="reg-install-upscale-worker" name="worker">`
	for name, c := range map[string]struct {
		workers []monbooru.InstallWorker
		has     []string
		lacks   []string
	}{
		"one":           {[]monbooru.InstallWorker{taking("box"), off}, []string{"runs: realesrgan-x4 (5 B), sent to box\n", `name="worker" value="box"`}, []string{choice, "billed"}},
		"one on demand": {[]monbooru.InstallWorker{asleep}, []string{"sent to attic\n", "attic is started for it and billed while it runs."}, []string{choice}},
		"two": {[]monbooru.InstallWorker{taking("box"), asleep, off}, []string{choice + `<option value="box">box</option><option value="attic">attic</option></select>`, "Worker for realesrgan-x4",
			"runs: realesrgan-x4 (5 B)\n", "attic is started for it and billed"}, []string{"sent to"}},
		"none that can": {[]monbooru.InstallWorker{off}, []string{"runs: realesrgan-x4 (5 B), on no worker: cellar is offline\n"}, []string{choice, `name="worker"`}},
		"held by one":   {[]monbooru.InstallWorker{taking("attic"), holding("box", contract.InstallInstalled, entry)}, []string{"runs: realesrgan-x4 (5 B), on box\n"}, []string{choice, `name="worker"`}},
	} {
		_, ts, _, _ := upscaleWeb(t, "go", nil, c.workers...)
		row := upscaleRow(t, ts)
		for _, want := range append(c.has, "It is installed, not started") {
			if !strings.Contains(row, want) {
				t.Errorf("%s: lacks %q: %s", name, want, row)
			}
		}
		for _, no := range c.lacks {
			if strings.Contains(row, no) {
				t.Errorf("%s: has %q: %s", name, no, row)
			}
		}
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
	if row := upscaleRow(t, ts); !strings.Contains(row, `action="/registry/models?plugin=upscale" hx-confirm="Install realesrgan-x4 on box?" data-confirm-note="5 B, fetched from Hugging Face." data-confirm-ok="Install"`) {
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
	old.Files = []worker.CatalogFile{{URL: hfFile, Filename: "model.onnx", Size: 5, SHA256: strings.Repeat("d", 64)}}
	srv, ts, fake, _ := upscaleWeb(t, "go", []contract.InstallPlugin{{Name: "upscale", State: contract.InstallRunning}},
		holding("attic", contract.InstallInstalled, current), holding("box", contract.InstallInstalled, old), taking("cellar"))
	srv.fetches = served(t, []byte("other"))
	if row := upscaleRow(t, ts); !strings.Contains(row, `hx-confirm="Update realesrgan-x4 on box?"`) || !strings.Contains(row, `data-confirm-ok="Update"`) {
		t.Errorf("the row: %s", row)
	}
	postClosed(t, ts, srv, "/registry/models?plugin=upscale", url.Values{})
	if jobs := waitJobs(t, srv); len(jobs) != 1 || jobs[0].Target != "box" || jobs[0].State != registry.JobFailed || !strings.Contains(jobs[0].Reason, "checksum mismatch") {
		t.Fatalf("a wrong file: %+v", jobs)
	}
	fake.mu.Lock()
	base := "/api/v1/install/workers/box" + x4Routes
	if want := []string{"PUT /api/v1/install/manifest", "POST " + base + "/registry"}; !slices.Equal(fake.got, want) {
		t.Errorf("monbooru got %v", fake.got)
	}

	fake.st.Workers[1] = holding("box", contract.InstallInstalled, current)
	fake.got = nil
	fake.mu.Unlock()
	if row := upscaleRow(t, ts); !strings.Contains(row, "failed on box: model.onnx: checksum mismatch") || !strings.Contains(row, ">update its model<") {
		t.Errorf("after a send that failed: %s", row)
	}
	srv.fetches = served(t, []byte("hello"))
	postClosed(t, ts, srv, "/registry/models?plugin=upscale", url.Values{})
	if jobs := waitJobs(t, srv); len(jobs) != 2 || jobs[1].State != registry.JobDone {
		t.Fatalf("jobs = %+v", jobs)
	}
	fake.mu.Lock()
	if want := []string{"PUT /api/v1/install/manifest", "PUT " + base + "/files/model.onnx", "POST " + base + "/check"}; !slices.Equal(fake.got, want) {
		t.Errorf("monbooru got %v", fake.got)
	}
	fake.mu.Unlock()
	if row := upscaleRow(t, ts); !strings.Contains(row, ">on attic, box<") || strings.Contains(row, ">update its model<") {
		t.Errorf("once sent: %s", row)
	}
}

func TestNothingIsSentForAPluginWithdrawnOrUnsigned(t *testing.T) {
	srv, ts, fake, _ := upscaleWeb(t, "go", []contract.InstallPlugin{{Name: "upscale", State: contract.InstallInstalled}}, taking("box"))
	holdManifest(t, srv, map[string][]byte{"plugins/upscale.json": []byte("{}")})
	if row := upscaleRow(t, ts); !strings.Contains(row, "on no worker: not yet signed by the registry") || strings.Contains(row, "its model<") {
		t.Errorf("unsigned: %s", row)
	}
	postClosed(t, ts, srv, "/registry/models?plugin=upscale", url.Values{"worker": {"box"}})
	holdManifest(t, srv, nil, manifest.Withdrawn{Kind: registry.KindPlugins, Name: "upscale"})
	if row := upscaleRow(t, ts); !strings.Contains(row, "withdrawn") || strings.Contains(row, "its model<") || strings.Contains(row, "on no worker") {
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
	if row := upscaleRow(t, ts); !strings.Contains(row, "on no worker: it needs a Hugging Face token") || strings.Contains(row, "its model<") || !strings.Contains(row, ">options<") || !strings.Contains(row, ">install<") {
		t.Errorf("without a token: %s", row)
	}
}

func TestRemovingAPluginSaysItsModelStays(t *testing.T) {
	entry := x4Entry(t, pluginFile2("upscale", "go", "v1.26.0"))
	srv, ts, _, _ := upscaleWeb(t, "go", []contract.InstallPlugin{{Name: "upscale", State: contract.InstallInstalled}}, holding("box", contract.InstallInstalled, entry))
	if row := upscaleRow(t, ts); !strings.Contains(row, "Settings -> Plugins. realesrgan-x4 stays on box.") && !strings.Contains(row, "Settings -&gt; Plugins. realesrgan-x4 stays on box.") {
		t.Errorf("the confirm: %s", row)
	}
	resp := postForm(t, ts, srv, "/registry/remove?kind=plugins&name=upscale&target=monbooru", url.Values{})
	resp.Body.Close()
	if to, _ := url.QueryUnescape(resp.Header.Get("Location")); !strings.Contains(to, "Removed upscale from monbooru. realesrgan-x4 stays on box.") {
		t.Errorf("the flash: %s", to)
	}
}

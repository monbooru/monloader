package web

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"testing/fstest"
	"time"

	"github.com/monbooru/monloader/internal/config"
	"github.com/monbooru/monloader/internal/monbooru"
	"github.com/monbooru/monloader/internal/registry"
	"github.com/monbooru/monloader/internal/shared/contract"
	"github.com/monbooru/monloader/internal/shared/worker"
)

const okCSS = ":root { --bg: #101010; --fg: #eeeeee; }\n"

func installTree(t *testing.T) fstest.MapFS {
	tree := registryTree(t, "", "")
	tree["themes/mine/theme.json"] = &fstest.MapFile{Data: []byte(`{"format": 1, "description": "Mine", "by": "someone", "source": "https://github.com/x/mine"}`)}
	tree["themes/mine/theme.css"] = &fstest.MapFile{Data: []byte(okCSS)}
	tree["themes/mine/LICENSE"] = &fstest.MapFile{Data: []byte("x")}
	tree["themes/elsewhere/theme.json"] = &fstest.MapFile{Data: []byte(`{"format": 1, "description": "Elsewhere", "by": "someone", "source": "https://github.com/x/elsewhere"}`)}
	tree["taggers/wd-swinv2/model.json"] = &fstest.MapFile{Data: []byte(`{"version": 1, "description": "WD", "by": "someone", "files": [{"url": "https://huggingface.co/x/y/resolve/aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa/model.onnx", "filename": "model.onnx", "size": 5, "sha256": "` + strings.Repeat("a", 64) + `"}], "gated": false, "default_threshold": 0.35}`)}
	return tree
}

type installMonbooru struct {
	mu     sync.Mutex
	st     monbooru.InstallState
	status int
	got    []string
	body   map[string][]byte

	taggerRules string
}

func (f *installMonbooru) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	f.mu.Lock()
	defer f.mu.Unlock()
	switch {
	case r.URL.Path == "/api/v1/install" && f.status != 0:
		w.WriteHeader(f.status)
	case r.URL.Path == "/api/v1/install":
		_ = json.NewEncoder(w).Encode(f.st)
	case r.URL.Path == "/api/v1/tagger/rules":
		_, _ = w.Write([]byte(f.taggerRules))
	case strings.HasPrefix(r.URL.Path, "/api/v1/install/"):
		data, _ := io.ReadAll(r.Body)
		f.got = append(f.got, r.Method+" "+r.URL.Path)
		if f.body == nil {
			f.body = map[string][]byte{}
		}
		f.body[r.URL.Path] = data
		if strings.HasSuffix(r.URL.Path, "/check") {
			_, _ = w.Write([]byte(`{"ok": true}`))
			return
		}
		w.WriteHeader(http.StatusNoContent)
	default:
		w.WriteHeader(http.StatusNotFound)
	}
}

func installWeb(t *testing.T, fake *installMonbooru) (*Server, *httptest.Server) {
	t.Helper()
	mb := httptest.NewServer(fake)
	t.Cleanup(mb.Close)
	old := releaseRegistry
	releaseRegistry = installTree(t)
	t.Cleanup(func() { releaseRegistry = old })
	srv := newWebServer(t, mb.URL, "")
	pairMB(t, srv)
	mustUpdate(t, srv, func(c *config.Config) { c.Registry.CheckOnOpen = false })
	srv.reg.Reread()
	return srv, newTestServer(t, srv)
}

func cellOf(body, row string) string {
	i := strings.Index(body, `id="reg-`+row+`"`)
	if i < 0 {
		return ""
	}
	j := strings.Index(body[i:], "</tr>")
	return body[i : i+j]
}

func TestThemesInstallIntoMonloaderAndShowEachAppsState(t *testing.T) {
	fake := &installMonbooru{st: monbooru.InstallState{Allowed: true, Themes: []contract.InstallTheme{{Name: "dark", Builtin: true}}}}
	srv, ts := installWeb(t, fake)
	_, body := get(t, ts, "/registry?view=themes")
	if row := cellOf(body, "mine"); strings.Count(row, ">install<") != 2 {
		t.Fatalf("mine offers no install to each app: %s", row)
	}
	if row := cellOf(body, "elsewhere"); strings.Contains(row, ">install<") || !strings.Contains(row, "link") || !strings.Contains(row, "https://github.com/x/elsewhere") {
		t.Errorf("a link theme: %s", row)
	}
	postClosed(t, ts, srv, "/registry/install?kind=themes&name=mine&target=monloader", url.Values{})
	postClosed(t, ts, srv, "/registry/install?kind=themes&name=mine&target=monbooru", url.Values{})
	for i := 0; i < 100 && srv.transfers.Busy(); i++ {
		time.Sleep(20 * time.Millisecond)
	}
	if data, err := os.ReadFile(filepath.Join(srv.themesDir(), "mine", "theme.css")); err != nil || string(data) != okCSS {
		t.Fatalf("monloader's copy: %v", err)
	}
	_, body = get(t, ts, "/settings")
	if !strings.Contains(body, ">mine<") {
		t.Error("the theme is not in monloader's picker")
	}
	fake.mu.Lock()
	if len(fake.got) != 1 || fake.got[0] != "PUT /api/v1/install/themes/mine" {
		t.Errorf("monbooru got %v", fake.got)
	}
	fake.mu.Unlock()
	mustUpdate(t, srv, func(c *config.Config) { c.Server.Theme = "mine" })
	resp := postForm(t, ts, srv, "/registry/remove?kind=themes&name=mine&target=monloader", url.Values{})
	resp.Body.Close()
	if loc, _ := url.QueryUnescape(resp.Header.Get("Location")); !strings.Contains(loc, "the theme in use") {
		t.Errorf("removing the theme in use: %s", loc)
	}
}

func TestATaggersCellReadsEveryStateOfTheWorker(t *testing.T) {
	sum := strings.Repeat("a", 64)
	cat := func(hash string) []worker.CatalogEntry {
		return []worker.CatalogEntry{{Name: "wd-swinv2", Files: []worker.CatalogFile{{URL: "https://huggingface.co/x/model.onnx", Filename: "model.onnx", Size: 5, SHA256: hash}}}}
	}
	small := int64(1)
	workers := []monbooru.InstallWorker{
		{Name: "installed", State: "online", Writable: true, Catalog: cat(sum), Models: []contract.InstallModel{{Name: "wd-swinv2", State: "installed", Enabled: true}}},
		{Name: "partial", State: "online", Writable: true, Catalog: cat(sum), Models: []contract.InstallModel{{Name: "wd-swinv2", State: "partial"}}},
		{Name: "failing", State: "online", Writable: true, Catalog: cat(sum), Models: []contract.InstallModel{{Name: "wd-swinv2", State: "failing", Reason: "tagged nothing"}}},
		{Name: "fresh", State: "online", Writable: true, Catalog: cat(sum)},
		{Name: "full", State: "online", Writable: true, FreeBytes: &small, Catalog: cat(sum)},
		{Name: "readonly", State: "online", Catalog: cat(sum)},
		{Name: "off", State: "offline", Catalog: cat(sum)},
		{Name: "held", State: "paused", Catalog: cat(sum)},
		{Name: "sleepy", State: "asleep", Catalog: cat(sum)},
		{Name: "old", State: "online", Writable: true, Catalog: cat("")},
		{Name: "oldlist", State: "online", Writable: true, Catalog: []worker.CatalogEntry{{Name: "joytag", Files: []worker.CatalogFile{{Filename: "model.onnx"}}}}},
		{Name: "oldkept", State: "online", Writable: true, Catalog: cat(""), Models: []contract.InstallModel{{Name: "wd-swinv2", State: "installed"}}},
		{Name: "other", State: "online", Writable: true},
	}
	srv, ts := installWeb(t, &installMonbooru{st: monbooru.InstallState{Allowed: true, Workers: workers}})
	_ = srv
	_, body := get(t, ts, "/registry?view=taggers")
	row := cellOf(body, "wd-swinv2")
	if !strings.Contains(row, `WD <span class="status-dim reg-size">· 5 B</span>`) {
		t.Errorf("the row does not say what the files weigh: %s", row)
	}
	for name, want := range map[string]string{
		"installed": "installed, enabled", "partial": ">retry<", "failing": "failing tagged nothing", "fresh": ">install<",
		"full": "no space", "readonly": "read-only", "off": "offline", "held": "paused", "sleepy": "is started for the install and billed while it runs",
		"old": "needs monworker v1.1.0", "oldlist": "needs monworker v1.1.0", "oldkept": "installed", "other": "not in this worker&#39;s list",
	} {
		i := strings.Index(row, `data-label="`+name+`"`)
		if i < 0 {
			t.Errorf("no cell for %s", name)
			continue
		}
		cell := row[i:]
		if j := strings.Index(cell, "</td>"); j >= 0 {
			cell = cell[:j]
		}
		if !strings.Contains(cell, want) {
			t.Errorf("%s: %q lacks %q", name, cell, want)
		}
		if name == "oldkept" && strings.Contains(cell, "/registry/remove") {
			t.Errorf("a worker without the remove route offers [x]: %q", cell)
		}
	}
}

func TestTheBannersSayWhyNothingInstalls(t *testing.T) {
	for want, fake := range map[string]*installMonbooru{
		"Installing needs monbooru v1.26.0": {status: http.StatusNotFound},
		"The installs switch is off":        {st: monbooru.InstallState{Allowed: false}},
		"monbooru has no worker":            {st: monbooru.InstallState{Allowed: true}},
	} {
		_, ts := installWeb(t, fake)
		_, body := get(t, ts, "/registry?view=taggers")
		if !strings.Contains(body, want) {
			t.Errorf("no banner %q", want)
		}
		if row := cellOf(body, "wd-swinv2"); !strings.Contains(row, "WD") || !strings.Contains(row, "someone") || strings.Contains(row, ">install<") {
			t.Errorf("under %q the tagger is not listed alone: %q", want, row)
		}
	}
}

type roundTrip func(*http.Request) (*http.Response, error)

func (f roundTrip) RoundTrip(r *http.Request) (*http.Response, error) { return f(r) }

func toLocal(srv *httptest.Server) *http.Client {
	u, _ := url.Parse(srv.URL)
	return &http.Client{Transport: roundTrip(func(r *http.Request) (*http.Response, error) {
		r = r.Clone(r.Context())
		r.URL.Scheme, r.URL.Host = u.Scheme, u.Host
		return http.DefaultTransport.RoundTrip(r)
	})}
}

const hfFile = "https://huggingface.co/x/y/resolve/0123456789abcdef0123456789abcdef01234567/model.onnx"

func TestATaggerIsDownloadedSentAndChecked(t *testing.T) {
	weights := []byte("hello")
	h := sha256.Sum256(weights)
	sum := hex.EncodeToString(h[:])
	files := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { _, _ = w.Write(weights) }))
	t.Cleanup(files.Close)
	fake := &installMonbooru{st: monbooru.InstallState{Allowed: true, Workers: []monbooru.InstallWorker{{Name: "local", State: "online", Writable: true,
		Catalog: []worker.CatalogEntry{{Name: "wd-swinv2", Files: []worker.CatalogFile{{URL: hfFile, Filename: "model.onnx", Size: 5, SHA256: sum}}}}}}}}
	srv, ts := installWeb(t, fake)
	srv.fetches = toLocal(files)
	postClosed(t, ts, srv, "/registry/install?kind=taggers&name=wd-swinv2&target=local", url.Values{})
	for i := 0; i < 200 && srv.transfers.Busy(); i++ {
		time.Sleep(20 * time.Millisecond)
	}
	jobs := srv.transfers.Jobs()
	if len(jobs) != 1 || jobs[0].State != registry.JobDone {
		t.Fatalf("jobs = %+v", jobs)
	}
	fake.mu.Lock()
	defer fake.mu.Unlock()
	if len(fake.got) != 2 || fake.got[0] != "PUT /api/v1/install/workers/local/models/wd-swinv2/files/model.onnx" || !strings.HasSuffix(fake.got[1], "/check") {
		t.Errorf("monbooru got %v", fake.got)
	}
	if string(fake.body["/api/v1/install/workers/local/models/wd-swinv2/files/model.onnx"]) != "hello" {
		t.Error("the file sent is not the one downloaded")
	}
	if _, err := os.Stat(filepath.Join(srv.downloadDir(), sum)); err != nil {
		t.Error("the verified file is not kept for a second install")
	}
}

func pluginFile(name, lang string) []byte {
	return []byte(`{"format": 1, "description": "` + name + `", "by": "someone", "source": "https://github.com/x/` + name + `", "language": "` + lang + `", "contract": 1, "monbooru": "v1.22.1", "asks": ["read", "write"], "adds": "two buttons", "repo": "https://github.com/x/` + name + `", "path": "p", "commit": "` + strings.Repeat("a", 40) + `", "assets": {"linux_amd64": {"url": "https://github.com/monbooru/registry/releases/download/plugin-` + name + `-aaaaaaaaaaaa/` + name + `.tar.gz", "size": 5, "sha256": "` + strings.Repeat("b", 64) + `"}}}`)
}

func TestAPluginsCellReadsEveryState(t *testing.T) {
	tree := installTree(t)
	names := []string{"fresh", "idle", "busy", "halted", "broken", "pending", "unlisted"}
	for _, n := range names {
		tree["plugins/"+n+".json"] = &fstest.MapFile{Data: pluginFile(n, "go")}
	}
	tree["plugins/scripted.json"] = &fstest.MapFile{Data: []byte(`{"format": 1, "description": "scripted", "by": "someone", "source": "https://github.com/x/scripted", "language": "python", "contract": 1, "monbooru": "v1.22.1", "asks": ["read"], "adds": "a tag cloud"}`)}
	listed := map[string]contract.PluginAsset{}
	for _, n := range names[:6] {
		listed[n] = contract.PluginAsset{URL: "https://github.com/x/" + n + ".tar.gz", Size: 5, SHA256: strings.Repeat("b", 64)}
	}
	st := monbooru.InstallState{Allowed: true, ListedPlugins: listed, Plugins: []contract.InstallPlugin{
		{Name: "idle", State: "installed"}, {Name: "busy", State: "running"}, {Name: "halted", State: "stopped"},
		{Name: "broken", State: "failing", Reason: "exits at once"}, {Name: "pending", State: "waiting"},
	}}
	mb := httptest.NewServer(&installMonbooru{st: st})
	t.Cleanup(mb.Close)
	old := releaseRegistry
	releaseRegistry = tree
	t.Cleanup(func() { releaseRegistry = old })
	srv := newWebServer(t, mb.URL, "")
	pairMB(t, srv)
	mustUpdate(t, srv, func(c *config.Config) { c.Registry.CheckOnOpen = false })
	srv.reg.Reread()
	ts := newTestServer(t, srv)
	_, body := get(t, ts, "/registry?view=plugins")
	for name, want := range map[string]string{
		"fresh": "two buttons. It is installed, not started", "idle": "installed", "busy": "running", "halted": "stopped",
		"broken": "failing exits at once", "pending": "waiting for approval", "unlisted": "not in this monbooru&#39;s release", "scripted": "repository link",
	} {
		if row := cellOf(body, name); !strings.Contains(row, want) {
			t.Errorf("%s: %q lacks %q", name, row, want)
		}
	}
	if row := cellOf(body, "busy"); strings.Contains(row, ">remove<") {
		t.Error("a running plugin offers remove")
	}
	if row := cellOf(body, "scripted"); strings.Contains(row, ">install<") || !strings.Contains(row, "https://github.com/x/scripted") {
		t.Errorf("a plugin that is not Go: %s", row)
	}
}

func TestAPluginIsFetchedAndSent(t *testing.T) {
	asset := []byte("tarball")
	h := sha256.Sum256(asset)
	sum := hex.EncodeToString(h[:])
	files := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { _, _ = w.Write(asset) }))
	t.Cleanup(files.Close)
	tree := installTree(t)
	tree["plugins/simple-edit.json"] = &fstest.MapFile{Data: pluginFile("simple-edit", "go")}
	fake := &installMonbooru{st: monbooru.InstallState{Allowed: true, ListedPlugins: map[string]contract.PluginAsset{"simple-edit": {URL: registry.DefaultHome + "/releases/download/plugin-simple-edit-aaaaaaaaaaaa/a.tar.gz", Size: int64(len(asset)), SHA256: sum}}}}
	mb := httptest.NewServer(fake)
	t.Cleanup(mb.Close)
	old := releaseRegistry
	releaseRegistry = tree
	t.Cleanup(func() { releaseRegistry = old })
	srv := newWebServer(t, mb.URL, "")
	pairMB(t, srv)
	srv.reg.Reread()
	srv.fetches = toLocal(files)
	ts := newTestServer(t, srv)
	postClosed(t, ts, srv, "/registry/install?kind=plugins&name=simple-edit&target=monbooru", url.Values{})
	for i := 0; i < 100 && srv.transfers.Busy(); i++ {
		time.Sleep(20 * time.Millisecond)
	}
	fake.mu.Lock()
	defer fake.mu.Unlock()
	if len(fake.got) != 1 || fake.got[0] != "PUT /api/v1/install/plugins/simple-edit" || string(fake.body["/api/v1/install/plugins/simple-edit"]) != "tarball" {
		t.Errorf("monbooru got %v", fake.got)
	}
}

func TestAnInstalledThemeCanBeRemovedFromEachApp(t *testing.T) {
	fake := &installMonbooru{st: monbooru.InstallState{Allowed: true, Themes: []contract.InstallTheme{{Name: "dark", Builtin: true}, {Name: "mine", SHA256: cssSum([]byte(okCSS))}}}}
	srv, ts := installWeb(t, fake)
	postClosed(t, ts, srv, "/registry/install?kind=themes&name=mine&target=monloader", url.Values{})
	for i := 0; i < 100 && srv.transfers.Busy(); i++ {
		time.Sleep(20 * time.Millisecond)
	}
	_, body := get(t, ts, "/registry?view=themes")
	row := cellOf(body, "mine")
	if strings.Count(row, "/registry/remove?kind=themes") != 2 || !strings.Contains(row, `hx-confirm="Remove theme mine from monloader?"`) {
		t.Fatalf("an installed theme offers no remove in each app: %s", row)
	}
	mustUpdate(t, srv, func(c *config.Config) { c.Server.Theme = "mine" })
	_, body = get(t, ts, "/registry?view=themes")
	if row := cellOf(body, "mine"); strings.Count(row, "/registry/remove?kind=themes") != 1 || !strings.Contains(row, "in use") {
		t.Errorf("the theme in use offers a remove: %s", row)
	}
	mustUpdate(t, srv, func(c *config.Config) { c.Server.Theme = "" })
	if err := os.WriteFile(filepath.Join(srv.themesDir(), "bare.css"), []byte(okCSS), 0o644); err != nil {
		t.Fatal(err)
	}
	postClosed(t, ts, srv, "/registry/remove?kind=themes&name=bare&target=monloader", url.Values{})
	if _, err := os.Stat(filepath.Join(srv.themesDir(), "bare.css")); !os.IsNotExist(err) {
		t.Errorf("a theme that is one .css file stays after its remove: %v", err)
	}
}

func TestTheShareListsYourTaggerMappingsFromMonbooru(t *testing.T) {
	fake := &installMonbooru{taggerRules: `{"rules":[{"set":"","tagger":"wd-swinv2","label":"monochrome","category":"medium"},{"set":"","tagger":"wd-swinv2","label":"watermark"}]}`}
	srv, ts := installWeb(t, fake)
	_, body := get(t, ts, "/rules/share")
	for _, want := range []string{"label monochrome to medium", "drop label watermark", "tagger wd-swinv2, from monbooru"} {
		if !strings.Contains(body, want) {
			t.Errorf("the share page lacks %q", want)
		}
	}
	resp := postForm(t, ts, srv, "/rules/share", url.Values{"name": {"mine"}, "description": {"Mine"}, "by": {"me"}, "rule": {"0", "1"}})
	file := readBody(t, resp)
	for _, want := range []string{`&#34;tagger&#34;: &#34;wd-swinv2&#34;, &#34;label&#34;: &#34;monochrome&#34;, &#34;category&#34;: &#34;medium&#34;`, `&#34;label&#34;: &#34;watermark&#34;, &#34;drop&#34;: true`} {
		if !strings.Contains(file, want) {
			t.Errorf("the built file lacks %s:\n%s", want, file)
		}
	}
}

func TestTheShareFromMonbooruTicksOnlyItsMappings(t *testing.T) {
	fake := &installMonbooru{taggerRules: `{"rules":[{"set":"","tagger":"wd-swinv2","label":"monochrome","category":"medium"}]}`}
	srv, ts := installWeb(t, fake)
	postClosed(t, ts, srv, "/rules", rulesForm([4]string{"drop", "tagme", "", ""}))
	ticked := func(body string) []string {
		var out []string
		for _, part := range strings.Split(body, `<label class="share-rule">`)[1:] {
			if strings.Contains(part[:strings.Index(part, ">")], " checked") {
				out = append(out, part[strings.Index(part, `class="what">`)+13:strings.Index(part, "</span>")])
			}
		}
		return out
	}
	_, body := get(t, ts, "/rules/share")
	if got := ticked(body); !slices.Equal(got, []string{"drop tagme", "label monochrome to medium"}) {
		t.Errorf("your share ticks %v", got)
	}
	_, body = get(t, ts, "/rules/share?from=monbooru")
	if got := ticked(body); !slices.Equal(got, []string{"label monochrome to medium"}) {
		t.Errorf("from monbooru ticks %v", got)
	}
	if !strings.Contains(body, `<span class="share-ticked">1</span> of 2 ticked · only your tagger mappings from monbooru start ticked`) {
		t.Errorf("the count line: %q", truncate(body))
	}
}

func TestACanceledInstallGoesBackToItsPlainCell(t *testing.T) {
	sum := strings.Repeat("a", 64)
	fake := &installMonbooru{st: monbooru.InstallState{Allowed: true, Workers: []monbooru.InstallWorker{{Name: "local", State: "online", Writable: true,
		Catalog: []worker.CatalogEntry{{Name: "wd-swinv2", Files: []worker.CatalogFile{{URL: "https://huggingface.co/x/model.onnx", Filename: "model.onnx", Size: 5, SHA256: sum}}}}}}}}
	srv, ts := installWeb(t, fake)
	job, _ := srv.transfers.Add(registry.KindTaggers, "wd-swinv2", "local", func(ctx context.Context, report registry.Report) error {
		report("downloading", 10)
		<-ctx.Done()
		return ctx.Err()
	})
	for i := 0; i < 100 && srv.transfers.Jobs()[0].State != registry.JobRunning; i++ {
		time.Sleep(10 * time.Millisecond)
	}
	_, body := get(t, ts, "/registry?view=taggers")
	if !strings.Contains(body, `/registry/jobs/`+strconv.Itoa(job.ID)+`/cancel`) || !strings.Contains(body, `name="view" value="taggers"`) {
		t.Fatalf("the cancel form does not come back to the view: %s", truncate(body))
	}
	resp := postForm(t, ts, srv, "/registry/jobs/"+strconv.Itoa(job.ID)+"/cancel", url.Values{"view": {"taggers"}})
	resp.Body.Close()
	if loc := resp.Header.Get("Location"); loc != "/registry?view=taggers" {
		t.Errorf("a cancel goes to %q", loc)
	}
	for i := 0; i < 100 && srv.transfers.Busy(); i++ {
		time.Sleep(10 * time.Millisecond)
	}
	_, body = get(t, ts, "/registry?view=taggers")
	if row := cellOf(body, "wd-swinv2"); !strings.Contains(row, ">install<") || strings.Contains(row, "failed") || strings.Contains(row, "canceled") {
		t.Errorf("after a cancel the cell reads %q", row)
	}
}

func TestAnEndedInstallAndARemoveSayHowTheyWent(t *testing.T) {
	srv, ts := installWeb(t, &installMonbooru{st: monbooru.InstallState{Allowed: true}})
	postClosed(t, ts, srv, "/registry/install?kind=themes&name=mine&target=monloader", url.Values{})
	srv.transfers.Add(registry.KindThemes, "elsewhere", targetMonbooru, func(context.Context, registry.Report) error { return errors.New("monbooru said no.") })
	for i := 0; i < 100 && srv.transfers.Busy(); i++ {
		time.Sleep(20 * time.Millisecond)
	}
	_, body := get(t, ts, "/registry?view=themes")
	for _, want := range []string{`<div class="flash flash-ok">Installed mine in monloader.</div>`, `<div class="flash flash-err">Could not install elsewhere in monbooru: monbooru said no.</div>`} {
		if !strings.Contains(body, want) {
			t.Errorf("the page lacks %q", want)
		}
	}
	if _, body = get(t, ts, "/registry?view=themes"); strings.Contains(body, "Installed mine") {
		t.Error("an outcome shows twice")
	}
	resp := postForm(t, ts, srv, "/registry/remove?kind=themes&name=mine&target=monloader", url.Values{})
	resp.Body.Close()
	loc, _ := url.Parse(resp.Header.Get("Location"))
	if loc.Query().Get("view") != "themes" || loc.Query().Get("msg") != "Removed mine from monloader." || loc.Query().Get("kind") != "ok" {
		t.Errorf("a remove goes to %q", loc)
	}
	if _, body := get(t, ts, loc.String()); !strings.Contains(body, `data-canonical-url="/registry?view=themes"`) {
		t.Error("the flash's address leaves the view")
	}
}

func TestWritingAFolderLeavesOneNamedAfterItAndOld(t *testing.T) {
	dir := t.TempDir()
	for _, name := range []string{"blue.old", "blue", "blue"} {
		if err := writeFolder(dir, name, map[string][]byte{"theme.css": []byte(name)}); err != nil {
			t.Fatal(err)
		}
	}
	for _, name := range []string{"blue", "blue.old"} {
		if data, err := os.ReadFile(filepath.Join(dir, name, "theme.css")); err != nil || string(data) != name {
			t.Errorf("%s/theme.css = %q, %v", name, data, err)
		}
	}
	if err := writeFolder(dir, "x", map[string][]byte{"../y": nil}); err == nil {
		t.Error("a file name with a separator was written")
	}
}

func TestAnInstallFetchesOnlyFromTheHostsItExpects(t *testing.T) {
	var asked atomic.Int32
	files := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { asked.Add(1) }))
	t.Cleanup(files.Close)
	sum := strings.Repeat("a", 64)
	tagger := func(u string) monbooru.InstallState {
		return monbooru.InstallState{Allowed: true, Workers: []monbooru.InstallWorker{{Name: "local", State: "online", Writable: true,
			Catalog: []worker.CatalogEntry{{Name: "wd-swinv2", Files: []worker.CatalogFile{{URL: u, Filename: "model.onnx", Size: 5, SHA256: sum}}}}}}}
	}
	for _, u := range []string{files.URL + "/model.onnx", "http://huggingface.co/x/y/resolve/0123456789abcdef0123456789abcdef01234567/model.onnx", "https://evil.example/x/y/resolve/0123456789abcdef0123456789abcdef01234567/model.onnx"} {
		srv, ts := installWeb(t, &installMonbooru{st: tagger(u)})
		postClosed(t, ts, srv, "/registry/install?kind=taggers&name=wd-swinv2&target=local", url.Values{})
		for i := 0; i < 100 && srv.transfers.Busy(); i++ {
			time.Sleep(20 * time.Millisecond)
		}
		if jobs := srv.transfers.Jobs(); len(jobs) != 1 || !strings.Contains(jobs[0].Reason, "is not a Hugging Face file") {
			t.Errorf("%s: %+v", u, jobs)
		}
	}
	for _, u := range []string{files.URL + "/a.tar.gz", "http://github.com/monbooru/registry/releases/download/p/a.tar.gz", "https://github.com/someone/else/releases/download/p/a.tar.gz", registry.DefaultHome + "/releases/download/../../../x/a.tar.gz"} {
		if registry.PluginAssetURL(u, registry.DefaultHome) {
			t.Errorf("%s passes", u)
		}
	}
	if asked.Load() != 0 {
		t.Error("an address off the expected hosts was fetched")
	}
}

func TestWithInstallsNotOfferedATaggerOrAPluginPostIsRefused(t *testing.T) {
	fake := &installMonbooru{st: monbooru.InstallState{Allowed: true, Workers: []monbooru.InstallWorker{{Name: "local", State: "online", Writable: true,
		Models: []contract.InstallModel{{Name: "wd-swinv2", State: "installed"}}}}}}
	srv, ts := installWeb(t, fake)
	mustUpdate(t, srv, func(c *config.Config) { c.Registry.Install = false })
	for _, path := range []string{
		"/registry/install?kind=taggers&name=wd-swinv2&target=local",
		"/registry/remove?kind=taggers&name=wd-swinv2&target=local",
		"/registry/install?kind=plugins&name=simple-edit&target=monbooru",
		"/registry/remove?kind=plugins&name=simple-edit&target=monbooru",
	} {
		if resp := postClosed(t, ts, srv, path, url.Values{}); resp.StatusCode != http.StatusNotFound {
			t.Errorf("%s answered %d", path, resp.StatusCode)
		}
	}
	if jobs := srv.transfers.Jobs(); len(jobs) != 0 {
		t.Errorf("jobs = %+v", jobs)
	}
	fake.mu.Lock()
	defer fake.mu.Unlock()
	if len(fake.got) != 0 {
		t.Errorf("monbooru got %v", fake.got)
	}
}

func TestAThemeInUseIsOfferedItsUpdateAndNoRemove(t *testing.T) {
	fake := &installMonbooru{st: monbooru.InstallState{Allowed: true, Themes: []contract.InstallTheme{{Name: "mine", SHA256: cssSum([]byte("old")), Active: true}}}}
	srv, ts := installWeb(t, fake)
	if err := writeFolder(srv.themesDir(), "mine", map[string][]byte{"theme.css": []byte(":root { --bg: #000000; }\n")}); err != nil {
		t.Fatal(err)
	}
	mustUpdate(t, srv, func(c *config.Config) { c.Server.Theme = "mine" })
	_, body := get(t, ts, "/registry?view=themes")
	row := cellOf(body, "mine")
	if strings.Count(row, ">update<") != 2 || strings.Count(row, "in use") != 2 || strings.Contains(row, "/registry/remove?") {
		t.Errorf("an outdated theme in use: %s", row)
	}
}

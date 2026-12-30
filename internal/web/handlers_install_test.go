package web

import (
	"bytes"
	"context"
	"crypto/ed25519"
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"html"
	"io"
	"log"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"testing/fstest"
	"time"

	"github.com/monbooru/monloader/internal/config"
	"github.com/monbooru/monloader/internal/installer"
	"github.com/monbooru/monloader/internal/registry"
	"github.com/monbooru/monloader/internal/sets"
	wireinstall "github.com/monbooru/monwire/install"
	wireregistry "github.com/monbooru/monwire/registry"
	"github.com/monbooru/monwire/worker"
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
	mu             sync.Mutex
	st             wireinstall.View
	status         int
	got            []string
	body           map[string][]byte
	taggerRules    string
	manifestStatus int
	manifestAnswer string
	registryStatus int
	registryAnswer string
	stopStatus     int
	onRegistry     func(st *wireinstall.View)
	onState        func(st *wireinstall.View)
}

func (f *installMonbooru) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	f.mu.Lock()
	defer f.mu.Unlock()
	switch {
	case r.URL.Path == "/api/v1/install" && f.status != 0:
		w.WriteHeader(f.status)
	case r.URL.Path == "/api/v1/install":
		st := f.st
		if hook := f.onState; hook != nil {
			f.onState = nil
			hook(&f.st)
		}
		_ = json.NewEncoder(w).Encode(st)
	case r.URL.Path == "/api/v1/tagger/rules":
		_, _ = w.Write([]byte(f.taggerRules))
	case strings.HasPrefix(r.URL.Path, "/api/v1/install/"):
		data, _ := io.ReadAll(r.Body)
		f.got = append(f.got, r.Method+" "+r.URL.Path)
		if f.body == nil {
			f.body = map[string][]byte{}
		}
		f.body[r.URL.Path] = data
		if r.URL.Path == "/api/v1/install/manifest" && f.manifestStatus != 0 {
			w.WriteHeader(f.manifestStatus)
			_, _ = w.Write([]byte(f.manifestAnswer))
			return
		}
		if strings.HasSuffix(r.URL.Path, "/registry") && f.registryStatus != 0 {
			w.WriteHeader(f.registryStatus)
			_, _ = w.Write([]byte(f.registryAnswer))
			return
		}
		if strings.HasSuffix(r.URL.Path, "/stop") && f.stopStatus != 0 {
			w.WriteHeader(f.stopStatus)
			return
		}
		if strings.HasSuffix(r.URL.Path, "/registry") && f.onRegistry != nil {
			f.onRegistry(&f.st)
		}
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
	return signedWeb(t, fake, installTree(t))
}

func askOf(body, row string) string {
	i := strings.Index(body, `<dialog id="reg-install-`+row+`" class="reg-ask">`)
	if i < 0 {
		return ""
	}
	j := strings.Index(body[i:], "</dialog>")
	return body[i : i+j]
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
	fake := &installMonbooru{st: wireinstall.View{Allowed: true, Themes: []wireinstall.Theme{{Name: "dark", Builtin: true}}}}
	srv, ts := installWeb(t, fake)
	_, body := get(t, ts, "/registry?view=themes")
	if row := cellOf(body, "mine"); strings.Count(row, ">Install<") != 2 {
		t.Fatalf("mine offers no install to each app: %s", row)
	}
	if row := cellOf(body, "elsewhere"); strings.Contains(row, ">Install<") || !strings.Contains(row, "link") || !strings.Contains(row, "https://github.com/x/elsewhere") {
		t.Errorf("a link theme: %s", row)
	}
	postClosed(t, ts, srv, "/registry/install?kind=themes&name=mine&target=monloader", url.Values{})
	postClosed(t, ts, srv, "/registry/install?kind=themes&name=mine&target=monbooru", url.Values{})
	waitJobs(t, srv)
	if data, err := os.ReadFile(filepath.Join(srv.ThemesDir(), "mine", "theme.css")); err != nil || string(data) != okCSS {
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
	workers := []wireinstall.Worker{
		{Name: "installed", State: "online", Writable: true, Catalog: cat(sum), Models: []wireinstall.Model{{Name: "wd-swinv2", State: "installed", Enabled: true}}},
		{Name: "partial", State: "online", Writable: true, Catalog: cat(sum), Models: []wireinstall.Model{{Name: "wd-swinv2", State: "partial"}}},
		{Name: "failing", State: "online", Writable: true, Catalog: cat(sum), Models: []wireinstall.Model{{Name: "wd-swinv2", State: "failing", Reason: "tagged nothing"}}},
		{Name: "fresh", State: "online", Writable: true, Catalog: cat(sum)},
		{Name: "full", State: "online", Writable: true, FreeBytes: &small, Catalog: cat(sum)},
		{Name: "readonly", State: "online", Catalog: cat(sum)},
		{Name: "off", State: "offline", Catalog: cat(sum)},
		{Name: "held", State: "paused", Catalog: cat(sum)},
		{Name: "sleepy", State: "asleep", Catalog: cat(sum)},
		{Name: "old", State: "online", Writable: true, Catalog: cat("")},
		{Name: "oldlist", State: "online", Writable: true, Catalog: []worker.CatalogEntry{{Name: "joytag", Files: []worker.CatalogFile{{Filename: "model.onnx"}}}}},
		{Name: "oldkept", State: "online", Writable: true, Catalog: cat(""), Models: []wireinstall.Model{{Name: "wd-swinv2", State: "installed"}}},
		{Name: "other", State: "online", Writable: true},
	}
	srv, ts := installWeb(t, &installMonbooru{st: wireinstall.View{Allowed: true, Workers: workers}})
	_, body := get(t, ts, "/registry?view=taggers")
	row := cellOf(body, "wd-swinv2")
	if !strings.Contains(row, `WD <span class="status-dim reg-size">· 5 B</span>`) {
		t.Errorf("the row does not say what the files weigh: %s", row)
	}
	for name, want := range map[string]string{
		"installed": ">enabled<", "partial": ">Install<", "failing": ">tagged nothing<", "fresh": ">Install<",
		"full": "no space", "readonly": "read-only", "off": "offline", "held": "paused", "sleepy": "is started for the install and billed while it runs",
		"old": "needs monworker v1.1.0", "oldlist": "needs monworker v1.1.0", "oldkept": "installed", "other": "not in this worker&#39;s list",
	} {
		cell := cellFor(row, name)
		if cell == "" {
			t.Errorf("no cell for %s", name)
			continue
		}
		if !strings.Contains(cell, want) {
			t.Errorf("%s: %q lacks %q", name, cell, want)
		}
		if name == "oldkept" && strings.Contains(cell, "/registry/remove") {
			t.Errorf("a worker without the remove route offers [x]: %q", cell)
		}
	}
	srv.transfers.Add(registry.KindTaggers, "wd-swinv2", "failing", func(context.Context, registry.Report) error { return errors.New("cut") })
	waitJobs(t, srv)
	_, body = get(t, ts, "/registry?view=taggers")
	if cell := cellFor(cellOf(body, "wd-swinv2"), "failing"); !strings.Contains(cell, ">Retry<") {
		t.Errorf("after a failed install: %q", cell)
	}
	if cell := cellFor(cellOf(body, "wd-swinv2"), "partial"); !strings.Contains(cell, ">Install<") {
		t.Errorf("a folder no install touched: %q", cell)
	}
}

func TestTheBannersSayWhyNothingInstalls(t *testing.T) {
	for want, fake := range map[string]*installMonbooru{
		"Installing into monbooru needs monbooru v2.0.0": {status: http.StatusNotFound},
		"The installs switch is off":                     {st: wireinstall.View{Allowed: false}},
		"monbooru has no worker":                         {st: wireinstall.View{Allowed: true}},
	} {
		srv, ts := installWeb(t, fake)
		mustUpdate(t, srv, func(c *config.Config) { c.Monbooru.WebURL = "http://booru.lan" })
		_, body := get(t, ts, "/registry?view=taggers")
		if !strings.Contains(body, want) {
			t.Errorf("no banner %q", want)
		}
		if link := `href="http://booru.lan/settings#plugins-monloader"`; strings.Contains(body, link) != (want == "The installs switch is off") {
			t.Errorf("under %q the link to monloader's row in monbooru is wrong", want)
		}
		if row := cellOf(body, "wd-swinv2"); !strings.Contains(row, "WD") || !strings.Contains(row, "someone") || strings.Contains(row, ">Install<") {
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
	sum := hexSum(weights)
	files := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { _, _ = w.Write(weights) }))
	t.Cleanup(files.Close)
	fake := &installMonbooru{st: wireinstall.View{Allowed: true, Workers: []wireinstall.Worker{{Name: "local", State: "online", Writable: true,
		Catalog: []worker.CatalogEntry{{Name: "wd-swinv2", Files: []worker.CatalogFile{{URL: hfFile, Filename: "model.onnx", Size: 5, SHA256: sum}}}}}}}}
	srv, ts := installWeb(t, fake)
	srv.Installs.Fetches = toLocal(files)
	postClosed(t, ts, srv, "/registry/install?kind=taggers&name=wd-swinv2&target=local", url.Values{})
	waitJobs(t, srv)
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
	if _, err := os.Stat(filepath.Join(srv.Installs.DownloadDir(), sum)); err != nil {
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
	held := map[string][]byte{}
	for _, n := range names[:6] {
		held["plugins/"+n+".json"] = tree["plugins/"+n+".json"].Data
	}
	st := wireinstall.View{Allowed: true, Signed: true, Platform: "linux_amd64", Plugins: []wireinstall.Plugin{
		{Name: "idle", State: "installed"}, {Name: "busy", State: "running"}, {Name: "halted", State: "stopped"},
		{Name: "broken", State: "failing", Reason: "exits at once"}, {Name: "pending", State: "waiting"},
	}}
	srv, ts := signedWeb(t, &installMonbooru{st: st}, tree)
	holdManifest(t, srv, held)
	_, body := get(t, ts, "/registry?view=plugins")
	for name, want := range map[string]string{
		"fresh": ">Install<", "idle": "installed", "busy": "running", "halted": "stopped",
		"broken": ">exits at once<", "pending": "waiting for approval", "unlisted": "not yet signed by the registry", "scripted": ">Repository ↗<",
	} {
		if row := cellOf(body, name); !strings.Contains(row, want) {
			t.Errorf("%s: %q lacks %q", name, row, want)
		}
	}
	if ask := askOf(body, "fresh"); !strings.Contains(ask, "fresh asks for read and write. It adds two buttons.") || !strings.Contains(ask, `<a href="https://github.com/x/fresh" target="_blank" rel="noopener">Read its source ↗</a>`) {
		t.Errorf("the install's dialog: %s", ask)
	}
	if row := cellOf(body, "busy"); strings.Contains(row, ">[x]<") {
		t.Error("a running plugin offers remove")
	}
	if row := cellOf(body, "scripted"); strings.Contains(row, ">Install<") || !strings.Contains(row, "https://github.com/x/scripted") {
		t.Errorf("a plugin that is not Go: %s", row)
	}
}

func pluginFile2(name, lang, oldest string) []byte {
	return []byte(strings.NewReplacer(`"format": 1`, `"format": 2`, `"contract": 1`, `"contract": 2`, `"monbooru": "v1.22.1"`, `"monbooru": "`+oldest+`"`,
		`"asks": ["read", "write"]`, `"asks": {"grants": ["infer", "read", "write"], "models": ["realesrgan-x4"], "events": ["image.added", "image.deleted"]}`,
		`"adds": "two buttons"`, `"adds": ["4x", "upscale now"], "models": [`+x4Declared([]byte("hello"), 4)+`]`).Replace(string(pluginFile(name, lang))))
}

func TestAContract2PluginsCellReadsEveryState(t *testing.T) {
	tree := installTree(t)
	for name, oldest := range map[string]string{"fresh": "v2.0.0", "idle": "v2.0.0", "hello": "v2.0.0", "busy": "v2.0.0", "halted": "v2.0.0", "broken": "v2.0.0",
		"more": "v2.0.0", "mute": "v2.0.0", "later": "v2.1.0", "gone": "v2.0.0"} {
		tree["plugins/"+name+".json"] = &fstest.MapFile{Data: pluginFile2(name, "go", oldest)}
	}
	tree["plugins/old.json"] = &fstest.MapFile{Data: pluginFile("old", "go")}
	script := strings.Split(string(pluginFile2("scripted", "python", "v2.0.0")), `, "repo"`)[0] + "}"
	tree["plugins/scripted.json"] = &fstest.MapFile{Data: []byte(script)}
	tree["registry.json"] = &fstest.MapFile{Data: []byte(strings.NewReplacer("WITHDRAWN", `{"kind": "plugins", "name": "gone", "reason": "malware", "since": "2026-12-01"}`, "NOTICE", "").Replace(regIndex))}
	fake := &installMonbooru{st: wireinstall.View{Allowed: true, Signed: true, Platform: "linux_amd64", Version: "v1.25.1", Plugins: []wireinstall.Plugin{
		{Name: "idle", State: wireinstall.Installed}, {Name: "hello", State: wireinstall.Starting}, {Name: "busy", State: wireinstall.Running},
		{Name: "halted", State: wireinstall.Stopped}, {Name: "broken", State: wireinstall.Failing, Reason: "exits at once"},
		{Name: "more", State: wireinstall.AsksMore, Reason: "infer, realesrgan-x4"}, {Name: "mute", State: wireinstall.AsksMore},
		{Name: "gone", State: wireinstall.Starting},
	}}}
	srv, ts := signedWeb(t, fake, tree)
	held := map[string][]byte{}
	for p, f := range tree {
		if strings.HasPrefix(p, "plugins/") {
			held[p] = f.Data
		}
	}
	holdManifest(t, srv, held)
	_, body := get(t, ts, "/registry?view=plugins")
	const remove, install = ">[x]<", ">Install<"
	for name, c := range map[string]struct{ state, button string }{
		"fresh": {"", install}, "idle": {"stopped", remove}, "hello": {"running", ""}, "busy": {"running", ""}, "halted": {"stopped", remove},
		"broken": {"failing: exits at once", remove}, "more": {"asks for more: infer, realesrgan-x4", remove}, "mute": {"asks for more", remove},
		"later": {"needs monbooru v2.1.0", ""}, "gone": {"withdrawn, starting: malware", ""}, "scripted": {"", ""},
	} {
		row := cellOf(body, name)
		if got := told(row); got != c.state {
			t.Errorf("%s: says %q, want %q", name, got, c.state)
		}
		for _, b := range []string{remove, install} {
			if got := strings.Contains(row, b); got != (b == c.button) {
				t.Errorf("%s: offers %s %v: %s", name, b, got, row)
			}
		}
		if got := strings.Contains(row, "lk-off"); got != (name == "later") {
			t.Errorf("%s: greyed %v", name, got)
		}
	}
	if strings.Contains(body, "waiting for approval") {
		t.Error("a contract 2 plugin waits for an approval")
	}
	dialog := askOf(body, "fresh")
	for _, want := range []string{"Install fresh?", "A plugin is a program: read its source and make sure you trust it before you run it.\nmay: read the library; edit tags and fields, move and rename files; run models on your workers\n",
		"runs: realesrgan-x4 (5 B)\n", "reacts to: images added; images deleted\n", "shows: 4x; upscale now\n",
		`<p class="o-warn confirm-dialog-warn">realesrgan-x4 cannot be installed now: monbooru has no worker. fresh will not run until a worker has it.</p>`} {
		if !strings.Contains(dialog, want) {
			t.Errorf("the dialog lacks %q: %s", want, dialog)
		}
	}
	if row := cellOf(body, "idle"); !strings.Contains(row, "Its tags, data and settings stay until you remove it in monbooru too.") {
		t.Errorf("the remove does not say what stays: %s", row)
	}
	if ask := askOf(body, "old"); !strings.Contains(ask, "old asks for read and write. It adds two buttons.") || !strings.Contains(ask, `<p class="confirm-dialog-danger confirm-dialog-note">A plugin is a program: read its source and make sure you trust it before you run it.</p>`) || !strings.Contains(ask, "Read its source ↗") {
		t.Errorf("a contract 1 plugin's dialog: %s", ask)
	}

	postClosed(t, ts, srv, "/registry/install?kind=plugins&name=later&target=monbooru", url.Values{})
	if jobs := waitJobs(t, srv); len(jobs) != 1 || jobs[0].Reason != "later needs monbooru v2.1.0" {
		t.Errorf("jobs = %+v", jobs)
	}

	fake.mu.Lock()
	fake.status = http.StatusNotFound
	fake.mu.Unlock()
	_, body = get(t, ts, "/registry?view=plugins")
	if !strings.Contains(body, "Installing into monbooru needs monbooru v2.0.0") || !strings.Contains(cellOf(body, "fresh"), "lk-off") || strings.Contains(cellOf(body, "old"), "lk-off") {
		t.Errorf("under a monbooru of contract 1: %s / %s", cellOf(body, "fresh"), cellOf(body, "old"))
	}
}

func TestAnInstalledPluginIsUpdatedToTheRegistrysBuild(t *testing.T) {
	older, asset := []byte("older"), []byte("tarball")
	files := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { _, _ = w.Write(asset) }))
	t.Cleanup(files.Close)
	tree := installTree(t)
	held := map[string][]byte{}
	var installed []wireinstall.Plugin
	for _, p := range []wireinstall.Plugin{
		{Name: "idle", State: wireinstall.Installed}, {Name: "halted", State: wireinstall.Stopped}, {Name: "broken", State: wireinstall.Failing, Reason: "exits at once"},
		{Name: "more", State: wireinstall.AsksMore, Reason: "infer"}, {Name: "pending", State: wireinstall.Waiting},
		{Name: "busy", State: wireinstall.Running}, {Name: "hello", State: wireinstall.Starting}, {Name: "later", State: wireinstall.Installed},
		{Name: "busy2", State: wireinstall.Running},
		{Name: "same", State: wireinstall.Installed, SHA256: hexSum(asset)}, {Name: "by-hand", State: wireinstall.Installed}, {Name: "unheld", State: wireinstall.Installed},
	} {
		if p.SHA256 == "" && p.Name != "by-hand" {
			p.SHA256 = hexSum(older)
		}
		installed = append(installed, p)
		data := pluginBuilt(p.Name, asset)
		if p.Name == "later" {
			data = []byte(strings.Replace(string(data), "v1.22.1", "v2.1.0", 1))
		}
		if p.Name == "busy2" {
			data = []byte(strings.NewReplacer(`"format": 1`, `"format": 2`, `"contract": 1`, `"contract": 2`, `"asks": ["read", "write"]`, `"asks": {"grants": ["read", "write"]}`, `"adds": "two buttons"`, `"adds": ["two buttons"]`, `"v1.22.1"`, `"v2.0.0"`).Replace(string(data)))
		}
		path := "plugins/" + p.Name + ".json"
		tree[path] = &fstest.MapFile{Data: data}
		if p.Name != "unheld" {
			held[path] = data
		}
	}
	fake := &installMonbooru{st: wireinstall.View{Allowed: true, Signed: true, Version: "v2.0.0", Platform: "linux_amd64", Plugins: installed}}
	srv, ts := signedWeb(t, fake, tree)
	srv.Installs.Fetches = toLocal(files)
	holdManifest(t, srv, held)
	_, body := get(t, ts, "/registry?view=plugins")
	const update, remove = ">Update<", ">[x]<"
	for name, c := range map[string]struct {
		state   string
		buttons []string
	}{
		"idle": {"stopped", []string{update, remove}}, "halted": {"stopped", []string{update, remove}}, "broken": {"failing: exits at once", []string{update, remove}},
		"more": {"asks for more: infer", []string{update, remove}}, "pending": {"waiting for approval", []string{update, remove}},
		"busy": {"running · update waits", nil}, "hello": {"running · update waits", nil}, "busy2": {"running", []string{update}}, "later": {"stopped: its update needs monbooru v2.1.0", []string{remove}},
		"same": {"stopped", []string{remove}}, "by-hand": {"stopped", []string{remove}}, "unheld": {"stopped", []string{remove}},
	} {
		row := cellOf(body, name)
		if got := told(row); got != c.state {
			t.Errorf("%s: says %q, want %q", name, got, c.state)
		}
		for _, b := range []string{update, remove} {
			if strings.Contains(row, b) != slices.Contains(c.buttons, b) {
				t.Errorf("%s: want the buttons %v: %s", name, c.buttons, row)
			}
		}
	}
	if ask := askOf(body, "idle"); !strings.Contains(ask, ">Update</button>") || !strings.Contains(ask, "idle asks for read and write. It adds two buttons.") {
		t.Errorf("the update's dialog: %s", ask)
	}
	if ask := askOf(body, "busy2"); !strings.Contains(ask, "monbooru stops it for the update and starts it again.") || !strings.Contains(cellOf(body, "busy2"), ">Disable<") {
		t.Errorf("a running contract 2 plugin's update: %s", ask)
	}
	if row := cellOf(body, "busy"); !strings.Contains(row, ">Disable<") {
		t.Errorf("a running plugin with an update waiting offers no disable: %s", row)
	}

	for name, want := range map[string]string{"idle": "", "busy": "busy is running: stop it first", "same": "", "unheld": "unheld has no update the registry signed"} {
		fake.mu.Lock()
		fake.got = nil
		fake.mu.Unlock()
		postClosed(t, ts, srv, "/registry/install?kind=plugins&name="+name+"&target=monbooru", url.Values{})
		waitJobs(t, srv)
		if j, _ := srv.jobFor(registry.KindPlugins, name, targetMonbooru); j.Reason != want || (want == "") != (j.State == registry.JobDone) {
			t.Errorf("%s: job %+v, want %q", name, j, want)
		}
		fake.mu.Lock()
		if sent := string(fake.body["/api/v1/install/plugins/"+name]); (sent == "tarball") != (name == "idle") {
			t.Errorf("%s: monbooru got %v, %q", name, fake.got, sent)
		}
		fake.mu.Unlock()
	}
}

func TestAPluginIsFetchedAndSent(t *testing.T) {
	asset := []byte("tarball")
	files := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { _, _ = w.Write(asset) }))
	t.Cleanup(files.Close)
	tree := installTree(t)
	tree["plugins/simple-edit.json"] = &fstest.MapFile{Data: pluginBuilt("simple-edit", asset)}
	fake := &installMonbooru{st: wireinstall.View{Allowed: true, Signed: true, Platform: "linux_amd64"}}
	srv, ts := signedWeb(t, fake, tree)
	holdManifest(t, srv, map[string][]byte{"plugins/simple-edit.json": tree["plugins/simple-edit.json"].Data})
	srv.Installs.Fetches = toLocal(files)
	postClosed(t, ts, srv, "/registry/install?kind=plugins&name=simple-edit&target=monbooru", url.Values{})
	waitJobs(t, srv)
	fake.mu.Lock()
	defer fake.mu.Unlock()
	if want := []string{"PUT /api/v1/install/manifest", "PUT /api/v1/install/plugins/simple-edit"}; !slices.Equal(fake.got, want) || string(fake.body["/api/v1/install/plugins/simple-edit"]) != "tarball" {
		t.Errorf("monbooru got %v", fake.got)
	}
}

func TestAnInstalledThemeCanBeRemovedFromEachApp(t *testing.T) {
	fake := &installMonbooru{st: wireinstall.View{Allowed: true, Themes: []wireinstall.Theme{{Name: "dark", Builtin: true}, {Name: "mine", SHA256: sets.Hash([]byte(okCSS))}}}}
	srv, ts := installWeb(t, fake)
	postClosed(t, ts, srv, "/registry/install?kind=themes&name=mine&target=monloader", url.Values{})
	waitJobs(t, srv)
	_, body := get(t, ts, "/registry?view=themes")
	row := cellOf(body, "mine")
	if strings.Count(row, `action="/registry/remove?kind=themes`) != 2 || !strings.Contains(row, `hx-confirm="Remove theme mine from monloader?"`) {
		t.Fatalf("an installed theme offers no remove in each app: %s", row)
	}
	mustUpdate(t, srv, func(c *config.Config) { c.Server.Theme = "mine" })
	_, body = get(t, ts, "/registry?view=themes")
	if row := cellOf(body, "mine"); strings.Count(row, `action="/registry/remove?kind=themes`) != 1 || !strings.Contains(row, "in use") {
		t.Errorf("the theme in use offers a remove: %s", row)
	}
	mustUpdate(t, srv, func(c *config.Config) { c.Server.Theme = "" })
	if err := os.WriteFile(filepath.Join(srv.ThemesDir(), "bare.css"), []byte(okCSS), 0o644); err != nil {
		t.Fatal(err)
	}
	postClosed(t, ts, srv, "/registry/remove?kind=themes&name=bare&target=monloader", url.Values{})
	if _, err := os.Stat(filepath.Join(srv.ThemesDir(), "bare.css")); !os.IsNotExist(err) {
		t.Errorf("a theme that is one .css file stays after its remove: %v", err)
	}
}

func TestTheShareListsYourTaggerRulesFromMonbooru(t *testing.T) {
	fake := &installMonbooru{taggerRules: `{"rules":[{"set":"","tagger":"wd-swinv2","label":"monochrome","category":"medium"},{"set":"","tagger":"wd-swinv2","label":"watermark"}]}`}
	srv, ts := installWeb(t, fake)
	_, body := get(t, ts, "/rules/share")
	for _, want := range []string{"label monochrome to medium", "drop label watermark", `<span class="where">tagger wd-swinv2</span>`} {
		if !strings.Contains(body, want) {
			t.Errorf("the share page lacks %q", want)
		}
	}
	boxes := shareBoxes(t, body)
	resp := postForm(t, ts, srv, "/rules/share", url.Values{"name": {"mine"}, "description": {"Mine"}, "by": {"me"}, "rule": {boxes["label monochrome to medium"], boxes["drop label watermark"]}})
	file := readBody(t, resp)
	for _, want := range []string{`&#34;tagger&#34;: &#34;wd-swinv2&#34;, &#34;label&#34;: &#34;monochrome&#34;, &#34;category&#34;: &#34;medium&#34;`, `&#34;label&#34;: &#34;watermark&#34;, &#34;drop&#34;: true`} {
		if !strings.Contains(file, want) {
			t.Errorf("the built file lacks %s:\n%s", want, file)
		}
	}
}

func TestTheShareFromMonbooruTicksOnlyItsTaggerRules(t *testing.T) {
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
	if !strings.Contains(body, `<span class="share-ticked">1</span> of 2 ticked</span>`) {
		t.Errorf("the count line: %q", truncate(body))
	}
}

func TestACanceledInstallGoesBackToItsPlainCell(t *testing.T) {
	sum := strings.Repeat("a", 64)
	fake := &installMonbooru{st: wireinstall.View{Allowed: true, Workers: []wireinstall.Worker{{Name: "local", State: "online", Writable: true,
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
	waitJobs(t, srv)
	_, body = get(t, ts, "/registry?view=taggers")
	if row := cellOf(body, "wd-swinv2"); !strings.Contains(row, ">Install<") || strings.Contains(row, "failed") || strings.Contains(row, "canceled") {
		t.Errorf("after a cancel the cell reads %q", row)
	}
}

func TestAnEndedInstallAndARemoveSayHowTheyWent(t *testing.T) {
	srv, ts := installWeb(t, &installMonbooru{st: wireinstall.View{Allowed: true}})
	postClosed(t, ts, srv, "/registry/install?kind=themes&name=mine&target=monloader", url.Values{})
	srv.transfers.Add(registry.KindThemes, "elsewhere", targetMonbooru, func(context.Context, registry.Report) error { return errors.New("monbooru said no.") })
	waitJobs(t, srv)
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

func TestAJobThatEndsWhileMonbooruAnswersIsNotToldOverTheOldCells(t *testing.T) {
	fake := &installMonbooru{st: wireinstall.View{Allowed: true}}
	srv, ts := installWeb(t, fake)
	release := make(chan struct{})
	srv.transfers.Add(registry.KindThemes, "mine", targetMonbooru, func(context.Context, registry.Report) error {
		<-release
		return nil
	})
	fake.onState = func(st *wireinstall.View) {
		close(release)
		waitJobs(t, srv)
		st.Themes = []wireinstall.Theme{{Name: "mine", SHA256: sets.Hash([]byte(okCSS))}}
	}
	_, body := get(t, ts, "/registry?view=themes")
	if strings.Contains(body, "Installed mine in monbooru.") {
		t.Fatalf("the end is told over cells read before it: %s", cellFor(cellOf(body, "mine"), targetMonbooru))
	}
	if !strings.Contains(body, `hx-get="/internal/registry-status`) {
		t.Error("the page does not poll for the job it showed running")
	}
	_, body = get(t, ts, "/registry?view=themes")
	if cell := cellFor(cellOf(body, "mine"), targetMonbooru); !strings.Contains(body, "Installed mine in monbooru.") || !strings.Contains(cell, "installed") {
		t.Errorf("the next render: %s", cell)
	}
}

func TestWritingAFolderLeavesOneNamedAfterItAndOld(t *testing.T) {
	dir := t.TempDir()
	for _, name := range []string{"blue.old", "blue", "blue"} {
		if err := installer.WriteFolder(dir, name, map[string][]byte{"theme.css": []byte(name)}); err != nil {
			t.Fatal(err)
		}
	}
	for _, name := range []string{"blue", "blue.old"} {
		if data, err := os.ReadFile(filepath.Join(dir, name, "theme.css")); err != nil || string(data) != name {
			t.Errorf("%s/theme.css = %q, %v", name, data, err)
		}
	}
	if err := installer.WriteFolder(dir, "x", map[string][]byte{"../y": nil}); err == nil {
		t.Error("a file name with a separator was written")
	}
}

func TestAnInstallFetchesOnlyFromTheHostsItExpects(t *testing.T) {
	var asked atomic.Int32
	files := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { asked.Add(1) }))
	t.Cleanup(files.Close)
	sum := strings.Repeat("a", 64)
	tagger := func(u string) wireinstall.View {
		return wireinstall.View{Allowed: true, Workers: []wireinstall.Worker{{Name: "local", State: "online", Writable: true,
			Catalog: []worker.CatalogEntry{{Name: "wd-swinv2", Files: []worker.CatalogFile{{URL: u, Filename: "model.onnx", Size: 5, SHA256: sum}}}}}}}
	}
	for _, u := range []string{files.URL + "/model.onnx", "http://huggingface.co/x/y/resolve/0123456789abcdef0123456789abcdef01234567/model.onnx", "https://evil.example/x/y/resolve/0123456789abcdef0123456789abcdef01234567/model.onnx"} {
		srv, ts := installWeb(t, &installMonbooru{st: tagger(u)})
		postClosed(t, ts, srv, "/registry/install?kind=taggers&name=wd-swinv2&target=local", url.Values{})
		waitJobs(t, srv)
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
	fake := &installMonbooru{st: wireinstall.View{Allowed: true, Workers: []wireinstall.Worker{{Name: "local", State: "online", Writable: true,
		Models: []wireinstall.Model{{Name: "wd-swinv2", State: "installed"}}}}}}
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
	fake := &installMonbooru{st: wireinstall.View{Allowed: true, Themes: []wireinstall.Theme{{Name: "mine", SHA256: sets.Hash([]byte("old")), Active: true}}}}
	srv, ts := installWeb(t, fake)
	if err := installer.WriteFolder(srv.ThemesDir(), "mine", map[string][]byte{"theme.css": []byte(":root { --bg: #000000; }\n")}); err != nil {
		t.Fatal(err)
	}
	mustUpdate(t, srv, func(c *config.Config) { c.Server.Theme = "mine" })
	_, body := get(t, ts, "/registry?view=themes")
	row := cellOf(body, "mine")
	if strings.Count(row, ">Update<") != 2 || strings.Count(row, ">in use</span>") != 2 || strings.Contains(row, "/registry/remove?") {
		t.Errorf("an outdated theme in use: %s", row)
	}
}

func TestAnEndedUpdateSaysUpdated(t *testing.T) {
	tree := installTree(t)
	for _, name := range []string{"idle", "busy"} {
		tree["plugins/"+name+".json"] = &fstest.MapFile{Data: pluginFile(name, "go")}
	}
	fake := &installMonbooru{st: wireinstall.View{Allowed: true, Version: "v1.26.0",
		Themes:  []wireinstall.Theme{{Name: "mine", SHA256: sets.Hash([]byte("old"))}},
		Plugins: []wireinstall.Plugin{{Name: "idle", State: wireinstall.Installed}, {Name: "busy", State: wireinstall.Running}}}}
	srv, ts := signedWeb(t, fake, tree)
	mustUpdate(t, srv, func(c *config.Config) { c.Monbooru.WebURL = "http://booru.lan/" })

	_, body := get(t, ts, "/registry?view=themes")
	if cell := cellFor(cellOf(body, "mine"), targetMonbooru); !strings.Contains(cell, `action="/registry/install?kind=themes&amp;name=mine&amp;target=monbooru&amp;update=1"`) {
		t.Fatalf("the update does not say it is one: %s", cell)
	}
	postClosed(t, ts, srv, "/registry/install?kind=themes&name=mine&target=monbooru&update=1", url.Values{})
	waitJobs(t, srv)
	if _, body = get(t, ts, "/registry?view=themes"); !strings.Contains(body, `<div class="flash flash-ok">Updated mine in monbooru.</div>`) {
		t.Errorf("the line after a theme's update: %s", truncate(body))
	}
	srv.transfers.AddUpdate(registry.KindThemes, "mine", targetMonloader, func(context.Context, registry.Report) error { return errors.New("no room") })
	waitJobs(t, srv)
	if _, body = get(t, ts, "/registry?view=themes"); !strings.Contains(body, `<div class="flash flash-err">Could not update mine in monloader: no room.</div>`) {
		t.Errorf("the line after a failed update: %s", truncate(body))
	}
	srv.transfers.AddUpdate(registry.KindPlugins, "idle", targetMonbooru, func(context.Context, registry.Report) error { return nil })
	srv.transfers.AddUpdate(registry.KindPlugins, "busy", targetMonbooru, func(context.Context, registry.Report) error { return nil })
	waitJobs(t, srv)
	_, body = get(t, ts, "/registry?view=plugins")
	for _, want := range []string{
		`<div class="flash flash-ok">Updated idle. <a href="http://booru.lan/settings?enable=idle#plugins" target="_blank" rel="noopener">Enable it in monbooru ↗</a></div>`,
		`<div class="flash flash-ok">Updated busy; monbooru started it again.</div>`,
	} {
		if !strings.Contains(body, want) {
			t.Errorf("the page lacks %s", want)
		}
	}
}

func TestTheBuiltInLightThemeOffersUseAndDisable(t *testing.T) {
	tree := installTree(t)
	for _, f := range []string{"theme.json", "theme.css", "LICENSE"} {
		tree["themes/light/"+f] = tree["themes/mine/"+f]
	}
	fake := &installMonbooru{st: wireinstall.View{Allowed: true, Themes: []wireinstall.Theme{{Name: "light", Builtin: true}}}}
	srv, ts := signedWeb(t, fake, tree)
	mustUpdate(t, srv, func(c *config.Config) { c.Monbooru.WebURL = "http://booru.lan/" })
	_, body := get(t, ts, "/registry?view=themes")
	row := cellOf(body, "light")
	for target, want := range map[string]string{targetMonloader: `action="/settings/theme?theme=light"`, targetMonbooru: `<a href="http://booru.lan/settings#themes" target="_blank" rel="noopener" class="lnk">Use ↗</a>`} {
		if cell := cellFor(row, target); !strings.Contains(cell, ">built in<") || !strings.Contains(cell, want) || strings.Contains(cell, "/registry/remove?") {
			t.Errorf("%s, light not in use: %s", target, cell)
		}
	}
	mustUpdate(t, srv, func(c *config.Config) { c.Server.Theme = "light" })
	fake.mu.Lock()
	fake.st.Themes[0].Active = true
	fake.mu.Unlock()
	_, body = get(t, ts, "/registry?view=themes")
	row = cellOf(body, "light")
	for target, want := range map[string]string{targetMonloader: `action="/settings/theme"`, targetMonbooru: `class="lnk">Disable ↗</a>`} {
		if cell := cellFor(row, target); !strings.Contains(cell, ">in use<") || !strings.Contains(cell, want) || strings.Contains(cell, "/registry/remove?") {
			t.Errorf("%s, light in use: %s", target, cell)
		}
	}
}

func TestAnAsleepWorkersInstallNamesWhatItInstalls(t *testing.T) {
	sum := strings.Repeat("a", 64)
	fake := &installMonbooru{st: wireinstall.View{Allowed: true, Workers: []wireinstall.Worker{{Name: "sleepy", State: wireinstall.WorkerAsleep, Writable: true,
		Catalog: []worker.CatalogEntry{{Name: "wd-swinv2", Files: []worker.CatalogFile{{URL: hfFile, Filename: "model.onnx", Size: 5, SHA256: sum}}}}}}}}
	_, ts := installWeb(t, fake)
	_, body := get(t, ts, "/registry?view=taggers")
	if cell := cellFor(cellOf(body, "wd-swinv2"), "sleepy"); !strings.Contains(cell, `hx-confirm="Install wd-swinv2 on sleepy?" data-confirm-note="sleepy is started for the install and billed while it runs."`) {
		t.Errorf("an asleep worker's install: %s", cell)
	}
}

func TestAnOutdatedThemeSaysItIsInstalled(t *testing.T) {
	fake := &installMonbooru{st: wireinstall.View{Allowed: true, Themes: []wireinstall.Theme{{Name: "mine", SHA256: sets.Hash([]byte("old"))}}}}
	_, ts := installWeb(t, fake)
	_, body := get(t, ts, "/registry?view=themes")
	cell := cellFor(cellOf(body, "mine"), "monbooru")
	st, upd, rm := strings.Index(cell, `>installed<`), strings.Index(cell, ">Update<"), strings.Index(cell, ">[x]<")
	if st < 0 || upd < st || rm < upd {
		t.Errorf("an outdated theme's cell: %s", cell)
	}
}

func TestAnUpdateOverAThemeFolderEditedByHandAsksFirst(t *testing.T) {
	fake := &installMonbooru{st: wireinstall.View{Allowed: true, Themes: []wireinstall.Theme{{Name: "mine", SHA256: sets.Hash([]byte("old"))}}}}
	srv, ts := installWeb(t, fake)
	dir := filepath.Join(srv.ThemesDir(), "mine")
	if err := installer.WriteFolder(srv.ThemesDir(), "mine", map[string][]byte{"theme.css": []byte(":root { --bg: #000000; }\n")}); err != nil {
		t.Fatal(err)
	}
	update := func(body, target string) string {
		_, form, _ := strings.Cut(cellFor(cellOf(body, "mine"), target), `action="/registry/install?`)
		form, _, _ = strings.Cut(form, "</form>")
		return form
	}
	_, body := get(t, ts, "/registry?view=themes")
	for _, target := range []string{"monloader", "monbooru"} {
		if form := update(body, target); !strings.Contains(form, ">Update<") || strings.Contains(form, "hx-confirm") {
			t.Errorf("%s, as installed: %s, want the update with no question", target, form)
		}
	}

	if err := os.WriteFile(filepath.Join(dir, "my-notes.txt"), []byte("mine"), 0o644); err != nil {
		t.Fatal(err)
	}
	fake.mu.Lock()
	fake.st.Themes[0].Edited = []string{"my-notes.txt", "theme.css"}
	fake.mu.Unlock()
	_, body = get(t, ts, "/registry?view=themes")
	for target, files := range map[string]string{"monloader": "my-notes.txt", "monbooru": "my-notes.txt, theme.css"} {
		cell := update(body, target)
		if want := `hx-confirm="Update theme mine in ` + target + `?" data-confirm-note="Its folder is replaced whole. These files were not installed from the registry as they are, and are lost: ` + files + `." data-confirm-ok="Update"`; !strings.Contains(cell, want) {
			t.Errorf("%s, edited: %s\nwant %s", target, cell, want)
		}
	}
}

func holdManifest(t *testing.T, srv *Server, files map[string][]byte, withdrawn ...wireregistry.Withdrawn) {
	t.Helper()
	holdManifestAt(t, srv, time.Now().UTC(), files, withdrawn...)
}

func holdManifestAt(t *testing.T, srv *Server, at time.Time, files map[string][]byte, withdrawn ...wireregistry.Withdrawn) {
	t.Helper()
	pub, priv, _ := ed25519.GenerateKey(rand.Reader)
	m := wireregistry.Manifest{Format: 1, At: at, Files: map[string]string{}, Withdrawn: withdrawn}
	for p, data := range files {
		m.Files[p] = hexSum(data)
	}
	body, _ := json.Marshal(m)
	dir := filepath.Join(srv.stateDir, "registry")
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	_ = os.WriteFile(filepath.Join(dir, "manifest.json"), body, 0o644)
	_ = os.WriteFile(filepath.Join(dir, "manifest.sig"), []byte(base64.StdEncoding.EncodeToString(ed25519.Sign(priv, body))), 0o644)
	srv.reg.Sign(func() registry.Signing { return registry.Signing{Key: pub} })
	if srv.reg.View().Signed.Manifest == nil {
		t.Fatal("the manifest is not held")
	}
}

func pluginBuilt(name string, data []byte) []byte {
	return []byte(strings.Replace(string(pluginFile(name, "go")), `"size": 5, "sha256": "`+strings.Repeat("b", 64)+`"`,
		`"size": `+strconv.Itoa(len(data))+`, "sha256": "`+hexSum(data)+`"`, 1))
}

func signedWeb(t *testing.T, fake *installMonbooru, tree fstest.MapFS) (*Server, *httptest.Server) {
	t.Helper()
	mb := httptest.NewServer(fake)
	t.Cleanup(mb.Close)
	srv := newWebServer(t, mb.URL, "")
	pairMB(t, srv)
	mustUpdate(t, srv, func(c *config.Config) { c.Registry.CheckOnOpen = false })
	seedRegistry(t, srv, tree)
	return srv, newTestServer(t, srv)
}

func TestASignedEntryIsOfferedBeyondMonboorusOwnLists(t *testing.T) {
	tree := installTree(t)
	tree["plugins/extra.json"] = &fstest.MapFile{Data: pluginFile("extra", "go")}
	other := []worker.CatalogEntry{{Name: "joytag", Files: []worker.CatalogFile{{URL: hfFile, Filename: "model.onnx", Size: 5, SHA256: strings.Repeat("c", 64)}}}}
	fake := &installMonbooru{st: wireinstall.View{Allowed: true, Platform: "linux_amd64",
		Workers: []wireinstall.Worker{{Name: "local", State: "online", Writable: true, Catalog: other}}}}
	srv, ts := signedWeb(t, fake, tree)
	signedTo := func(on bool, platform string) {
		fake.mu.Lock()
		fake.st.Signed, fake.st.Platform = on, platform
		fake.mu.Unlock()
	}
	cells := func() (plugin, tagger string) {
		_, body := get(t, ts, "/registry?view=plugins")
		plugin = cellOf(body, "extra")
		_, body = get(t, ts, "/registry?view=taggers")
		return plugin, cellOf(body, "wd-swinv2")
	}
	offered := func(when string, want bool) {
		t.Helper()
		plugin, tagger := cells()
		if got := strings.Contains(plugin, ">Install<"); got != want {
			t.Errorf("%s: plugin offered %v: %s", when, got, plugin)
		}
		if got := strings.Contains(tagger, ">Install<"); got != want {
			t.Errorf("%s: tagger offered %v: %s", when, got, tagger)
		}
	}

	signedTo(true, "linux_amd64")
	offered("no manifest held", false)
	if plugin, tagger := cells(); !strings.Contains(plugin, "not yet signed by the registry") || !strings.Contains(tagger, "not yet signed by the registry") {
		t.Errorf("without a manifest the cells say it is not signed yet: %s / %s", plugin, tagger)
	}
	holdManifest(t, srv, map[string][]byte{"plugins/extra.json": tree["plugins/extra.json"].Data, "taggers/wd-swinv2/model.json": tree["taggers/wd-swinv2/model.json"].Data})
	signedTo(false, "linux_amd64")
	offered("a monbooru without signed", false)
	if plugin, tagger := cells(); !strings.Contains(plugin, "needs a newer monbooru") || !strings.Contains(tagger, "not in this worker&#39;s list") {
		t.Errorf("a monbooru without signed reads as before: %s / %s", plugin, tagger)
	}
	signedTo(true, "linux_amd64")
	offered("signed and listed", true)
	signedTo(true, "windows_arm64")
	if plugin, _ := cells(); !strings.Contains(plugin, "no build for windows_arm64") || strings.Contains(plugin, ">Install<") {
		t.Errorf("a platform with no build: %s", plugin)
	}

	signedTo(true, "linux_amd64")
	holdManifest(t, srv, map[string][]byte{"plugins/extra.json": []byte("{}\n"), "taggers/wd-swinv2/model.json": tree["taggers/wd-swinv2/model.json"].Data})
	if plugin, _ := cells(); strings.Contains(plugin, ">Install<") {
		t.Errorf("a plugin listed with other bytes than the copy's is offered: %s", plugin)
	}
	holdManifest(t, srv, map[string][]byte{"taggers/wd-swinv2/model.json": tree["taggers/wd-swinv2/model.json"].Data},
		wireregistry.Withdrawn{Kind: registry.KindPlugins, Name: "extra"})
	if plugin, _ := cells(); plugin != "" {
		t.Errorf("a plugin the manifest withdraws is listed: %s", plugin)
	}
}

func waitJobs(t *testing.T, srv *Server) []registry.Job {
	t.Helper()
	for i := 0; i < 200 && srv.transfers.Busy(); i++ {
		time.Sleep(20 * time.Millisecond)
	}
	return srv.transfers.Jobs()
}

func sentBundle(t *testing.T, fake *installMonbooru) wireregistry.Bundle {
	t.Helper()
	var b wireregistry.Bundle
	if err := json.Unmarshal(fake.body["/api/v1/install/manifest"], &b); err != nil {
		t.Fatalf("the bundle: %v", err)
	}
	return b
}

func TestTheBundleGoesBeforeAPluginAndBeforeATaggersFirstFile(t *testing.T) {
	asset, weights := []byte("tarball"), []byte("hello")
	files := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if strings.HasSuffix(r.URL.Path, ".tar.gz") {
			_, _ = w.Write(asset)
			return
		}
		_, _ = w.Write(weights)
	}))
	t.Cleanup(files.Close)
	tree := installTree(t)
	tree["plugins/extra.json"] = &fstest.MapFile{Data: pluginBuilt("extra", asset)}
	tree["taggers/wd-swinv2/model.json"] = &fstest.MapFile{Data: []byte(`{"version": 1, "description": "WD", "by": "someone", "files": [{"url": "` + hfFile + `", "filename": "model.onnx", "size": 5, "sha256": "` + hexSum(weights) + `"}], "gated": false, "default_threshold": 0.35}`)}
	tree["taggers/wd-swinv2/dispatch_default.json"] = &fstest.MapFile{Data: []byte("{}\n")}
	fake := &installMonbooru{st: wireinstall.View{Allowed: true, Signed: true, Platform: "linux_amd64",
		Workers: []wireinstall.Worker{{Name: "local", State: "online", Writable: true}}}}
	srv, ts := signedWeb(t, fake, tree)
	srv.Installs.Fetches = toLocal(files)
	listed := map[string][]byte{
		"plugins/extra.json":                      tree["plugins/extra.json"].Data,
		"taggers/wd-swinv2/model.json":            tree["taggers/wd-swinv2/model.json"].Data,
		"taggers/wd-swinv2/dispatch_default.json": tree["taggers/wd-swinv2/dispatch_default.json"].Data,
	}
	holdManifest(t, srv, listed)

	postClosed(t, ts, srv, "/registry/install?kind=plugins&name=extra&target=monbooru", url.Values{})
	if jobs := waitJobs(t, srv); len(jobs) != 1 || jobs[0].State != registry.JobDone {
		t.Fatalf("plugin job: %+v", jobs)
	}
	fake.mu.Lock()
	if want := []string{"PUT /api/v1/install/manifest", "PUT /api/v1/install/plugins/extra"}; !slices.Equal(fake.got, want) {
		t.Errorf("monbooru got %v", fake.got)
	}
	if b := sentBundle(t, fake); len(b.Files) != 1 || !bytes.Equal(b.Files["plugins/extra.json"], listed["plugins/extra.json"]) || !bytes.Equal(b.Manifest, srv.reg.View().Signed.Manifest) || b.Signature == "" {
		t.Errorf("the plugin's bundle: %d files, %s", len(b.Files), b.Manifest)
	}
	if string(fake.body["/api/v1/install/plugins/extra"]) != "tarball" {
		t.Error("the asset sent is not the registry's")
	}
	fake.got = nil
	fake.mu.Unlock()

	postClosed(t, ts, srv, "/registry/install?kind=taggers&name=wd-swinv2&target=local", url.Values{})
	if jobs := waitJobs(t, srv); jobs[len(jobs)-1].State != registry.JobDone {
		t.Fatalf("tagger job: %+v", jobs[len(jobs)-1])
	}
	fake.mu.Lock()
	defer fake.mu.Unlock()
	if want := []string{"PUT /api/v1/install/manifest", "PUT /api/v1/install/workers/local/models/wd-swinv2/files/model.onnx", "POST /api/v1/install/workers/local/models/wd-swinv2/check"}; !slices.Equal(fake.got, want) {
		t.Errorf("monbooru got %v", fake.got)
	}
	if b := sentBundle(t, fake); len(b.Files) != 2 || !bytes.Equal(b.Files["taggers/wd-swinv2/model.json"], listed["taggers/wd-swinv2/model.json"]) || b.Files["taggers/wd-swinv2/dispatch_default.json"] == nil {
		t.Errorf("the tagger's bundle: %v", b.Files)
	}
}

func TestAMonbooruWithoutTheRouteInstallsAndARefusalFailsTheJob(t *testing.T) {
	asset := []byte("tarball")
	files := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { _, _ = w.Write(asset) }))
	t.Cleanup(files.Close)
	tree := installTree(t)
	tree["plugins/simple-edit.json"] = &fstest.MapFile{Data: pluginBuilt("simple-edit", asset)}
	fake := &installMonbooru{manifestStatus: http.StatusNotFound, st: wireinstall.View{Allowed: true, Signed: true, Platform: "linux_amd64"}}
	srv, ts := signedWeb(t, fake, tree)
	srv.Installs.Fetches = toLocal(files)
	holdManifest(t, srv, map[string][]byte{"plugins/simple-edit.json": tree["plugins/simple-edit.json"].Data})

	postClosed(t, ts, srv, "/registry/install?kind=plugins&name=simple-edit&target=monbooru", url.Values{})
	if jobs := waitJobs(t, srv); jobs[len(jobs)-1].State != registry.JobDone {
		t.Fatalf("after a 404 the install does not carry on: %+v", jobs[len(jobs)-1])
	}
	fake.mu.Lock()
	if want := []string{"PUT /api/v1/install/manifest", "PUT /api/v1/install/plugins/simple-edit"}; !slices.Equal(fake.got, want) {
		t.Errorf("monbooru got %v", fake.got)
	}
	fake.got = nil
	fake.manifestStatus, fake.manifestAnswer = http.StatusUnprocessableEntity, `{"error": "the registry's manifest is older than one already seen", "code": "manifest_older"}`
	fake.mu.Unlock()

	postClosed(t, ts, srv, "/registry/install?kind=plugins&name=simple-edit&target=monbooru", url.Values{})
	j := waitJobs(t, srv)
	if last := j[len(j)-1]; last.State != registry.JobFailed || last.Reason != "the registry's manifest is older than one already seen" {
		t.Errorf("a refusal: %+v", last)
	}
	fake.mu.Lock()
	defer fake.mu.Unlock()
	if want := []string{"PUT /api/v1/install/manifest"}; !slices.Equal(fake.got, want) {
		t.Errorf("after a refusal monbooru got %v", fake.got)
	}
}

func TestAVoteLinkShowsEvenAtZero(t *testing.T) {
	tree := installTree(t)
	tree["plugins/extra.json"] = &fstest.MapFile{Data: pluginFile("extra", "go")}
	mb := httptest.NewServer(&installMonbooru{st: wireinstall.View{Allowed: true}})
	t.Cleanup(mb.Close)
	srv := newWebServer(t, mb.URL, "")
	pairMB(t, srv)
	mustUpdate(t, srv, func(c *config.Config) { c.Registry.CheckOnOpen = false })
	dir := filepath.Join(srv.stateDir, "registry")
	_ = os.MkdirAll(dir, 0o755)
	_ = os.WriteFile(filepath.Join(dir, "meta.json"), []byte(`{"version": "`+Version+`"}`), 0o644)
	stats, _ := json.Marshal(registry.Stats{Format: 1, At: time.Now(), Votes: map[string]registry.Vote{
		"rules/names":   {URL: "https://github.com/monbooru/registry/discussions/5"},
		"apps/sender":   {Up: 2, Down: 1, Stars: 7},
		"plugins/extra": {Stars: 3, URL: "https://github.com/monbooru/registry/discussions/9"},
	}})
	_ = os.WriteFile(filepath.Join(dir, "stats.json"), stats, 0o644)
	seedRegistry(t, srv, tree)
	srv.openRegistry()
	ts := newTestServer(t, srv)

	_, body := get(t, ts, "/registry?view=rules")
	if row := cellOf(body, "names"); !strings.Contains(row, `<a href="https://github.com/monbooru/registry/discussions/5" target="_blank" rel="noopener" class="status-dim" title="Thumbs up and down on its discussion">+0</a>`) {
		t.Errorf("a set with no thumbs-up yet has no vote link: %s", row)
	}
	if row := cellOf(body, "old"); strings.Contains(row, "+0") {
		t.Errorf("a set with no stats shows a vote: %s", row)
	}
	_, body = get(t, ts, "/registry?view=apps")
	if row := cellOf(body, "sender"); !strings.Contains(row, `<span class="status-dim">+2 −1</span>`) || !strings.Contains(row, "★7") || strings.Contains(row, "Thumbs up") {
		t.Errorf("votes with no link: %s", row)
	}
	_, body = get(t, ts, "/registry?view=plugins")
	if row := cellOf(body, "extra"); !strings.Contains(row, `href="https://github.com/monbooru/registry/discussions/9"`) || !strings.Contains(row, ">+0</a>") || !strings.Contains(row, "★3") {
		t.Errorf("an install row's votes: %s", row)
	}
	if row := cellOf(body, "extra"); !strings.Contains(row, `<td class="c-votes"><a href="https://github.com/monbooru/registry/discussions/9" target="_blank" rel="noopener" class="status-dim" title="Thumbs up and down on its discussion">+0</a></td><td class="c-stars">3</td>`) {
		t.Errorf("the votes and stars columns: %s", row)
	}
	_, body = get(t, ts, "/registry?view=themes")
	if row := cellOf(body, "mine"); !strings.Contains(row, `<b><a href="https://github.com/x/mine" target="_blank" rel="noopener">mine<span class="reg-ext">&nbsp;↗</span></a></b>`) || strings.Contains(row, "source ↗") ||
		!strings.Contains(row, `<td class="c-votes"><span class="status-dim">-</span></td>`) || strings.Contains(body, "c-stars") {
		t.Errorf("a row with a source and no stats: %s", row)
	}
}

func TestAWithdrawnEntryStaysWhereItIsInstalledWithItsRemove(t *testing.T) {
	tree := installTree(t)
	tree["themes/unused/theme.json"] = tree["themes/mine/theme.json"]
	tree["themes/unused/theme.css"] = tree["themes/mine/theme.css"]
	tree["themes/unused/LICENSE"] = tree["themes/mine/LICENSE"]
	tree["plugins/simple-edit.json"] = &fstest.MapFile{Data: pluginFile("simple-edit", "go")}
	tree["plugins/nobody.json"] = &fstest.MapFile{Data: pluginFile("nobody", "go")}
	var withdrawn []string
	for _, w := range [][3]string{{"themes", "mine", "bad licence"}, {"themes", "unused", "bad licence"}, {"taggers", "wd-swinv2", "unsafe"}, {"plugins", "simple-edit", "malware"}, {"plugins", "nobody", "malware"}, {"plugins", "ghost", "gone for good"}} {
		withdrawn = append(withdrawn, `{"kind": "`+w[0]+`", "name": "`+w[1]+`", "reason": "`+w[2]+`", "since": "2026-12-01"}`)
	}
	tree["registry.json"] = &fstest.MapFile{Data: []byte(strings.NewReplacer("WITHDRAWN", strings.Join(withdrawn, ", "), "NOTICE", "").Replace(regIndex))}
	fake := &installMonbooru{st: wireinstall.View{Allowed: true,
		Themes:  []wireinstall.Theme{{Name: "mine", SHA256: sets.Hash([]byte(okCSS))}},
		Plugins: []wireinstall.Plugin{{Name: "simple-edit", State: "installed"}, {Name: "ghost", State: "stopped"}},
		Workers: []wireinstall.Worker{{Name: "local", State: "online", Writable: true, Catalog: []worker.CatalogEntry{{Name: "wd-swinv2", Files: []worker.CatalogFile{{URL: hfFile, Filename: "model.onnx", Size: 5, SHA256: strings.Repeat("a", 64)}}}},
			Models: []wireinstall.Model{{Name: "wd-swinv2", State: "installed"}}}}}}
	srv, ts := signedWeb(t, fake, tree)
	if err := installer.WriteFolder(srv.ThemesDir(), "mine", map[string][]byte{"theme.css": []byte(okCSS)}); err != nil {
		t.Fatal(err)
	}
	for view, rows := range map[string]map[string]string{
		"themes":  {"mine": "withdrawn: bad licence"},
		"taggers": {"wd-swinv2": "withdrawn: unsafe"},
		"plugins": {"simple-edit": "withdrawn: malware", "ghost": "withdrawn: gone for good"},
	} {
		_, body := get(t, ts, "/registry?view="+view)
		for name, want := range rows {
			row := cellOf(body, name)
			if told(row) != want || !strings.Contains(row, "/registry/remove?") || strings.Contains(row, ">Install<") || strings.Contains(row, ">Update<") {
				t.Errorf("%s %s: %s", view, name, row)
			}
		}
		for _, gone := range []string{"unused", "nobody"} {
			if strings.Contains(body, `id="reg-`+gone+`"`) {
				t.Errorf("%s: a withdrawn %s installed nowhere is listed", view, gone)
			}
		}
	}
	_, body := get(t, ts, "/registry?view=themes")
	if row := cellOf(body, "mine"); strings.Count(row, `action="/registry/remove?`) != 2 {
		t.Errorf("mine is installed in both apps: %s", row)
	}
	for _, path := range []string{"/registry/install?kind=themes&name=mine&target=monloader", "/registry/install?kind=plugins&name=simple-edit&target=monbooru"} {
		if resp := postClosed(t, ts, srv, path, url.Values{}); resp.StatusCode != http.StatusNotFound {
			t.Errorf("%s answered %d", path, resp.StatusCode)
		}
	}
}

func TestAWithdrawnPluginThatRunsKeepsItsDisable(t *testing.T) {
	tree := installTree(t)
	tree["plugins/simple-edit.json"] = &fstest.MapFile{Data: pluginFile("simple-edit", "go")}
	tree["registry.json"] = &fstest.MapFile{Data: []byte(strings.NewReplacer("WITHDRAWN", `{"kind": "plugins", "name": "simple-edit", "reason": "malware", "since": "2026-12-01"}`, "NOTICE", "").Replace(regIndex))}
	fake := &installMonbooru{st: wireinstall.View{Allowed: true, Plugins: []wireinstall.Plugin{{Name: "simple-edit", State: wireinstall.Running}}}}
	srv, ts := signedWeb(t, fake, tree)
	mustUpdate(t, srv, func(c *config.Config) { c.Monbooru.WebURL = "http://booru.lan/" })
	_, body := get(t, ts, "/registry?view=plugins")
	row := cellOf(body, "simple-edit")
	for _, want := range []string{`<a href="http://booru.lan/settings#plugins" target="_blank" rel="noopener" class="lnk">Settings ↗</a>`, ">withdrawn, running<", ">malware<", `action="/registry/disable?name=simple-edit"`} {
		if !strings.Contains(row, want) {
			t.Errorf("a withdrawn plugin that runs lacks %s: %s", want, row)
		}
	}
	if strings.Contains(row, "/registry/remove?") {
		t.Errorf("a running plugin offers its remove: %s", row)
	}
}

func TestWithInstallsNotOfferedTaggersAndPluginsAreStillListed(t *testing.T) {
	tree := installTree(t)
	tree["plugins/linked.json"] = &fstest.MapFile{Data: []byte(`{"format": 1, "description": "linked", "by": "someone", "source": "https://github.com/x/linked", "language": "python", "contract": 1, "monbooru": "v1.22.1", "asks": ["read"], "adds": "a tag cloud"}`)}
	fake := &installMonbooru{st: wireinstall.View{Allowed: true, Workers: []wireinstall.Worker{{Name: "local", State: "online", Writable: true}}}}
	srv, ts := signedWeb(t, fake, tree)
	mustUpdate(t, srv, func(c *config.Config) { c.Registry.Install = false })
	for view, name := range map[string]string{"taggers": "wd-swinv2", "plugins": "linked"} {
		_, body := get(t, ts, "/registry?view="+view)
		if !strings.Contains(body, `class="reg-view active">`+view+`</a>`) || !strings.Contains(body, "Installs into monbooru are turned off in the options.") {
			t.Errorf("%s: the view or its banner is missing: %s", view, truncate(body))
		}
		row := cellOf(body, name)
		if row == "" || strings.Contains(row, "c-state") || strings.Contains(row, "/registry/install?") {
			t.Errorf("%s: %s", view, row)
		}
	}
	fake.mu.Lock()
	defer fake.mu.Unlock()
	if len(fake.got) != 0 {
		t.Errorf("monbooru was asked %v", fake.got)
	}
}

func TestAWithdrawnEntryInstalledSaysMonbooruTurnsItOff(t *testing.T) {
	tree := installTree(t)
	tree["plugins/simple-edit.json"] = &fstest.MapFile{Data: pluginFile("simple-edit", "go")}
	var withdrawn []string
	for _, w := range [][3]string{{"taggers", "wd-swinv2", "unsafe"}, {"plugins", "simple-edit", "malware"}, {"plugins", "ghost", "gone for good"}} {
		withdrawn = append(withdrawn, `{"kind": "`+w[0]+`", "name": "`+w[1]+`", "reason": "`+w[2]+`", "since": "2026-12-01"}`)
	}
	tree["registry.json"] = &fstest.MapFile{Data: []byte(strings.NewReplacer("WITHDRAWN", strings.Join(withdrawn, ", "), "NOTICE", "").Replace(regIndex))}
	fake := &installMonbooru{st: wireinstall.View{Allowed: true, Signed: true,
		Plugins: []wireinstall.Plugin{{Name: "simple-edit", State: "running"}, {Name: "ghost", State: "stopped"}},
		Workers: []wireinstall.Worker{{Name: "local", State: "online", Writable: true, Catalog: []worker.CatalogEntry{{Name: "wd-swinv2", Files: []worker.CatalogFile{{URL: hfFile, Filename: "model.onnx", Size: 5, SHA256: strings.Repeat("a", 64)}}}},
			Models: []wireinstall.Model{{Name: "wd-swinv2", State: "installed", Enabled: true}}}}}}
	srv, ts := signedWeb(t, fake, tree)
	holdManifest(t, srv, nil, wireregistry.Withdrawn{Kind: registry.KindPlugins, Name: "simple-edit"}, wireregistry.Withdrawn{Kind: registry.KindTaggers, Name: "wd-swinv2"})
	cells := func() (plugin, ghost, tagger string) {
		_, body := get(t, ts, "/registry?view=plugins")
		plugin, ghost = cellOf(body, "simple-edit"), cellOf(body, "ghost")
		_, body = get(t, ts, "/registry?view=taggers")
		return plugin, ghost, cellOf(body, "wd-swinv2")
	}

	plugin, ghost, tagger := cells()
	if told(plugin) != "withdrawn, running: malware; monbooru turns it off" {
		t.Errorf("a running plugin the manifest withdraws: %s", plugin)
	}
	if told(tagger) != "withdrawn: unsafe; monbooru turns it off" || !strings.Contains(tagger, "/registry/remove?") {
		t.Errorf("an enabled tagger the manifest withdraws: %s", tagger)
	}
	if told(ghost) != "withdrawn: gone for good" {
		t.Errorf("a plugin only registry.json withdraws: %s", ghost)
	}

	fake.mu.Lock()
	fake.st.Plugins[0] = wireinstall.Plugin{Name: "simple-edit", State: "installed", Reason: "withdrawn by the registry"}
	fake.st.Workers[0].Models[0] = wireinstall.Model{Name: "wd-swinv2", State: "installed", Reason: "withdrawn by the registry"}
	fake.mu.Unlock()
	plugin, _, tagger = cells()
	if told(plugin) != "withdrawn: malware; monbooru turned it off" || !strings.Contains(plugin, "/registry/remove?") {
		t.Errorf("a plugin monbooru turned off: %s", plugin)
	}
	if told(tagger) != "withdrawn: unsafe; monbooru turned it off" {
		t.Errorf("a tagger monbooru turned off: %s", tagger)
	}

	fake.mu.Lock()
	fake.st.Signed = false
	fake.st.Plugins[0] = wireinstall.Plugin{Name: "simple-edit", State: "installed"}
	fake.mu.Unlock()
	if plugin, _, _ := cells(); told(plugin) != "withdrawn: malware" {
		t.Errorf("a monbooru that takes no manifest: %s", plugin)
	}
}

func TestAnEntryOfANewerFormatIsGreyedInEveryInstallView(t *testing.T) {
	tree := installTree(t)
	tree["themes/future/theme.json"] = &fstest.MapFile{Data: []byte(`{"format": 2, "description": "Later", "by": "someone"}`)}
	tree["taggers/future/model.json"] = &fstest.MapFile{Data: []byte(`{"version": 2, "description": "Later", "by": "someone", "files": []}`)}
	tree["plugins/future.json"] = &fstest.MapFile{Data: []byte(`{"format": 3, "description": "Later", "by": "someone"}`)}
	_, ts := signedWeb(t, &installMonbooru{st: wireinstall.View{Allowed: true, Workers: []wireinstall.Worker{{Name: "local", State: "online", Writable: true}}}}, tree)
	for _, view := range []string{"themes", "taggers", "plugins"} {
		_, body := get(t, ts, "/registry?view="+view)
		if row := cellOf(body, "future"); !strings.Contains(row, "lk-off") || !strings.Contains(row, "needs a newer monloader") || strings.Contains(row, ">Install<") {
			t.Errorf("%s: %s", view, row)
		}
	}
}

func TestWithInstallsNotOfferedThemesInstallIntoMonloaderAlone(t *testing.T) {
	fake := &installMonbooru{st: wireinstall.View{Allowed: true, Themes: []wireinstall.Theme{{Name: "mine", SHA256: sets.Hash([]byte(okCSS))}}}}
	srv, ts := installWeb(t, fake)
	mustUpdate(t, srv, func(c *config.Config) { c.Registry.Install = false })
	_, body := get(t, ts, "/registry?view=themes")
	if row := cellOf(body, "mine"); strings.Contains(row, `class="c-where"`) || strings.Contains(row, "target=monbooru") || !strings.Contains(row, "target=monloader") {
		t.Errorf("the themes view keeps monbooru's column: %s", row)
	}
	for _, path := range []string{"/registry/install?kind=themes&name=mine&target=monbooru", "/registry/remove?kind=themes&name=mine&target=monbooru"} {
		if resp := postClosed(t, ts, srv, path, url.Values{}); resp.StatusCode != http.StatusNotFound {
			t.Errorf("%s answered %d", path, resp.StatusCode)
		}
	}
	waitJobs(t, srv)
	fake.mu.Lock()
	defer fake.mu.Unlock()
	if len(fake.got) != 0 {
		t.Errorf("monbooru got %v", fake.got)
	}
}

func TestAnEndedInstallSaysHowItWentOnAnyView(t *testing.T) {
	srv, ts := installWeb(t, &installMonbooru{status: http.StatusNotFound})
	postClosed(t, ts, srv, "/registry/install?kind=themes&name=mine&target=monloader", url.Values{})
	waitJobs(t, srv)
	_, body := get(t, ts, "/registry?view=rules")
	if !strings.Contains(body, `<div class="flash flash-ok">Installed mine in monloader.</div></div>`) {
		t.Fatal("the rules view does not say how the install went")
	}
	_, body = get(t, ts, "/registry?view=themes&kind=ok&msg=Removed+mine+from+monloader.")
	if !strings.Contains(body, "reg-banner") || !strings.Contains(body, `<div id="action-flash" data-action-flash role="status"><div class="flash flash-ok">Removed mine from monloader.</div></div>`) {
		t.Errorf("after a remove: %s", truncate(body))
	}
}

func TestAPluginNotInGoIsItsRepositoryLink(t *testing.T) {
	tree := installTree(t)
	tree["plugins/scripted.json"] = &fstest.MapFile{Data: []byte(`{"format": 1, "description": "scripted", "by": "someone", "source": "https://github.com/x/scripted", "language": "python", "contract": 1, "monbooru": "v1.22.1", "asks": ["read"], "adds": "a tag cloud"}`)}
	_, ts := signedWeb(t, &installMonbooru{st: wireinstall.View{Allowed: true}}, tree)
	_, body := get(t, ts, "/registry?view=plugins")
	row := cellOf(body, "scripted")
	cell := cellFor(row, targetMonbooru)
	if !strings.Contains(cell, `<a href="https://github.com/x/scripted" target="_blank" rel="noopener" class="lnk">Repository ↗</a>`) || strings.Count(row, "https://github.com/x/scripted") != 2 {
		t.Errorf("the cell is not the repository's link: %s", cell)
	}
	if strings.Contains(cell, "source ↗") {
		t.Errorf("a plugin not in Go has a source button: %s", cell)
	}
}

func TestAPluginMonloaderInstallsLinksItsSource(t *testing.T) {
	tree := installTree(t)
	tree["plugins/simple-edit.json"] = &fstest.MapFile{Data: pluginFile("simple-edit", "go")}
	_, ts := signedWeb(t, &installMonbooru{st: wireinstall.View{Allowed: true}}, tree)
	_, body := get(t, ts, "/registry?view=plugins")
	row := cellOf(body, "simple-edit")
	cell := cellFor(row, targetMonbooru)
	if !strings.Contains(row, `<b><a href="`) || !strings.Contains(row, `<span class="reg-ext">`) || strings.Contains(cell, "Source ↗") {
		t.Errorf("the source is not on the name alone: %s", row)
	}
}

func TestARefusedTokenIsNotAMonbooruThatIsDown(t *testing.T) {
	refused := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusUnauthorized)
		_, _ = w.Write([]byte(`{"error":"invalid bearer token","code":"unauthorized"}`))
	}))
	t.Cleanup(refused.Close)
	srv := newWebServer(t, refused.URL, "")
	pairMB(t, srv)
	mustUpdate(t, srv, func(c *config.Config) { c.Registry.CheckOnOpen = false })
	seedRegistry(t, srv, installTree(t))
	ts := newTestServer(t, srv)
	for path, want := range map[string]string{
		"/registry?view=themes":  "monbooru refused monloader's token. Pair again in Settings. Themes install into monloader only.</div>",
		"/settings":              "(galleries unavailable; monbooru refused monloader's token)",
		"/sites/danbooru/dialog": "(folders unavailable; monbooru refused monloader's token)",
	} {
		_, body := get(t, ts, path)
		body = html.UnescapeString(body)
		if !strings.Contains(body, want) || strings.Contains(body, "monbooru does not answer") || strings.Contains(body, "monbooru unreachable") {
			t.Errorf("%s lacks %q, or reads as down", path, want)
		}
	}
}

func TestEachViewsBannerSaysWhatItMeansThere(t *testing.T) {
	tree := installTree(t)
	tree["plugins/simple-edit.json"] = &fstest.MapFile{Data: pluginFile("simple-edit", "go")}
	down := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {}))
	down.Close()
	srv := newWebServer(t, down.URL, "")
	pairMB(t, srv)
	mustUpdate(t, srv, func(c *config.Config) { c.Registry.CheckOnOpen = false })
	seedRegistry(t, srv, tree)
	ts := newTestServer(t, srv)
	for _, view := range []string{"themes", "taggers", "plugins"} {
		_, body := get(t, ts, "/registry?view="+view)
		want := "monbooru does not answer.</div>"
		if view == "themes" {
			want = "monbooru does not answer. Themes install into monloader only.</div>"
		}
		if !strings.Contains(body, want) || strings.Contains(body, "dial tcp") {
			t.Errorf("%s: the banner is not plain", view)
		}
		if strings.Contains(body, `<th class="c-where">`) || strings.Contains(body, `<th class="c-status">`) != (view == "themes") {
			t.Errorf("%s keeps monbooru's column under the banner", view)
		}
	}
	mustUpdate(t, srv, func(c *config.Config) { c.Registry.Install = false })
	const optionOff = "Installs into monbooru are turned off in the options."
	if _, body := get(t, ts, "/registry?view=themes"); !strings.Contains(body, optionOff+" Themes install into monloader only.</div>") {
		t.Error("the themes do not say the option keeps them out of monbooru")
	}
	mustUpdate(t, srv, func(c *config.Config) { c.Auth.Tokens = nil })
	if _, body := get(t, ts, "/registry?view=themes"); strings.Contains(body, "reg-banner") {
		t.Error("the option off warns on themes with no monbooru paired")
	}
	mustUpdate(t, srv, func(c *config.Config) { c.Registry.Install = true })
	for view, want := range map[string]string{
		"themes":  "No monbooru is paired: themes install into monloader only.",
		"taggers": "Pair a monbooru to install taggers into its workers.",
		"plugins": "Pair a monbooru to install plugins.",
	} {
		if _, body := get(t, ts, "/registry?view="+view); !strings.Contains(body, want) {
			t.Errorf("%s lacks %q", view, want)
		}
	}
	_, ts = installWeb(t, &installMonbooru{status: http.StatusNotFound})
	if _, body := get(t, ts, "/registry?view=themes"); !strings.Contains(body, "Installing into monbooru needs monbooru v2.0.0.") || !strings.Contains(body, "target=monloader") {
		t.Error("an old monbooru's banner on themes")
	}
}

func TestSendingATaggersFileReportsItsProgress(t *testing.T) {
	weights := []byte(strings.Repeat("w", 600<<10))
	sum := hexSum(weights)
	files := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { _, _ = w.Write(weights) }))
	t.Cleanup(files.Close)
	fake := &installMonbooru{st: wireinstall.View{Allowed: true, Workers: []wireinstall.Worker{{Name: "local", State: "online", Writable: true,
		Catalog: []worker.CatalogEntry{{Name: "wd-swinv2", Files: []worker.CatalogFile{{URL: hfFile, Filename: "model.onnx", Size: int64(len(weights)), SHA256: sum}}}}}}}}
	srv, _ := installWeb(t, fake)
	srv.Installs.Fetches = toLocal(files)
	var sent []int
	err := srv.Installs.Tagger(context.Background(), "wd-swinv2", "local", func(step string, pct int) {
		if step == "sending model.onnx (1/1)" {
			sent = append(sent, pct)
		}
	})
	if err != nil {
		t.Fatal(err)
	}
	if len(sent) < 3 || sent[len(sent)-1] != 100 || !slices.IsSorted(sent) {
		t.Errorf("the send reported %v", sent)
	}
}

func TestARunningJobsCellMovesWithTheJobLine(t *testing.T) {
	srv, ts := installWeb(t, &installMonbooru{st: wireinstall.View{Allowed: true}})
	release := make(chan struct{})
	t.Cleanup(func() { close(release) })
	srv.transfers.Add(registry.KindThemes, "mine", targetMonloader, func(ctx context.Context, report registry.Report) error {
		report("writing", 40)
		<-release
		return nil
	})
	for i := 0; i < 100 && srv.transfers.Jobs()[0].Step != "writing"; i++ {
		time.Sleep(10 * time.Millisecond)
	}
	_, body := get(t, ts, "/registry?view=themes")
	id := fmt.Sprintf(`id="reg-job-%d"`, srv.transfers.Jobs()[0].ID)
	if !strings.Contains(cellOf(body, "mine"), id) {
		t.Fatalf("the cell carries no id the poll can reach: %s", cellOf(body, "mine"))
	}
	_, poll := get(t, ts, "/internal/registry-status?view=themes")
	if !strings.Contains(poll, id+` hx-swap-oob="true"`) || !strings.Contains(poll, "writing 40%") {
		t.Errorf("the poll does not move the cell: %s", poll)
	}
	if _, poll = get(t, ts, "/internal/registry-status?view=rules"); strings.Contains(poll, "hx-swap-oob") {
		t.Errorf("the poll sends a cell the view does not draw: %s", poll)
	}
}

func TestThePollRedrawsTheTabWhenAJobEndsWithOthersQueued(t *testing.T) {
	srv, ts := installWeb(t, &installMonbooru{st: wireinstall.View{Allowed: true}})
	release := make(chan struct{})
	t.Cleanup(func() { close(release) })
	srv.transfers.Add(registry.KindThemes, "mine", targetMonloader, func(context.Context, registry.Report) error { return nil })
	srv.transfers.Add(registry.KindThemes, "elsewhere", targetMonloader, func(context.Context, registry.Report) error {
		<-release
		return nil
	})
	for i := 0; i < 100 && srv.transfers.Jobs()[0].State != registry.JobDone; i++ {
		time.Sleep(10 * time.Millisecond)
	}
	resp, err := ts.Client().Get(ts.URL + "/internal/registry-status?view=themes")
	if err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()
	if resp.Header.Get("HX-Trigger") != "registry-changed" {
		t.Fatal("a job that ended does not redraw the tab while another is queued")
	}
	_, body := get(t, ts, "/registry?view=themes")
	if !strings.Contains(body, "Installed mine in monloader.") {
		t.Error("the redraw does not say how the job went")
	}
	resp, err = ts.Client().Get(ts.URL + "/internal/registry-status?view=themes")
	if err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()
	if resp.Header.Get("HX-Trigger") != "" {
		t.Error("the poll redraws the tab again for a job already told")
	}
}

func TestACancelComesBackOnceTheJobHasEnded(t *testing.T) {
	fake := &installMonbooru{st: wireinstall.View{Allowed: true}}
	srv, ts := installWeb(t, fake)
	job, _ := srv.transfers.Add(registry.KindThemes, "mine", targetMonbooru, func(ctx context.Context, report registry.Report) error {
		report("sending", 10)
		<-ctx.Done()
		time.Sleep(200 * time.Millisecond)
		return ctx.Err()
	})
	for i := 0; i < 100 && srv.transfers.Jobs()[0].State != registry.JobRunning; i++ {
		time.Sleep(10 * time.Millisecond)
	}
	resp := postForm(t, ts, srv, "/registry/jobs/"+strconv.Itoa(job.ID)+"/cancel", url.Values{"view": {"themes"}})
	resp.Body.Close()
	if j := srv.transfers.Jobs()[0]; j.State != registry.JobCanceled {
		t.Errorf("the cancel came back with the job %s", j.State)
	}
	next, _ := srv.transfers.Add(registry.KindThemes, "elsewhere", targetMonbooru, func(ctx context.Context, report registry.Report) error {
		<-ctx.Done()
		return ctx.Err()
	})
	req, _ := http.NewRequest(http.MethodPost, ts.URL+"/registry/jobs/"+strconv.Itoa(next.ID)+"/cancel", strings.NewReader(url.Values{"view": {"themes"}, "_csrf": {srv.Sessions.CSRFToken("anon")}}.Encode()))
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	req.Header.Set("HX-Request", "true")
	resp, err := ts.Client().Do(req)
	if err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()
	if resp.StatusCode != http.StatusNoContent || resp.Header.Get("HX-Trigger") != "registry-changed" {
		t.Errorf("a cancel from the tab answered %d, trigger %q", resp.StatusCode, resp.Header.Get("HX-Trigger"))
	}
}

func TestAnInstallOfATaggerAlreadyUpToDateEndsDone(t *testing.T) {
	model := []byte(`{"version": 1, "description": "WD", "by": "someone", "files": [{"url": "` + hfFile + `", "filename": "model.onnx", "size": 5, "sha256": "` + strings.Repeat("a", 64) + `"}], "gated": false, "default_threshold": 0.35}`)
	tree := installTree(t)
	tree["taggers/wd-swinv2/model.json"] = &fstest.MapFile{Data: model}
	fake := &installMonbooru{st: wireinstall.View{Allowed: true, Signed: true, Workers: []wireinstall.Worker{{Name: "local", State: "online", Writable: true,
		Models:  []wireinstall.Model{{Name: "wd-swinv2", State: wireinstall.Installed}},
		Catalog: []worker.CatalogEntry{{Name: "wd-swinv2", Registry: map[string]string{"model.json": hexSum(model)}, Files: []worker.CatalogFile{{URL: hfFile, Filename: "model.onnx", Size: 5, SHA256: strings.Repeat("a", 64)}}}}}}}}
	srv, ts := signedWeb(t, fake, tree)
	holdManifest(t, srv, map[string][]byte{"taggers/wd-swinv2/model.json": model})
	postClosed(t, ts, srv, "/registry/install?kind=taggers&name=wd-swinv2&target=local", url.Values{})
	if j := waitJobs(t, srv)[0]; j.State != registry.JobDone {
		t.Errorf("the job: %+v", j)
	}
	fake.mu.Lock()
	defer fake.mu.Unlock()
	if len(fake.got) != 0 {
		t.Errorf("monbooru got %v", fake.got)
	}
}

func TestACheckingJobSaysNoPercentage(t *testing.T) {
	srv, ts := installWeb(t, &installMonbooru{st: wireinstall.View{Allowed: true}})
	release := make(chan struct{})
	t.Cleanup(func() { close(release) })
	srv.transfers.Add(registry.KindThemes, "mine", targetMonloader, func(ctx context.Context, report registry.Report) error {
		report(installer.StepChecking, 95)
		<-release
		return nil
	})
	srv.transfers.Add(registry.KindThemes, "elsewhere", targetMonloader, func(context.Context, registry.Report) error { return nil })
	for i := 0; i < 100 && srv.transfers.Jobs()[0].Step != installer.StepChecking; i++ {
		time.Sleep(10 * time.Millisecond)
	}
	_, body := get(t, ts, "/registry?view=themes")
	_, poll := get(t, ts, "/internal/registry-status?view=themes")
	for _, page := range []string{body, poll} {
		if strings.Contains(page, "95%<") || strings.Count(page, ">checking...</span>") < 2 || !strings.Contains(page, `<div class="meter-fill" style="width:95%">`) {
			t.Errorf("a checking job: %s", truncate(page))
		}
		if !strings.Contains(page, `<div class="reg-job queued"><span class="reg-job-what"><b>elsewhere</b> <span class="status-dim">to monloader</span></span><span class="reg-job-state status-dim">queued</span>`) {
			t.Errorf("a queued job has a bar: %s", truncate(page))
		}
	}
}

func TestAGatedTaggerAsksForATokenBeforeItsInstall(t *testing.T) {
	fake := &installMonbooru{st: wireinstall.View{Allowed: true, Workers: []wireinstall.Worker{{Name: "local", State: "online", Writable: true,
		Catalog: []worker.CatalogEntry{{Name: "wd-swinv2", Gated: true, Files: []worker.CatalogFile{{URL: hfFile, Filename: "model.onnx", Size: 5, SHA256: strings.Repeat("a", 64)}}}}}}}}
	srv, ts := installWeb(t, fake)
	_, body := get(t, ts, "/registry?view=taggers")
	if row := cellOf(body, "wd-swinv2"); !strings.Contains(row, "needs a Hugging Face token") || !strings.Contains(row, `showModal();document.getElementById('reg-hf-token').focus()">Set token</button>`) || strings.Contains(row, ">Install<") {
		t.Errorf("no token: %s", row)
	}
	if err := srv.Installs.Tagger(context.Background(), "wd-swinv2", "local", func(string, int) {}); err == nil || !strings.Contains(err.Error(), "Hugging Face token") {
		t.Errorf("an install with no token: %v", err)
	}
	mustUpdate(t, srv, func(c *config.Config) { c.Registry.HFToken = "hf_x" })
	_, body = get(t, ts, "/registry?view=taggers")
	if row := cellOf(body, "wd-swinv2"); !strings.Contains(row, ">Install<") {
		t.Errorf("with a token: %s", row)
	}
}

func signedBranch(t *testing.T, srv *Server) (archive string, sign func(at time.Time) []byte) {
	t.Helper()
	pub, priv, _ := ed25519.GenerateKey(rand.Reader)
	var body, sig atomic.Value
	branch := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/signed/manifest.json":
			_, _ = w.Write(body.Load().([]byte))
		case "/signed/manifest.sig":
			_, _ = w.Write(sig.Load().([]byte))
		default:
			w.WriteHeader(http.StatusNotModified)
		}
	}))
	t.Cleanup(branch.Close)
	srv.reg.Sign(func() registry.Signing { return registry.Signing{Base: branch.URL + "/signed/", Key: pub} })
	return branch.URL + "/registry.tar.gz", func(at time.Time) []byte {
		m, _ := json.Marshal(wireregistry.Manifest{Format: 1, At: at, Files: map[string]string{}})
		body.Store(m)
		sig.Store([]byte(base64.StdEncoding.EncodeToString(ed25519.Sign(priv, m))))
		return m
	}
}

func TestARefreshPassesANewerManifestToMonbooruWithNoFiles(t *testing.T) {
	fake := &installMonbooru{st: wireinstall.View{Allowed: true, Signed: true}}
	srv, ts := signedWeb(t, fake, installTree(t))
	archive, sign := signedBranch(t, srv)
	var logs bytes.Buffer
	log.SetOutput(&logs)
	t.Cleanup(func() { log.SetOutput(os.Stderr) })
	now := time.Now().UTC().Truncate(time.Second)

	m := sign(now)
	srv.reg.RefreshNow(archive)
	fake.mu.Lock()
	if want := []string{"PUT /api/v1/install/manifest"}; !slices.Equal(fake.got, want) {
		t.Fatalf("monbooru got %v", fake.got)
	}
	if b := sentBundle(t, fake); !bytes.Equal(b.Manifest, m) || b.Signature == "" || len(b.Files) != 0 {
		t.Errorf("the bundle: %d files, %s", len(b.Files), b.Manifest)
	}
	fake.got = nil
	fake.mu.Unlock()
	srv.reg.RefreshNow(archive)
	fake.mu.Lock()
	if len(fake.got) != 0 {
		t.Errorf("the same manifest is passed again: %v", fake.got)
	}
	fake.mu.Unlock()

	for i, c := range []struct {
		status int
		answer string
		logged string
	}{
		{http.StatusNotFound, "", ""},
		{http.StatusConflict, `{"code": "older_manifest", "error": "the registry's manifest is older than one already seen"}`, "older than one already seen"},
		{http.StatusConflict, `{"code": "stale_manifest", "error": "the registry's manifest is more than 7 days old"}`, "more than 7 days old"},
	} {
		fake.mu.Lock()
		fake.manifestStatus, fake.manifestAnswer, fake.got = c.status, c.answer, nil
		fake.mu.Unlock()
		logs.Reset()
		sign(now.Add(time.Duration(i+1) * time.Minute))
		srv.reg.RefreshNow(archive)
		fake.mu.Lock()
		got := fake.got
		fake.mu.Unlock()
		if len(got) != 1 {
			t.Errorf("%d: monbooru got %v", c.status, got)
		}
		_, body := get(t, ts, "/registry?view=plugins")
		if srv.reg.View().Err != "" || strings.Contains(body, "already seen") || strings.Contains(body, "7 days old") {
			t.Errorf("%d: a refusal is shown: %q", c.status, srv.reg.View().Err)
		}
		warned := strings.Contains(logs.String(), "WARN registry: passing the signed manifest to monbooru")
		if warned != (c.logged != "") || !strings.Contains(logs.String(), c.logged) {
			t.Errorf("%d: logged %q", c.status, logs.String())
		}
	}
}

func TestTheManifestHeldIsPassedAtStartToASignedMonbooru(t *testing.T) {
	fastOffer(t)
	fake := &installMonbooru{st: wireinstall.View{Allowed: true}}
	var cut atomic.Int32
	cut.Store(1)
	mb := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if cut.Add(-1) >= 0 {
			conn, _, _ := w.(http.Hijacker).Hijack()
			_ = conn.Close()
			return
		}
		fake.ServeHTTP(w, r)
	}))
	t.Cleanup(mb.Close)
	srv := newWebServer(t, mb.URL, "")
	pairMB(t, srv)
	start := func() []string {
		t.Helper()
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		srv.Installs.PassManifestAtStart(ctx)
		if ctx.Err() != nil {
			t.Fatal("it did not return")
		}
		fake.mu.Lock()
		defer fake.mu.Unlock()
		got := fake.got
		fake.got = nil
		return got
	}

	if got := start(); len(got) != 0 {
		t.Errorf("no manifest held: monbooru got %v", got)
	}
	holdManifest(t, srv, nil)
	cut.Store(1)
	if got := start(); len(got) != 0 {
		t.Errorf("a monbooru that does not say signed got %v", got)
	}
	fake.mu.Lock()
	fake.st.Signed = true
	fake.mu.Unlock()
	cut.Store(1)
	if got := start(); !slices.Equal(got, []string{"PUT /api/v1/install/manifest"}) {
		t.Fatalf("a signed monbooru got %v", got)
	}
	fake.mu.Lock()
	if b := sentBundle(t, fake); !bytes.Equal(b.Manifest, srv.reg.View().Signed.Manifest) || len(b.Files) != 0 {
		t.Errorf("the bundle: %d files, %s", len(b.Files), b.Manifest)
	}
	fake.mu.Unlock()
	holdManifestAt(t, srv, time.Now().Add(-8*24*time.Hour), nil)
	if got := start(); len(got) != 0 {
		t.Errorf("a stale manifest is passed: %v", got)
	}
}

func TestAStaleManifestHeldOffersNothingAndSendsNoBundle(t *testing.T) {
	tree := installTree(t)
	tree["plugins/extra.json"] = &fstest.MapFile{Data: pluginFile("extra", "go")}
	fake := &installMonbooru{st: wireinstall.View{Allowed: true, Signed: true, Platform: "linux_amd64",
		Workers: []wireinstall.Worker{{Name: "local", State: "online", Writable: true}}}}
	srv, ts := signedWeb(t, fake, tree)
	holdManifestAt(t, srv, time.Now().Add(-8*24*time.Hour), map[string][]byte{"plugins/extra.json": tree["plugins/extra.json"].Data, "taggers/wd-swinv2/model.json": tree["taggers/wd-swinv2/model.json"].Data})
	const outOfDate = "the registry&#39;s signed list is out of date"
	if _, body := get(t, ts, "/registry?view=plugins"); !strings.Contains(cellOf(body, "extra"), outOfDate) || strings.Contains(cellOf(body, "extra"), ">Install<") {
		t.Errorf("plugin: %s", cellOf(body, "extra"))
	}
	if _, body := get(t, ts, "/registry?view=taggers"); !strings.Contains(cellOf(body, "wd-swinv2"), outOfDate) || strings.Contains(cellOf(body, "wd-swinv2"), ">Install<") {
		t.Errorf("tagger: %s", cellOf(body, "wd-swinv2"))
	}
	if err := srv.Installs.Plugin(context.Background(), "extra", func(string, int) {}); err == nil || !strings.Contains(err.Error(), "the registry's signed list is out of date") {
		t.Errorf("a plugin install: %v", err)
	}
	if err := srv.Installs.Tagger(context.Background(), "wd-swinv2", "local", func(string, int) {}); err == nil || !strings.Contains(err.Error(), "the registry's signed list is out of date") {
		t.Errorf("a tagger install: %v", err)
	}
	fake.mu.Lock()
	defer fake.mu.Unlock()
	if len(fake.got) != 0 {
		t.Errorf("monbooru got %v", fake.got)
	}
}

func TestAnEntryTheManifestDoesNotListYetSaysSo(t *testing.T) {
	tree := installTree(t)
	tree["plugins/fresh.json"] = &fstest.MapFile{Data: pluginFile("fresh", "go")}
	st := wireinstall.View{Allowed: true, Signed: true, Platform: "linux_amd64", Workers: []wireinstall.Worker{{Name: "local", State: "online", Writable: true,
		Catalog: []worker.CatalogEntry{{Name: "joytag", Files: []worker.CatalogFile{{URL: hfFile, Filename: "model.onnx", Size: 5, SHA256: strings.Repeat("a", 64)}}}}}}}
	_, ts := signedWeb(t, &installMonbooru{st: st}, tree)
	if _, body := get(t, ts, "/registry?view=plugins"); !strings.Contains(cellOf(body, "fresh"), "not yet signed by the registry") {
		t.Errorf("plugin: %s", cellOf(body, "fresh"))
	}
	if _, body := get(t, ts, "/registry?view=taggers"); !strings.Contains(cellOf(body, "wd-swinv2"), "not yet signed by the registry") {
		t.Errorf("tagger: %s", cellOf(body, "wd-swinv2"))
	}
}

func hexSum(data []byte) string {
	h := sha256.Sum256(data)
	return hex.EncodeToString(h[:])
}

func hfAt(file string) string { return strings.TrimSuffix(hfFile, "model.onnx") + file }

func editedTagger(t *testing.T, weights, tags, extra []byte) (tree fstest.MapFS, old worker.CatalogEntry) {
	t.Helper()
	tree = installTree(t)
	file := func(name string, data []byte) string {
		return `{"url": "` + hfAt(name) + `", "filename": "` + name + `", "size": ` + strconv.Itoa(len(data)) + `, "sha256": "` + hexSum(data) + `"}`
	}
	model := []byte(`{"version": 1, "description": "WD", "by": "someone", "files": [` + file("model.onnx", weights) + `, ` + file("tags.csv", tags) + `, ` + file("extra.bin", extra) + `], "gated": false, "default_threshold": 0.35}`)
	dispatch := []byte("{\"general\": 0.4}\n")
	tree["taggers/wd-swinv2/model.json"] = &fstest.MapFile{Data: model}
	tree["taggers/wd-swinv2/dispatch_default.json"] = &fstest.MapFile{Data: dispatch}
	old = worker.CatalogEntry{Name: "wd-swinv2", Files: []worker.CatalogFile{
		{URL: hfAt("model.onnx"), Filename: "model.onnx", Size: int64(len(weights)), SHA256: hexSum(weights)},
		{URL: hfAt("tags.csv"), Filename: "tags.csv", Size: 3, SHA256: strings.Repeat("d", 64)},
	}, Registry: map[string]string{"model.json": strings.Repeat("e", 64), "dispatch_default.json": hexSum(dispatch)}}
	return tree, old
}

func taggerFiles(tree fstest.MapFS) map[string][]byte {
	files := map[string][]byte{}
	for p, f := range tree {
		if strings.HasPrefix(p, "taggers/wd-swinv2/") {
			files[p] = f.Data
		}
	}
	return files
}

type lineOf struct{ place, state, why, acts string }

func column(row, class string) []string {
	_, cell, ok := strings.Cut(row, `<td class="`+class+`"`)
	if !ok {
		return nil
	}
	cell, _, _ = strings.Cut(cell, "</td>")
	lines := strings.Split(cell, `class="reg-ln`)[1:]
	for i := range lines {
		if i < len(lines)-1 {
			lines[i] = lines[i][:strings.LastIndex(lines[i], "<span")]
		}
	}
	return lines
}

func linesOf(row string) []lineOf {
	where, acts := column(row, "c-where"), column(row, "c-do")
	whys := whyText.FindAllStringSubmatch(row, -1)
	var out []lineOf
	states := column(row, "c-state")
	for i, state := range states {
		l := lineOf{state: `<span class="reg-ln` + state}
		if i < len(acts) {
			l.acts = `<span class="reg-ln` + acts[i]
		}
		if len(where) > 0 {
			l.place = html.UnescapeString(titleText.FindStringSubmatch(where[i])[1])
		}
		if k := slices.IndexFunc(whys, func(m []string) bool { return len(states) == 1 || strings.HasPrefix(m[1], l.place+": ") }); k >= 0 {
			l.why = strings.Replace(whys[k][0], l.place+": ", "", 1)
			whys = slices.Delete(whys, k, k+1)
		}
		out = append(out, l)
	}
	return out
}

func (l lineOf) html() string { return l.state + l.acts + l.why }

func cellFor(row, target string) string {
	for _, l := range linesOf(row) {
		if l.place == target || l.place == "" {
			return l.html()
		}
	}
	return ""
}

var (
	titleText = regexp.MustCompile(`title="([^"]*)"`)
	stateText = regexp.MustCompile(`class="reg-ln[^>]*>([^<]*)<`)
	whyText   = regexp.MustCompile(`<div class="reg-why[^>]*>([^<]*)</div>`)
)

func told(line string) string {
	if lines := linesOf(line); len(lines) > 0 {
		line = lines[0].html()
	}
	var out []string
	for _, re := range []*regexp.Regexp{stateText, whyText} {
		if m := re.FindStringSubmatch(line); m != nil && m[1] != "" && m[1] != "-" {
			out = append(out, html.UnescapeString(m[1]))
		}
	}
	return strings.Join(out, ": ")
}

func TestAnInstalledTaggerOffersItsUpdateWhenItsRegistryFilesDiffer(t *testing.T) {
	tree, old := editedTagger(t, []byte("hello"), []byte("a,b"), []byte("x"))
	same := old
	same.Registry = map[string]string{}
	for p, data := range taggerFiles(tree) {
		same.Registry[strings.TrimPrefix(p, "taggers/wd-swinv2/")] = hexSum(data)
	}
	lacking := same
	lacking.Registry = map[string]string{"model.json": same.Registry["model.json"]}
	older := old
	older.Registry = nil
	cut := same
	cut.Differs = []string{"tags.csv"}
	legacy := same
	legacy.Legacy = true
	installed := []wireinstall.Model{{Name: "wd-swinv2", State: wireinstall.Installed, Enabled: true}}
	at := func(name string, state wireinstall.WorkerState, writable bool, e worker.CatalogEntry) wireinstall.Worker {
		return wireinstall.Worker{Name: name, State: state, Writable: writable, Catalog: []worker.CatalogEntry{e}, Models: installed}
	}
	fake := &installMonbooru{st: wireinstall.View{Allowed: true, Signed: true, Workers: []wireinstall.Worker{
		at("changed", "online", true, old), at("lacking", "online", true, lacking), at("same", "online", true, same),
		at("older", "online", true, older), at("off", "offline", false, old), at("held", "paused", true, old),
		at("readonly", "online", false, old), at("sleepy", "asleep", false, old), at("cut", "online", true, cut),
		at("legacy", "online", true, legacy),
	}}}
	srv, ts := signedWeb(t, fake, tree)
	cells := func() string {
		_, body := get(t, ts, "/registry?view=taggers")
		return cellOf(body, "wd-swinv2")
	}
	holdManifest(t, srv, taggerFiles(tree))
	row := cells()
	for name, update := range map[string]bool{"changed": true, "lacking": true, "same": false, "older": false, "off": false, "held": false, "readonly": false, "sleepy": true, "cut": true, "legacy": true} {
		cell := cellFor(row, name)
		if !strings.HasPrefix(told(cell), "enabled") || !strings.Contains(cell, "/registry/remove") {
			t.Errorf("%s does not read installed with its remove: %q", name, cell)
		}
		if got := strings.Contains(cell, ">Update<"); got != update {
			t.Errorf("%s offers update %v: %q", name, got, cell)
		}
	}
	if cell := cellFor(row, "legacy"); told(cell) != "enabled · legacy" || strings.Contains(cellFor(row, "same"), "legacy") {
		t.Errorf("a tagger on the worker's legacy files does not say so: %q", cell)
	}
	if cell := cellFor(row, "sleepy"); !strings.Contains(cell, "sleepy is started for the update and billed while it runs") || !strings.Contains(cell, `data-confirm-ok="Update"`) {
		t.Errorf("an asleep worker's update does not ask first: %q", cell)
	}

	gated := strings.Replace(string(tree["taggers/wd-swinv2/model.json"].Data), `"gated": false`, `"gated": true`, 1)
	tree["taggers/wd-swinv2/model.json"] = &fstest.MapFile{Data: []byte(gated)}
	seedRegistry(t, srv, tree)
	holdManifest(t, srv, taggerFiles(tree))
	if cell := cellFor(cells(), "changed"); !strings.Contains(cell, "its update needs a Hugging Face token") || !strings.Contains(cell, "registry-options") || strings.Contains(cell, ">Update<") {
		t.Errorf("a gated update with no token: %q", cell)
	}
	mustUpdate(t, srv, func(c *config.Config) { c.Registry.HFToken = "hf_x" })
	if cell := cellFor(cells(), "changed"); !strings.Contains(cell, ">Update<") {
		t.Errorf("a gated update with a token: %q", cell)
	}

	fake.mu.Lock()
	fake.st.Signed = false
	fake.mu.Unlock()
	if cell := cellFor(cells(), "changed"); strings.Contains(cell, ">Update<") {
		t.Errorf("a monbooru without signed offers update: %q", cell)
	}
	fake.mu.Lock()
	fake.st.Signed = true
	fake.mu.Unlock()
	other := taggerFiles(tree)
	other["taggers/wd-swinv2/dispatch_default.json"] = []byte("{}\n")
	holdManifest(t, srv, other)
	if cell := cellFor(cells(), "changed"); strings.Contains(cell, ">Update<") {
		t.Errorf("a manifest that does not vouch for the copy's files offers update: %q", cell)
	}
	holdManifestAt(t, srv, time.Now().Add(-8*24*time.Hour), taggerFiles(tree))
	if cell := cellFor(cells(), "changed"); strings.Contains(cell, ">Update<") {
		t.Errorf("a stale manifest offers update: %q", cell)
	}
}

func TestATaggersUpdateSendsTheBundleThenOnlyTheChangedModelFiles(t *testing.T) {
	weights, tags, extra := []byte("hello"), []byte("a,b"), []byte("x")
	tree, old := editedTagger(t, weights, tags, extra)
	served := map[string][]byte{"/model.onnx": weights, "/tags.csv": tags, "/extra.bin": extra}
	var fetched []string
	var fmu sync.Mutex
	files := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		name := r.URL.Path[strings.LastIndex(r.URL.Path, "/"):]
		fmu.Lock()
		fetched = append(fetched, name)
		fmu.Unlock()
		_, _ = w.Write(served[name])
	}))
	t.Cleanup(files.Close)
	fake := &installMonbooru{st: wireinstall.View{Allowed: true, Signed: true, Workers: []wireinstall.Worker{{Name: "local", State: "online", Writable: true,
		Catalog: []worker.CatalogEntry{old}, Models: []wireinstall.Model{{Name: "wd-swinv2", State: wireinstall.Installed}}}}}}
	srv, ts := signedWeb(t, fake, tree)
	srv.Installs.Fetches = toLocal(files)
	holdManifest(t, srv, taggerFiles(tree))

	postClosed(t, ts, srv, "/registry/install?kind=taggers&name=wd-swinv2&target=local", url.Values{})
	if jobs := waitJobs(t, srv); len(jobs) != 1 || jobs[0].State != registry.JobDone {
		t.Fatalf("jobs = %+v", jobs)
	}
	fake.mu.Lock()
	defer fake.mu.Unlock()
	base := "/api/v1/install/workers/local/models/wd-swinv2"
	if want := []string{"PUT /api/v1/install/manifest", "POST " + base + "/registry", "PUT " + base + "/files/tags.csv", "PUT " + base + "/files/extra.bin", "POST " + base + "/check"}; !slices.Equal(fake.got, want) {
		t.Errorf("monbooru got %v", fake.got)
	}
	if b := sentBundle(t, fake); len(b.Files) != 2 || !bytes.Equal(b.Files["taggers/wd-swinv2/model.json"], tree["taggers/wd-swinv2/model.json"].Data) {
		t.Errorf("the bundle: %v", b.Files)
	}
	if string(fake.body[base+"/files/tags.csv"]) != "a,b" || string(fake.body[base+"/files/extra.bin"]) != "x" {
		t.Error("the files sent are not the new ones")
	}
	fmu.Lock()
	defer fmu.Unlock()
	if slices.Contains(fetched, "/model.onnx") {
		t.Errorf("the unchanged weights were fetched: %v", fetched)
	}
}

func TestATaggersUpdateRefusedByMonbooruFailsWithItsReason(t *testing.T) {
	tree, old := editedTagger(t, []byte("hello"), []byte("a,b"), []byte("x"))
	fake := &installMonbooru{registryStatus: http.StatusConflict, registryAnswer: `{"error": "no signed bundle kept for wd-swinv2", "code": "not_kept"}`,
		st: wireinstall.View{Allowed: true, Signed: true, Workers: []wireinstall.Worker{{Name: "local", State: "online", Writable: true,
			Catalog: []worker.CatalogEntry{old}, Models: []wireinstall.Model{{Name: "wd-swinv2", State: wireinstall.Installed}}}}}}
	srv, ts := signedWeb(t, fake, tree)
	served := map[string]string{"tags.csv": "a,b", "extra.bin": "x"}
	files := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = w.Write([]byte(served[filepath.Base(r.URL.Path)]))
	}))
	t.Cleanup(files.Close)
	srv.Installs.Fetches = toLocal(files)
	holdManifest(t, srv, taggerFiles(tree))

	postClosed(t, ts, srv, "/registry/install?kind=taggers&name=wd-swinv2&target=local", url.Values{})
	jobs := waitJobs(t, srv)
	if last := jobs[len(jobs)-1]; last.State != registry.JobFailed || last.Reason != "no signed bundle kept for wd-swinv2" {
		t.Errorf("the job: %+v", last)
	}
	fake.mu.Lock()
	if want := []string{"PUT /api/v1/install/manifest", "POST /api/v1/install/workers/local/models/wd-swinv2/registry"}; !slices.Equal(fake.got, want) {
		t.Errorf("monbooru got %v", fake.got)
	}
	fake.mu.Unlock()
	_, body := get(t, ts, "/registry?view=taggers")
	if !strings.Contains(body, "Could not install wd-swinv2 in local: no signed bundle kept for wd-swinv2.") {
		t.Error("the tab does not say how the update went")
	}
	if cell := cellFor(cellOf(body, "wd-swinv2"), "local"); !strings.Contains(cell, ">Update<") {
		t.Errorf("after a refusal the update is not offered again: %q", cell)
	}
}

func TestATaggersUpdateThatCannotBeFetchedLeavesTheWorkerAsItIs(t *testing.T) {
	tree, old := editedTagger(t, []byte("hello"), []byte("a,b"), []byte("x"))
	fake := &installMonbooru{st: wireinstall.View{Allowed: true, Signed: true, Workers: []wireinstall.Worker{{Name: "local", State: "online", Writable: true,
		Catalog: []worker.CatalogEntry{old}, Models: []wireinstall.Model{{Name: "wd-swinv2", State: wireinstall.Installed}}}}}}
	srv, ts := signedWeb(t, fake, tree)
	gone := httptest.NewServer(http.NotFoundHandler())
	t.Cleanup(gone.Close)
	srv.Installs.Fetches = toLocal(gone)
	holdManifest(t, srv, taggerFiles(tree))
	postClosed(t, ts, srv, "/registry/install?kind=taggers&name=wd-swinv2&target=local", url.Values{})
	if jobs := waitJobs(t, srv); jobs[len(jobs)-1].State != registry.JobFailed {
		t.Fatalf("jobs = %+v", jobs)
	}
	fake.mu.Lock()
	defer fake.mu.Unlock()
	if want := []string{"PUT /api/v1/install/manifest"}; !slices.Equal(fake.got, want) {
		t.Errorf("monbooru got %v", fake.got)
	}
}

func TestATaggersUpdateCutShortSendsWhatTheWorkerLacks(t *testing.T) {
	tree, e := editedTagger(t, []byte("hello"), []byte("a,b"), []byte("x"))
	var doc worker.ModelFile
	if err := json.Unmarshal(tree["taggers/wd-swinv2/model.json"].Data, &doc); err != nil {
		t.Fatal(err)
	}
	e.Files, e.Differs = doc.Files, []string{"tags.csv"}
	for p, data := range taggerFiles(tree) {
		e.Registry[strings.TrimPrefix(p, "taggers/wd-swinv2/")] = hexSum(data)
	}
	fake := &installMonbooru{st: wireinstall.View{Allowed: true, Signed: true, Workers: []wireinstall.Worker{{Name: "local", State: "online", Writable: true,
		Catalog: []worker.CatalogEntry{e}, Models: []wireinstall.Model{{Name: "wd-swinv2", State: wireinstall.Installed}}}}}}
	srv, ts := signedWeb(t, fake, tree)
	files := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { _, _ = w.Write([]byte("a,b")) }))
	t.Cleanup(files.Close)
	srv.Installs.Fetches = toLocal(files)
	holdManifest(t, srv, taggerFiles(tree))
	postClosed(t, ts, srv, "/registry/install?kind=taggers&name=wd-swinv2&target=local", url.Values{})
	if jobs := waitJobs(t, srv); len(jobs) != 1 || jobs[0].State != registry.JobDone {
		t.Fatalf("jobs = %+v", jobs)
	}
	fake.mu.Lock()
	defer fake.mu.Unlock()
	base := "/api/v1/install/workers/local/models/wd-swinv2"
	if want := []string{"PUT /api/v1/install/manifest", "POST " + base + "/registry", "PUT " + base + "/files/tags.csv", "POST " + base + "/check"}; !slices.Equal(fake.got, want) {
		t.Errorf("monbooru got %v", fake.got)
	}
}

func TestEveryStateOfAnInstallHasItsWayBackFromTheTab(t *testing.T) {
	tree := installTree(t)
	for _, name := range []string{"idle", "busy", "pending"} {
		tree["plugins/"+name+".json"] = &fstest.MapFile{Data: pluginFile(name, "go")}
	}
	fake := &installMonbooru{st: wireinstall.View{Allowed: true, Version: "v2.0.0",
		Themes:  []wireinstall.Theme{{Name: "mine", SHA256: sets.Hash([]byte(okCSS)), Active: true}},
		Plugins: []wireinstall.Plugin{{Name: "idle", State: wireinstall.Installed}, {Name: "busy", State: wireinstall.Starting}, {Name: "pending", State: wireinstall.Waiting}},
		Workers: []wireinstall.Worker{{Name: "local", State: wireinstall.WorkerOnline, Writable: true,
			Catalog: []worker.CatalogEntry{{Name: "wd-swinv2", Files: []worker.CatalogFile{{URL: hfFile, Filename: "model.onnx", Size: 5, SHA256: strings.Repeat("a", 64)}}}},
			Models:  []wireinstall.Model{{Name: "wd-swinv2", State: wireinstall.Installed}}}}}}
	srv, ts := signedWeb(t, fake, tree)
	mustUpdate(t, srv, func(c *config.Config) { c.Monbooru.WebURL = "http://booru.lan/" })

	_, body := get(t, ts, "/registry?view=plugins")
	for name, want := range map[string]string{
		"idle":    `<a href="http://booru.lan/settings?enable=idle#plugins" target="_blank" rel="noopener" class="lnk">Enable ↗</a>`,
		"busy":    `<form method="POST" action="/registry/disable?name=busy" hx-post="/registry/disable?name=busy">`,
		"pending": `<a href="http://booru.lan/settings?enable=pending#plugins" target="_blank" rel="noopener" class="lnk">Enable ↗</a>`,
	} {
		if row := cellOf(body, name); !strings.Contains(row, want) {
			t.Errorf("%s lacks %s: %s", name, want, row)
		}
	}
	if row := cellOf(body, "busy"); strings.Contains(row, ">[x]<") || strings.Contains(row, "stop it") {
		t.Errorf("a running plugin: %s", row)
	}
	_, body = get(t, ts, "/registry?view=taggers")
	if row := cellOf(body, "wd-swinv2"); !strings.Contains(row, `<a href="http://booru.lan/settings#tagger-config-summary-wd-swinv2" target="_blank" rel="noopener" class="lnk">Turn on ↗</a>`) {
		t.Errorf("a tagger not turned on: %s", row)
	}
	fake.mu.Lock()
	fake.st.Workers[0].Models[0].Enabled = true
	fake.mu.Unlock()
	if _, body = get(t, ts, "/registry?view=taggers"); strings.Contains(cellOf(body, "wd-swinv2"), "turn on") {
		t.Error("a tagger turned on offers to turn it on")
	}
	_, body = get(t, ts, "/registry?view=themes")
	if row := cellFor(cellOf(body, "mine"), targetMonbooru); !strings.Contains(row, `>in use</span>`) || !strings.Contains(row, `<a href="http://booru.lan/settings#themes" target="_blank" rel="noopener" class="lnk">Disable ↗</a>`) {
		t.Errorf("monbooru's theme in use: %s", row)
	}

	srv.transfers.Add(registry.KindPlugins, "idle", targetMonbooru, func(context.Context, registry.Report) error { return nil })
	waitJobs(t, srv)
	if _, body = get(t, ts, "/registry?view=plugins"); !strings.Contains(body, `<div class="flash flash-ok">Installed idle. <a href="http://booru.lan/settings?enable=idle#plugins" target="_blank" rel="noopener">Enable it in monbooru ↗</a></div>`) {
		t.Errorf("the line after an install: %s", truncate(body))
	}

	resp := postForm(t, ts, srv, "/registry/disable?name=busy", url.Values{"view": {"plugins"}})
	resp.Body.Close()
	if loc, _ := url.Parse(resp.Header.Get("Location")); loc.Query().Get("msg") != "Disabled busy in monbooru." || loc.Query().Get("view") != "plugins" {
		t.Errorf("a disable goes to %s", loc)
	}
	fake.mu.Lock()
	if !slices.Contains(fake.got, "POST /api/v1/install/plugins/busy/stop") {
		t.Errorf("monbooru got %v", fake.got)
	}
	fake.stopStatus = http.StatusMethodNotAllowed
	fake.mu.Unlock()
	resp = postForm(t, ts, srv, "/registry/disable?name=busy", url.Values{"view": {"plugins"}})
	resp.Body.Close()
	if loc, _ := url.Parse(resp.Header.Get("Location")); loc.Query().Get("msg") != "This monbooru cannot disable a plugin from here: disable it in its Settings." || loc.Query().Get("kind") != "err" {
		t.Errorf("an older monbooru: %s", loc)
	}
}

func TestAThemeInMonloaderIsUsedAndDisabledFromItsRow(t *testing.T) {
	srv, ts := installWeb(t, &installMonbooru{st: wireinstall.View{Allowed: true}})
	if err := installer.WriteFolder(srv.ThemesDir(), "mine", map[string][]byte{"theme.css": []byte(okCSS)}); err != nil {
		t.Fatal(err)
	}
	_, body := get(t, ts, "/registry?view=themes")
	use := `<form method="POST" action="/settings/theme?theme=mine" hx-post="/settings/theme?theme=mine">`
	if cell := cellFor(cellOf(body, "mine"), targetMonloader); !strings.Contains(cell, use) || !strings.Contains(cell, ">Use</button>") {
		t.Errorf("monloader's installed theme: %s", cell)
	}
	postForm(t, ts, srv, "/settings/theme?theme=mine", url.Values{}).Body.Close()
	if got := srv.Conf.Current().Server.Theme; got != "mine" {
		t.Fatalf("theme after use = %q", got)
	}
	_, body = get(t, ts, "/registry?view=themes")
	cell := cellFor(cellOf(body, "mine"), targetMonloader)
	if !strings.Contains(cell, ">in use</span>") || !strings.Contains(cell, `<form method="POST" action="/settings/theme" hx-post="/settings/theme">`) || !strings.Contains(cell, ">Disable</button>") || strings.Contains(cell, "remove") {
		t.Errorf("monloader's theme in use: %s", cell)
	}
	postForm(t, ts, srv, "/settings/theme", url.Values{}).Body.Close()
	if got := srv.Conf.Current().Server.Theme; got != "" {
		t.Errorf("theme after disable = %q", got)
	}
}

func TestAThemeIsPreviewedFromItsOwnFiles(t *testing.T) {
	fake := &installMonbooru{st: wireinstall.View{Allowed: true}}
	srv, ts := installWeb(t, fake)
	logo := []byte("\x89PNG\r\n\x1a\nlogo")
	tree := installTree(t)
	tree["themes/mine/logo.png"] = &fstest.MapFile{Data: logo}
	tree["themes/plain/theme.json"] = &fstest.MapFile{Data: []byte(`{"format": 1, "description": "Plain", "by": "someone"}`)}
	tree["themes/plain/theme.css"] = &fstest.MapFile{Data: []byte(okCSS)}
	tree["themes/plain/LICENSE"] = &fstest.MapFile{Data: []byte("x")}
	seedRegistry(t, srv, tree)

	_, body := get(t, ts, "/registry?view=themes")
	if row := cellOf(body, "mine"); !strings.Contains(row, `src="/internal/theme-preview/mine/monbooru"`) || !strings.Contains(body, `id="reg-preview-mine"`) {
		t.Errorf("mine has no preview: %s", row)
	}
	if strings.Contains(body, "theme-preview/elsewhere") || strings.Contains(body, "reg-preview-elsewhere") {
		t.Error("a link theme, which has no sheet, is previewed")
	}
	if _, body := get(t, ts, "/registry?view=taggers"); strings.Contains(body, "theme-preview") {
		t.Error("a tagger is previewed")
	}

	for path, want := range map[string]string{
		"mine/monbooru":   `data-app="monbooru"`,
		"mine/monloader":  `data-app="monloader"`,
		"mine/theme.css":  okCSS,
		"mine/logo.png":   string(logo),
		"plain/monbooru":  `src="/static/logo.png?v=`,
		"plain/monloader": `href="theme.css"`,
	} {
		if code, body := get(t, ts, "/internal/theme-preview/"+path); code != http.StatusOK || !strings.Contains(body, want) {
			t.Errorf("%s: %d, without %q", path, code, want)
		}
	}
	for _, path := range []string{"plain/logo.png", "mine/LICENSE", "mine/other", "elsewhere/monbooru", "gone/theme.css"} {
		if code, _ := get(t, ts, "/internal/theme-preview/"+path); code != http.StatusNotFound {
			t.Errorf("%s: %d, want 404", path, code)
		}
	}
}

func TestTheDailyCheckPassesOnAWithdrawalWhileAPluginIsInstalled(t *testing.T) {
	pub, priv, _ := ed25519.GenerateKey(rand.Reader)
	body, _ := json.Marshal(wireregistry.Manifest{Format: 1, At: time.Now().UTC(), Files: map[string]string{},
		Withdrawn: []wireregistry.Withdrawn{{Kind: registry.KindPlugins, Name: "quality"}}})
	var asked atomic.Int32
	gh := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		asked.Add(1)
		if strings.HasSuffix(r.URL.Path, ".sig") {
			_, _ = w.Write([]byte(base64.StdEncoding.EncodeToString(ed25519.Sign(priv, body))))
			return
		}
		_, _ = w.Write(body)
	}))
	t.Cleanup(gh.Close)
	fake := &installMonbooru{st: wireinstall.View{Allowed: true, Signed: true, Plugins: []wireinstall.Plugin{{Name: "byhand", State: "running"}}}}
	mb := httptest.NewServer(fake)
	t.Cleanup(mb.Close)
	srv := newWebServer(t, mb.URL, "")
	pairMB(t, srv)
	srv.reg.Sign(func() registry.Signing { return registry.Signing{Base: gh.URL + "/", Key: pub} })
	check := func(what string, files int32, passed bool) {
		t.Helper()
		asked.Store(0)
		srv.Installs.CheckManifest(t.Context())
		fake.mu.Lock()
		defer fake.mu.Unlock()
		if asked.Load() != files || slices.Contains(fake.got, "PUT /api/v1/install/manifest") != passed {
			t.Errorf("%s: %d files asked for, monbooru got %v", what, asked.Load(), fake.got)
		}
		fake.got = nil
	}

	check("only a plugin put there by hand", 0, false)
	fake.mu.Lock()
	fake.st.Plugins = append(fake.st.Plugins, wireinstall.Plugin{Name: "quality", State: "running", SHA256: strings.Repeat("a", 64)})
	fake.mu.Unlock()
	mustUpdate(t, srv, func(c *config.Config) { c.Registry.CheckDaily = false })
	check("turned off", 0, false)
	mustUpdate(t, srv, func(c *config.Config) { c.Registry.CheckDaily = true })
	check("a plugin of the registry", 2, true)
	check("again the same day", 0, false)
	old := time.Now().Add(-25 * time.Hour)
	if err := os.Chtimes(filepath.Join(srv.stateDir, "registry", "manifest.json"), old, old); err != nil {
		t.Fatal(err)
	}
	check("the next day, nothing new", 2, false)

	srv.reg = registry.OpenStore(filepath.Join(t.TempDir(), "registry"), Version, srv.registryOptions)
	srv.Installs.Store = srv.reg
	srv.reg.OnSigned(srv.Installs.PassManifest)
	srv.reg.Sign(func() registry.Signing { return registry.Signing{Base: gh.URL + "/", Key: pub} })
	fake.mu.Lock()
	fake.st.Allowed = false
	fake.mu.Unlock()
	check("installs off in monbooru", 2, true)
}

func TestALegacyTaggersUpdateHandsTheWorkerTheRegistrysFiles(t *testing.T) {
	tree, old := editedTagger(t, []byte("hello"), []byte("a,b"), []byte("x"))
	legacy := old
	legacy.Registry = map[string]string{}
	for p, data := range taggerFiles(tree) {
		legacy.Registry[strings.TrimPrefix(p, "taggers/wd-swinv2/")] = hexSum(data)
	}
	legacy.Legacy = true
	fake := &installMonbooru{st: wireinstall.View{Allowed: true, Signed: true, Workers: []wireinstall.Worker{{Name: "local", State: "online", Writable: true,
		Catalog: []worker.CatalogEntry{legacy}, Models: []wireinstall.Model{{Name: "wd-swinv2", State: wireinstall.Installed}}}}}}
	srv, ts := signedWeb(t, fake, tree)
	served := map[string]string{"tags.csv": "a,b", "extra.bin": "x"}
	files := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = w.Write([]byte(served[filepath.Base(r.URL.Path)]))
	}))
	t.Cleanup(files.Close)
	srv.Installs.Fetches = toLocal(files)
	holdManifest(t, srv, taggerFiles(tree))
	_, body := get(t, ts, "/registry?view=taggers")
	if cell := cellFor(cellOf(body, "wd-swinv2"), "local"); !strings.Contains(cell, `title="installed · legacy: runs on monworker&#39;s legacy copy of its files, which a later monworker drops. Its update moves it to the registry&#39;s files.">installed · legacy<`) {
		t.Errorf("the legacy cell says nothing of what legacy means: %s", cell)
	}

	postClosed(t, ts, srv, "/registry/install?kind=taggers&name=wd-swinv2&target=local", url.Values{})
	if jobs := waitJobs(t, srv); len(jobs) != 1 || jobs[0].State != registry.JobDone {
		t.Fatalf("jobs = %+v", jobs)
	}
	fake.mu.Lock()
	defer fake.mu.Unlock()
	if !slices.Contains(fake.got, "POST /api/v1/install/workers/local/models/wd-swinv2/registry") {
		t.Errorf("the worker was not handed the registry's files: %v", fake.got)
	}
}

func TestAnInstallOnAFolderTheWorkerListsSendsOnlyWhatItLacks(t *testing.T) {
	tree, legacy := editedTagger(t, []byte("hello"), []byte("a,b"), []byte("x"))
	legacy.Registry, legacy.Legacy = nil, true
	var doc worker.ModelFile
	if err := json.Unmarshal(tree["taggers/wd-swinv2/model.json"].Data, &doc); err != nil {
		t.Fatal(err)
	}
	fake := &installMonbooru{st: wireinstall.View{Allowed: true, Signed: true, Workers: []wireinstall.Worker{{Name: "local", State: "online", Writable: true,
		Catalog: []worker.CatalogEntry{legacy}, Models: []wireinstall.Model{{Name: "wd-swinv2", State: wireinstall.Partial}}}}}}
	fake.onRegistry = func(st *wireinstall.View) {
		received := doc.Entry("wd-swinv2")
		received.Registry = map[string]string{}
		for p, data := range taggerFiles(tree) {
			received.Registry[strings.TrimPrefix(p, "taggers/wd-swinv2/")] = hexSum(data)
		}
		received.Differs = []string{"tags.csv", "extra.bin"}
		st.Workers[0].Catalog = []worker.CatalogEntry{received}
	}
	srv, ts := signedWeb(t, fake, tree)
	var fetched []string
	var mu sync.Mutex
	served := map[string]string{"model.onnx": "hello", "tags.csv": "a,b", "extra.bin": "x"}
	files := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		fetched = append(fetched, filepath.Base(r.URL.Path))
		mu.Unlock()
		_, _ = w.Write([]byte(served[filepath.Base(r.URL.Path)]))
	}))
	t.Cleanup(files.Close)
	srv.Installs.Fetches = toLocal(files)
	holdManifest(t, srv, taggerFiles(tree))

	postClosed(t, ts, srv, "/registry/install?kind=taggers&name=wd-swinv2&target=local", url.Values{})
	if jobs := waitJobs(t, srv); len(jobs) != 1 || jobs[0].State != registry.JobDone {
		t.Fatalf("jobs = %+v", jobs)
	}
	fake.mu.Lock()
	defer fake.mu.Unlock()
	base := "/api/v1/install/workers/local/models/wd-swinv2"
	if want := []string{"PUT /api/v1/install/manifest", "POST " + base + "/registry", "PUT " + base + "/files/tags.csv", "PUT " + base + "/files/extra.bin", "POST " + base + "/check"}; !slices.Equal(fake.got, want) {
		t.Errorf("monbooru got %v", fake.got)
	}
	mu.Lock()
	defer mu.Unlock()
	if slices.Contains(fetched, "model.onnx") {
		t.Errorf("the weights the folder holds were fetched: %v", fetched)
	}
}

func TestAnInstallOnAFolderThatNamesNoFileSendsAllOnlyWhenTheWorkerMissesSome(t *testing.T) {
	tree, legacy := editedTagger(t, []byte("hello"), []byte("a,b"), []byte("x"))
	legacy.Registry, legacy.Legacy = nil, true
	fake := &installMonbooru{st: wireinstall.View{Allowed: true, Signed: true, Workers: []wireinstall.Worker{{Name: "local", State: "online", Writable: true,
		Catalog: []worker.CatalogEntry{legacy}, Models: []wireinstall.Model{{Name: "wd-swinv2", State: wireinstall.Failing, Reason: "no labels"}}}}}}
	var doc worker.ModelFile
	if err := json.Unmarshal(tree["taggers/wd-swinv2/model.json"].Data, &doc); err != nil {
		t.Fatal(err)
	}
	srv, ts := signedWeb(t, fake, tree)
	served := map[string]string{"model.onnx": "hello", "tags.csv": "a,b", "extra.bin": "x"}
	files := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = w.Write([]byte(served[filepath.Base(r.URL.Path)]))
	}))
	t.Cleanup(files.Close)
	srv.Installs.Fetches = toLocal(files)
	holdManifest(t, srv, taggerFiles(tree))
	base := "/api/v1/install/workers/local/models/wd-swinv2"
	for _, c := range []struct {
		command string
		want    []string
	}{
		{"curl -fLO model.onnx", []string{"PUT /api/v1/install/manifest", "POST " + base + "/registry", "PUT " + base + "/files/model.onnx", "PUT " + base + "/files/tags.csv", "PUT " + base + "/files/extra.bin", "POST " + base + "/check"}},
		{"", []string{"PUT /api/v1/install/manifest", "POST " + base + "/registry", "POST " + base + "/check"}},
	} {
		fake.mu.Lock()
		fake.got = nil
		fake.st.Workers[0].Catalog = []worker.CatalogEntry{legacy}
		fake.onRegistry = func(st *wireinstall.View) {
			e := doc.Entry("wd-swinv2")
			e.Command = c.command
			st.Workers[0].Catalog = []worker.CatalogEntry{e}
		}
		fake.mu.Unlock()
		postClosed(t, ts, srv, "/registry/install?kind=taggers&name=wd-swinv2&target=local", url.Values{})
		if jobs := waitJobs(t, srv); jobs[len(jobs)-1].State != registry.JobDone {
			t.Fatalf("jobs = %+v", jobs)
		}
		fake.mu.Lock()
		if !slices.Equal(fake.got, c.want) {
			t.Errorf("command %q: monbooru got %v", c.command, fake.got)
		}
		fake.mu.Unlock()
	}
}

func TestALineThatIsTheSameOnEveryWorkerIsSaidOnce(t *testing.T) {
	at := func(name string, state wireinstall.WorkerState) wireinstall.Worker {
		return wireinstall.Worker{Name: name, State: state, Writable: true,
			Catalog: []worker.CatalogEntry{{Name: "wd-swinv2", Files: []worker.CatalogFile{{URL: hfFile, Filename: "model.onnx", Size: 5, SHA256: strings.Repeat("a", 64)}}}}}
	}
	fake := &installMonbooru{st: wireinstall.View{Allowed: true, Workers: []wireinstall.Worker{at("attic", wireinstall.WorkerOffline), at("a-worker-of-24-characters", wireinstall.WorkerOffline)}}}
	_, ts := installWeb(t, fake)
	_, body := get(t, ts, "/registry?view=taggers")
	if row := cellOf(body, "wd-swinv2"); strings.Count(row, ">offline<") != 1 || len(linesOf(row)) != 1 || linesOf(row)[0].place != "" {
		t.Errorf("two workers offline: %s", row)
	}
	if !strings.Contains(body, `style="--place: 108px"`) {
		t.Error("the workers' names take more than 14 characters")
	}
	fake.mu.Lock()
	fake.st.Workers[0].State = wireinstall.WorkerOnline
	fake.mu.Unlock()
	_, body = get(t, ts, "/registry?view=taggers")
	if row := cellOf(body, "wd-swinv2"); told(cellFor(row, "a-worker-of-24-characters")) != "offline" || !strings.Contains(cellFor(row, "attic"), ">Install<") {
		t.Errorf("one worker offline: %s", row)
	}
}

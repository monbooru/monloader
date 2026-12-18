package registry

import (
	"bytes"
	"context"
	"maps"
	"net/http"
	"net/http/httptest"
	"os"
	"slices"
	"strings"
	"testing"
	"testing/fstest"

	"github.com/monbooru/monloader/internal/shared/plugin"
)

const upscale2 = `{
  "format": 2,
  "description": "Shows a 4x copy in the viewer",
  "by": "leqwin",
  "source": "https://github.com/monbooru/registry/tree/main/examples/plugins/upscale",
  "language": "go",
  "contract": 2,
  "monbooru": "v1.26.0",
  "asks": {
    "grants": [
      "infer",
      "read"
    ],
    "models": [
      "realesrgan-x4"
    ],
    "events": [
      "image.deleted"
    ]
  },
  "adds": [
    "4x",
    "upscale now"
  ],
  "repo": "https://github.com/monbooru/registry",
  "path": "examples/plugins/upscale",
  "commit": "` + pcom + `"
}
`

const upscaleTOML = `
contract = 2
version = "0.3.0"
command = "./upscale"
grants = ["read", "infer"]
models = ["realesrgan-x4"]
events = ["image.deleted"]

[[slot]]
id = "copy"
slot = "viewer-variant"
label = "4x"
path = "/variant/{sha256}"

[[slot]]
id = "now"
slot = "detail-actions"
label = "upscale now"
mode = "relay"
path = "/now"

[[slot]]
id = "now2"
slot = "batch-bar"
label = "upscale now"
mode = "relay"
path = "/now"
`

func withFormat2(t *testing.T) fstest.MapFS {
	tree := validTree(t)
	tree["plugins/upscale.json"] = &fstest.MapFile{Data: []byte(upscale2)}
	return tree
}

func TestAContract2PluginsFileReadsBesideAContract1Ones(t *testing.T) {
	tree := withFormat2(t)
	cp, ps := Read(tree, opts(t))
	if len(ps) != 0 || len(cp.Plugins) != 3 {
		t.Fatalf("%d plugins, problems %v", len(cp.Plugins), ps)
	}
	up, edit := cp.Plugins["upscale"], cp.Plugins["simple-edit"]
	want := plugin.Asks{Grants: []string{"infer", "read"}, Models: []string{"realesrgan-x4"}, Events: []string{"image.deleted"}}
	if !up.Needs.Equal(want) || !slices.Equal(up.Labels, []string{"4x", "upscale now"}) || up.Asks != nil || up.Adds != "" {
		t.Errorf("format 2 reads as %+v", up)
	}
	if !slices.Equal(edit.Asks, []string{"read", "write"}) || edit.Adds != "an Edit button" || !edit.Needs.Empty() || edit.Labels != nil {
		t.Errorf("format 1 reads as %+v", edit)
	}
	for name, p := range cp.Plugins {
		if got := WrittenPlugin(p); !bytes.Equal(got, tree["plugins/"+name+".json"].Data) {
			t.Errorf("%s is written as %s", name, got)
		}
	}
}

func TestAFormat2PluginIsRefusedForEachRuleAlone(t *testing.T) {
	const asks = `"grants": [
      "infer",
      "read"
    ],
    "models": [
      "realesrgan-x4"
    ],
    "events": [
      "image.deleted"
    ]`
	const adds = `[
    "4x",
    "upscale now"
  ]`
	for name, c := range map[string]struct{ from, to, code, says string }{
		"contract 1":        {`"contract": 2`, `"contract": 1`, CodePluginVersion, "format 2"},
		"a later contract":  {`"contract": 2`, `"contract": 3`, CodePluginVersion, "format 2"},
		"unknown grant":     {`"infer",` + "\n" + `      "read"`, `"admin",` + "\n" + `      "infer",` + "\n" + `      "read"`, CodePluginAsks, `unknown grant "admin"`},
		"no grant":          {asks, `"grants": [],` + "\n" + `    "models": [],` + "\n" + `    "events": []`, CodePluginAsks, "no grant"},
		"models, no infer":  {`"infer",` + "\n" + `      "read"`, `"read"`, CodePluginAsks, "infer grant"},
		"an empty model":    {`"realesrgan-x4"`, `""`, CodePluginAsks, "models"},
		"a model of 2 rows": {`"realesrgan-x4"`, `"a\nb"`, CodePluginAsks, "one line"},
		"events, no read":   {`"infer",` + "\n" + `      "read"`, `"infer"`, CodePluginAsks, "read grant"},
		"unknown event":     {`"image.deleted"`, `"image.eaten"`, CodePluginAsks, `unknown event "image.eaten"`},
		"unknown ask":       {`"grants": [`, `"hosts": [],` + "\n" + `    "grants": [`, CodeUnknownField, "hosts"},
		"a list of scopes":  {"{\n    " + asks + "\n  }", "[]", CodeJSON, "not this kind of file"},
		"asks unsorted":     {`"infer",` + "\n" + `      "read"`, `"read",` + "\n" + `      "infer"`, CodeWrittenForm, "-fix"},
		"an ask twice":      {`"infer",` + "\n" + `      "read"`, `"infer",` + "\n" + `      "read",` + "\n" + `      "read"`, CodeWrittenForm, "-fix"},
		"adds a sentence":   {adds, `"two buttons"`, CodeJSON, "not this kind of file"},
		"an empty label":    {`"4x"`, `""`, CodePluginAdds, "1 to 40"},
		"a long label":      {`"4x"`, `"` + strings.Repeat("x", 41) + `"`, CodePluginAdds, "1 to 40"},
		"a label twice":     {`"4x"`, `"upscale now"`, CodePluginAdds, "once"},
		"a label of 2 rows": {`"4x"`, `"4\nx"`, CodePluginAdds, "1 to 40"},
		"too many labels":   {adds, "[\n    \"" + strings.Join(manyLabels(33), "\",\n    \"") + "\"\n  ]", CodePluginAdds, "32 at most"},
		"a moving commit":   {`"commit": "` + pcom + `"`, `"commit": "main"`, CodePluginCommit, "40 hex"},
		"a path outside":    {`"path": "examples/plugins/upscale"`, `"path": "../upscale"`, CodePluginSource, "path"},
		"no oldest version": {`"monbooru": "v1.26.0"`, `"monbooru": ""`, CodePluginVersion, "vX.Y.Z"},
		"before contract 2": {`"monbooru": "v1.26.0"`, `"monbooru": "v1.25.9"`, CodePluginVersion, "v1.26.0 or later"},
	} {
		t.Run(name, func(t *testing.T) {
			if strings.Count(upscale2, c.from) != 1 {
				t.Fatalf("the file holds %q %d times", c.from, strings.Count(upscale2, c.from))
			}
			tree := withFormat2(t)
			tree["plugins/upscale.json"] = &fstest.MapFile{Data: []byte(strings.Replace(upscale2, c.from, c.to, 1))}
			_, ps := Read(tree, opts(t))
			if len(ps) != 1 || ps[0].Code != c.code || !strings.Contains(ps[0].Msg, c.says) {
				t.Errorf("problems = %v, want one %s saying %q", ps, c.code, c.says)
			}
		})
	}
}

func manyLabels(n int) []string {
	out := make([]string, n)
	for i := range out {
		out[i] = "label " + strings.Repeat("i", i+1)
	}
	return out
}

func TestOnlyPluginsHaveAFormat2(t *testing.T) {
	tree := withFormat2(t)
	tree["apps/sender.json"] = &fstest.MapFile{Data: []byte(strings.Replace(string(tree["apps/sender.json"].Data), `"format": 1`, `"format": 2`, 1))}
	tree["plugins/none.json"] = &fstest.MapFile{Data: []byte(strings.Replace(upscale2, `"format": 2`, `"format": 0`, 1))}
	cp, ps := Read(tree, opts(t))
	if !slices.Equal(cp.Newer[KindApps], []string{"sender"}) || len(cp.Newer[KindPlugins]) != 0 || cp.NotRead != 1 {
		t.Errorf("newer %v, not read %d: %v", cp.Newer, cp.NotRead, ps)
	}
}

func TestAReaderTakesWhatALaterFormat2FileAdds(t *testing.T) {
	later := strings.NewReplacer(`"image.deleted"`, `"image.eaten"`, `"grants": [`, `"hosts": [], "grants": [`, `"by"`, `"since": 2, "by"`).Replace(upscale2)
	o := opts(t)
	o.Reader = true
	p, ps := ParsePlugin("upscale", []byte(later), o)
	if len(ps) != 0 || !slices.Equal(p.Needs.Events, []string{"image.eaten"}) {
		t.Errorf("a reader reads %+v, problems %v", p, ps)
	}
	tree := validTree(t)
	tree["plugins/later.json"] = &fstest.MapFile{Data: []byte(`{"format": 3, "asks": "all", "adds": 4}`)}
	cp, _ := Read(tree, o)
	if !slices.Equal(cp.Newer[KindPlugins], []string{"later"}) || cp.NotRead != 0 {
		t.Errorf("a format 3 file: newer %v, not read %d", cp.Newer, cp.NotRead)
	}
}

func TestAContributorsFormat2PluginFollowsThePullRequestRules(t *testing.T) {
	assets := func(size string) string {
		return strings.Replace(upscale2, `"commit": "`+pcom+`"`, `"commit": "`+pcom+`",
  "assets": {
    "linux_amd64": {
      "url": "`+DefaultHome+`/releases/download/plugin-upscale-`+pcom[:12]+`/upscale_linux_amd64.tar.gz",
      "size": `+size+`,
      "sha256": "`+sha+`"
    }
  }`, 1)
	}
	next := strings.Repeat("ab", 20)
	for name, c := range map[string]struct {
		base, head string
		want       []string
	}{
		"a new one without assets":      {"", upscale2, nil},
		"a new one with assets":         {"", assets("10"), []string{CodeAssetsBy}},
		"the maintainer's assets kept":  {assets("10"), strings.Replace(assets("10"), "Shows a", "Draws a", 1), nil},
		"another archive":               {assets("10"), assets("11"), []string{CodeAssetsBy}},
		"a new pin without assets":      {assets("10"), strings.Replace(upscale2, pcom, next, 1), nil},
		"a new pin keeping the assets":  {assets("10"), strings.NewReplacer(pcom, next, pcom[:12], next[:12]).Replace(assets("10")), []string{CodeAssetsBy}},
		"assets on one that has none":   {upscale2, assets("10"), []string{CodeAssetsBy}},
		"another path under the assets": {assets("10"), strings.Replace(assets("10"), "plugins/upscale\",\n  \"commit", "plugins/other\",\n  \"commit", 1), []string{CodeAssetsBy}},
	} {
		base := validTree(t)
		if c.base != "" {
			base["plugins/upscale.json"] = &fstest.MapFile{Data: []byte(c.base)}
		}
		head := maps.Clone(base)
		head["plugins/upscale.json"] = &fstest.MapFile{Data: []byte(c.head)}
		if _, ps := PullRequest(base, head, "someone", "leqwin", opts(t)); !slices.Equal(codes(ps), c.want) {
			t.Errorf("%s: %v", name, ps)
		}
		if _, ps := PullRequest(base, head, "leqwin", "leqwin", opts(t)); len(ps) != 0 {
			t.Errorf("%s: the maintainer may: %v", name, ps)
		}
	}

	head := withFormat2(t)
	head["plugins/other.json"] = head["plugins/upscale.json"]
	if _, ps := PullRequest(validTree(t), head, "someone", "leqwin", opts(t)); !slices.Equal(codes(ps), []string{CodeOneFile}) {
		t.Errorf("two plugins in one pull request: %v", ps)
	}
}

func TestThePullRequestSummaryNamesAFormat2PluginsGrantsAndModels(t *testing.T) {
	lines := func(base, head string) []string {
		b, h := validTree(t), validTree(t)
		if base != "" {
			b["plugins/upscale.json"] = &fstest.MapFile{Data: []byte(base)}
		}
		h["plugins/upscale.json"] = &fstest.MapFile{Data: []byte(head)}
		ch, _ := PullRequest(b, h, "leqwin", "leqwin", opts(t))
		return ch.Lines
	}
	if got, want := lines("", upscale2), []string{
		"plugins/upscale: asks infer, read; runs realesrgan-x4; hears image.deleted",
		"plugins/upscale: pinned to https://github.com/monbooru/registry at " + pcom + ", path examples/plugins/upscale",
	}; !slices.Equal(got, want) {
		t.Errorf("a new one: %q", got)
	}
	if got, want := lines(upscale2, strings.Replace(upscale2, `"realesrgan-x4"`, `"realesrgan-x2"`, 1)), []string{"plugins/upscale: asks infer, read; runs realesrgan-x2; hears image.deleted"}; !slices.Equal(got, want) {
		t.Errorf("another model: %q", got)
	}
	if got := lines(upscale2, strings.Replace(upscale2, "Shows a", "Draws a", 1)); len(got) != 0 {
		t.Errorf("a description: %q", got)
	}
}

func TestOnlineComparesAFormat2FileWithItsManifestAtTheCommit(t *testing.T) {
	var asked []string
	manifest := upscaleTOML
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("X-Host") != "raw.githubusercontent.com" {
			return
		}
		asked = append(asked, r.URL.Path)
		if manifest == "" {
			w.WriteHeader(http.StatusNotFound)
			return
		}
		_, _ = w.Write([]byte(manifest))
	}))
	defer srv.Close()
	client := &http.Client{Transport: roundTrip(func(r *http.Request) (*http.Response, error) {
		r = r.Clone(r.Context())
		r.Header.Set("X-Host", r.URL.Host)
		r.URL.Scheme, r.URL.Host = "http", strings.TrimPrefix(srv.URL, "http://")
		return http.DefaultTransport.RoundTrip(r)
	})}
	cp, ps := Read(withFormat2(t), opts(t))
	if len(ps) != 0 {
		t.Fatal(ps)
	}
	script := cp.Plugins["upscale"]
	script.Language, script.Repo, script.Path, script.Commit = "python", "", "", ""
	cp.Plugins["script"] = script
	cp.Taggers = nil
	if ps := Online(context.Background(), cp, client); len(ps) != 0 {
		t.Errorf("the file says what its manifest does: %v", ps)
	}
	if want := []string{"/monbooru/registry/" + pcom + "/examples/plugins/upscale/plugin.toml"}; !slices.Equal(asked, want) {
		t.Errorf("asked %v, want the Go contract 2 plugin's manifest alone: %v", asked, want)
	}

	for name, c := range map[string]struct{ from, to, code, says string }{
		"another grant":  {`"read", "infer"`, `"read", "infer", "write"`, CodePluginAsks, "plugin.toml says infer, read, write; runs realesrgan-x4"},
		"another model":  {`"realesrgan-x4"`, `"realesrgan-x2"`, CodePluginAsks, "runs realesrgan-x2"},
		"another event":  {`"image.deleted"`, `"image.added"`, CodePluginAsks, "hears image.added"},
		"another label":  {`label = "4x"`, `label = "2x"`, CodePluginAdds, `["2x" "upscale now"]`},
		"contract 1":     {`contract = 2`, `contract = 1`, CodePluginVersion, "says 1"},
		"a refused one":  {`"read", "infer"`, `"read", "admin"`, CodePluginSource, "unknown grant"},
		"none there":     {upscaleTOML, "", CodePluginSource, "404"},
		"a huge one":     {upscaleTOML, "#" + strings.Repeat("x", maxJSON), CodePluginSource, "over 256 KiB"},
		"not a manifest": {upscaleTOML, "<html>", CodePluginSource, "is refused"},
	} {
		manifest = strings.Replace(upscaleTOML, c.from, c.to, 1)
		if ps := Online(context.Background(), cp, client); len(ps) != 1 || ps[0].Code != c.code || ps[0].Path != "plugins/upscale.json" || !strings.Contains(ps[0].Msg, c.says) {
			t.Errorf("%s: %v, want one %s saying %q", name, ps, c.code, c.says)
		}
	}
}

func TestAFormat1FileIsAContract1PluginsAlone(t *testing.T) {
	data, err := os.ReadFile("../../web/plugins/plugins/simple-edit.json")
	if err != nil {
		t.Fatal(err)
	}
	if _, ps := ParsePlugin("simple-edit", data, Options{}); len(ps) > 0 {
		t.Fatalf("as published: %v", ps)
	}
	_, ps := ParsePlugin("simple-edit", bytes.Replace(data, []byte(`"contract": 1`), []byte(`"contract": 2`), 1), Options{})
	if len(ps) != 1 || ps[0].Code != CodePluginVersion || !strings.Contains(ps[0].Msg, "format 2") {
		t.Errorf("contract 2 in format 1: %v", ps)
	}
}

func TestAVersionReadsOlderByItsNumbers(t *testing.T) {
	for _, c := range []struct {
		have, want string
		older      bool
	}{{"v1.26.0", "v1.27.0", true}, {"v1.9.0", "v1.26.0", true}, {"v1.26.0-3-gabc", "v1.26.1", true}, {"v1.26.0", "v1.26.0", false}, {"v2.0.0", "v1.27.0", false}, {"dev", "v1.27.0", false}, {"", "v1.27.0", false}} {
		if got := Older(c.have, c.want); got != c.older {
			t.Errorf("%q older than %q: %v", c.have, c.want, got)
		}
	}
}

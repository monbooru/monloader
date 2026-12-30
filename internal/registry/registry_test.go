package registry

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"maps"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"testing"
	"testing/fstest"

	"github.com/monbooru/monloader/internal/mapping"
	"github.com/monbooru/monloader/internal/mapping/mappingtest"
	"github.com/monbooru/monwire/worker"
)

const (
	sha  = "0123456789abcdef0123456789abcdef0123456789abcdef0123456789abcdef"
	rev  = "627aef95638667ddcaa3ac8ae625e88ea5b02f51"
	pcom = "0a1b2c3d4e5f0a1b2c3d4e5f0a1b2c3d4e5f0a1b"
)

var png = append([]byte("\x89PNG\r\n\x1a\n"), make([]byte, 64)...)

func profiles(t *testing.T) map[string]mapping.Profile {
	t.Helper()
	return mappingtest.Profiles[mapping.Profile](t)
}

func site(t *testing.T, name string) []byte {
	return WrittenSite(SiteFromProfile(profiles(t)[name], "A site"))
}

func validTree(t *testing.T) fstest.MapFS {
	t.Helper()
	x := Index{Format: 1, Stats: "https://raw.githubusercontent.com/monbooru/registry/stats/stats.json", Notice: ""}
	x.Defaults.Rules = []string{"names"}
	x.Picks.Taggers = []string{"wd"}
	x.Withdrawn = []Withdrawn{{Kind: KindRules, Name: "old", Reason: "replaced by names", Since: "2027-01-10"}}
	names := RuleSet{Format: 1, Description: "Danbooru names", By: "a-contributor", Rules: []Rule{
		{Tag: "blonde", Rename: "blonde_hair"},
		{Tag: "tagme", Drop: true},
		{Category: "year", Drop: true},
		{Tag: "canis_lupus", Rename: "wolf", Site: "safebooru"},
		{Tag: "bad_tag", Drop: true, Site: "ptr"},
	}}
	SortRules(names.Rules)
	noai := RuleSet{Format: 1, Description: "No AI", By: "a-contributor", Rules: []Rule{{Skip: "ai_generated"}, {Skip: "rating:e -artist:*", Site: "safebooru"}}}
	tagger := Tagger{ModelFile: worker.ModelFile{Version: 1, Description: "A tagger", By: "SmilingWolf", Files: []worker.CatalogFile{
		{URL: "https://huggingface.co/SmilingWolf/wd-swinv2-tagger-v3/resolve/" + rev + "/model.onnx", Filename: "model.onnx", Size: 467460978, SHA256: sha},
	}, DefaultThreshold: 0.35}}
	plugin := Plugin{Format: 1, Description: "Rotate and crop", By: "leqwin", Source: "https://github.com/monbooru/registry/tree/main/examples/simple-edit",
		Language: "go", Contract: 1, Monbooru: "v1.22.1", Asks: []string{"read", "write"}, Adds: "an Edit button",
		Repo: "https://github.com/monbooru/registry", Path: "examples/simple-edit", Commit: pcom,
		Assets: map[string]Asset{"linux_amd64": {URL: DefaultHome + "/releases/download/plugin-simple-edit-" + pcom[:12] + "/simple-edit_linux_amd64.tar.gz", Size: 10, SHA256: sha}}}
	link := Plugin{Format: 1, Description: "A Python plugin", By: "someone", Source: "https://github.com/someone/py-plugin", Language: "python", Contract: 1, Monbooru: "v1.24.1", Asks: []string{"read"}, Adds: "a page"}
	app := App{Format: 1, Title: "Unofficial MonSender", Description: "Share from a phone", By: "IkariDevGIT", Platform: "Android", For: []string{"monloader"}, Source: "https://github.com/IkariDevGIT/app"}
	return fstest.MapFS{
		"registry.json":                    {Data: WrittenIndex(x)},
		"sites/safebooru.json":             {Data: site(t, "safebooru")},
		"sites/deviantart.json":            {Data: site(t, "deviantart")},
		"rules/names.json":                 {Data: WrittenRuleSet(names)},
		"rules/noai.json":                  {Data: WrittenRuleSet(noai)},
		"themes/mine/theme.json":           {Data: indent(Theme{Format: 1, Description: "Mine", By: "me", Source: "https://github.com/me/mine"})},
		"themes/mine/theme.css":            {Data: []byte(":root {\n  --bg: #000;\n  --font-mono: \"JetBrains Mono\", monospace;\n}\n")},
		"themes/mine/LICENSE":              {Data: []byte("AGPL-3.0\n")},
		"themes/mine/logo.png":             {Data: png},
		"themes/elsewhere/theme.json":      {Data: indent(Theme{Format: 1, Description: "A link", By: "me", Source: "https://github.com/me/elsewhere"})},
		"taggers/wd/model.json":            {Data: indent(tagger)},
		"taggers/wd/dispatch_default.json": {Data: []byte("{}\n")},
		"plugins/simple-edit.json":         {Data: indent(plugin)},
		"plugins/py-plugin.json":           {Data: indent(link)},
		"apps/sender.json":                 {Data: indent(app)},
		"README.md":                        {Data: []byte("# registry\n")},
	}
}

func codes(ps []Problem) []string {
	var out []string
	for _, p := range ps {
		if !slices.Contains(out, p.Code) {
			out = append(out, p.Code)
		}
	}
	slices.Sort(out)
	return out
}

func TestTheValidTreePasses(t *testing.T) {
	cp, ps := Read(validTree(t), Options{})
	if len(ps) != 0 {
		t.Fatalf("problems: %v", ps)
	}
	if len(cp.Sites) != 2 || len(cp.Rules) != 2 || len(cp.Themes) != 2 || len(cp.Taggers) != 1 || len(cp.Plugins) != 2 || len(cp.Apps) != 1 || cp.Index.Format != 1 {
		t.Errorf("copy = %+v", cp)
	}
	if !cp.Themes["elsewhere"].Link || cp.Themes["mine"].Link {
		t.Error("a folder without theme.css is a link, one with it is not")
	}
	if !cp.Plugins["simple-edit"].Installable() || cp.Plugins["py-plugin"].Installable() {
		t.Error("a Go plugin with assets installs, a link does not")
	}
}

func fixtures(t *testing.T) map[string]func(fstest.MapFS) {
	set := func(m fstest.MapFS, p, from, to string) {
		t.Helper()
		s := string(m[p].Data)
		if !strings.Contains(s, from) {
			t.Fatalf("%s lacks %q", p, from)
		}
		m[p] = &fstest.MapFile{Data: []byte(strings.Replace(s, from, to, 1))}
	}
	put := func(m fstest.MapFS, p string, data []byte) { m[p] = &fstest.MapFile{Data: data} }
	rules := func(m fstest.MapFS, rs ...Rule) {
		put(m, "rules/extra.json", WrittenRuleSet(RuleSet{Format: 1, Description: "Extra", By: "x", Rules: rs}))
	}
	return map[string]func(fstest.MapFS){
		CodeName:         func(m fstest.MapFS) { m["sites/Safe Booru.json"] = m["sites/safebooru.json"] },
		CodeNameFolded:   func(m fstest.MapFS) { m["rules/n.a.m.e.s.json"] = m["rules/names.json"] },
		CodeNameDevice:   func(m fstest.MapFS) { m["apps/con.json"] = m["apps/sender.json"] },
		CodeNameReserved: func(m fstest.MapFS) { m["sites/iqdb.json"] = m["sites/safebooru.json"] },
		CodeJSON:         func(m fstest.MapFS) { put(m, "apps/broken.json", []byte("{\n")) },
		CodeUnknownField: func(m fstest.MapFS) { set(m, "apps/sender.json", `"format": 1,`, `"format": 1, "extra": 1,`) },
		CodeFormat:       func(m fstest.MapFS) { set(m, "apps/sender.json", `"format": 1,`, `"format": 0,`) },
		CodeDescription: func(m fstest.MapFS) {
			set(m, "apps/sender.json", `"Share from a phone"`, `"`+strings.Repeat("x", 121)+`"`)
		},
		CodeBy: func(m fstest.MapFS) { set(m, "apps/sender.json", `"IkariDevGIT"`, `""`) },
		CodeAddress: func(m fstest.MapFS) {
			set(m, "apps/sender.json", `"https://github.com/IkariDevGIT/app"`, `"http://github.com/IkariDevGIT/app"`)
		},
		CodeWrittenForm: func(m fstest.MapFS) { set(m, "apps/sender.json", "  \"format\"", "\t\"format\"") },
		CodeSize: func(m fstest.MapFS) {
			put(m, "themes/mine/mascot-hello.png", append(slices.Clone(png), make([]byte, 120<<10)...))
			put(m, "themes/mine/mascot-lost.png", append(slices.Clone(png), make([]byte, 120<<10)...))
			put(m, "themes/mine/mascot-panic.png", append(slices.Clone(png), make([]byte, 120<<10)...))
			put(m, "themes/mine/mascot-sleep.png", append(slices.Clone(png), make([]byte, 120<<10)...))
			put(m, "themes/mine/mascot-sparkle.png", append(slices.Clone(png), make([]byte, 120<<10)...))
		},
		CodeStray:       func(m fstest.MapFS) { put(m, "sites/notes.txt", []byte("x")) },
		CodeSiteProfile: func(m fstest.MapFS) { set(m, "sites/safebooru.json", `"family": "gelbooru_v02"`, `"family": "nope"`) },
		CodeSiteKind:    func(m fstest.MapFS) { set(m, "sites/safebooru.json", `"kind": "booru"`, `"kind": "gallery"`) },
		CodeSiteExample: func(m fstest.MapFS) {
			set(m, "sites/safebooru.json", `"example": "https://safebooru.org/index.php?page=post&s=view&id=6828308"`, `"example": ""`)
		},
		CodeSiteOptions: func(m fstest.MapFS) {
			set(m, "sites/safebooru.json", `"options": {}`, "\"options\": {\n    \"retweets\": false\n  }")
		},
		CodeSiteEval: func(m fstest.MapFS) {
			set(m, "sites/safebooru.json", `"options": {}`, "\"options\": {\n    \"keywords\": {\n      \"post_url\": \"{url}\"\n    },\n    \"keywords-eval\": true\n  }")
		},
		CodeSiteHost: func(m fstest.MapFS) {
			set(m, "sites/safebooru.json", `"post_url_template": "https://safebooru.org/`, `"post_url_template": "https://elsewhere.example/`)
		},
		CodeSiteSecret: func(m fstest.MapFS) { set(m, "sites/safebooru.json", `tags=md5:{md5}"`, `tags=md5:{md5}&api_key=abc"`) },
		CodeRuleShape:  func(m fstest.MapFS) { rules(m, Rule{Tag: "x", Rename: "y", Drop: true}) },
		CodeRuleSite:   func(m fstest.MapFS) { rules(m, Rule{Tag: "x", Rename: "y", Site: "nowhere"}) },
		CodeRuleTagger: func(m fstest.MapFS) { rules(m, Rule{Tagger: "nowhere", Label: "x", Category: "meta"}) },
		CodeRuleTag:    func(m fstest.MapFS) { rules(m, Rule{Tag: "a*b*c", Rename: "y"}) },
		CodeRuleStar:   func(m fstest.MapFS) { rules(m, Rule{Tag: "a*", Rename: "b*"}) },
		CodeRuleRating: func(m fstest.MapFS) { rules(m, Rule{Tag: "rating:explicit", Rename: "rating:questionable"}) },
		CodeRuleCategory: func(m fstest.MapFS) {
			rules(m, Rule{Category: "va", Drop: true})
		},
		CodeRuleSkip: func(m fstest.MapFS) { rules(m, Rule{Skip: "score:<0"}) },
		CodeRuleSame: func(m fstest.MapFS) { rules(m, Rule{Tag: "x", Rename: "y"}, Rule{Tag: "x", Drop: true}) },
		CodeRuleOrder: func(m fstest.MapFS) {
			rules(m, Rule{Tag: "zz", Rename: "y"}, Rule{Tag: "aa", Rename: "y"})
		},
		CodeRuleCount: func(m fstest.MapFS) {
			var rs []Rule
			for i := range maxRules + 1 {
				rs = append(rs, Rule{Tag: fmt.Sprintf("t%05d", i), Drop: true})
			}
			rules(m, rs...)
		},
		CodeRuleBase:     func(m fstest.MapFS) { set(m, "rules/noai.json", `"base": ""`, `"base": "Not A Name"`) },
		CodeThemeFile:    func(m fstest.MapFS) { put(m, "themes/mine/script.js", []byte("x")) },
		CodeThemeLicense: func(m fstest.MapFS) { delete(m, "themes/mine/LICENSE") },
		CodeThemeCSS:     func(m fstest.MapFS) { put(m, "themes/mine/theme.css", []byte(":root { --x: url(x); }\n")) },
		CodeThemeImage:   func(m fstest.MapFS) { put(m, "themes/mine/logo.png", []byte("GIF89a")) },
		CodeThemeLink:    func(m fstest.MapFS) { put(m, "themes/elsewhere/logo.png", png) },
		CodeTaggerURL:    func(m fstest.MapFS) { set(m, "taggers/wd/model.json", "/resolve/"+rev+"/", "/resolve/main/") },
		CodeTaggerFile:   func(m fstest.MapFS) { put(m, "taggers/wd/run.sh", []byte("x")) },
		CodeTaggerFiles:  func(m fstest.MapFS) { set(m, "taggers/wd/model.json", `"size": 467460978`, `"size": -1`) },
		CodeModelKind: func(m fstest.MapFS) {
			set(m, "taggers/wd/model.json", `"version": 1,`, `"version": 1,`+"\n"+`  "kind": "upscaler",`)
		},
		CodePluginLang: func(m fstest.MapFS) {
			set(m, "plugins/py-plugin.json", `"adds": "a page"`, `"adds": "a page",`+"\n"+`  "repo": "https://github.com/someone/py-plugin"`)
		},
		CodePluginSource: func(m fstest.MapFS) {
			set(m, "plugins/simple-edit.json", `"path": "examples/simple-edit"`, `"path": "../x"`)
		},
		CodePluginCommit:  func(m fstest.MapFS) { set(m, "plugins/simple-edit.json", `"commit": "`+pcom+`"`, `"commit": "main"`) },
		CodePluginAsset:   func(m fstest.MapFS) { set(m, "plugins/simple-edit.json", `/plugin-simple-edit-`, `/plugin-other-`) },
		CodePluginVersion: func(m fstest.MapFS) { set(m, "plugins/simple-edit.json", `"v1.22.1"`, `"latest"`) },
		CodePluginAsks:    func(m fstest.MapFS) { set(m, "plugins/simple-edit.json", `"write"`, `"admin"`) },
		CodePluginAdds: func(m fstest.MapFS) {
			put(m, "plugins/upscale.json", []byte(strings.Replace(upscale2, `"4x"`, `" 4x"`, 1)))
		},
		CodePluginModels: func(m fstest.MapFS) {
			put(m, "plugins/upscale.json", []byte(strings.Replace(upscale2, `"name": "realesrgan-x4"`, `"name": "other-x4"`, 1)))
		},
		CodeAppField: func(m fstest.MapFS) { set(m, "apps/sender.json", `"monloader"`, `"monsender2"`) },
		CodeIndexDefault: func(m fstest.MapFS) {
			set(m, "registry.json", "\"rules\": [\n      \"names\"\n    ]", "\"rules\": [\n      \"noai\"\n    ]")
		},
		CodeIndexPick: func(m fstest.MapFS) {
			set(m, "registry.json", "\"taggers\": [\n      \"wd\"\n    ]", "\"taggers\": [\n      \"gone\"\n    ]")
		},
		CodeIndexWithdraw: func(m fstest.MapFS) { set(m, "registry.json", `"since": "2027-01-10"`, `"since": "soon"`) },
		CodeIndexStats: func(m fstest.MapFS) {
			set(m, "registry.json", `https://raw.githubusercontent.com/`, `https://stats.example/`)
		},
		CodeIndexNotice: func(m fstest.MapFS) {
			set(m, "registry.json", `"notice": ""`, `"notice": "`+strings.Repeat("n", 201)+`"`)
		},
	}
}

var pullRequestCodes = []string{CodeOneKind, CodeOneFile, CodeMaintainers, CodeSetBy, CodeAssetsBy}

func TestEveryRefusalHasAFixtureThatFailsForItAlone(t *testing.T) {
	fx := fixtures(t)
	for _, code := range Codes {
		if slices.Contains(pullRequestCodes, code) {
			continue
		}
		mutate, ok := fx[code]
		if !ok {
			t.Errorf("no fixture for %s", code)
			continue
		}
		t.Run(code, func(t *testing.T) {
			tree := validTree(t)
			mutate(tree)
			_, ps := Read(tree, Options{})
			if got := codes(ps); !slices.Equal(got, []string{code}) {
				t.Errorf("codes = %v, want %s alone: %v", got, code, ps)
			}
		})
	}
}

func TestAWithdrawnPickAndAHuggingFacePathWithDotSegmentsAreRefused(t *testing.T) {
	tree := validTree(t)
	var x Index
	if err := json.Unmarshal(tree["registry.json"].Data, &x); err != nil {
		t.Fatal(err)
	}
	x.Withdrawn = append(x.Withdrawn, Withdrawn{Kind: KindTaggers, Name: "wd", Reason: "unsafe", Since: "2027-01-10"})
	tree["registry.json"] = &fstest.MapFile{Data: WrittenIndex(x)}
	if _, ps := Read(tree, Options{}); !slices.Equal(codes(ps), []string{CodeIndexPick}) || !strings.Contains(ps[0].Msg, `pick "wd" is withdrawn`) {
		t.Errorf("a withdrawn pick: %v", ps)
	}
	rev := strings.Repeat("0", 40)
	for _, path := range []string{"a/b/resolve/" + rev + "/../../../../c/d/resolve/main/x", "a/b/resolve/" + rev + "/./model.onnx", "../b/resolve/" + rev + "/model.onnx", "a/../resolve/" + rev + "/model.onnx"} {
		tree := validTree(t)
		s := string(tree["taggers/wd/model.json"].Data)
		i := strings.Index(s, "https://huggingface.co/")
		j := strings.Index(s[i:], `"`)
		tree["taggers/wd/model.json"] = &fstest.MapFile{Data: []byte(s[:i] + "https://huggingface.co/" + path + s[i+j:])}
		if _, ps := Read(tree, Options{}); !slices.Equal(codes(ps), []string{CodeTaggerURL}) {
			t.Errorf("%s: %v", path, ps)
		}
		if ModelFileURL("https://huggingface.co/" + path) {
			t.Errorf("%s is fetched", path)
		}
	}
}

func TestAPullRequestChangesOneFileOfOneKindOutsideTheMaintainersPaths(t *testing.T) {
	base := validTree(t)
	for code, change := range map[string]func(fstest.MapFS){
		CodeOneKind: func(m fstest.MapFS) {
			m["apps/b.json"] = m["apps/sender.json"]
			m["sites/gelbooru.json"] = &fstest.MapFile{Data: site(t, "gelbooru")}
		},
		CodeOneFile: func(m fstest.MapFS) {
			m["apps/b.json"] = m["apps/sender.json"]
			m["apps/c.json"] = m["apps/sender.json"]
		},
		CodeMaintainers: func(m fstest.MapFS) { m[".github/workflows/check.yml"] = &fstest.MapFile{Data: []byte("x")} },
	} {
		head := maps.Clone(validTree(t))
		change(head)
		_, ps := PullRequest(base, head, "someone", "leqwin", Options{})
		if got := codes(ps); !slices.Equal(got, []string{code}) {
			t.Errorf("%s: codes = %v", code, got)
		}
		if _, ps := PullRequest(base, head, "leqwin", "leqwin", Options{}); len(ps) != 0 {
			t.Errorf("%s: the maintainer may: %v", code, ps)
		}
	}
	head := maps.Clone(validTree(t))
	head["apps/b.json"] = head["apps/sender.json"]
	if ch, ps := PullRequest(base, head, "someone", "leqwin", Options{}); len(ps) != 0 || !slices.Equal(ch.Paths, []string{"apps/b.json"}) {
		t.Errorf("one new app: %v %v", ch.Paths, ps)
	}
	head = maps.Clone(validTree(t))
	head["apps/sender.json"] = &fstest.MapFile{Data: []byte("{")}
	head["themes/mine/theme.css"] = &fstest.MapFile{Data: []byte("body{}")}
	_, ps := PullRequest(validTree(t), head, "leqwin", "leqwin", Options{})
	if got := codes(ps); !slices.Equal(got, []string{CodeJSON, CodeThemeCSS}) {
		t.Errorf("a pull request reports its own files' problems: %v", ps)
	}
}

func TestThePullRequestSummaryNamesWhatAReviewerWatches(t *testing.T) {
	base := validTree(t)
	head := maps.Clone(base)
	head["rules/names.json"] = &fstest.MapFile{Data: []byte(strings.Replace(string(base["rules/names.json"].Data), `"blonde_hair"`, `"yellow_hair"`, 1))}
	head["rules/noai.json"] = &fstest.MapFile{Data: WrittenRuleSet(RuleSet{Format: 1, Description: "No AI", By: "a-contributor", Rules: []Rule{{Tag: "blonde", Rename: "x"}, {Skip: "ai_generated"}, {Skip: "gore"}}})}
	head["sites/safebooru.json"] = &fstest.MapFile{Data: []byte(strings.Replace(string(base["sites/safebooru.json"].Data), `"hosts": []`, "\"hosts\": [\n    \"cdn.safebooru.org\"\n  ]", 1))}
	var pinned Plugin
	if err := json.Unmarshal(base["plugins/simple-edit.json"].Data, &pinned); err != nil {
		t.Fatal(err)
	}
	next := strings.Repeat("ab", 20)
	pinned.Commit, pinned.Assets, pinned.Asks = next, nil, []string{"read", "write", "delete"}
	head["plugins/simple-edit.json"] = &fstest.MapFile{Data: indent(pinned)}
	head["taggers/joy/model.json"] = base["taggers/wd/model.json"]
	ch, _ := PullRequest(base, head, "leqwin", "leqwin", Options{})
	for _, want := range []string{"rules/names: blonde now renames to yellow_hair, was blonde_hair (all sites)", `rules/noai: new skip "gore" (all sites)`, "rules/noai: blonde is also in names", "sites/safebooru: new host cdn.safebooru.org",
		"plugins/simple-edit: pinned to https://github.com/monbooru/registry at " + next + ", path examples/simple-edit", "plugins/simple-edit: asks read, write, delete",
		"taggers/joy: model.onnx from https://huggingface.co/SmilingWolf/wd-swinv2-tagger-v3/resolve/" + rev + "/model.onnx"} {
		if !slices.Contains(ch.Lines, want) {
			t.Errorf("summary lacks %q: %q", want, ch.Lines)
		}
	}
	if slices.ContainsFunc(ch.Lines, func(l string) bool {
		return strings.HasPrefix(l, "plugins/py-plugin") || strings.HasPrefix(l, "taggers/wd")
	}) {
		t.Errorf("the summary names what did not change: %q", ch.Lines)
	}
}

func TestAReaderSkipsWhatItCannotReadAndNamesANewerFormat(t *testing.T) {
	tree := validTree(t)
	tree["apps/later.json"] = &fstest.MapFile{Data: []byte(`{"format": 2, "title": "x"}`)}
	tree["apps/broken.json"] = &fstest.MapFile{Data: []byte(`{`)}
	tree["apps/extra.json"] = &fstest.MapFile{Data: []byte(strings.Replace(string(tree["apps/sender.json"].Data), `"format": 1,`, `"format": 1, "added_later": true,`, 1))}
	o := Options{}
	o.Reader = true
	cp, _ := Read(tree, o)
	if !slices.Equal(cp.Newer[KindApps], []string{"later"}) || cp.NotRead != 1 {
		t.Errorf("newer = %v, not read = %d", cp.Newer, cp.NotRead)
	}
	if _, ok := cp.Apps["extra"]; !ok {
		t.Error("a reader ignores a field it does not know")
	}
	if _, ok := cp.Apps["later"]; ok {
		t.Error("a newer format is not read")
	}
}

func TestAnAnnotationEscapesWhatAContributorWrote(t *testing.T) {
	got := Annotation(Problem{Path: "rules/a,b:c.json", Line: 3, Msg: "100% bad\n::error::forged"})
	if got != "::error file=rules/a%2Cb%3Ac.json,line=3::100%25 bad%0A::error::forged" {
		t.Errorf("annotation = %q", got)
	}
}

func TestOnlineChecksSizesCommitsAndLinks(t *testing.T) {
	var asked []string
	held := "behind"
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		asked = append(asked, r.Host+r.URL.Path)
		switch {
		case strings.HasSuffix(r.URL.Path, "/tags.csv") && r.Method == http.MethodHead:
			w.Header().Set("X-Linked-Etag", `"0123456789abcdef0123456789abcdef01234567"`)
			w.WriteHeader(http.StatusTemporaryRedirect)
		case strings.HasSuffix(r.URL.Path, "/tags.csv"):
			_, _ = w.Write([]byte("tag,count\n"))
		case strings.Contains(r.URL.Path, "/resolve/"):
			w.Header().Set("X-Linked-Size", "467460978")
			w.Header().Set("X-Linked-Etag", `"`+sha+`"`)
			w.Header().Set("Location", "https://cdn.example/blob")
			w.WriteHeader(http.StatusFound)
		case strings.HasSuffix(r.URL.Path, "/compare/HEAD..."+pcom):
			_, _ = w.Write([]byte(`{"status": "` + held + `"}`))
		case strings.HasSuffix(r.URL.Path, "/examples/simple-edit"), r.URL.Path == "/someone/py-plugin":
			w.WriteHeader(http.StatusOK)
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	defer srv.Close()
	target, _ := url.Parse(srv.URL)
	client := &http.Client{Transport: roundTrip(func(r *http.Request) (*http.Response, error) {
		r.URL.Scheme, r.URL.Host = target.Scheme, target.Host
		return http.DefaultTransport.RoundTrip(r)
	})}
	cp, _ := Read(validTree(t), Options{})
	small := sha256.Sum256([]byte("tag,count\n"))
	wd := cp.Taggers["wd"]
	wd.Files = append(wd.Files, worker.CatalogFile{URL: strings.Replace(wd.Files[0].URL, "model.onnx", "tags.csv", 1), Filename: "tags.csv", Size: 10, SHA256: hex.EncodeToString(small[:])})
	cp.Taggers["wd"] = wd
	ps := Online(context.Background(), cp, client)
	if got := codes(ps); !slices.Equal(got, []string{CodeAppField}) {
		t.Errorf("codes = %v, want only the app whose link answers 404: %v", got, ps)
	}
	for _, held = range []string{"diverged", "ahead"} {
		ps := Online(context.Background(), cp, client)
		if !slices.ContainsFunc(ps, func(p Problem) bool {
			return p.Code == CodePluginCommit && strings.HasSuffix(p.Msg, ": not on its default branch")
		}) {
			t.Errorf("a commit %s of the default branch passes: %v", held, ps)
		}
	}
	held = "identical"
	f := cp.Taggers["wd"].Files[0]
	f.Size++
	cp.Taggers["wd"] = Tagger{ModelFile: worker.ModelFile{Version: 1, Files: []worker.CatalogFile{f}}}
	cp.Apps = nil
	cp.Plugins["simple-edit"] = Plugin{Language: "go", Source: cp.Plugins["simple-edit"].Source, Repo: "https://github.com/monbooru/registry", Commit: strings.Repeat("f", 40)}
	if got := codes(Online(context.Background(), cp, client)); !slices.Equal(got, []string{CodePluginCommit, CodeTaggerFiles}) {
		t.Errorf("codes = %v, want the size and the commit refused", got)
	}
	cp.Plugins["py-plugin"] = Plugin{Language: "python", Source: "https://github.com/someone/gone"}
	if ps := Online(context.Background(), cp, client); !slices.ContainsFunc(ps, func(p Problem) bool { return p.Path == "plugins/py-plugin.json" && p.Code == CodePluginSource }) {
		t.Errorf("a plugin whose source is gone passes: %v", ps)
	}
	gated := cp.Taggers["wd"]
	gated.Gated = true
	cp.Taggers["wd"] = gated
	cp.Plugins = nil
	if ps := Online(context.Background(), cp, client); len(ps) != 0 {
		t.Errorf("a gated tagger is not checked online: %v", ps)
	}
}

type roundTrip func(*http.Request) (*http.Response, error)

func (f roundTrip) RoundTrip(r *http.Request) (*http.Response, error) { return f(r) }

func TestASiteReadsAsItsShippedProfile(t *testing.T) {
	own := profiles(t)
	for name, p := range own {
		if len(p.TagRules) > 0 || name == "idolcomplex" {
			continue
		}
		s, ps := ParseSite(name, WrittenSite(SiteFromProfile(p, "x")), Options{Reader: true})
		if len(ps) > 0 {
			t.Fatalf("%s: %v", name, ps)
		}
		if got := s.Profile(); !reflect.DeepEqual(got, p) {
			t.Errorf("%s reads as %+v, want %+v", name, got, p)
		}
	}
}

func TestOnlyAKnownExpressionIsRunAsCode(t *testing.T) {
	known := map[string]any{"keywords": map[string]any{"post_url": "{url}"}, "keywords-eval": true}
	for _, tc := range []struct {
		name, site string
		options    map[string]any
		refused    bool
	}{
		{"the one monloader knows", "deviantart", known, false},
		{"on another site", "danbooru", known, true},
		{"another expression", "deviantart", map[string]any{"keywords": map[string]any{"post_url": "{url!r}"}, "keywords-eval": true}, true},
		{"one more keyword", "deviantart", map[string]any{"keywords": map[string]any{"post_url": "{url}", "source": "{url}"}, "keywords-eval": true}, true},
		{"no keywords", "deviantart", map[string]any{"keywords-eval": true}, true},
		{"not read as code", "deviantart", map[string]any{"keywords": map[string]any{"post_url": "{other}"}}, false},
	} {
		p := profiles(t)[tc.site]
		p.Options = tc.options
		_, ps := ParseSite(tc.site, WrittenSite(SiteFromProfile(p, "x")), Options{Reader: true})
		if got := slices.Contains(codes(ps), CodeSiteEval); got != tc.refused {
			t.Errorf("%s: refused %v, want %v: %v", tc.name, got, tc.refused, ps)
		}
	}
}

func TestASiteFileNamesNoAuthor(t *testing.T) {
	own := profiles(t)
	file := WrittenSite(SiteFromProfile(own["danbooru"], "Danbooru"))
	if strings.Contains(string(file), `"by"`) {
		t.Fatalf("a site is written with a by:\n%s", file)
	}
	withBy := []byte(strings.Replace(string(file), `"description": "Danbooru",`, `"description": "Danbooru",`+"\n"+`  "by": "someone",`, 1))
	if _, ps := ParseSite("danbooru", withBy, Options{}); len(ps) == 0 {
		t.Error("the check takes a site that names an author")
	}
	if _, ps := ParseSite("danbooru", withBy, Options{Reader: true}); len(ps) > 0 {
		t.Errorf("a reader refuses a site that still names an author: %v", ps)
	}
}

func TestASetCarriesRulesForATaggersLabels(t *testing.T) {
	ok := []Rule{
		{Tagger: "wd", Label: "monochrome", Category: "medium"},
		{Tagger: "wd", Label: "sketch", Category: "meta", Rename: "sketch_medium"},
		{Tagger: "wd", Label: "watermark", Drop: true},
	}
	tree := validTree(t)
	tree["rules/extra.json"] = &fstest.MapFile{Data: WrittenRuleSet(RuleSet{Format: 1, Description: "Extra", By: "x", Rules: ok})}
	cp, ps := Read(tree, Options{})
	if len(ps) > 0 {
		t.Fatalf("valid tagger rules refused: %v", ps)
	}
	if got := cp.Rules["extra"].Rules; !slices.Equal(got, ok) {
		t.Errorf("read back as %+v", got)
	}
	for _, bad := range []Rule{
		{Tagger: "wd", Label: "x"},
		{Tagger: "wd", Label: "x", Rename: "y"},
		{Tagger: "wd", Label: "x", Category: "meta", Drop: true},
		{Tagger: "wd", Label: "x", Category: "meta", Site: "safebooru"},
		{Tagger: "wd", Label: "x", Category: "rating"},
		{Tagger: "wd", Label: "explicit", Drop: true},
		{Tagger: "wd", Label: "questionable", Category: "general"},
		{Tagger: "wd", Label: "x", Category: "meta", Rename: "artist:y"},
		{Label: "x", Category: "meta"},
	} {
		tree := validTree(t)
		tree["rules/extra.json"] = &fstest.MapFile{Data: WrittenRuleSet(RuleSet{Format: 1, Description: "Extra", By: "x", Rules: []Rule{bad}})}
		if _, ps := Read(tree, Options{}); len(ps) == 0 {
			t.Errorf("%+v is taken", bad)
		}
	}
}

func TestATaggerCarriesEveryFieldTheWorkerReads(t *testing.T) {
	m := worker.ModelFile{Version: 1, Description: "A tagger", By: "someone", Files: []worker.CatalogFile{
		{URL: "https://huggingface.co/a/b/resolve/" + rev + "/model.onnx", Filename: "model.onnx", Size: 5, SHA256: sha},
	}, DefaultThreshold: 0.35, DefaultTopK: map[string]int{"general": 40}}
	tg, ps := ParseTagger("wd", map[string][]byte{"model.json": indent(m)}, Options{})
	if len(ps) != 0 || tg.DefaultTopK["general"] != 40 {
		t.Errorf("problems %v, default_top_k %v", ps, tg.DefaultTopK)
	}
}

func TestAPullRequestReportsWhatItBreaksInAFileItDidNotTouch(t *testing.T) {
	base := validTree(t)
	base["apps/broken.json"] = &fstest.MapFile{Data: []byte("{")}
	head := maps.Clone(base)
	delete(head, "taggers/wd/model.json")
	delete(head, "taggers/wd/dispatch_default.json")
	_, ps := PullRequest(base, head, "leqwin", "leqwin", Options{})
	if got := codes(ps); !slices.Equal(got, []string{CodeIndexPick}) {
		t.Errorf("codes = %v", ps)
	}
}

func TestTheStarRuleCountsTheNameNotItsCategory(t *testing.T) {
	for tag, want := range map[string]bool{"artist:ab*": true, "meta:x*y": true, "artist:abc*": false, "copyright:*_(cosplay)": false} {
		_, ps := ParseRuleSet("extra", WrittenRuleSet(RuleSet{Format: 1, Description: "Extra", By: "x", Rules: []Rule{{Tag: tag, Drop: true}}}), Options{})
		if got := slices.Contains(codes(ps), CodeRuleStar); got != want {
			t.Errorf("%s: refused %v, problems %v", tag, got, ps)
		}
	}
}

func TestTheCheckerReadsNoFileThroughALink(t *testing.T) {
	outside, dir := t.TempDir(), t.TempDir()
	for p, f := range validTree(t) {
		target := filepath.Join(dir, filepath.FromSlash(p))
		if strings.HasPrefix(p, "sites/") || p == "registry.json" {
			target = filepath.Join(outside, filepath.FromSlash(p))
		}
		if err := os.MkdirAll(filepath.Dir(target), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(target, f.Data, 0o644); err != nil {
			t.Fatal(err)
		}
	}
	for _, p := range []string{"sites", "registry.json"} {
		if err := os.Symlink(filepath.Join(outside, p), filepath.Join(dir, p)); err != nil {
			t.Skip(err)
		}
	}
	cp, ps := Read(os.DirFS(dir), Options{})
	if len(cp.Sites) != 0 || cp.Index.Format != 0 {
		t.Errorf("read through a link: %d sites, index %+v", len(cp.Sites), cp.Index)
	}
	var stray []string
	for _, p := range ps {
		if p.Code == CodeStray {
			stray = append(stray, p.Path)
		}
	}
	if slices.Sort(stray); !slices.Equal(stray, []string{"registry.json", "sites"}) {
		t.Errorf("stray = %v, problems %v", stray, ps)
	}
	if got := files(os.DirFS(dir))["registry.json"]; bytes.Equal(got, validTree(t)["registry.json"].Data) {
		t.Error("a pull request's files read through a link")
	}
}

func TestANameDoesNotEndInADot(t *testing.T) {
	for _, kind := range []string{KindSites, KindRules, KindThemes, KindApps} {
		if ValidName(kind, "names.") || !ValidName(kind, "names.v2") {
			t.Errorf("%s: a trailing dot passes or an inner one fails", kind)
		}
	}
	tree := validTree(t)
	tree["rules/extra..json"] = tree["rules/noai.json"]
	_, ps := Read(tree, Options{})
	if got := codes(ps); !slices.Equal(got, []string{CodeName}) {
		t.Errorf("codes = %v", ps)
	}
}

func TestANameRefusalSaysItsLimit(t *testing.T) {
	for kind, want := range map[string]string{
		KindTaggers: "digits and _ -, starting with a letter or a digit, 32 at most",
		KindPlugins: "digits and _ -, starting with a letter or a digit, 32 at most",
		KindSites:   "not ending in a dot, 40 at most",
		KindThemes:  "not ending in a dot, 40 at most",
	} {
		if _, msg := checkName(kind, "Bad Name"); !strings.Contains(msg, want) {
			t.Errorf("%s: %q lacks %q", kind, msg, want)
		}
	}
}

func TestATaggerFileWithNoNameIsNamedInItsRefusal(t *testing.T) {
	tree := validTree(t)
	model := string(tree["taggers/wd/model.json"].Data)
	for from, to := range map[string]string{`"filename": "model.onnx"`: `"filename": ""`, `"size": 467460978`: `"size": -1`} {
		if !strings.Contains(model, from) {
			t.Fatalf("the fixture lacks %s", from)
		}
		model = strings.Replace(model, from, to, 1)
	}
	tree["taggers/wd/model.json"] = &fstest.MapFile{Data: []byte(model)}
	_, ps := Read(tree, Options{})
	for _, p := range ps {
		if strings.HasPrefix(p.Msg, " ") {
			t.Errorf("a refusal with no subject: %q", p.Msg)
		}
	}
	if len(ps) == 0 {
		t.Error("no refusal")
	}
}

func TestAContributorChangesNothingOutsideTheSixKinds(t *testing.T) {
	base := validTree(t)
	for _, p := range []string{"publish.sh", ".gitattributes", ".github/workflows/sync.yml", ".github/CODEOWNERS", "README.md", "POLICY.md", "examples/plugins/simple-edit/main.go"} {
		head := maps.Clone(base)
		head[p] = &fstest.MapFile{Data: []byte("changed\n")}
		_, ps := PullRequest(base, head, "someone", "leqwin", Options{})
		if got := codes(ps); !slices.Equal(got, []string{CodeMaintainers}) || !slices.ContainsFunc(ps, func(x Problem) bool { return x.Path == p }) {
			t.Errorf("%s: %v", p, ps)
		}
		if _, ps := PullRequest(base, head, "leqwin", "leqwin", Options{}); len(ps) != 0 {
			t.Errorf("%s: the maintainer may: %v", p, ps)
		}
	}
}

func TestAContributorSendsAPluginOrATaggerButNoAssets(t *testing.T) {
	base := validTree(t)
	plugin := func(name string, change func(*Plugin)) (string, *fstest.MapFile) {
		var p Plugin
		if err := json.Unmarshal(base["plugins/simple-edit.json"].Data, &p); err != nil {
			t.Fatal(err)
		}
		change(&p)
		return "plugins/" + name + ".json", &fstest.MapFile{Data: indent(p)}
	}
	asset := func(name, commit string) map[string]Asset {
		return map[string]Asset{"linux_amd64": {URL: DefaultHome + "/releases/download/plugin-" + name + "-" + commit[:12] + "/" + name + "_linux_amd64.tar.gz", Size: 10, SHA256: sha}}
	}
	next := strings.Repeat("ab", 20)
	for name, c := range map[string]struct {
		name   string
		change func(*Plugin)
		want   []string
	}{
		"a new plugin without assets":     {"other", func(p *Plugin) { p.Assets = nil }, nil},
		"a new plugin with assets":        {"other", func(p *Plugin) { p.Assets = asset("other", pcom) }, []string{CodeAssetsBy}},
		"a description beside the assets": {"simple-edit", func(p *Plugin) { p.Description = "Rotate, crop" }, nil},
		"a new pin without assets":        {"simple-edit", func(p *Plugin) { p.Commit, p.Assets = next, nil }, nil},
		"a new pin with its assets":       {"simple-edit", func(p *Plugin) { p.Commit, p.Assets = next, asset("simple-edit", next) }, []string{CodeAssetsBy}},
		"another archive for the same pin": {"simple-edit", func(p *Plugin) {
			a := p.Assets["linux_amd64"]
			a.Size = 11
			p.Assets = map[string]Asset{"linux_amd64": a}
		}, []string{CodeAssetsBy}},
		"another path under the assets": {"simple-edit", func(p *Plugin) { p.Path = "examples/other" }, []string{CodeAssetsBy}},
	} {
		head := maps.Clone(base)
		path, file := plugin(c.name, c.change)
		head[path] = file
		_, ps := PullRequest(base, head, "someone", "leqwin", Options{})
		if got := codes(ps); !slices.Equal(got, c.want) {
			t.Errorf("%s: %v", name, ps)
		}
		if _, ps := PullRequest(base, head, "leqwin", "leqwin", Options{}); len(ps) != 0 {
			t.Errorf("%s: the maintainer may: %v", name, ps)
		}
	}

	head := maps.Clone(base)
	head["taggers/joy/model.json"] = base["taggers/wd/model.json"]
	head["taggers/joy/dispatch_default.json"] = base["taggers/wd/dispatch_default.json"]
	if ch, ps := PullRequest(base, head, "someone", "leqwin", Options{}); len(ps) != 0 || !slices.Equal(ch.Paths, []string{"taggers/joy/dispatch_default.json", "taggers/joy/model.json"}) {
		t.Errorf("one new tagger: %v %v", ch.Paths, ps)
	}
	head["taggers/tag/model.json"] = base["taggers/wd/model.json"]
	if _, ps := PullRequest(base, head, "someone", "leqwin", Options{}); !slices.Equal(codes(ps), []string{CodeOneFile}) {
		t.Errorf("two new taggers: %v", ps)
	}

	head = maps.Clone(base)
	head["registry.json"] = &fstest.MapFile{Data: []byte(strings.Replace(string(base["registry.json"].Data), `"notice": ""`, `"notice": "hello"`, 1))}
	if _, ps := PullRequest(base, head, "someone", "leqwin", Options{}); !slices.Equal(codes(ps), []string{CodeMaintainers}) {
		t.Errorf("registry.json: %v", ps)
	}
}

func TestAPullRequestReadsNoGitFolder(t *testing.T) {
	base := validTree(t)
	base[".git/HEAD"] = &fstest.MapFile{Data: []byte("ref: refs/heads/main\n")}
	head := maps.Clone(base)
	head[".git/HEAD"] = &fstest.MapFile{Data: []byte("0123\n")}
	head[".git/objects/ab/cd"] = &fstest.MapFile{Data: []byte("x")}
	head["apps/b.json"] = head["apps/sender.json"]
	if ch, ps := PullRequest(base, head, "someone", "leqwin", Options{}); len(ps) != 0 || !slices.Equal(ch.Paths, []string{"apps/b.json"}) {
		t.Errorf("paths %v, problems %v", ch.Paths, ps)
	}
}

func TestASetsAuthorIsThePullRequestsAndStaysTheirs(t *testing.T) {
	base := validTree(t)
	set := func(by string) *fstest.MapFile {
		return &fstest.MapFile{Data: WrittenRuleSet(RuleSet{Format: 1, Description: "Mine", By: by, Rules: []Rule{{Tag: "tagme", Drop: true}}})}
	}
	for name, c := range map[string]struct {
		path, by, author string
		refused          bool
	}{
		"a new set by its author":        {"rules/mine.json", "Someone", "someone", false},
		"a new set by another":           {"rules/mine.json", "leqwin", "someone", true},
		"an edit keeping the author":     {"rules/names.json", "a-contributor", "someone", false},
		"an edit changing the author":    {"rules/names.json", "someone", "someone", true},
		"the maintainer sets any author": {"rules/mine.json", "someone", "leqwin", false},
	} {
		head := maps.Clone(base)
		if c.path == "rules/names.json" {
			head[c.path] = &fstest.MapFile{Data: []byte(strings.Replace(strings.Replace(string(base[c.path].Data), `"by": "a-contributor"`, `"by": "`+c.by+`"`, 1), `"blonde_hair"`, `"yellow_hair"`, 1))}
		} else {
			head[c.path] = set(c.by)
		}
		_, ps := PullRequest(base, head, c.author, "leqwin", Options{})
		if got := slices.Equal(codes(ps), []string{CodeSetBy}); got != c.refused || (!c.refused && len(ps) != 0) {
			t.Errorf("%s: %v", name, ps)
		}
	}
}

func TestAPluginsPathAndAnAppsPlatformAreOneLineOfPlainCharacters(t *testing.T) {
	plugin := func(path string) []byte {
		var p Plugin
		if err := json.Unmarshal(validTree(t)["plugins/simple-edit.json"].Data, &p); err != nil {
			t.Fatal(err)
		}
		p.Path = path
		return indent(p)
	}
	for path, ok := range map[string]bool{"examples/simple-edit": true, "cmd/v1.2_x": true, "a\nb": false, "a/../b": false, "..": false, "/abs": false, "a//b": false, "a b": false, "a/": false, "a$(x)": false} {
		_, ps := ParsePlugin("simple-edit", plugin(path), Options{})
		if refused := slices.Contains(codes(ps), CodePluginSource); refused == ok {
			t.Errorf("path %q: %v", path, ps)
		}
	}
	app := strings.Replace(string(validTree(t)["apps/sender.json"].Data), `"platform": "Android"`, `"platform": "Android\nwindows"`, 1)
	if _, ps := ParseApp("sender", []byte(app), Options{}); !slices.Contains(codes(ps), CodeAppField) {
		t.Errorf("a platform of two lines: %v", ps)
	}
}

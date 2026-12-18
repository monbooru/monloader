package registry

import (
	"context"
	"maps"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"
	"testing/fstest"

	"github.com/monbooru/monloader/internal/shared/worker"
)

const x4 = `{
  "version": 1,
  "kind": "upscaler",
  "scale": 4,
  "description": "Real-ESRGAN x4",
  "by": "xinntao",
  "files": [
    {
      "url": "https://huggingface.co/a/b/resolve/` + rev + `/model.onnx",
      "filename": "model.onnx",
      "size": 17939975,
      "sha256": "` + sha + `"
    }
  ],
  "gated": false,
  "default_threshold": 0
}
`

func withUpscaler(t *testing.T, model string) fstest.MapFS {
	tree := validTree(t)
	tree["upscalers/x4/model.json"] = &fstest.MapFile{Data: []byte(model)}
	return tree
}

func TestAnUpscalerReadsBesideTheTaggers(t *testing.T) {
	cp, ps := Read(withUpscaler(t, x4), opts(t))
	if len(ps) != 0 {
		t.Fatal(ps)
	}
	m, ok := cp.Upscalers["x4"]
	if !ok || m.Kind != worker.KindUpscaler || m.Scale != 4 || len(cp.Taggers) != 1 {
		t.Errorf("upscalers = %+v, taggers = %v", cp.Upscalers, slices.Collect(maps.Keys(cp.Taggers)))
	}
	if string(WrittenFile(m)) != x4 || string(cp.Files["upscalers/x4/model.json"]) != x4 {
		t.Errorf("written as %s", WrittenFile(m))
	}
	if cp, ps := Read(withUpscaler(t, strings.Replace(x4, `"scale": 4`, `"scale": 2`, 1)), opts(t)); len(ps) != 0 || cp.Upscalers["x4"].Scale != 2 {
		t.Errorf("scale 2: %v", ps)
	}
}

func TestAnUpscalerIsRefusedForEachRuleAlone(t *testing.T) {
	for name, c := range map[string]struct {
		from, to, code, says string
	}{
		"scale 3":         {`"scale": 4`, `"scale": 3`, CodeModelKind, "scale 2 or 4"},
		"no scale":        {"  \"scale\": 4,\n", "", CodeModelKind, "scale 2 or 4"},
		"no kind":         {"  \"kind\": \"upscaler\",\n", "", CodeModelKind, "upscaler"},
		"another kind":    {`"kind": "upscaler"`, `"kind": "embedder"`, CodeModelKind, "upscaler"},
		"a threshold":     {`"default_threshold": 0`, `"default_threshold": 0.35`, CodeModelKind, "no threshold"},
		"a label file":    {`"filename": "model.onnx"`, `"filename": "Tags.CSV"`, CodeTaggerFiles, "no label file"},
		"a profile":       {`"filename": "model.onnx"`, `"filename": "tagger.json"`, CodeTaggerFiles, "no profile"},
		"a moving model":  {"/resolve/" + rev + "/", "/resolve/main/", CodeTaggerURL, "40 hex"},
		"no hash":         {`"sha256": "` + sha + `"`, `"sha256": "abc"`, CodeTaggerFiles, "sha256"},
		"a newer version": {`"version": 1`, `"version": 2`, CodeFormat, "newer monloader"},
	} {
		if !strings.Contains(x4, c.from) {
			t.Fatalf("%s: the file lacks %q", name, c.from)
		}
		_, ps := Read(withUpscaler(t, strings.Replace(x4, c.from, c.to, 1)), opts(t))
		if len(ps) != 1 || ps[0].Code != c.code || !strings.Contains(ps[0].Msg, c.says) {
			t.Errorf("%s: %v, want one %s saying %q", name, ps, c.code, c.says)
		}
	}
	for f, code := range map[string]string{"dispatch_default.json": CodeTaggerFile, "profile_default.json": CodeTaggerFile, "tags.csv": CodeTaggerFile} {
		tree := withUpscaler(t, x4)
		tree["upscalers/x4/"+f] = &fstest.MapFile{Data: []byte("{}\n")}
		if _, ps := Read(tree, opts(t)); len(ps) != 1 || ps[0].Code != code || !strings.Contains(ps[0].Msg, "model.json alone") {
			t.Errorf("%s beside model.json: %v", f, ps)
		}
	}
}

func TestATaggerAndAnUpscalerDoNotShareAName(t *testing.T) {
	for _, name := range []string{"wd", "w-d"} {
		tree := validTree(t)
		tree["upscalers/"+name+"/model.json"] = &fstest.MapFile{Data: []byte(x4)}
		_, ps := Read(tree, opts(t))
		if len(ps) != 1 || ps[0].Code != CodeNameFolded || !strings.Contains(ps[0].Msg, "\"wd\" of taggers/") {
			t.Errorf("%s: %v", name, ps)
		}
	}
}

func TestAnUpscalerIsPickedAndWithdrawnAndNoTaggersRuleNamesIt(t *testing.T) {
	tree := withUpscaler(t, x4)
	index := string(tree["registry.json"].Data)
	if strings.Contains(index, "upscalers") {
		t.Fatal("an index that picks no upscaler lists them")
	}
	index = strings.Replace(index, "\"wd\"\n    ],", "\"wd\"\n    ],\n    \"upscalers\": [\n      \"x4\"\n    ],", 1)
	index = strings.Replace(index, `"kind": "rules"`, `"kind": "upscalers"`, 1)
	tree["registry.json"] = &fstest.MapFile{Data: []byte(index)}
	cp, ps := Read(tree, opts(t))
	if len(ps) != 0 || !slices.Equal(cp.Index.Picks.Upscalers, []string{"x4"}) || cp.Index.IsWithdrawn(KindUpscalers, "old") == "" {
		t.Errorf("index %+v, problems %v", cp.Index, ps)
	}
	delete(tree, "upscalers/x4/model.json")
	if _, ps := Read(tree, opts(t)); !slices.Equal(codes(ps), []string{CodeIndexPick}) {
		t.Errorf("a pick that is gone: %v", ps)
	}

	tree = withUpscaler(t, x4)
	tree["rules/extra.json"] = &fstest.MapFile{Data: WrittenRuleSet(RuleSet{Format: 1, Description: "Extra", By: "x", Rules: []Rule{{Tagger: "x4", Label: "x", Category: "meta"}}})}
	if _, ps := Read(tree, opts(t)); !slices.Equal(codes(ps), []string{CodeRuleTagger}) {
		t.Errorf("a tagger rule naming an upscaler: %v", ps)
	}
}

func TestAContributorSendsOneUpscaler(t *testing.T) {
	base := validTree(t)
	head := withUpscaler(t, x4)
	ch, ps := PullRequest(base, head, "someone", "leqwin", opts(t))
	if len(ps) != 0 || !slices.Contains(ch.Lines, "upscalers/x4: model.onnx from https://huggingface.co/a/b/resolve/"+rev+"/model.onnx") {
		t.Errorf("%v %v", ch.Lines, ps)
	}
	head["upscalers/x2/model.json"] = head["upscalers/x4/model.json"]
	if _, ps := PullRequest(base, head, "someone", "leqwin", opts(t)); !slices.Equal(codes(ps), []string{CodeOneFile}) {
		t.Errorf("two upscalers: %v", ps)
	}
	delete(head, "upscalers/x2/model.json")
	head["taggers/joy/model.json"] = base["taggers/wd/model.json"]
	if _, ps := PullRequest(base, head, "someone", "leqwin", opts(t)); !slices.Equal(codes(ps), []string{CodeOneKind}) {
		t.Errorf("an upscaler and a tagger: %v", ps)
	}
}

func TestOnlineChecksAnUpscalersFiles(t *testing.T) {
	size := "17939975"
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("X-Linked-Size", size)
		w.Header().Set("X-Linked-Etag", `"`+sha+`"`)
	}))
	defer srv.Close()
	client := &http.Client{Transport: roundTrip(func(r *http.Request) (*http.Response, error) {
		r.URL.Scheme, r.URL.Host = "http", strings.TrimPrefix(srv.URL, "http://")
		return http.DefaultTransport.RoundTrip(r)
	})}
	cp, _ := Read(withUpscaler(t, x4), opts(t))
	cp.Taggers, cp.Apps, cp.Plugins = nil, nil, nil
	if ps := Online(context.Background(), cp, client); len(ps) != 0 {
		t.Errorf("the stated size and hash: %v", ps)
	}
	size = "1"
	if ps := Online(context.Background(), cp, client); len(ps) != 1 || ps[0].Path != "upscalers/x4/model.json" || ps[0].Code != CodeTaggerFiles {
		t.Errorf("another size: %v", ps)
	}
}

package web

import (
	"html"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"reflect"
	"strings"
	"testing"
	"testing/fstest"

	"github.com/monbooru/monloader/internal/config"
	"github.com/monbooru/monloader/internal/groups"
)

const taggerAnswer = `{"rules":[
	{"tagger":"wd-swinv2","label":"english_text","category":"meta"},
	{"tagger":"wd-swinv2","label":"jacket","category":"general","name":"jacket_(clothing)"},
	{"tagger":"camie","label":"watermark"}]}`

func rulesBody(t *testing.T, ts *httptest.Server, path string) string {
	t.Helper()
	_, body := get(t, ts, path)
	return html.UnescapeString(body)
}

func wantAll(t *testing.T, body string, wants ...string) {
	t.Helper()
	for _, want := range wants {
		if !strings.Contains(body, want) {
			t.Errorf("the page lacks %q", want)
		}
	}
}

func TestRulesListsYourTaggerRulesFromMonbooru(t *testing.T) {
	srv, ts := installWeb(t, &installMonbooru{taggerRules: taggerAnswer})
	mustUpdate(t, srv, func(c *config.Config) { c.Monbooru.WebURL = "http://booru.lan" })
	postClosed(t, ts, srv, "/rules", rulesForm([4]string{"drop", "tagme", "", ""}))
	body := rulesBody(t, ts, "/rules")
	wantAll(t, body,
		`<input type="hidden" name="taggers" value="1">`,
		`data-site="tagger:wd-swinv2" tabindex="-1" role="group" aria-label="Tagger rule english_text">`,
		`href="http://booru.lan/settings?tagger=wd-swinv2&panel=mappings&q=english_text"`,
		`<span class="ro ro-t" title="meta:english_text">meta:english_text</span>`,
		`<span class="ro ro-t" title="general:jacket_(clothing)">general:jacket_(clothing)</span>`,
		`<span class="ro ro-a a-drop">drop tag</span><span class="ro ro-t" title=""></span><span class="ro ro-s" title="tagger camie">tagger camie</span>`,
		`<span>every site</span><span class="n">4 rules</span>`,
		`data-site="tagger:wd-swinv2"><span>tagger wd-swinv2</span><span class="n">2 rules</span>`,
		`data-site="tagger:camie"><span>tagger camie</span><span class="n">1 rule</span>`,
	)
	if body = rulesBody(t, ts, "/rules?site=tagger:camie"); !strings.Contains(body, `id="rules-for" value="tagger:camie">`) || !strings.Contains(body, `<span class="rl-pick-name">tagger camie</span>`) {
		t.Error("?site= does not open on a tagger")
	}
	if body = rulesBody(t, ts, "/rules?site=tagger:none"); !strings.Contains(body, `id="rules-for" value="">`) {
		t.Error("a tagger with no rule does not show every site")
	}
}

func TestASaveWithTaggerRowsWritesNoneOfThem(t *testing.T) {
	srv, ts := installWeb(t, &installMonbooru{taggerRules: taggerAnswer})
	tagger := [4]string{"tagger", "english_text", "meta:english_text", "wd-swinv2"}
	postClosed(t, ts, srv, "/rules", rulesForm([4]string{"drop", "tagme", "", ""}, tagger))
	if cfg := srv.Conf.Current(); len(cfg.Tags.Rules) != 1 || len(srv.mapper.SiteTagRules("wd-swinv2")) != 0 || cfg.FindSite("wd-swinv2") != nil {
		t.Errorf("a tagger row was saved in monloader: %+v", cfg.Tags)
	}

	form := rulesForm(tagger, [4]string{"rename", "", "x", ""})
	form.Set("taggers", "1")
	body := html.UnescapeString(refusedSave(t, postForm(t, ts, srv, "/rules", form)))
	wantAll(t, body, "Row 2: rename what to x? - nothing was saved.")
	if n := strings.Count(body, `aria-label="Tagger rule `); n != 1 {
		t.Errorf("the refused page shows %d tagger rows, want the one posted", n)
	}
	form.Set("site", "tagger:wd-swinv2")
	if body = html.UnescapeString(refusedSave(t, postForm(t, ts, srv, "/rules", form))); !strings.Contains(body, `id="rules-for" value="">`) {
		t.Error("a refused row the tagger's view hides does not open every site")
	}
}

func TestRulesSaysWhyYourTaggerRulesAreNotListed(t *testing.T) {
	line := func(ts *httptest.Server) string {
		body := rulesBody(t, ts, "/rules")
		if strings.Contains(body, `name="taggers"`) {
			t.Error("a page that lists no tagger rule posts as one that does")
		}
		return body
	}
	srv, unpaired := serveWeb(t, "")
	mustUpdate(t, srv, func(c *config.Config) { c.Monbooru.APIToken = "" })
	wantAll(t, line(unpaired), `<p class="field-hint">Your tagger rules are not listed: monbooru is not paired.</p>`)

	away := newWebServer(t, hangUpURL(t), "")
	pairMB(t, away)
	wantAll(t, line(newTestServer(t, away)), `<p class="field-hint o-warn">Your tagger rules are not listed: monbooru does not answer. Their groups are kept.</p>`)

	mb := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { w.WriteHeader(http.StatusUnauthorized) }))
	t.Cleanup(mb.Close)
	refused := newWebServer(t, mb.URL, "")
	pairMB(t, refused)
	wantAll(t, line(newTestServer(t, refused)), `<p class="field-hint o-warn">Your tagger rules are not listed: monbooru refused monloader's token. Pair again in Settings. Their groups are kept.</p>`)
}

func TestRulesSaysWhenMonbooruAnswersSomethingElse(t *testing.T) {
	_, ts := installWeb(t, &installMonbooru{taggerRules: `{`})
	wantAll(t, rulesBody(t, ts, "/rules"), "Your tagger rules are not listed: monbooru's answer could not be read. Their groups are kept.")

	mb := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { w.WriteHeader(http.StatusInternalServerError) }))
	t.Cleanup(mb.Close)
	broken := newWebServer(t, mb.URL, "")
	pairMB(t, broken)
	wantAll(t, rulesBody(t, newTestServer(t, broken), "/rules"), "not listed: monbooru answered 500 Internal Server Error. Their groups are kept.")
}

func TestShareGreysTheTaggerRulesASetCannotHold(t *testing.T) {
	_, ts := installWeb(t, &installMonbooru{taggerRules: `{"rules":[
		{"tagger":"wd-swinv2","label":"solo","category":"general"},
		{"tagger":"wd-swinv2","label":"explicit","category":"general"},
		{"tagger":"wd-swinv2","label":"nsfw","category":"rating","name":"explicit"},
		{"tagger":"wd-swinv2","label":"cat_ears","category":"kemono"}]}`})
	for _, path := range []string{"/rules/share", "/rules/share?from=monbooru"} {
		body := rulesBody(t, ts, path)
		wantAll(t, body, `<span class="share-ticked">1</span> of 4 ticked`,
			`not shareable: label "explicit": a set's rule never touches a rating`,
			`not shareable: category "rating": a set names only the nine built-in categories`,
			`not shareable: category "kemono": a set names only the nine built-in categories`)
	}
}

func TestAGroupHoldsTaggerRulesAndSharesThem(t *testing.T) {
	fake := &installMonbooru{taggerRules: taggerAnswer}
	srv, ts := installWeb(t, fake)
	listed := func(rows ...[5]string) {
		t.Helper()
		form := groupForm(rows, [3]string{"text", "text", "Text tags"})
		form.Set("taggers", "1")
		postClosed(t, ts, srv, "/rules", form)
	}
	site := [5]string{"rename", "english_text", "meta:english_text", "", "text"}
	english := [5]string{"tagger", "english_text", "meta:english_text", "wd-swinv2", "text"}
	jacket := [5]string{"tagger", "jacket", "general:jacket_(clothing)", "wd-swinv2", ""}
	listed(site, english, jacket)
	want := []groups.Rule{{Kind: "rename", Key: "english_text"}, {Kind: "tagger", Site: "wd-swinv2", Key: "english_text"}}
	if g := readGroupsFile(t, srv).Groups[0]; !reflect.DeepEqual(g.Rules, want) {
		t.Fatalf("the group keeps %+v", g.Rules)
	}
	body := rulesBody(t, ts, "/rules")
	block, rest, _ := strings.Cut(body[strings.Index(body, `data-group="text"`):], `<div class="ug ug-none"`)
	wantAll(t, block, `aria-label="Tagger rule english_text">`)
	wantAll(t, rest, `aria-label="Tagger rule jacket">`, `aria-label="Tagger rule watermark">`)

	page := rulesBody(t, ts, "/rules/share?group=text")
	wantAll(t, page, `<span class="share-ticked">2</span> of 2 ticked`, `label english_text to meta`)
	_, raw := get(t, ts, "/rules/share?group=text")
	key := shareBoxes(t, raw)["label english_text to meta"]
	got := html.UnescapeString(readBody(t, postForm(t, ts, srv, "/rules/share", map[string][]string{
		"name": {"text"}, "description": {"Text tags"}, "by": {"me"}, "group": {"text"}, "rule": {key},
	})))
	wantAll(t, got, "Ready to share.", `"label": "english_text"`)

	fake.mu.Lock()
	fake.taggerRules = `{`
	fake.mu.Unlock()
	if body = rulesBody(t, ts, "/rules"); strings.Contains(body, `name="taggers"`) {
		t.Fatal("the page posts tagger rows it has not")
	}
	postClosed(t, ts, srv, "/rules", groupForm([][5]string{site}, [3]string{"text", "words", ""}))
	if g := readGroupsFile(t, srv).Groups[0]; g.Name != "words" || !reflect.DeepEqual(g.Rules, want) {
		t.Fatalf("saved while monbooru was away, the group keeps %+v", g)
	}
	wantAll(t, rulesBody(t, ts, "/rules/share?group=words"), "Your tagger rules are not listed")

	fake.mu.Lock()
	fake.taggerRules = `{"rules":[]}`
	fake.mu.Unlock()
	site[4] = "words"
	form := groupForm([][5]string{site}, [3]string{"words", "words", ""})
	form.Set("taggers", "1")
	postClosed(t, ts, srv, "/rules", form)
	if g := readGroupsFile(t, srv).Groups[0]; len(g.Rules) != 1 {
		t.Errorf("a rule reset in monbooru stays in its group: %+v", g.Rules)
	}
}

func TestAGroupSwitchedOffKeepsItsTaggerRulesListed(t *testing.T) {
	srv, ts := installWeb(t, &installMonbooru{taggerRules: taggerAnswer})
	form := offForm(true, [][6]string{{"tagger", "english_text", "meta:english_text", "wd-swinv2", "g", ""}}, [3]string{"g", "text", ""})
	form.Set("taggers", "1")
	postClosed(t, ts, srv, "/rules", form)
	if g := readGroupsFile(t, srv).Groups[0]; !g.Off || !reflect.DeepEqual(g.Rules, []groups.Rule{{Kind: "tagger", Site: "wd-swinv2", Key: "english_text"}}) {
		t.Fatalf("the off group keeps %+v", g)
	}
	body := rulesBody(t, ts, "/rules")
	if n := strings.Count(body, `aria-label="Tagger rule english_text">`); n != 1 {
		t.Errorf("the off rule shows %d times", n)
	}
	wantAll(t, body, `<div class="ug ug-off" data-group="text"`, `<span>every site</span><span class="n">2 rules</span>`)
	if strings.Contains(rulesBody(t, ts, "/rules/share"), "label english_text to meta") {
		t.Error("all your rules offer the rule of a group that is off")
	}
	wantAll(t, rulesBody(t, ts, "/rules/share?group=text"), `<span class="share-ticked">1</span> of 1 ticked`)
}

func TestAnOffGroupKeepsTheRuleOfATaggerMonbooruNoLongerHas(t *testing.T) {
	fake := &installMonbooru{taggerRules: `{"rules":[{"tagger":"camie","label":"watermark"}]}`}
	srv, ts := installWeb(t, fake)
	gone := groups.Rule{Kind: "tagger", Site: "wd-swinv2", Key: "english_text"}
	reset := groups.Rule{Kind: "tagger", Site: "camie", Key: "solo"}
	drop := groups.Rule{Kind: "drop", Key: "foo"}
	if err := groups.Write(srv.groupsPath(), groups.File{Groups: []groups.Group{{Name: "text", Off: true, Rules: []groups.Rule{drop, gone, reset}}}}); err != nil {
		t.Fatal(err)
	}
	form := offForm(true, [][6]string{
		{"drop", "foo", "", "", "text", ""},
		{"tagger", "watermark", "", "camie", "", ""},
	}, [3]string{"text", "text", ""})
	form.Set("taggers", "1")
	postClosed(t, ts, srv, "/rules", form)
	if g := readGroupsFile(t, srv).Groups[0]; !g.Off || !reflect.DeepEqual(g.Rules, []groups.Rule{drop, gone}) {
		t.Errorf("the off group keeps %+v, want the rule of the tagger that is gone and not the one reset", g)
	}
}

func TestTryYourRulesListsYourTaggerRuleFirst(t *testing.T) {
	fake := &installMonbooru{taggerRules: taggerAnswer}
	srv, ts := installWeb(t, fake)
	mustUpdate(t, srv, func(c *config.Config) { c.Monbooru.WebURL = "http://booru.lan" })
	tryIt := func(q string) string {
		t.Helper()
		return html.UnescapeString(readBody(t, postForm(t, ts, srv, "/rules/test", map[string][]string{"q": {q}})))
	}
	body := tryIt("English Text")
	wantAll(t, body, "monbooru applies tagger rules when it tags:",
		"<td>label english_text to meta</td><td>tagger wd-swinv2, yours</td>",
		`href="http://booru.lan/settings?tagger=wd-swinv2&panel=mappings&q=english_text" target="_blank" rel="noopener" class="tagger-now">in monbooru ↗</a>`)
	if strings.Contains(tryIt("solo"), "monbooru applies tagger rules") {
		t.Error("a tag no tagger rule names lists some")
	}

	form := offForm(true, [][6]string{{"tagger", "english_text", "meta:english_text", "wd-swinv2", "g", ""}}, [3]string{"g", "text", ""})
	form.Set("taggers", "1")
	postClosed(t, ts, srv, "/rules", form)
	wantAll(t, tryIt("english_text"), "tagger wd-swinv2, yours</td>", "not used: group text is off")
}

func TestTryYourRulesOrdersYoursAboveTheSets(t *testing.T) {
	tree := registryTree(t, "", "")
	tree["rules/tg.json"] = &fstest.MapFile{Data: []byte(`{"format": 1, "description": "Tagger names", "by": "someone", "base": "", "rules": [{"tagger": "wd-swinv2", "label": "english_text", "category": "general"}, {"tagger": "camie", "label": "english_text", "category": "general"}]}`)}
	srv, ts := registryServer(t, tree)
	postClosed(t, ts, srv, "/rules/sets/tg/add", url.Values{"from": {"registry"}})
	answer := taggerAnswer
	mb := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { _, _ = io.WriteString(w, answer) }))
	t.Cleanup(mb.Close)
	mustUpdate(t, srv, func(c *config.Config) { c.Monbooru.APIURL = mb.URL })
	pairMB(t, srv)
	tryIt := func() string {
		t.Helper()
		return html.UnescapeString(readBody(t, postForm(t, ts, srv, "/rules/test", url.Values{"q": {"english_text"}})))
	}
	rows := strings.Split(tryIt(), "<tr")
	var got []string
	for _, row := range rows {
		if strings.Contains(row, "<td>tagger ") {
			got = append(got, row)
		}
	}
	if len(got) != 3 {
		t.Fatalf("%d tagger rows: %q", len(got), got)
	}
	wantAll(t, got[0], "tagger wd-swinv2, yours", "in monbooru")
	wantAll(t, got[1], "tagger wd-swinv2, set tg", "not used: your rule is above it")
	wantAll(t, got[2], "tagger camie, set tg", "sent to monbooru")

	answer = `{`
	wantAll(t, tryIt(), `<p class="field-hint o-warn">Your tagger rules are not listed: monbooru's answer could not be read.</p>`, "tagger wd-swinv2, set tg")
}

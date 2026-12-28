package web

import (
	"html"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/monbooru/monloader/internal/config"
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
	wantAll(t, line(newTestServer(t, away)), `<p class="field-hint o-warn">Your tagger rules are not listed: monbooru does not answer.</p>`)

	mb := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { w.WriteHeader(http.StatusUnauthorized) }))
	t.Cleanup(mb.Close)
	refused := newWebServer(t, mb.URL, "")
	pairMB(t, refused)
	wantAll(t, line(newTestServer(t, refused)), `<p class="field-hint o-warn">Your tagger rules are not listed: monbooru refused monloader's token. Pair again in Settings.</p>`)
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

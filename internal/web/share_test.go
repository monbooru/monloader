package web

import (
	"html"
	"net/url"
	"regexp"
	"strings"
	"testing"
	"testing/fstest"
)

func shareBoxes(t *testing.T, body string) map[string]string {
	t.Helper()
	out := map[string]string{}
	for _, m := range regexp.MustCompile(`name="rule" value="([^"]*)"[^>]*><span class="what">([^<]*)</span>`).FindAllStringSubmatch(body, -1) {
		out[html.UnescapeString(m[2])] = html.UnescapeString(m[1])
	}
	return out
}

func TestAShareBuildsTheRulesTickedEvenWhenTheListMoved(t *testing.T) {
	fake := &installMonbooru{taggerRules: `{"rules":[{"set":"","tagger":"wd-swinv2","label":"solo","category":"general"}]}`}
	srv, ts := installWeb(t, fake)
	postClosed(t, ts, srv, "/rules", rulesForm([4]string{"drop", "tagme", "", ""}))
	_, body := get(t, ts, "/rules/share?from=monbooru")
	solo := shareBoxes(t, body)["label solo to general"]
	if solo == "" {
		t.Fatalf("no box for the mapping: %q", truncate(body))
	}
	build := func() string {
		return readBody(t, postForm(t, ts, srv, "/rules/share", url.Values{"name": {"mine"}, "description": {"Mine"}, "by": {"me"}, "rule": {solo}}))
	}

	fake.mu.Lock()
	fake.taggerRules = `{"rules":[{"set":"","tagger":"wd-swinv2","label":"greyscale"},{"set":"","tagger":"wd-swinv2","label":"solo","category":"general"}]}`
	fake.mu.Unlock()
	got := html.UnescapeString(build())
	if !strings.Contains(got, `"label": "solo"`) || strings.Contains(got, "greyscale") || strings.Contains(got, "tagme") {
		t.Errorf("a mapping added since the page opened shifts the pick:\n%s", got)
	}

	fake.mu.Lock()
	fake.taggerRules = `{`
	fake.mu.Unlock()
	got = html.UnescapeString(build())
	if !strings.Contains(got, "<li>1 ticked rule is no longer there</li>") || strings.Contains(got, "Ready to share.") {
		t.Errorf("a ticked mapping monbooru no longer lists drops silently:\n%s", got)
	}
}

func TestTheShareCheckRefusesANameTheRegistryReadsAsAnother(t *testing.T) {
	tree := registryTree(t, "", "")
	tree["rules/verify-two.json"] = &fstest.MapFile{Data: regSet("solo")}
	srv, ts := registryServer(t, tree)
	srv.reg.Reread()
	postClosed(t, ts, srv, "/rules", rulesForm([4]string{"drop", "tagme", "", ""}))
	_, page := get(t, ts, "/rules/share")
	tagme := shareBoxes(t, page)["drop tagme"]
	build := func(name string) string {
		return html.UnescapeString(readBody(t, postForm(t, ts, srv, "/rules/share", url.Values{"name": {name}, "description": {"Mine"}, "by": {"me"}, "rule": {tagme}})))
	}
	for name, want := range map[string]string{
		"verify_two": `"verify_two" reads as "verify-two"`,
		"verifytwo":  `"verifytwo" reads as "verify-two"`,
	} {
		if got := build(name); !strings.Contains(got, want) || strings.Contains(got, "Ready to share.") {
			t.Errorf("%s: want %q, got %s", name, want, truncate(got))
		}
	}
	if got := build("mine"); !strings.Contains(got, "Ready to share.") {
		t.Errorf("a name of its own: %s", truncate(got))
	}
}

func TestTheShareOffersYourPTRRulesButNotItsSkips(t *testing.T) {
	srv, ts := registryServer(t, registryTree(t, "", ""))
	srv.reg.Reread()
	postClosed(t, ts, srv, "/rules", rulesForm([4]string{"drop", "tagme", "", "ptr"}, [4]string{"skip", "gore", "", "ptr"}))
	_, page := get(t, ts, "/rules/share")
	if !strings.Contains(page, `<span class="what">drop tagme</span><span class="where">ptr</span>`) || strings.Contains(page, "skip gore") {
		t.Fatalf("the PTR's rules on the share page: %q", truncate(page))
	}
	got := html.UnescapeString(readBody(t, postForm(t, ts, srv, "/rules/share", url.Values{"name": {"mine"}, "description": {"Mine"}, "by": {"me"}, "rule": {shareBoxes(t, page)["drop tagme"]}})))
	if !strings.Contains(got, "Ready to share.") || !strings.Contains(got, `"site": "ptr"`) {
		t.Errorf("a PTR rule's set: %s", truncate(got))
	}
}

func TestAnEmptySharePageSaysWhenMonboorusMappingsWereNotRead(t *testing.T) {
	_, ts := installWeb(t, &installMonbooru{taggerRules: `{`})
	_, body := get(t, ts, "/rules/share")
	if !strings.Contains(body, "You have no rule to share yet.") || !strings.Contains(body, "Your tagger mappings in monbooru are not listed") {
		t.Errorf("the empty page hides why the mappings are missing: %q", truncate(body))
	}
}

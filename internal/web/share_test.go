package web

import (
	"html"
	"net/http"
	"net/url"
	"regexp"
	"strings"
	"testing"
	"testing/fstest"

	"github.com/monbooru/monloader/internal/config"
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

func TestASharedGroupStartsFromItsRulesAndKeepsItsDescription(t *testing.T) {
	fake := &installMonbooru{taggerRules: `{"rules":[{"set":"","tagger":"wd-swinv2","label":"solo","category":"general"}]}`}
	srv, ts := installWeb(t, fake)
	postClosed(t, ts, srv, "/rules", groupForm([][5]string{
		{"rename", "reimu", "hakurei_reimu", "", "+1"},
		{"skip", "guro", "", "", "+1"},
		{"category", "*", "", "", "+1"},
		{"drop", "tagme", "", "", ""},
	}, [3]string{"+1", "touhou-names", "Touhou characters"}))

	_, rules := get(t, ts, "/rules")
	if !strings.Contains(rules, `<a class="btn-link-accent ug-share" href="/rules/share?group=touhou-names">Share</a>`) {
		t.Errorf("no Share on the group: %q", truncate(rules))
	}
	_, page := get(t, ts, "/rules/share?group=touhou-names")
	for _, want := range []string{
		`<h2 class="share-title">Share group touhou-names</h2>`,
		`id="share-name" type="text" name="name"`, `value="touhou-names"`,
		`value="Touhou characters" required><p class="field-hint">Saved with the group.</p>`,
		`<option value="touhou-names" selected>group touhou-names</option>`,
		`<b>Rules</b> <span class="share-ticked">2</span> of 4 ticked`,
		`not shareable: every category: a set names only the nine built-in categories`,
	} {
		if !strings.Contains(page, want) {
			t.Errorf("the group's share page lacks %q", want)
		}
	}
	boxes := shareBoxes(t, page)
	if _, ok := boxes["drop tagme"]; ok {
		t.Error("a rule in no group is offered with the group")
	}
	if !strings.Contains(page, `&#34;general&#34;}"><span class="what">label solo to general</span>`) {
		t.Error("monbooru's mapping is not offered unticked")
	}
	got := html.UnescapeString(readBody(t, postForm(t, ts, srv, "/rules/share", url.Values{
		"name": {"touhou-names"}, "description": {"Touhou under full names"}, "by": {"me"}, "group": {"touhou-names"},
		"rule": {boxes["reimu to hakurei_reimu"], boxes["skip guro"]},
	})))
	if !strings.Contains(got, "Ready to share.") || !strings.Contains(got, `"skip": "guro"`) || strings.Contains(got, `"tagme"`) {
		t.Errorf("the group's set:\n%s", got)
	}
	if g := readGroupsFile(t, srv).Groups[0]; g.Description != "Touhou under full names" {
		t.Errorf("the description is not saved with the group: %q", g.Description)
	}

	_, rest := get(t, ts, "/rules/share?group=-")
	if b := shareBoxes(t, rest); len(b) != 2 || b["drop tagme"] == "" {
		t.Errorf("your rules in no group: %v", b)
	}
	if code, _ := get(t, ts, "/rules/share?group=nope"); code != http.StatusNotFound {
		t.Errorf("an unknown group answered %d", code)
	}
	if _, set := get(t, ts, "/rules/share"); !strings.Contains(set, `<option value="" selected>all your rules</option>`) {
		t.Error("all your rules is not the default")
	}
}

func TestAGroupSaysWhetherTheRegistryHasItAsYourSet(t *testing.T) {
	tree := registryTree(t, `{"kind": "rules", "name": "gone-names", "reason": "a mistake", "since": "2026-12-01"}`, "")
	tree["rules/touhou_names.json"] = &fstest.MapFile{Data: []byte(`{"format": 1, "description": "Touhou", "by": "me", "base": "", "rules": [{"tag": "reimu", "rename": "hakurei_reimu"}, {"tagger": "wd-swinv2", "label": "solo", "category": "general"}]}`)}
	tree["rules/gone-names.json"] = &fstest.MapFile{Data: regSet("x")}
	srv, ts := registryServer(t, tree)
	srv.reg.Reread()
	mustUpdate(t, srv, func(c *config.Config) { c.Registry.Credit = "me" })
	save := func(rows ...[5]string) {
		postClosed(t, ts, srv, "/rules", groupForm(rows, [3]string{"touhou-names", "touhou-names", ""}, [3]string{"names", "names", ""}, [3]string{"gone-names", "gone-names", ""}))
	}
	state := func() string {
		_, body := get(t, ts, "/rules")
		var out []string
		for _, m := range regexp.MustCompile(`data-group="([^"]+)">[\s\S]*?<span class="sub ug-desc">[^<]*</span>((?:<span class="sub ug-state">[^<]*</span>)*)`).FindAllStringSubmatch(body, -1) {
			out = append(out, m[1]+": "+html.UnescapeString(regexp.MustCompile(`<[^>]+>`).ReplaceAllString(strings.ReplaceAll(m[2], "</span><span", "</span>; <span"), "")))
		}
		return strings.Join(out, " | ")
	}

	save([5]string{"rename", "reimu", "hakurei_reimu", "", "touhou-names"}, [5]string{"category", "*", "", "", "touhou-names"}, [5]string{"drop", "gone", "", "", "names"}, [5]string{"drop", "x", "", "", "gone-names"})
	if got := state(); got != "touhou-names: in the registry, same | names:  | gone-names: " {
		t.Errorf("same, by another, withdrawn by another: %q", got)
	}

	mustUpdate(t, srv, func(c *config.Config) { c.Registry.Credit = "someone" })
	if got := state(); got != "touhou-names:  | names: in the registry, yours differs | gone-names: withdrawn: a mistake" {
		t.Errorf("as someone: %q", got)
	}

	mustUpdate(t, srv, func(c *config.Config) { c.Registry.Credit = "me" })
	save([5]string{"rename", "reimu", "hakurei_reimu", "", "touhou-names"}, [5]string{"rename", "marisa", "kirisame_marisa", "", "touhou-names"})
	postClosed(t, ts, srv, "/rules/sets/names/add", url.Values{})
	if got := state(); got != "touhou-names: in the registry, yours differs | names: set names is added too | gone-names: " {
		t.Errorf("a rule added since, and a set of the name added: %q", got)
	}
}

func TestAGroupWhoseSetWasWithdrawnWithItsFileGoneSaysSo(t *testing.T) {
	tree := registryTree(t, `{"kind": "rules", "name": "hair", "reason": "merged elsewhere", "since": "2026-12-01"}`, "")
	srv, ts := registryServer(t, tree)
	srv.reg.Reread()
	postClosed(t, ts, srv, "/rules", groupForm([][5]string{{"drop", "x", "", "", "hair"}}, [3]string{"hair", "hair", ""}))
	_, body := get(t, ts, "/rules")
	if strings.Contains(body, "withdrawn: merged elsewhere") {
		t.Error("a group says withdrawn with no credit set")
	}
	mustUpdate(t, srv, func(c *config.Config) { c.Registry.Credit = "me" })
	if _, body = get(t, ts, "/rules"); !strings.Contains(body, `<span class="sub ug-state">withdrawn: merged elsewhere</span>`) {
		t.Errorf("the group's header: %s", truncate(body))
	}
}

func TestNothingIsSharedBeforeTheRegistryIsFetched(t *testing.T) {
	srv, ts := serveWeb(t, "")
	mustUpdate(t, srv, func(c *config.Config) { c.Registry.CheckOnOpen = false })
	postClosed(t, ts, srv, "/rules", rulesForm([4]string{"drop", "tagme", "", ""}))
	_, page := get(t, ts, "/rules/share")
	tagme := shareBoxes(t, page)["drop tagme"]
	rules := html.UnescapeString(readBody(t, postForm(t, ts, srv, "/rules/share", url.Values{"name": {"mine"}, "description": {"Mine"}, "by": {"me"}, "rule": {tagme}})))
	site := html.UnescapeString(readBody(t, postForm(t, ts, srv, "/sites/danbooru/share", url.Values{"share_description": {"Danbooru"}})))
	for what, body := range map[string]string{"a rule set": rules, "a site": site} {
		if !strings.Contains(body, notFetched) || strings.Contains(body, "Ready to share.") {
			t.Errorf("%s is shared before a fetch: %s", what, truncate(body))
		}
	}
	seedRegistry(t, srv, registryTree(t, "", ""))
	rules = html.UnescapeString(readBody(t, postForm(t, ts, srv, "/rules/share", url.Values{"name": {"mine"}, "description": {"Mine"}, "by": {"me"}, "rule": {tagme}})))
	if !strings.Contains(rules, "Ready to share.") {
		t.Errorf("a rule set is not shared once fetched: %s", truncate(rules))
	}
}

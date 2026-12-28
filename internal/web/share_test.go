package web

import (
	"html"
	"net/http"
	"net/http/httptest"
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
	postClosed(t, ts, srv, "/rules", rulesForm([4]string{"drop", "tagme", "", "ptr"}, [4]string{"skip", "gore", "", "ptr"}))
	_, page := get(t, ts, "/rules/share")
	if !strings.Contains(page, `<span class="what">drop tagme</span><span class="where">ptr</span>`) ||
		!strings.Contains(page, `disabled><span class="what">skip gore<span class="share-why">not shareable: a set holds no skip for the PTR</span>`) {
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
	if !strings.Contains(rules, `<a class="btn-link-accent ug-share" href="/rules/share?group=touhou-names" title="Build a set file from this group" aria-label="Share group touhou-names" data-label="[share]" data-wait="[share (save first)]">[share]</a>`) {
		t.Errorf("no Share on the group: %q", truncate(rules))
	}
	_, page := get(t, ts, "/rules/share?group=touhou-names")
	for _, want := range []string{
		`<h2 class="share-title">Share group touhou-names</h2>`,
		`id="share-name" type="text" name="name"`, `value="touhou-names"`,
		`value="Touhou characters" required><p class="field-hint">Build saves this description to the group. Rename the group on Rules.</p>`,
		`<option value="touhou-names" selected>group touhou-names</option>`,
		`<b>Rules</b> <span class="share-ticked">2</span> of 3 ticked`,
		`not shareable: a set names only the nine built-in categories`,
	} {
		if !strings.Contains(page, want) {
			t.Errorf("the group's share page lacks %q", want)
		}
	}
	boxes := shareBoxes(t, page)
	if _, ok := boxes["drop tagme"]; ok {
		t.Error("a rule in no group is offered with the group")
	}
	if strings.Contains(page, "label solo to general") {
		t.Error("a tagger rule in no group is offered with the group")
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
	if b := shareBoxes(t, rest); len(b) != 2 || b["drop tagme"] == "" || b["label solo to general"] == "" || !strings.Contains(rest, `<span class="share-ticked">2</span> of 2 ticked`) {
		t.Errorf("your rules in no group: %v", b)
	}
	for _, q := range []string{"group=nope", "set=nope"} {
		if code, body := get(t, ts, "/rules/share?"+q); code != http.StatusNotFound || !strings.Contains(body, `id="topbar"`) || !strings.Contains(body, "doesn&#39;t exist") {
			t.Errorf("%s answered %d without monloader's not-found page: %q", q, code, truncate(body))
		}
	}
	if _, set := get(t, ts, "/rules/share"); !strings.Contains(set, `<option value="" selected>all your rules</option>`) {
		t.Error("all your rules is not the default")
	}
}

func TestAGroupSaysWhetherTheRegistryHasItAsYourSet(t *testing.T) {
	tree := registryTree(t, `{"kind": "rules", "name": "gone-names", "reason": "a mistake", "since": "2026-12-01"}`, "")
	tree["rules/touhou_names.json"] = &fstest.MapFile{Data: []byte(`{"format": 1, "description": "Touhou", "by": "me", "base": "", "rules": [{"tag": "reimu", "rename": "hakurei_reimu"}, {"tagger": "wd-swinv2", "label": "solo", "category": "general"}]}`)}
	tree["rules/gone-names.json"] = &fstest.MapFile{Data: regSet("x")}
	srv, ts := signedWeb(t, &installMonbooru{taggerRules: `{"rules":[{"tagger":"wd-swinv2","label":"solo","category":"general"}]}`}, tree)
	mustUpdate(t, srv, func(c *config.Config) { c.Registry.Credit = "me" })
	save := func(rows ...[5]string) {
		postClosed(t, ts, srv, "/rules", groupForm(rows, [3]string{"touhou-names", "touhou-names", ""}, [3]string{"names", "names", ""}, [3]string{"gone-names", "gone-names", ""}))
	}
	state := func() string {
		_, body := get(t, ts, "/rules")
		var out []string
		for _, m := range regexp.MustCompile(`data-group="([^"]+)" role[\s\S]*?<span class="sub ug-desc">[^<]*</span>((?:<span class="sub ug-state(?: o-warn)?">[^<]*</span>)*)`).FindAllStringSubmatch(body, -1) {
			out = append(out, m[1]+": "+html.UnescapeString(regexp.MustCompile(`<[^>]+>`).ReplaceAllString(strings.ReplaceAll(m[2], "</span><span", "</span>; <span"), "")))
		}
		return strings.Join(out, " | ")
	}

	solo := [5]string{"tagger", "solo", "general:solo", "wd-swinv2", "touhou-names"}
	save([5]string{"rename", "reimu", "hakurei_reimu", "", "touhou-names"}, [5]string{"category", "*", "", "", "touhou-names"}, [5]string{"drop", "gone", "", "", "names"}, [5]string{"drop", "x", "", "", "gone-names"}, solo)
	if got := state(); got != "touhou-names: in the registry, same | names:  | gone-names: " {
		t.Errorf("same, by another, withdrawn by another: %q", got)
	}

	mustUpdate(t, srv, func(c *config.Config) { c.Registry.Credit = "someone" })
	if got := state(); got != "touhou-names:  | names: in the registry, yours differs | gone-names: withdrawn: a mistake" {
		t.Errorf("as someone: %q", got)
	}

	mustUpdate(t, srv, func(c *config.Config) { c.Registry.Credit = "me" })
	save([5]string{"rename", "reimu", "hakurei_reimu", "", "touhou-names"}, [5]string{"rename", "marisa", "kirisame_marisa", "", "touhou-names"}, solo)
	postClosed(t, ts, srv, "/rules/sets/names/add", url.Values{})
	if got := state(); got != "touhou-names: in the registry, yours differs | names: set names is added too | gone-names: " {
		t.Errorf("a rule added since, and a set of the name added: %q", got)
	}
}

func TestAGroupWhoseSetWasWithdrawnWithItsFileGoneSaysSo(t *testing.T) {
	tree := registryTree(t, `{"kind": "rules", "name": "hair", "reason": "merged elsewhere", "since": "2026-12-01"}`, "")
	srv, ts := registryServer(t, tree)
	postClosed(t, ts, srv, "/rules", groupForm([][5]string{{"drop", "x", "", "", "hair"}}, [3]string{"hair", "hair", ""}))
	_, body := get(t, ts, "/rules")
	if strings.Contains(body, "withdrawn: merged elsewhere") {
		t.Error("a group says withdrawn with no credit set")
	}
	mustUpdate(t, srv, func(c *config.Config) { c.Registry.Credit = "me" })
	if _, body = get(t, ts, "/rules"); !strings.Contains(body, `<span class="sub ug-state o-warn">withdrawn: merged elsewhere</span>`) {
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

func TestAllYourRulesGreyWhatASetCannotHold(t *testing.T) {
	srv, ts := registryServer(t, registryTree(t, "", ""))
	postClosed(t, ts, srv, "/rules", rulesForm([4]string{"drop", "tagme", "", ""}, [4]string{"rename", "*_(va)", "artist:*", "danbooru"}, [4]string{"category", "*", "", ""}))
	_, page := get(t, ts, "/rules/share")
	for _, want := range []string{
		`<b>Rules</b> <span class="share-ticked">1</span> of 3 ticked`,
		`disabled><span class="what">*_(va) to artist:*<span class="share-why">not shareable: `,
		`disabled><span class="what">drop category *<span class="share-why">not shareable: a set names only`,
	} {
		if !strings.Contains(html.UnescapeString(page), want) {
			t.Errorf("all your rules lack %q", want)
		}
	}
	got := html.UnescapeString(readBody(t, postForm(t, ts, srv, "/rules/share", url.Values{"name": {"mine"}, "description": {"Mine"}, "by": {"me"}, "rule": {shareBoxes(t, page)["drop tagme"]}})))
	if !strings.Contains(got, "Ready to share.") {
		t.Errorf("the rules ticked by default: %s", truncate(got))
	}
}

func TestShareGreysTheSitesAndTaggersTheRegistryDoesNotHold(t *testing.T) {
	fake := &installMonbooru{taggerRules: `{"rules":[{"tagger":"by-hand","label":"solo","category":"general"},{"tagger":"wd-swinv2","label":"solo","category":"general"}]}`}
	srv, ts := installWeb(t, fake)
	mustUpdate(t, srv, func(c *config.Config) { c.Sites = append(c.Sites, config.Site{Name: "myforum"}) })
	postClosed(t, ts, srv, "/rules", rulesForm([4]string{"rename", "foo_bar", "foo_baz", "myforum"}, [4]string{"drop", "tagme", "", "danbooru"}))
	for _, path := range []string{"/rules/share", "/rules/share?from=monbooru"} {
		_, page := get(t, ts, path)
		page = html.UnescapeString(page)
		for _, want := range []string{"not shareable: the registry has no site myforum", "not shareable: the registry has no tagger by-hand"} {
			if strings.Count(page, want) != 1 {
				t.Errorf("%s lacks %q", path, want)
			}
		}
		if n := strings.Count(page, "not shareable"); n != 2 {
			t.Errorf("%s greys %d rules, want 2", path, n)
		}
	}
}

func TestShareTakesAGitHubLoginAndMatchesItWhateverTheCase(t *testing.T) {
	tree := registryTree(t, "", "")
	tree["rules/hair.json"] = &fstest.MapFile{Data: []byte(`{"format": 1, "description": "Hair", "by": "leqwin", "base": "", "rules": [{"tag": "blonde", "rename": "blonde_hair"}]}`)}
	srv, ts := registryServer(t, tree)
	postClosed(t, ts, srv, "/rules", rulesForm([4]string{"rename", "blonde", "yellow_hair", ""}))
	_, page := get(t, ts, "/rules/share")
	if !strings.Contains(page, `name="by" maxlength="39" pattern="[A-Za-z0-9]+(-[A-Za-z0-9]+)*" title="Your login on the registry: letters, digits and single hyphens"`) ||
		!strings.Contains(page, `placeholder="your login on the registry"`) {
		t.Errorf("the by field takes anything: %q", truncate(page))
	}
	if !strings.Contains(page, `name="name" maxlength="40" pattern=`) || !strings.Contains(page, `title="lower-case letters, digits and . _ -, 40 at most"`) {
		t.Errorf("the name field does not say what it takes: %q", truncate(page))
	}
	build := func(name, by string) string {
		return html.UnescapeString(readBody(t, postForm(t, ts, srv, "/rules/share", url.Values{"name": {name}, "description": {"Hair"}, "by": {by}, "rule": {shareBoxes(t, page)["blonde to yellow_hair"]}})))
	}
	for _, by := range []string{"not a login!", "-bad", "bad-", "two--hyphens", strings.Repeat("a", 40)} {
		if got := build("mine", by); !strings.Contains(got, "is not a login the registry takes: letters, digits and single hyphens, 39 at most") || strings.Contains(got, "Ready to share.") {
			t.Errorf("by %q: %s", by, truncate(got))
		}
	}
	if c := srv.Conf.Current().Registry.Credit; c != "" {
		t.Errorf("a by that is no login was kept as your credit: %q", c)
	}
	got := build("hair", "Leqwin")
	if !strings.Contains(got, "Ready to share.") || !strings.Contains(got, `"by": "leqwin"`) || !strings.Contains(got, "/edit/main/rules/hair.json") {
		t.Errorf("Leqwin is refused leqwin's set: %s", truncate(got))
	}
	if got := build("mine", strings.Repeat("a", 39)); !strings.Contains(got, "Ready to share.") {
		t.Errorf("a 39-letter login: %s", truncate(got))
	}
}

func TestShareFromMonbooruSaysWhenItHasNoMapping(t *testing.T) {
	srv, ts := installWeb(t, &installMonbooru{taggerRules: `{"rules":[]}`})
	postClosed(t, ts, srv, "/rules", rulesForm([4]string{"drop", "tagme", "", ""}))
	_, body := get(t, ts, "/rules/share?from=monbooru")
	if !strings.Contains(body, "monbooru has no tagger mapping of yours to share.") {
		t.Errorf("no word on monbooru's mappings: %q", truncate(body))
	}
	if _, all := get(t, ts, "/rules/share"); strings.Contains(all, "no tagger mapping of yours") {
		t.Error("all your rules say monbooru has no mapping")
	}
}

func TestYourRulesInNoGroupStartWithTheirSkipsUnticked(t *testing.T) {
	srv, ts := registryServer(t, registryTree(t, "", ""))
	postClosed(t, ts, srv, "/rules", groupForm([][5]string{
		{"drop", "tagme", "", "", ""},
		{"skip", "guro", "", "", ""},
		{"skip", "gore", "", "", "+1"},
	}, [3]string{"+1", "nsfw", ""}))
	ticked := func(page, what string) bool {
		return regexp.MustCompile(`name="rule" value="[^"]*" checked><span class="what">` + what + `</span>`).MatchString(page)
	}
	_, rest := get(t, ts, "/rules/share?group=-")
	if !ticked(rest, "drop tagme") || ticked(rest, "skip guro") || !strings.Contains(rest, `<span class="share-ticked">1</span> of 2 ticked`) || !strings.Contains(rest, "skip rules start unticked") {
		t.Errorf("your rules in no group: %q", truncate(rest))
	}
	_, all := get(t, ts, "/rules/share")
	if ticked(all, "skip guro") || ticked(all, "skip gore") || !strings.Contains(all, "skip rules start unticked") {
		t.Errorf("all your rules: %q", truncate(all))
	}
	_, named := get(t, ts, "/rules/share?group=nsfw")
	if !ticked(named, "skip gore") || strings.Contains(named, "skip rules start unticked") {
		t.Errorf("a group's skip is its choice: %q", truncate(named))
	}
}

func TestAShareWithNoRuleSaysWhichRulesAreMissing(t *testing.T) {
	srv, ts := registryServer(t, registryTree(t, "", ""))
	postClosed(t, ts, srv, "/rules", groupForm([][5]string{{"drop", "tagme", "", "", "+1"}}, [3]string{"+1", "names", ""}, [3]string{"+2", "empty", ""}))
	for q, want := range map[string]string{
		"group=empty": "The group empty has no rule yet.",
		"group=-":     "No rule of yours is outside a group.",
	} {
		if _, body := get(t, ts, "/rules/share?"+q); !strings.Contains(body, `<p class="share-empty">`+want+` <a href="/rules">Back to Rules</a></p>`) || strings.Contains(body, "Build the file") {
			t.Errorf("%s: want %q, got %q", q, want, truncate(body))
		}
	}
}

func TestTheSharePageSaysWhenMonbooruRefusesTheToken(t *testing.T) {
	for status, want := range map[int]string{
		http.StatusUnauthorized:        "Your tagger mappings in monbooru are not listed: monbooru refused monloader's token. Pair again in Settings.",
		http.StatusInternalServerError: "Your tagger mappings in monbooru are not listed: monbooru_rejected: invalid bearer token",
	} {
		mb := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
			w.WriteHeader(status)
			_, _ = w.Write([]byte(`{"error":"invalid bearer token","code":"unauthorized"}`))
		}))
		t.Cleanup(mb.Close)
		_, body := get(t, newTestServer(t, newWebServer(t, mb.URL, "")), "/rules/share")
		if !strings.Contains(html.UnescapeString(body), `<p class="field-hint">`+want+`</p>`) {
			t.Errorf("%d: want %q, got %q", status, want, truncate(body))
		}
	}
}

func TestProposeSaysWhatItOpens(t *testing.T) {
	tree := registryTree(t, "", "")
	tree["rules/hair.json"] = &fstest.MapFile{Data: []byte(`{"format": 1, "description": "Hair", "by": "me", "base": "", "rules": [{"tag": "blonde", "rename": "blonde_hair"}]}`)}
	srv, ts := registryServer(t, tree)
	postClosed(t, ts, srv, "/rules", rulesForm([4]string{"drop", "tagme", "", ""}))
	_, page := get(t, ts, "/rules/share")
	build := func(name string) string {
		return html.UnescapeString(readBody(t, postForm(t, ts, srv, "/rules/share", url.Values{"name": {name}, "description": {"Mine"}, "by": {"me"}, "rule": {shareBoxes(t, page)["drop tagme"]}})))
	}
	site := html.UnescapeString(readBody(t, postForm(t, ts, srv, "/sites/danbooru/share", url.Values{"share_description": {"Danbooru"}})))
	for what, c := range map[string][2]string{
		"a new set":             {build("mine"), "Propose copies the file and opens the registry's new file page: paste it there, then open the pull request."},
		"a set it has":          {build("hair"), "Propose copies the file and opens the registry's page to edit the one it has: replace its text with the copy, then open the pull request."},
		"a site in the address": {site, "Propose opens the registry's new file page with the file filled in: open the pull request there."},
	} {
		if !strings.Contains(c[0], `<p class="field-hint">`+c[1]+`</p>`) || !strings.Contains(c[0], `>Propose on the registry `) {
			t.Errorf("%s: want %q, got %s", what, c[1], truncate(c[0]))
		}
		if shown := regexp.MustCompile(`<[^>]*>`).ReplaceAllString(c[0], ""); strings.Contains(strings.ToLower(shown), "github") {
			t.Errorf("%s names GitHub: %s", what, shown)
		}
	}
}

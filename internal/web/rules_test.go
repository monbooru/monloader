package web

import (
	"html"
	"maps"
	"net/http"
	"net/url"
	"slices"
	"strings"
	"testing"
	"testing/fstest"

	"github.com/monbooru/monloader/internal/config"
	"github.com/monbooru/monloader/internal/mapping"
	"github.com/monbooru/monloader/internal/sets"
)

func setSiteRules(t *testing.T, srv *Server, site string, rules map[string]string) {
	t.Helper()
	p := srv.profileForRules(site)
	p.TagRules = rules
	if err := srv.mapper.SaveUserProfile(site, p); err != nil {
		t.Fatal(err)
	}
}

func rulesForm(rows ...[4]string) url.Values {
	v := url.Values{}
	for _, r := range rows {
		v.Add("r_action", r[0])
		v.Add("r_match", r[1])
		v.Add("r_target", r[2])
		v.Add("r_site", r[3])
		v.Add("r_orig", "")
	}
	return v
}

func TestRulesPageShowsEachRuleWhereItLives(t *testing.T) {
	srv, ts := serveWeb(t, "")
	pairMB(t, srv)
	mustUpdate(t, srv, func(c *config.Config) {
		c.Tags.Rules = map[string]string{"tagme": "", "1girl": "solo_female", "Bad Key": "x"}
		c.Tags.Blacklist = []string{"gore", "# a note", "score:<0"}
		c.Tags.DropCategories = []string{"year"}
		c.Sites = append(c.Sites, config.Site{Name: "newgrounds", Blacklist: []string{"feral"}, DropCategories: []string{"lore"}})
	})
	setSiteRules(t, srv, "newgrounds", map[string]string{"x": "y"})

	_, body := get(t, ts, "/rules")
	for _, want := range []string{
		`<div class="ur" data-site="newgrounds">`, `name="r_match" aria-label="Tag" value="x"`, `name="r_target" aria-label="New name" value="y"`,
		`<option selected>lore</option>`, `value="feral" placeholder="tags"`,
		`value="1girl"`, `value="solo_female"`, `value="tagme"`, `<option selected>year</option>`, `value="gore" placeholder="tags"`,
		`<span class="ur-note"># a note</span>`,
		`not used: score:&lt;0 is not a tag, a category:name or a rating`, `not used: tag rule &#34;Bad Key&#34; is not a normalized tag name`,
	} {
		if !strings.Contains(body, want) {
			t.Errorf("the page lacks %q", want)
		}
	}
	if site, all := strings.Index(body, `data-site="newgrounds"`), strings.Index(body, `value="1girl"`); site < 0 || site > all {
		t.Error("a site's rules should come before the rules for all sites")
	}
}

func TestRulesSaveSaysHowManyRowsWithoutATagItLeftOut(t *testing.T) {
	srv, ts := serveWeb(t, "")
	for rows, want := range map[int]string{0: rulesSaved, 2: rulesSaved + " 2 rows without a tag were left out."} {
		form := [][4]string{{"skip", "gore", "", ""}}
		for range rows {
			form = append(form, [4]string{"drop", "", "", ""})
		}
		resp := postForm(t, ts, srv, "/rules", rulesForm(form...))
		resp.Body.Close()
		if got := resp.Header.Get("Location"); got != "/rules?kind=ok&section=rules&msg="+url.QueryEscape(want)+"#rules" {
			t.Errorf("%d rows without a tag: save went to %q", rows, got)
		}
	}
}

func TestRulesSaveWritesEachRowWhereItLived(t *testing.T) {
	srv, ts := serveWeb(t, "")
	pairMB(t, srv)
	resp := postForm(t, ts, srv, "/rules", rulesForm(
		[4]string{"rename", " *_(VA) ", "VA:*", ""},
		[4]string{"drop", "tagme", "ignored", ""},
		[4]string{"category", "year", "", ""},
		[4]string{"skip", "gore", "", ""},
		[4]string{"comment", "# keep me", "", ""},
		[4]string{"skip", "furry -rating:general", "", ""},
		[4]string{"rename", "canis_lupus", "wolf", "e621"},
		[4]string{"category", "lore", "", "e621"},
		[4]string{"skip", "feral", "", "e621"},
		[4]string{"skip", "x", "", "ptr"},
		[4]string{"rename", "", "orphan", ""},
	))
	resp.Body.Close()
	if got := resp.Header.Get("Location"); got != "/rules?kind=ok&section=rules&msg="+url.QueryEscape(rulesSaved+" 1 row without a tag was left out.")+"#rules" {
		t.Fatalf("save went to %q", got)
	}
	cfg := srv.cfg.Current()
	if want := map[string]string{"*_(va)": "va:*", "tagme": ""}; !maps.Equal(cfg.Tags.Rules, want) {
		t.Errorf("rules = %q, want %q", cfg.Tags.Rules, want)
	}
	if want := []string{"gore", "# keep me", "furry -rating:general"}; !slices.Equal(cfg.Tags.Blacklist, want) {
		t.Errorf("blacklist = %q, want %q", cfg.Tags.Blacklist, want)
	}
	if !slices.Equal(cfg.Tags.DropCategories, []string{"year"}) {
		t.Errorf("drop = %q", cfg.Tags.DropCategories)
	}
	e621 := cfg.FindSite("e621")
	if e621 == nil || !slices.Equal(e621.Blacklist, []string{"feral"}) || !slices.Equal(e621.DropCategories, []string{"lore"}) {
		t.Errorf("e621 = %+v", e621)
	}
	if ptr := cfg.FindSite("ptr"); ptr == nil || !slices.Equal(ptr.Blacklist, []string{"x"}) {
		t.Errorf("ptr = %+v", ptr)
	}
	if got := srv.mapper.SiteTagRules("e621"); !maps.Equal(got, map[string]string{"canis_lupus": "wolf"}) {
		t.Errorf("e621's rules = %q, want them in its profile", got)
	}

	postForm(t, ts, srv, "/rules", rulesForm()).Body.Close()
	cfg = srv.cfg.Current()
	if len(cfg.Tags.Rules)+len(cfg.Tags.Blacklist)+len(cfg.Tags.DropCategories)+len(cfg.FindSite("e621").Blacklist)+len(srv.mapper.SiteTagRules("e621")) != 0 {
		t.Errorf("removing every row should clear every list: %+v %q", cfg.Tags, srv.mapper.SiteTagRules("e621"))
	}
	if srv.mapper.CustomProfile("e621") {
		t.Error("e621 with no rule of its own should be back on its shipped profile")
	}
}

func TestRulesSaveRefusesARowAndKeepsWhatWasTyped(t *testing.T) {
	srv, ts := serveWeb(t, "")
	pairMB(t, srv)
	postForm(t, ts, srv, "/rules", rulesForm([4]string{"skip", "guro", "", ""})).Body.Close()
	for _, tc := range []struct {
		row  [4]string
		want string
	}{
		{[4]string{"rename", "a*b*c", "x", ""}, "row 2: tag rule &#34;a*b*c&#34; has more than one *"},
		{[4]string{"rename", "blonde", "", ""}, "row 2: rename blonde to what?"},
		{[4]string{"skip", "score:<0", "", ""}, "row 2: score:&lt;0 is not a tag"},
		{[4]string{"category", "../x", "", ""}, "row 2: &#34;../x&#34; names no tag category"},
		{[4]string{"skip", "x", "", "../etc"}, "row 2: &#34;../etc&#34; is not a site name"},
		{[4]string{"rename", "guro", "a", ""}, ""},
	} {
		form := rulesForm([4]string{"rename", "guro", "gore", ""}, tc.row)
		if tc.want == "" {
			form = rulesForm([4]string{"rename", "guro", "gore", ""}, [4]string{"drop", "guro", "", ""})
			tc.want = "row 2: a rule for guro is already above it"
		}
		body := refusedSave(t, postForm(t, ts, srv, "/rules", form))
		if !strings.Contains(body, tc.want) || !strings.Contains(body, "nothing was saved") {
			t.Errorf("%v: want %q, got %q", tc.row, tc.want, truncate(body))
		}
		if tc.row[0] != "category" && !strings.Contains(body, `value="`+html.EscapeString(tc.row[1])+`"`) {
			t.Errorf("%v: the typed row is not handed back", tc.row)
		}
		if got := srv.cfg.Current().Tags; len(got.Rules) != 0 || !slices.Equal(got.Blacklist, []string{"guro"}) {
			t.Errorf("%v: a refused save changed the config: %+v", tc.row, got)
		}
	}
}

func TestRulesSaveKeepsANotUsedRowLeftAsItWas(t *testing.T) {
	srv, ts := serveWeb(t, "")
	pairMB(t, srv)
	mustUpdate(t, srv, func(c *config.Config) {
		c.Tags.Blacklist = []string{"gore", "score:<0"}
		c.Tags.Rules = map[string]string{"Bad Key": "x"}
	})
	rows := srv.ruleRows()
	form := url.Values{}
	for _, r := range rows {
		form.Add("r_action", r.Action)
		form.Add("r_match", r.Match)
		form.Add("r_target", r.Target)
		form.Add("r_site", r.Site)
		form.Add("r_orig", r.Orig)
	}
	resp := postForm(t, ts, srv, "/rules", form)
	resp.Body.Close()
	if resp.StatusCode != http.StatusSeeOther {
		t.Fatalf("an untouched page was refused: %d", resp.StatusCode)
	}
	cfg := srv.cfg.Current()
	if !slices.Equal(cfg.Tags.Blacklist, []string{"gore", "score:<0"}) || !maps.Equal(cfg.Tags.Rules, map[string]string{"Bad Key": "x"}) {
		t.Errorf("the untouched rows changed: %+v", cfg.Tags)
	}
	matches := form["r_match"]
	for i, m := range matches {
		if m == "score:<0" {
			matches[i] = "score:<1"
		}
	}
	body := refusedSave(t, postForm(t, ts, srv, "/rules", form))
	if !strings.Contains(body, "score:&lt;1 is not a tag") {
		t.Errorf("an edited bad row should be checked, got %q", truncate(body))
	}
}

func TestADroppedCategoryMonbooruDoesNotListKeepsItsOption(t *testing.T) {
	srv := newWebServer(t, "http://127.0.0.1:1", "")
	ts := newTestServer(t, srv)
	mustUpdate(t, srv, func(c *config.Config) { c.Tags.DropCategories = []string{"gone"} })
	if _, body := get(t, ts, "/rules"); !strings.Contains(body, `<option selected>gone</option>`) {
		t.Errorf("a stored drop should keep its option, got %q", truncate(body))
	}
}

func TestTheRulesBoxNamesEveryRuleForATag(t *testing.T) {
	srv, ts := serveWeb(t, "")
	pairMB(t, srv)
	postForm(t, ts, srv, "/rules", rulesForm(
		[4]string{"rename", "hair", "meta:hair", ""},
		[4]string{"rename", "hair", "long_hair", "e621"},
		[4]string{"skip", "hair rating:e", "", ""},
	)).Body.Close()
	box := func(q, site string) string {
		return readBody(t, postForm(t, ts, srv, "/rules/test", url.Values{"q": {q}, "site": {site}}))
	}
	body := box("hair", "")
	for _, want := range []string{"<b>hair</b> is not downloaded", "hair rename to meta:hair", "hair rename to long_hair", "<td>e621</td>", "skip post</span> hair rating:e"} {
		if !strings.Contains(body, want) {
			t.Errorf("every site: lacks %q in %q", want, truncate(body))
		}
	}
	body = box("hair", "e621")
	if !strings.Contains(body, "not used: e621&#39;s own rule is above it") {
		t.Errorf("e621: the rule for all sites should read as not used, got %q", truncate(body))
	}
	body = box("Blue Eyes", "danbooru")
	if !strings.Contains(body, "<b>blue_eyes</b> is sent as <b>blue_eyes</b> from danbooru") || !strings.Contains(body, `data-rule-for="blue_eyes" data-rule-site="danbooru"`) {
		t.Errorf("a tag no rule names: %q", truncate(body))
	}
}

func TestMonbooruLinksToASitesRulesLandOnRules(t *testing.T) {
	srv, ts := serveWeb(t, "")
	pairMB(t, srv)
	client := &http.Client{CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}
	resp, err := client.Get(ts.URL + "/settings?site=e621&tab=mapping&q=x")
	if err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()
	if got := resp.Header.Get("Location"); got != "/rules?q=x&site=e621" {
		t.Fatalf("Location = %q", got)
	}
	_, body := get(t, ts, "/rules?q=x&site=e621")
	if !strings.Contains(body, `id="rules-for" value="e621"`) || !strings.Contains(body, `<span class="rl-pick-name">e621</span>`) || !strings.Contains(body, `hx-trigger="load, submit"`) || !strings.Contains(body, `name="q" id="rules-q"`) || !strings.Contains(body, `value="x"></div>`) {
		t.Errorf("the page should open on e621 with x tested, got %q", truncate(body))
	}
}

func TestRulesForPutsTheSitesWithRulesFirstWithTheirCounts(t *testing.T) {
	tree := registryTree(t, "", "")
	tree["rules/tg.json"] = &fstest.MapFile{Data: []byte(`{"format": 1, "description": "x", "by": "x", "base": "", "rules": [{"tag": "a", "drop": true, "site": "danbooru"}, {"tag": "b", "drop": true}, {"tagger": "wd-swinv2", "label": "monochrome", "category": "medium"}]}`)}
	srv, ts := registryServer(t, tree)
	srv.reg.Reread()
	postClosed(t, ts, srv, "/rules/sets/tg/add", url.Values{"from": {"registry"}})
	postClosed(t, ts, srv, "/rules", rulesForm(
		[4]string{"skip", "feral", "", "e621"},
		[4]string{"drop", "c", "", "e621"},
		[4]string{"drop", "d", "", "danbooru"},
		[4]string{"drop", "tagme", "", ""},
		[4]string{"comment", "# a note", "", ""},
	))
	c := srv.ruleChooser(srv.ruleRows())
	if c.Total != 4 {
		t.Errorf("total = %d, want your 4 rules, as the list's header counts them", c.Total)
	}
	if want := []siteChoice{{"danbooru", 1, 1}, {"e621", 2, 0}}; !slices.Equal(c.Own, want) {
		t.Errorf("with rules = %+v, want %+v", c.Own, want)
	}
	if slices.Contains(c.Other, "danbooru") || slices.Contains(c.Other, "e621") || !slices.Contains(c.Other, "gelbooru") || !slices.IsSorted(c.Other) {
		t.Errorf("other sites = %v", c.Other)
	}
	postClosed(t, ts, srv, "/rules/sets/tg/off", url.Values{})
	if c := srv.ruleChooser(srv.ruleRows()); c.Total != 4 || !slices.Equal(c.Own, []siteChoice{{"danbooru", 1, 0}, {"e621", 2, 0}}) {
		t.Errorf("with the set off = %d %+v", c.Total, c.Own)
	}

	_, body := get(t, ts, "/rules?site=e621")
	for _, want := range []string{
		`<span class="n">4 rules</span>`, `With rules of their own`,
		`data-site="e621" data-sets="0"><span>e621</span><span class="n">2 rules</span>`, `data-site="danbooru" data-sets="0"><span>danbooru</span><span class="n">1 rule</span>`,
		`class="rl-opt other" data-site="gelbooru"`,
		`<optgroup label="With rules"><option>danbooru</option><option selected>e621</option></optgroup>`,
	} {
		if !strings.Contains(body, want) {
			t.Errorf("the page lacks %q", want)
		}
	}
	if own, other := strings.Index(body, "With rules of their own"), strings.Index(body, "Other sites"); own < 0 || own > other {
		t.Error("the sites with rules should come before the others")
	}
}

func TestRulesHelpIsByActionAndTheOrderIsSaidOnce(t *testing.T) {
	_, ts := serveWeb(t, "")
	_, body := get(t, ts, "/rules")
	for _, want := range []string{
		`data-action="rename">Gives the tag a new name.`, `data-action="drop">Leaves the tag off the post.`,
		`data-action="category">Leaves off every tag in this category.`, `data-action="skip">Does not download a post that has all these tags.`,
		"an exact tag over one with a *, your rules over the sets.",
	} {
		if !strings.Contains(html.UnescapeString(body), want) {
			t.Errorf("the page lacks %q", want)
		}
	}
	for _, gone := range []string{"The first rename or drop that matches a tag wins", "One * stands for any text"} {
		if strings.Contains(body, gone) {
			t.Errorf("the page still says %q", gone)
		}
	}
}

func TestASavedRuleSaysARefreshAppliesIt(t *testing.T) {
	srv, ts := serveWeb(t, "")
	pairMB(t, srv)
	resp := postForm(t, ts, srv, "/rules", rulesForm([4]string{"drop", "tagme", "", ""}))
	resp.Body.Close()
	_, body := get(t, ts, resp.Header.Get("Location"))
	if !strings.Contains(body, `id="rules-flash">Saved. New downloads get these rules; a metadata refresh applies them to what is already in monbooru.</div>`) {
		t.Errorf("the flash after a save: %q", truncate(body))
	}
	if strings.Contains(body, "rl-next") || strings.Contains(body, "implications") {
		t.Error("the line about monbooru's tag pages is still there")
	}
}

func TestRulesHandedBackFromARefusedSaveCountAsUnsaved(t *testing.T) {
	srv, ts := serveWeb(t, "")
	if _, body := get(t, ts, "/rules"); !strings.Contains(body, `<form method="POST" action="/rules" id="rules">`) {
		t.Errorf("the saved rules read as unsaved: %q", truncate(body))
	}
	body := refusedSave(t, postForm(t, ts, srv, "/rules", rulesForm([4]string{"rename", "foo", "", ""})))
	if !strings.Contains(body, `id="rules" data-saved="[]"`) {
		t.Errorf("the rows handed back do not carry the saved rows to compare with: %q", truncate(body))
	}
}

func TestASkipLineOfOnlyExclusionsIsRefusedUnlessStored(t *testing.T) {
	srv, ts := serveWeb(t, "")
	body := refusedSave(t, postForm(t, ts, srv, "/rules", rulesForm([4]string{"skip", "-solo", "", ""})))
	if !strings.Contains(body, "row 1: a skip rule needs at least one tag the post must have - nothing was saved.") {
		t.Errorf("a new -solo: %q", truncate(body))
	}
	postClosed(t, ts, srv, "/rules", rulesForm([4]string{"skip", "-solo rating:e", "", ""}))
	if got := srv.cfg.Current().Tags.Blacklist; !slices.Equal(got, []string{"-solo rating:e"}) {
		t.Errorf("a line with a tag it needs: %v", got)
	}
	mustUpdate(t, srv, func(c *config.Config) { c.Tags.Blacklist = []string{"-solo"} })
	if _, body := get(t, ts, "/rules"); !strings.Contains(body, `<span class="ur-why ur-warn">skips every post with none of these tags: a skip rule needs at least one tag the post must have</span>`) {
		t.Errorf("a stored -solo has no warning: %q", truncate(body))
	}
	postClosed(t, ts, srv, "/rules", rulesForm([4]string{"skip", "-solo", "", ""}, [4]string{"drop", "tagme", "", ""}))
	if _, ok := srv.cfg.Current().Tags.Rules["tagme"]; !ok {
		t.Error("the save beside a stored -solo was refused")
	}
	if got := srv.cfg.Current().Tags.Blacklist; !slices.Equal(got, []string{"-solo"}) {
		t.Errorf("a stored -solo should save as it was: %v", got)
	}
	if _, hit := srv.mapper.Blacklisted(map[string]any{"category": "danbooru", "id": float64(1), "tags_general": []any{"1girl"}}); !hit {
		t.Error("a stored -solo no longer skips")
	}
}

func TestRulesForAnUnknownSiteShowsEverySite(t *testing.T) {
	_, ts := serveWeb(t, "")
	_, body := get(t, ts, "/rules?site=nosuchsite")
	if !strings.Contains(body, `id="rules-for" value=""`) || !strings.Contains(body, `<span class="rl-pick-name">every site</span>`) {
		t.Errorf("an unknown site: %q", truncate(body))
	}
	if _, body := get(t, ts, "/rules?site=gelbooru"); !strings.Contains(body, `id="rules-for" value="gelbooru"`) {
		t.Errorf("a known site: %q", truncate(body))
	}
}

func TestRulesForCountsASitesSetRulesApartFromYours(t *testing.T) {
	tree := registryTree(t, "", "")
	tree["rules/tg.json"] = &fstest.MapFile{Data: []byte(`{"format": 1, "description": "x", "by": "x", "base": "", "rules": [{"tag": "a", "drop": true, "site": "danbooru"}, {"category": "copyright", "drop": true, "site": "danbooru"}, {"skip": "flag", "site": "danbooru"}]}`)}
	srv, ts := registryServer(t, tree)
	srv.reg.Reread()
	postClosed(t, ts, srv, "/rules/sets/tg/add", url.Values{"from": {"registry"}})
	postClosed(t, ts, srv, "/rules", rulesForm([4]string{"drop", "tagme", "", ""}))
	_, body := get(t, ts, "/rules?site=danbooru")
	if want := `data-site="danbooru" data-sets="3"><span>danbooru</span><span class="n">3 in sets</span>`; !strings.Contains(body, want) {
		t.Errorf("a site with only a set's rules reads as yours: want %q in %q", want, truncate(body))
	}
	postClosed(t, ts, srv, "/rules", rulesForm([4]string{"drop", "tagme", "", ""}, [4]string{"drop", "b", "", "danbooru"}))
	if _, body := get(t, ts, "/rules"); !strings.Contains(body, `<span class="n">1 rule · 3 in sets</span>`) {
		t.Errorf("yours and the sets' together: %q", truncate(body))
	}
}

func TestTheTraceNamesTheSiteOfACategoryDrop(t *testing.T) {
	tree := registryTree(t, "", "")
	tree["rules/tg.json"] = &fstest.MapFile{Data: []byte(`{"format": 1, "description": "x", "by": "x", "base": "", "rules": [{"category": "copyright", "drop": true, "site": "danbooru"}]}`)}
	srv, ts := registryServer(t, tree)
	srv.reg.Reread()
	postClosed(t, ts, srv, "/rules/sets/tg/add", url.Values{"from": {"registry"}})
	postClosed(t, ts, srv, "/rules", rulesForm([4]string{"category", "artist", "", "danbooru"}, [4]string{"category", "meta", "", ""}))
	srv.runner = &traceRunner{meta: map[string]any{
		"category": "danbooru", "id": float64(7), "rating": "s",
		"tags_copyright": []any{"touhou"}, "tags_artist": []any{"someone"}, "tags_meta": []any{"absurdres"},
	}}
	body := readBody(t, postForm(t, ts, srv, "/rules/test", url.Values{"q": {"https://danbooru.donmai.us/posts/7"}}))
	for _, want := range []string{"<td>set tg (danbooru)</td>", "<td>your rules (danbooru)</td>", "<td>your rules</td>"} {
		if !strings.Contains(body, want) {
			t.Errorf("the trace lacks %q: %s", want, truncate(body))
		}
	}
}

func TestARefusedSaveNumbersTheRowsShownAndKeepsTheView(t *testing.T) {
	srv, ts := serveWeb(t, "")
	pairMB(t, srv)
	form := rulesForm([4]string{"drop", "a", "", ""}, [4]string{"skip", "x", "", "e621"}, [4]string{"rename", "b", "", "danbooru"})
	form.Set("site", "danbooru")
	body := refusedSave(t, postForm(t, ts, srv, "/rules", form))
	for _, want := range []string{"row 2: rename b to what?", `id="rules-for" value="danbooru"`, `data-canonical-url="/rules?site=danbooru#rules"`} {
		if !strings.Contains(body, want) {
			t.Errorf("in the danbooru view, the page lacks %q: %s", want, truncate(body))
		}
	}
	form.Set("site", "e621")
	body = refusedSave(t, postForm(t, ts, srv, "/rules", form))
	if !strings.Contains(body, "row 3: rename b to what?") || !strings.Contains(body, `id="rules-for" value=""`) {
		t.Errorf("a refused row the view hides is shown under every site: %s", truncate(body))
	}
}

func TestAnUpdateSaysWhatBecameOfYourEditsPlainly(t *testing.T) {
	for _, c := range []struct {
		rep  sets.Report
		want string
	}{
		{sets.Report{Dropped: []config.RuleEdit{{Kind: "rename", Key: "blonde", Off: true}}},
			"Your edit on blonde went with its rule, which the set no longer has."},
		{sets.Report{Dropped: []config.RuleEdit{{Kind: "rename", Key: "blonde", Off: true}, {Kind: "drop", Site: "danbooru", Key: "x", Off: true}}},
			"Your edits on blonde and x (danbooru) went with their rules, which the set no longer has."},
		{sets.Report{Both: []sets.Changed{{Edit: config.RuleEdit{Kind: "tagger", Site: "wd-swinv2", Key: "monochrome", Off: true}, Theirs: mapping.SetRule{Tagger: "wd-swinv2", Label: "monochrome", Category: "general"}}}},
			"Kept your edit on label monochrome (tagger wd-swinv2); the registry's rule is now label monochrome to general."},
	} {
		if got := updateReport(c.rep); got != c.want {
			t.Errorf("got %q, want %q", got, c.want)
		}
	}
}

func TestASetEditSaysWhatItDidAndTheBoxCallsItYours(t *testing.T) {
	srv, ts := registryServer(t, registryTree(t, "", ""))
	srv.reg.Reread()
	postClosed(t, ts, srv, "/rules/sets/names/add", url.Values{"from": {"registry"}})
	edit := func(do, rename string) string {
		resp := postForm(t, ts, srv, "/rules/sets/names/edit", url.Values{"kind": {"rename"}, "key": {"blonde"}, "do": {do}, "rename": {rename}})
		resp.Body.Close()
		_, body := get(t, ts, resp.Header.Get("Location"))
		return body
	}
	body := edit("rename", "golden")
	for _, want := range []string{`id="rules-flash">Set names now renames blonde to golden, by your edit.</div>`, `data-open="names"`} {
		if !strings.Contains(body, want) {
			t.Errorf("after a rename the page lacks %q: %s", want, truncate(body))
		}
	}
	box := readBody(t, postForm(t, ts, srv, "/rules/test", url.Values{"q": {"blonde"}}))
	if !strings.Contains(box, `blonde rename to golden <span class="status-dim">(yours)</span>`) {
		t.Errorf("the box does not say the rename is yours: %s", truncate(box))
	}
	for _, c := range [][2]string{
		{"off", "Turned off blonde in set names."},
		{"", "Turned blonde on again in set names."},
		{"drop", "Set names now drops blonde, by your edit."},
		{"", "blonde in set names is the registry's rule again."},
	} {
		if body := edit(c[0], ""); !strings.Contains(html.UnescapeString(body), c[1]) {
			t.Errorf("%q: the page lacks %q", c[0], c[1])
		}
	}
}

func TestDropEveryCategoryOfASite(t *testing.T) {
	srv, ts := serveWeb(t, "")
	row := [4]string{"category", "*", "", "pixiv"}
	postClosed(t, ts, srv, "/rules", rulesForm(row))
	if got := srv.cfg.Current().FindSite("pixiv"); got == nil || !slices.Equal(got.DropCategories, []string{"*"}) {
		t.Fatalf("site = %+v, want every category dropped", got)
	}
	if _, body := get(t, ts, "/rules"); !strings.Contains(body, `<option value="*" selected>every category</option>`) {
		t.Error("the saved row does not show every category")
	}
	meta := map[string]any{"category": "pixiv", "tags": []any{"original", "series:touhou"}, "rating": "s"}
	got := srv.mapper.Map(meta)
	if !slices.Equal(got.Tags, []string{"rating:general"}) {
		t.Errorf("tags = %v, want only the mapped rating", got.Tags)
	}
	if !slices.Contains(got.WithheldCategories, "general") || !slices.Contains(got.WithheldCategories, "copyright") || slices.Contains(got.WithheldCategories, "*") {
		t.Errorf("withheld categories = %v, want each one named: monbooru reads a missing tag as gone from the post", got.WithheldCategories)
	}
	trace := srv.mapper.Trace(meta)
	if r := trace.Rows[0]; r.Sent != "" || r.Unchecked != "*" || r.UncheckedSite != "pixiv" || len(trace.Warnings) > 0 {
		t.Errorf("trace row = %+v, warnings %v, want the tag held back by the pixiv rule", r, trace.Warnings)
	}
	if body := readBody(t, postForm(t, ts, srv, "/rules/test", url.Values{"q": {"original"}, "site": {"pixiv"}})); !strings.Contains(body, `<span class="act-drop">drop</span> every category`) {
		t.Errorf("the box does not name the rule: %s", body)
	}
	if found := srv.mapper.FindRules("original", "danbooru"); found.Sent != "original" {
		t.Errorf("danbooru sends %q, want the rule kept to pixiv", found.Sent)
	}
	if _, body := get(t, ts, "/rules/share?from=yours"); strings.Contains(body, "drop category *") {
		t.Error("the share offers a rule the registry refuses")
	}
	postClosed(t, ts, srv, "/rules", rulesForm())
	if got := srv.mapper.Map(meta).Tags; !slices.Contains(got, "original") {
		t.Errorf("tags = %v once the rule is gone", got)
	}
}

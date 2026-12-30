package web

import (
	"html"
	"maps"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"testing"
	"testing/fstest"

	"github.com/monbooru/monloader/internal/groups"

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
		`<div class="ur" data-site="newgrounds" role="group" aria-label="Rule x">`, `title="Remove this rule" aria-label="Remove rule x">[x]</button>`, `name="r_match" aria-label="Tag" value="x"`, `name="r_target" aria-label="Becomes" placeholder="new name, or category:name" value="y"`,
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
		if got := resp.Header.Get("Location"); got != "/rules?saved="+url.QueryEscape(want)+"#rules" {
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
		[4]string{"drop", "", "", ""},
	))
	resp.Body.Close()
	if got := resp.Header.Get("Location"); got != "/rules?saved="+url.QueryEscape(rulesSaved+" 1 row without a tag was left out.")+"#rules" {
		t.Fatalf("save went to %q", got)
	}
	cfg := srv.Conf.Current()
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
	cfg = srv.Conf.Current()
	if len(cfg.Tags.Rules)+len(cfg.Tags.Blacklist)+len(cfg.Tags.DropCategories)+len(cfg.FindSite("e621").Blacklist)+len(srv.mapper.SiteTagRules("e621")) != 0 {
		t.Errorf("removing every row should clear every list: %+v %q", cfg.Tags, srv.mapper.SiteTagRules("e621"))
	}
	if srv.mapper.CustomProfile("e621") {
		t.Error("e621 with no rule of its own should be back on the registry's profile")
	}
}

func TestAFailedRulesSavePutsEveryFileBack(t *testing.T) {
	for _, c := range []struct {
		name  string
		spoil func(t *testing.T, srv *Server, profiles string)
	}{
		{"the second profile", func(t *testing.T, _ *Server, profiles string) {
			if err := os.MkdirAll(filepath.Join(profiles, "e621.json", "x"), 0o755); err != nil {
				t.Fatal(err)
			}
		}},
		{"the config", func(t *testing.T, srv *Server, _ string) { srv.Conf.Persist(t.TempDir(), "") }},
	} {
		srv, ts := serveWeb(t, "")
		mustUpdate(t, srv, func(c *config.Config) { c.Tags.Rules = map[string]string{"foo": "bar"} })
		if err := groups.Write(srv.groupsPath(), groups.File{Groups: []groups.Group{{Name: "g", Rules: []groups.Rule{{Kind: "rename", Key: "foo"}}}}}); err != nil {
			t.Fatal(err)
		}
		setSiteRules(t, srv, "danbooru", map[string]string{"was": "here"})
		c.spoil(t, srv, filepath.Join(filepath.Dir(srv.groupsPath()), "profiles"))

		v := rulesForm(
			[4]string{"rename", "foo", "bar", ""},
			[4]string{"rename", "new", "one", "danbooru"},
			[4]string{"rename", "new", "two", "e621"},
			[4]string{"rename", "new", "three", "konachan"},
		)
		for _, g := range []string{"g", "", "", ""} {
			v.Add("r_group", g)
		}
		v.Add("g_key", "g")
		v.Add("g_name", "g")
		v.Add("g_desc", "")
		v.Add("g_off", "1")
		if body := readBody(t, postForm(t, ts, srv, "/rules", v)); !strings.Contains(body, "Could not save: ") || strings.Contains(body, "could not be put back") {
			t.Errorf("%s: the page does not say that nothing was saved", c.name)
		}

		if got := srv.Conf.Current().Tags.Rules; !maps.Equal(got, map[string]string{"foo": "bar"}) {
			t.Errorf("%s: rules for all sites = %q", c.name, got)
		}
		for site, want := range map[string]map[string]string{"danbooru": {"was": "here"}, "e621": nil, "konachan": nil} {
			if got := srv.mapper.SiteTagRules(site); !maps.Equal(got, want) {
				t.Errorf("%s: %s's rules = %q, want %q", c.name, site, got, want)
			}
		}
		if f, _, err := srv.readGroups(); err != nil || len(f.Groups) != 1 || f.Groups[0].Off {
			t.Errorf("%s: groups = %+v, %v", c.name, f, err)
		}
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
		{[4]string{"rename", "a*b*c", "x", ""}, "Row 2: tag rule &#34;a*b*c&#34; has more than one *"},
		{[4]string{"rename", "blonde", "", ""}, "Row 2: rename blonde to what?"},
		{[4]string{"rename", "foo", "bar_*", ""}, "Row 2: foo: a * in Becomes needs a * in the tag"},
		{[4]string{"skip", "score:<0", "", ""}, "Row 2: score:&lt;0 is not a tag"},
		{[4]string{"category", "../x", "", ""}, "Row 2: &#34;../x&#34; names no tag category"},
		{[4]string{"skip", "x", "", "../etc"}, "Row 2: &#34;../etc&#34; is not a site name"},
		{[4]string{"drop", "artist:", "", "danbooru"}, "Row 2: tag rule &#34;artist:&#34; has no tag name"},
		{[4]string{"rename", "guro", "a", ""}, ""},
	} {
		form := rulesForm([4]string{"rename", "guro", "gore", ""}, tc.row)
		if tc.want == "" {
			form = rulesForm([4]string{"rename", "guro", "gore", ""}, [4]string{"drop", "guro", "", ""})
			tc.want = "Row 2: a rule for guro is already in row 1"
		}
		body := refusedSave(t, postForm(t, ts, srv, "/rules", form))
		if !strings.Contains(body, tc.want) || !strings.Contains(body, "nothing was saved") {
			t.Errorf("%v: want %q, got %q", tc.row, tc.want, truncate(body))
		}
		if tc.row[0] != "category" && !strings.Contains(body, `value="`+html.EscapeString(tc.row[1])+`"`) {
			t.Errorf("%v: the typed row is not handed back", tc.row)
		}
		if got := srv.Conf.Current().Tags; len(got.Rules) != 0 || !slices.Equal(got.Blacklist, []string{"guro"}) {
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
	cfg := srv.Conf.Current()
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
	for _, want := range []string{"A post with <b>hair</b> is skipped when it matches the whole line: <b>hair rating:e</b>.", "hair rename to meta:hair", "hair rename to long_hair", "<td>e621</td>", "<td>all sites</td>", "skip post</span> hair rating:e"} {
		if !strings.Contains(body, want) {
			t.Errorf("every site: lacks %q in %q", want, truncate(body))
		}
	}
	body = box("hair", "e621")
	if !strings.Contains(body, "not used: e621&#39;s own rule is above it") {
		t.Errorf("e621: the rule for all sites should read as not used, got %q", truncate(body))
	}
	postForm(t, ts, srv, "/rules", rulesForm(
		[4]string{"rename", "hair", "meta:hair", ""},
		[4]string{"category", "meta", "", ""},
	)).Body.Close()
	body = box("hair", "")
	for _, want := range []string{"<b>hair</b> is sent as <b>meta:hair</b>", "not used: your rule names meta"} {
		if !strings.Contains(body, want) {
			t.Errorf("a rule naming a dropped category: lacks %q in %q", want, truncate(body))
		}
	}
	postForm(t, ts, srv, "/rules", rulesForm(
		[4]string{"rename", "hair", "meta:hair", ""},
		[4]string{"category", "meta", "", "e621"},
	)).Body.Close()
	if body = box("hair", "e621"); !strings.Contains(body, "<b>hair</b> is not sent from e621") {
		t.Errorf("a site's own drop against a rule for all sites: %q", truncate(body))
	}
	if body = box("hair", "danbooru"); !strings.Contains(body, "<b>hair</b> is sent as <b>meta:hair</b> from danbooru") {
		t.Errorf("the same rule on a site that does not drop meta: %q", truncate(body))
	}
	body = box("Blue Eyes", "danbooru")
	if !strings.Contains(body, "<b>blue_eyes</b> is sent as <b>blue_eyes</b> from danbooru") || !strings.Contains(body, `data-rule-for="blue_eyes" data-rule-site="danbooru"`) {
		t.Errorf("a tag no rule names: %q", truncate(body))
	}
}

func TestTheRulesBoxSaysWhenARuleHoldsOnOneSiteOnly(t *testing.T) {
	srv, ts := serveWeb(t, "")
	postForm(t, ts, srv, "/rules", rulesForm(
		[4]string{"rename", "bow", "ribbon", "e621"},
		[4]string{"rename", "hat", "cap", "e621"},
		[4]string{"drop", "hat", "", ""},
		[4]string{"skip", "gore rating:e", "", ""},
		[4]string{"skip", "gore", "", ""},
		[4]string{"skip", "guro -rating:g", "", ""},
	)).Body.Close()
	box := func(q, site string) string {
		return readBody(t, postForm(t, ts, srv, "/rules/test", url.Values{"q": {q}, "site": {site}}))
	}
	body := box("bow", "")
	for _, want := range []string{
		`<div class="flash flash-ok">On a site with no rule of its own, <b>bow</b> is sent as it is.</div>`,
		`<span class="status-dim">not used: <button type="button" class="btn-link-accent" data-try-site="e621">only on e621</button></span>`,
	} {
		if !strings.Contains(body, want) {
			t.Errorf("a rule for one site, every site asked: lacks %q in %q", want, truncate(body))
		}
	}
	if body := box("bow", "e621"); !strings.Contains(body, "<b>bow</b> is sent as <b>ribbon</b> from e621. No skip rule names it.") || strings.Contains(body, "data-try-site") {
		t.Errorf("the site asked: %q", truncate(body))
	}
	if body := box("hat", ""); !strings.Contains(body, "<b>hat</b> is not sent.") || !strings.Contains(body, `data-try-site="e621"`) {
		t.Errorf("a rule for all sites used beside a site's: %q", truncate(body))
	}
	if body := box("gore", ""); !strings.Contains(body, "A post with <b>gore</b> is not downloaded: the skip rule <b>gore</b> matches.") {
		t.Errorf("a skip line of one term, after one of two: %q", truncate(body))
	}
	if body := box("guro", "e621"); !strings.Contains(body, "A post with <b>guro</b> is skipped from e621 when it matches the whole line: <b>guro -rating:g</b>.") {
		t.Errorf("a skip line of two terms: %q", truncate(body))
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
		`<optgroup label="With rules of their own"><option>danbooru</option><option selected>e621</option></optgroup>`,
	} {
		if !strings.Contains(body, want) {
			t.Errorf("the page lacks %q", want)
		}
	}
	if own, other := strings.Index(body, "With rules of their own"), strings.Index(body, "Other sites"); own < 0 || own > other {
		t.Error("the sites with rules should come before the others")
	}
}

func TestRulesHelpIsByActionAndTheOrderWaitsForASet(t *testing.T) {
	_, ts := serveWeb(t, "")
	_, body := get(t, ts, "/rules")
	for _, want := range []string{
		`data-action="rename">A <code>*</code> matches any text: <code>*_(va)</code> becomes <code>va:*</code>.</span>`, `data-action="drop">A <code>*</code> matches any text.`,
		`data-action="category">Drops every tag of this category. With every category, only the rating is left.`, `data-action="skip">Skips a post that has all these tags.`,
		`<p class="field-hint rl-order" id="rules-order" hidden>The first list with a rule for a tag wins.</p>`,
	} {
		if !strings.Contains(html.UnescapeString(body), want) {
			t.Errorf("the page lacks %q", want)
		}
	}
	for _, gone := range []string{"The first rename or drop that matches a tag wins", "One * stands for any text", "Read in order", "wait for Save", "puts it back", "when meta is dropped"} {
		if strings.Contains(body, gone) {
			t.Errorf("the page still says %q", gone)
		}
	}
}

func TestARenameWithANewNameAndNoTagIsRefusedOnItsRow(t *testing.T) {
	srv, ts := serveWeb(t, "")
	body := refusedSave(t, postForm(t, ts, srv, "/rules", rulesForm(
		[4]string{"drop", "tagme", "", ""},
		[4]string{"rename", "", "orphan", ""},
	)))
	if !strings.Contains(body, "Row 2: rename what to orphan? - nothing was saved.") {
		t.Errorf("the refusal beside Save: %q", truncate(body))
	}
	if strings.Count(body, `<div class="ur bad"`) != 1 || !strings.Contains(body, `<span class="ur-why">not saved: rename what to orphan?</span>`) {
		t.Errorf("the refused row is not marked: %q", truncate(body))
	}
	if strings.Contains(body, "flash-err") {
		t.Error("a refused save should not also speak in the corner")
	}
}

func TestASavedRuleSaysSoBesideSave(t *testing.T) {
	srv, ts := serveWeb(t, "")
	pairMB(t, srv)
	resp := postForm(t, ts, srv, "/rules", rulesForm([4]string{"drop", "tagme", "", ""}))
	resp.Body.Close()
	_, body := get(t, ts, resp.Header.Get("Location"))
	if !strings.Contains(body, `<span class="ur-state ok" id="rules-state" role="status">Saved.</span>`) || strings.Contains(body, "flash-ok") {
		t.Errorf("the line beside Save after a save: %q", truncate(body))
	}
	if strings.Contains(body, "rl-next") || strings.Contains(body, "implications") {
		t.Error("the line about monbooru's tag pages is still there")
	}
}

func TestRulesHandedBackFromARefusedSaveCountAsUnsaved(t *testing.T) {
	srv, ts := serveWeb(t, "")
	if _, body := get(t, ts, "/rules"); !strings.Contains(body, ` hx-swap="outerHTML" hx-disinherit="*" id="rules">`) {
		t.Errorf("the saved rules read as unsaved: %q", truncate(body))
	}
	body := refusedSave(t, postForm(t, ts, srv, "/rules", rulesForm([4]string{"rename", "foo", "", ""})))
	if !strings.Contains(body, `id="rules" data-saved="{&#34;r&#34;:[],&#34;g&#34;:[]}"`) {
		t.Errorf("the rows handed back do not carry the saved rows to compare with: %q", truncate(body))
	}
}

func TestASkipLineOfOnlyExclusionsIsRefusedUnlessStored(t *testing.T) {
	srv, ts := serveWeb(t, "")
	body := refusedSave(t, postForm(t, ts, srv, "/rules", rulesForm([4]string{"skip", "-solo", "", ""})))
	if !strings.Contains(body, "Row 1: a skip rule needs at least one tag the post must have - nothing was saved.") {
		t.Errorf("a new -solo: %q", truncate(body))
	}
	postClosed(t, ts, srv, "/rules", rulesForm([4]string{"skip", "-solo rating:e", "", ""}))
	if got := srv.Conf.Current().Tags.Blacklist; !slices.Equal(got, []string{"-solo rating:e"}) {
		t.Errorf("a line with a tag it needs: %v", got)
	}
	mustUpdate(t, srv, func(c *config.Config) { c.Tags.Blacklist = []string{"-solo"} })
	if _, body := get(t, ts, "/rules"); !strings.Contains(body, `<span class="ur-why ur-warn">skips every post with none of these tags: a skip rule needs at least one tag the post must have</span>`) {
		t.Errorf("a stored -solo has no warning: %q", truncate(body))
	}
	postClosed(t, ts, srv, "/rules", rulesForm([4]string{"skip", "-solo", "", ""}, [4]string{"drop", "tagme", "", ""}))
	if _, ok := srv.Conf.Current().Tags.Rules["tagme"]; !ok {
		t.Error("the save beside a stored -solo was refused")
	}
	if got := srv.Conf.Current().Tags.Blacklist; !slices.Equal(got, []string{"-solo"}) {
		t.Errorf("a stored -solo should save as it was: %v", got)
	}
	if _, hit := srv.mapper.Blacklisted(map[string]any{"category": "danbooru", "id": float64(1), "tags_general": []any{"1girl"}}); !hit {
		t.Error("a stored -solo no longer skips")
	}
}

func TestASkipLineOfAStarAloneIsRefusedUnlessStored(t *testing.T) {
	srv, ts := serveWeb(t, "")
	body := refusedSave(t, postForm(t, ts, srv, "/rules", rulesForm([4]string{"skip", "*", "", ""})))
	if !strings.Contains(body, "Row 1: * matches every post: a * needs some text beside it - nothing was saved.") {
		t.Errorf("a new *: %q", truncate(body))
	}
	postClosed(t, ts, srv, "/rules", rulesForm([4]string{"skip", "artist:*", "", ""}))
	if got := srv.Conf.Current().Tags.Blacklist; !slices.Equal(got, []string{"artist:*"}) {
		t.Errorf("a line that names a category: %v", got)
	}
	mustUpdate(t, srv, func(c *config.Config) { c.Tags.Blacklist = []string{"*"} })
	if _, body := get(t, ts, "/rules"); !strings.Contains(body, `<span class="ur-why ur-warn">* matches every post: a * needs some text beside it</span>`) {
		t.Errorf("a stored * has no warning: %q", truncate(body))
	}
	postClosed(t, ts, srv, "/rules", rulesForm([4]string{"skip", "*", "", ""}, [4]string{"drop", "tagme", "", ""}))
	if got := srv.Conf.Current().Tags.Blacklist; !slices.Equal(got, []string{"*"}) {
		t.Errorf("a stored * should save as it was: %v", got)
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

func TestTryYourRulesAsksForAWholeTag(t *testing.T) {
	srv, ts := serveWeb(t, "")
	postClosed(t, ts, srv, "/rules", rulesForm([4]string{"rename", "meta:*", "general:*", ""}))
	for q, want := range map[string]string{
		"*": "Type a whole tag: a * only works in a rule.", "meta:*": "Type a whole tag: a * only works in a rule.", "blonde*": "Type a whole tag: a * only works in a rule.",
		"": "Paste a post address or type a tag.", "_": "Paste a post address or type a tag.", "artist:": "Paste a post address or type a tag.",
	} {
		body := readBody(t, postForm(t, ts, srv, "/rules/test", url.Values{"q": {q}}))
		if !strings.Contains(body, `<div class="flash flash-warn">`+want+`</div>`) || strings.Contains(body, "is not sent") {
			t.Errorf("%q answered %q", q, body)
		}
	}
}

func TestRulesForCountsASitesSetRulesApartFromYours(t *testing.T) {
	tree := registryTree(t, "", "")
	tree["rules/tg.json"] = &fstest.MapFile{Data: []byte(`{"format": 1, "description": "x", "by": "x", "base": "", "rules": [{"tag": "a", "drop": true, "site": "danbooru"}, {"category": "copyright", "drop": true, "site": "danbooru"}, {"skip": "flag", "site": "danbooru"}]}`)}
	srv, ts := registryServer(t, tree)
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
	for _, want := range []string{"Row 2: rename b to what?", `id="rules-for" value="danbooru"`, `data-canonical-url="/rules?site=danbooru#rules"`} {
		if !strings.Contains(body, want) {
			t.Errorf("in the danbooru view, the page lacks %q: %s", want, truncate(body))
		}
	}
	form.Set("site", "e621")
	body = refusedSave(t, postForm(t, ts, srv, "/rules", form))
	if !strings.Contains(body, "Row 3: rename b to what?") || !strings.Contains(body, `id="rules-for" value=""`) {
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

func TestTheBoxCallsASetsEditedRuleYours(t *testing.T) {
	srv, ts := registryServer(t, registryTree(t, "", ""))
	postClosed(t, ts, srv, "/rules/sets/names/add", url.Values{"from": {"registry"}})
	postClosed(t, ts, srv, "/rules/sets/names/edit", url.Values{"kind": {"rename"}, "key": {"blonde"}, "do": {"rename"}, "rename": {"golden"}})
	box := readBody(t, postForm(t, ts, srv, "/rules/test", url.Values{"q": {"blonde"}}))
	if !strings.Contains(box, `blonde rename to golden <span class="status-dim">(yours)</span>`) {
		t.Errorf("the box does not say the rename is yours: %s", truncate(box))
	}
	if !strings.Contains(box, `<a href="/rules?set=names#set-names" class="set-open" data-set="names" data-kind="rename" data-site="" data-key="blonde">set names</a>`) {
		t.Errorf("the set's name does not open its dialog on the rule: %s", truncate(box))
	}
}

func TestDropEveryCategoryOfASite(t *testing.T) {
	srv, ts := serveWeb(t, "")
	row := [4]string{"category", "*", "", "pixiv"}
	postClosed(t, ts, srv, "/rules", rulesForm(row))
	if got := srv.Conf.Current().FindSite("pixiv"); got == nil || !slices.Equal(got.DropCategories, []string{"*"}) {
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
	if _, body := get(t, ts, "/rules/share?from=yours"); !strings.Contains(body, `disabled><span class="what">drop category *<span class="share-why">`) {
		t.Error("the share offers a rule the registry refuses")
	}
	postClosed(t, ts, srv, "/rules", rulesForm())
	if got := srv.mapper.Map(meta).Tags; !slices.Contains(got, "original") {
		t.Errorf("tags = %v once the rule is gone", got)
	}
}

func groupForm(rows [][5]string, gs ...[3]string) url.Values {
	v := url.Values{}
	for _, r := range rows {
		v.Add("r_action", r[0])
		v.Add("r_match", r[1])
		v.Add("r_target", r[2])
		v.Add("r_site", r[3])
		v.Add("r_orig", "")
		v.Add("r_group", r[4])
	}
	for _, g := range gs {
		v.Add("g_key", g[0])
		v.Add("g_name", g[1])
		v.Add("g_desc", g[2])
	}
	return v
}

func readGroupsFile(t *testing.T, srv *Server) groups.File {
	t.Helper()
	f, _, err := srv.readGroups()
	if err != nil {
		t.Fatal(err)
	}
	return f
}

func TestAGroupNamesItsRulesAndFollowsThemWhenEdited(t *testing.T) {
	srv, ts := serveWeb(t, "")
	pairMB(t, srv)
	resp := postForm(t, ts, srv, "/rules", groupForm([][5]string{
		{"rename", "Reimu", "hakurei_reimu", "", "+1"},
		{"drop", "tagme", "", "gelbooru", "+1"},
		{"skip", "# not mine", "", "", "+1"},
		{"skip", "guro", "", "", ""},
	}, [3]string{"+1", "touhou-names", "Touhou characters"}))
	resp.Body.Close()
	if resp.StatusCode != http.StatusSeeOther {
		t.Fatalf("save answered %d", resp.StatusCode)
	}
	want := groups.File{Groups: []groups.Group{{Name: "touhou-names", Description: "Touhou characters", Rules: []groups.Rule{
		{Kind: "rename", Key: "reimu"}, {Kind: "drop", Site: "gelbooru", Key: "tagme"}, {Kind: "skip", Key: "# not mine"},
	}}}}
	if got := readGroupsFile(t, srv); !reflect.DeepEqual(got, want) {
		t.Fatalf("groups %+v", got)
	}
	in := map[string]string{}
	for _, row := range srv.ruleRows() {
		in[row.Site+"/"+row.Match] = row.Group
	}
	if in["/reimu"] != "touhou-names" || in["gelbooru/tagme"] != "touhou-names" || in["/# not mine"] != "touhou-names" || in["/guro"] != "" {
		t.Fatalf("rows in groups %v", in)
	}

	mustUpdate(t, srv, func(c *config.Config) { c.Tags.Rules = map[string]string{"reimu": ""} })
	if rows := srv.ruleRows(); rows[len(rows)-3].Match != "reimu" || rows[len(rows)-3].Group != "touhou-names" {
		t.Fatalf("a rename turned into a drop by hand leaves its group: %+v", rows)
	}

	_, body := get(t, ts, "/rules")
	for _, want := range []string{
		`<div class="ug" data-group="touhou-names" role="group" aria-label="Group touhou-names">`, `<b class="ug-name" role="heading" aria-level="4">touhou-names</b>`, `aria-label="Edit group touhou-names">[edit]</button>`,
		`<span class="sub ug-desc">Touhou characters</span>`,
		`[+ add rule to <span class="ug-to">touhou-names</span>]`,
		`<b role="heading" aria-level="4">Not in a group</b>`,
	} {
		if !strings.Contains(body, want) {
			t.Errorf("the page lacks %q", want)
		}
	}
}

func TestANewNameWithAStrangeCategoryIsWarnedOnItsRow(t *testing.T) {
	srv, ts := serveWeb(t, "")
	resp := postForm(t, ts, srv, "/rules", rulesForm(
		[4]string{"rename", "touhou_project", "copyrigth:touhou", ""},
		[4]string{"rename", "voice_actor", "va:someone", ""},
		[4]string{"rename", "reimu", "character:hakurei_reimu", ""},
	))
	resp.Body.Close()
	const warn = "copyrigth is not a category in monbooru: sent as a general tag"
	_, body := get(t, ts, "/rules")
	if strings.Count(body, "is not a category in monbooru") != 1 || !strings.Contains(body, `<span class="ur-why ur-warn">`+warn+`</span>`) {
		t.Errorf("only the strange category should be warned: %q", truncate(body))
	}
}

func TestAnUntouchedNewGroupIsLeftOutAndAGroupWithNoNameIsRefusedOnIt(t *testing.T) {
	srv, ts := serveWeb(t, "")
	resp := postForm(t, ts, srv, "/rules", groupForm([][5]string{{"drop", "tagme", "", "", ""}}, [3]string{"+1", "", ""}))
	resp.Body.Close()
	if got := resp.Header.Get("Location"); got != "/rules?saved="+url.QueryEscape(rulesSaved)+"#rules" {
		t.Fatalf("a save with an untouched new group went to %q", got)
	}
	if f, _, _ := srv.readGroups(); len(f.Groups) != 0 {
		t.Errorf("the untouched group was saved: %+v", f.Groups)
	}
	for _, form := range []url.Values{
		groupForm([][5]string{{"drop", "tagme", "", "", "+1"}}, [3]string{"+1", "", ""}),
		groupForm([][5]string{{"drop", "tagme", "", "", ""}}, [3]string{"+1", "", "described"}),
	} {
		body := refusedSave(t, postForm(t, ts, srv, "/rules", form))
		if !strings.Contains(body, "A group needs a name - nothing was saved.") || !strings.Contains(body, `<span class="ur-why">A group needs a name</span>`) {
			t.Errorf("a group with a rule or a description and no name: %q", truncate(body))
		}
		if strings.Contains(body, `<div class="ug-fields" hidden>`) {
			t.Error("the refused group's line should come back open")
		}
	}
}

func TestGroupsAreCheckedAndAnUnreadableFileStopsTheSave(t *testing.T) {
	srv, ts := serveWeb(t, "")
	for _, c := range []struct {
		gs   [][3]string
		want string
	}{
		{[][3]string{{"+1", "Bad Name", ""}}, `Group "Bad Name" is not a name`},
		{[][3]string{{"+1", "con", ""}}, `Group "con" is a Windows device name`},
		{[][3]string{{"+1", "touhou-names", ""}, {"+2", "touhou_names", ""}}, `The groups "touhou-names" and "touhou_names" read as one name`},
	} {
		body := refusedSave(t, postForm(t, ts, srv, "/rules", groupForm([][5]string{{"drop", "tagme", "", "", "+1"}}, c.gs...)))
		if !strings.Contains(body, html.EscapeString(c.want)) {
			t.Errorf("%v: %q", c.gs, truncate(body))
		}
	}
	body := refusedSave(t, postForm(t, ts, srv, "/rules", groupForm([][5]string{
		{"skip", "guro", "", "", "+1"}, {"skip", "guro", "", "", "+1"},
	}, [3]string{"+1", "mine", ""})))
	if !strings.Contains(body, "Row 2: guro is in its group twice") {
		t.Errorf("a line twice in one group: %q", truncate(body))
	}

	if err := os.WriteFile(srv.groupsPath(), []byte("{"), 0o644); err != nil {
		t.Fatal(err)
	}
	body = refusedSave(t, postForm(t, ts, srv, "/rules", rulesForm([4]string{"drop", "tagme", "", ""})))
	if !strings.Contains(body, "Could not read the groups: groups.json") {
		t.Errorf("a broken groups file: %q", truncate(body))
	}
	if _, body := get(t, ts, "/rules"); !strings.Contains(body, "The groups could not be read: groups.json") {
		t.Errorf("the page does not say the groups were not read")
	}
}

func TestTheSameRuleTwiceIsSavedOnce(t *testing.T) {
	srv, ts := serveWeb(t, "")
	resp := postForm(t, ts, srv, "/rules", groupForm([][5]string{
		{"rename", "reimu", "hakurei_reimu", "", "+1"},
		{"rename", "reimu", "hakurei_reimu", "", ""},
		{"category", "meta", "", "gelbooru", ""},
		{"category", "meta", "", "gelbooru", "+1"},
	}, [3]string{"+1", "touhou-names", ""}))
	resp.Body.Close()
	if resp.StatusCode != http.StatusSeeOther {
		t.Fatalf("save answered %d", resp.StatusCode)
	}
	if got := srv.Conf.Current().Tags.Rules; !reflect.DeepEqual(got, map[string]string{"reimu": "hakurei_reimu"}) {
		t.Errorf("rules %v", got)
	}
	want := []groups.Rule{{Kind: "rename", Key: "reimu"}}
	if got := readGroupsFile(t, srv).Groups[0].Rules; !reflect.DeepEqual(got, want) {
		t.Errorf("the group holds %+v", got)
	}
	body := refusedSave(t, postForm(t, ts, srv, "/rules", rulesForm([4]string{"rename", "reimu", "a", ""}, [4]string{"rename", "reimu", "b", ""})))
	if !strings.Contains(body, "Row 2: a rule for reimu is already in row 1") {
		t.Errorf("two renames of one tag: %q", truncate(body))
	}
}

func offForm(off bool, rows [][6]string, gs ...[3]string) url.Values {
	v := url.Values{}
	for _, r := range rows {
		v.Add("r_action", r[0])
		v.Add("r_match", r[1])
		v.Add("r_target", r[2])
		v.Add("r_site", r[3])
		v.Add("r_orig", r[5])
		v.Add("r_group", r[4])
	}
	for _, g := range gs {
		v.Add("g_key", g[0])
		v.Add("g_name", g[1])
		v.Add("g_desc", g[2])
		if off {
			v.Add("g_off", "1")
		} else {
			v.Add("g_off", "")
		}
	}
	return v
}

func TestAGroupTurnedOffKeepsItsRulesOutOfWhatJobsRead(t *testing.T) {
	srv, ts := serveWeb(t, "")
	pairMB(t, srv)
	mustUpdate(t, srv, func(c *config.Config) {
		c.Tags.Rules = map[string]string{"a*b*c": "x"}
		c.Tags.Blacklist = []string{"-solo", "guro"}
	})
	bad := strings.Join([]string{"rename", "", "a*b*c", "x"}, "\x1f")
	rows := [][6]string{
		{"rename", "reimu", "hakurei_reimu", "", "g", ""},
		{"drop", "tagme", "", "gelbooru", "g", ""},
		{"rename", "a*b*c", "x", "", "g", bad},
		{"skip", "-solo", "", "", "g", ""},
		{"skip", "guro", "", "", "", ""},
	}
	key := "g"
	save := func(off bool, rows [][6]string) *http.Response {
		return postForm(t, ts, srv, "/rules", offForm(off, rows, [3]string{key, "gelbooru-cleanup", ""}))
	}
	if resp := save(false, rows); resp.StatusCode != http.StatusSeeOther {
		t.Fatalf("on: %d %q", resp.StatusCode, truncate(readBody(t, resp)))
	}
	key = "gelbooru-cleanup"
	rows[0][4], rows[1][4], rows[2][4], rows[3][4] = key, key, key, key
	for i := 0; i < 2; i++ {
		if resp := save(true, rows); resp.StatusCode != http.StatusSeeOther {
			t.Fatalf("off, save %d: %d %q", i+1, resp.StatusCode, truncate(readBody(t, resp)))
		}
		cfg := srv.Conf.Current()
		if len(cfg.Tags.Rules) != 0 || !reflect.DeepEqual(cfg.Tags.Blacklist, []string{"guro"}) || len(srv.mapper.SiteTagRules("gelbooru")) != 0 {
			t.Fatalf("an off group's rules are still read: %v %v %v", cfg.Tags.Rules, cfg.Tags.Blacklist, srv.mapper.SiteTagRules("gelbooru"))
		}
		want := []groups.Rule{
			{Kind: "rename", Key: "reimu", Target: "hakurei_reimu"}, {Kind: "drop", Site: "gelbooru", Key: "tagme"},
			{Kind: "rename", Key: "a*b*c", Target: "x"}, {Kind: "skip", Key: "-solo"},
		}
		if g := readGroupsFile(t, srv).Groups[0]; !g.Off || !reflect.DeepEqual(g.Rules, want) {
			t.Fatalf("the group keeps %+v", g)
		}
	}
	off := map[string]ruleRow{}
	for _, row := range srv.ruleRows() {
		if row.Off {
			off[row.Match] = row
		}
	}
	if len(off) != 4 || off["a*b*c"].NotUsed == "" || off["-solo"].Warn == "" || off["tagme"].Site != "gelbooru" {
		t.Errorf("the off rows read back as %+v", off)
	}
	_, body := get(t, ts, "/rules")
	for _, want := range []string{`<div class="ug ug-off" data-group="gelbooru-cleanup" role="group" aria-label="Group gelbooru-cleanup">`, `aria-pressed="false" aria-label="Apply group gelbooru-cleanup" title="Switch this group on. Applies when you save.">off</button>`, `<input type="hidden" name="g_off" value="1">`} {
		if !strings.Contains(body, want) {
			t.Errorf("the page lacks %q", want)
		}
	}

	if resp := save(false, rows); resp.StatusCode != http.StatusSeeOther {
		t.Fatalf("back on: %d %q", resp.StatusCode, truncate(readBody(t, resp)))
	}
	cfg := srv.Conf.Current()
	if !reflect.DeepEqual(cfg.Tags.Rules, map[string]string{"reimu": "hakurei_reimu", "a*b*c": "x"}) || !reflect.DeepEqual(cfg.Tags.Blacklist, []string{"-solo", "guro"}) || srv.mapper.SiteTagRules("gelbooru")["tagme"] != "" || len(srv.mapper.SiteTagRules("gelbooru")) != 1 {
		t.Errorf("back on: %v %v %v", cfg.Tags.Rules, cfg.Tags.Blacklist, srv.mapper.SiteTagRules("gelbooru"))
	}
	if g := readGroupsFile(t, srv).Groups[0]; g.Off || g.Rules[0].Target != "" {
		t.Errorf("an on group names its rules only: %+v", g)
	}
}

func TestTurningAGroupOnStopsOnARuleOfYoursForTheSameTag(t *testing.T) {
	srv, ts := serveWeb(t, "")
	postClosed(t, ts, srv, "/rules", offForm(true, [][6]string{{"rename", "reimu", "hakurei_reimu", "", "g", ""}}, [3]string{"g", "touhou-names", ""}))
	live := [6]string{"drop", "reimu", "", "", "", ""}
	grouped := [6]string{"rename", "reimu", "hakurei_reimu", "", "touhou-names", ""}
	postClosed(t, ts, srv, "/rules", offForm(true, [][6]string{live, grouped}, [3]string{"touhou-names", "touhou-names", ""}))
	if got := srv.Conf.Current().Tags.Rules; !reflect.DeepEqual(got, map[string]string{"reimu": ""}) {
		t.Fatalf("a live rule beside the off group: %v", got)
	}
	body := refusedSave(t, postForm(t, ts, srv, "/rules", offForm(false, [][6]string{live, grouped}, [3]string{"touhou-names", "touhou-names", ""})))
	if !strings.Contains(body, "Group touhou-names: a rule for reimu is already in your rules, row 1 - nothing was saved.") {
		t.Errorf("turning on over a drop of the same tag: %q", truncate(body))
	}
	body = refusedSave(t, postForm(t, ts, srv, "/rules", offForm(false, [][6]string{grouped, live}, [3]string{"touhou-names", "touhou-names", ""})))
	if !strings.Contains(body, "Group touhou-names: a rule for reimu is already in your rules, row 2 - nothing was saved.") {
		t.Errorf("turning on a group listed first: %q", truncate(body))
	}
	body = refusedSave(t, postForm(t, ts, srv, "/rules", offForm(true, [][6]string{live, grouped, {"rename", "reimu", "x", "", "", ""}}, [3]string{"touhou-names", "touhou-names", ""})))
	if !strings.Contains(body, "Row 3: a rule for reimu is already in row 1 - nothing was saved.") {
		t.Errorf("a row added over a rule of yours: %q", truncate(body))
	}
	if !readGroupsFile(t, srv).Groups[0].Off {
		t.Error("a refused turn-on turned the group on")
	}
	live = [6]string{"rename", "reimu", "hakurei_reimu", "", "", ""}
	postClosed(t, ts, srv, "/rules", offForm(false, [][6]string{live, grouped}, [3]string{"touhou-names", "touhou-names", ""}))
	if got := srv.Conf.Current().Tags.Rules; !reflect.DeepEqual(got, map[string]string{"reimu": "hakurei_reimu"}) {
		t.Errorf("the same rule live and in the group: %v", got)
	}
}

func TestThePTRsViewLeavesOutTheSkipsForAllSites(t *testing.T) {
	srv, ts := serveWeb(t, "")
	form := rulesForm([4]string{"skip", "gore", "", ""}, [4]string{"rename", "a*b*c", "x", ""})
	form.Set("site", "ptr")
	if body := refusedSave(t, postForm(t, ts, srv, "/rules", form)); !strings.Contains(body, "Row 1: tag rule &#34;a*b*c&#34; has more than one *") {
		t.Errorf("the PTR's view numbers a skip for all sites: %q", truncate(body))
	}
	form.Set("site", "danbooru")
	if body := refusedSave(t, postForm(t, ts, srv, "/rules", form)); !strings.Contains(body, "Row 2: tag rule &#34;a*b*c&#34; has more than one *") {
		t.Errorf("another site's view: %q", truncate(body))
	}
}

func TestAnUnknownSetOnRulesSaysSo(t *testing.T) {
	_, ts := serveWeb(t, "")
	_, body := get(t, ts, "/rules?set=nope")
	if !strings.Contains(body, "No set named nope is added.") || strings.Contains(body, `data-open="nope"`) {
		t.Errorf("an unknown set: %q", truncate(body))
	}
}

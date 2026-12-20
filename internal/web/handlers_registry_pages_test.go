package web

import (
	"net/http"
	"net/url"
	"slices"
	"strings"
	"testing"
	"testing/fstest"
	"time"

	"github.com/monbooru/monloader/internal/config"
)

func location(t *testing.T, resp *http.Response) string {
	t.Helper()
	resp.Body.Close()
	loc, _ := url.QueryUnescape(resp.Header.Get("Location"))
	return loc
}

func TestTheRegistryOptionsTakeOnlyAnHTTPSAddress(t *testing.T) {
	srv, ts := registryServer(t, registryTree(t, "", ""))
	if loc := location(t, postForm(t, ts, srv, "/registry/options", url.Values{"web_url": {"http://example.org/reg"}, "view": {"rules"}})); !strings.Contains(loc, "an https address") || !strings.HasPrefix(loc, "/registry?view=rules") {
		t.Errorf("a plain address: %s", loc)
	}
	loc := location(t, postForm(t, ts, srv, "/registry/options", url.Values{"web_url": {"https://example.org/reg"}, "install": {"1"}, "check_on_open": {"1"}, "hf_token": {" hf_x "}}))
	c := srv.cfg.Current().Registry
	if !strings.Contains(loc, "Options saved") || c.WebURL != "https://example.org/reg" || !c.Install || !c.CheckOnOpen || c.HFToken != "hf_x" {
		t.Errorf("saved: %s, %+v", loc, c)
	}
	postClosed(t, ts, srv, "/registry/options", url.Values{"web_url": {""}})
	if c := srv.cfg.Current().Registry; c.HFToken != "hf_x" || c.Install || c.WebURL != "" {
		t.Errorf("a blank token field keeps the token, the switches follow the form: %+v", c)
	}
	postClosed(t, ts, srv, "/registry/options", url.Values{"clear_hf_token": {"1"}})
	if srv.cfg.Current().Registry.HFToken != "" {
		t.Error("the token is not cleared")
	}
}

func TestARefreshEndsWithAReloadOfTheTab(t *testing.T) {
	srv, ts := registryServer(t, registryTree(t, "", ""))
	if loc := location(t, postForm(t, ts, srv, "/registry/refresh", url.Values{"view": {"sites"}})); loc != "/registry?view=sites" {
		t.Errorf("refresh goes back to %q", loc)
	}
	deadline := time.Now().Add(10 * time.Second)
	for srv.reg.View().Refreshing && time.Now().Before(deadline) {
		time.Sleep(20 * time.Millisecond)
	}
	resp, err := http.Get(ts.URL + "/internal/registry-refresh")
	if err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()
	if resp.Header.Get("HX-Refresh") != "true" {
		t.Error("the poll does not reload the tab once the refresh ended")
	}
	resp, err = http.Get(ts.URL + "/internal/registry-status")
	if err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()
	if resp.Header.Get("HX-Refresh") != "true" {
		t.Error("the job poll does not reload the tab with no job")
	}
	if resp := postForm(t, ts, srv, "/registry/jobs/41/cancel", url.Values{}); resp.StatusCode != http.StatusNotFound {
		t.Errorf("cancelling no job: %d", resp.StatusCode)
	}
}

func TestASetsDialogSaysHowEachRuleIsUsed(t *testing.T) {
	srv, ts := registryServer(t, registryTree(t, "", ""))
	srv.reg.Reread()
	if code, _ := get(t, ts, "/rules/sets/names"); code != http.StatusNotFound {
		t.Errorf("a set not added: %d", code)
	}
	postClosed(t, ts, srv, "/rules/sets/names/add", url.Values{"from": {"registry"}})
	postClosed(t, ts, srv, "/rules/sets/names/edit", url.Values{"kind": {"rename"}, "key": {"blonde"}, "do": {"rename"}, "rename": {"yellow_hair"}})
	postClosed(t, ts, srv, "/rules/sets/names/edit", url.Values{"kind": {"drop"}, "key": {"gone"}, "do": {"off"}})
	code, body := get(t, ts, "/rules/sets/names")
	if code != http.StatusOK {
		t.Fatalf("dialog: %d", code)
	}
	for _, want := range []string{"Names as danbooru spells them", "someone", "yellow_hair", "off by you"} {
		if !strings.Contains(body, want) {
			t.Errorf("the dialog lacks %q", want)
		}
	}
	_, body = get(t, ts, "/rules/share?set=names")
	if !strings.Contains(body, "yellow_hair") || strings.Contains(body, "blonde_hair") {
		t.Error("sharing a set offers its rules with your edits")
	}
	if code, _ := get(t, ts, "/rules/share?set=other"); code != http.StatusNotFound {
		t.Errorf("sharing a set not added: %d", code)
	}
}

func TestSharingYourRulesTicksAllButSkips(t *testing.T) {
	srv, ts := registryServer(t, registryTree(t, "", ""))
	postClosed(t, ts, srv, "/rules", url.Values{
		"r_match": {"blonde", "gore"}, "r_action": {"rename", "skip"}, "r_target": {"blonde_hair", ""},
		"r_site": {"", ""}, "r_orig": {"", ""},
	})
	rules := srv.yourSetRules()
	if len(rules) != 2 {
		t.Fatalf("your rules as a set's: %+v", rules)
	}
	for _, r := range rules {
		if r.Checked == (r.Skip != "") {
			t.Errorf("%+v: a skip starts unticked, the rest ticked", r)
		}
	}
	code, body := get(t, ts, "/rules/share")
	if code != http.StatusOK || !strings.Contains(body, "blonde_hair") {
		t.Errorf("share page: %d", code)
	}
}

func TestADefaultSetOfferIsPutAway(t *testing.T) {
	srv, ts := registryServer(t, registryTree(t, "", ""))
	if loc := location(t, postForm(t, ts, srv, "/rules/defaults/names/dismiss", url.Values{})); loc != "/rules" {
		t.Errorf("dismiss goes to %q", loc)
	}
	postClosed(t, ts, srv, "/rules/defaults/names/dismiss", url.Values{})
	if got := srv.cfg.Current().Registry.DismissedDefaults; !slices.Equal(got, []string{"names"}) {
		t.Errorf("dismissed: %v", got)
	}
	if resp := postForm(t, ts, srv, "/rules/defaults/Bad%20Name/dismiss", url.Values{}); resp.StatusCode != http.StatusNotFound {
		t.Errorf("a bad name: %d", resp.StatusCode)
	}
}

func TestAFieldGoesBackToTheShippedValue(t *testing.T) {
	srv, ts := registryServer(t, registryTree(t, "", ""))
	shipped, ok := srv.mapper.BuiltinProfile("safebooru")
	if !ok {
		t.Fatal("no safebooru")
	}
	mine := shipped
	mine.Example = "https://safebooru.org/index.php?page=post&s=view&id=1"
	if err := srv.mapper.SaveUserProfile("safebooru", mine); err != nil {
		t.Fatal(err)
	}
	if loc := location(t, postForm(t, ts, srv, "/sites/safebooru/use/example", url.Values{})); loc != "/sites?site=safebooru&update=1" {
		t.Errorf("goes to %q", loc)
	}
	if p, _ := srv.mapper.Lookup("safebooru"); p.Example != shipped.Example {
		t.Errorf("example is %q, want the shipped %q", p.Example, shipped.Example)
	}
	if resp := postForm(t, ts, srv, "/sites/safebooru/use/nofield", url.Values{}); resp.StatusCode != http.StatusNotFound {
		t.Errorf("a field that is not one: %d", resp.StatusCode)
	}
}

func TestOnlyTheSitesViewHasNoAuthorColumn(t *testing.T) {
	srv, ts := registryServer(t, registryTree(t, "", ""))
	srv.reg.Reread()
	for view, want := range map[string]bool{"sites": false, "rules": true, "apps": true} {
		if _, body := get(t, ts, "/registry?view="+view); strings.Contains(body, `<th class="c-by">By</th>`) != want {
			t.Errorf("%s view: a By column is %v, want %v", view, !want, want)
		}
	}
	_, body := get(t, ts, "/sites/safebooru/dialog")
	if !strings.Contains(body, `name="share_description"`) || strings.Contains(body, `name="share_by"`) {
		t.Error("sharing a site still asks for a by")
	}
}

func TestASetsTaggerRuleShowsItsTaggerAndTurnsOff(t *testing.T) {
	tree := registryTree(t, "", "")
	tree["rules/tg.json"] = &fstest.MapFile{Data: []byte(`{"format": 1, "description": "Tagger names", "by": "someone", "base": "", "rules": [{"tagger": "wd-swinv2", "label": "monochrome", "category": "medium"}]}`)}
	srv, ts := registryServer(t, tree)
	srv.reg.Reread()
	postClosed(t, ts, srv, "/rules/sets/tg/add", url.Values{"from": {"registry"}})
	if got := srv.mapper.SetTaggerRules(); len(got) != 1 || got[0].Label != "monochrome" {
		t.Fatalf("after add: %+v", got)
	}
	_, body := get(t, ts, "/rules/sets/tg")
	for _, want := range []string{"label monochrome to medium", "tagger wd-swinv2", `name="site" value="wd-swinv2"`} {
		if !strings.Contains(body, want) {
			t.Errorf("the dialog lacks %q", want)
		}
	}
	postClosed(t, ts, srv, "/rules/sets/tg/edit", url.Values{"kind": {"tagger"}, "site": {"wd-swinv2"}, "key": {"monochrome"}, "do": {"off"}})
	if got := srv.mapper.SetTaggerRules(); len(got) != 0 {
		t.Errorf("a rule turned off is still sent: %+v", got)
	}
	if _, body := get(t, ts, "/rules/sets/tg"); !strings.Contains(body, "off by you") {
		t.Error("the dialog does not say the rule is off")
	}
}

func TestTheSharePageSaysWhereEachRuleApplies(t *testing.T) {
	tree := registryTree(t, "", "")
	tree["rules/tg.json"] = &fstest.MapFile{Data: []byte(`{"format": 1, "description": "Tagger names", "by": "someone", "base": "", "rules": [{"tag": "tagme", "drop": true}, {"tag": "x", "drop": true, "site": "danbooru"}, {"tagger": "wd-swinv2", "label": "english_text", "category": "meta"}]}`)}
	srv, ts := registryServer(t, tree)
	srv.reg.Reread()
	_, body := get(t, ts, "/rules/share")
	if !strings.Contains(body, `<p class="share-empty">You have no rule to share yet. <a href="/rules">Back to Rules</a></p>`) || strings.Contains(body, "Build the file") {
		t.Errorf("with no rule, only a line and a link: %q", truncate(body))
	}
	postClosed(t, ts, srv, "/rules/sets/tg/add", url.Values{"from": {"registry"}})
	_, body = get(t, ts, "/rules/share?set=tg")
	for _, want := range []string{
		`<h2 class="share-title">Share set tg</h2>`,
		`<span class="what">drop tagme</span><span class="where">all sites</span>`,
		`<span class="what">drop x</span><span class="where">danbooru</span>`,
		`<span class="what">label english_text to meta</span><span class="where">tagger wd-swinv2</span>`,
		`<span class="share-ticked">3</span> of 3 ticked</span>`,
	} {
		if !strings.Contains(body, want) {
			t.Errorf("the share page lacks %q", want)
		}
	}
	postClosed(t, ts, srv, "/rules", rulesForm([4]string{"drop", "a", "", ""}, [4]string{"skip", "gore", "", ""}))
	_, body = get(t, ts, "/rules/share")
	if !strings.Contains(body, `<h2 class="share-title">Share your rules</h2>`) || !strings.Contains(body, `<span class="share-ticked">1</span> of 2 ticked · skip rules start unticked`) {
		t.Errorf("your rules: %q", truncate(body))
	}
}

func TestASetsTaggerRuleSaysItAppliesInMonbooru(t *testing.T) {
	tree := registryTree(t, "", "")
	tree["rules/tg.json"] = &fstest.MapFile{Data: []byte(`{"format": 1, "description": "Tagger names", "by": "someone", "base": "", "rules": [{"tag": "tagme", "drop": true}, {"tagger": "wd-swinv2", "label": "english_text", "category": "meta"}]}`)}
	srv, ts := registryServer(t, tree)
	srv.reg.Reread()
	postClosed(t, ts, srv, "/rules/sets/tg/add", url.Values{"from": {"registry"}})
	_, body := get(t, ts, "/rules/sets/tg")
	for _, want := range []string{"Tagger rules are sent to monbooru, which applies them when it tags unless a mapping of yours there names the label.", "not sent: monbooru is not paired", `<span class="o-created">used</span>`} {
		if !strings.Contains(body, want) {
			t.Errorf("unpaired, the dialog lacks %q", want)
		}
	}
	box := func() string {
		return readBody(t, postForm(t, ts, srv, "/rules/test", url.Values{"q": {"english_text"}}))
	}
	if body := box(); !strings.Contains(body, "<td>label english_text to meta</td><td>tagger wd-swinv2, set tg</td>") || !strings.Contains(body, "not sent: monbooru is not paired") {
		t.Errorf("the box lacks the set's tagger rule: %q", truncate(body))
	}

	pairMB(t, srv)
	mustUpdate(t, srv, func(c *config.Config) { c.Monbooru.WebURL = "http://booru.example/" })
	link := `<a href="http://booru.example/settings?tagger=wd-swinv2&amp;panel=mappings&amp;q=english_text" target="_blank" rel="noopener" class="tagger-now">sent to monbooru ↗</a>`
	if _, body := get(t, ts, "/rules/sets/tg"); !strings.Contains(body, link) {
		t.Errorf("paired, the dialog lacks the link: %q", truncate(body))
	}
	if body := box(); !strings.Contains(body, link) {
		t.Errorf("paired, the box lacks the link: %q", truncate(body))
	}
	mustUpdate(t, srv, func(c *config.Config) { c.Monbooru.WebURL = "" })
	if _, body := get(t, ts, "/rules/sets/tg"); !strings.Contains(body, `<span class="o-created">sent to monbooru</span>`) {
		t.Error("paired with no known address, the rule should still say where it applies")
	}
	postClosed(t, ts, srv, "/rules/sets/names/add", url.Values{"from": {"registry"}})
	if _, body := get(t, ts, "/rules/sets/names"); strings.Contains(body, "Tagger rules apply") {
		t.Error("a set with no tagger rule has no word on monbooru")
	}
}

func TestTheShareNameIsCheckedInTheBrowserAndTheCheckReadsWithoutAPath(t *testing.T) {
	srv, ts := registryServer(t, registryTree(t, "", ""))
	srv.reg.Reread()
	postClosed(t, ts, srv, "/rules", rulesForm([4]string{"drop", "tagme", "", ""}))
	if _, body := get(t, ts, "/rules/share"); !strings.Contains(body, `pattern="[a-z0-9]([a-z0-9._\-]{0,38}[a-z0-9_\-])?"`) {
		t.Errorf("the name's pattern breaks under the v flag: %q", truncate(body))
	}
	body := readBody(t, postForm(t, ts, srv, "/rules/share", url.Values{"name": {"Bad Name"}, "description": {"x"}, "by": {"me"}, "rule": {"0"}}))
	if !strings.Contains(body, "<li>&#34;Bad Name&#34; is not a name") || strings.Contains(body, ".json:") {
		t.Errorf("the check names the file: %q", truncate(body))
	}
}

func TestASetWithNoRuleTickedIsNotReadyToShare(t *testing.T) {
	srv, ts := registryServer(t, registryTree(t, "", ""))
	srv.reg.Reread()
	postClosed(t, ts, srv, "/rules", rulesForm([4]string{"drop", "tagme", "", ""}))
	body := readBody(t, postForm(t, ts, srv, "/rules/share", url.Values{"name": {"empty"}, "description": {"x"}, "by": {"me"}}))
	if !strings.Contains(body, "Not ready to share:<ul><li>tick at least one rule</li>") || strings.Contains(body, "Ready to share.") || strings.Contains(body, "share-propose") {
		t.Errorf("an empty set: %q", truncate(body))
	}
}

func TestSharingASetFillsItsNameOnlyForItsAuthor(t *testing.T) {
	srv, ts := registryServer(t, registryTree(t, "", ""))
	srv.reg.Reread()
	postClosed(t, ts, srv, "/rules/sets/names/add", url.Values{"from": {"registry"}})
	nameField := func() string {
		_, body := get(t, ts, "/rules/share?set=names")
		i := strings.Index(body, `id="share-name"`)
		if i < 0 {
			t.Fatalf("no name field: %q", truncate(body))
		}
		return body[i : i+strings.Index(body[i:], ">")]
	}
	if got := nameField(); !strings.Contains(got, `value=""`) || !strings.Contains(got, "placeholder=") {
		t.Errorf("someone else's set: %s", got)
	}
	mustUpdate(t, srv, func(c *config.Config) { c.Registry.Credit = "someone" })
	if got := nameField(); !strings.Contains(got, `value="names"`) {
		t.Errorf("your own set: %s", got)
	}
}

func TestASetsDialogOffersDropOnlyWhenItChangesTheRule(t *testing.T) {
	srv, ts := registryServer(t, registryTree(t, "", ""))
	srv.reg.Reread()
	postClosed(t, ts, srv, "/rules/sets/names/add", url.Values{"from": {"registry"}})
	offersDrop := func(key string) bool {
		_, body := get(t, ts, "/rules/sets/names")
		for _, row := range strings.Split(body, "<tr")[1:] {
			if strings.Contains(row, `name="key" value="`+key+`"`) {
				return strings.Contains(row, `name="do" value="drop"`)
			}
		}
		t.Fatalf("no row for %s", key)
		return false
	}
	if !offersDrop("blonde") || offersDrop("gone") {
		t.Error("drop is offered on the rule that drops, or not on the rename")
	}
	edit := func(kind, key, do, rename string) {
		postClosed(t, ts, srv, "/rules/sets/names/edit", url.Values{"kind": {kind}, "key": {key}, "do": {do}, "rename": {rename}})
	}
	edit("rename", "blonde", "drop", "")
	edit("drop", "gone", "rename", "went")
	if offersDrop("blonde") || !offersDrop("gone") {
		t.Error("after the edits, drop follows what the rule does now")
	}
	edit("drop", "gone", "drop", "went")
	if edits := srv.cfg.Current().RuleSets[0].Edits; len(edits) != 1 || edits[0].Key != "blonde" {
		t.Errorf("dropping a rule that drops is the registry's rule again: %+v", edits)
	}
}

func TestTheRegistrySearchHasALineForNoMatch(t *testing.T) {
	srv, ts := registryServer(t, registryTree(t, "", ""))
	srv.reg.Reread()
	for _, view := range []string{"rules", "sites", "apps"} {
		if _, body := get(t, ts, "/registry?view="+view); !strings.Contains(body, `<p class="field-hint reg-none" hidden>Nothing matches.</p>`) {
			t.Errorf("the %s view has no line for a search that matches nothing", view)
		}
	}
}

func TestASetsRenameIsNormalizedAsYourRulesAre(t *testing.T) {
	srv, ts := registryServer(t, registryTree(t, "", ""))
	srv.reg.Reread()
	postClosed(t, ts, srv, "/rules/sets/names/add", url.Values{"from": {"registry"}})
	postClosed(t, ts, srv, "/rules/sets/names/edit", url.Values{"kind": {"rename"}, "key": {"blonde"}, "do": {"rename"}, "rename": {"  Yellow Hair "}})
	if edits := srv.cfg.Current().RuleSets[0].Edits; len(edits) != 1 || edits[0].Rename != "yellow_hair" {
		t.Errorf("edits = %+v", edits)
	}
	resp := postForm(t, ts, srv, "/rules/sets/names/edit", url.Values{"kind": {"rename"}, "key": {"blonde"}, "do": {"rename"}, "rename": {"   "}})
	resp.Body.Close()
	if edits := srv.cfg.Current().RuleSets[0].Edits; len(edits) != 1 || edits[0].Rename != "yellow_hair" {
		t.Errorf("an empty rename changed the edit: %+v", edits)
	}
}

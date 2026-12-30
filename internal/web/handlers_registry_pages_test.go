package web

import (
	"html"
	"net/http"
	"net/url"
	"regexp"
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
	loc := location(t, postForm(t, ts, srv, "/registry/options", url.Values{"web_url": {"https://example.org/reg"}, "install": {"1"}, "check_on_open": {"1"}, "check_daily": {"1"}, "hf_token": {" hf_x "}}))
	c := srv.Conf.Current().Registry
	if !strings.Contains(loc, "Options saved") || c.WebURL != "https://example.org/reg" || !c.Install || !c.CheckOnOpen || !c.CheckDaily || c.HFToken != "hf_x" {
		t.Errorf("saved: %s, %+v", loc, c)
	}
	postClosed(t, ts, srv, "/registry/options", url.Values{"web_url": {""}})
	if c := srv.Conf.Current().Registry; c.HFToken != "hf_x" || c.Install || c.CheckDaily || c.WebURL != "" {
		t.Errorf("a blank token field keeps the token, the switches follow the form: %+v", c)
	}
	postClosed(t, ts, srv, "/registry/options", url.Values{"clear_hf_token": {"1"}})
	if srv.Conf.Current().Registry.HFToken != "" {
		t.Error("the token is not cleared")
	}
}

func TestARefreshEndsWithTheTabDrawnAgain(t *testing.T) {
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
	if resp.Header.Get("HX-Trigger") != "registry-changed" {
		t.Error("the poll does not have the tab drawn again once the refresh ended")
	}
	resp, err = http.Get(ts.URL + "/internal/registry-status")
	if err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()
	if resp.Header.Get("HX-Trigger") != "registry-changed" {
		t.Error("the job poll does not have the tab drawn again with no job")
	}
	if resp := postForm(t, ts, srv, "/registry/jobs/41/cancel", url.Values{}); resp.StatusCode != http.StatusNotFound {
		t.Errorf("cancelling no job: %d", resp.StatusCode)
	}
}

func setRuleLine(body, key string) string {
	i := strings.Index(body, `<td title="`+key+`">`)
	if i < 0 {
		return ""
	}
	row := body[i : i+strings.Index(body[i:], "</tr>")]
	return strings.Join(strings.Fields(html.UnescapeString(regexp.MustCompile(`<[^>]*>`).ReplaceAllString(row, " "))), " ")
}

func TestASetsDialogSaysHowEachRuleIsUsed(t *testing.T) {
	srv, ts := registryServer(t, registryTree(t, "", ""))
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
	if !strings.Contains(body, "Names as danbooru spells them · by someone") {
		t.Error("the dialog lacks the set's description")
	}
	for _, want := range []string{
		`<span id="set-dialog-title">Set <strong>names</strong></span>`,
		`<span class="set-count" data-n="3">3 rules</span>`,
		`<tr data-kind="rename" data-site="" data-key="blonde">`,
		`<tr class="lk-off" data-kind="drop" data-site="" data-key="gone">`,
		`aria-label="Rule blonde" aria-pressed="true" title="Switch this rule off now.">on</button>`,
		`aria-label="Rule gone" aria-pressed="false" title="Switch this rule on now.">off</button>`,
	} {
		if !strings.Contains(body, want) {
			t.Errorf("the dialog lacks %q", want)
		}
	}
	for key, want := range map[string]string{
		"blonde": "blonde rename to yellow_hair yours all sites Edit on",
		"gone":   "gone drop tag all sites Edit off",
		"gore":   "gore skip post all sites on",
	} {
		if got := setRuleLine(body, key); got != want {
			t.Errorf("%s reads %q, want %q", key, got, want)
		}
	}
	postClosed(t, ts, srv, "/rules", rulesForm([4]string{"rename", "blonde", "fair_hair", ""}))
	if _, body = get(t, ts, "/rules/sets/names"); !strings.Contains(body, `<td title="blonde">blonde<div class="set-why">not used: `) {
		t.Errorf("a rule above it is not said under the tag: %s", body)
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
	if got := srv.Conf.Current().Registry.DismissedDefaults; !slices.Equal(got, []string{"names"}) {
		t.Errorf("dismissed: %v", got)
	}
	if resp := postForm(t, ts, srv, "/rules/defaults/Bad%20Name/dismiss", url.Values{}); resp.StatusCode != http.StatusNotFound {
		t.Errorf("a bad name: %d", resp.StatusCode)
	}
}

func TestAFieldGoesBackToTheShippedValue(t *testing.T) {
	srv, ts := registryServer(t, registryTree(t, "", ""))
	shipped, ok := srv.mapper.RegistryProfile("safebooru")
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
	_, ts := registryServer(t, registryTree(t, "", ""))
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

func TestASetsLineSaysWhenItIsOff(t *testing.T) {
	srv, ts := registryServer(t, registryTree(t, "", ""))
	postClosed(t, ts, srv, "/rules/sets/names/add", url.Values{"from": {"registry"}})
	_, body := get(t, ts, "/rules")
	for _, want := range []string{
		`<b role="heading" aria-level="3"><a href="/rules?set=names" class="set-open" data-set="names">set names</a></b>`,
		`aria-label="Set names" aria-pressed="true" title="Switch this set off now.">on</button>`,
		`<p class="field-hint rl-order" id="rules-order">The first list with a rule for a tag wins.</p>`,
	} {
		if !strings.Contains(body, want) {
			t.Errorf("a set that is on lacks %q", want)
		}
	}
	if strings.Contains(body, "off: not applied") {
		t.Error("a set that is on says it is off")
	}
	postClosed(t, ts, srv, "/rules/sets/names/off", url.Values{})
	_, body = get(t, ts, "/rules")
	for _, want := range []string{
		`<span class="sub">off: not applied</span>`,
		`aria-label="Set names" aria-pressed="false" title="Switch this set on now.">off</button>`,
	} {
		if !strings.Contains(body, want) {
			t.Errorf("a set that is off lacks %q", want)
		}
	}
}

func TestASetsTaggerRuleShowsItsTaggerAndTurnsOff(t *testing.T) {
	tree := registryTree(t, "", "")
	tree["rules/tg.json"] = &fstest.MapFile{Data: []byte(`{"format": 1, "description": "Tagger names", "by": "someone", "base": "", "rules": [{"tagger": "wd-swinv2", "label": "monochrome", "category": "medium"}]}`)}
	srv, ts := registryServer(t, tree)
	postClosed(t, ts, srv, "/rules/sets/tg/add", url.Values{"from": {"registry"}})
	if got := srv.mapper.SetTaggerRules(); len(got) != 1 || got[0].Label != "monochrome" {
		t.Fatalf("after add: %+v", got)
	}
	_, body := get(t, ts, "/rules/sets/tg")
	if got := setRuleLine(body, "monochrome"); got != "monochrome rename to medium:monochrome wd-swinv2 on" || !strings.Contains(body, `name="site" value="wd-swinv2"`) {
		t.Errorf("the rule reads %q", got)
	}
	postClosed(t, ts, srv, "/rules/sets/tg/edit", url.Values{"kind": {"tagger"}, "site": {"wd-swinv2"}, "key": {"monochrome"}, "do": {"off"}})
	if got := srv.mapper.SetTaggerRules(); len(got) != 0 {
		t.Errorf("a rule turned off is still sent: %+v", got)
	}
	if _, body := get(t, ts, "/rules/sets/tg"); !strings.HasSuffix(setRuleLine(body, "monochrome"), "wd-swinv2 off") {
		t.Error("the dialog does not say the rule is off")
	}
}

func TestTheSharePageSaysWhereEachRuleApplies(t *testing.T) {
	tree := registryTree(t, "", "")
	tree["rules/tg.json"] = &fstest.MapFile{Data: []byte(`{"format": 1, "description": "Tagger names", "by": "someone", "base": "", "rules": [{"tag": "tagme", "drop": true}, {"tag": "x", "drop": true, "site": "danbooru"}, {"tagger": "wd-swinv2", "label": "english_text", "category": "meta"}]}`)}
	srv, ts := registryServer(t, tree)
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
	postClosed(t, ts, srv, "/rules/sets/tg/add", url.Values{"from": {"registry"}})
	_, body := get(t, ts, "/rules/sets/tg")
	if !strings.Contains(body, `<h4>Tagger rules, used by monbooru · <span class="o-warn">not sent: monbooru is not paired</span></h4>`) {
		t.Errorf("unpaired: %s", body)
	}
	box := func() string {
		return readBody(t, postForm(t, ts, srv, "/rules/test", url.Values{"q": {"english_text"}}))
	}
	if body := box(); !strings.Contains(body, "<td>label english_text to meta</td><td>tagger wd-swinv2, set tg</td>") || !strings.Contains(body, "not sent: monbooru is not paired") {
		t.Errorf("the box lacks the set's tagger rule: %q", truncate(body))
	}
	if body := box(); !strings.Contains(body, "No site rule names english_text.") {
		t.Errorf("the box says no rule names a label it lists tagger rules for: %q", truncate(body))
	}
	if body := readBody(t, postForm(t, ts, srv, "/rules/test", url.Values{"q": {"solo"}})); !strings.Contains(body, "No rule names solo.") {
		t.Errorf("with no tagger rule either: %q", truncate(body))
	}

	pairMB(t, srv)
	mustUpdate(t, srv, func(c *config.Config) { c.Monbooru.WebURL = "http://booru.example/" })
	link := `<a href="http://booru.example/settings?tagger=wd-swinv2&amp;panel=mappings&amp;q=english_text" target="_blank" rel="noopener" class="tagger-now">sent to monbooru ↗</a>`
	if _, body := get(t, ts, "/rules/sets/tg"); !strings.Contains(body, "<h4>Tagger rules, used by monbooru</h4>") ||
		!strings.Contains(body, `<a href="http://booru.example/settings?tagger=wd-swinv2&amp;panel=mappings&amp;q=english_text" target="_blank" rel="noopener">english_text ↗</a>`) {
		t.Errorf("paired, the dialog lacks the link: %s", body)
	}
	if body := box(); !strings.Contains(body, link) {
		t.Errorf("paired, the box lacks the link: %q", truncate(body))
	}
	mustUpdate(t, srv, func(c *config.Config) { c.Monbooru.WebURL = "" })
	if body := box(); !strings.Contains(body, `<span class="o-created">sent to monbooru</span>`) {
		t.Error("paired with no known address, the rule should still say where it applies")
	}
	postClosed(t, ts, srv, "/rules/sets/names/add", url.Values{"from": {"registry"}})
	if _, body := get(t, ts, "/rules/sets/names"); strings.Contains(body, "Tagger rules") {
		t.Error("a set with no tagger rule has no word on monbooru")
	}
}

func TestTheShareNameIsCheckedInTheBrowserAndTheCheckReadsWithoutAPath(t *testing.T) {
	srv, ts := registryServer(t, registryTree(t, "", ""))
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
	postClosed(t, ts, srv, "/rules", rulesForm([4]string{"drop", "tagme", "", ""}))
	body := readBody(t, postForm(t, ts, srv, "/rules/share", url.Values{"name": {"empty"}, "description": {"x"}, "by": {"me"}}))
	if !strings.Contains(body, "Not ready to share:<ul><li>tick at least one rule</li>") || strings.Contains(body, "Ready to share.") || strings.Contains(body, "share-propose") {
		t.Errorf("an empty set: %q", truncate(body))
	}
}

func TestSharingASetFillsItsNameOnlyForItsAuthor(t *testing.T) {
	srv, ts := registryServer(t, registryTree(t, "", ""))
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

func TestASetsRuleKeepsYourEditWhileItIsOff(t *testing.T) {
	srv, ts := registryServer(t, registryTree(t, "", ""))
	postClosed(t, ts, srv, "/rules/sets/names/add", url.Values{"from": {"registry"}})
	for _, c := range []struct{ kind, key, do, rename, line string }{
		{"rename", "blonde", "rename", "yellow_hair", "blonde rename to yellow_hair yours all sites Edit on"},
		{"rename", "blonde", "off", "", "blonde rename to yellow_hair yours all sites Edit off"},
		{"rename", "blonde", "on", "", "blonde rename to yellow_hair yours all sites Edit on"},
		{"rename", "blonde", "drop", "", "blonde drop tag yours all sites Edit on"},
		{"rename", "blonde", "", "", "blonde rename to blonde_hair all sites Edit on"},
		{"rename", "blonde", "rename", "blonde_hair", "blonde rename to blonde_hair all sites Edit on"},
		{"drop", "gone", "rename", "went", "gone rename to went yours all sites Edit on"},
		{"drop", "gone", "drop", "went", "gone drop tag all sites Edit on"},
	} {
		resp := postForm(t, ts, srv, "/rules/sets/names/edit", url.Values{"kind": {c.kind}, "key": {c.key}, "do": {c.do}, "rename": {c.rename}})
		if got := setRuleLine(readBody(t, resp), c.key); got != c.line {
			t.Errorf("%s %s: reads %q, want %q", c.do, c.key, got, c.line)
		}
	}
	if edits := srv.Conf.Current().RuleSets[0].Edits; len(edits) != 0 {
		t.Errorf("edits that change nothing are kept: %+v", edits)
	}
	if resp := postClosed(t, ts, srv, "/rules/sets/names/edit", url.Values{"kind": {"skip"}, "key": {"gore"}, "do": {"drop"}}); resp.StatusCode != http.StatusNotFound {
		t.Errorf("dropping a skip rule answers %d", resp.StatusCode)
	}
}

func TestASetsEditAnswersTheDialogAndTheSetsBehindIt(t *testing.T) {
	srv, ts := registryServer(t, registryTree(t, "", ""))
	postClosed(t, ts, srv, "/rules/sets/names/add", url.Values{"from": {"registry"}})
	edit := func(rename string) string {
		return readBody(t, postForm(t, ts, srv, "/rules/sets/names/edit", url.Values{"kind": {"rename"}, "key": {"blonde"}, "do": {"rename"}, "rename": {rename}}))
	}
	body := edit("golden")
	for _, want := range []string{`<div id="rule-sets" hx-swap-oob="true">`, `<span class="sub">1 edit of yours</span>`, "back to the registry's: blonde_hair", `<tr class="set-ed" hidden>`} {
		if !strings.Contains(body, want) {
			t.Errorf("after a rename the answer lacks %q: %s", want, body)
		}
	}
	body = edit("a*")
	if !strings.Contains(body, `<tr class="set-ed"><td`) || !strings.Contains(body, `value="a*"`) || !strings.Contains(body, `set-refused">blonde to `) {
		t.Errorf("a refused rename does not stay open on what was typed: %s", body)
	}
}

func TestTheRegistrySearchHasALineForNoMatch(t *testing.T) {
	_, ts := registryServer(t, registryTree(t, "", ""))
	for _, view := range []string{"rules", "sites", "apps"} {
		if _, body := get(t, ts, "/registry?view="+view); !strings.Contains(body, `<p class="field-hint reg-none" hidden>Nothing matches.</p>`) {
			t.Errorf("the %s view has no line for a search that matches nothing", view)
		}
	}
}

func TestASetsRenameIsNormalizedAsYourRulesAre(t *testing.T) {
	srv, ts := registryServer(t, registryTree(t, "", ""))
	postClosed(t, ts, srv, "/rules/sets/names/add", url.Values{"from": {"registry"}})
	postClosed(t, ts, srv, "/rules/sets/names/edit", url.Values{"kind": {"rename"}, "key": {"blonde"}, "do": {"rename"}, "rename": {"  Yellow Hair "}})
	if edits := srv.Conf.Current().RuleSets[0].Edits; len(edits) != 1 || edits[0].Rename != "yellow_hair" {
		t.Errorf("edits = %+v", edits)
	}
	resp := postForm(t, ts, srv, "/rules/sets/names/edit", url.Values{"kind": {"rename"}, "key": {"blonde"}, "do": {"rename"}, "rename": {"   "}})
	resp.Body.Close()
	if edits := srv.Conf.Current().RuleSets[0].Edits; len(edits) != 1 || edits[0].Rename != "yellow_hair" {
		t.Errorf("an empty rename changed the edit: %+v", edits)
	}
}

func TestAnActionInARowSaysWhatItDid(t *testing.T) {
	srv, ts := registryServer(t, registryTree(t, "", ""))
	for _, name := range []string{"names", "old"} {
		postClosed(t, ts, srv, "/rules/sets/"+name+"/add", url.Values{"from": {"registry"}})
	}
	mustUpdate(t, srv, func(c *config.Config) { c.GalleryDL.RawConfig = `{"extractor": {}}` })
	for _, c := range []struct{ path, want string }{
		{"/rules/sets/names/off", "Turned off set names."},
		{"/rules/sets/names/on", "Turned on set names."},
		{"/rules/sets/names/down", "Moved set names down."},
		{"/rules/sets/names/up", "Moved set names up."},
		{"/sites/iqdb/lookup/on", "Lookups ask iqdb."},
		{"/sites/iqdb/lookup/up", "Moved iqdb up."},
		{"/sites/iqdb/lookup/down", "Moved iqdb down."},
		{"/sites/iqdb/lookup/off", "Lookups no longer ask iqdb."},
		{"/settings/raw", "Nothing to save: Reveal shows the config to edit."},
		{"/ptr/pause", "PTR sync paused."},
	} {
		loc := postClosed(t, ts, srv, c.path, url.Values{}).Header.Get("Location")
		if _, body := get(t, ts, loc); !strings.Contains(body, `<div id="action-flash" data-action-flash role="status"><div class="flash flash-ok">`+c.want+`</div></div>`) {
			t.Errorf("%s leads to %s, which does not say %q", c.path, loc, c.want)
		}
	}
}

func TestASetsEditSaysWhatItDid(t *testing.T) {
	srv, ts := registryServer(t, registryTree(t, "", ""))
	postClosed(t, ts, srv, "/rules/sets/names/add", url.Values{"from": {"registry"}})
	for _, c := range [][3]string{
		{"rename", "golden", "Set names now renames blonde to golden, by your edit."},
		{"off", "", "Turned off blonde in set names."},
		{"on", "", "Turned blonde on again in set names."},
		{"drop", "", "Set names now drops blonde, by your edit."},
		{"", "", "blonde in set names is the registry's rule again."},
		{"rename", "blonde_hair", "blonde in set names is the registry's rule again."},
		{"rename", " ", ""},
	} {
		resp := postForm(t, ts, srv, "/rules/sets/names/edit", url.Values{"kind": {"rename"}, "key": {"blonde"}, "do": {c[0]}, "rename": {c[1]}})
		resp.Body.Close()
		if got := html.UnescapeString(cornerOf(resp.Header)); got != "" && got != `<div class="flash flash-ok">`+c[2]+`</div>` || (got == "") != (c[2] == "") {
			t.Errorf("%s %q says %q, want %q", c[0], c[1], got, c[2])
		}
	}
}

func TestASectionsSaveSpeaksInTheHeader(t *testing.T) {
	srv, ts := registryServer(t, registryTree(t, "", ""))
	send := func(path string, vals url.Values) (string, string) {
		vals.Set("_csrf", srv.Sessions.CSRFToken("anon"))
		req, _ := http.NewRequest("POST", ts.URL+path, strings.NewReader(vals.Encode()))
		req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
		req.Header.Set("HX-Request", "true")
		resp, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		return cornerOf(resp.Header), readBody(t, resp)
	}
	for _, c := range []struct {
		path       string
		vals       url.Values
		said, body string
	}{
		{"/settings/downloader", url.Values{"concurrency": {"2"}}, `flash-ok">Saved.`, `<section class="settings-section" id="downloads">`},
		{"/settings/downloader", url.Values{"concurrency": {"-5"}}, `flash-err">Parallel downloads must be`, `name="concurrency" value="-5"`},
		{"/sites/-/lookup", url.Values{"min_similarity": {"70"}}, `flash-ok">Saved.`, `name="min_similarity" min="1" max="100" step="1" value="70"`},
		{"/sites/danbooru", url.Values{"label": {"Dan"}}, `flash-ok">Site danbooru saved.`, `<div id="site-dialog-body"></div>`},
		{"/registry/sites/sync", url.Values{"view": {"sites"}}, `flash-ok">Synced`, `<div id="reg-body"`},
		{"/rules", rulesForm([4]string{"drop", "tagme", "", "danbooru"}), "", `id="rules-for" value="danbooru"`},
		{"/rules/sets/names/add", url.Values{"from": {"registry"}}, `flash-ok">Added names.`, `<div id="reg-body"`},
		{"/ptr/pause", url.Values{}, `flash-ok">PTR sync paused.`, `<main id="content"`},
	} {
		if c.path == "/rules" {
			c.vals.Set("site", "danbooru")
		}
		said, body := send(c.path, c.vals)
		if (c.said == "") != (said == "") || !strings.Contains(said, c.said) {
			t.Errorf("%s says %q, want %q", c.path, said, c.said)
		}
		if !strings.Contains(body, c.body) {
			t.Errorf("%s: the page lacks %q", c.path, c.body)
		}
	}
}

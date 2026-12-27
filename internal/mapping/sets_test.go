package mapping

import (
	"encoding/json"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/monbooru/monloader/internal/config"
	"github.com/monbooru/monwire/loader"
)

type testSet struct {
	name  string
	rules []SetRule
	off   bool
	edits []config.RuleEdit
}

func setsMapper(t *testing.T, cfg *config.Config, sets ...testSet) *Mapper {
	t.Helper()
	if cfg == nil {
		cfg = config.Default()
	}
	root := t.TempDir()
	if err := os.MkdirAll(filepath.Join(root, "rules"), 0o755); err != nil {
		t.Fatal(err)
	}
	for _, s := range sets {
		b, _ := json.Marshal(map[string]any{"format": 1, "description": "x", "by": "x", "base": "", "rules": s.rules})
		if err := os.WriteFile(filepath.Join(root, "rules", s.name+".json"), b, 0o644); err != nil {
			t.Fatal(err)
		}
		cfg.RuleSets = append(cfg.RuleSets, config.RuleSet{Name: s.name, On: !s.off, SHA256: "x", Edits: s.edits})
	}
	withCustomCategories(t)
	return newMapperDir(t, cfg, filepath.Join(root, "profiles"))
}

func danbooruPost(general ...any) map[string]any {
	return map[string]any{"category": "danbooru", "id": float64(1), "rating": "s", "tags_general": general}
}

func TestEachListIsReadInOrderAndTheFirstThatMatchesDecides(t *testing.T) {
	cfg := config.Default()
	cfg.Tags.Rules = map[string]string{"mine": "mine_renamed"}
	m := setsMapper(t, cfg,
		testSet{name: "first", rules: []SetRule{{Tag: "both", Rename: "from_first"}, {Tag: "mine", Rename: "from_first"}}},
		testSet{name: "second", rules: []SetRule{{Tag: "both", Rename: "from_second"}, {Tag: "only_second", Rename: "x_second"}}},
	)
	tags := m.Map(danbooruPost("both", "mine", "only_second", "none")).Tags
	assertTags(t, tags, "from_first", "mine_renamed", "x_second", "none")
	assertNoTags(t, tags, "from_second", "both")
}

func TestInsideASetARuleForTheSiteWinsOverOneForAllSites(t *testing.T) {
	m := setsMapper(t, nil, testSet{name: "s", rules: []SetRule{{Tag: "wolf", Rename: "all"}, {Tag: "wolf", Rename: "on_danbooru", Site: "danbooru"}}})
	assertTags(t, m.Map(danbooruPost("wolf")).Tags, "on_danbooru")
	e621 := map[string]any{"category": "e621", "id": float64(1), "rating": "s", "tags_general": []any{"wolf"}}
	assertTags(t, m.Map(e621).Tags, "all")
}

func TestARenamedTagIsNotMatchedAgain(t *testing.T) {
	cfg := config.Default()
	cfg.Tags.Rules = map[string]string{"a": "b"}
	m := setsMapper(t, cfg, testSet{name: "s", rules: []SetRule{{Tag: "b", Rename: "c"}}})
	tags := m.Map(danbooruPost("a")).Tags
	assertTags(t, tags, "b")
	assertNoTags(t, tags, "c")
}

func TestARuleRenamingATagToItselfKeepsItPastEveryLaterList(t *testing.T) {
	cfg := config.Default()
	cfg.Tags.Rules = map[string]string{"keep_me": "keep_me"}
	m := setsMapper(t, cfg, testSet{name: "s", rules: []SetRule{{Tag: "keep_me", Drop: true}}})
	assertTags(t, m.Map(danbooruPost("keep_me")).Tags, "keep_me")
}

func TestASetsBareKeyMatchesGeneralTagsOnlyAndYoursEveryCategory(t *testing.T) {
	cfg := config.Default()
	cfg.Tags.Rules = map[string]string{"mine": "my_name"}
	m := setsMapper(t, cfg, testSet{name: "s", rules: []SetRule{
		{Tag: "error", Rename: "artistic_error"}, {Tag: "hair", Drop: true}, {Tag: "*_(va)", Rename: "va_*"},
		{Tag: "artist:fit", Rename: "artist:fit_(artist)"}, {Tag: "character:*_(kantai_collection)", Rename: "character:*_(kancolle)"},
	}})
	post := danbooruPost("error", "hair", "aoi_(va)", "mine")
	post["tags_artist"] = []any{"error", "hair", "aoi_(va)", "fit", "mine"}
	post["tags_character"] = []any{"fubuki_(kantai_collection)"}
	tags := m.Map(post).Tags
	assertTags(t, tags, "artistic_error", "va_aoi", "artist:error", "artist:hair", "artist:aoi_(va)", "artist:fit_(artist)", "character:fubuki_(kancolle)", "my_name", "artist:my_name")
	assertNoTags(t, tags, "hair", "error", "artist:artistic_error", "artist:va_aoi")
	if found := m.FindRules("artist:error", "danbooru"); found.Sent != "artist:error" || len(found.Rules) != 0 {
		t.Errorf("artist:error = %+v", found)
	}
	if r := m.TagRules("artist", "hair", []string{"danbooru"}).Sites[0]; r.Rule != loader.RuleNone || r.RuleSet != "" {
		t.Errorf("artist:hair = %+v", r)
	}
}

func TestASetsCategoryDropWithholdsForItsSitesAndIsNamedToMonbooru(t *testing.T) {
	m := setsMapper(t, nil, testSet{name: "s", rules: []SetRule{{Category: "meta", Drop: true, Site: "danbooru"}, {Category: "year", Drop: true}}})
	post := map[string]any{"category": "danbooru", "id": float64(1), "rating": "s", "tags_meta": []any{"highres"}, "tags_general": []any{"x"}}
	pf := m.Map(post)
	assertNoTags(t, pf.Tags, "meta:highres")
	if !slices.Contains(pf.WithheldCategories, "meta") || !slices.Contains(pf.WithheldCategories, "year") {
		t.Errorf("withheld categories = %v, want the set's drops named", pf.WithheldCategories)
	}
	e621 := map[string]any{"category": "e621", "id": float64(1), "rating": "s", "tags_meta": []any{"hi_res"}}
	assertTags(t, m.Map(e621).Tags, "meta:hi_res")
	if got := m.DropCategoriesFor(config.SitePTR); !slices.Equal(got, []string{"year"}) {
		t.Errorf("the PTR's answer names %v, want the set's drop for all sites", got)
	}
	tags, _ := m.MapPTRWithheld([]string{"meta:highres", "year:2024"})
	assertTags(t, tags, "meta:highres")
	assertNoTags(t, tags, "year:2024")
}

func TestASetsRuleNeverGetsThroughACategoryDropAndYoursGetsThroughASets(t *testing.T) {
	cfg := config.Default()
	cfg.Tags.Rules = map[string]string{"old": "year:old"}
	cfg.Tags.DropCategories = []string{"meta"}
	m := setsMapper(t, cfg, testSet{name: "s", rules: []SetRule{{Tag: "highres", Rename: "meta:highres"}, {Category: "year", Drop: true}}})
	post := danbooruPost("highres", "old")
	tags := m.Map(post).Tags
	assertTags(t, tags, "year:old")
	assertNoTags(t, tags, "meta:highres", "highres")
	if warnings := m.Trace(post).Warnings; len(warnings) != 1 || !strings.Contains(warnings[0], "highres -> meta:highres") {
		t.Errorf("warnings = %q, want the set's rule into meta named", warnings)
	}
	if found := m.FindRules("old", "danbooru"); found.Sent != "year:old" || found.Rules[1].Set != "s" || found.Rules[1].NotUsed != "your rule names year" {
		t.Errorf("old = %+v, want the set's drop of year not used", found)
	}
}

func TestASetsDropForOneSiteStaysAboveARuleForAllSites(t *testing.T) {
	cfg := config.Default()
	cfg.Tags.Rules = map[string]string{"old": "year:old"}
	m := setsMapper(t, cfg, testSet{name: "s", rules: []SetRule{{Category: "year", Drop: true, Site: "danbooru"}}})
	assertNoTags(t, m.Map(danbooruPost("old")).Tags, "year:old")
	assertTags(t, m.Map(map[string]any{"category": "e621", "id": float64(1), "rating": "s", "tags_general": []any{"old"}}).Tags, "year:old")
	if warnings := m.Trace(danbooruPost("old")).Warnings; len(warnings) != 1 || !strings.Contains(warnings[0], "set s drops year") {
		t.Errorf("warnings = %q, want the set's drop named", warnings)
	}
}

func TestASetNeverTouchesARating(t *testing.T) {
	cfg := config.Default()
	cfg.Tags.Rules = map[string]string{"rating:general": "rating:sensitive"}
	m := setsMapper(t, cfg, testSet{name: "s", rules: []SetRule{{Tag: "rating:sensitive", Rename: "rating:explicit"}, {Tag: "rating:questionable", Drop: true}}})
	tags, _ := m.MapPTRWithheld([]string{"rating:safe", "rating:questionable", "x"})
	assertTags(t, tags, "rating:sensitive", "rating:questionable")
	assertNoTags(t, tags, "rating:explicit")
	if got := m.rulesFor("danbooru", genericProfile).apply("rating:questionable"); got != "rating:questionable" {
		t.Errorf("a set's rule reached a rating: %q", got)
	}
}

func TestATagYouAddYourselfPassesNoRule(t *testing.T) {
	m := setsMapper(t, nil, testSet{name: "s", rules: []SetRule{{Tag: "mine", Drop: true}}})
	post := danbooruPost("x")
	post["options"] = map[string]any{"tags": []any{"mine"}}
	if pf := m.Map(post); slices.Contains(pf.Tags, "mine") {
		t.Errorf("tags = %v: a tag you add is sent apart, as client_tags", pf.Tags)
	}
}

func TestASetsSkipLineSkipsAPostAndNamesTheSet(t *testing.T) {
	cfg := config.Default()
	cfg.Tags.Blacklist = []string{"gore"}
	m := setsMapper(t, cfg, testSet{name: "no-ai", rules: []SetRule{{Skip: "ai_generated"}, {Skip: "sketch", Site: "e621"}}})
	if note, hit := m.Blacklisted(danbooruPost("ai_generated")); !hit || note != "set no-ai rule: ai_generated" {
		t.Errorf("note = %q %v", note, hit)
	}
	if note, _ := m.Blacklisted(danbooruPost("ai_generated", "gore")); note != "global rule: gore" {
		t.Errorf("your list comes first: %q", note)
	}
	if _, hit := m.Blacklisted(danbooruPost("sketch")); hit {
		t.Error("a set's skip for e621 skipped a danbooru post")
	}
}

func TestThePTRReadsOnlyYourSkipLines(t *testing.T) {
	cfg := config.Default()
	cfg.Sites = append(cfg.Sites, config.Site{Name: config.SitePTR, Blacklist: []string{"mine"}})
	m := setsMapper(t, cfg, testSet{name: "s", rules: []SetRule{{Skip: "ai_generated"}}})
	if _, hit := m.PTRBlacklisted([]string{"ai_generated"}); hit {
		t.Error("a set's skip applied to the PTR")
	}
	if _, hit := m.PTRBlacklisted([]string{"mine"}); !hit {
		t.Error("your PTR list should apply")
	}
}

func TestYourEditsApplyToASetsRules(t *testing.T) {
	m := setsMapper(t, nil, testSet{name: "s",
		rules: []SetRule{{Tag: "a", Rename: "x"}, {Tag: "b", Rename: "x"}, {Tag: "c", Drop: true}, {Skip: "d"}, {Category: "meta", Drop: true}},
		edits: []config.RuleEdit{
			{Kind: "rename", Key: "a", Off: true},
			{Kind: "rename", Key: "b", Rename: "mine"},
			{Kind: "drop", Key: "c", Rename: "kept_c"},
			{Kind: "skip", Key: "d", Off: true},
			{Kind: "category", Key: "meta", Off: true},
		}})
	post := map[string]any{"category": "danbooru", "id": float64(1), "rating": "s", "tags_general": []any{"a", "b", "c", "d"}, "tags_meta": []any{"m"}}
	assertTags(t, m.Map(post).Tags, "a", "mine", "kept_c", "d", "meta:m")
	if _, hit := m.Blacklisted(post); hit {
		t.Error("a skip turned off still skips")
	}
}

func TestASetThatIsOffOrUnreadIsNoList(t *testing.T) {
	cfg := config.Default()
	m := setsMapper(t, cfg, testSet{name: "off", off: true, rules: []SetRule{{Tag: "x", Drop: true}}})
	cfg.RuleSets = append(cfg.RuleSets, config.RuleSet{Name: "missing", On: true})
	assertTags(t, m.Map(danbooruPost("x")).Tags, "x")
	if got := m.SetProblem("missing"); got != "its copy is missing" {
		t.Errorf("problem = %q", got)
	}
	if got := m.SetProblem("off"); got != "" {
		t.Errorf("an off set is read but not applied: %q", got)
	}
}

func TestASetOrAnEditDoesNotArmTheCategoryListCheck(t *testing.T) {
	m := setsMapper(t, nil, testSet{name: "s", rules: []SetRule{{Tag: "a", Rename: "meta:a"}, {Category: "year", Drop: true}},
		edits: []config.RuleEdit{{Kind: "rename", Key: "a", Rename: "va:a"}}})
	if m.CategoryListMissing() {
		t.Error("a set's rules must not hold jobs on monbooru's category list")
	}
}

func TestTheCorpusDoesNotMoveWithAnEmptySetAdded(t *testing.T) {
	m := setsMapper(t, nil, testSet{name: "empty"})
	for _, c := range readCorpus(t) {
		if len(c.SiteRules)+len(c.SiteCategories)+len(c.Rules)+len(c.Blacklist)+len(c.DropCategories)+len(c.TagOverrides)+len(c.RatingOverride)+len(c.SiteBlacklist) > 0 {
			continue
		}
		if got := runCorpusCase(m, c); !slices.Equal(got.Tags, c.Out.Tags) {
			t.Errorf("%s: %v, want %v", c.Name, got.Tags, c.Out.Tags)
		}
	}
}

func siteAnswer(t *testing.T, rules []loader.TagRule, site string) loader.TagRule {
	t.Helper()
	for _, r := range rules {
		if r.Site == site {
			return r
		}
	}
	t.Fatalf("no answer for %s", site)
	return loader.TagRule{}
}

func TestTheRulesAnswerNamesTheSetAndReadsItAsAnOlderMonbooruWould(t *testing.T) {
	cfg := config.Default()
	cfg.FindSite("e621").DropCategories = []string{"species"}
	m := setsMapper(t, cfg, testSet{name: "names", rules: []SetRule{
		{Tag: "blonde", Rename: "blonde_hair"},
		{Tag: "meta:blond", Rename: "meta:blonde_hair"},
		{Tag: "canis_lupus", Rename: "wolf", Site: "e621"},
		{Skip: "gore"},
		{Skip: "feral", Site: "e621"},
		{Category: "meta", Drop: true, Site: "danbooru"},
	}})
	sites := []string{"danbooru", "e621"}

	all := m.TagRules("general", "blonde", sites)
	if r := siteAnswer(t, all.Sites, "danbooru"); r.RuleList != "global" || r.RuleSet != "names" || r.Target != "blonde_hair" {
		t.Errorf("a set's rule for all sites = %+v, want global from names", r)
	}
	one := m.TagRules("general", "canis_lupus", sites)
	if r := siteAnswer(t, one.Sites, "e621"); r.RuleList != "site" || r.RuleSet != "names" {
		t.Errorf("a set's rule for one site = %+v, want site from names", r)
	}
	if r := siteAnswer(t, m.TagRules("general", "gore", sites).Sites, "danbooru"); r.Blacklist != "global" || r.BlacklistSet != "names" {
		t.Errorf("a set's skip for all sites = %+v", r)
	}
	if r := siteAnswer(t, m.TagRules("general", "feral", sites).Sites, "e621"); r.Blacklist != "site" || r.BlacklistSet != "names" {
		t.Errorf("a set's skip for one site = %+v", r)
	}
	if r := siteAnswer(t, m.TagRules("general", "blonde_hair", sites).Sites, "danbooru"); !slices.Contains(r.RenamedFromGlobal, "blonde") {
		t.Errorf("a set's source for all sites = %+v, want it in renamed_from_global", r)
	}
	if r := siteAnswer(t, m.TagRules("general", "wolf", sites).Sites, "e621"); !slices.Contains(r.RenamedFrom, "canis_lupus") {
		t.Errorf("a set's source for one site = %+v, want it in renamed_from", r)
	}
	meta := m.TagRules("meta", "highres", sites)
	if r := siteAnswer(t, meta.Sites, "danbooru"); r.Kept || r.CategorySet != "names" || r.RuleList != "site" {
		t.Errorf("a set's category drop for one site = %+v", r)
	}
	species := m.TagRules("species", "wolf", sites)
	if r := siteAnswer(t, species.Sites, "e621"); r.Kept || !species.CategoryKept || r.CategorySet != "" || r.RuleList != "site" {
		t.Errorf("your own drop for one site = %+v, category kept %v: read as today, as site", r, species.CategoryKept)
	}
	if r := siteAnswer(t, m.TagRules("meta", "blonde_hair", sites).Sites, "danbooru"); r.RuleList != "site" || len(r.RenamedFromGlobal) != 0 || !slices.Equal(r.RenamedFrom, []string{"meta:blond"}) {
		t.Errorf("a site whose kept differs reads as its own, so no monbooru folds it under all sites: %+v", r)
	}
	if got := m.SetSites(); !slices.Equal(got, []string{"danbooru", "e621"}) {
		t.Errorf("set sites = %v", got)
	}
}

func TestALabelFindsTheTaggerRulesOfTheSetsThatAreOn(t *testing.T) {
	m := setsMapper(t, nil,
		testSet{name: "first", rules: []SetRule{{Tagger: "wd-swinv2", Label: "english_text", Category: "meta"}, {Tag: "english_text", Drop: true}}},
		testSet{name: "second", rules: []SetRule{{Tagger: "wd-swinv2", Label: "english_text", Drop: true}, {Tagger: "camie", Label: "english_text", Category: "meta", Rename: "text"}}},
		testSet{name: "third", off: true, rules: []SetRule{{Tagger: "wd-swinv2", Label: "english_text", Category: "general"}}})
	got := m.FindTaggerRules("English Text")
	if len(got) != 3 {
		t.Fatalf("found %+v", got)
	}
	for i, want := range []struct{ set, tagger, notUsed string }{
		{"first", "wd-swinv2", ""}, {"second", "wd-swinv2", "set first is above it"}, {"second", "camie", ""},
	} {
		if got[i].Set != want.set || got[i].Tagger != want.tagger || got[i].NotUsed != want.notUsed {
			t.Errorf("row %d = %+v, want %+v", i, got[i], want)
		}
	}
	if got := m.FindTaggerRules("text"); len(got) != 0 {
		t.Errorf("a label no rule names: %+v", got)
	}
}

func TestSetRuleCountsLeaveOutTaggerRulesAndSetsThatAreOff(t *testing.T) {
	cfg := config.Default()
	m := setsMapper(t, cfg,
		testSet{name: "first", rules: []SetRule{{Tag: "blonde", Rename: "blonde_hair"}, {Category: "meta", Drop: true, Site: "danbooru"}, {Skip: "gore", Site: "e621"}, {Tagger: "wd-swinv2", Label: "english_text", Category: "meta"}}},
		testSet{name: "second", rules: []SetRule{{Tag: "x", Drop: true, Site: "danbooru"}}},
		testSet{name: "third", off: true, rules: []SetRule{{Tag: "y", Drop: true, Site: "yandere"}}})
	if bySite := m.SetRuleCounts(); !maps.Equal(bySite, map[string]int{"danbooru": 2, "e621": 1}) {
		t.Errorf("counts = %v", bySite)
	}
}

func TestTheRulesBoxNamesTheSetsAndWhichRuleWins(t *testing.T) {
	cfg := config.Default()
	cfg.Tags.Rules = map[string]string{"mine": "my_name"}
	m := setsMapper(t, cfg,
		testSet{name: "first", rules: []SetRule{{Tag: "blonde", Rename: "blonde_hair"}, {Tag: "mine", Rename: "theirs"}, {Skip: "gore"}, {Category: "meta", Drop: true, Site: "danbooru"}}},
		testSet{name: "second", rules: []SetRule{{Tag: "blonde", Rename: "yellow_hair"}}})
	found := m.FindRules("blonde", "danbooru")
	if found.Sent != "blonde_hair" || len(found.Rules) != 2 {
		t.Fatalf("found = %+v", found)
	}
	if r := found.Rules[0]; r.Set != "first" || !r.Used {
		t.Errorf("first set's rule = %+v", r)
	}
	if r := found.Rules[1]; r.Set != "second" || r.Used || r.NotUsed != "set first is above it" {
		t.Errorf("second set's rule = %+v", r)
	}
	mine := m.FindRules("mine", "")
	if mine.Sent != "my_name" || len(mine.Rules) != 2 || mine.Rules[1].NotUsed != "your rule is above it" {
		t.Errorf("mine = %+v", mine)
	}
	if gore := m.FindRules("gore", "danbooru"); gore.Skipped != "gore" || gore.Rules[0].Set != "first" {
		t.Errorf("gore = %+v", gore)
	}
	if meta := m.FindRules("meta:highres", "danbooru"); meta.Sent != "" || meta.Rules[len(meta.Rules)-1].Set != "first" {
		t.Errorf("meta = %+v", meta)
	}
	for _, c := range []struct {
		set  string
		rule SetRule
		want string
	}{
		{"first", SetRule{Tag: "blonde", Rename: "blonde_hair"}, ""},
		{"second", SetRule{Tag: "blonde", Rename: "yellow_hair"}, "set first is above it"},
		{"first", SetRule{Tag: "mine", Rename: "theirs"}, "your rule is above it"},
		{"first", SetRule{Category: "meta", Drop: true, Site: "danbooru"}, ""},
		{"first", SetRule{Skip: "gore"}, ""},
	} {
		if got := m.SetRuleUse(c.set, c.rule); got != c.want {
			t.Errorf("%s %+v: %q, want %q", c.set, c.rule, got, c.want)
		}
	}
}

func TestTaggerRulesComeInTheSetsOrderAndLeaveTheSitesAlone(t *testing.T) {
	m := setsMapper(t, nil,
		testSet{name: "first", rules: []SetRule{
			{Tagger: "wd-swinv2", Label: "monochrome", Category: "medium"},
			{Tagger: "wd-swinv2", Label: "meta", Category: "general"},
			{Tagger: "joytag", Label: "photo", Drop: true},
		}, edits: []config.RuleEdit{{Kind: "tagger", Site: "joytag", Key: "photo", Off: true}}},
		testSet{name: "off", off: true, rules: []SetRule{{Tagger: "wd-swinv2", Label: "x", Drop: true}}},
		testSet{name: "second", rules: []SetRule{
			{Tagger: "wd-swinv2", Label: "monochrome", Category: "meta", Rename: "bw"},
			{Tagger: "wd-swinv2", Label: "bad", Category: "rating"},
			{Tagger: "wd-swinv2", Label: "explicit", Drop: true},
		}},
	)
	var got []string
	for _, r := range m.SetTaggerRules() {
		got = append(got, r.Set+" "+r.Tagger+" "+r.Label+" "+r.Category+" "+r.Rename)
	}
	want := []string{"first wd-swinv2 monochrome medium ", "first wd-swinv2 meta general ", "second wd-swinv2 monochrome meta bw"}
	if !slices.Equal(got, want) {
		t.Errorf("tagger rules = %q, want %q", got, want)
	}
	if why := m.SetRuleUse("second", SetRule{Tagger: "wd-swinv2", Label: "monochrome", Category: "meta", Rename: "bw"}); why != "set first is above it" {
		t.Errorf("a later set's rule for the same label: %q", why)
	}
	assertTags(t, m.Map(danbooruPost("monochrome", "meta", "photo")).Tags, "monochrome", "meta", "photo")
	if drops, _ := m.setDrops("danbooru"); len(drops) > 0 {
		t.Errorf("a tagger rule's category reads as a dropped category: %v", drops)
	}
}

func TestWithNoSiteChosenARuleForOneSiteIsNotUsed(t *testing.T) {
	cfg := config.Default()
	cfg.Sites = append(cfg.Sites, config.Site{Name: "danbooru", Blacklist: []string{"gore"}})
	m := setsMapper(t, cfg, testSet{name: "first", rules: []SetRule{{Tag: "tagme", Drop: true, Site: "yandere"}}})
	p, _ := m.Lookup("danbooru")
	p.TagRules = map[string]string{"seifuku": "school_uniform"}
	if err := m.SaveUserProfile("danbooru", p); err != nil {
		t.Fatal(err)
	}
	for _, c := range []struct{ tag, site, sent, skipped, notUsed string }{
		{"seifuku", "", "seifuku", "", "only on danbooru"},
		{"seifuku", "danbooru", "school_uniform", "", ""},
		{"tagme", "", "tagme", "", "only on yandere"},
		{"tagme", "yandere", "", "", ""},
		{"gore", "", "gore", "", "only on danbooru"},
		{"gore", "danbooru", "gore", "gore", ""},
	} {
		got := m.FindRules(c.tag, c.site)
		if got.Sent != c.sent || got.Skipped != c.skipped || len(got.Rules) != 1 || got.Rules[0].NotUsed != c.notUsed || got.Rules[0].Used != (c.notUsed == "") {
			t.Errorf("%s on %q = %+v", c.tag, c.site, got)
		}
	}
}

func TestTheTraceAndCategoryKeptReadTheSets(t *testing.T) {
	m := setsMapper(t, nil, testSet{name: "tidy", rules: []SetRule{
		{Tag: "old", Rename: "new"},
		{Tag: "gone", Drop: true},
		{Category: "meta", Drop: true},
	}})
	post := danbooruPost("old", "gone")
	post["tags_meta"] = []any{"highres"}
	tr := m.Trace(post)
	bySource := map[string]TraceRow{}
	for _, r := range tr.Rows {
		bySource[r.Listed] = r
	}
	for _, name := range []string{"old", "gone"} {
		if got := bySource[name].RuleSet; got != "tidy" {
			t.Errorf("%s: rule set %q", name, got)
		}
	}
	if r := bySource["highres"]; r.Unchecked != "meta" || r.UncheckedSet != "tidy" {
		t.Errorf("highres: %+v", r)
	}
	if got := m.TagRules("meta", "highres", nil); got.CategoryKept {
		t.Error("category_kept ignores a set's drop for all sites")
	}
	if got := m.TagRules("general", "old", nil); !got.CategoryKept {
		t.Error("category_kept drops general")
	}
}

func TestWithNoSiteChosenASetsSkipOrDropForOneSiteIsNotUsed(t *testing.T) {
	cfg := config.Default()
	cfg.Sites = append(cfg.Sites, config.Site{Name: "danbooru", DropCategories: []string{"artist"}})
	m := setsMapper(t, cfg, testSet{name: "two", rules: []SetRule{
		{Skip: "flag", Site: "danbooru"},
		{Category: "copyright", Drop: true, Site: "danbooru"},
		{Category: "meta", Drop: true},
	}})
	for _, c := range []struct{ tag, site, sent, skipped, set, ruleSite, notUsed string }{
		{"flag", "", "flag", "", "two", "danbooru", "only on danbooru"},
		{"flag", "danbooru", "flag", "flag", "two", "danbooru", ""},
		{"copyright:touhou", "", "copyright:touhou", "", "two", "danbooru", "only on danbooru"},
		{"copyright:touhou", "danbooru", "", "", "two", "danbooru", ""},
		{"artist:someone", "", "artist:someone", "", "", "danbooru", "only on danbooru"},
		{"meta:highres", "danbooru", "", "", "two", "", ""},
	} {
		got := m.FindRules(c.tag, c.site)
		if got.Sent != c.sent || got.Skipped != c.skipped || len(got.Rules) != 1 {
			t.Errorf("%s on %q = %+v", c.tag, c.site, got)
			continue
		}
		if r := got.Rules[0]; r.Set != c.set || r.Site != c.ruleSite || r.NotUsed != c.notUsed || r.Used != (c.notUsed == "") {
			t.Errorf("%s on %q: rule %+v", c.tag, c.site, r)
		}
	}
}

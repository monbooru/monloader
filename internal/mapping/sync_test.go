package mapping

import (
	"maps"
	"os"
	"path/filepath"
	"slices"
	"sync"
	"testing"

	"github.com/monbooru/monloader/internal/config"
	"github.com/monbooru/monloader/internal/mapping/mappingtest"
)

func unsyncedMapper(t *testing.T) (*Mapper, string) {
	t.Helper()
	dir := filepath.Join(t.TempDir(), "profiles")
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	m, err := New(config.NewProvider(config.Default()), dir)
	if err != nil {
		t.Fatal(err)
	}
	return m, dir
}

func TestASyncTakesTheRegistrysList(t *testing.T) {
	m, dir := profilesMapper(t, nil)
	if got, want := m.SyncedSites(), mappingtest.Profiles[Profile](t); len(got) != len(want) {
		t.Fatalf("%d of %d profiles read", len(got), len(want))
	}
	if !m.Synced() || m.SyncDue("dev") || !m.SyncDue("v9.9.9") {
		t.Errorf("synced %v, due for dev %v, for a new version %v", m.Synced(), m.SyncDue("dev"), m.SyncDue("v9.9.9"))
	}
	sites := maps.Clone(m.view().synced)
	changed := sites["gelbooru"]
	changed.Hosts = []string{"img.gelbooru.com"}
	sites["gelbooru"] = changed
	sites["newbooru"] = Profile{Family: FamilyGeneric, Auth: AuthNone, PostURL: "https://new.example/posts/{id}", TagRules: map[string]string{"a": "b"}}
	for _, gone := range []string{"weasyl", "safebooru", "konachan"} {
		delete(sites, gone)
	}
	noSearch := sites["danbooru"]
	noSearch.MD5Search = ""
	sites["danbooru"] = noSearch
	writeFile(t, dir, "weasyl", Profile{Family: FamilyGeneric, Auth: AuthCookies, PostURL: "https://mine.example/{id}"})
	m.reload()

	list := RegistryList{Sites: sites, Unread: map[string]string{"konachan": "it does not read", "unheard": "it does not read"}}
	want := SyncPlan{New: []string{"newbooru"}, Changed: []string{"gelbooru"}, Gone: []string{"safebooru", "weasyl"}}
	for _, step := range []struct {
		name string
		run  func() SyncPlan
	}{
		{"plan", func() SyncPlan { return m.PlanSync(list) }},
		{"sync", func() SyncPlan {
			plan, err := m.Sync(list, "v9.9.9")
			if err != nil {
				t.Fatal(err)
			}
			return plan
		}},
	} {
		got := step.run()
		if !slices.Equal(got.New, want.New) || !slices.Equal(got.Changed, want.Changed) || !slices.Equal(got.Gone, want.Gone) || got.Len() != 4 {
			t.Errorf("%s = %+v", step.name, got)
		}
		if kept := slices.Sorted(maps.Keys(got.Kept)); !slices.Equal(kept, []string{"danbooru", "konachan"}) {
			t.Errorf("%s keeps %v", step.name, got.Kept)
		}
	}
	if m.SyncDue("v9.9.9") || m.PlanSync(list).Len() != 0 {
		t.Errorf("after the sync: due %v, left %+v", m.SyncDue("v9.9.9"), m.PlanSync(list))
	}
	if _, ok := m.Lookup("safebooru"); ok {
		t.Error("a site the registry dropped stays")
	}
	if p, _ := m.Lookup("weasyl"); p.PostURL != "https://mine.example/{id}" {
		t.Error("a site the registry dropped took your file with it")
	}
	if p, _ := m.Lookup("newbooru"); p.PostURL == "" || p.TagRules != nil {
		t.Errorf("newbooru = %+v", p)
	}
	if m.LookupURL("danbooru", "aa") == "" || m.PostURLFor("konachan", "1") == "" {
		t.Error("a kept profile is gone")
	}
}

func TestAListWithNoSiteChangesNothing(t *testing.T) {
	m, dir := profilesMapper(t, nil)
	had := len(m.SyncedSites())
	if _, err := m.Sync(RegistryList{}, "v9.9.9"); err == nil {
		t.Error("an empty list is taken")
	}
	if len(m.SyncedSites()) != had || !m.SyncDue("v9.9.9") {
		t.Errorf("%d profiles left of %d, due %v", len(m.SyncedSites()), had, m.SyncDue("v9.9.9"))
	}
	if err := os.Remove(filepath.Join(filepath.Dir(dir), "registry", "sync.json")); err != nil {
		t.Fatal(err)
	}
	m.reload()
	if m.Synced() {
		t.Error("profiles with no mark are a sync that never ended, or the updates of an older monloader")
	}
}

func TestWhatYouSaveBeforeTheFirstSyncIsAllThatStaysYours(t *testing.T) {
	list := mappingtest.Profiles[Profile](t)
	for _, older := range []bool{false, true} {
		m, dir := unsyncedMapper(t)
		rules := map[string]string{"smile": "smiling"}
		mine := blankProfile(AuthNone)
		mine.TagRules = rules
		for _, site := range []string{"pixiv", "danbooru"} {
			if older {
				writeFile(t, dir, site, mine)
				continue
			}
			if err := m.SaveUserProfile(site, mine); err != nil {
				t.Fatalf("%s: %v", site, err)
			}
		}
		rated := blankProfile(AuthNone)
		rated.DefaultRating = "explicit"
		if err := m.SaveUserProfile("gelbooru", rated); err != nil {
			t.Fatal(err)
		}
		m.reload()
		if _, err := m.Sync(RegistryList{Sites: list}, "dev"); err != nil {
			t.Fatal(err)
		}
		for _, site := range []string{"pixiv", "danbooru"} {
			p, _ := m.Lookup(site)
			if !SameProfile(p, list[site]) || p.TagRules["smile"] != "smiling" || !m.RulesOnly(site) {
				t.Errorf("older %v, %s in use = %+v: the registry's with your rule", older, site, p)
			}
		}
		if got := m.EditedFields("gelbooru"); !slices.Equal(got, []string{"default_rating"}) {
			t.Errorf("gelbooru edits %v, want the rating you set", got)
		}
	}
}

func TestAnOlderFileSavedBeforeTheFirstSyncIsStillComparedOnce(t *testing.T) {
	m, dir := unsyncedMapper(t)
	mine := fixture(t, "gelbooru")
	mine.DefaultRating = "explicit"
	writeFile(t, dir, "gelbooru", mine)
	m.reload()
	mine.TagRules = map[string]string{"smile": "smiling"}
	if err := m.SaveUserProfile("gelbooru", mine); err != nil {
		t.Fatal(err)
	}
	if _, err := m.Sync(RegistryList{Sites: mappingtest.Profiles[Profile](t)}, "dev"); err != nil {
		t.Fatal(err)
	}
	if f, err := readUserFile(filepath.Join(dir, "gelbooru.json")); err != nil || f.Edited == nil || !slices.Equal(*f.Edited, []string{"default_rating"}) {
		t.Errorf("your file lists %v: %v", f.Edited, err)
	}
}

func TestAFilePlacedByHandFollowsTheRegistry(t *testing.T) {
	m, dir := profilesMapper(t, nil)
	writeFile(t, dir, "gelbooru", fixture(t, "gelbooru"))
	m.reload()
	updated := fixture(t, "gelbooru")
	updated.Hosts, updated.DefaultRating = []string{"img.gelbooru.com"}, "explicit"
	syncSite(t, m, "gelbooru", updated)
	if p, _ := m.Lookup("gelbooru"); !SameProfile(p, updated) || len(m.EditedFields("gelbooru")) != 0 {
		t.Errorf("in use = %+v, edits %v: you changed nothing", p, m.EditedFields("gelbooru"))
	}
}

func TestASiteInTheLookupOrderStaysWhenTheRegistryDropsIt(t *testing.T) {
	m, _ := profilesMapper(t, nil)
	list := RegistryList{Sites: maps.Clone(m.view().synced)}
	delete(list.Sites, "danbooru")
	delete(list.Sites, "weasyl")
	plan, err := m.Sync(list, "dev")
	if err != nil {
		t.Fatal(err)
	}
	if !slices.Equal(plan.Gone, []string{"weasyl"}) || plan.Kept["danbooru"] == "" || m.LookupURL("danbooru", "0") == "" {
		t.Errorf("gone %v, kept %v", plan.Gone, plan.Kept)
	}
}

func TestAFolderThatCannotBeWrittenKeepsTheProfilesInMemory(t *testing.T) {
	m, dir := unsyncedMapper(t)
	if err := os.WriteFile(filepath.Join(filepath.Dir(dir), "registry"), nil, 0o644); err != nil {
		t.Fatal(err)
	}
	m.GoWithout()
	if m.Waiting() || m.Synced() {
		t.Errorf("waiting %v, synced %v after going without", m.Waiting(), m.Synced())
	}
	list := mappingtest.Profiles[Profile](t)
	if _, err := m.Sync(RegistryList{Sites: list}, "dev"); err != nil {
		t.Fatal(err)
	}
	if !m.Synced() || m.SyncDue("dev") || len(m.SyncedSites()) != len(list) {
		t.Errorf("synced %v, due %v, %d profiles", m.Synced(), m.SyncDue("dev"), len(m.SyncedSites()))
	}
	if err := m.SaveUserProfile("mybooru", blankProfile(AuthNone)); err != nil || !m.Synced() {
		t.Errorf("a save after it: %v, synced %v", err, m.Synced())
	}
}

func TestASaveDuringASyncIsKept(t *testing.T) {
	list := mappingtest.Profiles[Profile](t)
	mine := list["gelbooru"]
	mine.DefaultRating = "explicit"
	for range 20 {
		m, dir := unsyncedMapper(t)
		writeFile(t, dir, "gelbooru", mine)
		m.reload()
		saved := mine
		saved.TagRules = map[string]string{"smile": "smiling"}
		var wg sync.WaitGroup
		wg.Go(func() {
			if _, err := m.Sync(RegistryList{Sites: list}, "dev"); err != nil {
				t.Error(err)
			}
		})
		wg.Go(func() {
			if err := m.SaveUserProfile("gelbooru", saved); err != nil {
				t.Error(err)
			}
		})
		wg.Wait()
		if f, err := readUserFile(filepath.Join(dir, "gelbooru.json")); err != nil || f.TagRules["smile"] != "smiling" {
			t.Fatalf("the save is gone from the file: %v", err)
		}
	}
}

package mapping

import (
	"maps"
	"os"
	"path/filepath"
	"slices"
	"testing"

	"github.com/monbooru/monloader/internal/mapping/mappingtest"
)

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

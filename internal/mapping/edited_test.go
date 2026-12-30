package mapping

import (
	"bytes"
	"encoding/json"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"testing"

	"github.com/monbooru/monloader/internal/config"
	"github.com/monbooru/monloader/internal/mapping/mappingtest"
)

func profilesMapper(t *testing.T, cfg *config.Config) (*Mapper, string) {
	t.Helper()
	dir := filepath.Join(t.TempDir(), "profiles")
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	return newMapperDir(t, cfg, dir), dir
}

func fixture(t *testing.T, site string) Profile {
	t.Helper()
	p, ok := mappingtest.Profiles[Profile](t)[site]
	if !ok {
		t.Fatalf("no %s in the fixed list", site)
	}
	return p
}

func syncSite(t *testing.T, m *Mapper, site string, p Profile) SyncPlan {
	t.Helper()
	list := RegistryList{Sites: maps.Clone(m.view().synced)}
	list.Sites[site] = p
	plan, err := m.Sync(list, "dev")
	if err != nil {
		t.Fatal(err)
	}
	return plan
}

func writeFile(t *testing.T, dir, site string, v any) {
	t.Helper()
	b, _ := json.MarshalIndent(v, "", "  ")
	if err := os.WriteFile(filepath.Join(dir, site+".json"), b, 0o644); err != nil {
		t.Fatal(err)
	}
}

func TestTheProfileInUseTakesYourEditedFieldsOverTheRegistrys(t *testing.T) {
	m, dir := profilesMapper(t, nil)
	rel := fixture(t, "gelbooru")
	updated := rel
	updated.Example = "https://gelbooru.com/index.php?page=post&s=view&id=1"
	updated.Hosts = []string{"img.gelbooru.com"}

	mine := rel
	mine.Auth = AuthCookies
	mine.Hosts = []string{"mine.example"}
	edited := []string{"auth", "hosts"}
	writeFile(t, dir, "gelbooru", userFile{Profile: mine, Edited: &edited})
	m.reload()
	syncSite(t, m, "gelbooru", updated)
	p, _ := m.Lookup("gelbooru")
	for _, c := range []struct {
		field     string
		got, want any
	}{
		{"auth (yours)", p.Auth, AuthCookies},
		{"hosts (yours, whole)", p.Hosts, []string{"mine.example"}},
		{"example (the registry's)", p.Example, updated.Example},
		{"md5 search (the registry's)", p.MD5Search, rel.MD5Search},
	} {
		if !jsonEqual(c.got, c.want) {
			t.Errorf("%s = %v, want %v", c.field, c.got, c.want)
		}
	}
	if got := m.EditedFields("gelbooru"); !slices.Equal(got, []string{"auth", "hosts"}) {
		t.Errorf("edited = %v", got)
	}
	if err := m.UseRegistry("gelbooru", "hosts"); err != nil {
		t.Fatal(err)
	}
	if p, _ := m.Lookup("gelbooru"); !jsonEqual(p.Hosts, updated.Hosts) || !slices.Equal(m.EditedFields("gelbooru"), []string{"auth"}) {
		t.Errorf("after [use the registry's]: hosts %v, edited %v", p.Hosts, m.EditedFields("gelbooru"))
	}
}

func jsonEqual(a, b any) bool {
	x, _ := json.Marshal(a)
	y, _ := json.Marshal(b)
	return string(x) == string(y)
}

func TestAnOlderFileCountsWhatDiffersAsYours(t *testing.T) {
	m, dir := profilesMapper(t, nil)
	rel := fixture(t, "gelbooru")
	mine := rel
	mine.Auth = AuthCookies
	writeFile(t, dir, "gelbooru", mine)
	m.reload()
	updated := rel
	updated.Example = "https://gelbooru.com/index.php?page=post&s=view&id=1"
	syncSite(t, m, "gelbooru", updated)
	p, _ := m.Lookup("gelbooru")
	if p.Auth != AuthCookies || p.Example != updated.Example {
		t.Errorf("in use = %+v: your auth and the registry's example", p)
	}
}

func TestABlankFileAndAnEmptyOlderTagTakeTheRegistrys(t *testing.T) {
	m, dir := profilesMapper(t, nil)
	mine := fixture(t, "gelbooru")
	mine.OlderTag = ""
	mine.Auth = AuthCookies
	writeFile(t, dir, "danbooru", userFile{Profile: fixture(t, "danbooru")})
	writeFile(t, dir, "gelbooru", mine)
	m.reload()
	if p, _ := m.Lookup("gelbooru"); p.OlderTag != "id:<{id}" {
		t.Errorf("older tag = %q, want the registry's", p.OlderTag)
	}
	writeFile(t, dir, "gelbooru", Profile{Family: FamilyGeneric, Kind: KindOther, Auth: AuthAPIRequired})
	m.reload()
	if m.CustomProfile("gelbooru") {
		t.Error("a blank file is ignored where the registry has a profile")
	}
}

func TestASyncListsTheEditsOfAnOlderFileOnce(t *testing.T) {
	m, dir := profilesMapper(t, nil)
	mine := fixture(t, "gelbooru")
	mine.Auth, mine.OlderTag = AuthCookies, ""
	mine.TagRules = map[string]string{"smile": "smiling"}
	writeFile(t, dir, "gelbooru", mine)
	m.reload()
	path := filepath.Join(dir, "gelbooru.json")
	updated := fixture(t, "gelbooru")
	updated.Example = "https://gelbooru.com/index.php?page=post&s=view&id=1"
	syncSite(t, m, "gelbooru", updated)
	first, _ := os.ReadFile(path)
	if f, err := readUserFile(path); err != nil || f.Edited == nil || !slices.Equal(*f.Edited, []string{"auth"}) || f.TagRules["smile"] != "smiling" {
		t.Errorf("your file lists %s: %v", first, err)
	}
	syncSite(t, m, "gelbooru", fixture(t, "gelbooru"))
	if again, _ := os.ReadFile(path); !bytes.Equal(first, again) {
		t.Error("the next sync rewrote your file")
	}
}

func TestTheFirstSyncListsWhatAnOlderFileChanged(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "profiles")
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	mine := fixture(t, "gelbooru")
	mine.Hosts = []string{"mine.example"}
	writeFile(t, dir, "gelbooru", mine)
	writeFile(t, dir, "danbooru", fixture(t, "danbooru"))
	writeFile(t, dir, "mybooru", Profile{Family: FamilyGeneric, Auth: AuthNone})
	m, err := New(config.NewProvider(config.Default()), dir)
	if err != nil {
		t.Fatal(err)
	}
	if m.Synced() || !m.SyncDue("dev") {
		t.Fatal("no profile was synced yet")
	}
	if p, _ := m.Lookup("gelbooru"); !slices.Equal(p.Hosts, mine.Hosts) {
		t.Errorf("before the sync your file applies whole, hosts %v", p.Hosts)
	}
	if _, err := m.Sync(RegistryList{Sites: mappingtest.Profiles[Profile](t)}, "dev"); err != nil {
		t.Fatal(err)
	}
	if got := m.EditedFields("gelbooru"); !slices.Equal(got, []string{"hosts"}) || m.CustomProfile("danbooru") || !m.CustomProfile("mybooru") {
		t.Errorf("gelbooru edits %v, danbooru yours %v, mybooru yours %v", got, m.CustomProfile("danbooru"), m.CustomProfile("mybooru"))
	}
	if f, _ := readUserFile(filepath.Join(dir, "mybooru.json")); f.Edited != nil {
		t.Error("a site the registry does not list has nothing to list")
	}
}

func TestASaveEqualToTheRegistrysDeletesYourFile(t *testing.T) {
	m, dir := profilesMapper(t, nil)
	updated := fixture(t, "gelbooru")
	updated.Example = "https://gelbooru.com/index.php?page=post&s=view&id=1"
	syncSite(t, m, "gelbooru", updated)
	if err := m.SaveUserProfile("gelbooru", updated); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(filepath.Join(dir, "gelbooru.json")); !os.IsNotExist(err) {
		t.Errorf("stat = %v: a save equal to the registry's leaves no file", err)
	}
}

func TestTheLookupOrderGuardsReadTheRegistrys(t *testing.T) {
	cfg := config.Default()
	cfg.Sites = append(cfg.Sites, config.Site{Name: "newgrounds", LookupOrder: 9})
	m, dir := profilesMapper(t, cfg)
	mine := fixture(t, "newgrounds")
	mine.MD5Search = "https://www.newgrounds.com/search?md5={md5}"
	writeFile(t, dir, "newgrounds", mine)
	m.reload()
	if err := m.DeleteUserProfile("newgrounds"); err == nil {
		t.Error("the registry's profile has no md5 search: the reset is refused")
	}
	updated := fixture(t, "newgrounds")
	updated.MD5Search = mine.MD5Search
	syncSite(t, m, "newgrounds", updated)
	if err := m.DeleteUserProfile("newgrounds"); err != nil {
		t.Errorf("the registry's profile has one now: %v", err)
	}
	updated.MD5Search = ""
	if plan := syncSite(t, m, "newgrounds", updated); plan.Kept["newgrounds"] == "" || m.LookupURL("newgrounds", "aa") == "" {
		t.Errorf("a site in the order lost its md5 search: %+v", plan)
	}
}

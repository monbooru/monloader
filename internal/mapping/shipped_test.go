package mapping

import (
	"crypto/sha256"
	"encoding/json"
	"os"
	"path/filepath"
	"slices"
	"testing"

	"github.com/monbooru/monloader/internal/config"
)

func shippedMapper(t *testing.T, cfg *config.Config) (*Mapper, string) {
	t.Helper()
	root := t.TempDir()
	dir := filepath.Join(root, "profiles")
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	return newMapperDir(t, cfg, dir), dir
}

func release(t *testing.T, m *Mapper, site string) Profile {
	t.Helper()
	p, ok := m.builtin[site]
	if !ok {
		t.Fatalf("no shipped %s", site)
	}
	return p
}

func writeFile(t *testing.T, dir, site string, v any) {
	t.Helper()
	b, _ := json.MarshalIndent(v, "", "  ")
	if err := os.WriteFile(filepath.Join(dir, site+".json"), b, 0o644); err != nil {
		t.Fatal(err)
	}
}

func TestTheProfileInUseTakesYourEditedFieldsOverShipped(t *testing.T) {
	m, dir := shippedMapper(t, nil)
	rel := release(t, m, "gelbooru")
	updated := rel
	updated.Example = "https://gelbooru.com/index.php?page=post&s=view&id=1"
	updated.Hosts = []string{"img.gelbooru.com"}

	mine := rel
	mine.Auth = AuthCookies
	mine.Hosts = []string{"mine.example"}
	edited := []string{"auth", "hosts"}
	writeFile(t, dir, "gelbooru", userFile{Profile: mine, Edited: &edited})
	m.reload()
	if err := m.UpdateSite("gelbooru", updated); err != nil {
		t.Fatal(err)
	}
	p, _ := m.Lookup("gelbooru")
	for _, c := range []struct {
		field     string
		got, want any
	}{
		{"auth (yours)", p.Auth, AuthCookies},
		{"hosts (yours, whole)", p.Hosts, []string{"mine.example"}},
		{"example (the registry's)", p.Example, updated.Example},
		{"md5 search (shipped)", p.MD5Search, rel.MD5Search},
	} {
		if !jsonEqual(c.got, c.want) {
			t.Errorf("%s = %v, want %v", c.field, c.got, c.want)
		}
	}
	if got := m.EditedFields("gelbooru"); !slices.Equal(got, []string{"auth", "hosts"}) {
		t.Errorf("edited = %v", got)
	}
	if err := m.UseShipped("gelbooru", "hosts"); err != nil {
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

func TestAnOlderFileCountsWhatDiffersFromTheReleaseAsYours(t *testing.T) {
	m, dir := shippedMapper(t, nil)
	rel := release(t, m, "gelbooru")
	mine := rel
	mine.Auth = AuthCookies
	writeFile(t, dir, "gelbooru", mine)
	m.reload()
	updated := rel
	updated.Example = "https://gelbooru.com/index.php?page=post&s=view&id=1"
	if err := m.UpdateSite("gelbooru", updated); err != nil {
		t.Fatal(err)
	}
	p, _ := m.Lookup("gelbooru")
	if p.Auth != AuthCookies || p.Example != updated.Example {
		t.Errorf("in use = %+v: your auth and the registry's example", p)
	}
}

func TestABlankFileAndAnEmptyOlderTagBehaveAsToday(t *testing.T) {
	m, dir := shippedMapper(t, nil)
	writeFile(t, dir, "gelbooru", Profile{Family: FamilyGeneric, Kind: KindOther, Auth: AuthAPIRequired})
	mine := release(t, m, "gelbooru")
	mine.OlderTag = ""
	mine.Auth = AuthCookies
	writeFile(t, dir, "danbooru", userFile{Profile: release(t, m, "danbooru")})
	writeFile(t, dir, "gelbooru", mine)
	m.reload()
	if p, _ := m.Lookup("gelbooru"); p.OlderTag != "id:<{id}" {
		t.Errorf("older tag = %q, want the shipped one", p.OlderTag)
	}
	writeFile(t, dir, "gelbooru", Profile{Family: FamilyGeneric, Kind: KindOther, Auth: AuthAPIRequired})
	m.reload()
	if m.CustomProfile("gelbooru") {
		t.Error("a blank file is ignored where a shipped profile exists")
	}
}

func TestAnUpdateNeverRewritesYourFile(t *testing.T) {
	m, dir := shippedMapper(t, nil)
	mine := release(t, m, "gelbooru")
	mine.Auth = AuthCookies
	writeFile(t, dir, "gelbooru", mine)
	path := filepath.Join(dir, "gelbooru.json")
	before, _ := os.ReadFile(path)
	updated := release(t, m, "gelbooru")
	updated.Example = "https://gelbooru.com/index.php?page=post&s=view&id=1"
	if err := m.UpdateSite("gelbooru", updated); err != nil {
		t.Fatal(err)
	}
	after, _ := os.ReadFile(path)
	if sha256.Sum256(before) != sha256.Sum256(after) {
		t.Error("an update rewrote the file of the last release")
	}
}

func TestASaveEqualToTheNewShippedProfileDeletesYourFile(t *testing.T) {
	m, dir := shippedMapper(t, nil)
	updated := release(t, m, "gelbooru")
	updated.Example = "https://gelbooru.com/index.php?page=post&s=view&id=1"
	if err := m.UpdateSite("gelbooru", updated); err != nil {
		t.Fatal(err)
	}
	if err := m.SaveUserProfile("gelbooru", updated); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(filepath.Join(dir, "gelbooru.json")); !os.IsNotExist(err) {
		t.Errorf("stat = %v: a save equal to shipped(S) leaves no file", err)
	}
	if err := m.UpdateSite("gelbooru", release(t, m, "gelbooru")); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(filepath.Join(UpdatedDir(dir), "gelbooru.json")); !os.IsNotExist(err) {
		t.Error("the registry's copy equal to the release's is dropped")
	}
}

func TestTheLookupOrderGuardsReadShipped(t *testing.T) {
	cfg := config.Default()
	cfg.Sites = append(cfg.Sites, config.Site{Name: "newgrounds", LookupOrder: 9})
	m, dir := shippedMapper(t, cfg)
	mine := release(t, m, "newgrounds")
	mine.MD5Search = "https://www.newgrounds.com/search?md5={md5}"
	writeFile(t, dir, "newgrounds", mine)
	m.reload()
	if err := m.DeleteUserProfile("newgrounds"); err == nil {
		t.Error("the release's profile has no md5 search: the reset is refused")
	}
	updated := release(t, m, "newgrounds")
	updated.MD5Search = mine.MD5Search
	if err := m.UpdateSite("newgrounds", updated); err != nil {
		t.Fatal(err)
	}
	if err := m.DeleteUserProfile("newgrounds"); err != nil {
		t.Errorf("the registry's profile has one: %v", err)
	}
	updated.MD5Search = ""
	if err := m.UpdateSite("newgrounds", updated); err == nil {
		t.Error("an update that takes the md5 search from a site in the order is refused")
	}
}

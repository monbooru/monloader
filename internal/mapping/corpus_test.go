package mapping

import (
	"encoding/json"
	"os"
	"path/filepath"
	"reflect"
	"testing"

	"github.com/monbooru/monloader/internal/config"
)

type corpusCase struct {
	Name           string                       `json:"name"`
	Rules          map[string]string            `json:"rules,omitempty"`
	Blacklist      []string                     `json:"blacklist,omitempty"`
	DropCategories []string                     `json:"drop_categories,omitempty"`
	TagOverrides   []config.TagOverride         `json:"tag_overrides,omitempty"`
	RatingOverride []config.TagOverride         `json:"rating_overrides,omitempty"`
	SiteBlacklist  map[string][]string          `json:"site_blacklist,omitempty"`
	SiteRules      map[string]map[string]string `json:"site_rules,omitempty"`
	SiteCategories map[string]map[string]string `json:"site_categories,omitempty"`
	Post           map[string]any               `json:"post,omitempty"`
	PTR            []string                     `json:"ptr,omitempty"`
	Out            corpusOut                    `json:"out"`
}

type corpusOut struct {
	Tags     []string `json:"tags"`
	Withheld []string `json:"withheld"`
	Rating   string   `json:"rating,omitempty"`
	Skipped  string   `json:"skipped,omitempty"`
}

func readCorpus(t *testing.T) []corpusCase {
	t.Helper()
	b, err := os.ReadFile(filepath.Join("testdata", "corpus.json"))
	if err != nil {
		t.Fatal(err)
	}
	var v struct{ Cases []corpusCase }
	if err := json.Unmarshal(b, &v); err != nil || len(v.Cases) == 0 {
		t.Fatalf("corpus = %d cases, %v", len(v.Cases), err)
	}
	return v.Cases
}

func corpusMapper(t *testing.T, c corpusCase) *Mapper {
	t.Helper()
	withCustomCategories(t)
	cfg := config.Default()
	cfg.Tags.Rules = c.Rules
	cfg.Tags.Blacklist = c.Blacklist
	cfg.Tags.DropCategories = c.DropCategories
	cfg.TagOverrides = c.TagOverrides
	for _, o := range c.RatingOverride {
		cfg.RatingOverrides = append(cfg.RatingOverrides, config.RatingOverride(o))
	}
	for name, lines := range c.SiteBlacklist {
		if site := cfg.FindSite(name); site != nil {
			site.Blacklist = lines
		} else {
			cfg.Sites = append(cfg.Sites, config.Site{Name: name, Blacklist: lines})
		}
	}
	dir := t.TempDir()
	builtin, err := ShippedProfiles()
	if err != nil {
		t.Fatal(err)
	}
	edited := map[string]Profile{}
	profile := func(name string) Profile {
		if p, ok := edited[name]; ok {
			return p
		}
		if p, ok := builtin[name]; ok {
			return p
		}
		return genericProfile
	}
	for name, rules := range c.SiteRules {
		p := profile(name)
		p.TagRules = rules
		edited[name] = p
	}
	for name, cats := range c.SiteCategories {
		p := profile(name)
		p.CategoryOverrides = cats
		edited[name] = p
	}
	for name, p := range edited {
		b, err := json.Marshal(p)
		if err != nil {
			t.Fatal(err)
		}
		writeProfile(t, dir, name+".json", string(b))
	}
	return newMapperDir(t, cfg, dir)
}

func runCorpusCase(m *Mapper, c corpusCase) corpusOut {
	var out corpusOut
	if c.PTR != nil {
		out.Tags, out.Withheld = m.MapPTRWithheld(c.PTR)
		out.Skipped, _ = m.PTRBlacklisted(c.PTR)
	} else {
		pf := m.Map(c.Post)
		out.Tags, out.Withheld, out.Rating = pf.Tags, pf.WithheldTags, pf.Rating
		out.Skipped, _ = m.Blacklisted(c.Post)
	}
	if out.Tags == nil {
		out.Tags = []string{}
	}
	if out.Withheld == nil {
		out.Withheld = []string{}
	}
	return out
}

func TestMappingCorpus(t *testing.T) {
	for _, c := range readCorpus(t) {
		t.Run(c.Name, func(t *testing.T) {
			if got := runCorpusCase(corpusMapper(t, c), c); !reflect.DeepEqual(got, c.Out) {
				t.Errorf("got  %+v\nwant %+v", got, c.Out)
			}
		})
	}
}

func TestTheShippedProfilesLoadAsPinned(t *testing.T) {
	b, err := os.ReadFile(filepath.Join("testdata", "profiles.json"))
	if err != nil {
		t.Fatal(err)
	}
	var want map[string]Profile
	if err := json.Unmarshal(b, &want); err != nil {
		t.Fatal(err)
	}
	got, err := ShippedProfiles()
	if err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(got, want) {
		for name := range want {
			if !reflect.DeepEqual(got[name], want[name]) {
				t.Errorf("%s loads as %+v, pinned %+v", name, got[name], want[name])
			}
		}
		if len(got) != len(want) {
			t.Errorf("%d profiles, pinned %d", len(got), len(want))
		}
	}
}

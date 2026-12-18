package mapping

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"

	"github.com/monbooru/monloader/internal/config"
	"github.com/monbooru/monloader/internal/shared/contract"
)

// SetRule is one rule of a set's file: tag and rename, tag and drop,
// category and drop, or skip, for all sites or the one in Site; or, with
// Tagger, an auto-tagger's label to a category, a category and a name, or
// dropped, which monbooru applies.
type SetRule struct {
	Tagger   string `json:"tagger,omitempty"`
	Label    string `json:"label,omitempty"`
	Tag      string `json:"tag,omitempty"`
	Category string `json:"category,omitempty"`
	Rename   string `json:"rename,omitempty"`
	Drop     bool   `json:"drop,omitempty"`
	Skip     string `json:"skip,omitempty"`
	Site     string `json:"site,omitempty"`
}

// EditKind is the kind of rule an edit names.
func (r SetRule) EditKind() string {
	switch {
	case r.Tagger != "":
		return "tagger"
	case r.Skip != "":
		return "skip"
	case r.Category != "":
		return "category"
	case r.Drop:
		return "drop"
	}
	return "rename"
}

func (r SetRule) EditKey() string {
	if r.Tagger != "" {
		return r.Label
	}
	return r.Tag + r.Category + r.Skip
}

// EditSite is where an edit of the rule applies: its site, or its tagger.
func (r SetRule) EditSite() string {
	if r.Tagger != "" {
		return r.Tagger
	}
	return r.Site
}

// A loaded set keeps its tagger rules apart: monloader applies none of
// them, so its site rules are read without them.
type loadedSet struct {
	name    string
	rules   []SetRule
	taggers []SetRule
	problem string
}

type setCache struct {
	mu    sync.Mutex
	key   string
	sets  []loadedSet
	state map[string]string
}

// SetsDir is where the copies of added sets live, beside the profiles.
func SetsDir(profilesDir string) string {
	if profilesDir == "" {
		return ""
	}
	return filepath.Join(filepath.Dir(profilesDir), "rules")
}

// ruleSets reads the copies of the sets that are on, in their order, with
// the edits applied. A copy that is missing or does not parse is no list:
// SetProblem says why, and jobs go on without it.
func (m *Mapper) ruleSets() []loadedSet {
	refs := m.cfg.Current().RuleSets
	key := fmt.Sprintf("%q %v", m.setsDir, refs)
	m.sets.mu.Lock()
	defer m.sets.mu.Unlock()
	if key == m.sets.key {
		return m.sets.sets
	}
	var sets []loadedSet
	state := map[string]string{}
	for _, ref := range refs {
		s := loadedSet{name: ref.Name}
		all, problem := readSetCopy(m.setsDir, ref)
		s.problem = problem
		for _, r := range all {
			if r.Tagger != "" {
				s.taggers = append(s.taggers, r)
			} else {
				s.rules = append(s.rules, r)
			}
		}
		state[ref.Name] = s.problem
		if ref.On && s.problem == "" {
			sets = append(sets, s)
		}
	}
	m.sets.key, m.sets.sets, m.sets.state = key, sets, state
	return sets
}

// SetsPath is the folder of the added sets' copies.
func (m *Mapper) SetsPath() string { return m.setsDir }

// SetProblem is why an added set is not read, empty when it is.
func (m *Mapper) SetProblem(name string) string {
	m.ruleSets()
	m.sets.mu.Lock()
	defer m.sets.mu.Unlock()
	return m.sets.state[name]
}

// ReloadSets drops what was read, after a set's copy changed on disk.
func (m *Mapper) ReloadSets() {
	m.sets.mu.Lock()
	m.sets.key = ""
	m.sets.mu.Unlock()
}

func readSetCopy(dir string, ref config.RuleSet) ([]SetRule, string) {
	if dir == "" || !ValidCategoryName(ref.Name) {
		return nil, "no copy"
	}
	data, err := os.ReadFile(filepath.Join(dir, ref.Name+".json"))
	if err != nil {
		return nil, "its copy is missing"
	}
	var file struct {
		Rules []SetRule `json:"rules"`
	}
	if err := json.Unmarshal(data, &file); err != nil {
		return nil, "its copy is not JSON"
	}
	var rules []SetRule
	for _, r := range file.Rules {
		r, keep := applyEdits(r, ref.Edits)
		if keep && validSetRule(r) {
			rules = append(rules, r)
		}
	}
	return rules, ""
}

func applyEdits(r SetRule, edits []config.RuleEdit) (SetRule, bool) {
	i := slices.IndexFunc(edits, func(e config.RuleEdit) bool {
		return e.Kind == r.EditKind() && e.Site == r.EditSite() && e.Key == r.EditKey()
	})
	if i < 0 {
		return r, true
	}
	e := edits[i]
	switch {
	case e.Off:
		return r, false
	case r.Tagger != "":
	case r.Tag != "" && e.Drop:
		r.Rename, r.Drop = "", true
	case r.Tag != "" && e.Rename != "":
		r.Rename, r.Drop = e.Rename, false
	}
	return r, true
}

// validSetRule keeps a rule the checker would have refused out of a list,
// should a copy be edited by hand: a set never touches a rating.
func validSetRule(r SetRule) bool {
	switch {
	case r.Tagger != "":
		move := r.Category != "" && !r.Drop && slices.Contains(TagCategories, r.Category) &&
			(r.Rename == "" || CheckTagRules(map[string]string{"label": r.Rename}) == nil)
		drop := r.Drop && r.Category == "" && r.Rename == ""
		return r.Label != "" && contract.RatingRank(r.Label) < 0 && r.Tag == "" && r.Skip == "" && r.Site == "" && move != drop
	case r.Tag != "":
		return !strings.HasPrefix(r.Tag, "rating:") && !strings.HasPrefix(r.Rename, "rating:") &&
			CheckTagRules(map[string]string{r.Tag: r.Rename}) == nil
	case r.Category != "":
		return r.Drop && slices.Contains(TagCategories, r.Category)
	case r.Skip != "":
		_, bad := parseBlacklistRule(r.Skip)
		return bad == "" && !strings.HasPrefix(strings.TrimSpace(r.Skip), "#")
	}
	return false
}

func setTagRules(set loadedSet, site string) tagList {
	l := tagList{set: set.name, site: map[string]string{}, global: map[string]string{}}
	for _, r := range set.rules {
		if r.Tag == "" {
			continue
		}
		switch r.Site {
		case "":
			l.global[r.Tag] = r.Rename
		case site:
			l.site[r.Tag] = r.Rename
		}
	}
	return l
}

// setDrop is the set whose drop of a category applies, and the one site
// its rule names, if any.
type setDrop struct {
	set, site string
}

func (m *Mapper) setDrops(site string) (drops []string, from map[string]setDrop) {
	from = map[string]setDrop{}
	for _, set := range m.ruleSets() {
		for _, r := range set.rules {
			if r.Category != "" && (r.Site == "" || r.Site == site) && !slices.Contains(drops, r.Category) {
				drops = append(drops, r.Category)
				from[r.Category] = setDrop{set: set.name, site: r.Site}
			}
		}
	}
	return drops, from
}

type setSiteRule struct {
	set string
	SetRule
}

// setSiteRules are the rules of the sets that are on that name one site.
func (m *Mapper) setSiteRules() []setSiteRule {
	var out []setSiteRule
	for _, set := range m.ruleSets() {
		for _, r := range set.rules {
			if r.Site != "" {
				out = append(out, setSiteRule{set: set.name, SetRule: r})
			}
		}
	}
	return out
}

// SetTaggerRule is a tagger rule of a set that is on, named by its set.
type SetTaggerRule struct {
	Set string
	SetRule
}

// SetTaggerRules are the tagger rules of the sets that are on, in the
// sets' order, your edits applied: monbooru applies the first rule for a
// tagger's label.
func (m *Mapper) SetTaggerRules() []SetTaggerRule {
	var out []SetTaggerRule
	for _, set := range m.ruleSets() {
		for _, r := range set.taggers {
			out = append(out, SetTaggerRule{Set: set.name, SetRule: r})
		}
	}
	return out
}

// TaggerFound is a set's tagger rule for a label, with why monbooru does
// not apply it, empty when it does.
type TaggerFound struct {
	SetTaggerRule
	NotUsed string
}

// FindTaggerRules lists the tagger rules of the sets that are on for one
// label, in the sets' order: monbooru applies the first for each tagger.
func (m *Mapper) FindTaggerRules(label string) []TaggerFound {
	label = normalizeName(label)
	var out []TaggerFound
	first := map[string]string{}
	for _, r := range m.SetTaggerRules() {
		if label == "" || normalizeName(r.Label) != label {
			continue
		}
		f := TaggerFound{SetTaggerRule: r}
		if set, ok := first[r.Tagger]; ok {
			f.NotUsed = "set " + set + " is above it"
		} else {
			first[r.Tagger] = r.Set
		}
		out = append(out, f)
	}
	return out
}

// SetSites names every site a rule of a set that is on names.
func (m *Mapper) SetSites() []string {
	var out []string
	for _, set := range m.ruleSets() {
		for _, r := range set.rules {
			if r.Site != "" && !slices.Contains(out, r.Site) {
				out = append(out, r.Site)
			}
		}
	}
	slices.Sort(out)
	return out
}

// SetRuleCounts counts the site rules of the sets that are on, tagger
// rules aside: all of them, and those of each site they name.
func (m *Mapper) SetRuleCounts() map[string]int {
	bySite := map[string]int{}
	for _, set := range m.ruleSets() {
		for _, r := range set.rules {
			if r.Site != "" {
				bySite[r.Site]++
			}
		}
	}
	return bySite
}

// SetSkipCount counts the skip lines the sets that are on hold for one site.
func (m *Mapper) SetSkipCount(site string) int {
	n := 0
	for _, r := range m.setSiteRules() {
		if r.Skip != "" && r.Site == site {
			n++
		}
	}
	return n
}

func (m *Mapper) setSkips(site string) []blacklistRule {
	if site == config.SitePTR {
		return nil
	}
	var rules []blacklistRule
	for _, set := range m.ruleSets() {
		for _, r := range set.rules {
			if r.Skip == "" || (r.Site != "" && r.Site != site) {
				continue
			}
			rules = append(rules, setSkipLine(set.name, r)...)
		}
	}
	return rules
}

func setSkipLine(set string, r SetRule) []blacklistRule {
	rules := parseBlacklistRules("set "+set, []string{r.Skip})
	for i := range rules {
		rules[i].set, rules[i].setSite = set, r.Site
	}
	return rules
}

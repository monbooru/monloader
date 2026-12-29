package mapping

import (
	"fmt"
	"maps"
	"regexp"
	"slices"
	"strings"
	"sync"

	"github.com/monbooru/monwire/booru"
	"github.com/monbooru/monwire/loader"
	"github.com/monbooru/monwire/tagname"
)

// A comma is part of a name on space-joined sites (hello,_happy_world!), so it
// splits only when it ends every field but the last: realbooru's ", " join.
func parseTagField(v any) []string {
	switch t := v.(type) {
	case []any:
		out := make([]string, 0, len(t))
		for _, e := range t {
			// civitai sends each tag as an object carrying its name.
			if obj, ok := e.(map[string]any); ok {
				e = obj["name"]
			}
			if s, ok := e.(string); ok && s != "" {
				out = append(out, s)
			}
		}
		return out
	case string:
		fields := strings.Fields(t)
		for i, f := range fields {
			if i < len(fields)-1 && !strings.HasSuffix(f, ",") {
				return fields
			}
		}
		for i, f := range fields {
			fields[i] = strings.TrimSuffix(f, ",")
		}
		return fields
	default:
		return nil
	}
}

// Never split on spaces: a string credit is one name ("Nakatani Nio") or
// several joined with commas.
func parseNameField(v any) []string {
	if s, ok := v.(string); ok {
		var out []string
		for _, name := range strings.Split(s, ",") {
			if name = strings.TrimSpace(name); name != "" {
				out = append(out, name)
			}
		}
		return out
	}
	return parseTagField(v)
}

func tagSuffixes(meta map[string]any) []string {
	var out []string
	for k := range meta {
		if suffix, ok := strings.CutPrefix(k, "tags_"); ok && suffix != "" {
			out = append(out, suffix)
		}
	}
	slices.Sort(out)
	return out
}

// Manga extractors (nhentai, hitomi, mangadex, ...) publish categorized
// tags in these fields rather than tags_<category> keys.
var mangaTagFields = []struct {
	field, category string
}{
	{"artist", "artist"},
	{"artists", "artist"},
	{"author", "artist"},
	{"authors", "artist"},
	{"circle", "artist"},
	{"group", "artist"},
	{"characters", "character"},
	{"character", "character"},
	{"parody", "copyright"},
	{"parodies", "copyright"},
	{"genre", "general"},
	{"genres", "general"},
	{"type", "meta"},
}

// An empty category drops the tag: invalid and deprecated are not real tags.
var baseCategories = map[string]string{
	"general":     "general",
	"artist":      "artist",
	"character":   "character",
	"copyright":   "copyright",
	"meta":        "meta",
	"metadata":    "meta",
	"species":     "species",
	"medium":      "medium",
	"person":      "person",
	"year":        "year",
	"lore":        "meta",
	"contributor": "artist",
	"circle":      "artist",    // doujin circle
	"group":       "artist",    // doujin group
	"parody":      "copyright", // the parodied work
	"series":      "copyright", // the source work (e-hentai, schalenetwork)
	"studio":      "copyright", // animation / production studio (sankaku)
	"model":       "person",    // real-person model (realbooru and other photo boorus)
	"faults":      "meta",
	"invalid":     "",
	"deprecated":  "",
}

// pixiv's metadata-bookmark adds tags_bookmark beside a post's own flat list.
var extraTagSuffixes = map[string]bool{"bookmark": true}

func baseCategory(suffix string) (category string, keep bool) {
	cat, ok := baseCategories[suffix]
	if !ok {
		if isTagCategory(suffix) {
			return suffix, true
		}
		return "general", true
	}
	return cat, cat != ""
}

// An unrecognized prefix is an incidental colon: the tag stays whole, as
// general.
func splitNamespace(tag string) (category, name string, ok bool) {
	ns, rest, found := strings.Cut(tag, ":")
	if !found || rest == "" {
		return "", "", false
	}
	switch strings.ToLower(ns) {
	case "artist", "mangaka", "creator", "group", "circle":
		return "artist", rest, true
	case "character":
		return "character", rest, true
	case "copyright", "parody", "series", "game", "franchise", "studio":
		return "copyright", rest, true
	case "meta", "source":
		return "meta", rest, true
	case "medium":
		return "medium", rest, true
	case "general", "theme", "tag":
		return "general", rest, true
	}
	return "", "", false
}

// monbooru's categories beyond the built-ins, as far as a job or the settings
// page has seen them. A tag folds in places no mapper reaches, so they live
// here.
var (
	customCategoriesMu      sync.RWMutex
	customCategories        = map[string]bool{}
	customCategoriesLearned bool
)

func customCategory(name string) bool {
	customCategoriesMu.RLock()
	defer customCategoriesMu.RUnlock()
	return customCategories[name]
}

const EveryCategory = "*"

func ExpandDrops(drop []string) []string {
	if !slices.Contains(drop, EveryCategory) {
		return drop
	}
	customCategoriesMu.RLock()
	defer customCategoriesMu.RUnlock()
	out := slices.Concat(drop, TagCategories, slices.Collect(maps.Keys(customCategories)))
	out = slices.DeleteFunc(out, func(name string) bool { return name == EveryCategory })
	slices.Sort(out)
	return slices.Compact(out)
}

func isTagCategory(name string) bool {
	return name != "" && (validTagCategories[name] || customCategory(name))
}

func foldCategory(name string) bool {
	return slices.Contains(booru.BuiltinCategories, name) || customCategory(name)
}

// monbooru's own spelling, so a PTR spelling round-trips instead of minting
// a duplicate.
func normalizeTag(tag string) string { return tagname.NormalizeForm(tag, foldCategory) }

func normalizeName(name string) string { return tagname.Normalize(name) }

// A tag rule's key and target keep the *, which stands for any text.
const ruleKeeps = "*"

// The pre-widening charset: tags monbooru stored before the punctuation
// widening were never rewritten and must still match their raw PTR spelling.
var (
	legacyDisallowedTagChars = regexp.MustCompile(`[^a-z0-9_()!@#$.~+:?<>=^-]+`)
	underscoreRuns           = regexp.MustCompile(`_+`)
)

const legacyDecorationClass = "_()!@#$.~+:-"

// LegacyFoldTag returns the spelling an old pull stored for a raw tag: the
// old fold merged a disallowed character and its neighbouring spaces into
// one underscore run ("girls' frontline" -> "girls_frontline"). It is "" for
// a name monbooru refused then, which it holds under no spelling.
func LegacyFoldTag(tag string) string {
	tag = legacyDisallowedTagChars.ReplaceAllString(tag, "_")
	tag = underscoreRuns.ReplaceAllString(tag, "_")
	if strings.Trim(tag, legacyDecorationClass) == "" {
		return ""
	}
	return strings.Trim(tag, "_")
}

func NormalizeTag(tag string) string { return normalizeTag(tag) }

func NormalizeRuleKey(from string) string { return tagname.FoldForm(from, ruleKeeps, foldCategory) }

// NormalizeRuleTarget keeps a general: prefix, which normalizeTag folds away:
// as a rule's target it moves a tag out of its category, where a bare name
// renames it in place.
func NormalizeRuleTarget(to string) string {
	to = strings.TrimSpace(to)
	if prefix, rest, ok := strings.Cut(to, ":"); ok && strings.EqualFold(prefix, "general") {
		if name := tagname.FoldForm(rest, ruleKeeps, nil); name != "" {
			return "general:" + name
		}
		return ""
	}
	return tagname.FoldForm(to, ruleKeeps, foldCategory)
}

// CheckTagRules refuses what the mapper could not apply as written.
func CheckTagRules(rules map[string]string) error {
	for from, to := range rules {
		if from == "" || NormalizeRuleKey(from) != from {
			return fmt.Errorf("tag rule %q is not a normalized tag name", from)
		}
		stars := strings.Count(from, "*")
		_, name := splitRuleKey(from)
		switch {
		case stars > 1:
			return fmt.Errorf("tag rule %q has more than one *", from)
		case name == "*":
			return fmt.Errorf("tag rule %q matches every tag: a * needs some text beside it", from)
		case strings.Count(to, "*") > stars:
			if stars == 0 {
				return fmt.Errorf("tag rule %q has a * in its replacement and none in the tag", from)
			}
			return fmt.Errorf("tag rule %q has a replacement with more than one *", from)
		}
		if to != "" && NormalizeRuleTarget(to) != to {
			return fmt.Errorf("tag rule %q has a replacement that is not a normalized tag name", from)
		}
		if strings.HasPrefix(to, "rating:") && !strings.HasPrefix(from, "rating:") {
			return fmt.Errorf("tag rule %q turns a tag into a rating: the rating map sets the rating", from)
		}
	}
	return nil
}

func splitRuleKey(key string) (category, name string) {
	if cat, rest, found := strings.Cut(key, ":"); found && isTagCategory(cat) {
		return cat, rest
	}
	return "", key
}

// key is the rule that matched, empty when none did.
func matchTagRule(rules map[string]string, tag string) (after, key string) {
	return matchRule(rules, tag, true)
}

// In a set a bare key names a general tag: a Danbooru rename such as error ->
// artistic_error must leave the artist error alone.
func matchSetTagRule(rules map[string]string, tag string) (after, key string) {
	return matchRule(rules, tag, false)
}

// The full form is tried before the bare name, and a general tag
// containing a colon matches by its full form. A key holding a * is only
// read when no exact key names the tag.
func matchRule(rules map[string]string, tag string, bareAnyCategory bool) (after, key string) {
	if len(rules) == 0 {
		return tag, ""
	}
	prefix, name := "", tag
	if cat, rest, found := strings.Cut(tag, ":"); found && isTagCategory(cat) {
		prefix, name = cat, rest
	}
	bare := bareAnyCategory || prefix == ""
	repl, ok := rules[tag]
	key = tag
	if !ok && prefix != "" && bare {
		repl, ok = rules[name]
		key = name
	}
	if !ok {
		repl, key = patternRule(rules, tag, name, bare)
		ok = key != ""
	}
	switch {
	case !ok:
		return tag, ""
	case repl == "":
		return "", key
	}
	if cat, rest, found := strings.Cut(repl, ":"); found && isTagCategory(cat) && rest != "" {
		return normalizeTag(repl), key
	}
	if prefix != "" {
		return prefix + ":" + repl, key
	}
	return repl, key
}

// A list is your rules or one set's: inside it a site's rule wins over one
// for all sites. The lists are read in order and the first that matches a tag
// decides it, so a renamed tag is not looked up again.
type tagList struct {
	set          string
	site, global map[string]string
}

type tagRules struct{ lists []tagList }

func (r tagRules) yours() tagList { return r.lists[0] }

func (m *Mapper) rulesFor(site string, profile Profile) tagRules {
	r := tagRules{lists: []tagList{{site: profile.TagRules, global: m.globalTagRules()}}}
	for _, set := range m.ruleSets() {
		r.lists = append(r.lists, setTagRules(set, site))
	}
	return r
}

// A rule typed into monloader.toml that a save would refuse is left out.
func (m *Mapper) globalTagRules() map[string]string {
	valid := map[string]string{}
	for from, to := range m.cfg.Current().Tags.Rules {
		if CheckTagRules(map[string]string{from: to}) == nil {
			valid[from] = to
		}
	}
	return valid
}

func (r tagRules) apply(tag string) string {
	after, _, _, _ := r.matchSet(tag)
	return after
}

func (r tagRules) through(key, list, set string) bool {
	if key == "" || set != "" {
		return false
	}
	to := r.yours().global[key]
	if list == loader.ListSite {
		to = r.yours().site[key]
	}
	category, name, found := strings.Cut(to, ":")
	return found && isTagCategory(category) && name != ""
}

func (r tagRules) left(d dropLists, key, list, set string) []string {
	switch {
	case !r.through(key, list, set):
		return d.all
	case list == loader.ListSite:
		return nil
	}
	return d.own
}

// matchSet also names the set whose rule matched, empty for yours. A rating
// is matched against your rules only: a set could otherwise unrate what the
// PTR sends.
func (r tagRules) matchSet(tag string) (after, key, list, set string) {
	for i, l := range r.lists {
		if i > 0 && strings.HasPrefix(tag, "rating:") {
			break
		}
		match := matchTagRule
		if l.set != "" {
			match = matchSetTagRule
		}
		if after, key = match(l.site, tag); key != "" {
			return after, key, loader.ListSite, l.set
		}
		if after, key = match(l.global, tag); key != "" {
			return after, key, loader.ListGlobal, l.set
		}
	}
	return tag, "", "", ""
}

// The longest key wins, then the first in key order, so the answer never
// depends on the map's order.
func patternRule(rules map[string]string, tag, name string, bare bool) (repl, best string) {
	for key, to := range rules {
		head, tail, found := strings.Cut(key, "*")
		if !found || (best != "" && (len(key) < len(best) || (len(key) == len(best) && key > best))) {
			continue
		}
		subject := name
		if category, _ := splitRuleKey(key); category != "" {
			subject = tag
		} else if !bare {
			continue
		}
		if text, hit := starText(subject, head, tail); hit {
			best, repl = key, strings.ReplaceAll(to, "*", text)
		}
	}
	return repl, best
}

func starText(s, head, tail string) (string, bool) {
	if len(s) <= len(head)+len(tail) || !strings.HasPrefix(s, head) || !strings.HasSuffix(s, tail) {
		return "", false
	}
	return s[len(head) : len(s)-len(tail)], true
}

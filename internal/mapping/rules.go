package mapping

import (
	"cmp"
	"slices"
	"strings"

	"github.com/monbooru/monloader/internal/config"
	"github.com/monbooru/monwire/loader"
	"github.com/monbooru/monwire/tagname"
)

// TagRules answers for the sites named, in that order. The PTR's own
// blacklist is the only one that reads its answers.
func (m *Mapper) TagRules(category, name string, sites []string) loader.TagRules {
	tag := normalizeTag(tagname.Form(category, name))
	drop := m.cfg.Current().Tags.DropCategories
	if sets, _ := m.setDrops(""); len(sets) > 0 {
		drop = slices.Concat(drop, sets)
	}
	out := loader.TagRules{Tag: name, Category: category, CategoryKept: !categoryDropped(drop, tag), Sites: []loader.TagRule{}}
	if tag == "" {
		return out
	}
	for _, site := range sites {
		profile := m.profileFor(site)
		r := loader.TagRule{Site: site, Rule: loader.RuleNone}
		rules := m.rulesFor(site, profile)
		after, key, list, set := rules.matchSet(tag)
		if after != tag {
			r.RuleKey, r.RuleList, r.RuleSet = key, list, set
		}
		switch {
		case after == "":
			r.Rule = loader.RuleDrop
		case after != tag:
			r.Target = after
			r.Rule = loader.RuleRename
			if splitPostTag(after).category != splitPostTag(tag).category {
				r.Rule = loader.RuleMove
			}
		}
		drops := m.dropLists(site)
		siteDrops := rules.left(drops, key, list, set)
		r.Kept = after != "" && !categoryDropped(siteDrops, after)
		if cat := droppedCategory(siteDrops, after); cat != "" && after != "" && !slices.Contains(m.cfg.Current().DropCategoriesFor(site), cat) {
			_, from := m.setDrops(site)
			r.CategorySet = from[cat].set
		}
		for _, rule := range m.blacklistRules(site) {
			if site == config.SitePTR && rule.list == loader.ListGlobal {
				continue
			}
			cond, named := rule.condition(splitPostTag(tag))
			if !named && after != "" {
				cond, named = rule.condition(splitPostTag(after))
			}
			if named {
				r.Blacklist = loader.ListSite
				if rule.list == loader.ListGlobal || (rule.set != "" && rule.setSite == "") {
					r.Blacklist = loader.ListGlobal
				}
				r.BlacklistSet = rule.set
				r.BlacklistLine = rule.text
				r.BlacklistCondition = &cond
				break
			}
		}
		for from, to := range profile.CategoryOverrides {
			if to == category {
				r.MappedFrom = append(r.MappedFrom, from)
			}
		}
		slices.Sort(r.MappedFrom)
		for _, l := range rules.lists {
			via := func(want string) func(string) string {
				return func(c string) string {
					if after, _, list, set := rules.matchSet(c); list == want && set == l.set {
						return after
					}
					return c
				}
			}
			r.RenamedFrom = append(r.RenamedFrom, renamedInto(l.site, via(loader.ListSite), category, tag)...)
			r.RenamedFromGlobal = append(r.RenamedFromGlobal, renamedInto(l.global, via(loader.ListGlobal), category, tag)...)
		}
		r.RenamedFrom, r.RenamedFromGlobal = uniq(r.RenamedFrom), uniq(r.RenamedFromGlobal)
		stopped := false
		if r.Rule == loader.RuleNone && !r.Kept {
			r.RenamedKept, stopped = rules.renamedKept(drops, category, tag)
		}
		if r.RuleList == "" && (stopped || r.Kept != m.keptForAllSites(tag)) {
			r.RuleList = loader.ListSite
			r.RenamedFrom, r.RenamedFromGlobal = uniq(slices.Concat(r.RenamedFrom, r.RenamedFromGlobal)), nil
		}
		out.Sites = append(out.Sites, r)
	}
	return out
}

// renamedKept says whether a rule of yours lands a name in the tag through its
// category's drop, and whether the site's own drop stops one for all sites.
func (r tagRules) renamedKept(d dropLists, category, tag string) (kept, stopped bool) {
	yours := r.yours()
	for list, rules := range map[string]map[string]string{loader.ListSite: yours.site, loader.ListGlobal: yours.global} {
		via := func(c string) string {
			if after, _, from, set := r.matchSet(c); from == list && set == "" {
				return after
			}
			return c
		}
		for key, to := range rules {
			switch {
			case !r.through(key, list, "") || len(renamedInto(map[string]string{key: to}, via, category, tag)) == 0:
			case categoryDropped(r.left(d, key, list, ""), tag):
				stopped = true
			default:
				kept = true
			}
		}
	}
	return kept, stopped
}

// A bare rule key matches the name in any category, so it is tried as the
// tag's category and as general, the two a site would file it under.
func renamedInto(rules map[string]string, apply func(string) string, category, tag string) []string {
	var from []string
	for key, to := range rules {
		if to == "" {
			continue
		}
		if strings.Contains(key, "*") {
			if src := patternSource(apply, key, to, category, tag); src != "" {
				from = append(from, src)
			}
			continue
		}
		candidates := []string{key}
		if prefix, _, found := strings.Cut(key, ":"); !found || !isTagCategory(prefix) {
			candidates = []string{tagname.Form(category, key), key}
		}
		for _, c := range candidates {
			if c = normalizeTag(c); c != tag && apply(c) == tag {
				from = append(from, key)
				break
			}
		}
	}
	slices.Sort(from)
	return from
}

// The spelling a key with a * turns into the tag, rebuilt from the text the
// target's * holds; a target with no * leaves nothing to rebuild from, so the
// key itself is named.
func patternSource(apply func(string) string, key, to, category, tag string) string {
	keyCategory, keyName := splitRuleKey(key)
	made := to
	if cat, rest, found := strings.Cut(to, ":"); !found || !isTagCategory(cat) || rest == "" {
		made = tagname.Form(cmp.Or(keyCategory, category), to)
	} else if cat == "general" {
		made = rest
	}
	head, tail, found := strings.Cut(made, "*")
	if !found {
		if made == tag {
			return key
		}
		return ""
	}
	text, hit := starText(tag, head, tail)
	if !hit {
		return ""
	}
	src := strings.ReplaceAll(keyName, "*", text)
	for _, c := range []string{tagname.Form(cmp.Or(keyCategory, category), src), src} {
		if c != tag && apply(c) == tag {
			return tagname.Form(cmp.Or(keyCategory, "general"), src)
		}
	}
	return ""
}

func uniq(list []string) []string {
	slices.Sort(list)
	return slices.Compact(list)
}

// keptForAllSites is what the lists for all sites alone make of a tag: the
// rules and drops no site of its own changes.
func (m *Mapper) keptForAllSites(tag string) bool {
	r := tagRules{lists: []tagList{{global: m.globalTagRules()}}}
	drop := slices.Clone(m.cfg.Current().Tags.DropCategories)
	for _, set := range m.ruleSets() {
		r.lists = append(r.lists, setTagRules(set, ""))
		for _, rule := range set.rules {
			if rule.Category != "" && rule.Site == "" && !slices.Contains(drop, rule.Category) {
				drop = append(drop, rule.Category)
			}
		}
	}
	after, key, list, set := r.matchSet(tag)
	return after != "" && !categoryDropped(r.left(dropLists{all: drop}, key, list, set), after)
}

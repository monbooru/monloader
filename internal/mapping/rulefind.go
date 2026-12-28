package mapping

import (
	"cmp"
	"slices"
	"strings"

	"github.com/monbooru/monloader/internal/config"
	"github.com/monbooru/monwire/loader"
)

const (
	RuleKindRename   = "rename"
	RuleKindDrop     = "drop"
	RuleKindCategory = "category"
	RuleKindSkip     = "skip"
)

type RuleFound struct {
	Set     string
	Kind    string
	Key     string
	Target  string
	Site    string
	Used    bool
	NotUsed string
	// Edited is a set's rule you renamed or made a drop.
	Edited bool
}

type RulesFound struct {
	Tag       string
	Site      string
	Sent      string
	Skipped   string
	SkipTerms int
	Rules     []RuleFound
}

// FindRules answers the Rules page's box for one tag: what the site, or every
// site when site is empty, sends for it, then each rule of yours that matches
// it, the one used first. With no site, a rule for one site is not used.
func (m *Mapper) FindRules(tag, site string) RulesFound {
	tag = normalizeTag(tag)
	out := RulesFound{Tag: tag, Site: site}
	if tag == "" {
		return out
	}
	global := m.globalTagRules()
	ownSites := m.ruleSites()
	if site != "" && !slices.Contains(ownSites, site) {
		ownSites = append(ownSites, site)
	}
	var own *RuleFound
	for _, s := range ownSites {
		if site != "" && s != site {
			continue
		}
		after, key := matchTagRule(m.profileFor(s).TagRules, tag)
		if key == "" {
			continue
		}
		r := RuleFound{Kind: ruleKind(after), Key: key, Target: after, Site: s, Used: site != ""}
		if site == "" {
			r.NotUsed = onlyOn(s)
		}
		out.Rules = append(out.Rules, r)
		if s == site {
			own = &out.Rules[len(out.Rules)-1]
		}
	}
	after := tag
	if gAfter, key := matchTagRule(global, tag); key != "" {
		r := RuleFound{Kind: ruleKind(gAfter), Key: key, Target: gAfter, Used: own == nil}
		if own != nil {
			r.NotUsed = site + "'s own rule is above it"
		} else {
			after = gAfter
		}
		out.Rules = append(out.Rules, r)
	}
	if own != nil {
		after = own.Target
	}
	for _, set := range m.ruleSets() {
		for _, rule := range set.rules {
			if rule.Tag == "" || (site != "" && rule.Site != "" && rule.Site != site) {
				continue
			}
			target, key := matchSetTagRule(map[string]string{rule.Tag: rule.Rename}, tag)
			if key == "" {
				continue
			}
			r := RuleFound{Set: set.name, Kind: ruleKind(target), Key: key, Target: target, Site: rule.Site, Edited: m.setTagRuleEdited(set.name, rule)}
			r.NotUsed = m.setRuleShadow(set.name, rule, tag, site)
			switch {
			case r.NotUsed != "":
			case site == "" && rule.Site != "":
				r.NotUsed = onlyOn(rule.Site)
			default:
				r.Used = true
				if own == nil && after == tag {
					after = target
				}
			}
			out.Rules = append(out.Rules, r)
		}
	}
	cfg := m.cfg.Current()
	dropped, passed := "", ""
	if after != "" {
		rules := m.rulesFor(site, m.profileFor(site))
		_, key, list, set := rules.matchSet(tag)
		drops := m.dropLists(site)
		if dropped = droppedCategory(rules.left(drops, key, list, set), after); dropped == "" {
			passed = droppedCategory(drops.all, after)
		}
	}
	if category := cmp.Or(dropped, passed); category != "" {
		r := RuleFound{Kind: RuleKindCategory, Key: category, Used: dropped != ""}
		if passed != "" {
			r.NotUsed = "your rule names " + splitPostTag(after).category
		}
		switch {
		case slices.Contains(cfg.Tags.DropCategories, category):
		case slices.Contains(cfg.DropCategoriesFor(site), category):
			r.Site = site
		default:
			_, from := m.setDrops(site)
			r.Set, r.Site = from[category].set, from[category].site
		}
		out.Rules = append(out.Rules, r)
	}
	if site == "" && after != "" {
		for _, s := range cfg.Sites {
			for _, cat := range s.DropCategories {
				if droppedCategory([]string{cat}, after) != "" {
					out.Rules = append(out.Rules, RuleFound{Kind: RuleKindCategory, Key: cat, Site: s.Name, NotUsed: onlyOn(s.Name)})
				}
			}
		}
		for _, r := range m.setSiteRules() {
			if r.Category != "" && droppedCategory([]string{r.Category}, after) != "" {
				out.Rules = append(out.Rules, RuleFound{Set: r.set, Kind: RuleKindCategory, Key: r.Category, Site: r.Site, NotUsed: onlyOn(r.Site)})
			}
		}
	}
	if dropped != "" {
		after = ""
	}
	out.Sent = after
	skips := append(m.skipRules(site), m.setSkips(site)...)
	if site == "" {
		for _, r := range m.setSiteRules() {
			if r.Skip != "" {
				skips = append(skips, setSkipLine(r.set, r.SetRule)...)
			}
		}
	}
	for _, rule := range skips {
		if rule.names(splitPostTag(tag)) || (out.Sent != "" && rule.names(splitPostTag(out.Sent))) {
			r := RuleFound{Kind: RuleKindSkip, Key: rule.text, Used: true, Set: rule.set}
			switch {
			case rule.set != "":
				r.Site = rule.setSite
			case rule.list != loader.ListGlobal:
				r.Site = rule.list
			}
			if site == "" && r.Site != "" {
				r.Used, r.NotUsed = false, onlyOn(r.Site)
			} else if out.Skipped == "" || (out.SkipTerms > 1 && len(rule.tokens) == 1) {
				out.Skipped, out.SkipTerms = rule.text, len(rule.tokens)
			}
			out.Rules = append(out.Rules, r)
		}
	}
	return out
}

func onlyOn(site string) string { return "only on " + site }

// setTagRuleEdited is whether an edit of yours renames a set's tag rule or
// makes it a drop: the edit keeps the kind the registry's rule had.
func (m *Mapper) setTagRuleEdited(set string, rule SetRule) bool {
	for _, ref := range m.cfg.Current().RuleSets {
		if ref.Name != set {
			continue
		}
		return slices.ContainsFunc(ref.Edits, func(e config.RuleEdit) bool {
			return !e.Off && (e.Kind == RuleKindRename || e.Kind == RuleKindDrop) && e.Site == rule.Site && e.Key == rule.Tag
		})
	}
	return false
}

func ruleKind(after string) string {
	if after == "" {
		return RuleKindDrop
	}
	return RuleKindRename
}

func (m *Mapper) ruleSites() []string {
	var out []string
	for name, p := range m.view().profiles {
		if len(p.TagRules) > 0 {
			out = append(out, name)
		}
	}
	slices.Sort(out)
	return out
}

// The PTR reads only its own list; every site reads the global one first.
func (m *Mapper) skipRules(site string) []blacklistRule {
	cfg := m.cfg.Current()
	var rules []blacklistRule
	if site != config.SitePTR {
		rules = parseBlacklistRules(loader.ListGlobal, cfg.Tags.Blacklist)
	}
	for _, s := range cfg.Sites {
		if (site == "" && s.Name != config.SitePTR) || s.Name == site {
			rules = append(rules, parseBlacklistRules(s.Name, s.Blacklist)...)
		}
	}
	return rules
}

func (m *Mapper) SiteTagRules(site string) map[string]string {
	return m.profileFor(site).TagRules
}

func (m *Mapper) RuleSites() []string { return m.ruleSites() }

func SkipLineProblem(line string) string {
	if _, bad := parseBlacklistRule(line); bad != "" {
		return bad + " is not a tag, a category:name or a rating"
	}
	return ""
}

// SkipLineRequiresNothing is a skip line made only of exclusions, which
// holds on every post that has none of its tags.
func SkipLineRequiresNothing(line string) bool {
	rule, bad := parseBlacklistRule(line)
	return bad == "" && len(rule.tokens) > 0 && !slices.ContainsFunc(rule.tokens, func(t blacklistToken) bool { return !t.negate })
}

// SkipLineMatchesEvery is a skip line whose only tag to have is a *.
func SkipLineMatchesEvery(line string) bool {
	rule, bad := parseBlacklistRule(line)
	return bad == "" && !SkipLineRequiresNothing(line) && len(rule.tokens) > 0 && !slices.ContainsFunc(rule.tokens, func(t blacklistToken) bool {
		return !t.negate && (t.category != "" || strings.Trim(t.pattern, "*") != "" || t.rating != "")
	})
}

// setRuleShadow says why a set's tag rule is not the one used on the tag
// for its site, or for the site asked; empty when it is.
func (m *Mapper) setRuleShadow(set string, rule SetRule, tag, site string) string {
	on := rule.Site
	if on == "" {
		on = site
	}
	_, key, _, by := m.rulesFor(on, m.profileFor(on)).matchSet(tag)
	switch {
	case by == set && key == rule.Tag:
		return ""
	case key == "" && strings.HasPrefix(rule.Tag, "rating:"):
		return "a set never touches a rating"
	case key == "":
		return "the rule is not valid"
	case by == "":
		return "your rule is above it"
	case by == set:
		return "its rule for " + on + " is above it"
	}
	return "set " + by + " is above it"
}

// SetRuleUse says why a rule of an added set does not apply now, empty
// when it does.
func (m *Mapper) SetRuleUse(set string, rule SetRule) string {
	switch {
	case rule.Tagger != "":
		for _, t := range m.SetTaggerRules() {
			if t.Tagger == rule.Tagger && t.Label == rule.Label {
				if t.Set != set {
					return "set " + t.Set + " is above it"
				}
				break
			}
		}
		return ""
	case rule.Tag != "":
		return m.setRuleShadow(set, rule, rule.Tag, rule.Site)
	case rule.Category != "":
		if dropEntry(m.cfg.Current().DropCategoriesFor(rule.Site), rule.Category) != "" {
			return "your rules drop it already"
		}
		if _, from := m.setDrops(rule.Site); from[rule.Category].set != set {
			return "set " + from[rule.Category].set + " drops it first"
		}
	}
	return ""
}

// SetRules is an added set's rules as its copy holds them, before your
// edits.
func (m *Mapper) SetRules(name string) []SetRule {
	for _, ref := range m.cfg.Current().RuleSets {
		if ref.Name == name {
			rules, _ := readSetCopy(m.setsDir, config.RuleSet{Name: ref.Name})
			return rules
		}
	}
	return nil
}

func (m *Mapper) SetRulesEdited(name string) []SetRule {
	for _, ref := range m.cfg.Current().RuleSets {
		if ref.Name == name {
			rules, _ := readSetCopy(m.setsDir, ref)
			return rules
		}
	}
	return nil
}

package mapping

import (
	"slices"
	"strings"

	"github.com/monbooru/monloader/internal/config"
	"github.com/monbooru/monloader/internal/shared/contract"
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
}

type RulesFound struct {
	Tag     string
	Site    string
	Sent    string
	Skipped string
	Rules   []RuleFound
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
			target, key := matchTagRule(map[string]string{rule.Tag: rule.Rename}, tag)
			if key == "" {
				continue
			}
			r := RuleFound{Set: set.name, Kind: ruleKind(target), Key: key, Target: target, Site: rule.Site}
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
	drop := m.DropCategoriesFor(site)
	if cat := droppedCategory(drop, after); cat != "" && after != "" {
		r := RuleFound{Kind: RuleKindCategory, Key: cat, Used: true}
		if !slices.Contains(m.cfg.Current().Tags.DropCategories, cat) {
			r.Site = site
		}
		if !slices.Contains(m.cfg.Current().DropCategoriesFor(site), cat) {
			_, from := m.setDrops(site)
			r.Set = from[cat]
		}
		out.Rules = append(out.Rules, r)
		after = ""
	}
	out.Sent = after
	for _, rule := range append(m.skipRules(site), m.setSkips(site)...) {
		if rule.names(splitPostTag(tag)) || (out.Sent != "" && rule.names(splitPostTag(out.Sent))) {
			r := RuleFound{Kind: RuleKindSkip, Key: rule.text, Used: true, Set: rule.set}
			switch {
			case rule.set != "" && rule.forSite:
				r.Site = site
			case rule.set == "" && rule.list != contract.ListGlobal:
				r.Site = rule.list
			}
			if site == "" && r.Site != "" {
				r.Used, r.NotUsed = false, onlyOn(r.Site)
			} else if out.Skipped == "" {
				out.Skipped = rule.text
			}
			out.Rules = append(out.Rules, r)
		}
	}
	return out
}

func onlyOn(site string) string { return "only on " + site }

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
		rules = parseBlacklistRules(contract.ListGlobal, cfg.Tags.Blacklist)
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
		return strings.TrimSpace(bad) + " is not a tag, a category:name or a rating"
	}
	return ""
}

// SkipLineRequiresNothing is a skip line made only of exclusions, which
// holds on every post that has none of its tags.
func SkipLineRequiresNothing(line string) bool {
	rule, bad := parseBlacklistRule(line)
	return bad == "" && len(rule.tokens) > 0 && !slices.ContainsFunc(rule.tokens, func(t blacklistToken) bool { return !t.negate })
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
		if slices.Contains(m.cfg.Current().DropCategoriesFor(rule.Site), rule.Category) {
			return "your rules drop it already"
		}
		if _, from := m.setDrops(rule.Site); from[rule.Category] != set {
			return "set " + from[rule.Category] + " drops it first"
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

// SetRulesEdited is an added set's rules with your edits applied.
func (m *Mapper) SetRulesEdited(name string) []SetRule {
	for _, ref := range m.cfg.Current().RuleSets {
		if ref.Name == name {
			rules, _ := readSetCopy(m.setsDir, ref)
			return rules
		}
	}
	return nil
}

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
// it, the one used first.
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
		r := RuleFound{Kind: ruleKind(after), Key: key, Target: after, Site: s, Used: true}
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
	drop := m.DropCategoriesFor(site)
	if cat := droppedCategory(drop, after); cat != "" && after != "" {
		where := ""
		if !slices.Contains(m.cfg.Current().Tags.DropCategories, cat) {
			where = site
		}
		out.Rules = append(out.Rules, RuleFound{Kind: RuleKindCategory, Key: cat, Site: where, Used: true})
		after = ""
	}
	out.Sent = after
	for _, rule := range m.skipRules(site) {
		if rule.names(splitPostTag(tag)) || (out.Sent != "" && rule.names(splitPostTag(out.Sent))) {
			r := RuleFound{Kind: RuleKindSkip, Key: rule.text, Used: true}
			if rule.list != contract.ListGlobal {
				r.Site = rule.list
			}
			if out.Skipped == "" {
				out.Skipped = rule.text
			}
			out.Rules = append(out.Rules, r)
		}
	}
	return out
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

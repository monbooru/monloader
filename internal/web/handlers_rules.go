package web

import (
	"fmt"
	"maps"
	"net/http"
	"slices"
	"strings"

	"github.com/monbooru/monloader/internal/config"
	"github.com/monbooru/monloader/internal/mapping"
	"github.com/monbooru/monloader/internal/shared/contract"
)

type ruleRow struct {
	Match, Action, Target, Site string
	Comment                     bool
	NotUsed                     string
	Warn                        string
	Orig                        string
}

func (r ruleRow) key() string {
	return strings.Join([]string{r.Action, r.Site, r.Match, r.Target}, "\x1f")
}

// Your rules as rows, grouped by site with the site's own first: inside a
// list a rule for the site wins over one for all sites.
func (s *Server) ruleRows() []ruleRow {
	cfg := s.cfg.Current()
	bySite := map[string][]ruleRow{}
	add := func(site string, r ruleRow) {
		r.Site = site
		if r.NotUsed != "" {
			r.Orig = r.key()
		}
		bySite[site] = append(bySite[site], r)
	}
	tagRules := func(site string, rules map[string]string) {
		for _, from := range slices.Sorted(maps.Keys(rules)) {
			r := ruleRow{Match: from, Action: mapping.RuleKindRename, Target: rules[from]}
			if r.Target == "" {
				r.Action = mapping.RuleKindDrop
			}
			if err := mapping.CheckTagRules(map[string]string{from: rules[from]}); err != nil {
				r.NotUsed = err.Error()
			}
			add(site, r)
		}
	}
	drops := func(site string, names []string) {
		for _, name := range names {
			r := ruleRow{Match: name, Action: mapping.RuleKindCategory}
			if !mapping.ValidTagCategoryName(name) {
				r.NotUsed = fmt.Sprintf("%q names no tag category", name)
			}
			add(site, r)
		}
	}
	skips := func(site string, lines []string) {
		for _, line := range lines {
			r := ruleRow{Match: line, Action: mapping.RuleKindSkip}
			switch {
			case strings.HasPrefix(strings.TrimSpace(line), "#"):
				r.Comment = true
			case mapping.SkipLineProblem(line) != "":
				r.NotUsed = mapping.SkipLineProblem(line)
			case mapping.SkipLineRequiresNothing(line):
				r.Warn = "skips every post with none of these tags: " + skipNeedsATag
			}
			add(site, r)
		}
	}
	for _, site := range s.mapper.RuleSites() {
		tagRules(site, s.mapper.SiteTagRules(site))
	}
	for _, site := range cfg.Sites {
		drops(site.Name, site.DropCategories)
		skips(site.Name, site.Blacklist)
	}
	tagRules("", cfg.Tags.Rules)
	drops("", cfg.Tags.DropCategories)
	skips("", cfg.Tags.Blacklist)
	var rows []ruleRow
	for _, site := range slices.Sorted(maps.Keys(bySite)) {
		if site != "" {
			rows = append(rows, bySite[site]...)
		}
	}
	return append(rows, bySite[""]...)
}

func postedRuleRows(r *http.Request) []ruleRow {
	var rows []ruleRow
	f := r.Form
	for i, action := range f["r_action"] {
		at := func(name string) string {
			if v := f[name]; i < len(v) {
				return strings.TrimSpace(v[i])
			}
			return ""
		}
		row := ruleRow{Action: action, Match: at("r_match"), Target: at("r_target"), Site: at("r_site"), Orig: at("r_orig")}
		row.Comment = action == "comment"
		rows = append(rows, row)
	}
	return rows
}

type ruleSave struct {
	globalRules map[string]string
	siteRules   map[string]map[string]string
	globalDrop  []string
	siteDrop    map[string][]string
	globalSkip  []string
	siteSkip    map[string][]string
}

const skipNeedsATag = "a skip rule needs at least one tag the post must have"

// A row left as it was keeps its stored text, a refused one included; any
// other row must pass the checks a save makes today. A stored skip line made
// only of exclusions still loads and saves: it was accepted before.
func readRuleRows(rows []ruleRow, notUsed, stored map[string]bool) (ruleSave, error) {
	out := ruleSave{siteRules: map[string]map[string]string{}, siteDrop: map[string][]string{}, siteSkip: map[string][]string{}}
	for i, row := range rows {
		n := i + 1
		if row.Comment {
			row.Action = mapping.RuleKindSkip
		}
		if row.Match == "" && !row.Comment {
			continue
		}
		if row.Site != "" && !mapping.ValidCategoryName(row.Site) {
			return out, fmt.Errorf("row %d: %q is not a site name", n, row.Site)
		}
		kept := row.Orig != "" && row.Orig == row.key() && notUsed[row.Orig]
		switch row.Action {
		case mapping.RuleKindRename, mapping.RuleKindDrop:
			from, to := row.Match, row.Target
			if !kept {
				from, to = mapping.NormalizeRuleKey(row.Match), mapping.NormalizeRuleTarget(row.Target)
				if row.Action == mapping.RuleKindDrop {
					to = ""
				} else if to == "" {
					return out, fmt.Errorf("row %d: rename %s to what?", n, row.Match)
				}
				if err := mapping.CheckTagRules(map[string]string{from: to}); err != nil {
					return out, fmt.Errorf("row %d: %w", n, err)
				}
			}
			rules := out.globalRules
			if row.Site != "" {
				rules = out.siteRules[row.Site]
			}
			if _, dup := rules[from]; dup {
				return out, fmt.Errorf("row %d: a rule for %s is already above it", n, from)
			}
			if rules == nil {
				rules = map[string]string{}
			}
			rules[from] = to
			if row.Site == "" {
				out.globalRules = rules
			} else {
				out.siteRules[row.Site] = rules
			}
		case mapping.RuleKindCategory:
			if !kept && !mapping.ValidTagCategoryName(row.Match) {
				return out, fmt.Errorf("row %d: %q names no tag category", n, row.Match)
			}
			if row.Site == "" {
				out.globalDrop = appendNew(out.globalDrop, row.Match)
			} else {
				out.siteDrop[row.Site] = appendNew(out.siteDrop[row.Site], row.Match)
			}
		case mapping.RuleKindSkip:
			if !kept && !row.Comment {
				if problem := mapping.SkipLineProblem(row.Match); problem != "" {
					return out, fmt.Errorf("row %d: %s", n, problem)
				}
				if !stored[row.key()] && mapping.SkipLineRequiresNothing(row.Match) {
					return out, fmt.Errorf("row %d: %s", n, skipNeedsATag)
				}
			}
			if row.Site == "" {
				out.globalSkip = append(out.globalSkip, row.Match)
			} else {
				out.siteSkip[row.Site] = append(out.siteSkip[row.Site], row.Match)
			}
		default:
			return out, fmt.Errorf("row %d: unknown action %q", n, row.Action)
		}
	}
	return out, nil
}

func appendNew(list []string, name string) []string {
	if slices.Contains(list, name) {
		return list
	}
	return append(list, name)
}

func (s *Server) saveRules(w http.ResponseWriter, r *http.Request) {
	notUsed, stored := map[string]bool{}, map[string]bool{}
	for _, row := range s.ruleRows() {
		if row.Orig != "" {
			notUsed[row.Orig] = true
		}
		stored[row.key()] = true
	}
	s.customCategories(r)
	save, err := readRuleRows(postedRuleRows(r), notUsed, stored)
	if err != nil {
		s.refuseSave(w, r, err.Error()+" - nothing was saved.")
		return
	}
	sites := map[string]bool{}
	for _, site := range s.mapper.RuleSites() {
		sites[site] = true
	}
	for site := range save.siteRules {
		sites[site] = true
	}
	for site := range sites {
		p := s.profileForRules(site)
		p.TagRules = save.siteRules[site]
		if err := s.mapper.CheckUserProfile(site, p); err != nil {
			s.refuseSave(w, r, site+": "+err.Error()+" - nothing was saved.")
			return
		}
	}
	err = s.cfg.Update(func(c *config.Config) error {
		c.Tags.Rules = save.globalRules
		c.Tags.DropCategories = save.globalDrop
		c.Tags.Blacklist = save.globalSkip
		for i := range c.Sites {
			c.Sites[i].DropCategories = save.siteDrop[c.Sites[i].Name]
			c.Sites[i].Blacklist = save.siteSkip[c.Sites[i].Name]
		}
		for _, site := range slices.Sorted(maps.Keys(save.siteDrop)) {
			if c.FindSite(site) == nil {
				c.Sites = append(c.Sites, config.Site{Name: site, DropCategories: save.siteDrop[site]})
			}
		}
		for _, site := range slices.Sorted(maps.Keys(save.siteSkip)) {
			if c.FindSite(site) == nil {
				c.Sites = append(c.Sites, config.Site{Name: site})
			}
			c.FindSite(site).Blacklist = save.siteSkip[site]
		}
		return nil
	})
	if err != nil {
		s.finishSave(w, r, err)
		return
	}
	for _, site := range slices.Sorted(maps.Keys(sites)) {
		p := s.profileForRules(site)
		if maps.Equal(p.TagRules, save.siteRules[site]) {
			continue
		}
		p.TagRules = save.siteRules[site]
		if err := s.mapper.SaveUserProfile(site, p); err != nil {
			s.finishSave(w, r, err)
			return
		}
	}
	s.refreshSiteLists()
	s.redirectFlash(w, r, "ok", rulesSaved)
}

const rulesSaved = "Saved. New downloads get these rules; a metadata refresh applies them to what is already in monbooru."

// A site's rules live in its profile file, so a rule for a site with none
// starts one from the profile in use.
func (s *Server) profileForRules(site string) mapping.Profile {
	if p, ok := s.mapper.Lookup(site); ok {
		return p
	}
	return mapping.Profile{Family: mapping.FamilyGeneric, Kind: mapping.KindOther, Auth: mapping.AuthNone}
}

func (s *Server) ruleSiteOptions() []string {
	names := map[string]bool{config.SitePTR: true}
	for _, name := range s.mapper.CuratedCategories() {
		names[name] = true
	}
	for _, name := range s.mapper.CustomCategories() {
		names[name] = true
	}
	for _, site := range s.cfg.Current().Sites {
		names[site.Name] = true
	}
	return slices.Sorted(maps.Keys(names))
}

type siteChoice struct {
	Name  string
	Count int
}

// ruleChooser is what Rules for offers: every site with the count of your
// rules, the list it shows, then the sites with rules of their own, yours or
// those of a set that is on, with their counts, then the others.
type ruleChooser struct {
	Total int
	Own   []siteChoice
	Other []string
}

func (s *Server) ruleChooser(rows []ruleRow) ruleChooser {
	counts := s.mapper.SetRuleCounts()
	var c ruleChooser
	for _, row := range rows {
		if row.Comment || row.Match == "" {
			continue
		}
		c.Total++
		if row.Site != "" {
			counts[row.Site]++
		}
	}
	for _, name := range slices.Sorted(maps.Keys(counts)) {
		c.Own = append(c.Own, siteChoice{Name: name, Count: counts[name]})
	}
	for _, name := range s.ruleSiteOptions() {
		if counts[name] == 0 {
			c.Other = append(c.Other, name)
		}
	}
	return c
}

func (c ruleChooser) has(site string) bool {
	return slices.Contains(c.Other, site) || slices.ContainsFunc(c.Own, func(o siteChoice) bool { return o.Name == site })
}

func (s *Server) ruleCategoryOptions(r *http.Request, rows []ruleRow) []string {
	names := slices.Clone(mapping.TagCategories)
	custom, _ := s.customCategories(r)
	for _, name := range custom {
		names = appendNew(names, name)
	}
	for _, row := range rows {
		if row.Action == mapping.RuleKindCategory && row.Match != "" {
			names = appendNew(names, row.Match)
		}
	}
	return names
}

func (s *Server) testRules(w http.ResponseWriter, r *http.Request) {
	q := strings.TrimSpace(r.FormValue("q"))
	if strings.Contains(q, "://") {
		r.Form.Set("url", q)
		s.tracePost(w, r)
		return
	}
	site := strings.TrimSpace(r.FormValue("site"))
	if site != "" && !mapping.ValidCategoryName(site) {
		site = ""
	}
	if q == "" {
		s.render(w, "tag_trace", map[string]any{"Failure": traceFailure{Kind: "warn", Msg: "Paste a post address or type a tag."}})
		return
	}
	s.customCategories(r)
	var taggers []taggerRow
	for _, f := range s.mapper.FindTaggerRules(q) {
		taggers = append(taggers, taggerRow{
			Text: ruleText(f.SetRule), Where: "tagger " + f.Tagger + ", set " + f.Set,
			Link: s.taggerLink(f.Tagger, f.Label), NotUsed: f.NotUsed,
		})
	}
	s.render(w, "rules_found", map[string]any{
		"Found": s.mapper.FindRules(q, site), "Typed": q,
		"Taggers": taggers, "Paired": s.hasPairedToken(contract.AppMonbooru),
	})
}

type taggerRow struct {
	Text, Where, Link, NotUsed string
}

// skipRule is a skip note as the Rules page words it: the global list is
// the rules for all sites.
func skipRule(note string) string {
	if text, ok := strings.CutPrefix(note, contract.ListGlobal+" rule: "); ok {
		return "rule for all sites: " + text
	}
	return note
}

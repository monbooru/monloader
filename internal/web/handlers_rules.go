package web

import (
	"encoding/json"
	"errors"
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
			if !mapping.ValidDropCategory(name) {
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

// savedRowsState is the saved rows in the shape the Rules page reads its
// own in, so rows a refused save handed back and put back read as saved.
func savedRowsState(rows []ruleRow) string {
	out := make([][5]string, 0, len(rows))
	for _, r := range rows {
		if r.Comment {
			out = append(out, [5]string{"comment", r.Match, "", r.Site, ""})
			continue
		}
		out = append(out, [5]string{r.Action, r.Match, r.Target, r.Site, r.Orig})
	}
	b, _ := json.Marshal(out)
	return string(b)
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
	untagged    int
}

const skipNeedsATag = "a skip rule needs at least one tag the post must have"

// A row left as it was keeps its stored text, a refused one included; any
// other row must pass the checks a save makes today. A stored skip line made
// only of exclusions still loads and saves: it was accepted before.
// rowError is a refused row, numbered as the list in view shows it: hidden
// is a row that list does not show, numbered among every site's.
type rowError struct {
	row    int
	hidden bool
	msg    string
}

func (e *rowError) Error() string { return fmt.Sprintf("row %d: %s", e.row, e.msg) }

// readRuleRows reads the rows posted with the list showing view's rules, or
// every site's when view is empty.
func readRuleRows(rows []ruleRow, notUsed, stored map[string]bool, view string) (ruleSave, error) {
	out := ruleSave{siteRules: map[string]map[string]string{}, siteDrop: map[string][]string{}, siteSkip: map[string][]string{}}
	shown := 0
	for i, row := range rows {
		visible := view == "" || row.Site == "" || row.Site == view
		if visible {
			shown++
		}
		refuse := func(format string, args ...any) error {
			if visible {
				return &rowError{row: shown, msg: fmt.Sprintf(format, args...)}
			}
			return &rowError{row: i + 1, hidden: true, msg: fmt.Sprintf(format, args...)}
		}
		if row.Comment {
			row.Action = mapping.RuleKindSkip
		}
		if row.Match == "" && !row.Comment {
			out.untagged++
			continue
		}
		if row.Site != "" && !mapping.ValidCategoryName(row.Site) {
			return out, refuse("%q is not a site name", row.Site)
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
					return out, refuse("rename %s to what?", row.Match)
				}
				if err := mapping.CheckTagRules(map[string]string{from: to}); err != nil {
					return out, refuse("%v", err)
				}
			}
			rules := out.globalRules
			if row.Site != "" {
				rules = out.siteRules[row.Site]
			}
			if _, dup := rules[from]; dup {
				return out, refuse("a rule for %s is already above it", from)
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
			if !kept && !mapping.ValidDropCategory(row.Match) {
				return out, refuse("%q names no tag category", row.Match)
			}
			if row.Site == "" {
				out.globalDrop = appendNew(out.globalDrop, row.Match)
			} else {
				out.siteDrop[row.Site] = appendNew(out.siteDrop[row.Site], row.Match)
			}
		case mapping.RuleKindSkip:
			if !kept && !row.Comment {
				if problem := mapping.SkipLineProblem(row.Match); problem != "" {
					return out, refuse("%s", problem)
				}
				if !stored[row.key()] && mapping.SkipLineRequiresNothing(row.Match) {
					return out, refuse("%s", skipNeedsATag)
				}
			}
			if row.Site == "" {
				out.globalSkip = append(out.globalSkip, row.Match)
			} else {
				out.siteSkip[row.Site] = append(out.siteSkip[row.Site], row.Match)
			}
		default:
			return out, refuse("unknown action %q", row.Action)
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
	save, err := readRuleRows(postedRuleRows(r), notUsed, stored, r.PostFormValue("site"))
	if err != nil {
		if re := (*rowError)(nil); errors.As(err, &re) && re.hidden {
			r.Form.Set("site", "")
		}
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
		hadRules := map[string]bool{}
		for i := range c.Sites {
			hadRules[c.Sites[i].Name] = len(c.Sites[i].Blacklist)+len(c.Sites[i].DropCategories) > 0
			c.Sites[i].DropCategories = save.siteDrop[c.Sites[i].Name]
			c.Sites[i].Blacklist = save.siteSkip[c.Sites[i].Name]
		}
		c.Sites = slices.DeleteFunc(c.Sites, func(site config.Site) bool {
			return hadRules[site.Name] && !site.HasUserData() && site.LookupOrder == 0 && !site.Listed && !config.DefaultChainSite(site.Name)
		})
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
	switch save.untagged {
	case 0:
		s.redirectFlash(w, r, "ok", rulesSaved)
	case 1:
		s.redirectFlash(w, r, "ok", rulesSaved+" 1 row without a tag was left out.")
	default:
		s.redirectFlash(w, r, "ok", fmt.Sprintf("%s %d rows without a tag were left out.", rulesSaved, save.untagged))
	}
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

// siteChoice counts your rules for a site and those of the sets that are
// on apart: the list shows only yours, and says how many the sets hold.
type siteChoice struct {
	Name  string
	Count int
	Sets  int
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
	sets := s.mapper.SetRuleCounts()
	yours := map[string]int{}
	var c ruleChooser
	for _, row := range rows {
		if row.Comment || row.Match == "" {
			continue
		}
		c.Total++
		if row.Site != "" {
			yours[row.Site]++
		}
	}
	names := maps.Clone(sets)
	maps.Copy(names, yours)
	for _, name := range slices.Sorted(maps.Keys(names)) {
		c.Own = append(c.Own, siteChoice{Name: name, Count: yours[name], Sets: sets[name]})
	}
	for _, name := range s.ruleSiteOptions() {
		if _, own := names[name]; !own {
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
		if row.Action == mapping.RuleKindCategory && row.Match != "" && row.Match != mapping.EveryCategory {
			names = appendNew(names, row.Match)
		}
	}
	return append(names, mapping.EveryCategory)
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

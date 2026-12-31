package web

import (
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"net/http"
	"net/url"
	"slices"
	"strings"

	"github.com/monbooru/monloader/internal/config"
	"github.com/monbooru/monloader/internal/groups"
	"github.com/monbooru/monloader/internal/mapping"
	"github.com/monbooru/monloader/internal/registry"
	"github.com/monbooru/monwire"
	"github.com/monbooru/monwire/loader"
)

type ruleRow struct {
	Match, Action, Target, Site string
	Comment                     bool
	NotUsed                     string
	Warn                        string
	Refused                     string
	Orig                        string
	Group                       string
	Off                         bool
	Link                        string
}

func (r ruleRow) key() string {
	return strings.Join([]string{r.Action, r.Site, r.Match, r.Target}, "\x1f")
}

// Your rules as rows, grouped by site with the site's own first: inside a
// list a rule for the site wins over one for all sites.
func (s *Server) ruleRows() []ruleRow {
	cfg := s.Conf.Current()
	bySite := map[string][]ruleRow{}
	add := func(site string, r ruleRow) {
		r.Site = site
		bySite[site] = append(bySite[site], describedRow(r))
	}
	tagRules := func(site string, rules map[string]string) {
		for _, from := range slices.Sorted(maps.Keys(rules)) {
			r := ruleRow{Match: from, Action: mapping.RuleKindRename, Target: rules[from]}
			if r.Target == "" {
				r.Action = mapping.RuleKindDrop
			}
			add(site, r)
		}
	}
	drops := func(site string, names []string) {
		for _, name := range names {
			add(site, ruleRow{Match: name, Action: mapping.RuleKindCategory})
		}
	}
	skips := func(site string, lines []string) {
		for _, line := range lines {
			add(site, ruleRow{Match: line, Action: mapping.RuleKindSkip})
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
	rows = append(rows, bySite[""]...)
	f, _, _ := s.readGroups()
	rows = inGroups(rows, f)
	for _, g := range f.Groups {
		if !g.Off {
			continue
		}
		for _, m := range g.Rules {
			if m.Kind == groups.KindTagger {
				continue
			}
			rows = append(rows, describedRow(ruleRow{Action: m.Kind, Match: m.Key, Target: m.Target, Site: m.Site, Group: g.Name, Off: true}))
		}
	}
	return rows
}

func describedRow(r ruleRow) ruleRow {
	switch r.Action {
	case mapping.RuleKindRename, mapping.RuleKindDrop:
		if err := mapping.CheckTagRules(map[string]string{r.Match: r.Target}); err != nil {
			r.NotUsed = err.Error()
		}
	case mapping.RuleKindCategory:
		if !mapping.ValidDropCategory(r.Match) {
			r.NotUsed = fmt.Sprintf("%q names no tag category", r.Match)
		}
	case mapping.RuleKindSkip:
		switch {
		case strings.HasPrefix(strings.TrimSpace(r.Match), "#"):
			r.Comment = true
		case mapping.SkipLineProblem(r.Match) != "":
			r.NotUsed = mapping.SkipLineProblem(r.Match)
		case mapping.SkipLineRequiresNothing(r.Match):
			r.Warn = "skips every post with none of these tags: " + skipNeedsATag
		case mapping.SkipLineMatchesEvery(r.Match):
			r.Warn = skipMatchesEvery
		}
	}
	if r.NotUsed != "" {
		r.Orig = r.key()
	}
	return r
}

func (s *Server) groupsPath() string {
	return groups.Path(s.mapper.SetsPath())
}

func (s *Server) readGroups() (groups.File, []byte, error) {
	return groups.Read(s.groupsPath())
}

func ruleClass(kind string) string {
	if kind == mapping.RuleKindDrop {
		return mapping.RuleKindRename
	}
	return kind
}

func inGroups(rows []ruleRow, f groups.File) []ruleRow {
	taken := map[[2]int]bool{}
	for i := range rows {
	find:
		for gi, g := range f.Groups {
			if g.Off {
				continue
			}
			for ri, m := range g.Rules {
				if !taken[[2]int{gi, ri}] && ruleClass(m.Kind) == ruleClass(rows[i].Action) && m.Site == rows[i].Site && m.Key == rows[i].Match {
					taken[[2]int{gi, ri}] = true
					rows[i].Group = g.Name
					break find
				}
			}
		}
	}
	return rows
}

type ruleGroup struct {
	Key, Name, Description string
	On                     bool
	Rows                   []ruleRow
	State, SetAdded        string
	StateWarn              bool
	Problem                string
}

// groupError is a refused group, named by the key its block posts.
type groupError struct {
	key string
	msg string
}

func (e *groupError) Error() string { return e.msg }

// untouchedGroup is a new group left as [+ new group] made it: no name, no
// description and no rule. Save leaves it out, as it does a row with no tag.
func untouchedGroup(g ruleGroup, rows []ruleRow) bool {
	return strings.HasPrefix(g.Key, "+") && g.Name == "" && g.Description == "" &&
		!slices.ContainsFunc(rows, func(row ruleRow) bool { return row.Group == g.Key })
}

func savedGroups(f groups.File) []ruleGroup {
	var out []ruleGroup
	for _, g := range f.Groups {
		out = append(out, ruleGroup{Key: g.Name, Name: g.Name, Description: g.Description, On: !g.Off})
	}
	return out
}

func postedGroups(r *http.Request) []ruleGroup {
	var out []ruleGroup
	keys := r.Form["g_key"]
	for i, key := range keys {
		at := func(name string) string {
			if v := r.Form[name]; i < len(v) {
				return strings.TrimSpace(v[i])
			}
			return ""
		}
		out = append(out, ruleGroup{Key: key, Name: at("g_name"), Description: at("g_desc"), On: at("g_off") == ""})
	}
	return out
}

func placeRows(rows []ruleRow, gs []ruleGroup) ([]ruleGroup, []ruleRow) {
	at := map[string]int{}
	for i := range gs {
		at[gs[i].Key] = i
		gs[i].Rows = nil
	}
	var rest []ruleRow
	for _, row := range rows {
		if i, ok := at[row.Group]; ok && row.Group != "" {
			gs[i].Rows = append(gs[i].Rows, row)
		} else {
			row.Group = ""
			rest = append(rest, row)
		}
	}
	return gs, rest
}

// savedRowsState is the saved rows in the shape the Rules page reads its
// own in, so rows a refused save handed back and put back read as saved.
func savedRowsState(gs []ruleGroup, rest []ruleRow) string {
	state := struct {
		R [][6]string `json:"r"`
		G [][4]string `json:"g"`
	}{R: [][6]string{}, G: [][4]string{}}
	add := func(r ruleRow) {
		if r.Comment {
			state.R = append(state.R, [6]string{"comment", r.Match, "", r.Site, "", r.Group})
			return
		}
		state.R = append(state.R, [6]string{r.Action, r.Match, r.Target, r.Site, r.Orig, r.Group})
	}
	for _, g := range gs {
		off := ""
		if !g.On {
			off = "1"
		}
		state.G = append(state.G, [4]string{g.Key, g.Name, g.Description, off})
		for _, r := range g.Rows {
			add(r)
		}
	}
	for _, r := range rest {
		add(r)
	}
	b, _ := json.Marshal(state)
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
		row := ruleRow{Action: action, Match: at("r_match"), Target: at("r_target"), Site: at("r_site"), Orig: at("r_orig"), Group: at("r_group")}
		row.Comment = action == "comment"
		rows = append(rows, row)
	}
	return rows
}

type ruleSave struct {
	rules    map[string]map[string]string
	drop     map[string][]string
	skip     map[string][]string
	untagged int
	rows     []ruleRow
	off      map[string]*ruleSave
}

func newRuleSave() ruleSave {
	return ruleSave{rules: map[string]map[string]string{}, drop: map[string][]string{}, skip: map[string][]string{}, off: map[string]*ruleSave{}}
}

const (
	skipNeedsATag    = "a skip rule needs at least one tag the post must have"
	skipMatchesEvery = "* matches every post: a * needs some text beside it"
)

// rowError is a refused row, numbered as the list in view shows it: hidden
// is a row that list does not show, numbered among every site's.
type rowError struct {
	row    int
	index  int
	hidden bool
	group  string
	msg    string
}

func (e *rowError) Error() string {
	if e.group != "" {
		return fmt.Sprintf("group %s: %s", e.group, e.msg)
	}
	return fmt.Sprintf("row %d: %s", e.row, e.msg)
}

// readRuleRows reads the rows posted with the list showing view's rules, or
// every site's when view is empty. A row left as it was keeps its stored text,
// even one the checks would refuse, such as a skip line of only exclusions.
func readRuleRows(rows []ruleRow, notUsed, stored map[string]bool, view string, turnedOn map[string]string) (ruleSave, error) {
	out := newRuleSave()
	shown := 0
	first := map[string]rowError{}
	seen := map[string]int{}
	taggers := map[string]bool{}
	for i, row := range rows {
		ptrSkip := view == config.SitePTR && (row.Comment || row.Action == mapping.RuleKindSkip)
		visible := view == "" || row.Site == view || (row.Site == "" && !ptrSkip && !strings.HasPrefix(view, taggerView))
		if row.Action == groups.KindTagger {
			visible = view == "" || view == taggerView+row.Site
		}
		if visible {
			shown++
		}
		at := rowError{row: i + 1, index: i, hidden: true, group: row.Group}
		if visible {
			at = rowError{row: shown, index: i, group: row.Group}
		}
		refuse := func(format string, args ...any) error {
			return &rowError{row: at.row, index: at.index, hidden: at.hidden, msg: fmt.Sprintf(format, args...)}
		}
		if row.Action == groups.KindTagger {
			row.Target = ""
			if !taggers[row.key()] {
				out.rows = append(out.rows, row)
			}
			taggers[row.key()] = true
			continue
		}
		if row.Comment {
			row.Action = mapping.RuleKindSkip
		}
		if row.Match == "" && !row.Comment {
			if row.Action == mapping.RuleKindRename && row.Target != "" {
				return out, refuse("rename what to %s?", row.Target)
			}
			out.untagged++
			continue
		}
		if row.Site != "" && !mapping.ValidCategoryName(row.Site) {
			return out, refuse("%q is not a site name", row.Site)
		}
		kept := row.Orig != "" && row.Orig == row.key() && notUsed[row.Orig]
		dst := &out
		if row.Off {
			if out.off[row.Group] == nil {
				group := newRuleSave()
				out.off[row.Group] = &group
			}
			dst = out.off[row.Group]
		}
		switch row.Action {
		case mapping.RuleKindRename, mapping.RuleKindDrop:
			from, to := row.Match, row.Target
			if !kept {
				from, to = mapping.NormalizeRuleKey(row.Match), mapping.NormalizeRuleTarget(row.Target)
				if from == "" {
					return out, refuse("tag rule %q has no tag name", row.Match)
				}
				if row.Action == mapping.RuleKindDrop {
					to = ""
				} else if to == "" {
					return out, refuse("rename %s to what?", row.Match)
				}
				if strings.Contains(to, "*") && !strings.Contains(from, "*") {
					return out, refuse("%s: a * in Becomes needs a * in the tag", row.Match)
				}
				if err := mapping.CheckTagRules(map[string]string{from: to}); err != nil {
					return out, refuse("%v", err)
				}
			}
			rules := dst.rules[row.Site]
			where := row.Site + " " + from
			if row.Off {
				where = row.Group + " " + where
			}
			if prev, dup := rules[from]; dup {
				if prev == to {
					continue
				}
				if p := first[row.Site+" "+from]; !row.Off && p.group != row.Group && (turnedOn[row.Group] != "" || turnedOn[p.group] != "") {
					group, other := turnedOn[row.Group], p
					if group == "" {
						group, other = turnedOn[p.group], at
					}
					return out, &rowError{row: other.row, index: other.index, hidden: other.hidden, group: group, msg: fmt.Sprintf("a rule for %s is already in your rules, row %d", from, other.row)}
				}
				return out, refuse("a rule for %s is already in row %d", from, seen[where])
			}
			seen[where] = at.row
			if !row.Off {
				first[row.Site+" "+from] = at
			}
			if rules == nil {
				rules = map[string]string{}
			}
			rules[from] = to
			dst.rules[row.Site] = rules
			row.Match, row.Target = from, to
		case mapping.RuleKindCategory:
			if !kept && !mapping.ValidDropCategory(row.Match) {
				return out, refuse("%q names no tag category", row.Match)
			}
			if slices.Contains(dst.drop[row.Site], row.Match) {
				continue
			}
			dst.drop[row.Site] = append(dst.drop[row.Site], row.Match)
		case mapping.RuleKindSkip:
			if !kept && !row.Comment {
				if problem := mapping.SkipLineProblem(row.Match); problem != "" {
					return out, refuse("%s", problem)
				}
				if !stored[row.key()] && mapping.SkipLineRequiresNothing(row.Match) {
					return out, refuse("%s", skipNeedsATag)
				}
				if !stored[row.key()] && mapping.SkipLineMatchesEvery(row.Match) {
					return out, refuse("%s", skipMatchesEvery)
				}
			}
			if row.Group != "" && !row.Comment && slices.ContainsFunc(out.rows, func(o ruleRow) bool {
				return o.Group == row.Group && o.Action == row.Action && o.Site == row.Site && o.Match == row.Match
			}) {
				return out, refuse("%s is in its group twice", row.Match)
			}
			dst.skip[row.Site] = append(dst.skip[row.Site], row.Match)
		default:
			return out, refuse("unknown action %q", row.Action)
		}
		out.rows = append(out.rows, row)
	}
	return out, nil
}

func checkGroups(gs []ruleGroup) error {
	seen := map[string]string{}
	for _, g := range gs {
		if g.Name == "" {
			return &groupError{key: g.Key, msg: "a group needs a name"}
		}
		if problem := registry.NameProblem(registry.KindRules, g.Name); problem != "" {
			return &groupError{key: g.Key, msg: "group " + problem}
		}
		if other, ok := seen[registry.Folded(g.Name)]; ok {
			return &groupError{key: g.Key, msg: fmt.Sprintf("the groups %q and %q read as one name", other, g.Name)}
		}
		seen[registry.Folded(g.Name)] = g.Name
	}
	return nil
}

func groupsFile(gs []ruleGroup, rows []ruleRow) groups.File {
	f := groups.File{Groups: []groups.Group{}}
	at := map[string]int{}
	for _, g := range gs {
		at[g.Key] = len(f.Groups)
		f.Groups = append(f.Groups, groups.Group{Name: g.Name, Description: g.Description, Off: !g.On, Rules: []groups.Rule{}})
	}
	for _, row := range rows {
		i, ok := at[row.Group]
		if !ok || row.Group == "" {
			continue
		}
		rule := groups.Rule{Kind: row.Action, Site: row.Site, Key: row.Match}
		if f.Groups[i].Off {
			rule.Target = row.Target
		}
		f.Groups[i].Rules = append(f.Groups[i].Rules, rule)
	}
	return f
}

func appendNew(list []string, name string) []string {
	if slices.Contains(list, name) {
		return list
	}
	return append(list, name)
}

func (s *Server) saveRules(w http.ResponseWriter, r *http.Request) {
	saved, before, err := s.readGroups()
	if err != nil {
		s.refuseRules(w, r, "could not read the groups: "+err.Error()+" - nothing was saved.", nil)
		return
	}
	if unread := s.mapper.UnreadProfiles(); len(unread) > 0 {
		s.refuseRules(w, r, unread[0].Error()+" - nothing was saved.", nil)
		return
	}
	posted := postedRuleRows(r)
	gs := slices.DeleteFunc(postedGroups(r), func(g ruleGroup) bool { return untouchedGroup(g, posted) })
	if err := checkGroups(gs); err != nil {
		ge := (*groupError)(nil)
		errors.As(err, &ge)
		s.refuseRules(w, r, err.Error()+" - nothing was saved.", nil, ge)
		return
	}
	notUsed, stored := map[string]bool{}, map[string]bool{}
	for _, row := range s.ruleRows() {
		if row.Orig != "" {
			notUsed[row.Orig] = true
		}
		stored[row.key()] = true
	}
	s.customCategories(r)
	for i := range posted {
		posted[i].Off = slices.ContainsFunc(gs, func(g ruleGroup) bool { return g.Key == posted[i].Group && !g.On })
	}
	turnedOn := map[string]string{}
	for _, g := range gs {
		if g.On && slices.ContainsFunc(saved.Groups, func(o groups.Group) bool { return o.Name == g.Key && o.Off }) {
			turnedOn[g.Key] = g.Name
		}
	}
	save, err := readRuleRows(posted, notUsed, stored, r.PostFormValue("site"), turnedOn)
	if err == nil {
		for i := range save.rows {
			if !slices.ContainsFunc(gs, func(g ruleGroup) bool { return g.Key == save.rows[i].Group }) {
				save.rows[i].Group = ""
			}
		}
	}
	if err != nil {
		re := (*rowError)(nil)
		if errors.As(err, &re) && re.hidden {
			r.Form.Set("site", "")
		}
		s.refuseRules(w, r, err.Error()+" - nothing was saved.", re)
		return
	}
	sites := map[string]bool{}
	for _, site := range s.mapper.RuleSites() {
		sites[site] = true
	}
	for site := range save.rules {
		sites[site] = true
	}
	delete(sites, "")
	for site := range sites {
		p := s.profileForRules(site)
		p.TagRules = save.rules[site]
		if err := s.mapper.CheckUserProfile(site, p); err != nil {
			s.refuseRules(w, r, site+": "+err.Error()+" - nothing was saved.", nil)
			return
		}
	}
	var undo []func() error
	refuse := func(err error) {
		for _, back := range slices.Backward(undo) {
			if failed := back(); failed != nil {
				err = fmt.Errorf("%w; a file could not be put back: %v", err, failed)
			}
		}
		s.refuseRules(w, r, "could not save: "+err.Error(), nil)
	}
	file := groupsFile(gs, save.rows)
	var listed map[string]bool
	if r.Form.Has("taggers") {
		listed = map[string]bool{}
		for _, row := range postedTaggerRows(posted) {
			listed[row.Site] = true
		}
	}
	keepTaggerRules(file, saved, gs, listed)
	if err := groups.Write(s.groupsPath(), file); err != nil {
		refuse(err)
		return
	}
	undo = append(undo, func() error { return groups.Restore(s.groupsPath(), before) })
	for _, site := range slices.Sorted(maps.Keys(sites)) {
		p := s.profileForRules(site)
		if maps.Equal(p.TagRules, save.rules[site]) {
			continue
		}
		back, err := s.mapper.KeepUserProfile(site)
		if err != nil {
			refuse(err)
			return
		}
		undo = append(undo, back)
		p.TagRules = save.rules[site]
		if err := s.mapper.SaveUserProfile(site, p); err != nil {
			refuse(err)
			return
		}
	}
	err = s.Conf.Update(func(c *config.Config) error {
		c.Tags.Rules = save.rules[""]
		c.Tags.DropCategories = save.drop[""]
		c.Tags.Blacklist = save.skip[""]
		hadRules := map[string]bool{}
		for i := range c.Sites {
			hadRules[c.Sites[i].Name] = len(c.Sites[i].Blacklist)+len(c.Sites[i].DropCategories) > 0
			c.Sites[i].DropCategories = save.drop[c.Sites[i].Name]
			c.Sites[i].Blacklist = save.skip[c.Sites[i].Name]
		}
		c.Sites = slices.DeleteFunc(c.Sites, func(site config.Site) bool {
			return hadRules[site.Name] && !site.HasUserData() && site.LookupOrder == 0 && !site.Listed && !config.DefaultChainSite(site.Name)
		})
		for _, site := range slices.Concat(slices.Sorted(maps.Keys(save.drop)), slices.Sorted(maps.Keys(save.skip))) {
			if site != "" && c.FindSite(site) == nil {
				c.Sites = append(c.Sites, config.Site{Name: site, DropCategories: save.drop[site], Blacklist: save.skip[site]})
			}
		}
		return nil
	})
	if err != nil {
		refuse(err)
		return
	}
	s.refreshSiteLists()
	switch save.untagged {
	case 0:
		s.rulesSavedAt(w, r, rulesSaved)
	case 1:
		s.rulesSavedAt(w, r, rulesSaved+" 1 row without a tag was left out.")
	default:
		s.rulesSavedAt(w, r, fmt.Sprintf("%s %d rows without a tag were left out.", rulesSaved, save.untagged))
	}
}

const rulesSaved = "Saved."

// A save's answer shows beside Save, in the list it saved, so it comes back
// in the page and not as the corner flash of the other screens.
func (s *Server) rulesSavedAt(w http.ResponseWriter, r *http.Request, msg string) {
	loc := "/" + pageRules + "?saved=" + url.QueryEscape(msg)
	if site := r.FormValue("site"); site != "" {
		loc += "&site=" + url.QueryEscape(site)
	}
	http.Redirect(w, r, loc+"#rules", http.StatusSeeOther)
}

func (s *Server) refuseRules(w http.ResponseWriter, r *http.Request, msg string, at *rowError, in ...*groupError) {
	data := s.rulesPageData(r, at, in...)
	data["RulesSaid"] = flashLine{Kind: "err", Msg: capital(msg)}
	data["CanonicalURL"] = "/" + pageRules + "#rules"
	keepRulesFor(data)
	s.renderPage(w, r, pageRules, data)
}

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
	for _, site := range s.Conf.Current().Sites {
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
	Total   int
	Own     []siteChoice
	Taggers []siteChoice
	Other   []string
}

func (s *Server) ruleChooser(rows []ruleRow) ruleChooser {
	sets := s.mapper.SetRuleCounts()
	yours, taggers := map[string]int{}, map[string]int{}
	var c ruleChooser
	for _, row := range rows {
		if row.Comment || row.Match == "" || row.Off {
			continue
		}
		c.Total++
		if row.Action == groups.KindTagger {
			taggers[row.Site]++
			continue
		}
		if row.Site != "" {
			yours[row.Site]++
		}
	}
	names := maps.Clone(sets)
	maps.Copy(names, yours)
	for _, name := range slices.Sorted(maps.Keys(names)) {
		c.Own = append(c.Own, siteChoice{Name: name, Count: yours[name], Sets: sets[name]})
	}
	for _, name := range slices.Sorted(maps.Keys(taggers)) {
		c.Taggers = append(c.Taggers, siteChoice{Name: name, Count: taggers[name]})
	}
	for _, name := range s.ruleSiteOptions() {
		if _, own := names[name]; !own {
			c.Other = append(c.Other, name)
		}
	}
	return c
}

func (c ruleChooser) has(site string) bool {
	if tagger, ok := strings.CutPrefix(site, taggerView); ok {
		return slices.ContainsFunc(c.Taggers, func(o siteChoice) bool { return o.Name == tagger })
	}
	return slices.Contains(c.Other, site) || slices.ContainsFunc(c.Own, func(o siteChoice) bool { return o.Name == site })
}

// ruleCategoryOptions also says whether monbooru answered with its own
// categories: without them a category the page does not know may still exist.
func (s *Server) ruleCategoryOptions(r *http.Request, rows []ruleRow) ([]string, bool) {
	names := slices.Clone(mapping.TagCategories)
	custom, known := s.customCategories(r)
	for _, name := range custom {
		names = appendNew(names, name)
	}
	for _, row := range rows {
		if row.Action == mapping.RuleKindCategory && row.Match != "" && row.Match != mapping.EveryCategory {
			names = appendNew(names, row.Match)
		}
	}
	return append(names, mapping.EveryCategory), known
}

// strangeCategory warns on a new name whose prefix reads as a category
// monbooru does not have: it is sent as a general tag with a colon in it.
func strangeCategory(row ruleRow, cats []string) string {
	prefix, _, found := strings.Cut(row.Target, ":")
	if row.Action != mapping.RuleKindRename || !found || prefix == "" || strings.Contains(prefix, "*") || slices.Contains(cats, prefix) {
		return ""
	}
	return prefix + " is not a category in monbooru: sent as a general tag"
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
	answer := s.askTaggerRules(r)
	s.customCategories(r)
	ask := ""
	switch {
	case strings.Contains(q, "*"):
		ask = "Type a whole tag: a * only works in a rule."
	case mapping.NormalizeTag(q) == "":
		ask = "Paste a post address or type a tag."
	}
	if ask != "" {
		s.RenderTemplate(w, "tag_trace", map[string]any{"Failure": traceFailure{Kind: "warn", Msg: ask}})
		return
	}
	yours := answer()
	taggers := s.taggersFor(q, yours.Rows)
	note := ""
	if len(taggers) > 0 && yours.Warn {
		note = yours.Why
	}
	s.RenderTemplate(w, "rules_found", map[string]any{
		"Found":   s.mapper.FindRules(q, site),
		"Taggers": taggers, "TaggerNote": note, "Paired": s.hasPairedToken(monwire.AppMonbooru),
	})
}

// skipRule is a skip note as the Rules page words it: the global list is
// the rules for all sites.
func skipRule(note string) string {
	if text, ok := strings.CutPrefix(note, loader.ListGlobal+" rule: "); ok {
		return "rule for all sites: " + text
	}
	return note
}

func (s *Server) groupStates(gs []ruleGroup, taggers yourTaggers) {
	v := s.reg.View()
	cfg := s.Conf.Current()
	file, _, _ := s.readGroups()
	for i := range gs {
		g := &gs[i]
		if g.Key != g.Name || g.Name == "" {
			continue
		}
		for _, rs := range cfg.RuleSets {
			if registry.Folded(rs.Name) == registry.Folded(g.Name) {
				g.SetAdded = rs.Name
			}
		}
		for name, listed := range v.Copy.Rules {
			if registry.Folded(name) != registry.Folded(g.Name) || cfg.Registry.Credit == "" || !strings.EqualFold(listed.By, cfg.Registry.Credit) {
				continue
			}
			if reason := v.Copy.Index.IsWithdrawn(registry.KindRules, name); reason != "" {
				g.State, g.StateWarn = "withdrawn: "+reason, true
				continue
			}
			if taggers.Why != "" && hasTaggerRules(file, g.Name) {
				continue
			}
			theirs := slices.Clone(listed.Rules)
			var ours []registry.Rule
			for _, r := range s.groupSetRules(g.Name, taggers.Rows) {
				if r.Why == "" {
					ours = append(ours, r.Rule)
				}
			}
			registry.SortRules(theirs)
			registry.SortRules(ours)
			g.State, g.StateWarn = "in the registry, yours differs", true
			if slices.EqualFunc(theirs, ours, func(a, b registry.Rule) bool { return a == b }) {
				g.State, g.StateWarn = "in the registry, same", false
			}
		}
		for _, w := range v.Copy.Index.Withdrawn {
			if _, listed := v.Copy.Rules[w.Name]; g.State == "" && cfg.Registry.Credit != "" && w.Kind == registry.KindRules && !listed && registry.Folded(w.Name) == registry.Folded(g.Name) {
				g.State, g.StateWarn = "withdrawn: "+w.Reason, true
			}
		}
	}
}

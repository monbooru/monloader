package web

import (
	"bytes"
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"net/http"
	"net/url"
	"regexp"
	"slices"
	"strings"
	"time"

	"github.com/monbooru/moncore/logx"
	"github.com/monbooru/monloader/internal/config"
	"github.com/monbooru/monloader/internal/groups"
	"github.com/monbooru/monloader/internal/mapping"
	"github.com/monbooru/monloader/internal/monbooru"
	"github.com/monbooru/monloader/internal/registry"
	"github.com/monbooru/monwire"
)

// maxPrefill keeps a new-file address GitHub opens with its content under
// what browsers and GitHub take.
const maxPrefill = 6000

const notFetched = "the registry's list is not fetched yet: open Registry first"

type shareResult struct {
	File     string
	Same     bool
	Problems []string
	URL      string
	Clip     bool
	Edit     bool
	Kind     string
	Name     string
}

// shareURL is where GitHub opens the file: a new file, filled in when the
// address stays short, or an edit of the one already there.
func (s *Server) shareURL(kind, name string, file []byte, exists bool) (string, bool) {
	web := s.registryWeb()
	if exists {
		return web + "/edit/main/" + kind + "/" + name + ".json", true
	}
	base := web + "/new/main/" + kind + "?" + url.Values{"filename": {name + ".json"}}.Encode()
	if kind == registry.KindSites {
		value := url.Values{"value": {string(file)}}
		if full := base + "&" + value.Encode(); len(full) < maxPrefill {
			return full, false
		}
	}
	return base, true
}

func problemTexts(ps []registry.Problem) []string {
	var out []string
	for _, p := range ps {
		out = append(out, p.Msg)
	}
	return out
}

func (s *Server) checkOptions() registry.Options {
	o := s.registryOptions()
	o.Reader = false
	v := s.reg.View()
	cp := v.Copy
	if v.Fetched {
		o.Sites = map[string]bool{}
		for name := range o.Own {
			o.Sites[name] = true
		}
	}
	for name := range cp.Sites {
		o.Sites[name] = true
	}
	if len(cp.Taggers) > 0 {
		o.Taggers = map[string]bool{}
		for name := range cp.Taggers {
			o.Taggers[name] = true
		}
	}
	return o
}

func notShareable(rule registry.Rule, o registry.Options) string {
	switch {
	case rule.Site != "" && rule.Site != config.SitePTR && !o.Sites[rule.Site]:
		return "the registry has no site " + rule.Site
	case rule.Tagger != "" && o.Taggers != nil && !o.Taggers[rule.Tagger]:
		return "the registry has no tagger " + rule.Tagger
	}
	return registry.RuleProblem(rule, o)
}

// checkRuleSet runs the registry's pull request check on a set added to
// the copy monloader holds, so a name the registry reads as another's is
// refused here as it would be there.
func (s *Server) checkRuleSet(name string, file []byte) []registry.Problem {
	o := s.checkOptions()
	if !registry.ValidName(registry.KindRules, name) {
		_, ps := registry.ParseRuleSet(name, file, o)
		return ps
	}
	cp := s.reg.View().Copy
	base := map[string][]byte{}
	for set := range cp.Rules {
		base[registry.KindRules+"/"+set+".json"] = cp.Raw[registry.KindRules+"/"+set]
	}
	head := maps.Clone(base)
	head[registry.KindRules+"/"+name+".json"] = file
	_, ps := registry.PullRequest(registry.MemFS(base), registry.MemFS(head), "", "-", o)
	return ps
}

// githubLogin is what GitHub takes for a login, 39 characters at most.
var githubLogin = regexp.MustCompile(`^[A-Za-z0-9]+(-[A-Za-z0-9]+)*$`)

func validLogin(by string) bool { return len(by) <= 39 && githubLogin.MatchString(by) }

func (s *Server) saveCredit(by string) {
	if validLogin(by) && by != s.Conf.Current().Registry.Credit {
		_ = s.Conf.Update(func(c *config.Config) error {
			c.Registry.Credit = by
			return nil
		})
	}
}

func (s *Server) shareSite(w http.ResponseWriter, r *http.Request) {
	name := r.PathValue("name")
	p, ok := s.mapper.Lookup(name)
	if !mapping.ValidCategoryName(name) || !ok {
		http.NotFound(w, r)
		return
	}
	p.TagRules = nil
	desc := strings.TrimSpace(r.FormValue("share_description"))
	listed, exists := s.reg.View().Copy.Sites[name]
	if exists && bytes.Equal(registry.WrittenSite(registry.SiteFromProfile(p, cmp.Or(desc, listed.Description))), registry.WrittenSite(listed)) {
		s.RenderTemplate(w, "share_result", shareResult{Same: true})
		return
	}
	file := registry.WrittenSite(registry.SiteFromProfile(p, desc))
	_, ps := registry.ParseSite(name, file, s.checkOptions())
	res := shareResult{File: string(file), Problems: problemTexts(ps)}
	if !s.reg.View().Fetched {
		res.Problems = append(res.Problems, notFetched)
	}
	res.URL, res.Clip = s.shareURL(registry.KindSites, name, file, exists)
	res.Edit = exists
	s.RenderTemplate(w, "share_result", res)
}

type shareRule struct {
	registry.Rule
	Text    string
	Where   string
	Checked bool
	Why     string
}

// Key names the rule by what it says, so a tick still means the same rule
// when the list is built again with rules added or gone.
func (r shareRule) Key() string {
	b, _ := json.Marshal(r.Rule)
	return string(b)
}

type sharePick struct {
	Title, Field string
	Rules        []shareRule
	Ticked       int
	Note         string
}

func newSharePick(title, field string, rules []shareRule) sharePick {
	p := sharePick{Title: title, Field: field, Rules: rules}
	for _, r := range rules {
		if r.Checked {
			p.Ticked++
		} else if r.Skip != "" && r.Why == "" {
			p.Note = "skip rules start unticked"
		}
	}
	return p
}

func ruleWhere(r mapping.SetRule) string {
	switch {
	case r.Tagger != "":
		return "tagger " + r.Tagger
	case r.Site != "":
		return r.Site
	}
	return "all sites"
}

// yourSetRules are your rules as a set's: renames, drops and category drops
// ticked, skips not.
func (s *Server) yourSetRules() []shareRule {
	return s.shareRows(s.ruleRows(), func(row ruleRow) bool { return !row.Off }, false)
}

func setRuleOf(row ruleRow) (registry.Rule, string) {
	var rule registry.Rule
	switch row.Action {
	case groups.KindTagger:
		category, name, _ := strings.Cut(row.Target, ":")
		if name == row.Match {
			name = ""
		}
		return registry.Rule{Tagger: row.Site, Label: row.Match, Category: category, Rename: name, Drop: row.Target == ""}, ""
	case mapping.RuleKindRename:
		rule = registry.Rule{Tag: row.Match, Rename: row.Target}
	case mapping.RuleKindDrop:
		rule = registry.Rule{Tag: row.Match, Drop: true}
	case mapping.RuleKindCategory:
		rule = registry.Rule{Category: row.Match, Drop: true}
	case mapping.RuleKindSkip:
		rule = registry.Rule{Skip: row.Match}
	}
	rule.Site = row.Site
	switch {
	case row.NotUsed != "":
		return rule, "not used: " + row.NotUsed
	case rule.Category == mapping.EveryCategory:
		return rule, "a set names only the nine built-in categories"
	case row.Site == config.SitePTR && rule.Skip != "":
		return rule, "a set holds no skip for the PTR"
	}
	return rule, ""
}

func (s *Server) groupSetRules(group string, taggers []ruleRow) []shareRule {
	return s.shareRows(slices.Concat(s.ruleRows(), taggers), func(row ruleRow) bool {
		return (group == noGroup && row.Group == "") || (group != noGroup && row.Group == group)
	}, group != noGroup)
}

// shareRows lists a rule a set cannot hold greyed with why, so Build never
// meets a rule the page ticked.
func (s *Server) shareRows(rows []ruleRow, in func(ruleRow) bool, skips bool) []shareRule {
	var out []shareRule
	o := s.checkOptions()
	for _, row := range rows {
		if row.Comment || !in(row) {
			continue
		}
		rule, why := setRuleOf(row)
		if why == "" {
			why = notShareable(rule, o)
		}
		where := ruleWhere(rule)
		if rule.Tagger != "" {
			where += ", from monbooru"
		}
		out = append(out, shareRule{Rule: rule, Text: ruleText(rule), Where: where, Checked: why == "" && (skips || rule.Skip == ""), Why: why})
	}
	return out
}

const noGroup = "-"

// yourShareRules are your rules, then your tagger mappings in monbooru;
// note says why the mappings are missing, when they are.
func (s *Server) yourShareRules(ctx context.Context) (rules []shareRule, note string) {
	rules = s.yourSetRules()
	taggers, note := s.taggerShareRows(ctx)
	return append(rules, s.shareRows(taggers, func(row ruleRow) bool { return !row.Off }, false)...), note
}

func (s *Server) taggerShareRows(ctx context.Context) ([]ruleRow, string) {
	ctx, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	rows, err := s.yourTaggerRows(ctx)
	if errors.Is(err, monbooru.ErrTokenRefused) {
		return nil, "Your tagger mappings in monbooru are not listed: monbooru refused monloader's token. Pair again in Settings."
	}
	if err != nil {
		return nil, "Your tagger mappings in monbooru are not listed: " + err.Error()
	}
	return rows, ""
}

func (s *Server) shareGroup(r *http.Request) (groups.Group, string, bool) {
	name := r.FormValue("group")
	if name == "" || name == noGroup {
		return groups.Group{}, name, true
	}
	f, _, err := s.readGroups()
	if err != nil {
		return groups.Group{}, name, false
	}
	i := slices.IndexFunc(f.Groups, func(g groups.Group) bool { return g.Name == name })
	if i < 0 {
		return groups.Group{}, name, false
	}
	return f.Groups[i], name, true
}

func (s *Server) groupShareRules(ctx context.Context, group string) ([]shareRule, string) {
	taggers, note := s.taggerShareRows(ctx)
	if f, _, _ := s.readGroups(); group != noGroup && !hasTaggerRules(f, group) {
		note = ""
	}
	return s.groupSetRules(group, taggers), note
}

func (s *Server) editedSetRules(name string) []shareRule {
	var out []shareRule
	for _, rule := range s.mapper.SetRules(name, true) {
		out = append(out, shareRule{Rule: rule, Text: ruleText(rule), Where: ruleWhere(rule), Checked: true})
	}
	return out
}

func (s *Server) shareRulesPage(w http.ResponseWriter, r *http.Request) {
	set := r.URL.Query().Get("set")
	data := s.base(r, pageRules, "Share rules - "+s.TitleName())
	group, groupName, ok := s.shareGroup(r)
	if !ok {
		s.NotFoundHandler(w, r)
		return
	}
	rules, note := s.yourShareRules(r.Context())
	if groupName != "" {
		rules, note = s.groupShareRules(r.Context(), groupName)
	}
	fromMonbooru := set == "" && groupName == "" && r.URL.Query().Get("from") == monwire.AppMonbooru
	if fromMonbooru {
		mappings := 0
		for i := range rules {
			rules[i].Checked = rules[i].Tagger != "" && rules[i].Why == ""
			if rules[i].Tagger != "" {
				mappings++
			}
		}
		if mappings == 0 && note == "" {
			note = "monbooru has no tagger mapping of yours to share."
		}
	}
	if set != "" {
		note = ""
		if !slices.ContainsFunc(s.Conf.Current().RuleSets, func(rs config.RuleSet) bool { return rs.Name == set }) {
			s.NotFoundHandler(w, r)
			return
		}
		rules = s.editedSetRules(set)
	}
	v := s.reg.View()
	credit := s.Conf.Current().Registry.Credit
	data["Set"] = set
	if listed, ok := v.Copy.Rules[set]; set != "" && (!ok || (credit != "" && strings.EqualFold(listed.By, credit))) {
		data["ShareName"] = set
	}
	data["ShareRules"] = newSharePick("Rules", "rule", rules)
	data["TaggerNote"] = note
	data["Credit"] = credit
	data["Description"] = v.Copy.Rules[set].Description
	data["Group"] = groupName
	if group.Name != "" {
		data["ShareName"], data["Description"] = group.Name, group.Description
	}
	if set == "" {
		f, _, _ := s.readGroups()
		data["ShareGroups"] = f.Groups
	}
	data["RegWeb"] = s.registryWeb()
	s.RenderTemplate(w, "share_rules", data)
}

func (s *Server) shareRulesBuild(w http.ResponseWriter, r *http.Request) {
	name := strings.TrimSpace(r.FormValue("name"))
	desc, by, base := strings.TrimSpace(r.FormValue("description")), strings.TrimSpace(r.FormValue("by")), r.FormValue("set")
	s.saveCredit(by)
	group, groupName, ok := s.shareGroup(r)
	if !ok {
		http.NotFound(w, r)
		return
	}
	var all []shareRule
	note := ""
	switch {
	case base != "":
		all = s.editedSetRules(base)
	case groupName != "":
		all, note = s.groupShareRules(r.Context(), groupName)
		s.saveGroupDescription(group, desc)
	default:
		all, note = s.yourShareRules(r.Context())
	}
	byKey := map[string]registry.Rule{}
	for _, rule := range all {
		if rule.Why == "" {
			byKey[rule.Key()] = rule.Rule
		}
	}
	v := s.reg.View()
	listed, exists := v.Copy.Rules[name]
	if exists && strings.EqualFold(listed.By, by) {
		by = listed.By
	}
	set := registry.RuleSet{Format: registry.Format, Description: desc, By: by, Base: base}
	gone := 0
	for _, key := range r.Form["rule"] {
		if rule, ok := byKey[key]; ok {
			set.Rules = append(set.Rules, rule)
		} else {
			gone++
		}
	}
	registry.SortRules(set.Rules)
	file := registry.WrittenRuleSet(set)
	res := shareResult{File: string(file)}
	res.Problems = problemTexts(s.checkRuleSet(cmp.Or(name, "x"), file))
	if name == "" {
		res.Problems = append(res.Problems, "the set needs a name")
	}
	if !validLogin(by) {
		res.Problems = append(res.Problems, fmt.Sprintf("by %q is not a login the registry takes: letters, digits and single hyphens, 39 at most", by))
	}
	if gone > 0 {
		gonePhrase := "1 ticked rule is"
		if gone > 1 {
			gonePhrase = fmt.Sprintf("%d ticked rules are", gone)
		}
		res.Problems = append(res.Problems, gonePhrase+" no longer there")
		if note != "" {
			res.Problems = append(res.Problems, note)
		}
	} else if len(set.Rules) == 0 {
		res.Problems = append(res.Problems, "tick at least one rule")
	}
	if !v.Fetched {
		res.Problems = append(res.Problems, notFetched)
	}
	res.Edit = exists && listed.By == by
	res.URL, res.Clip = s.shareURL(registry.KindRules, name, file, res.Edit)
	if exists && listed.By != by {
		res.Problems = append(res.Problems, "the registry has a set named "+name+": pick another name")
	}
	s.RenderTemplate(w, "share_result", res)
}

func (s *Server) saveGroupDescription(group groups.Group, desc string) {
	if group.Name == "" || group.Description == desc || len(desc) > 120 {
		return
	}
	f, _, err := s.readGroups()
	if err != nil {
		return
	}
	for i := range f.Groups {
		if f.Groups[i].Name == group.Name {
			f.Groups[i].Description = desc
		}
	}
	if err := groups.Write(s.groupsPath(), f); err != nil {
		logx.Warnf("rules: the description of group %s was not saved: %v", group.Name, err)
	}
}

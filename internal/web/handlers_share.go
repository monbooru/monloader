package web

import (
	"bytes"
	"cmp"
	"context"
	"encoding/json"
	"fmt"
	"maps"
	"net/http"
	"net/url"
	"slices"
	"strings"
	"time"

	"github.com/monbooru/monloader/internal/config"
	"github.com/monbooru/monloader/internal/mapping"
	"github.com/monbooru/monloader/internal/registry"
	"github.com/monbooru/monloader/internal/shared/contract"
)

// maxPrefill keeps a new-file address GitHub opens with its content under
// what browsers and GitHub take.
const maxPrefill = 6000

type shareResult struct {
	File     string
	Same     bool
	Problems []string
	URL      string
	Clip     bool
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
	for name := range s.reg.View().Copy.Sites {
		o.Sites[name] = true
	}
	return o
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
	if len(cp.Taggers) > 0 {
		o.Taggers = map[string]bool{}
		for tagger := range cp.Taggers {
			o.Taggers[tagger] = true
		}
	}
	base := map[string][]byte{}
	for set := range cp.Rules {
		base[registry.KindRules+"/"+set+".json"] = cp.Raw[registry.KindRules+"/"+set]
	}
	head := maps.Clone(base)
	head[registry.KindRules+"/"+name+".json"] = file
	_, ps := registry.PullRequest(registry.MemFS(base), registry.MemFS(head), "", "-", o)
	return ps
}

func (s *Server) saveCredit(by string) {
	if by != "" && by != s.cfg.Current().Registry.Credit {
		_ = s.cfg.Update(func(c *config.Config) error {
			c.Registry.Credit = by
			return nil
		})
	}
}

// shareSite builds the registry's file of a site from the profile in use.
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
		s.render(w, "share_result", shareResult{Same: true})
		return
	}
	file := registry.WrittenSite(registry.SiteFromProfile(p, desc))
	_, ps := registry.ParseSite(name, file, s.checkOptions())
	res := shareResult{File: string(file), Problems: problemTexts(ps), Kind: registry.KindSites, Name: name}
	res.URL, res.Clip = s.shareURL(registry.KindSites, name, file, exists)
	s.render(w, "share_result", res)
}

type shareRule struct {
	registry.Rule
	Text    string
	Where   string
	Checked bool
}

// Key names the rule by what it says, so a tick still means the same rule
// when the list is built again with rules added or gone.
func (r shareRule) Key() string {
	b, _ := json.Marshal(r.Rule)
	return string(b)
}

// sharePick is a list of rules to tick, each with where it applies.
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
		} else if r.Skip != "" {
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
	var out []shareRule
	for _, row := range s.ruleRows() {
		if row.Comment || row.NotUsed != "" {
			continue
		}
		var rule registry.Rule
		switch row.Action {
		case mapping.RuleKindRename:
			rule = registry.Rule{Tag: row.Match, Rename: row.Target}
		case mapping.RuleKindDrop:
			rule = registry.Rule{Tag: row.Match, Drop: true}
		case mapping.RuleKindCategory:
			if row.Match == mapping.EveryCategory {
				continue
			}
			rule = registry.Rule{Category: row.Match, Drop: true}
		case mapping.RuleKindSkip:
			rule = registry.Rule{Skip: row.Match}
		default:
			continue
		}
		if row.Site == config.SitePTR && rule.Skip != "" {
			continue
		}
		rule.Site = row.Site
		out = append(out, shareRule{Rule: rule, Text: ruleText(mapping.SetRule(rule)), Where: ruleWhere(mapping.SetRule(rule)), Checked: rule.Skip == ""})
	}
	return out
}

// yourShareRules are your rules, then your tagger mappings in monbooru;
// note says why the mappings are missing, when they are.
func (s *Server) yourShareRules(ctx context.Context) (rules []shareRule, note string) {
	rules = s.yourSetRules()
	ctx, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	mappings, err := s.client.TaggerRules(ctx)
	if err != nil {
		return rules, "Your tagger mappings in monbooru are not listed: " + err.Error()
	}
	for _, m := range mappings {
		rule := registry.Rule{Tagger: m.Tagger, Label: m.Label, Category: m.Category, Rename: m.Name, Drop: m.Category == ""}
		rules = append(rules, shareRule{Rule: rule, Text: ruleText(mapping.SetRule(rule)), Where: ruleWhere(mapping.SetRule(rule)) + ", from monbooru", Checked: true})
	}
	return rules, ""
}

func (s *Server) editedSetRules(name string) []shareRule {
	var out []shareRule
	for _, rule := range s.mapper.SetRulesEdited(name) {
		out = append(out, shareRule{Rule: registry.Rule(rule), Text: ruleText(rule), Where: ruleWhere(rule), Checked: true})
	}
	return out
}

func (s *Server) shareRulesPage(w http.ResponseWriter, r *http.Request) {
	set := r.URL.Query().Get("set")
	data := s.base(r, pageRules, "Share rules - "+s.titleName())
	rules, note := s.yourShareRules(r.Context())
	fromMonbooru := set == "" && r.URL.Query().Get("from") == contract.AppMonbooru
	if fromMonbooru {
		for i := range rules {
			rules[i].Checked = rules[i].Tagger != ""
		}
	}
	if set != "" {
		note = ""
		if !slices.ContainsFunc(s.cfg.Current().RuleSets, func(rs config.RuleSet) bool { return rs.Name == set }) {
			http.NotFound(w, r)
			return
		}
		rules = s.editedSetRules(set)
	}
	v := s.reg.View()
	credit := s.cfg.Current().Registry.Credit
	data["Set"] = set
	if listed, ok := v.Copy.Rules[set]; set != "" && (!ok || (credit != "" && listed.By == credit)) {
		data["ShareName"] = set
	}
	pick := newSharePick("Rules", "rule", rules)
	if fromMonbooru {
		pick.Note = "only your tagger mappings from monbooru start ticked"
	}
	data["ShareRules"] = pick
	data["TaggerNote"] = note
	data["Credit"] = credit
	data["Description"] = v.Copy.Rules[set].Description
	data["RegWeb"] = s.registryWeb()
	s.render(w, "share_rules", data)
}

func (s *Server) shareRulesBuild(w http.ResponseWriter, r *http.Request) {
	name := strings.TrimSpace(r.FormValue("name"))
	desc, by, base := strings.TrimSpace(r.FormValue("description")), strings.TrimSpace(r.FormValue("by")), r.FormValue("set")
	s.saveCredit(by)
	var all []shareRule
	note := ""
	if base != "" {
		all = s.editedSetRules(base)
	} else {
		all, note = s.yourShareRules(r.Context())
	}
	byKey := map[string]registry.Rule{}
	for _, rule := range all {
		byKey[rule.Key()] = rule.Rule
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
	res := shareResult{File: string(file), Kind: registry.KindRules, Name: name}
	res.Problems = problemTexts(s.checkRuleSet(cmp.Or(name, "x"), file))
	if name == "" {
		res.Problems = append(res.Problems, "the set needs a name")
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
	listed, exists := s.reg.View().Copy.Rules[name]
	res.URL, res.Clip = s.shareURL(registry.KindRules, name, file, exists && listed.By == by)
	if exists && listed.By != by {
		res.Problems = append(res.Problems, "the registry has a set named "+name+": pick another name")
	}
	s.render(w, "share_result", res)
}

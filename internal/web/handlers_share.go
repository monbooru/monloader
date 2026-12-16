package web

import (
	"cmp"
	"net/http"
	"net/url"
	"slices"
	"strconv"
	"strings"

	"github.com/monbooru/monloader/internal/config"
	"github.com/monbooru/monloader/internal/mapping"
	"github.com/monbooru/monloader/internal/registry"
)

// maxPrefill keeps a new-file address GitHub opens with its content under
// what browsers and GitHub take.
const maxPrefill = 6000

type shareResult struct {
	File     string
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
		out = append(out, p.Error())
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
	desc, by := strings.TrimSpace(r.FormValue("share_description")), strings.TrimSpace(r.FormValue("share_by"))
	s.saveCredit(by)
	p.TagRules = nil
	file := registry.WrittenSite(registry.SiteFromProfile(p, desc, by))
	_, ps := registry.ParseSite(name, file, s.checkOptions())
	_, exists := s.reg.View().Copy.Sites[name]
	res := shareResult{File: string(file), Problems: problemTexts(ps), Kind: registry.KindSites, Name: name}
	res.URL, res.Clip = s.shareURL(registry.KindSites, name, file, exists)
	s.render(w, "share_result", res)
}

type shareRule struct {
	registry.Rule
	Text    string
	Checked bool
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
			rule = registry.Rule{Category: row.Match, Drop: true}
		case mapping.RuleKindSkip:
			rule = registry.Rule{Skip: row.Match}
		default:
			continue
		}
		if row.Site != "" && row.Site != config.SitePTR {
			rule.Site = row.Site
		} else if row.Site == config.SitePTR {
			continue
		}
		out = append(out, shareRule{Rule: rule, Text: ruleText(mapping.SetRule(rule)), Checked: rule.Skip == ""})
	}
	return out
}

func (s *Server) editedSetRules(name string) []shareRule {
	var out []shareRule
	for _, rule := range s.mapper.SetRulesEdited(name) {
		out = append(out, shareRule{Rule: registry.Rule(rule), Text: ruleText(rule), Checked: true})
	}
	return out
}

func (s *Server) shareRulesPage(w http.ResponseWriter, r *http.Request) {
	set := r.URL.Query().Get("set")
	data := s.base(r, pageRules, "Share rules - "+s.titleName())
	rules := s.yourSetRules()
	if set != "" {
		if !slices.ContainsFunc(s.cfg.Current().RuleSets, func(rs config.RuleSet) bool { return rs.Name == set }) {
			http.NotFound(w, r)
			return
		}
		rules = s.editedSetRules(set)
	}
	v := s.reg.View()
	data["Set"] = set
	data["ShareRules"] = rules
	data["Credit"] = s.cfg.Current().Registry.Credit
	data["Description"] = v.Copy.Rules[set].Description
	data["RegWeb"] = s.registryWeb()
	s.render(w, "share_rules", data)
}

func (s *Server) shareRulesBuild(w http.ResponseWriter, r *http.Request) {
	name := strings.TrimSpace(r.FormValue("name"))
	desc, by, base := strings.TrimSpace(r.FormValue("description")), strings.TrimSpace(r.FormValue("by")), r.FormValue("set")
	s.saveCredit(by)
	all := s.yourSetRules()
	if base != "" {
		all = s.editedSetRules(base)
	}
	set := registry.RuleSet{Format: registry.Format, Description: desc, By: by, Base: base}
	for _, v := range r.Form["rule"] {
		if i, err := strconv.Atoi(v); err == nil && i >= 0 && i < len(all) {
			set.Rules = append(set.Rules, all[i].Rule)
		}
	}
	registry.SortRules(set.Rules)
	file := registry.WrittenRuleSet(set)
	res := shareResult{File: string(file), Kind: registry.KindRules, Name: name}
	_, ps := registry.ParseRuleSet(cmp.Or(name, "x"), file, s.checkOptions())
	res.Problems = problemTexts(ps)
	if name == "" {
		res.Problems = append(res.Problems, "the set needs a name")
	}
	listed, exists := s.reg.View().Copy.Rules[name]
	res.URL, res.Clip = s.shareURL(registry.KindRules, name, file, exists && listed.By == by)
	if exists && listed.By != by {
		res.Problems = append(res.Problems, "the registry has a set named "+name+": pick another name")
	}
	s.render(w, "share_result", res)
}

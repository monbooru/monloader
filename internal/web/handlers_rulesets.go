package web

import (
	"cmp"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"slices"
	"strings"

	"github.com/monbooru/moncore/logx"
	"github.com/monbooru/monloader/internal/config"
	"github.com/monbooru/monloader/internal/mapping"
	"github.com/monbooru/monloader/internal/registry"
	"github.com/monbooru/monloader/internal/sets"
	"github.com/monbooru/monwire"
)

type setBlock struct {
	Ord         int
	Name        string
	Description string
	On          bool
	First, Last bool
	Edits       int
	Update      bool
	State       string
	Warn        bool
}

type setOffer struct {
	Name, Description string
}

func (s *Server) setBlocks(v registry.View) []setBlock {
	cfg := s.Conf.Current()
	var out []setBlock
	for i, rs := range cfg.RuleSets {
		b := setBlock{Ord: i + 2, Name: rs.Name, On: rs.On, First: i == 0, Last: i == len(cfg.RuleSets)-1, Edits: len(rs.Edits)}
		listed, inCopy := v.Copy.Rules[rs.Name]
		if inCopy {
			b.Description = listed.Description
		}
		reason := v.Copy.Index.IsWithdrawn(registry.KindRules, rs.Name)
		switch problem := s.mapper.SetProblem(rs.Name); {
		case problem != "":
			b.State, b.Warn = "not read: "+problem, true
		case reason != "":
			b.State, b.Warn = "withdrawn: "+reason, true
		case !inCopy:
			b.State = "not in the registry"
		default:
			b.Update = rs.SHA256 != sets.Hash(v.Copy.Raw[registry.KindRules+"/"+rs.Name])
		}
		out = append(out, b)
	}
	return out
}

func (s *Server) setLines(v registry.View) []sets.Line {
	cfg := s.Conf.Current()
	return sets.Lines(cfg, s.mapper.SetsPath(), withdrawnOf(v.Copy, registry.KindRules))
}

func (s *Server) setOffers(v registry.View) []setOffer {
	var out []setOffer
	for _, name := range sets.Offered(s.Conf.Current(), v.Copy.Index.Defaults.Rules) {
		if set, ok := v.Copy.Rules[name]; ok && v.Copy.Index.IsWithdrawn(registry.KindRules, name) == "" {
			out = append(out, setOffer{Name: name, Description: set.Description})
		}
	}
	return out
}

func (s *Server) fillSets(data map[string]any) {
	v := s.reg.View()
	data["SetBlocks"] = s.setBlocks(v)
	data["SetLines"] = s.setLines(v)
	data["SetOffers"] = s.setOffers(v)
}

func (s *Server) setBack(w http.ResponseWriter, r *http.Request, kind, msg string) {
	if r.FormValue("from") == "registry" {
		http.Redirect(w, r, s.registryPlace(r, registry.KindRules).URL()+"&kind="+kind+"&msg="+url.QueryEscape(msg), http.StatusSeeOther)
		return
	}
	loc := "/rules?kind=" + kind + "&section=rules&msg=" + url.QueryEscape(msg)
	if name := r.PathValue("name"); kind == "ok" && name != "" {
		loc += "#set-" + name
	}
	http.Redirect(w, r, loc, http.StatusSeeOther)
}

func (s *Server) setAction(w http.ResponseWriter, r *http.Request) {
	name, op := r.PathValue("name"), r.PathValue("op")
	if !mapping.ValidCategoryName(name) {
		http.NotFound(w, r)
		return
	}
	v := s.reg.View()
	dir := s.mapper.SetsPath()
	msg := ""
	var report sets.Report
	err := s.Conf.Update(func(c *config.Config) error {
		switch op {
		case "add":
			data, ok := v.Copy.Raw[registry.KindRules+"/"+name]
			if !ok || v.Copy.Index.IsWithdrawn(registry.KindRules, name) != "" {
				return fmt.Errorf("set %s is not offered by the registry", name)
			}
			msg = "Added " + name + "."
			return sets.Add(c, dir, name, data)
		case "update":
			data, ok := v.Copy.Raw[registry.KindRules+"/"+name]
			if !ok {
				return fmt.Errorf("set %s is not in the registry", name)
			}
			rep, err := sets.Update(c, dir, name, data)
			if msg == "" {
				report, msg = rep, "Updated "+name+"."
			}
			return err
		case "on", "off":
			msg = "Turned " + op + " set " + name + "."
			sets.Switch(c, name, op == "on", v.Copy.Index.IsWithdrawn(registry.KindRules, name) != "")
		case "up", "down":
			msg = "Moved set " + name + " " + op + "."
			sets.Move(c, name, op == "up")
		case "remove":
			msg = "Removed " + name + "."
			return sets.Remove(c, name, v.Copy.Index.Defaults.Rules)
		case "dismiss":
			sets.Dismiss(c, name)
		default:
			return errNotFound
		}
		return nil
	})
	switch {
	case errors.Is(err, errNotFound):
		http.NotFound(w, r)
		return
	case err != nil:
		s.setBack(w, r, "err", err.Error())
		return
	}
	if op == "remove" {
		if err := sets.DeleteCopy(dir, name); err != nil {
			logx.Warnf("rules: set %s is removed, its copy stays: %v", name, err)
		}
	}
	s.mapper.ReloadSets()
	if line := updateReport(report); line != "" {
		msg += " " + line
	}
	if msg == "" {
		http.Redirect(w, r, "/rules#set-"+name, http.StatusSeeOther)
		return
	}
	s.setBack(w, r, "ok", msg)
}

var errNotFound = errors.New("not found")

func editText(e config.RuleEdit) string {
	switch {
	case e.Kind == "tagger":
		return "label " + e.Key + " (tagger " + e.Site + ")"
	case e.Site != "":
		return e.Key + " (" + e.Site + ")"
	}
	return e.Key
}

func joinAnd(names []string) string {
	if len(names) < 2 {
		return strings.Join(names, "")
	}
	return strings.Join(names[:len(names)-1], ", ") + " and " + names[len(names)-1]
}

func ruleText(r mapping.SetRule) string {
	switch {
	case r.Tagger != "" && r.Drop:
		return "drop label " + r.Label
	case r.Tagger != "" && r.Rename != "":
		return "label " + r.Label + " to " + r.Category + ":" + r.Rename
	case r.Tagger != "":
		return "label " + r.Label + " to " + r.Category
	case r.Skip != "":
		return "skip " + r.Skip
	case r.Category != "":
		return "drop category " + r.Category
	case r.Drop:
		return "drop " + r.Tag
	}
	return r.Tag + " to " + r.Rename
}

func updateReport(rep sets.Report) string {
	var parts []string
	if len(rep.Dropped) > 0 {
		var names []string
		for _, e := range rep.Dropped {
			names = append(names, editText(e))
		}
		if len(names) == 1 {
			parts = append(parts, "Your edit on "+names[0]+" went with its rule, which the set no longer has.")
		} else {
			parts = append(parts, "Your edits on "+joinAnd(names)+" went with their rules, which the set no longer has.")
		}
	}
	for _, b := range rep.Both {
		parts = append(parts, "Kept your edit on "+editText(b.Edit)+"; the registry's rule is now "+ruleText(b.Theirs)+".")
	}
	return strings.Join(parts, " ")
}

func (s *Server) dismissDefault(w http.ResponseWriter, r *http.Request) {
	name := r.PathValue("name")
	if !mapping.ValidCategoryName(name) {
		http.NotFound(w, r)
		return
	}
	if err := s.Conf.Update(func(c *config.Config) error {
		sets.DismissDefault(c, name)
		return nil
	}); err != nil {
		s.setBack(w, r, "err", err.Error())
		return
	}
	http.Redirect(w, r, "/rules", http.StatusSeeOther)
}

type setRuleRow struct {
	Kind, Site, Key string
	Act, To         string
	Why, Link       string
	Off, Changed    bool
	CanEdit         bool
	Theirs          string
	Refused, Draft  string
}

type setEditForm struct {
	kind, site, key, rename, refused string
}

// taggerLink is where monbooru shows what a tagger does with a label,
// empty when monbooru's address is not known.
func (s *Server) taggerLink(tagger, label string) string {
	base := s.monbooruWebBase()
	if base == "" {
		return ""
	}
	return base + "/settings?tagger=" + url.QueryEscape(tagger) + "&panel=mappings&q=" + url.QueryEscape(label)
}

func (s *Server) setDialog(w http.ResponseWriter, r *http.Request) {
	if data, ok := s.setDialogData(r, r.PathValue("name"), setEditForm{}); ok {
		s.RenderTemplate(w, "set_dialog", data)
		return
	}
	http.NotFound(w, r)
}

func (s *Server) setDialogData(r *http.Request, name string, posted setEditForm) (map[string]any, bool) {
	cfg := s.Conf.Current()
	i := slices.IndexFunc(cfg.RuleSets, func(rs config.RuleSet) bool { return rs.Name == name })
	if i < 0 {
		return nil, false
	}
	ref := cfg.RuleSets[i]
	var rules, taggers []setRuleRow
	for _, rule := range s.mapper.SetRules(name, false) {
		row := setRuleRow{Kind: rule.EditKind(), Site: rule.EditSite(), Key: rule.EditKey(), CanEdit: rule.Tag != ""}
		now := rule
		if j := slices.IndexFunc(ref.Edits, func(e config.RuleEdit) bool {
			return e.Kind == row.Kind && e.Site == row.Site && e.Key == row.Key
		}); j >= 0 {
			e := ref.Edits[j]
			row.Off = e.Off
			if row.CanEdit && (e.Drop || e.Rename != "") {
				row.Changed, row.Theirs = true, cmp.Or(rule.Rename, "drop tag")
				now.Rename, now.Drop = e.Rename, e.Rename == ""
			}
		}
		row.Act, row.To = "rename", now.Rename
		switch {
		case rule.Skip != "":
			row.Act = "skip post"
		case rule.Category != "" && rule.Tagger == "":
			row.Act = "drop category"
		case now.Drop:
			row.Act = "drop"
		case rule.Tagger != "":
			row.Act, row.To = "map", strings.TrimSuffix(rule.Category+":"+rule.Rename, ":")
		}
		if ref.On && !row.Off {
			row.Why = s.mapper.SetRuleUse(name, now)
		}
		row.Draft = row.To
		if posted.refused != "" && posted.kind == row.Kind && posted.site == row.Site && posted.key == row.Key {
			row.Refused, row.Draft = posted.refused, posted.rename
		}
		if rule.Tagger != "" {
			row.Link = s.taggerLink(rule.Tagger, rule.Label)
			taggers = append(taggers, row)
		} else {
			rules = append(rules, row)
		}
	}
	set := s.reg.View().Copy.Rules[name]
	return map[string]any{
		"Name": name, "On": ref.On, "Rules": rules, "Taggers": taggers, "Count": len(rules) + len(taggers), "CSRF": s.csrf(r),
		"Description": set.Description, "By": set.By, "Problem": s.mapper.SetProblem(name),
		"Paired": s.hasPairedToken(monwire.AppMonbooru),
	}, true
}

func (s *Server) setEdit(w http.ResponseWriter, r *http.Request) {
	name, do := r.PathValue("name"), r.FormValue("do")
	posted := setEditForm{kind: r.FormValue("kind"), site: r.FormValue("site"), key: r.FormValue("key"), rename: r.FormValue("rename")}
	rename := mapping.NormalizeRuleTarget(posted.rename)
	rules := s.mapper.SetRules(name, false)
	i := slices.IndexFunc(rules, func(rule mapping.SetRule) bool {
		return rule.EditKind() == posted.kind && rule.EditSite() == posted.site && rule.EditKey() == posted.key
	})
	if i < 0 {
		http.NotFound(w, r)
		return
	}
	rule := rules[i]
	if rule.Tag == "" && (do == "rename" || do == "drop") {
		http.NotFound(w, r)
		return
	}
	switch {
	case do != "rename":
	case rename == "":
		posted.refused = "A rename needs a tag name."
	case mapping.CheckTagRules(map[string]string{posted.key: rename}) != nil:
		posted.refused = fmt.Sprintf("%s to %s is not a rule a save would keep.", posted.key, rename)
	}
	what := editText(config.RuleEdit{Kind: posted.kind, Site: posted.site, Key: posted.key})
	msg := what + " in set " + name + " is the registry's rule again."
	if posted.refused == "" {
		if err := s.Conf.Update(func(c *config.Config) error {
			i := slices.IndexFunc(c.RuleSets, func(rs config.RuleSet) bool { return rs.Name == name })
			if i < 0 {
				return errNotFound
			}
			same := func(e config.RuleEdit) bool {
				return e.Kind == posted.kind && e.Site == posted.site && e.Key == posted.key
			}
			e := config.RuleEdit{Kind: posted.kind, Site: posted.site, Key: posted.key}
			if was := slices.IndexFunc(c.RuleSets[i].Edits, same); was >= 0 {
				e = c.RuleSets[i].Edits[was]
			}
			switch do {
			case "on", "off":
				e.Off = do == "off"
			case "drop":
				e.Drop, e.Rename = !rule.Drop, ""
			case "rename":
				e.Drop, e.Rename = false, rename
				if rename == rule.Rename {
					e.Rename = ""
				}
			default:
				e.Drop, e.Rename = false, ""
			}
			switch {
			case do == "off":
				msg = "Turned off " + what + " in set " + name + "."
			case do == "on":
				msg = "Turned " + what + " on again in set " + name + "."
			case e.Drop:
				msg = "Set " + name + " now drops " + what + ", by your edit."
			case e.Rename != "":
				msg = "Set " + name + " now renames " + what + " to " + rename + ", by your edit."
			}
			edits := slices.DeleteFunc(c.RuleSets[i].Edits, same)
			if e.Off || e.Drop || e.Rename != "" {
				edits = append(edits, e)
			}
			c.RuleSets[i].Edits = edits
			return nil
		}); err != nil {
			posted.refused = err.Error()
		}
		s.mapper.ReloadSets()
	}
	taggers := s.askTaggerRules(r)
	data, ok := s.setDialogData(r, name, posted)
	if !ok {
		http.NotFound(w, r)
		return
	}
	if posted.refused == "" {
		cornerSaid(w, "ok", msg)
	}
	s.RenderTemplate(w, "set_dialog", data)
	s.RenderTemplate(w, "rule_sets", map[string]any{"SetBlocks": s.setBlocks(s.reg.View()), "SetOffers": s.setOffers(s.reg.View()), "CSRFToken": s.csrf(r), "OOB": true})
	s.RenderTemplate(w, "rule_opts", map[string]any{"RuleChooser": s.ruleChooser(slices.Concat(s.ruleRows(), taggers().Rows)), "OOB": true})
}

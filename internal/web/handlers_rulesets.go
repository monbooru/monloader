package web

import (
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"slices"
	"strings"

	"github.com/monbooru/monloader/internal/config"
	"github.com/monbooru/monloader/internal/mapping"
	"github.com/monbooru/monloader/internal/registry"
	"github.com/monbooru/monloader/internal/sets"
	"github.com/monbooru/monloader/internal/shared/contract"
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
	cfg := s.cfg.Current()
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
	cfg := s.cfg.Current()
	return sets.Lines(cfg, s.mapper.SetsPath(), withdrawnOf(v.Copy, registry.KindRules))
}

func (s *Server) setOffers(v registry.View) []setOffer {
	var out []setOffer
	for _, name := range sets.Offered(s.cfg.Current(), v.Copy.Index.Defaults.Rules) {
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

// setBack answers a set's action where it was asked: the Registry tab or
// Rules.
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
	err := s.cfg.Update(func(c *config.Config) error {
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
			sets.Switch(c, name, op == "on", v.Copy.Index.IsWithdrawn(registry.KindRules, name) != "")
		case "up", "down":
			sets.Move(c, name, op == "up")
		case "remove":
			msg = "Removed " + name + "."
			return sets.Remove(c, dir, name, v.Copy.Index.Defaults.Rules)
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
	if err := s.cfg.Update(func(c *config.Config) error {
		sets.DismissDefault(c, name)
		return nil
	}); err != nil {
		s.setBack(w, r, "err", err.Error())
		return
	}
	http.Redirect(w, r, "/rules", http.StatusSeeOther)
}

type setRuleRow struct {
	mapping.SetRule
	Text, Use, Edit string
	Off, Changed    bool
	Drops           bool
	Rename          string
	Kind, Key       string
	Link            string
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
	name := r.PathValue("name")
	cfg := s.cfg.Current()
	i := slices.IndexFunc(cfg.RuleSets, func(rs config.RuleSet) bool { return rs.Name == name })
	if i < 0 {
		http.NotFound(w, r)
		return
	}
	ref := cfg.RuleSets[i]
	var rows []setRuleRow
	taggers := false
	for _, rule := range s.mapper.SetRules(name) {
		row := setRuleRow{SetRule: rule, Text: ruleText(rule), Kind: rule.EditKind(), Key: rule.EditKey(), Rename: rule.Rename}
		if rule.Tagger != "" {
			row.Link = s.taggerLink(rule.Tagger, rule.Label)
			taggers = true
		}
		if j := slices.IndexFunc(ref.Edits, func(e config.RuleEdit) bool {
			return e.Kind == rule.EditKind() && e.Site == rule.EditSite() && e.Key == rule.EditKey()
		}); j >= 0 {
			e := ref.Edits[j]
			switch {
			case e.Off:
				row.Off = true
			case e.Drop:
				row.Changed, row.Edit = true, "drop "+rule.Tag
			case e.Rename != "":
				row.Changed, row.Edit, row.Rename = true, rule.Tag+" to "+e.Rename, e.Rename
			}
		}
		row.Drops = rule.Tag != "" && (row.Edit == "drop "+rule.Tag || (rule.Drop && !row.Changed))
		switch {
		case !ref.On:
			row.Use = "the set is off"
		case row.Off:
			row.Use = "off by you"
		default:
			edited := rule
			if row.Changed {
				edited.Rename, edited.Drop = row.Rename, row.Rename == ""
			}
			if why := s.mapper.SetRuleUse(name, edited); why != "" {
				row.Use = "not used: " + why
			}
		}
		rows = append(rows, row)
	}
	v := s.reg.View()
	data := map[string]any{
		"Name": name, "On": ref.On, "Rows": rows, "CSRF": s.csrf(r),
		"Description": v.Copy.Rules[name].Description, "By": v.Copy.Rules[name].By,
		"Problem": s.mapper.SetProblem(name),
		"Taggers": taggers, "Paired": s.hasPairedToken(contract.AppMonbooru),
	}
	s.render(w, "set_dialog", data)
}

// setEdit writes one edit of a set's rule: off, on again, a rename, a
// drop, or back to the registry's.
func (s *Server) setEdit(w http.ResponseWriter, r *http.Request) {
	name := r.PathValue("name")
	kind, site, key := r.FormValue("kind"), r.FormValue("site"), r.FormValue("key")
	rename := mapping.NormalizeRuleTarget(r.FormValue("rename"))
	rules := s.mapper.SetRules(name)
	if !slices.ContainsFunc(rules, func(rule mapping.SetRule) bool {
		return rule.EditKind() == kind && rule.EditSite() == site && rule.EditKey() == key
	}) {
		http.NotFound(w, r)
		return
	}
	if r.FormValue("do") == "rename" && rename == "" {
		s.setBack(w, r, "err", "A rename needs a tag name.")
		return
	}
	if rename != "" && mapping.CheckTagRules(map[string]string{key: rename}) != nil {
		s.setBack(w, r, "err", fmt.Sprintf("%s to %s is not a rule a save would keep.", key, rename))
		return
	}
	what := editText(config.RuleEdit{Kind: kind, Site: site, Key: key})
	msg := what + " in set " + name + " is the registry's rule again."
	err := s.cfg.Update(func(c *config.Config) error {
		i := slices.IndexFunc(c.RuleSets, func(rs config.RuleSet) bool { return rs.Name == name })
		if i < 0 {
			return errNotFound
		}
		was := slices.IndexFunc(c.RuleSets[i].Edits, func(e config.RuleEdit) bool {
			return e.Kind == kind && e.Site == site && e.Key == key
		})
		if was >= 0 && c.RuleSets[i].Edits[was].Off {
			msg = "Turned " + what + " on again in set " + name + "."
		}
		edits := slices.DeleteFunc(c.RuleSets[i].Edits, func(e config.RuleEdit) bool {
			return e.Kind == kind && e.Site == site && e.Key == key
		})
		e := config.RuleEdit{Kind: kind, Site: site, Key: key}
		switch r.FormValue("do") {
		case "off":
			e.Off = true
			msg = "Turned off " + what + " in set " + name + "."
		case "drop":
			e.Drop = kind == "rename"
			if e.Drop {
				msg = "Set " + name + " now drops " + what + ", by your edit."
			}
		case "rename":
			e.Rename = rename
			msg = "Set " + name + " now renames " + what + " to " + rename + ", by your edit."
		}
		if e.Off || e.Drop || e.Rename != "" {
			edits = append(edits, e)
		}
		c.RuleSets[i].Edits = edits
		return nil
	})
	if err != nil {
		s.setBack(w, r, "err", err.Error())
		return
	}
	s.mapper.ReloadSets()
	http.Redirect(w, r, "/rules?set="+url.QueryEscape(name)+"&kind=ok&section=rules&msg="+url.QueryEscape(msg)+"#set-"+name, http.StatusSeeOther)
}

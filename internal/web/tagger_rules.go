package web

import (
	"context"
	"errors"
	"net/http"
	"slices"
	"strings"
	"time"

	"github.com/monbooru/monloader/internal/groups"
	"github.com/monbooru/monloader/internal/monbooru"
	"github.com/monbooru/monloader/internal/outcome"
	"github.com/monbooru/monwire/loader"
	"github.com/monbooru/monwire/send"
	"github.com/monbooru/monwire/tagname"
)

const taggerView = "tagger:"

// yourTaggers is what monbooru answered with your tagger rules, or the note
// saying why they are not listed.
type yourTaggers struct {
	Rows []ruleRow
	Why  string
	Warn bool
}

func (y yourTaggers) Note() string {
	switch {
	case y.Why == "":
		return ""
	case y.Warn:
		return y.Why + " Their groups are kept."
	}
	return y.Why
}

func (s *Server) askTaggerRules(r *http.Request) func() yourTaggers {
	if s.Conf.Current().Monbooru.APIToken == "" {
		return func() yourTaggers {
			return yourTaggers{Why: "Your tagger rules are not listed: monbooru is not paired."}
		}
	}
	answer := make(chan yourTaggers, 1)
	go func() {
		ctx, cancel := context.WithTimeout(r.Context(), 4*time.Second)
		defer cancel()
		rows, err := s.yourTaggerRows(ctx)
		if err != nil {
			answer <- yourTaggers{Why: "Your tagger rules are not listed: " + taggerRulesWhy(err), Warn: true}
			return
		}
		answer <- yourTaggers{Rows: rows}
	}()
	return func() yourTaggers { return <-answer }
}

// yourTaggerRows are your tagger rules in monbooru, each with its group here.
func (s *Server) yourTaggerRows(ctx context.Context) ([]ruleRow, error) {
	rules, err := s.client.TaggerRules(ctx)
	if err != nil {
		return nil, err
	}
	rows := make([]ruleRow, 0, len(rules))
	for _, rule := range rules {
		rows = append(rows, taggerRuleRow(rule))
	}
	f, _, _ := s.readGroups()
	return taggersInGroups(rows, f), nil
}

func taggerRulesWhy(err error) string {
	var ce *outcome.CodedError
	switch {
	case errors.Is(err, monbooru.ErrTokenRefused):
		return "monbooru refused monloader's token. Pair again in Settings."
	case errors.As(err, &ce) && ce.Code != send.CodeMonbooruRejected:
		return "monbooru does not answer."
	case ce != nil:
		return "monbooru answered " + ce.Msg + "."
	}
	return "monbooru's answer could not be read."
}

func taggerRuleRow(rule loader.TaggerRule) ruleRow {
	row := ruleRow{Action: groups.KindTagger, Match: rule.Label, Site: rule.Tagger}
	if rule.Category != "" {
		name := rule.Name
		if name == "" {
			name = rule.Label
		}
		row.Target = rule.Category + ":" + name
	}
	return row
}

func postedTaggerRows(rows []ruleRow) []ruleRow {
	var out []ruleRow
	for _, row := range rows {
		if row.Action == groups.KindTagger {
			out = append(out, row)
		}
	}
	return out
}

// taggersInGroups places the rows by the saved groups, a group that is off
// included: its tagger rules stay in monbooru.
func taggersInGroups(rows []ruleRow, f groups.File) []ruleRow {
	type member struct{ tagger, label string }
	in := map[member]groups.Group{}
	for _, g := range f.Groups {
		for _, m := range g.Rules {
			if m.Kind == groups.KindTagger {
				in[member{m.Site, m.Key}] = g
			}
		}
	}
	out := slices.Clone(rows)
	for i := range out {
		g := in[member{out[i].Site, out[i].Match}]
		out[i].Group, out[i].Off = g.Name, g.Off
	}
	return out
}

func hasTaggerRules(f groups.File, group string) bool {
	return slices.ContainsFunc(f.Groups, func(g groups.Group) bool {
		return g.Name == group && slices.ContainsFunc(g.Rules, func(m groups.Rule) bool { return m.Kind == groups.KindTagger })
	})
}

// keepTaggerRules carries the tagger rules of the saved groups over a save
// whose page did not list them. listed are the taggers it did list, nil when
// monbooru did not answer: a rule of another one stays in a group that is off,
// or it would apply again once the tagger is back.
func keepTaggerRules(f, saved groups.File, gs []ruleGroup, listed map[string]bool) {
	for i, g := range gs {
		for _, was := range saved.Groups {
			if was.Name != g.Key {
				continue
			}
			for _, m := range was.Rules {
				if m.Kind == groups.KindTagger && (listed == nil || !g.On && !listed[m.Site]) {
					f.Groups[i].Rules = append(f.Groups[i].Rules, m)
				}
			}
		}
	}
}

func viewName(view string) string {
	if name, ok := strings.CutPrefix(view, taggerView); ok {
		return "tagger " + name
	}
	return view
}

type taggerFound struct {
	Text, Where, Link, NotUsed string
	Yours                      bool
}

// taggersFor lists the tagger rules for a label in the order monbooru reads
// them: yours, then the sets'.
func (s *Server) taggersFor(label string, yours []ruleRow) []taggerFound {
	label = tagname.Normalize(label)
	var out []taggerFound
	used := map[string]bool{}
	for _, row := range yours {
		if label == "" || tagname.Normalize(row.Match) != label {
			continue
		}
		rule, _ := setRuleOf(row)
		found := taggerFound{Text: ruleText(rule), Where: "tagger " + row.Site + ", yours", Link: s.taggerLink(row.Site, row.Match), Yours: true}
		if row.Off {
			found.NotUsed = "group " + row.Group + " is off"
		} else {
			used[row.Site] = true
		}
		out = append(out, found)
	}
	for _, f := range s.mapper.FindTaggerRules(label) {
		found := taggerFound{Text: ruleText(f.SetRule), Where: "tagger " + f.Tagger + ", set " + f.Set, Link: s.taggerLink(f.Tagger, f.Label), NotUsed: f.NotUsed}
		if used[f.Tagger] {
			found.NotUsed = "your rule is above it"
		}
		out = append(out, found)
	}
	return out
}

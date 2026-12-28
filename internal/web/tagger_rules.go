package web

import (
	"context"
	"errors"
	"net/http"
	"strings"
	"time"

	"github.com/monbooru/monloader/internal/monbooru"
	"github.com/monbooru/monloader/internal/outcome"
	"github.com/monbooru/monwire/loader"
	"github.com/monbooru/monwire/send"
)

const (
	ruleKindTagger = "tagger"
	taggerView     = "tagger:"
)

// yourTaggers is what monbooru answered with your tagger rules, or the note
// saying why they are not listed.
type yourTaggers struct {
	Rows []ruleRow
	Note string
	Warn bool
}

func (s *Server) askTaggerRules(r *http.Request) func() yourTaggers {
	if s.Conf.Current().Monbooru.APIToken == "" {
		return func() yourTaggers {
			return yourTaggers{Note: "Your tagger rules are not listed: monbooru is not paired."}
		}
	}
	answer := make(chan yourTaggers, 1)
	go func() {
		ctx, cancel := context.WithTimeout(r.Context(), 4*time.Second)
		defer cancel()
		rules, err := s.client.TaggerRules(ctx)
		if err != nil {
			answer <- yourTaggers{Note: "Your tagger rules are not listed: " + taggerRulesWhy(err), Warn: true}
			return
		}
		var out yourTaggers
		for _, rule := range rules {
			out.Rows = append(out.Rows, taggerRuleRow(rule))
		}
		answer <- out
	}()
	return func() yourTaggers { return <-answer }
}

func taggerRulesWhy(err error) string {
	var ce *outcome.CodedError
	switch {
	case errors.Is(err, monbooru.ErrTokenRefused):
		return "monbooru refused monloader's token. Pair again in Settings."
	case errors.As(err, &ce) && ce.Code != send.CodeMonbooruRejected:
		return "monbooru does not answer."
	}
	return err.Error()
}

func taggerRuleRow(rule loader.TaggerRule) ruleRow {
	row := ruleRow{Action: ruleKindTagger, Match: rule.Label, Site: rule.Tagger}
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
		if row.Action == ruleKindTagger {
			out = append(out, row)
		}
	}
	return out
}

func viewName(view string) string {
	if name, ok := strings.CutPrefix(view, taggerView); ok {
		return "tagger " + name
	}
	return view
}

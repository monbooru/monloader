package web

import (
	"context"
	"errors"
	"net/http"
	"strconv"
	"strings"
	"time"

	"github.com/monbooru/monloader/internal/config"
	"github.com/monbooru/monloader/internal/outcome"
	"github.com/monbooru/monloader/internal/shared/contract"
	"github.com/monbooru/monloader/internal/similarity"
)

type simService interface {
	Missing(service string) (label string, missing bool)
	Search(ctx context.Context, service string, image []byte) (similarity.Result, error)
	LimitedUntil(service string) time.Time
}

type lookupPanelView struct {
	MinSimilarity   int
	SaucenaoKeySet  bool
	ScheduledBudget int
	ScheduledLeft   int
	ScheduledResets int64
	SaucenaoLimited int64
}

func (s *Server) lookupPanel() lookupPanelView {
	cfg := s.cfg.Current()
	now := time.Now()
	budget, left, resets := s.queue.LookupBudget()
	view := lookupPanelView{
		MinSimilarity:   cfg.Lookup.MinSimilarity,
		SaucenaoKeySet:  cfg.Lookup.Saucenao.APIKey != "",
		ScheduledBudget: budget,
		ScheduledLeft:   left,
		ScheduledResets: resets.Unix(),
	}
	if until := s.sim.LimitedUntil(contract.TrailSauceNAO); now.Before(until) {
		view.SaucenaoLimited = until.Unix()
	}
	return view
}

// The section's row and the saucenao key dialog both post here, so a
// field applies only when sent; a blank key keeps the stored one.
func (s *Server) saveLookup(w http.ResponseWriter, r *http.Request) {
	minSim := 0
	if r.Form.Has("min_similarity") {
		n, err := strconv.Atoi(strings.TrimSpace(r.FormValue("min_similarity")))
		if err != nil || n < 1 || n > 100 {
			s.refuseSave(w, r, "Min similarity must be a percentage from 1 to 100.")
			return
		}
		minSim = n
	}
	scheduled := r.Form.Has("scheduled_daily_budget")
	budget := 0
	if scheduled {
		n, err := strconv.Atoi(strings.TrimSpace(r.FormValue("scheduled_daily_budget")))
		if err != nil || n < 0 {
			s.refuseSave(w, r, "Nightly lookups per day must be zero or more images.")
			return
		}
		budget = n
	}
	err := s.cfg.Update(func(c *config.Config) error {
		if minSim > 0 {
			c.Lookup.MinSimilarity = minSim
		}
		if v := strings.TrimSpace(r.FormValue("api_key")); v != "" {
			c.Lookup.Saucenao.APIKey = v
		}
		if scheduled {
			c.Lookup.ScheduledDailyBudget = budget
		}
		return nil
	})
	s.finishSave(w, r, err)
}

func (s *Server) clearSaucenaoKey(w http.ResponseWriter, r *http.Request) {
	err := s.cfg.Update(func(c *config.Config) error { c.Lookup.Saucenao.APIKey = ""; return nil })
	s.saveFlash(w, r, err, "SauceNAO key cleared.")
}

func probeFailure(w http.ResponseWriter, err error) {
	var ce *outcome.CodedError
	if !errors.As(err, &ce) {
		siteState(w, "err", "failed", err.Error(), time.Time{})
		return
	}
	switch ce.Code {
	case outcome.ErrCodeRateLimited:
		siteState(w, "warn", "rate limited", ce.Msg, time.Time{})
	case outcome.ErrCodeAuthRequired:
		siteState(w, "warn", "auth rejected", ce.Msg, time.Time{})
	case outcome.ErrCodeBlocked:
		siteState(w, "err", "blocked", ce.Msg, time.Time{})
	default:
		siteState(w, "err", "failed", ce.Msg, time.Time{})
	}
}

func (s *Server) testSimilarityService(w http.ResponseWriter, r *http.Request, service string) {
	if label, missing := s.sim.Missing(service); missing {
		siteState(w, "warn", "needs "+label, "", time.Time{})
		return
	}
	ctx, cancel := context.WithTimeout(r.Context(), 30*time.Second)
	defer cancel()
	res, err := s.sim.Search(ctx, service, similarity.ProbeImage())
	if err != nil {
		probeFailure(w, err)
		return
	}
	msg := "ok"
	if res.DailyRemaining >= 0 {
		msg = "ok, " + strconv.Itoa(res.DailyRemaining) + " queries left today"
	}
	siteState(w, "ok", msg, "", time.Time{})
}

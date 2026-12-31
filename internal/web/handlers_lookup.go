package web

import (
	"context"
	"math"
	"net/http"
	"strconv"
	"strings"
	"time"

	"github.com/monbooru/monloader/internal/config"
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
}

func (s *Server) lookupPanel() lookupPanelView {
	cfg := s.Conf.Current()
	budget, left, resets := s.queue.LookupBudget()
	return lookupPanelView{
		MinSimilarity:   cfg.Lookup.MinSimilarity,
		SaucenaoKeySet:  cfg.Lookup.Saucenao.APIKey != "",
		ScheduledBudget: budget,
		ScheduledLeft:   left,
		ScheduledResets: resets.Unix(),
	}
}

// The section's row and the saucenao key dialog both post here, so a
// field applies only when sent; a blank key keeps the stored one.
func (s *Server) saveLookup(w http.ResponseWriter, r *http.Request) {
	f := formEdits{r: r}
	f.within("min_similarity", "Min similarity must be a percentage from 1 to 100.", 1, 100, func(c *config.Config, n int) { c.Lookup.MinSimilarity = n })
	f.within("scheduled_daily_budget", "Nightly lookups must be zero or more images.", 0, math.MaxInt, func(c *config.Config, n int) { c.Lookup.ScheduledDailyBudget = n })
	if len(f.bad) > 0 {
		s.refuseSave(w, r, f.bad[0])
		return
	}
	err := s.Conf.Update(func(c *config.Config) error {
		if v := strings.TrimSpace(r.FormValue("api_key")); v != "" {
			c.Lookup.Saucenao.APIKey = v
		}
		f.apply(c)
		return nil
	})
	s.finishSave(w, r, err)
}

func (s *Server) clearSaucenaoKey(w http.ResponseWriter, r *http.Request) {
	err := s.Conf.Update(func(c *config.Config) error { c.Lookup.Saucenao.APIKey = ""; return nil })
	s.saveFlash(w, r, err, "SauceNAO key cleared.")
}

func (s *Server) testSimilarityService(w http.ResponseWriter, r *http.Request, service string) {
	if label, missing := s.sim.Missing(service); missing {
		siteState(w, "warn", "needs "+label, "")
		return
	}
	ctx, cancel := context.WithTimeout(r.Context(), 30*time.Second)
	defer cancel()
	res, err := s.sim.Search(ctx, service, similarity.ProbeImage())
	if err != nil {
		writeTestResult(w, []stateLine{failureLine(err)})
		return
	}
	msg := "ok"
	if res.DailyRemaining >= 0 {
		msg = "ok, " + strconv.Itoa(res.DailyRemaining) + " queries left today"
	}
	siteState(w, "ok", msg, "")
}

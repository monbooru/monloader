package web

import (
	"context"
	"net"
	"net/http"
	"slices"
	"strings"
	"time"

	"github.com/monbooru/moncore/apitoken"
	"github.com/monbooru/moncore/app/link"
	"github.com/monbooru/moncore/logx"
	"github.com/monbooru/moncore/pairing"
	"github.com/monbooru/monloader/internal/config"
	"github.com/monbooru/monwire"
	"github.com/monbooru/monwire/pair"
)

// Variables so a test can shorten them.
var (
	offerRetryMin  = 2 * time.Second
	offerRetryMax  = time.Minute
	offerPollEvery = 3 * time.Second
	// Inside the five minutes monbooru keeps a pending request.
	offerRenewAfter = 4 * time.Minute
)

func (s *Server) newAsk() *link.Ask {
	return &link.Ask{
		Peer:    monwire.AppMonbooru,
		Request: pair.Request{App: monwire.AppMonloader, RequestedScopes: []string{monwire.ScopeRead, monwire.ScopeWrite}, Version: Version},
		Base:    func() string { return s.Conf.Current().Monbooru.APIURL },
		Self:    func() string { return pairSelfURL(s.Conf.Current()) },
		Grant:   config.AllScopes,
		Keep:    s.keepMonbooruPair(),
		Wanted:  s.offerWanted,

		OfferAgain: "click Connect to monbooru under Settings > Pairing to offer again",

		RetryMin: offerRetryMin, RetryMax: offerRetryMax, PollEvery: offerPollEvery, RenewAfter: offerRenewAfter,
	}
}

func (s *Server) hasPairedToken(peer string) bool {
	return slices.ContainsFunc(s.Conf.Current().Auth.Tokens, func(t apitoken.Token) bool { return t.Paired == peer })
}

func (s *Server) monbooruPairData() map[string]any {
	return map[string]any{
		"Paired":  s.hasPairedToken(monwire.AppMonbooru),
		"Waiting": s.ask.Current() != nil,
	}
}

// The bound port, not base_url, which may name a proxy or a stale port:
// monbooru swaps in the host the request came from and keeps this port.
func pairSelfURL(cfg *config.Config) string {
	if _, port, err := net.SplitHostPort(strings.TrimSpace(cfg.Server.BindAddress)); err == nil && port != "" {
		return "http://localhost:" + port
	}
	return cfg.Server.BaseURL
}

// A hold on the old link would leave the new one refusing everything as
// not configured.
func (s *Server) keepMonbooruPair() func(issued string, handed apitoken.Token) error {
	return link.Tokens[config.Config]{Conf: s.Conf}.Keep(monwire.AppMonbooru, func(c *config.Config, issued string) {
		c.Monbooru.APIToken, c.Monbooru.Paused = issued, false
	})
}

func (s *Server) monbooruPairConnect(w http.ResponseWriter, r *http.Request) {
	s.ask.Stop()
	if err := s.ask.Start(r.Context()); err != nil {
		cornerRefused(w, sentence(err.Error()))
		return
	}
	s.RenderTemplate(w, "monbooru_pair", s.monbooruPairData())
}

func (s *Server) monbooruPairPoll(w http.ResponseWriter, r *http.Request) {
	att := s.ask.Current()
	if att == nil {
		// The footer light may have committed it since the last poll.
		s.RenderTemplate(w, "monbooru_pair", s.monbooruPairData())
		s.RenderAuthTokensOOB(w, r)
		s.renderDefaultGalleryOOB(w, r)
		return
	}
	ctx, cancel := context.WithTimeout(r.Context(), 10*time.Second)
	defer cancel()
	msg, out := s.ask.Claim(ctx, att)
	switch {
	case msg != "":
		cornerSaid(w, "err", msg)
	case out == pairing.Committed:
		cornerSaid(w, "ok", "Connected to monbooru.")
	}
	s.RenderTemplate(w, "monbooru_pair", s.monbooruPairData())
	if out == pairing.Committed {
		s.RenderAuthTokensOOB(w, r)
		s.renderDefaultGalleryOOB(w, r)
	}
}

// Nothing is committed on either side yet; monbooru's pending request
// ages out on its own.
func (s *Server) monbooruPairCancel(w http.ResponseWriter, r *http.Request) {
	s.ask.Stop()
	s.ask.Set(nil)
	logx.Infof("pairing: canceled the pending monbooru attempt")
	s.RenderTemplate(w, "monbooru_pair", s.monbooruPairData())
}

func (s *Server) monbooruPairRemove(w http.ResponseWriter, r *http.Request) {
	peerToken := s.Conf.Current().Monbooru.APIToken
	if err := s.removePairingLocal(monwire.AppMonbooru); err != nil {
		logx.Errorf("pairing: remove failed: %v", err)
		cornerRefused(w, "Could not save: "+err.Error())
		return
	}
	s.ask.Set(nil)
	kind, msg := "ok", "Pairing removed."
	if err := s.ask.Notify(peerToken); err != nil {
		logx.Errorf("pairing: could not notify monbooru of teardown: %v", err)
		kind, msg = "warn", "Removed here, but could not reach monbooru - remove the pairing in monbooru too."
	}
	logx.Infof("pairing: removed monbooru pairing")
	cornerSaid(w, kind, msg)
	s.RenderTemplate(w, "monbooru_pair", s.monbooruPairData())
	s.RenderAuthTokensOOB(w, r)
	s.renderDefaultGalleryOOB(w, r)
}

// OfferAtStart makes the offer "Connect to monbooru" makes when monloader
// holds no monbooru token, and waits on it until it is claimed, denied or
// cancelled.
func (s *Server) OfferAtStart(ctx context.Context) { s.ask.Run(ctx) }

// A blank api url is pairing turned off, and a desktop still in its wizard
// offers from the wizard's Pair box.
func (s *Server) offerWanted() bool {
	m := s.Conf.Current().Monbooru
	return strings.TrimSpace(m.APIURL) != "" && m.APIToken == "" && !s.SetupPending()
}

func sleepCtx(ctx context.Context, d time.Duration) bool {
	t := time.NewTimer(d)
	defer t.Stop()
	select {
	case <-ctx.Done():
		return false
	case <-t.C:
		return true
	}
}

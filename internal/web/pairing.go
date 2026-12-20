package web

import (
	"context"
	"errors"
	"net"
	"net/http"
	"slices"
	"strings"
	"time"

	"github.com/monbooru/monloader/internal/config"
	"github.com/monbooru/monloader/internal/shared/apitoken"
	"github.com/monbooru/monloader/internal/shared/contract"
	"github.com/monbooru/monloader/internal/shared/logx"
	"github.com/monbooru/monloader/internal/shared/pairing"
)

type outboundPair struct {
	requestID string
	token     apitoken.Token
}

func (s *Server) setPairAttempt(p *outboundPair) {
	s.pairMu.Lock()
	s.pairAttempt = p
	s.pairMu.Unlock()
}

func (s *Server) getPairAttempt() *outboundPair {
	s.pairMu.Lock()
	defer s.pairMu.Unlock()
	return s.pairAttempt
}

// Compare-and-clear, so two concurrent polls cannot both commit one approval.
func (s *Server) takePairAttempt(att *outboundPair) bool {
	s.pairMu.Lock()
	defer s.pairMu.Unlock()
	if s.pairAttempt != att {
		return false
	}
	s.pairAttempt = nil
	return true
}

func (s *Server) hasPairedToken(peer string) bool {
	return slices.ContainsFunc(s.cfg.Current().Auth.Tokens, func(t apitoken.Token) bool { return t.Paired == peer })
}

func (s *Server) monbooruPairData() map[string]any {
	return map[string]any{
		"Paired":  s.hasPairedToken(contract.AppMonbooru),
		"Waiting": s.getPairAttempt() != nil,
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

func (s *Server) monbooruPairConnect(w http.ResponseWriter, r *http.Request) {
	s.offerDone.Store(true)
	if err := s.startMonbooruPairing(r.Context()); err != nil {
		cornerRefused(w, sentence(err.Error()))
		return
	}
	s.render(w, "monbooru_pair", s.monbooruPairData())
}

func (s *Server) startMonbooruPairing(ctx context.Context) error {
	cfg := s.cfg.Current()
	if strings.TrimSpace(cfg.Monbooru.APIURL) == "" {
		return errors.New("set the monbooru API URL first")
	}
	peerSecret := apitoken.NewSecret()
	tok := apitoken.FromSecret(contract.AppMonbooru+" (paired)", peerSecret, config.AllScopes)
	tok.Paired = contract.AppMonbooru
	reqCtx, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()
	requestID, err := s.client.PairRequest(reqCtx, peerSecret, pairSelfURL(cfg), Version, []string{config.ScopeRead, config.ScopeWrite})
	if err != nil {
		return errors.New("Could not reach monbooru: " + err.Error())
	}
	s.setPairAttempt(&outboundPair{requestID: requestID, token: tok})
	logx.Infof("pairing: requested pairing with monbooru")
	return nil
}

func (s *Server) monbooruPairPoll(w http.ResponseWriter, r *http.Request) {
	att := s.getPairAttempt()
	if att == nil {
		// The footer light may have committed it since the last poll.
		s.render(w, "monbooru_pair", s.monbooruPairData())
		s.renderAuthTokensOOB(w)
		s.renderDefaultGalleryOOB(w, r)
		return
	}
	ctx, cancel := context.WithTimeout(r.Context(), 10*time.Second)
	defer cancel()
	msg, committed := s.claimMonbooruPair(ctx, att)
	switch {
	case msg != "":
		cornerSaid(w, "err", msg)
	case committed:
		cornerSaid(w, "ok", "Connected to monbooru.")
	}
	s.render(w, "monbooru_pair", s.monbooruPairData())
	if committed {
		s.renderAuthTokensOOB(w)
		s.renderDefaultGalleryOOB(w, r)
	}
}

type pairOutcome int

const (
	pairWaiting pairOutcome = iota
	pairCommitted
	pairDenied
	pairGone
)

func (s *Server) claimMonbooruPair(ctx context.Context, att *outboundPair) (msg string, committed bool) {
	msg, out := s.claimMonbooruOutcome(ctx, att)
	return msg, out == pairCommitted
}

func (s *Server) claimMonbooruOutcome(ctx context.Context, att *outboundPair) (string, pairOutcome) {
	status, token, err := s.client.PairStatus(ctx, att.requestID)
	if err != nil {
		// Transient (monbooru briefly unreachable); keep waiting.
		return "", pairWaiting
	}
	switch status {
	case string(pairing.Approved):
		if token == "" {
			return "", pairWaiting
		}
		if !s.takePairAttempt(att) {
			return "", pairWaiting
		}
		tok := att.token
		if err := s.cfg.Update(func(c *config.Config) error {
			// Replaces the old pair only now, so a denied or abandoned
			// attempt leaves the working pairing untouched.
			c.Auth.Tokens = slices.DeleteFunc(c.Auth.Tokens, func(t apitoken.Token) bool { return t.Paired == contract.AppMonbooru })
			c.Auth.Tokens = append(c.Auth.Tokens, tok)
			c.Monbooru.APIToken = token
			// A hold on the old link would leave the new one refusing
			// everything as not configured.
			c.Monbooru.Paused = false
			return nil
		}); err != nil {
			s.setPairAttempt(att) // restore so a later poll retries
			return "Could not save: " + err.Error(), pairWaiting
		}
		s.offerDone.Store(true)
		logx.Infof("pairing: connected to monbooru")
		return "", pairCommitted
	case string(pairing.Denied):
		s.takePairAttempt(att)
		s.offerDone.Store(true)
		logx.Infof("pairing: monbooru denied the request")
		return "Request denied in monbooru.", pairDenied
	case "not_found":
		s.takePairAttempt(att)
		logx.Infof("pairing: monbooru no longer has the request")
		return "monbooru no longer has this request - connect again.", pairGone
	}
	return "", pairWaiting
}

// Nothing is committed on either side yet; monbooru's pending request
// ages out on its own.
func (s *Server) monbooruPairCancel(w http.ResponseWriter, r *http.Request) {
	s.offerDone.Store(true)
	s.setPairAttempt(nil)
	logx.Infof("pairing: canceled the pending monbooru attempt")
	s.render(w, "monbooru_pair", s.monbooruPairData())
}

func (s *Server) monbooruPairRemove(w http.ResponseWriter, r *http.Request) {
	peerToken := s.cfg.Current().Monbooru.APIToken
	if err := s.removePairingLocal(contract.AppMonbooru); err != nil {
		logx.Errorf("pairing: remove failed: %v", err)
		cornerRefused(w, "Could not save: "+err.Error())
		return
	}
	s.setPairAttempt(nil)
	kind, msg := "ok", "Pairing removed."
	if err := s.notifyMonbooruTeardown(peerToken); err != nil {
		logx.Errorf("pairing: could not notify monbooru of teardown: %v", err)
		kind, msg = "warn", "Removed here, but could not reach monbooru - remove the pairing in monbooru too."
	}
	logx.Infof("pairing: removed monbooru pairing")
	cornerSaid(w, kind, msg)
	s.render(w, "monbooru_pair", s.monbooruPairData())
	s.renderAuthTokensOOB(w)
	s.renderDefaultGalleryOOB(w, r)
}

func (s *Server) notifyMonbooruTeardown(token string) error {
	if token == "" {
		return nil
	}
	ctx, cancel := context.WithTimeout(context.Background(), 4*time.Second)
	defer cancel()
	return s.client.PairTeardown(ctx, token)
}

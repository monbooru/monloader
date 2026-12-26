package web

import (
	"errors"
	"net/http"
	"slices"
	"strings"

	"github.com/monbooru/moncore/apitoken"
	"github.com/monbooru/moncore/app/link"
	"github.com/monbooru/moncore/logx"
	"github.com/monbooru/moncore/pairing"
	"github.com/monbooru/moncore/session"
	"github.com/monbooru/monloader/internal/config"
	"github.com/monbooru/monwire"
	"github.com/monbooru/monwire/pair"
)

// Any origin is allowed, the extension's included: the operator's approval
// is the real gate.
func setPairCORS(w http.ResponseWriter, r *http.Request) {
	origin := r.Header.Get("Origin")
	if origin == "" {
		origin = "*"
	}
	w.Header().Set("Access-Control-Allow-Origin", origin)
	w.Header().Set("Access-Control-Allow-Methods", "GET, POST, OPTIONS")
	w.Header().Set("Access-Control-Allow-Headers", "Content-Type")
	w.Header().Set("Vary", "Origin")
}

func (s *Server) newAnswer() *link.Answer {
	return &link.Answer{
		Pairs:    link.NewStore(),
		CORS:     func(w http.ResponseWriter, r *http.Request) bool { setPairCORS(w, r); return true },
		Admit:    s.admitSender,
		Pairings: link.Tokens[config.Config]{Conf: s.Conf},
		Unpair:   s.unpairCaller,

		WordsOnly: true,
	}
}

func (s *Server) removePairingLocal(peer string) error {
	return s.Conf.Update(func(c *config.Config) error {
		c.Auth.Tokens = slices.DeleteFunc(c.Auth.Tokens, func(t apitoken.Token) bool { return t.Paired == peer })
		if peer == monwire.AppMonbooru {
			c.Monbooru.APIToken, c.Monbooru.Paused = "", false
		}
		return nil
	})
}

var errNoToken = errors.New("token not found")

// Drops one token, so two devices paired under one name stay apart. The
// monbooru link goes with the last token paired to it.
func (s *Server) removeToken(id string) error {
	return s.Conf.Update(func(c *config.Config) error {
		tok := c.Auth.Tokens.ByID(id)
		if tok == nil {
			return errNoToken
		}
		peer := tok.Paired
		c.Auth.Tokens.Remove(id)
		if peer == monwire.AppMonbooru && c.Auth.Tokens.Paired(peer) == nil {
			c.Monbooru.APIToken, c.Monbooru.Paused = "", false
		}
		return nil
	})
}

func (s *Server) unpairCaller(r *http.Request) (string, error) {
	const prefix = "Bearer "
	got := r.Header.Get("Authorization")
	cfg := s.Conf.Current()
	tok := cfg.Auth.Tokens.ByHash(apitoken.Hash(strings.TrimPrefix(got, prefix)))
	if !strings.HasPrefix(got, prefix) || tok == nil || tok.Paired == "" {
		return "", nil
	}
	return tok.Paired, s.removeToken(tok.ID)
}

func (s *Server) admitSender(r *http.Request, body link.Body) (link.Offer, *pairing.Refusal) {
	if !pairing.ValidApp(body.App) {
		return link.Offer{}, &pairing.Refusal{Status: http.StatusBadRequest, Code: monwire.CodeInvalidRequest, Msg: "app must match [A-Za-z0-9_-]{1,32}"}
	}
	// monbooru's pairing has its own flow; an extension approved under
	// the name would show a phantom connection.
	if strings.EqualFold(body.App, monwire.AppMonbooru) {
		return link.Offer{}, &pairing.Refusal{Status: http.StatusBadRequest, Code: monwire.CodeInvalidRequest, Msg: "app name \"monbooru\" is reserved"}
	}
	if s.hasPairedToken(body.App) {
		return link.Offer{}, &pairing.Refusal{Status: http.StatusConflict, Code: pair.CodeAlreadyPaired, Msg: "already paired with " + body.App + "; remove the existing pairing first"}
	}
	// The operator approves what the Scopes column shows, so the request
	// keeps the grant, not the ask.
	return link.Offer{Request: pairing.Request{App: body.App, Source: session.ClientIP(r), Scopes: grantedScopes(body.RequestedScopes)}}, nil
}

func (s *Server) pendingPairs() link.Requests {
	out := link.Requests{Route: "/settings/auth/pair", Target: "monsender-pairing"}
	for _, req := range s.answer.Pairs.ListPending() {
		out.Rows = append(out.Rows, link.Row{ID: req.ID, App: req.App, Source: req.Source, Scopes: req.Scopes, ExpiresAt: req.ExpiresAt()})
	}
	return out
}

func (s *Server) extPairData(r *http.Request) map[string]any {
	n := s.pairNotice()
	n.OOB = true
	return map[string]any{
		"Requests": s.pendingPairs(),
		"Awaiting": s.answer.Pairs.ListApproved(),
		"Paired":   s.pairedApps(),
		"Sender":   s.senderOffer(r),
		"Notice":   n,
		"PairKey":  n.Key(),
	}
}

func (s *Server) senderOffer(r *http.Request) map[string]any {
	paired := slices.ContainsFunc(s.Conf.Current().Auth.Tokens, func(t apitoken.Token) bool { return t.Paired == "monsender" })
	return map[string]any{
		"Mascot":  s.Themes.Mascots(s.Themes.Active())["sparkle"],
		"Firefox": strings.Contains(r.UserAgent(), "Firefox/"),
		"Paired":  paired,
	}
}

func (s *Server) pairNotice() link.Notice {
	n := link.Notice{Href: "/settings#pairing"}
	for _, req := range s.answer.Pairs.ListPending() {
		n.Items = append(n.Items, link.Item{App: req.App, Source: req.Source, ExpiresAt: req.ExpiresAt()})
	}
	return n
}

// The apps paired here, monbooru aside: its link has a card of its own.
func (s *Server) pairedApps() string {
	var apps []string
	for _, t := range s.Conf.Current().Auth.Tokens {
		if t.Paired != "" && t.Paired != monwire.AppMonbooru && !slices.Contains(apps, t.Paired) {
			apps = append(apps, t.Paired)
		}
	}
	return strings.Join(apps, ", ")
}

func (s *Server) monsenderPairingFragment(w http.ResponseWriter, r *http.Request) {
	data := s.extPairData(r)
	if r.URL.Query().Get("pair") == data["PairKey"] {
		delete(data, "Notice")
	}
	s.RenderTemplate(w, "monsender_pairing", data)
	// The poll sends the apps it last rendered; a change refreshes the
	// token list too.
	if q := r.URL.Query(); q.Has("paired") && q.Get("paired") != data["Paired"] {
		s.RenderAuthTokensOOB(w, r)
	}
}

func (s *Server) monsenderPairApprove(w http.ResponseWriter, r *http.Request) {
	if s.answer.Pairs.SetState(r.PathValue("id"), pair.Approved) {
		logx.Infof("pairing: approved extension request %s", r.PathValue("id"))
	}
	s.RenderTemplate(w, "monsender_pairing", s.extPairData(r))
}

func (s *Server) monsenderPairDeny(w http.ResponseWriter, r *http.Request) {
	s.answer.Pairs.SetState(r.PathValue("id"), pair.Denied)
	s.RenderTemplate(w, "monsender_pairing", s.extPairData(r))
}

func grantedScopes(requested []string) []string {
	if sc := apitoken.Filter(requested, config.AllScopes); len(sc) > 0 {
		return sc
	}
	return []string{monwire.ScopeRead}
}

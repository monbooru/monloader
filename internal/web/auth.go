package web

import (
	"net/http"

	"github.com/monbooru/moncore/app/shell"
	"github.com/monbooru/moncore/logx"
	"github.com/monbooru/moncore/session"
	"github.com/monbooru/monwire"
)

// revokeMonbooruToken answers the revoke of the token monbooru's pairing
// holds: the pairing goes with it, here and in monbooru.
func (s *Server) revokeMonbooruToken(w http.ResponseWriter, r *http.Request, id string) bool {
	cfg := s.Conf.Current()
	tok := cfg.Auth.Tokens.ByID(id)
	if tok == nil || tok.Paired != monwire.AppMonbooru {
		return false
	}
	peerToken := cfg.Monbooru.APIToken
	if err := s.removeToken(id); err != nil {
		shell.WriteInlineFlash(w, "err", "Could not save: "+err.Error())
		return true
	}
	logx.Infof("settings: API token %s revoked from %s", id, session.ClientIP(r))
	s.ask.Set(nil)
	logx.Infof("pairing: removed monbooru pairing")
	if err := s.ask.Notify(peerToken); err != nil {
		logx.Errorf("pairing: could not notify monbooru of teardown: %v", err)
		shell.WriteInlineFlash(w, "warn", "Revoked here, but could not reach monbooru - remove the pairing in monbooru too.")
	} else {
		shell.WriteInlineFlash(w, "ok", "Token revoked, monbooru pairing removed.")
	}
	s.RenderAuthTokensOOB(w, r)
	data := s.monbooruPairData()
	data["OOB"] = true
	s.RenderTemplate(w, "monbooru_pair", data)
	s.renderDefaultGalleryOOB(w, r)
	return true
}

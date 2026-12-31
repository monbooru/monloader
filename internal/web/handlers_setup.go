package web

import (
	"net"
	"net/http"
	"net/url"
	"strings"
	"time"

	"github.com/monbooru/moncore/app/shell"
	"github.com/monbooru/moncore/desktop"
	"github.com/monbooru/moncore/logx"
	"github.com/monbooru/monloader/internal/config"
	"github.com/monbooru/monwire"
)

// A loopback probe: the process answers at once or is not there.
const monbooruProbeTimeout = 800 * time.Millisecond

type setupData struct {
	shell.Setup
	APIURL       string
	Found        bool
	FoundVersion string
	Paired       bool
	Pair         bool
}

// Every input is checked before anything is written, so a refused page
// has changed nothing.
func (s *Server) firstRun() shell.FirstRun[config.Config] {
	return shell.FirstRun[config.Config]{
		New: func(c *config.Config) shell.SetupForm {
			return &setupData{APIURL: c.Monbooru.APIURL}
		},
		Read: func(r *http.Request) shell.SetupForm {
			return &setupData{APIURL: strings.TrimSpace(r.FormValue("api_url")), Pair: r.FormValue("pair") == "on"}
		},
		Draw: s.drawSetup,
		Before: func(f shell.SetupForm) string {
			if u := f.(*setupData).APIURL; u != "" && !config.IsHTTPURL(u) {
				return "That is not an http(s) address."
			}
			return ""
		},
		Save: func(c *config.Config, f shell.SetupForm) { c.Monbooru.APIURL = f.(*setupData).APIURL },
		Done: s.setupDone,
	}
}

func (s *Server) drawSetup(r *http.Request, f shell.SetupForm) {
	d := f.(*setupData)
	d.Paired = s.hasPairedToken(monwire.AppMonbooru)
	if d.APIURL != "" {
		if inst, found := desktop.Probe(desktop.LoopbackAddr(hostPort(d.APIURL)), monbooruProbeTimeout); found && inst.App == monwire.AppMonbooru {
			d.Found = true
			d.FoundVersion = inst.Version
		}
	}
	if r.Method == http.MethodGet {
		d.Pair = d.Found
	}
	face := "sleep"
	if d.Found {
		face = "sparkle"
	}
	d.Mascot = s.Themes.Mascots(s.Themes.Active())[face]
}

func hostPort(raw string) string {
	u, err := url.Parse(raw)
	if err != nil || u.Hostname() == "" {
		return ""
	}
	port := u.Port()
	if port == "" {
		port = "80"
		if u.Scheme == "https" {
			port = "443"
		}
	}
	return net.JoinHostPort(u.Hostname(), port)
}

// The setup is done either way, so a failed pairing request reports from
// Settings, beside the control that re-offers it; drawing the page again
// would call a finished setup a refusal.
func (s *Server) setupDone(r *http.Request, f shell.SetupForm) string {
	d := f.(*setupData)
	if !d.Pair || d.APIURL == "" || s.hasPairedToken(monwire.AppMonbooru) {
		return ""
	}
	if err := s.ask.Start(r.Context()); err != nil {
		logx.Warnf("setup: could not ask monbooru to pair: %v", err)
		return "/settings?kind=err&section=pairing&msg=" +
			url.QueryEscape("Setup finished, but the pairing request failed: "+capital(err.Error())) + "#pairing"
	}
	return ""
}

// A refused client needs the API reference.
func setupExempt(path string) bool {
	switch path {
	case "/logout", "/api/v1/openapi.json", "/api/v1/docs":
		return true
	}
	return false
}

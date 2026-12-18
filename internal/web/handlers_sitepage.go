package web

import (
	"context"
	"crypto/md5"
	"encoding/hex"
	"errors"
	"fmt"
	"html"
	"maps"
	"net/http"
	"slices"
	"strings"
	"time"

	"github.com/monbooru/monloader/internal/config"
	"github.com/monbooru/monloader/internal/gdl"
	"github.com/monbooru/monloader/internal/mapping"
	"github.com/monbooru/monloader/internal/outcome"
	"github.com/monbooru/monloader/internal/similarity"
)

const (
	lookupOn      = "on"
	lookupOff     = "off"
	lookupSkipped = "skipped"
)

type siteLine struct {
	Rank           int
	Name           string
	Edited         bool
	Service        bool
	PTR            bool
	Lookup         string
	CanMove        bool
	FindsBy        string
	Login          string
	LoginWarn      bool
	LoginDim       bool
	Gallery        string
	LastReached    time.Time
	LimitedUntil   int64
	PTRState       string
	CanTest        bool
	CanEdit        bool
	Removable      bool
	BlacklistRules int
	Profile        string
}

type lookupEntry struct {
	name    string
	order   int
	service bool
}

// The sites and services in the lookup order, by their number: one number
// space, as the chain save kept it.
func lookupOrder(cfg *config.Config) []lookupEntry {
	var out []lookupEntry
	for _, name := range config.LookupServices {
		if svc := cfg.Lookup.Service(name); svc != nil && svc.Order > 0 {
			out = append(out, lookupEntry{name, svc.Order, true})
		}
	}
	for _, site := range cfg.Sites {
		if site.LookupOrder > 0 && site.Name != config.SitePTR {
			out = append(out, lookupEntry{site.Name, site.LookupOrder, false})
		}
	}
	slices.SortStableFunc(out, func(a, b lookupEntry) int {
		if a.order != b.order {
			return a.order - b.order
		}
		if a.name < b.name {
			return -1
		}
		return 1
	})
	return out
}

// Every site with a block or a profile file of yours, the two services and
// then the PTR: those in the lookup order first, by it.
func (s *Server) siteLines() []siteLine {
	cfg := s.cfg.Current()
	order := lookupOrder(cfg)
	rank := map[string]int{}
	for i, e := range order {
		rank[e.name] = i + 1
	}
	names := map[string]bool{}
	for _, site := range cfg.Sites {
		names[site.Name] = true
	}
	for _, name := range s.mapper.CustomCategories() {
		names[name] = true
	}
	delete(names, config.SitePTR)
	for _, name := range config.LookupServices {
		delete(names, name)
	}
	rest := slices.Sorted(maps.Keys(names))
	var lines []siteLine
	for _, e := range order {
		if e.service {
			lines = append(lines, s.serviceLine(e.name, rank[e.name]))
		} else {
			lines = append(lines, s.siteLine(e.name, rank[e.name]))
		}
		delete(names, e.name)
	}
	for _, name := range config.LookupServices {
		if rank[name] == 0 {
			lines = append(lines, s.serviceLine(name, 0))
		}
	}
	for _, name := range rest {
		if names[name] {
			lines = append(lines, s.siteLine(name, 0))
		}
	}
	ptr := siteLine{Name: config.SitePTR, PTR: true, FindsBy: "sha256", PTRState: string(s.ptr.Status().State), CanEdit: true}
	ptr.Removable = s.mapper.CustomProfile(config.SitePTR) || cfg.FindSite(config.SitePTR) != nil
	v := s.reg.View()
	for i := range lines {
		if !lines[i].Service {
			lines[i].Profile = s.siteProfileState(v, lines[i].Name)
		}
	}
	return append(lines, ptr)
}

func (s *Server) serviceLine(name string, rank int) siteLine {
	l := siteLine{Name: name, Service: true, Rank: rank, FindsBy: "similarity", CanTest: true, CanMove: rank > 0}
	_, missing := s.sim.Missing(name)
	l.Lookup = lookupOff
	if rank > 0 {
		l.Lookup = lookupOn
		if missing {
			l.Lookup = lookupSkipped
		}
	}
	if site := similarity.CredentialSite(name); site != "" {
		l.Login, l.LoginDim = site+"'s login", true
		if missing {
			l.Login, l.LoginWarn, l.LoginDim = site+"'s login missing", true, false
		}
	} else {
		l.CanEdit = true
		l.Login = "API key"
		if missing {
			l.Login, l.LoginWarn = "API key missing", true
		}
		if until := s.sim.LimitedUntil(name); time.Now().Before(until) {
			l.LimitedUntil = until.Unix()
		}
	}
	return l
}

func (s *Server) siteLine(name string, rank int) siteLine {
	v := s.siteView(name)
	site := s.cfg.Current().FindSite(name)
	l := siteLine{Name: name, Rank: rank, CanTest: true, CanEdit: true, LastReached: s.siteState.LastReached(name), CanMove: rank > 0}
	hasSearch := s.mapper.LookupURL(name, "") != ""
	if hasSearch {
		l.FindsBy = "exact md5"
		l.Lookup = lookupOff
	}
	if rank > 0 {
		l.Lookup = lookupOn
		if !hasSearch || v.NeedsCredential {
			l.Lookup = lookupSkipped
		}
	}
	l.Login = authLabel(v.Auth)
	switch {
	case v.NeedsCredential:
		l.Login, l.LoginWarn = authLabel(v.Auth)+" missing", true
	case v.Auth == mapping.AuthNone || v.Auth == "":
		l.Login, l.LoginDim = "none", true
	case authSet(site) != "-":
		l.Login = authLabel(v.Auth) + ", set"
	}
	l.BlacklistRules = s.mapper.SetSkipCount(name)
	if site != nil {
		l.Gallery = site.Gallery
		l.BlacklistRules += len(mapping.BlacklistRuleLines(site.Blacklist))
	}
	l.Edited = s.mapper.ProfileEdited(name)
	l.Removable = l.Edited || (site != nil && site.HasUserData())
	return l
}

// on puts a source last, off takes it out; up and down swap it with its
// neighbour. The numbers stay one space shared by sites and services.
func (s *Server) moveLookup(w http.ResponseWriter, r *http.Request) {
	name, dir := r.PathValue("name"), r.PathValue("dir")
	cfg := s.cfg.Current()
	service := cfg.Lookup.Service(name) != nil
	if !service && !mapping.ValidCategoryName(name) {
		http.NotFound(w, r)
		return
	}
	if dir == lookupOn && !service && s.mapper.LookupURL(name, "") == "" {
		s.redirectFlash(w, r, "err", name+" cannot be asked: its profile has no hash search.")
		return
	}
	err := s.cfg.Update(func(c *config.Config) error {
		order := lookupOrder(c)
		set := func(name string, n int) {
			if svc := c.Lookup.Service(name); svc != nil {
				svc.Order = n
				return
			}
			site := c.FindSite(name)
			if site == nil {
				c.Sites = append(c.Sites, config.Site{Name: name})
				site = &c.Sites[len(c.Sites)-1]
			}
			site.LookupOrder = n
		}
		at := slices.IndexFunc(order, func(e lookupEntry) bool { return e.name == name })
		switch dir {
		case lookupOn:
			if at < 0 {
				last := 0
				if len(order) > 0 {
					last = order[len(order)-1].order
				}
				set(name, last+1)
			}
		case lookupOff:
			if at >= 0 {
				set(name, 0)
			}
		case "up", "down":
			other := at - 1
			if dir == "down" {
				other = at + 1
			}
			if at < 0 || other < 0 || other >= len(order) {
				return nil
			}
			a, b := order[at], order[other]
			if a.order == b.order {
				b.order = a.order + 1
				if dir == "up" {
					b.order = a.order - 1
				}
			}
			set(a.name, b.order)
			set(b.name, a.order)
		default:
			return fmt.Errorf("unknown move %q", dir)
		}
		return nil
	})
	if err != nil {
		s.redirectFlash(w, r, "err", "Could not save: "+err.Error())
		return
	}
	http.Redirect(w, r, "/sites#lookup-"+name, http.StatusSeeOther)
}

type stateLine struct {
	kind, msg, detail string
}

// testSource runs what the source is used for: a post for a site, a hash
// search too when the site is in the lookup order, a query for a service.
func (s *Server) testSource(w http.ResponseWriter, r *http.Request) {
	name := r.PathValue("name")
	if s.cfg.Current().Lookup.Service(name) != nil {
		s.testSimilarityService(w, r, name)
		return
	}
	if !mapping.ValidCategoryName(name) {
		http.NotFound(w, r)
		return
	}
	ctx, cancel := context.WithTimeout(r.Context(), 60*time.Second)
	defer cancel()
	lines := []stateLine{s.probeSite(ctx, name)}
	if site := s.cfg.Current().FindSite(name); site != nil && site.LookupOrder > 0 && s.mapper.LookupURL(name, "") != "" {
		l := s.lookupSiteTest(ctx, name)
		l.msg = "lookup " + l.msg
		lines = append(lines, l)
	}
	writeTestResult(w, lines, s.siteState.LastReached(name))
}

func writeTestResult(w http.ResponseWriter, lines []stateLine, lastReached time.Time) {
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	worst := lines[0]
	said := make([]string, 0, len(lines)+1)
	for _, l := range lines {
		if testRank(l.kind) > testRank(worst.kind) {
			worst = l
		}
		if l.detail != "" {
			said = append(said, l.msg+": "+l.detail)
		} else {
			said = append(said, l.msg)
		}
	}
	if worst.kind == "ok" && !lastReached.IsZero() {
		said = append(said, "last reached "+stampLocal(lastReached))
		fmt.Fprintf(w, `<span class="site-last" title="%s">%s</span>`, html.EscapeString(strings.Join(said, " · ")), humanSince(lastReached))
		return
	}
	fmt.Fprintf(w, `<span class="test-%s" title="%s">%s</span>`, worst.kind, html.EscapeString(strings.Join(said, " · ")), html.EscapeString(worst.msg))
}

func testRank(kind string) int {
	return slices.Index([]string{"ok", "warn", "err"}, kind)
}

func (s *Server) probeSite(ctx context.Context, name string) stateLine {
	probeURL := s.mapper.ExampleURL(name, s.catalog.ExampleFor(name))
	if probeURL == "" {
		return stateLine{"err", "no example URL", ""}
	}
	res, err := s.runner.Probe(ctx, probeURL)
	if err != nil {
		return stateLine{"err", "failed", err.Error()}
	}
	if res.Status == gdl.ProbeOK {
		s.siteState.Reached(name, time.Now())
		return stateLine{"ok", "ok", ""}
	}
	kind, msg := s.probeVerdict(name, res.Status)
	return stateLine{kind, msg, res.Detail}
}

func (s *Server) lookupSiteTest(ctx context.Context, site string) stateLine {
	if v := s.siteView(site); v.NeedsCredential {
		return stateLine{"warn", "needs " + authLabel(v.Auth), ""}
	}
	sum := md5.Sum(similarity.ProbeImage())
	if _, err := s.runner.FetchMeta(ctx, s.mapper.LookupURL(site, hex.EncodeToString(sum[:]))); err != nil {
		var ce *outcome.CodedError
		if !errors.As(err, &ce) || ce.Code != outcome.ErrCodeMappingFailed {
			return failureLine(err)
		}
	}
	s.siteState.Reached(site, time.Now())
	return stateLine{"ok", "ok", ""}
}

func failureLine(err error) stateLine {
	var ce *outcome.CodedError
	if !errors.As(err, &ce) {
		return stateLine{"err", "failed", err.Error()}
	}
	switch ce.Code {
	case outcome.ErrCodeRateLimited:
		return stateLine{"warn", "rate limited", ce.Msg}
	case outcome.ErrCodeAuthRequired:
		return stateLine{"warn", "auth rejected", ce.Msg}
	case outcome.ErrCodeBlocked:
		return stateLine{"err", "blocked", ce.Msg}
	}
	return stateLine{"err", "failed", ce.Msg}
}

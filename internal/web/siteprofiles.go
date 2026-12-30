package web

import (
	"cmp"
	"context"
	"net/http"
	"strconv"
	"sync"
	"time"

	"github.com/monbooru/moncore/logx"
	"github.com/monbooru/monloader/internal/mapping"
	"github.com/monbooru/monloader/internal/queue"
	"github.com/monbooru/monloader/internal/registry"
)

// siteSync is the line above the registry's sites, N the profiles its button takes.
type siteSync struct {
	Line    string
	N       int
	Missing bool
}

func profiles(n int) string {
	if n == 1 {
		return "1 site profile"
	}
	return strconv.Itoa(n) + " site profiles"
}

func (s *Server) siteSync(plan mapping.SyncPlan) siteSync {
	line := s.profilesMissing()
	if s.mapper.Synced() {
		line = profiles(len(s.mapper.SyncedSites())) + ", synced " + humanSince(s.mapper.SyncedAt()) + "."
	}
	var has []string
	for _, p := range []struct {
		names []string
		as    string
	}{{plan.New, "new"}, {plan.Changed, "changed"}, {plan.Gone, "gone"}} {
		if len(p.names) > 0 {
			has = append(has, strconv.Itoa(len(p.names))+" "+p.as)
		}
	}
	if s.mapper.Synced() && len(has) > 0 {
		line += " The registry has " + joinAnd(has) + " since."
	}
	return siteSync{Line: line, N: plan.Len(), Missing: !s.mapper.Synced()}
}

func (s *Server) syncSitesPost(w http.ResponseWriter, r *http.Request) {
	plan, err := s.syncProfiles()
	if err != nil {
		s.registryFlash(w, r, "err", "Could not sync: "+err.Error()+".")
		return
	}
	s.registryFlash(w, r, "ok", "Synced "+profiles(plan.Len())+".")
}

var profilesRetryMin, profilesRetryMax = time.Minute, time.Hour

// profileList is the site profiles of a copy, the withdrawn ones left out.
func profileList(cp registry.Copy) mapping.RegistryList {
	list := mapping.RegistryList{Sites: map[string]mapping.Profile{}, Unread: map[string]string{}}
	for name, site := range cp.Sites {
		if cp.Index.IsWithdrawn(registry.KindSites, name) == "" {
			list.Sites[name] = site.Profile()
		}
	}
	for _, name := range cp.Refused[registry.KindSites] {
		list.Unread[name] = "the registry's cannot be read"
	}
	for _, name := range cp.Newer[registry.KindSites] {
		list.Unread[name] = "the registry's needs a newer monloader"
	}
	return list
}

// syncProfiles takes the site profiles of the copy held.
func (s *Server) syncProfiles() (mapping.SyncPlan, error) {
	v := s.reg.View()
	plan, err := s.mapper.Sync(profileList(v.Copy), v.Version)
	s.profiles.syncEnded(err)
	if err != nil {
		logx.Warnf("registry: the site profiles were not taken: %v", err)
		return plan, err
	}
	s.refreshSiteLists()
	s.profiles.release(s.queue)
	logx.Infof("registry: %d site profiles, %d new, %d changed, %d gone", len(s.mapper.SyncedSites()), len(plan.New), len(plan.Changed), len(plan.Gone))
	return plan, nil
}

func (s *Server) syncProfilesDue() {
	if s.mapper.SyncDue(Version) {
		_, _ = s.syncProfiles()
	}
}

// FetchProfiles asks the registry for its site profiles until this version has taken
// them.
func (s *Server) FetchProfiles(ctx context.Context) {
	for wait := profilesRetryMin; s.mapper.SyncDue(Version); wait = min(2*wait, profilesRetryMax) {
		s.reg.RefreshNow(s.registryArchive())
		if !s.mapper.SyncDue(Version) {
			return
		}
		s.profiles.retryAt(time.Now().Add(wait))
		select {
		case <-ctx.Done():
			return
		case <-time.After(wait):
		}
	}
}

// profilesWait is what the queue is held for while no site profile is here: a download
// without them lands with wrong ratings and categories.
type profilesWait struct {
	mu   sync.Mutex
	held bool
	err  string
	next time.Time
}

func (p *profilesWait) syncEnded(err error) {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.err = ""
	if err != nil {
		p.err = err.Error()
	}
}

func (p *profilesWait) retryAt(t time.Time) {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.next = t
}

func (p *profilesWait) release(q *queue.Queue) {
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.held {
		p.held = false
		q.Release()
	}
}

func (s *Server) holdForProfiles() {
	if s.mapper.Waiting() {
		s.profiles.held = true
		s.queue.Hold()
	}
}

// profilesState says why the profiles are not here, "" while they are being fetched.
func (s *Server) profilesState() string {
	v := s.reg.View()
	s.profiles.mu.Lock()
	defer s.profiles.mu.Unlock()
	why := cmp.Or(v.Err, s.profiles.err)
	switch wait := time.Until(s.profiles.next); {
	case v.Refreshing || why == "":
		return ""
	case wait < time.Minute:
		return why + ", next try soon."
	default:
		return why + ", next try " + humanDue(s.profiles.next.Unix()) + "."
	}
}

// profilesMissing is what the pages say while downloads run without the profiles, or
// wait for them.
func (s *Server) profilesMissing() string {
	if s.mapper.Synced() {
		return ""
	}
	return "The site profiles are missing: a download can get wrong ratings and categories. " + cmp.Or(s.profilesState(), "They are being fetched from the registry.")
}

type profilesBanner struct{ Why string }

func (s *Server) profilesBanner() *profilesBanner {
	if !s.mapper.Waiting() {
		return nil
	}
	return &profilesBanner{Why: s.profilesState()}
}

func (s *Server) profilesWaitFragment(w http.ResponseWriter, _ *http.Request) {
	s.RenderTemplate(w, "profiles_wait", s.profilesBanner())
}

func (s *Server) tryProfiles(w http.ResponseWriter, r *http.Request) {
	s.reg.Refresh(s.registryArchive())
	s.profilesWaitFragment(w, r)
}

func (s *Server) goWithoutProfiles(w http.ResponseWriter, r *http.Request) {
	if err := s.mapper.GoWithout(); err != nil {
		s.profiles.syncEnded(err)
	} else {
		s.profiles.release(s.queue)
	}
	s.profilesWaitFragment(w, r)
}

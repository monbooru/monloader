package web

import (
	"context"
	"net/http"
	"strconv"
	"time"

	"github.com/monbooru/moncore/logx"
	"github.com/monbooru/monloader/internal/mapping"
	"github.com/monbooru/monloader/internal/registry"
)

// siteSync is the line above the registry's sites, N the profiles its button takes.
type siteSync struct {
	Line string
	N    int
}

func profiles(n int) string {
	if n == 1 {
		return "1 site profile"
	}
	return strconv.Itoa(n) + " site profiles"
}

func (s *Server) siteSync(plan mapping.SyncPlan) siteSync {
	line := "No site profiles yet."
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
	if len(has) > 0 {
		line += " The registry has " + joinAnd(has) + " since."
	}
	return siteSync{Line: line, N: plan.Len()}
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
	if err != nil {
		logx.Warnf("registry: the site profiles were not taken: %v", err)
		return plan, err
	}
	s.refreshSiteLists()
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
		select {
		case <-ctx.Done():
			return
		case <-time.After(wait):
		}
	}
}

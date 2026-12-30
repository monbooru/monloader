package mapping

import (
	"bytes"
	"encoding/json"
	"errors"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"time"

	"github.com/monbooru/moncore/logx"
)

// SyncedDir keeps the registry's site profiles, beside the ones you write.
func SyncedDir(profilesDir string) string {
	if profilesDir == "" {
		return ""
	}
	return filepath.Join(filepath.Dir(profilesDir), "registry", "sites")
}

// syncMark is written last, so its absence tells a list that was never whole.
type syncMark struct {
	// Version is the monloader the registry last answered for this list.
	Version string    `json:"version"`
	At      time.Time `json:"at"`
	// Without says to download with no profiles until a sync brings them.
	Without bool `json:"without,omitempty"`
}

// unsavedSync is what a sync took and the folder would not hold; it lasts until a
// restart.
type unsavedSync struct {
	sites map[string]Profile
	mark  syncMark
}

func markPath(syncedDir string) string { return filepath.Join(filepath.Dir(syncedDir), "sync.json") }

func readMark(syncedDir string) *syncMark {
	if syncedDir == "" {
		return nil
	}
	data, err := os.ReadFile(markPath(syncedDir))
	if err != nil {
		return nil
	}
	var mark syncMark
	if err := json.Unmarshal(data, &mark); err != nil {
		logx.Warnf("profiles: %s does not read: %v", markPath(syncedDir), err)
		return nil
	}
	return &mark
}

func loadSynced(dir string) map[string]Profile {
	out := map[string]Profile{}
	if dir == "" {
		return out
	}
	entries, err := os.ReadDir(dir)
	if err != nil {
		return out
	}
	for _, e := range entries {
		name, isJSON := strings.CutSuffix(e.Name(), ".json")
		if !isJSON || !ValidCategoryName(name) {
			continue
		}
		data, err := os.ReadFile(filepath.Join(dir, e.Name()))
		if err != nil {
			continue
		}
		var p Profile
		if err := json.Unmarshal(data, &p); err != nil || ValidateProfile(p) != nil {
			logx.Warnf("profiles: skipping the registry's %s: it does not read as a profile", e.Name())
			continue
		}
		p.TagRules = nil
		out[name] = p
	}
	return out
}

// Synced says whether the registry's profiles are here.
func (m *Mapper) Synced() bool {
	v := m.view()
	return v.mark != nil && !v.mark.Without && len(v.synced) > 0
}

// Waiting says whether downloads wait for the registry's profiles.
func (m *Mapper) Waiting() bool {
	mark := m.view().mark
	return !m.Synced() && (mark == nil || !mark.Without)
}

// GoWithout lets downloads run with no profiles until the next sync.
func (m *Mapper) GoWithout() {
	m.writeMu.Lock()
	defer m.writeMu.Unlock()
	if m.syncedDir == "" || m.Synced() {
		return
	}
	mark := syncMark{Without: true}
	if err := m.writeSync(nil, nil, mark); err != nil {
		logx.Warnf("profiles: downloads run without the profiles until a restart only: %v", err)
		m.unsaved = &unsavedSync{sites: m.view().synced, mark: mark}
	}
	m.reload()
}

// SyncedAt is when the registry's profiles were last taken.
func (m *Mapper) SyncedAt() time.Time {
	if mark := m.view().mark; mark != nil {
		return mark.At
	}
	return time.Time{}
}

// SyncDue says whether version has yet to take the registry's profiles.
func (m *Mapper) SyncDue(version string) bool {
	return !m.Synced() || m.view().mark.Version != version
}

func (m *Mapper) SyncedSites() []string {
	return slices.Sorted(maps.Keys(m.view().synced))
}

// RegistryList is the site profiles of a registry's copy. Unread says, by site,
// why the profile it lists cannot be taken.
type RegistryList struct {
	Sites  map[string]Profile
	Unread map[string]string
}

// SyncPlan is what taking a list changes, by site.
type SyncPlan struct {
	New, Changed, Gone []string
	// Kept says why a profile stays though the list has another.
	Kept map[string]string
}

// Len counts the profiles a sync writes or removes.
func (p SyncPlan) Len() int { return len(p.New) + len(p.Changed) + len(p.Gone) }

// PlanSync says what Sync would do. A site in the lookup order keeps its md5
// search: a list that takes it, or the site, away waits until the site leaves the order.
func (m *Mapper) PlanSync(list RegistryList) SyncPlan {
	plan := SyncPlan{Kept: map[string]string{}}
	if len(list.Sites) == 0 {
		return plan
	}
	synced, cfg := m.view().synced, m.cfg.Current()
	for _, name := range slices.Sorted(maps.Keys(list.Sites)) {
		p := list.Sites[name]
		p.TagRules = nil
		have, ok := synced[name]
		switch site := cfg.FindSite(name); {
		case !ValidCategoryName(name):
		case !ok:
			plan.New = append(plan.New, name)
		case SameProfile(have, p):
		case p.MD5Search == "" && have.MD5Search != "" && site != nil && site.LookupOrder > 0:
			plan.Kept[name] = "it is in the lookup order, and the registry's has no md5 search"
		default:
			plan.Changed = append(plan.Changed, name)
		}
	}
	for _, name := range slices.Sorted(maps.Keys(synced)) {
		if _, listed := list.Sites[name]; listed {
			continue
		}
		if why, unread := list.Unread[name]; unread {
			plan.Kept[name] = why
			continue
		}
		if site := cfg.FindSite(name); synced[name].MD5Search != "" && site != nil && site.LookupOrder > 0 {
			plan.Kept[name] = "it is in the lookup order, and the registry no longer lists it"
			continue
		}
		plan.Gone = append(plan.Gone, name)
	}
	return plan
}

// SameProfile compares two profiles as their files write them, tag rules aside.
func SameProfile(a, b Profile) bool {
	a.TagRules, b.TagRules = nil, nil
	x, _ := json.Marshal(a)
	y, _ := json.Marshal(b)
	return bytes.Equal(x, y)
}

// Sync makes the registry's profiles those of list; your files keep what you changed.
// version is the monloader the registry answered.
func (m *Mapper) Sync(list RegistryList, version string) (SyncPlan, error) {
	m.writeMu.Lock()
	defer m.writeMu.Unlock()
	if m.syncedDir == "" {
		return SyncPlan{}, errors.New("no profiles directory configured")
	}
	if len(list.Sites) == 0 {
		return SyncPlan{}, errors.New("the registry lists no site profile")
	}
	plan := m.PlanSync(list)
	m.listEdits(list)
	sites := maps.Clone(m.view().synced)
	for _, name := range slices.Concat(plan.New, plan.Changed) {
		p := list.Sites[name]
		p.TagRules = nil
		sites[name] = p
	}
	for _, name := range plan.Gone {
		delete(sites, name)
	}
	mark := syncMark{Version: version, At: time.Now()}
	if err := m.writeSync(sites, plan.Gone, mark); err != nil {
		logx.Warnf("profiles: the registry's are in use but not saved, the next start takes them again: %v", err)
		m.unsaved = &unsavedSync{sites: sites, mark: mark}
	}
	m.reload()
	return plan, nil
}

// writeSync writes the profiles, removes those gone, and the mark last.
func (m *Mapper) writeSync(sites map[string]Profile, gone []string, mark syncMark) error {
	if err := os.MkdirAll(m.syncedDir, 0o755); err != nil {
		return err
	}
	for name, p := range sites {
		if err := writeJSON(filepath.Join(m.syncedDir, name+".json"), p); err != nil {
			return err
		}
	}
	for _, name := range gone {
		if err := os.Remove(filepath.Join(m.syncedDir, name+".json")); err != nil && !os.IsNotExist(err) {
			return err
		}
	}
	if err := writeJSON(markPath(m.syncedDir), mark); err != nil {
		return err
	}
	m.unsaved = nil
	return nil
}

// listEdits writes into a file that does not say it, one of an older monloader or one
// placed by hand, which fields it changes, while the profile it was made against is still
// here: after the sync what the registry changed would read as yours.
func (m *Mapper) listEdits(list RegistryList) {
	synced := m.view().synced
	files, _ := loadUserProfiles(m.userDir)
	for _, name := range slices.Sorted(maps.Keys(files)) {
		f := files[name]
		base, ok := synced[name]
		if !ok {
			base, ok = list.Sites[name]
		}
		if !ok || f.Edited != nil {
			continue
		}
		edited := editedIn(f, base)
		if f.OlderTag == "" {
			edited = slices.DeleteFunc(edited, func(field string) bool { return field == "older_tag" })
		}
		f.Edited = &edited
		if err := writeJSON(filepath.Join(m.userDir, name+".json"), f); err != nil {
			logx.Warnf("profiles: %s: %v", name, err)
		}
	}
}

// DropSite forgets the registry's profile of a site.
func (m *Mapper) DropSite(category string) error {
	if m.syncedDir == "" || !ValidCategoryName(category) {
		return nil
	}
	m.writeMu.Lock()
	defer m.writeMu.Unlock()
	if m.unsaved != nil {
		sites := maps.Clone(m.unsaved.sites)
		delete(sites, category)
		m.unsaved = &unsavedSync{sites: sites, mark: m.unsaved.mark}
	}
	if err := os.Remove(filepath.Join(m.syncedDir, category+".json")); err != nil && !os.IsNotExist(err) {
		return err
	}
	m.reload()
	return nil
}

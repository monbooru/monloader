package mapping

import (
	"encoding/json"
	"fmt"
	"maps"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strings"

	"github.com/monbooru/monloader/internal/shared/fsx"
	"github.com/monbooru/monloader/internal/shared/logx"
)

// A field is one top-level key of a profile: a map or a list is one field,
// taken whole. tag_rules is yours alone and never one of them.
var profileFields = func() []string {
	var out []string
	t := reflect.TypeOf(Profile{})
	for i := range t.NumField() {
		name, _, _ := strings.Cut(t.Field(i).Tag.Get("json"), ",")
		if name != "tag_rules" {
			out = append(out, name)
		}
	}
	return out
}()

func fieldIndex(name string) int {
	t := reflect.TypeOf(Profile{})
	for i := range t.NumField() {
		if n, _, _ := strings.Cut(t.Field(i).Tag.Get("json"), ","); n == name {
			return i
		}
	}
	return -1
}

// ProfileFields names the fields of a profile, tag_rules aside, in its
// order.
func ProfileFields() []string { return slices.Clone(profileFields) }

// FieldJSON is one field of a profile as its file writes it.
func FieldJSON(p Profile, field string) string {
	i := fieldIndex(field)
	if i < 0 {
		return ""
	}
	data, _ := json.Marshal(reflect.ValueOf(p).Field(i).Interface())
	return string(data)
}

// DiffFields names the fields of p that differ from base.
func DiffFields(p, base Profile) []string { return diffFields(p, base) }

// diffFields names the fields of p that differ from base.
func diffFields(p, base Profile) []string {
	out := []string{}
	a, b := reflect.ValueOf(p), reflect.ValueOf(base)
	for _, name := range profileFields {
		i := fieldIndex(name)
		x, y := a.Field(i), b.Field(i)
		if x.IsZero() && y.IsZero() {
			continue
		}
		if !reflect.DeepEqual(x.Interface(), y.Interface()) {
			out = append(out, name)
		}
	}
	return out
}

func takeFields(dst *Profile, src Profile, names []string) {
	d, s := reflect.ValueOf(dst).Elem(), reflect.ValueOf(src)
	for _, name := range names {
		if i := fieldIndex(name); i >= 0 {
			d.Field(i).Set(s.Field(i))
		}
	}
}

// userFile is a profile file of yours: the profile whole, as today, so an
// older monloader reads it, and the fields you changed. Edited is nil for a
// file written before this version.
type userFile struct {
	Profile
	Edited *[]string `json:"edited,omitempty"`
}

// shipped is the profile the release ships, or the registry's once you
// pressed update: it replaces the release's everywhere a profile of yours
// is read against one.
func (m *Mapper) shipped(category string) (Profile, bool) {
	if p, ok := m.view().updated[category]; ok {
		return p, true
	}
	p, ok := m.builtin[category]
	return p, ok
}

// UpdatedDir keeps the registry's profiles you updated to, beside the
// profiles.
func UpdatedDir(profilesDir string) string {
	if profilesDir == "" {
		return ""
	}
	return filepath.Join(filepath.Dir(profilesDir), "registry", "sites")
}

// A file blank but for its auth, or equal to the shipped profile, is
// ignored where a shipped profile exists.
func shippedApplies(base, p Profile) bool {
	blank := Profile{Family: FamilyGeneric, Kind: KindOther, Auth: p.Auth}
	return reflect.DeepEqual(p, base) || reflect.DeepEqual(p, blank)
}

// inUse is your file laid over shipped(S): your value for each field you
// changed, and your tag rules. A file with no edited list changed what
// differs from the release's profile, the one it was saved against.
func inUse(base, release Profile, f userFile) Profile {
	var edited []string
	if f.Edited != nil {
		edited = *f.Edited
	} else {
		edited = diffFields(f.Profile, release)
	}
	p := base
	takeFields(&p, f.Profile, edited)
	p.TagRules = f.TagRules
	if p.OlderTag == "" {
		p.OlderTag = base.OlderTag
	}
	return p
}

// EditedFields names the fields of the site's profile in use that your
// file changes.
func (m *Mapper) EditedFields(category string) []string {
	if _, ok := m.view().files[category]; !ok {
		return nil
	}
	base, shipped := m.shipped(category)
	if !shipped {
		return diffFields(m.profileFor(category), Profile{})
	}
	return diffFields(m.profileFor(category), base)
}

func (m *Mapper) loadUpdated() map[string]Profile {
	out := map[string]Profile{}
	if m.updatedDir == "" {
		return out
	}
	entries, err := os.ReadDir(m.updatedDir)
	if err != nil {
		return out
	}
	for _, e := range entries {
		name, isJSON := strings.CutSuffix(e.Name(), ".json")
		if !isJSON || !ValidCategoryName(name) {
			continue
		}
		data, err := os.ReadFile(filepath.Join(m.updatedDir, e.Name()))
		if err != nil {
			continue
		}
		var p Profile
		if err := json.Unmarshal(data, &p); err != nil || ValidateProfile(p) != nil {
			logx.Warnf("profiles: skipping the registry's %s: it does not read as a profile", e.Name())
			continue
		}
		p.TagRules = nil
		if reflect.DeepEqual(p, m.builtin[name]) {
			_ = os.Remove(filepath.Join(m.updatedDir, e.Name()))
			continue
		}
		out[name] = p
	}
	return out
}

// UpdateSite makes the registry's profile of the site its shipped one; your
// file keeps the fields you changed. One that takes the md5 search from a
// site in the lookup order is refused, as a save is.
func (m *Mapper) UpdateSite(category string, p Profile) error {
	if m.updatedDir == "" {
		return fmt.Errorf("no profiles directory configured")
	}
	if !ValidCategoryName(category) {
		return fmt.Errorf("invalid site name %q", category)
	}
	p.TagRules = nil
	if err := ValidateProfile(p); err != nil {
		return err
	}
	if p.MD5Search == "" {
		if site := m.cfg.Current().FindSite(category); site != nil && site.LookupOrder > 0 {
			return fmt.Errorf("site %s is in the lookup order; the registry's profile has no md5 search", category)
		}
	}
	path := filepath.Join(m.updatedDir, category+".json")
	if reflect.DeepEqual(p, m.builtin[category]) {
		if err := os.Remove(path); err != nil && !os.IsNotExist(err) {
			return err
		}
	} else {
		if err := os.MkdirAll(m.updatedDir, 0o755); err != nil {
			return err
		}
		data, err := json.MarshalIndent(p, "", "  ")
		if err != nil {
			return err
		}
		if err := fsx.WriteFile(path, append(data, '\n')); err != nil {
			return err
		}
	}
	m.reload()
	return nil
}

// DropUpdated forgets the registry's profile of a site, which the
// release's replaces again.
func (m *Mapper) DropUpdated(category string) error {
	if m.updatedDir == "" || !ValidCategoryName(category) {
		return nil
	}
	if err := os.Remove(filepath.Join(m.updatedDir, category+".json")); err != nil && !os.IsNotExist(err) {
		return err
	}
	m.reload()
	return nil
}

// UpdatedSites names the sites whose shipped profile is the registry's.
func (m *Mapper) UpdatedSites() []string {
	return slices.Sorted(maps.Keys(m.view().updated))
}

// ReleaseProfile is the profile this release ships for the site.
func (m *Mapper) ReleaseProfile(category string) (Profile, bool) {
	p, ok := m.builtin[category]
	return p, ok
}

// Updated says whether the site's shipped profile is the registry's.
func (m *Mapper) Updated(category string) bool {
	_, ok := m.view().updated[category]
	return ok
}

// UseShipped takes shipped(S)'s value for a field you changed: your file
// is rewritten with it, and the field is no longer yours.
func (m *Mapper) UseShipped(category, field string) error {
	if !slices.Contains(profileFields, field) {
		return fmt.Errorf("%q is not a field of a profile", field)
	}
	base, ok := m.shipped(category)
	if !ok {
		return fmt.Errorf("site %s has no shipped profile", category)
	}
	p := m.profileFor(category)
	takeFields(&p, base, []string{field})
	return m.SaveUserProfile(category, p)
}

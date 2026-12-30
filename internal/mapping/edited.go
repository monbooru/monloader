package mapping

import (
	"encoding/json"
	"fmt"
	"reflect"
	"slices"
	"strings"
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

// userFile holds the profile whole, so an older monloader reads it, and the fields
// you changed. Edited is nil in a file an older monloader wrote.
type userFile struct {
	Profile
	Edited *[]string `json:"edited,omitempty"`
}

// A file blank but for its auth, or equal to the registry's profile, is
// ignored where the registry has one.
func registryApplies(base, p Profile) bool {
	blank := Profile{Family: FamilyGeneric, Kind: KindOther, Auth: p.Auth}
	return reflect.DeepEqual(p, base) || reflect.DeepEqual(p, blank)
}

// inUse lays your file over the registry's profile: the fields you changed and your
// tag rules. A file with no edited list changed what differs.
func inUse(base Profile, f userFile) Profile {
	edited := editedIn(f, base)
	p := base
	takeFields(&p, f.Profile, edited)
	p.TagRules = f.TagRules
	if p.OlderTag == "" {
		p.OlderTag = base.OlderTag
	}
	return p
}

func editedIn(f userFile, base Profile) []string {
	if f.Edited != nil {
		return *f.Edited
	}
	return diffFields(f.Profile, base)
}

// EditedFields names the fields of the site's profile in use that your
// file changes.
func (m *Mapper) EditedFields(category string) []string {
	if _, ok := m.view().files[category]; !ok {
		return nil
	}
	base, listed := m.RegistryProfile(category)
	if !listed {
		return diffFields(m.profileFor(category), Profile{})
	}
	return diffFields(m.profileFor(category), base)
}

// UseRegistry gives a field you changed back to the registry's profile.
func (m *Mapper) UseRegistry(category, field string) error {
	if !slices.Contains(profileFields, field) {
		return fmt.Errorf("%q is not a field of a profile", field)
	}
	base, ok := m.RegistryProfile(category)
	if !ok {
		return fmt.Errorf("the registry has no profile of %s", category)
	}
	p := m.profileFor(category)
	takeFields(&p, base, []string{field})
	return m.SaveUserProfile(category, p)
}

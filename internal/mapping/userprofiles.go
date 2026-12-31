package mapping

import (
	"encoding/json"
	"fmt"
	"maps"
	"os"
	"path/filepath"
	"reflect"
	"regexp"
	"slices"
	"strings"

	"github.com/monbooru/moncore/fsx"
	"github.com/monbooru/moncore/logx"
	"github.com/monbooru/monloader/internal/config"
	"github.com/monbooru/monwire/booru"
)

// The name becomes a profile file name and a managed-config key: a
// crafted one must not escape the directory or smuggle config structure.
var categoryNameRE = regexp.MustCompile(`^[a-z0-9][a-z0-9._-]*$`)

func ValidCategoryName(name string) bool { return categoryNameRE.MatchString(name) }

// MatchesQuery expects q already lower-cased.
func MatchesQuery(q string, fields ...string) bool {
	return slices.ContainsFunc(fields, func(f string) bool { return strings.Contains(strings.ToLower(f), q) })
}

var (
	ProfileFamilies = []string{FamilyGeneric, FamilyDanbooru, FamilyE621, FamilyMoebooru, FamilyGelbooruV02, FamilyPhilomena}
	ProfileKinds    = []string{KindBooru, KindManga, KindOther}
	ProfileAuths    = []string{AuthNone, AuthAPIOptional, AuthAPIRequired, AuthUsernamePassword, AuthCookies, AuthOAuth}
	RatingLevels    = []string{booru.RatingGeneral, booru.RatingSensitive, booru.RatingQuestionable, booru.RatingExplicit}
	TagCategories   = []string{"general", "artist", "character", "copyright", "meta", "species", "person", "medium", "year"}
)

func setOf(vals []string, extra ...string) map[string]bool {
	set := make(map[string]bool, len(vals)+len(extra))
	for _, v := range append(vals, extra...) {
		set[v] = true
	}
	return set
}

var (
	validFamilies      = setOf(ProfileFamilies)
	validKinds         = setOf(ProfileKinds, "")
	validAuths         = setOf(ProfileAuths, "")
	validRatings       = setOf(RatingLevels)
	validTagCategories = setOf(TagCategories, "")
)

// "Supported" and "Required" are both account logins; the column does not
// say whether one is optional, so neither seeds a required credential.
func SeedAuthKind(label string) string {
	switch label {
	case "Supported", "Required":
		return AuthUsernamePassword
	case "API Key":
		return AuthAPIRequired
	case "Cookies":
		return AuthCookies
	case "OAuth":
		return AuthOAuth
	}
	return AuthNone
}

var tagCategoryShapeRE = regexp.MustCompile(`^[a-z0-9_-]+$`)

// By shape alone: a profile must load with monbooru down, and a shared one
// may name a category this monbooru has yet to create.
func validCategoryTarget(to string) bool {
	return validTagCategories[to] || (to != "rating" && tagCategoryShapeRE.MatchString(to))
}

func ValidTagCategoryName(name string) bool { return name != "" && validCategoryTarget(name) }

func ValidDropCategory(name string) bool { return name == EveryCategory || ValidTagCategoryName(name) }

func ValidateProfile(p Profile) error {
	if !validFamilies[p.Family] {
		return fmt.Errorf("unknown family %q", p.Family)
	}
	if !validKinds[p.Kind] {
		return fmt.Errorf("unknown kind %q", p.Kind)
	}
	if !validAuths[p.Auth] {
		return fmt.Errorf("unknown auth kind %q", p.Auth)
	}
	if p.PostURL != "" && (!config.IsHTTPURL(p.PostURL) || !templateKeywordRE.MatchString(p.PostURL)) {
		return fmt.Errorf("post url template must be an http(s) URL with at least one {placeholder}")
	}
	if p.MD5Search != "" && (!config.IsHTTPURL(p.MD5Search) || !strings.Contains(p.MD5Search, "{md5}")) {
		return fmt.Errorf("md5 search template must be an http(s) URL containing {md5}")
	}
	if p.OlderTag != "" && (!strings.Contains(p.OlderTag, "{id}") || strings.ContainsAny(p.OlderTag, " \t&#+")) {
		return fmt.Errorf("older posts tag must be one search tag containing {id}")
	}
	if p.Example != "" && !config.IsHTTPURL(p.Example) {
		return fmt.Errorf("example must be an http(s) URL")
	}
	for _, h := range p.Hosts {
		if h == "" || strings.ContainsAny(h, "/ \t") || strings.Contains(h, "://") {
			return fmt.Errorf("host alias %q is not a bare hostname", h)
		}
	}
	if p.DefaultRating != "" && !validRatings[p.DefaultRating] {
		return fmt.Errorf("unknown default rating %q", p.DefaultRating)
	}
	for from, to := range p.RatingOverrides {
		if !validRatings[to] {
			return fmt.Errorf("rating %q maps to unknown level %q", from, to)
		}
	}
	for from, to := range p.CategoryOverrides {
		if !validCategoryTarget(to) {
			return fmt.Errorf("tag category %q maps to unknown category %q", from, to)
		}
	}
	return CheckTagRules(p.TagRules)
}

// A bad file is skipped with a warning, never a boot failure: the
// registry's or the generic profile applies until it is fixed.
func readUserFile(path string) (userFile, error) {
	var f userFile
	data, err := os.ReadFile(path)
	if err != nil {
		return f, err
	}
	if err := json.Unmarshal(data, &f); err != nil {
		return f, err
	}
	return f, ValidateProfile(f.Profile)
}

func loadUserProfiles(dir string) (out map[string]userFile, unread map[string]error) {
	if dir == "" {
		return nil, nil
	}
	entries, err := os.ReadDir(dir)
	if err != nil {
		if !os.IsNotExist(err) {
			logx.Warnf("profiles: reading %s: %v", dir, err)
		}
		return nil, nil
	}
	out, unread = map[string]userFile{}, map[string]error{}
	for _, e := range entries {
		name, isJSON := strings.CutSuffix(e.Name(), ".json")
		if e.IsDir() || !isJSON {
			continue
		}
		if !ValidCategoryName(name) {
			logx.Warnf("profiles: ignoring %s: not a valid gallery-dl category name", e.Name())
			continue
		}
		f, err := readUserFile(filepath.Join(dir, e.Name()))
		if err != nil {
			logx.Warnf("profiles: skipping %s: %v", e.Name(), err)
			unread[name] = err
			continue
		}
		out[name] = f
	}
	return out, unread
}

func unreadProfile(category string, err error) error {
	return fmt.Errorf("the profile file %s.json could not be read: %w", category, err)
}

func (m *Mapper) checkUserFile(category string) error {
	if _, err := readUserFile(filepath.Join(m.userDir, category+".json")); err != nil && !os.IsNotExist(err) {
		return unreadProfile(category, err)
	}
	return nil
}

func (m *Mapper) UnreadProfiles() []error {
	if len(m.view().unread) > 0 {
		m.writeMu.Lock()
		m.reload()
		m.writeMu.Unlock()
	}
	unread := m.view().unread
	var out []error
	for _, name := range slices.Sorted(maps.Keys(unread)) {
		out = append(out, unreadProfile(name, unread[name]))
	}
	return out
}

func (m *Mapper) CustomProfile(category string) bool { return m.view().custom[category] }

// ProfileEdited is whether your file changes the site's profile beyond its tag rules.
func (m *Mapper) ProfileEdited(category string) bool {
	return m.CustomProfile(category) && !m.RulesOnly(category)
}

func (m *Mapper) RulesOnly(category string) bool {
	f, ok := m.view().files[category]
	if !ok {
		return false
	}
	if _, listed := m.RegistryProfile(category); listed {
		return len(m.EditedFields(category)) == 0
	}
	p := f.Profile
	p.TagRules = nil
	return reflect.DeepEqual(p, blankProfile(AuthNone))
}

func (m *Mapper) CustomCategories() []string {
	return slices.Sorted(maps.Keys(m.view().custom))
}

// CheckUserProfile answers what SaveUserProfile would refuse, writing nothing.
func (m *Mapper) CheckUserProfile(category string, p Profile) error {
	if m.userDir == "" {
		return fmt.Errorf("no profiles directory configured")
	}
	if !ValidCategoryName(category) {
		return fmt.Errorf("invalid site name %q", category)
	}
	if err := ValidateProfile(p); err != nil {
		return err
	}
	if p.MD5Search == "" && m.profileFor(category).MD5Search != "" {
		if site := m.cfg.Current().FindSite(category); site != nil && site.LookupOrder > 0 {
			return fmt.Errorf("site %s is in the lookup chain; remove it there (settings, lookup section) before dropping its md5 search template", category)
		}
	}
	return nil
}

// Saving the registry's profile deletes the file, so "differs from the
// registry's" needs no bookkeeping.
func (m *Mapper) SaveUserProfile(category string, p Profile) error {
	m.writeMu.Lock()
	defer m.writeMu.Unlock()
	if err := m.CheckUserProfile(category, p); err != nil {
		return err
	}
	if err := m.checkUserFile(category); err != nil {
		return err
	}
	if base, ok := m.RegistryProfile(category); ok && registryApplies(base, p) {
		return m.deleteUserProfile(category)
	}
	f := userFile{Profile: p, Edited: m.editsOf(category, p)}
	if err := os.MkdirAll(m.userDir, 0o755); err != nil {
		return fmt.Errorf("creating profiles directory: %w", err)
	}
	if err := writeJSON(filepath.Join(m.userDir, category+".json"), f); err != nil {
		return err
	}
	m.reload()
	return nil
}

func writeJSON(path string, v any) error {
	data, err := json.MarshalIndent(v, "", "  ")
	if err != nil {
		return fmt.Errorf("encoding %s: %w", filepath.Base(path), err)
	}
	return fsx.WriteFile(path, append(data, '\n'))
}

func (m *Mapper) KeepUserProfile(category string) (restore func() error, err error) {
	path := filepath.Join(m.userDir, category+".json")
	data, err := os.ReadFile(path)
	if err != nil && !os.IsNotExist(err) {
		return nil, err
	}
	had := err == nil
	return func() error {
		m.writeMu.Lock()
		defer m.writeMu.Unlock()
		defer m.reload()
		if had {
			return fsx.WriteFile(path, data)
		}
		if err := os.Remove(path); err != nil && !os.IsNotExist(err) {
			return err
		}
		return nil
	}, nil
}

func (m *Mapper) DeleteUserProfile(category string) error {
	m.writeMu.Lock()
	defer m.writeMu.Unlock()
	return m.deleteUserProfile(category)
}

func (m *Mapper) deleteUserProfile(category string) error {
	if m.userDir == "" {
		return fmt.Errorf("no profiles directory configured")
	}
	if !ValidCategoryName(category) {
		return fmt.Errorf("invalid site name %q", category)
	}
	if err := m.checkUserFile(category); err != nil {
		return err
	}
	// Reverting can drop a user md5 template the lookup chain relies on.
	if site := m.cfg.Current().FindSite(category); site != nil && site.LookupOrder > 0 {
		if b, _ := m.RegistryProfile(category); b.MD5Search == "" && m.profileFor(category).MD5Search != "" {
			return fmt.Errorf("site %s is in the lookup chain; remove it there (settings, lookup section) before resetting its profile", category)
		}
	}
	if err := os.Remove(filepath.Join(m.userDir, category+".json")); err != nil && !os.IsNotExist(err) {
		return err
	}
	m.reload()
	return nil
}

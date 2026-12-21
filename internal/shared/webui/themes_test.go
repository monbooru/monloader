package webui

import (
	"errors"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"testing/fstest"
)

func testThemes(t *testing.T, name string) (*Themes, *[]Note) {
	t.Helper()
	dir := t.TempDir()
	var logged []Note
	ts := &Themes{
		Builtin: []Theme{{Name: "dark", Builtin: true}, {Name: "light", Builtin: true, Path: "light/theme.css", Favicon: "light/favicon.png"}},
		Art:     map[string]string{"dark": "/static/"},
		Faces:   []string{"lost", "sleep"},
		FS:      fstest.MapFS{"light/theme.css": {Data: []byte(":root { color-scheme: light; }")}, "light/favicon.png": {Data: []byte("png")}},
		Own:     "dark",
		Version: "v1",
		Dir:     func() string { return dir },
		Name:    func() string { return name },
		Log:     func(n Note) { logged = append(logged, n) },
	}
	return ts, &logged
}

func TestThemesFallBackOnTheFirstBuiltinAndWarnOnce(t *testing.T) {
	ts, logged := testThemes(t, "gone")
	for range 3 {
		if got := ts.Active(); got.Name != "dark" {
			t.Fatalf("Active() = %q, want dark", got.Name)
		}
	}
	if len(*logged) != 1 || !(*logged)[0].Warn || !strings.Contains((*logged)[0].Text, `"gone"`) {
		t.Errorf("logged %v, want one warning naming the theme", *logged)
	}
	if got := ts.Cluster(); got.Active != "dark" || strings.Join(got.Names, ",") != "dark,light" {
		t.Errorf("Cluster() = %+v", got)
	}
}

func TestThemesResolveArtFromTheFolderThenTheBuiltin(t *testing.T) {
	ts, _ := testThemes(t, "")
	dark := ts.Active()
	if got := ts.Mascots(dark); got["lost"] != "/static/mascot-lost.png" || got["sleep"] != "/static/mascot-sleep.png" {
		t.Errorf("built-in drawings = %v", got)
	}
	if got := ts.LogoURL(dark); got != "/static/logo.png?v=v1" {
		t.Errorf("built-in logo = %q", got)
	}
	if got := ts.FaviconURL(dark); got != "/static/favicon.png?v=v1" {
		t.Errorf("built-in favicon = %q", got)
	}
	light, _ := FindTheme(ts.List(), "light")
	if got := ts.FaviconURL(light); got != "/theme.favicon?v=light-v1" {
		t.Errorf("a built-in's own favicon = %q", got)
	}
	if got := ts.Scheme(light); got != "light" {
		t.Errorf("Scheme(light) = %q", got)
	}

	folder := filepath.Join(ts.Dir(), "neon")
	for _, f := range []string{"theme.css", "logo.png", "favicon.png", "mascot-lost.png"} {
		if err := os.MkdirAll(folder, 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(folder, f), []byte("x"), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	neon, _ := FindTheme(ts.List(), "neon")
	if got := ts.Mascots(neon); got["lost"] != "/theme.mascot/lost" || got["sleep"] != "" {
		t.Errorf("an installed theme's drawings = %v", got)
	}
	if got := ts.LogoURL(neon); got != "/theme.logo" {
		t.Errorf("an installed logo = %q", got)
	}
	if got := ts.FaviconURL(neon); !strings.HasPrefix(got, "/theme.favicon?v=neon-") || got == "/theme.favicon?v=neon-" {
		t.Errorf("an installed favicon = %q, want its mtime in the version", got)
	}
}

func TestThemesCacheOnlyAnInstalledThemesFile(t *testing.T) {
	ts, _ := testThemes(t, "light")
	var kinds []string
	ts.Cache = func(w http.ResponseWriter, _ Theme, _, kind string) { kinds = append(kinds, kind) }
	w := httptest.NewRecorder()
	ts.ServeCSS(w, httptest.NewRequest(http.MethodGet, "/theme.css", nil))
	if w.Code != http.StatusOK || len(kinds) != 0 {
		t.Errorf("built-in sheet: %d, cache hook called for %v", w.Code, kinds)
	}

	folder := filepath.Join(ts.Dir(), "light")
	if err := os.MkdirAll(folder, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(folder, "theme.css"), []byte("a{}"), 0o644); err != nil {
		t.Fatal(err)
	}
	w = httptest.NewRecorder()
	ts.ServeCSS(w, httptest.NewRequest(http.MethodGet, "/theme.css", nil))
	if w.Code != http.StatusOK || strings.Join(kinds, ",") != "theme" {
		t.Errorf("installed sheet: %d, cache hook called for %v", w.Code, kinds)
	}
	w = httptest.NewRecorder()
	ts.ServeLogo(w, httptest.NewRequest(http.MethodGet, "/theme.logo", nil))
	if w.Code != http.StatusNotFound {
		t.Errorf("a theme without a logo answers %d", w.Code)
	}
}

func TestRemoveThemeDeletesAFolderOrACSSFileButNotABundledOrActiveOne(t *testing.T) {
	dir := t.TempDir()
	builtins := []Theme{{Name: "dark", Builtin: true}, {Name: "light", Builtin: true}}
	for _, p := range []string{"folder/theme.css", "light/theme.css", "inuse/theme.css"} {
		if err := os.MkdirAll(filepath.Join(dir, filepath.Dir(p)), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(dir, p), []byte(":root{}"), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.WriteFile(filepath.Join(dir, "bare.css"), []byte(":root{}"), 0o644); err != nil {
		t.Fatal(err)
	}
	for name, want := range map[string]error{"dark": ErrThemeBundled, "light": ErrThemeBundled, "inuse": ErrThemeInUse, "nope": ErrThemeMissing} {
		if err := RemoveTheme(builtins, dir, name, "inuse"); !errors.Is(err, want) {
			t.Errorf("%s: %v, want %v", name, err, want)
		}
	}
	for _, name := range []string{"bare", "folder"} {
		if err := RemoveTheme(builtins, dir, name, "inuse"); err != nil {
			t.Fatalf("%s: %v", name, err)
		}
	}
	themes, _ := ListThemes(builtins, dir)
	var names []string
	for _, th := range themes {
		names = append(names, th.Name)
	}
	if !slices.Equal(names, []string{"dark", "light", "inuse"}) {
		t.Errorf("left %v, want the bundled ones and the one in use", names)
	}
	if _, err := os.Stat(filepath.Join(dir, "light", "theme.css")); err != nil {
		t.Error("the installed copy named light is gone")
	}
}

func TestAThemesPreviewFilesAreServedByName(t *testing.T) {
	ts, _ := testThemes(t, "")
	mine := filepath.Join(ts.Dir(), "mine")
	if err := os.MkdirAll(mine, 0o755); err != nil {
		t.Fatal(err)
	}
	for file, body := range map[string]string{"theme.css": ":root { --accent: #123; }", "logo.png": "png"} {
		if err := os.WriteFile(filepath.Join(mine, file), []byte(body), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	get := func(name, file string) *httptest.ResponseRecorder {
		w := httptest.NewRecorder()
		ts.ServeNamed(w, httptest.NewRequest(http.MethodGet, "/", nil), name, file)
		return w
	}
	for _, c := range []struct{ name, file, want string }{
		{"mine", "theme.css", "--accent: #123"}, {"mine", "logo.png", "png"}, {"light", "theme.css", "color-scheme: light"}, {"dark", "theme.css", ""},
	} {
		if w := get(c.name, c.file); w.Code != http.StatusOK || !strings.Contains(w.Body.String(), c.want) {
			t.Errorf("%s %s = %d %q", c.name, c.file, w.Code, w.Body.String())
		}
	}
	for _, c := range [][2]string{{"gone", "theme.css"}, {"dark", "logo.png"}, {"mine", "theme.json"}} {
		if w := get(c[0], c[1]); w.Code != http.StatusNotFound {
			t.Errorf("%s %s = %d, want 404", c[0], c[1], w.Code)
		}
	}
	m, _ := FindTheme(ts.List(), "mine")
	if got := ts.PreviewLogo(m, "/themes/"); got != "/themes/mine/logo.png" {
		t.Errorf("an installed theme's logo = %q", got)
	}
	d, _ := FindTheme(ts.List(), "dark")
	if got := ts.PreviewLogo(d, "/themes/"); got != "/static/logo.png?v=v1" {
		t.Errorf("a built-in's logo = %q", got)
	}
}

package webui

import (
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io/fs"
	"maps"
	"net/http"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
)

// A built-in without a Path is the app's own sheet.
type Theme struct {
	Name    string
	Path    string
	Logo    string
	Favicon string
	// Mascots maps a face to its mascot-<face>.png.
	Mascots map[string]string
	Builtin bool
}

var Faces = []string{"hello", "lost", "sleep", "panic", "sparkle", "sparkle-head", "sleep-head"}

var themeName = regexp.MustCompile(`^[a-z0-9][a-z0-9._-]{0,39}$`)

// ValidThemeName is the registry's rule for a theme folder's name.
func ValidThemeName(name string) bool { return themeName.MatchString(name) }

// ThemeFiles are the files a theme folder may hold.
func ThemeFiles() []string {
	out := []string{"theme.css", "theme.json", "LICENSE", "logo.png", "favicon.png"}
	for _, face := range Faces {
		out = append(out, "mascot-"+face+".png")
	}
	return out
}

type Note struct {
	Warn bool
	Text string
}

// An installed theme replaces a built-in of its name.
func ListThemes(builtins []Theme, dir string) ([]Theme, []Note) {
	byName := map[string]Theme{}
	for _, b := range builtins {
		byName[b.Name] = b
	}
	items, err := os.ReadDir(dir)
	if err != nil {
		return orderThemes(builtins, byName), nil
	}
	var notes []Note
	for _, it := range items {
		if strings.HasPrefix(it.Name(), ".") {
			continue
		}
		folder := it.IsDir()
		if !folder && it.Type()&os.ModeSymlink != 0 {
			fi, err := os.Stat(filepath.Join(dir, it.Name()))
			folder = err == nil && fi.IsDir()
		}
		if folder {
			sheet := filepath.Join(dir, it.Name(), "theme.css")
			if _, err := os.Stat(sheet); err != nil {
				continue
			}
			t := Theme{Name: it.Name(), Path: sheet}
			optional := func(file string) string {
				p := filepath.Join(dir, it.Name(), file)
				if _, err := os.Stat(p); err != nil {
					return ""
				}
				return p
			}
			t.Logo, t.Favicon = optional("logo.png"), optional("favicon.png")
			for _, face := range Faces {
				if p := optional("mascot-" + face + ".png"); p != "" {
					if t.Mascots == nil {
						t.Mascots = map[string]string{}
					}
					t.Mascots[face] = p
				}
			}
			byName[t.Name] = t
			continue
		}
		if !strings.HasSuffix(it.Name(), ".css") {
			continue
		}
		name := strings.TrimSuffix(it.Name(), ".css")
		if prev, taken := byName[name]; taken && !prev.Builtin {
			notes = append(notes, Note{Warn: true, Text: fmt.Sprintf("themes: %q exists as both a folder and a .css file; the folder wins", name)})
			continue
		}
		byName[name] = Theme{Name: name, Path: filepath.Join(dir, it.Name())}
	}
	return orderThemes(builtins, byName), notes
}

func orderThemes(builtins []Theme, byName map[string]Theme) []Theme {
	out := make([]Theme, 0, len(byName))
	for _, b := range builtins {
		if t, ok := byName[b.Name]; ok {
			out = append(out, t)
			delete(byName, b.Name)
		}
	}
	rest := slices.SortedFunc(maps.Values(byName), func(a, b Theme) int {
		return strings.Compare(a.Name, b.Name)
	})
	return append(out, rest...)
}

// FindTheme never uses name as a path.
func FindTheme(themes []Theme, name string) (t Theme, found bool) {
	if len(themes) == 0 {
		return Theme{}, name == ""
	}
	if name == "" {
		return themes[0], true
	}
	for _, t := range themes {
		if t.Name == name {
			return t, true
		}
	}
	return themes[0], false
}

var (
	ErrThemeBundled = errors.New("a bundled theme cannot be removed")
	ErrThemeInUse   = errors.New("the theme in use cannot be removed")
	ErrThemeMissing = errors.New("no installed theme of that name")
)

// RemoveTheme deletes an installed theme: its folder, or its .css file. A
// theme named like a bundled one and the theme in use stay.
func RemoveTheme(builtins []Theme, dir, name, active string) error {
	switch {
	case slices.ContainsFunc(builtins, func(b Theme) bool { return b.Name == name }):
		return ErrThemeBundled
	case name == active:
		return ErrThemeInUse
	}
	themes, _ := ListThemes(builtins, dir)
	t, found := FindTheme(themes, name)
	if name == "" || !found || t.Builtin {
		return ErrThemeMissing
	}
	if folder := filepath.Join(dir, name); filepath.Dir(t.Path) == folder {
		return os.RemoveAll(folder)
	}
	return os.Remove(t.Path)
}

// SeedFile records the bytes each file was seeded with: a copy still holding
// them is untouched, so a release may refresh it or drop one it stopped shipping.
const SeedFile = ".seed"

// A copy the operator deleted is not rebuilt: dir/name is created only while
// dir itself does not exist yet.
func SeedTheme(src fs.FS, srcDir string, files []string, dir, name string) []Note {
	if dir == "" {
		return nil
	}
	target := filepath.Join(dir, name)
	if _, err := os.Stat(target); err != nil {
		if _, err := os.Stat(dir); err == nil {
			return nil
		}
		if err := os.MkdirAll(target, 0o755); err != nil {
			return []Note{{Warn: true, Text: fmt.Sprintf("themes: could not create %s: %v", target, err)}}
		}
	}
	var notes []Note
	seeded := readSeed(target)
	changed := false
	bundled := map[string]bool{}
	for _, file := range files {
		body, err := fs.ReadFile(src, srcDir+"/"+file)
		if err != nil {
			continue
		}
		bundled[file] = true
		want := sha256Hex(body)
		path := filepath.Join(target, file)
		if cur, err := os.ReadFile(path); err == nil {
			switch have := sha256Hex(cur); {
			case have == want:
				if seeded[file] != want {
					seeded[file], changed = want, true
				}
				continue
			case have != seeded[file] && (seeded[file] == "" || seeded[file] == want):
				notes = append(notes, Note{Text: fmt.Sprintf("themes: %s was edited and is kept", path)})
				continue
			case have != seeded[file]:
				notes = append(notes, Note{Text: fmt.Sprintf("themes: %s is not the seeded copy; the bundled one moved and is left out", path)})
				continue
			}
		}
		if err := os.WriteFile(path, body, 0o644); err != nil {
			notes = append(notes, Note{Warn: true, Text: fmt.Sprintf("themes: could not write %s: %v", path, err)})
			continue
		}
		seeded[file], changed = want, true
	}
	for _, file := range slices.Sorted(maps.Keys(seeded)) {
		if bundled[file] {
			continue
		}
		path := filepath.Join(target, file)
		cur, err := os.ReadFile(path)
		if err == nil && sha256Hex(cur) != seeded[file] {
			notes = append(notes, Note{Text: fmt.Sprintf("themes: %s was edited and is kept; the bundled theme no longer ships it", path)})
			continue
		}
		if err == nil {
			if err := os.Remove(path); err != nil {
				notes = append(notes, Note{Warn: true, Text: fmt.Sprintf("themes: could not remove %s: %v", path, err)})
				continue
			}
		}
		delete(seeded, file)
		changed = true
	}
	if changed {
		var b strings.Builder
		for _, file := range slices.Sorted(maps.Keys(seeded)) {
			fmt.Fprintf(&b, "%s  %s\n", seeded[file], file)
		}
		if err := os.WriteFile(filepath.Join(target, SeedFile), []byte(b.String()), 0o644); err != nil {
			notes = append(notes, Note{Warn: true, Text: fmt.Sprintf("themes: could not record the seeded theme: %v", err)})
		}
	}
	return notes
}

// InstalledFile records, in a theme folder an install wrote, the bytes of each
// file it wrote, as SeedFile does.
const InstalledFile = ".installed"

// InstalledRecord is the InstalledFile of an install of files.
func InstalledRecord(files map[string][]byte) []byte {
	var b strings.Builder
	for _, file := range slices.Sorted(maps.Keys(files)) {
		fmt.Fprintf(&b, "%s  %s\n", sha256Hex(files[file]), file)
	}
	return []byte(b.String())
}

// ThemeEdited names the files of the theme folder dir that no install wrote
// as they are now, every file of a folder put there by hand: what installing
// over it loses.
func ThemeEdited(dir string) []string {
	items, err := os.ReadDir(dir)
	if err != nil {
		return nil
	}
	installed, record := readRecord(dir, InstalledFile)
	var out []string
	for _, it := range items {
		name := it.Name()
		if name == InstalledFile {
			continue
		}
		if record && it.Type().IsRegular() {
			if cur, err := os.ReadFile(filepath.Join(dir, name)); err == nil && installed[name] == sha256Hex(cur) {
				continue
			}
		}
		out = append(out, name)
	}
	return out
}

func readSeed(dir string) map[string]string {
	seeded, _ := readRecord(dir, SeedFile)
	return seeded
}

func readRecord(dir, file string) (map[string]string, bool) {
	sums := map[string]string{}
	data, err := os.ReadFile(filepath.Join(dir, file))
	if err != nil {
		return sums, false
	}
	for line := range strings.Lines(string(data)) {
		if sum, name, ok := strings.Cut(strings.TrimSpace(line), "  "); ok && filepath.IsLocal(name) {
			sums[name] = sum
		}
	}
	return sums, true
}

func sha256Hex(b []byte) string {
	sum := sha256.Sum256(b)
	return hex.EncodeToString(sum[:])
}

var (
	cssComment  = regexp.MustCompile(`(?s)/\*.*?\*/`)
	cssRule     = regexp.MustCompile(`([^{}]*)\{([^{}]*)\}`)
	colorScheme = regexp.MustCompile(`(?i)(?:^|[^-\w])color-scheme\s*:\s*([a-z]+(?:\s+[a-z]+)*)\s*(?:!\s*important\s*)?(?:[;}]|$)`)
)

// SheetScheme is the color-scheme of a sheet's :root or html rule, else
// the first one it declares anywhere, else fallback.
func SheetScheme(sheet []byte, fallback string) string {
	sheet = cssComment.ReplaceAll(sheet, []byte(" "))
	for _, rule := range cssRule.FindAllSubmatch(sheet, -1) {
		if v := declaredScheme(rule[2]); v != "" && rootSelector(string(rule[1])) {
			return v
		}
	}
	if v := declaredScheme(sheet); v != "" {
		return v
	}
	return fallback
}

func rootSelector(selectors string) bool {
	for sel := range strings.SplitSeq(selectors, ",") {
		if sel = strings.ToLower(strings.TrimSpace(sel)); sel == ":root" || sel == "html" {
			return true
		}
	}
	return false
}

func declaredScheme(css []byte) string {
	if m := colorScheme.FindSubmatch(css); m != nil {
		return strings.ToLower(string(m[1]))
	}
	return ""
}

// ThemeScheme reads t's sheet from where ServeThemeFile serves it; the
// app's own sheet stays under a theme that declares none.
func ThemeScheme(t Theme, builtin fs.FS, own string) string {
	if t.Path == "" {
		return own
	}
	var sheet []byte
	if t.Builtin {
		sheet, _ = fs.ReadFile(builtin, t.Path)
	} else {
		sheet, _ = os.ReadFile(t.Path)
	}
	return SheetScheme(sheet, own)
}

func ServeThemeFile(w http.ResponseWriter, r *http.Request, t Theme, path string, builtin fs.FS) {
	if path == "" {
		http.NotFound(w, r)
		return
	}
	if t.Builtin {
		// An embedded file has no modification time to revalidate on.
		if body, err := fs.ReadFile(builtin, path); err == nil {
			w.Header().Set("Cache-Control", "no-cache")
			w.Header().Set("ETag", `"`+sha256Hex(body)[:12]+`"`)
		}
		http.ServeFileFS(w, r, builtin, path)
		return
	}
	http.ServeFile(w, r, path)
}

package webui

import (
	"crypto/sha256"
	"encoding/hex"
	"html/template"
	"io/fs"
	"mime"
	"net/http"
	"net/http/httptest"
	"regexp"
	"slices"
	"strings"
	"testing"
	"testing/fstest"
	"time"
)

func TestVendoredFilesAreThePinnedBuilds(t *testing.T) {
	for name, want := range map[string]string{
		"htmx.min.js":    "d6fdc75f204e6bdefa99b69bf1e6d4ac69b8a364f77929f45c13476b4000f717",
		"wordmark.woff2": "3a06b9b5bf71110c6b102bebf4b28ccc92e57f7ed30d150fae5ac11540b2335f",
	} {
		b, err := fs.ReadFile(Static, name)
		if err != nil {
			t.Fatal(err)
		}
		sum := sha256.Sum256(b)
		if got := hex.EncodeToString(sum[:]); got != want {
			t.Errorf("%s sha256 = %s", name, got)
		}
	}
}

func TestWordmarkSetsApartOnlyWhatFollowsMon(t *testing.T) {
	for name, want := range map[string]template.HTML{
		"monloader":    `mon<span class="wordmark-accent">loader</span>`,
		"Monbooru":     `Mon<span class="wordmark-accent">booru</span>`,
		"mon":          "mon",
		"My <gallery>": "My &lt;gallery&gt;",
		"mon<x>":       `mon<span class="wordmark-accent">&lt;x&gt;</span>`,
	} {
		if got := Wordmark(name); got != want {
			t.Errorf("Wordmark(%q) = %q, want %q", name, got, want)
		}
	}
}

func TestSharedFilesNameNoApp(t *testing.T) {
	err := fs.WalkDir(embedded, ".", func(path string, d fs.DirEntry, err error) error {
		if err != nil || d.IsDir() {
			return err
		}
		b, err := fs.ReadFile(embedded, path)
		if err != nil {
			return err
		}
		for _, word := range []string{"monbooru", "monloader", "/internal/"} {
			if strings.Contains(strings.ToLower(string(b)), word) {
				t.Errorf("%s contains %q", path, word)
			}
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
}

func TestBaseCSSReadsOnlySharedTokens(t *testing.T) {
	b, err := fs.ReadFile(Static, "base.css")
	if err != nil {
		t.Fatal(err)
	}
	css := string(b)
	declared := map[string]bool{}
	for _, m := range regexp.MustCompile(`(--[a-z0-9-]+)\s*:`).FindAllStringSubmatch(css, -1) {
		declared[m[1]] = true
	}
	for _, m := range regexp.MustCompile(`var\((--[a-z0-9-]+)\s*(,?)`).FindAllStringSubmatch(css, -1) {
		if !slices.Contains(ThemeVars, m[1]) && !declared[m[1]] && m[2] == "" {
			t.Errorf("base.css reads %s, which is no shared token, is not declared there and has no fallback", m[1])
		}
	}
}

func TestBaseFilesAreServed(t *testing.T) {
	for _, name := range []string{"base.css", "base.js", "htmx.min.js", "wordmark.woff2"} {
		if _, err := fs.Stat(Static, name); err != nil {
			t.Error(err)
		}
	}
}

func TestTheSharedTemplatesParseWithTheirFuncs(t *testing.T) {
	tmpl, err := template.New("").Funcs(Funcs("")).ParseFS(Templates, "*.html")
	if err != nil {
		t.Fatal(err)
	}
	for _, name := range []string{"webui/head", "webui/login_page", "webui/peer_light", "webui/message_page", "webui/dir_picker", "webui/confirm_dialog", "webui/auth_tokens", "webui/token_privileges_dialog", "webui/auth_password_section", "webui/theme_cluster", "webui/token_created", "webui/settings_section_header", "webui/dir_picker_dialog", "webui/token_scopes_saved", "webui/pair_notice", "webui/dialog_x", "webui/desktop_section", "webui/desktop_power", "webui/memory_table", "webui/suggest_list", "webui/tags_input", "webui/dialog_actions", "webui/notfound", "webui/pairing_requests", "webui/logout", "webui/page_notice", "webui/footer_links"} {
		if tmpl.Lookup(name) == nil {
			t.Errorf("%s is not defined", name)
		}
	}
	if got := BrowseURL("/browse", "f", "/a b&c"); got != "/browse?into=f&path=%2Fa+b%26c" {
		t.Errorf("BrowseURL = %q", got)
	}
}

func TestScopeRowsFollowTheFullList(t *testing.T) {
	got := ScopeRows([]string{"read", "write"}, []string{"write", "gone"}, map[string]string{"read": "r"})
	want := []ScopeRow{{Name: "read", Desc: "r"}, {Name: "write", Checked: true}}
	if !slices.Equal(got, want) {
		t.Errorf("ScopeRows = %+v", got)
	}
}

func TestHumanBytesStepsByKibibytes(t *testing.T) {
	for b, want := range map[int64]string{0: "0 B", 1023: "1023 B", 1024: "1.0 KiB", 1536 << 10: "1.5 MiB", 3 << 40: "3.0 TiB"} {
		if got := HumanBytes(b); got != want {
			t.Errorf("HumanBytes(%d) = %q, want %q", b, got, want)
		}
	}
}

func TestTheStylesheetAndScriptTypesAreRegistered(t *testing.T) {
	for ext, want := range map[string]string{".css": "text/css; charset=utf-8", ".js": "text/javascript; charset=utf-8"} {
		if got := mime.TypeByExtension(ext); got != want {
			t.Errorf("TypeByExtension(%q) = %q, want %q", ext, got, want)
		}
	}
}

func TestAStaticURLIsKeptOnlyUnderTheCurrentVersion(t *testing.T) {
	files := fstest.MapFS{"main.css": {Data: []byte("body{}")}}
	version := AssetVersion(files)
	h := StaticHandler(files, version)
	for target, want := range map[string]string{
		"/main.css?v=" + version: "max-age=31536000, immutable",
		"/main.css?v=0ld":        "no-cache",
		"/main.css":              "no-cache",
	} {
		w := httptest.NewRecorder()
		h.ServeHTTP(w, httptest.NewRequest(http.MethodGet, target, nil))
		if w.Code != http.StatusOK || w.Header().Get("Cache-Control") != want {
			t.Errorf("%s: %d %q, want 200 %q", target, w.Code, w.Header().Get("Cache-Control"), want)
		}
	}
	r := httptest.NewRequest(http.MethodGet, "/main.css", nil)
	r.Header.Set("If-None-Match", `"`+version+`"`)
	w := httptest.NewRecorder()
	h.ServeHTTP(w, r)
	if w.Code != http.StatusNotModified {
		t.Errorf("revalidation: %d, want 304", w.Code)
	}
	if AssetVersion(fstest.MapFS{"main.css": {Data: []byte("body{ }")}}) == version {
		t.Error("the version did not move with the bytes")
	}
}

type testIntegration struct{ MenuSupported, MenuEnabled, AutostartSupported, AutostartEnabled, TraySupported, TrayEnabled bool }

func (d testIntegration) Supported() bool { return d.MenuSupported || d.AutostartSupported }

func TestTheTokenTableShowsAClassAndItsRevokeNote(t *testing.T) {
	tmpl := template.Must(template.New("").Funcs(Funcs("")).ParseFS(Templates, "*.html"))

	type token struct {
		ID, Name, CreatedAt, Paired, Class string
		Scopes                             []string
	}
	tokens := []token{
		{ID: "plain", Name: "plain"},
		{ID: "paired", Name: "app (paired)", Paired: "app"},
		{ID: "classed", Name: "feature", Class: "feature"},
	}
	cases := []struct {
		name  string
		notes map[string]string
		want  []string
	}{
		{"with a note", map[string]string{"feature": "Its addresses go off."},
			[]string{`status-badge status-ok">feature</span>`, `data-confirm-danger="Its addresses go off."`, "removes the pairing with app"}},
		{"without notes", nil,
			[]string{`status-badge status-ok">feature</span>`, "Apps using it stop working"}},
	}
	for _, tc := range cases {
		var buf strings.Builder
		data := map[string]any{"Tokens": tokens}
		if tc.notes != nil {
			data["RevokeNotes"] = tc.notes
		}
		if err := tmpl.ExecuteTemplate(&buf, "webui/auth_tokens", data); err != nil {
			t.Fatalf("%s: %v", tc.name, err)
		}
		for _, want := range tc.want {
			if !strings.Contains(buf.String(), want) {
				t.Errorf("%s: the table lacks %s", tc.name, want)
			}
		}
	}

	var buf strings.Builder
	if err := tmpl.ExecuteTemplate(&buf, "webui/token_privileges_dialog", map[string]any{
		"ID": "classed", "Scopes": []ScopeRow{{Name: "read", Checked: true}}, "ManagedBy": "the feature",
	}); err != nil {
		t.Fatal(err)
	}
	if out := buf.String(); !strings.Contains(out, "checked disabled") || !strings.Contains(out, "Managed by the feature.") || strings.Contains(out, `type="submit"`) {
		t.Errorf("a managed token's privileges can be edited:\n%s", out)
	}
}

func TestTheDesktopSectionTakesTheAppAsData(t *testing.T) {
	tmpl := template.Must(template.New("").Funcs(Funcs("")).ParseFS(Templates, "*.html"))
	var buf strings.Builder
	err := tmpl.ExecuteTemplate(&buf, "webui/desktop_section", map[string]any{
		"Folders":   []string{"config", "logs"},
		"FolderURL": "/open",
		"Desktop":   testIntegration{AutostartSupported: true, AutostartEnabled: true},
		"StartHint": "Runs while open.",
		"Power":     DesktopPower{Name: "app", PollURL: "/power", QuitWarning: "A job is running.", CSRFToken: "tok"},
	})
	if err != nil {
		t.Fatal(err)
	}
	out := buf.String()
	for _, want := range []string{`hx-post="/open"`, ">logs</button>", `name="start_at_login" checked`, "Runs while open.",
		`hx-get="/power"`, `hx-confirm="Restart app?"`, `data-confirm-danger="A job is running."`, ">Stop app</button>", `value="tok"`, `form="desktop-switches">Save`} {
		if !strings.Contains(out, want) {
			t.Errorf("the section lacks %s", want)
		}
	}
	if strings.Count(out, "data-confirm-danger") != 1 {
		t.Errorf("the restart carries a warning it was not given:\n%s", out)
	}
	if strings.Contains(out, "menu_entry") || strings.Contains(out, `name="tray"`) {
		t.Error("the section offers a switch the platform lacks")
	}
}

func TestAbbrevCount(t *testing.T) {
	cases := []struct {
		in   int
		want string
	}{
		{0, "0"},
		{999, "999"},
		{1000, "1.0k"},
		{1049, "1.0k"},
		{1050, "1.1k"},
		{2786, "2.8k"},
		{9949, "9.9k"},
		{9950, "10k"},
		{12345, "12k"},
		{99999, "100k"},
		{999499, "999k"},
		{999500, "1.0M"},
		{1048576, "1.0M"},
	}
	for _, c := range cases {
		got := AbbrevCount(c.in)
		if got != c.want {
			t.Errorf("AbbrevCount(%d) = %q, want %q", c.in, got, c.want)
		}
		if len(got) > 4 {
			t.Errorf("AbbrevCount(%d) = %q, wider than the 4ch gutter", c.in, got)
		}
	}

	for n := 0; n <= 2_000_000; n++ {
		if got := AbbrevCount(n); len(got) > 4 {
			t.Fatalf("AbbrevCount(%d) = %q, wider than the 4ch gutter", n, got)
		}
	}
}

func TestTheDialogButtonsPutASideButtonFirst(t *testing.T) {
	tmpl := template.Must(template.New("").Funcs(Funcs("")).ParseFS(Templates, "*.html"))
	render := func(data map[string]any) string {
		var buf strings.Builder
		if err := tmpl.ExecuteTemplate(&buf, "webui/dialog_actions", data); err != nil {
			t.Fatal(err)
		}
		return buf.String()
	}
	plain := render(map[string]any{"ID": "d", "Submit": "Save"})
	if strings.Contains(plain, "btn-side") || !strings.Contains(plain, `getElementById('d').close()`) {
		t.Errorf("a dialog without a side button:\n%s", plain)
	}
	side := render(map[string]any{"ID": "d", "Submit": "Save", "Side": map[string]any{"Form": "clear", "Label": "Clear key"}})
	if i, j := strings.Index(side, `form="clear" class="btn-danger btn-side">Clear key`), strings.Index(side, ">Save<"); i < 0 || j < i {
		t.Errorf("the side button is missing or not first:\n%s", side)
	}
}

func TestTheNotFoundPageTakesItsWordsAsData(t *testing.T) {
	tmpl := template.Must(template.New("").Funcs(Funcs("")).ParseFS(Templates, "*.html"))
	var buf strings.Builder
	if err := tmpl.ExecuteTemplate(&buf, "webui/notfound", map[string]any{"Mascot": "/m.png", "Hint": "Gone.", "Back": "home", "Chord": "g q", "ChordFor": "for the queue"}); err != nil {
		t.Fatal(err)
	}
	out := buf.String()
	for _, want := range []string{`src="/m.png"`, `<p class="field-hint">Gone.</p>`, "Back to home</a>", "<kbd>g</kbd> <kbd>q</kbd> for the queue</span>"} {
		if !strings.Contains(out, want) {
			t.Errorf("the page lacks %s:\n%s", want, out)
		}
	}
	buf.Reset()
	if err := tmpl.ExecuteTemplate(&buf, "webui/notfound", map[string]any{"Back": "home"}); err != nil {
		t.Fatal(err)
	}
	if strings.Contains(buf.String(), "<img") || strings.Contains(buf.String(), "or press") || strings.Contains(buf.String(), `class="field-hint"`) {
		t.Errorf("a page given no drawing, hint or chord still shows one:\n%s", buf.String())
	}
}

func TestThePairingTableNamesOneAppAndCountsSeveral(t *testing.T) {
	tmpl := template.Must(template.New("").Funcs(Funcs("")).ParseFS(Templates, "*.html"))
	render := func(p PairRequests) string {
		var buf strings.Builder
		if err := tmpl.ExecuteTemplate(&buf, "webui/pairing_requests", p); err != nil {
			t.Fatal(err)
		}
		return buf.String()
	}
	one := render(PairRequests{Route: "/pair", Target: "box", Rows: []PairRow{{ID: "a1", App: "sender", Version: "1.2.0", Repair: true, Scopes: []string{"read", "write"}, ExpiresAt: time.Now().Add(5 * time.Minute)}}})
	for _, want := range []string{"sender wants to pair.", `<span class="field-hint">1.2.0</span>`, ">re-pair</span>", "read write",
		`hx-post="/pair/a1/approve" hx-target="#box"`, `hx-post="/pair/a1/deny"`} {
		if !strings.Contains(one, want) {
			t.Errorf("one request lacks %s:\n%s", want, one)
		}
	}
	if strings.Contains(one, "<th>Buttons</th>") || strings.Contains(one, "re-pair</strong>") {
		t.Errorf("a table without an extra column shows one:\n%s", one)
	}
	two := render(PairRequests{Extra: "Buttons", Rows: []PairRow{{App: "a", Cell: "<em>x</em>"}, {App: "b"}}})
	for _, want := range []string{"2 apps want to pair.", "<th>Buttons</th>", `<td data-label="Buttons"><em>x</em></td>`} {
		if !strings.Contains(two, want) {
			t.Errorf("two requests lack %s:\n%s", want, two)
		}
	}
}

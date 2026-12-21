package webui

import (
	"io/fs"
	"slices"
	"strings"
	"testing"
	"time"
)

const themeLikeDark = `/* starter.
   :root[data-app="monloader"] {
     --accent: url(https://x.example/a.png);
   }
*/
:root {
  color-scheme: dark;
  --bg: #0e0e0e;   /* page */
  --danger: var(--accent);
  --tint: color-mix(in srgb, var(--accent) 16%, transparent);
  --font-mono: "JetBrains Mono", 'Fira Mono', monospace;
  --wordmark-font: 18px "Dela Gothic One", var(--font-mono);
  --w: calc(100% - clamp(1px, 2vw, 3px));
  --c: oklch(70% 0.1 250 / 50%);
  --l: light-dark(#fff, #000);
}
:ROOT[data-app="monbooru"] { --accent: #9d2235; }
`

func TestCheckThemeTakesWhatTodaysThemesUse(t *testing.T) {
	if err := CheckTheme(themeLikeDark); err != nil {
		t.Fatal(err)
	}
	if err := CheckTheme(""); err != nil {
		t.Errorf("an empty file: %v", err)
	}
}

func TestCheckThemeRefusesWhatCouldFetchOrRestyle(t *testing.T) {
	for _, tc := range []struct{ css, why string }{
		{`body { --x: red; }`, "selector"},
		{`:root, body { --x: red; }`, "selector"},
		{`:root[data-app="other"] { --x: red; }`, "selector"},
		{`:root { background: red; }`, "custom properties"},
		{`:root { --x: url(https://x.example/a.png); }`, "url()"},
		{`:root { --x: URL(https://x.example/a.png); }`, "url()"},
		{`:root { --x: \75rl(https://x.example/a.png); }`, "url()"},
		{`:root { --x: \000075 rl(x); }`, ""},
		{`:root { --x: -webkit-image-set("a.png" 1x); }`, "-webkit-image-set()"},
		{`:root { --x: image-set("a.png" 1x); }`, "image-set()"},
		{`:root { --x: attr(title); }`, "attr()"},
		{`:root { --x: env(safe-area-inset-top); }`, "env()"},
		{`@import "other.css"; :root { --x: red; }`, "at-rule"},
		{`:root { --x: red; } @media (min-width: 1px) { :root { --x: blue; } }`, "at-rule"},
		{`:root { --x: a } body { background: red }`, "selector"},
		{`:root { --x: {a}; }`, "inside a value"},
		{`:root { --x: var(--y; }`, "unclosed"},
		{`:root { --x: red;`, "does not close"},
		{`:root { --x: red; } /* open`, "comment"},
		{`:root { --x: "open; }`, "string"},
		{":root { --x: \"\r} body { color: red } /*\"; }", "string"},
		{":root { --x: \"\f} body { color: red } /*\"; }", "string"},
	} {
		err := CheckTheme(tc.css)
		if err == nil {
			if tc.why != "" {
				t.Errorf("%q passed, want it refused (%s)", tc.css, tc.why)
			}
			continue
		}
		if !strings.Contains(err.Error(), tc.why) {
			t.Errorf("%q: %v, want it to say %q", tc.css, err, tc.why)
		}
	}
}

func TestCheckThemeNamesTheLine(t *testing.T) {
	err := CheckTheme(":root {\n  --a: red;\n  --b: url(x);\n}")
	if err == nil || !strings.HasPrefix(err.Error(), "line 3:") {
		t.Errorf("err = %v, want line 3", err)
	}
}

func TestCheckThemeEndsOnABackslashBeforeANewline(t *testing.T) {
	for _, css := range []string{":root{--a:\\\n}", ":root{--a:red\\\n}", "@\\\n:root{}", "\\\n:root{--a:red}"} {
		done := make(chan struct{})
		go func() {
			_ = CheckTheme(css)
			close(done)
		}()
		select {
		case <-done:
		case <-time.After(time.Second):
			t.Fatalf("CheckTheme(%q) does not return", css)
		}
	}
}

func TestNoSharedStylesheetReadsAThemeVariableAsAURL(t *testing.T) {
	b, err := fs.ReadFile(Static, "base.css")
	if err != nil {
		t.Fatal(err)
	}
	if lines := ThemeVarsAsURL(string(b)); len(lines) != 0 {
		t.Errorf("base.css reads a theme variable where a browser fetches or prints it, lines %v", lines)
	}
	for css, want := range map[string][]int{
		"a { background: url(var(--logo)); }":    {1},
		"a {\n  content: var(--x);\n}":           {2},
		"a { background: image-set(var(--x)); }": {1},
		"a { color: var(--x); font: var(--f); }": nil,
	} {
		if got := ThemeVarsAsURL(css); !slices.Equal(got, want) {
			t.Errorf("ThemeVarsAsURL(%q) = %v, want %v", css, got, want)
		}
	}
}

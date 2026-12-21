package webui

import (
	"fmt"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"unicode/utf8"
)

// The functions a theme value may call: none of them can fetch.
var themeFunctions = []string{
	"var", "calc", "min", "max", "clamp", "rgb", "rgba", "hsl", "hsla", "hwb",
	"lab", "lch", "oklab", "oklch", "color", "color-mix", "light-dark",
}

var themeSelectors = []string{`:root`, `:root[data-app="monloader"]`, `:root[data-app="monbooru"]`}

type cssToken struct {
	kind string
	text string
	line int
}

// CheckTheme passes only custom properties and color-scheme in :root, whose
// values call only themeFunctions. It reads tokens, escapes decoded and case
// ignored: a text match misses \75rl( and a browser fetches for it.
func CheckTheme(css string) error {
	toks, err := cssTokens(css)
	if err != nil {
		return err
	}
	i := 0
	for i < len(toks) {
		start := toks[i].line
		var sel strings.Builder
		for i < len(toks) && toks[i].kind != "{" {
			t := toks[i]
			switch t.kind {
			case "at":
				return fmt.Errorf("line %d: @%s: a theme holds no at-rule", t.line, t.text)
			case "}", ";":
				return fmt.Errorf("line %d: %q outside a rule", t.line, t.text)
			case "string":
				sel.WriteString(strconv.Quote(t.text))
			default:
				sel.WriteString(t.text)
			}
			i++
		}
		if i == len(toks) {
			if strings.TrimSpace(sel.String()) != "" {
				return fmt.Errorf("line %d: a rule with no block", start)
			}
			return nil
		}
		if s := strings.ToLower(sel.String()); !slices.Contains(themeSelectors, s) {
			return fmt.Errorf("line %d: selector %q: a theme sets :root alone, or :root[data-app=\"monloader\"] or \"monbooru\"", start, sel.String())
		}
		i++
		for {
			if i == len(toks) {
				return fmt.Errorf("line %d: a block that does not close", start)
			}
			if toks[i].kind == "}" {
				i++
				break
			}
			if toks[i].kind == ";" {
				i++
				continue
			}
			next, err := checkDeclaration(toks, i)
			if err != nil {
				return err
			}
			i = next
		}
	}
	return nil
}

func checkDeclaration(toks []cssToken, i int) (int, error) {
	name := toks[i]
	prop := strings.ToLower(name.text)
	if name.kind != "ident" || (!strings.HasPrefix(name.text, "--") && prop != "color-scheme") {
		return 0, fmt.Errorf("line %d: %q: a theme sets custom properties (--name) and color-scheme only", name.line, name.text)
	}
	i++
	if i == len(toks) || toks[i].kind != ":" {
		return 0, fmt.Errorf("line %d: %s without a value", name.line, name.text)
	}
	i++
	depth := 0
	for ; i < len(toks); i++ {
		t := toks[i]
		switch t.kind {
		case "function":
			if f := strings.ToLower(t.text); !slices.Contains(themeFunctions, f) {
				return 0, fmt.Errorf("line %d: %s(): a theme value calls only %s", t.line, f, strings.Join(themeFunctions, ", "))
			}
			depth++
		case "(":
			depth++
		case ")":
			depth--
		case "url":
			return 0, fmt.Errorf("line %d: url(): a theme fetches nothing", t.line)
		case "at", "{", "[":
			return 0, fmt.Errorf("line %d: %q inside a value", t.line, t.text)
		case ";", "}":
			if depth != 0 {
				return 0, fmt.Errorf("line %d: an unclosed ( in %s", t.line, name.text)
			}
			return i, nil
		}
	}
	return 0, fmt.Errorf("line %d: %s does not end", name.line, name.text)
}

// A browser ends a line at these before it reads a token.
// https://www.w3.org/TR/css-syntax-3/#input-preprocessing
var cssNewlines = strings.NewReplacer("\r\n", "\n", "\r", "\n", "\f", "\n", "\x00", "\uFFFD")

func cssTokens(css string) ([]cssToken, error) {
	var out []cssToken
	line := 1
	r := []rune(cssNewlines.Replace(css))
	n := len(r)
	at := func(i int) rune {
		if i < n {
			return r[i]
		}
		return 0
	}
	isName := func(c rune) bool {
		return c == '-' || c == '_' || c >= 0x80 || c >= 'a' && c <= 'z' || c >= 'A' && c <= 'Z' || c >= '0' && c <= '9'
	}
	escape := func(i int) (rune, int) {
		j := i + 1
		hex := 0
		for hex < 6 && j < n && strings.ContainsRune("0123456789abcdefABCDEF", r[j]) {
			j++
			hex++
		}
		if hex == 0 {
			if j >= n {
				return utf8.RuneError, j
			}
			return r[j], j + 1
		}
		v, _ := strconv.ParseUint(string(r[i+1:j]), 16, 32)
		if j < n && (r[j] == ' ' || r[j] == '\t' || r[j] == '\n') {
			j++
		}
		if v == 0 || v > utf8.MaxRune {
			return utf8.RuneError, j
		}
		return rune(v), j
	}
	name := func(i int) (string, int) {
		var b strings.Builder
		for i < n {
			if r[i] == '\\' && at(i+1) != '\n' {
				c, j := escape(i)
				b.WriteRune(c)
				i = j
				continue
			}
			if !isName(r[i]) {
				break
			}
			b.WriteRune(r[i])
			i++
		}
		return b.String(), i
	}
	for i := 0; i < n; {
		c := r[i]
		switch {
		case c == '\n':
			line++
			i++
		case c == ' ' || c == '\t' || c == '\r' || c == '\f':
			i++
		case c == '/' && at(i+1) == '*':
			j := i + 2
			for j < n && (r[j] != '*' || at(j+1) != '/') {
				if r[j] == '\n' {
					line++
				}
				j++
			}
			if j >= n {
				return nil, fmt.Errorf("line %d: a comment that does not end", line)
			}
			i = j + 2
		case c == '"' || c == '\'':
			var b strings.Builder
			j := i + 1
			for ; j < n && r[j] != c; j++ {
				if r[j] == '\n' {
					return nil, fmt.Errorf("line %d: a string that does not end", line)
				}
				if r[j] == '\\' {
					e, k := escape(j)
					b.WriteRune(e)
					j = k - 1
					continue
				}
				b.WriteRune(r[j])
			}
			if j >= n {
				return nil, fmt.Errorf("line %d: a string that does not end", line)
			}
			out = append(out, cssToken{"string", b.String(), line})
			i = j + 1
		case c == '@':
			s, j := name(i + 1)
			out = append(out, cssToken{"at", s, line})
			i = j
		case isName(c) || c == '\\' && at(i+1) != '\n':
			s, j := name(i)
			if at(j) == '(' {
				kind := "function"
				if strings.EqualFold(s, "url") {
					kind = "url"
				}
				out = append(out, cssToken{kind, s, line})
				i = j + 1
				continue
			}
			out = append(out, cssToken{"ident", s, line})
			i = j
		default:
			out = append(out, cssToken{string(c), string(c), line})
			i++
		}
	}
	return out, nil
}

var themeVarAsURL = regexp.MustCompile(`(?i)(url|image-set|image|src)\([^)]*var\(|content\s*:[^;]*var\(`)

// ThemeVarsAsURL names the lines of an app stylesheet that read a theme
// variable where a browser fetches or prints it, which would make a string a
// theme sets dangerous.
func ThemeVarsAsURL(css string) []int {
	var lines []int
	for i, l := range strings.Split(css, "\n") {
		if themeVarAsURL.MatchString(l) {
			lines = append(lines, i+1)
		}
	}
	return lines
}

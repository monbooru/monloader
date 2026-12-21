// Package registry reads the files of monbooru/registry with one set of
// rules for the checker that guards the repository and for monloader's
// reader, so the two refuse the same things.
package registry

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"net/url"
	"regexp"
	"slices"
	"strings"
	"unicode/utf8"

	"github.com/monbooru/monloader/internal/shared/contract"
	"github.com/monbooru/monloader/internal/shared/webui"
)

const Format = 1

// PluginFormat is the file of a contract 2 plugin; a contract 1 plugin's
// stays format 1.
const PluginFormat = 2

const (
	KindSites   = "sites"
	KindRules   = "rules"
	KindThemes  = "themes"
	KindTaggers = "taggers"
	KindPlugins = "plugins"
	KindApps    = "apps"
)

var Kinds = []string{KindSites, KindRules, KindThemes, KindTaggers, KindPlugins, KindApps}

const (
	maxJSON        = 256 << 10
	maxImage       = 128 << 10
	maxThemeFolder = 512 << 10
	maxRules       = 5000
	maxDescription = 120
	maxBy          = 60
	maxLabel       = 200
)

// A Problem is one refusal: its code names the rule of the specification
// that refused, so a test can hold one fixture per rule.
type Problem struct {
	Path  string
	Line  int
	Code  string
	Msg   string
	Newer bool
}

func (p Problem) Error() string {
	if p.Line > 0 {
		return fmt.Sprintf("%s:%d: %s", p.Path, p.Line, p.Msg)
	}
	return p.Path + ": " + p.Msg
}

const (
	CodeName          = "name"
	CodeNameFolded    = "name-folded"
	CodeNameDevice    = "name-device"
	CodeNameReserved  = "name-reserved"
	CodeJSON          = "json"
	CodeUnknownField  = "unknown-field"
	CodeFormat        = "format"
	CodeDescription   = "description"
	CodeBy            = "by"
	CodeAddress       = "address"
	CodeWrittenForm   = "written-form"
	CodeSize          = "size"
	CodeStray         = "stray"
	CodeSiteProfile   = "site-profile"
	CodeSiteKind      = "site-kind"
	CodeSiteExample   = "site-example"
	CodeSiteOptions   = "site-options"
	CodeSiteEval      = "site-keywords-eval"
	CodeSiteHost      = "site-host"
	CodeSiteSecret    = "site-secret"
	CodeRuleShape     = "rule-shape"
	CodeRuleSite      = "rule-site"
	CodeRuleTag       = "rule-tag"
	CodeRuleStar      = "rule-star"
	CodeRuleRating    = "rule-rating"
	CodeRuleCategory  = "rule-category"
	CodeRuleSkip      = "rule-skip"
	CodeRuleSame      = "rule-same"
	CodeRuleOrder     = "rule-order"
	CodeRuleCount     = "rule-count"
	CodeRuleBase      = "rule-base"
	CodeRuleTagger    = "rule-tagger"
	CodeThemeFile     = "theme-file"
	CodeThemeLicense  = "theme-license"
	CodeThemeCSS      = "theme-css"
	CodeThemeImage    = "theme-image"
	CodeThemeLink     = "theme-link"
	CodeTaggerURL     = "tagger-url"
	CodeTaggerFile    = "tagger-file"
	CodeTaggerFiles   = "tagger-files"
	CodeModelKind     = "model-kind"
	CodePluginLang    = "plugin-language"
	CodePluginSource  = "plugin-source"
	CodePluginCommit  = "plugin-commit"
	CodePluginAsset   = "plugin-asset"
	CodePluginVersion = "plugin-monbooru"
	CodePluginAsks    = "plugin-asks"
	CodePluginAdds    = "plugin-adds"
	CodePluginModels  = "plugin-models"
	CodeAppField      = "app-field"
	CodeIndexDefault  = "index-default"
	CodeIndexPick     = "index-pick"
	CodeIndexWithdraw = "index-withdrawn"
	CodeIndexStats    = "index-stats"
	CodeIndexNotice   = "index-notice"
	CodeOneKind       = "pr-one-kind"
	CodeOneFile       = "pr-one-file"
	CodeMaintainers   = "pr-maintainer-path"
	CodeSetBy         = "pr-set-by"
	CodeAssetsBy      = "pr-plugin-assets"
)

// Codes lists every refusal, so the tests can require one fixture each.
var Codes = []string{
	CodeName, CodeNameFolded, CodeNameDevice, CodeNameReserved, CodeJSON, CodeUnknownField, CodeFormat,
	CodeDescription, CodeBy, CodeAddress, CodeWrittenForm, CodeSize, CodeStray,
	CodeSiteProfile, CodeSiteKind, CodeSiteExample, CodeSiteOptions, CodeSiteEval, CodeSiteHost, CodeSiteSecret,
	CodeRuleShape, CodeRuleSite, CodeRuleTag, CodeRuleStar, CodeRuleRating, CodeRuleCategory, CodeRuleSkip,
	CodeRuleSame, CodeRuleOrder, CodeRuleCount, CodeRuleBase, CodeRuleTagger,
	CodeThemeFile, CodeThemeLicense, CodeThemeCSS, CodeThemeImage, CodeThemeLink,
	CodeTaggerURL, CodeTaggerFile, CodeTaggerFiles, CodeModelKind,
	CodePluginLang, CodePluginSource, CodePluginCommit, CodePluginAsset, CodePluginVersion, CodePluginAsks, CodePluginAdds, CodePluginModels,
	CodeAppField,
	CodeIndexDefault, CodeIndexPick, CodeIndexWithdraw, CodeIndexStats, CodeIndexNotice,
	CodeOneKind, CodeOneFile, CodeMaintainers, CodeSetBy, CodeAssetsBy,
}

var (
	nameLong  = regexp.MustCompile(`^[a-z0-9][a-z0-9._-]{0,39}$`)
	nameShort = regexp.MustCompile(`^[a-z0-9][a-z0-9_-]{0,31}$`)
	devices   = regexp.MustCompile(`^(con|nul|aux|prn|com[1-9]|lpt[1-9])$`)
	reserved  = map[string][]string{
		KindSites: {"ptr", "iqdb", "saucenao"},
	}
)

// ValidName is the pattern a receiver checks before it builds a path from a
// name: taggers and plugins are folders monworker and monbooru accept.
func ValidName(kind, name string) bool {
	if strings.HasSuffix(name, ".") {
		return false
	}
	switch kind {
	case KindPlugins:
		return contract.ValidPluginName(name)
	case KindThemes:
		return webui.ValidThemeName(name)
	case KindTaggers:
		return nameShort.MatchString(name)
	}
	return nameLong.MatchString(name)
}

func NameProblem(kind, name string) string {
	_, msg := checkName(kind, name)
	return msg
}

func checkName(kind, name string) (code, msg string) {
	switch {
	case !ValidName(kind, name):
		if kind == KindTaggers || kind == KindPlugins {
			return CodeName, fmt.Sprintf("%q is not a name: lower-case letters, digits and _ -, starting with a letter or a digit, 32 at most", name)
		}
		return CodeName, fmt.Sprintf("%q is not a name: lower-case letters, digits and . _ -, starting with a letter or a digit, not ending in a dot, 40 at most", name)
	case devices.MatchString(strings.SplitN(name, ".", 2)[0]):
		return CodeNameDevice, fmt.Sprintf("%q is a Windows device name", name)
	case slices.Contains(reserved[kind], name), kind == KindPlugins && contract.ReservedPluginName(name):
		return CodeNameReserved, fmt.Sprintf("%q is reserved", name)
	}
	return "", ""
}

// Folded is a name with its separators removed: two names of a kind that
// fold the same would read as one to a person.
func Folded(name string) string {
	return strings.NewReplacer(".", "", "_", "", "-", "").Replace(name)
}

type checker struct {
	path     string
	data     []byte
	reader   bool
	problems []Problem
	// what names the part of the file that starts at from, for a part read
	// on its own.
	what string
	from int
}

func (c *checker) add(code, format string, args ...any) {
	c.addAt("", code, format, args...)
}

// addAt names the line of the first occurrence of text in the file, or in
// the part read.
func (c *checker) addAt(text, code, format string, args ...any) {
	line := 1
	if i := bytes.Index(c.data[c.from:], []byte(text)); i >= 0 {
		line += bytes.Count(c.data[:c.from+i], []byte("\n"))
	}
	c.problems = append(c.problems, Problem{Path: c.path, Line: line, Code: code, Msg: c.what + fmt.Sprintf(format, args...)})
}

// decode reads strictly for the checker; a reader ignores a field it does
// not know, so a field added later does not break an older app.
func (c *checker) decode(v any) bool {
	if len(c.data) > maxJSON {
		c.add(CodeSize, "%d KiB: a file holds 256 KiB at most", len(c.data)>>10)
		return false
	}
	if !utf8.Valid(c.data) {
		c.add(CodeJSON, "not UTF-8")
		return false
	}
	d := json.NewDecoder(bytes.NewReader(c.data))
	if !c.reader {
		d.DisallowUnknownFields()
	}
	if err := d.Decode(v); err != nil {
		var se *json.SyntaxError
		if strings.HasPrefix(err.Error(), "json: unknown field ") {
			field := strings.Trim(strings.TrimPrefix(err.Error(), "json: unknown field "), `"`)
			c.addAt(`"`+field+`"`, CodeUnknownField, "%q is not a field of this kind of file", field)
			return false
		}
		if errors.As(err, &se) {
			c.problems = append(c.problems, Problem{Path: c.path, Line: 1 + bytes.Count(c.data[:min(int(se.Offset), len(c.data))], []byte("\n")), Code: CodeJSON, Msg: "not JSON: " + err.Error()})
			return false
		}
		c.add(CodeJSON, "not this kind of file: %v", err)
		return false
	}
	return true
}

// format is what every file starts with. A newer one is not read: the file
// is listed as needing a newer monloader.
func (c *checker) format(n int) bool { return c.formats(n, Format) }

func (c *checker) formats(n, newest int) bool {
	switch {
	case n > newest:
		c.problems = append(c.problems, Problem{Path: c.path, Line: 1, Code: CodeFormat, Msg: fmt.Sprintf("format %d needs a newer monloader", n), Newer: true})
		return false
	case n < 1:
		reads := "format 1"
		if newest > 1 {
			reads = fmt.Sprintf("formats 1 to %d", newest)
		}
		c.add(CodeFormat, "format %d: this version reads %s", n, reads)
		return false
	}
	return true
}

func (c *checker) describe(description string) {
	if description == "" || strings.ContainsAny(description, "\r\n") || utf8.RuneCountInString(description) > maxDescription {
		c.addAt(`"description"`, CodeDescription, "the description is one line of 1 to %d characters", maxDescription)
	}
}

func (c *checker) common(description, by string) {
	c.describe(description)
	if by == "" || strings.ContainsAny(by, "\r\n") || utf8.RuneCountInString(by) > maxBy {
		c.addAt(`"by"`, CodeBy, "\"by\" is a name of 1 to %d characters", maxBy)
	}
}

// address passes an https address with no user or password in it.
func (c *checker) address(field, raw string) (*url.URL, bool) {
	u, err := url.Parse(raw)
	if err != nil || u.Scheme != "https" || u.Host == "" || u.User != nil {
		c.addAt(raw, CodeAddress, "%s %q: an address is https, with no user or password in it", field, raw)
		return nil, false
	}
	return u, true
}

// written compares the file with the form its kind is written in, so a pull
// request's diff shows only what it changes.
func (c *checker) written(want []byte) {
	if c.reader || bytes.Equal(c.data, want) {
		return
	}
	line := 1
	for i := 0; i < len(c.data) && i < len(want); i++ {
		if c.data[i] != want[i] {
			break
		}
		if c.data[i] == '\n' {
			line++
		}
	}
	c.problems = append(c.problems, Problem{Path: c.path, Line: line, Code: CodeWrittenForm, Msg: "not in the written form: UTF-8, LF, two-space indent, the fields in their order (registry-check -fix writes it)"})
}

// WrittenFile is the written form of a theme.json, a model.json or an
// app's file.
func WrittenFile(v any) []byte { return indent(v) }

// indent is the written form of a JSON file: two-space indent and a final
// LF, without HTML escaping.
func indent(v any) []byte {
	var b bytes.Buffer
	e := json.NewEncoder(&b)
	e.SetEscapeHTML(false)
	e.SetIndent("", "  ")
	_ = e.Encode(v)
	return b.Bytes()
}

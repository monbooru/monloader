package registry

import (
	"bytes"
	"cmp"
	"encoding/json"
	"fmt"
	"net/url"
	"path"
	"reflect"
	"regexp"
	"slices"
	"strings"
	"unicode"
	"unicode/utf8"

	"github.com/monbooru/monloader/internal/mapping"
	"github.com/monbooru/monloader/internal/shared/contract"
	"github.com/monbooru/monloader/internal/shared/plugin"
	"github.com/monbooru/monloader/internal/shared/webui"
	"github.com/monbooru/monloader/internal/shared/worker"
)

// Options carry what a file is checked against beyond itself.
type Options struct {
	// Reader ignores unknown fields and the written form, as an app does.
	Reader bool
	// Own is the reading monloader's shipped profiles: a site may ask for
	// keywords-eval only where its own profile of that name does.
	Own map[string]mapping.Profile
	// Sites are the names a rule's site may take, beside ptr.
	Sites map[string]bool
	// Taggers are the names a rule's tagger may take.
	Taggers map[string]bool
	// Home is the registry's web address, under which a plugin's
	// assets are released.
	Home string
}

const DefaultHome = "https://github.com/monbooru/registry"

type Site struct {
	Format            int               `json:"format"`
	Description       string            `json:"description"`
	Family            string            `json:"family"`
	Kind              string            `json:"kind"`
	PostURL           string            `json:"post_url_template"`
	MD5Search         string            `json:"md5_search_template"`
	OlderTag          string            `json:"older_tag"`
	Auth              string            `json:"auth"`
	Example           string            `json:"example"`
	Hosts             []string          `json:"hosts"`
	CategoryOverrides map[string]string `json:"category_overrides"`
	RatingOverrides   map[string]string `json:"rating_overrides"`
	DefaultRating     string            `json:"default_rating"`
	NeedsTags         bool              `json:"needs_tags"`
	HasNotes          bool              `json:"has_notes"`
	Options           map[string]any    `json:"options"`
}

// Profile is the site as monloader's mapper reads a profile: a registry
// file never carries tag rules.
func (s Site) Profile() mapping.Profile {
	if len(s.Hosts) == 0 {
		s.Hosts = nil
	}
	if len(s.CategoryOverrides) == 0 {
		s.CategoryOverrides = nil
	}
	if len(s.RatingOverrides) == 0 {
		s.RatingOverrides = nil
	}
	if len(s.Options) == 0 {
		s.Options = nil
	}
	return mapping.Profile{
		Family: s.Family, Kind: s.Kind, PostURL: s.PostURL, MD5Search: s.MD5Search, OlderTag: s.OlderTag,
		Auth: s.Auth, Example: s.Example, Hosts: s.Hosts, CategoryOverrides: s.CategoryOverrides,
		RatingOverrides: s.RatingOverrides, DefaultRating: s.DefaultRating, NeedsTags: s.NeedsTags,
		HasNotes: s.HasNotes, Options: s.Options,
	}
}

// SiteFromProfile is the written form of a shipped profile moved to the registry.
func SiteFromProfile(p mapping.Profile, description string) Site {
	return Site{
		Format: Format, Description: description, Family: p.Family, Kind: p.Kind, PostURL: p.PostURL,
		MD5Search: p.MD5Search, OlderTag: p.OlderTag, Auth: p.Auth, Example: p.Example, Hosts: p.Hosts,
		CategoryOverrides: p.CategoryOverrides, RatingOverrides: p.RatingOverrides, DefaultRating: p.DefaultRating,
		NeedsTags: p.NeedsTags, HasNotes: p.HasNotes, Options: p.Options,
	}
}

// WrittenSite fills the empty lists and maps, which the written form shows.
func WrittenSite(s Site) []byte {
	if s.Hosts == nil {
		s.Hosts = []string{}
	}
	if s.CategoryOverrides == nil {
		s.CategoryOverrides = map[string]string{}
	}
	if s.RatingOverrides == nil {
		s.RatingOverrides = map[string]string{}
	}
	if s.Options == nil {
		s.Options = map[string]any{}
	}
	return indent(s)
}

var secretParams = []string{"api_key", "login", "password", "pass_hash", "token", "user_id"}

func ParseSite(name string, data []byte, o Options) (Site, []Problem) {
	c := &checker{path: KindSites + "/" + name + ".json", data: data, reader: o.Reader}
	var s Site
	if code, msg := checkName(KindSites, name); code != "" {
		c.add(code, "%s", msg)
	}
	if !c.decode(&s) || !c.format(s.Format) {
		return s, c.problems
	}
	c.describe(s.Description)
	c.written(WrittenSite(s))
	if !slices.Contains(mapping.ProfileKinds, s.Kind) {
		c.addAt(`"kind"`, CodeSiteKind, "kind %q: booru, manga or other", s.Kind)
	}
	if err := mapping.ValidateProfile(s.Profile()); err != nil && slices.Contains(mapping.ProfileKinds, s.Kind) {
		c.add(CodeSiteProfile, "%v", err)
	}
	if s.Example == "" {
		c.addAt(`"example"`, CodeSiteExample, "a site has an example post")
		return s, c.problems
	}
	ex, ok := c.address("example", s.Example)
	if !ok {
		return s, c.problems
	}
	allowed := append([]string{ex.Hostname()}, s.Hosts...)
	for field, raw := range map[string]string{"post_url_template": s.PostURL, "md5_search_template": s.MD5Search, "example": s.Example} {
		if raw == "" {
			continue
		}
		u, ok := c.address(field, raw)
		if !ok {
			continue
		}
		if !slices.ContainsFunc(allowed, func(h string) bool { return onHost(u.Hostname(), h) }) {
			c.addAt(raw, CodeSiteHost, "%s is on %s: an address is on the example's host, one of hosts, or a subdomain of either", field, u.Hostname())
		}
		for key, values := range u.Query() {
			if slices.Contains(secretParams, strings.ToLower(key)) && slices.ContainsFunc(values, func(v string) bool { return v != "" }) {
				c.addAt(raw, CodeSiteSecret, "%s carries a value for %s: a shared profile holds no secret", field, key)
			}
		}
	}
	c.siteOptions(name, s.Options, o)
	return s, c.problems
}

func onHost(host, allowed string) bool {
	return host == allowed || strings.HasSuffix(host, "."+allowed)
}

func (c *checker) siteOptions(name string, options map[string]any, o Options) {
	for key, v := range options {
		switch key {
		case "metadata":
			list, ok := v.([]any)
			if ok {
				for _, item := range list {
					if _, isString := item.(string); !isString {
						ok = false
					}
				}
			}
			if !ok {
				c.addAt(`"metadata"`, CodeSiteOptions, "options.metadata is a list of strings")
			}
		case "keywords":
			m, ok := v.(map[string]any)
			for k, val := range m {
				if _, isString := val.(string); !isString || (k != "post_url" && k != "source") {
					ok = false
				}
			}
			if !ok {
				c.addAt(`"keywords"`, CodeSiteOptions, "options.keywords sets post_url or source to a string")
			}
		case "keywords-eval":
			own, shipped := o.Own[name]
			if !shipped || !reflect.DeepEqual(own.Options["keywords-eval"], v) || !reflect.DeepEqual(own.Options["keywords"], options["keywords"]) {
				c.addAt(`"keywords-eval"`, CodeSiteEval, "keywords-eval makes gallery-dl run the keywords as code: only a site whose shipped profile has the same may")
			}
		default:
			c.addAt(`"`+key+`"`, CodeSiteOptions, "options.%s: a site's options are metadata and keywords", key)
		}
	}
}

type Rule struct {
	Tagger   string `json:"tagger,omitempty"`
	Label    string `json:"label,omitempty"`
	Tag      string `json:"tag,omitempty"`
	Category string `json:"category,omitempty"`
	Rename   string `json:"rename,omitempty"`
	Drop     bool   `json:"drop,omitempty"`
	Skip     string `json:"skip,omitempty"`
	Site     string `json:"site,omitempty"`
}

type RuleSet struct {
	Format      int    `json:"format"`
	Description string `json:"description"`
	By          string `json:"by"`
	Base        string `json:"base"`
	Rules       []Rule `json:"rules"`
}

func (r Rule) kindOrder() int {
	switch {
	case r.Tagger != "":
		return 3
	case r.Tag != "":
		return 0
	case r.Category != "":
		return 1
	}
	return 2
}

func (r Rule) text() string {
	if r.Tagger != "" {
		return r.Tagger + " " + r.Label
	}
	return r.Tag + r.Category + r.Skip
}

func compareRules(a, b Rule) int {
	if a.Site != b.Site {
		return strings.Compare(a.Site, b.Site)
	}
	if a.kindOrder() != b.kindOrder() {
		return a.kindOrder() - b.kindOrder()
	}
	return strings.Compare(a.text(), b.text())
}

// SortRules puts rules in their written order: by site, all sites first,
// then tag rules, category drops, skips and tagger rules, then by their
// text.
func SortRules(rules []Rule) { slices.SortStableFunc(rules, compareRules) }

// WrittenRuleSet writes one rule per line.
func WrittenRuleSet(s RuleSet) []byte {
	var b bytes.Buffer
	head := indent(struct {
		Format      int    `json:"format"`
		Description string `json:"description"`
		By          string `json:"by"`
		Base        string `json:"base"`
	}{s.Format, s.Description, s.By, s.Base})
	b.Write(bytes.TrimSuffix(head, []byte("\n}\n")))
	if len(s.Rules) == 0 {
		b.WriteString(",\n  \"rules\": []\n}\n")
		return b.Bytes()
	}
	b.WriteString(",\n  \"rules\": [\n")
	for i, r := range s.Rules {
		var parts []string
		add := func(k string, v any) {
			kb, _ := json.Marshal(k)
			vb := indent(v)
			parts = append(parts, string(kb)+": "+strings.TrimSuffix(string(vb), "\n"))
		}
		if r.Tagger != "" {
			add("tagger", r.Tagger)
			add("label", r.Label)
		}
		if r.Tag != "" {
			add("tag", r.Tag)
		}
		if r.Category != "" {
			add("category", r.Category)
		}
		if r.Rename != "" {
			add("rename", r.Rename)
		}
		if r.Drop {
			add("drop", true)
		}
		if r.Skip != "" {
			add("skip", r.Skip)
		}
		if r.Site != "" {
			add("site", r.Site)
		}
		b.WriteString("    {" + strings.Join(parts, ", ") + "}")
		if i < len(s.Rules)-1 {
			b.WriteString(",")
		}
		b.WriteString("\n")
	}
	b.WriteString("  ]\n}\n")
	return b.Bytes()
}

var categoryPrefix = regexp.MustCompile(`^-?([a-z0-9_]+):`)

func builtinCategory(name string) bool { return slices.Contains(mapping.TagCategories, name) }

// categoryOf names a prefix that reads as a category: in a set only the
// built-in ones are allowed, so a set means the same on every instance.
func categoryOf(text string) string {
	m := categoryPrefix.FindStringSubmatch(text)
	if m == nil || m[1] == "rating" {
		return ""
	}
	return m[1]
}

func ParseRuleSet(name string, data []byte, o Options) (RuleSet, []Problem) {
	c := &checker{path: KindRules + "/" + name + ".json", data: data, reader: o.Reader}
	var s RuleSet
	if code, msg := checkName(KindRules, name); code != "" {
		c.add(code, "%s", msg)
	}
	if !c.decode(&s) || !c.format(s.Format) {
		return s, c.problems
	}
	c.common(s.Description, s.By)
	c.written(WrittenRuleSet(s))
	if s.Base != "" && !ValidName(KindRules, s.Base) {
		c.addAt(`"base"`, CodeRuleBase, "base %q is not a set's name", s.Base)
	}
	if len(s.Rules) > maxRules {
		c.add(CodeRuleCount, "%d rules: a set holds %d at most", len(s.Rules), maxRules)
	}
	seen := map[string]bool{}
	for i, r := range s.Rules {
		c.rule(r, o)
		key := r.Site + "\x1f" + fmt.Sprint(r.kindOrder()) + "\x1f" + r.text()
		if seen[key] {
			c.addAt(ruleText(r), CodeRuleSame, "a rule for %s is already in the set", r.text())
		}
		seen[key] = true
		if i > 0 && compareRules(s.Rules[i-1], r) > 0 && !c.reader {
			c.addAt(ruleText(r), CodeRuleOrder, "the rules are sorted by site, then tag, category, skip and tagger rules, then by their text")
		}
	}
	return s, c.problems
}

func ruleText(r Rule) string {
	b, _ := json.Marshal(r.text())
	return string(b)
}

func RuleProblem(r Rule, o Options) string {
	c := &checker{}
	c.rule(r, o)
	if len(c.problems) == 0 {
		return ""
	}
	return c.problems[0].Msg
}

func (c *checker) rule(r Rule, o Options) {
	at := ruleText(r)
	if r.Tagger != "" || r.Label != "" {
		c.taggerRule(r, o)
		return
	}
	shapes := 0
	if r.Tag != "" && r.Rename != "" && !r.Drop {
		shapes++
	}
	if r.Tag != "" && r.Drop && r.Rename == "" {
		shapes++
	}
	if r.Category != "" && r.Drop && r.Tag == "" && r.Rename == "" {
		shapes++
	}
	if r.Skip != "" && r.Tag == "" && r.Category == "" && r.Rename == "" && !r.Drop {
		shapes++
	}
	if shapes != 1 || (r.Skip != "" && (r.Tag != "" || r.Category != "")) || (r.Tag != "" && r.Category != "") {
		c.addAt(at, CodeRuleShape, "a rule is one of: tag and rename, tag and drop, category and drop, skip")
		return
	}
	switch {
	case r.Site == "" || (o.Sites[r.Site] && r.Site != "ptr"):
	case r.Site == "ptr" && r.Skip == "":
	default:
		c.addAt(at, CodeRuleSite, "site %q: a site of sites/, or ptr for a rule that is not a skip", r.Site)
	}
	switch {
	case r.Tag != "":
		to := r.Rename
		if err := mapping.CheckTagRules(map[string]string{r.Tag: to}); err != nil {
			c.addAt(at, CodeRuleTag, "%v", err)
			return
		}
		for _, t := range []string{r.Tag, r.Rename} {
			name := strings.TrimPrefix(t, categoryPrefix.FindString(t))
			if strings.Contains(name, "*") && len([]rune(strings.ReplaceAll(name, "*", ""))) < 3 {
				c.addAt(at, CodeRuleStar, "%q: in a set a * needs three other characters of the name beside it", t)
			}
			if strings.HasPrefix(t, "rating:") {
				c.addAt(at, CodeRuleRating, "%q: a set's rule never touches a rating", t)
			}
			if cat := categoryOf(t); cat != "" && !builtinCategory(cat) {
				c.addAt(at, CodeRuleCategory, "%q: a set names only the nine built-in categories", t)
			}
		}
	case r.Category != "":
		if !builtinCategory(r.Category) {
			c.addAt(at, CodeRuleCategory, "category %q: a set names only the nine built-in categories", r.Category)
		}
	default:
		if strings.HasPrefix(strings.TrimSpace(r.Skip), "#") {
			c.addAt(at, CodeRuleSkip, "a skip is a blacklist line, not a comment")
			return
		}
		if problem := mapping.SkipLineProblem(r.Skip); problem != "" {
			c.addAt(at, CodeRuleSkip, "%s", problem)
			return
		}
		for _, tok := range strings.Fields(r.Skip) {
			if cat := categoryOf(tok); cat != "" && !builtinCategory(cat) {
				c.addAt(at, CodeRuleCategory, "%q: a set names only the nine built-in categories", tok)
			}
		}
	}
}

// taggerRule checks a rule for an auto-tagger's label: a category, a
// category and a new name, or a drop, as monbooru's label rules take them.
func (c *checker) taggerRule(r Rule, o Options) {
	at := ruleText(r)
	move := r.Category != "" && !r.Drop
	drop := r.Drop && r.Category == "" && r.Rename == ""
	if r.Tagger == "" || r.Label == "" || r.Tag != "" || r.Skip != "" || r.Site != "" || move == drop {
		c.addAt(at, CodeRuleShape, "a tagger's rule is a label with a category, a category and a rename, or a drop")
		return
	}
	if !ValidName(KindTaggers, r.Tagger) || (o.Taggers != nil && !o.Taggers[r.Tagger]) {
		c.addAt(at, CodeRuleTagger, "tagger %q: a folder of taggers/", r.Tagger)
	}
	if strings.ContainsAny(r.Label, "\r\n") || utf8.RuneCountInString(r.Label) > maxLabel {
		c.addAt(at, CodeRuleTagger, "label %q: one line of at most %d characters", r.Label, maxLabel)
	}
	if contract.RatingRank(r.Label) >= 0 {
		c.addAt(at, CodeRuleRating, "label %q: a set's rule never touches a rating", r.Label)
	}
	if r.Category != "" && !builtinCategory(r.Category) {
		c.addAt(at, CodeRuleCategory, "category %q: a set names only the nine built-in categories", r.Category)
	}
	if r.Rename != "" {
		if err := mapping.CheckTagRules(map[string]string{"label": r.Rename}); err != nil || strings.Contains(r.Rename, "*") || categoryOf(r.Rename) != "" {
			c.addAt(at, CodeRuleTag, "rename %q: a tag name, its category given apart", r.Rename)
		}
	}
}

var pngMagic = []byte("\x89PNG\r\n\x1a\n")

type Theme struct {
	Format      int    `json:"format"`
	Description string `json:"description"`
	By          string `json:"by"`
	Source      string `json:"source,omitempty"`
	// Link is a folder with no theme.css: listed with its source, never installed.
	Link bool              `json:"-"`
	CSS  string            `json:"-"`
	Rest map[string][]byte `json:"-"`
}

// ParseTheme reads a theme folder, given as its files by name.
func ParseTheme(name string, files map[string][]byte, o Options) (Theme, []Problem) {
	dir := KindThemes + "/" + name + "/"
	c := &checker{path: dir + "theme.json", data: files["theme.json"], reader: o.Reader}
	var t Theme
	if code, msg := checkName(KindThemes, name); code != "" {
		c.add(code, "%s", msg)
	}
	if files["theme.json"] == nil {
		c.add(CodeThemeFile, "a theme folder has a theme.json")
		return t, c.problems
	}
	if !c.decode(&t) || !c.format(t.Format) {
		return t, c.problems
	}
	c.common(t.Description, t.By)
	c.written(indent(t))
	if t.Source != "" {
		c.address("source", t.Source)
	}
	total := 0
	t.Rest = map[string][]byte{}
	for f, data := range files {
		total += len(data)
		fc := &checker{path: dir + f, data: data}
		switch {
		case f == "theme.json":
		case f == "theme.css":
			t.CSS = string(data)
			if err := webui.CheckTheme(t.CSS); err != nil {
				fc.add(CodeThemeCSS, "%v", err)
			}
		case f == "LICENSE":
			t.Rest[f] = data
		case slices.Contains(webui.ThemeFiles(), f):
			if !bytes.HasPrefix(data, pngMagic) {
				fc.add(CodeThemeImage, "not a PNG")
			} else if len(data) > maxImage {
				fc.add(CodeThemeImage, "%d KiB: an image holds 128 KiB at most", len(data)>>10)
			}
			t.Rest[f] = data
		default:
			fc.add(CodeThemeFile, "a theme folder holds theme.json, theme.css, LICENSE and its images, nothing else")
		}
		c.problems = append(c.problems, fc.problems...)
	}
	if total > maxThemeFolder {
		c.add(CodeSize, "%d KiB: a theme folder holds 512 KiB at most", total>>10)
	}
	switch {
	case files["theme.css"] == nil:
		t.Link = true
		if t.Source == "" || len(files) > 1 {
			c.add(CodeThemeLink, "a folder with no theme.css is a link: theme.json with a source, and nothing else")
		}
	case files["LICENSE"] == nil:
		c.add(CodeThemeLicense, "a theme.css has its LICENSE beside it")
	}
	return t, c.problems
}

type Tagger struct {
	worker.ModelFile
	// Extra holds the tagger's other files, read as JSON only.
	Extra map[string][]byte `json:"-"`
}

var (
	hfURL   = regexp.MustCompile(`^https://huggingface\.co/[A-Za-z0-9._-]+/[A-Za-z0-9._-]+/resolve/[0-9a-f]{40}/[A-Za-z0-9._/-]+$`)
	hex64   = regexp.MustCompile(`^[0-9a-f]{64}$`)
	hex40   = regexp.MustCompile(`^[0-9a-f]{40}$`)
	version = regexp.MustCompile(`^v[0-9]+\.[0-9]+\.[0-9]+$`)
	fileRE  = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9._-]{0,99}$`)
	// A plugin's path reaches the release workflow's shell and its outputs.
	pathRE = regexp.MustCompile(`^[A-Za-z0-9._-]+(/[A-Za-z0-9._-]+)*$`)
)

var taggerExtra = []string{"dispatch_default.json", "profile_default.json"}

func ParseTagger(name string, files map[string][]byte, o Options) (Tagger, []Problem) {
	dir := KindTaggers + "/" + name + "/"
	c := &checker{path: dir + "model.json", data: files["model.json"], reader: o.Reader}
	var t Tagger
	if code, msg := checkName(KindTaggers, name); code != "" {
		c.add(code, "%s", msg)
	}
	if files["model.json"] == nil {
		c.add(CodeTaggerFile, "a tagger folder has a model.json")
		return t, c.problems
	}
	if !c.decode(&t) || !c.format(t.Version) {
		return t, c.problems
	}
	c.common(t.Description, t.By)
	c.written(indent(t))
	if t.Kind != "" || t.Scale != 0 {
		c.addAt(`"kind"`, CodeModelKind, "a tagger's model.json has no kind and no scale")
	}
	c.modelFiles("a tagger", t.Files)
	t.Extra = map[string][]byte{}
	for f, data := range files {
		switch {
		case f == "model.json":
		case slices.Contains(taggerExtra, f):
			fc := &checker{path: dir + f, data: data, reader: true}
			var v any
			if fc.decode(&v) {
				t.Extra[f] = data
			}
			c.problems = append(c.problems, fc.problems...)
		default:
			c.problems = append(c.problems, Problem{Path: dir + f, Line: 1, Code: CodeTaggerFile, Msg: "a tagger folder holds model.json, dispatch_default.json and profile_default.json"})
		}
	}
	return t, c.problems
}

func (c *checker) modelFiles(what string, files []worker.CatalogFile) {
	if len(files) == 0 {
		c.add(CodeTaggerFiles, "%s lists its files", what)
	}
	names := map[string]bool{}
	for _, f := range files {
		if !hfFile(f.URL) {
			c.addAt(f.URL, CodeTaggerURL, "%q: a file is https://huggingface.co/OWNER/REPO/resolve/<40 hex revision>/PATH", f.URL)
		}
		if !fileRE.MatchString(f.Filename) || names[f.Filename] {
			c.addAt(f.Filename, CodeTaggerFiles, "filename %q: one plain file name, once", f.Filename)
		}
		names[f.Filename] = true
		if f.Size <= 0 || !hex64.MatchString(f.SHA256) {
			c.addAt(f.Filename, CodeTaggerFiles, "%s needs its size and sha256", cmp.Or(f.Filename, "a file"))
		}
	}
}

// labelExts are the endings a worker reads a label file or a profile by.
var labelExts = []string{".csv", ".txt", ".json"}

// declared checks the models a plugin declares, each by the rules of a
// tagger's files, and that its asks name them and no other.
func (c *checker) declared(p Plugin, asksRead bool) {
	var names []string
	named := true
	for _, m := range p.Models {
		mc := &checker{path: c.path, data: c.data, reader: c.reader, what: fmt.Sprintf("model %q: ", m.Name)}
		if at := regexp.MustCompile(`"name":\s*"` + regexp.QuoteMeta(m.Name) + `"`).FindIndex(c.data); at != nil {
			mc.from = at[0]
		}
		if code, msg := checkName(KindTaggers, m.Name); code != "" {
			mc.add(code, "%s", msg)
			named = false
		}
		if slices.Contains(names, m.Name) {
			mc.add(CodePluginModels, "a plugin declares a model once")
		}
		names = append(names, m.Name)
		mc.common(m.Description, m.By)
		if m.Kind != worker.KindUpscaler || m.Scale != 2 && m.Scale != 4 {
			mc.addAt(`"scale"`, CodeModelKind, "kind %q, scale %d: a plugin's model is of kind %q, its scale 2 or 4", m.Kind, m.Scale, worker.KindUpscaler)
		}
		mc.modelFiles("a model", m.Files)
		for _, f := range m.Files {
			if slices.Contains(labelExts, strings.ToLower(path.Ext(f.Filename))) {
				mc.addAt(f.Filename, CodeTaggerFiles, "%s: an upscaler has no label file and no profile", f.Filename)
			}
		}
		c.problems = append(c.problems, mc.problems...)
	}
	slices.Sort(names)
	if asked := sortedAsks(p.Needs).Models; asksRead && named && !slices.Equal(asked, slices.Compact(names)) {
		c.addAt(`"models"`, CodePluginModels, "asks names the models %q and models declares %q: they are the same names", asked, names)
	}
}

var Platforms = []string{"linux_amd64", "linux_arm64", "windows_amd64", "windows_arm64"}

var pluginScopes = []string{"read", "write", "delete"}

type Asset struct {
	URL    string `json:"url"`
	Size   int64  `json:"size"`
	SHA256 string `json:"sha256"`
}

type Plugin struct {
	Format      int              `json:"format"`
	Description string           `json:"description"`
	By          string           `json:"by"`
	Source      string           `json:"source"`
	Language    string           `json:"language"`
	Contract    int              `json:"contract"`
	Monbooru    string           `json:"monbooru"`
	Asks        []string         `json:"asks"`
	Adds        string           `json:"adds"`
	Repo        string           `json:"repo,omitempty"`
	Path        string           `json:"path,omitempty"`
	Commit      string           `json:"commit,omitempty"`
	Assets      map[string]Asset `json:"assets,omitempty"`
	// Needs and Labels are the asks and adds of a format 2 file, whose Asks
	// and Adds are empty, Models the ones it declares.
	Needs  plugin.Asks          `json:"-"`
	Labels []string             `json:"-"`
	Models []worker.PluginModel `json:"-"`
}

// pluginFile2 is the file of a contract 2 plugin: its asks are its
// manifest's, its adds the labels of its slots.
type pluginFile2 struct {
	Format      int                  `json:"format"`
	Description string               `json:"description"`
	By          string               `json:"by"`
	Source      string               `json:"source"`
	Language    string               `json:"language"`
	Contract    int                  `json:"contract"`
	Monbooru    string               `json:"monbooru"`
	Asks        plugin.Asks          `json:"asks"`
	Adds        []string             `json:"adds"`
	Models      []worker.PluginModel `json:"models,omitempty"`
	Repo        string               `json:"repo,omitempty"`
	Path        string               `json:"path,omitempty"`
	Commit      string               `json:"commit,omitempty"`
	Assets      map[string]Asset     `json:"assets,omitempty"`
}

func (f pluginFile2) plugin() Plugin {
	return Plugin{Format: f.Format, Description: f.Description, By: f.By, Source: f.Source, Language: f.Language,
		Contract: f.Contract, Monbooru: f.Monbooru, Needs: f.Asks, Labels: f.Adds, Models: f.Models, Repo: f.Repo, Path: f.Path,
		Commit: f.Commit, Assets: f.Assets}
}

// WrittenPlugin sorts a format 2 file's asks, as a manifest's are read, and
// its models by name.
func WrittenPlugin(p Plugin) []byte {
	if p.Format != PluginFormat {
		return indent(p)
	}
	models := slices.SortedStableFunc(slices.Values(p.Models), func(a, b worker.PluginModel) int { return strings.Compare(a.Name, b.Name) })
	return indent(pluginFile2{Format: p.Format, Description: p.Description, By: p.By, Source: p.Source, Language: p.Language,
		Contract: p.Contract, Monbooru: p.Monbooru, Asks: sortedAsks(p.Needs), Adds: append([]string{}, p.Labels...), Models: models,
		Repo: p.Repo, Path: p.Path, Commit: p.Commit, Assets: p.Assets})
}

func sortedAsks(a plugin.Asks) plugin.Asks {
	return plugin.Manifest{Grants: a.Grants, Models: a.Models, Events: a.Events}.Asks()
}

// Installable is a Go plugin whose assets are released.
func (p Plugin) Installable() bool { return p.Language == "go" && len(p.Assets) > 0 }

// contract2Since is the first monbooru that speaks plugin contract 2.
const contract2Since = "v2.0.0"

// Older compares two vX.Y.Z; one that does not read so is not older.
func Older(have, want string) bool {
	var h, w [3]int
	if n, _ := fmt.Sscanf(have, "v%d.%d.%d", &h[0], &h[1], &h[2]); n < 3 {
		return false
	}
	if n, _ := fmt.Sscanf(want, "v%d.%d.%d", &w[0], &w[1], &w[2]); n < 3 {
		return false
	}
	return slices.Compare(h[:], w[:]) < 0
}

func ParsePlugin(name string, data []byte, o Options) (Plugin, []Problem) {
	c := &checker{path: KindPlugins + "/" + name + ".json", data: data, reader: o.Reader}
	var p Plugin
	if code, msg := checkName(KindPlugins, name); code != "" {
		c.add(code, "%s", msg)
	}
	if !c.decodePlugin(&p) {
		return p, c.problems
	}
	c.common(p.Description, p.By)
	c.written(WrittenPlugin(p))
	c.address("source", p.Source)
	switch {
	case p.Format == PluginFormat && p.Contract != 2:
		c.addAt(`"contract"`, CodePluginVersion, "contract %d: a format 2 file is a contract 2 plugin's", p.Contract)
	case p.Contract < 1:
		c.addAt(`"contract"`, CodePluginVersion, "contract is the plugin contract it speaks, 1 or more")
	case p.Format == Format && p.Contract > 1:
		c.addAt(`"contract"`, CodePluginVersion, "contract %d: its file is format %d, which says what it asks", p.Contract, PluginFormat)
	}
	if p.Format == PluginFormat {
		c.needs(p)
	}
	if !version.MatchString(p.Monbooru) {
		c.addAt(`"monbooru"`, CodePluginVersion, "monbooru %q: the oldest monbooru it runs with, as vX.Y.Z", p.Monbooru)
	} else if p.Format == PluginFormat && Older(p.Monbooru, contract2Since) {
		c.addAt(`"monbooru"`, CodePluginVersion, "monbooru %q: a contract 2 plugin runs on %s or later", p.Monbooru, contract2Since)
	}
	for _, a := range p.Asks {
		if !slices.Contains(pluginScopes, a) {
			c.addAt(`"asks"`, CodePluginAsks, "asks %q: the scopes are %s", a, strings.Join(pluginScopes, ", "))
		}
	}
	if p.Language != "go" {
		if p.Language == "" {
			c.addAt(`"language"`, CodePluginLang, "a plugin names its language")
		}
		if p.Repo != "" || p.Path != "" || p.Commit != "" || p.Assets != nil {
			c.addAt(`"language"`, CodePluginLang, "a plugin that is not Go is a link: no repo, path, commit or assets")
		}
		return p, c.problems
	}
	repo, ok := c.address("repo", p.Repo)
	if ok && (repo.Host != "github.com" || len(strings.Split(strings.Trim(repo.Path, "/"), "/")) != 2) {
		c.addAt(p.Repo, CodePluginSource, "repo %q: a repository on github.com", p.Repo)
	}
	if !pathRE.MatchString(p.Path) || strings.Contains(p.Path, "..") {
		c.addAt(`"path"`, CodePluginSource, "path %q: a folder of the repository, letters, digits and . _ - between slashes", p.Path)
	}
	if !hex40.MatchString(p.Commit) {
		c.addAt(`"commit"`, CodePluginCommit, "commit %q: 40 hex", p.Commit)
		return p, c.problems
	}
	home := o.Home
	if home == "" {
		home = DefaultHome
	}
	prefix := home + "/releases/download/plugin-" + name + "-" + p.Commit[:12] + "/"
	for platform, a := range p.Assets {
		ext := ".tar.gz"
		if strings.HasPrefix(platform, "windows_") {
			ext = ".zip"
		}
		switch {
		case !slices.Contains(Platforms, platform):
			c.addAt(platform, CodePluginAsset, "asset %q: the platforms are %s", platform, strings.Join(Platforms, ", "))
		case !strings.HasPrefix(a.URL, prefix) || !strings.HasSuffix(a.URL, ext) || strings.Contains(strings.TrimPrefix(a.URL, prefix), "/"):
			c.addAt(a.URL, CodePluginAsset, "asset %s: a %s file under %s", platform, ext, prefix)
		case a.Size <= 0 || !hex64.MatchString(a.SHA256):
			c.addAt(a.URL, CodePluginAsset, "asset %s needs its size and sha256", platform)
		}
	}
	return p, c.problems
}

// decodePlugin reads the file by its format, taken first: a later one may
// change a field's type.
func (c *checker) decodePlugin(p *Plugin) bool {
	var head struct {
		Format int `json:"format"`
	}
	_ = json.NewDecoder(bytes.NewReader(c.data)).Decode(&head)
	switch {
	case head.Format > PluginFormat:
		return c.formats(head.Format, PluginFormat)
	case head.Format == PluginFormat:
		var f pluginFile2
		ok := c.decode(&f)
		*p = f.plugin()
		return ok
	}
	return c.decode(p) && c.formats(p.Format, PluginFormat)
}

// needs checks a format 2 file's asks by the manifest's own rules. Only the
// checker refuses an event it does not know: a later monbooru may add one.
func (c *checker) needs(p Plugin) {
	refuse := func(format string, args ...any) { c.addAt(`"asks"`, CodePluginAsks, "asks: "+format, args...) }
	a, before := p.Needs, len(c.problems)
	data, _ := json.Marshal(plugin.Manifest{Contract: p.Format, Grants: a.Grants, Models: a.Models, Events: a.Events})
	_, r := plugin.ParseJSON(data)
	for _, why := range r.Refused {
		refuse("%s", why)
	}
	if len(a.Grants) == 0 {
		refuse("no grant: a plugin whose manifest names none asks for %s", plugin.GrantRead)
	}
	for _, m := range a.Models {
		if strings.ContainsFunc(m, unicode.IsControl) {
			refuse("model %q: a name is one line", m)
		}
	}
	for _, e := range a.Events {
		if !c.reader && !slices.Contains(plugin.Events, e) {
			refuse("unknown event %q", e)
		}
	}
	c.declared(p, len(c.problems) == before)
	if len(p.Labels) > plugin.MaxSlots {
		c.addAt(`"adds"`, CodePluginAdds, "adds: %d labels, %d at most", len(p.Labels), plugin.MaxSlots)
	}
	for i, l := range p.Labels {
		if l == "" || l != strings.TrimSpace(l) || utf8.RuneCountInString(l) > plugin.MaxLabel || strings.ContainsFunc(l, unicode.IsControl) || slices.Contains(p.Labels[:i], l) {
			c.addAt(`"adds"`, CodePluginAdds, "adds %q: the label of a slot, 1 to %d characters, once", l, plugin.MaxLabel)
		}
	}
}

var appFor = []string{"monbooru", "monloader", "monsender"}

type App struct {
	Format      int      `json:"format"`
	Title       string   `json:"title"`
	Description string   `json:"description"`
	By          string   `json:"by"`
	Platform    string   `json:"platform"`
	For         []string `json:"for"`
	Source      string   `json:"source"`
}

func ParseApp(name string, data []byte, o Options) (App, []Problem) {
	c := &checker{path: KindApps + "/" + name + ".json", data: data, reader: o.Reader}
	var a App
	if code, msg := checkName(KindApps, name); code != "" {
		c.add(code, "%s", msg)
	}
	if !c.decode(&a) || !c.format(a.Format) {
		return a, c.problems
	}
	c.common(a.Description, a.By)
	c.written(indent(a))
	c.address("source", a.Source)
	if a.Title == "" || len([]rune(a.Title)) > maxBy || strings.ContainsAny(a.Title, "\r\n") {
		c.addAt(`"title"`, CodeAppField, "the title is a line of 1 to %d characters", maxBy)
	}
	if a.Platform == "" || len([]rune(a.Platform)) > maxBy || strings.ContainsAny(a.Platform, "\r\n") {
		c.addAt(`"platform"`, CodeAppField, "the platform is a line of 1 to %d characters", maxBy)
	}
	if len(a.For) == 0 || slices.ContainsFunc(a.For, func(f string) bool { return !slices.Contains(appFor, f) }) {
		c.addAt(`"for"`, CodeAppField, "for names the apps it works with: %s", strings.Join(appFor, ", "))
	}
	return a, c.problems
}

type Picks struct {
	Rules   []string `json:"rules"`
	Taggers []string `json:"taggers"`
	Themes  []string `json:"themes"`
	Plugins []string `json:"plugins"`
	Apps    []string `json:"apps"`
}

type Withdrawn struct {
	Kind   string `json:"kind"`
	Name   string `json:"name"`
	Reason string `json:"reason"`
	Since  string `json:"since"`
}

type Index struct {
	Format   int    `json:"format"`
	Stats    string `json:"stats"`
	Defaults struct {
		Rules []string `json:"rules"`
	} `json:"defaults"`
	Picks     Picks       `json:"picks"`
	Withdrawn []Withdrawn `json:"withdrawn"`
	Notice    string      `json:"notice"`
}

// WrittenIndex fills the empty lists, which the written form shows.
func WrittenIndex(x Index) []byte {
	for _, l := range []*[]string{&x.Defaults.Rules, &x.Picks.Rules, &x.Picks.Taggers, &x.Picks.Themes, &x.Picks.Plugins, &x.Picks.Apps} {
		if *l == nil {
			*l = []string{}
		}
	}
	if x.Withdrawn == nil {
		x.Withdrawn = []Withdrawn{}
	}
	return indent(x)
}

var dateRE = regexp.MustCompile(`^[0-9]{4}-[0-9]{2}-[0-9]{2}$`)

// IsWithdrawn names the reason a file is withdrawn, empty when it is not.
func (x Index) IsWithdrawn(kind, name string) string {
	for _, w := range x.Withdrawn {
		if w.Kind == kind && w.Name == name {
			return w.Reason
		}
	}
	return ""
}

// ParseIndex reads registry.json; names is what the tree holds per kind, so
// a default or a pick names a file that exists.
func ParseIndex(data []byte, names map[string]map[string]bool, sets map[string]RuleSet, o Options, statsHosts ...string) (Index, []Problem) {
	c := &checker{path: "registry.json", data: data, reader: o.Reader}
	var x Index
	if !c.decode(&x) || !c.format(x.Format) {
		return x, c.problems
	}
	c.written(WrittenIndex(x))
	if x.Stats != "" {
		if u, ok := c.address("stats", x.Stats); ok && u.Host != "raw.githubusercontent.com" && !slices.Contains(statsHosts, u.Host) {
			c.addAt(x.Stats, CodeIndexStats, "stats is on raw.githubusercontent.com or the host of the registry's addresses")
		}
	}
	if strings.ContainsAny(x.Notice, "\r\n") || len([]rune(x.Notice)) > 200 {
		c.addAt(`"notice"`, CodeIndexNotice, "the notice is one line of 200 characters at most")
	}
	if !c.reader {
		for _, d := range x.Defaults.Rules {
			set, ok := sets[d]
			switch {
			case !ok:
				c.addAt(`"`+d+`"`, CodeIndexDefault, "default %q is no set of rules/", d)
			case slices.ContainsFunc(set.Rules, func(r Rule) bool { return r.Skip != "" }):
				c.addAt(`"`+d+`"`, CodeIndexDefault, "default %q holds a skip rule: a default skips nothing", d)
			}
		}
		for kind, list := range map[string][]string{KindRules: x.Picks.Rules, KindTaggers: x.Picks.Taggers, KindThemes: x.Picks.Themes, KindPlugins: x.Picks.Plugins, KindApps: x.Picks.Apps} {
			for _, n := range list {
				switch {
				case !names[kind][n]:
					c.addAt(`"`+n+`"`, CodeIndexPick, "pick %q is no file of %s/", n, kind)
				case x.IsWithdrawn(kind, n) != "":
					c.addAt(`"`+n+`"`, CodeIndexPick, "pick %q is withdrawn", n)
				}
			}
		}
	}
	for _, w := range x.Withdrawn {
		if !slices.Contains(Kinds, w.Kind) || !ValidName(w.Kind, w.Name) || w.Reason == "" || strings.ContainsAny(w.Reason, "\r\n") || !dateRE.MatchString(w.Since) {
			c.addAt(`"`+w.Name+`"`, CodeIndexWithdraw, "a withdrawn entry has a kind, a name, a one-line reason and a since date")
		}
	}
	return x, c.problems
}

// hfFile passes a Hugging Face file at a revision whose path has no "." or
// ".." segment, so it names the repository and revision it seems to.
func hfFile(raw string) bool {
	return hfURL.MatchString(raw) && !slices.ContainsFunc(strings.Split(strings.TrimPrefix(raw, "https://huggingface.co/"), "/"), func(seg string) bool {
		return seg == "." || seg == ".."
	})
}

// HTTPSLink is a link shown from a file, or nothing.
func HTTPSLink(raw string) string {
	u, err := url.Parse(raw)
	if err != nil || u.Scheme != "https" || u.Host == "" || u.User != nil {
		return ""
	}
	return u.String()
}

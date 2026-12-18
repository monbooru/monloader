package registry

import (
	"bytes"
	"encoding/json"
	"fmt"
	"io/fs"
	"maps"
	"slices"
	"strings"

	"github.com/monbooru/monloader/internal/shared/plugin"
	"github.com/monbooru/monloader/internal/shared/worker"
)

// Copy is a registry tree as read: what failed is left out and counted, a
// file of a newer format is named.
type Copy struct {
	Index   Index
	Sites   map[string]Site
	Rules   map[string]RuleSet
	Themes  map[string]Theme
	Taggers map[string]Tagger
	Plugins map[string]Plugin
	Apps    map[string]App
	Newer   map[string][]string
	NotRead int
	// Raw holds a site's or a rule set's file as read, by kind/name: an
	// update copies it as it is.
	Raw map[string][]byte
	// Files holds a tagger's or a plugin's files as read, by their path in
	// the tree, as the signed manifest names them.
	Files map[string][]byte
}

type entry struct {
	kind, name string
	data       []byte
	files      map[string][]byte
}

// walk lists the files of the six kinds, and refuses what sits where no
// file of a kind can.
func walk(fsys fs.FS) ([]entry, []byte, []Problem) {
	var entries []entry
	var problems []Problem
	stray := func(p, why string) {
		problems = append(problems, Problem{Path: p, Code: CodeStray, Msg: why})
	}
	top := map[string]fs.FileMode{}
	root, _ := fs.ReadDir(fsys, ".")
	for _, d := range root {
		top[d.Name()] = d.Type()
	}
	var index []byte
	if t, ok := top["registry.json"]; ok && !t.IsRegular() {
		stray("registry.json", "not a plain file")
	} else if ok {
		index, _ = fs.ReadFile(fsys, "registry.json")
	}
	for _, kind := range Kinds {
		if t, ok := top[kind]; !ok {
			continue
		} else if !t.IsDir() {
			stray(kind, "not a plain folder")
			continue
		}
		dirs, err := fs.ReadDir(fsys, kind)
		if err != nil {
			continue
		}
		folders := kind == KindThemes || kind == KindTaggers
		for _, d := range dirs {
			p := kind + "/" + d.Name()
			if !d.Type().IsRegular() && !d.IsDir() {
				stray(p, "not a plain file or folder")
				continue
			}
			if !folders {
				if d.IsDir() || !strings.HasSuffix(d.Name(), ".json") {
					stray(p, "a file of "+kind+"/ is NAME.json")
					continue
				}
				data, err := fs.ReadFile(fsys, p)
				if err != nil {
					stray(p, err.Error())
					continue
				}
				entries = append(entries, entry{kind: kind, name: strings.TrimSuffix(d.Name(), ".json"), data: data})
				continue
			}
			if !d.IsDir() {
				stray(p, "an entry of "+kind+"/ is a folder")
				continue
			}
			inner, err := fs.ReadDir(fsys, p)
			if err != nil {
				stray(p, err.Error())
				continue
			}
			files := map[string][]byte{}
			for _, f := range inner {
				if !f.Type().IsRegular() {
					stray(p+"/"+f.Name(), "a folder of "+kind+"/ holds plain files only")
					continue
				}
				data, err := fs.ReadFile(fsys, p+"/"+f.Name())
				if err != nil {
					stray(p+"/"+f.Name(), err.Error())
					continue
				}
				files[f.Name()] = data
			}
			entries = append(entries, entry{kind: kind, name: d.Name(), files: files})
		}
	}
	return entries, index, problems
}

// Read parses every file of a tree: the checker refuses on what it returns,
// the reader lists what passed. The rule sets name sites of the tree and
// any given in o.Sites.
func Read(fsys fs.FS, o Options) (Copy, []Problem) {
	entries, index, problems := walk(fsys)
	cp := Copy{
		Sites: map[string]Site{}, Rules: map[string]RuleSet{}, Themes: map[string]Theme{},
		Taggers: map[string]Tagger{}, Plugins: map[string]Plugin{}, Apps: map[string]App{},
		Newer: map[string][]string{}, Raw: map[string][]byte{}, Files: map[string][]byte{},
	}
	sites := maps.Clone(o.Sites)
	if sites == nil {
		sites = map[string]bool{}
	}
	names := map[string]map[string]bool{}
	folded := map[string]map[string]string{}
	for _, e := range entries {
		if names[e.kind] == nil {
			names[e.kind], folded[e.kind] = map[string]bool{}, map[string]string{}
		}
		names[e.kind][e.name] = true
		if e.kind == KindSites {
			sites[e.name] = true
		}
		f := Folded(e.name)
		if other, dup := folded[e.kind][f]; dup {
			problems = append(problems, Problem{Path: e.kind + "/" + e.name, Code: CodeNameFolded, Msg: fmt.Sprintf("%q reads as %q", e.name, other)})
		}
		folded[e.kind][f] = e.name
	}
	ro := o
	ro.Sites = sites
	ro.Taggers = maps.Clone(o.Taggers)
	for name := range names[KindTaggers] {
		if ro.Taggers == nil {
			ro.Taggers = map[string]bool{}
		}
		ro.Taggers[name] = true
	}
	var fileProblems []Problem
	for _, e := range entries {
		var ps []Problem
		switch e.kind {
		case KindSites:
			var s Site
			if s, ps = ParseSite(e.name, e.data, ro); clean(ps) {
				cp.Sites[e.name] = s
				cp.Raw[e.kind+"/"+e.name] = e.data
			}
		case KindRules:
			var s RuleSet
			if s, ps = ParseRuleSet(e.name, e.data, ro); clean(ps) {
				cp.Rules[e.name] = s
				cp.Raw[e.kind+"/"+e.name] = e.data
			}
		case KindThemes:
			var t Theme
			if t, ps = ParseTheme(e.name, e.files, ro); clean(ps) {
				cp.Themes[e.name] = t
			}
		case KindTaggers:
			var t Tagger
			if t, ps = ParseTagger(e.name, e.files, ro); clean(ps) {
				cp.Taggers[e.name] = t
				for f, data := range e.files {
					cp.Files[e.kind+"/"+e.name+"/"+f] = data
				}
			}
		case KindPlugins:
			var p Plugin
			if p, ps = ParsePlugin(e.name, e.data, ro); clean(ps) {
				cp.Plugins[e.name] = p
				cp.Files[e.kind+"/"+e.name+".json"] = e.data
			}
		case KindApps:
			var a App
			if a, ps = ParseApp(e.name, e.data, ro); clean(ps) {
				cp.Apps[e.name] = a
			}
		}
		if slices.ContainsFunc(ps, func(p Problem) bool { return p.Newer }) {
			cp.Newer[e.kind] = append(cp.Newer[e.kind], e.name)
		} else if len(ps) > 0 {
			cp.NotRead++
		}
		fileProblems = append(fileProblems, ps...)
	}
	problems = append(problems, modelNames(cp.Plugins, folded[KindTaggers])...)
	if index == nil {
		problems = append(problems, Problem{Path: "registry.json", Code: CodeJSON, Msg: "the tree has no registry.json"})
	} else {
		x, ps := ParseIndex(index, names, cp.Rules, ro, o.statsHosts()...)
		if clean(ps) {
			cp.Index = x
		}
		problems = append(problems, ps...)
	}
	return cp, append(problems, fileProblems...)
}

// modelNames refuses a model two plugins declare otherwise and one named as
// a tagger, taggers by folded name: a worker holds its models by name.
func modelNames(plugins map[string]Plugin, taggers map[string]string) []Problem {
	type seen struct {
		worker.PluginModel
		plugin string
	}
	var problems []Problem
	first := map[string]seen{}
	for _, name := range slices.Sorted(maps.Keys(plugins)) {
		for _, m := range plugins[name].Models {
			refuse := func(code, format string, args ...any) {
				problems = append(problems, Problem{Path: KindPlugins + "/" + name + ".json", Code: code, Msg: fmt.Sprintf("model %q ", m.Name) + fmt.Sprintf(format, args...)})
			}
			if other, dup := taggers[Folded(m.Name)]; dup {
				refuse(CodeNameFolded, "reads as %q of taggers/, and a worker holds its models by name", other)
			}
			other, dup := first[Folded(m.Name)]
			switch {
			case !dup:
				first[Folded(m.Name)] = seen{m, name}
			case other.Name != m.Name:
				refuse(CodeNameFolded, "reads as %q of plugins/%s.json, and a worker holds its models by name", other.Name, other.plugin)
			case other.Kind != m.Kind || other.Scale != m.Scale || !slices.Equal(other.Files, m.Files):
				refuse(CodePluginModels, "is not the one plugins/%s.json declares: the same files, kind and scale, or another name", other.plugin)
			}
		}
	}
	return problems
}

func clean(ps []Problem) bool { return len(ps) == 0 }

func (o Options) statsHosts() []string {
	var hosts []string
	for _, raw := range []string{o.Home, "https://codeload.github.com"} {
		if u := HTTPSLink(raw); u != "" {
			hosts = append(hosts, strings.SplitN(strings.TrimPrefix(u, "https://"), "/", 2)[0])
		}
	}
	return hosts
}

// files lists every regular file of a tree with its content, and every
// link with its target, never read through; git's own folder is left out.
func files(fsys fs.FS) map[string][]byte {
	out := map[string][]byte{}
	_ = fs.WalkDir(fsys, ".", func(p string, d fs.DirEntry, err error) error {
		if d != nil && d.Name() == ".git" && p != "." {
			if d.IsDir() {
				return fs.SkipDir
			}
			return nil
		}
		if err != nil || d.IsDir() {
			return nil
		}
		if d.Type()&fs.ModeSymlink != 0 {
			target, _ := fs.ReadLink(fsys, p)
			out[p] = []byte("link to " + target)
			return nil
		}
		if !d.Type().IsRegular() {
			return nil
		}
		if data, err := fs.ReadFile(fsys, p); err == nil {
			out[p] = data
		}
		return nil
	})
	return out
}

// Change is what a pull request does, for the checker's summary.
type Change struct {
	Paths []string
	Lines []string
}

// PullRequest checks head against base as main's workflow does: a
// contributor changes one file of one kind, or one theme's or tagger's
// folder, never a plugin's assets or a path outside the six kinds, and the
// problems reported are the changed files' own and any the change brings to
// another file; one base already had is left out.
func PullRequest(base, head fs.FS, author, maintainer string, o Options) (Change, []Problem) {
	before, after := files(base), files(head)
	var ch Change
	for p, data := range after {
		if old, ok := before[p]; !ok || !bytes.Equal(old, data) {
			ch.Paths = append(ch.Paths, p)
		}
	}
	for p := range before {
		if _, ok := after[p]; !ok {
			ch.Paths = append(ch.Paths, p)
		}
	}
	slices.Sort(ch.Paths)
	var problems []Problem
	if author != maintainer {
		units := map[string]bool{}
		kinds := map[string]bool{}
		for _, p := range ch.Paths {
			parts := strings.SplitN(p, "/", 3)
			if len(parts) < 2 || !slices.Contains(Kinds, parts[0]) {
				problems = append(problems, Problem{Path: p, Code: CodeMaintainers, Msg: "only the maintainer changes " + p})
				continue
			}
			kinds[parts[0]] = true
			units[unit(p)] = true
			switch parts[0] {
			case KindRules:
				if pr, ok := setBy(p, before[p], after[p], author); !ok {
					problems = append(problems, pr)
				}
			case KindPlugins:
				if pr, ok := pinnedAssets(p, before[p], after[p]); !ok {
					problems = append(problems, pr)
				}
			}
		}
		if len(kinds) > 1 {
			problems = append(problems, Problem{Path: ch.Paths[0], Code: CodeOneKind, Msg: "a pull request changes files of one kind: " + strings.Join(slices.Sorted(maps.Keys(kinds)), ", ")})
		}
		if len(units) > 1 && len(kinds) < 2 {
			problems = append(problems, Problem{Path: ch.Paths[0], Code: CodeOneFile, Msg: "a pull request changes one file, or one theme's or tagger's folder: " + strings.Join(slices.Sorted(maps.Keys(units)), ", ")})
		}
	}
	cpBase, had := Read(base, o)
	cpHead, all := Read(head, o)
	changed := map[string]bool{}
	for _, p := range ch.Paths {
		changed[unit(p)] = true
	}
	for _, p := range all {
		if changed[unit(p.Path)] || !slices.ContainsFunc(had, func(h Problem) bool { return h.Path == p.Path && h.Code == p.Code && h.Msg == p.Msg }) {
			problems = append(problems, p)
		}
	}
	ch.Lines = summarize(cpBase, cpHead)
	return ch, problems
}

// setBy checks a contributor's set: a new one names its pull request's
// author in by, a changed one keeps the by it had.
func setBy(p string, old, data []byte, author string) (Problem, bool) {
	var was, is struct {
		By string `json:"by"`
	}
	if data == nil || json.Unmarshal(data, &is) != nil {
		return Problem{}, true
	}
	line := 1
	if i := bytes.Index(data, []byte(`"by"`)); i >= 0 {
		line += bytes.Count(data[:i], []byte("\n"))
	}
	switch {
	case old == nil && !strings.EqualFold(is.By, author):
		return Problem{Path: p, Line: line, Code: CodeSetBy, Msg: fmt.Sprintf("by %q: a new set is by its pull request's author, %s", is.By, author)}, false
	case old != nil && json.Unmarshal(old, &was) == nil && is.By != was.By:
		return Problem{Path: p, Line: line, Code: CodeSetBy, Msg: fmt.Sprintf("by %q: a set stays by %s", is.By, was.By)}, false
	}
	return Problem{}, true
}

func pinnedAssets(p string, old, data []byte) (Problem, bool) {
	// What the two formats share.
	var was, is struct {
		Repo   string           `json:"repo"`
		Path   string           `json:"path"`
		Commit string           `json:"commit"`
		Assets map[string]Asset `json:"assets"`
	}
	if data == nil || json.Unmarshal(data, &is) != nil || len(is.Assets) == 0 {
		return Problem{}, true
	}
	if old != nil && json.Unmarshal(old, &was) == nil && is.Repo == was.Repo && is.Path == was.Path && is.Commit == was.Commit && maps.Equal(is.Assets, was.Assets) {
		return Problem{}, true
	}
	line := 1
	if i := bytes.Index(data, []byte(`"assets"`)); i >= 0 {
		line += bytes.Count(data[:i], []byte("\n"))
	}
	return Problem{Path: p, Line: line, Code: CodeAssetsBy, Msg: "assets: the maintainer writes them once the release is built; a new pin comes without"}, false
}

// unit is the file or the folder a path belongs to: kind/NAME, or the path.
func unit(p string) string {
	parts := strings.SplitN(p, "/", 3)
	if len(parts) < 2 || !slices.Contains(Kinds, parts[0]) {
		return p
	}
	return parts[0] + "/" + strings.TrimSuffix(parts[1], ".json")
}

func (p Plugin) asksText() string {
	if p.Format == PluginFormat {
		return asksText(sortedAsks(p.Needs))
	}
	return strings.Join(p.Asks, ", ")
}

func asksText(a plugin.Asks) string {
	text := strings.Join(a.Grants, ", ")
	if len(a.Models) > 0 {
		text += "; runs " + strings.Join(a.Models, ", ")
	}
	if len(a.Events) > 0 {
		text += "; hears " + strings.Join(a.Events, ", ")
	}
	return text
}

func summarize(base, head Copy) []string {
	var lines []string
	for name, set := range head.Rules {
		old := base.Rules[name]
		oldRules := map[string]Rule{}
		for _, r := range old.Rules {
			oldRules[r.Site+"\x1f"+r.text()] = r
		}
		for _, r := range set.Rules {
			prev, had := oldRules[r.Site+"\x1f"+r.text()]
			site := r.Site
			if site == "" {
				site = "all sites"
			}
			switch {
			case r.Skip != "" && !had:
				lines = append(lines, fmt.Sprintf("rules/%s: new skip %q (%s)", name, r.Skip, site))
			case r.Rename != "" && had && prev.Rename != r.Rename:
				lines = append(lines, fmt.Sprintf("rules/%s: %s now renames to %s, was %s (%s)", name, r.Tag, r.Rename, prev.Rename, site))
			}
			if r.Tag == "" || had {
				continue
			}
			for other, os := range head.Rules {
				if other != name && slices.ContainsFunc(os.Rules, func(o Rule) bool { return o.Tag == r.Tag }) {
					lines = append(lines, fmt.Sprintf("rules/%s: %s is also in %s", name, r.Tag, other))
				}
			}
		}
	}
	for name, s := range head.Sites {
		old := base.Sites[name]
		for _, h := range s.Hosts {
			if !slices.Contains(old.Hosts, h) {
				lines = append(lines, fmt.Sprintf("sites/%s: new host %s", name, h))
			}
		}
		for k, v := range s.Options {
			if fmt.Sprint(old.Options[k]) != fmt.Sprint(v) {
				lines = append(lines, fmt.Sprintf("sites/%s: options.%s is %v", name, k, v))
			}
		}
	}
	for name, p := range head.Plugins {
		old := base.Plugins[name]
		if p.Commit != "" && (p.Repo != old.Repo || p.Path != old.Path || p.Commit != old.Commit) {
			lines = append(lines, fmt.Sprintf("plugins/%s: pinned to %s at %s, path %s", name, p.Repo, p.Commit, p.Path))
		}
		if asks := p.asksText(); asks != old.asksText() {
			lines = append(lines, fmt.Sprintf("plugins/%s: asks %s", name, asks))
		}
		for _, m := range p.Models {
			var had []worker.CatalogFile
			if i := slices.IndexFunc(old.Models, func(o worker.PluginModel) bool { return o.Name == m.Name }); i >= 0 {
				had = old.Models[i].Files
			}
			lines = append(lines, newFiles("plugins/"+name+": "+m.Name, had, m.Files)...)
		}
	}
	for name, t := range head.Taggers {
		lines = append(lines, newFiles("taggers/"+name, base.Taggers[name].Files, t.Files)...)
	}
	slices.Sort(lines)
	return lines
}

// newFiles says where the files of a model whose address old lacks come from.
func newFiles(model string, old, files []worker.CatalogFile) []string {
	var lines []string
	for _, f := range files {
		if !slices.ContainsFunc(old, func(o worker.CatalogFile) bool { return o.URL == f.URL }) {
			lines = append(lines, fmt.Sprintf("%s: %s from %s", model, f.Filename, f.URL))
		}
	}
	return lines
}

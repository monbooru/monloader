// Command registry-check checks a tree of monbooru/registry with the rules
// monloader reads it by. It never runs a file of the tree it reads.
//
//	registry-check [-online] [-github] [-fix] DIR
//	registry-check -base DIR -author LOGIN [-maintainer LOGIN] [-summary FILE] [-github] DIR
package main

import (
	"context"
	"flag"
	"fmt"
	"io"
	"io/fs"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"time"
	"unicode"

	"github.com/monbooru/monloader/internal/mapping"
	"github.com/monbooru/monloader/internal/registry"
)

func main() {
	os.Exit(run(os.Args[1:], os.Stdout, os.Stderr))
}

func run(args []string, stdout, stderr io.Writer) int {
	fl := flag.NewFlagSet("registry-check", flag.ContinueOnError)
	fl.SetOutput(stderr)
	online := fl.Bool("online", false, "also check what only the network shows")
	github := fl.Bool("github", false, "print problems as GitHub annotations")
	fix := fl.Bool("fix", false, "rewrite each file that parses in its written form")
	base := fl.String("base", "", "the base tree of a pull request")
	author := fl.String("author", "", "the pull request's author")
	maintainer := fl.String("maintainer", "leqwin", "the login that may change every path")
	summary := fl.String("summary", "", "write the pull request's summary to this file")
	if err := fl.Parse(args); err != nil {
		return 2
	}
	if fl.NArg() != 1 || (*base != "" && *author == "") {
		_, _ = fmt.Fprintln(stderr, "usage: registry-check [-online] [-github] [-fix] [-base DIR -author LOGIN] DIR")
		return 2
	}
	own, err := mapping.ShippedProfiles()
	if err != nil {
		_, _ = fmt.Fprintln(stderr, err)
		return 2
	}
	o := registry.Options{Own: own}
	dir := fl.Arg(0)
	tree := os.DirFS(dir)

	var problems []registry.Problem
	switch {
	case *base != "":
		ch, ps := registry.PullRequest(os.DirFS(*base), tree, *author, *maintainer, o)
		problems = ps
		if *summary != "" {
			if err := os.WriteFile(*summary, []byte(summaryText(ch, ps)), 0o644); err != nil {
				_, _ = fmt.Fprintln(stderr, err)
				return 2
			}
		}
	case *fix:
		ro := o
		ro.Reader = true
		if err := rewrite(dir, tree, ro); err != nil {
			_, _ = fmt.Fprintln(stderr, err)
			return 2
		}
		_, problems = registry.Read(tree, o)
	default:
		var cp registry.Copy
		cp, problems = registry.Read(tree, o)
		if *online {
			ctx, cancel := context.WithTimeout(context.Background(), 10*time.Minute)
			defer cancel()
			problems = append(problems, registry.Online(ctx, cp, &http.Client{Timeout: time.Minute})...)
		}
	}
	for _, p := range problems {
		if *github {
			_, _ = fmt.Fprintln(stdout, registry.Annotation(p))
		} else {
			_, _ = fmt.Fprintln(stdout, p.Error())
		}
	}
	if len(problems) > 0 {
		return 1
	}
	return 0
}

// esc keeps a contributor's text, a file name included, one line of plain
// Markdown that forges no structure.
func esc(s string) string {
	var b strings.Builder
	for _, r := range s {
		switch {
		case r == '`':
			b.WriteByte('\'')
		case r == '<':
			b.WriteString("&lt;")
		case r == '>':
			b.WriteString("&gt;")
		case r == '&':
			b.WriteString("&amp;")
		case r < 0x20 || r == 0x7f:
			fmt.Fprintf(&b, "\\x%02x", r)
		case r < 0x80 && (unicode.IsPunct(r) || unicode.IsSymbol(r)):
			b.WriteByte('\\')
			b.WriteRune(r)
		default:
			b.WriteRune(r)
		}
	}
	return b.String()
}

func summaryText(ch registry.Change, problems []registry.Problem) string {
	var b strings.Builder
	b.WriteString("### Files changed\n\n")
	for _, p := range ch.Paths {
		b.WriteString("- " + esc(p) + "\n")
	}
	if len(ch.Lines) > 0 {
		b.WriteString("\n### What it changes\n\n")
		for _, l := range ch.Lines {
			b.WriteString("- " + esc(l) + "\n")
		}
	}
	if len(problems) > 0 {
		fmt.Fprintf(&b, "\n### %d problem(s)\n\n", len(problems))
		for _, p := range problems {
			b.WriteString("- " + esc(p.Error()) + "\n")
		}
	}
	return b.String()
}

// rewrite writes every file that parses in its written form, rules sorted.
func rewrite(dir string, tree fs.FS, o registry.Options) error {
	cp, _ := registry.Read(tree, o)
	files := map[string][]byte{}
	for name, s := range cp.Sites {
		files["sites/"+name+".json"] = registry.WrittenSite(s)
	}
	for name, s := range cp.Rules {
		registry.SortRules(s.Rules)
		files["rules/"+name+".json"] = registry.WrittenRuleSet(s)
	}
	for name, t := range cp.Themes {
		files["themes/"+name+"/theme.json"] = registry.WrittenFile(t)
	}
	for _, kind := range registry.ModelKinds {
		for name, t := range cp.Models(kind) {
			files[kind+"/"+name+"/model.json"] = registry.WrittenFile(t)
		}
	}
	for name, p := range cp.Plugins {
		files["plugins/"+name+".json"] = registry.WrittenPlugin(p)
	}
	for name, a := range cp.Apps {
		files["apps/"+name+".json"] = registry.WrittenFile(a)
	}
	if cp.Index.Format == registry.Format {
		files["registry.json"] = registry.WrittenIndex(cp.Index)
	}
	for p, data := range files {
		if err := os.WriteFile(filepath.Join(dir, filepath.FromSlash(p)), data, 0o644); err != nil {
			return err
		}
	}
	return nil
}

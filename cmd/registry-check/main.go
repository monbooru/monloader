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
	"html"
	"io/fs"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/monbooru/monloader/internal/mapping"
	"github.com/monbooru/monloader/internal/registry"
)

func main() {
	online := flag.Bool("online", false, "also check what only the network shows")
	github := flag.Bool("github", false, "print problems as GitHub annotations")
	fix := flag.Bool("fix", false, "rewrite each file that parses in its written form")
	base := flag.String("base", "", "the base tree of a pull request")
	author := flag.String("author", "", "the pull request's author")
	maintainer := flag.String("maintainer", "leqwin", "the login that may change every path")
	summary := flag.String("summary", "", "write the pull request's summary to this file")
	flag.Parse()
	if flag.NArg() != 1 {
		fmt.Fprintln(os.Stderr, "usage: registry-check [-online] [-github] [-fix] [-base DIR -author LOGIN] DIR")
		os.Exit(2)
	}
	own, err := mapping.ShippedProfiles()
	if err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(2)
	}
	o := registry.Options{Own: own}
	dir := flag.Arg(0)
	tree := os.DirFS(dir)

	var problems []registry.Problem
	switch {
	case *base != "":
		ch, ps := registry.PullRequest(os.DirFS(*base), tree, *author, *maintainer, o)
		problems = ps
		if *summary != "" {
			if err := os.WriteFile(*summary, []byte(summaryText(ch, ps)), 0o644); err != nil {
				fmt.Fprintln(os.Stderr, err)
				os.Exit(2)
			}
		}
	case *fix:
		ro := o
		ro.Reader = true
		if err := rewrite(dir, tree, ro); err != nil {
			fmt.Fprintln(os.Stderr, err)
			os.Exit(2)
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
			fmt.Println(registry.Annotation(p))
		} else {
			fmt.Println(p.Error())
		}
	}
	if len(problems) > 0 {
		os.Exit(1)
	}
}

func summaryText(ch registry.Change, problems []registry.Problem) string {
	esc := func(s string) string {
		return strings.NewReplacer("`", "'", "|", "\\|", "*", "\\*", "_", "\\_", "[", "\\[", "]", "\\]").Replace(html.EscapeString(s))
	}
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
	write := func(p string, data []byte) error {
		return os.WriteFile(filepath.Join(dir, filepath.FromSlash(p)), data, 0o644)
	}
	for name, s := range cp.Sites {
		if err := write("sites/"+name+".json", registry.WrittenSite(s)); err != nil {
			return err
		}
	}
	for name, s := range cp.Rules {
		registry.SortRules(s.Rules)
		if err := write("rules/"+name+".json", registry.WrittenRuleSet(s)); err != nil {
			return err
		}
	}
	return nil
}

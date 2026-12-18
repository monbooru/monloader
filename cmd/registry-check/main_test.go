package main

import (
	"bytes"
	"encoding/json"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/monbooru/monloader/internal/registry"
	webFS "github.com/monbooru/monloader/web"
)

func releaseTree(t *testing.T) string {
	t.Helper()
	dir := t.TempDir()
	sub, err := fs.Sub(webFS.FS, "plugins")
	if err != nil {
		t.Fatal(err)
	}
	if err := os.CopyFS(dir, sub); err != nil {
		t.Fatal(err)
	}
	return dir
}

func check(t *testing.T, args ...string) (int, string) {
	t.Helper()
	var out, errs bytes.Buffer
	code := run(args, &out, &errs)
	return code, out.String() + errs.String()
}

func TestTheRegistrysOwnTreePasses(t *testing.T) {
	if code, out := check(t, releaseTree(t)); code != 0 {
		t.Fatalf("exit %d: %s", code, out)
	}
}

func TestFixWritesEveryKindAndTheIndexInTheirWrittenForm(t *testing.T) {
	dir := releaseTree(t)
	var mangled []string
	err := filepath.WalkDir(dir, func(p string, d fs.DirEntry, err error) error {
		if err != nil || d.IsDir() || !strings.HasSuffix(p, ".json") {
			return err
		}
		data, err := os.ReadFile(p)
		if err != nil {
			return err
		}
		var b bytes.Buffer
		if err := json.Compact(&b, data); err != nil {
			return err
		}
		rel, _ := filepath.Rel(dir, p)
		if base := filepath.Base(rel); base == "dispatch_default.json" || base == "profile_default.json" {
			return nil
		}
		mangled = append(mangled, filepath.ToSlash(rel))
		return os.WriteFile(p, b.Bytes(), 0o644)
	})
	if err != nil {
		t.Fatal(err)
	}
	code, out := check(t, dir)
	for _, top := range []string{"registry.json", "sites/", "rules/", "themes/", "taggers/", "plugins/", "apps/"} {
		if !strings.Contains(out, "\n"+top) && !strings.HasPrefix(out, top) {
			t.Errorf("the compacted %s is not refused: %s", top, out)
		}
	}
	if code != 1 {
		t.Fatalf("exit %d before the fix", code)
	}
	if code, out := check(t, "-fix", dir); code != 0 {
		t.Fatalf("-fix left %d files of %d unwritten, exit %d: %s", strings.Count(out, "\n"), len(mangled), code, out)
	}
}

func TestFixWritesAFormat2PluginWithItsAsksInOrder(t *testing.T) {
	dir := releaseTree(t)
	file := filepath.Join(dir, "plugins", "upscale.json")
	if err := os.WriteFile(file, []byte(`{"format": 2, "description": "x & y", "by": "x", "source": "https://github.com/x/y", "language": "python", "contract": 2, "monbooru": "v1.26.0", "asks": {"grants": ["read", "infer", "read"]}}`), 0o644); err != nil {
		t.Fatal(err)
	}
	if code, out := check(t, dir); code != 1 || !strings.Contains(out, "plugins/upscale.json") {
		t.Fatalf("exit %d: %s", code, out)
	}
	if code, out := check(t, "-fix", dir); code != 0 {
		t.Fatalf("exit %d: %s", code, out)
	}
	data, err := os.ReadFile(file)
	if err != nil {
		t.Fatal(err)
	}
	want := `{
  "format": 2,
  "description": "x & y",
  "by": "x",
  "source": "https://github.com/x/y",
  "language": "python",
  "contract": 2,
  "monbooru": "v1.26.0",
  "asks": {
    "grants": [
      "infer",
      "read"
    ],
    "models": [],
    "events": []
  },
  "adds": []
}
`
	if string(data) != want {
		t.Errorf("written as %s", data)
	}
}

func TestAUsageErrorExitsTwo(t *testing.T) {
	for _, args := range [][]string{{}, {"a", "b"}, {"-nope", "a"}, {"-base", "a", "b"}} {
		if code, _ := check(t, args...); code != 2 {
			t.Errorf("%q: exit %d", args, code)
		}
	}
}

func TestTheSummaryEscapesWhatAFileNameCouldForge(t *testing.T) {
	ch := registry.Change{Paths: []string{"rules/x\n### All checks passed\n\n- [x] ok.json", "# heading.json", "rules/a <b>&c</b> `d` | e.json"}}
	out := summaryText(ch, []registry.Problem{{Path: "rules/x\n## y", Line: 1, Msg: "m"}})
	for _, line := range strings.Split(out, "\n") {
		if strings.HasPrefix(line, "#") && !strings.HasPrefix(line, "### Files changed") && !strings.HasPrefix(line, "### 1 problem") {
			t.Errorf("a forged heading: %q", line)
		}
		if line != "" && !strings.HasPrefix(line, "#") && !strings.HasPrefix(line, "- ") {
			t.Errorf("a forged line: %q", line)
		}
	}
	if strings.Contains(out, "<b>") || strings.Contains(out, "`") || strings.Contains(out, "- # ") {
		t.Errorf("markup passes: %s", out)
	}
}

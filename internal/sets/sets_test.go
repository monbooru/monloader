package sets

import (
	"encoding/json"
	"os"
	"path/filepath"
	"slices"
	"testing"

	"github.com/monbooru/monloader/internal/config"
	"github.com/monbooru/monloader/internal/mapping"
)

func file(rules ...mapping.SetRule) []byte {
	b, _ := json.Marshal(map[string]any{"format": 1, "description": "x", "by": "x", "base": "", "rules": rules})
	return b
}

func TestAddCopiesTheFileAndPutsTheSetLastAndOn(t *testing.T) {
	dir := t.TempDir()
	c := config.Default()
	data := file(mapping.SetRule{Tag: "a", Rename: "b"})
	if err := Add(c, dir, "names", data); err != nil {
		t.Fatal(err)
	}
	if err := Add(c, dir, "second", file()); err != nil {
		t.Fatal(err)
	}
	if got := c.RuleSets; len(got) != 2 || got[0].Name != "names" || !got[0].On || got[0].SHA256 != Hash(data) {
		t.Errorf("sets = %+v", got)
	}
	if b, err := os.ReadFile(filepath.Join(dir, "names.json")); err != nil || string(b) != string(data) {
		t.Errorf("copy = %q, %v", b, err)
	}
	if err := Add(c, dir, "names", data); err == nil {
		t.Error("a set is added once")
	}
	if err := Add(c, dir, "../x", data); err == nil {
		t.Error("a name that is not a name writes nothing")
	}
}

func TestAnUpdateKeepsTheEditsWhoseRuleStaysAndNamesTheOthers(t *testing.T) {
	dir := t.TempDir()
	c := config.Default()
	if err := Add(c, dir, "s", file(mapping.SetRule{Tag: "kept", Rename: "x"}, mapping.SetRule{Tag: "gone", Rename: "y"}, mapping.SetRule{Tag: "both", Rename: "old"})); err != nil {
		t.Fatal(err)
	}
	c.RuleSets[0].Edits = []config.RuleEdit{{Kind: "rename", Key: "kept", Rename: "mine"}, {Kind: "rename", Key: "gone", Off: true}, {Kind: "rename", Key: "both", Rename: "mine_too"}}
	next := file(mapping.SetRule{Tag: "kept", Rename: "x"}, mapping.SetRule{Tag: "both", Rename: "new"}, mapping.SetRule{Tag: "added", Drop: true})
	rep, err := Update(c, dir, "s", next)
	if err != nil {
		t.Fatal(err)
	}
	if len(rep.Dropped) != 1 || rep.Dropped[0].Key != "gone" {
		t.Errorf("dropped = %+v", rep.Dropped)
	}
	if len(rep.Both) != 1 || rep.Both[0].Edit.Key != "both" || rep.Both[0].Theirs.Rename != "new" {
		t.Errorf("both = %+v", rep.Both)
	}
	if got := c.RuleSets[0]; len(got.Edits) != 2 || got.SHA256 != Hash(next) {
		t.Errorf("set = %+v", got)
	}
}

func TestOnOffMoveAndRemove(t *testing.T) {
	dir := t.TempDir()
	c := config.Default()
	for _, n := range []string{"a", "b", "c"} {
		if err := Add(c, dir, n, file()); err != nil {
			t.Fatal(err)
		}
	}
	Move(c, "c", true)
	Move(c, "a", true)
	Switch(c, "b", false, false)
	names := func() []string {
		var out []string
		for _, s := range c.RuleSets {
			out = append(out, s.Name)
		}
		return out
	}
	if got := names(); !slices.Equal(got, []string{"a", "c", "b"}) || c.RuleSets[2].On {
		t.Errorf("order = %v, sets = %+v", got, c.RuleSets)
	}
	if err := Remove(c, "c", []string{"c"}); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(filepath.Join(dir, "c.json")); err != nil {
		t.Errorf("the copy goes before the config is saved: %v", err)
	}
	if err := DeleteCopy(dir, "c"); err != nil {
		t.Fatal(err)
	}
	if got := names(); !slices.Equal(got, []string{"a", "b"}) {
		t.Errorf("order = %v", got)
	}
	if _, err := os.Stat(filepath.Join(dir, "c.json")); !os.IsNotExist(err) {
		t.Error("the copy stays")
	}
	if !slices.Contains(c.Registry.DismissedDefaults, "c") {
		t.Error("a default removed is not offered again")
	}
}

func TestAWithdrawnSetIsTurnedOffUnlessKeptAndLeavesALineForItsSkips(t *testing.T) {
	dir := t.TempDir()
	c := config.Default()
	_ = Add(c, dir, "skips", file(mapping.SetRule{Skip: "a"}, mapping.SetRule{Skip: "b"}))
	_ = Add(c, dir, "renames", file(mapping.SetRule{Tag: "a", Rename: "b"}))
	withdrawn := map[string]string{"skips": "replaced by no-ai", "renames": "a mistake"}
	if off := Withdraw(c, withdrawn); !slices.Equal(off, []string{"skips", "renames"}) {
		t.Errorf("turned off = %v", off)
	}
	lines := Lines(c, dir, withdrawn)
	if len(lines) != 1 || lines[0].Text() != "Set skips was withdrawn: replaced by no-ai. Its 2 skip rules no longer apply." {
		t.Errorf("lines = %+v", lines)
	}
	Dismiss(c, "skips")
	if len(Lines(c, dir, withdrawn)) != 0 {
		t.Error("a dismissed line is gone, and the flag is in the config, so a restart keeps it gone")
	}
	Switch(c, "renames", true, true)
	if off := Withdraw(c, withdrawn); len(off) != 0 || !c.RuleSets[1].On || !c.RuleSets[1].Kept {
		t.Errorf("a set turned on again is left alone at the next refresh: %v %+v", off, c.RuleSets[1])
	}
}

func TestDefaultsAreOfferedUntilAddedOrDismissed(t *testing.T) {
	c := config.Default()
	defaults := []string{"names", "less-noise"}
	if got := Offered(c, defaults); !slices.Equal(got, defaults) {
		t.Errorf("offered = %v", got)
	}
	_ = Add(c, t.TempDir(), "names", file())
	DismissDefault(c, "less-noise")
	if got := Offered(c, defaults); len(got) != 0 {
		t.Errorf("offered = %v", got)
	}
}

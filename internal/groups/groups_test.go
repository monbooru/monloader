package groups

import (
	"os"
	"path/filepath"
	"reflect"
	"testing"
)

func TestTheFileSitsBesideTheSetsAndGoesWithTheLastGroup(t *testing.T) {
	dir := t.TempDir()
	path := Path(filepath.Join(dir, "rules"))
	if path != filepath.Join(dir, "groups.json") {
		t.Fatalf("path %q", path)
	}
	f, before, err := Read(path)
	if err != nil || before != nil || len(f.Groups) != 0 {
		t.Fatalf("no file: %v %q %v", f, before, err)
	}
	want := File{Groups: []Group{{Name: "touhou-names", Description: "Touhou", Rules: []Rule{{Kind: "rename", Key: "reimu"}, {Kind: "skip", Site: "gelbooru", Key: "guro"}}}}}
	if err := Write(path, want); err != nil {
		t.Fatal(err)
	}
	got, data, err := Read(path)
	if err != nil || !reflect.DeepEqual(got, want) {
		t.Fatalf("read back %v, %v", got, err)
	}
	if err := Write(path, File{}); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(path); !os.IsNotExist(err) {
		t.Fatalf("a file with no group is kept: %v", err)
	}
	if err := Restore(path, data); err != nil {
		t.Fatal(err)
	}
	if got, _, _ := Read(path); !reflect.DeepEqual(got, want) {
		t.Fatalf("restored %v", got)
	}
}

func TestAFileThatDoesNotParseSaysWhich(t *testing.T) {
	path := filepath.Join(t.TempDir(), "groups.json")
	if err := os.WriteFile(path, []byte("{"), 0o644); err != nil {
		t.Fatal(err)
	}
	if _, data, err := Read(path); err == nil || string(data) != "{" {
		t.Fatalf("a broken file: %q %v", data, err)
	}
}

// Package mappingtest holds a fixed list of the registry's site profiles, for tests.
package mappingtest

import (
	"embed"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

//go:embed profiles/*.json
var profiles embed.FS

// Profiles reads the list as P, the mapping package's Profile, which it cannot name.
func Profiles[P any](t testing.TB) map[string]P {
	t.Helper()
	out := map[string]P{}
	for name, data := range files(t) {
		var p P
		if err := json.Unmarshal(data, &p); err != nil {
			t.Fatal(err)
		}
		out[strings.TrimSuffix(name, ".json")] = p
	}
	return out
}

func files(t testing.TB) map[string][]byte {
	t.Helper()
	entries, err := profiles.ReadDir("profiles")
	if err != nil {
		t.Fatal(err)
	}
	out := map[string][]byte{}
	for _, e := range entries {
		data, err := profiles.ReadFile("profiles/" + e.Name())
		if err != nil {
			t.Fatal(err)
		}
		out[e.Name()] = data
	}
	return out
}

// Seed leaves the list where a sync would have, beside profilesDir, unless one is there.
func Seed(t testing.TB, profilesDir string) {
	t.Helper()
	root := filepath.Join(filepath.Dir(profilesDir), "registry")
	mark := filepath.Join(root, "sync.json")
	if _, err := os.Stat(mark); err == nil {
		return
	}
	if err := os.MkdirAll(filepath.Join(root, "sites"), 0o755); err != nil {
		t.Fatal(err)
	}
	for name, data := range files(t) {
		if err := os.WriteFile(filepath.Join(root, "sites", name), data, 0o644); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.WriteFile(mark, []byte(`{"version": "dev", "at": "2026-12-01T00:00:00Z"}`), 0o644); err != nil {
		t.Fatal(err)
	}
}

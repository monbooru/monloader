package groups

import (
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"

	"github.com/monbooru/moncore/fsx"
)

// KindTagger is a tagger rule of yours in monbooru: Site is the tagger and Key
// the label.
const KindTagger = "tagger"

type Rule struct {
	Kind   string `json:"kind"`
	Site   string `json:"site,omitempty"`
	Key    string `json:"key"`
	Target string `json:"target,omitempty"`
}

type Group struct {
	Name        string `json:"name"`
	Description string `json:"description,omitempty"`
	Off         bool   `json:"off,omitempty"`
	Rules       []Rule `json:"rules"`
}

type File struct {
	Groups []Group `json:"groups"`
}

func Path(setsDir string) string {
	if setsDir == "" {
		return ""
	}
	return filepath.Join(filepath.Dir(setsDir), "groups.json")
}

func Read(path string) (File, []byte, error) {
	var f File
	if path == "" {
		return f, nil, nil
	}
	data, err := os.ReadFile(path)
	if errors.Is(err, os.ErrNotExist) {
		return f, nil, nil
	}
	if err != nil {
		return f, nil, err
	}
	if err := json.Unmarshal(data, &f); err != nil {
		return f, data, fmt.Errorf("%s: %w", filepath.Base(path), err)
	}
	return f, data, nil
}

func Write(path string, f File) error {
	if len(f.Groups) == 0 {
		return Restore(path, nil)
	}
	data, err := json.MarshalIndent(f, "", "  ")
	if err != nil {
		return err
	}
	return Restore(path, append(data, '\n'))
}

func Restore(path string, data []byte) error {
	if path == "" && data != nil {
		return errors.New("no folder to keep the groups in")
	}
	if data == nil {
		if err := os.Remove(path); err != nil && !errors.Is(err, os.ErrNotExist) {
			return err
		}
		return nil
	}
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		return err
	}
	return fsx.WriteFile(path, data)
}

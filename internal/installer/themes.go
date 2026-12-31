package installer

import (
	"archive/tar"
	"bytes"
	"context"
	"fmt"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"strings"

	"github.com/monbooru/moncore/fsx"
	"github.com/monbooru/moncore/theme"
	"github.com/monbooru/monloader/internal/registry"
	wireregistry "github.com/monbooru/monwire/registry"
)

func themeFiles(t registry.Theme) map[string][]byte {
	files := map[string][]byte{"theme.css": []byte(t.CSS)}
	for f, data := range t.Rest {
		files[f] = data
	}
	return files
}

// Theme sends a theme to monbooru, or writes it in dir when one is given.
func (in *Installer) Theme(ctx context.Context, name string, t registry.Theme, dir string, report registry.Report) error {
	if err := theme.Check(t.CSS, wireregistry.ThemeApps); err != nil {
		return err
	}
	files := themeFiles(t)
	if dir != "" {
		report("writing", 50)
		return WriteFolder(dir, name, files)
	}
	var buf bytes.Buffer
	tw := tar.NewWriter(&buf)
	for _, f := range slices.Sorted(maps.Keys(files)) {
		if err := tw.WriteHeader(&tar.Header{Typeflag: tar.TypeReg, Name: f, Mode: 0o644, Size: int64(len(files[f]))}); err != nil {
			return err
		}
		if _, err := tw.Write(files[f]); err != nil {
			return err
		}
	}
	if err := tw.Close(); err != nil {
		return err
	}
	report("sending", 50)
	return in.Client.PutTheme(ctx, name, buf.Bytes())
}

// WriteFolder puts files in dir/name, a reader never seeing half of it.
func WriteFolder(dir, name string, files map[string][]byte) error {
	return fsx.ReplaceDir(filepath.Join(dir, name), func(tmp string) error {
		for f, data := range files {
			if strings.ContainsAny(f, `/\`) {
				return fmt.Errorf("%q is not a file name", f)
			}
			if err := os.WriteFile(filepath.Join(tmp, f), data, 0o644); err != nil {
				return err
			}
		}
		return os.WriteFile(filepath.Join(tmp, theme.InstalledFile), theme.InstalledRecord(files), 0o644)
	})
}

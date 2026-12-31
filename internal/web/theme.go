package web

import (
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"strconv"

	"github.com/monbooru/moncore/app/shell"
	"github.com/monbooru/moncore/theme"
	"github.com/monbooru/moncore/webui"
	webFS "github.com/monbooru/monloader/web"
)

var mascotFaces = []string{"lost", "sleep", "panic", "sparkle"}

var assetVersion = webui.AssetVersion(webFS.FS, webui.Static, shell.Static)

// An archive gives every theme it unpacks one mtime, so the ETag names the theme.
func cacheThemeFile(w http.ResponseWriter, t theme.Theme, path, _ string) {
	w.Header().Set("Cache-Control", "private, no-cache")
	if info, err := os.Stat(path); err == nil {
		w.Header().Set("ETag", `"`+url.PathEscape(t.Name)+"-"+filepath.Base(path)+"-"+strconv.FormatInt(info.ModTime().UnixNano(), 10)+`"`)
	}
}

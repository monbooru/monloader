package web

import (
	"io/fs"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"

	"github.com/monbooru/monloader/internal/config"
	"github.com/monbooru/monloader/internal/shared/logx"
	"github.com/monbooru/monloader/internal/shared/webui"
	webFS "github.com/monbooru/monloader/web"
)

const (
	builtinLightDir = "plugins/themes/light"
)

var builtinThemes = []webui.Theme{
	{Name: "dark", Builtin: true},
	{Name: "light", Builtin: true, Path: builtinLightDir + "/theme.css"},
}

var builtinArt = map[string]string{"dark": "/static/", "light": "/static/light/"}

var ownScheme = func() string {
	sheet, _ := fs.ReadFile(webFS.FS, "static/main.css")
	return webui.SheetScheme(sheet, "")
}()

var mascotFaces = []string{"lost", "sleep", "panic", "sparkle"}

func (s *Server) themesDir() string {
	if s.configPath == "" {
		return ""
	}
	dir := filepath.Join(filepath.Dir(s.configPath), "themes")
	if abs, err := filepath.Abs(dir); err == nil {
		return abs
	}
	return dir
}

func (s *Server) seedThemesDir() {
	logNotes(webui.SeedTheme(webFS.FS, builtinLightDir, []string{"theme.css"}, s.themesDir(), "light"))
}

func logNotes(notes []webui.Note) {
	for _, n := range notes {
		logNote(n)
	}
}

func logNote(n webui.Note) {
	if n.Warn {
		logx.Warnf("%s", n.Text)
	} else {
		logx.Infof("%s", n.Text)
	}
}

func (s *Server) themeName() string {
	return strings.TrimSpace(s.cfg.Current().Server.Theme)
}

var assetVersion = webui.AssetVersion(webFS.FS, webui.Static)

func (s *Server) newThemes() *webui.Themes {
	return &webui.Themes{
		Builtin: builtinThemes, Art: builtinArt, Faces: mascotFaces,
		FS: webFS.FS, Own: ownScheme, Version: assetVersion,
		Dir: s.themesDir, Name: s.themeName, Log: logNote,
		Cache: cacheThemeFile,
	}
}

// An archive gives every theme it unpacks one mtime, so the ETag names the theme.
func cacheThemeFile(w http.ResponseWriter, t webui.Theme, path, _ string) {
	w.Header().Set("Cache-Control", "private, no-cache")
	if info, err := os.Stat(path); err == nil {
		w.Header().Set("ETag", `"`+url.PathEscape(t.Name)+"-"+filepath.Base(path)+"-"+strconv.FormatInt(info.ModTime().UnixNano(), 10)+`"`)
	}
}

func (s *Server) settingsThemePost(w http.ResponseWriter, r *http.Request) {
	if err := r.ParseForm(); err != nil {
		http.Error(w, "Bad form data.", http.StatusBadRequest)
		return
	}
	name := strings.TrimSpace(r.FormValue("theme"))
	if name != "" && !slices.ContainsFunc(s.themes.List(), func(t webui.Theme) bool { return t.Name == name }) {
		themeRefused(w, "No theme named "+name+".")
		return
	}
	if err := s.cfg.Update(func(c *config.Config) error {
		c.Server.Theme = name
		return nil
	}); err != nil {
		themeRefused(w, "Could not save: "+err.Error())
		return
	}
	logx.Infof("settings: theme set to %q", name)
	w.Header().Set("HX-Refresh", "true")
	w.WriteHeader(http.StatusNoContent)
}

func (s *Server) settingsThemeRemovePost(w http.ResponseWriter, r *http.Request) {
	if err := r.ParseForm(); err != nil {
		http.Error(w, "Bad form data.", http.StatusBadRequest)
		return
	}
	name := strings.TrimSpace(r.FormValue("theme"))
	if err := s.themes.Remove(name); err != nil {
		themeRefused(w, "Could not remove "+name+": "+err.Error()+".")
		return
	}
	logx.Infof("settings: theme %q removed", name)
	w.Header().Set("HX-Redirect", "/settings?kind=ok&section=themes&msg="+url.QueryEscape("Removed theme "+name+".")+"#themes")
	w.WriteHeader(http.StatusNoContent)
}

// The cluster's buttons swap nothing, and htmx drops an error status.
func themeRefused(w http.ResponseWriter, msg string) {
	retargetFlash(w, "#theme-flash", msg)
}

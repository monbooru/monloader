package web

import (
	"bytes"
	"net/http"
	"time"

	"github.com/monbooru/monloader/internal/shared/webui"
)

// installedThemesBase is where Settings shows each installed theme, as
// <name>/preview, with its <name>/theme.css and <name>/logo.png.
const installedThemesBase = "/settings/themes/"

func (s *Server) installedThemePreview(w http.ResponseWriter, r *http.Request) {
	name, file := r.PathValue("name"), r.PathValue("file")
	if file != "preview" {
		s.themes.ServeNamed(w, r, name, file)
		return
	}
	t, found := webui.FindTheme(s.themes.List(), name)
	if !found {
		http.NotFound(w, r)
		return
	}
	s.render(w, "theme_preview", map[string]any{"Name": t.Name, "App": targetMonloader, "Logo": s.themes.PreviewLogo(t, installedThemesBase)})
}

// themePreview serves a registry theme to the frames that draw it: a page
// per app, and the theme's own sheet and logo beside it.
func (s *Server) themePreview(w http.ResponseWriter, r *http.Request) {
	name, file := r.PathValue("name"), r.PathValue("file")
	t, ok := s.reg.View().Copy.Themes[name]
	if !ok || t.CSS == "" {
		http.NotFound(w, r)
		return
	}
	logo, hasLogo := t.Rest["logo.png"]
	var body []byte
	switch {
	case file == targetMonbooru || file == targetMonloader:
		src := "logo.png"
		if !hasLogo {
			src = "/static/logo.png?v=" + assetVersion
		}
		s.render(w, "theme_preview", map[string]any{"Name": name, "App": file, "Logo": src})
		return
	case file == "theme.css":
		body = []byte(t.CSS)
	case file == "logo.png" && hasLogo:
		body = logo
	default:
		http.NotFound(w, r)
		return
	}
	w.Header().Set("Cache-Control", "private, no-cache")
	w.Header().Set("ETag", `"`+cssSum(body)+`"`)
	http.ServeContent(w, r, file, time.Time{}, bytes.NewReader(body))
}

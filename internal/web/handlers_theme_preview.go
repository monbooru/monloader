package web

import (
	"bytes"
	"net/http"
	"time"

	"github.com/monbooru/monloader/internal/sets"
)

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
		sheet := "/static/main.css"
		if file == targetMonbooru {
			sheet = "/static/preview-monbooru.css"
		}
		s.RenderTemplate(w, "theme_preview", map[string]any{"Name": name, "App": file, "Logo": src, "Sheet": sheet})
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
	w.Header().Set("ETag", `"`+sets.Hash(body)+`"`)
	http.ServeContent(w, r, file, time.Time{}, bytes.NewReader(body))
}

package api

import (
	"cmp"
	"errors"
	"net/http"
	"slices"
	"strings"

	"github.com/monbooru/moncore/httpx"
	"github.com/monbooru/monloader/internal/config"
	"github.com/monbooru/monloader/internal/monbooru"
	"github.com/monbooru/monloader/internal/outcome"
	"github.com/monbooru/monwire"
	"github.com/monbooru/monwire/loader"
	"github.com/monbooru/monwire/send"
)

func (h *Handler) galleryRename(w http.ResponseWriter, r *http.Request) {
	var body loader.GalleryRename
	if !httpx.DecodeJSON(w, r, &body, maxRequestBody) {
		return
	}
	from, to := strings.TrimSpace(body.From), strings.TrimSpace(body.To)
	if from == "" || to == "" {
		httpx.WriteError(w, http.StatusBadRequest, monwire.CodeInvalidRequest, "from and to are required")
		return
	}
	changed := 0
	if err := h.cfg.Update(func(c *config.Config) error {
		changed = c.RenameGallery(from, to)
		return nil
	}); err != nil {
		httpx.WriteError(w, http.StatusInternalServerError, errSaveFailed, err.Error())
		return
	}
	h.queue.RenameGallery(from, to)
	httpx.WriteJSON(w, http.StatusOK, map[string]any{"changed": changed})
}

func (h *Handler) listGalleries(w http.ResponseWriter, r *http.Request) {
	if !h.monbooruReady(w) {
		return
	}
	galleries, err := h.host.Monbooru.ListGalleries(r.Context())
	if err != nil {
		writeMonbooruError(w, r, err)
		return
	}
	httpx.WriteJSON(w, http.StatusOK, send.Galleries{Galleries: galleries})
}

func (h *Handler) listFolders(w http.ResponseWriter, r *http.Request) {
	if !h.monbooruReady(w) {
		return
	}
	q := r.URL.Query()
	page, limit := httpx.PageParams(q.Get("page"), cmp.Or(q.Get("limit"), q.Get("page_size")), send.FolderPageSize, send.FolderPageSize)
	path := strings.TrimSpace(q.Get("path"))
	level, err := h.host.Monbooru.ListFolders(r.Context(), strings.TrimSpace(q.Get("gallery")), path, page, limit)
	if errors.Is(err, monbooru.ErrFolderNotFound) {
		httpx.WriteError(w, http.StatusNotFound, send.CodeFolderNotFound, "folder not found: "+path)
		return
	}
	if err != nil {
		writeMonbooruError(w, r, err)
		return
	}
	httpx.WriteJSON(w, http.StatusOK, level)
}

func (h *Handler) searchFolders(w http.ResponseWriter, r *http.Request) {
	if !h.monbooruReady(w) {
		return
	}
	q := r.URL.Query()
	_, limit := httpx.PageParams("", q.Get("limit"), send.FolderSearchLimit, send.FolderSearchMax)
	found, err := h.host.Monbooru.SearchFolders(r.Context(), strings.TrimSpace(q.Get("gallery")), q.Get("q"), limit)
	if err != nil {
		writeMonbooruError(w, r, err)
		return
	}
	httpx.WriteJSON(w, http.StatusOK, send.FolderSearch{Results: found})
}

// Read off the settings alone, so it answers with monbooru down too. Only
// sites setting a gallery or folder are listed; the rest take the defaults.
func (h *Handler) defaults(w http.ResponseWriter, r *http.Request) {
	c := h.cfg.Current()
	sites := []send.SiteDefault{}
	for _, s := range c.Sites {
		if s.Gallery != "" || s.Folder != "" {
			sites = append(sites, send.SiteDefault{Name: s.Name, Gallery: s.Gallery, Folder: s.Folder})
		}
	}
	slices.SortFunc(sites, func(a, b send.SiteDefault) int { return strings.Compare(a.Name, b.Name) })
	out := send.Defaults{Gallery: c.Monbooru.DefaultGallery, Folder: c.Downloader.DefaultFolder, Sites: sites}
	if raw := r.URL.Query().Get("url"); strings.TrimSpace(raw) != "" {
		site := h.mapper.SiteOfURL(raw)
		out.Site = &site
	}
	httpx.WriteJSON(w, http.StatusOK, out)
}

// A 502 either way: monloader is up, the monbooru behind it is not, or it
// refused (an unknown gallery among the reasons).
func writeMonbooruError(w http.ResponseWriter, r *http.Request, err error) {
	if r.Context().Err() != nil {
		return
	}
	code, msg := send.CodeMonbooruRejected, err.Error()
	var ce *outcome.CodedError
	if errors.As(err, &ce) {
		code, msg = ce.Code, ce.Msg
	}
	httpx.WriteError(w, http.StatusBadGateway, code, msg)
}

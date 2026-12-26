package api

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"slices"
	"strings"
	"time"

	"github.com/monbooru/moncore/httpx"
	"github.com/monbooru/monloader/internal/config"
	"github.com/monbooru/monloader/internal/gdl"
	"github.com/monbooru/monloader/internal/mapping"
	"github.com/monbooru/monwire"
	"github.com/monbooru/monwire/send"
)

func (h *Handler) fill(e *send.Site) {
	e.Name = h.catalog.Supported()[e.Category].Name
	v := h.siteView(e.Category)
	e.Auth, e.Hosts, e.Kind = v.Auth, v.Hosts, v.Kind
	e.Curated, e.CustomProfile, e.Configured = v.Curated, v.CustomProfile, v.Configured
}

func (h *Handler) siteView(category string) mapping.SiteView {
	return h.mapper.SiteView(category, h.catalog.Supported()[category].Auth)
}

func (h *Handler) listSites(w http.ResponseWriter, r *http.Request) {
	q := strings.ToLower(strings.TrimSpace(r.URL.Query().Get("q")))
	extractors, supported := h.catalog.Extractors(), h.catalog.Supported()
	out := make([]send.Site, 0, len(extractors))
	named := make(map[string]bool)
	for _, ex := range extractors {
		if ex.Category == "" {
			continue
		}
		named[ex.Category] = true
		if q != "" && !mapping.MatchesQuery(q, ex.Category, ex.Subcategory, supported[ex.Category].Name) {
			continue
		}
		e := send.Site{Category: ex.Category, Subcategory: ex.Subcategory, Example: ex.Example}
		h.fill(&e)
		out = append(out, e)
	}
	// --list-extractors lists a multi-instance family under a blank
	// category with one example host, so a curated instance like
	// aibooru.online appears only through its profile.
	for _, cat := range h.mapper.CuratedCategories() {
		if named[cat] {
			continue
		}
		if q != "" && !mapping.MatchesQuery(q, cat, supported[cat].Name) {
			continue
		}
		if p, ok := h.mapper.Lookup(cat); ok {
			e := send.Site{Category: cat, Example: p.Example}
			h.fill(&e)
			out = append(out, e)
		}
	}
	slices.SortStableFunc(out, func(a, b send.Site) int {
		return cmp.Or(
			cmp.Compare(boolRank(b.Curated), boolRank(a.Curated)),
			cmp.Compare(a.Category, b.Category),
			cmp.Compare(a.Subcategory, b.Subcategory))
	})
	httpx.WriteJSON(w, http.StatusOK, send.Sites{Sites: out, Total: len(out)})
}

func boolRank(b bool) int {
	if b {
		return 1
	}
	return 0
}

type siteProbe struct {
	gdl.ProbeResult
	MissingCredential string `json:"missing_credential,omitempty"`
}

func (h *Handler) testSite(w http.ResponseWriter, r *http.Request) {
	name := r.PathValue("name")

	probeURL := strings.TrimSpace(r.URL.Query().Get("url"))
	if probeURL == "" && r.Body != nil {
		var body struct {
			URL string `json:"url"`
		}
		err := json.NewDecoder(http.MaxBytesReader(w, r.Body, maxRequestBody)).Decode(&body)
		if err != nil && !errors.Is(err, io.EOF) {
			httpx.RefuseJSONBody(w, err, maxRequestBody)
			return
		}
		probeURL = strings.TrimSpace(body.URL)
	}
	probeURL = config.NormalizeURL(probeURL)
	if probeURL != "" && !config.IsHTTPURL(probeURL) {
		// It becomes a gallery-dl argument, where a leading dash would
		// read as an option.
		httpx.WriteError(w, http.StatusBadRequest, monwire.CodeInvalidRequest, "url must be an http(s) URL")
		return
	}
	example := h.mapper.ExampleURL(name, h.catalog.ExampleFor(name))
	if probeURL == "" {
		probeURL = example
	}
	if probeURL == "" {
		httpx.WriteError(w, http.StatusNotFound, monwire.CodeNotFound, "no example URL for site "+name+"; supply a url")
		return
	}

	ctx, cancel := context.WithTimeout(r.Context(), 30*time.Second)
	defer cancel()
	res, err := h.runner.Probe(ctx, probeURL)
	if err != nil {
		httpx.WriteError(w, http.StatusInternalServerError, monwire.CodeInternal, err.Error())
		return
	}
	out := siteProbe{ProbeResult: res}
	if res.Status == gdl.ProbeOK {
		if example != "" {
			h.siteState.Reached(name, time.Now())
		}
	} else if v := h.siteView(name); v.NeedsCredential {
		out.MissingCredential = v.Login
	}
	httpx.WriteJSON(w, http.StatusOK, out)
}

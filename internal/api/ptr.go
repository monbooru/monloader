package api

import (
	"cmp"
	"fmt"
	"net/http"
	"slices"
	"strconv"
	"strings"

	"github.com/monbooru/moncore/httpx"
	"github.com/monbooru/moncore/webui"
	"github.com/monbooru/monloader/internal/config"
	"github.com/monbooru/monloader/internal/contrib"
	"github.com/monbooru/monloader/internal/mapping"
	"github.com/monbooru/monloader/internal/ptr"
	"github.com/monbooru/monloader/internal/queue"
	"github.com/monbooru/monwire"
	"github.com/monbooru/monwire/loader"
	"github.com/monbooru/monwire/send"
)

// Per range, and it caps the rows answered, not the walk: a substring query
// still scans its namespace.
const tagSearchScanCap = 200

// No ptrReady gate: monbooru's capability check needs an answer in every state.
func (h *Handler) ptrStatus(w http.ResponseWriter, r *http.Request) {
	httpx.WriteJSON(w, http.StatusOK, h.ptr.Status().Wire())
}

// Not caught up is refused too: a half-built index would hand over a
// partial tag set the caller mirrors as the whole answer.
func (h *Handler) ptrReady(w http.ResponseWriter) bool {
	if !h.contribGate(w) {
		return false
	}
	if !h.ptr.CaughtUp() {
		httpx.WriteError(w, http.StatusConflict, send.CodePTRSyncing, "the ptr index is not fully synced yet")
		return false
	}
	return true
}

func (h *Handler) ptrTags(w http.ResponseWriter, r *http.Request) {
	if !h.ptrReady(w) {
		return
	}
	var body loader.PTRTagsRequest
	if !httpx.DecodeJSON(w, r, &body, maxRequestBody) {
		return
	}
	if len(body.Tags) == 0 {
		httpx.WriteError(w, http.StatusBadRequest, monwire.CodeInvalidRequest, "tags must not be empty")
		return
	}
	if len(body.Tags) > loader.MaxPTRTags {
		httpx.WriteError(w, http.StatusBadRequest, monwire.CodeInvalidRequest, "too many tags in one request")
		return
	}

	candidates := map[string][]string{}
	var all []string
	for _, t := range body.Tags {
		cands := mapping.PTRNamespacesFor(t)
		candidates[t] = cands
		all = append(all, cands...)
	}
	graph, err := h.ptr.TagGraph(r.Context(), all)
	if err != nil {
		if r.Context().Err() != nil {
			return
		}
		httpx.WriteError(w, http.StatusInternalServerError, monwire.CodeInternal, err.Error())
		return
	}

	results := make(map[string]loader.PTRTagInfo, len(body.Tags))
	for _, t := range body.Tags {
		results[t] = resolveTagInfo(t, candidates[t], graph)
	}
	httpx.WriteJSON(w, http.StatusOK, loader.PTRTagsResponse{Results: results})
}

func (h *Handler) ptrTagSearch(w http.ResponseWriter, r *http.Request) {
	if !h.ptrReady(w) {
		return
	}
	q := strings.TrimSpace(r.URL.Query().Get("q"))
	if q == "" {
		httpx.WriteError(w, http.StatusBadRequest, monwire.CodeInvalidRequest, "q must not be empty")
		return
	}
	limit := loader.PTRSearchLimit
	if raw := r.URL.Query().Get("limit"); raw != "" {
		n, err := strconv.Atoi(raw)
		if err != nil || n < 1 || n > loader.MaxPTRSearchLimit {
			httpx.WriteError(w, http.StatusBadRequest, monwire.CodeInvalidRequest, "limit must be 1.."+strconv.Itoa(loader.MaxPTRSearchLimit))
			return
		}
		limit = n
	}
	mode := r.URL.Query().Get("mode")
	if mode != "" && mode != "prefix" && mode != loader.SearchContains {
		httpx.WriteError(w, http.StatusBadRequest, monwire.CodeInvalidRequest, "mode must be prefix or contains")
		return
	}
	ranges, ok := tagSearchRanges(q, mode == loader.SearchContains)
	if !ok {
		httpx.WriteError(w, http.StatusBadRequest, loader.CodeNamespaceRequired,
			"matching anywhere in the name needs a category: prefix to bound the scan")
		return
	}

	matches, truncated, err := h.ptr.SearchTags(r.Context(), ranges, tagSearchScanCap)
	if err != nil {
		if r.Context().Err() != nil {
			return
		}
		httpx.WriteError(w, http.StatusInternalServerError, monwire.CodeInternal, err.Error())
		return
	}
	clusters, more := renderTagClusters(q, matches, limit)
	httpx.WriteJSON(w, http.StatusOK, loader.PTRSearchResponse{Clusters: clusters, Truncated: truncated || more})
}

// A substring query with no namespace is refused: the whole tag table is
// too big to walk.
func tagSearchRanges(q string, contains bool) ([]ptr.TagRange, bool) {
	spellings := mapping.PTRSpellingsFor(q)
	if !contains {
		ranges := make([]ptr.TagRange, 0, len(spellings))
		for _, sp := range spellings {
			ranges = append(ranges, ptr.TagRange{Prefix: sp.Full})
		}
		return ranges, true
	}
	var ranges []ptr.TagRange
	at := map[string]int{}
	for _, sp := range spellings {
		if sp.Namespace == "" {
			return nil, false
		}
		i, ok := at[sp.Namespace]
		if !ok {
			i = len(ranges)
			at[sp.Namespace] = i
			ranges = append(ranges, ptr.TagRange{Prefix: sp.Namespace})
		}
		ranges[i].Contains = append(ranges[i].Contains, sp.Subtag)
	}
	return ranges, len(ranges) > 0
}

// Clusters that carry relations rank first: that floats the real cluster
// above near-misses sharing its stem.
func renderTagClusters(queried string, matches []ptr.TagMatch, limit int) (rows []loader.PTRCluster, more bool) {
	out := make([]loader.PTRCluster, 0, len(matches))
	at := map[string]int{}
	for _, m := range matches {
		c, ok := renderTagCluster(m)
		if !ok {
			continue
		}
		// Raw ideals differing only by the underscore-space fold project
		// to one monbooru name, and the caller could not tell two rows
		// under it apart.
		if i, seen := at[c.Ideal]; seen {
			out[i] = mergeTagCluster(out[i], c)
			continue
		}
		at[c.Ideal] = len(out)
		out = append(out, c)
	}
	slices.SortStableFunc(out, func(a, b loader.PTRCluster) int {
		return cmp.Or(
			cmp.Compare(boolRank(b.Ideal == queried), boolRank(a.Ideal == queried)),
			cmp.Compare(boolRank(relations(b) > 0), boolRank(relations(a) > 0)),
			cmp.Compare(len(a.Ideal), len(b.Ideal)),
			cmp.Compare(a.Ideal, b.Ideal))
	})
	if len(out) > limit {
		return out[:limit], true
	}
	return out, false
}

func relations(c loader.PTRCluster) int {
	return c.Aliases + c.Implications + c.ImpliedBy
}

func mergeTagCluster(into, from loader.PTRCluster) loader.PTRCluster {
	for _, n := range from.Matched {
		if !slices.Contains(into.Matched, n) {
			into.Matched = append(into.Matched, n)
		}
	}
	into.Aliases = max(into.Aliases, from.Aliases)
	into.Implications = max(into.Implications, from.Implications)
	into.ImpliedBy = max(into.ImpliedBy, from.ImpliedBy)
	return into
}

func renderTagCluster(m ptr.TagMatch) (loader.PTRCluster, bool) {
	ideal := mapping.MapPTRTag(m.Ideal)
	if ideal == "" {
		return loader.PTRCluster{}, false
	}
	c := loader.PTRCluster{Ideal: ideal, Matched: []string{}, Aliases: m.Aliases, Implications: m.Implications, ImpliedBy: m.ImpliedBy}
	for _, raw := range m.Matched {
		if name := mapping.MapPTRTag(raw); name != "" && !slices.Contains(c.Matched, name) {
			c.Matched = append(c.Matched, name)
		}
	}
	return c, true
}

func (h *Handler) ptrLookup(w http.ResponseWriter, r *http.Request) {
	if !h.ptrReady(w) {
		return
	}
	var body loader.PTRLookupRequest
	if !httpx.DecodeJSON(w, r, &body, maxRequestBody) {
		return
	}
	if len(body.Images) == 0 {
		httpx.WriteError(w, http.StatusBadRequest, monwire.CodeInvalidRequest, "images must not be empty")
		return
	}
	if len(body.Images) > loader.MaxPTRHashes {
		httpx.WriteError(w, http.StatusBadRequest, monwire.CodeInvalidRequest, "too many images in one request")
		return
	}

	results, withheld := map[string][]string{}, map[string][]string{}
	var matched []queue.Item
	for _, img := range body.Images {
		if r.Context().Err() != nil {
			return
		}
		if img.ImageID <= 0 {
			httpx.WriteError(w, http.StatusBadRequest, monwire.CodeInvalidRequest, "each image_id is required")
			return
		}
		if !config.IsHexHash(img.SHA256, 64) {
			httpx.WriteError(w, http.StatusBadRequest, monwire.CodeInvalidRequest, "each sha256 must be 64 hex characters")
			return
		}
		raw, ok, err := h.ptr.TagsForHash(strings.ToLower(img.SHA256))
		if err != nil {
			httpx.WriteError(w, http.StatusInternalServerError, monwire.CodeInternal, err.Error())
			return
		}
		if !ok {
			continue
		}
		if _, skip := h.mapper.PTRBlacklisted(raw); skip {
			continue
		}
		tags, held := h.mapper.MapPTRWithheld(raw)
		if len(tags) == 0 {
			continue
		}
		results[img.SHA256] = tags
		if len(held) > 0 {
			withheld[img.SHA256] = held
		}
		matched = append(matched, queue.Item{
			PostID:     fmt.Sprintf("%d tag%s", len(tags), webui.Plural(len(tags), "", "s")),
			Status:     send.ItemDone,
			Outcome:    send.OutcomeMatched,
			MonbooruID: img.ImageID,
		})
	}
	h.queue.RecordPTRLookup(body.Gallery, body.Scheduled, len(body.Images), matched)
	httpx.WriteJSON(w, http.StatusOK, loader.PTRLookupResponse{
		Index:              h.ptr.Status().Progress.UpdateIndex,
		Results:            results,
		WithheldTags:       withheld,
		WithheldCategories: h.mapper.WithheldCategoriesFor(config.SitePTR),
	})
}

// A verbatim spelling can sit in the index as an orphan while the
// space-joined form carries the cluster, so a connected candidate beats
// an earlier bare hit.
func resolveTagInfo(queried string, candidates []string, graph map[string]ptr.TagInfo) loader.PTRTagInfo {
	var fallback *loader.PTRTagInfo
	for _, c := range candidates {
		info, ok := graph[c]
		if !ok || !info.Known {
			continue
		}
		rendered := renderTagInfo(queried, info)
		if tagInfoEmpty(rendered) {
			continue
		}
		if info.Ideal != c || len(info.Aliases)+len(info.Implications)+len(info.ImpliedBy) > 0 {
			return rendered
		}
		if fallback == nil {
			fallback = &rendered
		}
	}
	if fallback != nil {
		return *fallback
	}
	return loader.PTRTagInfo{Known: false}
}

// An answer that projects to nothing counts as unknown: known would
// promise a graph the caller then finds empty.
func tagInfoEmpty(t loader.PTRTagInfo) bool {
	return t.Ideal == "" && len(t.Aliases)+len(t.Implications)+len(t.ImpliedBy) == 0
}

func renderTagInfo(queried string, info ptr.TagInfo) loader.PTRTagInfo {
	return loader.PTRTagInfo{
		Known:        true,
		Ideal:        mapping.MapPTRTag(info.Ideal),
		Aliases:      dropTag(mapping.MapPTRTags(info.Aliases), queried),
		Implications: dropTag(mapping.MapPTRTags(info.Implications), queried),
		ImpliedBy:    dropTag(mapping.MapPTRTags(info.ImpliedBy), queried),
	}
}

func dropTag(tags []string, queried string) []string {
	return slices.DeleteFunc(tags, func(t string) bool { return t == queried })
}

// The repository's 400 here is its account-creation velocity limit, not a
// malformed request.
func (h *Handler) ptrAccountCreate(w http.ResponseWriter, r *http.Request) {
	if !h.ptr.Enabled() {
		httpx.WriteError(w, http.StatusConflict, send.CodePTRUnavailable, "the ptr backend is not enabled")
		return
	}
	if h.ptr.HasPersonalKey() {
		httpx.WriteError(w, http.StatusConflict, errAccountExists, "a personal account key is already set")
		return
	}
	failure := contrib.CreateAccount(r.Context(), h.ptr, func(key string) error {
		return h.cfg.Update(func(c *config.Config) error {
			c.PTR.AccessKey = key
			return nil
		})
	})
	if failure != nil {
		switch failure.Kind {
		case contrib.AccountVelocity:
			httpx.WriteError(w, http.StatusServiceUnavailable, errPTRVelocity, failure.Msg)
		case contrib.AccountExists:
			httpx.WriteError(w, http.StatusConflict, errAccountExists, failure.Msg)
		case contrib.AccountNotSaved:
			httpx.WriteError(w, http.StatusInternalServerError, errSaveFailed, failure.Msg)
		default:
			httpx.WriteError(w, http.StatusBadGateway, errPTRError, failure.Msg)
		}
		return
	}
	httpx.WriteJSON(w, http.StatusOK, map[string]any{"created": true})
}

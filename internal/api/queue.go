package api

import (
	"context"
	"errors"
	"net/http"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/monbooru/moncore/httpx"
	"github.com/monbooru/monloader/internal/config"
	"github.com/monbooru/monloader/internal/queue"
	"github.com/monbooru/monwire"
	"github.com/monbooru/monwire/loader"
	"github.com/monbooru/monwire/send"
)

const maxWaitSeconds = 60

func (h *Handler) monbooruReady(w http.ResponseWriter) bool {
	m := h.cfg.Current().Monbooru
	if m.APIURL == "" {
		httpx.WriteError(w, http.StatusConflict, send.CodeMonbooruUnconfigured,
			"monbooru is not configured - set its connection in monloader's settings")
		return false
	}
	if m.Unconfigured() {
		httpx.WriteError(w, http.StatusConflict, send.CodeMonbooruUnconfigured,
			"monbooru is not paired - connect it in monloader's settings")
		return false
	}
	if m.Paused {
		httpx.WriteError(w, http.StatusConflict, send.CodeMonbooruPaused,
			"the monbooru link is paused - resume it from the light in monloader's footer")
		return false
	}
	return true
}

func (h *Handler) enqueue(w http.ResponseWriter, r *http.Request) {
	if !h.monbooruReady(w) {
		return
	}
	var body send.Enqueue
	if !httpx.DecodeJSON(w, r, &body, maxRequestBody) {
		return
	}
	body.URL = config.NormalizeURL(strings.TrimSpace(body.URL))
	if body.URL == "" {
		httpx.WriteError(w, http.StatusBadRequest, monwire.CodeInvalidRequest, "url is required")
		return
	}
	md5, isHash := strings.CutPrefix(strings.ToLower(body.URL), "md5:")
	if isHash && !config.IsHexHash(md5, 32) {
		httpx.WriteError(w, http.StatusBadRequest, monwire.CodeInvalidRequest, "md5: must carry a 32-hex hash")
		return
	}
	if !isHash && !config.IsHTTPURL(body.URL) {
		httpx.WriteError(w, http.StatusBadRequest, monwire.CodeInvalidRequest, "url must be an http(s) URL")
		return
	}

	opts := queue.Options{}
	if body.Options != nil {
		opts.Gallery = body.Options.Gallery
		if !config.IsRelativeFolder(body.Options.Folder) {
			httpx.WriteError(w, http.StatusBadRequest, monwire.CodeInvalidRequest, "folder must be a relative path with no .. segment")
			return
		}
		opts.Folder = body.Options.Folder
		// Zero is indistinguishable from omitted, so it means no override.
		if body.Options.MaxItems < 0 {
			httpx.WriteError(w, http.StatusBadRequest, monwire.CodeInvalidRequest, "max_items must not be negative")
			return
		}
		opts.MaxItems = body.Options.MaxItems
		if body.Options.PageURL != "" && !config.IsHTTPURL(body.Options.PageURL) {
			httpx.WriteError(w, http.StatusBadRequest, monwire.CodeInvalidRequest, "page_url must be an http(s) URL")
			return
		}
		opts.PageURL = body.Options.PageURL
		if len(body.Options.Tags) > queue.MaxOptionTags {
			httpx.WriteError(w, http.StatusBadRequest, monwire.CodeInvalidRequest,
				"at most "+strconv.Itoa(queue.MaxOptionTags)+" tags")
			return
		}
		opts.Tags = body.Options.Tags
		if utf8.RuneCountInString(body.Options.Commentary) > loader.MaxCommentary {
			httpx.WriteError(w, http.StatusBadRequest, monwire.CodeInvalidRequest,
				"commentary must be "+strconv.Itoa(loader.MaxCommentary)+" characters or less")
			return
		}
		opts.Commentary = body.Options.Commentary
		if utf8.RuneCountInString(body.Options.Source) > loader.MaxSourceLabel {
			httpx.WriteError(w, http.StatusBadRequest, monwire.CodeInvalidRequest,
				"source must be "+strconv.Itoa(loader.MaxSourceLabel)+" characters or less")
			return
		}
		opts.Source = body.Options.Source
		if err := loader.ValidateVia(body.Options.Via); err != nil {
			httpx.WriteError(w, http.StatusBadRequest, monwire.CodeInvalidRequest, err.Error())
			return
		}
		opts.Via = body.Options.Via
	}

	wait := waitSeconds(r)
	if wait > 0 {
		// A wait jumps ahead of bulk jobs to stay responsive under one
		// worker. Size is unknown until the job resolves, so every wait
		// takes the lane.
		opts.Priority = true
	}

	var id int64
	if isHash {
		id = h.queue.EnqueueHashImport(md5, opts)
	} else {
		id = h.queue.Enqueue(body.URL, opts)
	}

	if wait > 0 {
		ctx, cancel := context.WithTimeout(r.Context(), time.Duration(wait)*time.Second)
		defer cancel()
		if job, err := h.queue.Wait(ctx, id); err == nil {
			httpx.WriteJSON(w, http.StatusOK, job.Wire())
			return
		}
	}
	httpx.WriteJSON(w, http.StatusAccepted, send.JobAccepted{JobID: id})
}

func enqueueImageJob(enqueue func(imageID int64, gallery, url string) int64) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		var body loader.ImageJobRequest
		if !httpx.DecodeJSON(w, r, &body, maxRequestBody) {
			return
		}
		if body.ImageID <= 0 {
			httpx.WriteError(w, http.StatusBadRequest, monwire.CodeInvalidRequest, "image_id is required")
			return
		}
		body.URL = config.NormalizeURL(strings.TrimSpace(body.URL))
		if !config.IsHTTPURL(body.URL) {
			httpx.WriteError(w, http.StatusBadRequest, monwire.CodeInvalidRequest, "url must be an http(s) URL")
			return
		}
		httpx.WriteJSON(w, http.StatusAccepted, send.JobAccepted{JobID: enqueue(body.ImageID, body.Gallery, body.URL)})
	}
}

func (h *Handler) lookup(w http.ResponseWriter, r *http.Request) {
	var body loader.LookupRequest
	if !httpx.DecodeJSON(w, r, &body, maxRequestBody) {
		return
	}
	if body.ImageID <= 0 {
		httpx.WriteError(w, http.StatusBadRequest, monwire.CodeInvalidRequest, "image_id is required")
		return
	}
	switch body.Backend {
	case loader.LookupBooru:
		if !config.IsHexHash(body.MD5, 32) {
			httpx.WriteError(w, http.StatusBadRequest, monwire.CodeInvalidRequest, "the booru backend needs a 32-hex md5")
			return
		}
	case loader.LookupPTR:
		if !config.IsHexHash(body.SHA256, 64) {
			httpx.WriteError(w, http.StatusBadRequest, monwire.CodeInvalidRequest, "the ptr backend needs a 64-hex sha256")
			return
		}
		if !h.ptrReady(w) {
			return
		}
	case loader.LookupAll:
		// A disabled PTR is no conflict here: the job runs the booru walk
		// alone.
		if !config.IsHexHash(body.MD5, 32) {
			httpx.WriteError(w, http.StatusBadRequest, monwire.CodeInvalidRequest, "the all backend needs a 32-hex md5")
			return
		}
		if h.ptr.Enabled() && !config.IsHexHash(body.SHA256, 64) {
			httpx.WriteError(w, http.StatusBadRequest, monwire.CodeInvalidRequest, "the all backend needs a 64-hex sha256 while the ptr is enabled")
			return
		}
		if body.SHA256 != "" && !config.IsHexHash(body.SHA256, 64) {
			httpx.WriteError(w, http.StatusBadRequest, monwire.CodeInvalidRequest, "sha256 must be 64 hex characters")
			return
		}
	default:
		httpx.WriteError(w, http.StatusBadRequest, monwire.CodeInvalidRequest, "backend must be \"booru\", \"ptr\", or \"all\"")
		return
	}
	if body.Budgeted && !h.queue.TakeLookupBudget() {
		// Authoritative: monbooru keeps no count of its own and stops its
		// nightly walk on this answer.
		httpx.WriteError(w, http.StatusTooManyRequests, errBudgetExhausted,
			"today's scheduled-lookup budget is spent")
		return
	}
	id := h.queue.EnqueueLookup(body.ImageID, body.Gallery, body.Backend,
		strings.ToLower(body.MD5), strings.ToLower(body.SHA256), body.Background, body.Budgeted)
	httpx.WriteJSON(w, http.StatusAccepted, send.JobAccepted{JobID: id})
}

func (h *Handler) lookupStatus(w http.ResponseWriter, r *http.Request) {
	limit, left, resets := h.queue.LookupBudget()
	sources := h.mapper.LookupChain()
	chain := make([]string, 0, len(sources))
	for _, src := range sources {
		if h.mapper.SourceQueryable(src, h.host.SimMissing) {
			chain = append(chain, src.Name)
		}
	}
	httpx.WriteJSON(w, http.StatusOK, map[string]any{
		"daily_budget": limit,
		"left_today":   left,
		"resets_at":    resets.Unix(),
		"chain":        chain,
	})
}

func waitSeconds(r *http.Request) int {
	v := r.URL.Query().Get("wait")
	if v == "" {
		return 0
	}
	n, err := strconv.Atoi(v)
	if err != nil || n < 0 {
		return 0
	}
	return min(n, maxWaitSeconds)
}

func (h *Handler) listJobs(w http.ResponseWriter, r *http.Request) {
	page, limit := httpx.PageParams(r.URL.Query().Get("page"), r.URL.Query().Get("limit"), 50, 200)
	status := send.JobState(r.URL.Query().Get("status"))
	if status != "" && !queue.ValidJobStatus(status) {
		httpx.WriteError(w, http.StatusBadRequest, monwire.CodeInvalidRequest, "unknown status filter")
		return
	}
	jobs, total := h.queue.List(queue.ListOptions{
		Status: status,
		Limit:  limit,
		Page:   page,
	})
	out := send.Jobs{Page: page, Limit: limit, Total: total, Paused: h.queue.Paused()}
	if jobs != nil {
		out.Jobs = make([]send.Job, len(jobs))
		for i, j := range jobs {
			out.Jobs[i] = j.Wire()
		}
	}
	httpx.WriteJSON(w, http.StatusOK, out)
}

func setPaused(op func(), paused bool) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		op()
		httpx.WriteJSON(w, http.StatusOK, map[string]any{"paused": paused})
	}
}

func (h *Handler) getJob(w http.ResponseWriter, r *http.Request) {
	id, ok := httpx.PathInt64(w, r, "id")
	if !ok {
		return
	}
	job, err := h.queue.Get(id)
	if err != nil {
		httpx.WriteError(w, http.StatusNotFound, monwire.CodeNotFound, "job not found")
		return
	}
	httpx.WriteJSON(w, http.StatusOK, job.Wire())
}

// Every action queues work, so each is held while monbooru is not ready;
// the gate goes ahead of the id parse.
func (h *Handler) jobAction(action func(id int64) (int64, error)) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		if !h.monbooruReady(w) {
			return
		}
		id, ok := httpx.PathInt64(w, r, "id")
		if !ok {
			return
		}
		jobID, err := action(id)
		if err != nil {
			if errors.Is(err, queue.ErrNotFound) {
				httpx.WriteError(w, http.StatusNotFound, monwire.CodeNotFound, "job not found")
				return
			}
			httpx.WriteError(w, http.StatusConflict, monwire.CodeConflict, err.Error())
			return
		}
		httpx.WriteJSON(w, http.StatusAccepted, send.JobAccepted{JobID: jobID})
	}
}

func (h *Handler) retryJob(w http.ResponseWriter, r *http.Request) {
	h.jobAction(func(id int64) (int64, error) {
		return id, h.queue.Retry(id, r.URL.Query().Get("force") == "1")
	})(w, r)
}

// The whole continue-series goes, so clearing a collapsed row drops every
// window.
func (h *Handler) deleteJob(w http.ResponseWriter, r *http.Request) {
	id, ok := httpx.PathInt64(w, r, "id")
	if !ok {
		return
	}
	if err := h.queue.CancelSeries(id); err != nil {
		httpx.WriteError(w, http.StatusNotFound, monwire.CodeNotFound, "job not found")
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

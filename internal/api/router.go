package api

import (
	"context"
	"net/http"

	appconfig "github.com/monbooru/moncore/app/config"
	"github.com/monbooru/moncore/app/shell"
	"github.com/monbooru/monloader/internal/config"
	"github.com/monbooru/monloader/internal/contrib"
	"github.com/monbooru/monloader/internal/gdl"
	"github.com/monbooru/monloader/internal/mapping"
	"github.com/monbooru/monloader/internal/ptr"
	"github.com/monbooru/monloader/internal/queue"
	"github.com/monbooru/monloader/internal/sitestate"
	"github.com/monbooru/monwire"
	"github.com/monbooru/monwire/send"
)

type PTRService interface {
	contrib.Service
	TagGraph(ctx context.Context, names []string) (map[string]ptr.TagInfo, error)
	SearchTags(ctx context.Context, ranges []ptr.TagRange, scanCap int) ([]ptr.TagMatch, bool, error)
	TagsForHash(hashHex string) (tags []string, ok bool, err error)
}

// Clients reach monbooru only through monloader, so these lists are passed
// on as monbooru answers them.
type MonbooruLister interface {
	ListGalleries(ctx context.Context) ([]send.Gallery, error)
	ListFolders(ctx context.Context, gallery, path string, page, limit int) (send.FolderPage, error)
	SearchFolders(ctx context.Context, gallery, q string, limit int) ([]send.Folder, error)
}

type Host struct {
	SimMissing func(service string) (string, bool)
	Monbooru   MonbooruLister
}

type Handler struct {
	queue     *queue.Queue
	runner    gdl.Runner
	mapper    *mapping.Mapper
	cfg       *appconfig.Provider[config.Config]
	catalog   *gdl.Catalog
	version   string
	siteState *sitestate.Tracker
	ptr       PTRService
	host      Host
}

func New(q *queue.Queue, runner gdl.Runner, mapper *mapping.Mapper, cfg *appconfig.Provider[config.Config], catalog *gdl.Catalog, version string, siteState *sitestate.Tracker, ptrSvc PTRService, host Host) *Handler {
	return &Handler{
		queue:     q,
		runner:    runner,
		mapper:    mapper,
		cfg:       cfg,
		catalog:   catalog,
		version:   version,
		siteState: siteState,
		ptr:       ptrSvc,
		host:      host,
	}
}

// Guard is the frame's guard of this API: its CORS, then the token.
var Guard = shell.Guard{
	CORS:  func(w http.ResponseWriter, r *http.Request) bool { SetCORS(w, r); return true },
	Scope: scopeForMethod,
}

// Mounting from endpoints(), which also builds the OpenAPI document,
// keeps every route documented.
func (h *Handler) Mount(rt *shell.Routes) {
	for _, e := range h.endpoints() {
		pattern := e.Method + " " + e.Path
		if e.Path == monwire.PathAPI {
			pattern += "{$}"
		}
		switch {
		case e.Frame:
		case e.Handler == nil:
			panic("api: no handler for " + pattern)
		case e.NoAuth:
			rt.Unguarded(pattern, e.Handler)
		case e.ReadScope:
			rt.API(pattern, monwire.ScopeRead, e.Handler)
		default:
			rt.API(pattern, "", e.Handler)
		}
	}

	rt.Unguarded("OPTIONS /api/v1/", func(w http.ResponseWriter, r *http.Request) {
		SetCORS(w, r)
		w.WriteHeader(http.StatusNoContent)
	})
}

func scopeForMethod(method string) string {
	if method == http.MethodPost || method == http.MethodDelete {
		return monwire.ScopeWrite
	}
	return monwire.ScopeRead
}

// Any Origin is reflected: the bearer token, not CORS, is the gate.
func SetCORS(w http.ResponseWriter, r *http.Request) {
	origin := r.Header.Get("Origin")
	if origin == "" {
		origin = "*"
	}
	w.Header().Set("Access-Control-Allow-Origin", origin)
	w.Header().Set("Access-Control-Allow-Methods", "GET, POST, DELETE, OPTIONS")
	w.Header().Set("Access-Control-Allow-Headers", "Authorization, Content-Type")
	w.Header().Set("Vary", "Origin")
}

// Sized for the largest legitimate body, a bulk contribution confirm's
// tag lists.
const maxRequestBody = 1 << 20

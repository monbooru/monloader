package web

import (
	"context"
	"errors"
	"fmt"
	"html/template"
	"io/fs"
	"maps"
	"net/http"
	"reflect"
	"strconv"
	"strings"
	"sync"
	"time"

	appconfig "github.com/monbooru/moncore/app/config"
	"github.com/monbooru/moncore/app/link"
	"github.com/monbooru/moncore/app/shell"
	"github.com/monbooru/moncore/logx"
	"github.com/monbooru/moncore/session"
	"github.com/monbooru/moncore/webui"
	"github.com/monbooru/monloader/internal/api"
	"github.com/monbooru/monloader/internal/config"
	"github.com/monbooru/monloader/internal/gdl"
	"github.com/monbooru/monloader/internal/mapping"
	"github.com/monbooru/monloader/internal/monbooru"
	"github.com/monbooru/monloader/internal/outcome"
	"github.com/monbooru/monloader/internal/ptr"
	"github.com/monbooru/monloader/internal/queue"
	"github.com/monbooru/monloader/internal/registry"
	"github.com/monbooru/monloader/internal/similarity"
	"github.com/monbooru/monloader/internal/sitestate"
	webFS "github.com/monbooru/monloader/web"
	"github.com/monbooru/monwire"
	"github.com/monbooru/monwire/send"
)

// Set at build time with -ldflags -X; DocURL is read from DOC.md.
var (
	Version = "dev"
	RepoURL = "https://github.com/monbooru/monloader"
	DocURL  = "https://monbooru.github.io/mondocs/addons/monloader/index.html"
)

// Package names the artifact kind (docker, flatpak, ...), also set with
// -ldflags -X.
var Package = "source"

type Server struct {
	*shell.Server[config.Config]

	// Not derived from configPath: the desktop profile keeps state apart
	// from the config.
	stateDir string
	workRoot string

	ask    *link.Ask
	answer *link.Answer
	watch  *link.Watch

	queue     *queue.Queue
	client    *monbooru.Client
	runner    gdl.Runner
	mapper    *mapping.Mapper
	catalog   *gdl.Catalog
	siteState *sitestate.Tracker
	ptr       ptrEngine
	sim       simService
	reg       *registry.Store
	transfers *registry.Transfers
	// fetches is the client of an install's download, nil for the default.
	fetches *http.Client

	gdlMu        sync.Mutex
	gdlJob       *gdlJob
	gdlSwitching bool

	tagSuggestWarn suggestWarning
}

func NewServer(cfg *appconfig.Provider[config.Config], configPath, stateDir, workRoot string, q *queue.Queue, client *monbooru.Client, runner gdl.Runner, mapper *mapping.Mapper, catalog *gdl.Catalog, siteState *sitestate.Tracker, ptrEngine *ptr.Engine, sim *similarity.Client, dk shell.Desktop, build string) (*Server, error) {
	funcs := templateFuncs()
	maps.Copy(funcs, webui.Funcs(assetVersion))
	tmpl, err := shell.Parse(funcs, webFS.FS, "templates/*.html", "templates/partials/*.html")
	if err != nil {
		return nil, err
	}
	staticFS, err := fs.Sub(webFS.FS, "static")
	if err != nil {
		return nil, err
	}
	s := &Server{
		stateDir:  stateDir,
		workRoot:  workRoot,
		queue:     q,
		client:    client,
		runner:    runner,
		mapper:    mapper,
		catalog:   catalog,
		siteState: siteState,
		ptr:       ptrEngine,
		sim:       sim,
	}
	s.Server = shell.New(s.shellOptions(cfg, configPath, dk, tmpl, staticFS, build))
	s.ask, s.answer = s.newAsk(), s.newAnswer()
	s.watch = &link.Watch{Peer: monwire.AppMonbooru, TTL: monbooruStatusTTL, Key: s.monbooruKey, Probe: s.probeMonbooru}
	s.openRegistry()
	cfg.OnSave(s.applySaved)
	return s, nil
}

func (s *Server) Handler() http.Handler {
	rt := s.NewRoutes()
	s.Register(rt)
	mux := rt.Mux()

	mux.HandleFunc("GET /{$}", s.addScreen)
	mux.HandleFunc("POST /{$}", flashForm(s.enqueueForm))
	mux.HandleFunc("GET /queue", s.queueScreen)
	mux.HandleFunc("GET /internal/queue-rows", s.queueRows)
	mux.HandleFunc("GET /internal/queue-rows/{root}/items", s.queueRowItems)
	mux.HandleFunc("POST /queue/{id}/retry", s.retryJob)
	// CancelLive, not CancelSeries: a cancel clicked on a row that finished
	// since the last poll must not delete its history.
	mux.HandleFunc("POST /queue/{id}/cancel", s.jobAction(s.queue.CancelLive))
	mux.HandleFunc("POST /queue/{id}/continue", s.continueAction(s.queue.Continue))
	mux.HandleFunc("POST /queue/{id}/continue-all", s.continueAction(s.queue.ContinueAll))
	mux.HandleFunc("POST /queue/clear", s.then(s.queue.Clear, s.queueRows))
	mux.HandleFunc("POST /queue/clear-succeeded", s.then(s.queue.ClearSucceeded, s.queueRows))
	mux.HandleFunc("POST /queue/cancel-pending", s.then(s.queue.CancelPending, s.queueRows))
	mux.HandleFunc("POST /queue/pause", s.then(s.queue.Pause, s.renderPauseToggle))
	mux.HandleFunc("POST /queue/resume", s.then(s.queue.Resume, s.renderPauseToggle))
	mux.HandleFunc("DELETE /queue/{id}", s.jobAction(s.queue.CancelSeries))
	mux.HandleFunc("POST /queue/{id}/watch", s.watchJob)
	mux.HandleFunc("GET /watches", s.watchesScreen)
	mux.HandleFunc("GET /internal/watch-rows", s.watchRows)
	mux.HandleFunc("POST /watches", s.addWatch)
	mux.HandleFunc("POST /watches/{id}/interval", s.setWatchNumber("interval_hours", "Pick how often to check.", validWatchHours, s.queue.SetWatchInterval))
	mux.HandleFunc("POST /watches/{id}/items", s.setWatchNumber("items", "Pick how many posts to fetch.", parseItems, s.queue.SetWatchItems))
	mux.HandleFunc("GET /internal/watch-tags", s.watchTagsDialog)
	mux.HandleFunc("POST /internal/watch-tags", s.setWatchAddTags)
	mux.HandleFunc("GET /internal/watch-add-tags", s.watchAddTagsReset)
	mux.HandleFunc("POST /watches/{id}/tags", s.setWatchTags)
	mux.HandleFunc("POST /watches/{id}/check", s.checkWatch)
	mux.HandleFunc("DELETE /watches/{id}", s.removeWatch)
	mux.HandleFunc("GET /internal/monbooru-status", s.monbooruStatus)
	mux.HandleFunc("POST /internal/monbooru/pause", s.setMonbooruPaused(true))
	mux.HandleFunc("POST /internal/monbooru/resume", s.setMonbooruPaused(false))
	mux.HandleFunc("GET /internal/item-debug", s.itemDebug)
	mux.HandleFunc("POST /internal/item-debug", s.itemDebug)
	mux.HandleFunc("GET /internal/queue-pause", s.renderPauseToggle)
	mux.HandleFunc("GET /internal/queue-actions", s.queueActionsFragment)

	mux.HandleFunc("GET /ptr", s.ptrScreen)
	mux.HandleFunc("GET /internal/ptr-status", s.ptrStatusFragment)
	mux.HandleFunc("POST /ptr/enable", s.ptrEnable)
	mux.HandleFunc("POST /ptr/pause", s.ptrHold(s.ptr.Pause, true, "PTR sync paused."))
	mux.HandleFunc("POST /ptr/resume", s.ptrHold(s.ptr.Resume, false, "PTR sync resumed."))
	mux.HandleFunc("POST /ptr/retry", s.ptrRetry)
	mux.HandleFunc("POST /ptr/account", s.ptrAccountCreate)
	mux.HandleFunc("GET /internal/ptr-account", s.ptrAccountFragment)
	mux.HandleFunc("POST /internal/ptr-reveal-key", s.ptrRevealKey)
	mux.HandleFunc("GET /internal/ptr-contrib", s.ptrContribFragment)
	mux.HandleFunc("POST /ptr/contrib/retry", s.ptrContribRetry)
	mux.HandleFunc("POST /ptr/contrib/{id}/rescind", s.ptrContribRescindUnsent)
	mux.HandleFunc("POST /ptr/contrib/log/{id}/rescind", s.ptrContribLogRescind)

	mux.HandleFunc("GET /settings", s.settingsScreen)
	mux.HandleFunc("POST /settings/monbooru", s.settingsForm(s.saveMonbooru))
	mux.HandleFunc("POST /settings/monbooru/test", s.testMonbooru)
	mux.HandleFunc("POST /settings/downloader", s.settingsForm(s.saveDownloader))
	mux.HandleFunc("GET /rules", s.pageScreen(pageRules))
	mux.HandleFunc("POST /rules", s.settingsForm(s.saveRules))
	mux.HandleFunc("POST /rules/test", s.testRules)
	mux.HandleFunc("GET /rules/share", s.shareRulesPage)
	mux.HandleFunc("POST /rules/share", s.settingsForm(s.shareRulesBuild))
	mux.HandleFunc("POST /sites/{name}/share", s.settingsForm(s.shareSite))
	mux.HandleFunc("GET /rules/sets/{name}", s.setDialog)
	mux.HandleFunc("POST /rules/sets/{name}/edit", s.settingsForm(s.setEdit))
	mux.HandleFunc("POST /rules/sets/{name}/{op}", s.settingsForm(s.setAction))
	mux.HandleFunc("POST /rules/defaults/{name}/dismiss", s.settingsForm(s.dismissDefault))
	mux.HandleFunc("GET /sites", s.pageScreen(pageSites))
	mux.HandleFunc("GET /registry", s.registryScreen)
	mux.HandleFunc("POST /registry/refresh", s.settingsForm(s.registryRefresh))
	mux.HandleFunc("POST /registry/options", s.settingsForm(s.registryOptionsPost))
	mux.HandleFunc("GET /internal/registry-refresh", s.registryStateFragment)
	mux.HandleFunc("POST /registry/install", s.settingsForm(s.installPost))
	mux.HandleFunc("POST /registry/models", s.settingsForm(s.modelsPost))
	mux.HandleFunc("POST /registry/remove", s.settingsForm(s.removePost))
	mux.HandleFunc("POST /registry/disable", s.settingsForm(s.disablePost))
	mux.HandleFunc("POST /registry/jobs/{id}/cancel", s.settingsForm(s.cancelJob))
	mux.HandleFunc("GET /internal/registry-status", s.registryStatus)
	mux.HandleFunc("GET /internal/theme-preview/{name}/{file}", s.themePreview)
	mux.HandleFunc("POST /sites/-/lookup", s.settingsForm(s.saveLookup))
	mux.HandleFunc("POST /sites/-/lookup/clear-key", s.clearSaucenaoKey)
	mux.HandleFunc("GET "+folderPickerRoute, s.folderPickerFragment)
	mux.HandleFunc("GET "+folderPickerRoute+"/level", s.folderPickerLevel)
	mux.HandleFunc("GET "+folderPickerRoute+"/suggest", s.folderPickerSuggest)
	mux.HandleFunc("GET "+tagSuggestRoute, s.tagSuggest)
	mux.HandleFunc("GET /sites/-/search", s.searchSites)
	mux.HandleFunc("GET /sites/{name}/dialog", s.siteDialog)
	mux.HandleFunc("GET /sites/{name}/options", s.siteOptions)
	mux.HandleFunc("POST /sites/{name}/profile/reset", s.resetSiteProfile)
	mux.HandleFunc("POST /sites/{name}", s.settingsForm(s.saveSite))
	mux.HandleFunc("POST /sites/{name}/reset", s.resetSite)
	mux.HandleFunc("POST /sites/{name}/clear/{field}", s.clearSiteCredential)
	mux.HandleFunc("POST /sites/{name}/test", s.testSource)
	mux.HandleFunc("POST /sites/{name}/lookup/{dir}", s.moveLookup)
	mux.HandleFunc("GET /sites/{name}/update", s.siteUpdateDialog)
	mux.HandleFunc("POST /sites/{name}/update", s.settingsForm(s.siteUpdate))
	mux.HandleFunc("POST /sites/{name}/use/{field}", s.settingsForm(s.siteUseShipped))
	mux.HandleFunc("POST /sites/-/host-labels", s.settingsForm(s.saveHostLabels))
	mux.HandleFunc("POST /settings/gallerydl/install", s.gdlInstall)
	mux.HandleFunc("POST /settings/gallerydl/revert", s.gdlRevert)
	mux.HandleFunc("GET /internal/gallerydl-status", s.gdlStatusFragment)
	mux.HandleFunc("GET /settings/raw", s.revealRaw)
	mux.HandleFunc("POST /settings/raw", s.settingsForm(s.saveRaw))
	mux.HandleFunc("POST /settings/ptr", s.settingsForm(s.savePTR))
	mux.HandleFunc("POST /settings/ptr/delete", s.ptrDelete)
	mux.HandleFunc("POST /settings/ptr/clear-key", s.ptrClearKey)

	mux.HandleFunc("POST /settings/monbooru/pair/connect", s.monbooruPairConnect)
	mux.HandleFunc("POST /settings/monbooru/pair/poll", s.monbooruPairPoll)
	mux.HandleFunc("POST /settings/monbooru/pair/cancel", s.monbooruPairCancel)
	mux.HandleFunc("POST /settings/monbooru/pair/remove", s.monbooruPairRemove)
	mux.HandleFunc("GET /internal/monsender-pairing", s.monsenderPairingFragment)
	mux.HandleFunc("POST /settings/auth/pair/{id}/approve", s.monsenderPairApprove)
	mux.HandleFunc("POST /settings/auth/pair/{id}/deny", s.monsenderPairDeny)

	mux.HandleFunc("GET /", s.NotFoundHandler)

	s.answer.Register(rt)
	host := api.Host{
		SimMissing: s.sim.Missing,
		Monbooru:   s.client,
	}
	api.New(s.queue, s.runner, s.mapper, s.Conf, s.catalog, Version, s.siteState, s.ptr, host).Mount(mux)
	return s.Wrap(mux)
}

func (s *Server) shellOptions(conf *appconfig.Provider[config.Config], configPath string, dk shell.Desktop, tmpl *template.Template, staticFS fs.FS, build string) shell.Options[config.Config] {
	return shell.Options[config.Config]{
		App: "monloader", Name: "monloader", Title: "Monloader",
		Frame: shell.Frame{
			Version: Version, RepoURL: RepoURL, DocURL: DocURL, Build: build,
			LogoChord: "g g", SettingsChord: "g s",
			StartHint: "Retries and nightly lookups only run while monloader is open.",
			NotFound: shell.NotFoundText{
				Hint: "The page you asked for doesn't exist (anymore). It may have been removed, or it never existed in the first place.",
				Back: "monloader", Chord: "g q", ChordFor: "for the queue",
			},
		},
		Settings: config.File(), Conf: conf, ConfigPath: configPath, Profile: dk,
		Templates: tmpl, Static: staticFS, Assets: assetVersion,
		Themes: shell.Themes{
			Faces: mascotFaces, FS: webFS.FS,
			Cache: cacheThemeFile,
			Route: "/settings/theme",
		},
		SetupExempt: setupExempt,
		// The extension reads why it was refused.
		SetupRefusal: "monloader has not been set up yet - finish the first-run setup in its window",
		CORS:         api.SetCORS,
		MaxFormBytes: maxFormBytes,
		Noisy:        isNoisyPath,
		NotFound:     shell.NotFound{Data: s.notFoundData, API: api.NotFound},
		FirstRun:     s.firstRun(),
		Health: func(h monwire.Health) any {
			h.GalleryDLVersion, h.API, h.MinPeerAPI = s.catalog.Version(), api.APIVersion, api.MinPeerAPI
			return h
		},
		Tokens: shell.Tokens[config.Config]{
			Scopes: config.AllScopes,
			ScopeNotes: map[string]string{
				monwire.ScopeRead:  "read - queue and sites",
				monwire.ScopeWrite: "write - enqueue and manage jobs",
			},
			Owned: s.revokeMonbooruToken,
		},
		DesktopComment:    "Downloader for monbooru",
		DesktopCategories: "Graphics;Photography;",
		FolderKinds:       openFolderKinds,
		Folder:            s.desktopFolder,
		StopWarning:       s.desktopStopWarning,
		Stopping:          s.stopping,
	}
}

// No browser form here is large.
const maxFormBytes = 8 << 20

func (s *Server) notFoundData(r *http.Request) any { return s.base(r, "", "not found") }

func templateFuncs() template.FuncMap {
	return template.FuncMap{
		"flashes":      func(v any) template.HTML { lines, _ := v.([]flashLine); return flashHTML(lines) },
		"humanSince":   humanSince,
		"humanDue":     humanDue,
		"humanAgo":     humanAgo,
		"humanDate":    humanDate,
		"stampLocal":   stampLocal,
		"join":         strings.Join,
		"itemCap":      func() int { return maxQueueItems },
		"moreSummary":  moreSummary,
		"errorLabel":   errorLabel,
		"authLabel":    authLabel,
		"itemView":     itemView,
		"clientMeta":   clientMeta,
		"jobKindLabel": jobKindLabel,
		"docPage":      docPage,
		"draft":        draft,
		"newRuleRow":   func() ruleRow { return ruleRow{Action: mapping.RuleKindRename} },
		"skipRule":     skipRule,
	}
}

func draft(form map[string]string, name string, stored any) any {
	if v, ok := form[name]; ok {
		return v
	}
	return stored
}

// The light's own words beyond link's, which it reads as still checking.
const (
	connChecking = "checking"
	connUnpaired = "unpaired"
)

func landingFace(conn string) string {
	switch conn {
	case link.ConnOK, connChecking:
		return "sparkle"
	case link.ConnUnconfigured, connUnpaired, link.ConnPaused:
		return "sleep"
	}
	return "panic"
}

// Empty while the first probe is pending, so a page does not flash disabled.
func monbooruOffReason(conn string) string {
	switch conn {
	case link.ConnOK, connChecking:
		return ""
	case link.ConnRejected:
		return "monbooru refused monloader's token, so downloads are off."
	case connUnpaired:
		return "Not paired with monbooru, so downloads are off."
	case link.ConnUnconfigured:
		return "No monbooru address set, so downloads are off."
	case link.ConnPaused:
		return "The monbooru connection is paused, so downloads are off. Click the dot in the footer to resume."
	}
	return "Can't reach monbooru, so downloads are off."
}

// Derived from DocURL so a build-time override moves the deep links too.
func docPage(page string) string {
	return strings.TrimSuffix(DocURL, "index.html") + page
}

const pageSize = 20

func humanSince(t time.Time) string {
	if t.IsZero() {
		return ""
	}
	d := time.Since(t)
	switch {
	case d < time.Minute:
		return "just now"
	case d < time.Hour:
		return fmt.Sprintf("%dm ago", int(d.Minutes()))
	case d < 24*time.Hour:
		return fmt.Sprintf("%dh ago", int(d.Hours()))
	default:
		return fmt.Sprintf("%dd ago", int(d.Hours())/24)
	}
}

func humanDate(unix int64) string {
	if unix <= 0 {
		return ""
	}
	return time.Unix(unix, 0).In(time.Local).Format("2006-01-02")
}

func humanAgo(unix int64) string {
	if unix <= 0 {
		return ""
	}
	return humanSince(time.Unix(unix, 0))
}

func humanDue(unix int64) string {
	if unix <= 0 {
		return ""
	}
	d := time.Until(time.Unix(unix, 0))
	switch {
	case d < 0:
		return "due now"
	case d < time.Hour:
		return "in " + strconv.Itoa(int(d.Minutes())) + "m"
	case d < 24*time.Hour:
		return "in " + strconv.Itoa(int(d.Hours())) + "h"
	default:
		return "in " + strconv.Itoa(int(d.Hours())/24) + "d"
	}
}

func stampLocal(t time.Time) string {
	return t.In(time.Local).Format("2006-01-02 15:04 MST")
}

// The polls and the assets, which at info would bury the operator's own
// actions in the desktop log.
func isNoisyPath(r *http.Request) bool {
	p := r.URL.Path
	if r.Method == http.MethodGet && strings.HasPrefix(p, "/internal/") {
		return true
	}
	if r.Method == http.MethodPost && p == "/settings/monbooru/pair/poll" {
		return true
	}
	return p == monwire.PathHealth || strings.HasPrefix(p, "/static/")
}

func (s *Server) base(r *http.Request, nav, title string) map[string]any {
	conn, connVer := s.monbooruStatusSeed()
	data := s.Page(r, nav, title).Map()
	data["GalleryDLVersion"] = s.catalog.Version()
	data["LandingFace"] = landingFace(conn)
	data["MonbooruLight"] = s.monbooruLight(conn, connVer)
	data["Paused"] = s.queue.Paused()
	data["MonbooruPaired"] = s.hasPairedToken(monwire.AppMonbooru)
	data["MonbooruConfigured"] = s.monbooruConfigured()
	data["MonbooruWebURL"] = s.monbooruWebBase()
	data["PairNotice"] = s.pairNotice()
	return data
}

func (s *Server) renderPage(w http.ResponseWriter, r *http.Request, name string, data map[string]any) {
	if lines, _ := data["Flash"].([]flashLine); len(lines) > 0 && inPlace(r) {
		cornerFlash(w, lines, nil)
	}
	s.RenderTemplate(w, name, data)
}

func inPlace(r *http.Request) bool { return r.Header.Get("HX-Request") == "true" }

// One line here per setting something holds its own copy of, so a save reaches
// them whichever screen made it.
func (s *Server) applySaved(prev, next *config.Config) {
	s.queue.SetRetention(next.Downloader.HistoryRetention())
	s.queue.SetSuccessRetention(next.Downloader.SuccessRetention())
	s.queue.SetLookupBudget(next.Lookup.ScheduledDailyBudget)
	if prev.PTR.AccessKey != next.PTR.AccessKey {
		s.ptr.SetAccessKey(next.PTR.AccessKey)
	}
	s.ptr.SetMinFreeGB(next.PTR.MinFreeGB)
	s.ptr.SetFetchSleep(next.PTR.FetchSleep)
	// Compared with the engine, not prev: a value saved under an open index
	// is still owed once it closes. Lands before a save's enable, which
	// would otherwise sync from where the engine booted.
	if s.ptr.DataPath() != next.PTR.DataPath {
		s.ptr.SetDataPath(next.PTR.DataPath)
	}
	if s.ptr.Address() != next.PTR.Address {
		s.ptr.SetAddress(next.PTR.Address)
	}
	if prev.Monbooru.APIURL != next.Monbooru.APIURL || prev.Monbooru.APIToken != next.Monbooru.APIToken {
		s.watch.Forget()
	}
	if !reflect.DeepEqual(prev.GalleryDL, next.GalleryDL) || !reflect.DeepEqual(prev.Sites, next.Sites) {
		s.rewriteGDLConfig()
	}
}

func (s *Server) csrf(r *http.Request) string {
	return s.Sessions.CSRFToken(session.FromContext(r.Context()))
}

func (s *Server) rewriteGDLConfig() {
	if err := gdl.WriteManagedConfig(s.Conf.Current(), gdl.ListsFrom(s.mapper)); err != nil {
		logx.Warnf("rewriting managed gallery-dl config: %v", err)
	}
}

func (s *Server) monbooruConfigured() bool {
	return s.Conf.Current().Monbooru.APIURL != ""
}

// unpaired and rejected stay apart from each other and from down: a first
// run must not read as a refused token, nor a refusal as an outage.
func (s *Server) checkMonbooru(ctx context.Context) (status, version string) {
	if !s.monbooruConfigured() {
		return link.ConnUnconfigured, ""
	}
	if s.Conf.Current().Monbooru.APIToken == "" {
		return connUnpaired, ""
	}
	cctx, cancel := context.WithTimeout(ctx, 4*time.Second)
	defer cancel()
	version, err := s.client.TestConnection(cctx)
	if err == nil {
		return link.ConnOK, version
	}
	var ce *outcome.CodedError
	if errors.As(err, &ce) && ce.Code == send.CodeMonbooruRejected {
		return link.ConnRejected, ""
	}
	return link.ConnDown, ""
}

// Under the light's 15s poll, so an open page still refreshes on schedule.
const monbooruStatusTTL = 10 * time.Second

func (s *Server) monbooruPaused() bool {
	return s.Conf.Current().Monbooru.Paused
}

func (s *Server) monbooruStatusSeed() (status, version string) {
	if !s.monbooruConfigured() {
		return link.ConnUnconfigured, ""
	}
	if s.monbooruPaused() {
		return link.ConnPaused, ""
	}
	if status, version = s.watch.Seed(); status == "" {
		return connChecking, ""
	}
	return status, version
}

// A paused link is never probed: that is the kill switch.
func (s *Server) monbooruStatusCached(ctx context.Context) (status, version string) {
	if s.monbooruPaused() {
		return link.ConnPaused, ""
	}
	return s.watch.Status(ctx)
}

func (s *Server) monbooruKey() string {
	m := s.Conf.Current().Monbooru
	return m.APIURL + "\x00" + m.APIToken
}

func (s *Server) probeMonbooru(ctx context.Context) (status, version, mismatch string) {
	status, version = s.checkMonbooru(ctx)
	if status == link.ConnOK {
		mismatch = api.PeerMismatch(s.client.Health(ctx))
	}
	return status, version, mismatch
}

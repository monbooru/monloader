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
	"github.com/monbooru/monloader/internal/installer"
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
	DocURL  = "https://docs.monbooru.com/addons/monloader/index.html"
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
	// Installs sends what the registry page installs.
	Installs *installer.Installer

	gdlMu        sync.Mutex
	gdlJob       *gdlJob
	gdlSwitching bool

	profiles profilesWait

	tagSuggestWarn suggestWarning
}

func NewServer(cfg *appconfig.Provider[config.Config], configPath, stateDir, workRoot string, q *queue.Queue, client *monbooru.Client, runner gdl.Runner, mapper *mapping.Mapper, catalog *gdl.Catalog, siteState *sitestate.Tracker, ptrEngine *ptr.Engine, sim *similarity.Client, dk shell.Desktop, build string) (*Server, error) {
	funcs := templateFuncs()
	maps.Copy(funcs, webui.Funcs(assetVersion))
	maps.Copy(funcs, link.Funcs)
	tmpl, err := shell.Parse(funcs, shell.Layer{FS: link.Templates, Patterns: []string{"*.html"}}, shell.Layer{FS: webFS.FS, Patterns: []string{"templates/*.html", "templates/partials/*.html"}})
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

	rt.Free("GET /{$}", s.addScreen)
	rt.Free("POST /{$}", flashForm(s.enqueueForm))
	rt.Free("GET /queue", s.queueScreen)
	rt.Free("GET /internal/queue-rows", s.queueRows)
	rt.Free("GET /internal/queue-rows/{root}/items", s.queueRowItems)
	rt.Free("POST /queue/{id}/retry", s.retryJob)
	// CancelLive, not CancelSeries: a cancel clicked on a row that finished
	// since the last poll must not delete its history.
	rt.Free("POST /queue/{id}/cancel", s.jobAction(s.queue.CancelLive))
	rt.Free("POST /queue/{id}/continue", s.continueAction(s.queue.Continue))
	rt.Free("POST /queue/{id}/continue-all", s.continueAction(s.queue.ContinueAll))
	rt.Free("POST /queue/clear", s.then(s.queue.Clear, s.queueRows))
	rt.Free("POST /queue/clear-succeeded", s.then(s.queue.ClearSucceeded, s.queueRows))
	rt.Free("POST /queue/cancel-pending", s.then(s.queue.CancelPending, s.queueRows))
	rt.Free("POST /queue/pause", s.then(s.queue.Pause, s.renderPauseToggle))
	rt.Free("POST /queue/resume", s.then(s.queue.Resume, s.renderPauseToggle))
	rt.Free("DELETE /queue/{id}", s.jobAction(s.queue.CancelSeries))
	rt.Free("POST /queue/{id}/watch", s.watchJob)
	rt.Free("GET /watches", s.watchesScreen)
	rt.Free("GET /internal/watch-rows", s.watchRows)
	rt.Free("POST /watches", s.addWatch)
	rt.Free("POST /watches/{id}/interval", s.setWatchNumber("interval_hours", "Pick how often to check.", validWatchHours, s.queue.SetWatchInterval))
	rt.Free("POST /watches/{id}/items", s.setWatchNumber("items", "Pick how many posts to fetch.", parseItems, s.queue.SetWatchItems))
	rt.Free("GET /internal/watch-tags", s.watchTagsDialog)
	rt.Free("POST /internal/watch-tags", s.setWatchAddTags)
	rt.Free("GET /internal/watch-add-tags", s.watchAddTagsReset)
	rt.Free("POST /watches/{id}/tags", s.setWatchTags)
	rt.Free("POST /watches/{id}/check", s.checkWatch)
	rt.Free("DELETE /watches/{id}", s.removeWatch)
	rt.Free("GET /internal/monbooru-status", s.monbooruStatus)
	rt.Free("POST /internal/monbooru/pause", s.setMonbooruPaused(true))
	rt.Free("POST /internal/monbooru/resume", s.setMonbooruPaused(false))
	rt.Free("GET /internal/item-debug", s.itemDebug)
	rt.Free("POST /internal/item-debug", s.itemDebug)
	rt.Free("GET /internal/queue-pause", s.renderPauseToggle)
	rt.Free("GET /internal/queue-actions", s.queueActionsFragment)

	rt.Free("GET /ptr", s.ptrScreen)
	rt.Free("GET /internal/ptr-status", s.ptrStatusFragment)
	rt.Free("POST /ptr/enable", s.ptrEnable)
	rt.Free("POST /ptr/pause", s.ptrHold(s.ptr.Pause, true, "PTR sync paused."))
	rt.Free("POST /ptr/resume", s.ptrHold(s.ptr.Resume, false, "PTR sync resumed."))
	rt.Free("POST /ptr/retry", s.ptrRetry)
	rt.Free("POST /ptr/account", s.ptrAccountCreate)
	rt.Free("GET /internal/ptr-account", s.ptrAccountFragment)
	rt.Free("POST /internal/ptr-reveal-key", s.ptrRevealKey)
	rt.Free("GET /internal/ptr-contrib", s.ptrContribFragment)
	rt.Free("POST /ptr/contrib/retry", s.ptrContribRetry)
	rt.Free("POST /ptr/contrib/{id}/rescind", s.ptrContribRescindUnsent)
	rt.Free("POST /ptr/contrib/log/{id}/rescind", s.ptrContribLogRescind)

	rt.Free("GET /settings", s.settingsScreen)
	rt.Free("POST /settings/monbooru", s.settingsForm(s.saveMonbooru))
	rt.Free("POST /settings/monbooru/test", s.testMonbooru)
	rt.Free("POST /settings/downloader", s.settingsForm(s.saveDownloader))
	rt.Free("GET /rules", s.pageScreen(pageRules))
	rt.Free("POST /rules", s.settingsForm(s.saveRules))
	rt.Free("POST /rules/test", s.testRules)
	rt.Free("GET /rules/share", s.shareRulesPage)
	rt.Free("POST /rules/share", s.settingsForm(s.shareRulesBuild))
	rt.Free("POST /sites/{name}/share", s.settingsForm(s.shareSite))
	rt.Free("GET /rules/sets/{name}", s.setDialog)
	rt.Free("POST /rules/sets/{name}/edit", s.settingsForm(s.setEdit))
	rt.Free("POST /rules/sets/{name}/{op}", s.settingsForm(s.setAction))
	rt.Free("POST /rules/defaults/{name}/dismiss", s.settingsForm(s.dismissDefault))
	rt.Free("GET /sites", s.pageScreen(pageSites))
	rt.Free("GET /registry", s.registryScreen)
	rt.Free("POST /registry/refresh", s.settingsForm(s.registryRefresh))
	rt.Free("POST /registry/sites/sync", s.settingsForm(s.syncSitesPost))
	rt.Free("GET /internal/profiles-wait", s.profilesWaitFragment)
	rt.Free("POST /internal/profiles-wait/try", s.tryProfiles)
	rt.Free("POST /internal/profiles-wait/without", s.goWithoutProfiles)
	rt.Free("POST /registry/options", s.settingsForm(s.registryOptionsPost))
	rt.Free("GET /internal/registry-refresh", s.registryStateFragment)
	rt.Free("POST /registry/install", s.settingsForm(s.installPost))
	rt.Free("POST /registry/models", s.settingsForm(s.modelsPost))
	rt.Free("POST /registry/remove", s.settingsForm(s.removePost))
	rt.Free("POST /registry/disable", s.settingsForm(s.disablePost))
	rt.Free("POST /registry/jobs/{id}/cancel", s.settingsForm(s.cancelJob))
	rt.Free("GET /internal/registry-status", s.registryStatus)
	rt.Free("GET /internal/theme-preview/{name}/{file}", s.themePreview)
	rt.Free("POST /sites/-/lookup", s.settingsForm(s.saveLookup))
	rt.Free("POST /sites/-/lookup/clear-key", s.clearSaucenaoKey)
	rt.Free("GET "+folderPickerRoute, s.folderPickerFragment)
	rt.Free("GET "+folderPickerRoute+"/level", s.folderPickerLevel)
	rt.Free("GET "+folderPickerRoute+"/suggest", s.folderPickerSuggest)
	rt.Free("GET "+tagSuggestRoute, s.tagSuggest)
	rt.Free("GET /sites/-/search", s.searchSites)
	rt.Free("GET /sites/{name}/dialog", s.siteDialog)
	rt.Free("GET /sites/{name}/options", s.siteOptions)
	rt.Free("POST /sites/{name}/profile/reset", s.resetSiteProfile)
	rt.Free("POST /sites/{name}", s.settingsForm(s.saveSite))
	rt.Free("POST /sites/{name}/reset", s.resetSite)
	rt.Free("POST /sites/{name}/clear/{field}", s.clearSiteCredential)
	rt.Free("POST /sites/{name}/test", s.testSource)
	rt.Free("POST /sites/{name}/lookup/{dir}", s.moveLookup)
	rt.Free("GET /sites/{name}/update", s.siteUpdateDialog)
	rt.Free("POST /sites/{name}/use/{field}", s.settingsForm(s.siteUseRegistry))
	rt.Free("POST /sites/-/host-labels", s.settingsForm(s.saveHostLabels))
	rt.Free("POST /settings/gallerydl/install", s.gdlInstall)
	rt.Free("POST /settings/gallerydl/revert", s.gdlRevert)
	rt.Free("GET /internal/gallerydl-status", s.gdlStatusFragment)
	rt.Free("GET /settings/raw", s.revealRaw)
	rt.Free("POST /settings/raw", s.settingsForm(s.saveRaw))
	rt.Free("POST /settings/ptr", s.settingsForm(s.savePTR))
	rt.Free("POST /settings/ptr/delete", s.ptrDelete)
	rt.Free("POST /settings/ptr/clear-key", s.ptrClearKey)

	rt.Free("POST /settings/monbooru/pair/connect", s.monbooruPairConnect)
	rt.Free("POST /settings/monbooru/pair/poll", s.monbooruPairPoll)
	rt.Free("POST /settings/monbooru/pair/cancel", s.monbooruPairCancel)
	rt.Free("POST /settings/monbooru/pair/remove", s.monbooruPairRemove)
	rt.Free("GET /internal/monsender-pairing", s.monsenderPairingFragment)
	rt.Free("POST /settings/auth/pair/{id}/approve", s.monsenderPairApprove)
	rt.Free("POST /settings/auth/pair/{id}/deny", s.monsenderPairDeny)

	rt.Free("GET /", s.NotFoundHandler)

	s.answer.Register(rt)
	host := api.Host{
		SimMissing: s.sim.Missing,
		Monbooru:   s.client,
	}
	api.New(s.queue, s.runner, s.mapper, s.Conf, s.catalog, Version, s.siteState, s.ptr, host).Mount(rt)
	return s.Wrap(rt)
}

func (s *Server) shellOptions(conf *appconfig.Provider[config.Config], configPath string, dk shell.Desktop, tmpl *template.Template, staticFS fs.FS, build string) shell.Options[config.Config] {
	return shell.Options[config.Config]{
		App: "monloader", Name: "monloader", Title: "Monloader",
		Frame: shell.Frame{
			Version: Version, RepoURL: RepoURL, DocURL: DocURL, APIDocs: "/api/v1/docs", Build: build,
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
		API:          api.Guard,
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
		"errorLabel":   outcome.Label,
		"authLabel":    authLabel,
		"itemView":     itemView,
		"clientMeta":   clientMeta,
		"jobKindLabel": jobKindLabel,
		"docPage":      docPage,
		"draft":        draft,
		"newRuleRow":   func() ruleRow { return ruleRow{Action: mapping.RuleKindRename} },
		"skipRule":     skipRule,
		"viewName":     viewName,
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
	data["ProfilesWait"] = s.profilesBanner()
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

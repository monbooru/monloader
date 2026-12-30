package web

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"math"
	"net/http"
	"net/url"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/monbooru/moncore/app/shell"
	"github.com/monbooru/moncore/desktop"
	"github.com/monbooru/monloader/internal/config"
	"github.com/monbooru/monloader/internal/gdl"
	"github.com/monbooru/monloader/internal/groups"
	"github.com/monbooru/monloader/internal/mapping"
	"github.com/monbooru/monloader/internal/monbooru"
	"github.com/monbooru/monloader/internal/outcome"
	"github.com/monbooru/monwire"
	"github.com/monbooru/monwire/loader"
	"github.com/monbooru/monwire/send"
)

func (s *Server) settingsScreen(w http.ResponseWriter, r *http.Request) {
	if site := r.URL.Query().Get("site"); site != "" {
		http.Redirect(w, r, movedSiteLink(site, r.URL.Query().Get("tab"), r.URL.Query().Get("q")), http.StatusFound)
		return
	}
	s.pageScreen(pageSettings)(w, r)
}

// monbooru links a site's tag rules and blacklist here.
func movedSiteLink(site, tab, q string) string {
	v := url.Values{"site": {site}}
	if tab != "mapping" {
		return "/sites?" + v.Encode()
	}
	if q != "" {
		v.Set("q", q)
	}
	return "/rules?" + v.Encode()
}

func (s *Server) pageScreen(page string) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		data := s.pageData(page, r)
		if msg := r.URL.Query().Get("msg"); msg != "" {
			setFlash(data, page, cmp.Or(r.URL.Query().Get("kind"), "ok"), r.URL.Query().Get("section"), msg)
			keepRulesFor(data)
		}
		s.renderPage(w, r, page, data)
	}
}

func (s *Server) pageData(page string, r *http.Request) map[string]any {
	switch page {
	case pageRules:
		return s.rulesData(r)
	case pageSites:
		return s.sitesData(r)
	}
	return s.settingsData(r)
}

// The page's own address replaces the one it was rendered under: a
// refusal's POST-only path, or a flash in the query that a reload replays.
func setFlash(data map[string]any, page, kind, section, msg string) {
	addFlash(data, flashLine{Kind: kind, Msg: msg})
	data["CanonicalURL"] = "/" + page
	if section != "" {
		data["CanonicalURL"] = "/" + page + "#" + section
	}
}

func addFlash(data map[string]any, lines ...flashLine) {
	had, _ := data["Flash"].([]flashLine)
	data["Flash"] = append(had, lines...)
}

func (s *Server) settingsData(r *http.Request) map[string]any {
	data := s.base(r, pageSettings, "Settings - "+s.TitleName())
	data["Cfg"] = s.Conf.Current()
	data["Settings"] = s.SettingsPage(r,
		shell.Section{ID: "monbooru", Title: "Monbooru", Template: "settings/monbooru"},
		shell.Section{ID: "pairing", Title: "Pairing", CountID: "settings-pair-count", Count: len(s.pairNotice().Items), Template: "settings/pairing"},
		shell.Section{ID: "auth", Title: "Authentication", Template: shell.AuthTemplate},
		shell.Section{ID: "downloads", Title: "Downloads", Template: "settings/downloads"},
		shell.Section{ID: "ptr", Title: "PTR", Template: "settings/ptr"},
		shell.Section{ID: "themes", Title: "Themes", Template: shell.ThemesTemplate},
		shell.Section{ID: "advanced", Title: "Advanced", Template: "settings/advanced"},
		shell.Section{ID: "stats", Title: "Stats", Template: "settings/stats"},
	)
	data["Defaults"] = config.Default()
	data["MonbooruAPIHint"] = s.monbooruAPIHint()

	gallery := s.fillGalleryFields(r, data)
	data["DefaultFolderPicker"] = unlistedFolders("default", data)
	if data["Galleries"] != nil {
		data["DefaultFolderPicker"] = s.folderPicker(r, "default", gallery)
	}
	panel := s.gdlPanel(s.csrf(r))
	if panel.Msg != "" {
		addFlash(data, flashLine{Kind: panel.MsgKind, Msg: panel.Msg})
	}
	data["GDLPanel"] = panel
	ptrStatus := s.ptr.Status()
	data["PTRDiskBytes"] = ptrStatus.DiskBytes
	data["PTREnabled"] = ptrStatus.Enabled
	if r.Form.Has("data_path") {
		data["PTREnabled"] = r.FormValue("enabled") == "1"
	}
	data["Stats"] = s.gatherStats()
	data["MonbooruPairWaiting"] = s.ask.Current() != nil
	data["MonsenderPending"] = s.pendingPairs()
	data["MonsenderAwaiting"] = s.answer.Pairs.ListApproved()
	data["MonsenderPaired"] = s.pairedApps()
	data["MonsenderOffer"] = s.senderOffer(r)
	// Empty except on a refused save; the fields read the typed values
	// from here first.
	data["Draft"] = map[string]string{}
	return data
}

func (s *Server) unreadProfiles() []string {
	var out []string
	for _, err := range s.mapper.UnreadProfiles() {
		out = append(out, capital(err.Error())+". What it holds does not apply until it is fixed or deleted.")
	}
	return out
}

func (s *Server) rulesData(r *http.Request) map[string]any {
	return s.rulesPageData(r, nil)
}

// rulesPageData marks the row a save refused, when there is one.
func (s *Server) rulesPageData(r *http.Request, refused *rowError, in ...*groupError) map[string]any {
	data := s.base(r, pageRules, "Rules - "+s.TitleName())
	data["Cfg"] = s.Conf.Current()
	posted := r.Method == http.MethodPost && r.Form.Has("r_action")
	listed := posted && r.Form.Has("taggers")
	var answer func() yourTaggers
	if !listed {
		answer = s.askTaggerRules(r)
	}
	rows := s.ruleRows()
	saved := rows
	file, _, err := s.readGroups()
	if err != nil {
		data["GroupsProblem"] = "The groups could not be read: " + err.Error()
	}
	data["UnreadProfiles"] = s.unreadProfiles()
	gs := savedGroups(file)
	if posted {
		rows = postedRuleRows(r)
		gs = postedGroups(r)
		if refused != nil && refused.index < len(rows) {
			rows[refused.index].Refused = refused.msg
		}
		for i := range rows {
			rows[i].Off = slices.ContainsFunc(gs, func(g ruleGroup) bool { return g.Key == rows[i].Group && !g.On })
		}
	}
	for _, ge := range in {
		for i := range gs {
			if ge != nil && gs[i].Key == ge.key {
				gs[i].Problem = capital(ge.msg)
			}
		}
	}
	cats, known := s.ruleCategoryOptions(r, rows)
	var taggers yourTaggers
	if listed {
		taggers.Rows = taggersInGroups(postedTaggerRows(rows), file)
	} else {
		taggers = answer()
		rows = slices.Concat(rows, taggers.Rows)
	}
	if posted {
		data["RulesSaved"] = savedRowsState(placeRows(slices.Concat(saved, taggers.Rows), savedGroups(file)))
	}
	data["TaggersListed"], data["TaggerNote"] = taggers.Why == "", taggers
	for i := range rows {
		if known && rows[i].Warn == "" {
			rows[i].Warn = strangeCategory(rows[i], cats)
		}
		if rows[i].Action == groups.KindTagger {
			rows[i].Link = s.taggerLink(rows[i].Site, rows[i].Match)
		}
	}
	chooser := s.ruleChooser(rows)
	gs, rest := placeRows(rows, gs)
	s.groupStates(gs, taggers)
	data["RuleGroups"] = gs
	data["Rules"] = rest
	data["RuleChooser"] = chooser
	data["RuleCategories"] = cats
	if site := r.FormValue("site"); chooser.has(site) {
		data["RulesFor"] = site
	}
	data["RulesQ"] = r.URL.Query().Get("q")
	if said := r.URL.Query().Get("saved"); said != "" && r.Method == http.MethodGet {
		data["RulesSaid"] = flashLine{Kind: "ok", Msg: said}
		data["CanonicalURL"] = "/" + pageRules
		keepRulesFor(data)
	}
	if set := r.URL.Query().Get("set"); set != "" {
		if slices.ContainsFunc(s.Conf.Current().RuleSets, func(rs config.RuleSet) bool { return rs.Name == set }) {
			data["OpenSet"] = set
		} else {
			addFlash(data, flashLine{Kind: "warn", Msg: "No set named " + set + " is added."})
		}
	}
	s.fillSets(data)
	data["Draft"] = map[string]string{}
	return data
}

func (s *Server) sitesData(r *http.Request) map[string]any {
	data := s.base(r, pageSites, "Sites - "+s.TitleName())
	data["Cfg"] = s.Conf.Current()
	data["Defaults"] = config.Default()
	data["UnreadProfiles"] = s.unreadProfiles()
	data["ProfilesMissing"] = s.profilesMissing()
	data["SiteLines"] = s.siteLines()
	data["LookupPanel"] = s.lookupPanel()
	data["HostLabels"] = postedHostLabels(r, s.Conf.Current().HostLabels)
	if name := r.URL.Query().Get("site"); inPlace(r) && mapping.ValidCategoryName(name) {
		if update, ok := s.siteUpdateData(r, name); ok && r.URL.Query().Get("update") != "" {
			data["SiteUpdate"] = update
		} else {
			data["SiteDialog"] = s.siteDialogData(r, name)
		}
	}
	data["Draft"] = map[string]string{}
	return data
}

// A short budget: the page must render when monbooru is slow or down.
// No galleries is an empty success.
func (s *Server) galleries(r *http.Request) ([]send.Gallery, error) {
	ctx, cancel := context.WithTimeout(r.Context(), 4*time.Second)
	defer cancel()
	return s.client.ListGalleries(ctx)
}

func (s *Server) fillGalleryFields(r *http.Request, data map[string]any) string {
	gallery := s.Conf.Current().Monbooru.DefaultGallery
	if r.Form.Has("default_gallery") {
		gallery = strings.TrimSpace(r.FormValue("default_gallery"))
	}
	galleries, err := s.galleries(r)
	if err != nil {
		data["GalleriesRefused"] = refusedWhy(err)
	} else {
		data["Galleries"] = galleries
		data["GalleryMissing"] = galleryMissing(gallery, galleries)
		data["GalleryWarn"] = defaultGalleryWarning(gallery, galleries)
	}
	return gallery
}

// refusedWhy is empty for a monbooru that did not answer.
func refusedWhy(err error) string {
	var ce *outcome.CodedError
	if errors.As(err, &ce) && ce.Code == send.CodeMonbooruRejected {
		return ce.Msg
	}
	return ""
}

func defaultGalleryWarning(name string, galleries []send.Gallery) string {
	if galleryMissing(name, galleries) {
		return "Gallery \"" + name + "\" is not in monbooru - images will be refused until it exists."
	}
	return ""
}

// A stored name monbooru lacks must stay a dropdown option, or a later
// save submits the empty choice and clears it.
func galleryMissing(name string, galleries []send.Gallery) bool {
	if name == "" {
		return false
	}
	return !slices.ContainsFunc(galleries, func(g send.Gallery) bool { return g.Name == name })
}

func (s *Server) renderDefaultGalleryOOB(w http.ResponseWriter, r *http.Request) {
	data := map[string]any{
		"OOB":            true,
		"Paired":         s.hasPairedToken(monwire.AppMonbooru),
		"DefaultGallery": s.Conf.Current().Monbooru.DefaultGallery,
	}
	s.fillGalleryFields(r, data)
	s.RenderTemplate(w, "monbooru_gallery", data)
}

type statsData struct {
	Mem        desktop.Memory
	GDLVersion string
	Extractors int
	Queue      queueStats
}

func (s *Server) gatherStats() statsData {
	st := statsData{
		Mem:        desktop.ReadMemory(),
		GDLVersion: s.catalog.Version(),
		Extractors: len(s.catalog.Extractors()),
		Queue:      s.queueCounts(),
	}
	// Concurrency applies on restart, so the running count, not the setting.
	st.Queue.Workers = s.queue.Workers()
	return st
}

// settingsForm parses a settings form before h runs. the CSRF guard has done
// so already for a plain form; on the X-CSRF-Token path a garbage body must not
// go on with blank fields.
func (s *Server) settingsForm(h http.HandlerFunc) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		if err := r.ParseForm(); err != nil {
			s.redirectFlash(w, r, "err", "Bad form data.")
			return
		}
		h(w, r)
	}
}

func flashForm(h http.HandlerFunc) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		if err := r.ParseForm(); err != nil {
			flashFragment(w, "err", "Bad form data.")
			return
		}
		h(w, r)
	}
}

func (s *Server) redirectFlash(w http.ResponseWriter, r *http.Request, kind, msg string) {
	page, section := pageForPath(r.URL.Path)
	loc := "/" + page + "?kind=" + kind + "&section=" + section + "&msg=" + url.QueryEscape(msg)
	if site := r.FormValue("site"); page == pageRules && site != "" {
		loc += "&site=" + url.QueryEscape(site)
	}
	if section != "" {
		loc += "#" + section
	}
	http.Redirect(w, r, loc, http.StatusSeeOther)
}

// Re-renders rather than redirects, so the operator keeps what they typed.
func (s *Server) refuseSave(w http.ResponseWriter, r *http.Request, msg string) {
	page, section := pageForPath(r.URL.Path)
	data := s.pageData(page, r)
	data["Draft"] = draftForm(r)
	setFlash(data, page, "err", section, capital(msg))
	keepRulesFor(data)
	s.renderPage(w, r, page, data)
}

func keepRulesFor(data map[string]any) {
	if site, _ := data["RulesFor"].(string); site != "" {
		data["CanonicalURL"] = "/" + pageRules + "?site=" + url.QueryEscape(site) + "#rules"
	}
}

func (s *Server) finishSave(w http.ResponseWriter, r *http.Request, err error) {
	if err != nil {
		s.refuseSave(w, r, "Could not save: "+err.Error())
		return
	}
	s.redirectFlash(w, r, "ok", "Saved.")
}

func (s *Server) saveFlash(w http.ResponseWriter, r *http.Request, err error, okMsg string) {
	if err != nil {
		s.redirectFlash(w, r, "err", "Could not save: "+err.Error())
		return
	}
	s.redirectFlash(w, r, "ok", okMsg)
}

func draftForm(r *http.Request) map[string]string {
	draft := map[string]string{}
	for name, values := range r.Form {
		if name != "_csrf" && len(values) > 0 {
			draft[name] = values[0]
		}
	}
	return draft
}

const (
	pageSettings = "settings"
	pageRules    = "rules"
	pageSites    = "sites"
)

var settingsSections = map[string]string{
	"monbooru": "monbooru", "downloader": "downloads", "ptr": "ptr", "gallerydl": "advanced", "raw": "advanced",
}

// The page a form's route belongs to, and the section its flash lands in.
func pageForPath(path string) (page, section string) {
	switch {
	case path == "/rules" || strings.HasPrefix(path, "/rules/"):
		return pageRules, "rules"
	case strings.HasPrefix(path, "/sites/-/lookup"):
		return pageSites, "lookup"
	case strings.HasPrefix(path, "/sites/"):
		return pageSites, "sites"
	}
	head, _, _ := strings.Cut(strings.TrimPrefix(path, "/settings/"), "/")
	return pageSettings, settingsSections[head]
}

func (s *Server) saveMonbooru(w http.ResponseWriter, r *http.Request) {
	apiURL := strings.TrimSpace(r.FormValue("api_url"))
	webURL := strings.TrimSpace(r.FormValue("web_url"))
	// Blank is allowed (an empty api url means no monbooru), but a
	// non-URL would fail every push.
	var bad []string
	for _, f := range []struct{ label, value string }{{"API URL", apiURL}, {"web URL", webURL}} {
		if f.value != "" && !config.IsHTTPURL(f.value) {
			bad = append(bad, f.label+" must be an http(s) URL")
		}
	}
	if len(bad) > 0 {
		s.refuseSave(w, r, strings.Join(bad, "; ")+" - nothing was saved.")
		return
	}
	err := s.Conf.Update(func(c *config.Config) error {
		c.Monbooru.APIURL = apiURL
		c.Monbooru.WebURL = webURL
		// The field renders only once paired, so an unpaired save leaves it.
		if r.Form.Has("default_gallery") {
			c.Monbooru.DefaultGallery = strings.TrimSpace(r.FormValue("default_gallery"))
		}
		return nil
	})
	s.finishSave(w, r, err)
}

func (s *Server) testMonbooru(w http.ResponseWriter, r *http.Request) {
	tmp := *s.Conf.Current()
	// The stored token goes only to the address it was paired with, or a
	// typed URL would read it off this request.
	note := ""
	if v := strings.TrimSpace(r.FormValue("api_url")); v != "" && v != tmp.Monbooru.APIURL {
		tmp.Monbooru.APIURL = v
		tmp.Monbooru.APIToken = ""
		note = " (the saved token is only sent to the saved address)"
	}
	ctx, cancel := context.WithTimeout(r.Context(), 5*time.Second)
	defer cancel()
	if _, err := monbooru.New(config.NewProvider(&tmp)).TestConnection(ctx); err != nil {
		flashFragment(w, "err", "Connection failed: "+err.Error()+note)
		return
	}
	// A swap, not a redirect, so the form's unsaved values survive.
	flashFragment(w, "ok", "monbooru reachable.")
}

// An absent field keeps its stored value; a posted one that does not
// parse, blank included, is refused by name.
type formEdits struct {
	r     *http.Request
	bad   []string
	edits []func(*config.Config)
}

func (f *formEdits) text(name, refusal string, valid func(string) bool, set func(*config.Config, string)) {
	if !f.r.Form.Has(name) {
		return
	}
	if v := strings.TrimSpace(f.r.FormValue(name)); valid(v) {
		f.edits = append(f.edits, func(c *config.Config) { set(c, v) })
	} else {
		f.bad = append(f.bad, refusal)
	}
}

func (f *formEdits) int(name, label string, floor int, set func(*config.Config, int)) {
	f.within(name, fmt.Sprintf("%s must be a whole number of %d or more", label, floor), floor, math.MaxInt, set)
}

func (f *formEdits) within(name, refusal string, low, high int, set func(*config.Config, int)) {
	f.text(name, refusal, func(v string) bool {
		n, err := strconv.Atoi(v)
		return err == nil && n >= low && n <= high
	}, func(c *config.Config, v string) { n, _ := strconv.Atoi(v); set(c, n) })
}

func (f *formEdits) seconds(name, label string, set func(*config.Config, float64)) {
	f.text(name, label+" must be a number of 0 or more", func(v string) bool {
		n, err := strconv.ParseFloat(v, 64)
		return err == nil && n >= 0 && !math.IsInf(n, 0)
	}, func(c *config.Config, v string) { n, _ := strconv.ParseFloat(v, 64); set(c, n) })
}

func (f *formEdits) apply(c *config.Config) {
	for _, edit := range f.edits {
		edit(c)
	}
}

func (s *Server) saveDownloader(w http.ResponseWriter, r *http.Request) {
	f := formEdits{r: r}
	f.int("concurrency", "parallel downloads", 1, func(c *config.Config, n int) { c.Downloader.Concurrency = n })
	f.int("max_items_per_job", "max posts per search", 1, func(c *config.Config, n int) { c.Downloader.MaxItemsPerJob = n })
	// Zero is valid here: keep history until the ring evicts it.
	f.int("history_retention_days", "clear finished jobs after (days)", 0, func(c *config.Config, n int) { c.Downloader.HistoryRetentionDays = n })
	f.int("success_retention_days", "clear succeeded jobs after (days)", 0, func(c *config.Config, n int) { c.Downloader.SuccessRetentionDays = n })
	// monbooru refuses an absolute folder or a .. segment, which would
	// fail every push.
	f.text("default_folder", "default folder must be a relative path with no .. segment", config.IsRelativeFolder, func(c *config.Config, v string) { c.Downloader.DefaultFolder = v })
	f.seconds("sleep_request", "delay between requests", func(c *config.Config, v float64) { c.GalleryDL.SleepRequest = v })
	// The sweeps run independently, so a succeeded window past the
	// history one would never take effect.
	next := s.Conf.Current().Clone()
	f.apply(next)
	if d := next.Downloader; d.HistoryRetentionDays > 0 && d.SuccessRetentionDays > d.HistoryRetentionDays {
		f.bad = append(f.bad, "clear succeeded jobs after must not be longer than clear finished jobs after")
	}
	if len(f.bad) > 0 {
		s.refuseSave(w, r, strings.Join(f.bad, "; ")+" - nothing was saved.")
		return
	}
	err := s.Conf.Update(func(c *config.Config) error {
		f.apply(c)
		return nil
	})
	s.finishSave(w, r, err)
}

type traceFailure struct {
	Kind   string
	Msg    string
	Detail string
}

func (s *Server) tracePost(w http.ResponseWriter, r *http.Request) {
	raw := config.NormalizeURL(strings.TrimSpace(r.FormValue("url")))
	if raw == "" {
		s.RenderTemplate(w, "tag_trace", map[string]any{"Failure": traceFailure{Kind: "warn", Msg: "Paste a post URL."}})
		return
	}
	// gallery-dl's own prefixes would otherwise apply: r:file:// reads a local file.
	if !config.IsHTTPURL(raw) {
		s.RenderTemplate(w, "tag_trace", map[string]any{"Failure": traceFailure{Kind: "warn", Msg: "Trace takes an http(s) post URL, not a hash or a path."}})
		return
	}
	ctx, cancel := context.WithTimeout(r.Context(), 30*time.Second)
	defer cancel()
	meta, err := s.runner.FirstPost(ctx, raw)
	if err != nil {
		site, _, _ := s.mapper.CanonicalPostURL(raw)
		res := gdl.ProbeResult{Status: gdl.ProbeFailed, Detail: err.Error()}
		var ce *outcome.CodedError
		if errors.As(err, &ce) {
			res = gdl.ProbeFromError(ce)
		}
		kind, msg := s.probeVerdict(site, res.Status)
		s.RenderTemplate(w, "tag_trace", map[string]any{"Failure": traceFailure{kind, msg, res.Detail}})
		return
	}
	s.customCategories(r)
	trace := s.mapper.Trace(meta)
	data := map[string]any{"Trace": trace}
	s.traceGallery(ctx, trace, data)
	s.RenderTemplate(w, "tag_trace", data)
}

// The gallery column: what the target gallery does with each tag the push
// would send. Unpaired, the trace says it stops at the push.
func (s *Server) traceGallery(ctx context.Context, trace mapping.PostTrace, data map[string]any) {
	data["Resolved"] = map[string]loader.ResolvedTag{}
	if s.Conf.Current().Monbooru.Unconfigured() {
		data["Unpaired"] = true
		return
	}
	gallery := s.mapper.Gallery(trace.Site)
	data["Gallery"] = cmp.Or(gallery, "the default gallery")
	if len(trace.Tags) == 0 || trace.Skipped != "" || trace.Refused != "" {
		return
	}
	// The mapped rating rides in Tags already.
	resolved, err := s.client.ResolveTags(ctx, gallery, trace.Tags)
	if err != nil {
		data["GalleryErr"] = err.Error()
		var ce *outcome.CodedError
		if errors.As(err, &ce) {
			data["GalleryErr"] = ce.Msg
		}
		return
	}
	byName := make(map[string]loader.ResolvedTag, len(resolved))
	for _, r := range resolved {
		byName[r.Name] = r
	}
	data["Resolved"] = byName
}

func (s *Server) revealRaw(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Cache-Control", "no-store")
	s.RenderTemplate(w, "site_options", s.Conf.Current().GalleryDL.RawConfig)
}

func (s *Server) saveRaw(w http.ResponseWriter, r *http.Request) {
	raw := r.FormValue("raw_config")
	// Withheld until revealed, so blank means untouched unless it was shown.
	if raw == "" && r.FormValue("raw_config_edit") != "1" {
		s.redirectFlash(w, r, "ok", "Nothing to save: Reveal shows the config to edit.")
		return
	}
	if err := config.ValidateRawConfig(raw); err != nil {
		s.refuseSave(w, r, err.Error())
		return
	}
	err := s.Conf.Update(func(c *config.Config) error { c.GalleryDL.RawConfig = raw; return nil })
	s.finishSave(w, r, err)
}

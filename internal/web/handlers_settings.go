package web

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"maps"
	"math"
	"net/http"
	"net/url"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/monbooru/monloader/internal/config"
	"github.com/monbooru/monloader/internal/gdl"
	"github.com/monbooru/monloader/internal/mapping"
	"github.com/monbooru/monloader/internal/monbooru"
	"github.com/monbooru/monloader/internal/outcome"
	"github.com/monbooru/monloader/internal/shared/contract"
	"github.com/monbooru/monloader/internal/shared/desktop"
)

func (s *Server) settingsScreen(w http.ResponseWriter, r *http.Request) {
	if site := r.URL.Query().Get("site"); site != "" {
		http.Redirect(w, r, movedSiteLink(site, r.URL.Query().Get("tab"), r.URL.Query().Get("q")), http.StatusFound)
		return
	}
	s.pageScreen(pageSettings)(w, r)
}

// monbooru links a site's tag rules and blacklist here; a link with no tab
// opens the site.
func movedSiteLink(site, tab, q string) string {
	v := url.Values{"site": {site}}
	if tab != "" {
		v.Set("tab", tab)
	}
	if q != "" {
		v.Set("q", q)
	}
	return "/sites?" + v.Encode()
}

func (s *Server) pageScreen(page string) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		data := s.pageData(page, r)
		if msg := r.URL.Query().Get("msg"); msg != "" {
			setFlash(data, page, cmp.Or(r.URL.Query().Get("kind"), "ok"), r.URL.Query().Get("section"), msg)
		}
		s.render(w, page, data)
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
	data["Flash"] = msg
	data["FlashKind"] = kind
	data["FlashSection"] = section
	data["CanonicalURL"] = "/" + page
	if section != "" {
		data["CanonicalURL"] = "/" + page + "#" + section
	}
}

func (s *Server) settingsData(r *http.Request) map[string]any {
	data := s.base(r, pageSettings, "Settings - "+s.titleName())
	data["Cfg"] = s.cfg.Current()
	local := s.desktopLocal(r)
	data["DesktopProfile"] = local
	if local {
		data["DesktopFolders"] = s.availableFolders()
		data["Desktop"] = s.desktopIntegration()
		data["DesktopPower"] = s.desktopPower(r)
	}
	data["Defaults"] = config.Default()
	data["MonbooruAPIHint"] = s.monbooruAPIHint()

	gallery := s.fillGalleryFields(r, data)
	data["DefaultFolderPicker"] = folderPickerKinds["default"]
	if data["Galleries"] != nil {
		data["DefaultFolderPicker"] = s.folderPicker(r, "default", gallery)
	}
	data["GDLPanel"] = s.gdlPanel(s.csrf(r))
	data["Themes"] = s.themes.Cluster()
	data["ThemesDir"] = s.themesDir()
	ptrStatus := s.ptr.Status()
	data["PTRDiskBytes"] = ptrStatus.DiskBytes
	data["PTREnabled"] = ptrStatus.Enabled
	if r.Form.Has("data_path") {
		data["PTREnabled"] = r.FormValue("enabled") == "1"
	}
	data["Stats"] = s.gatherStats()
	data["MonbooruPairWaiting"] = s.getPairAttempt() != nil
	data["MonsenderPending"] = s.pendingPairs()
	data["MonsenderAwaiting"] = s.pairs.ListApproved()
	data["MonsenderPaired"] = s.pairedApps()
	data["MonsenderOffer"] = s.senderOffer(r)
	// Empty except on a refused save; the fields read the typed values
	// from here first.
	data["Draft"] = map[string]string{}
	return data
}

func (s *Server) rulesData(r *http.Request) map[string]any {
	data := s.base(r, pageRules, "Rules - "+s.titleName())
	data["Cfg"] = s.cfg.Current()
	s.fillGalleryFields(r, data)
	data["TagCategories"] = s.tagCategoryRows(r, data["Galleries"] != nil)
	data["SiteBlacklists"] = siteBlacklists(s.cfg.Current().Sites)
	data["TagRules"] = tagRuleRows(r, s.cfg.Current().Tags)
	data["MonbooruURL"] = s.monbooruWebBase()
	data["Draft"] = map[string]string{}
	return data
}

func (s *Server) sitesData(r *http.Request) map[string]any {
	data := s.base(r, pageSites, "Sites - "+s.titleName())
	data["Cfg"] = s.cfg.Current()
	data["Defaults"] = config.Default()
	csrf := s.csrf(r)
	boorus, manga, other := s.visibleSites()
	data["PTRSite"] = s.ptrSiteRows(csrf)
	data["BooruSites"] = s.siteRows(boorus, csrf)
	data["MangaSites"] = s.siteRows(manga, csrf)
	data["OtherSites"] = s.siteRows(other, csrf)
	data["LookupPanel"] = s.lookupPanel(csrf)
	data["HostLabels"] = postedHostLabels(r, s.cfg.Current().HostLabels)
	data["Draft"] = map[string]string{}
	return data
}

// A short budget: the page must render when monbooru is slow or down.
// ok=false means unavailable; no galleries is an empty success.
func (s *Server) galleries(r *http.Request) ([]monbooru.Gallery, bool) {
	ctx, cancel := context.WithTimeout(r.Context(), 4*time.Second)
	defer cancel()
	galleries, err := s.client.ListGalleries(ctx)
	return galleries, err == nil
}

func (s *Server) fillGalleryFields(r *http.Request, data map[string]any) string {
	gallery := s.cfg.Current().Monbooru.DefaultGallery
	if r.Form.Has("default_gallery") {
		gallery = strings.TrimSpace(r.FormValue("default_gallery"))
	}
	if galleries, ok := s.galleries(r); ok {
		data["Galleries"] = galleries
		data["GalleryMissing"] = galleryMissing(gallery, galleries)
		data["GalleryWarn"] = defaultGalleryWarning(gallery, galleries)
	}
	return gallery
}

func defaultGalleryWarning(name string, galleries []monbooru.Gallery) string {
	if galleryMissing(name, galleries) {
		return "Gallery \"" + name + "\" is not in monbooru - images will be refused until it exists."
	}
	return ""
}

// A stored name monbooru lacks must stay a dropdown option, or a later
// save submits the empty choice and clears it.
func galleryMissing(name string, galleries []monbooru.Gallery) bool {
	if name == "" {
		return false
	}
	return !slices.ContainsFunc(galleries, func(g monbooru.Gallery) bool { return g.Name == name })
}

func (s *Server) renderDefaultGalleryOOB(w http.ResponseWriter, r *http.Request) {
	data := map[string]any{
		"OOB":            true,
		"Paired":         s.hasPairedToken(contract.AppMonbooru),
		"DefaultGallery": s.cfg.Current().Monbooru.DefaultGallery,
	}
	s.fillGalleryFields(r, data)
	s.render(w, "monbooru_gallery", data)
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

// settingsForm parses a settings form before h runs. session.CheckCSRF has done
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
	setFlash(data, page, "err", section, msg)
	s.render(w, page, data)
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
	case path == "/sites" || strings.HasPrefix(path, "/sites/"):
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
	for _, f := range []struct{ label, value string }{{"api url", apiURL}, {"web url", webURL}} {
		if f.value != "" && !config.IsHTTPURL(f.value) {
			bad = append(bad, f.label+" must be an http(s) URL")
		}
	}
	if len(bad) > 0 {
		s.refuseSave(w, r, strings.Join(bad, "; ")+" - nothing was saved.")
		return
	}
	err := s.cfg.Update(func(c *config.Config) error {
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
	tmp := *s.cfg.Current()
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
	flashFragment(w, "ok", "monbooru reachable - save to keep these settings.")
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
	f.text(name, fmt.Sprintf("%s must be a whole number of %d or more", label, floor), func(v string) bool {
		n, err := strconv.Atoi(v)
		return err == nil && n >= floor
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
	next := s.cfg.Current().Clone()
	f.apply(next)
	if d := next.Downloader; d.HistoryRetentionDays > 0 && d.SuccessRetentionDays > d.HistoryRetentionDays {
		f.bad = append(f.bad, "clear succeeded jobs after must not be longer than clear finished jobs after")
	}
	if len(f.bad) > 0 {
		s.refuseSave(w, r, strings.Join(f.bad, "; ")+" - nothing was saved.")
		return
	}
	err := s.cfg.Update(func(c *config.Config) error {
		f.apply(c)
		return nil
	})
	s.finishSave(w, r, err)
}

type siteBlacklist struct {
	Category string
	Rules    int
}

func siteBlacklists(sites []config.Site) []siteBlacklist {
	var lists []siteBlacklist
	for _, site := range sites {
		if n := len(mapping.BlacklistRuleLines(site.Blacklist)); n > 0 {
			lists = append(lists, siteBlacklist{site.Name, n})
		}
	}
	return lists
}

type tagCategoryRow struct {
	Name string
	Sent bool
}

// A refused save shows the boxes as they were posted. A dropped category
// monbooru does not list keeps its box, or it could never be sent again.
func (s *Server) tagCategoryRows(r *http.Request, reachable bool) []tagCategoryRow {
	names := slices.Clone(mapping.TagCategories)
	var custom []string
	if reachable {
		custom, _ = s.customCategories(r)
	}
	drop := postedDropCategories(r, s.cfg.Current().Tags.DropCategories)
	for _, name := range append(custom, drop...) {
		if !slices.Contains(names, name) {
			names = append(names, name)
		}
	}
	rows := make([]tagCategoryRow, len(names))
	for i, name := range names {
		rows[i] = tagCategoryRow{Name: name, Sent: !slices.Contains(drop, name)}
	}
	return rows
}

// The form names the boxes it showed, so a category it could not list stays
// as stored and an unticked box is told from an absent one.
func postedDropCategories(r *http.Request, stored []string) []string {
	if !r.Form.Has("category_shown") {
		return stored
	}
	shown := r.Form["category_shown"]
	sent := r.Form["category_sent"]
	drop := slices.DeleteFunc(slices.Clone(stored), func(name string) bool { return slices.Contains(shown, name) })
	for _, name := range shown {
		if mapping.ValidTagCategoryName(name) && !slices.Contains(sent, name) && !slices.Contains(drop, name) {
			drop = append(drop, name)
		}
	}
	return drop
}

// Learns the categories first: a rule naming a custom one is valid only once
// monloader knows it exists.
func (s *Server) cleanBlacklist(r *http.Request) ([]string, error) {
	text := r.FormValue("blacklist")
	if strings.TrimSpace(text) == "" {
		return nil, nil
	}
	s.customCategories(r)
	return mapping.CleanBlacklist(text)
}

type tagRuleRow struct {
	From, To string
	Dropped  string
}

// A refused save hands the rows back as typed, a blank one included.
func tagRuleRows(r *http.Request, tags config.TagsConfig) []tagRuleRow {
	var rows []tagRuleRow
	if r.Method == http.MethodPost && r.Form.Has("rules_shown") {
		tos := r.Form["rule_to"]
		for i, from := range r.Form["rule_from"] {
			if i < len(tos) {
				rows = append(rows, tagRuleRow{From: from, To: tos[i]})
			}
		}
		return rows
	}
	for _, from := range slices.Sorted(maps.Keys(tags.Rules)) {
		to := tags.Rules[from]
		rows = append(rows, tagRuleRow{From: from, To: to, Dropped: mapping.DroppedRuleTarget(tags.DropCategories, from, to)})
	}
	return rows
}

func (s *Server) saveTags(w http.ResponseWriter, r *http.Request) {
	var blacklist []string
	if r.Form.Has("blacklist") {
		var err error
		if blacklist, err = s.cleanBlacklist(r); err != nil {
			s.refuseSave(w, r, err.Error()+" - nothing was saved.")
			return
		}
	}
	var rules map[string]string
	if r.Form.Has("rules_shown") {
		s.customCategories(r)
		foldKey := func(s string) string { return mapping.NormalizeRuleKey(strings.TrimSpace(s)) }
		rules = formPairs(r, "rule_from", "rule_to", foldKey, mapping.NormalizeRuleTarget)
		if err := mapping.CheckTagRules(rules); err != nil {
			s.refuseSave(w, r, err.Error()+" - nothing was saved.")
			return
		}
	}
	err := s.cfg.Update(func(c *config.Config) error {
		c.Tags.DropCategories = postedDropCategories(r, c.Tags.DropCategories)
		if r.Form.Has("blacklist") {
			c.Tags.Blacklist = blacklist
		}
		if r.Form.Has("rules_shown") {
			c.Tags.Rules = rules
		}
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
		s.render(w, "tag_trace", map[string]any{"Failure": traceFailure{Kind: "warn", Msg: "Paste a post URL."}})
		return
	}
	// gallery-dl's own prefixes would otherwise apply: r:file:// reads a local file.
	if !config.IsHTTPURL(raw) {
		s.render(w, "tag_trace", map[string]any{"Failure": traceFailure{Kind: "warn", Msg: "Trace takes an http(s) post URL, not a hash or a path."}})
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
		s.render(w, "tag_trace", map[string]any{"Failure": traceFailure{kind, msg, res.Detail}})
		return
	}
	s.customCategories(r)
	trace := s.mapper.Trace(meta)
	data := map[string]any{"Trace": trace}
	s.traceGallery(ctx, trace, data)
	s.render(w, "tag_trace", data)
}

// The gallery column: what the target gallery does with each tag the push
// would send. Unpaired, the trace says it stops at the push.
func (s *Server) traceGallery(ctx context.Context, trace mapping.PostTrace, data map[string]any) {
	data["Resolved"] = map[string]monbooru.ResolvedTag{}
	if s.cfg.Current().Monbooru.Unconfigured() {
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
	byName := make(map[string]monbooru.ResolvedTag, len(resolved))
	for _, r := range resolved {
		byName[r.Name] = r
	}
	data["Resolved"] = byName
}

func (s *Server) revealRaw(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Cache-Control", "no-store")
	s.render(w, "site_options", s.cfg.Current().GalleryDL.RawConfig)
}

func (s *Server) saveRaw(w http.ResponseWriter, r *http.Request) {
	raw := r.FormValue("raw_config")
	// Withheld until revealed, so blank means untouched unless it was shown.
	if raw == "" && r.FormValue("raw_config_edit") != "1" {
		s.redirectFlash(w, r, "ok", "Saved.")
		return
	}
	if err := config.ValidateRawConfig(raw); err != nil {
		s.refuseSave(w, r, err.Error())
		return
	}
	err := s.cfg.Update(func(c *config.Config) error { c.GalleryDL.RawConfig = raw; return nil })
	s.finishSave(w, r, err)
}

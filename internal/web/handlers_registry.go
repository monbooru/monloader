package web

import (
	"cmp"
	"context"
	"fmt"
	"net/http"
	"net/url"
	"path/filepath"
	"slices"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/monbooru/moncore/logx"
	"github.com/monbooru/monloader/internal/config"
	"github.com/monbooru/monloader/internal/installer"
	"github.com/monbooru/monloader/internal/mapping"
	"github.com/monbooru/monloader/internal/registry"
	"github.com/monbooru/monloader/internal/sets"
	"github.com/monbooru/monwire"
	"github.com/monbooru/monwire/install"
	wireregistry "github.com/monbooru/monwire/registry"
)

const pageRegistry = "registry"

func (s *Server) registryViews() []string {
	return []string{registry.KindRules, registry.KindSites, registry.KindThemes, registry.KindTaggers, registry.KindPlugins, registry.KindApps}
}

// installsInto says whether the tab installs entries of kind: themes always,
// taggers and plugins while installs into monbooru are offered.
func (s *Server) installsInto(kind string) bool {
	switch kind {
	case registry.KindThemes:
		return true
	case registry.KindTaggers, registry.KindPlugins:
		return s.Conf.Current().Registry.Install
	}
	return false
}

// signedHost serves the registry's signed branch, registryKey checks what
// it signs; both are strings so a build can name others.
var (
	signedHost  = "https://raw.githubusercontent.com"
	registryKey = wireregistry.PublicKey
)

func (s *Server) registryArchive() string {
	return cmp.Or(s.Conf.Current().Registry.ArchiveURL, registry.DefaultArchive)
}

func (s *Server) registryWeb() string {
	return strings.TrimRight(cmp.Or(s.Conf.Current().Registry.WebURL, registry.DefaultHome), "/")
}

func (s *Server) registryOptions() registry.Options {
	sites := map[string]bool{}
	for _, name := range s.mapper.SyncedSites() {
		sites[name] = true
	}
	for _, site := range s.Conf.Current().Sites {
		sites[site.Name] = true
	}
	return registry.Options{Reader: true, Sites: sites, Home: s.registryWeb()}
}

func (s *Server) openRegistry() {
	s.reg = registry.OpenStore(filepath.Join(s.stateDir, "registry"), Version, s.registryOptions)
	s.reg.OnNew(s.registryArrived)
	s.reg.OnAnswer(s.syncProfilesDue)
	if !s.mapper.Synced() && s.reg.View().Fetched {
		_, _ = s.syncProfiles()
	}
	s.holdForProfiles()
	s.Installs = &installer.Installer{
		Conf: s.Conf, Client: s.client, Store: s.reg, WorkRoot: s.workRoot, Web: s.registryWeb,
		Paired:   func() bool { return s.hasPairedToken(monwire.AppMonbooru) },
		RetryMin: offerRetryMin, RetryMax: offerRetryMax,
	}
	s.reg.OnSigned(s.Installs.PassManifest)
	key, err := wireregistry.ParseKey(registryKey)
	if err != nil {
		logx.Warnf("registry: the signing key: %v", err)
	}
	s.reg.Sign(func() registry.Signing {
		return registry.Signing{Base: registry.SignedBase(signedHost, s.registryWeb()), Key: key}
	})
	s.transfers = registry.NewTransfers()
	registry.Prune(s.Installs.DownloadDir(), time.Now())
}

// registryArrived acts on what a refresh brings: a withdrawn set is turned
// off unless kept, a withdrawn site's profile goes.
func (s *Server) registryArrived(cp registry.Copy) {
	withdrawn := withdrawnOf(cp, registry.KindRules)
	if len(withdrawn) > 0 {
		var off []string
		if err := s.Conf.Update(func(c *config.Config) error {
			off = sets.Withdraw(c, withdrawn)
			return nil
		}); err != nil {
			logx.Warnf("registry: turning off withdrawn sets: %v", err)
		}
		for _, name := range off {
			logx.Infof("registry: set %s was withdrawn (%s) and is off", name, withdrawn[name])
		}
	}
	for name := range withdrawnOf(cp, registry.KindSites) {
		if _, listed := s.mapper.RegistryProfile(name); listed {
			if err := s.mapper.DropSite(name); err != nil {
				logx.Warnf("registry: dropping withdrawn site %s: %v", name, err)
			}
			s.refreshSiteLists()
		}
	}
}

func withdrawnOf(cp registry.Copy, kind string) map[string]string {
	out := map[string]string{}
	for _, w := range cp.Index.Withdrawn {
		if w.Kind == kind {
			out[w.Name] = w.Reason
		}
	}
	return out
}

type registryRow struct {
	Name, Title, Description, By string
	Size                         int64
	Pick                         bool
	Up, Down, Stars              int
	VoteURL                      string
	State, Why                   string
	Warn                         bool
	// First puts the row above the others, whatever the sort.
	First bool
	// Show opens what the registry's site profile changes.
	Show                string
	Action, ActionLabel string
	Href                string
	Link                string
	Platform            string
	For                 string
	Newer               bool
}

// shown is what the row is called: an app has a title besides its name.
func (r registryRow) shown() string { return strings.ToLower(cmp.Or(r.Title, r.Name)) }

type registryPlace struct {
	CSRF, View, Sort, Order string
}

func (s *Server) registryPlace(r *http.Request, view string) registryPlace {
	p := registryPlace{CSRF: s.csrf(r), View: view, Sort: r.FormValue("sort"), Order: r.FormValue("order")}
	if !slices.Contains([]string{"name", "votes", "stars"}, p.Sort) {
		p.Sort, p.Order = "votes", ""
	}
	if p.Order != "asc" && p.Order != "desc" {
		p.Order = firstOrder(p.Sort)
	}
	return p
}

func firstOrder(sort string) string {
	if sort == "name" {
		return "asc"
	}
	return "desc"
}

func (p registryPlace) URL() string {
	return "/registry?" + p.query()
}

func (p registryPlace) query() string {
	q := "view=" + url.QueryEscape(p.View)
	if p.Sort != "votes" || p.Order != "desc" {
		q += "&sort=" + p.Sort + "&order=" + p.Order
	}
	return q
}

func (p registryPlace) In(view string) string {
	p.View = view
	return p.URL()
}

func (p registryPlace) Status() string {
	return "/internal/registry-status?" + p.query()
}

func (p registryPlace) By(sort string) string {
	order := firstOrder(sort)
	if p.Sort == sort && p.Order == order {
		order = map[string]string{"asc": "desc", "desc": "asc"}[order]
	}
	p.Sort, p.Order = sort, order
	return p.URL()
}

func (p registryPlace) compare(a, b registryRow) int {
	if a.First != b.First {
		if a.First {
			return -1
		}
		return 1
	}
	votes, stars := cmp.Compare(b.Up-b.Down, a.Up-a.Down), cmp.Compare(b.Stars, a.Stars)
	first, second := votes, stars
	switch p.Sort {
	case "name":
		first, second = strings.Compare(a.shown(), b.shown()), 0
	case "stars":
		first, second = stars, votes
	}
	if p.Order != firstOrder(p.Sort) {
		first = -first
	}
	picks := 0
	if a.Pick != b.Pick {
		picks = 1
		if a.Pick {
			picks = -1
		}
	}
	return cmp.Or(first, second, picks, strings.Compare(a.shown(), b.shown()))
}

func (s *Server) registryScreen(w http.ResponseWriter, r *http.Request) {
	view := r.URL.Query().Get("view")
	if !slices.Contains(s.registryViews(), view) {
		view = registry.KindRules
	}
	if s.Conf.Current().Registry.CheckOnOpen && s.reg.Due() {
		s.reg.Refresh(s.registryArchive())
	}
	data := s.base(r, pageRegistry, "Registry - "+s.TitleName())
	addFlash(data, s.endedJobs(r.Context())...)
	data["Jobs"] = s.transfers.Jobs()
	data["Busy"] = s.transfers.Busy()
	place := s.registryPlace(r, view)
	data["Place"] = place
	s.fillRegistry(data, place)
	if view == registry.KindThemes || view == registry.KindTaggers || view == registry.KindPlugins {
		s.fillInstall(r, data, place)
	}
	if msg := r.URL.Query().Get("msg"); msg != "" {
		line := flashLine{Kind: cmp.Or(r.URL.Query().Get("kind"), "ok"), Msg: msg}
		if r.URL.Query().Get("to") == registry.KindPlugins {
			line.Link, line.LinkText = s.monbooruSettings(nil, registry.KindPlugins), "Settings ↗"
		}
		addFlash(data, line)
		data["CanonicalURL"] = place.URL()
	}
	s.renderPage(w, r, pageRegistry, data)
}

func (s *Server) fillRegistry(data map[string]any, place registryPlace) {
	v, view := s.reg.View(), place.View
	data["View"] = view
	data["Views"] = s.registryViews()
	data["Reg"] = v
	data["RegWeb"] = s.registryWeb()
	data["RegElsewhere"] = s.registryArchive() != registry.DefaultArchive
	data["RegNotice"] = v.Copy.Index.Notice
	data["RegState"] = registryState(v)
	data["RegWarn"] = v.Err != ""
	data["RegCfg"] = s.Conf.Current().Registry
	var rows []registryRow
	switch view {
	case registry.KindRules:
		rows = s.ruleSetRows(v)
	case registry.KindSites:
		plan := s.mapper.PlanSync(profileList(v.Copy))
		data["SiteSync"] = s.siteSync(plan)
		rows = s.registrySiteRows(v, plan)
	case registry.KindApps:
		rows = appRows(v)
	}
	for _, name := range v.Copy.Newer[view] {
		rows = append(rows, registryRow{Name: name, State: "needs a newer monloader", Newer: true})
	}
	slices.SortFunc(rows, place.compare)
	data["Rows"] = rows
	stars := place.Sort == "stars" || slices.ContainsFunc(rows, func(row registryRow) bool { return row.Stars > 0 })
	data["Stars"], data["Cols"] = stars, registryCols(view != registry.KindSites, stars, false, true)
}

func registryState(v registry.View) string {
	switch {
	case v.Refreshing:
		return "checking for changes..."
	case v.Err != "" && !v.Fetched:
		return v.Err + " · not fetched yet"
	case v.Err != "":
		return v.Err + " · list from " + humanSince(v.FetchedAt)
	case !v.Fetched:
		return "not fetched yet"
	}
	return "checked " + humanSince(v.FetchedAt)
}

func vote(v registry.View, kind, name string) (up, down, stars int, link string) {
	x := v.Votes[kind+"/"+name]
	return x.Up, x.Down, x.Stars, x.URL
}

func (s *Server) ruleSetRows(v registry.View) []registryRow {
	cfg := s.Conf.Current()
	added := map[string]config.RuleSet{}
	for _, rs := range cfg.RuleSets {
		added[rs.Name] = rs
	}
	var rows []registryRow
	for name, set := range v.Copy.Rules {
		row := registryRow{Name: name, Description: set.Description, By: set.By, Pick: slices.Contains(v.Copy.Index.Picks.Rules, name),
			Link: registry.EntryPage(s.registryWeb(), registry.KindRules, name)}
		row.Up, row.Down, row.Stars, row.VoteURL = vote(v, registry.KindRules, name)
		reason := v.Copy.Index.IsWithdrawn(registry.KindRules, name)
		block, isAdded := added[name]
		switch {
		case isAdded && reason != "":
			row.State, row.Why, row.Warn = "withdrawn", reason, true
		case isAdded && block.SHA256 != sets.Hash(v.Copy.Raw[registry.KindRules+"/"+name]):
			row.State, row.Action, row.ActionLabel = "added", "/rules/sets/"+name+"/update", "Update"
		case isAdded:
			row.State = "added"
		case reason != "":
			continue
		default:
			row.Action, row.ActionLabel = "/rules/sets/"+name+"/add", "Add"
		}
		if isAdded {
			row.Href = "/rules#set-" + name
		}
		rows = append(rows, row)
	}
	for _, rs := range cfg.RuleSets {
		if _, listed := v.Copy.Rules[rs.Name]; !listed {
			row := registryRow{Name: rs.Name, State: "not in the registry", Href: "/rules#set-" + rs.Name}
			if reason := v.Copy.Index.IsWithdrawn(registry.KindRules, rs.Name); reason != "" {
				row.State, row.Why, row.Warn = "withdrawn", reason, true
			}
			rows = append(rows, row)
		}
	}
	return rows
}

func (s *Server) registrySiteRows(v registry.View, plan mapping.SyncPlan) []registryRow {
	state := map[string]string{}
	for as, names := range map[string][]string{"new": plan.New, "changed": plan.Changed, "gone": plan.Gone} {
		for _, name := range names {
			state[name] = as
		}
	}
	names := map[string]bool{}
	for name := range v.Copy.Sites {
		names[name] = v.Copy.Index.IsWithdrawn(registry.KindSites, name) == ""
	}
	if len(v.Copy.Sites) > 0 {
		for _, name := range s.mapper.SyncedSites() {
			names[name] = true
		}
	}
	var rows []registryRow
	for name, shown := range names {
		if !shown {
			continue
		}
		site, listed := v.Copy.Sites[name]
		row := registryRow{Name: name, Description: site.Description, State: state[name], Href: "/sites?site=" + url.QueryEscape(name)}
		if listed {
			row.Link = registry.EntryPage(s.registryWeb(), registry.KindSites, name)
			row.Up, row.Down, row.Stars, row.VoteURL = vote(v, registry.KindSites, name)
		}
		switch why := plan.Kept[name]; {
		case row.State == "new":
			row.First, row.Warn, row.Show, row.Href = true, true, row.Href+"&update=1", ""
		case row.State == "changed":
			row.First, row.Warn, row.Show = true, true, row.Href+"&update=1"
		case row.State == "gone":
			row.First, row.Warn, row.Why = true, true, "the registry no longer lists it"
		case why != "":
			row.State, row.Why, row.Warn = "kept", why, true
		case s.mapper.ProfileEdited(name):
			row.State = "edited"
		}
		if listed && (row.State == "kept" || row.State == "edited") {
			row.Show = row.Href + "&update=1"
		}
		rows = append(rows, row)
	}
	return rows
}

func appRows(v registry.View) []registryRow {
	var rows []registryRow
	for name, a := range v.Copy.Apps {
		if v.Copy.Index.IsWithdrawn(registry.KindApps, name) != "" {
			continue
		}
		row := registryRow{Name: name, Title: a.Title, Description: a.Description, By: a.By, Platform: a.Platform,
			For: strings.Join(a.For, ", "), Link: registry.HTTPSLink(a.Source), Pick: slices.Contains(v.Copy.Index.Picks.Apps, name)}
		row.Up, row.Down, row.Stars, row.VoteURL = vote(v, registry.KindApps, name)
		rows = append(rows, row)
	}
	return rows
}

func (s *Server) registryRefresh(w http.ResponseWriter, r *http.Request) {
	s.reg.Refresh(s.registryArchive())
	http.Redirect(w, r, s.registryPlace(r, r.FormValue("view")).URL(), http.StatusSeeOther)
}

func (s *Server) registryStateFragment(w http.ResponseWriter, r *http.Request) {
	if !s.reg.View().Refreshing {
		w.Header().Set("HX-Trigger", "registry-changed")
		w.WriteHeader(http.StatusNoContent)
		return
	}
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	_, _ = fmt.Fprint(w, "checking for changes...")
}

func (s *Server) registryOptionsPost(w http.ResponseWriter, r *http.Request) {
	web := strings.TrimSpace(r.FormValue("web_url"))
	if web != "" {
		if u, err := url.Parse(web); err != nil || u.Scheme != "https" || u.Host == "" || u.User != nil {
			s.refuseOptions(w, r, "The registry's address is an https address.")
			return
		}
	}
	token := strings.TrimSpace(r.FormValue("hf_token"))
	err := s.Conf.Update(func(c *config.Config) error {
		c.Registry.CheckOnOpen = r.FormValue("check_on_open") == "1"
		c.Registry.CheckDaily = r.FormValue("check_daily") == "1"
		c.Registry.Install = r.FormValue("install") == "1"
		c.Registry.WebURL = web
		switch {
		case r.FormValue("clear_hf_token") == "1":
			c.Registry.HFToken = ""
		case token != "":
			c.Registry.HFToken = token
		}
		return nil
	})
	if err != nil {
		s.refuseOptions(w, r, err.Error())
		return
	}
	s.reg.Reread()
	s.registryFlash(w, r, "ok", "Options saved.")
}

func (s *Server) refuseOptions(w http.ResponseWriter, r *http.Request, msg string) {
	if inPlace(r) {
		retargetFlash(w, "#registry-options-flash", msg)
		return
	}
	s.registryFlash(w, r, "err", msg)
}

// registryFlash goes back to the view the form names, or for an install
// or a remove to its kind's.
func (s *Server) registryFlash(w http.ResponseWriter, r *http.Request, kind, msg string) {
	s.registryFlashTo(w, r, kind, msg, "")
}

func (s *Server) registryFlashTo(w http.ResponseWriter, r *http.Request, kind, msg, section string) {
	view := cmp.Or(r.FormValue("view"), r.FormValue("kind"))
	to := ""
	if section != "" {
		to = "&to=" + url.QueryEscape(section)
	}
	http.Redirect(w, r, s.registryPlace(r, view).URL()+"&kind="+kind+"&msg="+url.QueryEscape(msg)+to, http.StatusSeeOther)
}

type fieldRow struct {
	Field, Now, Theirs, Yours string
	Edited, Changed, Warn     bool
}

func (s *Server) siteUpdateDialog(w http.ResponseWriter, r *http.Request) {
	if data, ok := s.siteUpdateData(r, r.PathValue("name")); ok {
		s.RenderTemplate(w, "site_update", data)
		return
	}
	http.NotFound(w, r)
}

func (s *Server) siteUpdateData(r *http.Request, name string) (map[string]any, bool) {
	site, ok := s.reg.View().Copy.Sites[name]
	if !mapping.ValidCategoryName(name) || !ok {
		return nil, false
	}
	theirs := site.Profile()
	synced, _ := s.mapper.RegistryProfile(name)
	inUse, _ := s.mapper.Lookup(name)
	edited := s.mapper.EditedFields(name)
	var rows []fieldRow
	for _, f := range mapping.ProfileFields() {
		row := fieldRow{Field: f, Now: fieldText(synced, f), Theirs: fieldText(theirs, f), Edited: slices.Contains(edited, f)}
		if row.Edited {
			row.Yours = fieldText(inUse, f)
		}
		row.Changed = row.Now != row.Theirs
		if !row.Changed && !row.Edited {
			continue
		}
		switch f {
		case "hosts":
			row.Warn = slices.ContainsFunc(theirs.Hosts, func(h string) bool { return !slices.Contains(synced.Hosts, h) })
		case "options":
			for k := range theirs.Options {
				if _, had := synced.Options[k]; !had {
					row.Warn = true
				}
			}
		}
		rows = append(rows, row)
	}
	changed := slices.ContainsFunc(rows, func(row fieldRow) bool { return row.Changed })
	return map[string]any{"Name": name, "Rows": rows, "Changed": changed, "Kept": s.mapper.PlanSync(profileList(s.reg.View().Copy)).Kept[name], "CSRF": s.csrf(r), "Description": site.Description}, true
}

func (s *Server) siteUseRegistry(w http.ResponseWriter, r *http.Request) {
	name, field := r.PathValue("name"), r.PathValue("field")
	if !mapping.ValidCategoryName(name) || !slices.Contains(mapping.ProfileFields(), field) {
		http.NotFound(w, r)
		return
	}
	if err := s.mapper.UseRegistry(name, field); err != nil {
		s.redirectFlash(w, r, "err", err.Error())
		return
	}
	s.refreshSiteLists()
	http.Redirect(w, r, "/sites?site="+url.QueryEscape(name)+"&update=1", http.StatusSeeOther)
}

func fieldText(p mapping.Profile, field string) string {
	switch s := mapping.FieldJSON(p, field); s {
	case "null", `""`, "{}", "[]":
		return "none"
	default:
		return s
	}
}

func (s *Server) fillInstall(r *http.Request, data map[string]any, place registryPlace) {
	v, view := s.reg.View(), place.View
	var st install.View
	banner := ""
	switch {
	case s.Conf.Current().Registry.Install:
		st, banner = s.Installs.State(r.Context(), view)
	case view != registry.KindThemes || s.hasPairedToken(monwire.AppMonbooru):
		banner = installsOff
	}
	data["Install"] = true
	data["InstallBanner"] = banner
	data["MonbooruWeb"] = s.monbooruWebBase()
	var rows []installRow
	switch view {
	case registry.KindThemes:
		if banner != "" && s.hasPairedToken(monwire.AppMonbooru) {
			data["InstallBanner"] = banner + " Themes install into monloader only."
		}
		data["AppHeads"] = s.themeTargets(banner)
		rows = s.themeRows(v, st, banner)
	case registry.KindTaggers:
		var heads []string
		if banner == "" {
			for _, w := range st.Workers {
				heads = append(heads, w.Name)
			}
			if len(heads) == 0 {
				data["InstallBanner"] = "monbooru has no worker."
			}
		}
		data["AppHeads"] = heads
		rows = s.taggerRows(v, st, banner)
	case registry.KindPlugins:
		if banner == "" {
			data["AppHeads"] = []string{targetMonbooru}
		}
		rows = s.pluginRows(v, st, banner)
	}
	heads, _ := data["AppHeads"].([]string)
	places := slices.Clone(heads)
	for _, row := range rows {
		for _, m := range row.Models {
			for _, on := range m.Rows {
				places = append(places, on.Target)
			}
		}
	}
	several := len(heads) > 0 && len(places) > 1
	data["AppHeads"], data["Places"], data["PlaceWidth"] = heads, several, placeWidth(places)
	for _, name := range v.Copy.Newer[view] {
		rows = append(rows, installRow{registryRow: registryRow{Name: name, State: "needs a newer monloader", Newer: true}})
	}
	slices.SortFunc(rows, func(a, b installRow) int { return place.compare(a.registryRow, b.registryRow) })
	data["InstallRows"] = rows
	stars := place.Sort == "stars" || slices.ContainsFunc(rows, func(row installRow) bool { return row.Stars > 0 })
	data["Stars"], data["Cols"] = stars, registryCols(false, stars, several, len(heads) > 0)
}

// registryCols counts a table's columns: name, description and votes, then by,
// the stars, the place and the last two where they are shown.
func registryCols(by, stars, places, last bool) int {
	n := 3
	for _, shown := range []bool{by, stars, places} {
		if shown {
			n++
		}
	}
	if last {
		n += 2
	}
	return n
}

// placeWidth is the width in pixels the longest of the places a line starts
// with takes, between 9 and 14 characters and the gap after it.
func placeWidth(places []string) int {
	longest := 9
	for _, p := range places {
		longest = max(longest, utf8.RuneCountInString(p))
	}
	return (min(longest, 14)*72 + 81) / 10
}

func (s *Server) endedJobs(ctx context.Context) []flashLine {
	var ended []flashLine
	for _, j := range s.transfers.Ended() {
		did, verb := "Installed ", "install "
		if j.Update {
			did, verb = "Updated ", "update "
		}
		if j.State != registry.JobDone {
			ended = append(ended, flashLine{Kind: "err", Msg: "Could not " + verb + j.Name + " in " + j.Target + ": " + strings.TrimSuffix(j.Reason, ".") + "."})
			continue
		}
		if j.Kind != registry.KindPlugins {
			ended = append(ended, flashLine{Kind: "ok", Msg: did + j.Name + " in " + j.Target + "."})
			continue
		}
		st, banner := s.Installs.State(ctx, registry.KindPlugins)
		if i := slices.IndexFunc(st.Plugins, func(p install.Plugin) bool { return p.Name == j.Name }); j.Update && banner == "" && i >= 0 && installer.PluginUp(st.Plugins[i].State) {
			ended = append(ended, flashLine{Kind: "ok", Msg: "Updated " + j.Name + "; monbooru started it again."})
			continue
		}
		line := flashLine{Kind: "ok", Msg: did + j.Name + ". Enable it in monbooru: Settings > Plugins and themes."}
		if link := s.monbooruSettings(url.Values{"enable": {j.Name}}, "plugins"); link != "" {
			line.Msg, line.Link, line.LinkText = did+j.Name+".", link, "Enable it in monbooru ↗"
		}
		ended = append(ended, line)
		if banner == "" {
			if warn := cannotRun(j.Name, s.pluginModels(s.reg.View(), st, j.Name)); warn != "" {
				ended = append(ended, flashLine{Kind: "warn", Msg: warn})
			}
		}
	}
	return ended
}

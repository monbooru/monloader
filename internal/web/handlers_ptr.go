package web

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"os"
	"strconv"
	"strings"
	"time"

	"github.com/monbooru/moncore/logx"
	"github.com/monbooru/monloader/internal/api"
	"github.com/monbooru/monloader/internal/config"
	"github.com/monbooru/monloader/internal/contrib"
	"github.com/monbooru/monloader/internal/ptr"
	"github.com/monbooru/monwire/loader"
)

type ptrEngine interface {
	api.PTRService

	Enable() error
	Disable()
	Pause()
	Resume()
	Retry()
	Delete() error
	AccessKey() string
	SetAccessKey(key string)
	DataPath() string
	SetDataPath(path string) bool
	Address() string
	SetAddress(addr string) bool
	SetMinFreeGB(gb int)
	SetFetchSleep(seconds float64)
	ContribAccount(ctx context.Context) (*ptr.Account, error)
}

type ptrView struct {
	Status   ptr.Status
	Address  string
	DataPath string
	// Typically a docker run without the volume mounted; an index built
	// there dies with the container.
	PathMissing bool
	HasIndex    bool
	FreeBytes   int64
	MinFreeGB   int
	BelowFloor  bool
	Percent     int
	CSRFToken   string
}

func (s *Server) ptrData(r *http.Request) ptrView {
	cfg := s.Conf.Current().PTR
	st := s.ptr.Status()
	// From the engine, not the config: a path saved but not yet restarted
	// into is not the index the state, size and delete act on.
	path := s.ptr.DataPath()
	v := ptrView{
		Status:    st,
		Address:   s.ptr.Address(),
		DataPath:  path,
		HasIndex:  ptr.IndexExists(path),
		FreeBytes: ptr.FreeBytes(path),
		MinFreeGB: cfg.MinFreeGB,
		CSRFToken: s.csrf(r),
	}
	_, statErr := os.Stat(path)
	v.PathMissing = os.IsNotExist(statErr)
	v.BelowFloor = !v.HasIndex && v.MinFreeGB > 0 && v.FreeBytes > 0 && v.FreeBytes < int64(v.MinFreeGB)<<30
	// Blobs weight updates by volume; the update count is the fallback
	// without a blob census.
	if st.Progress.BlobsTotal > 0 {
		v.Percent = int(float64(st.Progress.BlobsDone) / float64(st.Progress.BlobsTotal) * 100)
	} else if st.Progress.UpdateCount > 0 {
		v.Percent = int(float64(st.Progress.UpdateIndex) / float64(st.Progress.UpdateCount) * 100)
	}
	return v
}

func (s *Server) ptrScreen(w http.ResponseWriter, r *http.Request) {
	data := s.base(r, "ptr", "Public Tag Repository - "+s.TitleName())
	data["PTR"] = s.ptrData(r)
	if msg := r.URL.Query().Get("msg"); msg != "" {
		addFlash(data, flashLine{Kind: cmp.Or(r.URL.Query().Get("kind"), "ok"), Msg: msg})
		data["CanonicalURL"] = "/ptr"
	}
	s.renderPage(w, r, "ptr", data)
}

func (s *Server) ptrStatusFragment(w http.ResponseWriter, r *http.Request) {
	s.RenderTemplate(w, "ptr_body", map[string]any{"PTR": s.ptrData(r)})
}

func (s *Server) ptrEnable(w http.ResponseWriter, r *http.Request) {
	if err := s.applyPTREnabled(true); err != nil {
		s.ptrRedirect(w, r, "err", err.Error())
		return
	}
	s.ptrRedirect(w, r, "ok", "PTR sync started.")
}

// A persist failure is only logged: the engine did change.
func (s *Server) applyPTREnabled(on bool) error {
	saved := s.Conf.Current().PTR
	if on == s.ptr.Enabled() && on == saved.Enabled {
		return nil
	}
	// Turning the sync on asks for it to run, so a held pause goes.
	resume := on && saved.Paused
	if on {
		if resume {
			s.ptr.Resume()
		}
		if err := s.ptr.Enable(); err != nil {
			return err
		}
	} else {
		s.ptr.Disable()
	}
	err := s.Conf.Update(func(c *config.Config) error {
		c.PTR.Enabled = on
		if resume {
			c.PTR.Paused = false
		}
		return nil
	})
	if err != nil {
		logx.Warnf("ptr: could not persist the enabled flag: %v", err)
	}
	return nil
}

func (s *Server) ptrHold(act func(), paused bool, msg string) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		act()
		if err := s.Conf.Update(func(c *config.Config) error { c.PTR.Paused = paused; return nil }); err != nil {
			logx.Warnf("ptr: could not persist the pause: %v", err)
		}
		s.ptrRedirect(w, r, "ok", msg)
	}
}

// The button shows only in the error state, so a stale tab can reach this after
// a disable or a delete, where a retry would sync from zero.
func (s *Server) ptrRetry(w http.ResponseWriter, r *http.Request) {
	if !s.Conf.Current().PTR.Enabled {
		s.ptrRedirect(w, r, "err", "The PTR lookup is off - enable it to sync.")
		return
	}
	s.ptr.Retry()
	s.ptrRedirect(w, r, "ok", "Retrying the PTR sync.")
}

// While an index is open, the data path and the address wait for a restart.
func (s *Server) savePTR(w http.ResponseWriter, r *http.Request) {
	path := strings.TrimSpace(r.FormValue("data_path"))
	if path == "" {
		s.refuseSave(w, r, "Data path required.")
		return
	}
	f := formEdits{r: r}
	f.text("address", "address must be an http(s) URL", config.IsHTTPURL, func(c *config.Config, v string) { c.PTR.Address = v })
	f.seconds("fetch_sleep", "delay between updates", func(c *config.Config, v float64) { c.PTR.FetchSleep = v })
	f.int("min_free_gb", "free space needed", 0, func(c *config.Config, n int) { c.PTR.MinFreeGB = n })
	if len(f.bad) > 0 {
		s.refuseSave(w, r, strings.Join(f.bad, "; ")+" - nothing was saved.")
		return
	}
	// A running sync is not repointed, so the engine never checks the new
	// path; unchecked, it would break the lookup backend at the next restart.
	enabled := r.FormValue("enabled") == "1"
	if enabled {
		if err := ptr.CheckDataPath(path); err != nil {
			s.refuseSave(w, r, err.Error())
			return
		}
	}
	err := s.Conf.Update(func(c *config.Config) error {
		c.PTR.DataPath = path
		if v := strings.TrimSpace(r.FormValue("access_key")); v != "" {
			c.PTR.AccessKey = v
		}
		f.apply(c)
		return nil
	})
	if err != nil {
		s.refuseSave(w, r, "Could not save: "+err.Error())
		return
	}
	var later []string
	if s.ptr.DataPath() != path {
		later = append(later, "data path")
	}
	if s.ptr.Address() != s.Conf.Current().PTR.Address {
		later = append(later, "address")
	}
	if err := s.applyPTREnabled(enabled); err != nil {
		s.redirectFlash(w, r, "err", "Saved, but the sync could not start: "+err.Error())
		return
	}
	if len(later) > 0 {
		verb := "applies"
		if len(later) > 1 {
			verb = "apply"
		}
		s.redirectFlash(w, r, "ok", "Saved. The new "+strings.Join(later, " and ")+" "+verb+" after a restart.")
		return
	}
	s.redirectFlash(w, r, "ok", "Saved.")
}

func (s *Server) ptrClearKey(w http.ResponseWriter, r *http.Request) {
	err := s.Conf.Update(func(c *config.Config) error { c.PTR.AccessKey = ""; return nil })
	s.saveFlash(w, r, err, "PTR access key cleared.")
}

// Posted from settings, so the flash returns there, not to the ptr page.
func (s *Server) ptrDelete(w http.ResponseWriter, r *http.Request) {
	if err := s.ptr.Delete(); err != nil {
		s.redirectFlash(w, r, "err", "Could not delete: "+err.Error())
		return
	}
	if err := s.Conf.Update(func(c *config.Config) error { c.PTR.Enabled = false; return nil }); err != nil {
		logx.Warnf("ptr: deleted but could not persist the flag: %v", err)
	}
	s.redirectFlash(w, r, "ok", "PTR index deleted.")
}

func (s *Server) ptrRedirect(w http.ResponseWriter, r *http.Request, kind, msg string) {
	http.Redirect(w, r, "/ptr?kind="+kind+"&msg="+url.QueryEscape(msg), http.StatusSeeOther)
}

type ptrAccountView struct {
	HasKey      bool
	Acc         *ptr.Account
	Permissions string
	Paused      bool
	FetchErr    string
}

func permissionWords(acc *ptr.Account) string {
	var parts []string
	if acc.Type.CanCreateMappings() {
		parts = append(parts, "add tags")
	}
	if acc.Type.CanSend(loader.ContribSibling) || acc.Type.CanSend(loader.ContribParent) {
		parts = append(parts, "suggest / petition aliases and implications")
	}
	if len(parts) == 0 {
		return "read only"
	}
	return strings.Join(parts, "; ")
}

func (s *Server) ptrAccountData(r *http.Request) ptrAccountView {
	v := ptrAccountView{
		HasKey: s.ptr.HasPersonalKey(),
	}
	if !v.HasKey {
		return v
	}
	ctx, cancel := context.WithTimeout(r.Context(), 10*time.Second)
	defer cancel()
	acc, err := s.ptr.ContribAccount(ctx)
	if errors.Is(err, ptr.ErrPaused) {
		v.Paused = true
		return v
	}
	if err != nil {
		v.FetchErr = err.Error()
		return v
	}
	v.Acc = acc
	v.Permissions = permissionWords(acc)
	return v
}

// Lazy and apart from the 2s status poll, which must never reach the
// repository.
func (s *Server) ptrAccountFragment(w http.ResponseWriter, r *http.Request) {
	if !s.ptr.Enabled() {
		return
	}
	s.RenderTemplate(w, "ptr_account", s.ptrAccountData(r))
}

func (s *Server) ptrAccountCreate(w http.ResponseWriter, r *http.Request) {
	if !s.ptr.Enabled() {
		http.Error(w, "PTR disabled.", http.StatusConflict)
		return
	}
	ctx, cancel := context.WithTimeout(r.Context(), 30*time.Second)
	defer cancel()
	failure := contrib.CreateAccount(ctx, s.ptr, func(key string) error {
		return s.Conf.Update(func(c *config.Config) error {
			c.PTR.AccessKey = key
			return nil
		})
	})
	if failure != nil {
		cornerSaid(w, "err", sentence(failure.Msg))
		s.RenderTemplate(w, "ptr_account", s.ptrAccountData(r))
		return
	}
	s.RenderTemplate(w, "ptr_account", s.ptrAccountData(r))
	// The contributions card gates on this account, so it is refreshed
	// out of band now.
	contrib := s.ptrContribData(r)
	contrib.OOB = true
	s.RenderTemplate(w, "ptr_contrib", contrib)
}

// The one place the personal key renders; settings shows only set / not set.
func (s *Server) ptrRevealKey(w http.ResponseWriter, r *http.Request) {
	key := s.ptr.AccessKey()
	if key == "" {
		http.Error(w, "No personal key.", http.StatusNotFound)
		return
	}
	w.Header().Set("Cache-Control", "no-store")
	s.RenderTemplate(w, "ptr_account_key", key)
}

type ptrContribItemView struct {
	ID      int64
	Kind    string
	Label   string
	Link    string
	Origin  string
	Error   string
	Sent    string
	Outcome string
	// Only an applied mapping add has an honest withdraw: a removal petition.
	Rescindable bool
}

type ptrContribView struct {
	OOB         bool
	NoAccount   bool
	NotReady    bool
	SendRunning bool
	Activity    ptrActivityView
	Unsent      []ptrContribItemView
	HasFailed   bool
	History     []ptrContribItemView
	Page        int
	TotalPages  int
}

type ptrActivityCell struct {
	Level int
	Title string
}

type ptrActivityWeek struct {
	Month string
	Days  []ptrActivityCell
}

type ptrActivityView struct {
	Total int
	Weeks []ptrActivityWeek
}

// Cell depth is relative to the year's busiest day, so a light
// contributor still gets a readable ramp.
func ptrActivity(daily map[string]int, now time.Time) ptrActivityView {
	start := now.AddDate(0, 0, -364)
	start = start.AddDate(0, 0, -int(start.Weekday()))
	var v ptrActivityView
	peak := 0
	for d := start; !d.After(now); d = d.AddDate(0, 0, 1) {
		n := daily[d.Format("2006-01-02")]
		v.Total += n
		peak = max(peak, n)
	}
	prev := time.Month(0)
	for d := start; !d.After(now); {
		var wk ptrActivityWeek
		if m := d.Month(); m != prev && d.Day() <= 7 {
			wk.Month = strings.ToLower(m.String()[:3])
		}
		prev = d.Month()
		for i := 0; i < 7 && !d.After(now); i++ {
			day := d.Format("2006-01-02")
			n := daily[day]
			cell := ptrActivityCell{Title: fmt.Sprintf("%s - %d contribution", day, n)}
			if n != 1 {
				cell.Title += "s"
			}
			if n > 0 {
				cell.Level = (4*n + peak - 1) / peak
			}
			wk.Days = append(wk.Days, cell)
			d = d.AddDate(0, 0, 1)
		}
		v.Weeks = append(v.Weeks, wk)
	}
	return v
}

var contribKindLabels = map[string]string{
	loader.ContribMappingAdd:      "add",
	loader.ContribMappingPetition: "tag removal",
	loader.ContribSibling:         "alias",
	loader.ContribParent:          "implication",
	loader.ContribSiblingPetition: "alias removal",
	loader.ContribParentPetition:  "implication removal",
}

func contribKindLabel(kind string) string {
	return cmp.Or(contribKindLabels[kind], kind)
}

// A denial is invisible in the protocol, so a long pending age is all
// anyone can know.
func contribOutcomeLabel(outcome string, committedAt int64) string {
	if outcome == ptr.OutcomeNotTaken {
		return "not taken"
	}
	if outcome != "" {
		return outcome
	}
	days := int(time.Since(time.Unix(committedAt, 0)).Hours() / 24)
	return fmt.Sprintf("pending %dd", days)
}

func contribItemView(mbBase string, id int64, kind, tag, tag2 string, hash []byte) ptrContribItemView {
	return ptrContribItemView{
		ID:    id,
		Kind:  contribKindLabel(kind),
		Label: ptr.ContribItemLabel(kind, tag, tag2, hash),
		Link:  ptr.ContribItemLink(mbBase, kind, tag, hash),
	}
}

func (s *Server) ptrContribData(r *http.Request) ptrContribView {
	v := ptrContribView{
		NoAccount: !s.ptr.HasPersonalKey(),
		NotReady:  !s.ptr.CaughtUp(),
	}
	if v.NoAccount {
		return v
	}
	v.SendRunning = s.queue.ContribSendLive()
	store := s.ptr.Contrib()
	if store == nil {
		return v
	}
	now := time.Now()
	// 371 covers the 364-day window plus the roll back to its Sunday.
	if daily, err := store.LogDaily(now.AddDate(0, 0, -371).Unix()); err == nil {
		v.Activity = ptrActivity(daily, now)
	}
	mbBase := s.monbooruWebBase()
	if unsent, err := store.Unsent(); err == nil {
		for _, it := range unsent {
			row := contribItemView(mbBase, it.ID, it.Kind, it.Tag, it.Tag2, it.Hash)
			row.Origin, row.Error = it.Origin, it.Error
			v.Unsent = append(v.Unsent, row)
			if it.Status == "failed" {
				v.HasFailed = true
			}
		}
	}
	total, _ := store.LogCount()
	page, totalPages := pageWindow(r, total)
	v.Page, v.TotalPages = page, totalPages
	if rows, err := store.LogPage(pageSize, (page-1)*pageSize); err == nil {
		for _, row := range rows {
			h := contribItemView(mbBase, row.ID, row.Kind, row.Tag, row.Tag2, row.Hash)
			h.Sent = time.Unix(row.CommittedAt, 0).In(time.Local).Format("01-02 15:04")
			h.Outcome = contribOutcomeLabel(row.Outcome, row.CommittedAt)
			h.Rescindable = row.Kind == loader.ContribMappingAdd && row.Outcome == ptr.OutcomeApplied
			v.History = append(v.History, h)
		}
	}
	return v
}

func (s *Server) ptrContribFragment(w http.ResponseWriter, r *http.Request) {
	if !s.ptr.Enabled() {
		return
	}
	s.RenderTemplate(w, "ptr_contrib", s.ptrContribData(r))
}

func (s *Server) ptrContribRetry(w http.ResponseWriter, r *http.Request) {
	if refusal := contrib.SendRefusal(r.Context(), s.ptr); refusal != nil {
		cornerRefused(w, sentence(refusal.Msg))
		return
	}
	if s.queue.ContribSendLive() {
		cornerRefused(w, "A send is already running.")
		return
	}
	s.queue.EnqueueContrib(nil, true)
	s.RenderTemplate(w, "ptr_contrib", s.ptrContribData(r))
}

func (s *Server) ptrContribRescindUnsent(w http.ResponseWriter, r *http.Request) {
	store := s.ptr.Contrib()
	if store == nil {
		http.Error(w, "PTR disabled.", http.StatusConflict)
		return
	}
	msg := ""
	if id, err := strconv.ParseInt(r.PathValue("id"), 10, 64); err == nil {
		switch ok, rerr := store.Rescind(id); {
		case rerr != nil:
			msg = "Could not rescind: " + rerr.Error()
		case !ok:
			// The row moved to sending since the render.
			msg = "That contribution is already on its way out."
		}
	}
	if msg != "" {
		cornerSaid(w, "err", msg)
	}
	s.RenderTemplate(w, "ptr_contrib", s.ptrContribData(r))
}

func (s *Server) ptrContribLogRescind(w http.ResponseWriter, r *http.Request) {
	store := s.ptr.Contrib()
	if store == nil {
		http.Error(w, "PTR disabled.", http.StatusConflict)
		return
	}
	if id, err := strconv.ParseInt(r.PathValue("id"), 10, 64); err == nil {
		if msg := s.rescindCommittedAdd(r.Context(), store, id); msg != "" {
			cornerSaid(w, "err", sentence(msg))
		}
	}
	s.RenderTemplate(w, "ptr_contrib", s.ptrContribData(r))
}

func (s *Server) rescindCommittedAdd(ctx context.Context, store *ptr.ContribStore, logID int64) string {
	if refusal := contrib.SendRefusal(ctx, s.ptr); refusal != nil {
		return refusal.Msg
	}
	itemID, rerr := contrib.RescindCommittedAdd(s.ptr, store, logID)
	if rerr != nil {
		return rerr.Msg
	}
	s.queue.EnqueueContrib([]int64{itemID}, false)
	return ""
}

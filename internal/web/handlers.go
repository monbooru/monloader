package web

import (
	"context"
	"encoding/json"
	"fmt"
	"html"
	"html/template"
	"maps"
	"net/http"
	"slices"
	"strconv"
	"strings"
	"time"
	"unicode/utf16"
	"unicode/utf8"

	"github.com/monbooru/monloader/internal/api"
	"github.com/monbooru/monloader/internal/config"
	"github.com/monbooru/monloader/internal/ptr"
	"github.com/monbooru/monloader/internal/queue"
	"github.com/monbooru/monloader/internal/shared/contract"
	"github.com/monbooru/monloader/internal/shared/logx"
	"github.com/monbooru/monloader/internal/shared/webui"
)

func (s *Server) addScreen(w http.ResponseWriter, r *http.Request) {
	data := s.base(r, "add", s.titleName())
	data["MD5LookupOff"] = s.md5LookupOff()
	data["ItemChoices"] = s.itemsChoices(0)
	s.render(w, "add", data)
}

func (s *Server) notFound(w http.ResponseWriter, r *http.Request) {
	if strings.HasPrefix(r.URL.Path, "/api/") {
		api.NotFound(w)
		return
	}
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	w.WriteHeader(http.StatusNotFound)
	s.render(w, "notfound", s.base(r, "", "not found"))
}

func (s *Server) enqueueForm(w http.ResponseWriter, r *http.Request) {
	if msg := s.monbooruBlocked(); msg != "" {
		cornerRefused(w, msg)
		return
	}
	if fields := strings.Fields(r.FormValue("url")); len(fields) > 1 {
		s.enqueueList(w, r, fields)
		return
	}
	target := config.NormalizeURL(strings.TrimSpace(r.FormValue("url")))
	if target == "" {
		cornerRefused(w, "Enter a URL or an MD5 hash.")
		return
	}
	if md5, ok := hashImportTarget(target); ok {
		if len(s.mapper.LookupSites()) == 0 {
			cornerRefused(w, "MD5 lookup is off: no site in the lookup chain. Add one on Sites.")
			return
		}
		s.queue.EnqueueHashImport(md5, queue.Options{})
	} else if looksLikeSHA256(target) {
		cornerRefused(w, sha256AddHint(s.ptr.Status()))
		return
	} else if !config.IsHTTPURL(target) {
		cornerRefused(w, "Enter a valid http(s) URL or an MD5 hash.")
		return
	} else {
		items, ok := parseItems(r.FormValue("items"))
		if !ok {
			cornerRefused(w, "Pick how many posts to fetch.")
			return
		}
		s.queue.Enqueue(target, queue.Options{}.WithItems(items))
	}
	s.afterAdd(w, r, nil)
}

func (s *Server) enqueueList(w http.ResponseWriter, r *http.Request, fields []string) {
	items, ok := parseItems(r.FormValue("items"))
	if !ok {
		cornerRefused(w, "Pick how many posts to fetch.")
		return
	}
	lookupOff := len(s.mapper.LookupSites()) == 0
	seen := map[string]bool{}
	var queued, repeats int
	var notURL, sha256s, md5Off []string
	for _, f := range fields {
		target := config.NormalizeURL(f)
		md5, isHash := hashImportTarget(target)
		key := target
		if isHash {
			key = "md5:" + md5
		}
		if seen[key] {
			repeats++
			continue
		}
		seen[key] = true
		switch {
		case isHash && lookupOff:
			md5Off = append(md5Off, f)
		case isHash:
			s.queue.EnqueueHashImport(md5, queue.Options{})
			queued++
		case looksLikeSHA256(target):
			sha256s = append(sha256s, f)
		case !config.IsHTTPURL(target):
			notURL = append(notURL, f)
		default:
			s.queue.Enqueue(target, queue.Options{}.WithItems(items))
			queued++
		}
	}
	msg := fmt.Sprintf("Queued %d.", queued)
	if repeats > 0 {
		msg = fmt.Sprintf("Queued %d, repeats left out: %d.", queued, repeats)
	}
	if queued > 0 {
		cornerSaid(w, "ok", msg)
	}
	var lines []flashLine
	kind := "warn"
	if queued == 0 {
		kind = "err"
	}
	for _, refused := range []struct {
		why     string
		entries []string
	}{
		{"not an http(s) URL or an MD5 hash", notURL},
		{"a SHA-256 cannot be imported", sha256s},
		{"MD5 lookup is off, no site is in the lookup chain", md5Off},
	} {
		if len(refused.entries) > 0 {
			lines = append(lines, flashLine{Kind: kind, Msg: "Not queued, " + refused.why + ": " + listShort(refused.entries)})
		}
	}
	if queued == 0 {
		flashLines(w, lines)
		return
	}
	if len(lines) > 0 && !onQueueScreen(r) {
		w.Header().Set("HX-Retarget", "#add-flash")
		flashLines(w, lines)
		return
	}
	s.afterAdd(w, r, lines)
}

func listShort(entries []string) string {
	const shown, width = 3, 60
	var out []string
	for _, e := range entries[:min(len(entries), shown)] {
		if r := []rune(e); len(r) > width {
			e = string(r[:width]) + "..."
		}
		out = append(out, e)
	}
	list := strings.Join(out, ", ")
	if len(entries) > shown {
		list += fmt.Sprintf(" and %d more", len(entries)-shown)
	}
	if strings.HasSuffix(list, "...") {
		return list
	}
	return list + "."
}

// A redirect would reload the queue screen and drop its
// expand/collapse state.
func (s *Server) afterAdd(w http.ResponseWriter, r *http.Request, note []flashLine) {
	if onQueueScreen(r) {
		w.Header().Set("HX-Retarget", "#queue-rows")
		w.Header().Set("HX-Reswap", "innerHTML")
		s.queueRows(w, r)
		fmt.Fprint(w, `<div id="add-flash" class="field-hint" hx-swap-oob="true">`)
		flashLines(w, note)
		fmt.Fprint(w, `</div>`)
		return
	}
	w.Header().Set("HX-Redirect", "/queue")
}

// The controls are disabled client-side too; this guards a stale page.
func (s *Server) monbooruBlocked() string {
	if !s.monbooruConfigured() {
		return "No monbooru address set, so downloads are off. Set it in Settings."
	}
	if s.cfg.Current().Monbooru.Unconfigured() {
		return "Not paired with monbooru, so downloads are off. Pair it in Settings."
	}
	if s.monbooruPaused() {
		return "The monbooru connection is paused, so downloads are off. Click the dot in the footer to resume."
	}
	return ""
}

// Lower-cased before the prefix trim: a hash pasted upper-case carries an
// upper-case prefix.
func hashImportTarget(s string) (string, bool) {
	s = strings.TrimPrefix(strings.ToLower(s), "md5:")
	if config.IsHexHash(s, 32) {
		return s, true
	}
	return "", false
}

func looksLikeSHA256(s string) bool {
	return config.IsHexHash(strings.TrimPrefix(strings.ToLower(s), "sha256:"), 64)
}

func sha256AddHint(st ptr.Status) string {
	if st.Enabled && st.Queryable {
		return "A SHA-256 is for looking tags up from the PTR (via monbooru), not for importing here - paste an MD5 or a URL."
	}
	return "A SHA-256 cannot be imported. Paste an MD5 hash or a URL."
}

type itemsChoice struct {
	Value    string
	Label    string
	Selected bool
}

var itemsPresets = []int{1, 5, 10, 20, 50, 100, 200, 500, 1000}

// A pick past the cap is offered because the queue fetches it in cap-sized windows.
func (s *Server) itemsChoices(current int) []itemsChoice {
	limit := s.cfg.Current().Downloader.MaxItemsPerJob
	nums := slices.Clone(itemsPresets)
	for _, n := range []int{limit, current} {
		if n > 0 && !slices.Contains(nums, n) {
			nums = append(nums, n)
		}
	}
	slices.Sort(nums)
	out := make([]itemsChoice, 0, len(nums)+1)
	for _, n := range nums {
		c := itemsChoice{Value: strconv.Itoa(n), Label: "up to " + strconv.Itoa(n), Selected: n == current}
		if n == limit {
			c.Value, c.Selected = "", current == 0 || current == limit
		}
		out = append(out, c)
	}
	return append(out, itemsChoice{Value: "all", Label: "all", Selected: current == queue.ItemsAll})
}

// "" keeps the cap.
func parseItems(v string) (int, bool) {
	switch v {
	case "":
		return 0, true
	case "all":
		return queue.ItemsAll, true
	}
	n, err := strconv.Atoi(v)
	return n, err == nil && n > 0
}

func (s *Server) md5LookupOff() bool {
	for _, src := range s.mapper.LookupChain() {
		if !src.Similarity && s.mapper.SourceQueryable(src, s.sim.Missing) {
			return false
		}
	}
	return true
}

func retargetFlash(w http.ResponseWriter, target, msg string) {
	w.Header().Set("HX-Retarget", target)
	w.Header().Set("HX-Reswap", "innerHTML")
	w.Header().Set("HX-Reselect", "unset")
	flashFragment(w, "err", msg)
}

type flashLine struct{ Kind, Msg, Link, LinkText string }

func flashHTML(lines []flashLine) template.HTML {
	var b strings.Builder
	for _, l := range lines {
		fmt.Fprintf(&b, `<div class="flash flash-%s">%s`, l.Kind, html.EscapeString(l.Msg))
		if l.Link != "" {
			fmt.Fprintf(&b, ` <a href="%s" target="_blank" rel="noopener">%s</a>`, html.EscapeString(l.Link), html.EscapeString(l.LinkText))
		}
		b.WriteString("</div>")
	}
	return template.HTML(b.String())
}

func writeInlineFlash(w http.ResponseWriter, kind, msg string) {
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	fmt.Fprint(w, flashHTML([]flashLine{{Kind: kind, Msg: msg}}))
}

func cornerFlash(w http.ResponseWriter, lines []flashLine, events map[string]any) {
	triggers := map[string]any{"action-flash": map[string]any{"text": flashHTML(lines)}}
	maps.Copy(triggers, events)
	if b, err := json.Marshal(triggers); err == nil {
		w.Header().Set("HX-Trigger", asciiJSON(b))
	}
}

func cornerSaid(w http.ResponseWriter, kind, msg string) {
	cornerFlash(w, []flashLine{{Kind: kind, Msg: msg}}, nil)
}

func capital(msg string) string {
	if msg == "" {
		return ""
	}
	return strings.ToUpper(msg[:1]) + msg[1:]
}

func sentence(msg string) string { return strings.TrimSuffix(capital(msg), ".") + "." }

func cornerRefused(w http.ResponseWriter, msg string) {
	cornerSaid(w, "err", msg)
	w.Header().Set("HX-Reswap", "none")
	writeInlineFlash(w, "err", msg)
}

func asciiJSON(b []byte) string {
	var sb strings.Builder
	for _, u := range utf16.Encode([]rune(string(b))) {
		if u < utf8.RuneSelf {
			sb.WriteByte(byte(u))
		} else {
			fmt.Fprintf(&sb, `\u%04x`, u)
		}
	}
	return sb.String()
}

func flashLines(w http.ResponseWriter, lines []flashLine) {
	for i, l := range lines {
		if i > 0 {
			fmt.Fprint(w, "<br>")
		}
		flashFragment(w, l.Kind, l.Msg)
	}
}

func flashFragment(w http.ResponseWriter, kind, msg string) {
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	fmt.Fprintf(w, `<span class="flash-%s">%s</span>`, kind, html.EscapeString(msg))
}

func (s *Server) monbooruWebBase() string {
	return s.cfg.Current().MonbooruWebBase()
}

func (s *Server) monbooruStatus(w http.ResponseWriter, r *http.Request) {
	// The pairing panel renders on Settings alone, and an approval must not
	// wait for the operator to open it. A paused link stays unprobed.
	if att := s.getPairAttempt(); att != nil && !s.monbooruPaused() {
		ctx, cancel := context.WithTimeout(r.Context(), 4*time.Second)
		s.claimMonbooruPair(ctx, att)
		cancel()
	}
	status, version := s.monbooruStatusCached(r.Context())
	s.renderConnLight(w, status, version)
	// The light is the one poll every screen runs, so it carries the nav
	// notice too, swapped only when the pending set moved.
	if n := s.pairNotice(); r.FormValue("seen") != n.Key() {
		n.OOB = true
		s.render(w, "webui/pair_notice", n)
	}
}

func (s *Server) setMonbooruPaused(paused bool) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		if err := s.cfg.Update(func(c *config.Config) error { c.Monbooru.Paused = paused; return nil }); err != nil {
			logx.Errorf("monbooru: could not persist the link hold: %v", err)
		}
		// What was stored, not what was asked: a failed save leaves the old
		// state in force. A live link renders checking, whose swap probes a
		// second later rather than at the next 15 s poll, on a fresh check.
		status := webui.ConnPaused
		if !s.monbooruPaused() {
			status = connChecking
			s.statusMu.Lock()
			s.monbooruConn = ""
			s.statusMu.Unlock()
		}
		s.renderConnLight(w, status, "")
	}
}

func (s *Server) renderConnLight(w http.ResponseWriter, status, version string) {
	// The poll must answer a resolved state: "checking" arms the load
	// trigger, so each swap would poll again a second later.
	s.render(w, "webui/peer_light", s.monbooruLight(status, version))
}

func (s *Server) monbooruLight(conn, version string) webui.PeerLight {
	return webui.PeerLight{
		Peer: contract.AppMonbooru, Href: s.monbooruWebBase(), Conn: conn, Version: version,
		Mismatch: s.monbooruAPIMismatch(), OffReason: monbooruOffReason(conn),
		StatusURL: "/internal/monbooru-status",
		PauseURL:  "/internal/monbooru/pause", ResumeURL: "/internal/monbooru/resume",
		CheckNow: conn == connChecking, Paired: s.hasPairedToken(contract.AppMonbooru),
		Seen: s.pairNotice().Key(),
	}
}

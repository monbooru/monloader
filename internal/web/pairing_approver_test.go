package web

import (
	"bytes"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"

	"github.com/monbooru/moncore/apitoken"
	"github.com/monbooru/moncore/app/link"
	"github.com/monbooru/moncore/pairing"
	"github.com/monbooru/monloader/internal/config"
	"github.com/monbooru/monwire"
)

func offerPair(t *testing.T, h http.Handler, body string) string {
	t.Helper()
	rr := record(h.ServeHTTP, httptest.NewRequest("POST", "/api/v1/pair/request", strings.NewReader(body)))
	var out map[string]string
	_ = json.Unmarshal(rr.Body.Bytes(), &out)
	if out["request_id"] == "" {
		t.Fatalf("no request_id: %s", rr.Body)
	}
	return out["request_id"]
}

func pairStatus(h http.Handler, id string) map[string]string {
	rr := record(h.ServeHTTP, httptest.NewRequest("GET", "/api/v1/pair/status?id="+id, nil))
	var out map[string]string
	_ = json.Unmarshal(rr.Body.Bytes(), &out)
	return out
}

func TestExtensionPairingHandshake(t *testing.T) {
	srv := newWebServer(t, "http://mb", "")
	h := srv.Handler()
	reqBody := `{"app":"monsender","requested_scopes":["read","write"]}`

	id := offerPair(t, h, reqBody)

	if pending := pairStatus(h, id); pending["status"] != "pending" || pending["token"] != "" {
		t.Fatalf("pending poll = %v, want the state and no token", pending)
	}

	areq := httptest.NewRequest("POST", "/settings/auth/pair/"+id+"/approve", nil)
	areq.SetPathValue("id", id)
	srv.monsenderPairApprove(httptest.NewRecorder(), areq)

	srr := record(h.ServeHTTP, httptest.NewRequest("GET", "/api/v1/pair/status?id="+id, nil))
	var st map[string]string
	_ = json.Unmarshal(srr.Body.Bytes(), &st)
	if len(st["token"]) != 32 || !srv.hasPairedToken("monsender") {
		t.Fatalf("claim failed: %v", st)
	}
	if srr.Header().Get("Access-Control-Allow-Origin") == "" {
		t.Error("pairing status missing CORS header")
	}
	if srr.Header().Get("Cache-Control") != "no-store" {
		t.Error("the token response must be no-store")
	}
	tok := srv.Conf.Current().Auth.Tokens.ByHash(apitoken.Hash(st["token"]))
	if tok == nil || !tok.HasScope(monwire.ScopeWrite) || !tok.HasScope(monwire.ScopeRead) {
		t.Errorf("issued token scopes wrong: %+v", tok)
	}

	if second := pairStatus(h, id); second["token"] != "" {
		t.Errorf("second poll = %v, want no second token", second)
	}
	if n := len(srv.Conf.Current().Auth.Tokens); n != 1 {
		t.Errorf("tokens minted = %d, want 1", n)
	}

	rr2 := record(h.ServeHTTP, httptest.NewRequest("POST", "/api/v1/pair/request", strings.NewReader(reqBody)))
	if rr2.Code != http.StatusConflict {
		t.Errorf("re-pair guard code = %d, want 409", rr2.Code)
	}

}

func TestExtPairRequestRejectsReservedApp(t *testing.T) {
	srv := newWebServer(t, "http://mb", "")
	h := srv.Handler()
	for _, app := range []string{"monbooru", "MonBooru"} {
		rr := record(h.ServeHTTP, httptest.NewRequest("POST", "/api/v1/pair/request", strings.NewReader(`{"app":"`+app+`"}`)))
		if rr.Code != http.StatusBadRequest {
			t.Errorf("app %q code = %d, want 400", app, rr.Code)
		}
	}
}

func TestExtPairingEmptyScopesMintsReadOnly(t *testing.T) {
	srv := newWebServer(t, "http://mb", "")
	h := srv.Handler()

	id := offerPair(t, h, `{"app":"monsender","requested_scopes":[]}`)

	areq := httptest.NewRequest("POST", "/settings/auth/pair/"+id+"/approve", nil)
	areq.SetPathValue("id", id)
	srv.monsenderPairApprove(httptest.NewRecorder(), areq)

	st := pairStatus(h, id)
	tok := srv.Conf.Current().Auth.Tokens.ByHash(apitoken.Hash(st["token"]))
	if tok == nil {
		t.Fatalf("no token minted: %v", st)
	}
	if !tok.HasScope(monwire.ScopeRead) || tok.HasScope(monwire.ScopeWrite) {
		t.Errorf("empty scopes should mint read-only, got %v", tok.Scopes)
	}
}

func TestPairingTableNamesTheGrantNotTheAsk(t *testing.T) {
	cases := []struct {
		name, requested, want, absent string
	}{
		{"an unimplemented scope", `["read","write","admin"]`, "read write", "admin"},
		{"no scopes at all", `[]`, "read", "write"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			srv := newWebServer(t, "http://mb", "")
			h := srv.Handler()
			rr := record(h.ServeHTTP, httptest.NewRequest("POST", "/api/v1/pair/request",
				strings.NewReader(`{"app":"monsender","requested_scopes":`+tc.requested+`}`)))
			if rr.Code != http.StatusOK {
				t.Fatalf("pair request status = %d: %s", rr.Code, rr.Body)
			}

			frag := record(srv.monsenderPairingFragment, httptest.NewRequest("GET", "/internal/monsender-pairing", nil))
			body := frag.Body.String()
			if !strings.Contains(body, ">"+tc.want+"<") {
				t.Errorf("scopes column should read %q:\n%s", tc.want, truncate(body))
			}
			if strings.Contains(body, tc.absent) {
				t.Errorf("scopes column names %q, which approving does not grant:\n%s", tc.absent, truncate(body))
			}
		})
	}
}

func TestMonsenderPairingRefreshesTokensOnTransition(t *testing.T) {
	srv := newWebServer(t, "http://mb", "")
	tok, _ := apitoken.New("monsender (paired)", config.AllScopes)
	tok.Paired = "monsender"
	addToken(t, srv, tok)

	rr := record(srv.monsenderPairingFragment, httptest.NewRequest("GET", "/internal/monsender-pairing?paired=", nil))
	if body := rr.Body.String(); !strings.Contains(body, `id="auth-tokens"`) || !strings.Contains(body, "hx-swap-oob") {
		t.Errorf("transition to paired should OOB-refresh the token list, got %q", body)
	}

	rr2 := record(srv.monsenderPairingFragment, httptest.NewRequest("GET", "/internal/monsender-pairing?paired=monsender", nil))
	if strings.Contains(rr2.Body.String(), "hx-swap-oob") {
		t.Errorf("no state change should not OOB the token list, got %q", rr2.Body.String())
	}
}

func TestExtPairTeardownRemovesLocally(t *testing.T) {
	srv := newWebServer(t, "http://mb", "")
	secret := pairMBWith(t, srv, "x")

	req := httptest.NewRequest("POST", "/api/v1/pair/remove", nil)
	req.Header.Set("Authorization", "Bearer "+secret)
	w := record(srv.answer.Remove, req)

	if w.Code != http.StatusOK {
		t.Fatalf("status = %d, want 200", w.Code)
	}
	if srv.hasPairedToken("monbooru") || srv.Conf.Current().Monbooru.APIToken != "" {
		t.Error("teardown did not remove the monbooru pairing")
	}
}

func TestExtPairTeardownRemovesOnlyTheCallingToken(t *testing.T) {
	srv := newWebServer(t, "http://mb", "")
	laptop, secret := apitoken.New("monsender (paired)", config.AllScopes)
	laptop.Paired = "monsender"
	desktop, _ := apitoken.New("monsender desktop (paired)", config.AllScopes)
	desktop.Paired = "monsender"
	addToken(t, srv, laptop)
	addToken(t, srv, desktop)

	req := httptest.NewRequest("POST", "/api/v1/pair/remove", nil)
	req.Header.Set("Authorization", "Bearer "+secret)
	if w := record(srv.answer.Remove, req); w.Code != http.StatusOK {
		t.Fatalf("status = %d, want 200", w.Code)
	}
	toks := srv.Conf.Current().Auth.Tokens
	if toks.ByID(laptop.ID) != nil || toks.ByID(desktop.ID) == nil {
		t.Errorf("want only the calling token gone, have %v", toks)
	}
}

func TestExtPairTeardownRejectsBadToken(t *testing.T) {
	srv := newWebServer(t, "http://mb", "")

	tok, secret := apitoken.New("api", config.AllScopes)
	addToken(t, srv, tok)
	for _, auth := range []string{"", "Bearer nope", "Basic x", "Bearer " + secret} {
		req := httptest.NewRequest("POST", "/api/v1/pair/remove", nil)
		if auth != "" {
			req.Header.Set("Authorization", auth)
		}
		w := record(srv.answer.Remove, req)
		if w.Code != http.StatusUnauthorized {
			t.Errorf("auth %q: status = %d, want 401", auth, w.Code)
		}
	}
}

func TestExtPairRequestTooManyPending(t *testing.T) {
	srv := newWebServer(t, "http://mb", "")
	h := srv.Handler()

	body := func(i int) string {
		return `{"app":"app-` + itoa(int64(i)) + `","requested_scopes":["read"]}`
	}
	from := func(i int) *http.Request {
		req := httptest.NewRequest("POST", "/api/v1/pair/request", strings.NewReader(body(i)))
		req.RemoteAddr = "192.0.2." + itoa(int64(i+1)) + ":1234"
		return req
	}
	for i := 0; i < pairing.MaxPending; i++ {
		rr := record(h.ServeHTTP, from(i))
		if rr.Code != http.StatusOK {
			t.Fatalf("request %d: code %d, want 200", i, rr.Code)
		}
	}
	rr := record(h.ServeHTTP, from(pairing.MaxPending))
	if rr.Code != http.StatusTooManyRequests {
		t.Errorf("code = %d, want 429 once %d requests are pending", rr.Code, pairing.MaxPending)
	}
}

func TestExtPairRequestReplacesARepeatOffer(t *testing.T) {
	srv := newWebServer(t, "http://mb", "")
	h := srv.Handler()
	requestID := func() string {
		return offerPair(t, h, `{"app":"monsender","requested_scopes":["read"]}`)
	}
	first, second := requestID(), requestID()
	if first == "" || second == "" || first == second {
		t.Fatalf("request ids %q / %q, want the repeat under a new id", first, second)
	}
	if n := len(srv.answer.Pairs.ListPending()); n != 1 {
		t.Errorf("%d pending rows, want one the operator can act on", n)
	}
	rr := record(h.ServeHTTP, httptest.NewRequest("GET", "/api/v1/pair/status?id="+first, nil))
	if rr.Code != http.StatusNotFound {
		t.Errorf("the replaced id answers %d, want 404", rr.Code)
	}
}

func TestExtPairStatusUnknownID(t *testing.T) {
	srv := newWebServer(t, "http://mb", "")
	rr := record(srv.Handler().ServeHTTP, httptest.NewRequest("GET", "/api/v1/pair/status?id=nope", nil))
	if rr.Code != http.StatusNotFound {
		t.Errorf("unknown id status = %d, want 404", rr.Code)
	}
}

func TestMonsenderPairDeny(t *testing.T) {
	srv := newWebServer(t, "http://mb", "")
	h := srv.Handler()
	id := offerPair(t, h, `{"app":"monsender","requested_scopes":["read"]}`)

	dreq := httptest.NewRequest("POST", "/settings/auth/pair/"+id+"/deny", nil)
	dreq.SetPathValue("id", id)
	srv.monsenderPairDeny(httptest.NewRecorder(), dreq)

	st := pairStatus(h, id)
	if st["status"] != "denied" || st["token"] != "" {
		t.Errorf("after deny: status=%q token=%q, want denied and no token", st["status"], st["token"])
	}
	if srv.hasPairedToken("monsender") {
		t.Error("a denied request must not mint a token")
	}
}

func TestMonsenderPairingEmphasizesPending(t *testing.T) {
	srv := newWebServer(t, "http://mb", "")
	h := srv.Handler()
	h.ServeHTTP(httptest.NewRecorder(), httptest.NewRequest("POST", "/api/v1/pair/request",
		strings.NewReader(`{"app":"monsender","requested_scopes":["read","write"]}`)))

	rr := record(srv.monsenderPairingFragment, httptest.NewRequest("GET", "/internal/monsender-pairing?paired=false", nil))
	if body := rr.Body.String(); !strings.Contains(body, `class="pairing-pending"`) || !strings.Contains(body, "wants to pair") || strings.Contains(body, "To set up the monsender extension") {
		t.Errorf("a pending request should be emphasized, got %q", body)
	}
}

func TestAnApprovedExtensionAwaitsItsTokenInTheColumn(t *testing.T) {
	srv := newWebServer(t, "http://mb", "")
	h := srv.Handler()
	id := offerPair(t, h, `{"app":"monsender","requested_scopes":["read"]}`)
	const awaiting = "Approved. Waiting for monsender to finish."
	settings := func() string {
		rec := record(h.ServeHTTP, httptest.NewRequest("GET", "http://127.0.0.1/settings", nil))
		return rec.Body.String()
	}

	areq := httptest.NewRequest("POST", "/settings/auth/pair/"+id+"/approve", nil)
	areq.SetPathValue("id", id)
	approved := record(srv.monsenderPairApprove, areq)
	if body := approved.Body.String(); !strings.Contains(body, awaiting) || strings.Contains(body, "To set up the monsender extension") {
		t.Errorf("after approve the column reads %q", body)
	}
	if body := settings(); !strings.Contains(body, awaiting) {
		t.Errorf("a reload lost the awaiting line")
	}

	h.ServeHTTP(httptest.NewRecorder(), httptest.NewRequest("GET", "/api/v1/pair/status?id="+id, nil))
	if body := settings(); strings.Contains(body, awaiting) || !strings.Contains(body, "Paired with monsender.") {
		t.Errorf("after the claim the column still awaits")
	}
}

func TestExtPairRequestRefusesAnAppNameThatCannotBeATokenName(t *testing.T) {
	srv := newWebServer(t, "http://mb", "")
	h := srv.Handler()
	for _, app := range []string{"two words", "line\nbreak", strings.Repeat("a", 33), "app/x"} {
		body, _ := json.Marshal(map[string]string{"app": app})
		rr := record(h.ServeHTTP, httptest.NewRequest("POST", "/api/v1/pair/request", bytes.NewReader(body)))
		if rr.Code != http.StatusBadRequest {
			t.Errorf("app %q code = %d, want 400", app, rr.Code)
		}
	}
	if n := len(srv.answer.Pairs.ListPending()); n != 0 {
		t.Errorf("%d requests filed, want none", n)
	}
}

func TestExtPairRequestRecordsTheProxiedClient(t *testing.T) {
	srv := newWebServer(t, "http://mb", "")
	req := httptest.NewRequest("POST", "/api/v1/pair/request", strings.NewReader(`{"app":"monsender"}`))
	req.RemoteAddr = "127.0.0.1:5555"
	req.Header.Set("X-Forwarded-For", "203.0.113.7")
	srv.Handler().ServeHTTP(httptest.NewRecorder(), req)
	if p := srv.answer.Pairs.ListPending(); len(p) != 1 || p[0].Source != "203.0.113.7" {
		t.Errorf("pending = %+v, want the forwarded client as the source", p)
	}
}

func TestARepeatMintReplacesTheAppsToken(t *testing.T) {
	srv := newWebServer(t, "http://mb", "")
	req := link.Offer{Request: pairing.Request{App: "monsender", Scopes: []string{"read"}}}
	if _, err := srv.answer.Pairings.Mint(req); err != nil {
		t.Fatal(err)
	}
	second, err := srv.answer.Pairings.Mint(req)
	if err != nil {
		t.Fatal(err)
	}
	toks := srv.Conf.Current().Auth.Tokens
	if len(toks) != 1 || toks.ByHash(apitoken.Hash(second)) == nil {
		t.Errorf("tokens = %d, want only the second", len(toks))
	}
}

func TestTheLightPollSwapsThePairNoticeOnlyWhenTheRequestsChange(t *testing.T) {
	srv, ts := serveWeb(t, "")
	_, body := get(t, ts, "/internal/monbooru-status?seen=")
	if strings.Contains(body, `id="pair-notice"`) {
		t.Errorf("nothing waits, yet the poll swaps the notice: %s", body)
	}

	record(srv.Handler().ServeHTTP, httptest.NewRequest("POST", "/api/v1/pair/request", strings.NewReader(`{"app":"monsender","requested_scopes":["read"]}`)))
	key := srv.pairNotice().Key()
	_, body = get(t, ts, "/internal/monbooru-status?seen=")
	for _, want := range []string{`<a id="pair-notice" class="pair-notice" href="/settings#pairing" hx-swap-oob="true"`, "[! monsender wants to pair]", `"seen":"` + key + `"`} {
		if !strings.Contains(body, want) {
			t.Errorf("poll lacks %q: %s", want, body)
		}
	}
	if _, body = get(t, ts, "/internal/monbooru-status?seen="+url.QueryEscape(key)); strings.Contains(body, `id="pair-notice"`) {
		t.Errorf("an unchanged set is swapped again: %s", body)
	}
}

func TestPagesCarryThePairNoticeAndSettingsItsCount(t *testing.T) {
	srv, ts := serveWeb(t, "")
	_, body := get(t, ts, "/queue")
	if !strings.Contains(body, `<a id="pair-notice" class="pair-notice" href="/settings#pairing" hidden></a>`) {
		t.Errorf("the queue nav lacks the hidden notice: %s", body)
	}

	record(srv.Handler().ServeHTTP, httptest.NewRequest("POST", "/api/v1/pair/request", strings.NewReader(`{"app":"monsender","requested_scopes":["read"]}`)))
	for _, path := range []string{"/", "/queue"} {
		if _, body := get(t, ts, path); !strings.Contains(body, `aria-label="monsender wants to pair"`) {
			t.Errorf("%s lacks the notice", path)
		}
	}
	_, body = get(t, ts, "/settings")
	for _, want := range []string{`<span id="settings-pair-count" class="nav-count"> (1)</span>`, `<td data-label="Expires">5 min</td>`} {
		if !strings.Contains(body, want) {
			t.Errorf("settings lacks %q", want)
		}
	}
}

func TestTheExtensionCardPollSwapsTheCountOnlyOnAChange(t *testing.T) {
	srv := newWebServer(t, "http://mb", "")
	srv.Handler().ServeHTTP(httptest.NewRecorder(), httptest.NewRequest("POST", "/api/v1/pair/request", strings.NewReader(`{"app":"monsender","requested_scopes":["read"]}`)))
	key := srv.pairNotice().Key()

	rr := record(srv.monsenderPairingFragment, httptest.NewRequest("GET", "/internal/monsender-pairing?paired=&pair=", nil))
	if !strings.Contains(rr.Body.String(), `<span id="settings-pair-count" class="nav-count" hx-swap-oob="true"> (1)</span>`) {
		t.Errorf("a changed set does not swap the count: %s", rr.Body)
	}
	same := record(srv.monsenderPairingFragment, httptest.NewRequest("GET", "/internal/monsender-pairing?paired=&pair="+url.QueryEscape(key), nil))
	if strings.Contains(same.Body.String(), "hx-swap-oob") {
		t.Errorf("an unchanged set is swapped again: %s", same.Body)
	}
}

func TestTheSettingsPageShowsThePairingsGrantNotItsAsk(t *testing.T) {
	srv := stubbedServer(t, "")
	ts := newTestServer(t, srv)
	srv.Handler().ServeHTTP(httptest.NewRecorder(), httptest.NewRequest("POST", "/api/v1/pair/request", strings.NewReader(`{"app":"monsender","requested_scopes":["nonsense"]}`)))
	_, page := get(t, ts, "/settings")
	if strings.Contains(page, "nonsense") {
		t.Error("the first render shows what was asked, not what the approval grants")
	}
	if !strings.Contains(page, `<td data-label="Scopes">`+monwire.ScopeRead+"</td>") {
		t.Errorf("the pending row should name the read-only grant, got %q", truncate(page))
	}
}

func TestAppsPanelNamesWhoAsksAndWhoIsPaired(t *testing.T) {
	srv := newWebServer(t, "http://mb", "")
	h := srv.Handler()
	panel := func() string {
		return record(srv.monsenderPairingFragment, httptest.NewRequest("GET", "/internal/monsender-pairing", nil)).Body.String()
	}
	record(h.ServeHTTP, httptest.NewRequest("POST", "/api/v1/pair/request", strings.NewReader(`{"app":"sendtool"}`)))
	if body := panel(); !strings.Contains(body, "sendtool wants to pair.") {
		t.Errorf("the pending line does not name the app: %s", truncate(body))
	}
	record(h.ServeHTTP, httptest.NewRequest("POST", "/api/v1/pair/request", strings.NewReader(`{"app":"monsender"}`)))
	if body := panel(); !strings.Contains(body, "2 apps want to pair.") {
		t.Errorf("two requests should be counted: %s", truncate(body))
	}

	pairMBWith(t, srv, "x")
	for _, app := range []string{"monsender", "sendtool"} {
		tok, _ := apitoken.New(app+" (paired)", config.AllScopes)
		tok.Paired = app
		addToken(t, srv, tok)
	}
	body := panel()
	if !strings.Contains(body, "Paired with monsender, sendtool.") || !strings.Contains(body, `<a href="#auth">Revoke one under API Tokens</a>`) {
		t.Errorf("the paired apps or the link are missing: %s", truncate(body))
	}
	if strings.Contains(body, "Remove pairing") || !strings.Contains(body, `hx-trigger="every 3s`) {
		t.Errorf("the panel should keep polling and offer no remove of its own: %s", truncate(body))
	}
}

func TestAppsPanelOffersMonsenderUntilItIsPaired(t *testing.T) {
	srv := newWebServer(t, "http://mb", "")
	h := srv.Handler()
	panel := func(ua string) string {
		req := httptest.NewRequest("GET", "/internal/monsender-pairing", nil)
		req.Header.Set("User-Agent", ua)
		return record(srv.monsenderPairingFragment, req).Body.String()
	}
	const (
		firefox = `class="sender-get-link is-here" href="https://addons.mozilla.org/`
		chrome  = `class="sender-get-link is-here" href="https://chromewebstore.google.com/`
	)

	body := panel("Mozilla/5.0 (X11; Linux x86_64; rv:140.0) Gecko/20100101 Firefox/140.0")
	if !strings.Contains(body, firefox) || strings.Contains(body, chrome) || !strings.Contains(body, `src="/static/mascot-sparkle.png"`) {
		t.Errorf("Firefox should get its store first, with the mascot: %s", truncate(body))
	}
	if body := panel("Mozilla/5.0 (X11; Linux x86_64) AppleWebKit/537.36 (KHTML, like Gecko) Chrome/142.0 Safari/537.36"); !strings.Contains(body, chrome) || strings.Contains(body, firefox) {
		t.Errorf("any other browser should get the Chrome Web Store first: %s", truncate(body))
	}
	if page := record(h.ServeHTTP, httptest.NewRequest("GET", "http://127.0.0.1/settings", nil)).Body.String(); !strings.Contains(page, `class="sender-get"`) {
		t.Errorf("the settings page should carry the offer too")
	}

	tok, _ := apitoken.New("sendtool (paired)", config.AllScopes)
	tok.Paired = "sendtool"
	addToken(t, srv, tok)
	if body := panel(""); !strings.Contains(body, `class="sender-get"`) {
		t.Errorf("another paired app should leave the offer up: %s", truncate(body))
	}

	tok, _ = apitoken.New("monsender (paired)", config.AllScopes)
	tok.Paired = "monsender"
	addToken(t, srv, tok)
	if body := panel(""); strings.Contains(body, `class="sender-get"`) || !strings.Contains(body, "monsender on another browser:") {
		t.Errorf("a paired monsender should leave only the store links: %s", truncate(body))
	}

	record(h.ServeHTTP, httptest.NewRequest("POST", "/api/v1/pair/request", strings.NewReader(`{"app":"thirdapp"}`)))
	if body := panel(""); strings.Contains(body, "sender-get") || strings.Contains(body, "monsender on another browser:") {
		t.Errorf("a pending request should take the whole panel: %s", truncate(body))
	}
}

func TestExtPairRequestReadsNoPluginPart(t *testing.T) {
	srv := newWebServer(t, "http://mb", "")
	if id := offerPair(t, srv.Handler(), `{"app":"monsender","requested_scopes":["read"],"buttons":"not a list","contract":"x"}`); id == "" {
		t.Error("an offer carrying odd keys it never reads was refused")
	}
}

package web

import (
	"net/http"
	"strings"
	"testing"
)

func TestLoginPageSaysWhenNoPassword(t *testing.T) {
	_, ts := serveProc(t, noopProc{})
	if code, body := get(t, ts, "/login"); code != http.StatusOK || !strings.Contains(body, "Password authentication is disabled.") || strings.Contains(body, `type="password"`) {
		t.Errorf("login with no password set = %d, want the page saying it is off:\n%s", code, body)
	}
}

func TestLogoutClearsSession(t *testing.T) {
	srv, ts := serveWeb(t, "secret")

	id := srv.Sessions.Create(7)
	cookie := &http.Cookie{Name: "monloader_session", Value: id}
	client := &http.Client{CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}
	req, _ := http.NewRequest("POST", ts.URL+"/logout", strings.NewReader("_csrf="+srv.Sessions.CSRFToken(id)))
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	req.AddCookie(cookie)
	resp, err := client.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()
	if resp.StatusCode != http.StatusSeeOther {
		t.Errorf("logout status = %d, want 303", resp.StatusCode)
	}
	if srv.Sessions.Valid(id) {
		t.Error("session should be deleted after logout")
	}
}

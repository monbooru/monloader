package web

import (
	"encoding/json"
	"net/http"
	"testing"

	"github.com/monbooru/moncore/apitoken"
	"github.com/monbooru/monloader/internal/api"
)

func TestHealthNoAuth(t *testing.T) {
	srv := newWebServer(t, "", "secret")
	addToken(t, srv, apitoken.Token{ID: "t", Name: "t", TokenHash: apitoken.Hash("tok"), Scopes: []string{"read"}})
	w := record(srv.Handler().ServeHTTP, localRequest("GET", "/health", ""))
	var body map[string]any
	if err := json.Unmarshal(w.Body.Bytes(), &body); err != nil || w.Code != http.StatusOK {
		t.Fatalf("health = %d %s", w.Code, w.Body.String())
	}
	if body["app"] != "monloader" || body["status"] != "ok" || body["version"] != Version || body["gallerydl_version"] != "1.32.1" ||
		body["api"] != float64(api.APIVersion) || body["min_peer_api"] != float64(api.MinPeerAPI) {
		t.Errorf("health body = %v", body)
	}
}

func TestHealthCORS(t *testing.T) {
	srv := newWebServer(t, "", "secret")
	r := localRequest("GET", "/health", "")
	r.Header.Set("Origin", "https://booru.example")
	w := record(srv.Handler().ServeHTTP, r)
	if got := w.Header().Get("Access-Control-Allow-Origin"); got != "https://booru.example" {
		t.Errorf("Access-Control-Allow-Origin = %q, want the reflected origin", got)
	}
}

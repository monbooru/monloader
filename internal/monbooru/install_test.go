package monbooru

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"testing"
	"time"

	"github.com/monbooru/monloader/internal/shared/manifest"
)

func TestPutManifestSendsTheBundleAndReadsAnOlderMonbooru(t *testing.T) {
	b := manifest.Bundle{
		Signed: manifest.Signed{Manifest: []byte(`{"format":1}`), Signature: "c2ln"},
		Files:  map[string][]byte{"plugins/x.json": []byte("{}\n")},
	}
	var got manifest.Bundle
	var method, path, auth, ctype string
	status, answer := http.StatusNoContent, ""
	srv := serve(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		method, path, auth, ctype = r.Method, r.URL.Path, r.Header.Get("Authorization"), r.Header.Get("Content-Type")
		_ = json.NewDecoder(r.Body).Decode(&got)
		w.WriteHeader(status)
		_, _ = w.Write([]byte(answer))
	}))
	c := testClient(srv.URL, "tok")
	if err := c.PutManifest(context.Background(), b); err != nil {
		t.Fatal(err)
	}
	if method != http.MethodPut || path != "/api/v1/install/manifest" || auth != "Bearer tok" || ctype != "application/json" {
		t.Errorf("%s %s, %q, %q", method, path, auth, ctype)
	}
	if string(got.Manifest) != `{"format":1}` || got.Signature != "c2ln" || string(got.Files["plugins/x.json"]) != "{}\n" {
		t.Errorf("the bundle as monbooru reads it: %+v", got)
	}

	status = http.StatusNotFound
	if err := c.PutManifest(context.Background(), b); !errors.Is(err, ErrNoManifest) {
		t.Errorf("a 404: %v", err)
	}
	status, answer = http.StatusUnprocessableEntity, `{"error": "the registry withdrew it", "code": "withdrawn"}`
	err := c.PutManifest(context.Background(), b)
	var ie *InstallError
	if !errors.As(err, &ie) || ie.Status != http.StatusUnprocessableEntity || err.Error() != "the registry withdrew it" {
		t.Errorf("a refusal: %v", err)
	}
}

func TestUpdateRegistryAsksMonbooruAndPassesItsRefusal(t *testing.T) {
	var method, path, auth string
	status, answer := http.StatusNoContent, ""
	srv := serve(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		method, path, auth = r.Method, r.URL.Path, r.Header.Get("Authorization")
		w.WriteHeader(status)
		_, _ = w.Write([]byte(answer))
	}))
	c := testClient(srv.URL, "tok")
	if err := c.UpdateRegistry(context.Background(), "gpu box", "wd-swinv2"); err != nil {
		t.Fatal(err)
	}
	if method != http.MethodPost || path != "/api/v1/install/workers/gpu box/models/wd-swinv2/registry" || auth != "Bearer tok" {
		t.Errorf("%s %s, %q", method, path, auth)
	}
	status, answer = http.StatusConflict, `{"error": "no kept bundle holds wd-swinv2", "code": "not_kept"}`
	err := c.UpdateRegistry(context.Background(), "gpu box", "wd-swinv2")
	var ie *InstallError
	if !errors.As(err, &ie) || ie.Code != "not_kept" || err.Error() != "no kept bundle holds wd-swinv2" {
		t.Errorf("a refusal: %v", err)
	}
}

func TestAnInstallCallWithoutAnAnswerDoesNotQuoteTheAddress(t *testing.T) {
	srv := serve(t, http.HandlerFunc(func(http.ResponseWriter, *http.Request) { panic(http.ErrAbortHandler) }))
	c := testClient(srv.URL, "tok")
	if err := c.UpdateRegistry(context.Background(), "box", "wd"); err == nil || err.Error() != "monbooru stopped answering" {
		t.Errorf("cut: %v", err)
	}
	late, done := context.WithDeadline(context.Background(), time.Now())
	defer done()
	if err := c.UpdateRegistry(late, "box", "wd"); err == nil || err.Error() != "monbooru stopped answering" {
		t.Errorf("too late: %v", err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if err := c.UpdateRegistry(ctx, "box", "wd"); !errors.Is(err, context.Canceled) {
		t.Errorf("canceled: %v", err)
	}
}

func TestStopPluginAsksMonbooruAndReadsAnOlderOne(t *testing.T) {
	var method, path, auth string
	status, answer := http.StatusNoContent, ""
	srv := serve(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		method, path, auth = r.Method, r.URL.Path, r.Header.Get("Authorization")
		w.WriteHeader(status)
		_, _ = w.Write([]byte(answer))
	}))
	c := testClient(srv.URL, "tok")
	if err := c.StopPlugin(context.Background(), "upscale"); err != nil {
		t.Fatal(err)
	}
	if method != http.MethodPost || path != "/api/v1/install/plugins/upscale/stop" || auth != "Bearer tok" {
		t.Errorf("%s %s, %q", method, path, auth)
	}
	status, answer = http.StatusNotFound, `{"error": "upscale is not installed", "code": "not_installed"}`
	err := c.StopPlugin(context.Background(), "upscale")
	var ie *InstallError
	if !errors.As(err, &ie) || ie.Code != "not_installed" || errors.Is(err, ErrNoStop) {
		t.Errorf("not installed: %v", err)
	}
	for old, ans := range map[int]string{
		http.StatusNotFound:         `{"error": "endpoint not found: POST /api/v1/install/plugins/upscale/stop", "code": "not_found"}`,
		http.StatusMethodNotAllowed: "Method Not Allowed\n",
	} {
		status, answer = old, ans
		if err := c.StopPlugin(context.Background(), "upscale"); !errors.Is(err, ErrNoStop) {
			t.Errorf("an older monbooru's %d: %v", old, err)
		}
	}
}

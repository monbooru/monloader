package registry

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

func sum(b []byte) string {
	h := sha256.Sum256(b)
	return hex.EncodeToString(h[:])
}

func TestADownloadResumesAPartWithARangeAndStartsAgainOnAnyOtherAnswer(t *testing.T) {
	data := bytes.Repeat([]byte("monbooru"), 4096)
	var ranges []string
	honour := true
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		rg := r.Header.Get("Range")
		ranges = append(ranges, rg)
		if rg != "" && honour {
			from, _ := strconv.Atoi(strings.TrimSuffix(strings.TrimPrefix(rg, "bytes="), "-"))
			w.Header().Set("Content-Range", "bytes "+strconv.Itoa(from)+"-"+strconv.Itoa(len(data)-1)+"/"+strconv.Itoa(len(data)))
			w.WriteHeader(http.StatusPartialContent)
			_, _ = w.Write(data[from:])
			return
		}
		if rg != "" {
			w.Header().Set("Content-Range", "bytes 5-9/10")
			w.WriteHeader(http.StatusPartialContent)
			_, _ = w.Write([]byte("xxxxx"))
			return
		}
		_, _ = w.Write(data)
	}))
	t.Cleanup(srv.Close)
	d := Download{Dir: t.TempDir()}
	s := sum(data)
	if err := os.WriteFile(filepath.Join(d.Dir, s+".part"), data[:1000], 0o644); err != nil {
		t.Fatal(err)
	}
	path, err := d.Fetch(context.Background(), srv.URL, int64(len(data)), s, nil)
	if err != nil {
		t.Fatal(err)
	}
	if got, _ := os.ReadFile(path); !bytes.Equal(got, data) || ranges[0] != "bytes=1000-" {
		t.Errorf("resumed wrong: ranges %v", ranges)
	}
	if _, err := d.Fetch(context.Background(), srv.URL, int64(len(data)), s, nil); err != nil || len(ranges) != 1 {
		t.Errorf("a verified file is not reused: %v %v", err, ranges)
	}
	_ = os.Remove(path)
	honour, ranges = false, nil
	_ = os.WriteFile(filepath.Join(d.Dir, s+".part"), data[:1000], 0o644)
	if path, err := d.Fetch(context.Background(), srv.URL, int64(len(data)), s, nil); err != nil || ranges[1] != "" {
		t.Errorf("a wrong 206 does not start again: %v %v", err, ranges)
	} else if got, _ := os.ReadFile(path); !bytes.Equal(got, data) {
		t.Error("the restarted file differs")
	}
}

func TestAWrongFileIsDeletedAndHuggingFaceRefusalsAreNamed(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { _, _ = w.Write([]byte("not it")) }))
	t.Cleanup(srv.Close)
	d := Download{Dir: t.TempDir()}
	want := sum([]byte("the file"))
	if _, err := d.Fetch(context.Background(), srv.URL, 6, want, nil); !errors.Is(err, ErrChecksum) {
		t.Errorf("err = %v", err)
	}
	if _, err := os.Stat(filepath.Join(d.Dir, want+".part")); !os.IsNotExist(err) {
		t.Error("a mismatch keeps the part")
	}
	for status, msg := range map[int]string{401: "the token is missing or wrong", 403: "accept the model's terms on Hugging Face first", 404: "the file is gone from Hugging Face"} {
		if got := (hfError{status}).Error(); got != msg {
			t.Errorf("%d: %q", status, got)
		}
	}
}

func TestTheTokenDoesNotFollowARedirectToAnotherHost(t *testing.T) {
	var cdnAuth atomic.Value
	cdn := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		cdnAuth.Store(r.Header.Get("Authorization"))
		_, _ = w.Write([]byte("weights"))
	}))
	t.Cleanup(cdn.Close)
	hf := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		http.Redirect(w, r, cdn.URL+"/file", http.StatusFound)
	}))
	t.Cleanup(hf.Close)
	d := Download{Dir: t.TempDir(), Token: "hf_secret"}
	req, _ := http.NewRequest("GET", hf.URL, nil)
	req.Header.Set("Authorization", "Bearer hf_secret")
	resp, err := d.client().Do(req)
	if err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()
	if got, _ := cdnAuth.Load().(string); got != "" {
		t.Errorf("the CDN got %q", got)
	}
}

func TestJobsRunOneAtATimeInClickOrderAndACancelStopsOne(t *testing.T) {
	tr := NewTransfers()
	var mu sync.Mutex
	var order []string
	seen := func() []string {
		mu.Lock()
		defer mu.Unlock()
		return slices.Clone(order)
	}
	release := make(chan struct{})
	block := func(name string) func(context.Context, Report) error {
		return func(ctx context.Context, report Report) error {
			mu.Lock()
			order = append(order, name)
			mu.Unlock()
			select {
			case <-release:
			case <-ctx.Done():
			}
			return nil
		}
	}
	a, _ := tr.Add("taggers", "a", "local", block("a"))
	if _, added := tr.Add("taggers", "a", "local", block("a")); added {
		t.Error("a second click on a running job adds one")
	}
	tr.Add("taggers", "b", "local", block("b"))
	c, _ := tr.Add("taggers", "c", "local", block("c"))
	tr.Cancel(c.ID)
	time.Sleep(100 * time.Millisecond)
	if got := seen(); len(got) != 1 || got[0] != "a" {
		t.Fatalf("order = %v", got)
	}
	close(release)
	for i := 0; i < 100 && tr.Busy(); i++ {
		time.Sleep(20 * time.Millisecond)
	}
	jobs := tr.Jobs()
	order = seen()
	if len(order) != 2 || order[1] != "b" || jobs[2].State != JobFailed || jobs[2].Reason != "canceled" || jobs[0].ID != a.ID || jobs[0].State != JobDone {
		t.Errorf("order %v, jobs %+v", order, jobs)
	}
}

func TestPruneDeletesWhatIsOverSevenDaysOld(t *testing.T) {
	dir := t.TempDir()
	old, fresh := filepath.Join(dir, strings.Repeat("a", 64)+".part"), filepath.Join(dir, strings.Repeat("b", 64))
	for _, p := range []string{old, fresh} {
		_ = os.WriteFile(p, []byte("x"), 0o644)
	}
	_ = os.Chtimes(old, time.Now().Add(-8*24*time.Hour), time.Now().Add(-8*24*time.Hour))
	Prune(dir, time.Now())
	if _, err := os.Stat(old); !os.IsNotExist(err) {
		t.Error("the old part stays")
	}
	if _, err := os.Stat(fresh); err != nil {
		t.Error("the fresh file went")
	}
}

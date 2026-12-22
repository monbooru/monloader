package registry

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"
)

// A Job is one install or removal, (kind, name, target), kept in memory.
type Job struct {
	ID      int
	Kind    string
	Name    string
	Target  string
	State   string
	Step    string
	Percent int
	Reason  string
	Update  bool
	cancel  context.CancelFunc
	done    chan struct{}
	told    bool
}

const (
	JobQueued   = "queued"
	JobRunning  = "running"
	JobDone     = "done"
	JobFailed   = "failed"
	JobCanceled = "canceled"
)

// Report moves a running job's step and bar.
type Report func(step string, percent int)

// Transfers runs one job at a time, the others waiting in click order.
type Transfers struct {
	mu     sync.Mutex
	jobs   []*Job
	nextID int
	wake   chan struct{}
}

func NewTransfers() *Transfers {
	t := &Transfers{wake: make(chan struct{}, 1)}
	return t
}

// Add queues run as the job (kind, name, target); one already queued or
// running is returned instead, with false.
func (t *Transfers) Add(kind, name, target string, run func(ctx context.Context, report Report) error) (Job, bool) {
	return t.add(kind, name, target, false, run)
}

// AddUpdate is Add for a job that updates what is installed.
func (t *Transfers) AddUpdate(kind, name, target string, run func(ctx context.Context, report Report) error) (Job, bool) {
	return t.add(kind, name, target, true, run)
}

func (t *Transfers) add(kind, name, target string, update bool, run func(ctx context.Context, report Report) error) (Job, bool) {
	t.mu.Lock()
	for _, j := range t.jobs {
		if j.Kind == kind && j.Name == name && j.Target == target && (j.State == JobQueued || j.State == JobRunning) {
			found := *j
			found.cancel = nil
			t.mu.Unlock()
			return found, false
		}
	}
	t.nextID++
	ctx, cancel := context.WithCancel(context.Background())
	j := &Job{ID: t.nextID, Kind: kind, Name: name, Target: target, State: JobQueued, Update: update, cancel: cancel, done: make(chan struct{})}
	t.jobs = append(t.jobs, j)
	added := *j
	added.cancel = nil
	t.mu.Unlock()
	go t.run(ctx, j, run)
	return added, true
}

// start makes j the running job once every job before it has ended.
func (t *Transfers) start(ctx context.Context, j *Job) (started, canceled bool) {
	t.mu.Lock()
	defer t.mu.Unlock()
	if ctx.Err() != nil {
		j.State = JobCanceled
		return false, true
	}
	for _, o := range t.jobs {
		if o == j {
			break
		}
		if o.State == JobQueued || o.State == JobRunning {
			return false, false
		}
	}
	j.State, j.Step = JobRunning, "starting"
	return true, false
}

func (t *Transfers) run(ctx context.Context, j *Job, run func(context.Context, Report) error) {
	defer close(j.done)
	for {
		started, canceled := t.start(ctx, j)
		if canceled {
			return
		}
		if started {
			break
		}
		select {
		case <-ctx.Done():
		case <-time.After(50 * time.Millisecond):
		}
	}
	err := run(ctx, func(step string, percent int) {
		t.mu.Lock()
		j.Step, j.Percent = step, percent
		t.mu.Unlock()
	})
	t.mu.Lock()
	defer t.mu.Unlock()
	switch {
	case ctx.Err() != nil:
		j.State = JobCanceled
	case err != nil:
		j.State, j.Reason = JobFailed, err.Error()
	default:
		j.State, j.Step, j.Percent = JobDone, "done", 100
	}
	j.cancel()
}

// cancelWait is how long Cancel waits for the job to end.
var cancelWait = 10 * time.Second

// Cancel stops a queued or running job and returns once it has ended, or
// after cancelWait.
func (t *Transfers) Cancel(id int) bool {
	t.mu.Lock()
	i := slices.IndexFunc(t.jobs, func(j *Job) bool { return j.ID == id })
	if i < 0 {
		t.mu.Unlock()
		return false
	}
	t.jobs[i].cancel()
	done := t.jobs[i].done
	t.mu.Unlock()
	select {
	case <-done:
	case <-time.After(cancelWait):
	}
	return true
}

// Jobs lists the jobs, the ended ones kept so their outcome shows.
func (t *Transfers) Jobs() []Job {
	t.mu.Lock()
	defer t.mu.Unlock()
	out := make([]Job, len(t.jobs))
	for i, j := range t.jobs {
		out[i] = *j
		out[i].cancel = nil
	}
	return out
}

// Ended hands out each job done or failed since the last call, once.
func (t *Transfers) Ended() []Job {
	t.mu.Lock()
	defer t.mu.Unlock()
	var out []Job
	for _, j := range t.jobs {
		if (j.State == JobDone || j.State == JobFailed) && !j.told {
			j.told = true
			out = append(out, *j)
			out[len(out)-1].cancel = nil
		}
	}
	return out
}

// Untold says whether a job ended done or failed that Ended has not handed
// out yet.
func (t *Transfers) Untold() bool {
	t.mu.Lock()
	defer t.mu.Unlock()
	return slices.ContainsFunc(t.jobs, func(j *Job) bool { return (j.State == JobDone || j.State == JobFailed) && !j.told })
}

func (t *Transfers) Forget(kind, name, target string) {
	t.mu.Lock()
	defer t.mu.Unlock()
	t.jobs = slices.DeleteFunc(t.jobs, func(j *Job) bool {
		return j.Kind == kind && j.Name == name && j.Target == target && j.State == JobFailed && j.told
	})
}

// Busy says whether a job is queued or running.
func (t *Transfers) Busy() bool {
	t.mu.Lock()
	defer t.mu.Unlock()
	return slices.ContainsFunc(t.jobs, func(j *Job) bool { return j.State == JobQueued || j.State == JobRunning })
}

// A Download is a file fetched into dir under its sha256: a part of it
// left by a cut is resumed, a verified one reused.
type Download struct {
	Dir    string
	Client *http.Client
	// Token goes to huggingface.co alone, never to where it redirects.
	Token string
}

var sha256Hex = regexp.MustCompile(`^[0-9a-f]{64}$`)

// PartAge is how old a file or a part is before a start deletes it.
const PartAge = 7 * 24 * time.Hour

// Prune deletes the files and parts older than PartAge.
func Prune(dir string, now time.Time) {
	entries, err := os.ReadDir(dir)
	if err != nil {
		return
	}
	for _, e := range entries {
		if info, err := e.Info(); err == nil && now.Sub(info.ModTime()) > PartAge && sha256Hex.MatchString(strings.TrimSuffix(e.Name(), ".part")) {
			_ = os.Remove(filepath.Join(dir, e.Name()))
		}
	}
}

type hfError struct{ status int }

func (e hfError) Error() string {
	switch e.status {
	case http.StatusUnauthorized:
		return "the token is missing or wrong"
	case http.StatusForbidden:
		return "accept the model's terms on Hugging Face first"
	case http.StatusNotFound:
		return "the file is gone from Hugging Face"
	}
	return fmt.Sprintf("the download answered %d", e.status)
}

// ModelFileURL passes the one address a model's file is fetched from,
// the one the checker requires: a Hugging Face file at a revision.
func ModelFileURL(raw string) bool { return hfURL.MatchString(raw) }

// PluginAssetURL passes an https file released under one of homes.
func PluginAssetURL(raw string, homes ...string) bool {
	u, err := url.Parse(raw)
	if err != nil || u.Scheme != "https" || u.User != nil || strings.Contains(u.Path, "..") {
		return false
	}
	return slices.ContainsFunc(homes, func(home string) bool {
		return strings.HasPrefix(home, "https://") && strings.HasPrefix(raw, strings.TrimRight(home, "/")+"/releases/download/")
	})
}

// ErrChecksum is a file whose bytes are not the ones listed.
var ErrChecksum = errors.New("checksum mismatch")

// downloadHeaderWait is how long a download waits for an answer's headers.
var downloadHeaderWait = 30 * time.Second

// downloadIdleWait is how long a download waits for its next byte.
var downloadIdleWait = 60 * time.Second

var errStalled = errors.New("stalled: no data for 60 s")

func (d Download) client() *http.Client {
	c := d.Client
	if c == nil {
		tr := http.DefaultTransport.(*http.Transport).Clone()
		tr.ResponseHeaderTimeout = downloadHeaderWait
		c = &http.Client{Transport: tr}
	}
	cp := *c
	cp.CheckRedirect = func(req *http.Request, via []*http.Request) error {
		if len(via) >= 10 {
			return errors.New("too many redirects")
		}
		if via[0].URL.Scheme == "https" && req.URL.Scheme != "https" {
			return errors.New("the download redirects off https")
		}
		if req.URL.Host != via[0].URL.Host {
			req.Header.Del("Authorization")
		}
		return nil
	}
	return &cp
}

// Fetch brings rawURL to Dir/SHA256, checking its size and sha256.
func (d Download) Fetch(ctx context.Context, rawURL string, size int64, sum string, report Report) (string, error) {
	if !sha256Hex.MatchString(sum) || size <= 0 {
		return "", errors.New("the registry lists no size and sha256 for this file")
	}
	if err := os.MkdirAll(d.Dir, 0o755); err != nil {
		return "", err
	}
	dst := filepath.Join(d.Dir, sum)
	if info, err := os.Stat(dst); err == nil && info.Size() == size {
		now := time.Now()
		_ = os.Chtimes(dst, now, now)
		return dst, nil
	}
	part := dst + ".part"
	h := sha256.New()
	have := int64(0)
	if f, err := os.Open(part); err == nil {
		n, err := io.Copy(h, f)
		_ = f.Close()
		if err != nil || n >= size {
			_ = os.Remove(part)
			h.Reset()
		} else {
			have = n
		}
	}
	rctx, stop := context.WithCancelCause(ctx)
	defer stop(nil)
	req, err := http.NewRequestWithContext(rctx, http.MethodGet, rawURL, nil)
	if err != nil {
		return "", err
	}
	if d.Token != "" && (req.URL.Host == "huggingface.co") {
		req.Header.Set("Authorization", "Bearer "+d.Token)
	}
	if have > 0 {
		req.Header.Set("Range", "bytes="+strconv.FormatInt(have, 10)+"-")
	}
	resp, err := d.client().Do(req)
	if ue, ok := errors.AsType[*url.Error](err); ok && ctx.Err() == nil {
		return "", fmt.Errorf("%s: %w", req.URL.Host, ue.Err)
	}
	if err != nil {
		return "", err
	}
	defer func() { _ = resp.Body.Close() }()
	flags := os.O_CREATE | os.O_WRONLY | os.O_APPEND
	switch {
	case have > 0 && resp.StatusCode == http.StatusPartialContent && strings.HasPrefix(resp.Header.Get("Content-Range"), "bytes "+strconv.FormatInt(have, 10)+"-"):
	case resp.StatusCode == http.StatusOK:
		have = 0
		h.Reset()
		flags = os.O_CREATE | os.O_WRONLY | os.O_TRUNC
	case have > 0 && (resp.StatusCode == http.StatusPartialContent || resp.StatusCode == http.StatusRequestedRangeNotSatisfiable):
		_ = resp.Body.Close()
		_ = os.Remove(part)
		return d.Fetch(ctx, rawURL, size, sum, report)
	case req.URL.Host == "huggingface.co":
		return "", hfError{resp.StatusCode}
	default:
		return "", fmt.Errorf("the download answered %s", resp.Status)
	}
	f, err := os.OpenFile(part, flags, 0o644)
	if err != nil {
		return "", err
	}
	w := io.MultiWriter(f, h)
	buf := make([]byte, 256<<10)
	idle := time.AfterFunc(downloadIdleWait, func() { stop(errStalled) })
	defer idle.Stop()
	for have < size {
		n, rerr := resp.Body.Read(buf[:min(int64(len(buf)), size-have)])
		if n > 0 {
			idle.Reset(downloadIdleWait)
			if _, err := w.Write(buf[:n]); err != nil {
				_ = f.Close()
				return "", err
			}
			have += int64(n)
			if report != nil {
				report("downloading", int(have*100/size))
			}
		}
		if rerr == io.EOF {
			break
		}
		if rerr != nil {
			_ = f.Close()
			if errors.Is(context.Cause(rctx), errStalled) {
				return "", errStalled
			}
			return "", rerr
		}
	}
	if err := f.Close(); err != nil {
		return "", err
	}
	if have != size {
		return "", fmt.Errorf("the download ended at %d of %d bytes", have, size)
	}
	if hex.EncodeToString(h.Sum(nil)) != sum {
		_ = os.Remove(part)
		return "", ErrChecksum
	}
	return dst, os.Rename(part, dst)
}

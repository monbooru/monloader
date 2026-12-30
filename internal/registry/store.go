package registry

import (
	"archive/tar"
	"bytes"
	"cmp"
	"compress/gzip"
	"context"
	"crypto/ed25519"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"net/http"
	"net/url"
	"os"
	"path"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/monbooru/moncore/fsx"
	"github.com/monbooru/moncore/logx"
	wireregistry "github.com/monbooru/monwire/registry"
)

const (
	DefaultArchive = "https://codeload.github.com/monbooru/registry/tar.gz/refs/heads/main"

	maxArchive   = 32 << 20
	maxUnpacked  = 64 << 20
	maxEntries   = 5000
	maxEntry     = 512 << 10
	maxStats     = 1 << 20
	headerWait   = 5 * time.Second
	bodyWait     = 10 * time.Minute
	staleAfter   = 10 * time.Minute
	retryAfter   = time.Minute
	votesTimeout = 7 * 24 * time.Hour
)

type Vote struct {
	Up    int    `json:"up"`
	Down  int    `json:"down"`
	Stars int    `json:"stars"`
	URL   string `json:"url"`
}

type Stats struct {
	Format int             `json:"format"`
	At     time.Time       `json:"at"`
	Votes  map[string]Vote `json:"votes"`
}

// clean keeps a vote's link only when it is https.
func (st *Stats) clean() {
	for k, v := range st.Votes {
		v.URL = HTTPSLink(v.URL)
		st.Votes[k] = v
	}
}

type meta struct {
	ETag      string    `json:"etag"`
	FetchedAt time.Time `json:"fetched_at"`
	Version   string    `json:"version"`
}

// View is what the tab draws from, taken at once.
type View struct {
	Copy       Copy
	Fetched    bool
	FetchedAt  time.Time
	Err        string
	Refreshing bool
	Votes      map[string]Vote
	// Version is the monloader the registry last answered for this copy.
	Version string
	// Signed is the registry's signed manifest held, Manifest its reading;
	// both are zero when none is held.
	Signed   wireregistry.Signed
	Manifest wireregistry.Manifest
	// Stale is a manifest held more than manifest.MaxAge old: it vouches
	// for no install.
	Stale bool
}

// Bundle is what an install of kind/name passes along: the manifest held
// and the copy's files of the entry, when it lists each of them with these
// bytes and no other, and does not withdraw it.
func (v View) Bundle(kind, name string) (wireregistry.Bundle, bool) {
	if v.Stale {
		return wireregistry.Bundle{}, false
	}
	return v.listed(kind, name)
}

// OutOfDate says whether the manifest held lists kind/name but is stale.
func (v View) OutOfDate(kind, name string) bool {
	_, ok := v.listed(kind, name)
	return v.Stale && ok
}

func (v View) listed(kind, name string) (wireregistry.Bundle, bool) {
	if v.Signed.Manifest == nil || v.Manifest.IsWithdrawn(kind, name) {
		return wireregistry.Bundle{}, false
	}
	of := func(p string) bool {
		if kind == KindPlugins {
			return p == kind+"/"+name+".json"
		}
		return strings.HasPrefix(p, kind+"/"+name+"/")
	}
	files := map[string][]byte{}
	for p, data := range v.Copy.Files {
		if of(p) {
			files[p] = data
		}
	}
	if len(files) == 0 {
		return wireregistry.Bundle{}, false
	}
	for p := range v.Manifest.Files {
		if of(p) && files[p] == nil {
			return wireregistry.Bundle{}, false
		}
	}
	for p, data := range files {
		if v.Manifest.Check(p, data) != nil {
			return wireregistry.Bundle{}, false
		}
	}
	return wireregistry.Bundle{Signed: v.Signed, Files: files}, true
}

// Signing says where a refresh reads the registry's signed manifest, a
// folder ending in /, and the key that checks it; an empty Base reads none.
type Signing struct {
	Base string
	Key  ed25519.PublicKey
}

// SignedBase is the folder of the signed branch on raw for a registry on
// github.com, empty for one elsewhere.
func SignedBase(raw, home string) string {
	u, err := url.Parse(home)
	if err != nil || u.Scheme != "https" || u.Host != "github.com" || u.User != nil {
		return ""
	}
	parts := strings.Split(strings.Trim(u.Path, "/"), "/")
	if len(parts) != 2 || parts[0] == "" || parts[1] == "" {
		return ""
	}
	return strings.TrimRight(raw, "/") + "/" + url.PathEscape(parts[0]) + "/" + url.PathEscape(parts[1]) + "/signed/"
}

// EntryPage is where an entry's file, or its folder, reads on GitHub, empty
// for a registry elsewhere.
func EntryPage(home, kind, name string) string {
	if SignedBase("", home) == "" {
		return ""
	}
	at := strings.TrimRight(home, "/")
	if kind == KindTaggers || kind == KindThemes {
		return at + "/tree/HEAD/" + kind + "/" + url.PathEscape(name)
	}
	return at + "/blob/HEAD/" + kind + "/" + url.PathEscape(name) + ".json"
}

// Store keeps the registry's copy: the archive last fetched, read into
// memory; empty until one is.
type Store struct {
	dir     string
	version string
	opts    func() Options
	client  *http.Client
	now     func() time.Time

	// manifestMu is held while the manifest is asked for and written.
	manifestMu sync.Mutex
	mu         sync.Mutex
	copy       Copy
	fromDisk   bool
	// unsaved is the archive in use when the folder would not hold it.
	unsaved    []byte
	meta       meta
	stats      Stats
	checkedAt  time.Time
	triedAt    time.Time
	err        string
	refreshing bool
	onNew      []func(Copy)
	onAnswer   []func()
	signing    func() Signing
	onSigned   []func(wireregistry.Signed)
	signed     wireregistry.Signed
	listed     wireregistry.Manifest
}

// OpenStore reads what is on disk in dir, whichever version fetched it.
func OpenStore(dir, version string, opts func() Options) *Store {
	s := &Store{dir: dir, version: version, opts: opts, now: time.Now}
	tr := http.DefaultTransport.(*http.Transport).Clone()
	tr.ResponseHeaderTimeout = headerWait
	s.client = &http.Client{Transport: tr}
	var m meta
	if data, err := os.ReadFile(filepath.Join(dir, "meta.json")); err == nil && json.Unmarshal(data, &m) == nil {
		if data, err := os.ReadFile(filepath.Join(dir, "registry.tar.gz")); err == nil {
			if fsys, err := unpack(data); err == nil {
				s.copy, _ = Read(fsys, opts())
				s.fromDisk, s.meta = true, m
			}
		}
		if data, err := os.ReadFile(filepath.Join(dir, "stats.json")); err == nil && json.Unmarshal(data, &s.stats) == nil {
			s.stats.clean()
		}
	}
	return s
}

// OnNew is called with each copy a refresh brings, outside the lock.
func (s *Store) OnNew(f func(Copy)) {
	s.mu.Lock()
	s.onNew = append(s.onNew, f)
	s.mu.Unlock()
}

// OnAnswer is called after each refresh the registry answered, a new copy or not,
// outside the lock.
func (s *Store) OnAnswer(f func()) {
	s.mu.Lock()
	s.onAnswer = append(s.onAnswer, f)
	s.mu.Unlock()
}

// OnSigned is called with each manifest a refresh keeps that is newer than
// the one held, outside the lock.
func (s *Store) OnSigned(f func(wireregistry.Signed)) {
	s.mu.Lock()
	s.onSigned = append(s.onSigned, f)
	s.mu.Unlock()
}

// Sign sets where a refresh reads the signed manifest, and takes the one on
// disk when it checks with the key.
func (s *Store) Sign(f func() Signing) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.signing = f
	data, err := os.ReadFile(filepath.Join(s.dir, "manifest.json"))
	if err != nil {
		return
	}
	sig, err := os.ReadFile(filepath.Join(s.dir, "manifest.sig"))
	if err != nil {
		return
	}
	signed := wireregistry.Signed{Manifest: data, Signature: strings.TrimSpace(string(sig))}
	if m, err := wireregistry.Verify(f().Key, signed); err == nil {
		s.signed, s.listed = signed, m
	}
}

// Reread parses the copy again, after what it is checked against changed.
func (s *Store) Reread() {
	s.mu.Lock()
	defer s.mu.Unlock()
	data := s.unsaved
	if data == nil {
		data, _ = os.ReadFile(filepath.Join(s.dir, "registry.tar.gz"))
	}
	if fsys, err := unpack(data); err == nil {
		s.copy, _ = Read(fsys, s.opts())
		s.fromDisk = true
	}
}

func (s *Store) View() View {
	s.mu.Lock()
	defer s.mu.Unlock()
	v := View{Copy: s.copy, Fetched: s.fromDisk, FetchedAt: s.meta.FetchedAt, Err: s.err, Refreshing: s.refreshing, Version: s.meta.Version, Signed: s.signed, Manifest: s.listed}
	v.Stale = s.signed.Manifest != nil && s.listed.Fresh(s.now()) != nil
	if s.stats.Format == 1 && s.now().Sub(s.stats.At) <= votesTimeout {
		v.Votes = s.stats.Votes
	}
	return v
}

// Due says whether opening the tab asks for changes: the registry last
// answered over ten minutes ago, and nothing was asked in the last minute.
func (s *Store) Due() bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	now := s.now()
	return !s.refreshing && now.Sub(s.checkedAt) > staleAfter && now.Sub(s.triedAt) > retryAfter
}

// Refresh asks archiveURL for changes in the background; it returns at
// once, false when a refresh already runs.
func (s *Store) Refresh(archiveURL string) bool {
	etag, ok := s.begin()
	if ok {
		go s.refresh(archiveURL, etag)
	}
	return ok
}

// RefreshNow is Refresh, waited on.
func (s *Store) RefreshNow(archiveURL string) {
	if etag, ok := s.begin(); ok {
		s.refresh(archiveURL, etag)
	}
}

func (s *Store) begin() (etag string, ok bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.refreshing {
		return "", false
	}
	s.refreshing, s.triedAt = true, s.now()
	if s.fromDisk {
		etag = s.meta.ETag
	}
	return etag, true
}

func (s *Store) refresh(archiveURL, etag string) {
	ctx, cancel := context.WithTimeout(context.Background(), bodyWait)
	defer cancel()
	fresh, data, newTag, err := s.fetchArchive(ctx, archiveURL, etag)
	var cp Copy
	var unsaved []byte
	if err == nil && fresh {
		var fsys fs.FS
		if fsys, err = unpack(data); err == nil {
			cp, _ = Read(fsys, s.opts())
		}
	}
	if err == nil && fresh {
		if e := s.save(data); e != nil {
			logx.Warnf("registry: the copy is in use but not saved, the next start fetches it again: %v", e)
			unsaved = data
		}
	}
	s.mu.Lock()
	s.refreshing = false
	if !errors.As(err, new(noAnswer)) {
		s.checkedAt = s.triedAt
	}
	if err != nil {
		s.err = err.Error()
		s.mu.Unlock()
		logx.Warnf("registry: the refresh failed: %v", cmp.Or(errors.Unwrap(err), err))
		return
	}
	s.err = ""
	s.meta.FetchedAt = s.now()
	if fresh {
		s.copy, s.fromDisk, s.unsaved, s.meta.ETag = cp, true, unsaved, newTag
	}
	s.meta.Version = s.version
	m, saved := s.meta, s.unsaved == nil
	hooks, answered := slices.Clone(s.onNew), slices.Clone(s.onAnswer)
	statsURL := s.copy.Index.Stats
	var signing Signing
	if s.signing != nil {
		signing = s.signing()
	}
	s.mu.Unlock()
	if data, err := json.MarshalIndent(m, "", "  "); err == nil && saved {
		_ = fsx.WriteFile(filepath.Join(s.dir, "meta.json"), append(data, '\n'))
	}
	if fresh {
		for _, f := range hooks {
			f(cp)
		}
	}
	for _, f := range answered {
		f()
	}
	if statsURL != "" {
		if st := s.fetchStats(ctx, statsURL); st != nil {
			s.mu.Lock()
			s.stats = *st
			s.mu.Unlock()
		}
	}
	s.refreshManifest(ctx, signing)
}

func (s *Store) RefreshManifest(ctx context.Context) {
	s.mu.Lock()
	var signing Signing
	if s.signing != nil {
		signing = s.signing()
	}
	s.mu.Unlock()
	s.refreshManifest(ctx, signing)
}

// ManifestDue says whether the last manifest a refresh kept is older than
// every, or none is held.
func (s *Store) ManifestDue(every time.Duration) bool {
	fi, err := os.Stat(filepath.Join(s.dir, "manifest.json"))
	return err != nil || s.now().Sub(fi.ModTime()) >= every
}

func (s *Store) refreshManifest(ctx context.Context, signing Signing) {
	s.manifestMu.Lock()
	defer s.manifestMu.Unlock()
	var dropped error
	newer := false
	if signing.Base != "" {
		newer, dropped = s.fetchManifest(ctx, signing)
	}
	s.mu.Lock()
	held, signed := s.listed, s.signed
	stale := s.signed.Manifest != nil && held.Fresh(s.now()) != nil
	passOn := slices.Clone(s.onSigned)
	s.mu.Unlock()
	switch {
	case stale:
		logx.Warnf("registry: the signed manifest held, from %s, is more than 7 days old: no install rests on it", held.At.Format(time.DateOnly))
	case errors.Is(dropped, wireregistry.ErrStale):
		logx.Warnf("registry: dropped the signed manifest: %v", dropped)
	}
	if newer {
		for _, f := range passOn {
			f(signed)
		}
	}
}

func (s *Store) fetchArchive(ctx context.Context, archiveURL, etag string) (fresh bool, data []byte, newTag string, err error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, archiveURL, nil)
	if err != nil {
		return false, nil, "", err
	}
	if req.URL.Scheme != "https" && req.URL.Scheme != "http" {
		return false, nil, "", errors.New("archive_url must start with https:// or http://")
	}
	if etag != "" {
		req.Header.Set("If-None-Match", etag)
	}
	resp, err := s.client.Do(req)
	if err != nil {
		return false, nil, "", noAnswer{err}
	}
	defer resp.Body.Close()
	switch resp.StatusCode {
	case http.StatusNotModified:
		return false, nil, etag, nil
	case http.StatusOK:
	default:
		return false, nil, "", badAnswer(resp.Status)
	}
	data, err = io.ReadAll(io.LimitReader(resp.Body, maxArchive+1))
	if err != nil {
		return false, nil, "", errors.New("the download was cut")
	}
	if len(data) > maxArchive {
		return false, nil, "", fmt.Errorf("the archive is larger than %d MiB", maxArchive>>20)
	}
	return true, data, resp.Header.Get("ETag"), nil
}

type noAnswer struct{ err error }

func (e noAnswer) Error() string { return "Registry unreachable" }
func (e noAnswer) Unwrap() error { return e.err }

type badAnswer string

func (e badAnswer) Error() string { return "Registry answered " + string(e) }

// fetchSmall reads a file of at most 1 MiB.
func (s *Store) fetchSmall(ctx context.Context, address string) ([]byte, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, address, nil)
	if err != nil {
		return nil, err
	}
	resp, err := s.client.Do(req)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return nil, fmt.Errorf("%s answered %s", address, resp.Status)
	}
	data, err := io.ReadAll(io.LimitReader(resp.Body, maxStats+1))
	if err != nil {
		return nil, err
	}
	if len(data) > maxStats {
		return nil, fmt.Errorf("%s is larger than %d MiB", address, maxStats>>20)
	}
	return data, nil
}

func (s *Store) fetchStats(ctx context.Context, address string) *Stats {
	data, err := s.fetchSmall(ctx, address)
	if err != nil {
		return nil
	}
	var st Stats
	if json.Unmarshal(data, &st) != nil || st.Format != 1 {
		return nil
	}
	st.clean()
	if fsx.WriteFile(filepath.Join(s.dir, "stats.json"), data) != nil {
		return nil
	}
	return &st
}

// fetchManifest keeps the signed manifest when it checks with the key, is
// fresh and is not older than the one held, newer when it passes the one
// held; else the one held stays, a stale one left to the caller to log.
func (s *Store) fetchManifest(ctx context.Context, sg Signing) (newer bool, err error) {
	data, err := s.fetchSmall(ctx, sg.Base+"manifest.json")
	if err != nil {
		logx.Infof("registry: no signed manifest: %v", err)
		return false, err
	}
	sig, err := s.fetchSmall(ctx, sg.Base+"manifest.sig")
	if err != nil {
		logx.Infof("registry: no signed manifest: %v", err)
		return false, err
	}
	s.mu.Lock()
	held := s.listed.At
	s.mu.Unlock()
	signed := wireregistry.Signed{Manifest: data, Signature: strings.TrimSpace(string(sig))}
	m, err := wireregistry.Verify(sg.Key, signed)
	if err == nil {
		err = m.Fresh(s.now())
	}
	if err == nil {
		err = m.NotOlder(held)
	}
	if err == nil {
		err = fsx.WriteFile(filepath.Join(s.dir, "manifest.json"), data)
	}
	if err == nil {
		err = fsx.WriteFile(filepath.Join(s.dir, "manifest.sig"), sig)
	}
	if err != nil {
		if !errors.Is(err, wireregistry.ErrStale) {
			logx.Warnf("registry: dropped the signed manifest: %v", err)
		}
		return false, err
	}
	s.mu.Lock()
	s.signed, s.listed = signed, m
	s.mu.Unlock()
	return m.At.After(held), nil
}

func (s *Store) save(data []byte) error {
	if err := os.MkdirAll(s.dir, 0o755); err != nil {
		return err
	}
	return fsx.WriteFile(filepath.Join(s.dir, "registry.tar.gz"), data)
}

// unpack reads a tar.gz of the registry in memory, what is under its one top folder. A
// link, a path that leaves the tree, a size over the limits or no registry.json
// refuses it whole.
func unpack(data []byte) (fs.FS, error) {
	zr, err := gzip.NewReader(bytes.NewReader(data))
	if err != nil {
		return nil, errors.New("the archive is not a tar.gz")
	}
	tr := tar.NewReader(zr)
	files := memFS{}
	total, entries := 0, 0
	for {
		h, err := tr.Next()
		if err == io.EOF {
			break
		}
		if err != nil {
			return nil, errors.New("the archive is not a tar.gz")
		}
		if h.Typeflag == tar.TypeXGlobalHeader {
			continue
		}
		if entries++; entries > maxEntries {
			return nil, fmt.Errorf("the archive holds more than %d entries", maxEntries)
		}
		name := h.Name
		if strings.HasPrefix(name, "/") || slices.Contains(strings.Split(name, "/"), "..") {
			return nil, fmt.Errorf("the archive names a path outside it: %s", name)
		}
		_, rel, _ := strings.Cut(strings.TrimSuffix(name, "/"), "/")
		top, _, _ := strings.Cut(rel, "/")
		if rel != "registry.json" && !slices.Contains(Kinds, top) {
			continue
		}
		switch h.Typeflag {
		case tar.TypeDir:
			continue
		case tar.TypeReg:
		default:
			return nil, fmt.Errorf("the archive holds a link or a special file: %s", name)
		}
		if h.Size > maxEntry {
			return nil, fmt.Errorf("%s is larger than %d KiB", rel, maxEntry>>10)
		}
		if total += int(h.Size); total > maxUnpacked {
			return nil, fmt.Errorf("the archive unpacks to more than %d MiB", maxUnpacked>>20)
		}
		body, err := io.ReadAll(io.LimitReader(tr, maxEntry+1))
		if err != nil {
			return nil, errors.New("the archive is cut")
		}
		files[path.Clean(rel)] = body
	}
	if _, ok := files["registry.json"]; !ok {
		return nil, errors.New("the archive holds no registry.json under its top folder")
	}
	return files, nil
}

type memFS map[string][]byte

// MemFS is a tree held in memory, its files by path, as an archive reads.
func MemFS(files map[string][]byte) fs.FS { return memFS(files) }

func (m memFS) Open(name string) (fs.File, error) {
	return nil, &fs.PathError{Op: "open", Path: name, Err: fs.ErrNotExist}
}

func (m memFS) ReadFile(name string) ([]byte, error) {
	if data, ok := m[name]; ok {
		return slices.Clone(data), nil
	}
	return nil, &fs.PathError{Op: "read", Path: name, Err: fs.ErrNotExist}
}

func (m memFS) ReadDir(name string) ([]fs.DirEntry, error) {
	seen := map[string]bool{}
	var out []fs.DirEntry
	prefix := name + "/"
	if name == "." {
		prefix = ""
	}
	for p, data := range m {
		rest, ok := strings.CutPrefix(p, prefix)
		if !ok {
			continue
		}
		child, deeper, _ := strings.Cut(rest, "/")
		if seen[child] {
			continue
		}
		seen[child] = true
		out = append(out, fs.FileInfoToDirEntry(memInfo{name: child, dir: deeper != "", size: int64(len(data))}))
	}
	if len(out) == 0 {
		return nil, &fs.PathError{Op: "readdir", Path: name, Err: fs.ErrNotExist}
	}
	slices.SortFunc(out, func(a, b fs.DirEntry) int { return strings.Compare(a.Name(), b.Name()) })
	return out, nil
}

type memInfo struct {
	name string
	dir  bool
	size int64
}

func (i memInfo) Name() string { return i.name }
func (i memInfo) Size() int64  { return i.size }
func (i memInfo) Mode() fs.FileMode {
	if i.dir {
		return fs.ModeDir | 0o555
	}
	return 0o444
}
func (i memInfo) ModTime() time.Time { return time.Time{} }
func (i memInfo) IsDir() bool        { return i.dir }
func (i memInfo) Sys() any           { return nil }

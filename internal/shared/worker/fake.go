package worker

import (
	"crypto/sha256"
	"crypto/subtle"
	"encoding/hex"
	"encoding/json"
	"io"
	"net/http"
	"slices"
	"strings"
	"sync"
)

// Its fields are read on each call, so a test may change them under Mu.
type Fake struct {
	Mu      sync.Mutex
	Token   string
	Info    Info
	Models  []Model
	Labels  map[string]Labels
	Catalog []CatalogEntry
	// Score answers one frame of one model; nil scores label 0 at 0.9.
	Score func(model string, frame []byte) FrameScores
	Calls []TagRequest
	// InUse names the models a tag call holds: a send or a removal of one
	// is refused.
	InUse []string
	// Puts lists each file kept as "model/file", Deletes each model removed.
	Puts    []string
	Deletes []string
	// Registry answers a PUT of the registry's bundle under Mu, and may
	// change Catalog; nil is a worker without the route. An error is a 422.
	Registry func(bundle []byte) error
}

func (f *Fake) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	f.Mu.Lock()
	token := f.Token
	f.Mu.Unlock()
	got := BearerToken(r)
	if token != "" && subtle.ConstantTimeCompare([]byte(got), []byte(token)) != 1 {
		writeError(w, http.StatusUnauthorized, CodeUnauthorized, "bad token")
		return
	}
	f.Mu.Lock()
	defer f.Mu.Unlock()
	switch {
	case r.Method == http.MethodGet && r.URL.Path == PathInfo:
		writeJSON(w, f.Info)
	case r.Method == http.MethodGet && r.URL.Path == PathModels:
		writeJSON(w, f.Models)
	case r.Method == http.MethodGet && r.URL.Path == PathCatalog:
		writeJSON(w, f.Catalog)
	case r.Method == http.MethodGet && strings.HasPrefix(r.URL.Path, PathModels+"/") && strings.HasSuffix(r.URL.Path, "/labels"):
		name := strings.TrimSuffix(strings.TrimPrefix(r.URL.Path, PathModels+"/"), "/labels")
		l, ok := f.Labels[name]
		if !ok {
			writeError(w, http.StatusNotFound, CodeUnknownModel, "no model "+name)
			return
		}
		if l.ETag != "" && r.Header.Get("If-None-Match") == l.ETag {
			w.WriteHeader(http.StatusNotModified)
			return
		}
		writeJSON(w, l)
	case r.Method == http.MethodPost && r.URL.Path == PathTag:
		req, frames, err := ReadTag(r)
		if err != nil {
			writeError(w, http.StatusBadRequest, CodeBadRequest, err.Error())
			return
		}
		f.Calls = append(f.Calls, req)
		var resp TagResponse
		for _, m := range req.Models {
			if !slices.ContainsFunc(f.Models, func(x Model) bool { return x.Name == m }) {
				writeError(w, http.StatusNotFound, CodeUnknownModel, "no model "+m)
				return
			}
			ms := ModelScores{Model: m}
			for _, fr := range frames {
				if f.Score != nil {
					ms.Frames = append(ms.Frames, f.Score(m, fr))
				} else {
					ms.Frames = append(ms.Frames, FrameScores{I: []int32{0}, S: []float32{0.9}})
				}
			}
			resp.Results = append(resp.Results, ms)
		}
		writeJSON(w, resp)
	case r.Method == http.MethodPut && r.URL.Path == PathRegistry && f.Registry != nil:
		body, err := io.ReadAll(r.Body)
		if err != nil {
			writeError(w, http.StatusBadRequest, CodeBadRequest, err.Error())
			return
		}
		if err := f.Registry(body); err != nil {
			writeError(w, http.StatusUnprocessableEntity, CodeBadManifest, err.Error())
			return
		}
		w.WriteHeader(http.StatusNoContent)
	case r.Method == http.MethodPut && strings.HasPrefix(r.URL.Path, PathModels+"/"):
		model, file, _ := strings.Cut(strings.TrimPrefix(r.URL.Path, PathModels+"/"), "/files/")
		f.put(w, r, model, file)
	case r.Method == http.MethodDelete && strings.HasPrefix(r.URL.Path, PathModels+"/"):
		f.remove(w, strings.TrimPrefix(r.URL.Path, PathModels+"/"))
	default:
		http.NotFound(w, r)
	}
}

// Caller holds f.Mu.
func (f *Fake) put(w http.ResponseWriter, r *http.Request, model, file string) {
	i := slices.IndexFunc(f.Catalog, func(e CatalogEntry) bool { return e.Name == model })
	if i < 0 {
		writeError(w, http.StatusNotFound, CodeUnknownModel, "no model "+model+" in the catalog")
		return
	}
	j := slices.IndexFunc(f.Catalog[i].Files, func(cf CatalogFile) bool { return cf.Filename == file })
	if j < 0 || f.Catalog[i].Files[j].SHA256 == "" {
		writeError(w, http.StatusNotFound, CodeUnknownFile, "no file "+file+" to receive for "+model)
		return
	}
	want := f.Catalog[i].Files[j]
	switch {
	case r.ContentLength != want.Size:
		writeError(w, http.StatusBadRequest, CodeBadRequest, "wrong length")
		return
	case f.Info.FreeBytes != nil && *f.Info.FreeBytes < want.Size+FreeMargin:
		writeError(w, http.StatusInsufficientStorage, CodeNoSpace, "not enough free space")
		return
	case slices.Contains(f.InUse, model):
		writeError(w, http.StatusConflict, CodeInUse, model+" is in use")
		return
	}
	h := sha256.New()
	if _, err := io.Copy(h, r.Body); err != nil {
		writeError(w, http.StatusBadRequest, CodeBadRequest, err.Error())
		return
	}
	if hex.EncodeToString(h.Sum(nil)) != want.SHA256 {
		writeError(w, http.StatusUnprocessableEntity, CodeBadHash, "wrong sha256")
		return
	}
	f.Puts = append(f.Puts, model+"/"+file)
	w.WriteHeader(http.StatusNoContent)
}

// Caller holds f.Mu.
func (f *Fake) remove(w http.ResponseWriter, model string) {
	if !slices.ContainsFunc(f.Models, func(m Model) bool { return m.Name == model }) {
		writeError(w, http.StatusNotFound, CodeUnknownModel, "no model "+model)
		return
	}
	if slices.Contains(f.InUse, model) {
		writeError(w, http.StatusConflict, CodeInUse, model+" is in use")
		return
	}
	f.Models = slices.DeleteFunc(f.Models, func(m Model) bool { return m.Name == model })
	delete(f.Labels, model)
	f.Deletes = append(f.Deletes, model)
	w.WriteHeader(http.StatusNoContent)
}

func writeError(w http.ResponseWriter, status int, code, msg string) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(Error{Error: msg, Code: code})
}

func writeJSON(w http.ResponseWriter, v any) {
	w.Header().Set("Content-Type", "application/json")
	_ = json.NewEncoder(w).Encode(v)
}

package worker

import (
	"bytes"
	"crypto/sha256"
	"crypto/subtle"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"image"
	"image/color"
	"image/png"
	"io"
	"net/http"
	"slices"
	"strconv"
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
	// Upscales lists each upscale taken and not deleted. It is done at once,
	// each pixel repeated, unless HoldUpscales leaves it for the test to move
	// on: 4 tiles, none done.
	Upscales     []*FakeUpscale
	HoldUpscales bool
	upscaled     int
}

type FakeUpscale struct {
	ID       string
	Token    string
	Request  UpscaleRequest
	Progress UpscaleProgress
	PNG      []byte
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
	asked := AskedKinds(r)
	hidden := func(m Model) bool { return !asked(m.Kind) }
	switch {
	case r.Method == http.MethodGet && r.URL.Path == PathInfo:
		info := f.Info
		info.Loaded = slices.DeleteFunc(slices.Clone(info.Loaded), func(name string) bool {
			return slices.ContainsFunc(f.Models, func(m Model) bool { return m.Name == name && hidden(m) })
		})
		info.Tasks = slices.DeleteFunc(slices.Clone(info.Tasks), func(task string) bool { return task == TaskUpscale && !asked(KindUpscaler) })
		writeJSON(w, info)
	case r.Method == http.MethodGet && r.URL.Path == PathModels:
		writeJSON(w, slices.DeleteFunc(slices.Clone(f.Models), hidden))
	case r.Method == http.MethodGet && r.URL.Path == PathCatalog:
		writeJSON(w, slices.DeleteFunc(slices.Clone(f.Catalog), func(e CatalogEntry) bool { return !asked(e.Kind) }))
	case r.Method == http.MethodPost && r.URL.Path == PathUpscale:
		f.upscale(w, r, got)
	case strings.HasPrefix(r.URL.Path, PathUpscale+"/"):
		f.upscaleJob(w, r, got)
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
		for _, name := range req.Models {
			i := slices.IndexFunc(f.Models, func(x Model) bool { return x.Name == name })
			switch {
			case i < 0:
				writeError(w, http.StatusConflict, CodeNotReady, "no model "+name)
				return
			case f.Models[i].Kind != KindTagger && f.Models[i].Kind != "":
				writeError(w, http.StatusBadRequest, CodeBadRequest, name+" is no tagger: its kind is "+f.Models[i].Kind)
				return
			case f.Models[i].Input.Size > 0 && f.Models[i].Input.Size != req.Frames.Size:
				writeError(w, http.StatusBadRequest, CodeBadRequest, fmt.Sprintf("model %s takes frames of %d px", name, f.Models[i].Input.Size))
				return
			}
		}
		var resp TagResponse
		for _, m := range req.Models {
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
func (f *Fake) upscale(w http.ResponseWriter, r *http.Request, token string) {
	req, frame, err := ReadUpscale(r)
	if err != nil && !errors.Is(err, ErrTooLarge) {
		writeError(w, http.StatusBadRequest, CodeBadRequest, err.Error())
		return
	}
	i := slices.IndexFunc(f.Models, func(m Model) bool { return m.Name == req.Model && m.Kind == KindUpscaler })
	if i < 0 {
		writeError(w, http.StatusNotFound, CodeUnknownModel, "no upscaler "+req.Model)
		return
	}
	scale := f.Models[i].Scale
	var pix []byte
	var width, height int
	if err == nil {
		pix, width, height, err = DecodeUpscale(frame, scale)
	}
	switch {
	case errors.Is(err, ErrTooLarge):
		writeError(w, http.StatusRequestEntityTooLarge, CodeTooLarge, err.Error())
		return
	case err != nil:
		writeError(w, http.StatusBadRequest, CodeBadRequest, err.Error())
		return
	}
	out := image.NewRGBA(image.Rect(0, 0, width*scale, height*scale))
	for y := range height * scale {
		for x := range width * scale {
			p := pix[3*(y/scale*width+x/scale):]
			out.SetRGBA(x, y, color.RGBA{R: p[0], G: p[1], B: p[2], A: 255})
		}
	}
	var buf bytes.Buffer
	_ = png.Encode(&buf, out)
	f.upscaled++
	job := &FakeUpscale{ID: fmt.Sprintf("up%d", f.upscaled), Token: token, Request: req, Progress: UpscaleProgress{Total: 4}, PNG: buf.Bytes()}
	if !f.HoldUpscales {
		job.Progress.Done = job.Progress.Total
	}
	f.Upscales = append(f.Upscales, job)
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(http.StatusAccepted)
	_ = json.NewEncoder(w).Encode(UpscaleJob{ID: job.ID})
}

// Caller holds f.Mu.
func (f *Fake) upscaleJob(w http.ResponseWriter, r *http.Request, token string) {
	id, result := strings.CutSuffix(strings.TrimPrefix(r.URL.Path, PathUpscale+"/"), "/result")
	i := slices.IndexFunc(f.Upscales, func(u *FakeUpscale) bool { return u.ID == id && u.Token == token })
	if i < 0 {
		writeError(w, http.StatusNotFound, CodeJobGone, "no upscale "+id)
		return
	}
	job := f.Upscales[i]
	switch {
	case r.Method == http.MethodDelete && !result:
		f.Upscales = slices.Delete(f.Upscales, i, i+1)
		w.WriteHeader(http.StatusNoContent)
	case r.Method != http.MethodGet:
		http.NotFound(w, r)
	case !result:
		writeJSON(w, job.Progress)
	case job.Progress.Done < job.Progress.Total || job.Progress.Error != "":
		writeError(w, http.StatusConflict, CodeNotDone, "the upscale is not done")
	default:
		w.Header().Set("Content-Type", "image/png")
		w.Header().Set("Content-Length", strconv.Itoa(len(job.PNG)))
		_, _ = w.Write(job.PNG)
	}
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

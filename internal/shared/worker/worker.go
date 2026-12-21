// Package worker is the wire of monworker's /v1, with a client and a fake
// worker for tests. Frames go as RGB8 pixels, raw or PNG; scores come back
// sparse and an upscale as PNG, so the wire carries no tag and no file name.
package worker

import (
	"bytes"
	"encoding/binary"
	"encoding/json"
	"errors"
	"fmt"
	"image"
	"image/png"
	"io"
	"mime"
	"mime/multipart"
	"net/http"
	"net/textproto"
	"slices"
	"strings"
	"time"
)

const (
	PathInfo    = "/v1/info"
	PathModels  = "/v1/models"
	PathCatalog = "/v1/catalog"
	PathTag     = "/v1/tag"
	PathUpscale = "/v1/upscale"
	// PathRegistry takes the registry's signed manifest with a model's files,
	// which replace those the worker ran it with: a tagger's under taggers/NAME/,
	// an upscaler's as the plugins/NAME.json of a plugin that declares it.
	PathRegistry = "/v1/registry"
)

func PathLabels(model string) string { return PathModels + "/" + model + "/labels" }

func PathModel(model string) string { return PathModels + "/" + model }

func PathModelFile(model, file string) string { return PathModels + "/" + model + "/files/" + file }

func PathUpscaleJob(id string) string { return PathUpscale + "/" + id }

func PathUpscaleResult(id string) string { return PathUpscaleJob(id) + "/result" }

const (
	TaskTag     = "tag"
	TaskUpscale = "upscale"

	KindTagger   = "tagger"
	KindUpscaler = "upscaler"

	// QueryKinds lists, between commas, the kinds beside the taggers that
	// PathInfo, PathModels and PathCatalog may answer with. Without it they
	// answer as a worker that holds taggers alone.
	QueryKinds = "kinds"

	PriorityBatch       = "batch"
	PriorityInteractive = "interactive"

	// FormatRGB8 is Size x Size x 3 bytes a frame, back to back. FormatPNG is
	// the same pixels as 8-bit PNGs, each after its length in four bytes
	// big-endian: lossless, and smaller on a slow link.
	FormatRGB8 = "rgb8"
	FormatPNG  = "png"

	SchemeWD14Numeric   = "wd14_numeric"
	SchemeSingleGeneral = "single_general"
	SchemeNameString    = "name_string"

	// HeaderToken carries the worker's token when a gateway in front of
	// it keeps Authorization for its own key.
	HeaderToken = "X-Monworker-Token"
)

// Aggregation counts nothing under it.
const ScoreFloor = 0.001

const (
	MaxFrames = 64
	MaxSize   = 2048
)

// MaxUpscaleSide bounds both sides of an upscaled frame, so its size to
// 64 MP, which a 2048 px square reaches at 4x.
const MaxUpscaleSide = 8192

// UpscaleKept is how long a result can be read once it is made.
const UpscaleKept = 10 * time.Minute

// UpscaleFits reports whether a frame's upscaled copy is within the limit.
func UpscaleFits(width, height, scale int) bool {
	return width > 0 && height > 0 && scale > 0 && width <= MaxUpscaleSide/scale && height <= MaxUpscaleSide/scale
}

// AskedKinds tells which kinds of model the answer to r may name.
func AskedKinds(r *http.Request) func(kind string) bool {
	asked := strings.Split(r.URL.Query().Get(QueryKinds), ",")
	return func(kind string) bool {
		return kind == KindTagger || kind == "" || slices.Contains(asked, kind)
	}
}

// FreeMargin is the space a received file must leave free beside it.
const FreeMargin = 64 << 20

const (
	PartRequest = "request"
	PartFrames  = "frames"
	PartFrame   = "frame"
)

type Info struct {
	Name    string `json:"name"`
	Version string `json:"version"`
	// Provider is the one in use; Providers the ones that load here.
	Provider  string   `json:"provider"`
	Providers []string `json:"providers"`
	// ProvidersOff are the providers that cannot load here, with why; an
	// older worker leaves it out.
	ProvidersOff map[string]string `json:"providers_off,omitempty"`
	Threads      int               `json:"threads"`
	Slots        int               `json:"slots"`
	ModelsDir    string            `json:"models_dir,omitempty"`
	// FreeBytes is the free space of the models directory; nil when the
	// worker does not say.
	FreeBytes      *int64   `json:"free_bytes,omitempty"`
	ModelsWritable bool     `json:"models_writable"`
	Tasks          []string `json:"tasks"`
	// None listed is FormatRGB8 alone.
	Formats []string `json:"formats,omitempty"`
	Loaded  []string `json:"loaded"`
	Busy    bool     `json:"busy"`
}

type Model struct {
	Name string `json:"name"`
	Kind string `json:"kind"`
	// Scale is how many times larger an upscaler's output is.
	Scale int `json:"scale,omitempty"`
	// Digest covers the weights, the label file and the resolved profile:
	// two workers hold the same model when name and digest match.
	Digest     string `json:"digest,omitempty"`
	ModelFile  string `json:"model_file,omitempty"`
	LabelFile  string `json:"label_file,omitempty"`
	Input      Input  `json:"input"`
	Labels     int    `json:"labels"`
	LabelsETag string `json:"labels_etag,omitempty"`
	// Sidecar names the axes the folder's own tagger.json sets.
	Profile json.RawMessage `json:"profile,omitempty"`
	Sidecar []string        `json:"sidecar,omitempty"`
	Ready   bool            `json:"ready"`
	Reason  string          `json:"reason,omitempty"`
}

// A smaller picture is centred on Fill.
type Input struct {
	Size int      `json:"size"`
	Fill [3]uint8 `json:"fill"`
}

type Labels struct {
	Model          string            `json:"model"`
	ETag           string            `json:"etag"`
	CategoryScheme string            `json:"category_scheme"`
	CategoryMap    map[string]string `json:"category_map,omitempty"`
	Labels         []Label           `json:"labels"`
	Mappings       []Mapping         `json:"mappings,omitempty"`
}

// Name is "" for a channel the label file leaves out; Category is a name
// or a WD14 number.
type Label struct {
	Name       string `json:"name"`
	Category   string `json:"category,omitempty"`
	CategoryID int    `json:"category_id,omitempty"`
}

// An empty Category drops the label.
type Mapping struct {
	Source   string `json:"source"`
	Category string `json:"category"`
	Name     string `json:"name,omitempty"`
}

// An empty Kind is a tagger's.
type CatalogEntry struct {
	Name              string             `json:"name"`
	Kind              string             `json:"kind,omitempty"`
	Scale             int                `json:"scale,omitempty"`
	Description       string             `json:"description"`
	Files             []CatalogFile      `json:"files"`
	Gated             bool               `json:"gated,omitempty"`
	DefaultThreshold  float64            `json:"default_threshold,omitempty"`
	DefaultThresholds map[string]float64 `json:"default_thresholds,omitempty"`
	DefaultTopK       map[string]int     `json:"default_top_k,omitempty"`
	// The operator runs it in the models directory; empty when nothing is missing.
	Command string `json:"command,omitempty"`
	// Registry is the sha256 of each registry file the model runs with, by
	// file name: a tagger's, or the NAME.json of each received plugin that
	// declares the upscaler; empty for a model put in its folder by hand.
	Registry map[string]string `json:"registry,omitempty"`
	// Differs names the files of Files that a received model's folder holds
	// with another sha256, or lacks beside the ones it holds.
	Differs []string `json:"differs,omitempty"`
	// Legacy marks a tagger that runs with the worker's own copy of its
	// registry files, kept for the ones installed before the registry sent them.
	Legacy bool `json:"legacy,omitempty"`
}

// A file without Size and SHA256 cannot be sent to the worker.
type CatalogFile struct {
	URL      string `json:"url"`
	Filename string `json:"filename"`
	Size     int64  `json:"size,omitempty"`
	SHA256   string `json:"sha256,omitempty"`
}

// ModelFile is a model.json, in the registry's written form. A tagger's has
// no Kind and no Scale.
type ModelFile struct {
	Version           int                `json:"version"`
	Kind              string             `json:"kind,omitempty"`
	Scale             int                `json:"scale,omitempty"`
	Description       string             `json:"description"`
	By                string             `json:"by"`
	Files             []CatalogFile      `json:"files"`
	Gated             bool               `json:"gated"`
	DefaultThreshold  float64            `json:"default_threshold"`
	DefaultThresholds map[string]float64 `json:"default_thresholds,omitempty"`
	DefaultTopK       map[string]int     `json:"default_top_k,omitempty"`
}

func (m ModelFile) Entry(name string) CatalogEntry {
	return CatalogEntry{Name: name, Kind: m.Kind, Scale: m.Scale, Description: m.Description, Files: m.Files, Gated: m.Gated,
		DefaultThreshold: m.DefaultThreshold, DefaultThresholds: m.DefaultThresholds, DefaultTopK: m.DefaultTopK}
}

// PluginModel is a model as the registry file of a plugin that runs it
// declares it.
type PluginModel struct {
	Name        string        `json:"name"`
	Kind        string        `json:"kind"`
	Scale       int           `json:"scale,omitempty"`
	Description string        `json:"description"`
	By          string        `json:"by"`
	Files       []CatalogFile `json:"files"`
	Gated       bool          `json:"gated"`
}

// ModelFile is the model.json of a folder that holds the model.
func (m PluginModel) ModelFile() ModelFile {
	return ModelFile{Version: 1, Kind: m.Kind, Scale: m.Scale, Description: m.Description, By: m.By, Files: m.Files, Gated: m.Gated}
}

func PluginModels(file []byte) ([]PluginModel, error) {
	var doc struct {
		Models []PluginModel `json:"models"`
	}
	err := json.Unmarshal(file, &doc)
	return doc.Models, err
}

type TagRequest struct {
	Models   []string  `json:"models"`
	Priority string    `json:"priority"`
	Frames   FrameSpec `json:"frames"`
}

type FrameSpec struct {
	Format string `json:"format"`
	Size   int    `json:"size"`
	Count  int    `json:"count"`
}

// TagResponse.Results follows TagRequest.Models, each with one entry per
// frame.
type TagResponse struct {
	Results []ModelScores `json:"results"`
}

type ModelScores struct {
	Model  string        `json:"model"`
	Frames []FrameScores `json:"frames"`
}

// I holds the label indexes in ascending order, S their scores. A frame
// the model refused carries Err.
type FrameScores struct {
	I   []int32   `json:"i"`
	S   []float32 `json:"s"`
	Err string    `json:"err,omitempty"`
}

type UpscaleRequest struct {
	Model    string `json:"model"`
	Priority string `json:"priority"`
}

// UpscaleJob names an upscale to the token that started it.
type UpscaleJob struct {
	ID string `json:"id"`
}

// UpscaleProgress counts tiles. Done reaches Total once the result can be
// read; a job that failed carries Error instead.
type UpscaleProgress struct {
	Done  int    `json:"done"`
	Total int    `json:"total"`
	Error string `json:"error,omitempty"`
}

// Sparse keeps the scores of dense at or above ScoreFloor; NaN fails it.
func Sparse(dense []float32) FrameScores {
	out := FrameScores{I: []int32{}, S: []float32{}}
	for i, s := range dense {
		if s >= ScoreFloor {
			out.I = append(out.I, int32(i))
			out.S = append(out.S, s)
		}
	}
	return out
}

type Error struct {
	Error string `json:"error"`
	Code  string `json:"code,omitempty"`
}

const (
	CodeUnauthorized = "unauthorized"
	CodeBadRequest   = "bad_request"
	CodeUnknownModel = "unknown_model"
	CodeNotReady     = "not_ready"
	CodeUnknownFile  = "unknown_file"
	CodeInUse        = "in_use"
	CodeBadHash      = "bad_hash"
	CodeNoSpace      = "no_space"
	CodeTooLarge     = "too_large"
	// CodeJobGone is an upscale this token did not start, or one deleted,
	// expired or lost with a restart.
	CodeJobGone = "job_gone"
	CodeNotDone = "not_done"
	// The registry's bundle: its signature, format or a file does not
	// check, it is older than one the worker took, it is more than a week
	// old, or it withdraws the model.
	CodeBadManifest   = "bad_manifest"
	CodeOlderManifest = "older_manifest"
	CodeStaleManifest = "stale_manifest"
	CodeWithdrawn     = "withdrawn"
)

// 0 when the spec is not one a call may carry.
func (f FrameSpec) frameBytes() int {
	if f.Format != FormatRGB8 && f.Format != FormatPNG || f.Size < 1 || f.Size > MaxSize || f.Count < 1 || f.Count > MaxFrames {
		return 0
	}
	return f.Count * f.Size * f.Size * 3
}

// pngBound is the most bytes a PNG of that many RGB8 pixels may take: a
// picture deflate cannot shrink grows by a filter byte a row and its
// block headers.
func pngBound(pixels int) int { return pixels*3 + pixels/8 + 4096 }

func encodePNG(w io.Writer, frame []byte, size int) error {
	img := image.NewNRGBA(image.Rect(0, 0, size, size))
	for i, j := 0, 0; i < len(frame); i, j = i+3, j+4 {
		img.Pix[j], img.Pix[j+1], img.Pix[j+2], img.Pix[j+3] = frame[i], frame[i+1], frame[i+2], 0xFF
	}
	var buf bytes.Buffer
	if err := (&png.Encoder{CompressionLevel: png.BestSpeed}).Encode(&buf, img); err != nil {
		return err
	}
	if err := binary.Write(w, binary.BigEndian, uint32(buf.Len())); err != nil {
		return err
	}
	_, err := w.Write(buf.Bytes())
	return err
}

func decodePNG(r io.Reader, dst []byte, size int) error {
	var n uint32
	if err := binary.Read(r, binary.BigEndian, &n); err != nil {
		return errors.New("a frame's length is missing")
	}
	if n == 0 || int(n) > pngBound(size*size) {
		return fmt.Errorf("a frame of %d bytes, over what %d px may take", n, size)
	}
	raw := make([]byte, n)
	if _, err := io.ReadFull(r, raw); err != nil {
		return fmt.Errorf("a frame cut short of its %d bytes", n)
	}
	cfg, err := png.DecodeConfig(bytes.NewReader(raw))
	if err != nil {
		return fmt.Errorf("a frame that is no PNG: %w", err)
	}
	if cfg.Width != size || cfg.Height != size {
		return fmt.Errorf("a frame of %dx%d, not %d px", cfg.Width, cfg.Height, size)
	}
	img, err := png.Decode(bytes.NewReader(raw))
	if err != nil {
		return fmt.Errorf("a frame that is no PNG: %w", err)
	}
	return copyRGB8(dst, img)
}

func copyRGB8(dst []byte, img image.Image) error {
	var pix []byte
	switch m := img.(type) {
	case *image.RGBA:
		pix = m.Pix
	case *image.NRGBA:
		pix = m.Pix
	default:
		return errors.New("a frame that is not 8-bit RGB")
	}
	for i, j := 0, 0; i < len(dst); i, j = i+3, j+4 {
		dst[i], dst[i+1], dst[i+2] = pix[j], pix[j+1], pix[j+2]
	}
	return nil
}

func BearerToken(r *http.Request) string {
	if tok := strings.TrimSpace(r.Header.Get(HeaderToken)); tok != "" {
		return tok
	}
	tok, _ := strings.CutPrefix(r.Header.Get("Authorization"), "Bearer ")
	return strings.TrimSpace(tok)
}

// startParts writes the request part and opens the one that follows it.
func startParts(mw *multipart.Writer, req any, name, ctype string) (io.Writer, error) {
	head := textproto.MIMEHeader{}
	head.Set("Content-Disposition", `form-data; name="`+PartRequest+`"`)
	head.Set("Content-Type", "application/json")
	pw, err := mw.CreatePart(head)
	if err != nil {
		return nil, err
	}
	if err := json.NewEncoder(pw).Encode(req); err != nil {
		return nil, err
	}
	head = textproto.MIMEHeader{}
	head.Set("Content-Disposition", `form-data; name="`+name+`"`)
	head.Set("Content-Type", ctype)
	return mw.CreatePart(head)
}

func readRequest(r *http.Request, req any) (*multipart.Reader, error) {
	mediaType, params, err := mime.ParseMediaType(r.Header.Get("Content-Type"))
	if err != nil || mediaType != "multipart/form-data" {
		return nil, errors.New("want a multipart/form-data body")
	}
	mr := multipart.NewReader(r.Body, params["boundary"])
	part, err := mr.NextPart()
	if err != nil || part.FormName() != PartRequest {
		return nil, fmt.Errorf("want the %q part first", PartRequest)
	}
	if err := json.NewDecoder(io.LimitReader(part, 1<<20)).Decode(req); err != nil {
		return nil, fmt.Errorf("request part: %w", err)
	}
	return mr, nil
}

// WriteTag writes a tag call's body; it returns the content type.
func WriteTag(w io.Writer, req TagRequest, frames [][]byte) (string, error) {
	mw := multipart.NewWriter(w)
	pw, err := startParts(mw, req, PartFrames, "application/octet-stream")
	if err != nil {
		return "", err
	}
	for _, f := range frames {
		if req.Frames.Format == FormatPNG {
			err = encodePNG(pw, f, req.Frames.Size)
		} else {
			_, err = pw.Write(f)
		}
		if err != nil {
			return "", err
		}
	}
	return mw.FormDataContentType(), mw.Close()
}

// The frames it returns are RGB8 whatever they came as.
func ReadTag(r *http.Request) (TagRequest, [][]byte, error) {
	var req TagRequest
	mr, err := readRequest(r, &req)
	if err != nil {
		return req, nil, err
	}
	if len(req.Models) == 0 {
		return req, nil, errors.New("no model named")
	}
	n := req.Frames.frameBytes()
	if n == 0 {
		return req, nil, fmt.Errorf("frames: want %s or %s, 1 to %d frames of 1 to %d px", FormatRGB8, FormatPNG, MaxFrames, MaxSize)
	}
	part, err := mr.NextPart()
	if err != nil || part.FormName() != PartFrames {
		return req, nil, fmt.Errorf("want the %q part second", PartFrames)
	}
	buf := make([]byte, n)
	frames := make([][]byte, req.Frames.Count)
	size := n / req.Frames.Count
	for i := range frames {
		frames[i] = buf[i*size : (i+1)*size : (i+1)*size]
	}
	if req.Frames.Format == FormatPNG {
		for i := range frames {
			if err := decodePNG(part, frames[i], req.Frames.Size); err != nil {
				return req, nil, fmt.Errorf("frames part: %w", err)
			}
		}
	} else if got, err := io.ReadFull(part, buf); err != nil {
		return req, nil, fmt.Errorf("frames part: %d bytes of %d", got, n)
	}
	if extra, _ := part.Read(make([]byte, 1)); extra > 0 {
		return req, nil, errors.New("frames part: more than the frames named")
	}
	return req, frames, nil
}

// ErrTooLarge is a frame whose upscaled copy would pass the limit.
var ErrTooLarge = fmt.Errorf("the upscaled frame would pass %d px a side", MaxUpscaleSide)

// The largest frame a call may carry is one to double.
const maxUpscaleFrame = MaxUpscaleSide / 2 * MaxUpscaleSide / 2

// WriteUpscale writes an upscale call's body, frame being an 8-bit RGB PNG;
// it returns the content type.
func WriteUpscale(w io.Writer, req UpscaleRequest, frame []byte) (string, error) {
	mw := multipart.NewWriter(w)
	pw, err := startParts(mw, req, PartFrame, "image/png")
	if err != nil {
		return "", err
	}
	if _, err := pw.Write(frame); err != nil {
		return "", err
	}
	return mw.FormDataContentType(), mw.Close()
}

// ReadUpscale returns the frame as it came, for DecodeUpscale once the
// model's scale is known.
func ReadUpscale(r *http.Request) (UpscaleRequest, []byte, error) {
	var req UpscaleRequest
	mr, err := readRequest(r, &req)
	if err != nil {
		return req, nil, err
	}
	if req.Model == "" {
		return req, nil, errors.New("no model named")
	}
	part, err := mr.NextPart()
	if err != nil || part.FormName() != PartFrame {
		return req, nil, fmt.Errorf("want the %q part second", PartFrame)
	}
	most := pngBound(maxUpscaleFrame)
	frame, err := io.ReadAll(io.LimitReader(part, int64(most)+1))
	if err != nil {
		return req, nil, fmt.Errorf("frame part: %w", err)
	}
	if len(frame) > most {
		return req, nil, ErrTooLarge
	}
	return req, frame, nil
}

// DecodeUpscale returns the frame's RGB8 pixels, or ErrTooLarge before it
// decodes one that scale takes past the limit.
func DecodeUpscale(frame []byte, scale int) (pix []byte, width, height int, err error) {
	cfg, err := png.DecodeConfig(bytes.NewReader(frame))
	if err != nil {
		return nil, 0, 0, fmt.Errorf("a frame that is no PNG: %w", err)
	}
	if !UpscaleFits(cfg.Width, cfg.Height, scale) {
		return nil, 0, 0, ErrTooLarge
	}
	img, err := png.Decode(bytes.NewReader(frame))
	if err != nil {
		return nil, 0, 0, fmt.Errorf("a frame that is no PNG: %w", err)
	}
	pix = make([]byte, 3*cfg.Width*cfg.Height)
	if err := copyRGB8(pix, img); err != nil {
		return nil, 0, 0, err
	}
	return pix, cfg.Width, cfg.Height, nil
}

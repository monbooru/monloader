package worker

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/binary"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"image"
	"image/png"
	"math"
	"mime/multipart"
	"net/http"
	"net/http/httptest"
	"net/textproto"
	"reflect"
	"slices"
	"strings"
	"testing"
)

func tagBody(t *testing.T, req TagRequest, frames [][]byte) *http.Request {
	t.Helper()
	var body bytes.Buffer
	ctype, err := WriteTag(&body, req, frames)
	if err != nil {
		t.Fatal(err)
	}
	r := httptest.NewRequest(http.MethodPost, PathTag, &body)
	r.Header.Set("Content-Type", ctype)
	return r
}

func TestTagBodyRoundTrips(t *testing.T) {
	frames := [][]byte{bytes.Repeat([]byte{1}, 12), bytes.Repeat([]byte{2}, 12)}
	req := TagRequest{Models: []string{"a", "b"}, Priority: PriorityBatch, Frames: FrameSpec{Format: FormatRGB8, Size: 2, Count: 2}}
	got, gotFrames, err := ReadTag(tagBody(t, req, frames))
	if err != nil {
		t.Fatal(err)
	}
	if fmt.Sprint(got) != fmt.Sprint(req) || !slices.EqualFunc(gotFrames, frames, bytes.Equal) {
		t.Errorf("read %+v %v, want %+v %v", got, gotFrames, req, frames)
	}
}

func TestReadTagRefusesFramesThatDoNotMatchTheSpec(t *testing.T) {
	spec := FrameSpec{Format: FormatRGB8, Size: 2, Count: 2}
	for _, tc := range []struct {
		name   string
		req    TagRequest
		frames [][]byte
	}{
		{"short", TagRequest{Models: []string{"a"}, Frames: spec}, [][]byte{make([]byte, 12)}},
		{"long", TagRequest{Models: []string{"a"}, Frames: spec}, [][]byte{make([]byte, 12), make([]byte, 13)}},
		{"unknown format", TagRequest{Models: []string{"a"}, Frames: FrameSpec{Format: "jpeg", Size: 2, Count: 1}}, [][]byte{make([]byte, 12)}},
		{"too many", TagRequest{Models: []string{"a"}, Frames: FrameSpec{Format: FormatRGB8, Size: 1, Count: MaxFrames + 1}}, [][]byte{make([]byte, 3*(MaxFrames+1))}},
		{"too large", TagRequest{Models: []string{"a"}, Frames: FrameSpec{Format: FormatRGB8, Size: MaxSize + 1, Count: 1}}, nil},
		{"no model", TagRequest{Frames: spec}, [][]byte{make([]byte, 24)}},
	} {
		if _, _, err := ReadTag(tagBody(t, tc.req, tc.frames)); err == nil {
			t.Errorf("%s: read without an error", tc.name)
		}
	}
}

func TestSparseKeepsWhatAggregationCounts(t *testing.T) {
	got := Sparse([]float32{0.0009, 0.001, float32(math.NaN()), 0.5, 0})
	if fmt.Sprint(got.I, got.S) != "[1 3] [0.001 0.5]" {
		t.Errorf("sparse = %v %v", got.I, got.S)
	}
}

func fakeServer(t *testing.T) (*Fake, *Client) {
	t.Helper()
	f := &Fake{
		Token:  "tok",
		Info:   Info{Name: "gpu-box", Provider: "cuda", Slots: 4, Tasks: []string{TaskTag}},
		Models: []Model{{Name: "wd", Kind: KindTagger, Digest: "d1", Input: Input{Size: 2, Fill: [3]uint8{255, 255, 255}}, Labels: 2, LabelsETag: `"e1"`, Ready: true}},
		Labels: map[string]Labels{"wd": {Model: "wd", ETag: `"e1"`, CategoryScheme: "wd14_numeric", Labels: []Label{{Name: "1girl"}, {Name: "miku", CategoryID: 4}}}},
	}
	srv := httptest.NewServer(f)
	t.Cleanup(srv.Close)
	return f, &Client{BaseURL: srv.URL, Token: "tok"}
}

func TestClientReadsTheFake(t *testing.T) {
	f, c := fakeServer(t)
	ctx := context.Background()
	info, err := c.Info(ctx)
	if err != nil || info.Name != "gpu-box" || info.Slots != 4 {
		t.Fatalf("info = %+v, %v", info, err)
	}
	models, err := c.Models(ctx)
	if err != nil || len(models) != 1 || models[0].Input.Size != 2 {
		t.Fatalf("models = %+v, %v", models, err)
	}
	labels, changed, err := c.Labels(ctx, "wd", "")
	if err != nil || !changed || len(labels.Labels) != 2 || labels.Labels[1].CategoryID != 4 {
		t.Fatalf("labels = %+v, %v, %v", labels, changed, err)
	}
	if _, changed, err := c.Labels(ctx, "wd", `"e1"`); err != nil || changed {
		t.Errorf("labels with a current etag: changed %v, %v", changed, err)
	}
	resp, err := c.Tag(ctx, TagRequest{Models: []string{"wd"}, Priority: PriorityInteractive, Frames: FrameSpec{Size: 2}}, [][]byte{make([]byte, 12), make([]byte, 12)})
	if err != nil || len(resp.Results[0].Frames) != 2 {
		t.Fatalf("tag = %+v, %v", resp, err)
	}
	if call := f.Calls[0]; call.Frames != (FrameSpec{Format: FormatRGB8, Size: 2, Count: 2}) || call.Priority != PriorityInteractive {
		t.Errorf("the worker got %+v", call)
	}
}

func TestTheFakeRefusesATagCallAsTheWorkerDoes(t *testing.T) {
	f, c := fakeServer(t)
	f.Models = append(f.Models, Model{Name: "up", Kind: KindUpscaler, Scale: 4, Input: Input{Size: 2}, Ready: true})
	for _, tc := range []struct {
		models []string
		size   int
		status int
		code   string
	}{
		{[]string{"up"}, 2, http.StatusBadRequest, CodeBadRequest},
		{[]string{"wd"}, 1, http.StatusBadRequest, CodeBadRequest},
		{[]string{"wd", "nope"}, 2, http.StatusConflict, CodeNotReady},
	} {
		frames := [][]byte{make([]byte, tc.size*tc.size*3)}
		_, err := c.Tag(context.Background(), TagRequest{Models: tc.models, Frames: FrameSpec{Size: tc.size}}, frames)
		var se *StatusError
		if !errors.As(err, &se) || se.Status != tc.status || se.Code != tc.code {
			t.Errorf("tag %v at %d px: %v, want %d %s", tc.models, tc.size, err, tc.status, tc.code)
		}
	}
}

func TestClientTellsARefusalFromATransportFailure(t *testing.T) {
	_, c := fakeServer(t)
	ctx := context.Background()
	_, err := c.Tag(ctx, TagRequest{Models: []string{"nope"}, Frames: FrameSpec{Size: 2}}, [][]byte{make([]byte, 12)})
	var se *StatusError
	if !errors.As(err, &se) || se.Status != http.StatusConflict || se.Code != CodeNotReady || IsTransport(err) {
		t.Errorf("unknown model: %v", err)
	}
	c.Token = "wrong"
	if _, err := c.Info(ctx); !errors.As(err, &se) || se.Status != http.StatusUnauthorized {
		t.Errorf("bad token: %v", err)
	}

	gone := httptest.NewServer(http.NotFoundHandler())
	gone.Close()
	c = &Client{BaseURL: gone.URL}
	if _, err := c.Info(ctx); !IsTransport(err) {
		t.Errorf("closed server: %v, want a transport failure", err)
	}
	cancelled, cancel := context.WithCancel(ctx)
	cancel()
	if _, err := c.Info(cancelled); IsTransport(err) {
		t.Errorf("cancelled call counted as a transport failure: %v", err)
	}
}

func TestTagBodyRoundTripsAsPNG(t *testing.T) {
	const size = 16
	frames := make([][]byte, 3)
	for k := range frames {
		frames[k] = make([]byte, size*size*3)
		for i := range frames[k] {
			frames[k][i] = byte(i*7 + k*31)
		}
	}
	req := TagRequest{Models: []string{"a"}, Priority: PriorityBatch, Frames: FrameSpec{Format: FormatPNG, Size: size, Count: len(frames)}}
	got, gotFrames, err := ReadTag(tagBody(t, req, frames))
	if err != nil {
		t.Fatal(err)
	}
	if fmt.Sprint(got) != fmt.Sprint(req) || !slices.EqualFunc(gotFrames, frames, bytes.Equal) {
		t.Errorf("the frames did not come back as the pixels sent")
	}
	flat := [][]byte{bytes.Repeat([]byte{255}, size*size*3)}
	var raw, packed bytes.Buffer
	if _, err := WriteTag(&raw, TagRequest{Models: []string{"a"}, Frames: FrameSpec{Format: FormatRGB8, Size: size, Count: 1}}, flat); err != nil {
		t.Fatal(err)
	}
	if _, err := WriteTag(&packed, TagRequest{Models: []string{"a"}, Frames: FrameSpec{Format: FormatPNG, Size: size, Count: 1}}, flat); err != nil {
		t.Fatal(err)
	}
	if packed.Len() >= raw.Len() {
		t.Errorf("a flat frame took %d bytes as PNG, %d raw", packed.Len(), raw.Len())
	}
}

func rawTagBody(t *testing.T, req TagRequest, payload []byte) *http.Request {
	t.Helper()
	var body bytes.Buffer
	mw := multipart.NewWriter(&body)
	head := textproto.MIMEHeader{}
	head.Set("Content-Disposition", `form-data; name="`+PartRequest+`"`)
	pw, _ := mw.CreatePart(head)
	if err := json.NewEncoder(pw).Encode(req); err != nil {
		t.Fatal(err)
	}
	head = textproto.MIMEHeader{}
	head.Set("Content-Disposition", `form-data; name="`+PartFrames+`"`)
	pw, _ = mw.CreatePart(head)
	_, _ = pw.Write(payload)
	_ = mw.Close()
	r := httptest.NewRequest(http.MethodPost, PathTag, &body)
	r.Header.Set("Content-Type", mw.FormDataContentType())
	return r
}

func TestReadTagRefusesAPNGThatIsNotTheFrameNamed(t *testing.T) {
	encode := func(img image.Image) []byte {
		var buf bytes.Buffer
		if err := png.Encode(&buf, img); err != nil {
			t.Fatal(err)
		}
		return buf.Bytes()
	}
	framed := func(b []byte) []byte {
		return append(binary.BigEndian.AppendUint32(nil, uint32(len(b))), b...)
	}
	good := encode(image.NewNRGBA(image.Rect(0, 0, 4, 4)))
	req := TagRequest{Models: []string{"a"}, Frames: FrameSpec{Format: FormatPNG, Size: 4, Count: 1}}
	for _, tc := range []struct {
		name    string
		payload []byte
	}{
		{"no length", nil},
		{"cut short", framed(good)[:len(good)]},
		{"not a png", framed(bytes.Repeat([]byte{9}, 40))},
		{"another size", framed(encode(image.NewNRGBA(image.Rect(0, 0, 8, 8))))},
		{"sixteen bits", framed(encode(image.NewNRGBA64(image.Rect(0, 0, 4, 4))))},
		{"a length over the bound", append(binary.BigEndian.AppendUint32(nil, uint32(pngBound(16)+1)), good...)},
		{"a second frame", append(framed(good), framed(good)...)},
	} {
		if _, _, err := ReadTag(rawTagBody(t, req, tc.payload)); err == nil {
			t.Errorf("%s: read without an error", tc.name)
		}
	}
	if _, _, err := ReadTag(rawTagBody(t, req, framed(good))); err != nil {
		t.Errorf("a well-formed frame was refused: %v", err)
	}
}

func TestClientSendsTheWorkersTokenBesideAGatewaysKey(t *testing.T) {
	var auth, own string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		auth, own = r.Header.Get("Authorization"), BearerToken(r)
		_, _ = w.Write([]byte(`{}`))
	}))
	defer srv.Close()
	c := &Client{BaseURL: srv.URL, Token: "worker-token"}
	if _, err := c.Info(context.Background()); err != nil {
		t.Fatal(err)
	}
	if auth != "Bearer worker-token" || own != "worker-token" {
		t.Errorf("without a gateway: Authorization %q, token read %q", auth, own)
	}
	c.Gateway = "gateway-key"
	if _, err := c.Info(context.Background()); err != nil {
		t.Fatal(err)
	}
	if auth != "Bearer gateway-key" || own != "worker-token" {
		t.Errorf("behind a gateway: Authorization %q, token read %q", auth, own)
	}
}

func TestClientSendsAndRemovesAModelThroughTheFake(t *testing.T) {
	f, c := fakeServer(t)
	ctx := context.Background()
	body := "weights"
	sum := sha256.Sum256([]byte(body))
	setFree := func(n int64) {
		f.Mu.Lock()
		f.Info.FreeBytes = &n
		f.Mu.Unlock()
	}
	setFree(FreeMargin + 100)
	f.Mu.Lock()
	f.Info.ModelsWritable = true
	f.Catalog = []CatalogEntry{{Name: "wd", Files: []CatalogFile{
		{Filename: "model.onnx", Size: int64(len(body)), SHA256: hex.EncodeToString(sum[:])},
		{Filename: "tags.csv"},
	}}}
	f.Mu.Unlock()
	info, err := c.Info(ctx)
	if err != nil || info.FreeBytes == nil || *info.FreeBytes != FreeMargin+100 || !info.ModelsWritable {
		t.Fatalf("info = %+v, %v", info, err)
	}
	put := func(model, file string, size int64, data string) error {
		return c.PutModelFile(ctx, model, file, size, strings.NewReader(data))
	}
	for _, tc := range []struct {
		name        string
		model, file string
		size        int64
		data        string
		status      int
		code        string
	}{
		{"a model out of the catalog", "nope", "model.onnx", 7, body, http.StatusNotFound, CodeUnknownModel},
		{"a file out of the entry", "wd", "other.onnx", 7, body, http.StatusNotFound, CodeUnknownFile},
		{"a file the catalog has no hash for", "wd", "tags.csv", 7, body, http.StatusNotFound, CodeUnknownFile},
		{"a wrong length", "wd", "model.onnx", 6, body[:6], http.StatusBadRequest, CodeBadRequest},
		{"a wrong hash", "wd", "model.onnx", 7, "WEIGHTS", http.StatusUnprocessableEntity, CodeBadHash},
	} {
		var se *StatusError
		if err := put(tc.model, tc.file, tc.size, tc.data); !errors.As(err, &se) || se.Status != tc.status || se.Code != tc.code || IsTransport(err) {
			t.Errorf("%s: %v", tc.name, err)
		}
	}
	f.Mu.Lock()
	f.InUse = []string{"wd"}
	f.Mu.Unlock()
	var se *StatusError
	if err := put("wd", "model.onnx", 7, body); !errors.As(err, &se) || se.Status != http.StatusConflict {
		t.Errorf("a model in use: %v", err)
	}
	if err := c.DeleteModel(ctx, "wd"); !errors.As(err, &se) || se.Status != http.StatusConflict {
		t.Errorf("removing a model in use: %v", err)
	}
	f.Mu.Lock()
	f.InUse = nil
	f.Mu.Unlock()
	setFree(FreeMargin)
	if err := put("wd", "model.onnx", 7, body); !errors.As(err, &se) || se.Status != http.StatusInsufficientStorage || se.Code != CodeNoSpace {
		t.Errorf("too little space: %v", err)
	}
	setFree(FreeMargin + 100)
	if err := put("wd", "model.onnx", 7, body); err != nil || !slices.Equal(f.Puts, []string{"wd/model.onnx"}) {
		t.Fatalf("put: %v, kept %v", err, f.Puts)
	}
	if err := c.DeleteModel(ctx, "wd"); err != nil || !slices.Equal(f.Deletes, []string{"wd"}) || len(f.Models) != 0 {
		t.Fatalf("delete: %v, removed %v, left %v", err, f.Deletes, f.Models)
	}
	if err := c.DeleteModel(ctx, "wd"); !errors.As(err, &se) || se.Status != http.StatusNotFound {
		t.Errorf("removing a model twice: %v", err)
	}
}

func TestAModelFileReadsAsItsCatalogEntry(t *testing.T) {
	data := []byte(`{"version": 1, "description": "A tagger", "by": "someone", "files": [{"url": "https://x/m.onnx", "filename": "model.onnx", "size": 5, "sha256": "ab"}], "gated": true, "default_threshold": 0.35, "default_thresholds": {"character": 0.5}, "default_top_k": {"general": 40}}`)
	var m ModelFile
	if err := json.Unmarshal(data, &m); err != nil {
		t.Fatal(err)
	}
	got := m.Entry("wd")
	want := CatalogEntry{Name: "wd", Description: "A tagger", Files: []CatalogFile{{URL: "https://x/m.onnx", Filename: "model.onnx", Size: 5, SHA256: "ab"}},
		Gated: true, DefaultThreshold: 0.35, DefaultThresholds: map[string]float64{"character": 0.5}, DefaultTopK: map[string]int{"general": 40}}
	if !reflect.DeepEqual(got, want) {
		t.Errorf("Entry = %+v, want %+v", got, want)
	}
}

func TestACatalogEntryCarriesTheHashesOfItsRegistryFiles(t *testing.T) {
	e := CatalogEntry{Name: "wd", Registry: map[string]string{"model.json": "ab", "dispatch_default.json": "cd"}}
	data, err := json.Marshal(e)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(data), `"registry":{"dispatch_default.json":"cd","model.json":"ab"}`) {
		t.Errorf("entry = %s", data)
	}
	var back CatalogEntry
	if err := json.Unmarshal(data, &back); err != nil || !reflect.DeepEqual(back.Registry, e.Registry) {
		t.Errorf("read back = %+v, %v", back, err)
	}
	if data, _ := json.Marshal(CatalogEntry{Name: "folder"}); strings.Contains(string(data), "registry") {
		t.Errorf("an entry without registry files = %s", data)
	}
}

func TestClientSendsTheRegistryBundleThroughTheFake(t *testing.T) {
	f, c := fakeServer(t)
	ctx := context.Background()
	var se *StatusError
	if err := c.PutRegistry(ctx, []byte(`{}`)); !errors.As(err, &se) || se.Status != http.StatusNotFound {
		t.Errorf("a worker without the route: %v", err)
	}
	var got []byte
	f.Mu.Lock()
	f.Registry = func(b []byte) error {
		if string(b) == "bad" {
			return errors.New("the registry's signature does not match")
		}
		got = b
		f.Catalog = append(f.Catalog, CatalogEntry{Name: "new"})
		return nil
	}
	f.Mu.Unlock()
	if err := c.PutRegistry(ctx, []byte(`{"files":{}}`)); err != nil || string(got) != `{"files":{}}` {
		t.Fatalf("put: %v, got %q", err, got)
	}
	if cat, err := c.Catalog(ctx); err != nil || len(cat) != 1 || cat[0].Name != "new" {
		t.Errorf("catalog after the bundle = %+v, %v", cat, err)
	}
	if err := c.PutRegistry(ctx, []byte("bad")); !errors.As(err, &se) || se.Status != http.StatusUnprocessableEntity || se.Code != CodeBadManifest {
		t.Errorf("a refused bundle: %v", err)
	}
}

func TestAnUpscalersKindAndScaleAreLeftOutOfATaggers(t *testing.T) {
	data, err := json.Marshal([]any{Model{Name: "wd", Kind: KindTagger}, CatalogEntry{Name: "wd"}, ModelFile{Version: 1}})
	if err != nil {
		t.Fatal(err)
	}
	want := `[{"name":"wd","kind":"tagger","input":{"size":0,"fill":[0,0,0]},"labels":0,"ready":false},` +
		`{"name":"wd","description":"","files":null},` +
		`{"version":1,"description":"","by":"","files":null,"gated":false,"default_threshold":0}]`
	if string(data) != want {
		t.Errorf("a tagger's:\n got %s\nwant %s", data, want)
	}
	var m ModelFile
	if err := json.Unmarshal([]byte(`{"version": 1, "kind": "upscaler", "scale": 4, "description": "x4"}`), &m); err != nil {
		t.Fatal(err)
	}
	if e := m.Entry("up"); e.Kind != KindUpscaler || e.Scale != 4 {
		t.Errorf("entry = %+v", e)
	}
}

func TestAPluginsFileNamesTheModelsItDeclares(t *testing.T) {
	file := []byte(`{"format": 2, "asks": {"models": ["x4"]}, "adds": ["4x"], "models": [{"name": "x4", "kind": "upscaler", "scale": 4, "description": "x4", "by": "someone",
		"files": [{"url": "https://x/m.onnx", "filename": "model.onnx", "size": 5, "sha256": "ab"}], "gated": false}], "repo": "https://x/y"}`)
	got, err := PluginModels(file)
	if err != nil || len(got) != 1 || got[0].Name != "x4" {
		t.Fatalf("models = %+v, %v", got, err)
	}
	want := CatalogEntry{Name: "x4", Kind: KindUpscaler, Scale: 4, Description: "x4", Files: []CatalogFile{{URL: "https://x/m.onnx", Filename: "model.onnx", Size: 5, SHA256: "ab"}}}
	if e := got[0].ModelFile().Entry("x4"); !reflect.DeepEqual(e, want) {
		t.Errorf("entry = %+v, want %+v", e, want)
	}
	if m := got[0].ModelFile(); m.Version != 1 || m.By != "someone" {
		t.Errorf("its model.json = %+v", m)
	}
	written := `{"name":"x4","kind":"upscaler","scale":4,"description":"x4","by":"someone","files":[{"url":"https://x/m.onnx","filename":"model.onnx","size":5,"sha256":"ab"}],"gated":false}`
	if data, _ := json.Marshal(got[0]); string(data) != written {
		t.Errorf("written as %s", data)
	}
	if got, err := PluginModels([]byte(`{"format": 1, "asks": ["read"]}`)); err != nil || len(got) != 0 {
		t.Errorf("a plugin with none: %+v, %v", got, err)
	}
	if _, err := PluginModels([]byte("{")); err == nil {
		t.Error("a file that is not JSON was read")
	}
}

func upscalerFake(t *testing.T) (*Fake, *Client) {
	t.Helper()
	f, c := fakeServer(t)
	f.Mu.Lock()
	defer f.Mu.Unlock()
	f.Info.Tasks = append(f.Info.Tasks, TaskUpscale)
	f.Info.Loaded = []string{"up", "wd"}
	f.Models = append(f.Models, Model{Name: "up", Kind: KindUpscaler, Scale: 2, Ready: true})
	f.Catalog = []CatalogEntry{{Name: "wd"}, {Name: "up", Kind: KindUpscaler, Scale: 2}}
	return f, c
}

func TestOnlyACallThatAsksForKindsSeesAnUpscaler(t *testing.T) {
	_, c := upscalerFake(t)
	for path, want := range map[string]int{
		PathInfo: 0, PathModels: 0, PathCatalog: 0, PathModels + "?kinds=": 0, PathModels + "?kinds=embedder": 0,
		PathInfo + "?kinds=upscaler": 2, PathModels + "?kinds=embedder,upscaler": 1, PathCatalog + "?kinds=upscaler": 1,
	} {
		req, _ := http.NewRequest(http.MethodGet, c.BaseURL+path, nil)
		req.Header.Set("Authorization", "Bearer tok")
		resp, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		var body bytes.Buffer
		_, _ = body.ReadFrom(resp.Body)
		_ = resp.Body.Close()
		if got := strings.Count(body.String(), `"up"`) + strings.Count(body.String(), `"`+TaskUpscale+`"`); got != want {
			t.Errorf("%s names the upscaler %d times, want %d: %s", path, got, want, &body)
		}
	}
	ms, err := c.Models(context.Background())
	if err != nil || len(ms) != 2 || ms[1].Kind != KindUpscaler || ms[1].Scale != 2 {
		t.Errorf("the client's models = %+v, %v", ms, err)
	}
}

func pngOf(t *testing.T, img image.Image) []byte {
	t.Helper()
	var buf bytes.Buffer
	if err := png.Encode(&buf, img); err != nil {
		t.Fatal(err)
	}
	return buf.Bytes()
}

func opaque(w, h int) *image.RGBA {
	img := image.NewRGBA(image.Rect(0, 0, w, h))
	for i := range img.Pix {
		img.Pix[i] = byte(i * 7)
		if i%4 == 3 {
			img.Pix[i] = 255
		}
	}
	return img
}

func TestClientUpscalesThroughTheFake(t *testing.T) {
	f, c := upscalerFake(t)
	ctx := context.Background()
	src := opaque(5, 3)
	job, err := c.Upscale(ctx, UpscaleRequest{Model: "up", Priority: PriorityInteractive}, pngOf(t, src))
	if err != nil {
		t.Fatal(err)
	}
	if p, err := c.UpscaleProgress(ctx, job.ID); err != nil || p.Done != p.Total || p.Total == 0 {
		t.Errorf("progress = %+v, %v", p, err)
	}
	body, size, err := c.UpscaleResult(ctx, job.ID)
	if err != nil {
		t.Fatal(err)
	}
	out, err := png.Decode(body)
	_ = body.Close()
	if err != nil || out.Bounds().Dx() != 10 || out.Bounds().Dy() != 6 || out.At(9, 5) != src.At(4, 2) || size != int64(len(f.Upscales[0].PNG)) {
		t.Errorf("result %v of %d bytes, %v", out.Bounds(), size, err)
	}
	if got := f.Upscales[0].Request; got != (UpscaleRequest{Model: "up", Priority: PriorityInteractive}) {
		t.Errorf("the worker got %+v", got)
	}

	var se *StatusError
	gone := func(what string, err error) {
		t.Helper()
		if !errors.As(err, &se) || se.Status != http.StatusNotFound || se.Code != CodeJobGone {
			t.Errorf("%s: %v", what, err)
		}
	}
	if err := c.DeleteUpscale(ctx, job.ID); err != nil {
		t.Fatal(err)
	}
	_, err = c.UpscaleProgress(ctx, job.ID)
	gone("progress once deleted", err)
	_, _, err = c.UpscaleResult(ctx, job.ID)
	gone("result once deleted", err)
	gone("deleting twice", c.DeleteUpscale(ctx, job.ID))

	f.Mu.Lock()
	f.HoldUpscales = true
	f.Mu.Unlock()
	if job, err = c.Upscale(ctx, UpscaleRequest{Model: "up"}, pngOf(t, src)); err != nil {
		t.Fatal(err)
	}
	if _, _, err := c.UpscaleResult(ctx, job.ID); !errors.As(err, &se) || se.Status != http.StatusConflict || se.Code != CodeNotDone {
		t.Errorf("result of one still running: %v", err)
	}
}

func TestAnUpscaleCallIsRefusedBeforeItsFrameIsDecoded(t *testing.T) {
	_, c := upscalerFake(t)
	gray := image.NewGray(image.Rect(0, 0, 4, 4))
	for _, tc := range []struct {
		name   string
		model  string
		frame  []byte
		status int
		code   string
	}{
		{"a tagger", "wd", pngOf(t, opaque(4, 4)), http.StatusNotFound, CodeUnknownModel},
		{"a model the worker lacks", "nope", pngOf(t, opaque(4, 4)), http.StatusNotFound, CodeUnknownModel},
		{"no model", "", pngOf(t, opaque(4, 4)), http.StatusBadRequest, CodeBadRequest},
		{"no PNG", "up", []byte("frame"), http.StatusBadRequest, CodeBadRequest},
		{"no RGB", "up", pngOf(t, gray), http.StatusBadRequest, CodeBadRequest},
		{"a side over the limit", "up", pngOf(t, opaque(MaxUpscaleSide/2+1, 1)), http.StatusRequestEntityTooLarge, CodeTooLarge},
		{"too many bytes", "up", make([]byte, pngBound(maxUpscaleFrame)+1), http.StatusRequestEntityTooLarge, CodeTooLarge},
	} {
		var se *StatusError
		if _, err := c.Upscale(context.Background(), UpscaleRequest{Model: tc.model}, tc.frame); !errors.As(err, &se) || se.Status != tc.status || se.Code != tc.code {
			t.Errorf("%s: %v, want %d %s", tc.name, err, tc.status, tc.code)
		}
	}
	for _, tc := range []struct {
		w, h, scale int
		fits        bool
	}{
		{2048, 2048, 4, true}, {2049, 1, 4, false}, {1, 2049, 4, false}, {4096, 4096, 2, true}, {1, 4097, 2, false}, {0, 5, 4, false}, {5, 5, 0, false},
	} {
		if got := UpscaleFits(tc.w, tc.h, tc.scale); got != tc.fits {
			t.Errorf("UpscaleFits(%d, %d, %d) = %v", tc.w, tc.h, tc.scale, got)
		}
	}
}

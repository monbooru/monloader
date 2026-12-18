package worker

import (
	"bytes"
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strings"
)

// HTTP nil means http.DefaultClient.
type Client struct {
	BaseURL string
	Token   string
	// Gateway, when set, is the key of a gateway in front of the worker:
	// it goes as the bearer and Token moves to HeaderToken.
	Gateway string
	// Format is the frame format of a tag call; empty is FormatRGB8.
	Format string
	HTTP   *http.Client
}

// StatusError is a worker's answer other than 2xx: it was reached, so a
// retry elsewhere would not change it.
type StatusError struct {
	Status int
	Msg    string
	Code   string
}

func (e *StatusError) Error() string {
	if e.Msg != "" {
		return fmt.Sprintf("worker answered %d: %s", e.Status, e.Msg)
	}
	return fmt.Sprintf("worker answered %d", e.Status)
}

// IsTransport reports whether err left the worker's answer unknown: the
// call may go to another worker.
func IsTransport(err error) bool {
	var se *StatusError
	return err != nil && !errors.As(err, &se) && !errors.Is(err, context.Canceled) && !errors.Is(err, context.DeadlineExceeded)
}

// A worker that knows no other kind than the tagger reads no query.
const askKinds = "?" + QueryKinds + "=" + KindUpscaler

func (c *Client) Info(ctx context.Context) (Info, error) {
	var out Info
	_, err := c.getJSON(ctx, PathInfo+askKinds, "", &out)
	return out, err
}

func (c *Client) Models(ctx context.Context) ([]Model, error) {
	var out []Model
	_, err := c.getJSON(ctx, PathModels+askKinds, "", &out)
	return out, err
}

func (c *Client) Catalog(ctx context.Context) ([]CatalogEntry, error) {
	var out []CatalogEntry
	_, err := c.getJSON(ctx, PathCatalog+askKinds, "", &out)
	return out, err
}

// Labels returns changed false, and no labels, when etag still matches.
func (c *Client) Labels(ctx context.Context, model, etag string) (out Labels, changed bool, err error) {
	status, err := c.getJSON(ctx, PathLabels(url.PathEscape(model)), etag, &out)
	return out, status != http.StatusNotModified, err
}

// The frames are RGB8, and the models share their size.
func (c *Client) Tag(ctx context.Context, req TagRequest, frames [][]byte) (TagResponse, error) {
	var out TagResponse
	req.Frames = FrameSpec{Format: cmp.Or(c.Format, FormatRGB8), Size: req.Frames.Size, Count: len(frames)}
	var body bytes.Buffer
	ctype, err := WriteTag(&body, req, frames)
	if err != nil {
		return out, err
	}
	hreq, err := http.NewRequestWithContext(ctx, http.MethodPost, c.url(PathTag), &body)
	if err != nil {
		return out, err
	}
	hreq.Header.Set("Content-Type", ctype)
	if _, err := c.do(hreq, &out); err != nil {
		return out, err
	}
	if len(out.Results) != len(req.Models) {
		return out, fmt.Errorf("worker answered %d models, want %d", len(out.Results), len(req.Models))
	}
	for _, r := range out.Results {
		if len(r.Frames) != len(frames) {
			return out, fmt.Errorf("worker answered %d frames, want %d", len(r.Frames), len(frames))
		}
	}
	return out, nil
}

// PutModelFile sends one of the files the worker's catalog lists for
// model; the worker keeps it only when its size and sha256 match.
func (c *Client) PutModelFile(ctx context.Context, model, file string, size int64, body io.Reader) error {
	req, err := http.NewRequestWithContext(ctx, http.MethodPut, c.url(PathModelFile(url.PathEscape(model), url.PathEscape(file))), body)
	if err != nil {
		return err
	}
	req.ContentLength = size
	req.Header.Set("Content-Type", "application/octet-stream")
	_, err = c.do(req, nil)
	return err
}

// Upscale starts the upscale of frame, an 8-bit RGB PNG; the token that
// started it is the only one to read it.
func (c *Client) Upscale(ctx context.Context, req UpscaleRequest, frame []byte) (UpscaleJob, error) {
	var out UpscaleJob
	var body bytes.Buffer
	ctype, err := WriteUpscale(&body, req, frame)
	if err != nil {
		return out, err
	}
	hreq, err := http.NewRequestWithContext(ctx, http.MethodPost, c.url(PathUpscale), &body)
	if err != nil {
		return out, err
	}
	hreq.Header.Set("Content-Type", ctype)
	_, err = c.do(hreq, &out)
	return out, err
}

func (c *Client) UpscaleProgress(ctx context.Context, id string) (UpscaleProgress, error) {
	var out UpscaleProgress
	_, err := c.getJSON(ctx, PathUpscaleJob(url.PathEscape(id)), "", &out)
	return out, err
}

// UpscaleResult returns the PNG, which the caller closes, and its size.
func (c *Client) UpscaleResult(ctx context.Context, id string) (io.ReadCloser, int64, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, c.url(PathUpscaleResult(url.PathEscape(id))), nil)
	if err != nil {
		return nil, 0, err
	}
	resp, err := c.send(req)
	if err != nil {
		return nil, 0, err
	}
	return resp.Body, resp.ContentLength, nil
}

// DeleteUpscale stops a running upscale or frees a finished one's result.
func (c *Client) DeleteUpscale(ctx context.Context, id string) error {
	req, err := http.NewRequestWithContext(ctx, http.MethodDelete, c.url(PathUpscaleJob(url.PathEscape(id))), nil)
	if err != nil {
		return err
	}
	_, err = c.do(req, nil)
	return err
}

// PutRegistry sends bundle, the JSON of the registry's signed manifest and
// a model's registry files; a worker without the route answers 404.
func (c *Client) PutRegistry(ctx context.Context, bundle []byte) error {
	req, err := http.NewRequestWithContext(ctx, http.MethodPut, c.url(PathRegistry), bytes.NewReader(bundle))
	if err != nil {
		return err
	}
	req.Header.Set("Content-Type", "application/json")
	_, err = c.do(req, nil)
	return err
}

func (c *Client) DeleteModel(ctx context.Context, model string) error {
	req, err := http.NewRequestWithContext(ctx, http.MethodDelete, c.url(PathModel(url.PathEscape(model))), nil)
	if err != nil {
		return err
	}
	_, err = c.do(req, nil)
	return err
}

func (c *Client) url(path string) string { return strings.TrimRight(c.BaseURL, "/") + path }

func (c *Client) getJSON(ctx context.Context, path, etag string, out any) (int, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, c.url(path), nil)
	if err != nil {
		return 0, err
	}
	if etag != "" {
		req.Header.Set("If-None-Match", etag)
	}
	return c.do(req, out)
}

// send returns an answer that is 2xx or 304, its body open.
func (c *Client) send(req *http.Request) (*http.Response, error) {
	switch {
	case c.Gateway != "":
		req.Header.Set("Authorization", "Bearer "+c.Gateway)
		req.Header.Set(HeaderToken, c.Token)
	case c.Token != "":
		req.Header.Set("Authorization", "Bearer "+c.Token)
	}
	hc := c.HTTP
	if hc == nil {
		hc = http.DefaultClient
	}
	resp, err := hc.Do(req)
	if err != nil {
		return nil, err
	}
	if resp.StatusCode/100 != 2 && resp.StatusCode != http.StatusNotModified {
		defer func() { _ = resp.Body.Close() }()
		var e Error
		_ = json.NewDecoder(io.LimitReader(resp.Body, 64<<10)).Decode(&e)
		return nil, &StatusError{Status: resp.StatusCode, Msg: e.Error, Code: e.Code}
	}
	return resp, nil
}

func (c *Client) do(req *http.Request, out any) (int, error) {
	req.Header.Set("Accept", "application/json")
	resp, err := c.send(req)
	if err != nil {
		return 0, err
	}
	defer func() { _ = resp.Body.Close() }()
	if resp.StatusCode == http.StatusNotModified || out == nil {
		return resp.StatusCode, nil
	}
	if err := json.NewDecoder(resp.Body).Decode(out); err != nil {
		return resp.StatusCode, fmt.Errorf("decode %s: %w", req.URL.Path, err)
	}
	return resp.StatusCode, nil
}

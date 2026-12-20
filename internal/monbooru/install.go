package monbooru

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"

	"github.com/monbooru/monloader/internal/shared/contract"
	"github.com/monbooru/monloader/internal/shared/logx"
	"github.com/monbooru/monloader/internal/shared/manifest"
	"github.com/monbooru/monloader/internal/shared/worker"
)

// ErrNoInstall is a monbooru released before installs: its answer to
// GET /api/v1/install is 404.
var ErrNoInstall = errors.New("installing needs monbooru v1.26.0")

// ErrNoManifest is a monbooru released before the signed manifest: its
// answer to PUT /api/v1/install/manifest is 404.
var ErrNoManifest = errors.New("this monbooru takes no signed manifest")

var ErrNoStop = errors.New("this monbooru cannot disable a plugin from here")

const codeNotInstalled = "not_installed"

// InstallError is monbooru's refusal of an install call, as it sent it.
type InstallError struct {
	Status int
	Code   string
	Msg    string
}

func (e *InstallError) Error() string {
	if e.Msg == "" {
		return fmt.Sprintf("monbooru answered %d", e.Status)
	}
	return e.Msg
}

type InstallWorker struct {
	Name      string                  `json:"name"`
	State     string                  `json:"state"`
	Version   string                  `json:"version"`
	FreeBytes *int64                  `json:"free_bytes"`
	Writable  bool                    `json:"writable"`
	Catalog   []worker.CatalogEntry   `json:"catalog"`
	Models    []contract.InstallModel `json:"models"`
}

// InstallState is monbooru's GET /api/v1/install.
type InstallState struct {
	Allowed bool `json:"allowed"`
	// Signed is a monbooru that installs what the registry's signed
	// manifest lists, beyond its release's own lists.
	Signed        bool                            `json:"signed"`
	Version       string                          `json:"version"`
	Platform      string                          `json:"platform"`
	Themes        []contract.InstallTheme         `json:"themes"`
	Plugins       []contract.InstallPlugin        `json:"plugins"`
	ListedPlugins map[string]contract.PluginAsset `json:"listed_plugins"`
	Workers       []InstallWorker                 `json:"workers"`
}

func installError(resp *http.Response, body []byte) error {
	if resp.StatusCode/100 == 2 {
		return nil
	}
	var e contract.Error
	_ = json.Unmarshal(body, &e)
	return &InstallError{Status: resp.StatusCode, Code: e.Code, Msg: e.Error}
}

func (c *Client) installURL(parts ...string) string {
	u := c.base() + "/api/v1/install"
	for _, p := range parts {
		u += "/" + url.PathEscape(p)
	}
	return u
}

func (c *Client) Install(ctx context.Context) (InstallState, error) {
	var st InstallState
	resp, body, err := c.do(ctx, http.MethodGet, c.installURL(), "", nil, c.token())
	if err != nil {
		return st, err
	}
	if resp.StatusCode == http.StatusNotFound || resp.StatusCode == http.StatusMethodNotAllowed {
		return st, ErrNoInstall
	}
	if err := installError(resp, body); err != nil {
		return st, err
	}
	return st, json.Unmarshal(body, &st)
}

func (c *Client) installCall(ctx context.Context, method, contentType string, body io.Reader, size int64, parts ...string) ([]byte, error) {
	req, err := http.NewRequestWithContext(ctx, method, c.installURL(parts...), body)
	if err != nil {
		return nil, err
	}
	if size >= 0 {
		req.ContentLength = size
	}
	if contentType != "" {
		req.Header.Set("Content-Type", contentType)
	}
	req.Header.Set("Authorization", "Bearer "+c.token())
	resp, err := c.upload.Do(req)
	if err != nil && !errors.Is(ctx.Err(), context.Canceled) {
		// What is shown of a failed install has no address in it.
		logx.Warnf("monbooru: %v", err)
		return nil, errors.New("monbooru stopped answering")
	}
	if err != nil {
		return nil, err
	}
	defer func() { _ = resp.Body.Close() }()
	data, err := readCappedBody(resp.Body)
	if err != nil {
		return nil, err
	}
	return data, installError(resp, data)
}

// PutManifest passes the signed manifest and the registry files of the
// entry about to be installed.
func (c *Client) PutManifest(ctx context.Context, b manifest.Bundle) error {
	data, err := json.Marshal(b)
	if err != nil {
		return err
	}
	_, err = c.installCall(ctx, http.MethodPut, "application/json", bytes.NewReader(data), int64(len(data)), "manifest")
	var ie *InstallError
	if errors.As(err, &ie) && ie.Status == http.StatusNotFound {
		return ErrNoManifest
	}
	return err
}

func (c *Client) PutTheme(ctx context.Context, name string, tarball []byte) error {
	_, err := c.installCall(ctx, http.MethodPut, "application/x-tar", bytes.NewReader(tarball), int64(len(tarball)), "themes", name)
	return err
}

func (c *Client) RemoveTheme(ctx context.Context, name string) error {
	_, err := c.installCall(ctx, http.MethodPost, "", nil, 0, "themes", name, "remove")
	return err
}

func (c *Client) PutModelFile(ctx context.Context, workerName, model, file string, size int64, body io.Reader) error {
	_, err := c.installCall(ctx, http.MethodPut, "application/octet-stream", body, size, "workers", workerName, "models", model, "files", file)
	return err
}

// UpdateRegistry asks monbooru to send the worker the model's registry
// files from the signed bundle it kept, though the worker lists the model.
func (c *Client) UpdateRegistry(ctx context.Context, workerName, model string) error {
	_, err := c.installCall(ctx, http.MethodPost, "", nil, 0, "workers", workerName, "models", model, "registry")
	return err
}

// CheckModel asks monbooru to run model on a picture on the worker.
func (c *Client) CheckModel(ctx context.Context, workerName, model string) (ok bool, reason string, err error) {
	data, err := c.installCall(ctx, http.MethodPost, "", nil, 0, "workers", workerName, "models", model, "check")
	if err != nil {
		return false, "", err
	}
	var ans contract.InstallCheck
	if err := json.Unmarshal(data, &ans); err != nil {
		return false, "", err
	}
	return ans.OK, ans.Reason, nil
}

func (c *Client) RemoveModel(ctx context.Context, workerName, model string) error {
	_, err := c.installCall(ctx, http.MethodPost, "", nil, 0, "workers", workerName, "models", model, "remove")
	return err
}

func (c *Client) PutPlugin(ctx context.Context, name string, size int64, body io.Reader) error {
	_, err := c.installCall(ctx, http.MethodPut, "application/octet-stream", body, size, "plugins", name)
	return err
}

func (c *Client) RemovePlugin(ctx context.Context, name string) error {
	_, err := c.installCall(ctx, http.MethodPost, "", nil, 0, "plugins", name, "remove")
	return err
}

func (c *Client) StopPlugin(ctx context.Context, name string) error {
	_, err := c.installCall(ctx, http.MethodPost, "", nil, 0, "plugins", name, "stop")
	var ie *InstallError
	if errors.As(err, &ie) && (ie.Status == http.StatusMethodNotAllowed || ie.Status == http.StatusNotFound && ie.Code != codeNotInstalled) {
		return ErrNoStop
	}
	return err
}

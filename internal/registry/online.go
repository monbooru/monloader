package registry

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"path"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/monbooru/monloader/internal/shared/plugin"
	"github.com/monbooru/monloader/internal/shared/worker"
)

// Online checks what only the network shows, before the maintainer
// publishes: a model file's size and sha256 against what Hugging Face
// states (not for a gated model, whose files need a token), an app's link,
// a plugin's source, a Go plugin's commit and what a contract 2 one's
// plugin.toml asks and adds there.
func Online(ctx context.Context, cp Copy, client *http.Client) []Problem {
	var problems []Problem
	head := func(raw string, follow bool) (*http.Response, error) {
		ctx, cancel := context.WithTimeout(ctx, 30*time.Second)
		defer cancel()
		req, err := http.NewRequestWithContext(ctx, http.MethodHead, raw, nil)
		if err != nil {
			return nil, err
		}
		c := *client
		if !follow {
			c.CheckRedirect = func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }
		}
		resp, err := c.Do(req)
		if err != nil {
			return nil, err
		}
		resp.Body.Close()
		return resp, nil
	}
	modelFiles := func(file, what string, gated bool, files []worker.CatalogFile) {
		if gated {
			return
		}
		for _, f := range files {
			refuse := func(format string, args ...any) {
				problems = append(problems, Problem{Path: file, Line: 1, Code: CodeTaggerFiles, Msg: what + f.Filename + ": " + fmt.Sprintf(format, args...)})
			}
			resp, err := head(f.URL, false)
			if err != nil {
				refuse("%v", err)
				continue
			}
			size, _ := strconv.ParseInt(resp.Header.Get("X-Linked-Size"), 10, 64)
			sum := strings.Trim(resp.Header.Get("X-Linked-Etag"), `"`)
			// A file kept in git, not in large-file storage, carries its git
			// id there instead: it is small, so it is hashed whole.
			if !hex64.MatchString(sum) {
				if size, sum, err = download(ctx, client, f.URL); err != nil {
					refuse("%v", err)
					continue
				}
			}
			if size != f.Size || sum != f.SHA256 {
				refuse("Hugging Face states %d bytes and sha256 %s, the file says %d and %s", size, sum, f.Size, f.SHA256)
			}
		}
	}
	for name, t := range cp.Taggers {
		modelFiles(KindTaggers+"/"+name+"/model.json", "", t.Gated, t.Files)
	}
	for name, p := range cp.Plugins {
		for _, m := range p.Models {
			modelFiles(KindPlugins+"/"+name+".json", m.Name+"/", m.Gated, m.Files)
		}
	}
	for name, a := range cp.Apps {
		resp, err := head(a.Source, true)
		if err != nil || resp.StatusCode >= 400 {
			msg := fmt.Sprint(err)
			if err == nil {
				msg = resp.Status
			}
			problems = append(problems, Problem{Path: KindApps + "/" + name + ".json", Line: 1, Code: CodeAppField, Msg: "source " + a.Source + ": " + msg})
		}
	}
	for name, p := range cp.Plugins {
		resp, err := head(p.Source, true)
		if err != nil || resp.StatusCode >= 400 {
			msg := fmt.Sprint(err)
			if err == nil {
				msg = resp.Status
			}
			problems = append(problems, Problem{Path: KindPlugins + "/" + name + ".json", Line: 1, Code: CodePluginSource, Msg: "source " + p.Source + ": " + msg})
		}
		if p.Language != "go" {
			continue
		}
		if err := onDefaultBranch(ctx, client, p); err != nil {
			problems = append(problems, Problem{Path: KindPlugins + "/" + name + ".json", Line: 1, Code: CodePluginCommit, Msg: "commit " + p.Commit + " of " + p.Repo + ": " + err.Error()})
			continue
		}
		if p.Format == PluginFormat {
			if code, msg := checkManifest(ctx, client, p); code != "" {
				problems = append(problems, Problem{Path: KindPlugins + "/" + name + ".json", Line: 1, Code: code, Msg: msg})
			}
		}
	}
	return problems
}

const apiHost = "https://api.github.com"

// onDefaultBranch refuses a commit the repository's default branch does not
// hold: GitHub serves a fork's commits under the address of the original.
func onDefaultBranch(ctx context.Context, client *http.Client, p Plugin) error {
	repo, err := url.Parse(p.Repo)
	if err != nil {
		return err
	}
	var body bytes.Buffer
	// The second page leaves out the files, which the first one lists.
	if _, err := get(ctx, client, apiHost+"/repos"+strings.TrimSuffix(repo.Path, "/")+"/compare/HEAD..."+p.Commit+"?per_page=1&page=2", maxJSON, &body); err != nil {
		return err
	}
	var got struct {
		Status string `json:"status"`
	}
	if err := json.Unmarshal(body.Bytes(), &got); err != nil {
		return err
	}
	if got.Status != "behind" && got.Status != "identical" {
		return errors.New("not on its default branch")
	}
	return nil
}

const rawHost = "https://raw.githubusercontent.com"

// checkManifest compares a contract 2 plugin's file with its plugin.toml at
// the pinned commit: the operator approves the manifest's.
func checkManifest(ctx context.Context, client *http.Client, p Plugin) (code, msg string) {
	repo, err := url.Parse(p.Repo)
	if err != nil {
		return CodePluginSource, err.Error()
	}
	at := path.Join(p.Path, "plugin.toml")
	var body bytes.Buffer
	n, err := get(ctx, client, rawHost+path.Join("/", repo.Path, p.Commit, at), maxJSON, &body)
	switch {
	case err != nil:
		return CodePluginSource, at + ": " + err.Error()
	case n > maxJSON:
		return CodePluginSource, fmt.Sprintf("%s: over %d KiB", at, maxJSON>>10)
	}
	m, r := plugin.Parse(body.Bytes())
	if err := r.Err(); err != nil {
		return CodePluginSource, at + " is refused: " + err.Error()
	}
	asks, labels := m.Asks(), m.Labels()
	switch {
	case m.Contract != p.Contract:
		return CodePluginVersion, fmt.Sprintf("contract: %s says %d, the file %d", at, m.Contract, p.Contract)
	case !asks.Equal(sortedAsks(p.Needs)):
		return CodePluginAsks, fmt.Sprintf("asks: %s says %s, the file %s", at, asksText(asks), asksText(sortedAsks(p.Needs)))
	case !slices.Equal(labels, p.Labels):
		return CodePluginAdds, fmt.Sprintf("adds: %s says %q, the file %q", at, labels, p.Labels)
	}
	return "", ""
}

const maxHashed = 64 << 20

func download(ctx context.Context, client *http.Client, raw string) (int64, string, error) {
	h := sha256.New()
	n, err := get(ctx, client, raw, maxHashed, h)
	if err != nil {
		return 0, "", err
	}
	if n > maxHashed {
		return 0, "", fmt.Errorf("over %d MiB with no sha256 stated", maxHashed>>20)
	}
	return n, hex.EncodeToString(h.Sum(nil)), nil
}

// get copies the body of raw and says its size, limit+1 for a larger one.
func get(ctx context.Context, client *http.Client, raw string, limit int64, to io.Writer) (int64, error) {
	ctx, cancel := context.WithTimeout(ctx, 2*time.Minute)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, raw, nil)
	if err != nil {
		return 0, err
	}
	resp, err := client.Do(req)
	if err != nil {
		return 0, err
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return 0, fmt.Errorf("answers %s", resp.Status)
	}
	return io.Copy(to, io.LimitReader(resp.Body, limit+1))
}

// Annotation is a problem in GitHub's workflow command form; the text
// escapes what would end the command, since a contributor wrote some of it.
func Annotation(p Problem) string {
	data := strings.NewReplacer("%", "%25", "\r", "%0D", "\n", "%0A").Replace(p.Msg)
	prop := strings.NewReplacer("%", "%25", "\r", "%0D", "\n", "%0A", ":", "%3A", ",", "%2C").Replace(p.Path)
	return fmt.Sprintf("::error file=%s,line=%d::%s", prop, max(p.Line, 1), data)
}

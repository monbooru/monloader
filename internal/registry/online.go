package registry

import (
	"context"
	"fmt"
	"net/http"
	"strconv"
	"strings"
	"time"
)

// Online checks what only the network shows, before the maintainer
// publishes: a tagger file's size and sha256 against what Hugging Face
// states (not for a gated model, whose files need a token), an app's link,
// a Go plugin's commit.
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
	for name, t := range cp.Taggers {
		if t.Gated {
			continue
		}
		for _, f := range t.Files {
			p := Problem{Path: KindTaggers + "/" + name + "/model.json", Line: 1, Code: CodeTaggerFiles}
			resp, err := head(f.URL, false)
			if err != nil {
				p.Msg = fmt.Sprintf("%s: %v", f.Filename, err)
				problems = append(problems, p)
				continue
			}
			size, _ := strconv.ParseInt(resp.Header.Get("X-Linked-Size"), 10, 64)
			sum := strings.Trim(resp.Header.Get("X-Linked-Etag"), `"`)
			if size == 0 && sum == "" {
				size = resp.ContentLength
				sum = strings.Trim(resp.Header.Get("ETag"), `"`)
			}
			if size != f.Size || sum != f.SHA256 {
				p.Msg = fmt.Sprintf("%s: Hugging Face states %d bytes and sha256 %s, the file says %d and %s", f.Filename, size, sum, f.Size, f.SHA256)
				problems = append(problems, p)
			}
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
		if p.Language != "go" {
			continue
		}
		resp, err := head(strings.TrimSuffix(p.Repo, "/")+"/commit/"+p.Commit, true)
		if err != nil || resp.StatusCode != http.StatusOK {
			msg := fmt.Sprint(err)
			if err == nil {
				msg = resp.Status
			}
			problems = append(problems, Problem{Path: KindPlugins + "/" + name + ".json", Line: 1, Code: CodePluginCommit, Msg: "commit " + p.Commit + " of " + p.Repo + ": " + msg})
		}
	}
	return problems
}

// Annotation is a problem in GitHub's workflow command form; the text
// escapes what would end the command, since a contributor wrote some of it.
func Annotation(p Problem) string {
	data := strings.NewReplacer("%", "%25", "\r", "%0D", "\n", "%0A").Replace(p.Msg)
	prop := strings.NewReplacer("%", "%25", "\r", "%0D", "\n", "%0A", ":", "%3A", ",", "%2C").Replace(p.Path)
	return fmt.Sprintf("::error file=%s,line=%d::%s", prop, max(p.Line, 1), data)
}

package web

import (
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestAProfileThatCannotBeReadIsNamedAndNeverWrittenOver(t *testing.T) {
	srv, ts := serveWeb(t, "")
	setSiteRules(t, srv, "twitter", map[string]string{"old": "rule"})
	path := filepath.Join(filepath.Dir(srv.groupsPath()), "profiles", "twitter.json")
	good, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	broken := strings.Replace(string(good), "{", "{,", 1)
	if err := os.WriteFile(path, []byte(broken), 0o644); err != nil {
		t.Fatal(err)
	}
	p := srv.profileForRules("twitter")
	p.TagRules = map[string]string{"new": "rule"}
	if err := srv.mapper.SaveUserProfile("twitter", p); err == nil {
		t.Error("a profile broken since it was loaded is written over")
	}
	setSiteRules(t, srv, "danbooru", map[string]string{"any": "save"})

	const says = "The profile file twitter.json could not be read: "
	for _, page := range []string{"/rules", "/sites"} {
		if _, body := get(t, ts, page); !strings.Contains(body, says) {
			t.Errorf("%s does not name the file", page)
		}
	}
	form := rulesForm([4]string{"rename", "new", "rule", "twitter"})
	if body := readBody(t, postForm(t, ts, srv, "/rules", form)); !strings.Contains(body, "nothing was saved") {
		t.Error("a save over a profile that cannot be read is not refused")
	}
	postClosed(t, ts, srv, "/sites/twitter/reset", url.Values{})
	if got, _ := os.ReadFile(path); string(got) != broken {
		t.Errorf("the file was written over: %s", got)
	}

	if err := os.WriteFile(path, good, 0o644); err != nil {
		t.Fatal(err)
	}
	if _, body := get(t, ts, "/rules"); strings.Contains(body, says) || srv.mapper.SiteTagRules("twitter")["old"] != "rule" {
		t.Error("a fixed file is not read again")
	}
}

package web

import (
	"archive/tar"
	"bytes"
	"compress/gzip"
	"encoding/json"
	"fmt"
	"html"
	"io/fs"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"testing/fstest"
	"time"

	"github.com/monbooru/monloader/internal/config"
	"github.com/monbooru/monloader/internal/mapping"
	"github.com/monbooru/monloader/internal/mapping/mappingtest"
	"github.com/monbooru/monloader/internal/registry"
)

const regIndex = `{"format": 1, "stats": "", "defaults": {"rules": ["names"]}, "picks": {"rules": ["names"], "taggers": [], "themes": [], "plugins": [], "apps": []}, "withdrawn": [WITHDRAWN], "notice": "NOTICE"}`

func regSet(rename string) []byte {
	return []byte(`{"format": 1, "description": "Names as danbooru spells them", "by": "someone", "base": "", "rules": [{"tag": "blonde", "rename": "` + rename + `"}, {"tag": "gone", "drop": true}, {"skip": "gore"}]}`)
}

func regSite(t *testing.T, name, example string) []byte {
	t.Helper()
	own := mappingtest.Profiles[mapping.Profile](t)
	p := own["safebooru"]
	p.TagRules = nil
	if example != "" {
		p.Example = example
	}
	return registry.WrittenSite(registry.SiteFromProfile(p, name+" profile"))
}

func registryTree(t *testing.T, withdrawn, notice string) fstest.MapFS {
	return fstest.MapFS{
		"registry.json":        {Data: []byte(strings.NewReplacer("WITHDRAWN", withdrawn, "NOTICE", notice).Replace(regIndex))},
		"rules/names.json":     {Data: regSet("blonde_hair")},
		"rules/old.json":       {Data: regSet("x")},
		"sites/safebooru.json": {Data: regSite(t, "safebooru", "https://safebooru.org/index.php?page=post&s=view&id=7")},
		"sites/onlyhere.json":  {Data: regSite(t, "onlyhere", "")},
		"apps/sender.json":     {Data: []byte(`{"format": 1, "title": "Sender", "description": "Share a page", "by": "someone", "platform": "Android", "for": ["monloader"], "source": "https://github.com/x/y"}`)},
	}
}

func registryServer(t *testing.T, tree fstest.MapFS) (*Server, *httptest.Server) {
	t.Helper()
	srv, ts := serveWeb(t, "")
	mustUpdate(t, srv, func(c *config.Config) { c.Registry.CheckOnOpen = false })
	seedRegistry(t, srv, tree)
	return srv, ts
}

func seedRegistry(t *testing.T, srv *Server, tree fs.FS) {
	t.Helper()
	dir := filepath.Join(srv.stateDir, "registry")
	err := os.MkdirAll(dir, 0o755)
	if err == nil {
		err = os.WriteFile(filepath.Join(dir, "registry.tar.gz"), archiveOf(t, tree), 0o644)
	}
	if err != nil {
		t.Fatal(err)
	}
	srv.reg.Reread()
}

func archiveOf(t *testing.T, tree fs.FS) []byte {
	t.Helper()
	var buf bytes.Buffer
	zw := gzip.NewWriter(&buf)
	tw := tar.NewWriter(zw)
	err := fs.WalkDir(tree, ".", func(p string, d fs.DirEntry, err error) error {
		if err != nil || d.IsDir() {
			return err
		}
		data, err := fs.ReadFile(tree, p)
		if err != nil {
			return err
		}
		if err := tw.WriteHeader(&tar.Header{Name: "registry-main/" + p, Mode: 0o644, Size: int64(len(data)), Typeflag: tar.TypeReg}); err != nil {
			return err
		}
		_, err = tw.Write(data)
		return err
	})
	if err == nil {
		err = tw.Close()
	}
	if err == nil {
		err = zw.Close()
	}
	if err != nil {
		t.Fatal(err)
	}
	return buf.Bytes()
}

func TestTheRegistryTabListsRowsWithTheirState(t *testing.T) {
	tree := registryTree(t, `{"kind": "rules", "name": "old", "reason": "a mistake", "since": "2026-12-01"}`, "Moving soon")
	tree["apps/broken.json"] = &fstest.MapFile{Data: []byte("{")}
	_, ts := registryServer(t, tree)
	_, body := get(t, ts, "/registry?view=rules")
	for _, want := range []string{"Moving soon", `id="reg-names"`, `class="reg-pick"`, "/rules/sets/names/add", "checked ", "1 entry skipped"} {
		if !strings.Contains(body, want) {
			t.Errorf("rules view lacks %q", want)
		}
	}
	if strings.Contains(body, `id="reg-old"`) {
		t.Error("a withdrawn set is offered")
	}
	_, body = get(t, ts, "/registry?view=apps")
	for _, want := range []string{`id="reg-sender"`, "Android", "https://github.com/x/y"} {
		if !strings.Contains(body, want) {
			t.Errorf("apps view lacks %q", want)
		}
	}
	_, body = get(t, ts, "/registry?view=sites")
	if !strings.Contains(body, "/sites?site=onlyhere&amp;update=1") || !strings.Contains(body, "/sites?site=safebooru&amp;update=1") {
		t.Error("sites view: a new site and a changed one show what they bring")
	}
}

func TestASetWithdrawnWithItsFileGoneReadsWithdrawn(t *testing.T) {
	tree := registryTree(t, "", "")
	srv, ts := registryServer(t, tree)
	postClosed(t, ts, srv, "/rules/sets/names/add", url.Values{"from": {"registry"}})
	delete(tree, "rules/names.json")
	tree["registry.json"] = &fstest.MapFile{Data: []byte(strings.NewReplacer("WITHDRAWN", `{"kind": "rules", "name": "names", "reason": "replaced by starter", "since": "2026-12-01"}`, "NOTICE", "").Replace(regIndex))}
	seedRegistry(t, srv, tree)
	_, body := get(t, ts, "/registry?view=rules")
	if row := cellOf(body, "names"); told(row) != "withdrawn" || !strings.Contains(row, ">replaced by starter</span>") || strings.Contains(row, "not in the registry") {
		t.Errorf("a set withdrawn with its file gone: %s", row)
	}
}

func TestASetIsAddedEditedUpdatedWithdrawnAndOutlivesTheCopy(t *testing.T) {
	tree := registryTree(t, "", "")
	srv, ts := registryServer(t, tree)
	if resp := postClosed(t, ts, srv, "/rules/sets/names/add", url.Values{"from": {"registry"}}); resp.StatusCode != http.StatusSeeOther {
		t.Fatalf("add: %d", resp.StatusCode)
	}
	if got := srv.mapper.FindRules("blonde", "danbooru").Sent; got != "blonde_hair" {
		t.Fatalf("after add, blonde is sent as %q", got)
	}
	postClosed(t, ts, srv, "/rules/sets/names/edit", url.Values{"kind": {"rename"}, "key": {"blonde"}, "do": {"rename"}, "rename": {"yellow_hair"}})
	if got := srv.mapper.FindRules("blonde", "danbooru").Sent; got != "yellow_hair" {
		t.Fatalf("after the edit, blonde is sent as %q", got)
	}
	tree["rules/names.json"] = &fstest.MapFile{Data: []byte(`{"format": 1, "description": "d", "by": "someone", "base": "", "rules": [{"tag": "blonde", "rename": "golden_hair"}, {"skip": "gore"}]}`)}
	seedRegistry(t, srv, tree)
	_, body := get(t, ts, "/rules")
	if !strings.Contains(body, "/rules/sets/names/update") {
		t.Fatal("Rules offers no update once the copy changed")
	}
	resp := postForm(t, ts, srv, "/rules/sets/names/update", url.Values{})
	loc, _ := url.QueryUnescape(resp.Header.Get("Location"))
	resp.Body.Close()
	if !strings.Contains(loc, "Kept your edit on blonde") || srv.mapper.FindRules("blonde", "danbooru").Sent != "yellow_hair" {
		t.Errorf("update: %s, blonde sent as %q", loc, srv.mapper.FindRules("blonde", "danbooru").Sent)
	}
	tree["registry.json"] = &fstest.MapFile{Data: []byte(strings.NewReplacer("WITHDRAWN", `{"kind": "rules", "name": "names", "reason": "replaced", "since": "2026-12-01"}`, "NOTICE", "").Replace(regIndex))}
	seedRegistry(t, srv, tree)
	srv.registryArrived(srv.reg.View().Copy)
	if srv.Conf.Current().RuleSets[0].On {
		t.Error("a withdrawn set stays on")
	}
	_, body = get(t, ts, "/queue")
	if !strings.Contains(body, "Set names was withdrawn: replaced. Its skip rule no longer applies.") {
		t.Error("the queue carries no withdrawal line")
	}
	postClosed(t, ts, srv, "/rules/sets/names/dismiss", url.Values{})
	postClosed(t, ts, srv, "/rules/sets/names/on", url.Values{})
	if rs := srv.Conf.Current().RuleSets[0]; !rs.On || !rs.Kept || !rs.Seen {
		t.Errorf("set = %+v", rs)
	}
	delete(tree, "rules/names.json")
	tree["registry.json"] = &fstest.MapFile{Data: []byte(strings.NewReplacer("WITHDRAWN", "", "NOTICE", "").Replace(regIndex))}
	seedRegistry(t, srv, tree)
	_, body = get(t, ts, "/rules")
	if !strings.Contains(body, "not in the registry") || srv.mapper.FindRules("blonde", "danbooru").Sent != "yellow_hair" {
		t.Error("a set the copy no longer lists reads not in the registry and keeps working")
	}
	postClosed(t, ts, srv, "/rules/sets/names/remove", url.Values{})
	if len(srv.Conf.Current().RuleSets) != 0 || srv.mapper.FindRules("blonde", "danbooru").Sent != "blonde" {
		t.Error("remove leaves the set")
	}
}

func TestTheSyncButtonTakesWhatTheCopyChanges(t *testing.T) {
	tree := registryTree(t, "", "")
	own := mappingtest.Profiles[mapping.Profile](t)
	for name, p := range own {
		switch name {
		case "safebooru", "weasyl":
			continue
		case "danbooru":
			p.MD5Search = ""
		case "konachan":
			tree["sites/konachan.json"] = &fstest.MapFile{Data: []byte("{")}
			continue
		}
		tree["sites/"+name+".json"] = &fstest.MapFile{Data: registry.WrittenSite(registry.SiteFromProfile(p, name))}
	}
	srv, ts := registryServer(t, tree)
	p := own["gelbooru"]
	p.Auth = mapping.AuthCookies
	if err := srv.mapper.SaveUserProfile("gelbooru", p); err != nil {
		t.Fatal(err)
	}
	_, body := get(t, ts, "/registry?view=sites")
	for _, want := range []string{"62 site profiles, synced ", "The registry has 1 new, 1 changed and 1 gone since.", "Sync 3 profiles</button>"} {
		if !strings.Contains(body, want) {
			t.Errorf("the sites view lacks %q", want)
		}
	}
	for name, want := range map[string][]string{
		"onlyhere":  {">new<", "/sites?site=onlyhere&amp;update=1"},
		"safebooru": {">changed<", "/sites?site=safebooru&amp;update=1"},
		"weasyl":    {">gone<"},
		"danbooru":  {">kept<", "it is in the lookup order", "/sites?site=danbooru&amp;update=1"},
		"konachan":  {">kept<", "cannot be read"},
		"gelbooru":  {">edited<", "/sites?site=gelbooru&amp;update=1"},
	} {
		row := cellOf(body, name)
		for _, w := range want {
			if !strings.Contains(row, w) {
				t.Errorf("%s lacks %q: %s", name, w, row)
			}
		}
	}
	if row := cellOf(body, "yandere"); told(row) != "" || strings.Contains(row, "update=1") {
		t.Errorf("a profile as the registry's says something: %s", row)
	}
	if top := regexp.MustCompile(`<tr id="reg-([^"]+)"`).FindAllStringSubmatch(body, 3); len(top) < 3 || top[0][1] != "onlyhere" || top[1][1] != "safebooru" || top[2][1] != "weasyl" {
		t.Errorf("the first rows are %v", top)
	}
	if _, body := get(t, ts, "/sites/safebooru/update"); !strings.Contains(body, "id=7") || !strings.Contains(body, "Sync on the Registry page updates it") {
		t.Errorf("Show lacks the changed field: %s", truncate(body))
	}

	resp := postForm(t, ts, srv, "/registry/sites/sync", url.Values{"view": {"sites"}})
	loc, _ := url.QueryUnescape(resp.Header.Get("Location"))
	resp.Body.Close()
	if !strings.Contains(loc, "view=sites") || !strings.Contains(loc, "Synced 3 site profiles.") {
		t.Errorf("the sync goes to %s", loc)
	}
	_, body = get(t, ts, "/registry?view=sites")
	if strings.Contains(body, "since.") || strings.Contains(body, "/registry/sites/sync") {
		t.Error("the button stays once all is taken")
	}
	if p, _ := srv.mapper.Lookup("safebooru"); !strings.HasSuffix(p.Example, "id=7") {
		t.Errorf("safebooru's example = %q", p.Example)
	}
	if _, held := srv.mapper.Lookup("weasyl"); held {
		t.Error("weasyl stays")
	}
	if got := srv.mapper.EditedFields("gelbooru"); !slices.Equal(got, []string{"auth"}) {
		t.Errorf("gelbooru's edits = %v", got)
	}
}

func TestARegistryChangeToASiteReachesGalleryDL(t *testing.T) {
	tree := registryTree(t, "", "")
	var site map[string]any
	if err := json.Unmarshal(tree["sites/onlyhere.json"].Data, &site); err != nil {
		t.Fatal(err)
	}
	site["needs_tags"] = true
	tree["sites/onlyhere.json"].Data, _ = json.Marshal(site)
	srv, ts := registryServer(t, tree)
	asksTags := func() bool {
		data, err := os.ReadFile(srv.Conf.Current().GalleryDL.ConfigPath)
		if err != nil {
			t.Fatal(err)
		}
		return strings.Contains(string(data), "onlyhere")
	}
	postClosed(t, ts, srv, "/registry/sites/sync", url.Values{})
	if !asksTags() {
		t.Error("an added site's options are not in gallery-dl's config")
	}
	p, _ := srv.mapper.Lookup("onlyhere")
	p.NeedsTags = false
	if err := srv.mapper.SaveUserProfile("onlyhere", p); err != nil {
		t.Fatal(err)
	}
	srv.refreshSiteLists()
	postClosed(t, ts, srv, "/sites/onlyhere/use/needs_tags", url.Values{})
	if !asksTags() {
		t.Error("taking the registry's value leaves gallery-dl on the old one")
	}
	tree["registry.json"] = &fstest.MapFile{Data: []byte(strings.NewReplacer("WITHDRAWN", `{"kind": "sites", "name": "onlyhere", "reason": "gone", "since": "2026-12-01"}`, "NOTICE", "").Replace(regIndex))}
	seedRegistry(t, srv, tree)
	srv.registryArrived(srv.reg.View().Copy)
	if asksTags() {
		t.Error("a withdrawn site's options stay in gallery-dl's config")
	}
}

func TestSharingBuildsACheckedFileAndAShortAddressOrTheClipboard(t *testing.T) {
	srv, ts := registryServer(t, registryTree(t, "", ""))
	resp := postForm(t, ts, srv, "/sites/danbooru/share", url.Values{"share_description": {"Danbooru"}})
	body := readBody(t, resp)
	p, _ := srv.mapper.Lookup("danbooru")
	p.TagRules = nil
	want := string(registry.WrittenSite(registry.SiteFromProfile(p, "Danbooru")))
	if !strings.Contains(body, "Ready to share") || !strings.Contains(body, html.EscapeString(want)) {
		t.Errorf("site share: %s", truncate(body))
	}
	if !strings.Contains(body, "/new/main/sites?filename=danbooru.json&amp;value=") || strings.Contains(body, "data-clip") {
		t.Error("a short site file is filled into GitHub's new-file page")
	}
	if srv.Conf.Current().Registry.Credit != "" {
		t.Error("a site's share keeps a credit")
	}
	if u, clip := srv.shareURL("sites", "x", []byte(strings.Repeat("a", maxPrefill)), false); !clip || strings.Contains(u, "value=") {
		t.Errorf("a long file: %s %v", u, clip)
	}
	mustUpdate(t, srv, func(c *config.Config) { c.Tags.Rules = map[string]string{"blonde": "blonde_hair"} })
	_, page := get(t, ts, "/rules/share")
	resp = postForm(t, ts, srv, "/rules/share", url.Values{"name": {"mine"}, "description": {"My names"}, "by": {"me"}, "rule": {shareBoxes(t, page)["blonde to blonde_hair"]}})
	body = readBody(t, resp)
	if !strings.Contains(body, "Ready to share") || !strings.Contains(body, "data-clip") || !strings.Contains(body, "/new/main/rules?filename=mine.json") {
		t.Errorf("rules share: %s", truncate(body))
	}
	if srv.Conf.Current().Registry.Credit != "me" {
		t.Error("the credit is not kept")
	}
}

func TestTheRegistryIsAskedOnlyWhenTheTabOpens(t *testing.T) {
	var hits atomic.Int32
	gh := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		hits.Add(1)
		w.WriteHeader(http.StatusNotModified)
	}))
	t.Cleanup(gh.Close)
	srv, ts := serveWeb(t, "")
	mustUpdate(t, srv, func(c *config.Config) { c.Registry.ArchiveURL = gh.URL })
	for _, path := range []string{"/", "/queue", "/rules", "/sites", "/settings"} {
		get(t, ts, path)
	}
	postClosed(t, ts, srv, "/", url.Values{"url": {"https://danbooru.donmai.us/posts/1"}})
	time.Sleep(100 * time.Millisecond)
	if n := hits.Load(); n != 0 {
		t.Fatalf("%d requests before the tab opened", n)
	}
	get(t, ts, "/registry")
	for i := 0; i < 50 && hits.Load() == 0; i++ {
		time.Sleep(20 * time.Millisecond)
	}
	get(t, ts, "/registry")
	if n := hits.Load(); n != 1 {
		t.Errorf("%d requests: the tab asks once, then not for ten minutes", n)
	}
}

func TestSharingASiteTheRegistryHasAsItIsOffersNothing(t *testing.T) {
	own := mappingtest.Profiles[mapping.Profile](t)
	p := own["danbooru"]
	p.TagRules = nil
	tree := registryTree(t, "", "")
	tree["sites/danbooru.json"] = &fstest.MapFile{Data: registry.WrittenSite(registry.SiteFromProfile(p, "Danbooru"))}
	srv, ts := registryServer(t, tree)
	for _, desc := range []string{"", "Danbooru"} {
		body := readBody(t, postForm(t, ts, srv, "/sites/danbooru/share", url.Values{"share_description": {desc}}))
		if !strings.Contains(body, "Same as the registry's: nothing to share.") || strings.Contains(body, "share-propose") {
			t.Errorf("description %q: %s", desc, truncate(body))
		}
	}
	body := readBody(t, postForm(t, ts, srv, "/sites/danbooru/share", url.Values{"share_description": {"Another line"}}))
	if !strings.Contains(body, "Ready to share") || !strings.Contains(body, "/edit/main/sites/danbooru.json") {
		t.Errorf("a new description is not offered: %s", truncate(body))
	}
}

func TestTheTabSaysNotFetchedYetBeforeAFetch(t *testing.T) {
	srv, ts := serveWeb(t, "")
	mustUpdate(t, srv, func(c *config.Config) { c.Registry.CheckOnOpen = false })
	for _, view := range []string{"rules", "sites", "themes", "apps"} {
		_, body := get(t, ts, "/registry?view="+view)
		if !strings.Contains(body, "not fetched yet") || !strings.Contains(body, "Nothing here yet.") || strings.Contains(body, `class="reg-row`) {
			t.Errorf("%s view does not say it was not fetched yet", view)
		}
	}
}

func TestANewConfigIsOfferedTheDefaultSetsOnceFetched(t *testing.T) {
	srv, ts := serveWeb(t, "")
	mustUpdate(t, srv, func(c *config.Config) { c.Registry.CheckOnOpen = false })
	if len(srv.Conf.Current().RuleSets) != 0 {
		t.Fatalf("a new config has sets: %+v", srv.Conf.Current().RuleSets)
	}
	if _, body := get(t, ts, "/rules"); strings.Contains(body, "set-offer") {
		t.Error("a default set is offered before the registry was fetched")
	}
	seedRegistry(t, srv, registryTree(t, "", ""))
	if _, body := get(t, ts, "/rules"); !strings.Contains(body, "The registry suggests:") || !strings.Contains(body, "/rules/sets/names/add") {
		t.Error("the registry's default set is not offered once fetched")
	}
}

func TestTheOptionsCountOneFileNotReadInTheSingular(t *testing.T) {
	tree := registryTree(t, "", "")
	tree["apps/broken.json"] = &fstest.MapFile{Data: []byte("{")}
	srv, ts := registryServer(t, tree)
	mustUpdate(t, srv, func(c *config.Config) { c.Registry.ArchiveURL = registry.DefaultArchive })
	if _, body := get(t, ts, "/registry?view=rules"); !strings.Contains(body, "1 entry skipped: this monloader cannot read it; a newer one may.") {
		t.Error("one file not read is not said in the singular")
	}
	tree["apps/broken2.json"] = &fstest.MapFile{Data: []byte("{")}
	seedRegistry(t, srv, tree)
	if _, body := get(t, ts, "/registry?view=rules"); !strings.Contains(body, "2 entries skipped: this monloader cannot read them; a newer one may.") {
		t.Error("two files not read")
	}
	mustUpdate(t, srv, func(c *config.Config) { c.Registry.ArchiveURL = "https://git.example.org/registry/archive/main.tar.gz" })
	if _, body := get(t, ts, "/registry?view=rules"); !strings.Contains(body, "2 entries skipped: they break the registry's rules.") || strings.Contains(body, "a newer one may") {
		t.Error("files a registry elsewhere serves broken are blamed on this monloader")
	}
	_, ts = registryServer(t, registryTree(t, "", ""))
	if _, body := get(t, ts, "/registry?view=rules"); strings.Contains(body, "skipped") || strings.Contains(body, "Every file") {
		t.Error("a list read whole says so")
	}
}

func TestTheRegistrysAddressIsCheckedBeforeItLeavesTheBrowser(t *testing.T) {
	_, ts := registryServer(t, registryTree(t, "", ""))
	if _, body := get(t, ts, "/registry?view=rules"); !strings.Contains(body, `id="reg-web-url" type="url" name="web_url" pattern="https://.+"`) {
		t.Error("the address field takes an http address the server then refuses")
	}
}

func TestAnEmptyViewsLineSpansEveryColumn(t *testing.T) {
	tree := fstest.MapFS{"registry.json": registryTree(t, "", "")["registry.json"]}
	_, ts := registryServer(t, tree)
	for view, cols := range map[string]int{"rules": 6, "sites": 5, "apps": 6, "themes": 5} {
		_, body := get(t, ts, "/registry?view="+view)
		head := body[strings.Index(body, "<thead>"):]
		head = head[:strings.Index(head, "</thead>")]
		if n := strings.Count(head, "<th>") + strings.Count(head, "<th "); n != cols {
			t.Errorf("%s has %d columns, want %d", view, n, cols)
		}
		if !strings.Contains(body, fmt.Sprintf(`<td colspan="%d" class="status-dim">Nothing here yet.</td>`, cols)) {
			t.Errorf("%s: the empty line does not span its %d columns", view, cols)
		}
	}
}

func TestAnAppOfANewerFormatSaysSo(t *testing.T) {
	tree := registryTree(t, "", "")
	tree["apps/future.json"] = &fstest.MapFile{Data: []byte(`{"format": 99}`)}
	_, ts := registryServer(t, tree)
	_, body := get(t, ts, "/registry?view=apps")
	if row := cellOf(body, "future"); !strings.Contains(row, "lk-off") || !strings.Contains(row, "needs a newer monloader") {
		t.Errorf("an app of a newer format: %s", row)
	}
}

func TestTheVotesAreExplainedInTheirColumnsHeaders(t *testing.T) {
	srv, ts := registryServer(t, registryTree(t, "", ""))
	dir := filepath.Join(srv.stateDir, "registry")
	_ = os.MkdirAll(dir, 0o755)
	_ = os.WriteFile(filepath.Join(dir, "meta.json"), []byte(`{"version": "`+Version+`"}`), 0o644)
	_ = os.WriteFile(filepath.Join(dir, "stats.json"), []byte(`{"format": 1, "at": "`+time.Now().UTC().Format(time.RFC3339)+`", "votes": {"rules/names": {"up": 2, "stars": 3}}}`), 0o644)
	srv.openRegistry()
	_, body := get(t, ts, "/registry?view=rules")
	if !strings.Contains(body, `<th class="c-votes" title="Thumbs up and down on its discussion"><a class="th-sort"`) || !strings.Contains(body, `<th class="c-stars" title="Stars of its repository"><a class="th-sort"`) {
		t.Error("the headers do not say what they count")
	}
	if strings.Contains(body, "+N −N are") || !strings.Contains(body, "See the registry repository ↗") {
		t.Error("the footer is not the one line")
	}
}

func TestTheRegistryIsSortedFromItsHeaders(t *testing.T) {
	tree := fstest.MapFS{"registry.json": {Data: []byte(`{"format": 1, "kinds": {}, "picks": {"rules": ["plain-pick"]}, "withdrawn": []}`)}}
	for _, name := range []string{"plain", "plain-pick", "starred", "voted", "voted-starred", "disliked"} {
		tree["rules/"+name+".json"] = &fstest.MapFile{Data: regSet("medium:mono")}
	}
	srv, ts := registryServer(t, tree)
	dir := filepath.Join(srv.stateDir, "registry")
	_ = os.MkdirAll(dir, 0o755)
	_ = os.WriteFile(filepath.Join(dir, "meta.json"), []byte(`{"version": "`+Version+`"}`), 0o644)
	_ = os.WriteFile(filepath.Join(dir, "stats.json"), []byte(`{"format": 1, "at": "`+time.Now().UTC().Format(time.RFC3339)+`", "votes": {
		"rules/starred": {"stars": 9}, "rules/voted": {"up": 5, "down": 1}, "rules/voted-starred": {"up": 4, "stars": 3}, "rules/disliked": {"up": 1, "down": 3}}}`), 0o644)
	srv.openRegistry()
	byVotes := []string{"voted-starred", "voted", "starred", "plain-pick", "plain", "disliked"}
	for query, want := range map[string][]string{
		"":                            byVotes,
		"&sort=size&order=asc":        byVotes,
		"&sort=votes&order=up":        byVotes,
		"&sort=votes&order=asc":       {"disliked", "starred", "plain-pick", "plain", "voted-starred", "voted"},
		"&sort=stars":                 {"starred", "voted-starred", "voted", "plain-pick", "plain", "disliked"},
		"&sort=name":                  {"disliked", "plain", "plain-pick", "starred", "voted", "voted-starred"},
		"&sort=name&order=desc&x=y":   {"voted-starred", "voted", "starred", "plain-pick", "plain", "disliked"},
		"&sort=name&order=descending": {"disliked", "plain", "plain-pick", "starred", "voted", "voted-starred"},
	} {
		_, body := get(t, ts, "/registry?view=rules"+query)
		var got []string
		for _, m := range regexp.MustCompile(`<tr id="reg-([^"]+)"`).FindAllStringSubmatch(body, -1) {
			got = append(got, m[1])
		}
		if !slices.Equal(got, want) {
			t.Errorf("%q lists %v, want %v", query, got, want)
		}
	}
	_, body := get(t, ts, "/registry?view=rules")
	for _, want := range []string{
		`<a class="th-sort" href="/registry?view=rules&amp;sort=name&amp;order=asc">Name</a>`,
		`<a class="th-sort" href="/registry?view=rules&amp;sort=votes&amp;order=asc">Votes<span class="sort-arrow">▼</span></a>`,
		`<a class="th-sort" href="/registry?view=rules&amp;sort=stars&amp;order=desc">Stars</a>`,
		`<a href="/registry?view=sites" class="reg-view">`,
	} {
		if !strings.Contains(body, want) {
			t.Errorf("the page lacks %s", want)
		}
	}
}

func TestTheRegistrysSortOutlivesWhatItsFormsDo(t *testing.T) {
	srv, ts := registryServer(t, registryTree(t, "", ""))
	const kept = "&sort=stars&order=asc"
	_, body := get(t, ts, "/registry?view=rules"+kept+"&kind=ok&msg=Done.")
	for _, want := range []string{
		`data-canonical-url="/registry?view=rules&amp;sort=stars&amp;order=asc"`,
		`<a href="/registry?view=themes&amp;sort=stars&amp;order=asc" class="reg-view">`,
		`Stars<span class="sort-arrow">▲</span>`,
	} {
		if !strings.Contains(body, want) {
			t.Errorf("the page lacks %s", want)
		}
	}
	forms := strings.Count(body[strings.Index(body, `<main`):], `<form method="POST"`)
	if n := strings.Count(body, `name="sort" value="stars"><input type="hidden" name="order" value="asc">`); n != forms || n < 3 {
		t.Errorf("%d of %d forms keep the sort", n, forms)
	}
	back := func(view string, vals url.Values) url.Values {
		vals.Set("view", view)
		vals.Set("sort", "stars")
		vals.Set("order", "asc")
		return vals
	}
	for path, c := range map[string]struct {
		view string
		vals url.Values
	}{
		"/registry/options":     {"apps", url.Values{}},
		"/rules/sets/names/add": {"rules", url.Values{"from": {"registry"}}},
		"/registry/remove":      {"themes", url.Values{"kind": {"themes"}, "name": {"none"}, "target": {targetMonloader}}},
	} {
		if loc := location(t, postForm(t, ts, srv, path, back(c.view, c.vals))); !strings.HasPrefix(loc, "/registry?view="+c.view+kept) {
			t.Errorf("%s goes back to %q", path, loc)
		}
	}
}

func TestTheRegistryTabSaysWhatWasReviewedOnPluginsAndApps(t *testing.T) {
	_, ts := registryServer(t, registryTree(t, "", ""))
	notes := map[string]string{
		"plugins": "These are plugins made by the community. The ones monloader installs get a review first, but read their source before you install one. The others are links to a repository, which its author can change at any time.",
		"apps":    "These are unofficial third-party apps made by the community. Give each one its own token, so you can revoke it.",
	}
	for _, view := range []string{"rules", "sites", "themes", "taggers", "plugins", "apps"} {
		_, body := get(t, ts, "/registry?view="+view)
		if want := notes[view]; want != "" && !strings.Contains(body, `reg-note">`+want+"</p>") {
			t.Errorf("%s view lacks its note", view)
		} else if want == "" && strings.Contains(body, "reg-note") {
			t.Errorf("%s view has a note", view)
		}
	}
}

func TestAnEntryLinksToItsFilesOnGitHub(t *testing.T) {
	tree := installTree(t)
	tree["themes/plain/theme.json"] = &fstest.MapFile{Data: []byte(`{"format": 1, "description": "Plain", "by": "someone"}`)}
	tree["themes/plain/theme.css"] = &fstest.MapFile{Data: []byte(okCSS)}
	tree["themes/plain/LICENSE"] = &fstest.MapFile{Data: []byte("x")}
	srv, ts := registryServer(t, tree)
	home := registry.DefaultHome
	links := []struct{ view, name, want string }{
		{"rules", "names", home + "/blob/HEAD/rules/names.json"},
		{"sites", "onlyhere", home + "/blob/HEAD/sites/onlyhere.json"},
		{"taggers", "wd-swinv2", home + "/tree/HEAD/taggers/wd-swinv2"},
		{"themes", "mine", "https://github.com/x/mine"},
		{"apps", "sender", "https://github.com/x/y"},
		{"themes", "plain", home + "/tree/HEAD/themes/plain"},
	}
	for _, l := range links {
		_, body := get(t, ts, "/registry?view="+l.view)
		if row := cellOf(body, l.name); !strings.Contains(row, `href="`+l.want+`"`) {
			t.Errorf("%s/%s does not link to %s: %s", l.view, l.name, l.want, row)
		}
	}
	postClosed(t, ts, srv, "/rules/sets/names/add", url.Values{"from": {"registry"}})
	if _, body := get(t, ts, "/registry?view=rules"); !strings.Contains(cellOf(body, "names"), `<a href="/rules#set-names">names</a><a href="`+links[0].want+`"`) {
		t.Error("an added set does not link to its rules and its file apart")
	}
	mustUpdate(t, srv, func(c *config.Config) { c.Registry.WebURL = "https://example.org/x/reg" })
	for _, l := range links {
		if _, body := get(t, ts, "/registry?view="+l.view); strings.Contains(cellOf(body, l.name), "/HEAD/") {
			t.Errorf("%s/%s links to a file on a registry that is not on GitHub", l.view, l.name)
		}
	}
}

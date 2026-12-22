package plugin

import (
	"encoding/json"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"
)

const full = `
contract = 2
version = "0.3.0"
description = "Shows a 4x copy."
command = "./upscale"
command_windows = "upscale.exe"
grants = ["read", "infer"]
models = ["realesrgan-x4"]
events = ["image.deleted"]

[[slot]]
id = "copy"
slot = "viewer-variant"
label = "4x"
media = "image"
path = "/variant/{gallery}/{sha256}"

[[slot]]
id = "now"
slot = "detail-actions"
label = "upscale now"
mode = "relay"
path = "/now"

[[slot]]
id = "night"
slot = "schedule"
label = "upscale"
path = "/night"
max = "2h"

[settings.keep]
type = "int"
label = "Keep copies"
default = 30
min = 1

[settings.below]
type = "int"
label = "Below"
default = 1600
`

func TestParseReadsEveryPart(t *testing.T) {
	m, r := Parse([]byte(full))
	if r.Err() != nil || len(r.Warnings) > 0 {
		t.Fatalf("report = %+v", r)
	}
	if m.Command != "./upscale" || m.CommandWindows != "upscale.exe" || len(m.Slots) != 3 {
		t.Errorf("manifest = %+v", m)
	}
	if m.Settings[0].Key != "keep" || m.Settings[1].Key != "below" || m.Settings[0].Default != int64(30) {
		t.Errorf("settings = %+v, want the file's order and an int default", m.Settings)
	}
	if s, _ := m.Slot("night"); s.Phase() != 2*time.Hour {
		t.Errorf("phase = %v", s.Phase())
	}
	if s, _ := m.Slot("copy"); s.Button() || !s.AppliesTo("image") || s.AppliesTo("archive") {
		t.Errorf("slot copy = %+v", s)
	}
}

func TestAManifestKeepsItselfThroughJSON(t *testing.T) {
	m, _ := Parse([]byte(full))
	data, err := json.Marshal(m)
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(data), "upscale.exe") {
		t.Errorf("the launch keys are in the JSON: %s", data)
	}
	back, r := ParseJSON(data)
	if r.Err() != nil || len(r.Warnings) > 0 {
		t.Fatalf("report = %+v", r)
	}
	m.Command, m.CommandWindows = "", ""
	if !reflect.DeepEqual(m, back) {
		t.Errorf("back = %+v\nwant %+v", back, m)
	}
}

func TestAContract1ManifestIsReadAsBefore(t *testing.T) {
	m, r := Parse([]byte("command = \"./x\"\nname = \"old\"\n"))
	if r.Err() != nil || len(r.Warnings) > 0 || m.Contract != 1 || m.Command != "./x" || m.Grants != nil {
		t.Errorf("manifest = %+v, report = %+v", m, r)
	}
}

func TestAContract1KeyOfAnotherTypeIsNotRefused(t *testing.T) {
	m, r := Parse([]byte("command = \"./x\"\nargs = [\"-v\"]\nversion = 3\n"))
	if r.Err() != nil || m.Contract != 1 || m.Command != "./x" || len(m.Args) != 1 || m.Version != "" {
		t.Errorf("manifest = %+v, report = %+v", m, r)
	}
}

func TestEveryGrantAndEventHasItsWords(t *testing.T) {
	for _, g := range Grants {
		if GrantWords[g] == "" {
			t.Errorf("no words for %s", g)
		}
	}
	for _, e := range Events {
		if EventWords[e] == "" {
			t.Errorf("no words for %s", e)
		}
	}
}

func TestANewerContractIsTheReasonWhateverItsKeys(t *testing.T) {
	_, r := Parse([]byte("contract = 3\ngrants = \"all\"\n"))
	if len(r.Refused) != 1 || r.Refused[0] != "it needs plugin contract 3, this monbooru speaks 2" {
		t.Errorf("refused = %v", r.Refused)
	}
}

func TestEachRuleRefusesForItsOwnReason(t *testing.T) {
	slot := func(body string) string { return "[[slot]]\nid = \"a\"\n" + body }
	setting := func(body string) string { return "[settings.a]\nlabel = \"A\"\n" + body }
	for name, tc := range map[string]struct{ bad, good, reason string }{
		"grant":          {`grants = ["admin"]`, `grants = ["delete"]`, "unknown grant"},
		"models":         {`models = ["x"]`, "grants = [\"infer\"]\nmodels = [\"x\"]", "infer grant"},
		"events":         {"grants = [\"write\"]\nevents = [\"image.added\"]", `events = ["image.added"]`, "read grant"},
		"type":           {`version = 3`, `version = "3"`, "plugin.toml"},
		"slot id":        {"[[slot]]\nid = \"A\"\nslot = \"status\"\npath = \"/s\"", "[[slot]]\nid = \"a\"\nslot = \"status\"\npath = \"/s\"", "must match"},
		"slot id twice":  {slot("slot = \"status\"\npath = \"/s\"\n") + slot("slot = \"status\"\npath = \"/s\""), slot("slot = \"status\"\npath = \"/s\""), "twice"},
		"label":          {slot("slot = \"nav\"\npath = \"/\""), slot("slot = \"nav\"\npath = \"/\"\nlabel = \"N\""), "label"},
		"long label":     {slot("slot = \"nav\"\npath = \"/\"\nlabel = \"" + strings.Repeat("n", 41) + "\""), slot("slot = \"nav\"\npath = \"/\"\nlabel = \"" + strings.Repeat("n", 40) + "\""), "label"},
		"no mode":        {slot("slot = \"tag-actions\"\nlabel = \"L\""), slot("slot = \"tag-actions\"\nlabel = \"L\"\nmode = \"relay\""), "takes relay"},
		"open elsewhere": {slot("slot = \"batch-bar\"\nlabel = \"L\"\nmode = \"open\"\npath = \"/\""), slot("slot = \"detail-actions\"\nlabel = \"L\"\nmode = \"open\"\npath = \"/\""), "takes relay"},
		"panel mode":     {slot("slot = \"tag-panel\"\nlabel = \"L\"\nmode = \"open\"\npath = \"/\""), slot("slot = \"tag-panel\"\nlabel = \"L\"\npath = \"/\""), "no mode"},
		"no path":        {slot("slot = \"tag-panel\"\nlabel = \"L\""), slot("slot = \"tag-panel\"\nlabel = \"L\"\npath = \"/\""), "needs a path"},
		"path":           {slot("slot = \"status\"\npath = \"s\""), slot("slot = \"status\"\npath = \"/s\""), "start with /"},
		"dot dot":        {slot("slot = \"status\"\npath = \"/../s\""), slot("slot = \"status\"\npath = \"/.s\""), "leaves"},
		"escaped dot":    {slot("slot = \"status\"\npath = \"/%2E%2e/s\""), slot("slot = \"status\"\npath = \"/%20s\""), "leaves"},
		"escaped slash":  {slot("slot = \"status\"\npath = \"/a%2Fs\""), slot("slot = \"status\"\npath = \"/a/s\""), "leaves"},
		"query slash":    {slot("slot = \"status\"\npath = \"/a%2Fs?b=c\""), slot("slot = \"status\"\npath = \"/a?b=c%2Fs\""), "leaves"},
		"query dots":     {slot("slot = \"status\"\npath = \"/a?b=..%2Fs\""), slot("slot = \"status\"\npath = \"/a?b=.%2Fs\""), "leaves"},
		"backslash":      {slot("slot = \"status\"\npath = '/a\\s'"), slot("slot = \"status\"\npath = '/a/s'"), "leaves"},
		"two slashes":    {slot("slot = \"status\"\npath = \"//a\""), slot("slot = \"status\"\npath = \"/a\""), "leaves"},
		"variable":       {slot("slot = \"tag-panel\"\nlabel = \"L\"\npath = \"/{sha256}\""), slot("slot = \"tag-panel\"\nlabel = \"L\"\npath = \"/{tag}\""), "no variable"},
		"media":          {slot("slot = \"viewer-variant\"\nlabel = \"L\"\npath = \"/\"\nmedia = \"gif\""), slot("slot = \"viewer-variant\"\nlabel = \"L\"\npath = \"/\"\nmedia = \"animated, image\""), "unknown media"},
		"batch media":    {slot("slot = \"batch-bar\"\nlabel = \"L\"\nmode = \"relay\"\nmedia = \"gif\""), slot("slot = \"batch-bar\"\nlabel = \"L\"\nmode = \"relay\"\nmedia = \"image\""), "unknown media"},
		"path anchor":    {slot("slot = \"nav\"\nlabel = \"L\"\npath = \"/#a\""), slot("slot = \"nav\"\nlabel = \"L\"\npath = \"/a\""), "no #"},
		"path escape":    {slot("slot = \"nav\"\nlabel = \"L\"\npath = \"/a%zz\""), slot("slot = \"nav\"\nlabel = \"L\"\npath = \"/a%20b\""), "escape"},
		"path half":      {slot("slot = \"nav\"\nlabel = \"L\"\npath = \"/?g=%{gallery}\""), slot("slot = \"nav\"\nlabel = \"L\"\npath = \"/?g=%25{gallery}\""), "escape"},
		"path open":      {slot("slot = \"nav\"\nlabel = \"L\"\npath = \"/{gallery\""), slot("slot = \"nav\"\nlabel = \"L\"\npath = \"/{gallery}\""), "brace"},
		"path close":     {slot("slot = \"nav\"\nlabel = \"L\"\npath = \"/{gallery}}\""), slot("slot = \"nav\"\nlabel = \"L\"\npath = \"/{gallery}/{gallery}\""), "brace"},
		"media misuse":   {slot("slot = \"status\"\npath = \"/\"\nmedia = \"image\""), slot("slot = \"status\"\npath = \"/\""), "no media"},
		"sort key":       {slot("slot = \"sort\"\nlabel = \"L\"\nkey = \"A b\""), slot("slot = \"sort\"\nlabel = \"L\"\nkey = \"a_b\""), "key"},
		"max":            {slot("slot = \"schedule\"\nlabel = \"L\"\npath = \"/\"\nmax = \"7h\""), slot("slot = \"schedule\"\nlabel = \"L\"\npath = \"/\"\nmax = \"6h\""), "6h at most"},
		"setting name":   {"[settings.A]\ntype = \"bool\"\nlabel = \"A\"", "[settings.a]\ntype = \"bool\"\nlabel = \"A\"", "name must match"},
		"setting type":   {setting(`type = "date"`), setting(`type = "bool"`), "unknown type"},
		"setting label":  {"[settings.a]\ntype = \"bool\"", "[settings.a]\ntype = \"bool\"\nlabel = \"A\"", "label"},
		"default type":   {setting("type = \"bool\"\ndefault = 1"), setting("type = \"bool\"\ndefault = true"), "true or false"},
		"default bounds": {setting("type = \"int\"\nmin = 2\ndefault = 1"), setting("type = \"int\"\nmin = 2\ndefault = 2"), "at least"},
		"min over max":   {setting("type = \"int\"\nmin = 2\nmax = 1"), setting("type = \"int\"\nmin = 1\nmax = 1"), "above max"},
		"min on text":    {setting("type = \"text\"\nmin = 2"), setting("type = \"int\"\nmin = 2"), "an int's"},
		"pattern":        {setting("type = \"text\"\npattern = \"(\""), setting("type = \"text\"\npattern = \"a\""), "pattern"},
		"pattern misuse": {setting("type = \"search\"\npattern = \"a\""), setting(`type = "search"`), "a text's"},
		"pattern misses": {setting("type = \"text\"\npattern = \"^a$\"\ndefault = \"b\""), setting("type = \"text\"\npattern = \"^a$\"\ndefault = \"a\""), "must match"},
		"no choices":     {setting(`type = "choice"`), setting("type = \"choice\"\nchoices = [\"x\"]"), "1 to 20"},
		"default choice": {setting("type = \"choice\"\nchoices = [\"x\"]\ndefault = \"y\""), setting("type = \"choice\"\nchoices = [\"x\"]\ndefault = \"x\""), "one of x"},
		"tags":           {setting("type = \"tags\"\ndefault = \"a b\""), setting("type = \"tags\"\ndefault = [\"a\", \"b\"]"), "list of tags"},
	} {
		t.Run(name, func(t *testing.T) {
			if _, r := Parse([]byte("contract = 2\n" + tc.bad)); len(r.Refused) != 1 || !strings.Contains(r.Refused[0], tc.reason) || len(r.Warnings) > 0 {
				t.Errorf("bad: %+v, want one refusal about %q", r, tc.reason)
			}
			if _, r := Parse([]byte("contract = 2\n" + tc.good)); r.Err() != nil || len(r.Warnings) > 0 {
				t.Errorf("good: %+v", r)
			}
		})
	}
}

func TestLimitsCountEachList(t *testing.T) {
	button := func(i int) string {
		return "[[slot]]\nid = \"a" + string(rune('a'+i%26)) + string(rune('a'+i/26)) + "\"\nlabel = \"L\"\n"
	}
	many := func(n int, rest string) string {
		out := "contract = 2\n"
		for i := range n {
			out += button(i) + rest + "\n"
		}
		return out
	}
	relay := "slot = \"batch-bar\"\nmode = \"relay\""
	if _, r := Parse([]byte(many(8, relay))); r.Err() != nil {
		t.Errorf("8 buttons: %v", r.Err())
	}
	if _, r := Parse([]byte(many(9, relay))); len(r.Refused) != 1 || !strings.Contains(r.Refused[0], "8 buttons") {
		t.Errorf("9 buttons: %v", r.Refused)
	}
	page := "slot = \"nav\"\npath = \"/\""
	if _, r := Parse([]byte(many(32, page))); r.Err() != nil {
		t.Errorf("32 slots: %v", r.Err())
	}
	if _, r := Parse([]byte(many(33, page))); len(r.Refused) != 1 || !strings.Contains(r.Refused[0], "33 slots") {
		t.Errorf("33 slots: %v", r.Refused)
	}
}

func TestAWarningLeavesThePartOutAndKeepsTheRest(t *testing.T) {
	m, r := Parse([]byte(`contract = 2
version = "` + strings.Repeat("1", 33) + `"
description = "` + strings.Repeat("d", 201) + `"
colour = "red"
events = ["image.added", "image.sung"]
[[slot]]
id = "a"
slot = "sidebar"
[[slot]]
id = "b"
slot = "status"
path = "/s"
`))
	if r.Err() != nil || len(r.Warnings) != 5 {
		t.Fatalf("report = %+v, want five warnings", r)
	}
	if m.Version != "" || len(m.Description) != 200 || len(m.Events) != 1 || len(m.Slots) != 1 || m.Slots[0].ID != "b" {
		t.Errorf("manifest = %+v", m)
	}
}

func TestAsksBeyondNamesWhatIsNew(t *testing.T) {
	old := Manifest{Grants: []string{"read"}, Events: []string{"image.added", "image.tags"}}.Asks()
	now := Manifest{Grants: []string{"infer", "read"}, Models: []string{"x"}, Events: []string{"image.tags"}}.Asks()
	if more := now.Beyond(old); !more.Equal(Asks{Grants: []string{"infer"}, Models: []string{"x"}}) || more.Empty() {
		t.Errorf("beyond = %+v", more)
	}
	if !old.Beyond(old).Empty() {
		t.Error("the same asks are beyond themselves")
	}
}

func TestSubstituteEscapesForWhereTheValueStands(t *testing.T) {
	got := Substitute("/t/{tag}/x?t={tag}&b={back_url}&z={z}", map[string]string{VarTag: "a/b & c", VarBackURL: "/?q=1"})
	if want := "/t/a%2Fb%20&%20c/x?t=a%2Fb+%26+c&b=%2F%3Fq%3D1&z={z}"; got != want {
		t.Errorf("got %s\nwant %s", got, want)
	}
	if got := Substitute("/é/a|b/{tag}#x?q=é|", map[string]string{VarTag: "a/b"}); got != "/%C3%A9/a%7Cb/a%2Fb#x?q=é|" {
		t.Errorf("what no request line takes = %s", got)
	}
	if got := Substitute("/t/{tag}/x", map[string]string{VarTag: ".."}); got != "/t/%2E%2E/x" {
		t.Errorf("dots = %s", got)
	}
}

func TestParseJSONRefusesAContract1Offer(t *testing.T) {
	if _, r := ParseJSON([]byte(`{"contract":1}`)); r.Err() == nil {
		t.Error("contract 1 passes as a manifest")
	}
	if _, r := ParseJSON([]byte(`{"contract":2,"settings":{"a":{"type":"bool","label":"A"},"a":{"type":"bool","label":"A"}}}`)); r.Err() == nil {
		t.Error("a setting named twice passes")
	}
}

func TestAValueOffItsPatternIsSentToTheHint(t *testing.T) {
	s := Setting{Key: "a", Type: TypeText, Label: "A", Pattern: "^[a-z]+$"}
	if _, err := s.Value("A1"); err == nil || err.Error() != "it must match ^[a-z]+$" {
		t.Errorf("without a hint: %v", err)
	}
	s.Hint = "Lower case letters only."
	if _, err := s.Value("A1"); err == nil || err.Error() != "it does not fit what the hint asks" {
		t.Errorf("with a hint: %v", err)
	}

	_, r := Parse([]byte("contract = 2\n[settings.a]\ntype = \"text\"\nlabel = \"A\"\nhint = \"Lower case.\"\npattern = \"^[a-z]+$\"\ndefault = \"A1\"\n"))
	if len(r.Refused) != 1 || !strings.Contains(r.Refused[0], "it must match ^[a-z]+$") {
		t.Errorf("a default off its own pattern: %v", r.Refused)
	}
}

func TestParseJSONWarnsOfAnUnknownKeyAsTheFileDoes(t *testing.T) {
	_, r := ParseJSON([]byte(`{"contract":2,"frob":1,"slot":[{"id":"a","slot":"status","path":"/s","frob":2}],"settings":{"a":{"type":"bool","label":"A","frob":3}}}`))
	want := []string{"unknown key frob", "unknown key slot.frob", "unknown key settings.a.frob"}
	if r.Err() != nil || !slices.Equal(r.Warnings, want) {
		t.Errorf("report = %+v, want warnings %q", r, want)
	}
	m, _ := Parse([]byte("contract = 2\n[[slot]]\nid = \"a\"\nslot = \"status\"\npath = \"/s\"\n[settings.a]\ntype = \"bool\"\nlabel = \"A\"\n"))
	data, _ := json.Marshal(m)
	if _, r := ParseJSON(data); r.Err() != nil || len(r.Warnings) > 0 {
		t.Errorf("a kept manifest: %+v", r)
	}
}

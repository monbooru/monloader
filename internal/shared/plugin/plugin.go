// Package plugin reads a plugin's manifest, plugin.toml in its folder or
// the same keys as JSON in a pairing offer: what monbooru refuses, what it
// leaves out with a warning, and what an approval grants.
package plugin

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"net/url"
	"reflect"
	"regexp"
	"slices"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/BurntSushi/toml"
)

// Contract moves on any change a plugin built against the old one would
// trip over; a new slot, block or event type is not one.
const Contract = 2

const (
	GrantRead   = "read"
	GrantWrite  = "write"
	GrantDelete = "delete"
	GrantInfer  = "infer"
)

var Grants = []string{GrantRead, GrantWrite, GrantDelete, GrantInfer}

const (
	EventImageAdded          = "image.added"
	EventImageTags           = "image.tags"
	EventImageChanged        = "image.changed"
	EventImageMoved          = "image.moved"
	EventImageReplaced       = "image.replaced"
	EventImageMissing        = "image.missing"
	EventImageFound          = "image.found"
	EventImageDeleted        = "image.deleted"
	EventCollectionCreated   = "collection.created"
	EventCollectionRenamed   = "collection.renamed"
	EventCollectionMembers   = "collection.members"
	EventCollectionDissolved = "collection.dissolved"
	EventTagRenamed          = "tag.renamed"
	EventTagMerged           = "tag.merged"
	EventTagDeleted          = "tag.deleted"
	EventTagAliased          = "tag.aliased"
	EventTagImplied          = "tag.implied"
	EventRelationChanged     = "relation.changed"
)

var Events = []string{
	EventImageAdded, EventImageTags, EventImageChanged, EventImageMoved, EventImageReplaced,
	EventImageMissing, EventImageFound, EventImageDeleted,
	EventCollectionCreated, EventCollectionRenamed, EventCollectionMembers, EventCollectionDissolved,
	EventTagRenamed, EventTagMerged, EventTagDeleted, EventTagAliased, EventTagImplied,
	EventRelationChanged,
}

const (
	SlotDetailActions     = "detail-actions"
	SlotDetailPanel       = "detail-panel"
	SlotBatchBar          = "batch-bar"
	SlotSort              = "sort"
	SlotViewerVariant     = "viewer-variant"
	SlotViewerActions     = "viewer-actions"
	SlotTagActions        = "tag-actions"
	SlotTagPanel          = "tag-panel"
	SlotCollectionActions = "collection-actions"
	SlotRelationsActions  = "relations-actions"
	SlotRelationsPanel    = "relations-panel"
	SlotNav               = "nav"
	SlotSchedule          = "schedule"
	SlotStatus            = "status"
)

const (
	ModeOpen  = "open"
	ModeRelay = "relay"
)

const (
	VarGallery    = "{gallery}"
	VarImageID    = "{image_id}"
	VarSHA256     = "{sha256}"
	VarBackURL    = "{back_url}"
	VarTag        = "{tag}"
	VarCollection = "{collection}"
	VarA          = "{a}"
	VarB          = "{b}"
)

type slotRule struct {
	modes []string
	// path and label say whether the slot cannot do without one.
	path, label, media bool
	vars               []string
}

var slotRules = map[string]slotRule{
	SlotDetailActions:     {modes: []string{ModeRelay, ModeOpen}, label: true, media: true, vars: []string{VarGallery, VarImageID, VarSHA256, VarBackURL}},
	SlotDetailPanel:       {path: true, label: true, media: true, vars: []string{VarGallery, VarImageID, VarSHA256}},
	SlotBatchBar:          {modes: []string{ModeRelay}, label: true, media: true, vars: []string{VarGallery}},
	SlotSort:              {label: true},
	SlotViewerVariant:     {path: true, label: true, media: true, vars: []string{VarGallery, VarImageID, VarSHA256}},
	SlotViewerActions:     {modes: []string{ModeRelay}, label: true, media: true, vars: []string{VarGallery, VarImageID}},
	SlotTagActions:        {modes: []string{ModeRelay}, label: true, vars: []string{VarGallery, VarTag}},
	SlotTagPanel:          {path: true, label: true, vars: []string{VarGallery, VarTag}},
	SlotCollectionActions: {modes: []string{ModeRelay}, label: true, vars: []string{VarGallery, VarCollection}},
	SlotRelationsActions:  {modes: []string{ModeRelay}, label: true, vars: []string{VarGallery, VarA, VarB}},
	SlotRelationsPanel:    {path: true, label: true, vars: []string{VarGallery, VarA, VarB}},
	SlotNav:               {path: true, label: true, vars: []string{VarGallery}},
	SlotSchedule:          {path: true, label: true},
	SlotStatus:            {path: true},
}

// Slots are the slot names of this contract, in order.
func Slots() []string {
	out := make([]string, 0, len(slotRules))
	for name := range slotRules {
		out = append(out, name)
	}
	slices.Sort(out)
	return out
}

var mediaKinds = []string{"image", "archive", "animated"}

const (
	MaxVersion        = 32
	MaxDescription    = 200
	MaxLabel          = 40
	MaxHint           = 200
	MaxPath           = 256
	MaxPattern        = 200
	MaxSlots          = 32
	MaxButtonsPerSlot = 8
	MaxSettings       = 32
	MaxChoices        = 20
	MaxModels         = 32
	MaxPhase          = 6 * time.Hour
	DefaultPhase      = time.Hour
)

type Manifest struct {
	Command        string   `toml:"command" json:"-"`
	Args           []string `toml:"args" json:"-"`
	CommandWindows string   `toml:"command_windows" json:"-"`
	ArgsWindows    []string `toml:"args_windows" json:"-"`
	Contract       int      `toml:"contract" json:"contract"`
	Version        string   `toml:"version" json:"version,omitempty"`
	Description    string   `toml:"description" json:"description,omitempty"`
	Grants         []string `toml:"grants" json:"grants,omitempty"`
	Models         []string `toml:"models" json:"models,omitempty"`
	Events         []string `toml:"events" json:"events,omitempty"`
	Slots          []Slot   `toml:"slot" json:"slot,omitempty"`
	Settings       Settings `toml:"-" json:"settings,omitempty"`
}

type Slot struct {
	ID    string `toml:"id" json:"id"`
	Slot  string `toml:"slot" json:"slot"`
	Label string `toml:"label" json:"label,omitempty"`
	Mode  string `toml:"mode" json:"mode,omitempty"`
	Path  string `toml:"path" json:"path,omitempty"`
	Media string `toml:"media" json:"media,omitempty"`
	Key   string `toml:"key" json:"key,omitempty"`
	Max   string `toml:"max" json:"max,omitempty"`
}

// Button reports whether the slot draws a button of the plugin's.
func (s Slot) Button() bool { return len(slotRules[s.Slot].modes) > 0 }

// Phase is how long a schedule slot may hold the run.
func (s Slot) Phase() time.Duration {
	if d, err := time.ParseDuration(s.Max); err == nil && d > 0 && d <= MaxPhase {
		return d
	}
	return DefaultPhase
}

// AppliesTo reports whether the slot shows on a file of the media kind.
func (s Slot) AppliesTo(kind string) bool {
	return s.Media == "" || slices.ContainsFunc(strings.Split(s.Media, ","), func(v string) bool { return strings.TrimSpace(v) == kind })
}

// Asks is what an approval grants beyond the slots: what the token may
// do, the models it may run, the events it hears.
type Asks struct {
	Grants []string `json:"grants"`
	Models []string `json:"models"`
	Events []string `json:"events"`
}

func (m Manifest) Asks() Asks {
	set := func(in []string) []string {
		out := slices.Clone(in)
		slices.Sort(out)
		return append([]string{}, slices.Compact(out)...)
	}
	return Asks{Grants: set(m.Grants), Models: set(m.Models), Events: set(m.Events)}
}

func (a Asks) Equal(b Asks) bool {
	return slices.Equal(a.Grants, b.Grants) && slices.Equal(a.Models, b.Models) && slices.Equal(a.Events, b.Events)
}

// Beyond is what a asks that approved does not hold.
func (a Asks) Beyond(approved Asks) Asks {
	minus := func(in, held []string) []string {
		return slices.DeleteFunc(append([]string{}, in...), func(v string) bool { return slices.Contains(held, v) })
	}
	return Asks{Grants: minus(a.Grants, approved.Grants), Models: minus(a.Models, approved.Models), Events: minus(a.Events, approved.Events)}
}

func (a Asks) Empty() bool { return len(a.Grants)+len(a.Models)+len(a.Events) == 0 }

// Labels are the slots' labels in the file's order, each once.
func (m Manifest) Labels() []string {
	out := []string{}
	for _, s := range m.Slots {
		if s.Label != "" && !slices.Contains(out, s.Label) {
			out = append(out, s.Label)
		}
	}
	return out
}

func (m Manifest) Slot(id string) (Slot, bool) {
	i := slices.IndexFunc(m.Slots, func(s Slot) bool { return s.ID == id })
	if i < 0 {
		return Slot{}, false
	}
	return m.Slots[i], true
}

// In are the slots of the given name, in the file's order.
func (m Manifest) In(slot string) []Slot {
	var out []Slot
	for _, s := range m.Slots {
		if s.Slot == slot {
			out = append(out, s)
		}
	}
	return out
}

// Report is what the reading of a manifest found. A refused manifest is
// not run and nothing of it is drawn; a warning names a part left out.
type Report struct {
	Refused  []string
	Warnings []string
}

func (r Report) Err() error {
	if len(r.Refused) == 0 {
		return nil
	}
	return errors.New(strings.Join(r.Refused, "; "))
}

func (r *Report) refuse(format string, args ...any) {
	r.Refused = append(r.Refused, fmt.Sprintf(format, args...))
}

func (r *Report) warn(format string, args ...any) {
	r.Warnings = append(r.Warnings, fmt.Sprintf(format, args...))
}

// Parse reads plugin.toml. A contract 1 manifest holds its launch keys
// alone.
func Parse(data []byte) (Manifest, Report) {
	var file struct {
		Manifest
		Settings map[string]rawSetting `toml:"settings"`
	}
	var r Report
	md, err := toml.NewDecoder(bytes.NewReader(data)).Decode(&file)
	if err != nil {
		// A contract 1 file was read for its launch keys alone, and a newer
		// contract may give a key another type: neither is refused for it.
		var v struct {
			Command        string   `toml:"command"`
			Args           []string `toml:"args"`
			CommandWindows string   `toml:"command_windows"`
			ArgsWindows    []string `toml:"args_windows"`
			Contract       int      `toml:"contract"`
		}
		if _, e := toml.Decode(string(data), &v); e != nil || v.Contract == Contract {
			r.refuse("plugin.toml: %v", err)
			return Manifest{}, r
		}
		file.Manifest = Manifest{Command: v.Command, Args: v.Args, CommandWindows: v.CommandWindows, ArgsWindows: v.ArgsWindows, Contract: v.Contract}
	}
	m := file.Manifest
	if !m.contract(&r) || m.Contract < 2 {
		return m, r
	}
	for _, k := range md.Undecoded() {
		r.warn("unknown key %s", k)
	}
	seen := map[string]bool{}
	for _, k := range md.Keys() {
		if len(k) < 2 || k[0] != "settings" || seen[k[1]] {
			continue
		}
		seen[k[1]] = true
		raw := file.Settings[k[1]]
		raw.key = k[1]
		m.Settings = append(m.Settings, raw.read(&r))
	}
	m.check(&r)
	return m, r
}

// ParseJSON reads a manifest sent in a pairing offer, or one kept from an
// approval. Only contract 2 has this form.
func ParseJSON(data []byte) (Manifest, Report) {
	var file struct {
		Manifest
		Settings rawSettings `json:"settings"`
	}
	var r Report
	if err := json.Unmarshal(data, &file); err != nil {
		r.refuse("manifest: %v", err)
		return Manifest{}, r
	}
	m := file.Manifest
	if !m.contract(&r) {
		return m, r
	}
	if m.Contract < 2 {
		r.refuse("a manifest is sent with contract 2")
		return m, r
	}
	unknownJSON(data, &r)
	for _, raw := range file.Settings {
		m.Settings = append(m.Settings, raw.read(&r))
	}
	m.check(&r)
	return m, r
}

func unknownJSON(data []byte, r *Report) {
	var top map[string]json.RawMessage
	_ = json.Unmarshal(data, &top)
	warn := func(prefix string, obj map[string]json.RawMessage, of any) {
		known := jsonKeys(of)
		for _, k := range slices.Sorted(maps.Keys(obj)) {
			if !slices.Contains(known, k) {
				r.warn("unknown key %s%s", prefix, k)
			}
		}
	}
	warn("", top, Manifest{})
	var slots []map[string]json.RawMessage
	_ = json.Unmarshal(top["slot"], &slots)
	for _, s := range slots {
		warn("slot.", s, Slot{})
	}
	var settings map[string]map[string]json.RawMessage
	_ = json.Unmarshal(top["settings"], &settings)
	for _, k := range slices.Sorted(maps.Keys(settings)) {
		warn("settings."+k+".", settings[k], rawSetting{})
	}
}

func jsonKeys(v any) []string {
	t := reflect.TypeOf(v)
	var out []string
	for i := range t.NumField() {
		if name, _, _ := strings.Cut(t.Field(i).Tag.Get("json"), ","); name != "" && name != "-" {
			out = append(out, name)
		}
	}
	return out
}

func (m *Manifest) contract(r *Report) bool {
	if m.Contract == 0 {
		m.Contract = 1
	}
	switch {
	case m.Contract < 0:
		r.refuse("contract %d is not one", m.Contract)
	case m.Contract > Contract:
		r.refuse("it needs plugin contract %d, this monbooru speaks %d", m.Contract, Contract)
	default:
		return true
	}
	return false
}

var (
	idRe  = regexp.MustCompile(`^[a-z][a-z0-9-]{0,31}$`)
	keyRe = regexp.MustCompile(`^[a-z][a-z0-9_]{0,31}$`)
	oddRe = regexp.MustCompile(`["<>\\^\x60{|}]|[^\x21-\x7e]`)
	varRe = regexp.MustCompile(`\{[^}]*\}`)
)

// ValidKey is the form of a setting's name and of a plugin data key.
func ValidKey(key string) bool { return keyRe.MatchString(key) }

func (m *Manifest) check(r *Report) {
	if n := utf8.RuneCountInString(m.Version); n > MaxVersion {
		r.warn("version is %d characters, %d at most: left out", n, MaxVersion)
		m.Version = ""
	}
	if n := utf8.RuneCountInString(m.Description); n > MaxDescription {
		r.warn("description is %d characters, cut at %d", n, MaxDescription)
		m.Description = string([]rune(m.Description)[:MaxDescription])
	}
	if len(m.Grants) == 0 {
		m.Grants = []string{GrantRead}
	}
	for _, g := range m.Grants {
		if !slices.Contains(Grants, g) {
			r.refuse("unknown grant %q", g)
		}
	}
	if len(m.Models) > 0 && !slices.Contains(m.Grants, GrantInfer) {
		r.refuse("models need the infer grant")
	}
	if len(m.Models) > MaxModels || slices.Contains(m.Models, "") {
		r.refuse("models: 1 to %d names", MaxModels)
	}
	if len(m.Events) > 0 && !slices.Contains(m.Grants, GrantRead) {
		r.refuse("events need the read grant")
	}
	m.Events = slices.DeleteFunc(m.Events, func(e string) bool {
		unknown := !slices.Contains(Events, e)
		if unknown {
			r.warn("unknown event %q left out", e)
		}
		return unknown
	})
	m.checkSlots(r)
	if len(m.Settings) > MaxSettings {
		r.refuse("%d settings, %d at most", len(m.Settings), MaxSettings)
	}
}

func (m *Manifest) checkSlots(r *Report) {
	if len(m.Slots) > MaxSlots {
		r.refuse("%d slots, %d at most", len(m.Slots), MaxSlots)
		return
	}
	var kept []Slot
	ids, perSlot := map[string]bool{}, map[string]int{}
	for i, s := range m.Slots {
		name := s.ID
		if !idRe.MatchString(s.ID) {
			r.refuse("slot %d: id %q must match [a-z][a-z0-9-]{0,31}", i+1, s.ID)
			name = s.Slot
		} else if ids[s.ID] {
			r.refuse("slot %s: the id is there twice", s.ID)
		}
		ids[s.ID] = true
		rule, known := slotRules[s.Slot]
		if !known {
			r.warn("slot %s: unknown slot %q left out", name, s.Slot)
			continue
		}
		if err := rule.check(&s); err != nil {
			r.refuse("slot %s: %v", name, err)
		}
		if s.Button() {
			if perSlot[s.Slot]++; perSlot[s.Slot] == MaxButtonsPerSlot+1 {
				r.refuse("%s: %d buttons at most", s.Slot, MaxButtonsPerSlot)
			}
		}
		kept = append(kept, s)
	}
	m.Slots = kept
}

func (rule slotRule) check(s *Slot) error {
	s.Label = strings.TrimSpace(s.Label)
	if n := utf8.RuneCountInString(s.Label); n > MaxLabel || n == 0 && rule.label {
		return fmt.Errorf("label must be 1-%d characters", MaxLabel)
	}
	switch {
	case len(rule.modes) == 0 && s.Mode != "":
		return fmt.Errorf("%s takes no mode", s.Slot)
	case len(rule.modes) > 0 && !slices.Contains(rule.modes, s.Mode):
		return fmt.Errorf("mode %q: %s takes %s", s.Mode, s.Slot, strings.Join(rule.modes, " or "))
	case s.Path == "" && (rule.path || s.Mode == ModeOpen):
		return errors.New("it needs a path")
	}
	if err := CheckPath(s.Path); err != nil {
		return err
	}
	for _, v := range varRe.FindAllString(s.Path, -1) {
		if !slices.Contains(rule.vars, v) {
			return fmt.Errorf("%s has no variable %s", s.Slot, v)
		}
	}
	switch {
	case strings.Contains(s.Path, "#"):
		return fmt.Errorf("path %q takes no #", s.Path)
	case strings.ContainsAny(varRe.ReplaceAllString(s.Path, ""), "{}"):
		return fmt.Errorf("path %q has a brace without its other half", s.Path)
	}
	if s.Media != "" {
		if !rule.media {
			return fmt.Errorf("%s takes no media", s.Slot)
		}
		for _, v := range strings.Split(s.Media, ",") {
			if kind := strings.TrimSpace(v); !slices.Contains(mediaKinds, kind) {
				return fmt.Errorf("unknown media %q", kind)
			}
		}
	}
	if s.Slot == SlotSort && !keyRe.MatchString(s.Key) {
		return fmt.Errorf("key %q must match [a-z][a-z0-9_]{0,31}", s.Key)
	}
	if s.Max != "" {
		d, err := time.ParseDuration(s.Max)
		if s.Slot != SlotSchedule || err != nil || d <= 0 || d > MaxPhase {
			return fmt.Errorf("max %q: a schedule slot's duration, 6h at most", s.Max)
		}
	}
	return nil
}

// CheckPath holds a manifest's path to the plugin's own mount: "" passes.
func CheckPath(p string) error {
	head, _, _ := strings.Cut(p, "?")
	if strings.Contains(strings.ToLower(head), "%2f") {
		return errLeaves(p)
	}
	return CheckBlockPath(p)
}

func errLeaves(p string) error { return fmt.Errorf("path %q leaves the plugin's own pages", p) }

// CheckBlockPath is CheckPath for a path a panel's block gives, whose values
// are in it already: a tag's slash comes as %2F.
func CheckBlockPath(p string) error {
	low := strings.ToLower(p)
	switch {
	case p == "":
		return nil
	case !strings.HasPrefix(p, "/"):
		return fmt.Errorf("path %q must start with /", p)
	case len(p) > MaxPath:
		return fmt.Errorf("path is %d characters, %d at most", len(p), MaxPath)
	case strings.Contains(p, ".."), strings.Contains(low, "%2e"), strings.Contains(low, "%5c"),
		strings.Contains(p, `\`), strings.Contains(p, "//"), strings.ContainsFunc(p, func(r rune) bool { return r <= ' ' || r == 0x7f }):
		return errLeaves(p)
	}
	if _, err := url.PathUnescape(p); err != nil {
		return fmt.Errorf("path %q: %v", p, err)
	}
	return nil
}

// Substitute fills a slot path's variables, each escaped as a path segment or
// as a query value after the "?". The rest is escaped where net/url would: it
// decodes every %2F of a path holding one character it does not take.
func Substitute(p string, values map[string]string) string {
	head, query, hasQuery := strings.Cut(p, "?")
	fill := func(s string, escape func(string) string) string {
		return varRe.ReplaceAllStringFunc(s, func(v string) string {
			value, ok := values[v]
			if !ok {
				return v
			}
			return escape(value)
		})
	}
	out := fill(head, func(v string) string {
		if v == "." || v == ".." {
			return strings.ReplaceAll(v, ".", "%2E")
		}
		return url.PathEscape(v)
	})
	out = oddRe.ReplaceAllStringFunc(out, url.PathEscape)
	if hasQuery {
		out += "?" + fill(query, url.QueryEscape)
	}
	return out
}

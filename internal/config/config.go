package config

import (
	"cmp"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"maps"
	"net/url"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/BurntSushi/toml"

	"github.com/monbooru/monloader/internal/shared/apitoken"
	"github.com/monbooru/monloader/internal/shared/contract"
	"github.com/monbooru/monloader/internal/shared/desktop"
	"github.com/monbooru/monloader/internal/shared/fsx"
	"github.com/monbooru/monloader/internal/shared/logx"
)

type Config struct {
	// SetupDone gates the desktop first-run wizard; a file without the
	// key loads as true, so an upgrade skips it.
	SetupDone       bool             `toml:"setup_done"`
	Server          ServerConfig     `toml:"server"`
	Monbooru        MonbooruConfig   `toml:"monbooru"`
	Downloader      DownloaderConfig `toml:"downloader"`
	Tags            TagsConfig       `toml:"tags"`
	GalleryDL       GalleryDLConfig  `toml:"gallerydl"`
	Auth            AuthConfig       `toml:"auth"`
	Log             LogConfig        `toml:"log"`
	PTR             PTRConfig        `toml:"ptr"`
	Lookup          LookupConfig     `toml:"lookup"`
	Desktop         DesktopConfig    `toml:"desktop"`
	Sites           []Site           `toml:"sites"`
	TagOverrides    []TagOverride    `toml:"tag_overrides"`
	RatingOverrides []RatingOverride `toml:"rating_overrides"`
	HostLabels      []HostLabel      `toml:"host_labels"`
	RuleSets        []RuleSet        `toml:"rule_sets,omitempty"`
	Registry        RegistryConfig   `toml:"registry"`
}

// A rule set added from the registry: its rules are read from its copy in
// the config folder's rules/, with the edits applied.
type RuleSet struct {
	Name   string     `toml:"name"`
	On     bool       `toml:"on"`
	SHA256 string     `toml:"sha256"`
	Kept   bool       `toml:"kept,omitempty"`
	Seen   bool       `toml:"seen,omitempty"`
	Edits  []RuleEdit `toml:"edits,omitempty"`
}

// A RuleEdit names one rule of a set by kind, site and key: off, or
// another target for a rename or a drop.
type RuleEdit struct {
	Kind   string `toml:"kind"`
	Site   string `toml:"site"`
	Key    string `toml:"key"`
	Off    bool   `toml:"off,omitempty"`
	Rename string `toml:"rename,omitempty"`
	Drop   bool   `toml:"drop,omitempty"`
}

type RegistryConfig struct {
	ArchiveURL        string   `toml:"archive_url,omitempty"`
	WebURL            string   `toml:"web_url,omitempty"`
	CheckOnOpen       bool     `toml:"check_on_open"`
	CheckDaily        bool     `toml:"check_daily"`
	Install           bool     `toml:"install"`
	Credit            string   `toml:"credit,omitempty"`
	HFToken           string   `toml:"hf_token,omitempty"`
	DismissedDefaults []string `toml:"dismissed_defaults,omitempty"`
}

type ServerConfig struct {
	BindAddress string `toml:"bind_address"`
	BaseURL     string `toml:"base_url"`
	BooruName   string `toml:"name"`
	Theme       string `toml:"theme"`
}

type MonbooruConfig struct {
	APIURL   string `toml:"api_url"`
	APIToken string `toml:"api_token"`
	// Browser-facing, for links. Empty falls back to APIURL only when both
	// apps and the browser are on loopback: APIURL may name a host only
	// monloader resolves.
	WebURL         string `toml:"web_url"`
	DefaultGallery string `toml:"default_gallery"`
	// Pausing keeps the pairing on disk, so resuming needs no re-pair.
	Paused bool `toml:"paused,omitempty"`
}

// Unconfigured: monbooru refuses a push with no token, so a removed pairing
// counts as much as a blank address.
func (m MonbooruConfig) Unconfigured() bool { return m.APIURL == "" || m.APIToken == "" }

func (m MonbooruConfig) Held() bool { return m.Unconfigured() || m.Paused }

func (cfg *Config) MonbooruWebBase() string {
	if cfg.Monbooru.WebURL != "" {
		return strings.TrimRight(cfg.Monbooru.WebURL, "/")
	}
	if !loopbackURL(cfg.Monbooru.APIURL) || !desktop.IsLoopbackAddr(cfg.Server.BindAddress) {
		return ""
	}
	if cfg.Server.BaseURL != "" && !loopbackURL(cfg.Server.BaseURL) {
		return ""
	}
	return strings.TrimRight(cfg.Monbooru.APIURL, "/")
}

func loopbackURL(raw string) bool {
	u, err := url.Parse(raw)
	return err == nil && u.Host != "" && desktop.IsLoopbackAddr(u.Host)
}

type DownloaderConfig struct {
	Concurrency    int    `toml:"concurrency"`
	MaxItemsPerJob int    `toml:"max_items_per_job"`
	DefaultFolder  string `toml:"default_folder"`
	// 0 keeps a job until the ring's bound evicts it.
	HistoryRetentionDays int `toml:"history_retention_days"`
	// For a job that imported everything with no window left to fetch; 0
	// leaves it to HistoryRetentionDays.
	SuccessRetentionDays int `toml:"success_retention_days"`
}

type TagsConfig struct {
	// A deny list, so a category monbooru gains later is sent until
	// someone says otherwise.
	DropCategories []string `toml:"drop_categories,omitempty"`
	Blacklist      []string `toml:"blacklist,omitempty"`
	// Tag rules for every site and the PTR, read for a tag no rule of the
	// site's own profile matches.
	Rules map[string]string `toml:"rules,omitempty"`
}

func (d DownloaderConfig) HistoryRetention() time.Duration {
	return time.Duration(d.HistoryRetentionDays) * 24 * time.Hour
}

func (d DownloaderConfig) SuccessRetention() time.Duration {
	return time.Duration(d.SuccessRetentionDays) * 24 * time.Hour
}

// ConfigPath is rewritten by monloader; hand edits belong in RawConfig.
type GalleryDLConfig struct {
	BinaryPath   string  `toml:"binary_path"`
	ConfigPath   string  `toml:"config_path"`
	ArchivePath  string  `toml:"archive_path"`
	CookiesDir   string  `toml:"cookies_dir"`
	SleepRequest float64 `toml:"sleep_request"`
	RawConfig    string  `toml:"raw_config"`
	// gallery-dl's docs/supportedsites.md; empty uses the copy embedded
	// at the pinned version.
	SupportedSitesPath string `toml:"supportedsites_path"`
}

type AuthConfig struct {
	EnablePassword      bool          `toml:"enable_password"`
	PasswordHash        string        `toml:"password_hash"`
	SessionLifetimeDays int           `toml:"session_lifetime_days"`
	Tokens              apitoken.List `toml:"tokens,omitempty"`
}

const (
	ScopeRead  = contract.ScopeRead
	ScopeWrite = contract.ScopeWrite
)

var AllScopes = []string{ScopeRead, ScopeWrite}

func IsHexHash(s string, n int) bool {
	_, err := hex.DecodeString(s)
	return len(s) == n && err == nil
}

func IsHTTPURL(s string) bool {
	u, err := url.Parse(s)
	return err == nil && (u.Scheme == "http" || u.Scheme == "https") && u.Host != ""
}

// NormalizeURL lower-cases an http(s) scheme and host: url.Parse does the scheme
// for the check above, while gallery-dl's patterns see the string as typed and
// match case-sensitively. A fragment stays: some of its extractors match on one.
func NormalizeURL(s string) string {
	scheme, rest, ok := strings.Cut(s, "://")
	if !ok || (!strings.EqualFold(scheme, "http") && !strings.EqualFold(scheme, "https")) {
		return s
	}
	end := strings.IndexAny(rest, "/?#")
	if end < 0 {
		end = len(rest)
	}
	host := strings.LastIndex(rest[:end], "@") + 1
	return strings.ToLower(scheme) + "://" + rest[:host] + strings.ToLower(rest[host:end]) + rest[end:]
}

func IsRelativeFolder(s string) bool {
	return !strings.HasPrefix(s, "/") && !slices.Contains(strings.Split(s, "/"), "..")
}

type LogConfig struct {
	Level string `toml:"level"`
}

// DesktopConfig holds only the tray switch: start-at-login and the menu
// entry live where the platform reads them.
type DesktopConfig struct {
	Tray bool `toml:"tray"`
}

type PTRConfig struct {
	Enabled bool `toml:"enabled"`
	Paused  bool `toml:"paused,omitempty"`
	// Kept off /config: the index runs to tens of GB.
	DataPath   string  `toml:"data_path"`
	Address    string  `toml:"address"`
	AccessKey  string  `toml:"access_key"`
	FetchSleep float64 `toml:"fetch_sleep"`
	// The initial sync refuses to start with less free space than this.
	MinFreeGB int `toml:"min_free_gb"`
	// Seconds between contribution uploads.
	CommitSleep float64 `toml:"commit_sleep"`
}

// The PTR's published read-only key (hydrus docs, access_keys.html); not
// a secret.
const PublicAccessKey = "4a285629721ca442541ef2c15ea17d1f7f7578b0c3f4f5f2a05f8f0ab297786f"

func (p PTRConfig) EffectiveAccessKey() string {
	return cmp.Or(p.AccessKey, PublicAccessKey)
}

type LookupConfig struct {
	MinSimilarity int           `toml:"min_similarity"`
	Iqdb          LookupService `toml:"iqdb"`
	Saucenao      LookupService `toml:"saucenao"`
	// Images, not requests: only monloader knows how long a chain one
	// image walks. 0 refuses every scheduled lookup.
	ScheduledDailyBudget int `toml:"scheduled_daily_budget"`
}

// Order shares one number space with the sites' lookup_order; 0 never
// queries the service. iqdb signs in with the danbooru [[sites]]
// credentials, not APIKey.
type LookupService struct {
	Order  int    `toml:"order"`
	APIKey string `toml:"api_key,omitempty"`
	// Empty keeps the service's public endpoint.
	URL string `toml:"url,omitempty"`
}

// A new service also needs its LookupConfig field and a Service case.
var LookupServices = []string{contract.TrailIQDB, contract.TrailSauceNAO}

func (l *LookupConfig) Service(name string) *LookupService {
	switch name {
	case contract.TrailIQDB:
		return &l.Iqdb
	case contract.TrailSauceNAO:
		return &l.Saucenao
	}
	return nil
}

// Site's Name is the gallery-dl category, such as "gelbooru".
type Site struct {
	Name     string `toml:"name"`
	Username string `toml:"username"`
	// For username+password logins; the danbooru and e621 families sign
	// in with APIKey instead.
	Password string `toml:"password,omitempty"`
	APIKey   string `toml:"api_key"`
	UserID   string `toml:"user_id"`
	Gallery  string `toml:"gallery"`
	// Under the gallery; empty falls back to [downloader].default_folder.
	Folder string `toml:"folder,omitempty"`
	// Stamped as the source on this site's pushes; empty keeps the category.
	Label   string `toml:"label,omitempty"`
	Cookies string `toml:"cookies"`
	// Literal text or one of agentPresets; empty keeps the default.
	Agent string `toml:"user_agent,omitempty"`
	// Merged under extractor.<name>. Unlike a profile's options it may
	// hold secrets, so it is never shared.
	Options string `toml:"options,omitempty"`
	// 1 is first; 0 keeps the site out of the hash-lookup walk.
	LookupOrder int `toml:"lookup_order,omitempty"`
	// Adds to [tags].blacklist for this site. Here and not in the profile:
	// a preference, where a profile is a shareable fact about the site.
	Blacklist      []string `toml:"blacklist,omitempty"`
	DropCategories []string `toml:"drop_categories,omitempty"`
	Listed         bool     `toml:"listed,omitempty"`
}

// UserAgent is the operator's agent, else the account named as Danbooru asks
// of API clients; empty without either.
func (s *Site) UserAgent() string {
	return cmp.Or(s.Agent, s.accountAgent())
}

// HeaderAgent is UserAgent for a request gallery-dl does not make: only
// gallery-dl can expand a preset.
func (s *Site) HeaderAgent() string {
	if slices.Contains(agentPresets, s.Agent) {
		return s.accountAgent()
	}
	return s.UserAgent()
}

func (s *Site) accountAgent() string {
	if s.UserID == "" {
		return ""
	}
	return "monloader; user #" + s.UserID
}

// HasUserData ignores LookupOrder: the seeded chain gives untouched blocks one.
func (s *Site) HasUserData() bool {
	return s.Username != "" || s.Password != "" || s.APIKey != "" || s.UserID != "" ||
		s.Gallery != "" || s.Folder != "" || s.Label != "" || s.Cookies != "" || s.Agent != "" || s.Options != "" || len(s.Blacklist) > 0 || len(s.DropCategories) > 0
}

// SitePTR is the reserved [[sites]] and profile name holding the PTR's mappings
// and blacklist; gallery-dl has no extractor of that name.
const SitePTR = "ptr"

type TagOverride struct {
	Site string `toml:"site"`
	From string `toml:"from"`
	To   string `toml:"to"`
}

type RatingOverride TagOverride

type HostLabel struct {
	Host  string `toml:"host"`
	Label string `toml:"label"`
}

func Default() *Config {
	return &Config{
		Server: ServerConfig{
			BindAddress: "0.0.0.0:" + contract.PortMonloader,
			BaseURL:     "http://localhost:" + contract.PortMonloader,
		},
		Monbooru: MonbooruConfig{
			APIURL: "http://monbooru:" + contract.PortMonbooru,
		},
		Downloader: DownloaderConfig{
			Concurrency:          1,
			MaxItemsPerJob:       200,
			HistoryRetentionDays: 14,
			SuccessRetentionDays: 3,
		},
		GalleryDL: GalleryDLConfig{
			BinaryPath:   "gallery-dl",
			ConfigPath:   "/config/gallery-dl.json",
			ArchivePath:  "/config/gallery-dl-archive.sqlite",
			CookiesDir:   "/config/cookies",
			SleepRequest: 1.0,
		},
		Auth: AuthConfig{
			SessionLifetimeDays: 7,
		},
		Log: LogConfig{
			Level: "warn",
		},
		PTR: PTRConfig{
			DataPath:    "/ptr",
			Address:     "https://ptr.hydrus.network:45871",
			FetchSleep:  1.0,
			MinFreeGB:   90,
			CommitSleep: 1.0,
		},
		Lookup: LookupConfig{
			MinSimilarity:        defaultMinSimilarity,
			Iqdb:                 LookupService{Order: 2},
			Saucenao:             LookupService{Order: 3},
			ScheduledDailyBudget: defaultScheduledDailyBudget,
		},
		Desktop: DesktopConfig{
			Tray: true,
		},
		Sites:    append([]Site(nil), defaultLookupSites...),
		Registry: RegistryConfig{CheckOnOpen: true, CheckDaily: true, Install: true},
	}
}

// An exact copy scores near 100 and a wrong candidate far below.
const defaultMinSimilarity = 80

// Small on purpose: the free sites tolerate a trickle, and a library is
// swept over weeks anyway.
const defaultScheduledDailyBudget = 25

// danbooru leads for its tags and anonymous md5 search; gelbooru and
// rule34 need an API key, so the chain skips them until one is set.
var defaultLookupSites = []Site{
	{Name: "danbooru", LookupOrder: 1},
	{Name: "gelbooru", LookupOrder: 4},
	{Name: "rule34", LookupOrder: 5},
	{Name: "e621", LookupOrder: 6},
	{Name: "yandere", LookupOrder: 7},
	{Name: "konachan", LookupOrder: 8},
}

// A load re-seeds a missing default site, so dropping its block cannot
// remove it.
func DefaultChainSite(name string) bool {
	return slices.ContainsFunc(defaultLookupSites, func(s Site) bool { return s.Name == name })
}

// The walk seeded before the similarity services existed; a config still
// matching it was never customized.
var legacyLookupOrders = map[string]int{
	"danbooru": 1, "gelbooru": 2, "rule34": 3, "e621": 4, "yandere": 5, "konachan": 6,
}

// Relative on purpose: a moved folder or a new drive letter must not
// break the paths. The PTR folder stays unset for the desktop profile to
// create at start.
const portableDataDir = "data"

func portableDefaults(cfg *Config) {
	cfg.GalleryDL.ConfigPath = filepath.Join(portableDataDir, "gallery-dl.json")
	cfg.GalleryDL.ArchivePath = filepath.Join(portableDataDir, "gallery-dl-archive.sqlite")
	cfg.GalleryDL.CookiesDir = filepath.Join(portableDataDir, "cookies")
	cfg.PTR.DataPath = ""
}

// An empty file counts only for a portable install: the archives ship one
// as their marker.
func absent(path string, portable bool) (bool, error) {
	b, err := os.ReadFile(path)
	if os.IsNotExist(err) {
		return true, nil
	}
	if err != nil {
		return false, fmt.Errorf("reading config file: %w", err)
	}
	return portable && len(strings.TrimSpace(string(b))) == 0, nil
}

// binary_path is left alone: it names a command on PATH as often as a file.
func mapPaths(cfg *Config, base string, f func(path, base string) string) {
	cfg.GalleryDL.ConfigPath = f(cfg.GalleryDL.ConfigPath, base)
	cfg.GalleryDL.ArchivePath = f(cfg.GalleryDL.ArchivePath, base)
	cfg.GalleryDL.CookiesDir = f(cfg.GalleryDL.CookiesDir, base)
	cfg.GalleryDL.SupportedSitesPath = f(cfg.GalleryDL.SupportedSitesPath, base)
	cfg.PTR.DataPath = f(cfg.PTR.DataPath, base)
	for i := range cfg.Sites {
		cfg.Sites[i].Cookies = f(cfg.Sites[i].Cookies, base)
	}
}

func RelativizeIn(cfg *Config, base string) { mapPaths(cfg, base, fsx.RelIn) }

// Load applies seed only to a config it creates, so a container's volume layout
// is never rewritten. A non-empty base resolves the file's relative paths against
// it, so a portable install can move.
func Load(path, base string, seed func(*Config)) (*Config, error) {
	fresh, err := absent(path, base != "")
	if err != nil {
		return nil, err
	}
	if fresh {
		cfg := Default()
		if base != "" {
			portableDefaults(cfg)
		}
		if seed != nil {
			seed(cfg)
		}
		if writeErr := Save(cfg, path); writeErr != nil {
			return nil, fmt.Errorf("creating default config: %w", writeErr)
		}
	}

	cfg, unknown, err := decodeFile(path, base)
	if err != nil {
		return nil, err
	}
	if len(unknown) > 0 {
		logx.Warnf("config: ignoring unknown key(s) in %s, which the next settings save drops: %v", path, unknown)
	}
	applyEnvOverrides(cfg)
	if err := validate(cfg); err != nil {
		return nil, err
	}
	return cfg, nil
}

// A file predating scheduled_daily_budget gets the default: 0 refuses
// every scheduled lookup. One with no [lookup] predates the similarity
// services, which renumber an untouched walk or follow a custom one.
func seedLookupDefaults(cfg *Config, md toml.MetaData) {
	if !md.IsDefined("lookup", "scheduled_daily_budget") {
		cfg.Lookup.ScheduledDailyBudget = defaultScheduledDailyBudget
	}
	legacy := !slices.ContainsFunc(cfg.Sites, func(s Site) bool {
		return s.LookupOrder > 0 && legacyLookupOrders[s.Name] != s.LookupOrder
	})
	for _, d := range defaultLookupSites {
		if cfg.FindSite(d.Name) == nil {
			cfg.Sites = append(cfg.Sites, d)
		}
	}
	if md.IsDefined("lookup") {
		return
	}
	if legacy {
		for _, d := range defaultLookupSites {
			if s := cfg.FindSite(d.Name); s.LookupOrder > 0 {
				s.LookupOrder = d.LookupOrder
			}
		}
		cfg.Lookup.Iqdb.Order = 2
		cfg.Lookup.Saucenao.Order = 3
		return
	}
	highest := 0
	for _, s := range cfg.Sites {
		highest = max(highest, s.LookupOrder)
	}
	cfg.Lookup.Iqdb.Order = highest + 1
	cfg.Lookup.Saucenao.Order = highest + 2
}

// LoadFromFileIn skips the MONLOADER_* overrides: a save writes this layer,
// so an env value never lands in the file. Nor is it validated, since a key
// the environment supplies can be empty here. A caller must pass the base it
// loaded with, or a key the file omits takes the container default and a
// save writes it into the file.
func LoadFromFileIn(path, base string) (*Config, error) {
	cfg, _, err := decodeFile(path, base)
	return cfg, err
}

func decodeFile(path, base string) (*Config, []toml.Key, error) {
	var unknown []toml.Key
	cfg := Default()
	if base != "" {
		portableDefaults(cfg)
	}
	if _, err := os.Stat(path); err == nil {
		// Cleared so the file's entries replace the defaults rather than
		// merge into them.
		cfg.Sites = nil
		cfg.TagOverrides = nil
		cfg.RatingOverrides = nil
		cfg.HostLabels = nil
		cfg.Lookup = LookupConfig{}
		cfg.SetupDone = true
		md, err := toml.DecodeFile(path, cfg)
		if err != nil {
			return nil, nil, fmt.Errorf("parsing config file %q: %w", path, err)
		}
		seedLookupDefaults(cfg, md)
		unknown = md.Undecoded()
	} else if !os.IsNotExist(err) {
		return nil, nil, fmt.Errorf("checking config file: %w", err)
	}
	if base != "" {
		mapPaths(cfg, base, fsx.AbsIn)
	} else if wd, err := os.Getwd(); err == nil {
		mapPaths(cfg, wd, fsx.AbsIn)
	}
	return cfg, unknown, nil
}

func Save(cfg *Config, path string) error {
	return fsx.WriteDurable(path, func(f *os.File) error {
		if err := toml.NewEncoder(f).Encode(cfg); err != nil {
			return fmt.Errorf("encoding config: %w", err)
		}
		return nil
	})
}

// Every element type is a plain value except Token.Scopes, the Tags lists and rules
// and Site.Blacklist and DropCategories; a new slice or map inside one must be cloned here too.
func (cfg *Config) Clone() *Config {
	cp := *cfg
	cp.Sites = append([]Site(nil), cfg.Sites...)
	cp.TagOverrides = append([]TagOverride(nil), cfg.TagOverrides...)
	cp.RatingOverrides = append([]RatingOverride(nil), cfg.RatingOverrides...)
	cp.HostLabels = append([]HostLabel(nil), cfg.HostLabels...)
	cp.Tags.DropCategories = slices.Clone(cfg.Tags.DropCategories)
	cp.Tags.Blacklist = slices.Clone(cfg.Tags.Blacklist)
	cp.Tags.Rules = maps.Clone(cfg.Tags.Rules)
	cp.RuleSets = append([]RuleSet(nil), cfg.RuleSets...)
	for i := range cp.RuleSets {
		cp.RuleSets[i].Edits = slices.Clone(cp.RuleSets[i].Edits)
	}
	cp.Registry.DismissedDefaults = slices.Clone(cfg.Registry.DismissedDefaults)
	for i := range cp.Sites {
		cp.Sites[i].Blacklist = slices.Clone(cp.Sites[i].Blacklist)
		cp.Sites[i].DropCategories = slices.Clone(cp.Sites[i].DropCategories)
	}
	cp.Auth.Tokens = append(apitoken.List(nil), cfg.Auth.Tokens...)
	for i := range cp.Auth.Tokens {
		cp.Auth.Tokens[i].Scopes = slices.Clone(cp.Auth.Tokens[i].Scopes)
	}
	return &cp
}

func (cfg *Config) DropCategoriesFor(site string) []string {
	drop := slices.Clone(cfg.Tags.DropCategories)
	if s := cfg.FindSite(site); s != nil {
		for _, name := range s.DropCategories {
			if !slices.Contains(drop, name) {
				drop = append(drop, name)
			}
		}
	}
	return drop
}

func (cfg *Config) FindSite(name string) *Site {
	for i := range cfg.Sites {
		if cfg.Sites[i].Name == name {
			return &cfg.Sites[i]
		}
	}
	return nil
}

func (cfg *Config) RenameGallery(from, to string) int {
	moved := 0
	if cfg.Monbooru.DefaultGallery == from {
		cfg.Monbooru.DefaultGallery = to
		moved++
	}
	for i := range cfg.Sites {
		if cfg.Sites[i].Gallery == from {
			cfg.Sites[i].Gallery = to
			moved++
		}
	}
	return moved
}

type Secret struct {
	Name  string
	Value string
}

// A shorter value, such as a two-digit user id, would also blank out
// timestamps and post ids.
const minSecretLen = 6

// Every credential belongs here: gallery-dl's debug output carries
// request URLs, query-string keys included.
func (cfg *Config) Secrets() []Secret {
	out := make([]Secret, 0, len(cfg.Sites)*3+2)
	add := func(name, value string) {
		if value != "" {
			out = append(out, Secret{Name: name, Value: value})
		}
	}
	for _, s := range cfg.Sites {
		add(s.Name+".api_key", s.APIKey)
		add(s.Name+".password", s.Password)
		add(s.Name+".user_id", s.UserID)
		jsonStrings(s.Options, func(v string) { add(s.Name+".options", v) })
	}
	for _, name := range LookupServices {
		add("lookup."+name+".api_key", cfg.Lookup.Service(name).APIKey)
	}
	add("monbooru.api_token", cfg.Monbooru.APIToken)
	add("ptr.access_key", cfg.PTR.AccessKey)
	add("registry.hf_token", cfg.Registry.HFToken)
	jsonStrings(cfg.GalleryDL.RawConfig, func(v string) { add("gallerydl.raw_config", v) })
	return out
}

// Every string, whatever its key: cookies and tokens nest under arbitrary ones.
func jsonStrings(raw string, visit func(string)) {
	var doc any
	if json.Unmarshal([]byte(raw), &doc) != nil {
		return
	}
	var walk func(any)
	walk = func(v any) {
		switch t := v.(type) {
		case string:
			visit(t)
		case []any:
			for _, e := range t {
				walk(e)
			}
		case map[string]any:
			for _, e := range t {
				walk(e)
			}
		}
	}
	walk(doc)
}

func RedactSecrets(text string, secrets []Secret) (string, int) {
	removed := 0
	for _, s := range secrets {
		if len(s.Value) < minSecretLen {
			continue
		}
		removed += strings.Count(text, s.Value)
		text = strings.ReplaceAll(text, s.Value, "<redacted:"+s.Name+">")
	}
	return text, removed
}

func validateJSONObject(s, what string) error {
	s = strings.TrimSpace(s)
	if s == "" {
		return nil
	}
	var obj map[string]any
	if err := json.Unmarshal([]byte(s), &obj); err != nil {
		return fmt.Errorf("%s must be a JSON object: %w", what, err)
	}
	return nil
}

func ValidateRawConfig(s string) error { return validateJSONObject(s, "raw gallery-dl config") }

func ValidateSiteOptions(s string) error { return validateJSONObject(s, "site options") }

var agentPresets = []string{"+firefox", "+chrome", "+gallery-dl"}

// gallery-dl reads "browser" and "@name" as opening a browser and waiting on
// it, "auto" and an unknown "+" value as its default, and fails a request on
// a character outside latin-1.
func ValidateSiteAgent(s string) error {
	if s == "" || slices.Contains(agentPresets, s) {
		return nil
	}
	refused := s == "browser" || s == "auto" || strings.HasPrefix(s, "@") || strings.HasPrefix(s, "+") ||
		strings.ContainsFunc(s, func(r rune) bool { return r < 0x20 || r > 0x7e })
	if refused {
		return fmt.Errorf("user agent %q must be plain ASCII text or one of %s", s, strings.Join(agentPresets, ", "))
	}
	return nil
}

const bindAddressEnv = "MONLOADER_SERVER_BIND_ADDRESS"

// BindPinned names the variable that sets server.bind_address, while it is
// set.
func BindPinned() string {
	if os.Getenv(bindAddressEnv) == "" {
		return ""
	}
	return bindAddressEnv
}

func applyEnvOverrides(cfg *Config) {
	envOverride(bindAddressEnv, &cfg.Server.BindAddress, parseString)
	envOverride("MONLOADER_SERVER_BASE_URL", &cfg.Server.BaseURL, parseString)
	envOverride("MONLOADER_MONBOORU_API_URL", &cfg.Monbooru.APIURL, parseString)
	envOverride("MONLOADER_MONBOORU_API_TOKEN", &cfg.Monbooru.APIToken, parseString)
	envOverride("MONLOADER_MONBOORU_WEB_URL", &cfg.Monbooru.WebURL, parseString)
	envOverride("MONLOADER_MONBOORU_DEFAULT_GALLERY", &cfg.Monbooru.DefaultGallery, parseString)
	envOverride("MONLOADER_DOWNLOADER_DEFAULT_FOLDER", &cfg.Downloader.DefaultFolder, parseString)
	envOverride("MONLOADER_GALLERYDL_BINARY_PATH", &cfg.GalleryDL.BinaryPath, parseString)
	envOverride("MONLOADER_GALLERYDL_CONFIG_PATH", &cfg.GalleryDL.ConfigPath, parseString)
	envOverride("MONLOADER_GALLERYDL_ARCHIVE_PATH", &cfg.GalleryDL.ArchivePath, parseString)
	envOverride("MONLOADER_GALLERYDL_COOKIES_DIR", &cfg.GalleryDL.CookiesDir, parseString)
	envOverride("MONLOADER_GALLERYDL_SUPPORTEDSITES_PATH", &cfg.GalleryDL.SupportedSitesPath, parseString)
	envOverride("MONLOADER_AUTH_PASSWORD_HASH", &cfg.Auth.PasswordHash, parseString)
	envOverride("MONLOADER_LOG_LEVEL", &cfg.Log.Level, parseString)
	envOverride("MONLOADER_PTR_DATA_PATH", &cfg.PTR.DataPath, parseString)
	envOverride("MONLOADER_PTR_ADDRESS", &cfg.PTR.Address, parseString)
	envOverride("MONLOADER_PTR_ACCESS_KEY", &cfg.PTR.AccessKey, parseString)
	envOverride("MONLOADER_LOOKUP_SAUCENAO_API_KEY", &cfg.Lookup.Saucenao.APIKey, parseString)
	envOverride("MONLOADER_LOOKUP_IQDB_URL", &cfg.Lookup.Iqdb.URL, parseString)
	envOverride("MONLOADER_LOOKUP_SAUCENAO_URL", &cfg.Lookup.Saucenao.URL, parseString)
	envOverride("MONLOADER_DOWNLOADER_CONCURRENCY", &cfg.Downloader.Concurrency, strconv.Atoi)
	envOverride("MONLOADER_DOWNLOADER_MAX_ITEMS_PER_JOB", &cfg.Downloader.MaxItemsPerJob, strconv.Atoi)
	envOverride("MONLOADER_DOWNLOADER_HISTORY_RETENTION_DAYS", &cfg.Downloader.HistoryRetentionDays, strconv.Atoi)
	envOverride("MONLOADER_DOWNLOADER_SUCCESS_RETENTION_DAYS", &cfg.Downloader.SuccessRetentionDays, strconv.Atoi)
	envOverride("MONLOADER_PTR_MIN_FREE_GB", &cfg.PTR.MinFreeGB, strconv.Atoi)
	envOverride("MONLOADER_LOOKUP_MIN_SIMILARITY", &cfg.Lookup.MinSimilarity, strconv.Atoi)
	envOverride("MONLOADER_GALLERYDL_SLEEP_REQUEST", &cfg.GalleryDL.SleepRequest, parseFloat)
	envOverride("MONLOADER_PTR_FETCH_SLEEP", &cfg.PTR.FetchSleep, parseFloat)
	envOverride("MONLOADER_PTR_COMMIT_SLEEP", &cfg.PTR.CommitSleep, parseFloat)
	envOverride("MONLOADER_AUTH_ENABLE_PASSWORD", &cfg.Auth.EnablePassword, strconv.ParseBool)
	envOverride("MONLOADER_PTR_ENABLED", &cfg.PTR.Enabled, strconv.ParseBool)
}

func envOverride[T any](env string, dst *T, parse func(string) (T, error)) {
	raw := os.Getenv(env)
	if raw == "" {
		return
	}
	v, err := parse(raw)
	if err != nil {
		logx.Warnf("config: ignoring %s=%q: %v", env, raw, err)
		return
	}
	*dst = v
}

func parseString(v string) (string, error) { return v, nil }

func parseFloat(v string) (float64, error) { return strconv.ParseFloat(v, 64) }

func validate(cfg *Config) error {
	if cfg.Server.BindAddress == "" {
		return fmt.Errorf("server.bind_address must not be empty")
	}
	if !strings.Contains(cfg.Server.BindAddress, ":") {
		return fmt.Errorf("server.bind_address %q is not a valid host:port", cfg.Server.BindAddress)
	}
	// An empty hash would let the password-update handler skip its
	// current-password check.
	if cfg.Auth.EnablePassword && strings.TrimSpace(cfg.Auth.PasswordHash) == "" {
		return fmt.Errorf("auth.enable_password is true but auth.password_hash is empty - " +
			"run `monloader -hash-password 'your-password'` and paste the result into monloader.toml")
	}
	if cfg.Auth.EnablePassword {
		h := strings.TrimSpace(cfg.Auth.PasswordHash)
		if !strings.HasPrefix(h, "$2a$") && !strings.HasPrefix(h, "$2b$") && !strings.HasPrefix(h, "$2y$") {
			return fmt.Errorf("auth.password_hash does not look like a bcrypt hash - " +
				"run `monloader -hash-password 'your-password'` and paste the result into monloader.toml")
		}
	}
	cfg.Downloader.Concurrency = max(cfg.Downloader.Concurrency, 1)
	if cfg.Downloader.MaxItemsPerJob <= 0 {
		cfg.Downloader.MaxItemsPerJob = 200
	}
	cfg.Downloader.HistoryRetentionDays = max(cfg.Downloader.HistoryRetentionDays, 0)
	cfg.Downloader.SuccessRetentionDays = max(cfg.Downloader.SuccessRetentionDays, 0)
	cfg.GalleryDL.SleepRequest = max(cfg.GalleryDL.SleepRequest, 0)
	if cfg.Auth.SessionLifetimeDays <= 0 {
		cfg.Auth.SessionLifetimeDays = 7
	}
	if cfg.Log.Level == "" {
		cfg.Log.Level = "warn"
	}
	cfg.PTR.CommitSleep = max(cfg.PTR.CommitSleep, 0)
	cfg.PTR.FetchSleep = max(cfg.PTR.FetchSleep, 0)
	if cfg.PTR.Enabled && strings.TrimSpace(cfg.PTR.DataPath) == "" {
		return fmt.Errorf("ptr.enabled is true but ptr.data_path is empty")
	}
	if cfg.Lookup.MinSimilarity < 1 || cfg.Lookup.MinSimilarity > 100 {
		cfg.Lookup.MinSimilarity = defaultMinSimilarity
	}
	cfg.Lookup.Iqdb.Order = max(cfg.Lookup.Iqdb.Order, 0)
	cfg.Lookup.Saucenao.Order = max(cfg.Lookup.Saucenao.Order, 0)
	cfg.Lookup.ScheduledDailyBudget = max(cfg.Lookup.ScheduledDailyBudget, 0)
	for _, name := range LookupServices {
		// The request carries the service's credentials in its query.
		if raw := cfg.Lookup.Service(name).URL; raw != "" {
			if u, err := url.Parse(raw); err != nil || u.Scheme != "https" || u.Host == "" {
				return fmt.Errorf("lookup.%s.url %q must be an absolute https URL", name, raw)
			}
		}
	}
	for _, site := range cfg.Sites {
		if err := ValidateSiteAgent(site.Agent); err != nil {
			return fmt.Errorf("sites.%s.user_agent: %w", site.Name, err)
		}
	}
	return nil
}

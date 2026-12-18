package contract

import (
	"regexp"
	"slices"
)

const CodeInstallNotAllowed = "install_not_allowed"

const (
	InstallInstalled = "installed"
	InstallPartial   = "partial"
	InstallFailing   = "failing"
	InstallWaiting   = "waiting"
	InstallRunning   = "running"
	InstallStopped   = "stopped"
)

const (
	WorkerOnline  = "online"
	WorkerOffline = "offline"
	WorkerPaused  = "paused"
	WorkerAsleep  = "asleep"
)

// ReasonWithdrawn is the reason an install state gives a plugin or a model
// monbooru turned off because the registry's manifest withdraws it.
const ReasonWithdrawn = "withdrawn by the registry"

type InstallTheme struct {
	Name    string `json:"name"`
	Builtin bool   `json:"builtin"`
	Active  bool   `json:"active"`
	SHA256  string `json:"sha256,omitempty"`
}

type InstallPlugin struct {
	Name   string `json:"name"`
	State  string `json:"state"`
	Reason string `json:"reason,omitempty"`
}

// PluginAsset is one platform's build of a plugin, as the registry lists it.
type PluginAsset struct {
	URL    string `json:"url"`
	Size   int64  `json:"size"`
	SHA256 string `json:"sha256"`
}

type InstallModel struct {
	Name    string `json:"name"`
	State   string `json:"state"`
	Reason  string `json:"reason,omitempty"`
	Enabled bool   `json:"enabled"`
}

type InstallCheck struct {
	OK     bool   `json:"ok"`
	Reason string `json:"reason,omitempty"`
}

var pluginName = regexp.MustCompile(`^[a-z0-9][a-z0-9_-]{0,31}$`)

var reservedPluginNames = []string{AppMonbooru, AppMonloader, "api", "default"}

// ValidPluginName is the registry's name rule; a reserved name passes it.
func ValidPluginName(name string) bool { return pluginName.MatchString(name) }

// ReservedPluginName is a name the apps or their routes already hold.
func ReservedPluginName(name string) bool { return slices.Contains(reservedPluginNames, name) }

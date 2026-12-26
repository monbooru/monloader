package main

import (
	"os"
	"path/filepath"

	appconfig "github.com/monbooru/moncore/app/config"
	"github.com/monbooru/moncore/desktop"
	"github.com/monbooru/moncore/logx"
	"github.com/monbooru/monloader/internal/config"
	"github.com/monbooru/monwire"
)

const appName = "monloader"

// Stamped "true" at link time (-X) by the desktop artifacts.
var defaultDesktop string

func desktopSeed(l desktop.Layout) func(*config.Config) {
	return func(cfg *config.Config) {
		localSeed(cfg)
		// The container's /ptr means nothing on a desktop; the folder is
		// created at start.
		cfg.PTR.DataPath = ""
		cfg.PTR.Enabled = false
		// A desktop bug report carries only the log, which warn leaves empty.
		cfg.Log.Level = "info"
		// A portable install keeps the config package's relative paths:
		// OS-native ones would pin the folder to the machine it was first
		// run on.
		if l.Portable {
			return
		}
		// The config directory holds only what the operator writes;
		// cookies go with the data.
		cfg.GalleryDL.ConfigPath = filepath.Join(l.DataDir, "gallery-dl.json")
		cfg.GalleryDL.ArchivePath = filepath.Join(l.DataDir, "gallery-dl-archive.sqlite")
		cfg.GalleryDL.CookiesDir = filepath.Join(l.DataDir, "cookies")
	}
}

// Loopback outside a container: a wildcard bind would put a downloader
// with no password in front of the whole LAN.
func localSeed(cfg *config.Config) {
	cfg.Server.BindAddress = "127.0.0.1:" + monwire.PortMonloader
	cfg.Server.BaseURL = "http://localhost:" + monwire.PortMonloader
	cfg.Monbooru.APIURL = "http://127.0.0.1:" + monwire.PortMonbooru
}

// Absolute, so a service unit's working directory cannot move the paths
// later. The PTR folder is named, not created: the sync refusing a
// missing one is what tells an operator the disk is not mounted.
func hostSeed(configPath string) func(*config.Config) {
	dir := filepath.Dir(configPath)
	if abs, err := filepath.Abs(dir); err == nil {
		dir = abs
	}
	return func(cfg *config.Config) {
		localSeed(cfg)
		cfg.GalleryDL.ConfigPath = filepath.Join(dir, "gallery-dl.json")
		cfg.GalleryDL.ArchivePath = filepath.Join(dir, "gallery-dl-archive.sqlite")
		cfg.GalleryDL.CookiesDir = filepath.Join(dir, "cookies")
		cfg.PTR.DataPath = filepath.Join(dir, "ptr")
	}
}

// Created, not only named: the sync refuses a missing folder. Saved too:
// a start refuses a config with the sync on and no path.
func ptrFolder(cfg *appconfig.Provider[config.Config], configPath, dataDir string) {
	if cfg.Current().PTR.DataPath != "" {
		return
	}
	dir := filepath.Join(dataDir, "ptr")
	if err := os.MkdirAll(dir, 0o755); err != nil {
		logx.Warnf("could not create the ptr folder %s: %v", dir, err)
		return
	}
	if err := cfg.Update(func(c *config.Config) error { c.PTR.DataPath = dir; return nil }); err != nil {
		logx.Warnf("could not record the ptr folder in %s: %v", configPath, err)
	}
}

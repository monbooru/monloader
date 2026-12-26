package web

import (
	"fmt"
	"path/filepath"

	"github.com/monbooru/monloader/internal/config"
	"github.com/monbooru/monwire"
)

// The request names a kind, never a path, so no operator string reaches
// the launcher.
var openFolderKinds = []string{"config", "logs", "cookies", "ptr"}

// The bool is whether monloader owns the folder and may create it; the
// PTR index is the operator's.
func (s *Server) desktopFolder(kind string) (string, bool) {
	cfg := s.Conf.Current()
	switch kind {
	case "config":
		return filepath.Dir(s.ConfigPath), true
	case "logs":
		return s.LogDir, true
	case "cookies":
		return cfg.GalleryDL.CookiesDir, true
	case "ptr":
		if cfg.PTR.DataPath != "" {
			return cfg.PTR.DataPath, false
		}
	}
	return "", false
}

// Restart carries one too: it ends the queue exactly as a stop does.
func (s *Server) desktopStopWarning() string {
	running, queued := s.queue.InFlight()
	switch total := running + queued; total {
	case 0:
		return ""
	case 1:
		return "This cancels 1 job. You can retry it from the queue."
	default:
		return fmt.Sprintf("This cancels %d jobs. You can retry them from the queue.", total)
	}
}

// stopping words the page a stop or a restart leaves, and its log line,
// with the jobs it cancels.
func (s *Server) stopping(restart bool) (hint, note string) {
	running, queued := s.queue.InFlight()
	note = fmt.Sprintf(" (%d running, %d queued)", running, queued)
	inFlight := running + queued
	if inFlight == 0 {
		return "", note
	}
	were := fmt.Sprintf("%d jobs were", inFlight)
	if inFlight == 1 {
		were = "1 job was"
	}
	if restart {
		return fmt.Sprintf("This page will reload automatically. %s canceled, retry from the queue.", were), note
	}
	return fmt.Sprintf("%s canceled. You can retry from the queue next time.", were), note
}

// config.Default is the container's service name; a desktop pair talks
// over loopback.
func (s *Server) monbooruAPIHint() string {
	if s.Desktop {
		return "http://127.0.0.1:" + monwire.PortMonbooru
	}
	return config.Default().Monbooru.APIURL
}

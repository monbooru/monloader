package gdl

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"runtime"
	"strings"
	"time"

	"github.com/monbooru/monloader/internal/shared/desktop"
	"github.com/monbooru/monloader/internal/shared/fsx"

	"github.com/monbooru/monloader/internal/config"
	"github.com/monbooru/monloader/internal/shared/logx"
)

// A managed install only shadows the bundled binary, the fallback a revert
// returns to. It is upstream's one-file build where one exists and a pip venv
// elsewhere, so an architecture upstream skips can still upgrade.

const managedDirName = "gallery-dl"

var defaultGDL = config.Default().GalleryDL

// The version reaches pip and a download URL, so only a plain release
// number passes. A nightly's date tag has the same shape.
var managedVersionRE = regexp.MustCompile(`^[0-9]+(\.[0-9]+){1,3}$`)

func ValidVersion(v string) bool { return managedVersionRE.MatchString(v) }

type InstallProgress func(step string, percent int)

var pypiJSONURL = "https://pypi.org/pypi/gallery-dl/json"

// The fetches run inside the settings request, and the server sets no
// WriteTimeout, so an unanswered connection would hang that POST.
var releaseMetaClient = &http.Client{Timeout: 30 * time.Second}

func ManagedRoot(stateDir string) string {
	return filepath.Join(stateDir, managedDirName)
}

// A venv from before the one-file builds still counts, unless a python
// upgrade removed the interpreter it links to: then the bundled pin must
// answer.
func ManagedBinary(root string) string {
	if root == "" {
		return ""
	}
	if p := filepath.Join(root, standaloneName()); desktop.IsFile(p) {
		return p
	}
	venv := filepath.Join(root, "venv")
	if _, err := os.Stat(venvExe(venv, "python3")); err != nil {
		return ""
	}
	p := venvExe(venv, "gallery-dl")
	if _, err := os.Stat(p); err != nil {
		return ""
	}
	return p
}

func standaloneName() string {
	if runtime.GOOS == "windows" {
		return "gallery-dl.exe"
	}
	return "gallery-dl"
}

func venvExe(venv, name string) string {
	if runtime.GOOS == "windows" {
		if name == "python3" {
			name = "python"
		}
		return filepath.Join(venv, "Scripts", name+".exe")
	}
	return filepath.Join(venv, "bin", name)
}

// ManagedInstalled counts a broken or outranked install too, so the panel
// can still revert it.
func ManagedInstalled(root string) bool {
	if root == "" {
		return false
	}
	if desktop.IsFile(filepath.Join(root, standaloneName())) {
		return true
	}
	_, err := os.Stat(filepath.Join(root, "venv"))
	return err == nil
}

func ManagedActive(cfg *config.Config, root string) bool {
	return cfg.GalleryDL.BinaryPath == defaultGDL.BinaryPath && ManagedBinary(root) != ""
}

// The default binary_path is resolved here, never rewritten in the
// config: ManagedActive compares against the default string, so a rewrite
// would reclassify every config.
func EffectiveBinary(cfg *config.Config, root string) string {
	if cfg.GalleryDL.BinaryPath != defaultGDL.BinaryPath {
		return cfg.GalleryDL.BinaryPath
	}
	if p := ManagedBinary(root); p != "" {
		return p
	}
	if p := desktop.BundledTool("gallery-dl"); p != "" {
		return p
	}
	return cfg.GalleryDL.BinaryPath
}

func EffectiveSupportedSitesPath(cfg *config.Config, root string) string {
	if cfg.GalleryDL.SupportedSitesPath == defaultGDL.SupportedSitesPath && ManagedActive(cfg, root) {
		p := filepath.Join(root, "supportedsites.md")
		if _, err := os.Stat(p); err == nil {
			return p
		}
	}
	return cfg.GalleryDL.SupportedSitesPath
}

func BinaryVersion(ctx context.Context, path string) string {
	cmd := exec.CommandContext(ctx, path, "--version")
	killGroupOnCancel(cmd)
	desktop.HideConsole(cmd)
	out, err := cmd.Output()
	if err != nil {
		return ""
	}
	return strings.TrimSpace(string(out))
}

func LatestVersion(ctx context.Context) (string, error) {
	body, err := fetch(ctx, pypiJSONURL, 1<<20)
	if err != nil {
		return "", err
	}
	var doc struct {
		Info struct {
			Version string `json:"version"`
		} `json:"info"`
	}
	if err := json.Unmarshal(body, &doc); err != nil {
		return "", fmt.Errorf("parsing the pypi answer: %w", err)
	}
	if !managedVersionRE.MatchString(doc.Info.Version) {
		return "", fmt.Errorf("pypi reported an unexpected version %q", doc.Info.Version)
	}
	return doc.Info.Version, nil
}

// An install that leaves no runnable binary is removed: a failure may
// fall back to the bundled binary but never shadow it with a broken one.
func InstallManaged(ctx context.Context, stateDir, version string, progress InstallProgress) error {
	if !ValidVersion(version) {
		return fmt.Errorf("%q is not a release number like 1.32.9 or a nightly like 2026.11.12", version)
	}
	report := func(step string, percent int) {
		if progress != nil {
			progress(step, percent)
		}
	}
	root := ManagedRoot(stateDir)
	// A bundled archive run with -desktop=false keeps its own gallery-dl
	// binary at this path.
	if fi, err := os.Stat(root); err == nil && !fi.IsDir() {
		return fmt.Errorf("%s is the bundled gallery-dl, not a directory; set gallerydl.binary_path to install elsewhere", root)
	}
	report("resolving the release", 5)

	installed := ""
	sitesURL := "https://raw.githubusercontent.com/mikf/gallery-dl/v" + version + "/docs/supportedsites.md"
	asset, ok := standaloneAssets[runtime.GOOS+"/"+runtime.GOARCH]
	if IsNightly(version) {
		nightly, err := nightlyAsset()
		if err != nil {
			return err
		}
		if installed, sitesURL, err = installNightly(ctx, root, version, nightly, report); err != nil {
			removeIfUnrunnable(root)
			return fmt.Errorf("could not install gallery-dl %s: %s", ReleaseLabel(version), err)
		}
	} else if ok {
		path, err := installStandalone(ctx, root, version, asset, report)
		switch {
		case err == nil:
			installed = path
		case errors.Is(err, errNoAsset):
			ok = false
		default:
			removeIfUnrunnable(root)
			return fmt.Errorf("could not install gallery-dl %s: %s", version, err)
		}
	}
	if installed == "" && !ok {
		var err error
		if installed, err = installVenv(ctx, root, version, report); err != nil {
			return err
		}
	}

	report("checking the new binary", 80)
	if !runnable(installed) {
		os.RemoveAll(root)
		return fmt.Errorf("the installed gallery-dl does not run; removed it, the bundled binary is active again")
	}
	if err := dropOtherInstall(root, installed); err != nil {
		return fmt.Errorf("gallery-dl %s is installed, but the earlier build could not be removed and still runs: %v", ReleaseLabel(version), err)
	}
	report("fetching the site list", 88)
	fetchManagedSupportedSites(ctx, root, version, sitesURL)
	return nil
}

func dropOtherInstall(root, installed string) error {
	standalone := filepath.Join(root, standaloneName())
	if installed == standalone {
		return os.RemoveAll(filepath.Join(root, "venv"))
	}
	if err := os.Remove(standalone); err != nil && !os.IsNotExist(err) {
		return err
	}
	return nil
}

// Windows installs often lack the python3 alias.
func hostPython() string {
	for _, name := range []string{"python3", "python"} {
		if p, err := exec.LookPath(name); err == nil {
			return p
		}
	}
	return ""
}

func installVenv(ctx context.Context, root, version string, report InstallProgress) (string, error) {
	python := hostPython()
	if python == "" {
		return "", fmt.Errorf("gallery-dl publishes no build for %s/%s, and installing one needs python3, which is not on PATH",
			runtime.GOOS, runtime.GOARCH)
	}
	venv := filepath.Join(root, "venv")
	binary := venvExe(venv, "gallery-dl")
	if _, err := os.Stat(venvExe(venv, "pip")); err != nil {
		report("creating the python environment", 5)
		if err := os.MkdirAll(root, 0o755); err != nil {
			return "", err
		}
		cmd := exec.CommandContext(ctx, python, "-m", "venv", venv)
		killGroupOnCancel(cmd)
		desktop.HideConsole(cmd)
		if out, err := cmd.CombinedOutput(); err != nil {
			removeIfUnrunnable(root)
			return "", fmt.Errorf("creating the venv: %v: %s", err, outputTail(out))
		}
	}
	if err := runPip(ctx, venv, version, report); err != nil {
		removeIfUnrunnable(root)
		return "", fmt.Errorf("pip could not install %s: %s", version, err)
	}
	return binary, nil
}

// A failed upgrade usually leaves the previous install working; only an
// unrunnable one goes.
func removeIfUnrunnable(root string) {
	if p := ManagedBinary(root); p != "" && runnable(p) {
		return
	}
	os.RemoveAll(root)
}

// Its own context: the install's may be what just expired, and a probe on a
// dead context reads a good binary as broken.
func runnable(path string) bool {
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	return BinaryVersion(ctx, path) != ""
}

// Wheels only: an sdist would run its build script during the install,
// and gallery-dl and its dependencies all publish wheels.
func runPip(ctx context.Context, venv, version string, report InstallProgress) error {
	cmd := exec.CommandContext(ctx, venvExe(venv, "pip"),
		"install", "--no-cache-dir", "--only-binary", ":all:", "gallery-dl=="+version)
	killGroupOnCancel(cmd)
	desktop.HideConsole(cmd)
	stdout, err := cmd.StdoutPipe()
	if err != nil {
		return err
	}
	var stderr bytes.Buffer
	cmd.Stderr = &stderr
	if err := cmd.Start(); err != nil {
		return err
	}
	report("downloading gallery-dl "+version, 20)
	var lastLine string
	wheels := 0
	scan := bufio.NewScanner(stdout)
	for scan.Scan() {
		line := strings.TrimSpace(scan.Text())
		switch {
		case line == "":
		case strings.HasPrefix(line, "Downloading "):
			wheels++
			report("downloading gallery-dl "+version, min(60, 20+8*wheels))
		case strings.HasPrefix(line, "Installing collected packages"):
			report("installing", 70)
		}
		if line != "" {
			lastLine = line
		}
	}
	// An over-long line stops the scanner, and pip then blocks on a full pipe.
	_, _ = io.Copy(io.Discard, stdout)
	if err := cmd.Wait(); err != nil {
		if stderr.Len() == 0 {
			stderr.WriteString(lastLine)
		}
		return errors.New(outputTail(stderr.Bytes()))
	}
	return nil
}

func RevertManaged(stateDir string) error {
	return os.RemoveAll(ManagedRoot(stateDir))
}

// The real file is a few hundred KB; the cap protects the state volume it
// lands on.
const maxSupportedSitesBytes int64 = 4 << 20

// On failure an older copy is removed rather than left describing another
// release. An empty url is a build whose source commit is unknown.
func fetchManagedSupportedSites(ctx context.Context, root, version, url string) {
	dst := filepath.Join(root, "supportedsites.md")
	fail := func(reason string) {
		os.Remove(dst)
		logx.Warnf("gdl: supportedsites for %s unavailable (%s); site names seed from the bundled copy", version, reason)
	}
	if url == "" {
		fail("the build names no commit")
		return
	}
	body, err := fetch(ctx, url, maxSupportedSitesBytes+1)
	if err != nil {
		fail(err.Error())
		return
	}
	if int64(len(body)) > maxSupportedSitesBytes {
		fail("the site list is larger than expected")
		return
	}
	if err := fsx.WriteFile(dst, body); err != nil {
		fail(err.Error())
	}
}

// The last line is pip's actual error; the cut walks back to a rune
// boundary since pip's errors carry paths.
func outputTail(out []byte) string {
	lines := strings.Split(strings.TrimSpace(string(out)), "\n")
	for i := len(lines) - 1; i >= 0; i-- {
		if l := strings.TrimSpace(lines[i]); l != "" {
			if len(l) > 300 {
				l = strings.ToValidUTF8(l[:300], "") + "..."
			}
			return l
		}
	}
	return "no output"
}

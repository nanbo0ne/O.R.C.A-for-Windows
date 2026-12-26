package main

import (
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"time"

	"github.com/nanbo0ne/O.R.C.A-for-Windows/internal/config"
)

const (
	studioPreviewChannel     = "studio-preview"
	studioPreviewExecutable  = "OrcaStudio.exe"
	studioPreviewTitle       = "O.R.C.A. Studio"
	studioPreviewWindowClass = "OrcaStudioPreviewWindow"
	studioPreviewInstanceID  = singleInstanceID + ".studio-preview"
	studioPreviewData        = "Studio-Data"
	studioPreviewMarker      = ".orca-studio-preview"
	studioPreviewOwner       = "orca-studio-preview/v1\n"
)

var studioPreviewRoot string
var studioPreviewRestartEnv []string

func studioPreviewEnabled() bool { return channel == studioPreviewChannel }

// A preview must never fall through to main's stable defaults, even when
// started directly, relaunched by RestartApp, or built with missing wiring.
// The existing build-info probe stays read-only and never opens a profile.
func init() {
	if !studioPreviewEnabled() {
		// Also fail closed when the output name was set but -X was omitted.
		if runtime.GOOS == "windows" && strings.EqualFold(filepath.Base(os.Args[0]), studioPreviewExecutable) {
			println("OrcaStudio.exe requires the studio-preview channel")
			os.Exit(2)
		}
		return
	}
	if err := startStudioPreview(); err != nil {
		println("Studio preview startup error:", err.Error())
		os.Exit(2)
	}
}

func startStudioPreview() error {
	if runtime.GOOS != "windows" {
		return errors.New("Studio preview requires Windows")
	}
	exe, err := os.Executable()
	if err != nil {
		return err
	}
	if !strings.EqualFold(filepath.Base(exe), studioPreviewExecutable) {
		return errors.New("unexpected Studio executable name")
	}
	dir := filepath.Dir(exe)
	lock := singleInstanceLock(nil)
	if lock == nil || lock.UniqueId != studioPreviewInstanceID || lock.OnSecondInstanceLaunch == nil ||
		browserWindowClass() != studioPreviewWindowClass || desktopTitle("windows") != studioPreviewTitle ||
		browserPreviewWebviewDataPath() != filepath.Join(dir, studioPreviewData, "Local", "WebView2") ||
		disabledDesktopUpdateReason() == "" {
		return errors.New("incomplete Studio single-instance, window, WebView2 or update wiring")
	}
	if slices.Contains(os.Args[1:], buildInfoJSONArg) {
		return nil
	}
	// Wait for the old process to close its WebView and files before checking
	// the data tree. main's normal argument parser then sees no second wait.
	var wait time.Duration
	os.Args, wait = consumeRestartWaitArg(os.Args)
	time.Sleep(wait)
	return initializeStudioPreviewAt(dir)
}

func studioPreviewWebviewDataPath() string {
	root := studioPreviewRoot
	if root == "" {
		exe, err := os.Executable()
		if err != nil || !studioPreviewEnabled() {
			return ""
		}
		root = filepath.Join(filepath.Dir(exe), studioPreviewData)
	}
	return filepath.Join(root, "Local", "WebView2")
}

func initializeStudioPreviewAt(dir string) error {
	if !studioPreviewEnabled() || studioPreviewRoot != "" || config.IsolatedProfileEnabled() {
		return errors.New("cannot enter or switch the Studio profile")
	}
	// This helper only builds a fresh Windows environment and rejects UNC
	// and remote drives. It neither enables QA nor touches the QA profile.
	env, err := qaPlatformEnvironment(dir)
	if err != nil {
		return err
	}
	if err := validateQADirectory(dir); err != nil {
		return err
	}
	root := filepath.Join(dir, studioPreviewData)
	for _, key := range []string{"APPDATA", "USERPROFILE", "LOCALAPPDATA"} {
		base := os.Getenv(key)
		rel, relErr := filepath.Rel(root, base)
		if !filepath.IsAbs(base) || relErr == nil && filepath.IsLocal(rel) {
			return errors.New("cannot identify the original Windows profile")
		}
	}
	if err := rejectQAProfileOverlap(dir); err != nil {
		return fmt.Errorf("Studio profile overlaps product data: %w", err)
	}
	for _, name := range []string{"orca", "deepseek-orca", "O.R.C.A", "ORCA beta", "O.R.C.A Browser Preview"} {
		rel, err := filepath.Rel(filepath.Join(os.Getenv("LOCALAPPDATA"), name), dir)
		if err == nil && filepath.IsLocal(rel) {
			return errors.New("Studio cannot run inside product-local data")
		}
	}
	// Freeze discovery exclusions before creating any files or redirecting
	// the Windows environment. In particular, reject project .orca trees.
	if err := config.SetIsolatedProfileHome(root); err != nil {
		return err
	}
	defer func() {
		if studioPreviewRoot == "" {
			_ = config.SetIsolatedProfileHome("")
		}
	}()
	if !betaRuntimePathAllowed(dir) {
		return errors.New("Studio requires its own portable directory")
	}
	for _, name := range []string{betaExecutable, "OrcaBrowserPreview.exe", "uninstall.exe", "QA-Data"} {
		if _, err := os.Lstat(filepath.Join(dir, name)); !os.IsNotExist(err) {
			return errors.New("Studio cannot share an installation directory")
		}
	}
	if err := prepareStudioPreviewData(root); err != nil {
		return err
	}

	// Keep ordinary developer tools but never import a sibling installation's
	// sidecars, relative PATH entries, ambient credentials or WebView overrides.
	paths := filepath.SplitList(env["PATH"])
	seen := make(map[string]bool)
	for _, path := range paths {
		seen[strings.ToLower(path)] = true
	}
	for _, entry := range filepath.SplitList(os.Getenv("PATH")) {
		key := strings.ToLower(filepath.Clean(entry))
		if !seen[key] && len(filepath.VolumeName(entry)) == 2 && !strings.Contains(entry, ";") && betaRuntimePathAllowed(entry) {
			seen[key] = true
			paths = append(paths, entry)
		}
	}
	env["PATH"] = strings.Join(paths, string(os.PathListSeparator))
	// Only honor an explicit opt-out, never pass through WebView arguments.
	if windowsWebview2GPUDisabled() {
		env[disableWebview2GPUEnv] = "1"
	}
	var restart []string
	for key, value := range env {
		restart = append(restart, key+"="+value)
	}
	for _, key := range []string{"APPDATA", "LOCALAPPDATA", "USERPROFILE"} {
		if value := os.Getenv(key); value != "" {
			restart = append(restart, key+"="+value)
		}
	}
	for key, value := range map[string]string{
		"HOME": root, "USERPROFILE": root, "APPDATA": root,
		"HOMEDRIVE": filepath.VolumeName(root), "HOMEPATH": root[len(filepath.VolumeName(root)):],
		"LOCALAPPDATA": filepath.Join(root, "Local"), "XDG_CONFIG_HOME": root,
		"XDG_CACHE_HOME": filepath.Join(root, "Cache"), "XDG_DATA_HOME": filepath.Join(root, "Data"),
		"XDG_RUNTIME_DIR": filepath.Join(root, "Temp"), "TEMP": filepath.Join(root, "Temp"),
		"TMP": filepath.Join(root, "Temp"), "TMPDIR": filepath.Join(root, "Temp"),
	} {
		env[key] = value
	}
	os.Clearenv()
	for key, value := range env {
		if err := os.Setenv(key, value); err != nil {
			return fmt.Errorf("set Studio %s: %w", key, err)
		}
	}
	if err := os.Chdir(filepath.Join(root, "workspace")); err != nil {
		return err
	}
	studioPreviewRoot, studioPreviewRestartEnv = root, restart
	return nil
}

func prepareStudioPreviewData(root string) error {
	err := os.Mkdir(root, 0700)
	if err != nil && !os.IsExist(err) {
		return err
	}
	created := err == nil
	if err := validateQADirectory(root); err != nil {
		return err
	}
	marker := filepath.Join(root, studioPreviewMarker)
	if created {
		file, err := os.OpenFile(marker, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0600)
		if err != nil {
			return err
		}
		_, err = io.WriteString(file, studioPreviewOwner)
		if err = errors.Join(err, file.Close()); err != nil {
			return err
		}
	} else {
		if !qaPlainFile(marker) {
			return errors.New("refusing unowned Studio-Data")
		}
		f, err := os.Open(marker)
		if err != nil {
			return err
		}
		body, err := io.ReadAll(io.LimitReader(f, int64(len(studioPreviewOwner)+1)))
		if err = errors.Join(err, f.Close()); err != nil || string(body) != studioPreviewOwner {
			return errors.New("invalid Studio-Data owner")
		}
		// OS/WebView consumers also open paths outside the config helpers.
		// Inspect metadata, never contents, before handing out any such path.
		if err := filepath.WalkDir(root, func(path string, d os.DirEntry, err error) error {
			if err != nil {
				return err
			}
			info, err := d.Info()
			if err != nil {
				return err
			}
			if historyLink(info) || !info.IsDir() && !qaPlainFile(path) {
				return errors.New("unsafe link or non-regular Studio data entry")
			}
			return nil
		}); err != nil {
			return err
		}
	}
	for _, name := range []string{"orca", "Local", "Local/WebView2", "Cache", "Data", "Temp", "workspace", "orca/browser-profiles"} {
		path := filepath.Join(root, name)
		if err := os.Mkdir(path, 0700); err != nil && !os.IsExist(err) {
			return err
		}
		if err := validateQADirectory(path); err != nil {
			return err
		}
	}
	return nil
}

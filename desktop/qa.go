package main

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strconv"
	"strings"

	"github.com/nanbo0ne/O.R.C.A-for-Windows/internal/config"
)

const (
	qaChannel = "qa"
	qaMarker  = ".orca-portable-qa"
	qaOwner   = "orca-portable-qa/v1\n"
)

var (
	errQARestricted = errors.New("portable QA: this action is disabled")
	qaProfileRoot   string
	qaRestartEnv    []string
)

func qaEnabled() bool { return channel == qaChannel }

func initializeQA() error {
	if !qaEnabled() {
		return nil
	}
	exe, err := os.Executable()
	if err != nil {
		return err
	}
	return initializeQAAt(filepath.Dir(exe))
}

// The executable, not the inherited APPDATA or working directory, anchors
// every launch (including RestartApp). Fail before NewApp on any error.
func initializeQAAt(dir string) error {
	root := filepath.Join(dir, "QA-Data")
	if qaProfileRoot != "" {
		if !strings.EqualFold(root, qaProfileRoot) {
			return errors.New("cannot change a running QA profile")
		}
		return nil
	}
	env, err := qaPlatformEnvironment(dir)
	if err != nil {
		return err
	}
	if err := validateQADirectory(dir); err != nil {
		return err
	}
	// Reproduce the first launch's discovery exclusions on RestartApp. Never
	// pass the current (possibly credential-bearing) process environment.
	var restartEnv []string
	for key, value := range env {
		restartEnv = append(restartEnv, key+"="+value)
	}
	for _, key := range []string{"APPDATA", "USERPROFILE"} {
		if value := os.Getenv(key); value != "" {
			restartEnv = append(restartEnv, key+"="+value)
		}
	}
	if err := rejectQAProfileOverlap(root); err != nil {
		return err
	}
	if err := prepareQAData(root); err != nil {
		return err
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
	// Capture official discovery exclusions before redirecting process paths.
	if err := config.SetIsolatedProfileHome(root); err != nil {
		return err
	}
	// Do not inherit credentials, proxy settings, WebView2 overrides, shell
	// profiles or external tool configuration from the launching desktop.
	os.Clearenv()
	for key, value := range env {
		if err := os.Setenv(key, value); err != nil {
			return fmt.Errorf("set QA %s: %w", key, err)
		}
	}
	if err := os.Chdir(filepath.Join(root, "workspace")); err != nil {
		return err
	}
	qaProfileRoot = root
	qaRestartEnv = restartEnv
	return nil
}

func rejectQAProfileOverlap(root string) error {
	for key, names := range map[string][]string{
		"APPDATA":     {"orca", "deepseek-orca", "O.R.C.A", "ORCA beta"},
		"USERPROFILE": {".orca", ".deepseek-orca"},
	} {
		base := os.Getenv(key)
		if !filepath.IsAbs(base) {
			continue
		}
		for _, name := range names {
			rel, err := filepath.Rel(filepath.Join(base, name), root)
			if err == nil && filepath.IsLocal(rel) {
				return errors.New("QA-Data overlaps an existing product profile")
			}
		}
	}
	return nil
}

// Inspect ancestors from the volume down, before creating anything through
// a potentially redirected parent. historyLink checks Windows reparse flags.
func validateQADirectory(dir string) error {
	if parent := filepath.Dir(dir); parent != dir {
		if err := validateQADirectory(parent); err != nil {
			return err
		}
	}
	info, err := os.Lstat(dir)
	if err != nil {
		return err
	}
	if !info.IsDir() || historyLink(info) {
		return fmt.Errorf("not a plain QA directory: %s", dir)
	}
	return nil
}

func prepareQAData(root string) error {
	if err := os.Mkdir(root, 0700); err != nil && !os.IsExist(err) {
		return err
	}
	if err := validateQADirectory(root); err != nil {
		return err
	}
	files, err := os.ReadDir(root)
	if err != nil {
		return err
	}
	marker := filepath.Join(root, qaMarker)
	if len(files) == 0 {
		f, err := os.OpenFile(marker, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0600)
		if err != nil {
			return err
		}
		_, err = io.WriteString(f, qaOwner)
		if err = errors.Join(err, f.Close()); err != nil {
			return err
		}
	} else {
		if err := checkQAOwner(marker); err != nil {
			return fmt.Errorf("refusing unowned QA-Data: %w", err)
		}
		// Several consumers (including WebView2) open their own descendants
		// directly. Check the existing tree before handing out any paths.
		if err := filepath.WalkDir(root, func(path string, d os.DirEntry, err error) error {
			if err != nil {
				return err
			}
			info, err := d.Info()
			if err != nil {
				return err
			}
			if historyLink(info) || (!info.IsDir() && !qaPlainFile(path)) {
				return fmt.Errorf("unsafe QA data entry: %s", path)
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

func checkQAOwner(path string) error {
	info, err := os.Lstat(path)
	if err != nil {
		return err
	}
	if historyLink(info) || !info.Mode().IsRegular() || info.Size() != int64(len(qaOwner)) || !qaPlainFile(path) {
		return errors.New("invalid QA owner file")
	}
	data, err := os.ReadFile(path)
	if err != nil {
		return err
	}
	if string(data) != qaOwner {
		return errors.New("unknown QA owner")
	}
	return nil
}

func validateQAWorkspace(dir string) error {
	if qaProfileRoot == "" || !config.IsolatedProfileEnabled() || !filepath.IsAbs(dir) ||
		len(filepath.VolumeName(dir)) != 2 || strings.TrimSpace(dir) != dir {
		return errors.New("QA workspace requires an absolute local path and isolated profile")
	}
	dir = filepath.Clean(dir)
	if _, err := qaPlatformEnvironment(filepath.VolumeName(dir) + string(filepath.Separator)); err != nil {
		return err
	}
	// Never follow a portable workspace back into a previous installation,
	// even if it still exists. Only the current public workspace is a project.
	for parent := dir; filepath.Dir(parent) != parent; parent = filepath.Dir(parent) {
		name := filepath.Base(parent)
		if strings.HasSuffix(name, ".") || strings.HasSuffix(name, " ") || strings.Contains(name, ":") || strings.Contains(name, "~") {
			return errors.New("ambiguous QA workspace path")
		}
		if strings.EqualFold(name, "QA-Data") {
			rel, err := filepath.Rel(filepath.Join(qaProfileRoot, "workspace"), dir)
			if err != nil || !filepath.IsLocal(rel) {
				return errors.New("QA cannot open portable profile data as a project")
			}
			break
		}
	}
	if err := rejectQAProfileOverlap(dir); err != nil {
		return err
	}
	if err := validateQADirectory(dir); err != nil {
		return err
	}
	if !config.ProfileDiscoveryAllowed(dir) {
		return errors.New("QA cannot open an application profile as a workspace")
	}
	return nil
}

func validateQATab(entry desktopTabEntry) error {
	switch entry.Scope {
	case "project":
		if err := validateQAWorkspace(entry.WorkspaceRoot); err != nil {
			return err
		}
	case "global", scopeAutomation:
		// These roots are derived anew by restoreOrBuildTabs, never trusted.
	default:
		return errors.New("invalid QA tab scope")
	}
	if path := entry.SessionPath; path != "" {
		if path != strings.TrimSpace(path) || !filepath.IsAbs(path) || !historyFileName(filepath.Base(path)) ||
			config.ValidateProfileDataPath(path) != nil ||
			!locationForTopic(entry.Scope, entry.WorkspaceRoot).acceptsDir(filepath.Dir(path), entry.TopicID) {
			return errors.New("QA tab refers to an unavailable or external session")
		}
		// New tabs pin a path before the first turn creates its transcript.
		if _, err := os.Lstat(path); !os.IsNotExist(err) && (err != nil || !qaPlainFile(path)) {
			return errors.New("unsafe QA session pin")
		}
	}
	return nil
}

func validateQATabs(f desktopTabsFile) error {
	for _, entry := range f.Tabs {
		if err := validateQATab(entry); err != nil {
			return err
		}
	}
	return nil
}

func (f *desktopTabsFile) isolateInvalidQATabs() map[string]bool {
	var rejected map[string]bool
	kept := f.Tabs[:0]
	for _, entry := range f.Tabs {
		if validateQATab(entry) != nil {
			if rejected == nil {
				rejected = make(map[string]bool)
			}
			rejected[entry.ID] = true
			continue
		}
		kept = append(kept, entry)
	}
	f.Tabs = kept
	if rejected[f.ActiveTab] {
		f.ActiveTab = ""
		if len(kept) != 0 {
			f.ActiveTab = kept[0].ID
		}
	}
	return rejected
}

// A rejected record freezes the entire source file. New saves use the next
// numbered sibling; prior generations remain intact, including unknown fields
// and session pins. Never fall back to an older generation on a read error.
type qaState struct {
	path, next string
	raw        []byte
}

func checkQAStateTarget(path string) error {
	if err := validateQADirectory(filepath.Dir(path)); err != nil {
		return err
	}
	if err := config.ValidateProfileDataPath(path); err != nil {
		return err
	}
	if _, err := os.Lstat(path); !os.IsNotExist(err) && (err != nil || !qaPlainFile(path)) {
		return errors.New("unsafe QA state file")
	}
	return nil
}

func readQAState(name string) (*qaState, error) {
	dir := desktopConfigDir()
	if qaProfileRoot == "" || !config.IsolatedProfileEnabled() ||
		!strings.EqualFold(dir, filepath.Join(qaProfileRoot, "orca")) {
		return nil, errors.New("QA state directory is not isolated")
	}
	if err := validateQADirectory(dir); err != nil {
		return nil, err
	}
	files, err := os.ReadDir(dir)
	if err != nil {
		return nil, err
	}
	prefix := name + ".qa-"
	path := filepath.Join(dir, name)
	generation := 0
	for _, file := range files {
		if suffix, ok := strings.CutPrefix(file.Name(), prefix); ok {
			n, err := strconv.Atoi(suffix)
			if err == nil && n > generation && strconv.Itoa(n) == suffix {
				generation, path = n, filepath.Join(dir, file.Name())
			}
		}
	}
	next := filepath.Join(dir, prefix+strconv.Itoa(generation+1))
	if _, err := os.Lstat(path); os.IsNotExist(err) && generation == 0 {
		return &qaState{path: path, next: next}, nil
	} else if err != nil || !qaPlainFile(path) {
		return nil, errors.New("unsafe or missing QA state file")
	}
	raw, err := os.ReadFile(path)
	if err != nil {
		return nil, err
	}
	if _, err := desktopStateObject(raw); err != nil {
		return nil, err
	}
	return &qaState{path: path, next: next, raw: raw}, nil
}

func (a *App) loadQATabs() (desktopTabsFile, error) {
	state, err := readQAState(tabsFileName)
	if err != nil {
		return desktopTabsFile{}, err
	}
	var f desktopTabsFile
	if state.raw != nil {
		if err := json.Unmarshal(state.raw, &f); err != nil {
			return desktopTabsFile{}, err
		}
	}
	f.modelMigrationSnapshot = &desktopModelSnapshot{raw: state.raw}
	rejected := f.isolateInvalidQATabs()
	// The normal preset upgrader reopens the unfiltered file and discovers
	// project configuration. Portable QA has only manually configured models.
	a.mu.Lock()
	defer a.mu.Unlock()
	a.qaTabsPath = state.path
	a.modelMigrationSnapshot = f.modelMigrationSnapshot
	if len(rejected) != 0 {
		a.qaTabsPath = state.next
		a.modelMigrationSnapshot = &desktopModelSnapshot{}
	}
	return f, nil
}

func (a *App) saveQATabsLocked(f desktopTabsFile) error {
	if a.qaTabsPath == "" || a.modelMigrationSnapshot == nil {
		return errors.New("QA tabs have not been restored")
	}
	if err := checkQAStateTarget(a.qaTabsPath); err != nil {
		return err
	}
	// A drive may disappear while open. Fork only if the last saved generation
	// still contains the rejected tab; subsequent saves reuse the new file.
	if rejected := f.isolateInvalidQATabs(); len(rejected) != 0 && a.modelMigrationSnapshot.raw != nil {
		var old desktopTabsFile
		if err := json.Unmarshal(a.modelMigrationSnapshot.raw, &old); err != nil {
			return err
		}
		for _, entry := range old.Tabs {
			if !rejected[entry.ID] {
				continue
			}
			state, err := readQAState(tabsFileName)
			if err != nil {
				return err
			}
			if state.path != a.qaTabsPath || !bytes.Equal(state.raw, a.modelMigrationSnapshot.raw) {
				return errors.New("QA tabs changed before quarantine")
			}
			if err := checkQAStateTarget(state.next); err != nil {
				return err
			}
			a.qaTabsPath = state.next
			a.modelMigrationSnapshot = &desktopModelSnapshot{restoredTabs: a.modelMigrationSnapshot.restoredTabs}
			break
		}
	}
	return a.saveMigratedDesktopTabs(a.qaTabsPath, f)
}

func loadQAProjects() desktopProjectFile {
	state, err := readQAState(desktopProjectsFile)
	var f desktopProjectFile
	if err != nil || (state.raw != nil && json.Unmarshal(state.raw, &f) != nil) {
		// An absent source token also prevents saving over unreadable data.
		return desktopProjectFile{}
	}
	kept := f.Projects[:0]
	for _, p := range f.Projects {
		if validateQAWorkspace(p.Root) == nil {
			kept = append(kept, p)
		}
	}
	if len(kept) != len(f.Projects) {
		state.path, state.raw = state.next, nil
	}
	f.Projects = kept
	f = normalizeProjectsFile(f)
	f.qaSource = state
	return f
}

func saveQAProjects(f desktopProjectFile) error {
	source := f.qaSource
	if source == nil {
		return errors.New("refusing to replace unreadable QA projects")
	}
	if err := checkQAStateTarget(source.path); err != nil {
		return err
	}
	for _, p := range f.Projects {
		if err := validateQAWorkspace(p.Root); err != nil {
			return err
		}
	}
	body, err := json.MarshalIndent(normalizeProjectsFile(f), "", "  ")
	if err != nil {
		return err
	}
	return replaceDesktopModelSnapshot(source.path, source.raw, body)
}

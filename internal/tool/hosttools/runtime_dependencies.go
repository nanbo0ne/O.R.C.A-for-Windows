package hosttools

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"runtime"
	"strings"

	"github.com/nanbo0ne/O.R.C.A-for-Windows/internal/tool"
)

type workspaceDependencies struct{ workDir string }

// NewWorkspaceDependencies creates a metadata-only inventory. It neither
// executes PATH candidates (including pnpm/Corepack shims) nor installs them.
func NewWorkspaceDependencies(workDir string) tool.Tool {
	return workspaceDependencies{workDir: workDir}
}

func (workspaceDependencies) Name() string { return "load_workspace_dependencies" }
func (workspaceDependencies) Description() string {
	return "Locate local Python, Node, pnpm, Office, PDF and archive programs outside the workspace. Reports paths, not verified versions or package availability. Never runs or installs anything."
}
func (workspaceDependencies) ReadOnly() bool { return true }
func (workspaceDependencies) Schema() json.RawMessage {
	return json.RawMessage(`{"type":"object","properties":{},"additionalProperties":false}`)
}

type programInfo struct {
	Category string `json:"category"`
	Found    bool   `json:"found"`
	Path     string `json:"path,omitempty"`
}

var programNames = map[string][]string{
	"runtime": {"python", "node", "pnpm"},
	"office":  {"soffice", "winword", "excel", "powerpnt"},
	"pdf":     {"pdfinfo", "pdftotext", "pdftoppm", "qpdf", "mutool", "gs"},
	"archive": {"7z", "tar", "zip", "unzip", "rar", "unrar"},
}

func (t workspaceDependencies) Execute(ctx context.Context, raw json.RawMessage) (string, error) {
	var args map[string]json.RawMessage
	if len(raw) > 0 && (json.Unmarshal(raw, &args) != nil || args == nil || len(args) != 0) {
		return "", errors.New("load_workspace_dependencies takes no arguments")
	}
	local, err := discoverPrograms(ctx, t.workDir)
	if err != nil {
		return "", err
	}
	programs := make(map[string]programInfo)
	for category, names := range programNames {
		for _, name := range names {
			path := local.find(ctx, name)
			if err := ctx.Err(); err != nil {
				return "", err
			}
			programs[name] = programInfo{Category: category, Found: path != "", Path: path}
		}
	}
	out, err := json.Marshal(struct {
		Detection string                 `json:"detection"`
		Programs  map[string]programInfo `json:"programs"`
	}{"Local executable files only; not run. Not found means not located on the checked paths.", programs})
	return string(out), err
}

type localPrograms struct {
	root string
	dirs []string
}

func insideWorkspace(root, path string) bool {
	rel, err := filepath.Rel(root, path)
	return err == nil && (rel == "." || filepath.IsLocal(rel))
}

func localAbsolute(path string) bool {
	return filepath.IsAbs(path) && localVolume(path)
}

// Only inspect absolute local search entries. In particular, do not let
// LookPath choose a relative path or a Windows current-directory executable.
func discoverPrograms(ctx context.Context, dir string) (*localPrograms, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	abs, err := filepath.Abs(dir)
	if err != nil || !localAbsolute(abs) {
		return nil, errors.New("a local workspace directory is required")
	}
	root, err := filepath.EvalSymlinks(abs)
	if err != nil || !localAbsolute(root) {
		return nil, errors.New("cannot resolve local workspace directory")
	}
	if info, err := os.Stat(root); err != nil || !info.IsDir() {
		return nil, errors.New("workspace is not a directory")
	}
	local := &localPrograms{root: root}
	dirs := filepath.SplitList(os.Getenv("PATH"))
	switch runtime.GOOS {
	case "windows":
		for _, base := range []string{os.Getenv("ProgramFiles"), os.Getenv("ProgramFiles(x86)")} {
			if !localAbsolute(base) {
				continue
			}
			for _, sub := range []string{"nodejs", "LibreOffice/program", "Microsoft Office/root/Office16", "Microsoft Office/Office16", "7-Zip", "WinRAR"} {
				dirs = append(dirs, filepath.Join(base, sub))
			}
		}
		if system := os.Getenv("SystemRoot"); localAbsolute(system) {
			dirs = append(dirs, filepath.Join(system, "System32"))
		}
	case "darwin":
		dirs = append(dirs, "/opt/homebrew/bin", "/usr/local/bin", "/Applications/LibreOffice.app/Contents/MacOS")
	}
	seen := make(map[string]bool)
	for _, entry := range dirs {
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		if !localAbsolute(entry) || insideWorkspace(abs, entry) {
			continue
		}
		path, err := filepath.EvalSymlinks(entry)
		if err != nil || !localAbsolute(path) || seen[path] || insideWorkspace(root, path) {
			continue
		}
		if runtime.GOOS == "windows" && strings.EqualFold(filepath.Base(path), "WindowsApps") {
			continue
		}
		if info, err := os.Stat(path); err != nil || !info.IsDir() {
			continue
		}
		seen[path] = true
		local.dirs = append(local.dirs, path)
		if len(local.dirs) == 128 {
			break
		}
	}
	return local, nil
}

func filenames(name string) []string {
	names := []string{name}
	switch name {
	case "python":
		names = []string{"python3", "python"}
		if runtime.GOOS == "windows" {
			names = []string{"python", "python3"}
		}
	case "node":
		names = []string{"node", "nodejs"}
	case "soffice":
		names = []string{"soffice", "libreoffice"}
	case "7z":
		names = []string{"7z", "7zz", "7za"}
	case "gs":
		names = []string{"gs", "gswin64c", "gswin32c"}
	}
	if runtime.GOOS == "windows" {
		for i := range names {
			names[i] += ".exe"
		}
		if name == "pnpm" {
			names = append(names, "pnpm.cmd", "pnpm.bat")
		}
	}
	return names
}

func (l *localPrograms) find(ctx context.Context, name string) string {
	for _, file := range filenames(name) {
		for _, dir := range l.dirs {
			if ctx.Err() != nil {
				return ""
			}
			candidate := filepath.Join(dir, file)
			info, err := os.Stat(candidate)
			if err != nil || !info.Mode().IsRegular() || info.Size() == 0 {
				continue
			}
			if runtime.GOOS != "windows" && info.Mode().Perm()&0111 == 0 {
				continue
			}
			path, err := filepath.EvalSymlinks(candidate)
			if err != nil || !localAbsolute(path) || insideWorkspace(l.root, path) {
				continue
			}
			if runtime.GOOS == "windows" && !strings.EqualFold(filepath.Ext(path), filepath.Ext(file)) {
				continue
			}
			return candidate
		}
	}
	return ""
}

// Do not forward API credentials, Python startup paths, NODE_OPTIONS or
// other parent environment hooks to the long-lived child.
func (l *localPrograms) environment() []string {
	env := []string{"PATH=" + strings.Join(l.dirs, string(os.PathListSeparator))}
	if runtime.GOOS == "windows" {
		env = append(env, "SystemRoot="+os.Getenv("SystemRoot"))
	}
	return env
}

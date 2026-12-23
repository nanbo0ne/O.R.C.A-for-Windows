package builtin

import (
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"slices"
	"strings"

	"github.com/nanbo0ne/O.R.C.A-for-Windows/internal/proc"
	"github.com/nanbo0ne/O.R.C.A-for-Windows/internal/sandbox"
)

func (m *CommandSessions) workdir(dir string) (string, error) {
	base, err := filepath.Abs(m.workspace.Dir)
	if err != nil {
		return "", err
	}
	if dir != "" && !filepath.IsAbs(dir) && !filepath.IsLocal(dir) {
		return "", errors.New("workdir must be workspace-relative or an allowed absolute directory")
	}
	target := resolveIn(base, dir)
	// In particular, don't probe a caller-supplied UNC share just to reject it.
	contains := func(root string) bool { return within(root, target) }
	if len(m.roots) == 0 || (!slices.ContainsFunc(m.workspace.WriteRoots, contains) && !slices.ContainsFunc(m.roots, contains)) {
		return "", errors.New("workdir is outside the workspace")
	}
	real, err := commandFinalPath(target)
	if err != nil {
		return "", fmt.Errorf("workdir: %w", err)
	}
	if err := confine(m.roots, real); err != nil {
		return "", err
	}
	info, err := os.Stat(real)
	if err != nil {
		return "", fmt.Errorf("workdir: %w", err)
	}
	if !info.IsDir() {
		return "", errors.New("workdir is not a directory")
	}
	return real, nil
}

func commandShell(name string) (sandbox.Shell, string, error) {
	if name == "" {
		if runtime.GOOS == "windows" {
			name = "powershell"
			if _, err := exec.LookPath("powershell.exe"); err != nil {
				name = "pwsh"
			}
		} else {
			if _, err := exec.LookPath("bash"); err != nil {
				path, err := exec.LookPath("sh")
				return sandbox.Shell{Path: path, Kind: sandbox.ShellBash}, "sh", err
			}
			name = "bash"
		}
	}
	switch name {
	case "bash":
		// ResolveShell excludes WSL launchers and probes Git for Windows.
		sh := sandbox.ResolveShell()
		if sh.Kind != sandbox.ShellBash {
			return sandbox.Shell{}, "", errors.New("native bash not installed")
		}
		return sh, name, nil
	case "powershell", "pwsh":
		path, err := exec.LookPath(name)
		return sandbox.Shell{Path: path, Kind: sandbox.ShellPowerShell}, name, err
	case "cmd":
		if runtime.GOOS == "windows" {
			path, err := exec.LookPath("cmd.exe")
			return sandbox.Shell{Path: path}, name, err
		}
	}
	return sandbox.Shell{}, "", fmt.Errorf("unsupported shell %q on %s", name, runtime.GOOS)
}

func (m *CommandSessions) prepare(ctx context.Context, p commandSessionArgs) (*exec.Cmd, string, bool, error) {
	dir, err := m.workdir(p.Workdir)
	if err != nil {
		return nil, "", false, err
	}
	sh, name, err := commandShell(p.Shell)
	if err != nil {
		return nil, "", false, err
	}
	command := p.Command
	if strings.ContainsRune(command, 0) {
		return nil, "", false, errors.New("command contains NUL")
	}
	if !sh.SupportsChaining() && (hasUnquotedSeq(command, "&&") || hasUnquotedSeq(command, "||")) {
		return nil, "", false, errors.New("Windows PowerShell does not support && or ||; use ';' or 'if ($?) { ... }'")
	}
	if sh.Kind == sandbox.ShellPowerShell {
		// sandbox.Command already sets -NoProfile, -NonInteractive and UTF-8 output.
		// A later Write-Output must not hide an unhandled cmdlet error. Explicit
		// -ErrorAction and try/catch still take precedence. -Command normally
		// collapses native failures to 1; only forward LASTEXITCODE on failure,
		// since it can outlive a successful recovery command.
		command = "[Console]::InputEncoding=[System.Text.UTF8Encoding]::new($false);\n" +
			"$ErrorActionPreference='Stop'\n" + command +
			"\nif (-not $?) { if ($LASTEXITCODE) { exit $LASTEXITCODE }; exit 1 }"
	}

	// Match bash's sandbox (including the host's warned fallback if unavailable).
	// No per-call sandbox flags, executable paths or environment overrides.
	argv, wrapped := sandbox.Command(m.workspace.Bash, sh, command)
	cmd := exec.Command(argv[0], argv[1:]...)
	proc.HideWindow(cmd)
	if name == "cmd" {
		if wrapped {
			return nil, "", false, errors.New("cmd is unavailable with this sandbox wrapper")
		}
		configureCommandPrompt(cmd, command)
	}
	cmd.Dir = dir
	cmd.Env = bashEnvironment(ctx, m.env)
	if runtime.GOOS == "windows" && name == "powershell" {
		cmd.Env = desktopPowerShellEnv(cmd.Env)
	}
	if m.env != nil && cmd.Env == nil {
		cmd.Env = []string{} // never turn an explicit empty snapshot into inheritance
	}
	return cmd, name, wrapped, ctx.Err()
}

// A Go parent passes PSModulePath straight through, unlike pwsh launching
// powershell.exe. Core's bundled modules can require .NET APIs missing from
// Windows PowerShell 5.1. Drop only the engine's own Modules directory.
func desktopPowerShellEnv(env []string) []string {
	const key = "PSModulePath"
	raw, ok := envValue(env, key)
	if !ok || raw == "" {
		return env
	}
	paths := strings.Split(raw, ";")
	kept := slices.DeleteFunc(paths, func(path string) bool {
		path = filepath.Clean(strings.Trim(strings.TrimSpace(path), `"`))
		// The inherited Core installation can be portable or absent from
		// PATH. Identify it by its sibling executable, not a path substring.
		// Never resolve relative entries against the workspace or probe UNC.
		if !filepath.IsAbs(path) || len(filepath.VolumeName(path)) != 2 || !strings.EqualFold(filepath.Base(path), "Modules") {
			return false
		}
		info, err := os.Stat(filepath.Join(filepath.Dir(path), "pwsh.exe"))
		return err == nil && !info.IsDir()
	})
	if len(kept) == len(paths) {
		return env
	}
	if value := strings.Join(kept, ";"); strings.Trim(value, "; ") != "" {
		return setEnvValue(env, key, value)
	}
	// With no custom entries left, let 5.1 build its normal module path.
	return slices.DeleteFunc(env, func(kv string) bool {
		k, _, _ := strings.Cut(kv, "=")
		return strings.EqualFold(k, key)
	})
}

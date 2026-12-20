//go:build !windows

package builtin

import (
	"os/exec"
	"path/filepath"
)

func commandFinalPath(path string) (string, error) {
	return filepath.EvalSymlinks(path)
}

// commandShell rejects cmd before this point off Windows.
func configureCommandPrompt(*exec.Cmd, string) {}

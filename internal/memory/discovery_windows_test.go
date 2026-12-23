package memory

import (
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

func TestMemoryJunctionBoundary(t *testing.T) {
	base := t.TempDir()
	root := filepath.Join(base, "project")
	mustMkdir(t, root)
	outside := filepath.Join(base, "outside")
	mustMkdir(t, outside)
	mustWrite(t, filepath.Join(outside, "instructions.md"), "EXTERNAL")
	mustWrite(t, filepath.Join(root, "AGENTS.md"), "@redirect/instructions.md\nKEEP")
	cmd := exec.Command(filepath.Join(os.Getenv("SystemRoot"), "System32", "cmd.exe"), "/d", "/c", "mklink", "/J", "redirect", "..\\outside")
	cmd.Dir = root
	if err := cmd.Run(); err != nil {
		t.Fatalf("test junction: %v", err)
	}
	if info, err := os.Stat(filepath.Join(root, "redirect", "instructions.md")); err != nil || info.Size() == 0 {
		t.Fatal("invalid junction fixture")
	}
	body := Load(Options{CWD: root}).Block()
	if strings.Contains(body, "EXTERNAL") || !strings.Contains(body, "memory import skipped") || !strings.Contains(body, "KEEP") {
		t.Fatal("directory junction crossed the discovery root")
	}
}

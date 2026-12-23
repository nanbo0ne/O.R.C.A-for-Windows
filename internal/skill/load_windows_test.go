package skill

import (
	"errors"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"testing"
)

func TestSkillJunctionBoundary(t *testing.T) {
	base := t.TempDir()
	root, other := filepath.Join(base, "project"), filepath.Join(base, "outside")
	writeSkill(t, root, ".agents/skills/sample/SKILL.md", "---\ndescription: sample\n---\nmain")
	writeSkill(t, other, "outside.md", "---\ndescription: custom\n---\nEXTERNAL")
	cmd := exec.Command(filepath.Join(os.Getenv("SystemRoot"), "System32", "cmd.exe"), "/d", "/c", "mklink", "/J", "project\\.agents\\skills\\sample\\references", "outside")
	cmd.Dir = base
	if err := cmd.Run(); err != nil {
		t.Fatalf("references junction: %v", err)
	}
	cmd = exec.Command(filepath.Join(os.Getenv("SystemRoot"), "System32", "cmd.exe"), "/d", "/c", "mklink", "/J", "project\\.agents\\skills\\redirect", "outside")
	cmd.Dir = base
	if err := cmd.Run(); err != nil {
		t.Fatalf("skills junction: %v", err)
	}
	st := New(Options{HomeDir: t.TempDir(), ProjectRoot: root, DisableBuiltins: true, Stderr: io.Discard})
	if _, ok := st.Read("outside"); ok {
		t.Fatal("project auto-discovery crossed a junction")
	}
	if _, err := st.read("sample"); !errors.Is(err, errSkillBoundary) {
		t.Fatalf("expected blocked references: %v", err)
	}
	explicit := New(Options{HomeDir: t.TempDir(), CustomPaths: []string{other}, DisableBuiltins: true})
	if sk, ok := explicit.Read("outside"); !ok || sk.Body != "EXTERNAL" {
		t.Fatal("explicit root not available")
	}
}

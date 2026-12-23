package memory

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestScopedMemoryDiscovery(t *testing.T) {
	root, user := t.TempDir(), t.TempDir()
	child := filepath.Join(root, "nested")
	mustMkdir(t, filepath.Join(root, ".git"))
	mustMkdir(t, child)
	mustWrite(t, filepath.Join(user, "ORCA.md"), "@common.md")
	mustWrite(t, filepath.Join(user, "common.md"), "USER-RULE")
	mustWrite(t, filepath.Join(user, "other.md"), "PRIVATE")
	mustWrite(t, filepath.Join(root, "common.md"), "PROJECT-RULE")
	mustWrite(t, filepath.Join(child, "AGENTS.md"), "@../common.md\n@"+filepath.Join(user, "other.md")+"\n@../.env\nLOCAL-RULE")
	mustWrite(t, filepath.Join(root, ".env"), "PRIVATE")
	s := Load(Options{CWD: child, UserDir: user})
	text := s.Block()
	for _, want := range []string{"USER-RULE", "PROJECT-RULE", "LOCAL-RULE", "memory import skipped", "AGENTS.md (project)"} {
		if !strings.Contains(text, want) {
			t.Errorf("missing %s", want)
		}
	}
	for _, secret := range []string{"PRIVATE", root, user} {
		if strings.Contains(text, secret) {
			t.Fatal("unrelated directory or blocked content in prompt")
		}
	}
	if len(s.Docs) != 2 || s.Docs[1].Path != filepath.Join(child, "AGENTS.md") {
		t.Fatal("source metadata lost")
	}
	assistant := Load(Options{CWD: child, UserDir: user, Profile: ProfileAssistant})
	if !assistant.Empty() || len(assistant.Docs) != 0 || assistant.Block() != "" {
		t.Fatal("assistant loaded project guidance")
	}
}

func TestScopedMemoryLinks(t *testing.T) {
	root, outside := t.TempDir(), t.TempDir()
	target := filepath.Join(outside, "other.md")
	mustWrite(t, target, "OUTSIDE")
	if err := os.Symlink(target, filepath.Join(root, "external.md")); err != nil {
		t.Skipf("links unavailable: %v", err)
	}
	mustWrite(t, filepath.Join(root, "AGENTS.md"), "safe\n@external.md")
	if err := os.Symlink(target, filepath.Join(root, "CLAUDE.md")); err != nil {
		t.Fatal(err)
	}
	body := Load(Options{CWD: root}).Block()
	if !strings.Contains(body, "safe") || strings.Contains(body, "OUTSIDE") || !strings.Contains(body, "Memory incomplete") || !strings.Contains(body, "memory import skipped") {
		t.Fatal("external link was not rejected visibly")
	}
}

func TestMemoryBudgetsPreserveLaterConstraints(t *testing.T) {
	root, user := t.TempDir(), t.TempDir()
	mustWrite(t, filepath.Join(root, "shared.md"), strings.Repeat("x", importBytes/2+1))
	mustWrite(t, filepath.Join(root, "ORCA.md"), "@shared.md\n@shared.md\n@missing.md\nTAIL")
	mustWrite(t, filepath.Join(root, "AGENTS.md"), strings.Repeat("y", docBytes+1))
	mustWrite(t, filepath.Join(root, "AGENTS.local.md"), "LOCAL-OVERRIDE")
	s := Load(Options{CWD: root, UserDir: user})
	body := s.Block()
	if !strings.Contains(body, "TAIL") || !strings.Contains(body, "LOCAL-OVERRIDE") ||
		!strings.Contains(body, "Memory incomplete") || !strings.Contains(body, "import skipped: document budget exceeded") ||
		strings.Count(body, "x") >= importBytes || strings.Contains(body, "yyyy") {
		t.Fatal("missing warning, unbounded import or lost project instructions")
	}
	mustWrite(t, filepath.Join(root, "ORCA.md"), strings.Repeat("@missing.md\n", maxImports+1)+"END")
	if out := Load(Options{CWD: root}).Block(); !strings.Contains(out, "import count limit") || !strings.Contains(out, "END") {
		t.Fatal("reference count cap must leave a notice and preserve following rules")
	}
}

func TestPromptMemoryIndexDoesNotChangeSource(t *testing.T) {
	root, user := t.TempDir(), t.TempDir()
	store := StoreFor(user, root)
	mustMkdir(t, store.Dir)
	text := "KEEP-ROW\n" + strings.Repeat("synthetic", 3000)
	mustWrite(t, filepath.Join(store.Dir, indexFile), text)
	s := Load(Options{CWD: root, UserDir: user})
	if s.Store.Index() != text || !strings.Contains(s.Block(), "KEEP-ROW\n[memory index truncated") || strings.Contains(s.Block(), store.Dir) {
		t.Fatal("index budget must be prompt-only and explicit")
	}
}

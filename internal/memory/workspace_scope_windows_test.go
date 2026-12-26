package memory

import (
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

func TestWorkspaceMemoryJunctionDoesNotAliasSibling(t *testing.T) {
	user, root := t.TempDir(), t.TempDir()
	from := filepath.Join(root, "from")
	target := AssistantStoreFor(user, filepath.Join(root, "to"))
	if _, err := target.Save(Memory{Name: "only", Description: "sibling-note", Body: "unchanged"}); err != nil {
		t.Fatal(err)
	}
	link := AssistantStoreFor(user, from)
	cmd := exec.Command(filepath.Join(os.Getenv("SystemRoot"), "System32", "cmd.exe"), "/d", "/c", "mklink", "/J",
		filepath.Base(filepath.Dir(link.Dir)), filepath.Base(filepath.Dir(target.Dir)))
	cmd.Dir = filepath.Join(user, "projects")
	if err := cmd.Run(); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(link.Path("only")); err != nil {
		t.Fatal("invalid test junction")
	}
	set := Load(Options{CWD: from, UserDir: user, Profile: ProfileAssistant})
	if link.Exists("only") || link.Index() != "" || len(link.List()) != 0 ||
		strings.Contains(set.Block()+set.AssistantRecallBlock(200), "sibling-note") {
		t.Fatal("junction leaked a sibling's memory")
	}
	if _, err := link.Save(Memory{Name: "only", Body: "bad"}); err == nil {
		t.Fatal("junction allowed writing a sibling note")
	}
	if err := link.Delete("only"); err == nil {
		t.Fatal("junction allowed deleting a sibling note")
	}
	if got := target.List(); len(got) != 1 || got[0].Body != "unchanged" {
		t.Fatal("sibling note changed")
	}
}

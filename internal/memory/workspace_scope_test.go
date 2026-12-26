package memory

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestWorkspaceMemoryDistinctDespiteLegacySlugCollision(t *testing.T) {
	root, user := t.TempDir(), t.TempDir()
	a, b := filepath.Join(root, "team-docs"), filepath.Join(root, "team", "docs")
	for _, cwd := range []string{a, b} {
		if err := os.MkdirAll(cwd, 0700); err != nil {
			t.Fatal(err)
		}
	}
	if slugify(a) != slugify(b) {
		t.Fatal("fixture must collide under the old naming scheme")
	}
	for _, profile := range []string{ProfileSharedAgent, ProfileAssistant} {
		t.Run(profile, func(t *testing.T) {
			open := func(cwd string) *Set { return Load(Options{CWD: cwd, UserDir: user, Profile: profile}) }
			left, right := open(a), open(b)
			if left.Store.Dir == right.Store.Dir {
				t.Fatal("distinct workspaces resolve to the same memory store")
			}
			for _, pair := range []struct {
				store Store
				value string
			}{{left.Store, "left-only"}, {right.Store, "right-only"}} {
				if _, err := pair.store.Save(Memory{Name: "same", Description: pair.value, Body: pair.value}); err != nil {
					t.Fatal(err)
				}
			}
			if got := open(a); !strings.Contains(got.Index, "left-only") ||
				strings.Contains(got.Block()+got.AssistantRecallBlock(200), "right-only") {
				t.Fatal("workspace memory crossed profiles or directories")
			}
			if err := open(b).Store.Delete("same"); err != nil || !open(a).Store.Exists("same") {
				t.Fatalf("delete crossed a workspace boundary: %v", err)
			}
		})
	}
	canonical, err := EnsureCanonicalAssistantStore(user)
	if err != nil || len(canonical.List()) != 0 {
		t.Fatalf("legacy migration imported a workspace-scoped fact: %v", err)
	}
	if _, err := canonical.Save(Memory{Name: "chosen", Body: "explicitly shared"}); err != nil {
		t.Fatal(err)
	}
	chosen := Load(Options{CWD: b, UserDir: user, Profile: ProfileAssistant, AssistantStoreDir: canonical.Dir})
	if !strings.Contains(chosen.AssistantRecallBlock(200), "explicitly shared") ||
		strings.Contains(Load(Options{CWD: a, UserDir: user}).Block(), "chosen") {
		t.Fatal("explicit shared store selection changed the default scope")
	}
}

func TestWorkspaceMemoryUnboundLegacyDataIsNotClaimed(t *testing.T) {
	root, user := t.TempDir(), t.TempDir()
	cwd := filepath.Join(root, "unbound-demo")
	old := Store{Dir: filepath.Join(user, "projects", slugify(absOf(cwd)), "memory")}
	if _, err := old.Save(Memory{Name: "legacy", Description: "unverified-origin", Body: "unchanged"}); err != nil {
		t.Fatal(err)
	}
	set := Load(Options{CWD: cwd, UserDir: user})
	if strings.Contains(set.Block(), "unverified-origin") || len(set.Store.List()) != 0 ||
		!strings.Contains(set.Block(), "legacy") {
		t.Fatal("unverified legacy data must stay separate, with a migration notice")
	}
	if _, err := set.Store.Save(Memory{Name: "legacy", Body: "new"}); err != nil {
		t.Fatal(err)
	}
	if saved := old.List(); len(saved) != 1 || saved[0].Body != "unchanged" {
		t.Fatal("legacy fact was overwritten")
	}
}

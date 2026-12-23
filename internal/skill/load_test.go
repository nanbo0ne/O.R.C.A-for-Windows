package skill

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"
)

func TestCatalogLoadsOnlySelectedBody(t *testing.T) {
	root := t.TempDir()
	path := writeSkill(t, root, ".agents/skills/mine/SKILL.md", "---\ndescription: sample\n---\nOLD-BODY")
	writeSkill(t, root, ".agents/skills/mine/references/a.md", "OLD-REFERENCE")
	st := New(Options{HomeDir: t.TempDir(), ProjectRoot: root, DisableBuiltins: true, Stderr: io.Discard})
	list := st.List()
	if len(list) != 1 || list[0].Body != "" || list[0].Description != "sample" {
		t.Fatal("catalog loaded body or dropped metadata")
	}
	writeSkill(t, root, ".agents/skills/mine/SKILL.md", "---\ndescription: sample\n---\nCURRENT-BODY")
	writeSkill(t, root, ".agents/skills/mine/references/a.md", "CURRENT-REFERENCE")
	got := Render(list[0], "task")
	if !strings.Contains(got, "CURRENT-BODY") || !strings.Contains(got, "CURRENT-REFERENCE") || strings.Contains(got, root) || strings.Contains(got, "OLD-") {
		t.Fatal("slash entry did not reload current skill or exposed absolute path")
	}
	if err := os.Remove(path); err != nil {
		t.Fatal(err)
	}
	if got := Render(list[0], "task"); !strings.Contains(got, "Skill not loaded") || strings.Contains(got, "CURRENT-BODY") {
		t.Fatal("deleted skill survived in slash entry")
	}
}

func TestSkillBudgetRejectsPartialExecution(t *testing.T) {
	root := t.TempDir()
	writeSkill(t, root, ".agents/skills/large/SKILL.md", "---\ndescription: large\nrunAs: subagent\n---\nmain")
	for _, name := range []string{"a", "b"} {
		writeSkill(t, root, ".agents/skills/large/references/"+name+".md", strings.Repeat("x", skillBudget/2))
	}
	writeSkill(t, root, ".agents/skills/tiny.md", "---\ndescription: tiny\n---\nsmall")
	st := New(Options{HomeDir: t.TempDir(), ProjectRoot: root, DisableBuiltins: true, Stderr: io.Discard})
	if sk, ok := st.Read("tiny"); !ok || sk.Body != "small" {
		t.Fatal("unrelated skill lost")
	}
	runner := NewRunSkillTool(st, func(context.Context, Skill, string, SubagentRunOptions) (string, error) {
		t.Fatal("partial playbook executed")
		return "", nil
	})
	if _, err := runner.Execute(t.Context(), json.RawMessage(`{"name":"large","arguments":"test"}`)); !errors.Is(err, errSkillBudget) {
		t.Fatalf("expected explicit size error: %v", err)
	}
}

func TestSkillRootAndReferenceBoundaries(t *testing.T) {
	root, external := t.TempDir(), t.TempDir()
	path := writeSkill(t, external, "outside.md", "---\ndescription: synthetic\n---\nPRIVATE")
	skill := writeSkill(t, root, ".agents/skills/sample/SKILL.md", "---\ndescription: sample\n---\nbase")
	refs := filepath.Join(filepath.Dir(skill), "references")
	if err := os.MkdirAll(refs, 0755); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(path, filepath.Join(refs, "link.md")); err != nil {
		t.Skipf("links unavailable: %v", err)
	}
	if err := os.Symlink(path, filepath.Join(root, ".agents", "skills", "redirect.md")); err != nil {
		t.Fatal(err)
	}
	st := New(Options{HomeDir: t.TempDir(), ProjectRoot: root, CustomPaths: []string{external}, DisableBuiltins: true, Stderr: io.Discard})
	if _, ok := st.Read("redirect"); ok {
		t.Fatal("project link escaped workspace")
	}
	if _, err := st.read("sample"); !errors.Is(err, errSkillBoundary) {
		t.Fatalf("outside reference not rejected: %v", err)
	}
	if sk, ok := st.Read("outside"); !ok || sk.Body != "PRIVATE" || sk.Scope != ScopeCustom {
		t.Fatal("explicit custom root lost")
	}
}

func TestExtraReadToolsAreStoreLocal(t *testing.T) {
	a, b := New(Options{HomeDir: t.TempDir()}), New(Options{HomeDir: t.TempDir()})
	opts := []string{"mcp__fixture__first"}
	a.SetExtraReadTools(opts)
	opts[0] = "changed"
	if sk, ok := a.Read("explore"); !ok || !slices.Contains(sk.AllowedTools, "mcp__fixture__first") {
		t.Fatal("caller mutated store")
	}
	var wg sync.WaitGroup
	for _, store := range []*Store{a, b} {
		for range 2 {
			wg.Add(1)
			go func() {
				defer wg.Done()
				name, other := "mcp__fixture__a", "mcp__fixture__b"
				if store == b {
					name, other = other, name
				}
				for range 64 {
					store.SetExtraReadTools([]string{name})
					for _, sk := range store.builtins() {
						if sk.RunAs == RunSubagent && (!slices.Contains(sk.AllowedTools, name) || slices.Contains(sk.AllowedTools, other)) {
							t.Error("cross-store tool leakage")
							return
						}
					}
				}
			}()
		}
	}
	wg.Wait()
}

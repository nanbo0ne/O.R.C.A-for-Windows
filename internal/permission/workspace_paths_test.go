package permission

import (
	"encoding/json"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
)

func workspaceFileArgs(tool, path string) json.RawMessage {
	args := map[string]string{"path": path}
	switch tool {
	case "glob":
		args = map[string]string{"pattern": path}
	case "grep":
		args["pattern"] = "synthetic"
	case "write_file":
		args["content"] = "synthetic"
	}
	raw, _ := json.Marshal(args)
	return raw
}

func TestWorkspaceFileRestrictionsAfterWorkflowResolution(t *testing.T) {
	root := filepath.Join(t.TempDir(), "project")
	for _, tool := range []string{
		"read_file", "write_file", "edit_file", "multi_edit", "notebook_edit", "delete_range", "delete_symbol",
		"ls", "grep", "glob",
	} {
		t.Run(tool, func(t *testing.T) {
			ro := !IsFileMutationTool(tool)
			name := "sample.txt"
			if tool == "glob" {
				name = "*.txt"
			}
			// WorkflowTool.arguments replaces path (or glob's pattern) with
			// the absolute path before submitting the child to the gate.
			target := filepath.Join(root, "restricted", name)
			allow := []string{tool}
			ask := []string{tool + "(./restricted/*)"}
			deny := []string{tool + "(restricted/*)"}
			for _, input := range []string{target, filepath.ToSlash(target), "restricted/" + name,
				"restricted\\" + name, "./restricted/" + name, "sub/../restricted/" + name} {
				args := workspaceFileArgs(tool, input)
				p := New("allow", allow, ask, deny)
				p.WorkspaceDir = root
				if d, src := p.DecideDetailed(tool, ro, args); d != Deny || src != DecisionDenyRule {
					t.Fatalf("denied path %q: %v/%v", input, d, src)
				}
				p.Deny = nil
				if d, src := p.DecideDetailed(tool, ro, args); d != Ask || src != DecisionAskRule {
					t.Fatalf("review path %q: %v/%v", input, d, src)
				}
				subject, err := p.ApprovalSubject(tool, args)
				if err != nil || p.DecideSubject(tool, ro, subject) != Ask {
					t.Fatalf("approval recheck disagrees on %q: %v", subject, err)
				}
			}
		})
	}
}

func TestWorkspaceFileRestrictionsReverseAndGroup(t *testing.T) {
	root := filepath.Join(t.TempDir(), "project")
	abs := filepath.Join(root, "blocked", "note.txt")
	p := New("allow", []string{"Edit"}, []string{"Edit(blocked/*)"}, []string{"Edit=" + filepath.ToSlash(abs)})
	p.WorkspaceDir = root
	for _, tool := range []string{"write_file", "edit_file", "multi_edit", "notebook_edit", "delete_range", "delete_symbol"} {
		for _, path := range []string{"blocked/note.txt", "blocked\\note.txt", "./blocked//note.txt", abs} {
			if d := p.DecideSubject(tool, false, path); d != Deny {
				t.Errorf("absolute literal vs %s %q = %v", tool, path, d)
			}
		}
		if d := p.DecideSubject(tool, false, filepath.Join(root, "blocked", "another.txt")); d != Ask {
			t.Errorf("group ask for %s = %v", tool, d)
		}
	}
	if runtime.GOOS == "windows" {
		for _, path := range []string{"BLOCKED/Note.TXT", strings.ToUpper(abs)} {
			if d := p.DecideSubject("write_file", false, path); d != Deny {
				t.Errorf("case alias %q = %v", path, d)
			}
		}
	}
}

func TestWorkspaceFileGatePrecedence(t *testing.T) {
	root := filepath.Join(t.TempDir(), "project")
	p := New("allow", []string{"Edit", "read_file"}, []string{"read_file(review/*)"}, []string{"Edit(private/*)"})
	p.WorkspaceDir = root
	approver := &stubApprover{allow: false}
	reviewer := &fakeAutoReviewer{allow: true}
	g := NewGate(p, approver)
	g.AutoReviewer = reviewer
	if ok, _, err := g.Check(t.Context(), "read_file", workspaceFileArgs("read_file", filepath.Join(root, "review", "item")), true); err != nil || ok || approver.calls != 1 || reviewer.calls != 0 {
		t.Fatalf("ask bypassed: ok=%v err=%v approvals=%d reviews=%d", ok, err, approver.calls, reviewer.calls)
	}
	g.Bypass = true
	if ok, _, err := g.Check(t.Context(), "write_file", workspaceFileArgs("write_file", filepath.Join(root, "private", "item")), false); err != nil || ok || approver.calls != 1 || reviewer.calls != 0 {
		t.Fatalf("deny bypassed: ok=%v err=%v approvals=%d reviews=%d", ok, err, approver.calls, reviewer.calls)
	}
}

func TestWorkspaceFileHeadlessExplicitAsk(t *testing.T) {
	root := filepath.Join(t.TempDir(), "project")
	p := New("ask", nil, []string{"Edit(review/*)", "read_file(review/*)"}, nil)
	p.WorkspaceDir = root
	g := NewGate(p, nil)
	for _, tool := range []string{"write_file", "read_file"} {
		for _, path := range []string{"review/item", "review\\item", filepath.Join(root, "review", "item")} {
			if ok, reason, err := g.Check(t.Context(), tool, workspaceFileArgs(tool, path), tool == "read_file"); ok || reason == "" || err != nil {
				t.Errorf("headless path approval bypassed for %s: %v %q %v", path, ok, reason, err)
			}
		}
		if ok, _, err := g.Check(t.Context(), tool, workspaceFileArgs(tool, "other/item"), tool == "read_file"); !ok || err != nil {
			t.Errorf("legacy fallback changed for %s: %v %v", tool, ok, err)
		}
	}
}

func TestWorkspaceFileAliasesDoNotGrant(t *testing.T) {
	base := t.TempDir()
	root := filepath.Join(base, "project")
	other := root + "-other"
	abs := filepath.Join(root, "safe", "file.txt")
	p := New("ask", []string{"Edit(safe/*)", "write_file=" + filepath.Join(root, "only.txt")}, nil, []string{"Edit(private/*)"})
	p.WorkspaceDir = root
	for _, path := range []string{abs, "only.txt", "./safe/file.txt", "safe\\file.txt", "SAFE/file.txt", filepath.Join(other, "safe", "file.txt"),
		filepath.Join(other, "private", "file.txt"), "safe/../../project-other/file.txt", "unrelated.txt"} {
		if d, src := p.DecideSubjectDetailed("write_file", false, path); d != Ask || src != DecisionFallback {
			t.Errorf("unexpected grant or cross-root alias for %q: %v/%v", path, d, src)
		}
	}
	if p.DecideSubject("write_file", false, "safe/file.txt") != Allow ||
		p.DecideSubject("write_file", false, filepath.Join(root, "only.txt")) != Allow {
		t.Fatal("original allow rule stopped matching")
	}
	p.WorkspaceDir = ""
	if p.DecideSubject("write_file", false, filepath.Join(root, "private", "file.txt")) != Ask {
		t.Fatal("inferred an unbound workspace")
	}
	if RuleMatchesString("Edit(safe/*)", "write_file", abs) || RuleCoversString("Edit(safe/*)", "write_file="+abs) {
		t.Fatal("workspace aliases escaped into session/persistence matching")
	}
}

func TestWorkspaceFileWindowsRulesAndRootIsolation(t *testing.T) {
	base := t.TempDir()
	first, second := filepath.Join(base, "project"), filepath.Join(base, "project-other")
	private := filepath.Join(first, "dir", "private.txt")
	review := filepath.Join(first, "dir", "review.txt")
	asWindows := func(path string) string { return strings.ReplaceAll(path, "/", "\\") }
	p := New("ask",
		[]string{"Edit=" + filepath.Join(first, "dir", "permitted.txt")},
		[]string{"Edit=" + asWindows(review), `read_file(.\review\*.txt)`},
		[]string{"Edit=" + asWindows(private), `read_file(blocked\*.txt)`})
	p.WorkspaceDir = first
	for _, tc := range []struct {
		path string
		want DecisionSource
	}{
		{"dir/private.txt", DecisionDenyRule},
		{"dir/review.txt", DecisionAskRule},
	} {
		if _, src := p.DecideSubjectDetailed("edit_file", false, tc.path); src != tc.want {
			t.Errorf("Windows rule vs relative target %q: source=%v", tc.path, src)
		}
	}
	for _, root := range []string{first, second} {
		p.WorkspaceDir = root
		if p.DecideSubject("read_file", true, filepath.ToSlash(filepath.Join(root, "blocked", "note.txt"))) != Deny ||
			p.DecideSubject("read_file", true, filepath.ToSlash(filepath.Join(root, "review", "note.txt"))) != Ask {
			t.Error("relative Windows restriction did not bind to the active workspace")
		}
	}
	for _, path := range []string{"dir/private.txt", "dir/review.txt", "dir/permitted.txt", filepath.Join(second, "dir", "permitted.txt")} {
		if _, src := p.DecideSubjectDetailed("edit_file", false, path); src != DecisionFallback {
			t.Errorf("absolute rule from first project applied to %q in the second: %v", path, src)
		}
	}
}

func TestWorkspaceFileActualTargetWins(t *testing.T) {
	root := filepath.Join(t.TempDir(), "project")
	p := New("allow", nil, []string{"grep=legacy-query"}, []string{
		"read_file(private/*)", "Edit(private/*)", "glob(private/*)", "ls=.", "grep=.",
	})
	p.WorkspaceDir = root
	for _, tc := range []struct{ tool, raw string }{
		{"read_file", `{"file_path":"ok","path":"private/file","command":"ok"}`},
		{"read_file", `{"path":"ok","PATH":"private/file"}`},
		{"read_file", `{"file_path":"private/file"}`},
		{"write_file", `{"path":"private/file","command":"ok","content":"synthetic"}`},
		{"multi_edit", `{"path":"../project/private/file","file_path":"ok"}`},
		{"edit_file", `{"path":"../project/private/file"}`},
		{"glob", `{"pattern":"private/*.txt","path":"ok","command":"ok"}`},
		{"ls", `{}`},
		{"grep", `{"pattern":"legacy-query"}`},
		{"grep", `{"pattern":"anything","file_path":"ok"}`},
	} {
		if got, src := p.DecideDetailed(tc.tool, !IsFileMutationTool(tc.tool), []byte(tc.raw)); got != Deny || src != DecisionDenyRule {
			t.Errorf("missed effective %s target %s: %v/%v", tc.tool, tc.raw, got, src)
		}
	}
	p.Deny = nil
	if p.Decide("grep", true, []byte(`{"pattern":"legacy-query"}`)) != Ask {
		t.Fatal("lost legacy grep pattern ask for an omitted path")
	}
}

func TestWorkspaceFileDoesNotReinterpretOtherSubjects(t *testing.T) {
	root := filepath.Join(t.TempDir(), "project")
	args, _ := json.Marshal(map[string]string{"command": filepath.Join(root, "private", "file"), "path": "private/file"})
	for _, name := range []string{"bash", "host_command", "custom_file_tool"} {
		p := New("allow", nil, nil, []string{name + "(private/*)"})
		p.WorkspaceDir = root
		if d, src := p.DecideDetailed(name, false, args); d != Allow || src != DecisionFallback {
			t.Errorf("%s acquired file aliases: %v/%v", name, d, src)
		}
	}
	p := New("allow", nil, nil, []string{"read_file=private/*.txt"})
	p.WorkspaceDir = root
	if p.DecideSubject("read_file", true, filepath.Join(root, "private", "file.txt")) != Allow ||
		p.DecideSubject("read_file", true, filepath.Join(root, "private", "*.txt")) != Deny {
		t.Fatal("literal file rule turned into a wildcard")
	}
}

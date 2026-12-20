package permission

import (
	"context"
	"encoding/json"
	"errors"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"testing"
)

type scopeApprover struct {
	subjects []string
	remember bool
}

func (a *scopeApprover) Approve(_ context.Context, _, subject string, _ json.RawMessage) (bool, bool, error) {
	a.subjects = append(a.subjects, subject)
	return true, a.remember, nil
}

// The parser lives in builtin. This deterministic resolver models the complete
// list it hands to the policy, including separate move source/destination.
func policyPaths(args json.RawMessage) ([]string, error) {
	var in struct{ Paths []string }
	err := json.Unmarshal(args, &in)
	return in.Paths, err
}

func policyArgs(paths ...string) json.RawMessage {
	data, _ := json.Marshal(map[string][]string{"paths": paths})
	return data
}

func TestPatchDenyPrecedesBatchReview(t *testing.T) {
	const patch = "apply_patch"
	for _, tool := range []string{"apply_patch", "Edit", "write_file", "edit_file", "multi_edit",
		"delete_range", "delete_symbol", "notebook_edit"} {
		t.Run(tool, func(t *testing.T) {
			p := New("allow", []string{"apply_patch", "Edit"}, []string{"edit_file(from)"},
				[]string{tool + "(protected/*)"})
			p.WorkspaceDir = t.TempDir()
			p.PatchPaths = policyPaths
			for _, paths := range [][]string{
				{"allowed", "from", "protected/to"},
				{"protected/from", "allowed", "to"},
				{"from", filepath.Join(p.WorkspaceDir, "protected", "to")},
			} {
				args := policyArgs(paths...)
				if d, s := p.DecideDetailed(patch, false, args); d != Deny || s != DecisionDenyRule {
					t.Fatalf("preflight accepted %q: %v/%v", paths, d, s)
				}
				subject, err := p.ApprovalSubject(patch, args)
				if err != nil || p.DecideSubject(patch, false, subject) != Deny {
					t.Fatalf("recheck lost paths: %q, %v", subject, err)
				}
				ap, reviewer := &scopeApprover{remember: true}, &fakeAutoReviewer{allow: true}
				g := NewGate(p, ap)
				g.AutoReviewer = reviewer
				g.OnRemember = func(string) { t.Fatal("remembered a partial approval") }
				for _, bypass := range []bool{false, true} {
					g.Bypass = bypass
					ok, reason, err := g.Check(t.Context(), patch, args, false)
					if err != nil || ok || reason == "" || len(ap.subjects) != 0 || reviewer.calls != 0 {
						t.Fatalf("denied batch reached review: %t %q %v", ok, reason, err)
					}
				}
			}
		})
	}
}

func TestPatchFailsClosedWithoutCompleteScope(t *testing.T) {
	g := NewGate(New("allow", []string{"Edit"}, nil, nil), nil)
	g.Bypass = true
	args := policyArgs("a", "b")
	for _, resolver := range []func(json.RawMessage) ([]string, error){
		nil,
		func(json.RawMessage) ([]string, error) { return []string{"a"}, errors.New("invalid tail") },
		func(json.RawMessage) ([]string, error) { return nil, nil },
		func(json.RawMessage) ([]string, error) { return []string{"a", ""}, nil },
	} {
		g.Policy.PatchPaths = resolver
		if allowed, _, _ := g.Check(t.Context(), "apply_patch", args, false); allowed {
			t.Fatal("missing or partial scope failed open")
		}
	}
	if g.Policy.DecideSubject("apply_patch", false, "a") != Deny {
		t.Fatal("flattened batch allowed")
	}
}

func TestPatchFallbackAndAskCoverWholeBatch(t *testing.T) {
	p := New("allow", []string{"Edit(src/*)"}, []string{"write_file(review/*)"}, nil)
	p.PatchPaths = policyPaths
	g := NewGate(p, rejectingApprover{})
	review := &fakeAutoReviewer{allow: true}
	g.AutoReviewer = review
	for _, tc := range []struct {
		tail  string
		want  DecisionSource
		allow bool
		calls int
	}{
		{"src/end", DecisionAllowRule, true, 0},
		{"other/end", DecisionFallback, true, 1},
		{"review/end", DecisionAskRule, false, 1},
	} {
		args := policyArgs("src/first", tc.tail)
		if _, source := p.DecideDetailed("apply_patch", false, args); source != tc.want {
			t.Fatalf("source for %s = %v", tc.tail, source)
		}
		if ok, _, err := g.Check(t.Context(), "apply_patch", args, false); err != nil || ok != tc.allow || review.calls != tc.calls {
			t.Fatalf("%s: allow=%v, err=%v, reviews=%d", tc.tail, ok, err, review.calls)
		}
	}
	p.Mode = Deny
	if p.Decide("apply_patch", false, policyArgs("src/a", "review/b", "other/c")) != Deny {
		t.Fatal("an ask overrode an unmatched path in deny mode")
	}
}

func TestPatchScopeRememberedLiterally(t *testing.T) {
	p := New("ask", nil, nil, nil)
	p.PatchPaths = policyPaths
	ap := &scopeApprover{remember: true}
	g := NewGate(p, ap)
	var saved string
	g.OnRemember = func(rule string) { saved = rule }
	args := policyArgs("a*", "b?", "file (a)=x")
	for range 2 {
		if ok, _, err := g.Check(t.Context(), "apply_patch", args, false); !ok || err != nil {
			t.Fatal(err)
		}
	}
	if len(ap.subjects) != 1 {
		t.Fatalf("approval calls = %d", len(ap.subjects))
	}
	subject := ap.subjects[0]
	var paths []string
	if json.Unmarshal([]byte(subject), &paths) != nil || !slices.Equal(paths, []string{"a*", "b?", "file (a)=x"}) {
		t.Fatalf("incomplete subject %q", subject)
	}
	if saved != SessionGrantKey("apply_patch", subject) || saved != RememberRuleForScope("apply_patch", subject) ||
		!RuleMatchesString(saved, "apply_patch", subject) {
		t.Fatalf("scope rule mismatch: %s", saved)
	}
	loaded := New("ask", []string{saved}, nil, nil)
	loaded.PatchPaths = policyPaths
	for _, changed := range []json.RawMessage{
		policyArgs("ax", "by", "file (a)=x"), policyArgs("a*"), policyArgs("a*", "b?", "file (a)=x", "extra"),
	} {
		next, _ := loaded.ApprovalSubject("apply_patch", changed)
		if loaded.Decide("apply_patch", false, changed) != Ask || RuleMatchesString(saved, "apply_patch", next) {
			t.Fatalf("grant for %s expanded to %s", subject, next)
		}
	}
	if loaded.Decide("edit_file", false, []byte(`{"path":"unrelated"}`)) != Ask ||
		RuleMatchesString("Edit", "apply_patch", subject) || !IsFileMutationTool("apply_patch") {
		t.Fatal("unexpected cross-tool grant")
	}
}

func TestMediaRulesUseFilePaths(t *testing.T) {
	root := t.TempDir()
	denied := filepath.Join(root, "private", "hidden.pdf")
	p := New("ask", []string{"view_image", "read_pdf"}, []string{"read_file(review/*)"},
		[]string{"read_file=" + denied, "read_file(private/*.png)"})
	p.WorkspaceDir = root
	for _, name := range []string{"read_pdf", "view_image"} {
		for _, path := range []string{"private/hidden.pdf", "./private/hidden.pdf", denied,
			"private/img.png", filepath.Join(root, "private", "img.png")} {
			args, _ := json.Marshal(map[string]string{"path": path, "file_path": "allowed", "command": "allowed"})
			if p.Decide(name, false, args) != Deny {
				t.Errorf("%s allowed %q", name, path)
			}
		}
		if runtime.GOOS == "windows" && p.Decide(name, false, []byte(`{"path":"PRIVATE\\IMG.PNG"}`)) != Deny {
			t.Fatalf("Windows path alias allowed: %s", name)
		}
		args := json.RawMessage(`{"path":"review/doc.pdf"}`)
		if p.Decide(name, false, args) != Ask || p.Decide(name, false, []byte(`{"file_path":"allowed"}`)) != Deny {
			t.Fatalf("%s lost read_file constraints", name)
		}
		subject, err := p.ApprovalSubject(name, args)
		rule := SessionGrantRuleForScope(name, subject)
		if err != nil || !strings.HasPrefix(rule, name+"=") || RuleMatchesString(rule, name, "different") {
			t.Fatalf("unexpected media scope %q: %v", rule, err)
		}
	}
}

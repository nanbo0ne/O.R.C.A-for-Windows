package permission_test

import (
	"context"
	"encoding/json"
	"errors"
	"path/filepath"
	"strings"
	"testing"

	"github.com/nanbo0ne/O.R.C.A-for-Windows/internal/permission"
	"github.com/nanbo0ne/O.R.C.A-for-Windows/internal/tool/builtin"
)

// Mirror the host's public risk-review and approval boundary without starting
// a controller, a runtime, a provider request or a shell.
type recordingReview struct {
	calls    []permission.RiskInput
	cancel   context.CancelFunc
	approved []string
}

func (r *recordingReview) Review(_ context.Context, name, subject string, args json.RawMessage, ro bool) (bool, error) {
	r.calls = append(r.calls, permission.RedactedRiskInput(name, subject, args, ro))
	if r.cancel != nil {
		r.cancel()
		return true, nil
	}
	return false, nil
}

func (r *recordingReview) Approve(_ context.Context, name, subject string, _ json.RawMessage) (bool, bool, error) {
	r.approved = append(r.approved, subject)
	return true, true, nil
}

func TestPublicGateScopeAndReview(t *testing.T) {
	root := t.TempDir()
	p := permission.New("allow", nil, nil, nil)
	p.PatchPaths = builtin.PatchPaths
	p.WorkspaceDir = root
	for _, tc := range []struct{ name, raw, forbidden string }{
		{"apply_patch", `{"patch":"*** Begin Patch\n*** Update File: a.go\n*** Move to: nested/b.go\n@@\n-before\n+password = 'masked fixture-value'\n*** End Patch"}`, "fixture-value"},
		{"exec_command", `{"shell":"pwsh","command":"inspect -H 'Authorization: Bearer fixture_token_12345'","workdir":"sub"}`, "fixture_token_12345"},
		{"node_repl_exec", `{"code":"const options = {\"api_key\": \"fixture-value\"};","vars":{"id":"fixture-variable"}}`, "fixture-value"},
		{"python_repl_exec", `{"code":"password = \"masked fixture-value\"","vars":{"id":"fixture-variable"}}`, "fixture-value"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			args := json.RawMessage(tc.raw)
			review := new(recordingReview)
			g := permission.NewGate(p, review)
			g.AutoReviewer = review
			g.OnRemember = func(rule string) {
				if tc.name != "apply_patch" || strings.Contains(rule, tc.forbidden) {
					t.Error("sensitive or stateful grant persisted")
				}
			}
			subject, err := p.ApprovalSubject(tc.name, args)
			if err != nil {
				t.Fatal(err)
			}
			decision, source := p.DecideDetailed(tc.name, false, args)
			if decision != permission.Allow || source != permission.DecisionFallback || p.DecideSubject(tc.name, false, subject) != decision {
				t.Fatalf("preflight disagreement: %v, %v", decision, source)
			}
			if tc.name == "apply_patch" {
				var paths []string
				if json.Unmarshal([]byte(subject), &paths) != nil || len(paths) != 2 || paths[0] != filepath.Join(root, "a.go") || paths[1] != filepath.Join(root, "nested", "b.go") {
					t.Fatal("patch preflight omitted a move path")
				}
			}
			ok, _, err := g.Check(t.Context(), tc.name, args, false)
			if !ok || err != nil || len(review.calls) != 1 || len(review.approved) != 1 || review.approved[0] != subject {
				t.Fatalf("unexpected review/approval: %v %v", ok, err)
			}
			input := review.calls[0]
			if input.Tool != tc.name || input.ReadOnly || input.Operation == "" || len(input.Arguments) == 0 {
				t.Fatal("incomplete risk scope")
			}
			if strings.Contains(input.Operation, tc.forbidden) || strings.Contains(string(input.Arguments), tc.forbidden) ||
				strings.Contains(input.Operation+string(input.Arguments), "fixture-variable") {
				t.Errorf("risk payload exposed synthetic private data")
			}
			if tc.name == "apply_patch" && input.Operation != subject {
				t.Fatal("review missing patch scope")
			}
		})
	}
}

func TestScopedReviewCanceledBeforeAllow(t *testing.T) {
	for name, args := range map[string]string{
		"image_send":       `{"path":"provider/synthetic"}`,
		"exec_command":     `{"command":"fixture","shell":"bash"}`,
		"python_repl_exec": `{"code":"print(1)"}`,
		"apply_patch":      `{"patch":"*** Begin Patch\n*** Add File: synthetic\n+example\n*** End Patch"}`,
	} {
		t.Run(name, func(t *testing.T) {
			ctx, cancel := context.WithCancel(t.Context())
			defer cancel()
			p := permission.New("allow", nil, nil, nil)
			p.PatchPaths = builtin.PatchPaths
			review := &recordingReview{cancel: cancel}
			g := permission.NewGate(p, review)
			g.AutoReviewer = review
			if ok, _, err := g.Check(ctx, name, json.RawMessage(args), false); ok || !errors.Is(err, context.Canceled) || len(review.approved) != 0 {
				t.Fatalf("canceled review allowed execution: %v %v", ok, err)
			}
		})
	}
}

func TestPublicGateRejectsAmbiguousSubjects(t *testing.T) {
	p := permission.New("allow", nil, nil, []string{"Bash(block:*)"})
	g := permission.NewGate(p, nil)
	g.Bypass = true
	for _, tc := range []struct{ name, raw string }{
		{"exec_command", `{"command":"block a","command":"inspect"}`},
		{"exec_command", `{"command":"block b","Command":"inspect"}`},
		{"exec_command", `{"command":"inspect","shell":"bash","Shell":"pwsh"}`},
		{"node_repl_exec", `{"code":"one","code":"two"}`},
		{"python_repl_exec", `{"Code":"one","code":"two"}`},
		{"view_image", `{"path":"private","Path":"public"}`},
		{"read_pdf", `{"path":"private","path":"public"}`},
		{"write_stdin", `{"session_id":"one","chars":"input","chars":""}`},
	} {
		args := json.RawMessage(tc.raw)
		if _, err := p.ApprovalSubject(tc.name, args); err == nil {
			t.Errorf("%s accepted ambiguous args", tc.name)
		}
		if ok, _, _ := g.Check(t.Context(), tc.name, args, false); ok {
			t.Fatalf("%s bypassed approval", tc.name)
		}
	}
	if p.DecideSubject("write_stdin", false, `{"session_id":"one","chars":"input"}`) != permission.Deny {
		t.Fatal("raw input misinterpreted as a poll")
	}
	if p.DecideSubject("exec_command", false, `{"command":"inspect"}`) != permission.Deny {
		t.Fatal("raw command misinterpreted as a scoped approval")
	}
}

package control

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"testing/synctest"
	"time"

	"github.com/nanbo0ne/O.R.C.A-for-Windows/internal/agent"
	"github.com/nanbo0ne/O.R.C.A-for-Windows/internal/agent/testutil"
	"github.com/nanbo0ne/O.R.C.A-for-Windows/internal/event"
	"github.com/nanbo0ne/O.R.C.A-for-Windows/internal/permission"
	"github.com/nanbo0ne/O.R.C.A-for-Windows/internal/provider"
	"github.com/nanbo0ne/O.R.C.A-for-Windows/internal/tool"
	"github.com/nanbo0ne/O.R.C.A-for-Windows/internal/tool/builtin"
)

type reviewOutcome struct {
	allowed bool
	err     error
}

func checkReviewGate(ctx context.Context, gate *permission.Gate, tool, args string) <-chan reviewOutcome {
	done := make(chan reviewOutcome, 1)
	go func() {
		ok, _, err := gate.Check(ctx, tool, json.RawMessage(args), false)
		done <- reviewOutcome{ok, err}
	}()
	return done
}

func TestRiskManualDecisionSurvivesModeSync(t *testing.T) {
	for _, tc := range []struct {
		name, tool, args, mode string
	}{
		{"tab-reactivation", "exec_command", `{"command":"inspect","shell":"pwsh"}`, ToolApprovalAuto},
		{"image-send", "image_send", `{"destination_model":"synthetic/vision"}`, ToolApprovalAuto},
		{"ask-back-to-auto", "edit_file", `{"path":"sample.txt","old_string":"before","new_string":"after"}`, ToolApprovalAsk},
		{"yolo", "exec_command", `{"command":"inspect"}`, ToolApprovalYolo},
		{"trusted", "write_file", `{"path":"report.txt","content":"fixture"}`, "trusted"},
		{"computer", "computer_click", `{"x":2,"y":4}`, "computer"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				ctx, cancel := context.WithCancel(t.Context())
				defer cancel()
				events := make(chan event.Event, 6)
				classifier := &fakeRiskClassifier{assessment: permission.RiskAssessment{Level: permission.RiskHigh}}
				c := New(Options{Policy: permission.New("ask", nil, nil, nil), RiskClassifier: classifier,
					Sink: event.FuncSink(func(e event.Event) {
						if e.Kind == event.ApprovalRequest || e.Kind == event.ApprovalResolved {
							events <- e
						}
					})})
				c.SetToolApprovalMode(ToolApprovalAuto)
				done := checkReviewGate(ctx, c.newInteractiveGate(), tc.tool, tc.args)
				synctest.Wait()
				if classifier.calls != 1 || len(events) != 1 {
					t.Fatalf("expected one escalation; reviews=%d events=%d", classifier.calls, len(events))
				}
				first := <-events
				id := first.Approval.ID
				if first.Kind != event.ApprovalRequest || id == "" || first.Approval.Tool != tc.tool {
					t.Fatal("missing manual decision")
				}
				switch tc.mode {
				case "trusted":
					c.SetTrustedAutomationAccess(true)
				case "computer":
					c.SetTrustedComputerUseAccess(true)
				default:
					c.SetToolApprovalMode(tc.mode)
					c.SetToolApprovalMode(ToolApprovalAuto)
				}
				c.Approve("other-id", true, false, false)
				synctest.Wait()
				if len(done) != 0 || len(events) != 0 {
					t.Fatal("reapplying permissions resolved an escalated risk without the user")
				}
				c.ReplayPendingPrompts()
				if len(events) != 1 || (<-events).Approval != first.Approval {
					t.Fatal("manual review must replay with the original ID")
				}
				if tc.mode == "computer" {
					cancel()
				} else {
					c.Approve(id, false, false, false)
				}
				synctest.Wait()
				result := <-done
				if result.allowed || !errors.Is(result.err, ctx.Err()) {
					t.Fatalf("expected refusal or cancellation, got %+v", result)
				}
				c.ReplayPendingPrompts()
				if len(events) != 1 {
					t.Fatal("expected one final resolution")
				}
				if resolved := <-events; resolved.Kind != event.ApprovalResolved || resolved.Approval.ID != id {
					t.Fatal("resolution did not match the risk request")
				}
			})
		})
	}
}

func TestRiskManualModeChangesBeforeResult(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		ctx, cancel := context.WithCancel(t.Context())
		defer cancel()
		ch := make(chan provider.Chunk, 2)
		recorder := newRiskAuditRecorder()
		c := New(Options{Policy: permission.New("ask", nil, nil, nil), Sink: recorder,
			RiskClassifier: NewProviderRiskClassifier(riskStreamProvider{ch})})
		c.SetToolApprovalMode(ToolApprovalAuto)
		done := checkReviewGate(ctx, c.newInteractiveGate(), "exec_command", `{"command":"inspect"}`)
		synctest.Wait()
		if len(recorder.approvals) != 0 || len(done) != 0 || len(recorder.snapshot()) != 0 {
			t.Fatal("expected an in-flight review")
		}
		c.SetToolApprovalMode(ToolApprovalYolo)
		ch <- provider.Chunk{Type: provider.ChunkText, Text: `{"level":"high","reason":"synthetic"}`}
		ch <- provider.Chunk{Type: provider.ChunkDone}
		close(ch)
		synctest.Wait()
		if len(recorder.approvals) != 1 || len(done) != 0 {
			t.Fatal("later mode bypassed the originating gate's manual review")
		}
		c.Approve(<-recorder.approvals, false, false, false)
		if r := <-done; r.allowed || r.err != nil {
			t.Fatal("manual refusal was not applied")
		}
	})
}

func TestRiskExplicitAskRemainsDistinct(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		ctx, cancel := context.WithCancel(t.Context())
		defer cancel()
		recorder := newRiskAuditRecorder()
		c := New(Options{Policy: permission.New("ask", nil, []string{"write_file"}, nil), Sink: recorder})
		c.SetToolApprovalMode(ToolApprovalAuto)
		done := checkReviewGate(ctx, c.newInteractiveGate(), "write_file", `{"path":"a.txt","content":"fixture"}`)
		synctest.Wait()
		c.SetToolApprovalMode(ToolApprovalAuto)
		synctest.Wait()
		if len(recorder.approvals) != 1 || len(done) != 0 || len(recorder.snapshot()) != 0 {
			t.Fatal("explicit Ask must remain pending in Auto without calling the reviewer")
		}
		c.SetToolApprovalMode(ToolApprovalYolo)
		synctest.Wait()
		if len(done) == 0 {
			t.Fatal("explicit Ask was incorrectly treated as an escalated risk")
		}
		if r := <-done; !r.allowed || r.err != nil {
			t.Fatal("ordinary Ask did not follow the mode switch")
		}
	})
}

func TestRiskManualQueuedBehindAnotherDecision(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		ctx, cancel := context.WithCancel(t.Context())
		defer cancel()
		recorder := newRiskAuditRecorder()
		c := New(Options{Policy: permission.New("ask", nil, nil, nil), Sink: recorder,
			RiskClassifier: &fakeRiskClassifier{assessment: permission.RiskAssessment{Level: permission.RiskHigh}}})
		c.SetToolApprovalMode(ToolApprovalAuto)
		gate := c.newInteractiveGate()
		const raw = `{"path":"fixture.txt","content":"test"}`
		first := checkReviewGate(ctx, gate, "write_file", raw)
		id := <-recorder.approvals
		queued := make(chan struct{})
		second := checkReviewGate(provider.WithTaskHumanWait(ctx, func() func() {
			close(queued)
			return func() {}
		}), gate, "write_file", raw)
		<-queued
		if len(recorder.snapshot()) != 2 || len(recorder.approvals) != 0 {
			t.Fatal("expected two escalations and only one visible prompt")
		}
		c.Approve(id, true, true, false)
		synctest.Wait()
		if r := <-first; !r.allowed || r.err != nil {
			t.Fatal("explicit approval was not applied")
		}
		if len(second) != 0 || len(recorder.approvals) != 1 {
			t.Fatal("a grant for another operation answered an already escalated request")
		}
		c.Approve(<-recorder.approvals, false, false, false)
		if r := <-second; r.allowed || r.err != nil {
			t.Fatal("second decision was not respected")
		}
	})
}

func TestRiskManualSensitiveOrInconclusiveWrites(t *testing.T) {
	for _, tc := range []struct {
		name, tool, args string
		failure          bool
	}{
		{"credentials", "write_file", `{"path":"note.txt","content":"password=synthetic-value"}`, false},
		{"missing-body", "write_file", `{"path":"note.txt"}`, false},
		{"empty-body", "write_file", `{"path":"note.txt","content":""}`, false},
		{"credential-target", "edit_file", `{"path":".env","old_string":"before","new_string":"after"}`, false},
		{"old-token", "edit_file", `{"path":"note.txt","old_string":"token=synthetic-value","new_string":"new"}`, false},
		{"nested-secret", "multi_edit", `{"path":"note.txt","edits":[{"old_string":"before","new_string":"api_key=synthetic-value"}]}`, false},
		{"ambiguous-key", "write_file", `{"path":"note.txt","content":"a","Content":"b"}`, false},
		{"patch-delete", "apply_patch", `{"patch":"*** Begin Patch\n*** Delete File: prior.txt\n*** End Patch"}`, false},
		{"patch-secret", "apply_patch", `{"patch":"*** Begin Patch\n*** Add File: note.txt\n+password=synthetic-value\n*** End Patch"}`, false},
		{"patch-removal", "apply_patch", `{"input":"*** Begin Patch\n*** Update File: note.txt\n@@\n-removed\n*** End Patch"}`, false},
		{"unavailable-write", "write_file", `{"path":"note.txt","content":"example"}`, true},
		{"unavailable", "edit_file", `{"path":"note.txt","old_string":"foo","new_string":"bar"}`, true},
		{"unavailable-patch", "apply_patch", `{"input":"*** Begin Patch\n*** Add File: sample.txt\n+fixture\n*** End Patch"}`, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				ctx, cancel := context.WithCancel(t.Context())
				defer cancel()
				p := permission.New("ask", nil, nil, nil)
				p.PatchPaths = builtin.PatchPaths
				recorder := newRiskAuditRecorder()
				classifier := &fakeRiskClassifier{assessment: permission.RiskAssessment{Level: permission.RiskLow}}
				if tc.failure {
					classifier.err = context.DeadlineExceeded
				}
				c := New(Options{Policy: p, RiskClassifier: classifier, Sink: recorder})
				c.SetToolApprovalMode(ToolApprovalAuto)
				done := checkReviewGate(ctx, c.newInteractiveGate(), tc.tool, tc.args)
				synctest.Wait()
				if len(done) != 0 || len(recorder.approvals) != 1 {
					t.Fatal("sensitive or inconclusive mutation must reach a human")
				}
				if !tc.failure && classifier.calls != 0 {
					t.Fatal("sensitive or ambiguous input must not be sent for remote review")
				}
				id := <-recorder.approvals
				c.SetToolApprovalMode(ToolApprovalAuto)
				c.Approve(id, false, false, false)
				if r := <-done; r.allowed || r.err != nil {
					t.Fatalf("write should be rejected: %+v", r)
				}
				if audits := recorder.snapshot(); len(audits) != 1 || audits[0].Result != "manual_review" {
					t.Fatalf("missing manual audit: %+v", audits)
				}
			})
		})
	}
}

func TestRiskManualWriteWithoutClassifier(t *testing.T) {
	recorder := newRiskAuditRecorder()
	c := New(Options{Sink: recorder})
	allow, err := c.Review(t.Context(), "write_file", "a.txt", json.RawMessage(`{"path":"a.txt","content":"example"}`), false)
	if err != nil || allow {
		t.Fatal("the gate needs (false, nil) to ask instead of falling back to allow")
	}
	if audits := recorder.snapshot(); len(audits) != 1 || audits[0].Result != "manual_review" || audits[0].ErrorType != "unavailable" {
		t.Fatalf("unexpected audit: %+v", audits)
	}
}

func TestRiskWorkflowResolvedWriteStaysLocal(t *testing.T) {
	root := t.TempDir()
	const marker = "SYNTHETIC-CONTRACT-47"
	if err := os.WriteFile(filepath.Join(root, "local.txt"), []byte(marker), 0o600); err != nil {
		t.Fatal(err)
	}
	reg := tool.NewRegistry()
	for _, b := range (builtin.Workspace{Dir: root}).Tools("read_file", "write_file") {
		reg.Add(b)
	}
	reg.Add(agent.NewWorkflowTool(reg, t.TempDir(), root))
	const plan = `{"id":"local","items":[{"id":"row","src":"local.txt","dst":"safe.txt"}],"steps":[
		{"id":"source","tool":"read_file","args":{"path":{"$ref":"item.src"}}},
		{"id":"save","tool":"write_file","args":{"path":{"$ref":"item.dst"},"content":{"$ref":"source"}}}
	],"return":[]}`
	main := testutil.NewMock("synthetic",
		testutil.Turn{ToolCalls: []provider.ToolCall{{ID: "copy", Name: "workflow", Arguments: plan}}},
		testutil.Turn{Text: "Finished."})
	low := testutil.Turn{Text: `{"level":"low","reason":"synthetic"}`}
	reviewer := testutil.NewMock("reviewer", low, low)
	sink := newRiskAuditRecorder()
	c := New(Options{Policy: permission.New("ask", nil, nil, nil), RiskClassifier: NewProviderRiskClassifier(reviewer), Sink: sink})
	c.SetToolApprovalMode(ToolApprovalAuto)
	a := agent.New(main, reg, agent.NewSession("synthetic"), agent.Options{Gate: c.newInteractiveGate(), MaxSteps: 3}, sink)
	ctx, cancel := context.WithTimeout(agent.WithParentSession(t.Context(), "synthetic"), 3*time.Second)
	defer cancel()
	if err := a.Run(ctx, "Run the synthetic copy."); err != nil {
		t.Fatal(err)
	}
	dst := filepath.Join(root, "safe.txt")
	if b, err := os.ReadFile(dst); err != nil || !strings.Contains(string(b), marker) {
		t.Fatalf("expected local write with resolved contents: %v", err)
	}
	requests := reviewer.Requests()
	if len(requests) != 2 {
		t.Fatalf("expected workflow and child write reviews, got %d", len(requests))
	}
	for i, req := range requests {
		wire, err := json.Marshal(req.Messages)
		if err != nil || strings.Contains(string(wire), marker) || req.Purpose != provider.RequestPurposeClassifier || len(req.Messages) != 2 {
			t.Fatalf("unexpected review request %d or disclosed file body", i)
		}
		var input permission.RiskInput
		if err := json.Unmarshal([]byte(req.Messages[1].Content), &input); err != nil {
			t.Fatal(err)
		}
		if i == 0 && input.Tool != "workflow" {
			t.Fatal("missing outer review")
		}
		if i == 1 && (input.Tool != "write_file" || input.Operation != dst || !strings.Contains(string(input.Arguments), `"body_omitted":true`)) {
			t.Fatalf("expected redacted child metadata for %q, got tool=%s operation=%q", dst, input.Tool, input.Operation)
		}
	}
}

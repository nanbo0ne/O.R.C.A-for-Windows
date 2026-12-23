package agent

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/nanbo0ne/O.R.C.A-for-Windows/internal/provider"
)

func TestWorkflowPermissionBlockedWrite(t *testing.T) {
	allow, requests := false, 0
	f := workflowWithStore(t, func(_ context.Context, name string, _ json.RawMessage, _ bool) (bool, string, error) {
		if name == "write_file" {
			requests++
			return allow, "private refusal", nil
		}
		return true, "", nil
	})
	const plan = `{"id":"blocked","items":[{"id":"first"},{"id":"second"}],"steps":[{"id":"save","tool":"write_file","args":{"path":{"$ref":"item.id"},"content":"ok"}}]}`
	call := provider.ToolCall{ID: "wf", Name: "workflow", Arguments: plan}
	out := f.a.executeOne(workflowSession(), call)
	if !out.blocked || out.errMsg == "" || !strings.HasPrefix(out.output, "blocked:") ||
		!strings.Contains(out.output, `"blocked":1`) || !strings.Contains(out.output, `"pending":1`) ||
		strings.Contains(out.output, "private refusal") || requests != 1 {
		t.Fatalf("lost refusal: %+v requests=%d", out, requests)
	}
	if _, storm := batchStormSignature([]provider.ToolCall{call}, []toolOutcome{out}); storm {
		t.Fatal("permission denial counted as an execution storm")
	}
	if entries, err := os.ReadDir(f.root); err != nil || len(entries) != 0 {
		t.Fatalf("unexpected writes: %v %v", entries, err)
	}
	if _, wrote := f.a.evidence.LatestSuccessfulWriterIndex(); wrote || f.a.evidence.FailureCount() != 0 || f.a.finalReadinessFailure() != "" {
		t.Fatal("denied workflow counted as a write or execution failure")
	}
	allow = true
	call.Arguments = workflowResume(plan)
	out = f.a.executeOne(workflowSession(), call)
	if out.errMsg != "" || out.blocked || requests != 3 || !strings.Contains(out.output, `"done":2`) {
		t.Fatalf("resume did not reauthorize both writes: %+v requests=%d", out, requests)
	}
	for _, file := range []string{"first", "second"} {
		workflowWantFile(t, filepath.Join(f.root, file), "ok")
	}
}

func TestWorkflowPermissionMixedReads(t *testing.T) {
	for _, tc := range []struct {
		name, other string
		wantBlocked bool
	}{
		{"allowed sibling", "present", true},
		{"failed sibling", "missing", false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := workflowWithStore(t, func(_ context.Context, name string, args json.RawMessage, _ bool) (bool, string, error) {
				return name != "read_file" || !strings.Contains(string(args), "denied"), "not allowed", nil
			})
			workflowFile(t, filepath.Join(f.root, "present"), "ok")
			input := `{"parallel":2,"on_error":"continue","items":[{"id":"denied"},{"id":"` + tc.other + `"}],"steps":[{"id":"r","tool":"read_file","args":{"path":{"$ref":"item.id"}}}]}`
			out := f.a.executeOne(workflowSession(), provider.ToolCall{ID: "wf", Name: "workflow", Arguments: input})
			if out.blocked != tc.wantBlocked || out.errMsg == "" || !strings.Contains(out.output, `"blocked":1`) {
				t.Fatalf("incorrect workflow outcome: %+v", out)
			}
			if tc.wantBlocked {
				if f.a.evidence.FailureCount() != 0 || !strings.Contains(out.output, `"done":1`) {
					t.Fatalf("successful sibling lost or refusal counted as failure: %s", out.output)
				}
			} else if f.a.evidence.FailureCount() != 1 || !f.a.finalReadinessCheck().failedAction || !strings.Contains(out.output, `"failed":1`) {
				t.Fatalf("real failure lost or duplicated: %s", out.output)
			}
		})
	}
}

func TestWorkflowPermissionDeniedVerification(t *testing.T) {
	f := workflowWithStore(t, func(_ context.Context, name string, _ json.RawMessage, _ bool) (bool, string, error) {
		return name != "read_file", "not allowed", nil
	})
	const plan = `{"id":"verify","steps":[{"id":"save","tool":"write_file","args":{"path":"out","content":"written"}}]}`
	out := f.a.executeOne(workflowSession(), provider.ToolCall{ID: "wf", Name: "workflow", Arguments: plan})
	if out.blocked || out.errMsg == "" || !strings.Contains(out.output, `"status":"review"`) ||
		f.a.evidence.FailureCount() != 1 || !f.a.finalReadinessCheck().failedAction {
		t.Fatalf("unverified delivery treated as pure denial: %+v", out)
	}
	workflowWantFile(t, filepath.Join(f.root, "out"), "written")
}

func TestWorkflowPermissionMixedFailures(t *testing.T) {
	for _, tc := range []struct {
		name, tool, input, status string
		denyAt                    int
	}{
		{"denied retry", "read_file", `{"retries":1,"steps":[{"id":"r","tool":"read_file","args":{"path":"missing"}}]}`, "blocked", 2},
		{"uncertain writer", "edit_file", `{"id":"mixed","on_error":"continue","items":[{"id":"denied"},{"id":"missing"}],"steps":[{"id":"edit","tool":"edit_file","args":{"path":{"$ref":"item.id"},"old_string":"a","new_string":"b"}}]}`, "uncertain", 1},
	} {
		t.Run(tc.name, func(t *testing.T) {
			requests := 0
			f := newWorkflowFixture(t, func(_ context.Context, name string, _ json.RawMessage, _ bool) (bool, string, error) {
				if name == tc.tool {
					requests++
					return requests != tc.denyAt, "not allowed", nil
				}
				return true, "", nil
			}, nil)
			out := f.a.executeOne(workflowSession(), provider.ToolCall{ID: "wf", Name: "workflow", Arguments: tc.input})
			if requests != 2 || out.blocked || out.errMsg == "" || !strings.Contains(out.output, `"blocked":1`) ||
				!strings.Contains(out.output, `"status":"`+tc.status+`"`) || f.a.evidence.FailureCount() != 1 {
				t.Fatalf("failure lost or duplicated: %+v requests=%d", out, requests)
			}
			if failure, ok := f.a.evidence.LatestUnrecoveredFailure(); !ok || failure.ToolName != tc.tool {
				t.Fatalf("original failure lost: %+v", failure)
			}
		})
	}
}

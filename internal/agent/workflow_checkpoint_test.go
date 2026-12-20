package agent

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
)

// Exercise a full manifest with two independent sets of identical basenames.
// Interrupt between items, then reconstruct the agent and verify both replays.
func TestWorkflowFullManifestRestart(t *testing.T) {
	const total, stop = 128, 57
	type item struct {
		ID     string `json:"id"`
		Source string `json:"src"`
		Output string `json:"dst"`
		Text   string `json:"text"`
	}
	var items []item
	ctx, cancel := context.WithCancel(workflowSession())
	defer cancel()
	writes := 0
	gate := func(_ context.Context, name string, args json.RawMessage, _ bool) (bool, string, error) {
		if name == "write_file" {
			writes++
		} else if writes == stop && name == "read_file" && strings.Contains(string(args), "page57.txt") {
			// Interrupt at the first source read of the next item, after verification.
			cancel()
		}
		return true, "", nil
	}
	f := newWorkflowFixture(t, gate, nil)
	for i := range total {
		dir := fmt.Sprintf("batch %d", i/64)
		if i%64 == 0 {
			if err := os.Mkdir(filepath.Join(f.root, dir), 0700); err != nil {
				t.Fatal(err)
			}
		}
		stem := fmt.Sprintf("%s/page%02d", dir, i%64)
		v := item{fmt.Sprintf("row%d", i), stem + ".txt", stem + ".zh.txt", fmt.Sprintf("\u6837\u672c %d", i)}
		items = append(items, v)
		workflowFile(t, filepath.Join(f.root, v.Source), "original "+v.ID)
	}
	raw, err := json.Marshal(items)
	if err != nil {
		t.Fatal(err)
	}
	plan := `{"id":"manifest","items":` + string(raw) + `,"steps":[
		{"id":"source","tool":"read_file","args":{"path":{"$ref":"item.src"}}},
		{"id":"save","tool":"write_file","args":{"path":{"$ref":"item.dst"},"content":{"$ref":"item.text"}}}
	],"return":[]}`
	if _, err := f.execute(ctx, plan); !errors.Is(err, context.Canceled) || writes != stop {
		t.Fatalf("cancellation: %v, %d writes", err, writes)
	}
	for i, v := range items {
		path := filepath.Join(f.root, v.Output)
		if i < stop {
			workflowWantFile(t, path, v.Text)
		} else if _, err := os.Stat(path); !os.IsNotExist(err) {
			t.Fatalf("unexpected file at interruption: %s, %v", v.ID, err)
		}
	}
	for _, skipped := range []int{stop, total} {
		restored := workflowAt(f.root, f.dir, gate, nil)
		out, err := restored.execute(workflowSession(), workflowResume(plan))
		var report workflowReport
		if err != nil || json.Unmarshal([]byte(out), &report) != nil || len(report.Items) != total ||
			report.Counts["skipped"] != skipped || report.Counts["done"] != total-skipped || writes != total {
			t.Fatalf("resume: %v, status=%v, writes=%d, expected skipped=%d", err, report.Counts, writes, skipped)
		}
		for i, v := range items {
			if report.Items[i].ID != v.ID {
				t.Fatalf("manifest order at %d: %s", i, report.Items[i].ID)
			}
			workflowWantFile(t, filepath.Join(f.root, v.Source), "original "+v.ID)
			workflowWantFile(t, filepath.Join(f.root, v.Output), v.Text)
		}
	}
}

const workflowEditPlan = `{"id":"batch","items":[{"id":"a"},{"id":"b"},{"id":"c"}],"steps":[
    {"id":"edit","tool":"edit_file","args":{"path":{"$ref":"item.id"},"old_string":"seed","new_string":"seed-changed"}},
    {"id":"check","tool":"read_file","args":{"path":{"$ref":"item.id"}}}
]}`

func TestWorkflowResumeAcrossAgentsAndRejectMismatches(t *testing.T) {
	ctx, cancel := context.WithCancel(workflowSession())
	defer cancel()
	var writes, readsAfterSecondWrite int
	f := newWorkflowFixture(t, func(_ context.Context, name string, _ json.RawMessage, _ bool) (bool, string, error) {
		if name == "edit_file" {
			writes++
		} else if writes == 2 {
			// Interrupt the planned read, after the gated delivery check.
			readsAfterSecondWrite++
			if readsAfterSecondWrite == 2 {
				cancel()
			}
		}
		return true, "", nil
	}, nil)
	for _, id := range []string{"a", "b", "c"} {
		workflowFile(t, filepath.Join(f.root, id), "seed")
	}
	if _, err := f.execute(ctx, workflowEditPlan); !errors.Is(err, context.Canceled) || writes != 2 {
		t.Fatalf("interruption: %v writes=%d", err, writes)
	}
	workflowWantFile(t, filepath.Join(f.root, "a"), "seed-changed")
	workflowWantFile(t, filepath.Join(f.root, "b"), "seed-changed")
	workflowWantFile(t, filepath.Join(f.root, "c"), "seed")

	var calls []string
	resumed := workflowAt(f.root, f.dir, func(_ context.Context, n string, _ json.RawMessage, _ bool) (bool, string, error) {
		calls = append(calls, n)
		return true, "", nil
	}, nil)
	again := `{"resume":true,` + workflowEditPlan[1:]
	if _, err := resumed.execute(workflowSession(), workflowEditPlan); err == nil {
		t.Fatal("reused id silently restarted")
	}
	if _, err := resumed.execute(WithParentSession(context.Background(), "other"), again); err == nil {
		t.Fatal("cross-session resume allowed")
	}
	if _, err := workflowAt(t.TempDir(), f.dir, nil, nil).execute(workflowSession(), again); err == nil {
		t.Fatal("cross-workspace resume allowed")
	}
	if _, err := resumed.execute(workflowSession(), strings.Replace(again, "seed-changed", "different", 1)); err == nil {
		t.Fatal("changed plan accepted")
	}
	if len(calls) != 0 {
		t.Fatalf("mismatched resume dispatched calls: %v", calls)
	}
	out, err := resumed.execute(workflowSession(), again)
	if err != nil || !strings.Contains(out, `"skipped":1`) || strings.Join(calls, ",") != "read_file,read_file,read_file,edit_file,read_file,read_file" {
		t.Fatalf("resume: %q %v calls=%v", out, err, calls)
	}
	for _, id := range []string{"a", "b", "c"} {
		workflowWantFile(t, filepath.Join(f.root, id), "seed-changed")
	}
	if resumed.a.evidence.HasSuccessfulWrite([]string{filepath.Join(f.root, "b")}) {
		t.Fatal("skipped write minted a fresh receipt")
	}
	calls = nil
	out, err = resumed.execute(workflowSession(), again)
	if err != nil || strings.Join(calls, ",") != "read_file,read_file,read_file" || !strings.Contains(out, `"skipped":3`) || strings.Contains(out, "seed") {
		t.Fatalf("completed replay: %q %v calls=%v", out, err, calls)
	}
	calls = nil
	path := filepath.Join(f.dir, "workflows", bytesHash([]byte("test-session")), bytesHash([]byte("batch"))+".json")
	data, err := os.ReadFile(path)
	if err != nil || strings.Contains(string(data), "seed") || strings.Contains(string(data), f.root) {
		t.Fatalf("checkpoint retained input/output: %q %v", data, err)
	}
	var state workflowSnapshot
	if err := json.Unmarshal(data, &state); err != nil {
		t.Fatal(err)
	}
	state.Items["a"] = workflowMark{}
	damaged, _ := json.Marshal(state)
	workflowFile(t, path, string(damaged))
	if _, err := resumed.execute(workflowSession(), again); err == nil || len(calls) != 0 {
		t.Fatal("progress corruption caused replay")
	}
	state.Items["a"] = workflowMark{Pending: 16}
	state.Checksum = state.checksum()
	damaged, _ = json.Marshal(state)
	workflowFile(t, path, string(damaged))
	if _, err := resumed.execute(workflowSession(), again); err == nil || len(calls) != 0 {
		t.Fatal("invalid write index accepted")
	}
	workflowFile(t, path, "{}")
	if _, err := resumed.execute(workflowSession(), again); err == nil || len(calls) != 0 {
		t.Fatal("corrupt checkpoint replayed")
	}
}

type workflowCrashHook struct{ ToolHooks }

func (workflowCrashHook) PreToolUse(context.Context, string, json.RawMessage) (bool, string) {
	return false, ""
}
func (workflowCrashHook) PostToolUse(context.Context, string, json.RawMessage, string) {
	panic("simulated exit after side effect")
}

func TestWorkflowCrashAfterWriteAndSessionLock(t *testing.T) {
	const plan = `{"id":"crash","steps":[{"id":"write","tool":"write_file","args":{"path":"x","content":"written"}}]}`
	resume := `{"resume":true,` + plan[1:]
	var second *workflowFixture
	f := newWorkflowFixture(t, func(ctx context.Context, _ string, _ json.RawMessage, _ bool) (bool, string, error) {
		if _, err := second.execute(workflowSession(), resume); err == nil || !strings.Contains(err.Error(), "busy") {
			t.Fatalf("second writer got lock: %v", err)
		}
		return true, "", nil
	}, nil)
	second = workflowAt(f.root, f.dir, func(context.Context, string, json.RawMessage, bool) (bool, string, error) {
		t.Fatal("uncertain write dispatched")
		return false, "", nil
	}, nil)
	f.a.hooks = workflowCrashHook{}
	func() {
		defer func() {
			if recover() != "simulated exit after side effect" {
				t.Fatal("missing simulated crash")
			}
		}()
		_, _ = f.execute(workflowSession(), plan)
	}()
	path := filepath.Join(f.root, "x")
	workflowWantFile(t, path, "written")
	workflowFile(t, path, "manual correction")
	out, err := second.execute(workflowSession(), resume)
	if err == nil || !strings.Contains(out, `"status":"uncertain"`) {
		t.Fatalf("crash not flagged: %q %v", out, err)
	}
	workflowWantFile(t, path, "manual correction")
}

func TestWorkflowFailedWriterIsNotRetried(t *testing.T) {
	var calls int
	f := newWorkflowFixture(t, func(ctx context.Context, name string, _ json.RawMessage, _ bool) (bool, string, error) {
		calls++
		return true, "", nil
	}, nil)
	in := `{"id":"failed","retries":2,"steps":[{"id":"save","tool":"edit_file","args":{"path":"missing","old_string":"a","new_string":"b"}}]}`
	for _, req := range []string{in, `{"resume":true,` + in[1:]} {
		out, err := f.execute(workflowSession(), req)
		if err == nil || !strings.Contains(out, `"status":"uncertain"`) || calls != 1 {
			t.Fatalf("failed writer replayed: %q %v calls=%d", out, err, calls)
		}
	}
}

func TestWorkflowCheckpointLifecyclePath(t *testing.T) {
	dir := t.TempDir()
	parent := "../untrusted/session"
	got, err := WorkflowCheckpointDir(dir, parent)
	if err != nil || filepath.Dir(got) != filepath.Join(dir, "workflows") || filepath.Base(got) != bytesHash([]byte(parent)) {
		t.Fatalf("unsafe session directory: %q %v", got, err)
	}
	if _, err := os.Stat(got); !os.IsNotExist(err) {
		t.Fatal("lookup created state")
	}
	if _, err := WorkflowCheckpointDir(dir, ""); err == nil {
		t.Fatal("accepted empty session")
	}
	if _, err := WorkflowCheckpointDir("relative", parent); err == nil {
		t.Fatal("accepted relative session directory")
	}
}

func TestWorkflowCheckpointSymlinkRejected(t *testing.T) {
	f := newWorkflowFixture(t, nil, nil)
	external := filepath.Join(f.dir, "target")
	if err := os.Mkdir(external, 0o700); err != nil {
		t.Fatal(err)
	}
	if runtime.GOOS == "windows" {
		// Directory junctions work without SeCreateSymbolicLinkPrivilege.
		cmd := exec.Command("cmd.exe", "/d", "/c", "mklink", "/J", "workflows", "target")
		cmd.Dir = f.dir
		if out, err := cmd.CombinedOutput(); err != nil {
			t.Fatalf("junction fixture: %s %v", out, err)
		}
	} else if err := os.Symlink(external, filepath.Join(f.dir, "workflows")); err != nil {
		t.Fatal(err)
	}
	if _, err := f.execute(workflowSession(), workflowEditPlan); err == nil {
		t.Fatal("accepted symlink storage")
	}
	if files, err := os.ReadDir(external); err != nil || len(files) != 0 {
		t.Fatalf("external state modified: %v %v", files, err)
	}
}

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

	"github.com/nanbo0ne/O.R.C.A-for-Windows/internal/diff"
	"github.com/nanbo0ne/O.R.C.A-for-Windows/internal/event"
)

const workflowDeliveryPlan = `{"id":"delivery","steps":[{"id":"save","tool":"write_file","args":{"path":"out","content":"verified"}}]}`

func workflowResume(plan string) string { return `{"resume":true,` + plan[1:] }

func workflowCheckStatus(t *testing.T, f *workflowFixture, plan, status string) {
	t.Helper()
	out, err := f.execute(workflowSession(), plan)
	if (err == nil) != (status == "done" || status == "skipped") || !strings.Contains(out, `"status":"`+status+`"`) {
		t.Fatalf("expected %s: %s %v", status, out, err)
	}
}

func workflowReadDeliveryState(t *testing.T, f *workflowFixture) (string, workflowSnapshot) {
	t.Helper()
	dir, err := WorkflowCheckpointDir(f.dir, "test-session")
	if err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(dir, bytesHash([]byte("delivery"))+".json")
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	var snapshot workflowSnapshot
	if json.Unmarshal(data, &snapshot) != nil || snapshot.Checksum != snapshot.checksum() ||
		strings.Contains(string(data), "verified") || strings.Contains(string(data), "t3xt#A42") || strings.Contains(string(data), "output.txt") {
		t.Fatal("checkpoint corrupt or retained plaintext")
	}
	return path, snapshot
}

func TestWorkflowDeliveryFingerprintAndDrift(t *testing.T) {
	for _, tc := range []struct{ tool, args string }{
		{"write_file", `"content":"t3xt#A42"`},
		{"edit_file", `"old_string":"base","new_string":"t3xt#A42"`},
		{"multi_edit", `"edits":[{"old_string":"base","new_string":"next"},{"old_string":"next","new_string":"t3xt#A42"}]`},
	} {
		t.Run(tc.tool, func(t *testing.T) {
			plan := fmt.Sprintf(`{"id":"delivery","steps":[{"id":"save","tool":%q,"args":{"path":"output.txt",%s}}]}`, tc.tool, tc.args)
			resume := workflowResume(plan)
			var writes, reads, snapshots int
			var target string
			f := newWorkflowFixture(t, func(_ context.Context, n string, args json.RawMessage, ro bool) (bool, string, error) {
				if ro {
					var p struct{ Path string }
					if n != "read_file" || json.Unmarshal(args, &p) != nil || p.Path != target {
						t.Fatalf("unexpected verification %s %s", n, args)
					}
					reads++
				} else {
					writes++
				}
				return true, "", nil
			}, event.FuncSink(func(e event.Event) {
				if e.Kind == event.ToolResult && e.Tool.Name == "read_file" && (strings.Contains(e.Tool.Output, "t3xt#A42") || strings.Contains(e.Tool.Output, "personal")) {
					t.Error("verification disclosed output")
				}
			}))
			f.a.SetPreEditHook(func(diff.Change) { snapshots++ })
			target = filepath.Join(f.root, "output.txt")
			workflowFile(t, target, "base")
			workflowCheckStatus(t, f, plan, "done")
			workflowWantFile(t, target, "t3xt#A42")
			_, s := workflowReadDeliveryState(t, f)
			key := workflowTargetKey(target)
			if s.Items["one"].Targets[1] != key || s.Digests[key] != bytesHash([]byte("t3xt#A42")) {
				t.Fatal("missing destination fingerprint")
			}
			workflowCheckStatus(t, f, resume, "skipped")
			info, err := os.Stat(target)
			if err != nil {
				t.Fatal(err)
			}
			workflowFile(t, target, "personal")
			if err := os.Chtimes(target, info.ModTime(), info.ModTime()); err != nil {
				t.Fatal(err)
			}
			workflowCheckStatus(t, f, resume, "review")
			workflowWantFile(t, target, "personal")
			if err := os.Remove(target); err != nil {
				t.Fatal(err)
			}
			workflowCheckStatus(t, f, resume, "review")
			if _, err := os.Stat(target); !os.IsNotExist(err) {
				t.Fatal("deleted output recreated")
			}
			if writes != 1 || reads != 3 || snapshots != 1 {
				t.Fatalf("writes=%d reads=%d snapshots=%d", writes, reads, snapshots)
			}
		})
	}
}

type workflowDeliveryHooks struct {
	ToolHooks
	reads      int
	afterWrite func()
}

func (h *workflowDeliveryHooks) PreToolUse(_ context.Context, name string, _ json.RawMessage) (bool, string) {
	if name == "read_file" {
		h.reads++
	}
	return false, ""
}

func (h *workflowDeliveryHooks) PostToolUse(_ context.Context, name string, _ json.RawMessage, _ string) {
	if name == "write_file" && h.afterWrite != nil {
		h.afterWrite()
	}
}

func TestWorkflowDeliveryVerificationDeniedOrInterrupted(t *testing.T) {
	for _, mode := range []string{"denied", "cancelled", "on_resume", "unregistered", "legacy"} {
		t.Run(mode, func(t *testing.T) {
			ctx, cancel := context.WithCancel(workflowSession())
			defer cancel()
			writes, checks := 0, 0
			deny := mode == "denied"
			f := newWorkflowFixture(t, func(_ context.Context, name string, _ json.RawMessage, ro bool) (bool, string, error) {
				if !ro {
					writes++
					return true, "", nil
				}
				checks++
				if mode == "cancelled" {
					cancel()
				}
				return !deny, "private refusal", nil
			}, nil)
			if mode == "unregistered" {
				f.a.tools.Remove("read_file")
				if _, err := f.execute(ctx, workflowDeliveryPlan); err == nil || writes != 0 {
					t.Fatal("wrote despite missing built-in verifier")
				}
				return
			}
			hooks := &workflowDeliveryHooks{}
			f.a.hooks = hooks
			raw, err := f.execute(ctx, workflowDeliveryPlan)
			if mode == "denied" || mode == "cancelled" {
				if err == nil || !strings.Contains(raw, `"status":"review"`) || mode == "cancelled" && !errors.Is(err, context.Canceled) {
					t.Fatalf("verification failure: %s %v", raw, err)
				}
				_, s := workflowReadDeliveryState(t, f)
				if s.Items["one"].Done || s.Items["one"].Written != 1 || len(s.Digests) > 0 {
					t.Fatal("unverified write marked done or forgotten")
				}
			} else if err != nil {
				t.Fatalf("write failed: %s %v", raw, err)
			}
			if mode == "legacy" {
				path, s := workflowReadDeliveryState(t, f)
				s.Digests = nil
				s.Items["one"] = workflowMark{Done: true, Written: 1}
				s.Checksum = s.checksum()
				data, _ := json.Marshal(s)
				workflowFile(t, path, string(data))
			}
			deny = mode == "on_resume"
			workflowCheckStatus(t, f, workflowResume(workflowDeliveryPlan), "review")
			wantChecks := 1
			if deny {
				wantChecks = 2
			}
			if writes != 1 || checks != wantChecks {
				t.Fatalf("unauthorized replay: %d writes %d checks", writes, checks)
			}
			wantReads := 1
			if mode == "denied" || mode == "cancelled" {
				wantReads = 0
			}
			if hooks.reads != wantReads {
				t.Fatalf("verification reached execution %d times; want %d", hooks.reads, wantReads)
			}
			workflowWantFile(t, filepath.Join(f.root, "out"), "verified")
		})
	}
}

func TestWorkflowDeliveryChangeBeforeVerificationStopsBatch(t *testing.T) {
	const plan = `{"id":"delivery","on_error":"continue","items":[{"id":"a"},{"id":"b"}],"steps":[{"id":"save","tool":"write_file","args":{"path":"out","content":"verified"}}]}`
	f := newWorkflowFixture(t, nil, nil)
	path := filepath.Join(f.root, "out")
	writes := 0
	f.a.hooks = &workflowDeliveryHooks{afterWrite: func() {
		writes++
		info, err := os.Stat(path)
		if err != nil {
			t.Fatal(err)
		}
		workflowFile(t, path, "personal")
		if err := os.Chtimes(path, info.ModTime(), info.ModTime()); err != nil {
			t.Fatal(err)
		}
	}}
	workflowCheckStatus(t, f, plan, "review")
	workflowCheckStatus(t, f, workflowResume(plan), "review")
	if writes != 1 {
		t.Fatalf("overwrote an unverified output: %d writes", writes)
	}
	workflowWantFile(t, path, "personal")
}

func TestWorkflowDeliveryDerivedPathRechecksOnlyDependencies(t *testing.T) {
	const plan = `{"id":"delivery","steps":[
        {"id":"other","tool":"ls","args":{}},
        {"id":"find","tool":"glob","args":{"pattern":"*.txt"},"select":{"as":"first"}},
        {"id":"target","tool":"glob","args":{"pattern":{"$ref":"find"}},"select":{"as":"first"}},
        {"id":"save","tool":"write_file","args":{"path":{"$ref":"target"},"content":"verified"}}
    ]}`
	var calls []string
	f := newWorkflowFixture(t, func(_ context.Context, name string, _ json.RawMessage, _ bool) (bool, string, error) {
		calls = append(calls, name)
		return true, "", nil
	}, nil)
	workflowFile(t, filepath.Join(f.root, "b.txt"), "base")
	workflowCheckStatus(t, f, plan, "done")
	calls = nil
	workflowCheckStatus(t, f, workflowResume(plan), "skipped")
	if strings.Join(calls, ",") != "glob,glob,read_file" {
		t.Fatalf("extraneous reads: %v", calls)
	}
	calls = nil
	workflowFile(t, filepath.Join(f.root, "a.txt"), "personal")
	workflowCheckStatus(t, f, workflowResume(plan), "review")
	if strings.Join(calls, ",") != "glob,glob" {
		t.Fatalf("different target read: %v", calls)
	}
	workflowWantFile(t, filepath.Join(f.root, "a.txt"), "personal")
}

func TestWorkflowDeliveryChangedDuringNextApproval(t *testing.T) {
	const plan = `{"id":"delivery","steps":[
        {"id":"first","tool":"write_file","args":{"path":"out","content":"draft"}},
        {"id":"second","tool":"write_file","args":{"path":"out","content":"final"}}
    ]}`
	var path string
	approvals := 0
	f := newWorkflowFixture(t, func(_ context.Context, _ string, _ json.RawMessage, ro bool) (bool, string, error) {
		if !ro {
			approvals++
			if approvals == 2 {
				return false, "pause", nil
			}
			if approvals == 3 {
				workflowFile(t, path, "manual change")
			}
		}
		return true, "", nil
	}, nil)
	path = filepath.Join(f.root, "out")
	snapshots := 0
	f.a.SetPreEditHook(func(diff.Change) { snapshots++ })
	workflowCheckStatus(t, f, plan, "blocked")
	workflowCheckStatus(t, f, workflowResume(plan), "review")
	workflowCheckStatus(t, f, workflowResume(plan), "review")
	if approvals != 3 || snapshots != 1 {
		t.Fatalf("approvals=%d snapshots=%d", approvals, snapshots)
	}
	workflowWantFile(t, path, "manual change")
}

func TestWorkflowDeliveryWindowsEncodingAndByteIdentity(t *testing.T) {
	f := newWorkflowFixture(t, nil, nil)
	path := filepath.Join(f.root, "out")
	workflowFile(t, path, "\xff\xfeb\x00")
	workflowCheckStatus(t, f, workflowDeliveryPlan, "done")
	workflowWantFile(t, path, "\xff\xfev\x00e\x00r\x00i\x00f\x00i\x00e\x00d\x00")
	workflowCheckStatus(t, f, workflowResume(workflowDeliveryPlan), "skipped")
	workflowFile(t, path, "verified")
	workflowCheckStatus(t, f, workflowResume(workflowDeliveryPlan), "review")
}

func TestWorkflowDeliveryLastWriterAndPartialItem(t *testing.T) {
	const plan = `{"id":"delivery","on_error":"continue","steps":[
        {"id":"create","tool":"write_file","args":{"path":"out","content":"draft"}},
        {"id":"finish","tool":"edit_file","args":{"path":"out","old_string":"draft","new_string":"verified"}},
        {"id":"next","tool":"write_file","args":{"path":"second","content":"second"}}
    ]}`
	calls := 0
	f := newWorkflowFixture(t, func(_ context.Context, _ string, _ json.RawMessage, ro bool) (bool, string, error) {
		if !ro {
			calls++
		}
		return calls != 3 || ro, "block final write once", nil
	}, nil)
	workflowCheckStatus(t, f, plan, "blocked")
	resume := workflowResume(plan)
	path := filepath.Join(f.root, "out")
	workflowWantFile(t, path, "verified")
	workflowFile(t, path, "draft")
	workflowCheckStatus(t, f, resume, "review")
	if _, err := os.Stat(filepath.Join(f.root, "second")); !os.IsNotExist(err) || calls != 3 {
		t.Fatal("continued after an earlier delivery changed")
	}
	workflowFile(t, path, "verified")
	workflowCheckStatus(t, f, resume, "done")
	workflowCheckStatus(t, f, resume, "skipped")
	if calls != 4 {
		t.Fatal("committed writes replayed")
	}
	workflowWantFile(t, filepath.Join(f.root, "second"), "second")
	if err := os.Remove(path); err != nil {
		t.Fatal(err)
	}
	workflowCheckStatus(t, f, resume, "review")
}

func TestWorkflowDeliveryLinkedParentReplacedWhileApproving(t *testing.T) {
	const plan = `{"id":"delivery","steps":[{"id":"save","tool":"write_file","args":{"path":"dir/out","content":"verified"}}]}`
	var f *workflowFixture
	checks := 0
	f = newWorkflowFixture(t, func(_ context.Context, _ string, _ json.RawMessage, ro bool) (bool, string, error) {
		if ro {
			checks++
		}
		if checks == 2 {
			if err := os.Rename(filepath.Join(f.root, "dir"), filepath.Join(f.root, "saved")); err != nil {
				t.Fatal(err)
			}
			if runtime.GOOS == "windows" {
				cmd := exec.Command("cmd.exe", "/d", "/c", "mklink", "/J", "dir", "alternate")
				cmd.Dir = f.root
				if out, err := cmd.CombinedOutput(); err != nil {
					t.Fatalf("junction fixture: %s %v", out, err)
				}
			} else if err := os.Symlink("alternate", filepath.Join(f.root, "dir")); err != nil {
				t.Fatal(err)
			}
		}
		return true, "", nil
	}, nil)
	if err := os.Mkdir(filepath.Join(f.root, "alternate"), 0700); err != nil {
		t.Fatal(err)
	}
	workflowFile(t, filepath.Join(f.root, "alternate", "out"), "verified")
	workflowCheckStatus(t, f, plan, "done")
	workflowCheckStatus(t, f, workflowResume(plan), "review")
	workflowCheckStatus(t, f, workflowResume(plan), "review")
	if checks != 2 {
		t.Fatalf("link entered gate: %d", checks)
	}
}

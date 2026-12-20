package agent

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestWorkflowResumeRejectsChangedWriteInput(t *testing.T) {
	const plan = `{"id":"delivery","steps":[
		{"id":"todo","tool":"read_file","args":{"path":"source"},"select":{"contains":"TODO:"}},
		{"id":"mark","tool":"edit_file","args":{"path":"source","old_string":"TODO:","new_string":"DONE:"}},
		{"id":"save","tool":"write_file","args":{"path":"report","content":{"$ref":"todo"}}}
	]}`
	edits, saves := 0, 0
	gate := func(_ context.Context, name string, _ json.RawMessage, _ bool) (bool, string, error) {
		switch name {
		case "edit_file":
			edits++
		case "write_file":
			saves++
			return saves > 1, "deny once", nil
		}
		return true, "", nil
	}
	f := newWorkflowFixture(t, gate, nil)
	source, report := filepath.Join(f.root, "source"), filepath.Join(f.root, "report")
	workflowFile(t, source, "TODO: synthetic")
	workflowFile(t, report, "keep this report")
	workflowCheckStatus(t, f, plan, "blocked")
	workflowWantFile(t, source, "DONE: synthetic")
	for range 2 {
		restarted := workflowAt(f.root, f.dir, gate, nil)
		out, err := restarted.execute(workflowSession(), workflowResume(plan))
		if err == nil || !strings.Contains(out, `"status":"review"`) || edits != 1 || saves != 1 {
			got, _ := os.ReadFile(report)
			t.Fatalf("resume: %s err=%v edits=%d saves=%d report=%q", out, err, edits, saves, got)
		}
		workflowWantFile(t, report, "keep this report")
	}
}

func TestWorkflowResumeReauthorizesPinnedProjection(t *testing.T) {
	const plan = `{"id":"delivery","steps":[
		{"id":"unused","tool":"read_file","args":{"path":"unrelated"}},
		{"id":"read","tool":"read_file","args":{"path":"source"},"select":{"contains":"sample:"}},
		{"id":"save","tool":"write_file","args":{"path":"draft","content":"placeholder"}},
		{"id":"finish","tool":"multi_edit","args":{"path":"draft","edits":[{"old_string":"placeholder","new_string":{"$ref":"read"}}]}}
	]}`
	for _, mode := range []string{"unchanged", "changed", "denied", "legacy"} {
		t.Run(mode, func(t *testing.T) {
			saves, edits, reads := 0, 0, 0
			gate := func(_ context.Context, name string, args json.RawMessage, _ bool) (bool, string, error) {
				switch name {
				case "write_file":
					saves++
				case "multi_edit":
					edits++
					return edits > 1, "pause", nil
				case "read_file":
					if strings.Contains(string(args), "source") {
						reads++
						return reads == 1 || mode != "denied", "revoked", nil
					}
				}
				return true, "", nil
			}
			f := newWorkflowFixture(t, gate, nil)
			other, src := filepath.Join(f.root, "unrelated"), filepath.Join(f.root, "source")
			workflowFile(t, other, "before")
			workflowFile(t, src, "sample: private-value\nignored")
			workflowCheckStatus(t, f, plan, "blocked")
			path, state := workflowReadDeliveryState(t, f)
			m := state.Items["one"]
			if len(m.Inputs) != 1 || len(m.Inputs[2]) != 64 {
				t.Fatal("expected only a fingerprint of the write dependency")
			}
			raw, _ := json.Marshal(state)
			if strings.Contains(string(raw), "private-value") || strings.Contains(string(raw), f.root) {
				t.Fatal("checkpoint retained input text or workspace path")
			}
			workflowFile(t, other, "after")
			workflowFile(t, src, "sample: private-value\nignored change")
			status := "review"
			switch mode {
			case "unchanged":
				status = "done"
			case "denied":
				status = "blocked"
			case "changed":
				workflowFile(t, src, "sample: changed")
			case "legacy":
				m.Inputs = nil
				state.Items["one"] = m
				state.Checksum = state.checksum()
				raw, _ = json.Marshal(state)
				workflowFile(t, path, string(raw))
			}
			restarted := workflowAt(f.root, f.dir, gate, nil)
			workflowCheckStatus(t, restarted, workflowResume(plan), status)
			if saves != 1 || reads != 2 {
				t.Fatalf("saves=%d source reads=%d", saves, reads)
			}
			draft := filepath.Join(f.root, "draft")
			if status == "done" {
				got, err := os.ReadFile(draft)
				if err != nil || edits != 2 || !strings.Contains(string(got), "sample: private-value") {
					t.Fatalf("unchanged projection: %q edits=%d %v", got, edits, err)
				}
			} else {
				if edits != 1 {
					t.Fatalf("unverified input reached writer: %d", edits)
				}
				workflowWantFile(t, draft, "placeholder")
			}
		})
	}
}

func TestWorkflowBudgetContinuationStillChecksAccessAndDrift(t *testing.T) {
	const plan = `{"id":"delivery","on_error":"continue","items":[{"id":"a"},{"id":"b"}],"steps":[
		{"id":"write","tool":"write_file","args":{"path":{"$ref":"item.id"},"content":"original"}}
	]}`
	for _, mode := range []string{"denied", "sameSizeAndTime", "unchanged"} {
		t.Run(mode, func(t *testing.T) {
			writes, reads := 0, 0
			gate := func(ctx context.Context, name string, _ json.RawMessage, _ bool) (bool, string, error) {
				if name == "read_file" {
					reads++
					probe := ctx.Value(workflowProbeKey{}).(*workflowProbe)
					if reads == 1 {
						// Simulate only the last eight bytes of the first batch.
						probe.run.remainingVerifyBytes = 8
					}
					return reads == 1 || mode != "denied", "revoked", nil
				}
				writes++
				return true, "", nil
			}
			f := newWorkflowFixture(t, gate, nil)
			workflowCheckStatus(t, f, plan, "pending")
			_, state := workflowReadDeliveryState(t, f)
			if len(state.Checked) != 1 || writes != 1 || reads != 1 {
				t.Fatalf("not paused before write: writes=%d reads=%d tokens=%d", writes, reads, len(state.Checked))
			}
			a, b := filepath.Join(f.root, "a"), filepath.Join(f.root, "b")
			if mode == "sameSizeAndTime" {
				fi, err := os.Stat(a)
				if err != nil {
					t.Fatal(err)
				}
				workflowFile(t, a, "personal")
				if err := os.Chtimes(a, fi.ModTime(), fi.ModTime()); err != nil {
					t.Fatal(err)
				}
			}
			restarted := workflowAt(f.root, f.dir, gate, nil)
			if mode == "unchanged" {
				workflowCheckStatus(t, restarted, workflowResume(plan), "done")
				_, state = workflowReadDeliveryState(t, f)
				if len(state.Checked) != 0 || writes != 2 || reads != 3 {
					t.Fatalf("bad continuation: writes=%d reads=%d tokens=%d", writes, reads, len(state.Checked))
				}
				workflowWantFile(t, b, "original")
				return
			}
			workflowCheckStatus(t, restarted, workflowResume(plan), "review")
			if _, err := os.Stat(b); !os.IsNotExist(err) || writes != 1 || reads != 2 {
				t.Fatalf("wrote past unverified delivery: writes=%d reads=%d stat=%v", writes, reads, err)
			}
		})
	}
}

func TestWorkflowVerificationMakesProgressAcrossBatches(t *testing.T) {
	if testing.Short() {
		t.Skip("full 256 MiB delivery boundary")
	}
	const count, size = 66, 4 << 20
	writes, checks := 0, 0
	var run *workflowRun
	gate := func(ctx context.Context, name string, _ json.RawMessage, _ bool) (bool, string, error) {
		switch name {
		case "edit_file":
			writes++
		case "read_file":
			checks++
			run = ctx.Value(workflowProbeKey{}).(*workflowProbe).run
		}
		return true, "", nil
	}
	f := newWorkflowFixture(t, gate, nil)
	seed := "TODO" + strings.Repeat("x", size-4)
	items := make([]map[string]string, count)
	for i := range items {
		id := fmt.Sprintf("p%02d", i+1)
		items[i] = map[string]string{"id": id}
		workflowFile(t, filepath.Join(f.root, id), seed)
	}
	data, err := json.Marshal(items)
	if err != nil {
		t.Fatal(err)
	}
	plan := `{"id":"delivery","items":` + string(data) + `,"steps":[
		{"id":"edit","tool":"edit_file","args":{"path":{"$ref":"item.id"},"old_string":"TODO","new_string":"DONE"}}
	],"return":[]}`
	input := plan
	for batch := 0; batch < 6; batch++ {
		checks = 0
		run = nil
		previous := writes
		restarted := workflowAt(f.root, f.dir, gate, nil)
		out, err := restarted.execute(workflowSession(), input)
		var report workflowReport
		if json.Unmarshal([]byte(out), &report) != nil || len(report.Items) != count {
			t.Fatalf("batch %d: invalid report: %.300s %v", batch, out, err)
		}
		_, state := workflowReadDeliveryState(t, f)
		if len(state.Digests) != writes || run == nil || run.remainingVerifyBytes < 0 ||
			run.remainingVerifyBytes > 256<<20-int64(writes-previous)*size || checks != writes || writes > count {
			t.Fatalf("batch %d: writes=%d digests=%d checks=%d counts=%v: %v", batch, writes, len(state.Digests), checks, report.Counts, err)
		}
		if err == nil {
			if batch == 0 || writes != count || report.Counts["done"]+report.Counts["skipped"] != count {
				t.Fatalf("premature success: batch=%d writes=%d counts=%v", batch, writes, report.Counts)
			}
			for _, item := range items {
				got, err := os.ReadFile(filepath.Join(f.root, item["id"]))
				if err != nil || len(got) != size || string(got[:4]) != "DONE" {
					t.Fatalf("incomplete delivery: %s %v", item["id"], err)
				}
			}
			// An independent restart must hash everything again. The scan
			// itself spans two invocations, with no new write approvals.
			for pass := range 2 {
				checks = 0
				again := workflowAt(f.root, f.dir, gate, nil)
				raw, err := again.execute(workflowSession(), workflowResume(plan))
				var scan workflowReport
				if json.Unmarshal([]byte(raw), &scan) != nil || writes != count {
					t.Fatalf("invalid restore report or repeated edits: writes=%d err=%v", writes, err)
				}
				if pass == 0 {
					if err == nil || !strings.Contains(err.Error(), "resume:true") ||
						scan.Counts["skipped"] != 64 || scan.Counts["pending"] != 2 || run.remainingVerifyBytes != 0 {
						t.Fatalf("first scan: %v remaining=%d err=%v", scan.Counts, run.remainingVerifyBytes, err)
					}
				} else if err != nil || scan.Counts["skipped"] != count || checks != count || run.remainingVerifyBytes != 256<<20-2*size {
					t.Fatalf("second scan: %v checks=%d remaining=%d err=%v", scan.Counts, checks, run.remainingVerifyBytes, err)
				}
			}
			return
		}
		if !strings.Contains(err.Error(), "resume:true") || report.Counts["review"]+report.Counts["uncertain"] != 0 {
			t.Fatalf("unrecoverable batch %d: %v %v", batch, report.Counts, err)
		}
		if writes < count {
			next := items[writes]["id"]
			if m := state.Items[next]; m.Written != 0 || m.Pending != 0 || m.Done {
				t.Fatalf("premature checkpoint for %s: %+v", next, m)
			}
			if got, err := os.ReadFile(filepath.Join(f.root, next)); err != nil || string(got) != seed {
				t.Fatalf("next file %s changed before budget was available: %v", next, err)
			}
		}
		input = workflowResume(plan)
	}
	t.Fatalf("resume did not converge: %d writes", writes)
}

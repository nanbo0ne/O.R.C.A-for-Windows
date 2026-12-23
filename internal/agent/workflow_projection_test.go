package agent

import (
	"context"
	"encoding/json"
	"fmt"
	"path/filepath"
	"strings"
	"testing"

	"github.com/nanbo0ne/O.R.C.A-for-Windows/internal/tool/resultstore"
)

const workflowProjectionPlan = `{"steps":[{"id":"r","tool":"read_file","args":{"path":"in"},"select":%s}]}`

func TestWorkflowProjectionCountsOnlyFileRows(t *testing.T) {
	const plan = `{"steps":[{"id":"r","tool":"read_file","args":{"path":"in","offset":%d},"select":{"as":"count"}}]}`
	for _, tc := range []struct {
		body          string
		offset, count int
	}{
		{"", 0, 0}, {"only row", 1, 0}, {"one\ntwo", 1, 1},
		{"(empty file)\n(offset 1 is past EOF)", 0, 2},
	} {
		f := newWorkflowFixture(t, nil, nil)
		workflowFile(t, filepath.Join(f.root, "in"), tc.body)
		raw, err := f.execute(workflowSession(), fmt.Sprintf(plan, tc.offset))
		if err != nil || !strings.Contains(raw, fmt.Sprintf(`"r":%d`, tc.count)) || !strings.Contains(raw, `"status":"done"`) {
			t.Fatalf("offset=%d body=%q: got %s err=%v", tc.offset, tc.body, raw, err)
		}
	}
}

func TestWorkflowProjectionMiddleMatch(t *testing.T) {
	for _, store := range []bool{false, true} {
		t.Run(fmt.Sprintf("store=%t", store), func(t *testing.T) {
			calls := 0
			gate := func(_ context.Context, name string, _ json.RawMessage, ro bool) (bool, string, error) {
				calls++
				if name != "read_file" || !ro {
					t.Fatalf("unexpected extra tool: %s", name)
				}
				return true, "", nil
			}
			var f *workflowFixture
			if store {
				f = workflowWithStore(t, gate)
			} else {
				f = newWorkflowFixture(t, gate, nil)
			}
			side := strings.Repeat("z", 20<<10)
			workflowFile(t, filepath.Join(f.root, "in"), side+"\nneedle only here\n"+side)
			for _, tc := range []struct{ selectJSON, want string }{
				{`{"contains":"needle","as":"count"}`, `"r":1`},
				{`{"contains":"needle","as":"first"}`, "needle only here"},
				{`{"contains":"needle","limit":1}`, "needle only here"},
				{`{"as":"count"}`, `"r":3`},
				{`{"contains":"truncated","as":"count"}`, `"r":0`},
			} {
				before := calls
				raw, err := f.execute(workflowSession(), fmt.Sprintf(workflowProjectionPlan, tc.selectJSON))
				if err != nil || calls != before+1 || !strings.Contains(raw, tc.want) || !strings.Contains(raw, `"status":"done"`) ||
					strings.Contains(raw, "zzzz") || strings.Contains(raw, "tr_") || strings.Contains(raw, `"truncated":true`) {
					t.Fatalf("select %s: got %.180s, err=%v, calls=%d", tc.selectJSON, raw, err, calls-before)
				}
			}
		})
	}
}

func TestWorkflowProjectionPartialRequiresReview(t *testing.T) {
	const read = `{"steps":[{"id":"r","tool":"read_file","args":{"path":"in","limit":1},"select":{"contains":"needle","as":"count"}}]}`
	const grep = `{"steps":[{"id":"r","tool":"grep","args":{"pattern":"needle","path":"in"},"select":{"as":"first"}}]}`
	for _, tc := range []struct{ name, plan, body, marker string }{
		{"page", read, "private\nneedle", "more lines below"},
		{"page-and-host-preview", read, strings.Repeat("a", 40<<10) + "\nneedle", "more lines below"},
		{"long-line", read, strings.Repeat("b", 1<<20) + "needle\n", "line truncated"},
		{"grep-skipped", grep, "needle" + strings.Repeat("x", 1<<20) + "\nneedle later", "grep incomplete"},
		{"grep-limit", grep, strings.Repeat("needle\n", 201), "truncated at"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			deny := false
			f := workflowWithStore(t, func(_ context.Context, name string, _ json.RawMessage, _ bool) (bool, string, error) {
				return name != resultstore.ToolName || !deny, "reader denied", nil
			})
			workflowFile(t, filepath.Join(f.root, "in"), tc.body)
			raw, err := f.execute(workflowSession(), tc.plan)
			var report workflowReport
			if err == nil || json.Unmarshal([]byte(raw), &report) != nil || len(report.Items) != 1 {
				t.Fatalf("partial projection succeeded: %.200s %v", raw, err)
			}
			row := report.Items[0]
			if row.Status != "review" || row.Step != "r" || !row.Truncated || row.Results != nil ||
				row.Read == nil || row.Read.Ref == "" || row.Read.Offset != 0 || strings.Contains(raw, "private") {
				t.Fatalf("expected review and source only: %.250s", raw)
			}
			deny = true
			if !workflowReadPage(f, row.Read).blocked {
				t.Fatal("source was not gated")
			}
			deny = false
			request := *row.Read
			var page struct {
				Text string `json:"text"`
				Next int    `json:"next_offset"`
				EOF  bool   `json:"eof"`
			}
			for {
				out := workflowReadPage(f, request)
				if out.errMsg != "" || json.Unmarshal([]byte(out.output), &page) != nil || page.Next <= request.Offset {
					t.Fatalf("unreadable source at %d: %s", request.Offset, out.errMsg)
				}
				if page.EOF {
					break
				}
				request.Offset = page.Next
			}
			if !strings.Contains(page.Text, tc.marker) {
				t.Fatalf("retained source missing %q", tc.marker)
			}
			f.a.ResetToolState()
			if workflowReadPage(f, row.Read).errMsg == "" {
				t.Fatal("review source survived session reset")
			}
		})
	}
}

func TestWorkflowProjectionReviewNoDisclosure(t *testing.T) {
	const plan = `{"steps":[{"id":"r","tool":"read_file","args":{"path":"in","limit":1},"select":{"as":"count"}}]}`
	for _, mode := range []string{"no-store", "statuses", "denied"} {
		t.Run(mode, func(t *testing.T) {
			f := newWorkflowFixture(t, nil, nil)
			input, want := plan, "review"
			if mode != "no-store" {
				f.a.runtimeTools = NewRuntimeTools(f.a.tools)
				t.Cleanup(f.a.runtimeTools.Close)
			}
			if mode == "statuses" {
				input = strings.Replace(plan, `"steps"`, `"return":[],"steps"`, 1)
			}
			if mode == "denied" {
				want = "blocked"
				f.a.SetGate(workflowTestGate(func(context.Context, string, json.RawMessage, bool) (bool, string, error) {
					return false, "denied", nil
				}))
			}
			workflowFile(t, filepath.Join(f.root, "in"), strings.Repeat("private", 7000)+"\nmore\n")
			raw, err := f.execute(workflowSession(), input)
			var report workflowReport
			if err == nil || json.Unmarshal([]byte(raw), &report) != nil || report.Counts[want] != 1 ||
				strings.Contains(raw, "private") || strings.Contains(raw, "tr_") || strings.Contains(raw, `"results"`) {
				t.Fatalf("%s: %.200s %v", mode, raw, err)
			}
		})
	}
}

func TestWorkflowProjectionParallelSourcesBounded(t *testing.T) {
	f := workflowWithStore(t, nil)
	body := strings.Repeat(strings.Repeat("x", 900<<10)+"\n", 3)
	for _, id := range []string{"a", "b", "c", "d"} {
		workflowFile(t, filepath.Join(f.root, id), "source-"+id+"\n"+body+"needle\n")
	}
	const plan = `{"parallel":4,"items":[{"id":"a"},{"id":"b"},{"id":"c"},{"id":"d"}],"steps":[
		{"id":"r","tool":"read_file","args":{"path":{"$ref":"item.id"},"limit":4},"select":{"as":"count","contains":"needle"}}
	]}`
	raw, err := f.execute(workflowSession(), plan)
	var report workflowReport
	if err == nil || json.Unmarshal([]byte(raw), &report) != nil || report.Counts["review"] != 4 ||
		report.Omitted != 1 || len(report.Items) != 4 || strings.Contains(raw, "source-") {
		t.Fatalf("bounded review summary: %.350s %v", raw, err)
	}
	for i, row := range report.Items {
		if row.Results != nil || row.Omitted != (i == 3) || (row.Read == nil) != row.Omitted {
			t.Fatalf("unexpected source for %s: %+v", row.ID, row)
		}
		if row.Read != nil {
			page := workflowReadPage(f, row.Read)
			if page.errMsg != "" || !strings.Contains(page.output, "source-"+row.ID) {
				t.Fatalf("stale or cross-item source for %s", row.ID)
			}
		}
	}
}

func TestWorkflowProjectionResumeAfterWrite(t *testing.T) {
	const plan = `{"id":"project","steps":[
		{"id":"w","tool":"write_file","args":{"path":"out","content":"delivered"}},
		{"id":"r","tool":"read_file","args":{"path":"in","limit":1},"select":{"as":"count","contains":"needle"}}
	]}`
	writes := 0
	f := workflowWithStore(t, func(_ context.Context, name string, _ json.RawMessage, _ bool) (bool, string, error) {
		if name == "write_file" {
			writes++
		}
		return true, "", nil
	})
	path := filepath.Join(f.root, "in")
	workflowFile(t, path, "one\nneedle")
	workflowCheckStatus(t, f, plan, "review")
	side := strings.Repeat("x", 20<<10)
	workflowFile(t, path, side+"needle"+side)
	raw, err := f.execute(workflowSession(), workflowResume(plan))
	if err != nil || writes != 1 || !strings.Contains(raw, `"r":1`) || !strings.Contains(raw, `"done":1`) {
		t.Fatalf("resumed projection: writes=%d raw=%.250s err=%v", writes, raw, err)
	}
	workflowWantFile(t, filepath.Join(f.root, "out"), "delivered")
}

func TestWorkflowProjectionMissingOrOversizedSource(t *testing.T) {
	f := workflowWithStore(t, nil)
	step := workflowStep{ID: "r", Tool: "ls", readOnly: true, Select: workflowSelect{As: "count"}}
	for _, text := range []string{"", strings.Repeat("x", workflowProjectionBytes+1)} {
		r := workflowRun{plan: &workflowPlan{Return: []string{step.ID}}}
		r.details.store = f.a.runtimeTools.store()
		rows := []workflowItemResult{{ID: "one", Step: step.ID}}
		out := toolOutcome{output: "head\ntail", truncated: true}
		if value, ok := r.finalProjection(&rows[0], step, out, workflowSource{text: text}); ok || value != nil {
			t.Fatal("computed count without an eligible source")
		}
		raw := r.details.result(f.a, rows)
		var report workflowReport
		if json.Unmarshal([]byte(raw), &report) != nil || report.Counts["review"] != 1 || len(report.Items) != 1 ||
			report.Items[0].Omitted != (text == "") || (report.Items[0].Read == nil) != (text == "") {
			t.Fatalf("incorrect review availability: %.250s", raw)
		}
	}
}

func TestWorkflowProjectionLargeSelectionIsNotAPreview(t *testing.T) {
	f := workflowWithStore(t, nil)
	match := "needle" + strings.Repeat("q", 40<<10) + "end"
	workflowFile(t, filepath.Join(f.root, "in"), "before\n"+match+"\nafter")
	raw, err := f.execute(workflowSession(), fmt.Sprintf(workflowProjectionPlan, `{"contains":"needle","as":"first"}`))
	var summary workflowReport
	if err != nil || json.Unmarshal([]byte(raw), &summary) != nil || summary.Counts["done"] != 1 ||
		len(summary.Reports) != 1 || summary.Omitted != 0 || strings.Contains(raw, "needle") {
		t.Fatalf("expected paged selection: %.250s %v", raw, err)
	}
	request := summary.Reports[0].Read
	var data strings.Builder
	for {
		out := workflowReadPage(f, request)
		var page struct {
			Text string `json:"text"`
			Next int    `json:"next_offset"`
			EOF  bool   `json:"eof"`
		}
		if out.errMsg != "" || json.Unmarshal([]byte(out.output), &page) != nil || page.Next <= request.Offset {
			t.Fatalf("unreadable page at %d: %s", request.Offset, out.errMsg)
		}
		data.WriteString(page.Text)
		if page.EOF {
			break
		}
		request.Offset = page.Next
	}
	if !strings.Contains(data.String(), match) || strings.Contains(data.String(), "before") || strings.Contains(data.String(), "after") {
		t.Fatal("selection omitted the middle or included unselected lines")
	}
}

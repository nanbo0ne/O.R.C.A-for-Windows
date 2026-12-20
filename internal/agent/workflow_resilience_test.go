package agent

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/nanbo0ne/O.R.C.A-for-Windows/internal/diff"
	fileenc "github.com/nanbo0ne/O.R.C.A-for-Windows/internal/fileutil/encoding"
)

func TestWorkflowResumeEarlierWriter(t *testing.T) {
	for _, tc := range []struct {
		name, firstPath, status string
	}{
		{"same target", "./out", "review"},
		{"independent", "another", "done"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			writes := 0
			gate := func(_ context.Context, _ string, _ json.RawMessage, ro bool) (bool, string, error) {
				if !ro {
					writes++
				}
				return true, "", nil
			}
			f := newWorkflowFixture(t, gate, nil)
			plan := fmt.Sprintf(`{"id":"delivery","on_error":"continue","items":[
				{"id":"early","dst":%q,"text":"draft"},{"id":"late","dst":"out","text":"final"}
			],"steps":[
				{"id":"read","tool":"read_file","args":{"path":{"$ref":"item.id"}}},
				{"id":"save","tool":"write_file","args":{"path":{"$ref":"item.dst"},"content":{"$ref":"item.text"}}}
			]}`, tc.firstPath)
			workflowFile(t, filepath.Join(f.root, "late"), "ready")
			workflowCheckStatus(t, f, plan, "failed")
			out := filepath.Join(f.root, "out")
			workflowWantFile(t, out, "final")
			workflowFile(t, filepath.Join(f.root, "early"), "ready")
			for i := range 2 {
				restored := workflowAt(f.root, f.dir, gate, nil)
				raw, err := restored.execute(workflowSession(), workflowResume(plan))
				var report workflowReport
				status := tc.status
				if i == 1 && status == "done" {
					status = "skipped"
				}
				if (err != nil) != (status == "review") || json.Unmarshal([]byte(raw), &report) != nil ||
					len(report.Items) != 2 || report.Items[0].Status != status || report.Items[1].Status != "skipped" {
					t.Fatalf("resume %d: %s %v", i, raw, err)
				}
				workflowWantFile(t, out, "final")
			}
			if tc.status == "review" && writes != 1 || tc.status == "done" && writes != 2 {
				t.Fatalf("unexpected writer approvals: %d", writes)
			}
		})
	}
}

func TestWorkflowLargeEncodedDelivery(t *testing.T) {
	const plan = `{"id":"delivery","steps":[{"id":"edit","tool":"edit_file","args":{"path":"out","old_string":"before","new_string":"after"}}]}`
	for _, tc := range []struct {
		name string
		enc  fileenc.Kind
	}{
		{"utf8-bom", fileenc.UTF8BOM}, {"utf16-le", fileenc.UTF16LE}, {"utf16-be", fileenc.UTF16BE}, {"gb18030", fileenc.GB18030},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := newWorkflowFixture(t, nil, nil)
			f.a.SetPreEditHook(func(diff.Change) {})
			path := filepath.Join(f.root, "out")
			// Split a character at a 64 KiB probe boundary, including a
			// surrogate pair in UTF-16 and a late first non-ASCII byte in GB.
			prefix := strings.Repeat("\u4e2d", (256<<10)+1)
			switch tc.enc {
			case fileenc.UTF16LE, fileenc.UTF16BE:
				prefix = strings.Repeat("x", (32<<10)-2) + "\U00020000" + prefix
			case fileenc.GB18030:
				prefix = strings.Repeat("x", (128<<10)-1) + prefix
			}
			workflowFile(t, path, string(fileenc.Encode(prefix+"before", tc.enc)))
			workflowCheckStatus(t, f, plan, "done")
			_, snapshot := workflowReadDeliveryState(t, f)
			want := bytesHash(fileenc.Encode(prefix+"after", tc.enc))
			if got := snapshot.Digests[workflowTargetKey(path)]; got != want {
				t.Fatal("missing byte-exact delivery fingerprint")
			}
			restored := workflowAt(f.root, f.dir, nil, nil)
			workflowCheckStatus(t, restored, workflowResume(plan), "skipped")
			workflowFile(t, path, prefix+"after")
			workflowCheckStatus(t, restored, workflowResume(plan), "review")
		})
	}
}

func TestWorkflowRejectsAlternateDecodingOfValidUTF8(t *testing.T) {
	root := t.TempDir()
	path := filepath.Join(root, "out")
	body := strings.Repeat("a", (64<<10)-1) + "\u00e9"
	workflowFile(t, path, body)
	before, err := os.Lstat(path)
	if err != nil {
		t.Fatal(err)
	}
	other := fileenc.Decode([]byte(body), fileenc.GB18030)
	if string(other) == body {
		t.Fatal("fixture needs distinct decodings")
	}
	r := &workflowRun{WorkflowTool: &WorkflowTool{root: root}, remainingVerifyBytes: before.Size()}
	p := workflowProbe{run: r, path: path, before: before, expected: bytesHash(other)}
	if _, err := p.hash(t.Context()); err == nil || r.remainingVerifyBytes != 0 {
		t.Fatal("verification accepted the wrong text or skipped the bounded read")
	}
}

func TestWorkflowContinueReadReview(t *testing.T) {
	for _, policy := range []string{"continue", "stop"} {
		t.Run(policy, func(t *testing.T) {
			f := workflowWithStore(t, nil)
			workflowFile(t, filepath.Join(f.root, "large"), strings.Repeat("x", 1<<20)+"needle")
			workflowFile(t, filepath.Join(f.root, "small"), "needle")
			plan := fmt.Sprintf(`{"id":"read","on_error":%q,"items":[{"id":"large"},{"id":"small"}],"steps":[
				{"id":"r","tool":"read_file","args":{"path":{"$ref":"item.id"}},"select":{"contains":"needle","as":"count"}}
			]}`, policy)
			for _, input := range []string{plan, workflowResume(plan)} {
				raw, err := f.execute(workflowSession(), input)
				var report workflowReport
				if err == nil || json.Unmarshal([]byte(raw), &report) != nil || len(report.Items) != 2 {
					t.Fatalf("expected partial batch: %.300s %v", raw, err)
				}
				first, second := report.Items[0], report.Items[1]
				if first.Status != "review" || first.Read == nil || first.Results != nil || !first.Truncated {
					t.Fatalf("expected review, not a partial count: %.300s", raw)
				}
				if policy == "continue" && (second.Status != "done" || second.Results["r"] != float64(1)) ||
					policy == "stop" && second.Status != "pending" {
					t.Fatalf("wrong handling of later item: %s", raw)
				}
				if out := workflowReadPage(f, first.Read); out.errMsg != "" || !strings.Contains(out.output, "1\u2192xxx") {
					t.Fatalf("unreadable source: %.100s", out.output)
				}
			}
		})
	}
}

func TestWorkflowListCursor(t *testing.T) {
	f := newWorkflowFixture(t, nil, nil)
	const plan = `{"items":[{"id":"a","cursor":"previous"}],"steps":[{"id":"r","tool":"ls","args":{"recursive":true,"after":{"$ref":"item.cursor"}}}]}`
	if _, err := f.w.parse([]byte(plan)); err != nil {
		t.Errorf("valid ls cursor: %v", err)
	}
	if _, err := f.w.parse([]byte(strings.Replace(plan, `"previous"`, "12", 1))); err == nil {
		t.Error("numeric ls cursor accepted")
	}
	const trailer = "\n... (truncated at 2000 entries; pass after=\"previous\" to continue)"
	if !workflowPartial("ls", "previous\t5"+trailer) || workflowPartial("ls", "previous\t5"+trailer+"\nother\t2\n") {
		t.Error("ls must recognize only the final pagination trailer")
	}
}

func TestWorkflowListPages(t *testing.T) {
	writes := 0
	f := workflowWithStore(t, func(_ context.Context, _ string, _ json.RawMessage, ro bool) (bool, string, error) {
		if !ro {
			writes++
		}
		return true, "", nil
	})
	// Short names keep the first listing below the agent preview limit.
	// The only reason to reject it is the built-in listing trailer.
	for i := range 2001 {
		workflowFile(t, filepath.Join(f.root, fmt.Sprintf("p%04d", i)), "")
	}
	const count = `{"steps":[{"id":"list","tool":"ls","args":{},"select":{"as":"count"}}]}`
	raw, err := f.execute(workflowSession(), count)
	var report workflowReport
	if err == nil || json.Unmarshal([]byte(raw), &report) != nil || len(report.Items) != 1 ||
		report.Items[0].Status != "review" || report.Items[0].Results != nil || report.Items[0].Read == nil {
		t.Fatalf("counted a partial listing: %.300s %v", raw, err)
	}
	page := workflowReadPage(f, map[string]any{"ref": report.Items[0].Read.Ref, "search": "pass after="})
	var hit struct{ Text string }
	if page.errMsg != "" || json.Unmarshal([]byte(page.output), &hit) != nil ||
		!strings.HasPrefix(hit.Text, `pass after="p1999"`) {
		t.Fatalf("missing listing cursor: %.300s", page.output)
	}
	const next = `{"items":[{"id":"next","cursor":"p1999"}],"steps":[
		{"id":"list","tool":"ls","args":{"after":{"$ref":"item.cursor"}}}
	]}`
	raw, err = f.execute(workflowSession(), next)
	var tail workflowReport
	if err != nil || json.Unmarshal([]byte(raw), &tail) != nil || len(tail.Items) != 1 ||
		tail.Items[0].Results["list"] != "p2000\t0\n" || tail.Items[0].Truncated {
		t.Fatalf("wrong listing continuation: %.300s %v", raw, err)
	}
	const write = `{"id":"save","steps":[{"id":"list","tool":"ls","args":{}},
		{"id":"save","tool":"write_file","args":{"path":"out","content":{"$ref":"list"}}}]}`
	workflowCheckStatus(t, f, write, "failed")
	if writes != 0 {
		t.Fatal("partial listing reached writer approval")
	}
}

func TestWorkflowContinueReviewSourceQuota(t *testing.T) {
	f := workflowWithStore(t, nil)
	workflowFile(t, filepath.Join(f.root, "large"), "marker"+strings.Repeat("x", 40<<10)+"\nmore")
	workflowFile(t, filepath.Join(f.root, "small"), "single")
	var items []map[string]string
	for i := range 70 {
		items = append(items, map[string]string{"id": fmt.Sprintf("row%d", i), "path": "large"})
	}
	items = append(items, map[string]string{"id": "last", "path": "small"})
	data, err := json.Marshal(items)
	if err != nil {
		t.Fatal(err)
	}
	plan := `{"on_error":"continue","parallel":4,"items":` + string(data) + `,"steps":[
		{"id":"r","tool":"read_file","args":{"path":{"$ref":"item.path"},"limit":1},"select":{"as":"count"}}
	]}`
	raw, err := f.execute(workflowSession(), plan)
	var report workflowReport
	if err == nil || json.Unmarshal([]byte(raw), &report) != nil || len(report.Items) != len(items) ||
		report.Counts["done"] != 1 || report.Counts["review"] != 70 || report.Items[70].Results["r"] != float64(1) {
		t.Fatalf("lost later results: %.300s %v", raw, err)
	}
	omitted := 0
	for _, row := range report.Items[:70] {
		if row.Status != "review" || row.Omitted != (row.Read == nil) || row.Results != nil {
			t.Fatalf("unmarked omission: %+v", row)
		}
		if row.Omitted {
			omitted++
			continue
		}
		if page := workflowReadPage(f, row.Read); page.errMsg != "" || !strings.Contains(page.output, "marker") {
			t.Fatalf("expired source advertised for %s: %.100s", row.ID, page.output)
		}
	}
	if omitted == 0 || omitted == 70 || omitted != report.Omitted {
		t.Fatalf("wrong omission count: %d vs %d", omitted, report.Omitted)
	}
}

func TestWorkflowContinueReviewStopsWriters(t *testing.T) {
	writes := 0
	f := newWorkflowFixture(t, func(_ context.Context, _ string, _ json.RawMessage, ro bool) (bool, string, error) {
		if !ro {
			writes++
		}
		return true, "", nil
	}, nil)
	workflowFile(t, filepath.Join(f.root, "input"), "one\ntwo")
	const plan = `{"id":"mixed","on_error":"continue","items":[{"id":"a"},{"id":"b"}],"steps":[
		{"id":"save","tool":"write_file","args":{"path":{"$ref":"item.id"},"content":"data"}},
		{"id":"check","tool":"read_file","args":{"path":"input","limit":1},"select":{"as":"count"}}
	]}`
	workflowCheckStatus(t, f, plan, "review")
	if writes != 1 {
		t.Fatalf("expected only the first writer, got %d", writes)
	}
}

func TestWorkflowReviewReferencesExpireBeforePublish(t *testing.T) {
	f := workflowWithStore(t, nil)
	d := workflowDetails{store: f.a.runtimeTools.store()}
	rows := []workflowItemResult{{ID: "one", Status: "review", Truncated: true, Error: "incomplete", source: "synthetic"}}
	if raw := d.result(f.a, rows); !strings.Contains(raw, "tr_") {
		t.Fatal("missing source")
	}
	d.store.Close()
	if raw := d.result(f.a, rows); strings.Contains(raw, "tr_") || !strings.Contains(raw, `"omitted":1`) {
		t.Fatalf("stale source advertised: %s", raw)
	}
}

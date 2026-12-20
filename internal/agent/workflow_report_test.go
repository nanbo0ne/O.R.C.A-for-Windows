package agent

import (
	"context"
	"encoding/json"
	"fmt"
	"path/filepath"
	"regexp"
	"strings"
	"testing"
	"testing/synctest"
	"time"

	"github.com/nanbo0ne/O.R.C.A-for-Windows/internal/provider"
	"github.com/nanbo0ne/O.R.C.A-for-Windows/internal/tool/resultstore"
)

func workflowWithStore(t *testing.T, gate workflowTestGate) *workflowFixture {
	t.Helper()
	f := newWorkflowFixture(t, gate, nil)
	f.a.runtimeTools = NewRuntimeTools(f.a.tools)
	t.Cleanup(f.a.runtimeTools.Close)
	return f
}

func workflowReadPage(f *workflowFixture, request any) toolOutcome {
	raw, _ := json.Marshal(request)
	return f.a.executeOne(workflowSession(), provider.ToolCall{ID: "collect", Name: resultstore.ToolName, Arguments: string(raw)})
}

func TestWorkflowReportRecoverableThroughGatedReader(t *testing.T) {
	deny := false
	f := workflowWithStore(t, func(_ context.Context, name string, _ json.RawMessage, _ bool) (bool, string, error) {
		return !deny || name != resultstore.ToolName, "reader denied", nil
	})
	text := "detail-only" + strings.Repeat("z", 22000)
	for _, id := range []string{"a", "b"} {
		workflowFile(t, filepath.Join(f.root, id), text+id)
	}
	const plan = `{"items":[{"id":"a"},{"id":"b"}],"steps":[{"id":"source","tool":"read_file","args":{"path":{"$ref":"item.id"}}}]}`
	out := f.a.executeOne(f.a.WithWorkflowContext(workflowSession()), provider.ToolCall{ID: "batch", Name: "workflow", Arguments: plan})
	var summary workflowReport
	if out.errMsg != "" || out.truncated || strings.Contains(out.output, "detail-only") || json.Unmarshal([]byte(out.output), &summary) != nil ||
		len(summary.Reports) != 1 || summary.Counts["done"] != 2 || summary.Omitted != 0 || len(summary.Items) != 2 {
		t.Fatalf("invalid summary: %s", out.output)
	}
	request := summary.Reports[0].Read
	if request.Offset != 0 || request.Ref == "" {
		t.Fatal("report does not start at byte zero")
	}
	deny = true
	if !workflowReadPage(f, request).blocked {
		t.Fatal("reference bypassed reader approval")
	}
	deny = false
	var full strings.Builder
	for {
		page := workflowReadPage(f, request)
		var result struct {
			Text    string `json:"text"`
			Next    int    `json:"next_offset"`
			Partial bool   `json:"partial"`
			EOF     bool   `json:"eof"`
		}
		if page.errMsg != "" || json.Unmarshal([]byte(page.output), &result) != nil || result.Partial || result.Next <= request.Offset {
			t.Fatalf("bad page: %+v", page)
		}
		full.WriteString(result.Text)
		if result.EOF {
			break
		}
		request.Offset = result.Next
	}
	var report workflowReport
	if json.Unmarshal([]byte(full.String()), &report) != nil || len(report.Items) != 2 {
		t.Fatal("incomplete report")
	}
	for _, row := range report.Items {
		if row.Results["source"] != "1\u2192"+text+row.ID+"\n" {
			t.Fatalf("lost detail of %s", row.ID)
		}
	}
	if workflowReadPage(workflowWithStore(t, nil), summary.Reports[0].Read).errMsg == "" {
		t.Fatal("foreign session read report")
	}
	f.a.ResetToolState()
	if workflowReadPage(f, summary.Reports[0].Read).errMsg == "" {
		t.Fatal("old reference survived reset")
	}
	legacy := newWorkflowFixture(t, nil, nil)
	for _, id := range []string{"a", "b"} {
		workflowFile(t, filepath.Join(legacy.root, id), text+id)
	}
	raw, err := legacy.execute(workflowSession(), plan)
	if err != nil || !strings.Contains(raw, `"omitted":1`) || !strings.Contains(raw, "detail-only") || strings.Contains(raw, "read_tool_result") {
		t.Fatal("legacy fallback changed")
	}
}

func TestWorkflowReportBoundedPagesAndReset(t *testing.T) {
	f := workflowWithStore(t, nil)
	d := workflowDetails{store: f.a.runtimeTools.store()}
	rows := make([]workflowItemResult, 128)
	payload := strings.Repeat("x", 24576)
	for i := range rows {
		rows[i] = workflowItemResult{ID: fmt.Sprintf("item_%03d", i), Status: "done", Results: map[string]any{"r1": payload, "r2": payload, "r3": payload}}
		d.collect(rows[:i+1])
		if rows[i].Results != nil {
			t.Fatal("encoded row pinned input")
		}
	}
	raw := d.result(f.a, rows)
	var s workflowReport
	if len(raw) > maxToolOutputBytes || json.Unmarshal([]byte(raw), &s) != nil || len(s.Reports) < 2 || s.Omitted == 0 || s.Omitted == len(rows) || strings.Contains(raw, "xxxx") {
		t.Fatalf("incorrect bounded report: %d bytes", len(raw))
	}
	start, total := 0, 0
	for _, chunk := range s.Reports {
		if chunk.Start != start || chunk.Count < 1 || chunk.Read.Offset != 0 {
			t.Fatalf("page gap: %+v", chunk)
		}
		read := workflowReadPage(f, chunk.Read)
		var page struct {
			Total   int  `json:"total_bytes"`
			Partial bool `json:"partial"`
		}
		if read.errMsg != "" || json.Unmarshal([]byte(read.output), &page) != nil || page.Partial || page.Total <= 0 {
			t.Fatalf("lost or partial chunk: %+v", read)
		}
		total += page.Total
		start += chunk.Count
	}
	if start != 128 || total > 8<<20 {
		t.Fatalf("count=%d total=%d", start, total)
	}
	f.a.ResetToolState()
	if late := d.result(f.a, rows); strings.Contains(late, "tr_") || strings.Contains(late, "xxxx") || !strings.Contains(late, `"omitted":128`) {
		t.Fatal("late report crossed reset")
	}
}

func TestWorkflowReportSmallLastPageAndFailedRetention(t *testing.T) {
	f := workflowWithStore(t, nil)
	d := workflowDetails{store: f.a.runtimeTools.store()}
	rows := make([]workflowItemResult, 33)
	for i := range rows {
		text := strings.Repeat("x", maxToolOutputBytes)
		if i == 32 {
			text = "tail"
		}
		rows[i] = workflowItemResult{ID: fmt.Sprint(i), Status: "done", Results: map[string]any{"r": text}}
	}
	var summary workflowReport
	raw := d.result(f.a, rows)
	if json.Unmarshal([]byte(raw), &summary) != nil || len(summary.Reports) != 2 || summary.Omitted != 0 || strings.Contains(raw, "tail") {
		t.Fatalf("summary: %s", raw)
	}
	last := summary.Reports[1]
	var read struct {
		Text         string
		EOF, Partial bool
	}
	out := workflowReadPage(f, last.Read)
	var detail workflowReport
	if last.Start != 32 || last.Count != 1 || out.errMsg != "" || json.Unmarshal([]byte(out.output), &read) != nil || read.Partial || !read.EOF ||
		json.Unmarshal([]byte(read.Text), &detail) != nil || len(detail.Items) != 1 || detail.Items[0].Results["r"] != "tail" {
		t.Fatalf("incomplete short page: %s", out.output)
	}
	d.store.Close()
	var failed workflowReport
	raw = d.result(f.a, rows)
	if json.Unmarshal([]byte(raw), &failed) != nil || len(failed.Reports) != 0 || failed.Omitted != len(rows) || strings.Contains(raw, "tail") {
		t.Fatalf("advertised unavailable page: %s", raw)
	}
}

func TestWorkflowPreviewAvailable(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		s := resultstore.New()
		defer s.Close()
		foreign := resultstore.New()
		defer foreign.Close()
		body := strings.Repeat("\u754c", 15000)
		preview, _ := s.Truncate(body)
		if !s.PreviewAvailable(preview, (16<<20)-len(body), 63) || s.PreviewAvailable(preview, (16<<20)-len(body)+1, 0) ||
			s.PreviewAvailable(preview, 0, 64) || s.PreviewAvailable(preview, -1, 0) || s.PreviewAvailable(preview, 0, -1) {
			t.Fatal("invalid projected byte or entry capacity")
		}
		copyPreview, _ := foreign.Truncate(body)
		if s.PreviewAvailable(copyPreview, 0, 0) || foreign.PreviewAvailable(preview, 0, 0) || s.PreviewAvailable(body, 0, 0) {
			t.Fatal("foreign or plain data accepted")
		}
		// A live token inside a user-controlled prefix/suffix is not a
		// substitute for the actual preview's own reference.
		token := regexp.MustCompile(`tr_[0-9a-f]{32}`)
		ref := token.FindString(preview)
		fake, _ := s.Truncate(ref + body + ref)
		fake = strings.Replace(fake, token.FindAllString(fake, -1)[1], "not-a-live-token", 1)
		if s.PreviewAvailable(fake, 0, 0) {
			t.Fatal("trusted a reference embedded in file content")
		}
		time.Sleep(30 * time.Minute)
		if !s.PreviewAvailable(preview, 0, 0) {
			t.Fatal("premature expiry")
		}
		time.Sleep(31 * time.Minute)
		if s.PreviewAvailable(preview, 0, 0) {
			t.Fatal("availability check renewed an expired result")
		}
		preview, _ = s.Truncate(body)
		s.Close()
		if s.PreviewAvailable(preview, 0, 0) {
			t.Fatal("closed store advertised a reference")
		}
	})
}

func TestWorkflowReportPageInsertionReservesSlots(t *testing.T) {
	f := workflowWithStore(t, nil)
	d := workflowDetails{store: f.a.runtimeTools.store()}
	rows := make([]workflowItemResult, 64)
	previews := make([]string, len(rows))
	body := strings.Repeat("x", maxToolOutputBytes+1)
	for i := range rows {
		previews[i], _ = d.store.Truncate(body)
		rows[i] = workflowItemResult{ID: fmt.Sprint(i), Status: "done", Truncated: true, Results: map[string]any{"r": previews[i]}, preview: previews[i]}
	}
	if !d.store.PreviewAvailable(previews[0], 0, 0) {
		t.Fatal("oldest preview not present before reporting")
	}
	var summary workflowReport
	raw := d.result(f.a, rows)
	if json.Unmarshal([]byte(raw), &summary) != nil || summary.Omitted != 1 || len(summary.Reports) != 1 || len(summary.Items) != 64 || !summary.Items[0].Omitted {
		t.Fatalf("wrong retention summary: %s", raw)
	}
	page := workflowReadPage(f, summary.Reports[0].Read)
	var first struct{ Text string }
	if page.errMsg != "" || json.Unmarshal([]byte(page.output), &first) != nil || !strings.Contains(first.Text, `"omitted":true`) {
		t.Fatal("page did not identify evicted child")
	}
	for i, p := range previews {
		if d.store.PreviewAvailable(p, 0, 0) != (i > 0) {
			t.Fatalf("survival prediction mismatch on item %d", i)
		}
	}
}

func TestWorkflowReportEvictedChildIsExplicitlyOmitted(t *testing.T) {
	f := workflowWithStore(t, nil)
	line := strings.Repeat("x", 3583) + "\n"
	body := strings.Repeat(line, 1024)
	for _, id := range []string{"a", "b", "c", "d", "e"} {
		workflowFile(t, filepath.Join(f.root, id), "source-"+id+"\n"+body)
	}
	const plan = `{"items":[{"id":"a"},{"id":"b"},{"id":"c"},{"id":"d"},{"id":"e"}],"steps":[{"id":"r","tool":"read_file","args":{"path":{"$ref":"item.id"}}}]}`
	out := f.a.executeOne(workflowSession(), provider.ToolCall{ID: "fifo", Name: "workflow", Arguments: plan})
	var report workflowReport
	if out.errMsg != "" || out.truncated || json.Unmarshal([]byte(out.output), &report) != nil || len(report.Items) != 5 || report.Counts["done"] != 5 {
		t.Fatalf("invalid report: %d bytes, %s", len(out.output), out.errMsg)
	}
	if report.Omitted != 1 || report.Items[0].Results != nil || !strings.Contains(out.output, `"omitted":true`) {
		t.Fatalf("first child reference was not withdrawn: omitted=%d", report.Omitted)
	}
	token := regexp.MustCompile(`tr_[0-9a-f]{32}`)
	for _, row := range report.Items[1:] {
		text, _ := row.Results["r"].(string)
		ref := token.FindString(text)
		page := workflowReadPage(f, workflowReadRef{Ref: ref})
		if ref == "" || page.errMsg != "" || !strings.Contains(page.output, "source-"+row.ID) {
			t.Fatalf("unreadable reference for %s: %s", row.ID, page.errMsg)
		}
	}
	// select.first strips the host notice. The selected text no longer
	// depends on a retained entry, even when the source is evicted.
	first := strings.Replace(plan, `"tool":"read_file"`, `"tool":"read_file","select":{"as":"first"}`, 1)
	raw, err := f.execute(workflowSession(), first)
	if err != nil || strings.Contains(raw, "omitted") || !strings.Contains(raw, "source-a") || !strings.Contains(raw, "source-e") {
		t.Fatalf("independent projections were discarded: %s %v", raw, err)
	}
}

func TestWorkflowReportStoreChangesDuringExecution(t *testing.T) {
	calls := 0
	var f *workflowFixture
	f = workflowWithStore(t, func(context.Context, string, json.RawMessage, bool) (bool, string, error) {
		calls++
		if calls == 3 {
			f.a.ResetToolState()
		}
		return true, "", nil
	})
	workflowFile(t, filepath.Join(f.root, "text"), strings.Repeat("secret", 4000))
	out, err := f.execute(workflowSession(), `{"items":[{"id":"a"},{"id":"b"},{"id":"c"},{"id":"d"}],"steps":[{"id":"r","tool":"read_file","args":{"path":"text"}}]}`)
	if err == nil || calls != 3 || !json.Valid([]byte(out)) || strings.Contains(out, "tr_") || strings.Contains(out, "secret") {
		t.Fatalf("workflow crossed reset: %q %v calls=%d", out, err, calls)
	}
}

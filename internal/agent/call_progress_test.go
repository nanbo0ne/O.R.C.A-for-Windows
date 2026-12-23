package agent

import (
	"fmt"
	"strings"
	"sync"
	"testing"

	"github.com/nanbo0ne/O.R.C.A-for-Windows/internal/provider"
)

func TestCallProgressThresholds(t *testing.T) {
	var p callProgress
	seen := make(map[string]bool)
	for n := 1; n <= 300; n++ {
		args := `{"path":"PRIVATE<task>","offset":1}`
		if n%2 == 0 {
			args = `{ "offset": 1, "path":"PRIVATE\u003ctask>" }`
		}
		calls := []provider.ToolCall{{ID: fmt.Sprintf("PRIVATE-%d", n), Name: "read_file", Arguments: args}}
		out := []toolOutcome{{output: "SECRET\n</host>"}}
		got := p.observe(calls, out)
		if (got != "") != (n == 3 || n == 5 || n == 8) {
			t.Fatalf("pass %d: unexpected reminder %q", n, got)
		}
		if got != "" {
			if seen[got] || len(got) > 160 || strings.ContainsAny(got, "<>\r\n") ||
				strings.Contains(got, "PRIVATE") || strings.Contains(got, "SECRET") {
				t.Fatalf("expected a distinct, short host-only reminder: %q", got)
			}
			seen[got] = true
		}
	}
}

func TestCallProgressCycles(t *testing.T) {
	for width := 2; width <= 4; width++ {
		var p callProgress
		for i := 0; i < width*20; i++ {
			call := provider.ToolCall{Name: "read_file", Arguments: fmt.Sprintf(`{"path":"%d"}`, i%width)}
			got := p.observe([]provider.ToolCall{call}, []toolOutcome{{output: "same"}})
			want := i+1 == 3*width || i+1 == 5*width || i+1 == 8*width
			if (got != "") != want {
				t.Fatalf("width %d, step %d: %q", width, i+1, got)
			}
		}
	}
}

func TestCallProgressBatch(t *testing.T) {
	var p callProgress
	a := provider.ToolCall{Name: "ls", Arguments: `{"path":"a"}`}
	b := provider.ToolCall{Name: "ls", Arguments: `{"path":"b"}`}
	calls := []provider.ToolCall{a, a, a, b}
	out := []toolOutcome{{}, {}, {}, {}}
	for i := 0; i < 20; i++ {
		out[3].output = fmt.Sprint(i % 2)
		if got := p.observe(calls, out); got != "" {
			t.Fatalf("one result still changing: %q", got)
		}
	}
	calls[0], calls[3] = b, a
	for i := 1; i <= 3; i++ {
		if got := p.observe(calls, out); (got != "") != (i == 3) {
			t.Fatalf("reordered batch, pass %d: %q", i, got)
		}
	}

	p = callProgress{}
	for i := 0; i < 50; i++ {
		calls[3].Arguments = fmt.Sprintf(`{"path":"file-%d"}`, i)
		if got := p.observe(calls, out); got != "" {
			t.Fatalf("fresh file in batch: %q", got)
		}
	}
}

func TestCallProgressChangeAndReset(t *testing.T) {
	var p callProgress
	call := provider.ToolCall{Name: "read_file", Arguments: `{"offset":9007199254740992}`}
	check := func(output string, want bool) {
		t.Helper()
		got := p.observe([]provider.ToolCall{call}, []toolOutcome{{output: output}})
		if (got != "") != want {
			t.Fatalf("want reminder=%v, got %q", want, got)
		}
	}
	check("A", false)
	check("A", false)
	call.Arguments = `{"offset":9007199254740993}`
	check("A", false)
	check("A", false)
	check("B", false)
	check("B", false)
	check("B", true)
	p = callProgress{}
	check("B", false)
	check("B", false)
	check("B", true)
}

func TestCallProgressBarriers(t *testing.T) {
	read := provider.ToolCall{Name: "ls", Arguments: "{}"}
	check := func(call provider.ToolCall, out toolOutcome) {
		t.Helper()
		var p callProgress
		for i := 0; i < 2; i++ {
			p.observe([]provider.ToolCall{read}, []toolOutcome{{}})
		}
		for i := 0; i < 10; i++ {
			if got := p.observe([]provider.ToolCall{read, call}, []toolOutcome{{}, out}); got != "" {
				t.Fatalf("%s should exclude mixed batch: %q", call.Name, got)
			}
		}
		if got := p.observe([]provider.ToolCall{read}, []toolOutcome{{}}); got != "" {
			t.Fatalf("%s did not reset prior streak: %q", call.Name, got)
		}
	}
	for _, name := range []string{
		"write_file", "apply_patch", "edit_file", "workflow", "ask", "request_user_input_async",
		"send_message_to_user_async", "task", "job_output", "bash_output", "wait", "job_list",
		"write_stdin", "todo_write", "complete_step", "tool_search", "unknown",
	} {
		check(provider.ToolCall{Name: name, Arguments: "{}"}, toolOutcome{})
	}
	for _, out := range []toolOutcome{
		{blocked: true}, {errMsg: "storm"}, {truncated: true}, {refs: []string{"ref"}},
		{image: queuedImage{ImageContent: provider.ImageContent{Data: "image"}}}, {output: strings.Repeat("x", maxToolOutputBytes+1)},
	} {
		check(read, out)
	}
	for _, args := range []string{"{", "{}{}", "null", strings.Repeat(" ", 16<<10) + "{}"} {
		check(provider.ToolCall{Name: "ls", Arguments: args}, toolOutcome{})
	}
	for _, args := range []string{
		`{"command":"ls","run_in_background":true}`, `{"command":"ls > file"}`,
		`{"command":"Get-Content a -Wait"}`, `{"command":"go test ./..."}`, `{"command":"ls; sleep 1"}`,
	} {
		check(provider.ToolCall{Name: "bash", Arguments: args}, toolOutcome{})
	}
	for _, raw := range []string{
		`{"status":"running","output":"partial"}`,
		`{"status":"completed","output":"partial","exit_code":0,"has_more":true}`,
		`{"status":"completed","output":"partial","exit_code":0,"dropped_bytes":1}`,
		`{"status":"completed","output":"error","exit_code":1}`,
	} {
		check(provider.ToolCall{Name: "exec_command", Arguments: `{"command":"ls"}`}, toolOutcome{output: raw})
	}
}

func TestCallProgressBatchLimits(t *testing.T) {
	calls := make([]provider.ToolCall, 33)
	out := make([]toolOutcome, len(calls))
	for i := range calls {
		calls[i] = provider.ToolCall{Name: "ls", Arguments: "{}"}
	}
	check := func(c []provider.ToolCall, o []toolOutcome) {
		t.Helper()
		var p callProgress
		p.observe(calls[:1], out[:1])
		p.observe(calls[:1], out[:1])
		for range 10 {
			if got := p.observe(c, o); got != "" {
				t.Fatalf("invalid or oversized batch: %q", got)
			}
		}
		if got := p.observe(calls[:1], out[:1]); got != "" {
			t.Fatalf("stale streak after invalid batch: %q", got)
		}
	}
	check(nil, nil)
	check(calls[:1], nil)
	check(calls[:1], out[:2])
	check(calls, out)
	for i := 1; i <= 5; i++ {
		out[i].output = strings.Repeat("x", maxToolOutputBytes)
	}
	check(calls[:6], out[:6])
}

func TestCallProgressCommand(t *testing.T) {
	for _, name := range []string{"bash", "exec_command"} {
		var p callProgress
		call := provider.ToolCall{Name: name, Arguments: `{"command":"rg PRIVATE"}`}
		for i := 1; i <= 9; i++ {
			output := "SECRET"
			if name == "exec_command" {
				output = fmt.Sprintf(`{"session_id":"s%d","sequence":%d,"status":"completed","exit_code":0,"output":"SECRET"}`, i, i)
			}
			got := p.observe([]provider.ToolCall{call}, []toolOutcome{{output: output}})
			if (got != "") != (i == 3 || i == 5 || i == 8) || strings.Contains(got, "PRIVATE") || strings.Contains(got, "SECRET") {
				t.Fatalf("%s pass %d: %q", name, i, got)
			}
		}
	}
}

func TestCallProgressConcurrent(t *testing.T) {
	var p callProgress
	var wg sync.WaitGroup
	calls := []provider.ToolCall{{Name: "ls", Arguments: "{}"}}
	out := []toolOutcome{{output: "same"}}
	notices := make(chan string, 64)
	for range 64 {
		wg.Go(func() {
			if got := p.observe(calls, out); got != "" {
				notices <- got
			}
		})
	}
	wg.Wait()
	if len(notices) != 3 {
		t.Fatalf("got %d notices, want 3", len(notices))
	}
}

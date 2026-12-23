package agent

import (
	"encoding/json"
	"fmt"
	"strings"
	"testing"

	"github.com/nanbo0ne/O.R.C.A-for-Windows/internal/agent/testutil"
	"github.com/nanbo0ne/O.R.C.A-for-Windows/internal/event"
	"github.com/nanbo0ne/O.R.C.A-for-Windows/internal/provider"
	"github.com/nanbo0ne/O.R.C.A-for-Windows/internal/tool"
)

func seriesCall(i int) provider.ToolCall {
	b, _ := json.Marshal(map[string]string{"command": fmt.Sprintf("cd work && python scan.py '练习页 %03d.jpg'", i), "description": fmt.Sprintf("item %d", i)})
	return provider.ToolCall{ID: fmt.Sprint(i), Name: "bash", Arguments: string(b)}
}

func TestSerialFilesNudgeOffHistory(t *testing.T) {
	reg := tool.NewRegistry()
	mock := &recoveryRead{fakeTool: fakeTool{name: "bash", readOnly: true}}
	reg.Add(mock)
	var turns []testutil.Turn
	for i := range 18 {
		turns = append(turns, testutil.Turn{ToolCalls: []provider.ToolCall{seriesCall(i)}})
	}
	m := testutil.NewMock("fixture", append(turns, testutil.Turn{Text: "Done."})...)
	a := New(m, reg, NewSession("fixture"), Options{MaxSteps: 20}, event.Discard)
	mock.steer = func() { a.Steer("use a second set of files") }
	if err := a.Run(t.Context(), "inspect the numbered files"); err != nil {
		t.Fatal(err)
	}
	if mock.reads != 18 || len(m.Requests()) != 19 {
		t.Fatalf("skipped or repeated work: %d", mock.reads)
	}
	for i, req := range m.Requests() {
		last := req.Messages[len(req.Messages)-1]
		if strings.Contains(last.Content, suggestBatch) != (i == 4 || i == 14) || len(req.Tools) == 0 {
			t.Fatalf("unexpected scheduling or missing advice at request %d", i)
		}
	}
	for _, msg := range a.Session().Snapshot() {
		if strings.Contains(msg.Content, suggestBatch) {
			t.Fatal("hint persisted as user text")
		}
	}
}

func TestSerialFilesScope(t *testing.T) {
	for _, barrier := range []string{"job_output", "different directory", "blocked", "failure", "read", "multi", "no filename", "duplicate"} {
		t.Run(barrier, func(t *testing.T) {
			var s serialFiles
			for i := range 4 {
				call := seriesCall(i)
				call.Name = "exec_command"
				out := toolOutcome{}
				calls := []provider.ToolCall{call}
				if i == 2 {
					switch barrier {
					case "job_output":
						s.observe([]provider.ToolCall{{Name: "job_output"}}, []toolOutcome{{}})
					case "different directory":
						calls[0].Arguments = strings.Replace(call.Arguments, "{", `{"workdir":"elsewhere",`, 1)
					case "blocked":
						out.blocked = true
					case "failure":
						out.errMsg = "failed"
					case "read":
						calls[0].Name = "read_file"
					case "multi":
						calls = append(calls, call)
					case "no filename":
						calls[0].Arguments = `{"command":"Start-Sleep 5"}`
					case "duplicate":
						calls[0].Arguments = seriesCall(1).Arguments
					}
				}
				if got := s.observe(calls, []toolOutcome{out}); (got != "") != (barrier == "job_output" && i == 3) {
					t.Fatal("unexpected suggestion")
				}
			}
		})
	}
}

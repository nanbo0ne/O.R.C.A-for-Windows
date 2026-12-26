package agent

import (
	"errors"
	"fmt"
	"strings"
	"testing"

	"github.com/nanbo0ne/O.R.C.A-for-Windows/internal/agent/testutil"
	"github.com/nanbo0ne/O.R.C.A-for-Windows/internal/event"
	"github.com/nanbo0ne/O.R.C.A-for-Windows/internal/jobs"
	"github.com/nanbo0ne/O.R.C.A-for-Windows/internal/provider"
	"github.com/nanbo0ne/O.R.C.A-for-Windows/internal/tool"
)

func TestDispatchForegroundReservationScope(t *testing.T) {
	for _, name := range []string{"exec_command", "bash"} {
		t.Run(name, func(t *testing.T) {
			var ran int32
			reg := tool.NewRegistry()
			reg.Add(dispatchCommand{fakeTool{name: name, calls: &ran}})
			gate := &stubGate{deny: map[string]bool{name: true}}
			a := New(nil, reg, NewSession(""), Options{Gate: gate}, event.Discard)
			read := provider.ToolCall{Name: name, Arguments: `{"command":"Get-Content x"}`}
			detach := provider.ToolCall{Name: name, Arguments: `{"command":"Get-Content x","run_in_background":true}`}
			batch := dispatchBatch{}
			if o := a.executeOneWithDiff(t.Context(), read, batch); o.deniedBy == nil || ran != 0 {
				t.Fatal("expected a real denial without execution")
			}
			delete(gate.deny, name)
			if o := a.executeOneWithDiff(t.Context(), detach, batch); o.errMsg != "" || ran != 1 || len(gate.checked) != 2 {
				t.Fatal("a denied foreground attempt reserved the command or bypassed the new check")
			}
			_, out := a.executeBatchOutcomes(t.Context(), []provider.ToolCall{read, read, detach})
			if out[0].errMsg != "" || out[1].errMsg != "" || !out[2].blocked || ran != 3 || len(gate.checked) != 4 {
				t.Fatalf("foreground reads or duplicate detach: ran=%d checks=%d", ran, len(gate.checked))
			}
			_, retry := a.executeBatchOutcomes(t.Context(), []provider.ToolCall{detach})
			if retry[0].errMsg != "" || ran != 4 || len(gate.checked) != 5 {
				t.Fatal("reservation escaped the batch or skipped reauthorization")
			}
		})
	}
}

func TestDispatchTimeoutStreakResetsOnCorrectionAndNewTurn(t *testing.T) {
	reg := tool.NewRegistry()
	reg.Add(&reviewCommand{})
	m := jobs.NewManager(nil)
	defer m.Close()
	gate := &stubGate{}
	p := testutil.NewMock("synthetic")
	a := New(p, reg, NewSession(""), Options{Jobs: m, Gate: gate}, event.Discard)
	ctx := WithBackgroundTurns(t.Context(), a)
	queue := func(dir string, n int) {
		for i := range n {
			p.Append(testutil.Turn{ToolCalls: []provider.ToolCall{{
				ID: fmt.Sprint(i), Name: "exec_command",
				Arguments: fmt.Sprintf(`{"command":"fixture","workdir":%q,"run_in_background":true,"description":"attempt %d"}`, dir, i),
			}}})
		}
	}
	run := func(input string, total int, wrap bool) {
		t.Helper()
		p.Append(testutil.Turn{Text: "Timed out."})
		err := a.Run(ctx, input)
		var w *BackgroundWait
		for errors.As(err, &w) {
			err = a.ResumeBackground(ctx, w)
		}
		if err != nil || len(m.Details()) != total || len(gate.checked) != total {
			t.Fatalf("jobs=%d checks=%d want=%d err=%v", len(m.Details()), len(gate.checked), total, err)
		}
		last := p.LastRequest()
		if (len(last.Tools) == 0) != wrap || strings.Contains(last.Messages[len(last.Messages)-1].Content, stalledRequest) != wrap {
			t.Fatalf("wrong wrap-up state after %d jobs", total)
		}
	}
	queue("one", 7)
	queue("two", 8)
	run("check", 15, true)
	queue("two", 1)
	run("please run it again", 16, false)
}

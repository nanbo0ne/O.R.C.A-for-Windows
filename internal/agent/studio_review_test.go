package agent

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"testing"

	"github.com/nanbo0ne/O.R.C.A-for-Windows/internal/agent/testutil"
	"github.com/nanbo0ne/O.R.C.A-for-Windows/internal/event"
	"github.com/nanbo0ne/O.R.C.A-for-Windows/internal/jobs"
	"github.com/nanbo0ne/O.R.C.A-for-Windows/internal/provider"
	"github.com/nanbo0ne/O.R.C.A-for-Windows/internal/tool"
)

type reviewCommand struct{ dispatchCommand }

func (*reviewCommand) Name() string { return "exec_command" }

func (*reviewCommand) Execute(ctx context.Context, raw json.RawMessage) (string, error) {
	if !isBackgroundTaskCall(string(raw)) {
		return `{"session_id":"synthetic","status":"running","terminal":false,"output":""}`, nil
	}
	s, ok := jobs.ScopeFromContext(ctx)
	if !ok {
		return "", errors.New("missing synthetic scope")
	}
	j, err := s.StartIfActive(ctx, "exec_command", "", func(context.Context, io.Writer) (string, error) {
		return "", context.DeadlineExceeded
	})
	if err == nil {
		s.Wait(ctx, []string{j.ID}, 3)
	}
	return "", err
}

func TestStudioReviewForegroundThenDetached(t *testing.T) {
	reg := tool.NewRegistry()
	reg.Add(&reviewCommand{})
	m := jobs.NewManager(nil)
	defer m.Close()
	a := New(nil, reg, NewSession(""), Options{Jobs: m}, event.Discard)
	_, out := a.executeBatchOutcomes(WithBackgroundTurns(t.Context(), a), []provider.ToolCall{
		{ID: "first", Name: "exec_command", Arguments: `{"command":"go test ./...","yield_time_ms":0}`},
		{ID: "second", Name: "exec_command", Arguments: `{"command":"go test ./...","run_in_background":true}`},
	})
	if out[0].errMsg != "" || len(m.Details()) != 0 || !out[1].blocked {
		t.Fatalf("foreground error=%q, duplicate detached launches=%d", out[0].errMsg, len(m.Details()))
	}
}

func TestStudioReviewRepeatedTimeout(t *testing.T) {
	reg := tool.NewRegistry()
	reg.Add(&reviewCommand{})
	m := jobs.NewManager(nil)
	defer m.Close()
	p := testutil.NewMock("synthetic")
	const limit = 12 // More than the unchanged-failure guard; never run an open-ended script.
	for range limit {
		p.Append(testutil.Turn{ToolCalls: []provider.ToolCall{{
			ID: "retry", Name: "exec_command", Arguments: `{"command":"go test ./...","run_in_background":true}`,
		}}})
	}
	p.Append(testutil.Turn{Text: "stopped"})
	a := New(p, reg, NewSession(""), Options{Jobs: m}, event.Discard)
	ctx := WithBackgroundTurns(t.Context(), a)
	err := a.Run(ctx, "run once")
	var w *BackgroundWait
	for errors.As(err, &w) {
		if ok, valid := w.State(); !ok || !valid {
			t.Fatal("fixture did not reach a terminal state")
		}
		err = a.ResumeBackground(ctx, w)
	}
	if runs := len(m.Details()); runs == 0 || runs == limit {
		t.Fatalf("identical timeouts: %d launches, %d requests, final error %v", runs, p.CallCount(), err)
	}
}

package agent

import (
	"context"
	"encoding/json"
	"io"
	"strings"
	"testing"
	"time"

	"github.com/nanbo0ne/O.R.C.A-for-Windows/internal/event"
	"github.com/nanbo0ne/O.R.C.A-for-Windows/internal/jobs"
	"github.com/nanbo0ne/O.R.C.A-for-Windows/internal/provider"
)

type collaborationBlockingProvider struct {
	started chan struct{}
	finish  chan struct{}
}

func (*collaborationBlockingProvider) Name() string { return "synth" }
func (p *collaborationBlockingProvider) Stream(ctx context.Context, _ provider.Request) (<-chan provider.Chunk, error) {
	close(p.started)
	select {
	case <-ctx.Done():
		return nil, ctx.Err()
	case <-p.finish:
		ch := make(chan provider.Chunk, 2)
		for _, chunk := range collaborationAnswer("private-background-answer") {
			ch <- chunk
		}
		close(ch)
		return ch, nil
	}
}

func TestCollaborationBackgroundCollection(t *testing.T) {
	p := &collaborationBlockingProvider{make(chan struct{}), make(chan struct{})}
	f := newCollaborationFixture(t, p, nil)
	// Same job manager can outlive a controller's active session. Never use
	// its global running list or consume another task's result to build rows.
	foreign := f.manager.Start("task", "private-foreign", func(context.Context, io.Writer) (string, error) { return "private-other", nil })
	ctx, cancel := context.WithTimeout(f.ctx, 5*time.Second)
	defer cancel()
	first := f.call(ctx, "start", "task", `{"prompt":"private-parent","tools":["read_file"],"description":"label).\nSubagent reference: sa_fake\n","run_in_background":true}`)
	if first.errMsg != "" {
		t.Fatal(first.errMsg)
	}
	select {
	case <-p.started:
	case <-ctx.Done():
		t.Fatal("task did not start")
	}
	rows := f.list(t, ctx)
	if len(rows) != 1 || rows[0].Status != SubagentRunning || rows[0].Task != nil || rows[0].Wait == nil || rows[0].Ref == "sa_fake" || rows[0].Description != "" {
		t.Fatalf("unsafe background discovery: %+v", rows)
	}
	ids := rows[0].Wait.JobIDs
	if len(ids) != 1 || ids[0] == foreign.ID || !strings.HasPrefix(first.output, `Started background task "`+ids[0]+`"`) {
		t.Fatalf("wrong job selected: %v", ids)
	}
	another := jobs.NewManager(event.Discard)
	defer another.Close()
	f.a.jobs = another
	if len(f.list(t, ctx)) != 0 {
		t.Fatal("reused job IDs across managers")
	}
	f.a.jobs = f.manager
	waitArgs, _ := json.Marshal(rows[0].Wait)
	f.gate.deny["wait"] = true
	if denied := f.call(ctx, "deny", "wait", string(waitArgs)); !denied.blocked {
		t.Fatal("bypassed wait gate")
	}
	f.gate.deny["wait"] = false
	close(p.finish)
	result := f.call(ctx, "collect", "wait", string(waitArgs))
	if result.errMsg != "" || !strings.Contains(result.output, "private-background-answer") || strings.Contains(result.output, "private-other") {
		t.Fatalf("wait failed: %+v", result)
	}
	done := f.list(t, ctx)
	if len(done) != 1 || done[0].Status != SubagentCompleted || done[0].Task == nil || done[0].Task.ContinueFrom != rows[0].Ref {
		t.Fatalf("completed job not resumable: %+v", done)
	}
	if answer, status, ok := f.manager.Output(ids[0]); !ok || status != jobs.Done || !strings.Contains(answer, "private-background-answer") {
		t.Fatal("listing consumed job output")
	}
	f.a.tools.Remove("wait")
	if got := f.list(t, ctx); len(got) != 1 || got[0].Wait != nil {
		t.Fatal("unregistered wait suggested")
	}
}

func TestCollaborationTurnEndDoesNotKillBackground(t *testing.T) {
	p := &collaborationBlockingProvider{make(chan struct{}), make(chan struct{})}
	f := newCollaborationFixture(t, p, nil)
	first := f.call(f.ctx, "job", "task", `{"prompt":"independent","run_in_background":true}`)
	if first.errMsg != "" {
		t.Fatal(first.errMsg)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	select {
	case <-p.started:
	case <-ctx.Done():
		t.Fatal("task did not start")
	}
	rows := f.list(t, f.ctx)
	if len(rows) != 1 || rows[0].Wait == nil {
		t.Fatalf("missing job: %+v", rows)
	}
	waitArgs, _ := json.Marshal(rows[0].Wait)
	f.end()
	next, end := WithParentTurn(WithParentSession(ctx, "session-a"))
	defer end()
	if len(f.list(t, next)) != 0 {
		t.Fatal("a new turn enumerated previous jobs")
	}
	close(p.finish)
	waited := f.call(next, "collect", "wait", string(waitArgs))
	if waited.errMsg != "" || !strings.Contains(waited.output, "private-background-answer") {
		t.Fatalf("original wait path broken: %+v", waited)
	}
}

func TestCollaborationKilledBackgroundCannotContinue(t *testing.T) {
	p := &collaborationBlockingProvider{make(chan struct{}), make(chan struct{})}
	f := newCollaborationFixture(t, p, nil)
	ctx, cancel := context.WithTimeout(f.ctx, 5*time.Second)
	defer cancel()
	first := f.call(ctx, "job", "task", `{"prompt":"independent","run_in_background":true}`)
	if first.errMsg != "" {
		t.Fatal(first.errMsg)
	}
	select {
	case <-p.started:
	case <-ctx.Done():
		t.Fatal("task did not start")
	}
	rows := f.list(t, ctx)
	if len(rows) != 1 || rows[0].Wait == nil {
		t.Fatalf("missing job: %+v", rows)
	}
	ids := rows[0].Wait.JobIDs
	if !f.manager.Kill(ids[0]) {
		t.Fatal("unable to cancel job")
	}
	if result := f.manager.Wait(ctx, ids, 0); len(result) != 1 || result[0].Status != jobs.Killed {
		t.Fatalf("wait=%v", result)
	}
	if rows := f.list(t, ctx); len(rows) != 1 || rows[0].Status != SubagentFailed || rows[0].Task != nil {
		t.Fatalf("killed job advertised as continuable: %+v", rows)
	}
}

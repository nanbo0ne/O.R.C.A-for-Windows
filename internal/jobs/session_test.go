package jobs

import (
	"context"
	"errors"
	"io"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/nanbo0ne/O.R.C.A-for-Windows/internal/event"
)

func awaitJobSignal(t *testing.T, ch <-chan struct{}) {
	t.Helper()
	select {
	case <-ch:
	case <-time.After(5 * time.Second):
		t.Fatal("background job synchronization timed out")
	}
}

func TestResetRetiresJobsAndRejectsStaleCalls(t *testing.T) {
	notices := make(chan event.Event, 16)
	m := NewManager(event.FuncSink(func(e event.Event) { notices <- e }))
	defer m.Close()
	oldCtx := WithManager(context.Background(), m)
	old, ok := ScopeFromContext(oldCtx)
	if !ok {
		t.Fatal("missing original scope")
	}
	finished := m.Start("task", "old-label", func(context.Context, io.Writer) (string, error) {
		return "old-answer", nil
	})
	awaitJobSignal(t, finished.done)
	cancelled, release := make(chan struct{}), make(chan struct{})
	unblock := sync.OnceFunc(func() { close(release) })
	defer unblock()
	slow, err := old.Start("bash", "old-command", func(ctx context.Context, out io.Writer) (string, error) {
		<-ctx.Done()
		close(cancelled)
		<-release
		io.WriteString(out, "late-old-output")
		return "", ctx.Err()
	})
	if err != nil {
		t.Fatal(err)
	}
	m.Reset()
	awaitJobSignal(t, cancelled)
	if _, ok := FromContext(oldCtx); ok {
		t.Fatal("retired call still resolves a manager")
	}
	if _, ok := ScopeFromContext(oldCtx); ok {
		t.Fatal("retired call still resolves a scope")
	}
	if got := m.Running(); len(got) != 0 {
		t.Fatalf("old running list: %+v", got)
	}
	if got := m.DrainCompletedNote(); got != "" {
		t.Fatalf("old completion note: %q", got)
	}
	for _, id := range []string{finished.ID, slow.ID} {
		if _, _, ok := m.Output(id); ok || m.Kill(id) || len(m.Wait(context.Background(), []string{id}, 1)) != 0 {
			t.Fatalf("new session still sees %q", id)
		}
	}
	if got := m.Wait(context.Background(), nil, 1); len(got) != 0 {
		t.Fatalf("implicit wait crossed the session boundary: %+v", got)
	}
	if len(notices) != 3 { // task start + finish, bash start
		t.Fatalf("unexpected notice count before late exit: %d", len(notices))
	}
	fresh := m.Start("task", "new-task", func(ctx context.Context, _ io.Writer) (string, error) {
		<-ctx.Done()
		return "", ctx.Err()
	})
	if fresh.ID == finished.ID || m.Kill(finished.ID) {
		t.Fatal("old id was reused")
	}
	if _, _, ok := old.Output(fresh.ID); ok || old.Kill(fresh.ID) ||
		len(old.Wait(context.Background(), nil, 1)) != 0 || len(m.Wait(oldCtx, nil, 1)) != 0 {
		t.Fatal("cached scope or context gained access to a new job")
	}
	if j, err := old.Start("task", "stale", func(context.Context, io.Writer) (string, error) {
		t.Error("admitted a stale job")
		return "", nil
	}); err == nil || j != nil {
		t.Fatal("stale admission reported success")
	}
	unblock()
	awaitJobSignal(t, slow.done)
	old.EmitTo(m.sink, event.Event{Kind: event.ToolResult, Text: "old-tool-output"})
	if len(notices) != 4 || m.DrainCompletedNote() != "" {
		t.Fatal("retired execution published a late event or completion summary")
	}
	if !m.Kill(fresh.ID) {
		t.Fatal("current scope lost its own job")
	}
	awaitJobSignal(t, fresh.done)
	if note := m.DrainCompletedNote(); !strings.Contains(note, fresh.ID) || strings.Contains(note, slow.ID) {
		t.Fatalf("incorrect current completion note: %q", note)
	}
}

// Observing Done signals that Wait has already resolved its targets.
type observedWaitContext struct {
	context.Context
	ready func()
}

func (c observedWaitContext) Done() <-chan struct{} {
	c.ready()
	return c.Context.Done()
}

func TestResetInterruptsWaitButShutdownStillWaitsForExit(t *testing.T) {
	m := NewManager(nil)
	defer m.Close()
	release := make(chan struct{})
	unblock := sync.OnceFunc(func() { close(release) })
	defer unblock()
	j := m.Start("task", "slow", func(ctx context.Context, _ io.Writer) (string, error) {
		<-ctx.Done()
		<-release
		return "old-answer", nil
	})
	results := make(chan []Result, 2)
	for _, ids := range [][]string{nil, {j.ID}} {
		ready := make(chan struct{})
		ctx := observedWaitContext{WithManager(context.Background(), m), sync.OnceFunc(func() { close(ready) })}
		go func() { results <- m.Wait(ctx, ids, 0) }()
		awaitJobSignal(t, ready)
	}
	m.Reset()
	for range 2 {
		select {
		case got := <-results:
			if len(got) != 0 {
				t.Fatalf("waiter returned a retired result: %+v", got)
			}
		case <-time.After(5 * time.Second):
			t.Fatal("waiter did not wake on reset")
		}
	}
	m.Stop()
	m.Reset()
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if err := m.WaitStopped(ctx); !errors.Is(err, context.Canceled) {
		t.Fatalf("forgot a retired execution still unwinding: %v", err)
	}
	rejected := m.Start("task", "rejected", func(context.Context, io.Writer) (string, error) {
		t.Error("reset reopened a stopped manager")
		return "", nil
	})
	if _, st, found := m.Output(rejected.ID); !found || st != Killed {
		t.Fatalf("historical stopped status: %v, %v", st, found)
	}
	unblock()
	awaitJobSignal(t, j.done)
	if err := m.WaitStopped(ctx); err != nil {
		t.Fatalf("execution did not finish: %v", err)
	}
}

func TestResetDrainsInFlightNoticeWithoutHoldingRegistryLock(t *testing.T) {
	entered, release := make(chan struct{}), make(chan struct{})
	unblock := sync.OnceFunc(func() { close(release) })
	var m *Manager
	m = NewManager(event.FuncSink(func(e event.Event) {
		if strings.Contains(e.Text, "finished") {
			_ = m.Running()
			close(entered)
			<-release
		}
	}))
	defer m.Close()
	defer unblock()
	old := m.scope()
	j := m.Start("bash", "", func(context.Context, io.Writer) (string, error) { return "", nil })
	awaitJobSignal(t, entered)
	resetDone := make(chan struct{})
	go func() {
		m.Reset()
		close(resetDone)
	}()
	awaitJobSignal(t, old.closed)
	if got := m.DrainCompletedNote(); got != "" {
		t.Fatalf("old note survived reset: %q", got)
	}
	select {
	case <-resetDone:
		t.Fatal("reset returned with a notice still in flight")
	default:
	}
	unblock()
	awaitJobSignal(t, resetDone)
	awaitJobSignal(t, j.done)
}

func TestResetConcurrentScopeAdmission(t *testing.T) {
	for range 16 {
		var switched atomic.Bool
		m := NewManager(event.FuncSink(func(e event.Event) {
			if switched.Load() {
				t.Errorf("old event after reset: %q", e.Text)
			}
		}))
		old := m.scope()
		start := make(chan struct{})
		var callers sync.WaitGroup
		for range 12 {
			callers.Go(func() {
				<-start
				j, err := old.Start("bash", "old", func(ctx context.Context, out io.Writer) (string, error) {
					<-ctx.Done()
					io.WriteString(out, "late-output")
					return "", ctx.Err()
				})
				if err == nil {
					_, _, _ = old.Output(j.ID)
					old.Kill(j.ID)
				}
			})
		}
		close(start)
		m.Reset()
		switched.Store(true)
		callers.Wait()
		m.Close()
		if note := m.DrainCompletedNote(); len(m.jobs) != 0 || len(m.active) != 0 || note != "" {
			t.Fatalf("after rotation and shutdown: visible=%d active=%d note=%q", len(m.jobs), len(m.active), note)
		}
	}
}

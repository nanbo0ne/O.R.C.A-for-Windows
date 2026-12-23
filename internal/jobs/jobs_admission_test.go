package jobs

import (
	"context"
	"errors"
	"io"
	"testing"

	"github.com/nanbo0ne/O.R.C.A-for-Windows/internal/event"
)

func TestJobAdmissionCancellationBoundary(t *testing.T) {
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	// The start notice runs after registration but before the worker starts.
	m := NewManager(event.FuncSink(func(e event.Event) {
		if e.Kind == event.Notice {
			cancel()
		}
	}))
	defer m.Close()
	s := m.scope()
	work := func(job context.Context, _ io.Writer) (string, error) {
		return "accepted", job.Err()
	}
	j, err := s.StartIfActive(ctx, "task", "first", work)
	if err != nil || ctx.Err() == nil {
		t.Fatalf("expected cancellation during notice, err=%v", err)
	}
	if next, err := s.StartIfActive(ctx, "task", "late", work); next != nil || !errors.Is(err, context.Canceled) {
		t.Fatalf("admitted after cancellation: job=%v err=%v", next != nil, err)
	}
	if got := m.Wait(t.Context(), []string{j.ID}, 3); len(got) != 1 || got[0].Status != Done || got[0].Output != "accepted" {
		t.Fatalf("registered job inherited cancellation: %+v", got)
	}
}

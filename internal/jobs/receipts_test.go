package jobs

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/nanbo0ne/O.R.C.A-for-Windows/internal/event"
)

func TestBackgroundReceiptProvenanceAndPrivacy(t *testing.T) {
	var leaked atomic.Bool
	m := NewManager(event.FuncSink(func(e event.Event) {
		if strings.Contains(e.Text, "synthetic-secret") {
			leaked.Store(true)
		}
	}))
	defer m.Close()
	var observed *Job
	ctx := WithAdmission(WithManager(t.Context(), m), func(j *Job) { observed = j })
	s, _ := ScopeFromContext(ctx)
	done := make(chan struct{}, 1)
	m.SetOnChange(func() {
		if len(m.Running()) == 0 {
			done <- struct{}{}
		}
	})
	j, err := s.StartIfActive(ctx, "exec_command", "token=synthetic-secret", func(ctx context.Context, out io.Writer) (string, error) {
		io.WriteString(out, "line 1\nAuthorization: Bearer synthetic-secret")
		ReportExit(out, 13)
		return "", errors.New("synthetic-secret")
	})
	if err != nil || j != observed {
		t.Fatalf("admission: %v", err)
	}
	awaitJobSignal(t, done)
	r, ok := j.Receipt()
	if !ok || r.Status != Failed || r.ExitCode == nil || *r.ExitCode != 13 || r.Truncated || leaked.Load() {
		t.Fatalf("receipt=%+v leaked=%v", r, leaked.Load())
	}
	*r.ExitCode = 99
	details := m.Details()
	if len(details) != 1 || *details[0].ExitCode != 13 || details[0].FinishedAt < details[0].StartedAt {
		t.Fatalf("detail=%+v", details)
	}
	preview, ok := m.Preview(j.ID)
	if !ok || !strings.Contains(preview.Output, "line 1") || !preview.Truncated {
		t.Fatalf("preview=%+v", preview)
	}
	data, _ := json.Marshal([]any{r, details, preview})
	if strings.Contains(string(data), "synthetic-secret") || m.DrainCompletedNote() != "" {
		t.Fatal("receipt exposed raw secret or produced a duplicate note")
	}
	text, _, _ := m.Output(j.ID)
	if !strings.Contains(text, "line 1") {
		t.Fatal("preview consumed output")
	}
	m.Reset()
	if _, ok := j.Receipt(); ok || j.Current() {
		t.Fatal("retired receipt remained valid")
	}
	if _, ok := m.Preview(j.ID); ok {
		t.Fatal("preview crossed scope")
	}
}

func TestBackgroundReceiptTruncationAndShutdown(t *testing.T) {
	m := NewManager(nil)
	defer m.Close()
	j := m.Start("bash", "test", func(ctx context.Context, w io.Writer) (string, error) {
		n, err := io.WriteString(w, strings.Repeat("x", outputLimit+8192))
		if err != nil || n != outputLimit+8192 {
			t.Error("short write")
		}
		return "", context.DeadlineExceeded
	})
	awaitJobSignal(t, j.done)
	r, ok := j.Receipt()
	if !ok || !r.Truncated || r.Status != TimedOut || j.buf.Len() > outputLimit {
		t.Fatalf("receipt=%+v size=%d", r, j.buf.Len())
	}
	p, ok := m.Preview(j.ID)
	if !ok || !p.Truncated || len(p.Output) > 16<<10 {
		t.Fatal("unbounded preview")
	}
	m.Stop()
	if _, ok := j.Receipt(); ok {
		t.Fatal("stopped owner allowed automatic delivery")
	}
}

func TestBackgroundReceiptRollingRetention(t *testing.T) {
	m := NewManager(nil)
	defer m.Close()
	m.SetOnChange(func() {})
	payload := strings.Repeat("x", outputLimit)
	for range 9 {
		j := m.Start("task", "test", func(context.Context, io.Writer) (string, error) { return payload, nil })
		awaitJobSignal(t, j.done)
	}
	items := m.Details()
	if len(items) != 9 || !items[0].Truncated || items[1].Truncated || m.retainedBytes > 32<<20 {
		t.Fatal("completed job output was not bounded independently of metadata")
	}
	if p, ok := m.Preview(items[0].ID); !ok || p.Output != "" || !p.Truncated || p.Status != Done {
		t.Fatal("evicted receipt missing")
	}
	m.Reset()
	if len(m.retained) != 0 || m.retainedBytes != 0 {
		t.Fatal("retired output retained")
	}
}

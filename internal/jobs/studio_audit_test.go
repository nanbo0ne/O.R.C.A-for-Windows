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
)

func TestStudioAuditAdmissionDuringTeardown(t *testing.T) {
	m := NewManager(nil)
	defer m.Close()
	var observed atomic.Int32
	m.SetOnChange(func() { _ = m.Details() })
	ctx := WithAdmission(WithManager(t.Context(), m), func(*Job) { observed.Add(1) })
	s, _ := ScopeFromContext(ctx)
	drain := make(chan struct{})
	unblock := sync.OnceFunc(func() { close(drain) })
	defer unblock()
	run := func(ctx context.Context, out io.Writer) (string, error) {
		<-ctx.Done()
		<-drain
		return "retired result", nil
	}

	// Race admissions without spawning a single process. Each admitted worker
	// deliberately holds a slot beyond its visible cancellation.
	start := make(chan struct{})
	const contenders = 32
	admitted := make(chan *Job, contenders)
	for range contenders {
		go func() {
			<-start
			j, err := s.StartIfActive(ctx, "bash", "audit", run)
			if (err == nil) != (j != nil) {
				t.Error("inconsistent admission")
			}
			admitted <- j
		}()
	}
	close(start)
	var active []*Job
	for range contenders {
		select {
		case j := <-admitted:
			if j != nil {
				active = append(active, j)
			}
		case <-time.After(3 * time.Second):
			t.Fatal("blocked admission or reentrant change notification")
		}
	}
	if len(active) != 8 || observed.Load() != 8 || len(m.Details()) != 8 {
		t.Fatalf("admitted=%d observed=%d registered=%d", len(active), observed.Load(), len(m.Details()))
	}
	for _, j := range active {
		if !j.Cancel() || j.Cancel() || j.ExecutionStatus() != Running {
			t.Fatal("cancellation was not single-shot or published execution exit")
		}
		if _, ok := j.Receipt(); ok {
			t.Fatal("receipt published before drain")
		}
	}
	m.Reset()
	fresh, _ := ScopeFromContext(WithManager(t.Context(), m))
	if j, err := fresh.StartIfActive(t.Context(), "bash", "", run); err == nil || j != nil {
		t.Fatal("reset bypassed the active process limit")
	}
	m.Stop()
	expired, cancel := context.WithCancel(t.Context())
	cancel()
	if err := m.WaitStopped(expired); !errors.Is(err, context.Canceled) {
		t.Fatalf("shutdown ignored draining jobs: %v", err)
	}
	unblock()
	deadline, stop := context.WithTimeout(t.Context(), 3*time.Second)
	defer stop()
	if err := m.WaitStopped(deadline); err != nil {
		t.Fatal(err)
	}
	for _, j := range active {
		if _, ok := j.Receipt(); ok || j.ExecutionStatus() != Killed {
			t.Fatal("retired job delivered a result")
		}
	}
	if len(m.Details()) != 0 || m.DrainCompletedNote() != "" {
		t.Fatal("retired worker polluted the replacement session")
	}
}

func TestStudioAuditPreviewBoundaries(t *testing.T) {
	const marker = "AUDIT_CANARY_79"
	for name, payload := range map[string]string{
		"json":       "{\"client_secret\":\"" + marker + "\"}",
		"json-lines": "{\"ok\":true}\n{\"client_secret\":\"" + marker + "\"}\n",
		"large-json": "{\"client_secret\":\"" + marker + "\",\"padding\":\"" + strings.Repeat("p", 17000) + "\"}",
		"expansion":  "{\"password\":\"" + marker + "\",\"message\":\"" + strings.Repeat("<", 4000) + "\"}",
	} {
		t.Run(name, func(t *testing.T) {
			m := NewManager(nil)
			defer m.Close()
			j := m.Start("exec_command", "audit", func(_ context.Context, out io.Writer) (string, error) {
				_, err := io.WriteString(out, payload)
				return "", err
			})
			awaitJobSignal(t, j.done)
			p, ok := m.Preview(j.ID)
			if !ok || p.Status != Done {
				t.Fatal("missing completed preview")
			}
			if strings.Contains(p.Output, marker) || !p.Truncated || len(p.Output) > 16<<10 {
				t.Errorf("preview canary visible=%t partial=%t bytes=%d", strings.Contains(p.Output, marker), p.Truncated, len(p.Output))
			}
			if raw, _, ok := m.Output(j.ID); !ok || raw != payload {
				t.Fatal("preview changed or consumed the explicit output stream")
			}
		})
	}
}

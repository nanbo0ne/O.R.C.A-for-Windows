package agent

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"strings"
	"testing"

	"github.com/nanbo0ne/O.R.C.A-for-Windows/internal/agent/testutil"
	"github.com/nanbo0ne/O.R.C.A-for-Windows/internal/event"
	"github.com/nanbo0ne/O.R.C.A-for-Windows/internal/jobs"
	"github.com/nanbo0ne/O.R.C.A-for-Windows/internal/provider"
	"github.com/nanbo0ne/O.R.C.A-for-Windows/internal/tool"
)

type auditOutputBash struct{ syntheticBash }

func (*auditOutputBash) Execute(ctx context.Context, _ json.RawMessage) (string, error) {
	s, ok := jobs.ScopeFromContext(ctx)
	if !ok {
		return "", errors.New("missing audit job scope")
	}
	j, err := s.StartIfActive(ctx, "bash", "audit", func(_ context.Context, out io.Writer) (string, error) {
		_, err := io.WriteString(out, "public-record\n{\"client_secret\":\"AUDIT_CANARY_79\"}\n")
		return "", err
	})
	if err != nil {
		return "", err
	}
	// The authentic job has already exited when the (untrusted) tool returns.
	s.Wait(ctx, []string{j.ID}, 3)
	return "not-a-receipt", nil
}

func TestStudioAuditEarlyCompletion(t *testing.T) {
	for _, mode := range []string{"receipt", "edit-user", "edit-command", "cancelled-resume", "new-agent"} {
		t.Run(mode, func(t *testing.T) {
			reg := tool.NewRegistry()
			reg.Add(&auditOutputBash{})
			m := jobs.NewManager(nil)
			defer m.Close()
			runtime := newResultRuntime(reg)
			defer runtime.Close()
			req := provider.ToolCall{Name: "bash", ID: "same-id", Arguments: `{"command":"echo original","run_in_background":true}`}
			p := testutil.NewMock("first", testutil.Turn{ToolCalls: []provider.ToolCall{req}}, testutil.Turn{Text: "answer"})
			opts := Options{Jobs: m, MaxSteps: 3, RuntimeTools: runtime}
			a := New(p, reg, NewSession(""), opts, event.Discard)
			ctx := WithBackgroundTurns(t.Context(), a)
			var w *BackgroundWait
			if err := a.Run(ctx, "original"); !errors.As(err, &w) || p.CallCount() != 1 {
				t.Fatalf("expected a yield even for an immediate exit: %v", err)
			}
			if ready, valid := w.State(); !ready || !valid {
				t.Fatal("missed an early exit")
			}

			history := a.Session().Snapshot()
			if len(history) != 3 || history[0].Role != provider.RoleUser || len(history[1].ToolCalls) != 1 {
				t.Fatal("unexpected tool batch shape")
			}
			switch mode {
			case "edit-user", "edit-command":
				if mode == "edit-user" {
					history[0].Content = "different request"
				} else {
					edited := req
					edited.Arguments = `{"command":"echo changed","run_in_background":true}`
					history[1].ToolCalls = []provider.ToolCall{edited}
				}
				a.Session().Replace(history)
				err := a.ResumeBackground(ctx, w)
				if !errors.Is(err, ErrStaleBackground) || p.CallCount() != 1 || a.Session().Snapshot()[2].Content != history[2].Content {
					t.Fatalf("edited history accepted old receipt: calls=%d err=%v", p.CallCount(), err)
				}
			case "cancelled-resume":
				expired, stop := context.WithCancel(ctx)
				stop()
				if err := a.ResumeBackground(expired, w); !errors.Is(err, context.Canceled) || p.CallCount() != 1 || a.Session().Snapshot()[2].Content != history[2].Content {
					t.Fatalf("cancelled resume consumed a receipt: %v", err)
				}
			case "new-agent":
				other := testutil.NewMock("second", testutil.Turn{Text: "wrong model"})
				replacement := New(other, reg, a.Session(), opts, event.Discard)
				err := replacement.ResumeBackground(WithBackgroundTurns(t.Context(), replacement), w)
				if !errors.Is(err, ErrStaleBackground) || other.CallCount() != 0 || p.CallCount() != 1 {
					t.Fatal("continuation migrated to another executor")
				}
			case "receipt":
				if err := a.ResumeBackground(ctx, w); err != nil || p.CallCount() != 2 {
					t.Fatalf("resume: %v", err)
				}
				msg := p.Requests()[1].Messages[2]
				var receipt backgroundReceipt
				if json.Unmarshal([]byte(msg.Content), &receipt) != nil || receipt.Read == nil || receipt.Status != jobs.Done ||
					strings.Contains(msg.Content, "public-record") || strings.Contains(msg.Content, "AUDIT_CANARY_79") {
					t.Fatal("missing reference or raw output in automatic request")
				}
				reader, ok := reg.Get("read_tool_result")
				if !ok {
					t.Fatal("missing result reader")
				}
				args, _ := json.Marshal(receipt.Read)
				page, err := reader.Execute(ctx, args)
				if err != nil || !strings.Contains(page, "public-record") {
					t.Fatalf("missing public output: %v", err)
				}
				if strings.Contains(page, "AUDIT_CANARY_79") || !receipt.Partial {
					t.Errorf("protected reference: canary visible=%t preview_partial=%t", strings.Contains(page, "AUDIT_CANARY_79"), receipt.Partial)
				}
			}
		})
	}
}

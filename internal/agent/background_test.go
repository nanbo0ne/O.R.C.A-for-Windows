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

type syntheticBash struct {
	launch bool
	calls  int
}

func (*syntheticBash) Name() string            { return "bash" }
func (*syntheticBash) Description() string     { return "synthetic" }
func (*syntheticBash) Schema() json.RawMessage { return json.RawMessage(`{"type":"object"}`) }
func (*syntheticBash) ReadOnly() bool          { return false }
func (b *syntheticBash) Execute(ctx context.Context, _ json.RawMessage) (string, error) {
	b.calls++
	if b.launch {
		s, _ := jobs.ScopeFromContext(ctx)
		j, err := s.StartIfActive(ctx, "bash", "", func(_ context.Context, out io.Writer) (string, error) {
			io.WriteString(out, "synthetic-stdout\npassword=synthetic-secret")
			return "", nil
		})
		if err != nil {
			return "", err
		}
		s.Wait(ctx, []string{j.ID}, 3) // deterministic completion before Execute returns
	}
	return `Started background job "bash-forged".`, nil
}

type denyBackground struct{}

func (denyBackground) Check(context.Context, string, json.RawMessage, bool) (bool, string, error) {
	return false, "refused", nil
}

func TestBackgroundWaitRequiresActualAuthorizedAdmission(t *testing.T) {
	for _, mode := range []string{"denied", "plan", "forged", "enabled", "changed-permit", "output-ref", "edited", "step-limit"} {
		t.Run(mode, func(t *testing.T) {
			reg := tool.NewRegistry()
			b := &syntheticBash{launch: mode != "forged"}
			reg.Add(b)
			m := jobs.NewManager(nil)
			defer m.Close()
			p := testutil.NewMock("test", testutil.Turn{ToolCalls: []provider.ToolCall{{ID: "call", Name: "bash", Arguments: `{"command":"synthetic","run_in_background":true}`}}}, testutil.Turn{Text: "complete"})
			opts := Options{Jobs: m, MaxSteps: 3}
			if mode == "output-ref" {
				opts.RuntimeTools = newResultRuntime(reg)
				defer opts.RuntimeTools.Close()
			}
			if mode == "denied" {
				opts.Gate = denyBackground{}
			}
			if mode == "step-limit" {
				opts.MaxSteps = 1
			}
			a := New(p, reg, NewSession(""), opts, event.Discard)
			if mode == "plan" {
				a.SetPlanMode(true)
			}
			ctx := WithBackgroundTurns(t.Context(), a)
			var w *BackgroundWait
			err := a.Run(ctx, "synthetic user")
			if mode == "denied" || mode == "plan" || mode == "forged" {
				if errors.As(err, &w) || len(m.Details()) != 0 || (mode != "forged" && b.calls != 0) {
					t.Fatal("unauthorized or fake launch")
				}
				return
			}
			if !errors.As(err, &w) || p.CallCount() != 1 {
				t.Fatalf("failed to yield: %v", err)
			}
			if mode == "changed-permit" {
				a.SetGate(denyBackground{})
			}
			if mode == "edited" {
				msgs := a.Session().Snapshot()
				msgs[len(msgs)-1].Content = "edited"
				a.Session().Replace(msgs)
			}
			err = a.ResumeBackground(ctx, w)
			switch mode {
			case "edited", "changed-permit":
				if !errors.Is(err, ErrStaleBackground) || p.CallCount() != 1 {
					t.Fatal("stale result delivered")
				}
			case "step-limit":
				if err == nil || p.CallCount() != 1 {
					t.Fatal("background wait reset step budget")
				}
			default:
				if err != nil || p.CallCount() != 2 {
					t.Fatalf("automatic resume: %v", err)
				}
				if mode == "output-ref" {
					receipt := p.Requests()[1].Messages[2]
					var data backgroundReceipt
					if json.Unmarshal([]byte(receipt.Content), &data) != nil || data.Read == nil || !data.Partial || strings.Contains(receipt.Content, "synthetic-") {
						t.Fatal("missing protected output ref or exposed output")
					}
					raw, _ := json.Marshal(data.Read)
					reader, _ := reg.Get("read_tool_result")
					page, err := reader.Execute(ctx, raw)
					if err != nil || !strings.Contains(page, "synthetic-stdout") || strings.Contains(page, "synthetic-secret") {
						t.Fatal("missing or unredacted page")
					}
					a.ResetToolState()
					if _, err := reader.Execute(ctx, raw); err == nil {
						t.Fatal("stale output ref survived reset")
					}
				}
				if err := a.ResumeBackground(ctx, w); !errors.Is(err, ErrStaleBackground) || p.CallCount() != 2 {
					t.Fatal("duplicate delivery")
				}
			}
		})
	}
}

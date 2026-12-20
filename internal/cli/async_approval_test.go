package cli

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"testing"
	"time"

	tea "charm.land/bubbletea/v2"

	"github.com/nanbo0ne/O.R.C.A-for-Windows/internal/agent"
	"github.com/nanbo0ne/O.R.C.A-for-Windows/internal/control"
	"github.com/nanbo0ne/O.R.C.A-for-Windows/internal/event"
	"github.com/nanbo0ne/O.R.C.A-for-Windows/internal/permission"
	"github.com/nanbo0ne/O.R.C.A-for-Windows/internal/provider"
	"github.com/nanbo0ne/O.R.C.A-for-Windows/internal/tool"
	"github.com/nanbo0ne/O.R.C.A-for-Windows/internal/tool/builtin"
)

type approvalStream struct{ sent bool }

func (*approvalStream) Name() string { return "synthetic" }

func (p *approvalStream) Stream(context.Context, provider.Request) (<-chan provider.Chunk, error) {
	ch := make(chan provider.Chunk, 3)
	if !p.sent {
		p.sent = true
		ch <- provider.Chunk{Type: provider.ChunkToolCall, ToolCall: &provider.ToolCall{
			ID: "preference", Name: "request_user_input_async",
			Arguments: `{"questions":[{"header":"Format","question":"Which format?","options":[{"label":"A"},{"label":"B"},{"label":"C"},{"label":"D"}]}]}`,
		}}
		ch <- provider.Chunk{Type: provider.ChunkToolCall, ToolCall: &provider.ToolCall{
			ID: "write", Name: "write_file", Arguments: `{"path":"synthetic.txt","content":"approved"}`,
		}}
	} else {
		ch <- provider.Chunk{Type: provider.ChunkText, Text: "Finished checking."}
	}
	ch <- provider.Chunk{Type: provider.ChunkDone}
	close(ch)
	return ch, nil
}

func TestAsyncQuestionStreamedWriteApproval(t *testing.T) {
	for _, tc := range []struct {
		name      string
		keys      []rune
		wantWrite bool
	}{
		{"deny then enter", []rune{'4', tea.KeyEnter}, false},
		{"focus then approve", []rune{tea.KeyTab, '1'}, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			root := t.TempDir()
			reg := tool.NewRegistry()
			reg.Add(agent.NewAskTool())
			for _, w := range (builtin.Workspace{Dir: root, WriteRoots: []string{root}}).Tools("write_file") {
				reg.Add(w)
			}
			m := newTestChatTUI()
			m.state = tuiRunning
			asked, prompted, answered := false, false, false
			sink := event.FuncSink(func(e event.Event) {
				switch e.Kind {
				case event.AskRequest:
					asked = e.Ask.Async
					m.ingestEvent(e)
				case event.ApprovalRequest:
					prompted = asked && e.Approval.Tool == "write_file"
					m.ingestEvent(e)
					for _, key := range tc.keys {
						next, _ := m.update(tea.KeyPressMsg{Code: key})
						m = next.(chatTUI)
					}
				case event.ApprovalResolved:
					m.ingestEvent(e)
				case event.Steer:
					answered = true
				}
			})
			exec := agent.New(&approvalStream{}, reg, agent.NewSession("synthetic"), agent.Options{MaxSteps: 5}, sink)
			m.ctrl = control.New(control.Options{
				Executor: exec, Runner: exec, Registry: reg, Sink: sink,
				WorkspaceRoot: root, SessionDir: t.TempDir(), AutoPlan: "off",
				Policy: permission.New("ask", nil, []string{"write_file"}, nil),
			})
			defer m.ctrl.Close()
			m.ctrl.EnableInteractiveApproval()
			ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
			defer cancel()
			if err := m.ctrl.RunTurn(ctx, "synthetic input"); err != nil || !prompted {
				t.Fatalf("missing question or approval: asked=%t prompted=%t err=%v", asked, prompted, err)
			}
			got, err := os.ReadFile(filepath.Join(root, "synthetic.txt"))
			if tc.wantWrite {
				if err != nil || string(got) != "approved" {
					t.Fatalf("approved write: %q, %v", got, err)
				}
			} else if !errors.Is(err, os.ErrNotExist) {
				t.Fatalf("denied write reached the filesystem: %q, %v", got, err)
			}
			if answered {
				t.Fatal("approval keystrokes also submitted a preference")
			}
		})
	}
}

func optionalPromptTUI(t *testing.T) chatTUI {
	t.Helper()
	m := newTestChatTUI()
	m.ctrl = control.New(control.Options{SessionDir: t.TempDir(), Sink: event.Discard})
	m.state = tuiRunning
	m.ingestEvent(event.Event{Kind: event.AskRequest, TurnID: "turn", Ask: event.Ask{
		ID: "preference", Async: true,
		Questions: []event.AskQuestion{{
			ID: "format", Header: "Format", Prompt: "Select a format",
			Options: []event.AskOption{{Label: "A"}, {Label: "B"}, {Label: "C"}, {Label: "D"}},
		}},
	}})
	return m
}

func TestAsyncQuestionApprovalOwnsDenyKey(t *testing.T) {
	m := optionalPromptTUI(t)
	m.ingestEvent(event.Event{Kind: event.ApprovalRequest, Approval: event.Approval{ID: "write", Tool: "write_file", Subject: "synthetic.txt"}})
	if m.renderApprovalBanner() == "" || m.renderChooser() != "" {
		t.Error("approval and optional question are competing for the same keys")
	}
	next, _ := m.update(tea.KeyPressMsg{Code: '4', Text: "4"})
	m = next.(chatTUI)
	if m.pendingApproval != nil {
		t.Fatal("4 answered the preference instead of denying the write; Enter would now allow it")
	}
	m.ingestEvent(event.Event{Kind: event.ApprovalResolved, Approval: event.Approval{ID: "write"}})
	if m.chooser == nil || m.chooser.id != "preference" || m.renderChooser() == "" {
		t.Fatal("the unanswered question did not resume after the decision")
	}
	m.chooser.decision = time.Now().Add(-time.Minute)
	next, _ = m.update(tea.KeyPressMsg{Code: tea.KeyEnter})
	if next.(chatTUI).chooser != nil {
		t.Fatal("a deliberate answer long after the approval was discarded")
	}
}

func TestAsyncQuestionExpiresWithTurn(t *testing.T) {
	m := optionalPromptTUI(t)
	m.ingestEvent(event.Event{Kind: event.TurnDone, TurnID: "turn"})
	if m.chooser != nil || m.renderChooser() != "" {
		t.Fatal("expired optional question captures the next message")
	}
}

func TestAsyncQuestionApprovalInterruptsDraftSafely(t *testing.T) {
	m := optionalPromptTUI(t)
	m.chooser.typing = true
	m.input.SetValue("unfinished")
	ask := event.Event{Kind: event.AskRequest, Ask: event.Ask{ID: "preference", Async: true}}
	approval := event.Event{Kind: event.ApprovalRequest, Approval: event.Approval{ID: "write", Tool: "write_file"}}
	m.ingestEvent(approval)
	m.ingestEvent(ask)
	for _, key := range []rune{'a', 'p', '1', '2', '3', tea.KeyEnter} {
		next, _ := m.update(tea.KeyPressMsg{Code: key})
		m = next.(chatTUI)
		if m.pendingApproval == nil {
			t.Fatalf("key %q intended for the draft was treated as permission", key)
		}
	}
	m.ingestEvent(event.Event{Kind: event.ApprovalResolved, Approval: event.Approval{ID: "stale"}})
	if m.pendingApproval == nil {
		t.Fatal("unrelated resolution removed the live approval")
	}
	m.ingestEvent(event.Event{Kind: event.ApprovalResolved, Approval: approval.Approval})
	if m.pendingApproval != nil || !m.chooserTyping() || m.input.Value() != "unfinished" {
		t.Fatal("lost the draft while resolving the approval")
	}
	m.ingestEvent(event.Event{Kind: event.TurnDone, TurnID: "turn"})
	if m.input.Value() != "" || m.chooser != nil {
		t.Fatal("expired answer became a draft for the next turn")
	}
}

func TestAsyncQuestionExplicitApprovalFocus(t *testing.T) {
	m := optionalPromptTUI(t)
	m.ingestEvent(event.Event{Kind: event.ApprovalRequest, Approval: event.Approval{ID: "write", Tool: "write_file"}})
	for _, key := range []rune{tea.KeyTab, '1'} {
		next, _ := m.update(tea.KeyPressMsg{Code: key})
		m = next.(chatTUI)
	}
	if m.pendingApproval != nil || m.chooser == nil || m.chooser.id != "preference" {
		t.Fatal("explicit permission should resolve only the approval")
	}
}

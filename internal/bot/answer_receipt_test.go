package bot

import (
	"context"
	"errors"
	"io"
	"log/slog"
	"slices"
	"testing"

	"github.com/nanbo0ne/O.R.C.A-for-Windows/internal/agent"
	"github.com/nanbo0ne/O.R.C.A-for-Windows/internal/control"
	"github.com/nanbo0ne/O.R.C.A-for-Windows/internal/event"
)

func TestRenderSinkTerminalReceipts(t *testing.T) {
	for _, done := range []event.Event{
		{Outcome: event.TurnOutcomeCancelled},
		{Outcome: event.TurnOutcomeFailed},
		{Outcome: event.TurnOutcomeInterrupted},
		{Err: context.Canceled},
		{FinalMessageID: "other"},
		{FinalItemID: "other"},
	} {
		fa := newFakeAdapter(PlatformQQ, "fake")
		sink := newRenderSink(t.Context(), fa, "chat", ChatDM, "in", nil, nil)
		sink.Emit(event.Event{Kind: event.TurnStarted})
		sink.Emit(event.Event{Kind: event.AnswerCommitted, Text: "已完成", FinalItemID: "item", FinalMessageID: "msg"})
		done.Kind = event.TurnDone
		sink.Emit(done)
		sink.Emit(event.Event{Kind: event.TurnDone})
		if sent := fa.sentMessages(); len(sent) != 0 {
			t.Fatalf("outcome=%q err=%v final=%s/%s sent=%#v", done.Outcome, done.Err, done.FinalItemID, done.FinalMessageID, sent)
		}
	}
}

func TestRenderSinkTurnIsolation(t *testing.T) {
	fa := newFakeAdapter(PlatformQQ, "fake")
	sink := newRenderSink(t.Context(), fa, "chat", ChatDM, "in", nil, nil)
	sink.Emit(event.Event{Kind: event.TurnStarted, TurnID: "old"})
	sink.Emit(event.Event{Kind: event.AnswerCommitted, TurnID: "old", Text: "old"})
	sink.Emit(event.Event{Kind: event.TurnStarted, TurnID: "new"})
	sink.Emit(event.Event{Kind: event.AnswerCommitted, TurnID: "new", Text: "current"})
	sink.Emit(event.Event{Kind: event.AnswerCommitted, TurnID: "old", Text: "late"})
	sink.Emit(event.Event{Kind: event.TurnDone, TurnID: "old"})
	if len(fa.sentMessages()) != 0 {
		t.Fatal("stale completion flushed the new reply")
	}
	sink.Emit(event.Event{Kind: event.TurnDone, TurnID: "new", Outcome: event.TurnOutcomeSuccess})
	if got := fa.sentMessages(); len(got) != 1 || got[0].Text != "current" || got[0].ReplyToMsgID != "in" {
		t.Fatalf("wrong turn reply: %#v", got)
	}
}

func TestRenderSinkCommitWithoutTurnStart(t *testing.T) {
	fa := newFakeAdapter(PlatformQQ, "fake")
	sink := newRenderSink(t.Context(), fa, "chat", ChatDM, "in", nil, nil)
	sink.Emit(event.Event{Kind: event.AnswerCommitted, TurnID: "new", ItemID: "i", MessageID: "m", Text: "current"})
	sink.Emit(event.Event{Kind: event.TurnDone, TurnID: "old"})
	if len(fa.sentMessages()) != 0 {
		t.Fatal("wrong turn released committed answer")
	}
	sink.Emit(event.Event{Kind: event.TurnDone, TurnID: "new", FinalItemID: "i", FinalMessageID: "m"})
	if got := fa.sentMessages(); len(got) != 1 || got[0].Text != "current" {
		t.Fatalf("missing matching reply: %#v", got)
	}
}

func TestGatewayCommittedAnswer(t *testing.T) {
	failure := errors.New("synthetic failure")
	candidate := event.Event{Kind: event.Message, Text: "候选：已完成"}
	partial := event.Event{Kind: event.Text, Text: "已完成一半"}
	final := event.Event{Kind: event.AnswerCommitted, Text: "正式回复"}
	dispatch := event.Event{Kind: event.ToolDispatch, Tool: event.Tool{ID: "t1", Name: "read_file", ReadOnly: true}}
	for _, tc := range []struct {
		name    string
		events  []event.Event
		err     error
		cancel  bool
		outcome event.TurnOutcome
		want    []string
	}{
		{"candidate then error", []event.Event{partial, candidate}, failure, false, event.TurnOutcomeFailed, []string{"执行出错：synthetic failure"}},
		{"interrupted stream", []event.Event{partial}, failure, false, event.TurnOutcomeFailed, []string{"执行出错：synthetic failure"}},
		{"unfinished stream", []event.Event{partial}, nil, false, event.TurnOutcomeInterrupted, nil},
		{"uncommitted candidate", []event.Event{candidate}, nil, false, event.TurnOutcomeInterrupted, nil},
		{"tool candidate", []event.Event{candidate, dispatch}, nil, false, event.TurnOutcomeInterrupted, []string{"正在读取文件…"}},
		{"write succeeded but turn failed", []event.Event{candidate, {Kind: event.ToolResult, Tool: event.Tool{Name: "write_file"}}},
			failure, false, event.TurnOutcomeFailed, []string{"已收到文件修改结果，正在继续处理…", "执行出错：synthetic failure"}},
		{"committed", []event.Event{partial, candidate, dispatch, {Kind: event.Message, Text: final.Text}, final}, nil, false, event.TurnOutcomeSuccess, []string{"正在读取文件…", final.Text}},
		{"late error", []event.Event{candidate, final}, failure, false, event.TurnOutcomeFailed, []string{"执行出错：synthetic failure"}},
		{"cancel returned nil", []event.Event{candidate, final}, nil, true, event.TurnOutcomeCancelled, nil},
		{"cancelled stream", []event.Event{partial}, context.Canceled, false, event.TurnOutcomeCancelled, nil},
		{"empty commit", []event.Event{candidate, {Kind: event.AnswerCommitted, Text: " \n\t"}}, nil, false, event.TurnOutcomeInterrupted, nil},
		{"empty turn", nil, nil, false, event.TurnOutcomeInterrupted, nil},
	} {
		t.Run(tc.name, func(t *testing.T) {
			fa := newFakeAdapter(PlatformQQ, "fake")
			var done []event.Event
			var commit event.Event
			gw := NewGateway(GatewayConfig{
				GuideSent: map[Platform]bool{PlatformQQ: tc.outcome == event.TurnOutcomeSuccess},
				MirrorEvent: func(_ string, e event.Event) {
					switch e.Kind {
					case event.AnswerCommitted:
						commit = e
					case event.TurnDone:
						done = append(done, e)
					}
				},
			}, nil, slog.New(slog.NewTextHandler(io.Discard, nil)))
			session := &sessionEventSink{}
			stream := event.Lifecycle(session)
			var ctrl *control.Controller
			runner := gatewayRunnerFunc(func(ctx context.Context, _ string) error {
				id, _ := agent.ParentTurn(ctx)
				stream.Emit(event.Event{Kind: event.TurnStarted, TurnID: id})
				for _, e := range tc.events {
					stream.Emit(e)
				}
				if tc.cancel {
					ctrl.Cancel()
				}
				return tc.err
			})
			dir := t.TempDir()
			ctrl = control.New(control.Options{Runner: runner, Sink: stream, AutoPlan: "off", WorkspaceRoot: dir, SessionDir: dir})
			defer ctrl.Close()
			gw.controllers["fixture"] = &sessionState{ctrl: ctrl, sink: session, sessionPath: "synthetic"}
			gw.runTurn(t.Context(), fa, "remote", "fixture", InboundMessage{Platform: PlatformQQ, ChatID: "chat", ChatType: ChatDM, MessageID: "in", Text: "synthetic"})
			var got []string
			for _, msg := range fa.sentMessages() {
				got = append(got, msg.Text)
				if msg.ChatID != "chat" || msg.ReplyToMsgID != "in" {
					t.Fatal("wrong reply route")
				}
			}
			if !slices.Equal(got, tc.want) {
				t.Fatalf("messages %q, want %q", got, tc.want)
			}
			if len(done) != 1 || done[0].Outcome != tc.outcome || done[0].TurnID == "" || done[0].TurnID != ctrl.TurnStatus().TurnID {
				t.Fatalf("unexpected completion: %+v", done)
			}
			if tc.outcome == event.TurnOutcomeSuccess {
				if done[0].FinalItemID == "" || done[0].FinalMessageID == "" || done[0].FinalItemID != commit.FinalItemID || done[0].FinalMessageID != commit.FinalMessageID {
					t.Fatal("success did not identify the committed answer")
				}
			} else if done[0].FinalItemID != "" || done[0].FinalMessageID != "" {
				t.Fatal("unsuccessful turn advertised a final answer")
			}
		})
	}
}

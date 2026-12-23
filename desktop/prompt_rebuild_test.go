package main

import (
	"reflect"
	"testing"

	"github.com/nanbo0ne/O.R.C.A-for-Windows/internal/agent"
	"github.com/nanbo0ne/O.R.C.A-for-Windows/internal/agent/testutil"
	"github.com/nanbo0ne/O.R.C.A-for-Windows/internal/control"
	"github.com/nanbo0ne/O.R.C.A-for-Windows/internal/event"
	"github.com/nanbo0ne/O.R.C.A-for-Windows/internal/provider"
	"github.com/nanbo0ne/O.R.C.A-for-Windows/internal/tool"
)

func TestPromptRebuildSessionAndRequest(t *testing.T) {
	for _, tc := range []struct {
		name, old, fresh string
	}{
		{"coding-to-assistant", "coding-only rules", "assistant-only rules"},
		{"assistant-to-coding", "assistant-only rules", "coding-only rules"},
		{"orca-model-switch", "orca old skills", "orca updated skills"},
		{"same-prefix", "same role", "same role"},
		{"legacy-to-assistant", "", "assistant-only rules"},
		{"legacy-to-coding", "", "coding-only rules"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			home := t.TempDir()
			for _, key := range []string{"HOME", "USERPROFILE", "APPDATA", "LOCALAPPDATA", "XDG_CONFIG_HOME"} {
				t.Setenv(key, home)
			}
			session := agent.NewSession("")
			if tc.old != "" {
				session.Add(provider.Message{Role: provider.RoleSystem, Content: tc.old,
					Name: "old-host", ReasoningSignature: "old-signature", ReasoningContent: "old-reasoning"})
			}
			tail := []provider.Message{
				{Role: provider.RoleUser, Content: "first question"},
				{Role: provider.RoleAssistant, Content: "first answer"},
				{Role: provider.RoleSystem, Content: "preserve this mid-session notice"},
				{Role: provider.RoleUser, Content: "second question"},
				{Role: provider.RoleAssistant, Content: "second answer"},
			}
			for _, m := range tail {
				session.Add(m)
			}
			session.RecordRequest(agent.RequestReceipt{ID: "old-request", MainTurnID: "old-turn",
				Usage: &provider.Usage{PromptTokens: 37, CompletionTokens: 5}})
			old := control.New(control.Options{Executor: agent.New(nil, nil, session, agent.Options{}, event.Discard)})
			defer old.Close()
			old.SetAutoApproveTools(true)
			before := old.History()
			display := old.DisplayHistory()
			epoch := session.ContextEpoch()

			mock := testutil.NewMock("synthetic", testutil.Turn{Text: "done"})
			exec := agent.New(mock, tool.NewRegistry(), agent.NewSession(tc.fresh),
				agent.Options{LegacySystemPrompt: tc.fresh}, event.Discard)
			next := control.New(control.Options{Executor: exec, SystemPrompt: tc.fresh})
			defer next.Close()
			resumeWithControllerSystem(next, old.History(), "", old)

			host := provider.Message{Role: provider.RoleSystem, Content: tc.fresh}
			want := tail
			if tc.old != "" {
				want = append([]provider.Message{host}, tail...)
			}
			if !reflect.DeepEqual(next.History(), want) || !reflect.DeepEqual(old.History(), before) {
				t.Fatal("rebuild changed historical messages or retained old host fields")
			}
			if next.SessionIdentity() != old.SessionIdentity() || exec.Session().ContextEpoch() != epoch ||
				!reflect.DeepEqual(next.DisplayHistory(), display) {
				t.Fatal("conversation identity, checkpoint epoch or display history changed")
			}
			if stats := next.SessionStats(); stats.RequestCount != 1 || stats.TotalTokens != 42 {
				t.Fatal("rebuild lost prior usage")
			}
			if !old.AutoApproveTools() || next.AutoApproveTools() {
				t.Fatal("approval state crossed controllers")
			}
			if err := exec.Run(t.Context(), "next question"); err != nil {
				t.Fatal(err)
			}
			req := mock.Requests()
			wire := append([]provider.Message{host}, tail...)
			if len(req) != 1 || len(req[0].Messages) != len(wire)+1 ||
				!reflect.DeepEqual(req[0].Messages[:len(wire)], wire) {
				t.Fatal("request must contain exactly one fresh host prefix followed by the original conversation")
			}
			if !reflect.DeepEqual(next.History()[:len(want)], want) {
				t.Fatal("request mutated stored checkpoint positions")
			}
		})
	}
}

func TestPromptRebuildDoesNotPromoteLaterSystem(t *testing.T) {
	s := agent.NewSession("")
	s.Add(provider.Message{Role: provider.RoleUser, Content: "fixture"})
	s.Add(provider.Message{Role: provider.RoleSystem, Content: "not a host prefix"})
	ctrl := control.New(control.Options{Executor: agent.New(nil, nil, s, agent.Options{}, event.Discard)})
	defer ctrl.Close()
	carried := []provider.Message{{Role: provider.RoleSystem, Content: "previous role instructions"},
		{Role: provider.RoleUser, Content: "keep"}}
	resumeWithControllerSystem(ctrl, carried, "")
	got := ctrl.History()
	if len(got) != 2 || got[0].Role != provider.RoleSystem || got[0].Content != "" || got[1].Content != "keep" {
		t.Fatal("missing target prefix reused stale instructions or promoted later context")
	}
}

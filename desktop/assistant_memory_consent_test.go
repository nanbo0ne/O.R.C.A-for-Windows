package main

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/nanbo0ne/O.R.C.A-for-Windows/internal/agent"
	"github.com/nanbo0ne/O.R.C.A-for-Windows/internal/config"
	"github.com/nanbo0ne/O.R.C.A-for-Windows/internal/memory"
	"github.com/nanbo0ne/O.R.C.A-for-Windows/internal/provider"
)

func TestAssistantMemoryUnrelatedSaveDoesNotAuthorize(t *testing.T) {
	app, cfg, p := auxiliaryFixture(t)
	root := app.tabs["side"].WorkspaceRoot
	project := config.ProjectConfigPath(root)
	if err := os.MkdirAll(filepath.Dir(project), 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(project, []byte("[desktop]\nassistant_auto_memory_enabled=true\n"), 0600); err != nil {
		t.Fatal(err)
	}
	if err := app.applyConfigOnly(func(c *config.Config) error {
		c.Desktop.Language = "en"
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	got, err := app.GetAssistantMemorySettings()
	if err != nil || got.AssistantAutoMemoryEnabled || !got.AssistantMemoryRecallEnabled || desktopBackgroundChoices().AutoMemory {
		t.Fatalf("unrelated save changed consent or recall: %+v, %v", got, err)
	}
	c := assistantMemoryCandidate{WorkspaceRoot: root, SessionPath: filepath.Join(root, "unapproved.jsonl"), PromptMode: promptModeAssistant, Model: cfg.DefaultModel}
	s := agent.NewSession("")
	s.Add(provider.Message{Role: provider.RoleUser, Content: "synthetic unapproved history"})
	if err := s.Save(c.SessionPath); err != nil {
		t.Fatal(err)
	}
	app.markAssistantMemoryPendingForCandidate(c, true)
	app.startPendingAssistantMemoriesIfIdle()
	if len(loadAssistantMemoryPendingFile().Items) != 0 || app.assistantMemoryTimer != nil || app.assistantMemoryWorkerRunning || len(p.requests) != 0 {
		t.Fatal("an unapproved conversation was scheduled or sent")
	}
}

func TestAssistantMemoryRevocationCancelsActiveStreamAndTimer(t *testing.T) {
	for _, action := range []string{"disable", "clear"} {
		t.Run(action, func(t *testing.T) {
			app, cfg, p := auxiliaryFixture(t)
			c := queueSyntheticMemory(t, app, cfg)
			store := memory.AssistantStoreFor(config.MemoryUserDir(), c.WorkspaceRoot)
			if _, err := store.Save(memory.Memory{Name: "local", Description: "fixture", Body: "synthetic local note"}); err != nil {
				t.Fatal(err)
			}
			app.schedulePendingAssistantMemories()
			key, item, ok := app.claimNextAssistantMemoryPending()
			if !ok {
				t.Fatal("expected an authorized task")
			}
			p.hook = func(ctx context.Context, _ provider.Request) (<-chan provider.Chunk, error) {
				var err error
				if action == "disable" {
					err = app.SetAssistantMemorySettings(AssistantMemorySettings{AssistantMemoryRecallEnabled: true})
				} else {
					err = app.ClearAssistantMemories()
				}
				if err != nil {
					t.Fatal(err)
				}
				if !errors.Is(context.Cause(ctx), errAssistantMemoryNotAuthorized) {
					t.Fatal("live provider did not receive cancellation")
				}
				return nil, ctx.Err()
			}
			err := app.processAssistantMemoryItem(&item)
			app.finishAssistantMemoryPending(key, item, err)
			if !errors.Is(err, errAssistantMemoryNotAuthorized) || len(p.requests) != 1 || app.hasRunnableAssistantMemoryPending() || app.assistantMemoryTimer != nil {
				t.Fatalf("revoked work was accepted, queued or retried: %v", err)
			}
			if _, ok := assistantMemoryStreams.Load(app); ok {
				t.Fatal("finished request retained a cancellation handle")
			}
			if store.Exists("local") != (action == "disable") || desktopBackgroundChoices().AutoMemory != (action == "clear") {
				t.Fatal("disabling and clearing must not overwrite each other's preferences or data")
			}
		})
	}
}

func TestAssistantMemoryOptInStartsAfterOpenTabHistory(t *testing.T) {
	app, cfg, p := auxiliaryFixture(t)
	c := queueSyntheticMemory(t, app, cfg)
	tab := app.tabs["side"]
	tab.SessionPath, tab.TopicID, tab.promptMode = c.SessionPath, c.TopicID, c.PromptMode
	setEnabled := func(enabled bool) {
		t.Helper()
		if err := app.SetAssistantMemorySettings(AssistantMemorySettings{AssistantAutoMemoryEnabled: enabled, AssistantMemoryRecallEnabled: true}); err != nil {
			t.Fatal(err)
		}
	}
	appendMessage := func(text string) {
		t.Helper()
		s, err := agent.LoadSession(c.SessionPath)
		if err != nil {
			t.Fatal(err)
		}
		s.Add(provider.Message{Role: provider.RoleUser, Content: text})
		if err := s.Save(c.SessionPath); err != nil {
			t.Fatal(err)
		}
		app.markAssistantMemoryPendingForCandidate(c, false)
	}
	setEnabled(false)
	appendMessage("during opt-out")
	setEnabled(true)
	if app.hasRunnableAssistantMemoryPending() {
		t.Fatal("enabling revived prior history")
	}
	appendMessage("newly authorized")
	_, item, ok := app.claimNextAssistantMemoryPending()
	if !ok {
		t.Fatal("new authorized message was not queued")
	}
	if err := app.processAssistantMemoryItem(&item); err != nil || len(p.requests) != 1 {
		t.Fatalf("explicit opt-in did not work: %v", err)
	}
	text := p.requests[0].Messages[1].Content
	if strings.Contains(text, "first synthetic message") || strings.Contains(text, "during opt-out") || !strings.Contains(text, "newly authorized") {
		t.Fatal("request crossed the opt-in boundary")
	}
}

func TestAssistantMemoryDamagedCursorBlocksReplay(t *testing.T) {
	app, cfg, p := auxiliaryFixture(t)
	c := queueSyntheticMemory(t, app, cfg)
	path := assistantMemoryStatePath()
	if filepath.Dir(path) != filepath.Dir(config.UserConfigPath()) {
		t.Fatal("pending queue escaped its isolated profile")
	}
	const damaged = `{"items":{`
	if err := os.WriteFile(path, []byte(damaged), 0600); err != nil {
		t.Fatal(err)
	}
	app.markAssistantMemoryPendingForCandidate(c, true)
	if _, _, ok := app.claimNextAssistantMemoryPending(); ok || app.assistantMemoryTimer != nil || len(p.requests) != 0 {
		t.Fatal("damaged cursor caused replay")
	}
	if err := cfg.SetDesktopAssistantAutoMemory(false); err != nil {
		t.Fatal(err)
	}
	if err := cfg.SaveTo(config.UserConfigPath()); err != nil {
		t.Fatal(err)
	}
	if err := app.SetAssistantMemorySettings(AssistantMemorySettings{AssistantAutoMemoryEnabled: true}); err == nil || desktopBackgroundChoices().AutoMemory {
		t.Fatal("opt-in was persisted without a trustworthy queue boundary")
	}
	if b, err := os.ReadFile(path); err != nil || string(b) != damaged {
		t.Fatal("unreadable queue was overwritten")
	}
}

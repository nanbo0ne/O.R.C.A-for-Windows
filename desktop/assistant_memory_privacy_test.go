package main

import (
	"context"
	"errors"
	"path/filepath"
	"strings"
	"testing"

	"github.com/nanbo0ne/O.R.C.A-for-Windows/internal/agent"
	"github.com/nanbo0ne/O.R.C.A-for-Windows/internal/config"
	"github.com/nanbo0ne/O.R.C.A-for-Windows/internal/provider"
)

func queueSyntheticMemory(t *testing.T, app *App, cfg *config.Config) assistantMemoryCandidate {
	t.Helper()
	if err := cfg.SetDesktopAssistantAutoMemory(true); err != nil {
		t.Fatal(err)
	}
	if err := cfg.SaveTo(config.UserConfigPath()); err != nil {
		t.Fatal(err)
	}
	root := app.tabs["side"].WorkspaceRoot
	c := assistantMemoryCandidate{SessionPath: filepath.Join(root, "synthetic.jsonl"), WorkspaceRoot: root,
		TopicID: "synthetic-topic", PromptMode: promptModeAssistant, Model: cfg.DefaultModel}
	s := agent.NewSession("")
	s.Add(provider.Message{Role: provider.RoleUser, Content: "first synthetic message"})
	if err := s.Save(c.SessionPath); err != nil {
		t.Fatal(err)
	}
	app.markAssistantMemoryPendingForCandidate(c, false)
	if !app.hasRunnableAssistantMemoryPending() {
		t.Fatal("explicitly enabled synthetic memory task did not queue")
	}
	return c
}

func TestAssistantMemoryRechecksPermissionAndSourceAtClaim(t *testing.T) {
	for _, mode := range []string{"disabled", "revoked", "unbound", "endpoint", "bare"} {
		t.Run(mode, func(t *testing.T) {
			app, cfg, p := auxiliaryFixture(t)
			c := queueSyntheticMemory(t, app, cfg)
			f := loadAssistantMemoryPendingFile()
			item := f.Items[c.SessionPath]
			switch mode {
			case "disabled":
				_ = cfg.SetDesktopAssistantAutoMemory(false)
			case "revoked":
				cfg.Providers[0].APIKeyEnv = "SYNTHETIC_REMOVED"
			case "unbound":
				item.SourceID = ""
			case "endpoint":
				cfg.Providers[0].BaseURL = "https://changed.invalid/v1"
			case "bare":
				item.Model = "model"
			}
			f.Items[c.SessionPath] = item
			if err := saveAssistantMemoryPendingFile(f); err != nil {
				t.Fatal(err)
			}
			if err := cfg.SaveTo(config.UserConfigPath()); err != nil {
				t.Fatal(err)
			}
			if _, _, ok := app.claimNextAssistantMemoryPending(); ok || app.hasRunnableAssistantMemoryPending() || len(p.requests) != 0 {
				t.Fatal("stale memory work claimed or left runnable")
			}
		})
	}
}

func TestAssistantMemoryDisableAfterClaimStopsDispatchAndRetry(t *testing.T) {
	app, cfg, p := auxiliaryFixture(t)
	queueSyntheticMemory(t, app, cfg)
	key, item, ok := app.claimNextAssistantMemoryPending()
	if !ok {
		t.Fatal("missing task")
	}
	for _, enabled := range []bool{false, true} {
		if err := app.SetAssistantMemorySettings(AssistantMemorySettings{AssistantAutoMemoryEnabled: enabled, AssistantMemoryRecallEnabled: true}); err != nil {
			t.Fatal(err)
		}
		_, err := app.generateAssistantMemoryUpdates(item, nil)
		if !errors.Is(err, errAssistantMemoryNotAuthorized) || len(p.requests) != 0 {
			t.Fatal("previously claimed work was dispatched")
		}
		app.finishAssistantMemoryPending(key, item, err)
		if got := loadAssistantMemoryPendingFile().Items[key]; got.Status != "ignored" || got.LastProcessedMessages != 1 || app.hasRunnableAssistantMemoryPending() {
			t.Fatal("old task revived after consent changed")
		}
	}
}

func TestAssistantMemoryRechecksAtStreamBoundary(t *testing.T) {
	for _, mode := range []string{"off", "endpoint"} {
		t.Run(mode, func(t *testing.T) {
			app, cfg, p := auxiliaryFixture(t)
			cfg.Providers[0].Kind += "-before-stream"
			constructed := false
			provider.Register(cfg.Providers[0].Kind, func(provider.Config) (provider.Provider, error) {
				// Persist a change after provider resolution without touching
				// the in-memory worker or its pending marker.
				constructed = true
				if mode == "off" {
					_ = cfg.SetDesktopAssistantAutoMemory(false)
				} else {
					cfg.Providers[0].BaseURL = "https://changed.invalid/v1"
				}
				return p, cfg.SaveTo(config.UserConfigPath())
			})
			queueSyntheticMemory(t, app, cfg)
			key, item, ok := app.claimNextAssistantMemoryPending()
			if !ok {
				t.Fatal("missing task")
			}
			err := app.processAssistantMemoryItem(&item)
			if !constructed || !errors.Is(err, errAssistantMemoryNotAuthorized) || len(p.requests) != 0 {
				t.Fatalf("dispatch not stopped between provider construction and stream: %v", err)
			}
			app.finishAssistantMemoryPending(key, item, err)
			if got := loadAssistantMemoryPendingFile().Items[key]; got.Status != "ignored" || got.RetryCount != 0 {
				t.Fatal("revoked request left retryable")
			}
		})
	}
}

func TestAssistantMemorySourceChangeDoesNotRebindHistory(t *testing.T) {
	app, cfg, p := auxiliaryFixture(t)
	c := queueSyntheticMemory(t, app, cfg)
	key, old, ok := app.claimNextAssistantMemoryPending()
	if !ok {
		t.Fatal("missing task")
	}
	cfg.Providers[0].BaseURL = "https://new.invalid/v1"
	if err := cfg.SaveTo(config.UserConfigPath()); err != nil {
		t.Fatal(err)
	}
	app.markAssistantMemoryPendingForCandidate(c, false)
	app.finishAssistantMemoryPending(key, old, errors.New("stale failure"))
	got := loadAssistantMemoryPendingFile().Items[key]
	if got.SourceID == old.SourceID || got.LastProcessedMessages != 1 || app.hasRunnableAssistantMemoryPending() || len(p.requests) != 0 {
		t.Fatal("previous provider's history or retry crossed the source change")
	}
}

func TestAssistantMemoryOnlySendsQueuedMessages(t *testing.T) {
	app, cfg, p := auxiliaryFixture(t)
	c := queueSyntheticMemory(t, app, cfg)
	_, item, ok := app.claimNextAssistantMemoryPending()
	if !ok {
		t.Fatal("missing task")
	}
	s, err := agent.LoadSession(c.SessionPath)
	if err != nil {
		t.Fatal(err)
	}
	s.Add(provider.Message{Role: provider.RoleUser, Content: "later-source"})
	if err := s.Save(c.SessionPath); err != nil {
		t.Fatal(err)
	}
	if err := app.processAssistantMemoryItem(&item); err != nil || len(p.requests) != 1 || item.LastProcessedMessages != 1 {
		t.Fatalf("unexpected memory processing: %v", err)
	}
	text := p.requests[0].Messages[1].Content
	if !strings.Contains(text, "first synthetic message") || strings.Contains(text, "later-source") ||
		strings.Contains(text, c.WorkspaceRoot) || strings.Contains(text, c.TopicID) || strings.Contains(text, "Existing assistant memory index") {
		t.Fatal("memory prompt crossed the queued message boundary")
	}
}

func TestAssistantMemoryIgnoresResultAfterDisable(t *testing.T) {
	app, cfg, p := auxiliaryFixture(t)
	queueSyntheticMemory(t, app, cfg)
	_, item, ok := app.claimNextAssistantMemoryPending()
	if !ok {
		t.Fatal("missing task")
	}
	p.hook = func(context.Context, provider.Request) (<-chan provider.Chunk, error) {
		if err := app.SetAssistantMemorySettings(AssistantMemorySettings{}); err != nil {
			t.Fatal(err)
		}
		ch := make(chan provider.Chunk, 2)
		ch <- provider.Chunk{Type: provider.ChunkText, Text: p.reply}
		ch <- provider.Chunk{Type: provider.ChunkDone}
		close(ch)
		return ch, nil
	}
	if err := app.processAssistantMemoryItem(&item); !errors.Is(err, errAssistantMemoryNotAuthorized) || len(p.requests) != 1 {
		t.Fatalf("late reply accepted or replayed: %v", err)
	}
}

func TestAssistantMemoryRequeueDuringStreamSkipsCompletedPrefix(t *testing.T) {
	app, cfg, p := auxiliaryFixture(t)
	c := queueSyntheticMemory(t, app, cfg)
	key, item, ok := app.claimNextAssistantMemoryPending()
	if !ok {
		t.Fatal("missing task")
	}
	p.hook = func(context.Context, provider.Request) (<-chan provider.Chunk, error) {
		s, err := agent.LoadSession(c.SessionPath)
		if err != nil {
			t.Fatal(err)
		}
		s.Add(provider.Message{Role: provider.RoleUser, Content: "second synthetic message"})
		if err := s.Save(c.SessionPath); err != nil {
			t.Fatal(err)
		}
		app.markAssistantMemoryPendingForCandidate(c, false)
		ch := make(chan provider.Chunk, 2)
		ch <- provider.Chunk{Type: provider.ChunkText, Text: p.reply}
		ch <- provider.Chunk{Type: provider.ChunkDone}
		close(ch)
		return ch, nil
	}
	err := app.processAssistantMemoryItem(&item)
	app.finishAssistantMemoryPending(key, item, err)
	p.hook = nil
	_, next, ok := app.claimNextAssistantMemoryPending()
	if !ok || next.LastProcessedMessages != 1 || next.LastQueuedMessages != 2 {
		t.Fatal("same-source requeue lost its cursor")
	}
	if err := app.processAssistantMemoryItem(&next); err != nil || len(p.requests) != 2 {
		t.Fatalf("incremental request failed: %v", err)
	}
	text := p.requests[1].Messages[1].Content
	if strings.Contains(text, "first synthetic message") || !strings.Contains(text, "second synthetic message") {
		t.Fatal("duplicate or missing message after requeue")
	}
}

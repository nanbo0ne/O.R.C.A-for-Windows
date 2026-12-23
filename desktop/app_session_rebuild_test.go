package main

import (
	"bytes"
	"errors"
	"os"
	"path/filepath"
	"reflect"
	"testing"

	"github.com/nanbo0ne/O.R.C.A-for-Windows/internal/agent"
	"github.com/nanbo0ne/O.R.C.A-for-Windows/internal/event"
	"github.com/nanbo0ne/O.R.C.A-for-Windows/internal/provider"
)

func TestCarriedRebuildPreservesTimelineAndCanAppend(t *testing.T) {
	path := filepath.Join(t.TempDir(), "synthetic.jsonl")
	original := displayFixture()
	original.RecordUsageEvent(event.Event{Kind: event.TurnStarted, TurnID: "first"})
	if err := original.Save(path); err != nil {
		t.Fatal(err)
	}
	ctrl := carryingController(original.Snapshot(), path)
	defer ctrl.Close()
	if !reflect.DeepEqual(ctrl.DisplayHistory(), original.DisplaySnapshot()) {
		t.Fatal("rebuilt context lost archived display entries or stable IDs")
	}
	next := ctrl.SessionWithContext(ctrl.History())
	next.Add(provider.Message{Role: provider.RoleUser, Content: "after rebuild"})
	ctrl.Resume(next, path)
	if err := ctrl.Snapshot(); err != nil {
		t.Fatal(err)
	}
	got, err := agent.LoadSession(path)
	if err != nil {
		t.Fatal(err)
	}
	if got.ConversationID() != original.ConversationID() || got.UsageStats().TurnCount != 1 ||
		!reflect.DeepEqual(got.Snapshot(), next.Snapshot()) || !reflect.DeepEqual(got.DisplaySnapshot(), next.DisplaySnapshot()) {
		t.Fatal("append did not preserve identity, usage, messages and display history")
	}
}

func TestCarriedRebuildConcurrentSnapshots(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "synthetic.jsonl")
	original := displayFixture()
	if err := original.Save(path); err != nil {
		t.Fatal(err)
	}
	type result struct {
		text string
		err  error
	}
	start := make(chan struct{})
	done := make(chan result, 2)
	for _, text := range []string{"left", "right"} {
		ctrl := carryingController(original.Snapshot(), path)
		t.Cleanup(ctrl.Close)
		next := ctrl.SessionWithContext(ctrl.History())
		next.Add(provider.Message{Role: provider.RoleUser, Content: text})
		ctrl.Resume(next, path)
		go func() {
			<-start
			done <- result{text, ctrl.SnapshotActivity()}
		}()
	}
	close(start)
	winner, loser := <-done, <-done
	if winner.err != nil {
		winner, loser = loser, winner
	}
	if winner.err != nil || !errors.Is(loser.err, agent.ErrSessionConflict) {
		t.Fatalf("expected one commit and one conflict: %v / %v", winner.err, loser.err)
	}
	copies, err := filepath.Glob(filepath.Join(dir, ".session.*.tmp"))
	if err != nil || len(copies) != 1 {
		t.Fatalf("expected one recovery copy: %v %v", copies, err)
	}
	for file, want := range map[string]string{path: winner.text, copies[0]: loser.text} {
		s, err := agent.LoadSession(file)
		if err != nil {
			t.Fatal(err)
		}
		expected := append(original.Snapshot(), provider.Message{Role: provider.RoleUser, Content: want})
		if !reflect.DeepEqual(s.Snapshot(), expected) || s.ConversationID() != original.ConversationID() {
			t.Fatalf("wrong history or identity for %s", want)
		}
	}
}

func TestCarriedRebuildRejectsStaleSnapshot(t *testing.T) {
	for _, change := range []string{"same-tail-before", "usage-after", "created-after"} {
		t.Run(change, func(t *testing.T) {
			dir := t.TempDir()
			path := filepath.Join(dir, "synthetic.jsonl")
			s := agent.NewSession("system")
			s.Add(provider.Message{Role: provider.RoleUser, Content: "original"})
			s.Add(provider.Message{Role: provider.RoleAssistant, Content: "same tail"})
			carried := s.Snapshot()
			if change == "same-tail-before" {
				edited := s.Snapshot()
				edited[1].Content = "external edit"
				s.Replace(edited)
			}
			if change != "created-after" {
				if err := s.Save(path); err != nil {
					t.Fatal(err)
				}
			}
			ctrl := carryingController(carried, path)
			defer ctrl.Close()
			if change == "usage-after" {
				s.RecordUsageEvent(event.Event{Kind: event.TurnStarted, TurnID: "external"})
			}
			if change != "same-tail-before" {
				if err := s.Save(path); err != nil {
					t.Fatal(err)
				}
			}
			before, err := os.ReadFile(path)
			if err != nil {
				t.Fatal(err)
			}
			if err := ctrl.Snapshot(); !errors.Is(err, agent.ErrSessionConflict) {
				t.Fatalf("expected stale snapshot rejection, got %v", err)
			}
			if after, err := os.ReadFile(path); err != nil || !bytes.Equal(before, after) {
				t.Fatalf("original changed on conflict: %v", err)
			}
			copies, err := filepath.Glob(filepath.Join(dir, ".session.*.tmp"))
			if err != nil || len(copies) != 1 {
				t.Fatalf("expected one recovery copy: %v %v", copies, err)
			}
			recovery, err := agent.LoadSession(copies[0])
			if err != nil || !reflect.DeepEqual(recovery.Snapshot(), carried) {
				t.Fatalf("recovery copy did not retain original messages: %v", err)
			}
		})
	}
}

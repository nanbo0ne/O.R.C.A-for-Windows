package agent

import (
	"path/filepath"
	"testing"

	"github.com/nanbo0ne/O.R.C.A-for-Windows/internal/provider"
)

func TestContextCompositionSources(t *testing.T) {
	got := estimateComposition(provider.PromptBytes{System: 8, Tools: 20, User: 12, Assistant: 2, Reasoning: 24, Tool: 44, Other: 1})
	want := ContextComposition{System: 2, Tools: 5, User: 3, Assistant: 1, Reasoning: 6, Tool: 11, Other: 1}
	if *got != want || estimateComposition(provider.PromptBytes{}) != nil {
		t.Fatalf("got %+v, want %+v", got, want)
	}
}

func TestContextCompositionReload(t *testing.T) {
	s := NewSession("synthetic")
	path := filepath.Join(t.TempDir(), "synthetic.jsonl")
	reload := func() {
		t.Helper()
		if err := s.Save(path); err != nil {
			t.Fatal(err)
		}
		var err error
		s, err = LoadSession(path)
		if err != nil {
			t.Fatal(err)
		}
	}
	s.RecordRequest(RequestReceipt{ID: "legacy", Context: true, Usage: &provider.Usage{PromptTokens: 100}})
	reload()
	if s.ContextComposition("") != nil {
		t.Fatal("invented legacy composition")
	}
	want := ContextComposition{System: 2, Tools: 30, Tool: 7, User: 3}
	s.RecordRequest(RequestReceipt{ID: "main", Context: true, Usage: &provider.Usage{PromptTokens: 42}, Composition: &want})
	s.RecordRequest(RequestReceipt{ID: "aux", Usage: &provider.Usage{PromptTokens: 500}})
	reload()
	if got := s.ContextComposition(""); got == nil || *got != want {
		t.Fatalf("restored %+v", got)
	}
}

func TestContextCompositionLatestOnly(t *testing.T) {
	s := NewSession("")
	old := RequestReceipt{ID: "old", Context: true, Usage: &provider.Usage{PromptTokens: 99}, Composition: &ContextComposition{User: 99}}
	s.RecordRequest(old)
	s.RecordRequest(RequestReceipt{ID: "new"})
	s.RecordRequest(RequestReceipt{ID: "new", Context: true, Usage: &provider.Usage{PromptTokens: 2}, Composition: &ContextComposition{User: 2}})
	s.RecordRequest(RequestReceipt{ID: "new", Usage: &provider.Usage{PromptTokens: 2}})
	s.RecordRequest(old)
	s.RecordRequest(RequestReceipt{ID: "aux", Usage: &provider.Usage{PromptTokens: 500}})
	if s.ContextComposition("aux") != nil || s.ContextComposition("old") != nil {
		t.Fatal("unrelated receipt")
	}
	got := s.ContextComposition("new")
	if got == nil || got.User != 2 {
		t.Fatalf("latest: %+v", got)
	}
	got.User = 0
	if s.ContextComposition("").User != 2 {
		t.Fatal("mutable snapshot")
	}
	s.Replace([]provider.Message{{Role: provider.RoleSystem, Content: "changed"}})
	if s.ContextComposition("") != nil {
		t.Fatal("stale after rewrite")
	}
}

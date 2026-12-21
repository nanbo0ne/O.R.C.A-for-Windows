package main

import (
	"encoding/json"
	"testing"

	"github.com/nanbo0ne/O.R.C.A-for-Windows/internal/agent"
)

func TestContextCompositionJSON(t *testing.T) {
	c := &agent.ContextComposition{Tool: 7}
	for _, payload := range []any{ContextInfo{Composition: c}, ContextPanelInfo{Composition: c}, wireUsage{Composition: c}} {
		b, err := json.Marshal(payload)
		var got struct {
			Composition map[string]int `json:"composition"`
		}
		if err != nil || json.Unmarshal(b, &got) != nil || len(got.Composition) != 7 || got.Composition["tool"] != 7 {
			t.Fatalf("%T: %s %v", payload, b, err)
		}
	}
}

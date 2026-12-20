//go:build windows && production && browserui

package main

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"
	"testing"

	"github.com/nanbo0ne/O.R.C.A-for-Windows/internal/provider"
)

// Use the real provider and real browser loop. Constrain this opt-in test to
// its two synthetic pages; no tool calls are generated or corrected here.
func guardedLocalSearch(t *testing.T, live provider.Provider, tabID, source, destination, query string, navigation, typing, submission *int, verified *bool) provider.Provider {
	requests := 0
	structured := requiresBrowserToolChoice(live)
	t.Logf("local catalog structured verification=%t", structured)
	guard := &controlTestProvider{stream: func(ctx context.Context, r provider.Request) (<-chan provider.Chunk, error) {
		requests++
		if requests > 10 {
			return nil, fmt.Errorf("local model exceeded fixture request budget")
		}
		p := syntheticBrowserPage(r)
		probe := len(r.Tools) == 1 && r.Tools[0].Name == "browser_capability_check"
		if !probe && (p.TabID != tabID || (p.URL != source && p.URL != destination)) {
			return nil, fmt.Errorf("unexpected observation outside the local test pages")
		}
		verdict := len(r.Tools) == 1 && r.Tools[0].Name == browserVerdictSchema.Name
		if len(r.Tools) == 0 || verdict {
			if verdict != structured {
				return nil, fmt.Errorf("unexpected verification contract")
			}
			*verified = p.URL == destination && strings.Contains(p.Text, "Result 1: "+query) && !strings.Contains(p.Text, "Result 2:")
			if !*verified {
				return nil, fmt.Errorf("independent native result check failed")
			}
		}
		text, calls, err := collectBrowserRequest(ctx, live, r)
		if err != nil {
			return nil, err
		}
		t.Logf("local provider request=%d structured_calls=%d native_result=%t", requests, len(calls), *verified)
		if len(calls) == 0 {
			return controlChunks(provider.Chunk{Type: provider.ChunkText, Text: text}), nil
		}
		call := calls[0]
		switch call.Name {
		case "browser_verdict":
			if !verdict {
				return nil, fmt.Errorf("verdict not requested")
			}
		case "browser_capability_check", "browser_complete", "browser_escalate":
		case "browser_action":
			var a browserActionInput
			if json.Unmarshal([]byte(call.Arguments), &a) != nil {
				return nil, fmt.Errorf("invalid action JSON")
			}
			switch a.Kind {
			case "navigate":
				if a.URL != destination || p.URL != source || *navigation > 0 {
					return nil, fmt.Errorf("out-of-scope or duplicate navigation")
				}
				*navigation++
			case "type":
				if p.URL != destination || a.Text != query || *typing > 0 {
					return nil, fmt.Errorf("unexpected text input")
				}
				*typing++
			case "click":
				ok := false
				for _, e := range p.Elements {
					if e.ID == a.ElementID && e.Role == "button" && e.Name == "提交" {
						ok = true
					}
				}
				if p.URL != destination || !ok || *submission > 0 {
					return nil, fmt.Errorf("unexpected click")
				}
				*submission++
			case "wait", "waitfor":
			default:
				return nil, fmt.Errorf("action is outside the synthetic navigate/type/click test")
			}
			t.Logf("model proposal: navigation=%d input=%d click=%d", *navigation, *typing, *submission)
		default:
			return nil, fmt.Errorf("unexpected fixture tool")
		}
		return controlChunks(provider.Chunk{Type: provider.ChunkText, Text: text},
			provider.Chunk{Type: provider.ChunkToolCall, ToolCall: &call}), nil
	}}
	if structured {
		return &structuredVerdictProvider{guard}
	}
	return guard
}

//go:build windows && production && browserui

package main

import (
	"context"
	"fmt"
	"os"
	"strings"
	"sync"
	"testing"

	"github.com/nanbo0ne/O.R.C.A-for-Windows/internal/provider"
)

func liveComposerEnabled() bool {
	return os.Getenv("ORCA_QA_BROWSER_COMPOSER") == "1" && os.Getenv("ORCA_QA_MODEL_URL") != ""
}

// Pass the fixture's actual tool menu, but never forward the desktop's system
// prompt, profile or other chat history. A proposal outside this one local
// button fails the test before the runtime can execute it.
func guardedComposerModel(t *testing.T, live provider.Provider, address string) provider.Provider {
	const goal = " 并点击一次 Test click，告诉我计数。"
	prompt := "使用侧边浏览器打开 " + address + goal
	var mu sync.Mutex
	var chosen provider.ToolCall
	var clicked, verified, replied bool
	requests := 0
	t.Cleanup(func() {
		mu.Lock()
		defer mu.Unlock()
		if !replied || !clicked || !verified {
			t.Errorf("incomplete live composer path: clicked=%t verified=%t replied=%t", clicked, verified, replied)
		}
	})
	p := &controlTestProvider{stream: func(ctx context.Context, r provider.Request) (<-chan provider.Chunk, error) {
		mu.Lock()
		defer mu.Unlock()
		if len(r.Messages) == 0 || requests >= 10 || replied {
			return nil, fmt.Errorf("unexpected composer fixture request")
		}
		parent := false
		for _, tool := range r.Tools {
			if tool.Name == "browser_task" {
				parent = true
				break
			}
		}
		requests++
		if parent {
			messages := []provider.Message{{Role: provider.RoleUser, Content: prompt}}
			if chosen.ID == "" {
				last := r.Messages[len(r.Messages)-1]
				if last.Role != provider.RoleUser || !strings.Contains(last.Content, prompt) {
					return nil, fmt.Errorf("unexpected composer input")
				}
			} else {
				var result string
				for _, m := range r.Messages {
					if m.Role == provider.RoleTool && m.ToolCallID == chosen.ID {
						result = m.Content
					}
				}
				if !verified || !clicked || result == "" {
					return nil, fmt.Errorf("missing verified browser tool result")
				}
				messages = append(messages, provider.Message{Role: provider.RoleAssistant, ToolCalls: []provider.ToolCall{chosen}},
					provider.Message{Role: provider.RoleTool, ToolCallID: chosen.ID, Name: chosen.Name, Content: result})
			}
			r = provider.Request{Messages: messages, Tools: r.Tools, MaxTokens: 1200, DisableThinking: true}
		}
		probe := len(r.Tools) == 1 && r.Tools[0].Name == "browser_capability_check"
		verdict := len(r.Tools) == 0 || (len(r.Tools) == 1 && r.Tools[0].Name == browserVerdictSchema.Name)
		page := syntheticBrowserPage(r)
		if !parent && !probe && (chosen.ID == "" || page.URL != address || page.TabID == "") {
			return nil, fmt.Errorf("unexpected composer page")
		}
		observed := clicked && strings.Contains(page.Text, "Click count: 1") && !strings.Contains(page.Text, "Click count: 2")
		if verdict && !observed {
			return nil, fmt.Errorf("missing native click evidence")
		}
		text, calls, err := collectBrowserRequest(ctx, live, r)
		if err != nil {
			return nil, err
		}
		t.Logf("composer model request=%d parent=%t menu=%d calls=%d observed=%t", requests, parent, len(r.Tools), len(calls), observed)
		if len(calls) == 0 {
			switch {
			case parent && verified && (strings.Contains(text, "1") || strings.Contains(text, "一次")):
				replied = true
				t.Logf("composer model returned a count after verified local click")
			case verdict && !requiresBrowserToolChoice(live):
				verified = true
			default:
				return nil, fmt.Errorf("missing expected tool or count")
			}
			return controlChunks(provider.Chunk{Type: provider.ChunkText, Text: text}), nil
		}
		call := calls[0]
		switch {
		case parent && chosen.ID == "" && call.Name == "browser_task" && call.ID != "":
			var task browserTaskInput
			if browserDecode(call.Arguments, &task) != nil || task.URL != address || task.TabID != "" {
				return nil, fmt.Errorf("composer request must be for the isolated URL")
			}
			chosen = call
			t.Logf("composer selected browser_task without a tool hint")
		case probe && call.Name == "browser_capability_check":
		case verdict && call.Name == browserVerdictSchema.Name:
			verified = true
		case !parent && !probe && !verdict && call.Name == "browser_complete" && observed:
		case !parent && !probe && !verdict && call.Name == "browser_action" && !clicked:
			var action browserActionInput
			if browserDecode(call.Arguments, &action) != nil || action.Kind != "click" || action.ElementID == "" {
				return nil, fmt.Errorf("only the local fixture DOM click is permitted")
			}
			for _, e := range page.Elements {
				if e.ID == action.ElementID && e.Role == "button" && e.Name == "Test click" {
					clicked = true
				}
			}
			if !clicked {
				return nil, fmt.Errorf("wrong composer target")
			}
		default:
			return nil, fmt.Errorf("unexpected fixture proposal: %.64s", call.Name)
		}
		return controlChunks(provider.Chunk{Type: provider.ChunkText, Text: text},
			provider.Chunk{Type: provider.ChunkToolCall, ToolCall: &call}), nil
	}}
	if requiresBrowserToolChoice(live) {
		return &structuredVerdictProvider{p}
	}
	return p
}

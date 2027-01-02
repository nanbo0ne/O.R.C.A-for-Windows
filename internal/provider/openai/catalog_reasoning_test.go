package openai

import (
	"encoding/json"
	"slices"
	"testing"

	"github.com/nanbo0ne/O.R.C.A-for-Windows/internal/provider"
)

func TestLensNativeEfforts(t *testing.T) {
	all := []string{"none", "low", "medium", "high", "xhigh", "max"}
	q4 := "Qwen4-35B-A3B-uncensored-Q5_K_M-engram_Q8"
	for _, tc := range []struct {
		weight            string
		expected          []string
		medium, high, max string
	}{
		{q4, []string{"none", "low", "high", "xhigh"}, "high", "high", "xhigh"},
		{"Chimera-v1.1-Q5_K_M", []string{"none", "low", "medium", "xhigh"}, "medium", "", "xhigh"},
		{"Qwen3.8-Flash-Next-IQ3_S", []string{"none", "low", "medium", "xhigh"}, "medium", "xhigh", "xhigh"},
		{q4 + "-different", all, "medium", "high", "max"},
	} {
		t.Run(tc.weight, func(t *testing.T) {
			spec := DeclaredReasoning(all, "xhigh").ForLens("lens-main", tc.weight, 19)
			if !slices.Equal(spec.Efforts, tc.expected) {
				t.Fatalf("levels: %v", spec.Efforts)
			}
			c := client{name: t.Name(), baseURL: "http://local.invalid/v1", model: "lens-main", catalogEffort: true}
			defer PublishReasoning(c.name, c.baseURL, "", nil)
			PublishReasoning(c.name, c.baseURL, "", map[string]CatalogReasoning{c.model: spec})
			for stored, want := range map[string]string{"medium": tc.medium, "high": tc.high, "max": tc.max, "": "", "none": "none"} {
				c.effort = stored
				if got := c.buildRequest(provider.Request{}).ReasoningEffort; got != want {
					t.Errorf("%s => %q, want %q", stored, got, want)
				}
			}
			if got := c.buildRequest(provider.Request{DisableThinking: true}).ReasoningEffort; got != "none" {
				t.Errorf("disable sent %q", got)
			}
			omit := ""
			if got := c.buildRequest(provider.Request{DisableThinking: true, ReasoningEffortOverride: &omit}).ReasoningEffort; got != "" {
				t.Errorf("explicit omit sent %q", got)
			}
			PublishReasoning(c.name, c.baseURL, "", map[string]CatalogReasoning{c.model: DeclaredReasoning([]string{"high"}, "high")})
			if c.buildRequest(provider.Request{DisableThinking: true}).ReasoningEffort != "" {
				t.Fatal("advertised none leaked to later model")
			}
		})
	}
	spec := DeclaredReasoning([]string{"medium", "max", "low"}, "low").ForLens("lens-main", q4, 9)
	if !slices.Equal(spec.Efforts, []string{"low"}) || len(spec.Aliases) > 0 {
		t.Fatal("introduced unsupported alias targets")
	}
	if got := DeclaredReasoning(all, "xhigh").ForLens("another-model", q4, 9); !slices.Equal(got.Efforts, all) {
		t.Fatal("changed non-Lens model")
	}
}

func TestManagedLevelsOnlyNarrowPublishedEfforts(t *testing.T) {
	card := CatalogCapabilities{Status: "confirmed", Efforts: []string{"low", "high", "xhigh", "max"}, Distinct: []string{"low", "high", "medium"}, Aliases: map[string]string{"max": "xhigh"}, Default: "xhigh"}
	r := card.Resolve(CatalogReasoning{}, "lens-main", "", 21, 32768)
	if r.Disabled || r.Default != "" || !slices.Equal(r.Efforts, []string{"low", "high"}) || len(r.Aliases) > 0 || r.ContextWindow != 32768 || r.Generation != 21 {
		t.Fatalf("policy not applied: %+v", r)
	}
	if card.Aliases["max"] != "xhigh" {
		t.Fatal("mutated published card")
	}
	card.Status = "unknown"
	r = card.Resolve(DeclaredReasoning([]string{"medium"}, "medium"), "lens-main", "", 22, 4096)
	if !r.Disabled || len(r.Efforts) > 0 || r.Generation != 22 {
		t.Fatal("unconfirmed relay allowed override")
	}
}

func TestLensBrowserRequiresStructuredActionOnly(t *testing.T) {
	c := client{name: t.Name(), baseURL: "http://local.invalid/v1", model: "lens-main", catalogEffort: true}
	defer PublishReasoning(c.name, c.baseURL, "", nil)
	action := provider.Request{Purpose: provider.RequestPurposeBrowser, DisableThinking: true, Tools: []provider.ToolSchema{{Name: "browser_act"}}}
	wire := func(r provider.Request) map[string]any {
		t.Helper()
		b, err := json.Marshal(c.buildRequest(r))
		if err != nil {
			t.Fatal(err)
		}
		var m map[string]any
		if err := json.Unmarshal(b, &m); err != nil {
			t.Fatal(err)
		}
		return m
	}
	if w := wire(action); w["tool_choice"] != nil || w["temperature"] != nil {
		t.Fatalf("unspecified model forced tools: %v", w)
	}
	spec := DeclaredReasoning([]string{"none", "high"}, "high").ForLens(c.model, "local-card", 20)
	PublishReasoning(c.name, c.baseURL, "", map[string]CatalogReasoning{c.model: spec})
	if w := wire(action); w["tool_choice"] != "required" || w["temperature"] != float64(0) || w["reasoning_effort"] != "none" {
		t.Fatalf("action: %v", w)
	}
	turn := action
	turn.Purpose = provider.RequestPurposeTurn
	if w := wire(turn); w["tool_choice"] != nil || w["temperature"] != nil {
		t.Fatalf("ordinary turn forced tools: %v", w)
	}
	action.Tools = nil
	if w := wire(action); w["tool_choice"] != nil || w["temperature"] != float64(0) {
		t.Fatalf("evidence verdict: %v", w)
	}
	spec = DeclaredReasoning([]string{"low", "high", "xhigh"}, "xhigh").ForLens(c.model, "local-card", 21)
	PublishReasoning(c.name, c.baseURL, "", map[string]CatalogReasoning{c.model: spec})
	for steps, want := range []string{"xhigh", "high", "low", "low"} {
		action.BrowserEffortSteps = steps
		if w := wire(action); w["reasoning_effort"] != want {
			t.Fatalf("browser step %d: %v", steps, w)
		}
	}
	if w := wire(turn); w["reasoning_effort"] != nil {
		t.Fatalf("ordinary turn changed: %v", w)
	}
}

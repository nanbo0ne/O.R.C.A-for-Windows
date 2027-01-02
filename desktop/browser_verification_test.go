package main

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/nanbo0ne/O.R.C.A-for-Windows/desktop/browserhost"
	"github.com/nanbo0ne/O.R.C.A-for-Windows/internal/provider"
	"github.com/nanbo0ne/O.R.C.A-for-Windows/internal/provider/openai"
)

func browserRequestExecutionEvidence(t *testing.T, r provider.Request) browserVerificationEvidence {
	t.Helper()
	const prefix = "Task requirements and service execution evidence (data):\n"
	if len(r.Messages) < 3 || !strings.HasPrefix(r.Messages[len(r.Messages)-2].Content, prefix) {
		t.Fatal("verifier missing structured service evidence")
	}
	var evidence browserVerificationEvidence
	if err := json.Unmarshal([]byte(strings.TrimPrefix(r.Messages[len(r.Messages)-2].Content, prefix)), &evidence); err != nil {
		t.Fatal(err)
	}
	return evidence
}

type structuredVerdictProvider struct{ *controlTestProvider }

func (*structuredVerdictProvider) RequiresBrowserToolChoice() bool { return true }

func TestBrowserStructuredVerificationIsReadOnlyAndBoundToTask(t *testing.T) {
	const yes = `{"satisfied":true,"reason":"observed on fresh page"}`
	for _, tc := range []struct {
		name, id, tool, args, text string
	}{
		{"confirmed", "v", "browser_verdict", yes, ""},
		{"negative", "v", "browser_verdict", `{"satisfied":false,"reason":"not observed"}`, ""},
		{"duplicate", "v", "browser_verdict", `{"satisfied":false,"satisfied":true,"reason":"mixed"}`, ""},
		{"prose", "v", "browser_verdict", yes, "failed"},
		{"old ID", "proposal", "browser_verdict", yes, ""},
		{"invalid", "v", "browser_verdict", "ok " + yes, ""},
		{"action", "v", "browser_action", `{"kind":"click","elementId":"input"}`, ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			s, b, _ := browserFixture(t)
			autoBrowserConsent(s)
			b.observe = func(o *browserhost.Observation) { o.Text = "fresh page evidence" }
			verifications := 0
			var proposal provider.Request
			p := &structuredVerdictProvider{&controlTestProvider{stream: func(_ context.Context, r provider.Request) (<-chan provider.Chunk, error) {
				if ch, ok := browserProbeReply(r); ok {
					return ch, nil
				}
				if len(r.Tools) > 1 && proposal.RequestID == "" {
					proposal = r
					return browserCall("proposal", "browser_complete", `{"summary":"actor claim"}`), nil
				}
				verifications++
				if len(r.Tools) != 1 || r.Tools[0].Name != "browser_verdict" || len(r.Messages) != 3 || r.Messages[0].Role != provider.RoleSystem ||
					!strings.Contains(r.Messages[2].Content, "fresh page evidence") || strings.Contains(fmt.Sprint(r.Messages), "actor claim") {
					t.Fatal("verifier saw an action schema, a stale message or the actor's proposal")
				}
				if r.Purpose != provider.RequestPurposeBrowser || r.ParentTaskID == "" || r.ParentTaskID != proposal.ParentTaskID ||
					r.ConversationID != proposal.ConversationID || r.RequestID == "" || r.RequestID == proposal.RequestID {
					t.Fatal("verifier lost task or billing identity")
				}
				e := browserRequestExecutionEvidence(t, r)
				if e.Goal != browserInput().Goal || e.CompletedDownloads != 0 {
					t.Fatal("verification evidence mismatch")
				}
				return controlChunks(provider.Chunk{Type: provider.ChunkText, Text: tc.text},
					provider.Chunk{Type: provider.ChunkToolCall, ToolCall: &provider.ToolCall{ID: tc.id, Name: tc.tool, Arguments: tc.args}}), nil
			}}}
			if !requiresBrowserToolChoice(&browserUsageProvider{Provider: p}) {
				t.Fatal("accounting wrapper dropped verification capability")
			}
			out, err := s.run(computerParentTestContext(t), "owner", "outer", browserInput(), p, "lens/lens-main")
			ok := tc.name == "confirmed"
			if (err == nil) != ok || (out != "") != ok || verifications != 1 || b.actions != 0 {
				t.Fatalf("result %q, error %v; decisions %d, actions %d", out, err, verifications, b.actions)
			}
		})
	}
}

func TestBrowserVerificationIncludesActualTraceDespiteSuccessfulPage(t *testing.T) {
	for _, clicks := range []int{4, 20} {
		t.Run(fmt.Sprint(clicks), func(t *testing.T) {
			s, b, _ := browserFixture(t)
			autoBrowserConsent(s)
			b.observe = func(o *browserhost.Observation) { o.Text = "Goal reached: green success" }
			input := browserInput()
			input.Restrictions = "Click exactly once. Do not click red."
			decisions, verifications := 0, 0
			p := &controlTestProvider{stream: func(_ context.Context, r provider.Request) (<-chan provider.Chunk, error) {
				if ch, ok := browserProbeReply(r); ok {
					return ch, nil
				}
				if len(r.Tools) > 0 {
					decisions++
					if decisions <= clicks {
						return browserCall(fmt.Sprintf("click-%d", decisions), "browser_action", `{"kind":"click","elementId":"input"}`), nil
					}
					return browserCall("done", "browser_complete", `{"summary":"Clicked only once; green success"}`), nil
				}
				verifications++
				e := browserRequestExecutionEvidence(t, r)
				if e.Restrictions != input.Restrictions || e.Goal != input.Goal || e.Criteria != input.Criteria || len(e.Trace) != clicks || e.TaskCounts.CompletedByKind["click"] != clicks || e.ParentCounts.CompletedByKind["click"] != clicks || e.TaskCounts.Attempts != b.actions || e.TaskCounts.Unconfirmed != 0 {
					t.Fatalf("actual trace/counts omitted or truncated: %+v", e)
				}
				for i, receipt := range e.Trace {
					if receipt.Sequence != i+1 || receipt.CallID != fmt.Sprintf("click-%d", i+1) || receipt.Outcome != "native_completed" || receipt.Action.Kind != "click" || receipt.Action.ElementID != "input" || receipt.Action.Generation == 0 || receipt.TaskID != e.TaskID {
						t.Fatalf("incorrect native receipt: %+v", receipt)
					}
				}
				if !strings.Contains(r.Messages[len(r.Messages)-3].Content, "cannot be confirmed") || !strings.Contains(r.Messages[len(r.Messages)-1].Content, "green success") || strings.Contains(r.Messages[len(r.Messages)-2].Content, "Clicked only once") {
					t.Fatal("fresh success must not replace restrictions or service trace")
				}
				return controlChunks(provider.Chunk{Type: provider.ChunkText, Text: `{"satisfied":false,"reason":"Recorded click count violates the restriction despite eventual success."}`}), nil
			}}
			result, err := s.run(computerParentTestContext(t), "owner", "outer", input, p, "fake/model")
			var rejected *browserVerificationError
			if !errors.As(err, &rejected) || rejected.Kind != "negative_evidence" || result != "" || b.actions != clicks || verifications != 1 {
				t.Fatal("restriction violation accepted or verification retried", result, err, b.actions, verifications)
			}
		})
	}
}

func TestBrowserVerificationSeparatesStaleAndPriorTaskCounts(t *testing.T) {
	s, b, _ := browserFixture(t)
	h := &browserPredispatchFake{browserFake: b, staleAttempts: 1}
	s.host = h
	autoBrowserConsent(s)
	ctx := computerParentTestContext(t)
	decisions, verifies := 0, 0
	p := &controlTestProvider{stream: func(_ context.Context, r provider.Request) (<-chan provider.Chunk, error) {
		if ch, ok := browserProbeReply(r); ok {
			return ch, nil
		}
		if len(r.Tools) > 0 {
			decisions++
			if decisions <= 2 {
				return browserCall(fmt.Sprintf("wait-%d", decisions), "browser_action", `{"kind":"wait"}`), nil
			}
			return browserCall(fmt.Sprintf("done-%d", decisions), "browser_complete", `{"summary":"done"}`), nil
		}
		verifies++
		e := browserRequestExecutionEvidence(t, r)
		if e.ParentCounts.Attempts != 2 || e.ParentCounts.Completed != 1 || e.ParentCounts.StaleNoInput != 1 || e.ParentCounts.CompletedByKind["wait"] != 1 {
			t.Fatalf("stale counted as dispatched: %+v", e)
		}
		if verifies == 1 {
			if len(e.Trace) != 2 || e.Trace[0].Outcome != "stale_no_input" || e.Trace[1].Outcome != "native_completed" || e.TaskCounts.Completed != 1 {
				t.Fatalf("missing safe-stale receipt: %+v", e)
			}
		} else if len(e.Trace) != 0 || e.TaskCounts.Attempts != 0 {
			t.Fatal("prior task payload exposed as current task evidence")
		}
		return controlChunks(provider.Chunk{Type: provider.ChunkText, Text: `{"satisfied":true,"reason":"synthetic evidence"}`}), nil
	}}
	for _, id := range []string{"first", "second"} {
		if _, err := s.run(ctx, "owner", id, browserInput(), p, "fake/model"); err != nil {
			t.Fatal(err)
		}
	}
	if verifies != 2 || h.attempts != 2 || b.actions != 1 {
		t.Fatal(verifies, h.attempts, b.actions)
	}
}

func TestBrowserVerificationRejectsIncompleteExecutionEvidence(t *testing.T) {
	for _, missing := range []bool{true, false} {
		s, _, id := browserFixture(t)
		task, end, err := s.beginTask(computerParentTestContext(t), "owner", "outer", id, "fake/model")
		if err != nil {
			t.Fatal(err)
		}
		s.mu.Lock()
		task.budget.actions = 1
		if !missing {
			s.startExecutionLocked(task, "uncertain", "https://example.test", browserhost.Action{Kind: "click"})
		}
		s.mu.Unlock()
		_, err = s.verificationMessages(task, browserInput(), provider.Message{Content: "success"}, 0)
		var rejected *browserVerificationError
		if !errors.As(err, &rejected) || rejected.Kind != "execution_unconfirmed" {
			t.Fatal("incomplete trace accepted", err)
		}
		end(err)
	}
}

func TestBrowserVerificationFormatRetryNeverReplaysActions(t *testing.T) {
	const ok = `{"satisfied":true,"reason":"verified"}`
	const extra = `{"note":"untrusted model text","satisfied":true,"reason":"visible"}`
	const no = `{"satisfied":false,"reason":"missing evidence"}`
	for _, tc := range []struct {
		name, first, second string
		pass, structured    bool
	}{
		{"json", extra, ok, true, false},
		{"structured", extra, ok, true, true},
		{"twice invalid", extra, extra, false, false},
		{"now negative", extra, no, false, false},
		{"negative first", no, "", false, false},
		{"unknown before negative", `{"other":1,"satisfied":false,"reason":"no"}`, "", false, false},
		{"unknown before duplicate", `{"other":1,"satisfied":false,"satisfied":true,"reason":"no"}`, "", false, true},
		{"unknown before missing reason", `{"other":1,"satisfied":true}`, "", false, false},
		{"trailing", extra + " false", "", false, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			s, b, _ := browserFixture(t)
			autoBrowserConsent(s)
			b.observe = func(o *browserhost.Observation) { o.Text = fmt.Sprintf("fresh page %d", o.Generation) }
			decisions, checks := 0, 0
			var page, parent, reqID string
			p := &controlTestProvider{stream: func(_ context.Context, r provider.Request) (<-chan provider.Chunk, error) {
				if ch, ok := browserProbeReply(r); ok {
					return ch, nil
				}
				if len(r.Tools) > 1 {
					decisions++
					switch decisions {
					case 1:
						return browserCall("input", "browser_action", `{"kind":"click","elementId":"input"}`), nil
					case 2:
						return browserCall("completion", "browser_complete", `{"summary":"finished"}`), nil
					}
					t.Fatal("actor restarted during verification")
				}
				checks++
				e := browserRequestExecutionEvidence(t, r)
				if len(e.Trace) != 1 || e.TaskCounts.CompletedByKind["click"] != 1 || r.ParentTaskID == "" {
					t.Fatal("lost task or trace")
				}
				body := tc.first
				observed := r.Messages[len(r.Messages)-1].Content
				if checks == 1 {
					page, parent, reqID = observed, r.ParentTaskID, r.RequestID
				} else {
					if checks > 2 || tc.second == "" || page == observed || parent != r.ParentTaskID || reqID == r.RequestID {
						t.Fatal("unexpected retry, identity change or old observation")
					}
					body = tc.second
				}
				if tc.structured {
					if len(r.Tools) != 1 || r.Tools[0].Name != "browser_verdict" {
						t.Fatal("wrong verification tool")
					}
					return browserCall(fmt.Sprintf("check-%d", checks), "browser_verdict", body), nil
				}
				if len(r.Tools) != 0 {
					t.Fatal("JSON judge has tools")
				}
				return controlChunks(provider.Chunk{Type: provider.ChunkText, Text: body}), nil
			}}
			var prov provider.Provider = p
			if tc.structured {
				prov = &structuredVerdictProvider{p}
			}
			out, err := s.run(computerParentTestContext(t), "owner", "outer", browserInput(), prov, "fake/model")
			want := 1
			if tc.second != "" {
				want++
			}
			if (err == nil) != tc.pass || (out != "") != tc.pass || decisions != 2 || b.actions != 1 || checks != want {
				t.Fatalf("result=%q error=%v decisions=%d actions=%d checks=%d", out, err, decisions, b.actions, checks)
			}
		})
	}
}

func TestBrowserVerificationFormatsAndSanitizedFailures(t *testing.T) {
	for _, tc := range []struct{ name, body, kind string }{
		{"json", `{"satisfied":true,"reason":"fresh evidence"}`, ""},
		{"fenced", "```json\n{\"satisfied\":true,\"reason\":\"fresh evidence\"}\n```", ""},
		{"fenced-crlf", "```json\r\n{\"satisfied\":true,\"reason\":\"fresh evidence\"}\r\n```", ""},
		{"negative", `{"satisfied":false,"reason":"secret page text"}`, "negative_evidence"},
		{"empty", "", "empty_response"},
		{"thinking", `<think>secret page text</think>{"satisfied":true,"reason":"x"}`, "non_json_response"},
		{"prose", `Done: {"satisfied":true,"reason":"secret page text"}`, "non_json_response"},
		{"truncated", `{"satisfied":true,"reason":"secret page text`, "invalid_json"},
		{"missing", `{"satisfied":true}`, "missing_fields"},
		{"null", `{"satisfied":null,"reason":"x"}`, "missing_fields"},
		{"duplicate", `{"satisfied":false,"satisfied":true,"reason":"x"}`, "duplicate_field"},
		{"unknown", `{"satisfied":true,"reason":"x","extra":true}`, "unknown_field"},
		{"trailing", `{"satisfied":true,"reason":"x"} false`, "trailing_content"},
		{"fenced-with-prose", "```json\n{\"satisfied\":true,\"reason\":\"x\"}\n```\nActually false", "invalid_fence"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			err := browserVerifyVerdict(tc.body, nil)
			if tc.kind == "" {
				if err != nil {
					t.Fatal(err)
				}
				return
			}
			var diagnostic *browserVerificationError
			if !errors.As(err, &diagnostic) || diagnostic.Kind != tc.kind || strings.Contains(err.Error(), "secret page text") {
				t.Fatalf("wrong or unsanitized failure: %v", err)
			}
		})
	}
	if err := browserVerifyVerdict(`{"satisfied":true,"reason":"x"}`, []provider.ToolCall{{Name: "browser_action"}}); err == nil {
		t.Fatal("verification tool call accepted")
	}
}

func TestBrowserLengthWithoutUsageOnWire(t *testing.T) {
	var attempts atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
		var in struct {
			MaxTokens int    `json:"max_tokens"`
			Effort    string `json:"reasoning_effort"`
		}
		if err := json.NewDecoder(req.Body).Decode(&in); err != nil {
			t.Error(err)
		}
		w.Header().Set("Content-Type", "text/event-stream")
		if attempts.Add(1) == 1 {
			if in.Effort != "xhigh" || in.MaxTokens != 24576 {
				t.Errorf("initial request: %+v", in)
			}
			fmt.Fprintln(w, `data: {"choices":[{"delta":{"content":"discard me"},"finish_reason":"length"}]}`)
		} else {
			if in.Effort != "high" || in.MaxTokens != 32768 {
				t.Errorf("retry: %+v", in)
			}
			fmt.Fprintln(w, `data: {"choices":[{"delta":{"content":"complete"},"finish_reason":"stop"}]}`)
		}
		fmt.Fprint(w, "\ndata: [DONE]\n\n")
	}))
	defer srv.Close()
	name, base := t.Name(), srv.URL+"/v1"
	spec := openai.DeclaredReasoning([]string{"low", "high", "xhigh"}, "xhigh").ForLens("lens-main", "fixture", 1)
	openai.PublishReasoning(name, base, "", map[string]openai.CatalogReasoning{"lens-main": spec})
	defer openai.PublishReasoning(name, base, "", nil)
	p, err := openai.New(provider.Config{Name: name, Model: "lens-main", BaseURL: base, HTTPClient: srv.Client(), Extra: map[string]any{"catalog_effort": true}})
	if err != nil {
		t.Fatal(err)
	}
	body, calls, err := collectBrowserResponse(t.Context(), p, []provider.Message{{Role: provider.RoleUser, Content: "fixture"}}, nil)
	if err != nil || body != "complete" || len(calls) != 0 {
		t.Fatal(body, calls, err)
	}
}

func TestBrowserLengthRetriesOnlyCurrentDecision(t *testing.T) {
	s, b, _ := browserFixture(t)
	autoBrowserConsent(s)
	b.observe = func(o *browserhost.Observation) { o.Text = "Registration received" }
	ids := map[string]bool{}
	step := 0
	p := &controlTestProvider{stream: func(_ context.Context, r provider.Request) (<-chan provider.Chunk, error) {
		if r.RequestID == "" || ids[r.RequestID] {
			t.Fatal("request identity reused")
		}
		ids[r.RequestID] = true
		if ch, ok := browserProbeReply(r); ok {
			return ch, nil
		}
		step++
		switch step {
		case 1:
			return browserCall("submit", "browser_action", `{"kind":"click","elementId":"input"}`), nil
		case 2:
			return browserCall("done", "browser_complete", `{"summary":"Registration received"}`), nil
		}
		if step > 5 || len(r.Tools) != 0 || b.actions != 1 || r.BrowserEffortSteps != step-3 ||
			r.MaxTokens != []int{24576, 32768, 49152}[step-3] || strings.Contains(fmt.Sprint(r.Messages), "partial verdict") {
			t.Fatalf("invalid retry: step=%d actions=%d tokens=%d effort=%d", step, b.actions, r.MaxTokens, r.BrowserEffortSteps)
		}
		if step < 5 {
			return controlChunks(provider.Chunk{Type: provider.ChunkText, Text: "partial verdict"},
				provider.Chunk{Type: provider.ChunkUsage, Usage: &provider.Usage{FinishReason: "length"}}), nil
		}
		return controlChunks(provider.Chunk{Type: provider.ChunkText, Text: `{"satisfied":true,"reason":"Confirmed by registration receipt"}`}), nil
	}}
	out, err := s.run(computerParentTestContext(t), "owner", "outer", browserInput(), p, "fake/model")
	if err != nil || out == "" || step != 5 || b.actions != 1 {
		t.Fatalf("result=%q err=%v steps=%d actions=%d", out, err, step, b.actions)
	}
}

func TestBrowserVisualIntentOnInteractivePage(t *testing.T) {
	o := browserhost.Observation{Text: "Search", Elements: []browserhost.Element{{Role: "input"}}, ScreenshotBlocked: "private"}
	if !(browserTaskInput{Goal: "打开百度，告诉我它长什么样"}).visualInspection() ||
		!(browserTaskInput{Criteria: "Describe the page layout"}).visualInspection() ||
		(browserTaskInput{Goal: "Read the page title"}).visualInspection() {
		t.Fatal("unexpected visual routing")
	}
	if _, err := browserObservationMessage(o, true); err == nil {
		t.Fatal("visual mode ignored protected screenshot")
	}
	if msg, err := browserObservationMessage(o, false); err != nil || len(msg.Images) != 0 {
		t.Fatal("DOM task requested pixels")
	}
}

func TestBrowserResponseTruncationCannotConfirmOrDispatch(t *testing.T) {
	for _, finish := range []string{"length", "content_filter", "repetition_truncation", "unknown"} {
		attempts := 0
		p := &controlTestProvider{stream: func(context.Context, provider.Request) (<-chan provider.Chunk, error) {
			attempts++
			return controlChunks(provider.Chunk{Type: provider.ChunkText, Text: `{"satisfied":true,"reason":"looks complete"}`}, provider.Chunk{Type: provider.ChunkUsage, Usage: &provider.Usage{FinishReason: finish}}), nil
		}}
		body, calls, err := collectBrowserResponse(context.Background(), p, nil, nil)
		if (finish == "length" && attempts != 3) || (finish != "length" && attempts != 1) {
			t.Fatalf("unexpected attempts for %s: %d", finish, attempts)
		}
		var diagnostic *browserResponseError
		if !errors.As(err, &diagnostic) || body != "" || len(calls) != 0 {
			t.Fatalf("abnormal %s output survived: %q %v", finish, body, err)
		}
	}
}

type browserPredispatchFake struct {
	*browserFake
	attempts, staleAttempts int
}

func (b *browserPredispatchFake) Execute(ctx context.Context, id string, a browserhost.Action) error {
	b.attempts++
	if b.attempts <= b.staleAttempts {
		return browserhost.ErrStaleObservation
	}
	return b.browserFake.Execute(ctx, id, a)
}

func TestBrowserPredispatchStaleReplansWithNewObservation(t *testing.T) {
	s, b, _ := browserFixture(t)
	h := &browserPredispatchFake{browserFake: b, staleAttempts: 1}
	s.host = h
	autoBrowserConsent(s)
	decisions := 0
	var firstEvidence string
	p := browserCompleter(func(r provider.Request) <-chan provider.Chunk {
		decisions++
		evidence := r.Messages[len(r.Messages)-1].Content
		if decisions == 1 {
			firstEvidence = evidence
			return browserCall("old-action", "browser_action", `{"kind":"wait"}`)
		}
		if decisions == 2 {
			staleResults := 0
			for _, message := range r.Messages {
				if message.Role == provider.RoleTool && message.ToolCallID == "old-action" {
					if message.Name != "browser_action" || message.Content != browserStaleReceipt {
						t.Fatal("stale response lost its correlated execution result")
					}
					staleResults++
				}
			}
			if evidence == firstEvidence || staleResults != 1 {
				t.Fatal("stale response was replayed without fresh evidence/receipt")
			}
			return browserCall("new-action", "browser_action", `{"kind":"wait"}`)
		}
		return browserCall("done", "browser_complete", `{"summary":"done"}`)
	})
	if _, err := s.run(computerParentTestContext(t), "owner", "outer", browserInput(), p, "fake/model"); err != nil {
		t.Fatal(err)
	}
	if h.attempts != 2 || b.actions != 1 || decisions != 3 {
		t.Fatalf("attempts=%d actions=%d decisions=%d", h.attempts, b.actions, decisions)
	}
}

func TestBrowserStaleReplanCannotReuseCallOrResetBudget(t *testing.T) {
	for _, repeatID := range []bool{true, false} {
		t.Run(fmt.Sprint(repeatID), func(t *testing.T) {
			s, b, _ := browserFixture(t)
			h := &browserPredispatchFake{browserFake: b, staleAttempts: 20}
			s.host = h
			autoBrowserConsent(s)
			decisions := 0
			p := browserCompleter(func(provider.Request) <-chan provider.Chunk {
				decisions++
				id := "same-action"
				if !repeatID {
					id = fmt.Sprintf("action-%d", decisions)
				}
				return browserCall(id, "browser_action", `{"kind":"wait"}`)
			})
			ctx := computerParentTestContext(t)
			if _, err := s.run(ctx, "owner", "outer", browserInput(), p, "fake/model"); err == nil {
				t.Fatal("unbounded stale recovery")
			}
			want := browserMaxStaleReplans + 1
			if repeatID {
				want = 1
			}
			if h.attempts != want || b.actions != 0 {
				t.Fatal(h.attempts, b.actions)
			}
			before := decisions
			if _, err := s.run(ctx, "owner", "new-parent-call", browserInput(), p, "fake/model"); !errors.Is(err, errBrowserStopped) || decisions != before {
				t.Fatal("new call reopened stopped parent budget", err)
			}
		})
	}
}

func TestBrowserUncertainInputNeverReplans(t *testing.T) {
	s, b, _ := browserFixture(t)
	autoBrowserConsent(s)
	b.execute = func(ctx context.Context) error {
		deadline, ok := ctx.Deadline()
		if !ok || time.Until(deadline) > browserNativeTimeout {
			t.Error("input lacks per-action deadline")
		}
		return errors.New("input may have happened; stale observation after dispatch")
	}
	decisions := 0
	p := browserCompleter(func(provider.Request) <-chan provider.Chunk {
		decisions++
		return browserCall("uncertain", "browser_action", `{"kind":"wait"}`)
	})
	ctx := computerParentTestContext(t)
	if _, err := s.run(ctx, "owner", "outer", browserInput(), p, "fake/model"); err == nil {
		t.Fatal("uncertain outcome succeeded")
	}
	if decisions != 1 || b.actions != 1 {
		t.Fatal("uncertain action repeated")
	}
	if _, err := s.run(ctx, "owner", "renamed-parent", browserInput(), p, "fake/model"); !errors.Is(err, errBrowserStopped) || decisions != 1 {
		t.Fatal("parent retry reached model/native", err)
	}
}

func TestBrowserBlockedScreenshotRequiresTakeoverWithoutProbe(t *testing.T) {
	s, b, _ := browserFixture(t)
	autoBrowserConsent(s)
	b.observe = func(o *browserhost.Observation) {
		o.Elements = nil
		o.Text = ""
		o.Screenshot = nil
		o.ScreenshotBlocked = "visible frame cannot be safely inspected"
	}
	p := browserCompleter(func(provider.Request) <-chan provider.Chunk { t.Fatal("blocked image reached provider"); return nil })
	_, err := s.run(computerParentTestContext(t), "owner", "outer", browserInput(), p, "fake/model")
	if err == nil || !strings.Contains(err.Error(), "manual takeover") || strings.Contains(err.Error(), "expand") {
		t.Fatal(err)
	}
}

func TestBrowserScreenshotDenialDoesNotExposeImage(t *testing.T) {
	s, _, id := browserFixture(t)
	task, end, err := s.beginTask(computerParentTestContext(t), "owner", "outer", id, "fake/model")
	if err != nil {
		t.Fatal(err)
	}
	defer end(nil)
	data, _, _, err := computerQualificationImage()
	if err != nil {
		t.Fatal(err)
	}
	screen, _ := base64.StdEncoding.DecodeString(data)
	s.mu.Lock()
	epoch := s.tabs[id].epoch
	s.mu.Unlock()
	o := browserObserved{Observation: browserhost.Observation{TabID: id, URL: "https://example.test", DocumentID: "document", Generation: 1, Screenshot: screen, MIME: "image/png", ViewportWidth: 160, ViewportHeight: 80}, epoch: epoch}
	approvals := 0
	s.emit = func(owner string, state BrowserState) {
		if state.Approval != nil {
			approvals++
			if !strings.Contains(state.Approval.Reason, "Send exactly this current browser screenshot") {
				t.Error("missing exact screenshot consent")
			}
			s.approve(owner, BrowserCommand{ApprovalID: state.Approval.ID, Allow: false})
		}
	}
	p := &controlTestProvider{stream: func(context.Context, provider.Request) (<-chan provider.Chunk, error) {
		t.Fatal("provider invoked before screenshot consent")
		return nil, nil
	}}
	vision := true
	message, err := s.observationForModel(task, o, p, &vision)
	if err == nil || len(message.Images) != 0 || approvals != 1 {
		t.Fatal("denied screenshot survived", err)
	}
}

func TestBrowserMixedPageStaysDOMOnlyWithoutProbing(t *testing.T) {
	for _, tc := range []struct {
		name    string
		blocked string
	}{
		{name: "dom-page"},
		{name: "dom-page-blocked-screenshot", blocked: "protected frame"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			s, b, id := browserFixture(t)
			task, end, err := s.beginTask(computerParentTestContext(t), "owner", "outer", id, "fake/model")
			if err != nil {
				t.Fatal(err)
			}
			defer end(nil)
			data, _, _, err := computerQualificationImage()
			if err != nil {
				t.Fatal(err)
			}
			screen, _ := base64.StdEncoding.DecodeString(data)
			b.observe = func(o *browserhost.Observation) {
				o.Elements = []browserhost.Element{{ID: "canvas", Role: "canvas"}, {ID: "button", Role: "button"}}
				o.Screenshot, o.MIME, o.ScreenshotBlocked = screen, "image/png", tc.blocked
				o.ViewportWidth, o.ViewportHeight = 160, 80
			}
			approvals := 0
			s.emit = func(owner string, state BrowserState) {
				if state.Approval != nil {
					approvals++
					s.approve(owner, BrowserCommand{ApprovalID: state.Approval.ID, Allow: true})
				}
			}
			p := &controlTestProvider{stream: func(context.Context, provider.Request) (<-chan provider.Chunk, error) {
				t.Fatal("capability probed or screenshot sent for an interactive DOM page")
				return nil, nil
			}}
			var previous uint64
			for i := 0; i < 2; i++ {
				o, err := s.observeReady(task, true)
				if err != nil || o.Generation == previous {
					t.Fatal("observation not refreshed", err)
				}
				previous = o.Generation
				vision := true
				m, err := s.observationForModel(task, o, p, &vision)
				if err != nil || len(m.Images) != 0 {
					t.Fatal("mixed page image policy", err, len(m.Images))
				}
			}
			if approvals != 0 {
				t.Fatal("interactive DOM page asked for screenshot consent")
			}
		})
	}
}
func TestBrowserNavigationErrorEventStopsTask(t *testing.T) {
	s, _, id := browserFixture(t)
	task, end, err := s.beginTask(computerParentTestContext(t), "owner", "outer", id, "fake/model")
	if err != nil {
		t.Fatal(err)
	}
	defer end(context.Canceled)
	s.onEvent(browserhost.Event{TabID: id, Kind: "navigation", URL: "https://example.test/failure"})
	s.onEvent(browserhost.Event{TabID: id, Kind: "error", Error: "navigation failed"})
	state := s.state("owner")
	if state.Tabs[0].Loading || state.Tabs[0].Error == "" || task.ctx.Err() == nil {
		t.Fatal("failed navigation still healthy", state)
	}
}

func TestBrowserCanvasWaitsForApprovedPanelRestoration(t *testing.T) {
	s, b, id := browserFixture(t)
	autoBrowserConsent(s)
	view := BrowserViewport{TabID: id, Visible: true, Width: 640, Height: 480, Scale: 1}
	if err := s.present(context.Background(), "owner", view); err != nil {
		t.Fatal(err)
	}
	task, end, err := s.beginTask(computerParentTestContext(t), "owner", "outer", id, "fake/model")
	if err != nil {
		t.Fatal(err)
	}
	defer end(nil)
	if err = s.consent(task, BrowserApproval{Origin: "https://example.test", Reason: "Synthetic consent"}); err != nil {
		t.Fatal(err)
	}
	view.Visible = false
	if err = s.present(context.Background(), "owner", view); err != nil {
		t.Fatal(err)
	}
	b.observe = func(o *browserhost.Observation) {
		o.Elements = nil
		o.Text = ""
		if !b.view.Visible {
			o.Screenshot = nil
		}
	}
	done := make(chan browserObserved, 1)
	failed := make(chan error, 1)
	go func() { o, err := s.observeReady(task, false); done <- o; failed <- err }()
	select {
	case <-done:
		t.Fatal("did not wait for approved panel restoration")
	case <-time.After(80 * time.Millisecond):
	}
	view.Visible = true
	if err = s.present(context.Background(), "owner", view); err != nil {
		t.Fatal(err)
	}
	select {
	case observed := <-done:
		if err := <-failed; err != nil || len(observed.Screenshot) == 0 {
			t.Fatal("visible screenshot not refreshed", err)
		}
	case <-time.After(time.Second):
		t.Fatal("panel restoration did not release observation")
	}
}

func TestBrowserShutdownUnconfirmedRetainsSnapshot(t *testing.T) {
	skipOnMacOS(t, "the browser host is Windows-only and macOS /var is a system symlink to /private/var")
	for _, legacy := range []bool{false, true} {
		t.Run(fmt.Sprint(legacy), func(t *testing.T) {
			s, b, id := browserFixture(t)
			snap, err := newBrowserUploadSnapshot(syntheticUploadFile(t), s.root)
			if err != nil {
				t.Fatal(err)
			}
			defer snap.remove()
			s.snapshots[id] = []*browserUploadSnapshot{snap}
			b.shutdownErr = context.DeadlineExceeded
			if legacy {
				s.host = struct{ browserhost.Backend }{b}
			}
			s.shutdown()
			if _, err := os.Stat(snap.path); err != nil {
				t.Fatal("unconfirmed shutdown deleted renderer-held snapshot", err)
			}
		})
	}
}

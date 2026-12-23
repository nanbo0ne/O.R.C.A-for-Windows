package agent

import (
	"context"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"testing"

	"github.com/nanbo0ne/O.R.C.A-for-Windows/internal/agent/testutil"
	"github.com/nanbo0ne/O.R.C.A-for-Windows/internal/event"
	"github.com/nanbo0ne/O.R.C.A-for-Windows/internal/permission"
	"github.com/nanbo0ne/O.R.C.A-for-Windows/internal/provider"
	"github.com/nanbo0ne/O.R.C.A-for-Windows/internal/tool"
)

type mediaApprovalRecorder struct {
	subject string
	args    json.RawMessage
}

func (a *mediaApprovalRecorder) Approve(_ context.Context, _ string, subject string, args json.RawMessage) (bool, bool, error) {
	a.subject, a.args = subject, args
	return true, false, nil
}

func TestMediaImageSendArgs(t *testing.T) {
	const model, from = "local/vision", "local/text"
	plain := context.Background()
	ctx := withMediaDestination(plain, model, "https://test.invalid/v1?secret=synthetic", from)
	_, tag, _ := MediaImageDestination(ctx)
	approver := new(mediaApprovalRecorder)
	policy := permission.New("ask", nil, nil, nil)
	task := &TaskTool{gate: permission.NewGate(policy, approver)}
	if err := task.checkImagePermission(ctx, "image_send", model); err != nil {
		t.Fatal(err)
	}
	var values map[string]string
	if json.Unmarshal(approver.args, &values) != nil || values["path"] != model || values["destination_model"] != model ||
		values["destination_endpoint_id"] != tag || values["fallback_from"] != from || strings.Contains(string(approver.args), "secret") {
		t.Fatal("legacy gate lost the selected route or exposed the URL")
	}
	if !strings.Contains(approver.subject, tag) || !strings.Contains(approver.subject, from) {
		t.Fatal("permission subject did not include route provenance")
	}
	manifest := []map[string]any{{"path": "p.png", "bytes": 10, "sha256": strings.Repeat("a", 64)}}
	params, err := TaskImageSendArgs(ctx, model, manifest)
	if err != nil {
		t.Fatal(err)
	}
	raw, _ := json.Marshal(params)
	subject, err := policy.ApprovalSubject("image_send", raw)
	images, _ := json.Marshal(manifest)
	if err != nil || subject != approver.subject || !strings.Contains(string(raw), string(images)) {
		t.Fatalf("manifest or route was lost: %v", err)
	}
	if _, err := TaskImageSendArgs(ctx, "another/model", manifest); err == nil {
		t.Fatal("a different model inherited approval metadata")
	}
	if err := task.checkImagePermission(ctx, "image_send", "another/model"); err == nil {
		t.Fatal("mismatched legacy model reached the gate")
	}
	for _, check := range []struct {
		ctx  context.Context
		name string
	}{{plain, "image_send"}, {ctx, "read_file"}} {
		if err := task.checkImagePermission(check.ctx, check.name, model); err != nil || string(approver.args) != `{"path":"local/vision"}` {
			t.Fatalf("ordinary %s changed: %s, err=%v", check.name, approver.args, err)
		}
	}
}

func TestMediaImageRouteBindsApproval(t *testing.T) {
	img := mediaTestImage(t)
	const endpoint = "https://local.invalid/v1?key=synthetic-secret"
	for _, mode := range []string{"approved", "denied", "model", "endpoint", "capability", "slot", "identity", "wrong provider", "failed stream"} {
		t.Run(mode, func(t *testing.T) {
			route := MediaRoute{Model: "local/flash", Endpoint: endpoint, Capability: "supported", FallbackFrom: "local/base"}
			turn := testutil.Turn{Text: "approved analysis"}
			name := "local"
			if mode == "wrong provider" {
				name = "other"
			}
			if mode == "failed stream" {
				turn.StreamError = errors.New(img.Data)
			}
			mock := testutil.NewMock(name, turn)
			task := mediaTask(mock).WithProviderEndpoint(endpoint)
			if mode == "identity" {
				task.WithTranscriptIdentityResolver(func(string, string) (string, string) { return "local/other", "" })
			}
			resolved, approvals := 0, 0
			task.resolveProvider = func(model, effort string) (provider.Provider, *provider.Pricing, int, error) {
				resolved++
				if model != "local/flash" || approvals != 0 {
					t.Fatal("unexpected provider resolution or re-routing")
				}
				return mock, nil, 0, nil
			}
			ordinary := NewViewImageTool(task)
			before := ordinary.ResolveProfile(nil).Model
			view := ordinary.WithMediaRoute(func(base string) (MediaRoute, error) {
				if base != "local/base" {
					t.Fatal("wrong current model")
				}
				return route, nil
			})
			ctx := WithTaskImageResolver(context.Background(), func(call context.Context, _ []string, model string) ([]provider.ImageContent, error) {
				approvals++
				dest, tag, from := MediaImageDestination(call)
				if dest != model || model != "local/flash" || from != "local/base" || tag != fmt.Sprintf("sha256:%x", sha256.Sum256([]byte(endpoint))) {
					t.Fatal("approval does not identify the actual route")
				}
				switch mode {
				case "denied":
					return nil, errors.New("image_send denied")
				case "model":
					route.Model = "local/other"
				case "endpoint":
					route.Endpoint = "https://other.invalid"
				case "capability":
					route.Capability = "unknown"
				case "slot":
					route.Generation++
				}
				return []provider.ImageContent{img}, nil
			})
			out, err := view.Execute(ctx, []byte(`{"path":"sample.png"}`))
			wantSends := 0
			if mode == "approved" || mode == "failed stream" {
				wantSends = 1
			}
			if (err == nil) != (mode == "approved") || len(mock.Requests()) != wantSends || resolved > 1 || approvals > 1 {
				t.Fatalf("sends=%d approvals=%d resolutions=%d err=%v", len(mock.Requests()), approvals, resolved, err)
			}
			if (mode == "wrong provider" || mode == "identity") != (approvals == 0) {
				t.Fatalf("approvals=%d", approvals)
			}
			if mode == "approved" && (!strings.Contains(out, "Text-only") || !strings.Contains(out, "local/flash") || !strings.Contains(out, "approved analysis")) {
				t.Fatalf("missing fallback provenance: %q", out)
			}
			if msg := fmt.Sprint(err, out); strings.Contains(msg, "synthetic-secret") || strings.Contains(msg, img.Data) {
				t.Fatal("leaked image or endpoint")
			}
			if dest, _, _ := MediaImageDestination(ctx); dest != "" || task.defaultImageModel() != "local/base" || ordinary.ResolveProfile(nil).Model != before {
				t.Fatal("media approval or selection escaped into parent context or task")
			}
		})
	}
}

func TestMediaImageRouteRechecksSlotAfterBeginTask(t *testing.T) {
	img := mediaTestImage(t)
	route := MediaRoute{Model: "synthetic/current", Endpoint: "https://host.invalid", Generation: 9, Capability: "unknown"}
	released := false
	p := &mediaProvider{
		begin: func(ctx context.Context, _, _ string) (context.Context, func(), error) {
			if !provider.RequestReplayDisabled(ctx) {
				t.Fatal("task scope did not inherit the no-replay policy")
			}
			route.Generation++
			return ctx, func() { released = true }, nil
		},
		stream: func(context.Context, provider.Request) (<-chan provider.Chunk, error) {
			t.Fatal("sent to a different slot")
			return nil, nil
		},
	}
	task := mediaTask(p).WithProviderEndpoint(route.Endpoint)
	task.baseModel = route.Model
	view := NewViewImageTool(task).WithMediaRoute(func(string) (MediaRoute, error) { return route, nil })
	ctx := WithTaskImageResolver(context.Background(), func(context.Context, []string, string) ([]provider.ImageContent, error) {
		return []provider.ImageContent{img}, nil
	})
	if _, err := view.Execute(ctx, []byte(`{"path":"sample.png"}`)); err == nil || !released {
		t.Fatalf("changed task was not stopped and released: err=%v released=%v", err, released)
	}
}

func TestMediaImageDirectRechecksApproval(t *testing.T) {
	img := mediaTestImage(t)
	for _, kind := range []string{"slot", "endpoint", "capability", "model", "fallback", "expired", "denied"} {
		t.Run(kind, func(t *testing.T) {
			route := MediaRoute{Model: "local/base", Endpoint: "https://test.invalid", Capability: "supported", Generation: 2}
			main := testutil.NewMock("local")
			task := mediaTask(main).WithProviderEndpoint(route.Endpoint)
			view := NewViewImageTool(task).WithMediaRoute(func(string) (MediaRoute, error) { return route, nil })
			ctx, end := WithParentTurn(context.Background())
			defer end()
			direct := &directImage{agent: &Agent{prov: main, providerEndpoint: route.Endpoint}}
			ctx = context.WithValue(context.WithoutCancel(ctx), directImageKey{}, direct)
			approvals := 0
			ctx = WithTaskImageResolver(ctx, func(context.Context, []string, string) ([]provider.ImageContent, error) {
				approvals++
				switch kind {
				case "slot":
					route.Generation++
				case "endpoint":
					route.Endpoint = "https://other.invalid"
				case "capability":
					route.Capability = "unknown"
				case "model":
					route.Model = "local/other"
				case "fallback":
					route.FallbackFrom = "local/text"
				case "expired":
					end()
				case "denied":
					return []provider.ImageContent{img}, errors.New("image_send denied")
				}
				return []provider.ImageContent{img}, nil
			})
			out, err := view.Execute(ctx, []byte(`{"path":"sample.png"}`))
			if approvals != 1 || out != "" || err == nil || direct.image.Data != "" || len(main.Requests()) != 0 ||
				!strings.Contains(err.Error(), "No visual evidence") || strings.Contains(err.Error(), img.Data) {
				t.Fatalf("invalidated approval reached delivery: approvals=%d err=%v", approvals, err)
			}
		})
	}
}

type mediaDispatchSink struct{ event.Sink }

func (s mediaDispatchSink) EmitRequestLifecycle(e event.Event) { s.Emit(e) }

func TestMediaImageDispatchRecheck(t *testing.T) {
	img := mediaTestImage(t)
	for _, change := range []string{"stable", "slot", "model", "endpoint", "capability", "fallback", "effort", "identity", "policy", "lookup error"} {
		t.Run(change, func(t *testing.T) {
			main := testutil.NewMock("local", testutil.Turn{ToolCalls: []provider.ToolCall{
				{ID: "first", Name: "view_image", Arguments: `{"path":"sample.png"}`},
				{ID: "second", Name: "view_image", Arguments: `{"path":"second.png"}`},
			}}, testutil.Turn{Text: "done"})
			route := MediaRoute{Model: "local/base", Endpoint: "https://host.invalid?key=private-example", Capability: "supported", Generation: 9}
			task := mediaTask(main).WithProviderEndpoint(route.Endpoint)
			var lookupErr error
			effort := "medium"
			task.WithTranscriptIdentityResolver(func(model, _ string) (string, string) { return model, effort })
			reg := tool.NewRegistry()
			reg.Add(NewViewImageTool(task).WithMediaRoute(func(string) (MediaRoute, error) { return route, lookupErr }))
			var starts, approvals int
			var a *Agent
			sink := event.FuncSink(func(e event.Event) {
				if e.Kind != event.ChildStarted || !IsRequestLifecycle(e) {
					return
				}
				starts++
				if starts != 2 {
					return
				}
				// Both tool results are already complete; mutate only after
				// request assembly, just before the provider would see pixels.
				if approvals != 2 {
					t.Fatalf("unexpected approvals: %d", approvals)
				}
				switch change {
				case "slot":
					route.Generation++
				case "model":
					route.Model = "local/other"
				case "endpoint":
					route.Endpoint = "https://other.invalid?key=private-example"
				case "capability":
					route.Capability = "unknown"
				case "fallback":
					route.FallbackFrom = "local/text"
				case "effort":
					effort = "high"
				case "identity":
					a.SetUsageIdentity("local/other")
				case "policy":
					a.SetGate(permission.NewGate(permission.New("deny", nil, nil, nil), nil))
				case "lookup error":
					lookupErr = errors.New(route.Endpoint)
				}
			})
			a = New(main, reg, NewSession(""), Options{ProviderEndpoint: route.Endpoint}, mediaDispatchSink{sink})
			ctx := WithTaskImageResolver(context.Background(), func(_ context.Context, names []string, _ string) ([]provider.ImageContent, error) {
				approvals++
				approved := img
				approved.Name = names[0]
				return []provider.ImageContent{approved}, nil
			})
			err := a.Run(ctx, "inspect")
			reqs := main.Requests()
			if starts != 2 || approvals != 2 {
				t.Fatalf("starts=%d approvals=%d err=%v", starts, approvals, err)
			}
			if change == "stable" {
				if err != nil || len(reqs) != 2 {
					t.Fatalf("unchanged approval failed: requests=%d err=%v", len(reqs), err)
				}
				messages := reqs[1].Messages
				last := messages[len(messages)-1]
				if len(last.Images) != 2 || last.Images[0].Name != "sample.png" || last.Images[1].Name != "second.png" ||
					!strings.Contains(last.Content, "Direct view_image pixels") {
					t.Fatal("missing or reordered direct pixels")
				}
				return
			}
			if err == nil || !strings.Contains(err.Error(), "[view_image: blocked]") ||
				strings.Contains(err.Error(), "private-example") || strings.Contains(err.Error(), img.Data) || len(reqs) != 1 {
				t.Fatalf("unsafe dispatch: requests=%d err=%v", len(reqs), err)
			}
			if err := a.Run(ctx, "continue without images"); err != nil {
				t.Fatal(err)
			}
			reqs = main.Requests()
			if len(reqs) != 2 || approvals != 2 {
				t.Fatal("unexpected retry or approval")
			}
			for _, m := range reqs[1].Messages {
				if len(m.Images) != 0 || strings.Contains(m.Content, img.Data) || strings.Contains(m.Content, "private-example") {
					t.Fatal("blocked request leaked into next turn")
				}
			}
		})
	}
}

func TestMediaImageDispatchScope(t *testing.T) {
	img := mediaTestImage(t)
	main := testutil.NewMock("local")
	reg := tool.NewRegistry()
	reg.Add(NewViewImageTool(mediaTask(main)))
	a := New(main, reg, NewSession(""), Options{}, nil)
	ctx, end := WithParentTurn(WithParentSession(context.Background(), "owner"))
	defer end()
	ctx = WithTaskImageResolver(ctx, func(context.Context, []string, string) ([]provider.ImageContent, error) {
		return []provider.ImageContent{img}, nil
	})
	out := a.executeOne(ctx, provider.ToolCall{ID: "inspect", Name: "view_image", Arguments: `{"path":"sample.png"}`})
	frame := requestFrame{images: []queuedImage{out.image}}
	if out.errMsg != "" || out.image.Data != img.Data || frame.checkImages(ctx, a) != nil {
		t.Fatalf("valid approval did not survive queue: %s", out.errMsg)
	}
	other := New(main, reg, NewSession(""), Options{}, nil)
	next, cancel := WithParentTurn(WithParentSession(context.Background(), "owner"))
	defer cancel()
	if frame.checkImages(ctx, other) == nil || frame.checkImages(next, a) == nil ||
		frame.checkImages(WithParentSession(ctx, "other"), a) == nil {
		t.Fatal("approval crossed agent, turn or session")
	}
	frame.images = append(frame.images, queuedImage{ImageContent: img})
	if frame.checkImages(ctx, a) == nil {
		t.Fatal("unbound second image survived batch validation")
	}
	frame.images = frame.images[:1]
	end()
	if frame.checkImages(context.WithoutCancel(ctx), a) == nil {
		t.Fatal("expired parent turn survived dispatch")
	}
}

package agent

import (
	"context"
	"errors"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/nanbo0ne/O.R.C.A-for-Windows/internal/event"
	"github.com/nanbo0ne/O.R.C.A-for-Windows/internal/jobs"
	"github.com/nanbo0ne/O.R.C.A-for-Windows/internal/provider"
	"github.com/nanbo0ne/O.R.C.A-for-Windows/internal/tool"
)

func TestTaskBackgroundCancellationBeforeAdmission(t *testing.T) {
	for _, when := range []string{"resolver", "child-start"} {
		t.Run(when, func(t *testing.T) {
			var notices atomic.Int32
			manager := jobs.NewManager(event.FuncSink(func(e event.Event) {
				if e.Kind == event.Notice {
					notices.Add(1)
				}
			}))
			ctx, cancel := WithParentTurn(jobs.WithManager(testTaskContext(), manager))
			defer cancel()
			starts, ends := 0, 0
			ctx = withCallContext(ctx, "task-1", event.FuncSink(func(e event.Event) {
				if IsRequestLifecycle(e) {
					return
				}
				switch e.Kind {
				case event.ChildStarted:
					starts++
					if when == "child-start" {
						cancel()
					}
				case event.ChildDone:
					ends++
				}
			}), nil)
			sub := &mockProvider{name: "synthetic", chunks: collaborationAnswer("unexpected")}
			task := newTestTaskTool(t, sub, tool.NewRegistry(), "sys", "", "", func(string, string) (provider.Provider, *provider.Pricing, int, error) {
				if when == "resolver" {
					cancel()
				}
				return sub, nil, 0, nil
			})
			_, err := task.Execute(ctx, []byte(`{"prompt":"inspect","model":"synthetic/child","run_in_background":true}`))
			manager.Wait(t.Context(), nil, 3)
			manager.Close()
			if !errors.Is(err, context.Canceled) || ctx.Err() == nil || starts != ends || notices.Load() != 0 || len(sub.requests) != 0 {
				t.Fatalf("err=%v lifecycle=%d/%d notices=%d requests=%d", err, starts, ends, notices.Load(), len(sub.requests))
			}
		})
	}
}

func TestTaskImplicitVisionRoleAdmission(t *testing.T) {
	img := mediaTestImage(t)
	for _, tc := range []struct {
		role, capability string
		allow            bool
	}{
		{"other/vision", "unknown", false},
		{"other/text", "unsupported", false},
		{"local/text", "unsupported", false},
		{"local/preview", "unknown", true},
		{"other/verified", "supported", true},
	} {
		t.Run(tc.role, func(t *testing.T) {
			sub := &mockProvider{name: "synthetic", chunks: collaborationAnswer("ok")}
			task := newTestTaskTool(t, sub, tool.NewRegistry(), "sys", "general", "", nil)
			task.baseModel = "local/base"
			task.WithVisionDefault(tc.role).WithVision("auto", func(model string) string {
				if model == tc.role {
					return tc.capability
				}
				return "supported"
			}, nil)
			var approved string
			ctx := WithTaskImageResolver(testTaskContext(), func(_ context.Context, _ []string, model string) ([]provider.ImageContent, error) {
				approved = model
				return []provider.ImageContent{img}, nil
			})
			raw := []byte(`{"prompt":"inspect","images":["sample.png"]}`)
			profile := task.ResolveProfile(raw)
			_, err := task.Execute(ctx, raw)
			if !tc.allow {
				if profile != nil || err == nil || approved != "" || len(sub.requests) != 0 {
					t.Fatalf("unverified default: profile=%v err=%v approval=%q requests=%d", profile, err, approved, len(sub.requests))
				}
				return
			}
			if err != nil || profile == nil || profile.Model != tc.role || approved != tc.role || len(sub.requests) != 1 {
				t.Fatalf("expected approved role: profile=%v err=%v approval=%q requests=%d", profile, err, approved, len(sub.requests))
			}
		})
	}
}

func TestTaskImageHostRoute(t *testing.T) {
	img := mediaTestImage(t)
	for _, mode := range []string{"unavailable", "changed", "stable"} {
		t.Run(mode, func(t *testing.T) {
			route := MediaRoute{Model: "synthetic/vision", Endpoint: "https://synthetic.invalid", Capability: "supported", Generation: 2}
			sub := &mockProvider{name: "synthetic", chunks: collaborationAnswer("ok")}
			resolved := 0
			task := newTestTaskTool(t, sub, tool.NewRegistry(), "sys", "general", "medium", func(ref, _ string) (provider.Provider, *provider.Pricing, int, error) {
				resolved++
				if ref != route.Model {
					t.Fatal("selected an unapproved provider")
				}
				return sub, nil, 0, nil
			}).WithProviderEndpoint(route.Endpoint).WithVisionDefault("other/raw").WithTaskImageRoute(func() (MediaRoute, error) {
				if mode == "unavailable" {
					return MediaRoute{}, errors.New("unverified role")
				}
				return route, nil
			})
			approvals := 0
			ctx := WithTaskImageResolver(testTaskContext(), func(call context.Context, _ []string, model string) ([]provider.ImageContent, error) {
				approvals++
				dest, endpoint, _ := MediaImageDestination(call)
				if model != route.Model || dest != model || !strings.HasPrefix(endpoint, "sha256:") {
					t.Fatal("approval missing verified destination")
				}
				if mode == "changed" {
					route.Generation++
				}
				return []provider.ImageContent{img}, nil
			})
			raw := []byte(`{"prompt":"inspect","images":["sample.png"]}`)
			profile := task.ResolveProfile(raw)
			_, err := task.Execute(ctx, raw)
			if mode == "unavailable" {
				if profile != nil || approvals != 0 || err == nil || resolved != 0 || len(sub.requests) != 0 {
					t.Fatal("unavailable host route fell back to an unverified model")
				}
				return
			}
			if profile == nil || profile.Model != route.Model || approvals != 1 {
				t.Fatalf("profile=%v approvals=%d", profile, approvals)
			}
			if mode == "changed" {
				if err == nil || resolved != 0 || len(sub.requests) != 0 {
					t.Fatal("host route changed during approval")
				}
				return
			}
			if err != nil || resolved != 1 || len(sub.requests) != 1 {
				t.Fatalf("err=%v providers=%d requests=%d", err, resolved, len(sub.requests))
			}
			last := sub.lastReq.Messages[len(sub.lastReq.Messages)-1]
			if len(last.Images) != 1 || last.Images[0].Data != img.Data {
				t.Fatal("missing approved pixels")
			}
		})
	}
}

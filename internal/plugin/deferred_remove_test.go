package plugin

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/nanbo0ne/O.R.C.A-for-Windows/internal/tool"
)

// Only the test binary writes this byte, after parsing initialize and before
// entering its artificial delay. No external server or arbitrary sleep.
type mcpHandshakeSignal chan struct{}

func (ready mcpHandshakeSignal) Write(p []byte) (int, error) {
	if len(p) == 1 && p[0] == '!' {
		select {
		case ready <- struct{}{}:
		default:
		}
	}
	return len(p), nil
}

func TestRemoveDuringSlowMCPHandshake(t *testing.T) {
	for _, target := range []string{"background", "cached-lazy"} {
		t.Run(target, func(t *testing.T) {
			redirectCache(t)
			ctx, cancel := context.WithTimeout(t.Context(), 25*time.Second)
			defer cancel()
			h, reg := NewHost(), tool.NewRegistry()
			defer h.Close()
			ready := make(mcpHandshakeSignal, 1)
			spec := helperSpec()
			spec.Env["GO_WANT_HELPER_INIT_MS"] = "15000"
			spec.Env["GO_WANT_HELPER_INIT_SIGNAL"] = "1"
			spec.Stderr = ready
			var cached *CachedSchema
			if target == "cached-lazy" {
				cached = &CachedSchema{Tools: []CachedTool{{Name: "echo"}}}
			}
			item := LazyToolset(spec, cached, h, reg, ctx, cached == nil)[0]
			reg.Add(item)
			done := make(chan error, 1)
			if cached != nil {
				go func() { _, err := item.Execute(ctx, nil); done <- err }()
			}
			select {
			case <-ready:
			case <-time.After(6 * time.Second):
				t.Fatal("mock did not enter initialize")
			}
			if _, err := h.Add(ctx, helperSpec()); err == nil {
				t.Fatal("duplicate handshake admitted while original was blocked")
			}
			if _, connected := h.Remove(spec.Name); connected {
				t.Fatal("handshake finished before cancellation")
			}
			reg.RemovePrefix(ToolPrefix(spec.Name))
			if cached == nil {
				go func() { h.deferredWG.Wait(); done <- nil }()
			}
			select {
			case err := <-done:
				if cached != nil && err == nil {
					t.Fatal("revoked lazy call succeeded")
				}
			case <-time.After(4 * time.Second):
				t.Fatal("revocation left a 15s handshake running")
			}
			if len(h.ServerNames()) != 0 || len(h.Failures()) != 0 || len(reg.Names()) != 0 {
				t.Fatalf("revoked handshake published state: %v %v %v", h.ServerNames(), h.Failures(), reg.Names())
			}
			if _, err := item.Execute(ctx, nil); !errors.Is(err, context.Canceled) {
				t.Fatalf("old placeholder still usable: %v", err)
			}
			tools, err := h.Add(ctx, helperSpec())
			if err != nil || len(tools) == 0 {
				t.Fatalf("explicit reconnect failed: %v", err)
			}
			if _, err := h.Add(ctx, helperSpec()); err == nil {
				t.Fatal("duplicate connected server admitted")
			}
			for _, item := range tools {
				reg.Add(item)
			}
			if _, ok := reg.Get(ToolPrefix(spec.Name) + "echo"); !ok {
				t.Fatal("missing mock tool after explicit reconnect")
			}
		})
	}
}

func TestRemoveRevokesOnlyMatchingDeferredMCP(t *testing.T) {
	h, reg := NewHost(), tool.NewRegistry()
	defer h.Close()
	placeholder := func(name string) *lazyTool {
		t.Helper()
		tools := LazyToolset(Spec{Name: name, Type: "offline-mock"}, nil, h, reg, t.Context(), false)
		reg.Add(tools[0])
		return tools[0].(*lazyTool)
	}
	old, neighbor := placeholder("mock"), placeholder("mockother")
	h.Remove("mock")
	reg.RemovePrefix(ToolPrefix("mock"))
	if !errors.Is(old.shared.ctx.Err(), context.Canceled) || neighbor.shared.ctx.Err() != nil {
		t.Error("deferred startup cancellation did not respect server identity")
	}
	// Simulate a completed handshake queued just before disconnect. A stale
	// swap must not replace a subsequent explicit connection of the same name.
	replacement := placeholder("mock")
	sp := old.shared
	sp.mu.Lock()
	sp.state = spawnReady
	sp.real = map[string]tool.Tool{"late": &lazyTool{name: ToolPrefix("mock") + "late"}}
	sp.trySwap()
	sp.mu.Unlock()
	if got, ok := reg.Get(replacement.Name()); !ok || got != replacement || len(reg.Names()) != 2 {
		t.Fatalf("late handshake replaced the new registration: %v", reg.Names())
	}
	if replacement.shared.ctx.Err() != nil {
		t.Fatal("explicit reconnect inherited cancelled context")
	}
}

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
	"github.com/nanbo0ne/O.R.C.A-for-Windows/internal/permission"
	"github.com/nanbo0ne/O.R.C.A-for-Windows/internal/provider"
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

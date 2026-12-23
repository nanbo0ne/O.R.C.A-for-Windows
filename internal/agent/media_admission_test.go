package agent

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"strings"
	"testing"

	"github.com/nanbo0ne/O.R.C.A-for-Windows/internal/agent/testutil"
	"github.com/nanbo0ne/O.R.C.A-for-Windows/internal/event"
	"github.com/nanbo0ne/O.R.C.A-for-Windows/internal/permission"
	"github.com/nanbo0ne/O.R.C.A-for-Windows/internal/provider"
	"github.com/nanbo0ne/O.R.C.A-for-Windows/internal/tool"
)

type mediaPDFProbe struct {
	*ViewImageTool
	page []byte
}

func (*mediaPDFProbe) Name() string { return "read_pdf" }
func (p *mediaPDFProbe) Execute(ctx context.Context, _ json.RawMessage) (string, error) {
	return p.InspectPDFPages(ctx, "sample.pdf", []int{1}, [][]byte{p.page}, "")
}

func TestMediaIsolatedRecheckedPermit(t *testing.T) {
	a := New(testutil.NewMock("local"), tool.NewRegistry(), NewSession(""), Options{}, nil)
	ctx := a.withMediaBatch(t.Context(), []provider.ToolCall{{Name: "view_image"}}, false)
	a.RelaxApproval(permission.NewGate(permission.New("allow", nil, nil, nil), nil))
	if mediaAuthorizationCurrent(ctx) {
		t.Fatal("batch permit survived a gate change")
	}
	ctx = context.WithValue(ctx, directImageKey{}, &directImage{agent: a, identity: a.UsageIdentity(), permit: a.toolPermit()})
	if !mediaAuthorizationCurrent(ctx) {
		t.Fatal("rechecked call permit rejected")
	}
	a.SetGate(permission.NewGate(permission.New("deny", nil, nil, nil), nil))
	if mediaAuthorizationCurrent(ctx) {
		t.Fatal("call permit survived revocation")
	}
}

func TestMediaIsolatedDispatchAdmission(t *testing.T) {
	img := mediaTestImage(t)
	page, err := base64.StdEncoding.DecodeString(img.Data)
	if err != nil {
		t.Fatal(err)
	}
	for _, name := range []string{"view_image", "read_pdf"} {
		for _, change := range []string{"stable", "generation", "policy", "identity"} {
			t.Run(name+"/"+change, func(t *testing.T) {
				main := testutil.NewMock("local", testutil.Turn{ToolCalls: []provider.ToolCall{
					{ID: "inspect", Name: name, Arguments: `{"path":"sample.png"}`},
				}})
				route := MediaRoute{Model: "synthetic/current", Endpoint: "https://synthetic.invalid", Capability: "unknown"}
				sent, approvals, started, done := 0, 0, 0, 0
				vision := &mediaProvider{stream: func(_ context.Context, req provider.Request) (<-chan provider.Chunk, error) {
					sent++
					last := req.Messages[len(req.Messages)-1]
					if len(last.Images) != 1 || last.Images[0].Data != img.Data {
						t.Fatal("missing or altered pixels")
					}
					return mediaStream(provider.Chunk{Type: provider.ChunkText, Text: "seen"}, provider.Chunk{Type: provider.ChunkDone}), nil
				}}
				task := mediaTask(vision).WithProviderEndpoint(route.Endpoint)
				task.baseModel = route.Model
				view := NewViewImageTool(task).WithMediaRoute(func(string) (MediaRoute, error) { return route, nil })
				reg := tool.NewRegistry()
				if name == "read_pdf" {
					reg.Add(&mediaPDFProbe{view, page})
				} else {
					reg.Add(view)
				}
				var a *Agent
				var result event.Tool
				sink := mediaDispatchSink{event.FuncSink(func(e event.Event) {
					if e.Kind == event.ToolResult {
						result = e.Tool
					}
					if approvals == 0 || !IsRequestLifecycle(e) {
						return
					}
					switch e.Kind {
					case event.ChildStarted:
						started++
						switch change {
						case "generation":
							route.Generation++
						case "policy":
							a.SetGate(permission.NewGate(permission.New("deny", nil, nil, nil), nil))
						case "identity":
							a.SetUsageIdentity("local/changed")
						}
					case event.ChildDone:
						done++
					}
				})}
				a = New(main, reg, NewSession(""), Options{MaxSteps: 1}, sink)
				ctx := WithTaskImageResolver(context.Background(), func(context.Context, []string, string) ([]provider.ImageContent, error) {
					approvals++
					return []provider.ImageContent{img}, nil
				})
				err := a.Run(ctx, "inspect")
				if err == nil || !strings.Contains(err.Error(), "paused after") || approvals != 1 || started != 1 || done != 1 || result.ID != "inspect" {
					t.Fatalf("err=%v approvals=%d lifecycle=%d/%d result=%q", err, approvals, started, done, result.ID)
				}
				if change == "stable" {
					if sent != 1 || result.Err != "" {
						t.Fatalf("expected one isolated request: sent=%d err=%s", sent, result.Err)
					}
				} else if sent != 0 || result.Err == "" || strings.Contains(result.Output, img.Data) {
					t.Fatalf("invalidated approval sent=%d err=%s", sent, result.Err)
				}
			})
		}
	}
}

func TestMediaLastStepNoUndeliveredQueue(t *testing.T) {
	img := mediaTestImage(t)
	main := testutil.NewMock("local", testutil.Turn{ToolCalls: []provider.ToolCall{
		{ID: "inspect", Name: "view_image", Arguments: `{"path":"sample.png"}`},
	}}, testutil.Turn{Text: "continued"})
	reg := tool.NewRegistry()
	task := mediaTask(main).WithProviderEndpoint("https://local.invalid")
	reg.Add(NewViewImageTool(task))
	var result event.Tool
	a := New(main, reg, NewSession(""), Options{MaxSteps: 1, ProviderEndpoint: task.providerEndpoint}, event.FuncSink(func(e event.Event) {
		if e.Kind == event.ToolResult {
			result = e.Tool
		}
	}))
	approvals := 0
	ctx := WithTaskImageResolver(context.Background(), func(context.Context, []string, string) ([]provider.ImageContent, error) {
		approvals++
		return []provider.ImageContent{img}, nil
	})
	if err := a.Run(ctx, "inspect"); err == nil || !strings.Contains(err.Error(), "paused after") {
		t.Fatalf("expected step limit, got %v", err)
	}
	if err := a.Run(ctx, "continue"); err != nil {
		t.Fatal(err)
	}
	reqs := main.Requests()
	if len(reqs) != 2 {
		t.Fatalf("unexpected extra requests: %d", len(reqs))
	}
	found := false
	for _, msg := range reqs[1].Messages {
		if len(msg.Images) != 0 || strings.Contains(msg.Content, img.Data) || strings.Contains(msg.Content, "[view_image: queued]") {
			t.Errorf("stale image or queue notice on continuation")
		}
		if msg.ToolCallID == "inspect" && strings.Contains(msg.Content, "step limit") {
			found = true
		}
	}
	if !found || result.Err == "" || approvals != 0 {
		t.Fatalf("missing explicit non-delivery: found=%t error=%q approvals=%d", found, result.Err, approvals)
	}
}

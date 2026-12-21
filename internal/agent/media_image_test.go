package agent

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"image"
	"image/color"
	"image/png"
	"strings"
	"sync"
	"testing"

	"github.com/nanbo0ne/O.R.C.A-for-Windows/internal/agent/testutil"
	"github.com/nanbo0ne/O.R.C.A-for-Windows/internal/event"
	"github.com/nanbo0ne/O.R.C.A-for-Windows/internal/permission"
	"github.com/nanbo0ne/O.R.C.A-for-Windows/internal/provider"
	"github.com/nanbo0ne/O.R.C.A-for-Windows/internal/tool"
)

func mediaTestImage(t *testing.T) provider.ImageContent {
	t.Helper()
	var b bytes.Buffer
	im := image.NewRGBA(image.Rect(0, 0, 2, 1))
	im.SetRGBA(1, 0, color.RGBA{R: 211, G: 91, B: 17, A: 255})
	if err := png.Encode(&b, im); err != nil {
		t.Fatal(err)
	}
	return provider.ImageContent{Path: "snapshot.png", Name: "sample.png", MediaType: "image/png", Size: int64(b.Len()), Data: base64.StdEncoding.EncodeToString(b.Bytes())}
}

type mediaProvider struct {
	begin  func(context.Context, string, string) (context.Context, func(), error)
	stream func(context.Context, provider.Request) (<-chan provider.Chunk, error)
}

func (*mediaProvider) Name() string { return "synthetic" }
func (p *mediaProvider) BeginTask(ctx context.Context, conv, turn string) (context.Context, func(), error) {
	if p.begin == nil {
		return ctx, func() {}, nil
	}
	return p.begin(ctx, conv, turn)
}
func (p *mediaProvider) Stream(ctx context.Context, r provider.Request) (<-chan provider.Chunk, error) {
	return p.stream(ctx, r)
}
func mediaStream(chunks ...provider.Chunk) <-chan provider.Chunk {
	ch := make(chan provider.Chunk, len(chunks))
	for _, c := range chunks {
		ch <- c
	}
	close(ch)
	return ch
}

func mediaTask(prov provider.Provider) *TaskTool {
	return (&TaskTool{prov: prov, baseModel: "local/base", subagentModel: "not-a-vision-default"}).
		WithVision("auto", func(ref string) string { return "supported" }, nil)
}

func TestMediaImageDirectLoop(t *testing.T) {
	img := mediaTestImage(t)
	for _, mode := range []string{"direct", "denied", "other-instance"} {
		t.Run(mode, func(t *testing.T) {
			main := testutil.NewMock("local",
				testutil.Turn{ToolCalls: []provider.ToolCall{{ID: "inspect", Name: "view_image", Arguments: `{"path":"sample.png"}`}}},
				testutil.Turn{Text: "done"}, testutil.Turn{Text: "later"},
				testutil.Turn{Text: "reviewed"}, testutil.Turn{Text: "reviewed again"})
			other := testutil.NewMock("local", testutil.Turn{Text: "isolated"})
			task := mediaTask(main).WithProviderEndpoint("https://local.invalid")
			if mode == "other-instance" {
				task.prov = other
			}
			reg := tool.NewRegistry()
			reg.Add(NewViewImageTool(task))
			a := New(main, reg, NewSession(""), Options{ProviderEndpoint: task.providerEndpoint}, nil)
			approvals := 0
			ctx := WithTaskImageResolver(context.Background(), func(call context.Context, names []string, dest string) ([]provider.ImageContent, error) {
				model, endpoint, fallback := MediaImageDestination(call)
				if model != "local/base" || dest != model || !strings.HasPrefix(endpoint, "sha256:") || fallback != "" {
					return nil, errors.New("unexpected destination")
				}
				approvals++
				if mode == "denied" {
					return nil, errors.New("denied")
				}
				return []provider.ImageContent{img}, nil
			})
			for _, input := range []string{"inspect", "next"} {
				if err := a.Run(ctx, input); err != nil {
					t.Fatal(err)
				}
			}
			reqs := main.Requests()
			wantOther := 0
			if mode == "other-instance" {
				wantOther = 1
			}
			if approvals != 1 || len(reqs) < 3 || (mode != "denied" && len(reqs) != 3) || len(other.Requests()) != wantOther {
				t.Fatalf("approvals=%d main=%d isolated=%d", approvals, len(reqs), len(other.Requests()))
			}
			for i, req := range reqs {
				for j, msg := range req.Messages {
					want := mode == "direct" && i == 1 && j == len(req.Messages)-1
					if strings.Contains(msg.Content, img.Data) || (len(msg.Images) != 0) != want ||
						(want && (msg.Role != provider.RoleUser || msg.Images[0].Data != img.Data || req.Messages[j-1].Role != provider.RoleTool)) {
						t.Fatalf("unexpected image delivery at request %d message %d", i, j)
					}
				}
			}
		})
	}
}

func TestMediaImageIsolatedVisionAndUsage(t *testing.T) {
	img := mediaTestImage(t)
	ctx, cancel := WithParentTurn(context.Background())
	defer cancel()
	turn, _ := ParentTurn(ctx)
	var events []event.Event
	ctx = withCallContext(ctx, "call-id", event.FuncSink(func(e event.Event) { events = append(events, e) }), nil)
	ctx = WithParentSession(ctx, "synthetic-parent")
	var selected, scoped, released int
	var request provider.Request
	var conversation string
	ctx = WithTaskImageResolver(ctx, func(call context.Context, names []string, dest string) ([]provider.ImageContent, error) {
		if len(names) != 1 || names[0] != "sample.png" || dest != "canonical/vision" || ParentSession(call) != "synthetic-parent" {
			t.Fatalf("unexpected approval: %q -> %s", names, dest)
		}
		selected++
		return []provider.ImageContent{img}, nil
	})
	prov := &mediaProvider{
		begin: func(ctx context.Context, conv, parent string) (context.Context, func(), error) {
			if selected != 1 || conv == "" || parent != turn {
				t.Fatalf("bad task scope: %s / %s", conv, parent)
			}
			conversation = conv
			scoped++
			return ctx, func() { released++ }, nil
		},
		stream: func(ctx context.Context, req provider.Request) (<-chan provider.Chunk, error) {
			request = req
			if !provider.RequestReplayDisabled(ctx) || len(req.Tools) != 0 || len(req.Messages) != 2 || req.Messages[1].Content != "What color?" || req.Messages[1].Role != provider.RoleUser || len(req.Messages[1].Images) != 1 {
				t.Fatal("request was not isolated")
			}
			raw, err := base64.StdEncoding.DecodeString(req.Messages[1].Images[0].Data)
			if err != nil {
				t.Fatal(err)
			}
			im, err := png.Decode(bytes.NewReader(raw))
			if err != nil {
				t.Fatal(err)
			}
			r, g, b, _ := im.At(1, 0).RGBA()
			if r>>8 != 211 || g>>8 != 91 || b>>8 != 17 {
				t.Fatal("approved pixels changed")
			}
			return mediaStream(
				provider.Chunk{Type: provider.ChunkReasoning, Text: "private"},
				provider.Chunk{Type: provider.ChunkText, Text: "orange pixel"},
				provider.Chunk{Type: provider.ChunkUsage, Usage: &provider.Usage{PromptTokens: 7, CompletionTokens: 2, TotalTokens: 9}},
				provider.Chunk{Type: provider.ChunkDone},
			), nil
		},
	}
	task := mediaTask(nil).WithVisionDefault("role").WithVisionFallback("fallback")
	task.subagentEffort = "medium"
	task.resolveProvider = func(model, effort string) (provider.Provider, *provider.Pricing, int, error) {
		if model != "role" || effort != "medium" {
			t.Fatalf("wrong model/effort: %s %s", model, effort)
		}
		return prov, nil, 8192, nil
	}
	task.WithTranscriptIdentityResolver(func(model, effort string) (string, string) {
		if effort != "medium" {
			t.Fatal("approval omitted effective effort")
		}
		return "canonical/vision", effort
	}).WithProviderEndpointResolver(func(model, effort string) string { return "synthetic-endpoint" })
	v := NewViewImageTool(task)
	reg := tool.NewRegistry()
	reg.Add(v)
	if len(reg.Schemas()) != 1 || v.Name() != "view_image" || v.ReadOnly() || !json.Valid(v.Schema()) || v.ResolveProfile(nil).Model != "canonical/vision" {
		t.Fatal("invalid registration or profile")
	}
	out, err := v.Execute(ctx, []byte(`{"path":"sample.png","prompt":"What color?"}`))
	if err != nil || !strings.Contains(out, "Vision subtask (canonical/vision)") || !strings.Contains(out, "orange pixel") || strings.Contains(out, img.Data) || strings.Contains(out, "private") {
		t.Fatalf("result %q, err=%v", out, err)
	}
	if selected != 1 || scoped != 1 || released != 1 || request.RequestID == "" || request.ParentTaskID != turn || request.ConversationID != conversation {
		t.Fatal("missing approval or unbalanced provider scope")
	}
	if len(events) != 5 || events[0].Kind != event.ChildStarted || events[4].Kind != event.ChildDone || events[0].ChildID != events[4].ChildID || !events[4].ChildUsageReported {
		t.Fatalf("unbalanced child events: %+v", events)
	}
	for _, e := range events {
		if e.ParentTurnID != turn {
			t.Fatalf("lost parent: %q", e.ParentTurnID)
		}
	}
	if !IsRequestLifecycle(events[1]) || !IsRequestLifecycle(events[2]) || events[1].RequestID != request.RequestID || events[2].RequestID != request.RequestID {
		t.Fatal("missing request lifecycle")
	}
	u := events[3]
	if u.Kind != event.Usage || u.RequestID != request.RequestID || u.ChildID != events[0].ChildID || u.ProviderEndpoint != "synthetic-endpoint" || u.Usage.TotalTokens != 9 {
		t.Fatalf("incorrect usage event: %+v", u)
	}
}

func TestMediaImageRoutingAndDenials(t *testing.T) {
	img := mediaTestImage(t)
	for _, tc := range []struct{ name, mode, base, role, fallback, want string }{
		{"base", "on", "supported", "", "official/vision", "local/base"},
		{"unknown auto", "auto", "unknown", "", "official/vision", ""},
		{"unsupported cross provider", "auto", "unsupported", "", "official/vision", ""},
		{"same provider fallback", "auto", "unsupported", "", "local/vision", "local/vision"},
		{"explicit", "on", "supported", "chosen", "official/vision", "chosen"},
		{"known text model", "on", "supported", "text-only", "official/vision", ""},
		{"unknown stays current", "on", "unknown", "", "official/vision", "local/base"},
		{"disabled", "off", "supported", "", "official/vision", ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			mock := testutil.NewMock("mock", testutil.Turn{Text: "result"})
			task := mediaTask(mock).WithVisionDefault(tc.role).WithVisionFallback(tc.fallback)
			task.visionMode = tc.mode
			task.visionCapability = func(model string) string {
				if model == "local/base" {
					return tc.base
				}
				if model == "text-only" {
					return "unsupported"
				}
				return "supported"
			}
			task.resolveProvider = func(model, effort string) (provider.Provider, *provider.Pricing, int, error) {
				if model != tc.want || model == "" {
					t.Fatalf("unexpected resolution: %s", model)
				}
				return mock, nil, 0, nil
			}
			v := NewViewImageTool(task)
			var got string
			ctx := WithTaskImageResolver(context.Background(), func(_ context.Context, _ []string, model string) ([]provider.ImageContent, error) {
				got = model
				return []provider.ImageContent{img}, nil
			})
			_, err := v.Execute(ctx, []byte(`{"path":"sample.png"}`))
			if (err == nil) != (tc.want != "") || got != tc.want || (len(mock.Requests()) == 1) != (tc.want != "") {
				t.Fatalf("dest=%q, err=%v", got, err)
			}
		})
	}
	mock := testutil.NewMock("blocked")
	v := NewViewImageTool(mediaTask(mock))
	invalid := WithTaskImageResolver(context.Background(), func(context.Context, []string, string) ([]provider.ImageContent, error) {
		t.Fatal("invalid arguments reached image approval")
		return nil, nil
	})
	for _, raw := range []string{
		`{}`, `{"path":"http://example.invalid/x"}`, `{"path":"data:image/png;base64,xxx"}`,
		`{"path":"a","model":"external"}`, `{"path":"a"}{}`, `{"path":"a","tools":["bash"]}`,
		`{"path":"a","Path":"b"}`, `{"path":"a","path":"b"}`, `{"path":"a "}`,
	} {
		if _, err := v.Execute(invalid, []byte(raw)); err == nil {
			t.Fatalf("accepted %s", raw)
		}
	}
	tooBig := img
	tooBig.Size = mediaImageLimit + 1
	for _, tc := range []struct {
		images []provider.ImageContent
		err    error
	}{
		{nil, errors.New("image_send denied")},
		{nil, nil},
		{[]provider.ImageContent{img, img}, nil},
		{[]provider.ImageContent{tooBig}, nil},
		{[]provider.ImageContent{{Path: img.Path, Data: img.Data}}, nil},
		{[]provider.ImageContent{{Path: img.Path, MediaType: "image/jpeg", Data: img.Data}}, nil},
		{[]provider.ImageContent{{Path: img.Path, MediaType: "image/png", Data: img.Data, Size: 1}}, nil},
		{[]provider.ImageContent{{Path: "missing.png", MediaType: "image/png"}}, nil},
		{[]provider.ImageContent{{Path: "bad.png", Data: "not encoded"}}, nil},
	} {
		ctx := WithTaskImageResolver(context.Background(), func(context.Context, []string, string) ([]provider.ImageContent, error) { return tc.images, tc.err })
		if _, err := v.Execute(ctx, []byte(`{"path":"sample.png"}`)); err == nil {
			t.Fatal("accepted an unapproved or malformed image")
		}
	}
	if len(mock.Requests()) != 0 {
		t.Fatal("denial still contacted provider")
	}
}

func TestMediaImageLegacyAttachments(t *testing.T) {
	img := mediaTestImage(t)
	ctx := WithTurnImages(context.Background(), []provider.ImageContent{{Path: img.Path, Name: img.Name}})
	for _, denied := range []string{"read_file", "image_send", "ask", ""} {
		mock := testutil.NewMock("synthetic", testutil.Turn{Text: "ok"})
		task := mediaTask(mock)
		mode := "allow"
		if denied == "ask" {
			mode = "ask"
		}
		task.gate = permission.NewGate(permission.New(mode, nil, nil, []string{denied}), nil)
		reads := 0
		task.imageLoader = func(context.Context, provider.ImageContent) (provider.ImageContent, error) { reads++; return img, nil }
		v := NewViewImageTool(task)
		if _, err := v.Execute(ctx, []byte(`{"path":"not-attached.png"}`)); err == nil || reads != 0 {
			t.Fatal("workspace access without resolver")
		}
		_, err := v.Execute(ctx, []byte(`{"path":"sample.png"}`))
		if (err == nil) != (denied == "") || (len(mock.Requests()) == 1) != (denied == "") || (reads == 1) != (denied == "" || denied == "image_send") {
			t.Fatalf("denied=%q reads=%d err=%v", denied, reads, err)
		}
	}
}

func TestMediaImageFailedStreamAndCancellation(t *testing.T) {
	img := mediaTestImage(t)
	for _, kind := range []string{"empty", "incomplete", "tool", "error", "canceled", "late approval", "echo", "expired", "oversize"} {
		t.Run(kind, func(t *testing.T) {
			ctx, end := WithParentTurn(context.Background())
			defer end()
			if kind == "expired" {
				end()
				ctx = context.WithoutCancel(ctx)
			}
			ctx, cancel := context.WithCancel(ctx)
			defer cancel()
			ctx = WithTaskImageResolver(ctx, func(context.Context, []string, string) ([]provider.ImageContent, error) {
				if kind == "expired" {
					t.Fatal("asked for approval after turn expired")
				}
				if kind == "late approval" {
					cancel()
				}
				return []provider.ImageContent{img}, nil
			})
			calls := 0
			p := &mediaProvider{stream: func(call context.Context, _ provider.Request) (<-chan provider.Chunk, error) {
				calls++
				done := provider.Chunk{Type: provider.ChunkDone}
				switch kind {
				case "empty":
					return mediaStream(done), nil
				case "incomplete":
					return mediaStream(provider.Chunk{Type: provider.ChunkText, Text: "partial"}), nil
				case "tool":
					return mediaStream(provider.Chunk{Type: provider.ChunkToolCallStart}, done), nil
				case "error":
					return mediaStream(provider.Chunk{Type: provider.ChunkError, Err: provider.NoRequestReplay(errors.New(img.Data))}), nil
				case "canceled":
					cancel()
					return make(chan provider.Chunk), nil
				case "echo":
					return mediaStream(provider.Chunk{Type: provider.ChunkText, Text: img.Data}, done), nil
				case "oversize":
					return mediaStream(provider.Chunk{Type: provider.ChunkText, Text: strings.Repeat("x", 25<<10)}, done), nil
				}
				t.Fatal("provider called after cancellation")
				return nil, nil
			}}
			out, err := NewViewImageTool(mediaTask(p)).Execute(ctx, []byte(`{"path":"sample.png"}`))
			if out != "" || err == nil || strings.Contains(err.Error(), img.Data) || calls > 1 {
				t.Fatalf("out=%q err=%v calls=%d", out, err, calls)
			}
			if kind == "error" && !provider.ReplayForbidden(err) {
				t.Fatal("lost no-replay marker")
			}
		})
	}
}

func TestMediaImageConcurrentTurns(t *testing.T) {
	img := mediaTestImage(t)
	const n = 12
	mock := testutil.NewMock("synthetic")
	for range n {
		mock.Append(testutil.Turn{Text: "ok"})
	}
	v := NewViewImageTool(mediaTask(mock))
	var wg sync.WaitGroup
	for i := range n {
		wg.Go(func() {
			ctx, end := WithParentTurn(context.Background())
			defer end()
			turn, _ := ParentTurn(ctx)
			ctx = WithTaskImageResolver(ctx, func(context.Context, []string, string) ([]provider.ImageContent, error) {
				local := img
				local.Path = turn
				return []provider.ImageContent{local}, nil
			})
			if _, err := v.Execute(ctx, []byte(`{"path":"sample.png"}`)); err != nil {
				t.Errorf("turn %d: %v", i, err)
			}
		})
	}
	wg.Wait()
	seen := map[string]bool{}
	for _, r := range mock.Requests() {
		if r.ParentTaskID != r.Messages[1].Images[0].Path || seen[r.RequestID] {
			t.Fatal("cross-turn image/request leak")
		}
		seen[r.RequestID] = true
	}
	if len(seen) != n {
		t.Fatalf("requests=%d", len(seen))
	}
}

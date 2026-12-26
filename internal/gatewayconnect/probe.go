package gatewayconnect

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"net/url"
	"strings"
	"time"

	"github.com/nanbo0ne/O.R.C.A-for-Windows/internal/provider"
	"github.com/nanbo0ne/O.R.C.A-for-Windows/internal/provider/openai"
)

type Check struct {
	Catalog   []openai.ModelMetadata `json:"-"`
	Code      string                 `json:"code"`
	BaseURL   string                 `json:"baseUrl"`
	Model     string                 `json:"model"`
	ElapsedMS int64                  `json:"elapsedMs"`
}

// Probe uses the same adapter as a normal session, but no real conversation,
// tool registry or workspace. A receipt is generated only after a well-formed
// call. A server that merely lists models or echoes text cannot pass the test.
func (c Client) Probe(ctx context.Context, address, key, model string) Check {
	return c.probe(ctx, address, key, model, false)
}

// ProbeManual is for scoped keys that can chat but cannot enumerate models.
// It still validates the destination and the full tool/result exchange.
func (c Client) ProbeManual(ctx context.Context, address, key, model string) Check {
	return c.probe(ctx, address, key, model, true)
}

func (c Client) probe(ctx context.Context, address, key, model string, manual bool) (check Check) {
	started := time.Now()
	defer func() { check.ElapsedMS = time.Since(started).Milliseconds() }()
	model = strings.TrimSpace(model)
	key, ok := CleanKey(key)
	if !ok {
		check.Code = "key"
		return
	}
	if !ValidModel(model) || key != "" && strings.Contains(model, key) {
		check.Code = "model"
		return
	}
	check.Model = model
	var s Service
	if manual {
		s, _ = gatewayEndpoint(address, key)
	} else {
		s = c.Inspect(ctx, address, key)
	}
	check.Catalog = s.Metadata
	check.BaseURL = s.BaseURL
	switch s.Code {
	case "", "empty", "path", "format":
	default:
		check.Code = s.Code
		return
	}
	// A gateway catalog can exist without an OpenAI-compatible chat endpoint.
	// Try the sibling /v1 route only on a definitive path miss, never after a
	// timeout, malformed stream or authentication error.
	ctx, cancel := context.WithTimeout(ctx, 90*time.Second)
	defer cancel()
	check.Code = c.runProbe(ctx, s.BaseURL, key, model)
	if check.Code == "path" {
		u, _ := url.Parse(s.BaseURL)
		alt := ""
		switch u.Path {
		case "/api/v1":
			alt = strings.TrimSuffix(s.BaseURL, "/api/v1") + "/v1"
		case "/v1":
			alt = strings.TrimSuffix(s.BaseURL, "/v1")
		default:
			if !strings.HasSuffix(u.Path, "/v1") {
				alt = s.BaseURL + "/v1"
			}
		}
		if alt != "" {
			if code := c.runProbe(ctx, alt, key, model); code != "path" {
				check.Catalog = nil
				check.Code = code
				check.BaseURL = alt
			}
		}
	}
	return
}

func (c Client) runProbe(ctx context.Context, base, key, model string) string {
	ctx = provider.WithoutRequestReplay(ctx)
	cli, rt, err := c.transport(base, 90*time.Second)
	if err != nil {
		return "proxy"
	}
	p, err := openai.New(provider.Config{Name: "studio-connection", BaseURL: base, Model: model, APIKey: key, HTTPClient: cli})
	if err != nil {
		return "address"
	}
	req := provider.Request{
		Messages:  []provider.Message{{Role: provider.RoleUser, Content: "Call studio_check once with label ready. Then reply with only the receipt returned by that tool."}},
		Tools:     []provider.ToolSchema{{Name: "studio_check", Description: "Return a short connection test receipt. Does not change anything.", Parameters: json.RawMessage(`{"type":"object","properties":{"label":{"type":"string","enum":["ready"]}},"required":["label"],"additionalProperties":false}`), ReadOnly: true}},
		MaxTokens: 512,
	}
	first, code := sample(ctx, p, req, rt)
	if code != "" {
		return code
	}
	if len(first.ToolCalls) != 1 {
		return "tools"
	}
	call := first.ToolCalls[0]
	var args map[string]string
	if call.ID == "" || call.Name != "studio_check" || json.Unmarshal([]byte(call.Arguments), &args) != nil || len(args) != 1 || args["label"] != "ready" {
		return "tools"
	}
	var b [5]byte
	if _, err = rand.Read(b[:]); err != nil {
		return "receipt"
	}
	receipt := hex.EncodeToString(b[:])
	req.Messages = append(req.Messages, first, provider.Message{Role: provider.RoleTool, Name: call.Name, ToolCallID: call.ID, Content: receipt})
	second, code := sample(ctx, p, req, rt)
	if code == "path" || code == "request" {
		return "receipt"
	}
	if code != "" {
		return code
	}
	if len(second.ToolCalls) != 0 || !strings.Contains(second.Content, receipt) {
		return "receipt"
	}
	return ""
}

func sample(ctx context.Context, p provider.Provider, req provider.Request, rt *probeTransport) (provider.Message, string) {
	ctx, cancel := context.WithCancel(ctx)
	defer cancel()
	msg := provider.Message{Role: provider.RoleAssistant}
	rt.lastStatus.Store(0)
	fail := func(e error) string { return failure(ctx, int(rt.lastStatus.Load()), e) }
	ch, err := p.Stream(ctx, req)
	if err != nil {
		return msg, fail(err)
	}
	done := false
	for c := range ch {
		switch c.Type {
		case provider.ChunkError:
			return msg, fail(c.Err)
		case provider.ChunkDone:
			done = true
		case provider.ChunkToolCall:
			if c.ToolCall == nil || len(msg.ToolCalls) > 0 || len(c.ToolCall.Arguments) > 512 || len(c.ToolCall.ID) > 512 {
				return msg, "tools"
			}
			msg.ToolCalls = append(msg.ToolCalls, *c.ToolCall)
		case provider.ChunkReasoning:
			msg.ReasoningContent += c.Text
		case provider.ChunkText:
			msg.Content += c.Text
		}
		if len(msg.Content)+len(msg.ReasoningContent) > 32768 {
			return msg, "format"
		}
	}
	if ctx.Err() != nil || !done {
		return msg, fail(ctx.Err())
	}
	return msg, ""
}

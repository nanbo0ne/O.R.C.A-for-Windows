// Package openai implements the OpenAI-compatible /chat/completions provider.
// It self-registers under the "openai" kind, so DeepSeek, MiMo, MiniMax-M3, and
// any other OpenAI-compatible endpoint are just config instances rather than
// code. Each instance picks the wire shape from its base URL:
//   - api.deepseek.com -> emits thinking.type=enabled (DeepSeek-flavor CoT) plus
//     reasoning_effort as a depth hint.
//   - api.minimaxi.com -> emits thinking.type=adaptive|disabled (M3's binary
//     knob) instead of reasoning_effort, since M3 has no level scale.
//   - everything else (MiMo and other OpenAI-compatible gateways) uses the
//     configured reasoning_effort levels, or low/medium/high by default.
package openai

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"slices"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/nanbo0ne/O.R.C.A-for-Windows/internal/monitor"
	"github.com/nanbo0ne/O.R.C.A-for-Windows/internal/netclient"
	"github.com/nanbo0ne/O.R.C.A-for-Windows/internal/provider"
)

// defaultStreamIdleTimeout caps how long a started SSE stream may go without any
// bytes before it's treated as a dropped connection. A half-open TCP connection
// (e.g. a proxy switched mid-stream) sends no RST, so scanner.Scan() would block
// forever; this turns that hang into a recoverable error. Generous on purpose -
// live streams emit tokens/keepalives far more often. Stored per-client
// (client.idleTimeout) so a test can shorten it without a shared global that
// would race other streams' watchdogs.
const defaultStreamIdleTimeout = 120 * time.Second

// Absorb short event-sink delays without stopping HTTP reads. Sustained local
// backpressure closes the response before upstream write timeouts can accumulate.
const streamChunkBuffer = 64
const defaultConsumerTimeout = 5 * time.Second

func init() {
	provider.Register("openai", New)
}

// New builds an OpenAI-compatible provider from a resolved config.
func New(cfg provider.Config) (provider.Provider, error) {
	if cfg.BaseURL == "" {
		return nil, fmt.Errorf("openai: base_url is required for provider %q", cfg.Name)
	}
	if cfg.Model == "" {
		return nil, fmt.Errorf("openai: model is required for provider %q", cfg.Name)
	}
	baseURL, err := NormalizeBaseURL(cfg.BaseURL)
	if err != nil {
		return nil, fmt.Errorf("openai: provider %q: %w", cfg.Name, err)
	}
	name := cfg.Name
	if name == "" {
		name = "openai"
	}
	keyEnv, _ := cfg.Extra["api_key_env"].(string) // for actionable auth errors
	effort, _ := cfg.Extra["effort"].(string)
	effort = strings.ToLower(strings.TrimSpace(effort))
	if effort == "auto" || effort == "off" {
		effort = ""
	}
	protocol, _ := cfg.Extra["reasoning_protocol"].(string)
	protocol = normalizeReasoningProtocol(protocol)
	deepseek := protocol == "deepseek" || (protocol == "" && IsDeepSeek(baseURL))
	minimax := protocol == "" && IsMiniMax(baseURL)
	switch {
	case protocol == "none":
		effort = ""
	case deepseek:
		var err error
		effort, err = NormalizeDeepSeekEffort(effort)
		if err != nil {
			return nil, fmt.Errorf("openai: provider %q: %w", name, err)
		}
		if effort == "" {
			effort = "high"
		}
	case minimax:
		// M3's knob is binary. The config effort layer normalises user input
		// to "adaptive", "disabled", or "" (== auto). We keep "high"/"max"
		// (legacy DeepSeek) and "low"/"medium" (Anthropic) out - config-level
		// NormalizeEffort remaps them to "adaptive" already, so anything
		// reaching here is expected to be one of: "", "adaptive", "disabled".
		effort = strings.ToLower(strings.TrimSpace(effort))
		switch effort {
		case "": // auto - leave empty so the wire emits thinking.type=adaptive
		case "adaptive", "disabled":
		default:
			return nil, fmt.Errorf("openai: provider %q uses MiniMax thinking; effort must be adaptive or disabled", name)
		}
	case effort != "":
		supported, _ := cfg.Extra["supported_efforts"].([]string)
		effort, err = normalizeOpenAIEffort(effort, supported)
		if err != nil {
			return nil, fmt.Errorf("openai: provider %q: %w", name, err)
		}
	}
	httpClient, err := newHTTPClient(cfg)
	if err != nil {
		return nil, fmt.Errorf("openai: network: %w", err)
	}
	model := cfg.Model
	if IsDeepSeek(baseURL) {
		switch strings.ToLower(strings.TrimSpace(model)) {
		case "deepseek-flash", "deepseek-v4-flash", "deepseek-v4-flash-vision-exp":
			model = "deepseek-flash"
		}
	}
	catalogEffort, _ := cfg.Extra["catalog_effort"].(bool)
	if catalogEffort {
		// Auto leaves the decision with the current server generation.
		effort, _ = cfg.Extra["effort_selection"].(string)
	}
	return &client{
		catalogEffort: catalogEffort,
		name:          name,
		apiKey:        cfg.APIKey,
		keyEnv:        keyEnv,
		baseURL:       baseURL,
		model:         model,
		deepseek:      deepseek,
		minimax:       minimax,
		effort:        effort,
		http:          httpClient,
		idleTimeout:   defaultStreamIdleTimeout,
	}, nil
}

func newHTTPClient(cfg provider.Config) (*http.Client, error) {
	if cfg.HTTPClient != nil {
		return cfg.HTTPClient, nil
	}
	spec, _ := cfg.Extra["proxy_spec"].(netclient.ProxySpec)
	return netclient.NewHTTPClient(spec, netclient.TransportOptions{
		DialTimeout:           30 * time.Second,
		KeepAlive:             30 * time.Second,
		TLSHandshakeTimeout:   15 * time.Second,
		ResponseHeaderTimeout: 120 * time.Second, // models can think for a while before the first token
	})
}

type client struct {
	catalogEffort   bool
	name            string
	apiKey          string
	keyEnv          string // api_key_env name, surfaced in auth errors
	baseURL         string
	model           string
	http            *http.Client
	deepseek        bool
	minimax         bool          // true for api.minimaxi.com - emits MiniMax-M3's thinking knob instead of reasoning_effort
	effort          string        // reasoning_effort for OpenAI; thinking.type for MiniMax; "" = auto/provider default
	idleTimeout     time.Duration // SSE stall watchdog window; defaultStreamIdleTimeout unless a test overrides
	consumerTimeout time.Duration // blocked chunk delivery; defaultConsumerTimeout unless a test overrides
}

func (c *client) Name() string { return c.name }

// RequiresBrowserToolChoice is opt-in: a model name alone is not a Lens capability.
func (c *client) RequiresBrowserToolChoice() bool {
	return c.catalogEffort && c.model == "lens-main" &&
		LiveReasoning(c.name, c.baseURL, c.apiKey, c.model).Generation > 0
}

func normalizeReasoningProtocol(raw string) string {
	switch strings.ToLower(strings.TrimSpace(raw)) {
	case "deepseek", "openai", "none":
		return strings.ToLower(strings.TrimSpace(raw))
	default:
		return ""
	}
}

// bufPool reuses byte buffers for JSON-marshalled request bodies. Each turn
// allocates a buffer, marshals the request, and sends it - pooling avoids the
// GC churn from repeated alloc/free of ~10-100KB buffers. The pool is
// provider-level (not global) so OpenAI and Anthropic don't compete.
var bufPool = sync.Pool{
	New: func() any { return new(bytes.Buffer) },
}

func (c *client) Stream(ctx context.Context, req provider.Request) (<-chan provider.Chunk, error) {
	for _, msg := range req.Messages {
		if msg.Role == provider.RoleUser && len(msg.Images) > 0 {
			if live := LiveReasoning(c.name, c.baseURL, c.apiKey, c.model); live.Vision != nil && !*live.Vision {
				return nil, fmt.Errorf("%s: model %q does not support image input; no image sent", c.name, c.model)
			}
			break
		}
	}
	ctx = provider.WithHTTPReceiptRequest(ctx, req)
	ctx = monitor.WithRequest(ctx, req.RequestID, string(req.Purpose))
	// A missing reasoning field does not establish that reasoning was lost:
	// imported, non-thinking, and synthetic messages can legitimately omit it.
	// Replay captured reasoning and let the provider validate unknown history.
	buf := bufPool.Get().(*bytes.Buffer)
	buf.Reset()
	wire := c.buildRequest(req)
	if err := json.NewEncoder(buf).Encode(wire); err != nil {
		bufPool.Put(buf)
		return nil, fmt.Errorf("%s: marshal request: %w", c.name, err)
	}
	if req.PromptBytes != nil {
		*req.PromptBytes = wire.promptBytes()
	}
	body := make([]byte, buf.Len())
	copy(body, buf.Bytes())
	bufPool.Put(buf)

	newReq := func(ctx context.Context) (*http.Request, error) {
		httpReq, err := http.NewRequestWithContext(ctx, http.MethodPost, c.baseURL+"/chat/completions", bytes.NewReader(body))
		if err != nil {
			return nil, err
		}
		httpReq.Header.Set("Content-Type", "application/json")
		httpReq.Header.Set("Authorization", "Bearer "+c.apiKey)
		httpReq.Header.Set("Accept", "text/event-stream")
		return httpReq, nil
	}
	resp, err := provider.SendWithRetry(ctx, c.http, c.name, c.keyEnv, newReq)
	if err != nil {
		return nil, c.requestError(err)
	}

	out := make(chan provider.Chunk, streamChunkBuffer)
	go c.streamWithReconnect(ctx, resp, newReq, out)
	return out, nil
}

func (c *client) requestError(err error) error {
	if endpointErr := provider.ClassifyEndpointError(err, "openai", c.baseURL+"/chat/completions"); endpointErr != nil {
		return endpointErr
	}
	var apiErr *provider.APIError
	if c.deepseek && errors.As(err, &apiErr) &&
		(apiErr.Status == http.StatusBadRequest || apiErr.Status == http.StatusUnprocessableEntity) &&
		strings.Contains(strings.ToLower(apiErr.Body), "reasoning_content") {
		return &provider.ReasoningHistoryError{Provider: c.name, MessageIndex: -1, Err: err}
	}
	return err
}

// maxStreamReconnects bounds how many times a mid-stream connection drop is
// replayed from scratch before the error is surfaced - each replay re-runs the
// whole request (cheap under prompt caching, but not free).
const maxStreamReconnects = 3

// streamWithReconnect drives readStream and, when the connection is cut before
// any model output has been forwarded, replays the request rather than failing
// the turn. Once a token (reasoning/text/tool-call) has been emitted, a replay
// would duplicate output, so the error is surfaced instead.
func (c *client) streamWithReconnect(ctx context.Context, resp *http.Response, newReq func(context.Context) (*http.Request, error), out chan<- provider.Chunk) {
	defer close(out)
	for attempt := 0; ; attempt++ {
		emitted, err := c.readStream(ctx, resp, out)
		if err == nil || ctx.Err() != nil {
			return
		}
		if !provider.IsConnReset(err) {
			if !sendChunk(ctx, out, provider.Chunk{Type: provider.ChunkError, Err: err}) {
				return
			}
			return
		}
		if emitted || provider.RequestReplayDisabled(ctx) {
			if !sendChunk(ctx, out, provider.Chunk{Type: provider.ChunkError, Err: &provider.StreamInterruptedError{Err: err}}) {
				return
			}
			return
		}
		if attempt >= maxStreamReconnects {
			if !sendChunk(ctx, out, provider.Chunk{Type: provider.ChunkError, Err: err}) {
				return
			}
			return
		}
		if ctx.Err() != nil {
			return
		}
		next, rerr := provider.SendWithRetry(ctx, c.http, c.name, c.keyEnv, newReq)
		if rerr != nil {
			if ctx.Err() == nil {
				_ = sendChunk(ctx, out, provider.Chunk{Type: provider.ChunkError, Err: c.requestError(rerr)})
			}
			return
		}
		resp = next
	}
}

func (r chatRequest) promptBytes() provider.PromptBytes {
	p := provider.PromptBytes{Tools: provider.SchemaBytes(r.Tools)}
	for _, m := range r.Messages {
		switch v := m.Content.(type) {
		case string:
			p.AddText(m.Role, v)
		case []chatContentPart:
			for _, part := range v {
				p.AddText(m.Role, part.Text)
			}
		}
		if m.ReasoningContent != nil {
			p.Reasoning += len(*m.ReasoningContent)
		}
		p.Tool += len(m.ToolCallID) + len(m.Name)
		for _, call := range m.ToolCalls {
			p.Tool += len(call.ID) + len(call.Function.Name) + len(call.Function.Arguments)
		}
	}
	return p
}

func protocolReasoning(m provider.Message) *string {
	if m.ProtocolReasoningContent != nil {
		return m.ProtocolReasoningContent
	}
	// Older sessions only have this field. Never invent reasoning for a missing
	// block; retain existing legacy content when no separate original was saved.
	if m.ReasoningContent != "" {
		return &m.ReasoningContent
	}
	return nil
}

func (c *client) buildRequest(req provider.Request) chatRequest {
	// Repair tool-call pairing before sending: an interrupted/resumed history can
	// carry an assistant tool_calls turn whose results never landed, which DeepSeek
	// rejects with a 400 ("must be followed by tool messages ...").
	src := provider.SanitizeToolPairing(req.Messages)
	msgs := make([]chatMessage, len(src))
	for i, m := range src {
		cm := chatMessage{
			Role:       string(m.Role),
			ToolCallID: m.ToolCallID,
			Name:       m.Name,
		}
		if c.deepseek && len(req.Tools) > 0 && m.Role == provider.RoleAssistant {
			cm.ReasoningContent = protocolReasoning(m)
		}
		for _, tc := range m.ToolCalls {
			wire := chatToolCall{ID: tc.ID, Type: "function"}
			wire.Function.Name = tc.Name
			wire.Function.Arguments = tc.Arguments
			cm.ToolCalls = append(cm.ToolCalls, wire)
		}
		if m.Role == provider.RoleUser && len(m.Images) > 0 {
			parts := make([]chatContentPart, 0, len(m.Images)+1)
			if m.Content != "" {
				parts = append(parts, chatContentPart{Type: "text", Text: m.Content})
			}
			for _, image := range m.Images {
				if image.Data == "" || image.MediaType == "" {
					continue
				}
				parts = append(parts, chatContentPart{Type: "image_url", ImageURL: &chatImageURL{URL: "data:" + image.MediaType + ";base64," + image.Data}})
			}
			if len(parts) > 0 {
				cm.Content = parts
			} else {
				cm.Content = m.Content
			}
		} else if m.Role != provider.RoleAssistant || len(cm.ToolCalls) == 0 || m.Content != "" {
			cm.Content = m.Content
		}
		msgs[i] = cm
	}

	var tools []chatTool
	for _, t := range req.Tools {
		tools = append(tools, chatTool{
			Type:     "function",
			Function: chatFunction{Name: t.Name, Description: t.Description, Parameters: t.Parameters},
		})
	}

	out := chatRequest{
		Model:           c.model,
		Messages:        msgs,
		Tools:           tools,
		Stream:          true,
		StreamOptions:   &streamOptions{IncludeUsage: true},
		MaxTokens:       req.MaxTokens,
		ReasoningEffort: c.effort,
	}
	// Only enforce the structured contract for the browser's explicit schemas.
	lensBrowser := req.Purpose == provider.RequestPurposeBrowser && c.RequiresBrowserToolChoice()
	if lensBrowser && len(tools) > 0 {
		out.ToolChoice = "required"
	}
	if lensBrowser || req.Temperature != 0 {
		out.Temperature = &req.Temperature
	}
	switch {
	case c.deepseek:
		// Ordinary turns keep thinking enabled; isolated host classifiers can
		// opt out without mutating the active conversation's provider settings.
		out.Thinking = &thinkingMode{Type: "enabled"}
		if out.ReasoningEffort == "" {
			out.ReasoningEffort = "high"
		}
	case c.minimax:
		// M3 uses a single `thinking.type` field with two valid values:
		// "adaptive" (default, thinking on) and "disabled" (off). Reasoning
		// depth is not a knob on M3, so reasoning_effort is omitted entirely.
		t := c.effort
		if t == "" {
			t = "adaptive" // /effort auto == the M3 model default
		}
		out.Thinking = &thinkingMode{Type: t}
		out.ReasoningEffort = ""
	}
	if req.ReasoningEffortOverride != nil {
		// A compatibility retry may omit the effort field without changing the
		// provider instance or the user's saved conversation preference.
		out.ReasoningEffort = *req.ReasoningEffortOverride
	}
	if req.DisableThinking {
		out.ReasoningEffort = ""
		if c.deepseek || c.minimax {
			out.Thinking = &thinkingMode{Type: "disabled"}
		} else if c.catalogEffort && req.ReasoningEffortOverride == nil {
			// Omitting this field on Lens can enable the server's default thinking.
			spec := LiveReasoning(c.name, c.baseURL, c.apiKey, c.model)
			if !spec.Disabled && slices.Contains(spec.Efforts, "none") {
				out.ReasoningEffort = "none"
			}
		}
	} else if c.catalogEffort && out.ReasoningEffort != "" {
		// Existing controllers outlive model switches on a managed slot.
		spec := LiveReasoning(c.name, c.baseURL, c.apiKey, c.model)
		out.ReasoningEffort = spec.Canonical(out.ReasoningEffort)
		if spec.Disabled || (out.ReasoningEffort == "none" && len(spec.Efforts) == 0) || len(spec.Efforts) > 0 && !slices.Contains(spec.Efforts, out.ReasoningEffort) {
			out.ReasoningEffort = ""
		}
	}
	return out
}

// readStream parses one SSE response into chunks: text deltas stream live,
// tool-call fragments accumulate by index and emit complete on [DONE], and a
// ChunkToolCallStart fires the moment a call's name is known. It returns whether
// any model output was forwarded (so the caller can decide a replay is safe) and
// the first fatal error - a nil error means the stream reached [DONE].
func (c *client) readStream(ctx context.Context, resp *http.Response, out chan<- provider.Chunk) (emitted bool, _ error) {
	defer resp.Body.Close()
	ctx, cancel := context.WithCancelCause(ctx)
	defer cancel(nil)

	// Close the response body when the context is canceled (user interrupt) or the
	// stream stalls past c.idleTimeout, so scanner.Scan() unblocks instead of
	// hanging on a half-open connection. done lets the watchdog exit on a normal
	// return - otherwise it outlives the call and blocks forever on a non-cancellable
	// context whose Done() is nil. The watchdog owns the timer; the read loop only
	// pings the buffered activity channel, so there's no Timer.Reset race.
	idleTimeout := c.idleTimeout
	if idleTimeout <= 0 { // zero-value client (constructed without New)
		idleTimeout = defaultStreamIdleTimeout
	}
	done := make(chan struct{})
	defer close(done)
	activity := make(chan struct{}, 1)
	go func() {
		idle := time.NewTimer(idleTimeout)
		defer idle.Stop()
		for {
			select {
			case <-ctx.Done():
				resp.Body.Close()
				return
			case <-idle.C:
				cancel(fmt.Errorf("%s: stream stalled - no data for %s", c.name, idleTimeout))
				resp.Body.Close()
				return
			case <-activity:
				if !idle.Stop() {
					select {
					case <-idle.C:
					default:
					}
				}
				idle.Reset(idleTimeout)
			case <-done:
				return
			}
		}
	}()
	consumerTimeout := c.consumerTimeout
	if consumerTimeout <= 0 {
		consumerTimeout = defaultConsumerTimeout
	}
	emit := func(chunk provider.Chunk) bool {
		if ctx.Err() != nil {
			return false
		}
		select {
		case out <- chunk:
			return true
		default:
		}
		timer := time.NewTimer(consumerTimeout)
		defer timer.Stop()
		select {
		case out <- chunk:
			return true
		case <-ctx.Done():
			return false
		case <-timer.C:
			cancel(fmt.Errorf("%s: %w for %s; response closed", c.name, provider.ErrStreamConsumerBlocked, consumerTimeout))
			return false
		}
	}

	acc := map[int]*provider.ToolCall{}
	started := map[int]bool{}
	var order []int
	var lastFinishReason string
	var sawDone bool
	var think thinkSplitter

	scanner := bufio.NewScanner(streamActivityReader{Reader: resp.Body, activity: activity})
	scanner.Buffer(make([]byte, 0, 64*1024), 1024*1024)

	for scanner.Scan() {
		line := strings.TrimSpace(scanner.Text())
		if line == "" || !strings.HasPrefix(line, "data:") {
			continue
		}
		data := strings.TrimSpace(strings.TrimPrefix(line, "data:"))
		if data == "[DONE]" {
			sawDone = true
			break
		}

		var sr streamResponse
		if err := json.Unmarshal([]byte(data), &sr); err != nil {
			return emitted, fmt.Errorf("%s: decode stream: %w", c.name, err)
		}
		if sr.Error != nil {
			err := fmt.Errorf("%s: %s", c.name, sr.Error.Message)
			if c.deepseek && strings.Contains(strings.ToLower(sr.Error.Message), "reasoning_content") {
				return emitted, &provider.ReasoningHistoryError{Provider: c.name, MessageIndex: -1, Err: err}
			}
			return emitted, err
		}
		if len(sr.Choices) > 0 && sr.Choices[0].FinishReason != nil && *sr.Choices[0].FinishReason != "" {
			lastFinishReason = *sr.Choices[0].FinishReason
		}
		if sr.Usage != nil {
			u := normaliseUsage(sr.Usage)
			u.FinishReason = lastFinishReason
			emitted = true
			if !emit(provider.Chunk{Type: provider.ChunkUsage, Usage: u}) {
				return emitted, context.Cause(ctx)
			}
		}
		if len(sr.Choices) == 0 {
			continue
		}

		delta := sr.Choices[0].Delta
		if delta.ReasoningContent != nil {
			emitted = true
			if !emit(provider.Chunk{Type: provider.ChunkReasoning, Text: *delta.ReasoningContent}) {
				return emitted, context.Cause(ctx)
			}
		}
		if delta.Content != "" {
			r, txt := think.push(delta.Content)
			if r != "" {
				emitted = true
				if !emit(provider.Chunk{Type: provider.ChunkReasoning, Text: r}) {
					return emitted, context.Cause(ctx)
				}
			}
			if txt != "" {
				emitted = true
				if !emit(provider.Chunk{Type: provider.ChunkText, Text: txt}) {
					return emitted, context.Cause(ctx)
				}
			}
		}
		for _, tc := range delta.ToolCalls {
			cur, ok := acc[tc.Index]
			if !ok {
				cur = &provider.ToolCall{}
				acc[tc.Index] = cur
				order = append(order, tc.Index)
			}
			if tc.ID != "" {
				cur.ID = tc.ID
			}
			if tc.Function.Name != "" {
				cur.Name = tc.Function.Name
			}
			cur.Arguments += tc.Function.Arguments
			// Signal the call's start the moment its name is known, so a frontend
			// can show the tool card immediately rather than only after its
			// (possibly large) arguments finish streaming.
			if !started[tc.Index] && cur.Name != "" {
				started[tc.Index] = true
				emitted = true
				if !emit(provider.Chunk{Type: provider.ChunkToolCallStart, ToolCall: &provider.ToolCall{ID: cur.ID, Name: cur.Name}}) {
					return emitted, context.Cause(ctx)
				}
			}
		}
	}

	if ctx.Err() != nil {
		return emitted, context.Cause(ctx)
	}
	if err := scanner.Err(); err != nil {
		return emitted, fmt.Errorf("%s: read stream: %w", c.name, err)
	}
	// A proxy that idle-closes with a clean FIN ends the scan with no error. Without
	// this check the turn would be committed as complete - including half-streamed
	// tool-call arguments, which then 400 on every replay (#3953).
	if !sawDone && lastFinishReason == "" {
		return emitted, fmt.Errorf("%s: stream ended before completion: %w", c.name, io.ErrUnexpectedEOF)
	}

	if r, txt := think.flush(); r != "" || txt != "" {
		if r != "" {
			if !emit(provider.Chunk{Type: provider.ChunkReasoning, Text: r}) {
				return emitted, context.Cause(ctx)
			}
		}
		if txt != "" {
			if !emit(provider.Chunk{Type: provider.ChunkText, Text: txt}) {
				return emitted, context.Cause(ctx)
			}
		}
	}

	sort.Ints(order)
	for _, idx := range order {
		tc := acc[idx]
		if tc.ID == "" {
			// Some OpenAI-compatible gateways stream tool calls by index with no id.
			// Synthesize a stable one so the result can be paired back to its call -
			// an empty tool_call_id collapses multi-tool turns downstream.
			tc.ID = fmt.Sprintf("call_%d", idx)
		}
		if !emit(provider.Chunk{Type: provider.ChunkToolCall, ToolCall: tc}) {
			return emitted, context.Cause(ctx)
		}
	}
	if !emit(provider.Chunk{Type: provider.ChunkDone}) {
		return emitted, context.Cause(ctx)
	}
	return emitted, nil
}

func sendChunk(ctx context.Context, out chan<- provider.Chunk, chunk provider.Chunk) bool {
	if ctx.Err() != nil {
		return false
	}
	select {
	case out <- chunk:
		return true
	case <-ctx.Done():
		return false
	}
}

// Activity is network bytes, not completed lines or successful UI deliveries.
type streamActivityReader struct {
	io.Reader
	activity chan<- struct{}
}

func (r streamActivityReader) Read(p []byte) (int, error) {
	n, err := r.Reader.Read(p)
	if n > 0 {
		select {
		case r.activity <- struct{}{}:
		default:
		}
	}
	return n, err
}

// normaliseUsage folds the two cache-hit shapes the OpenAI-compatible ecosystem
// uses into a single Usage: DeepSeek puts prompt_cache_{hit,miss}_tokens at the
// top of usage; OpenAI and MiMo put it nested under prompt_tokens_details.
// Whichever side reports non-zero wins; miss is derived when only hit is given.
// Reasoning tokens land in completion_tokens_details on thinking-mode models.
func normaliseUsage(u *wireUsage) *provider.Usage {
	var hit int
	miss := u.PromptCacheMissTokens
	reported := u.PromptCacheHitTokens
	if (reported == nil || *reported == 0) && u.PromptTokensDetails != nil && u.PromptTokensDetails.CachedTokens != nil {
		reported = u.PromptTokensDetails.CachedTokens
	}
	if reported != nil {
		hit = *reported
		if miss == 0 && hit >= 0 && u.PromptTokens > hit {
			// A reported zero is an all-miss input; omission is not.
			miss = u.PromptTokens - hit
		}
	}
	if hit < 0 || miss < 0 || hit > u.PromptTokens || miss > u.PromptTokens-hit {
		hit, miss = 0, 0
	}
	reasoning := 0
	reasoningAvailable := false
	if u.CompletionTokensDetails != nil && u.CompletionTokensDetails.ReasoningTokens != nil {
		reported := *u.CompletionTokensDetails.ReasoningTokens
		// Invalid subset counts are unavailable, not a fabricated clamped receipt.
		if reported >= 0 && reported <= u.CompletionTokens {
			reasoning = reported
			reasoningAvailable = true
		}
	}
	return &provider.Usage{
		PromptTokens:             u.PromptTokens,
		CompletionTokens:         u.CompletionTokens,
		TotalTokens:              u.TotalTokens,
		CacheHitTokens:           hit,
		CacheMissTokens:          miss,
		ReasoningTokens:          reasoning,
		ReasoningTokensAvailable: reasoningAvailable,
	}
}

// --- OpenAI-compatible wire protocol ---

type chatRequest struct {
	Model           string         `json:"model"`
	Messages        []chatMessage  `json:"messages"`
	Tools           []chatTool     `json:"tools,omitempty"`
	Stream          bool           `json:"stream"`
	StreamOptions   *streamOptions `json:"stream_options,omitempty"`
	Temperature     *float64       `json:"temperature,omitempty"`
	ToolChoice      string         `json:"tool_choice,omitempty"`
	MaxTokens       int            `json:"max_tokens,omitempty"`
	ReasoningEffort string         `json:"reasoning_effort,omitempty"`
	Thinking        *thinkingMode  `json:"thinking,omitempty"`
}

type thinkingMode struct {
	Type string `json:"type"`
}

type streamOptions struct {
	IncludeUsage bool `json:"include_usage"`
}

type chatMessage struct {
	Role string `json:"role"`
	// content is always present (never omitted): DeepSeek's strict deserializer
	// rejects a message missing the field. A pure tool_calls assistant turn
	// serializes as null (OpenAI-spec, and what strict clones expect); every
	// other role/message serializes as a string, empty included - null is
	// rejected by some backends for a tool message.
	Content          any            `json:"content"`
	ToolCalls        []chatToolCall `json:"tool_calls,omitempty"`
	ToolCallID       string         `json:"tool_call_id,omitempty"`
	Name             string         `json:"name,omitempty"`
	ReasoningContent *string        `json:"reasoning_content,omitempty"`
	// DeepSeek thinking mode requires assistant reasoning_content to be round-tripped.
}

type chatContentPart struct {
	Type     string        `json:"type"`
	Text     string        `json:"text,omitempty"`
	ImageURL *chatImageURL `json:"image_url,omitempty"`
}

type chatImageURL struct {
	URL string `json:"url"`
}

type chatTool struct {
	Type     string       `json:"type"`
	Function chatFunction `json:"function"`
}

type chatFunction struct {
	Name        string          `json:"name"`
	Description string          `json:"description"`
	Parameters  json.RawMessage `json:"parameters"`
}

type chatToolCall struct {
	Index    int    `json:"index"`
	ID       string `json:"id,omitempty"`
	Type     string `json:"type,omitempty"`
	Function struct {
		Name      string `json:"name,omitempty"`
		Arguments string `json:"arguments,omitempty"`
	} `json:"function"`
}

type streamResponse struct {
	Choices []struct {
		Delta struct {
			Content          string         `json:"content"`
			ReasoningContent *string        `json:"reasoning_content"`
			ToolCalls        []chatToolCall `json:"tool_calls"`
		} `json:"delta"`
		FinishReason *string `json:"finish_reason"`
	} `json:"choices"`
	Usage *wireUsage `json:"usage"`
	Error *struct {
		Message string `json:"message"`
	} `json:"error"`
}

// wireUsage covers both DeepSeek's top-level cache fields and the
// OpenAI/MiMo nested details - normaliseUsage chooses whichever side
// reports values.
type wireUsage struct {
	PromptTokens          int  `json:"prompt_tokens"`
	CompletionTokens      int  `json:"completion_tokens"`
	TotalTokens           int  `json:"total_tokens"`
	PromptCacheHitTokens  *int `json:"prompt_cache_hit_tokens"`
	PromptCacheMissTokens int  `json:"prompt_cache_miss_tokens"`
	PromptTokensDetails   *struct {
		CachedTokens *int `json:"cached_tokens"`
	} `json:"prompt_tokens_details"`
	CompletionTokensDetails *struct {
		ReasoningTokens *int `json:"reasoning_tokens"`
	} `json:"completion_tokens_details"`
}

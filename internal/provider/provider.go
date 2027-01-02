// Package provider defines the model-backend abstraction and a registry mapping
// a provider "kind" to a factory. Concrete implementations live in subpackages
// (e.g. provider/openai) and self-register via init(). The core resolves
// providers by kind from config and never hardcodes a specific model.
package provider

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"sort"
	"strings"
	"time"

	"github.com/nanbo0ne/O.R.C.A-for-Windows/internal/nilutil"
)

// ErrBrowserOutputLimit is independent of whether a gateway reports token usage.
var ErrBrowserOutputLimit = errors.New("browser completion reached the output limit")

// Role is the role of a message.
type Role string

const (
	RoleSystem    Role = "system"
	RoleUser      Role = "user"
	RoleAssistant Role = "assistant"
	RoleTool      Role = "tool"
)

// Message is a single conversation message.
type Message struct {
	Role             Role   `json:"role"`
	Content          string `json:"content,omitempty"`
	ReasoningContent string `json:"reasoning_content,omitempty"` // assistant: display/archive text (original when signed)
	// ProtocolReasoningContent preserves the original model reasoning before
	// display hooks. Non-nil distinguishes a captured empty block from legacy
	// history whose original reasoning was not recorded. Treat it as immutable.
	ProtocolReasoningContent *string `json:"protocol_reasoning_content,omitempty"`
	// ReasoningSignature is an opaque, provider-issued proof that ReasoningContent
	// is genuine model output. Anthropic requires the signed thinking block be
	// replayed on the next turn when a tool call followed thinking; providers
	// without signed reasoning (e.g. the openai-compatible ones) leave it empty.
	// Round-tripped alongside ReasoningContent.
	ReasoningSignature string     `json:"reasoning_signature,omitempty"`
	ToolCalls          []ToolCall `json:"tool_calls,omitempty"`   // set by assistant
	ToolCallID         string     `json:"tool_call_id,omitempty"` // links a tool result to its call
	Name               string     `json:"name,omitempty"`         // tool message: tool name
	// ToolResultRefs records host-issued result handles for history replay.
	// Local metadata only: never an authorization or an extra API field.
	ToolResultRefs []string       `json:"tool_result_refs,omitempty"`
	Images         []ImageContent `json:"images,omitempty"` // user message image references; data is hydrated only for requests
	Files          []FileContent  `json:"files,omitempty"`  // explicitly authorized snapshots; bytes are never persisted
}

type FileContent struct {
	Name      string `json:"name"`
	MediaType string `json:"media_type"`
	Digest    string `json:"sha256"`
	Data      []byte `json:"-"`
}

// ImageContent is a persisted local image reference. Data is deliberately not
// serialized into session JSONL; the agent hydrates it immediately before a
// provider request so histories remain small and locally inspectable.
type ImageContent struct {
	Path      string `json:"path"`
	Name      string `json:"name,omitempty"`
	MediaType string `json:"media_type"`
	Size      int64  `json:"size,omitempty"`
	Data      string `json:"-"`
}

// ToolCall is a tool invocation requested by the model. Arguments is raw JSON.
type ToolCall struct {
	ID        string `json:"id"`
	Name      string `json:"name"`
	Arguments string `json:"arguments"`
}

// ToolSchema is a tool definition exposed to the model. Parameters is JSON Schema.
type ToolSchema struct {
	Name        string          `json:"name"`
	Description string          `json:"description"`
	Parameters  json.RawMessage `json:"parameters"`
	ReadOnly    bool            `json:"-"`
}

// RequestPurpose identifies the internal reason for a provider request. It is
// intentionally not serialized onto the wire; it exists so diagnostics and
// bounded compatibility fallbacks can distinguish a normal turn from an
// isolated context checkpoint.
type RequestPurpose string

const (
	RequestPurposeTurn               RequestPurpose = "turn"
	RequestPurposeCompaction         RequestPurpose = "compaction"
	RequestPurposeCompactionFallback RequestPurpose = "compaction_fallback"
	RequestPurposeClassifier         RequestPurpose = "classifier"
	RequestPurposeBrowser            RequestPurpose = "browser"
)

// Request is a single completion request.
type Request struct {
	// PromptBytes is optional, request-local output. Adapters overwrite it
	// synchronously in Stream from the final wire shape, never on replay.
	PromptBytes *PromptBytes `json:"-"`
	// ParentTaskID is host-only attribution shared by a turn and its auxiliary
	// requests. It is never derived from message text or sent as model input.
	ParentTaskID string
	// Host-only binding identity; never inferred from model text or credentials.
	ConversationID string
	ContextEpoch   uint64
	// RequestID is the client-generated identity for this provider request. It
	// is carried for provider adapters and usage receipts; providers need not
	// expose it remotely.
	RequestID   string
	Purpose     RequestPurpose
	Messages    []Message
	Tools       []ToolSchema
	Temperature float64
	MaxTokens   int
	// ReasoningEffortOverride is scoped to this request. A nil pointer keeps the
	// provider's configured effort; a non-nil empty string explicitly omits the
	// effort field. This is used only for compatibility retries and never writes
	// back to the conversation preference.
	ReasoningEffortOverride *string
	// BrowserEffortSteps counts length-limited responses in this browser task.
	// Adapters can step down only through levels declared for the active model.
	BrowserEffortSteps int
	// DisableThinking is for short, isolated host classifiers. Ordinary turns
	// leave it false and retain the configured reasoning behavior.
	DisableThinking bool
}

// interruptedToolResult stands in for a tool result that never landed — an
// assistant tool_calls turn whose execution was cut short (interrupt, crash) and
// later resumed. Sending such a turn unanswered trips the OpenAI/DeepSeek 400
// "An assistant message with 'tool_calls' must be followed by tool messages
// responding to each 'tool_call_id'".
const interruptedToolResult = "[no result: the previous turn was interrupted before this tool call completed]"

// SanitizeToolPairing repairs a history so it satisfies the tool-call contract the
// OpenAI-compatible and Anthropic APIs enforce: every assistant tool_calls entry
// must be answered by a following tool message for its id, and a tool message must
// follow such a call. It backfills a placeholder result for any unanswered call
// (so the turn stays intact), drops orphan tool messages, and closes truncated
// call-argument JSON (DeepSeek 400s on replayed half-streamed args, #3953).
// Well-formed histories pass through unchanged (results stay in call order).
// Callers send the result; the stored session keeps the original.
func SanitizeToolPairing(msgs []Message) []Message {
	out := make([]Message, 0, len(msgs))
	for i := 0; i < len(msgs); {
		m := msgs[i]
		if m.Role == RoleAssistant && len(m.ToolCalls) > 0 {
			j := i + 1
			for j < len(msgs) && msgs[j].Role == RoleTool {
				j++
			}
			out = append(out, repairToolCallArgs(m))
			out = append(out, pairToolResults(m.ToolCalls, msgs[i+1:j])...)
			i = j // tool messages consumed here; any non-matching ones are orphans, dropped
			continue
		}
		if m.Role == RoleTool {
			i++ // orphan tool message (no preceding assistant tool_calls) — drop
			continue
		}
		out = append(out, m)
		i++
	}
	return out
}

// repairToolCallArgs returns m with any undecodable tool-call Arguments closed
// into valid JSON (copy-on-write; the caller's history is never mutated). Empty
// arguments pass through — some gateways send "" for no-arg tools.
func repairToolCallArgs(m Message) Message {
	broken := false
	for _, tc := range m.ToolCalls {
		if tc.Arguments != "" && !json.Valid([]byte(tc.Arguments)) {
			broken = true
			break
		}
	}
	if !broken {
		return m
	}
	calls := make([]ToolCall, len(m.ToolCalls))
	copy(calls, m.ToolCalls)
	for i := range calls {
		if calls[i].Arguments == "" || json.Valid([]byte(calls[i].Arguments)) {
			continue
		}
		calls[i].Arguments = closeTruncatedJSON(calls[i].Arguments)
	}
	m.ToolCalls = calls
	return m
}

// closeTruncatedJSON best-effort completes a JSON document cut off mid-stream
// (unterminated string, open braces, dangling comma/colon); anything still
// invalid after closing degrades to "{}".
func closeTruncatedJSON(s string) string {
	var stack []byte
	inStr, esc := false, false
	for i := 0; i < len(s); i++ {
		c := s[i]
		if inStr {
			switch {
			case esc:
				esc = false
			case c == '\\':
				esc = true
			case c == '"':
				inStr = false
			}
			continue
		}
		switch c {
		case '"':
			inStr = true
		case '{':
			stack = append(stack, '}')
		case '[':
			stack = append(stack, ']')
		case '}', ']':
			if len(stack) > 0 {
				stack = stack[:len(stack)-1]
			}
		}
	}
	out := s
	if esc {
		out = out[:len(out)-1]
	}
	if inStr {
		out += `"`
	}
	trimmed := strings.TrimRight(out, " \t\r\n")
	switch {
	case strings.HasSuffix(trimmed, ","):
		out = trimmed[:len(trimmed)-1]
	case strings.HasSuffix(trimmed, ":"):
		out = trimmed + "null"
	}
	for i := len(stack) - 1; i >= 0; i-- {
		out += string(stack[i])
	}
	if !json.Valid([]byte(out)) {
		return "{}"
	}
	return out
}

// pairToolResults answers each tool_call with its result, backfilling a
// placeholder for any unanswered one. Distinct non-empty ids pair by id (so
// reordered results re-sort to call order); empty or duplicate ids pair by
// position instead — some gateways stream tool calls by index with no id, and a
// map keyed on id would collapse those results into one (call order is preserved
// because the loop appends results in call order).
func pairToolResults(calls []ToolCall, avail []Message) []Message {
	out := make([]Message, 0, len(calls))
	if idDistinct(calls) {
		byID := make(map[string]Message, len(avail))
		for _, r := range avail {
			byID[r.ToolCallID] = r
		}
		for _, tc := range calls {
			if r, ok := byID[tc.ID]; ok {
				out = append(out, r)
			} else {
				out = append(out, Message{Role: RoleTool, ToolCallID: tc.ID, Name: tc.Name, Content: interruptedToolResult})
			}
		}
		return out
	}
	for k, tc := range calls {
		if k < len(avail) {
			r := avail[k]
			r.ToolCallID = tc.ID
			out = append(out, r)
		} else {
			out = append(out, Message{Role: RoleTool, ToolCallID: tc.ID, Name: tc.Name, Content: interruptedToolResult})
		}
	}
	return out
}

// idDistinct reports whether every call carries a non-empty id unique within the
// batch — the condition under which id-keyed pairing is safe.
func idDistinct(calls []ToolCall) bool {
	seen := make(map[string]struct{}, len(calls))
	for _, tc := range calls {
		if tc.ID == "" {
			return false
		}
		if _, dup := seen[tc.ID]; dup {
			return false
		}
		seen[tc.ID] = struct{}{}
	}
	return true
}

// ChunkType identifies the kind of a streamed increment.
type ChunkType int

const (
	ChunkText          ChunkType = iota // text delta
	ChunkReasoning                      // thinking-mode reasoning delta (before the visible answer)
	ChunkToolCallStart                  // a tool call has begun (ToolCall: ID+Name; args still streaming)
	ChunkToolCall                       // one complete tool call
	ChunkUsage                          // token usage for the completion
	ChunkDone                           // completion finished normally
	ChunkError                          // an error occurred
)

// Usage reports token accounting for a completion. Cache hit/miss come from
// either DeepSeek's top-level prompt_cache_{hit,miss}_tokens or the OpenAI/MiMo
// standard prompt_tokens_details.cached_tokens — the openai provider normalises
// both shapes into these fields. ReasoningTokens is the thinking-mode subset of
// CompletionTokens reported by thinking-capable models. FinishReason carries
// the model's last reported choices[0].finish_reason so the agent can surface
// abnormal terminations ("length", "content_filter", "repetition_truncation").
type Usage struct {
	PromptTokens             int
	CompletionTokens         int
	TotalTokens              int
	CacheHitTokens           int    // prompt tokens served from cache
	CacheMissTokens          int    // prompt tokens not cached
	ReasoningTokens          int    // subset of CompletionTokens spent on chain-of-thought
	ReasoningTokensAvailable bool   // distinguishes an upstream-reported zero from omitted usage details
	FinishReason             string // "stop", "tool_calls", "length", "content_filter", "repetition_truncation", …
}

// Pricing is a provider's per-1M-token rates, used to estimate spend. Currency
// is just a display symbol (default "¥"). toml tags let config decode it.
type Pricing struct {
	CacheHit float64          `toml:"cache_hit"` // per 1M cached prompt tokens
	Input    float64          `toml:"input"`     // per 1M uncached prompt tokens
	Output   float64          `toml:"output"`    // per 1M completion tokens
	Currency string           `toml:"currency"`
	Schedule *PricingSchedule `toml:"-"` // built-in time-of-day rates; never persisted to user config
}

// PricingRates is one set of per-1M-token rates.
type PricingRates struct {
	CacheHit float64
	Input    float64
	Output   float64
}

// PricingWindow is a half-open local-time interval expressed as minutes since
// midnight. A request exactly at EndMinute is outside the window.
type PricingWindow struct {
	StartMinute int
	EndMinute   int
}

// PricingSchedule selects Peak or OffPeak rates in a fixed UTC offset. Official
// DeepSeek billing uses Beijing time, whose UTC+8 offset has no DST transitions.
type PricingSchedule struct {
	UTCOffsetMinutes int
	PeakWeekdaysOnly bool
	PeakWindows      []PricingWindow
	Peak             PricingRates
	OffPeak          PricingRates
}

// SnapshotAt freezes the rates for a request started at at. The returned value
// has no schedule, so a long request keeps the same rates across a peak boundary.
func (p *Pricing) SnapshotAt(at time.Time) *Pricing {
	if p == nil {
		return nil
	}
	rates := PricingRates{CacheHit: p.CacheHit, Input: p.Input, Output: p.Output}
	if schedule := p.Schedule; schedule != nil {
		rates = schedule.OffPeak
		local := at.In(time.FixedZone("pricing", schedule.UTCOffsetMinutes*60))
		weekdayAllowed := !schedule.PeakWeekdaysOnly || (local.Weekday() >= time.Monday && local.Weekday() <= time.Friday)
		if weekdayAllowed {
			minute := local.Hour()*60 + local.Minute()
			for _, window := range schedule.PeakWindows {
				if minute >= window.StartMinute && minute < window.EndMinute {
					rates = schedule.Peak
					break
				}
			}
		}
	}
	return &Pricing{
		CacheHit: rates.CacheHit,
		Input:    rates.Input,
		Output:   rates.Output,
		Currency: p.Currency,
	}
}

// Cost estimates the spend for a usage record.
func (p *Pricing) Cost(u *Usage) float64 {
	if p == nil || u == nil {
		return 0
	}
	cacheMissTokens := u.CacheMissTokens
	if cacheMissTokens == 0 && u.PromptTokens > u.CacheHitTokens {
		cacheMissTokens = u.PromptTokens - u.CacheHitTokens
	}
	return (float64(u.CacheHitTokens)*p.CacheHit +
		float64(cacheMissTokens)*p.Input +
		float64(u.CompletionTokens)*p.Output) / 1e6
}

// Symbol returns the currency display symbol, defaulting to "¥".
func (p *Pricing) Symbol() string {
	if p == nil || p.Currency == "" {
		return "¥"
	}
	return p.Currency
}

// Chunk is a single streamed event. Read the field matching Type.
type Chunk struct {
	Type      ChunkType
	Text      string    // ChunkText, ChunkReasoning
	Signature string    // ChunkReasoning: opaque proof for the reasoning (Anthropic thinking signature), when issued
	ToolCall  *ToolCall // ChunkToolCallStart (ID+Name only), ChunkToolCall (complete)
	Usage     *Usage    // ChunkUsage
	Err       error     // ChunkError
}

// ReasoningHistoryError is a non-retryable history/protocol failure. Retrying
// the same conversation or re-executing its tools cannot recover lost reasoning.
type ReasoningHistoryError struct {
	Provider     string
	MessageIndex int // zero-based; -1 when the server did not identify a message
	Err          error
}

func (e *ReasoningHistoryError) Error() string {
	return "DeepSeek cannot use this conversation's reasoning history. Start a new conversation with a summary; the original is kept."
}

func (e *ReasoningHistoryError) Unwrap() error { return e.Err }

// ErrStreamConsumerBlocked identifies local backpressure, not a peer failure.
// Retrying the model cannot recover a blocked consumer and may duplicate output.
var ErrStreamConsumerBlocked = errors.New("local stream consumer blocked")

// StreamInterruptedError marks a recoverable transport cut that happened after
// the caller had already received model output. Providers must not replay these
// requests themselves because doing so could duplicate visible text or tool
// calls; the agent can append a tail recovery prompt instead.
type StreamInterruptedError struct {
	Err error
}

func (e *StreamInterruptedError) Error() string {
	if e == nil || e.Err == nil {
		return "stream interrupted"
	}
	return e.Err.Error()
}

func (e *StreamInterruptedError) Unwrap() error {
	if e == nil {
		return nil
	}
	return e.Err
}

func IsStreamInterrupted(err error) bool {
	var interrupted *StreamInterruptedError
	return errors.As(err, &interrupted)
}

// Provider is a chat-capable model backend.
type Provider interface {
	// Name returns the provider instance name, e.g. "deepseek" / "mimo".
	Name() string
	// Stream starts a streaming completion, pushing increments on the channel.
	// Cancelling ctx must abort the underlying request; a closed channel marks
	// the end of the completion.
	Stream(ctx context.Context, req Request) (<-chan Chunk, error)
}

// TaskProvider optionally binds an entire agent task to a provider identity.
// The returned context must retain caller values and cancellation. Revoking
// the identity cancels that context, never the caller's context. On success,
// release must be non-nil and is called once after all work in the scope has
// returned, including tools, gates and foreground subagents, not after Stream.
// Nested scopes (including the same conversation/task) must not serialize or
// wait on each other. Provider wrappers must forward this optional contract;
// an underlying provider without it uses the caller context and a no-op release.
type TaskProvider interface {
	BeginTask(ctx context.Context, conversationID, parentTaskID string) (context.Context, func(), error)
}

// Config is a resolved provider instance configuration.
type Config struct {
	Name    string         // instance name, e.g. "deepseek"
	BaseURL string         // OpenAI-compatible endpoint
	Model   string         // model id
	APIKey  string         // resolved from api_key_env
	Extra   map[string]any // kind-specific options
	// HTTPClient is an optional host-owned transport (for scoped account auth and
	// settlement receipts). It is never populated from persisted configuration.
	HTTPClient *http.Client
}

// AuthError reports that a provider rejected the API key (HTTP 401/403). Its
// message is already user-facing and actionable — it names the provider and,
// when known, the environment variable the key comes from — so the CLI can
// surface it verbatim instead of dumping a raw status body. Providers should
// return this (rather than a generic status error) for auth failures.
type AuthError struct {
	Provider string // the provider instance name, e.g. "deepseek"
	KeyEnv   string // the api_key_env the key is read from, when known
	Status   int    // the HTTP status (401 or 403)
}

func (e *AuthError) Error() string {
	key := "the API key"
	if e.KeyEnv != "" {
		key = e.KeyEnv
	}
	return fmt.Sprintf("authentication failed for provider %q (HTTP %d): %s is invalid or expired — update it (in .env or your environment) and retry, or run `orca setup`",
		e.Provider, e.Status, key)
}

// Factory builds a Provider from a resolved Config.
type Factory func(cfg Config) (Provider, error)

var registry = map[string]Factory{}

// Register adds a factory under a kind (e.g. "openai"). Intended for init().
// It panics on a duplicate kind, since that is a compile-time wiring mistake.
func Register(kind string, f Factory) {
	if _, dup := registry[kind]; dup {
		panic("provider: duplicate kind " + kind)
	}
	registry[kind] = f
}

// New instantiates the provider of the given kind.
func New(kind string, cfg Config) (Provider, error) {
	f, ok := registry[kind]
	if !ok {
		return nil, fmt.Errorf("provider: unknown kind %q (registered: %v)", kind, Kinds())
	}
	p, err := f(cfg)
	if err != nil {
		return nil, err
	}
	if nilutil.IsNil(p) {
		return nil, fmt.Errorf("provider: factory %q returned nil provider", kind)
	}
	return decorateProvider(cfg, p), nil
}

// Kinds returns the registered kinds, sorted.
func Kinds() []string {
	out := make([]string, 0, len(registry))
	for k := range registry {
		out = append(out, k)
	}
	sort.Strings(out)
	return out
}

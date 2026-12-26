package agent

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"time"
	"unicode/utf8"

	"github.com/nanbo0ne/O.R.C.A-for-Windows/internal/diff"
	"github.com/nanbo0ne/O.R.C.A-for-Windows/internal/event"
	"github.com/nanbo0ne/O.R.C.A-for-Windows/internal/evidence"
	"github.com/nanbo0ne/O.R.C.A-for-Windows/internal/instruction"
	"github.com/nanbo0ne/O.R.C.A-for-Windows/internal/jobs"
	"github.com/nanbo0ne/O.R.C.A-for-Windows/internal/memory"
	"github.com/nanbo0ne/O.R.C.A-for-Windows/internal/nilutil"
	"github.com/nanbo0ne/O.R.C.A-for-Windows/internal/promptprofile"
	"github.com/nanbo0ne/O.R.C.A-for-Windows/internal/provider"
	"github.com/nanbo0ne/O.R.C.A-for-Windows/internal/tool"
	"github.com/nanbo0ne/O.R.C.A-for-Windows/internal/tool/builtin"
	"github.com/nanbo0ne/O.R.C.A-for-Windows/internal/tool/resultstore"
)

// maxToolOutputBytes caps a single tool result before it goes into the model's
// context. ~32KB is roughly 8K tokens — enough for a full file read or a busy
// grep, while preventing one accidental "read this 5 MB log" from blowing the
// window before the next compaction runs.
const maxToolOutputBytes = 32 * 1024

const maxEmptyFinalBlocks = 3
const maxStreamRecoveries = 1
const maxExecutorHandoffNudges = 1

// Renderer redraws the assistant's final-answer text as styled output. It is
// applied only after a turn's text stream completes, so the user sees raw
// markdown stream live, then a single redraw replaces it with formatted
// output. The renderer is intentionally interface-shaped so the agent stays
// independent of the cli's markdown library choice. Consumed by TextSink.
type Renderer interface {
	Render(text string) string
}

// Asker puts structured multiple-choice questions to the user and blocks for the
// answers. The agent consults it for the `ask` tool. It is interface-shaped so
// the agent stays independent of the frontend; a nil asker means no interactive
// user (headless runs), where `ask` returns a "decide for yourself" result. The
// interactive frontends wire the controller in as the Asker.
type Asker interface {
	Ask(ctx context.Context, questions []event.AskQuestion) ([]event.AskAnswer, error)
}

// callContextKey carries the executing tool call's identity into Execute.
type callContextKey struct{}
type parentSessionContextKey struct{}
type turnImagesContextKey struct{}

// callContext is the per-call context a tool can read. parentID is the call being
// executed and sink is the agent's event sink (the `task` tool uses both to nest
// a sub-agent's events under this call); asker lets the `ask` tool reach the user.
type callContext struct {
	parentID string
	sink     event.Sink
	asker    Asker
}

// withCallContext stamps ctx with the executing call's ID, the agent's sink, and
// the asker. executeOne sets this before every Execute; `task` reads it (via
// CallContext) to nest sub-agent events, and `ask` reads the asker to prompt.
func withCallContext(ctx context.Context, parentID string, sink event.Sink, asker Asker) context.Context {
	return context.WithValue(ctx, callContextKey{}, callContext{parentID: parentID, sink: sink, asker: asker})
}

// CallContext returns the executing call's ID, the agent's sink, and the asker,
// if the context was set by an agent's executeOne. ok is false for a plain
// context (headless tool tests, calls made outside the run loop).
func CallContext(ctx context.Context) (parentID string, sink event.Sink, asker Asker, ok bool) {
	cc, ok := ctx.Value(callContextKey{}).(callContext)
	if !ok {
		return "", nil, nil, false
	}
	return cc.parentID, cc.sink, cc.asker, true
}

// WithTurnImages makes the current user's validated attachment snapshots
// available to tools without adding image bytes to the model transcript.
func WithTurnImages(ctx context.Context, images []provider.ImageContent) context.Context {
	return context.WithValue(ctx, turnImagesContextKey{}, append([]provider.ImageContent(nil), images...))
}

func TurnImages(ctx context.Context) []provider.ImageContent {
	images, _ := ctx.Value(turnImagesContextKey{}).([]provider.ImageContent)
	return append([]provider.ImageContent(nil), images...)
}

// WithParentSession stamps the active parent session ID onto a turn context so
// persisted sub-agents can record and enforce their owning conversation.
func WithParentSession(ctx context.Context, parentSession string) context.Context {
	return context.WithValue(ctx, parentSessionContextKey{}, strings.TrimSpace(parentSession))
}

// ParentSession returns the active parent session ID carried by a turn context.
func ParentSession(ctx context.Context) string {
	parentSession, _ := ctx.Value(parentSessionContextKey{}).(string)
	return strings.TrimSpace(parentSession)
}

// Gate decides, per tool call, whether it may run. The agent consults it at
// execute time (after the plan-mode gate). It is interface-shaped so the agent
// stays independent of the permission package and of how "ask" is resolved
// (silently in headless runs, interactively in the chat TUI). A nil gate means
// no gating — every call runs, preserving behaviour for callers that don't wire
// one in. reason is fed back to the model when allow is false; a non-nil err
// (e.g. ctx cancelled awaiting approval) is treated as a block for that call.
type Gate interface {
	Check(ctx context.Context, toolName string, args json.RawMessage, readOnly bool) (allow bool, reason string, err error)
}

// ToolHooks fires user-configured shell hooks around each tool call. PreToolUse
// runs before the call and may block it (block=true; message is the reason fed
// back to the model); PostToolUse runs after and only surfaces output to the
// user (it can't block). It is interface-shaped so the agent stays independent
// of the hook package — a nil hooks field disables hook firing entirely.
type ToolHooks interface {
	PreToolUse(ctx context.Context, name string, args json.RawMessage) (block bool, message string)
	PostToolUse(ctx context.Context, name string, args json.RawMessage, result string)
	// PostLLMCall fires after each model turn completes (streaming finishes)
	// but before reasoning_content is stored. It returns the (possibly
	// translated) reasoning string — the original when no hook is configured.
	// HasPostLLMCall reports whether such a hook exists, so the agent keeps
	// streaming reasoning live when none is wired up.
	PostLLMCall(ctx context.Context, reasoning string, turn int) string
	HasPostLLMCall() bool
	// SubagentStop fires when a `task` sub-agent finishes (foreground). PreCompact
	// fires just before a compaction pass and returns extra summary guidance (its
	// hooks' stdout) to fold into the summary prompt; "" when no hook contributes.
	SubagentStop(ctx context.Context, last string)
	PreCompact(ctx context.Context, trigger string) string
}

// Agent drives a single task: a Provider, a tool Registry, and a Session wired
// into the main loop.
type Agent struct {
	prov             provider.Provider
	tools            *tool.Registry
	session          *Session
	sessMu           sync.Mutex // guards the session pointer for external Session()/SetSession
	maxSteps         int
	maxStepsKey      string
	temperature      float64
	pricing          *provider.Pricing
	providerEndpoint string

	// sink receives the turn's typed event stream (reasoning/text deltas, tool
	// dispatch/results, usage, notices). The agent no longer formats output
	// itself — a frontend's Sink decides how to render. Never nil; New defaults
	// it to event.Discard.
	sink event.Sink

	// lastUsage caches the most recent per-turn telemetry the provider reported so
	// the CLI can expose a context gauge without re-scraping the usage line. The
	// run loop writes it while a frontend's status line reads it, so it is atomic.
	lastUsage atomic.Pointer[provider.Usage]

	// sessCacheHit/sessCacheMiss accumulate cache tokens across every API call
	// this session, so frontends can show the aggregate hit-rate (Σhit/Σ(hit+miss))
	// — a steadier, cost-oriented number than the single-turn rate. They are NOT
	// reset on compaction (compaction only rewrites session.Messages), so the
	// aggregate never craters when the prefix is summarized away. Atomic: the run
	// loop accumulates them while the status line reads them.
	sessCacheHit  atomic.Int64
	sessCacheMiss atomic.Int64

	// lastPrefixShape records the previous provider request's cacheable prefix
	// so usage events can explain prefix churn on the next request.
	lastPrefixShape     PrefixShape
	haveLastPrefixShape bool

	// planMode, when true, refuses any tool call whose ReadOnly() is false.
	// The system prompt and tool list never change with the toggle so the
	// prompt-cache prefix stays valid; the gating happens at execute time
	// and the model sees a "blocked" result it can adapt to. Toggled from
	// the outside via SetPlanMode.
	planMode atomic.Bool

	// gate, when non-nil, is the per-call permission gate consulted after the
	// plan-mode check. nil disables gating entirely.
	gateMu             sync.RWMutex
	gateRevision       uint64
	toolEpoch          uint64
	gate               Gate
	runtimeTools       *RuntimeTools
	legacySystemPrompt string

	// hooks, when non-nil, fires PreToolUse / PostToolUse shell hooks around each
	// tool call. nil disables hook firing.
	hooks ToolHooks

	// asker, when non-nil, lets the `ask` tool put questions to the user. nil in
	// headless runs (no interactive user). Set via SetAsker.
	asker Asker

	// onPreEdit, when non-nil, is called with a writer tool's previewed change
	// just before it runs — the seam the checkpoint store uses to snapshot a
	// file's pre-edit content. Only fires for non-ReadOnly tools that implement
	// tool.Previewer (so bash, whose targets are unknowable, is never tracked).
	// Set via SetPreEditHook.
	onPreEdit func(diff.Change)

	// jobs, when non-nil, is the session's background-job manager. executeOne
	// stamps it onto each tool call's context so the background tools (bash
	// run_in_background, task run_in_background, bash_output/kill_shell/wait) can
	// reach it. nil leaves those tools to degrade gracefully.
	jobs *jobs.Manager

	// steerQueue holds mid-turn user messages queued while the agent is
	// running. Each is consumed once per loop iteration, persisted to the
	// session for history replay, and sent to the model as guidance (not a
	// new task). Cache miss for the next API call is unavoidable but limited
	// to one call — the prefix stays stable otherwise.
	steerMu       sync.Mutex
	steerQueue    []steerInput
	steerConsumed bool
	steerClosed   bool

	// evidence is a per-user-turn ledger of host-observed tool receipts. It lets
	// complete_step validate that cited evidence happened before the claim.
	evidence *evidence.Ledger

	// projectChecks are structured project instructions that complete_step can
	// verify against same-turn bash receipts after a write-backed completion.
	projectChecks                []instruction.VerifyCheck
	requirePostWriteVerification bool
	pauseWait                    func(context.Context) error
	imageLoader                  func(context.Context, provider.ImageContent) (provider.ImageContent, error)
	missingImages                map[string]bool
	imageCache                   map[string]provider.ImageContent
	imageCacheBytes              int

	// memQueue, when non-nil, lets the remember/forget tools fold a turn-tail note
	// about a just-made memory change into the next turn, so it applies this
	// session without touching the cache-stable prefix. Set via SetMemoryQueue.
	memQueue memory.Queue

	// Context management: when a turn's prompt nears contextWindow, the older
	// middle of the session is turned into a context-checkpoint handoff, keeping a
	// token-bounded recent tail verbatim (recentKeep is the message floor) and
	// archiving the originals under archiveDir. compactStuck latches when the
	// checkpoint plus the minimum tail cannot buy enough room, so auto-compaction
	// pauses instead of looping. softCompactNoticed gates the one-shot soft-ratio
	// notice so it fires once per approach, not every turn.
	contextWindow          int
	runtimeContext         func() RuntimeContext
	runtimeState           atomic.Pointer[RuntimeContext]
	usageIdentity          atomic.Pointer[string]
	softCompactRatio       float64
	compactRatio           float64
	compactForceRatio      float64
	softCompactNoticed     bool
	autoCompactCooldown    bool
	compactionBackoffUntil time.Time
	recentKeep             int
	archiveDir             string
	compactStuck           bool
	consecutiveCompacts    int

	// stormSig / stormCount track a run of turns that keep failing the same way so
	// the loop can break a death-spiral. The signature is each call's (tool, error)
	// in order, NOT (tool, args): a stuck model reliably reworks the arguments
	// cosmetically (a re-worded essay, a reordered object) while the call fails
	// identically every time — keying on args misses the loop entirely (observed
	// live against truncated tool-call arguments). Paged tools also distinguish
	// the target and cursor when errors only report a valid range.
	// Reset whenever a turn does anything else
	// (a different failure shape, or any success). See applyStormBreaker.
	stormSig   string
	stormCount int

	// repeatSuccessCounts tracks write-like tool calls that have already
	// succeeded in this user turn. This catches the complementary loop shape to
	// stormSig: a model keeps doing the same successful write, so there is no
	// error for the failure-only storm breaker to see.
	repeatSuccessCounts   map[string]int
	backgroundExtractions map[string]*jobs.Job
}

// SetPlanMode flips the read-only gate. While true, executeOne refuses any
// non-ReadOnly tool the model calls and returns a "blocked" result instead of
// running it. The cache-friendly bits — system prompt, tools schema, message
// history — are left untouched, so the toggle costs nothing in cache hits.
func (a *Agent) SetPlanMode(v bool) {
	if a.planMode.Swap(v) != v {
		a.invalidateToolState()
	}
}

// SetGate installs the per-call permission gate. Used by `orca chat` to swap the
// headless gate built in setup for an interactive one that prompts the user;
// nil disables gating. Policy changes invalidate all scoped tool state.
func (a *Agent) SetGate(g Gate) {
	a.replaceGate(g, false)
}

// RelaxApproval replaces only the prompt policy in the same conversation.
// Pending calls still have to recheck permission under the new revision.
func (a *Agent) RelaxApproval(g Gate) {
	a.replaceGate(g, true)
}

func (a *Agent) replaceGate(g Gate, relaxing bool) {
	if nilutil.IsNil(g) {
		g = nil
	}
	a.gateMu.Lock()
	defer a.gateMu.Unlock()
	if !relaxing || a.gate == nil || g == nil {
		a.runtimeTools.reset(false)
		a.evidence.RetireCommands()
	}
	a.gate = g
	a.gateRevision++
}

// SetAsker installs the asker the `ask` tool uses to question the user.
// Interactive frontends wire one in; headless runs leave it nil.
func (a *Agent) SetAsker(as Asker) { a.asker = as }

// SetMemoryQueue installs the sink the remember/forget tools use to apply a
// memory change in the current session. The controller wires itself in.
func (a *Agent) SetMemoryQueue(q memory.Queue) { a.memQueue = q }

// SetPreEditHook installs the pre-edit snapshot hook (see onPreEdit). The
// controller wires it to its per-session checkpoint store; nil disables capture.
func (a *Agent) SetPreEditHook(fn func(diff.Change)) { a.onPreEdit = fn }

// SetPauseWait installs the cooperative pause gate used by interactive frontends.
// It is checked only between model/tool steps, so pause never interrupts a tool
// call or streamed response halfway through.
func (a *Agent) SetPauseWait(fn func(context.Context) error) { a.pauseWait = fn }

// Session returns the agent's current conversation, useful for persistence
// hooks that need to read the message log between turns. sessMu serialises this
// pointer read against SetSession, so a frontend (serve's concurrent /history and
// /new handlers) can't race the swap. The run loop touches a.session directly and
// only swaps it via SetSession while idle, so its reads need no lock.
func (a *Agent) Session() *Session {
	a.sessMu.Lock()
	defer a.sessMu.Unlock()
	return a.session
}

// SetSession replaces the agent's conversation wholesale. Used by
// `orca chat --resume` to load a saved JSONL transcript before the first turn,
// so the model picks up exactly where it left off. Callers serialise it against a
// running turn (it only fires while idle); sessMu guards the pointer swap itself.
func (a *Agent) SetSession(s *Session) {
	a.ResetToolState()
	a.sessMu.Lock()
	defer a.sessMu.Unlock()
	a.session = s
	a.resetCompactionState()
	if sink, ok := a.sink.(*sessionUsageSink); ok {
		a.sink = &sessionUsageSink{next: sink.next, session: s}
	}
	a.lastUsage.Store(nil)
	a.sessCacheHit.Store(0)
	a.sessCacheMiss.Store(0)
}

// LastUsage returns the most recent per-turn token telemetry the provider
// reported (nil if no turn has run yet). Context gauges use PromptTokens so the
// displayed occupancy matches provider accounting.
func (a *Agent) LastUsage() *provider.Usage {
	if u := a.Session().LastUsage(); u != nil {
		return u
	}
	return copyUsage(a.lastUsage.Load())
}

// SetLastUsageForTest seeds the latest provider usage for tests that need to
// assert provider-token accounting.
func (a *Agent) SetLastUsageForTest(u *provider.Usage) { a.lastUsage.Store(u) }

// SessionCache returns the cumulative cache hit/miss prompt tokens across every
// API call this session — the basis for the status line's aggregate hit-rate.
func (a *Agent) SessionCache() (hit, miss int) {
	u := a.Session().UsageStats()
	return u.CacheHitTokens, u.CacheMissTokens
}

// ContextWindow returns the configured context-window size in tokens. 0
// means compaction is disabled for this agent.
func (a *Agent) ContextWindow() int {
	if live := a.runtimeState.Load(); live != nil {
		return live.ContextWindow
	}
	return a.contextWindow
}

// PricingInfo reports whether this agent has a reliable configured price table.
// It does not snapshot time-based rates; each request still freezes those in the
// run loop immediately before the provider call.
func (a *Agent) PricingInfo() (bool, string) {
	if a == nil || a.pricing == nil {
		return false, ""
	}
	return true, a.pricing.Symbol()
}

// mid-turn steer marker.
const midTurnSteerPrefix = "[用户已排队一条中途引导。不要把它当作新任务；请在完成当前步骤后，仅将其作为当前任务的补充指导。]"

func midTurnSteerMessage(text string) string {
	return midTurnSteerPrefix + "\n" + promptprofile.EscapeHostTags(text)
}

// Steer queues a message for mid-turn injection.
func (a *Agent) Steer(text string) {
	a.SteerRich(RichInput{Text: text}, text, nil, "")
}

type steerInput struct {
	Input           RichInput
	Display         string
	ID              string
	AvailableImages []provider.ImageContent
	ack             chan error
}

// SteerRich accepts only host-validated attachment snapshots.
func (a *Agent) SteerRich(input RichInput, display string, available []provider.ImageContent, id string) {
	a.TrySteerRich(input, display, available, id)
}

// TrySteerRich returns a buffered receipt resolved when guidance is consumed or
// discarded. Admission and the final empty-queue seal share the same lock.
func (a *Agent) TrySteerRich(input RichInput, display string, available []provider.ImageContent, id string) (<-chan error, bool) {
	a.steerMu.Lock()
	defer a.steerMu.Unlock()
	if a.steerClosed {
		return nil, false
	}
	ack := make(chan error, 1)
	input.Images = append([]provider.ImageContent(nil), input.Images...)
	input.Files = cloneFileSnapshots(input.Files)
	a.steerQueue = append(a.steerQueue, steerInput{Input: input, Display: display, ID: id, AvailableImages: append([]provider.ImageContent(nil), available...), ack: ack})
	a.steerConsumed = false
	return ack, true
}

// SteerConsumed returns true when the steer queue became empty after the last consume.
func (a *Agent) SteerConsumed() bool {
	a.steerMu.Lock()
	defer a.steerMu.Unlock()
	return a.steerConsumed
}

func (a *Agent) consumeSteer() (steerInput, bool) {
	a.steerMu.Lock()
	defer a.steerMu.Unlock()
	if len(a.steerQueue) == 0 {
		return steerInput{}, false
	}
	t := a.steerQueue[0]
	a.steerQueue[0] = steerInput{}
	a.steerQueue = a.steerQueue[1:]
	a.steerConsumed = len(a.steerQueue) == 0
	return t, true
}

func (a *Agent) closeSteerQueue(cause error) {
	a.steerMu.Lock()
	defer a.steerMu.Unlock()
	a.steerClosed = true
	if cause == nil {
		cause = errors.New("task ended")
	}
	for _, guidance := range a.steerQueue {
		guidance.ack <- fmt.Errorf("guidance %q was not consumed; your draft is preserved: %w", guidance.ID, cause)
		close(guidance.ack)
	}
	a.steerQueue = nil
	a.steerConsumed = false
}

func (a *Agent) sealSteerIfEmpty() bool {
	a.steerMu.Lock()
	defer a.steerMu.Unlock()
	if len(a.steerQueue) != 0 {
		return false
	}
	a.steerClosed = true
	return true
}

// CompactRatio returns the fraction of the window at which auto-compaction
// fires (e.g. 0.8). The status line uses it to show headroom to the next compact.
func (a *Agent) CompactRatio() float64 { return a.compactRatio }

// CompactNow runs one compaction pass immediately, regardless of the
// usage-ratio threshold maybeCompact normally honours. Used by the chat
// TUI's `/compact` command so the user can reset the prefix before it
// naturally fills up.
func (a *Agent) CompactNow(ctx context.Context, instructions string) error {
	a.compactionBackoffUntil = time.Time{}
	return a.compact(ctx, "manual", instructions, true)
}

// Options configures an Agent.
type Options struct {
	MaxSteps int
	// MaxStepsKey names the configuration knob shown when the MaxSteps guard is
	// hit. Empty defaults to agent.max_steps.
	MaxStepsKey string
	Temperature float64
	Pricing     *provider.Pricing // optional, for per-turn cost display
	// ProviderEndpoint is the actual configured endpoint used for this agent's
	// requests. It is required for authoritative provider-specific cost claims.
	ProviderEndpoint string

	// Gate is the per-call permission gate. nil disables gating.
	Gate         Gate
	RuntimeTools *RuntimeTools
	// LegacySystemPrompt is only prepended on the wire for old sessions
	// whose first message is already user input. Do not shift checkpoints.
	LegacySystemPrompt string

	// Context management. ContextWindow <= 0 disables compaction. Ratios and
	// RecentKeep fall back to defaults when unset.
	ContextWindow     int
	RuntimeContext    func() RuntimeContext
	SoftCompactRatio  float64
	CompactRatio      float64
	CompactForceRatio float64
	RecentKeep        int
	ArchiveDir        string

	// Hooks fires PreToolUse / PostToolUse shell hooks around tool calls. nil
	// disables hook firing.
	Hooks ToolHooks

	// Jobs is the session's background-job manager (nil disables background tools).
	Jobs *jobs.Manager

	// ProjectChecks are host-observable structured checks extracted during boot.
	ProjectChecks                []instruction.VerifyCheck
	RequirePostWriteVerification bool
	PauseWait                    func(context.Context) error
	ImageLoader                  func(context.Context, provider.ImageContent) (provider.ImageContent, error)
}

// New constructs an Agent. MaxSteps <= 0 means no cap — the run loop continues
// until the model gives a final answer, the context is cancelled, or the
// provider errors (compaction keeps the context bounded). A nil sink is replaced
// with event.Discard so the agent can always emit unconditionally.
func New(prov provider.Provider, tools *tool.Registry, session *Session, opts Options, sink event.Sink) *Agent {
	if opts.SoftCompactRatio <= 0 {
		opts.SoftCompactRatio = defaultSoftCompactRatio
	}
	if opts.CompactRatio <= 0 {
		opts.CompactRatio = defaultCompactRatio
	}
	if opts.CompactForceRatio <= 0 {
		opts.CompactForceRatio = defaultCompactForceRatio
	}
	if opts.RecentKeep <= 0 {
		opts.RecentKeep = minRecentKeep
	}
	if nilutil.IsNil(sink) {
		sink = event.Discard
	}
	gate := opts.Gate
	if nilutil.IsNil(gate) {
		gate = nil
	}
	hooks := opts.Hooks
	if nilutil.IsNil(hooks) {
		hooks = nil
	}
	maxStepsKey := opts.MaxStepsKey
	if strings.TrimSpace(maxStepsKey) == "" {
		maxStepsKey = "agent.max_steps"
	}
	a := &Agent{
		prov:                         prov,
		tools:                        tools,
		session:                      session,
		maxSteps:                     opts.MaxSteps,
		maxStepsKey:                  maxStepsKey,
		temperature:                  opts.Temperature,
		pricing:                      opts.Pricing,
		providerEndpoint:             strings.TrimSpace(opts.ProviderEndpoint),
		sink:                         sink,
		gate:                         gate,
		runtimeTools:                 opts.RuntimeTools,
		legacySystemPrompt:           opts.LegacySystemPrompt,
		hooks:                        hooks,
		jobs:                         opts.Jobs,
		evidence:                     evidence.NewLedger(),
		projectChecks:                append([]instruction.VerifyCheck(nil), opts.ProjectChecks...),
		requirePostWriteVerification: opts.RequirePostWriteVerification,
		contextWindow:                opts.ContextWindow,
		runtimeContext:               opts.RuntimeContext,
		softCompactRatio:             opts.SoftCompactRatio,
		compactRatio:                 opts.CompactRatio,
		compactForceRatio:            opts.CompactForceRatio,
		recentKeep:                   opts.RecentKeep,
		archiveDir:                   opts.ArchiveDir,
		pauseWait:                    opts.PauseWait,
		imageLoader:                  opts.ImageLoader,
		missingImages:                map[string]bool{},
		imageCache:                   map[string]provider.ImageContent{},
		steerClosed:                  true,
	}
	a.sink = &sessionUsageSink{next: sink, session: session}
	return a
}

// Run appends the user input and drives the tool loop until the model returns a
// final answer (no tool calls), the context is cancelled, or the provider errors.
// With maxSteps <= 0 the loop is unbounded — the natural termination is the model
// finishing, and the real safety bounds are user cancellation and compaction, not
// a round count. A positive maxSteps imposes an optional hard guard, surfaced as
// a resumable notice when hit.
func (a *Agent) Run(ctx context.Context, input string) error {
	return a.RunRich(ctx, RichInput{Text: input})
}

func (a *Agent) RunRich(ctx context.Context, input RichInput) error {
	return a.runRich(ctx, input, false)
}

// Only the coordinator can initiate a handoff, never quoted user text.
func (a *Agent) runRich(ctx context.Context, input RichInput, executorHandoff bool) (runErr error) {
	return a.runLoop(ctx, input, executorHandoff, nil)
}

func (a *Agent) runLoop(ctx context.Context, input RichInput, executorHandoff bool, resume *BackgroundWait) (runErr error) {
	ctx = context.WithValue(ctx, usageSessionKey{}, rootUsageSession(a.sink))
	ctx, endTurn := WithParentTurn(ctx)
	defer endTurn()
	var releaseTask func()
	defer func() {
		if releaseTask != nil {
			releaseTask()
		}
	}()
	defer func() { a.closeSteerQueue(runErr) }()
	a.steerMu.Lock()
	a.steerClosed = false
	a.steerConsumed = false
	a.steerMu.Unlock()
	if resume == nil {
		if a.evidence != nil {
			a.evidence.Reset()
		}
		a.repeatSuccessCounts = nil
		for key, job := range a.backgroundExtractions {
			if job.ExecutionStatus() != jobs.Running {
				delete(a.backgroundExtractions, key)
			}
		}
		a.stormSig, a.stormCount = "", 0
	}
	ctx = withCommandRefusals(ctx)
	turnID, _ := ParentTurn(ctx)
	a.sink.Emit(event.Event{Kind: event.TurnStarted, TurnID: turnID})
	if resume == nil {
		ctx = a.appendTurnInput(ctx, provider.Message{Role: provider.RoleUser, Content: input.Text, Images: append([]provider.ImageContent(nil), input.Images...), Files: cloneFileSnapshots(input.Files)})
	}

	// Admission can wait or fail; preserve accepted input and initialize guidance
	// first, while keeping every model/tool iteration inside the acquired scope.
	// A child using a different source must not inherit its parent's policy.
	ctx = provider.WithSerialTaskTools(ctx, false)
	if scoped, ok := a.prov.(provider.TaskProvider); ok {
		parentTaskID, _ := ParentTurn(ctx)
		taskCtx, release, err := scoped.BeginTask(ctx, a.session.ConversationID(), parentTaskID)
		if err != nil {
			return err
		}
		releaseTask = release
		ctx = taskCtx
	}
	defer func() {
		if runErr != nil && ctx.Err() != nil {
			if wait, ok := runErr.(*BackgroundWait); ok {
				wait.Cancel()
			}
			runErr = completionFailure(ctx, runErr)
		}
	}()

	finalReadinessBlocks := 0
	readinessFailureCount := 0
	emptyFinalBlocks := 0
	handoffNudges := 0
	usedAnyTool := false
	streamRecoveries := 0
	var pendingImages []queuedImage
	var progress callProgress
	var series serialFiles
	var failures unchangedFailures
	var polls idlePolls
	var reminder string
	startStep := 0
	if resume != nil {
		startStep = resume.nextStep
		usedAnyTool = true
		if !resume.Authorized(a) {
			return ErrStaleBackground
		}
		failures = resume.timeouts
	}
	for step := startStep; a.maxSteps <= 0 || step < a.maxSteps; step++ {
		if err := ctx.Err(); err != nil {
			return err
		}
		if a.pauseWait != nil {
			if err := a.pauseWait(ctx); err != nil {
				return err
			}
		}
		if err := ctx.Err(); err != nil {
			return err
		}
		// Consume a queued steer and persist it to the session so it
		// survives tab switches and history replay. The model sees it as
		// guidance (with a prefix), not a new task. One cache miss per
		// steer is unavoidable — the model must see the new instruction.
		if guidance, ok := a.consumeSteer(); ok {
			// A new user instruction may be a correction. It never grants permission.
			ctx = newCommandRefusals(ctx)
			if turn, ok := controllerTurnFor(ctx, a); ok && guidance.Display == guidance.Input.Text {
				if files := explicitFileTools(guidance.Display); files != nil {
					turn.files = files
					ctx = context.WithValue(ctx, controllerTurnKey{}, turn)
				}
			}
			progress = callProgress{}
			series = serialFiles{}
			failures = unchangedFailures{}
			a.stormSig, a.stormCount = "", 0
			polls = idlePolls{}
			reminder = ""
			messageID := a.session.AddWithDisplay(provider.Message{Role: provider.RoleUser, Content: midTurnSteerMessage(guidance.Input.Text), Images: guidance.Input.Images, Files: cloneFileSnapshots(guidance.Input.Files)}, guidance.Display)
			ctx = WithTurnImages(ctx, append(TurnImages(ctx), guidance.AvailableImages...))
			guidance.ack <- nil
			close(guidance.ack)
			a.sink.Emit(event.Event{Kind: event.Steer, Text: guidance.Display, MessageID: messageID, ItemID: guidance.ID})
		}
		frame := requestFrame{schemas: a.turnFileTools(ctx).selectSchemas(a.toolSchemas()), images: pendingImages, reminder: reminder, completed: a.commandNotice(ctx)}
		if failures.deniedBy != nil && !a.denialCurrent(*failures.deniedBy, true) {
			failures = unchangedFailures{}
			frame.reminder = ""
		}
		wrapping := frame.completed == "" && a.shouldWrapUp(&progress, failures)
		wrapNotice := stalledNotice
		if wrapping {
			frame.schemas = nil
			frame.reminder = stalledRequest
			if failures.denied >= denialLimit {
				frame.reminder, wrapNotice = denialRequest, denialNotice
			}
			a.sink.Emit(event.Event{Kind: event.Notice, Level: event.LevelWarn, Text: wrapNotice})
		}
		prefixShape := a.capturePrefixShape(frame.schemas)
		prevPrefixShape := a.lastPrefixShape
		if !a.haveLastPrefixShape {
			prevPrefixShape = prefixShape
		}

		requestPricing := a.pricing.SnapshotAt(time.Now())
		requestID := event.NewRequestID()
		text, reasoning, signature, calls, usage, interrupted, partialToolStarted, err := a.stream(ctx, step+1, requestID, frame)
		pendingImages, reminder = nil, ""
		if err != nil {
			if ctx.Err() != nil || provider.ReplayForbidden(err) {
				if text != "" || reasoning.content != "" || reasoning.protocol != nil {
					a.session.Add(provider.Message{Role: provider.RoleAssistant, Content: text, ReasoningContent: reasoning.content, ProtocolReasoningContent: reasoning.protocol, ReasoningSignature: signature})
				}
				return completionFailure(ctx, err)
			}
			if interrupted && streamRecoveries < maxStreamRecoveries {
				streamRecoveries++
				if hasVisibleFinalAnswer(text) {
					a.session.Add(provider.Message{
						Role:                     provider.RoleAssistant,
						Content:                  text,
						ReasoningContent:         reasoning.content,
						ProtocolReasoningContent: reasoning.protocol,
						ReasoningSignature:       signature,
					})
				}
				a.session.Add(provider.Message{
					Role:    provider.RoleUser,
					Content: streamRecoveryMessage(hasVisibleFinalAnswer(text), partialToolStarted),
				})
				a.sink.Emit(event.Event{Kind: event.Retrying, RetryAttempt: streamRecoveries, RetryMax: maxStreamRecoveries})
				step-- // recovery retries do not consume the tool-round maxSteps budget
				continue
			}
			return err
		}
		streamRecoveries = 0
		cacheDiagnostics := CompareShape(prevPrefixShape, prefixShape, usage)
		a.lastPrefixShape = prefixShape
		a.haveLastPrefixShape = true
		if usageHasTokens(usage) {
			a.sink.Emit(event.Event{Kind: event.Usage, RequestID: requestID, ProviderEndpoint: a.providerEndpoint, Usage: usage, Pricing: requestPricing,
				CacheDiagnostics: &cacheDiagnostics,
				SessionHit:       int(a.sessCacheHit.Load()), SessionMiss: int(a.sessCacheMiss.Load())})
		}
		if msg, ok := finishReasonMessage(usage); ok {
			a.sink.Emit(event.Event{Kind: event.Notice, Level: event.LevelWarn, Text: msg})
		}
		// Presentation/usage callbacks may cancel after the stream has completed.
		// Keep the received answer and real usage, but never dispatch its calls.
		if ctx.Err() != nil {
			a.session.Add(provider.Message{Role: provider.RoleAssistant, Content: text, ReasoningContent: reasoning.content, ProtocolReasoningContent: reasoning.protocol, ReasoningSignature: signature, ToolCalls: calls})
			for _, call := range calls {
				result := "error: context canceled (not executed)"
				a.session.AddToolResult(provider.Message{Role: provider.RoleTool, ToolCallID: call.ID, Name: call.Name, Content: result}, "stopped", context.Canceled.Error())
				a.sink.Emit(event.Event{Kind: event.ToolResult, Tool: event.Tool{ID: call.ID, Name: call.Name, Args: call.Arguments, Output: result, Err: context.Canceled.Error(), ReadOnly: a.toolReadOnly(call.Name)}})
			}
			return provider.CancellationError(ctx)
		}

		// Keep the display text and the original protocol block separately so
		// hooks cannot change the reasoning replayed with DeepSeek tool history.
		a.session.Add(provider.Message{
			Role:                     provider.RoleAssistant,
			Content:                  text,
			ReasoningContent:         reasoning.content,
			ProtocolReasoningContent: reasoning.protocol,
			ReasoningSignature:       signature,
			ToolCalls:                calls,
		})

		if wrapping && len(calls) > 0 {
			for _, call := range calls {
				a.session.AddToolResult(provider.Message{Role: provider.RoleTool, ToolCallID: call.ID, Name: call.Name, Content: "blocked: " + wrapNotice}, "stopped", wrapNotice)
				a.sink.Emit(event.Event{Kind: event.ToolResult, Tool: event.Tool{ID: call.ID, Name: call.Name, Args: call.Arguments, Err: wrapNotice, ReadOnly: a.toolReadOnly(call.Name)}})
			}
			return errors.New(wrapNotice)
		}
		if len(calls) == 0 {
			polls = idlePolls{}
			readiness := a.finalReadinessCheck()
			if readiness.reason != "" {
				lastStep := a.maxSteps > 0 && step+1 >= a.maxSteps
				// The first request after a failed background command already
				// received its terminal error. Do not invent another user turn
				// just to report it twice. Independent checks still apply.
				reported := resume != nil && step == startStep && readiness.failedAction &&
					!readiness.pendingCommand && readiness.incompleteTodos == 0 && readiness.missingProjectChecks == 0
				if reported {
					readinessFailureCount = a.evidence.FailureCount()
				}
				if !reported && !wrapping && finalReadinessBlocks == 0 && !(readiness.pendingOnly() && lastStep) {
					finalReadinessBlocks = 1
					readinessFailureCount = a.evidence.FailureCount()
					event.RecordReadinessAudit(a.sink, readiness.audit(evidence.ReadinessBlocked, false))
					a.sink.Emit(event.Event{Kind: event.Notice, Level: event.LevelInfo, Text: readinessRetryNotice})
					a.session.Add(provider.Message{Role: provider.RoleUser, Content: finalReadinessRetryMessage(readiness.reason)})
					a.maybeCompact(ctx, usage)
					continue
				}
				// A failed attempt that was recovered, or a rejected checklist
				// update, must not turn a pending task list into a terminal error.
				if readiness.failedAction && a.evidence.FailureCount() > readinessFailureCount {
					event.RecordReadinessAudit(a.sink, readiness.audit(evidence.ReadinessErrored, false))
					return errors.New(readinessFailureNotice)
				}
				event.RecordReadinessAudit(a.sink, readiness.audit(evidence.ReadinessAllowed, !readiness.pendingCommand))
				if readiness.pendingCommand || readiness.failedAction || readiness.missingProjectChecks > 0 {
					a.sink.Emit(event.Event{Kind: event.Notice, Level: event.LevelWarn, Text: readinessUnverifiedNotice})
				} else {
					a.sink.Emit(event.Event{Kind: event.Notice, Level: event.LevelInfo, Text: readinessPendingNotice})
				}
				readiness.applies = false
			}
			if !hasVisibleFinalAnswer(text) {
				emptyFinalBlocks++
				if wrapping || emptyFinalBlocks >= maxEmptyFinalBlocks {
					return fmt.Errorf("model finished without a visible final answer %d times", emptyFinalBlocks)
				}
				a.sink.Emit(event.Event{Kind: event.Notice, Level: event.LevelWarn, Text: "empty final answer blocked: model returned no visible answer text; retrying"})
				a.session.Add(provider.Message{Role: provider.RoleUser, Content: emptyFinalRetryMessage()})
				a.maybeCompact(ctx, usage)
				continue
			}
			if executorHandoff && !usedAnyTool && handoffNudges < maxExecutorHandoffNudges {
				handoffNudges++
				a.sink.Emit(event.Event{Kind: event.Notice, Level: event.LevelWarn, Text: "executor answered without taking any action; nudging it to use its tools"})
				a.session.Add(provider.Message{Role: provider.RoleUser, Content: executorHandoffRetryMessage()})
				a.maybeCompact(ctx, usage)
				continue
			}
			if readiness.advisory != "" {
				a.sink.Emit(event.Event{Kind: event.Notice, Level: event.LevelInfo, Text: "verification suggestion: " + readiness.advisory})
			}
			if readiness.applies {
				event.RecordReadinessAudit(a.sink, readiness.audit(evidence.ReadinessAllowed, finalReadinessBlocks > 0))
			}
			if ctx.Err() != nil {
				return provider.CancellationError(ctx)
			}
			if !a.sealSteerIfEmpty() {
				continue
			}
			a.sink.Emit(event.Event{Kind: event.AnswerCommitted, Text: text})
			return nil // model gave a final answer
		}
		emptyFinalBlocks = 0
		usedAnyTool = true

		// Cancellation still flows through the normal batch path so every
		// announced tool call receives its stopped result.
		pollID := polls.before(ctx, calls)
		batchCtx := a.withMediaBatch(ctx, calls, a.maxSteps > 0 && step+1 == a.maxSteps)
		results, outcomes := a.executeBatchOutcomes(batchCtx, calls)
		polls.after(pollID, outcomes)
		reminder = progress.observe(calls, outcomes)
		if hint := series.observe(calls, outcomes); reminder == "" {
			reminder = hint
		}
		for i, call := range calls {
			if img := outcomes[i].image; img.Data != "" && outcomes[i].errMsg == "" {
				pendingImages = append(pendingImages, img)
			}
			status := "done"
			if outcomes[i].errMsg != "" {
				status = "error"
				if ctx.Err() != nil {
					status = "stopped"
				}
			}
			a.session.AddToolResult(provider.Message{
				Role:           provider.RoleTool,
				Content:        results[i],
				ToolResultRefs: outcomes[i].refs,
				ToolCallID:     call.ID,
				Name:           call.Name,
			}, status, outcomes[i].errMsg)
		}
		if wait := a.backgroundWait(ctx, calls, outcomes, step+1); wait != nil {
			// Yield only after the entire assistant/tool batch has committed.
			// No polling, wrap-up call or compaction while waiting.
			wait.trackTimeouts(calls, failures)
			return wait
		}
		failures.observe(calls, outcomes)
		if failures.denied == denialHintAt {
			reminder = denialHint
		}
		if err := ctx.Err(); err != nil {
			return err
		}
		if a.pauseWait != nil {
			if err := a.pauseWait(ctx); err != nil {
				return err
			}
		}

		// The prompt only grows from here; compact before the next turn so it
		// stays within the model's window.
		a.maybeCompact(ctx, usage)
	}
	// Only reached when a positive maxSteps guard is configured. The work so far
	// is already in the session, so the user can just send another message to pick
	// up where it left off.
	return fmt.Errorf("paused after %d tool-call rounds (%s) — the work so far is saved; send another message to continue, or set %s higher or to 0 for no limit", a.maxSteps, a.maxStepsKey, a.maxStepsKey)
}

func (a *Agent) finalReadinessFailure() string {
	return a.finalReadinessCheck().reason
}

type finalReadinessCheck struct {
	applies              bool
	failedAction         bool
	pendingCommand       bool
	reason               string
	advisory             string
	missingProjectChecks int
	incompleteTodos      int
}

func (c finalReadinessCheck) pendingOnly() bool {
	return c.pendingCommand && !c.failedAction && c.incompleteTodos == 0 && c.missingProjectChecks == 0
}

func (c finalReadinessCheck) audit(result evidence.ReadinessAuditResult, recovered bool) evidence.ReadinessAudit {
	return evidence.ReadinessAudit{
		Result:                 result,
		Recovered:              recovered,
		MissingProjectChecks:   c.missingProjectChecks,
		IncompleteTodos:        c.incompleteTodos,
		CommandMismatchMissing: c.missingProjectChecks,
	}
}

func (a *Agent) finalReadinessCheck() finalReadinessCheck {
	if a.evidence == nil {
		return finalReadinessCheck{}
	}
	var missing []string
	var advisory []string
	out := finalReadinessCheck{}
	if a.evidence.PendingCommand("") {
		out.applies, out.pendingCommand = true, true
		missing = append(missing, "foreground command still running or output unread. Reuse the existing session with job_output, not a new launch. If needed, wait once with a short timeout or drain unread output without offset. If blocked, interactive, persistent or asked not to wait, report what remains unverified instead of polling indefinitely")
	}
	if !a.planMode.Load() {
		if incomplete, hasTodos := a.evidence.IncompleteLatestTodos(); hasTodos && len(incomplete) > 0 {
			out.applies = true
			out.incompleteTodos = len(incomplete)
			missing = append(missing, finalReadinessIncompleteTodos(incomplete))
		}
	}
	if failed, ok := a.evidence.LatestUnrecoveredFailure(); ok {
		out.applies = true
		out.failedAction = true
		toolName := strings.TrimSpace(failed.ToolName)
		if toolName == "" {
			toolName = "tool"
		}
		missing = append(missing, fmt.Sprintf("latest %s action failed", toolName))
	}
	writer, hasWriter := a.evidence.LatestSuccessfulWriterIndex()
	if !hasWriter {
		if len(missing) > 0 {
			out.reason = strings.Join(missing, "; ")
		}
		return out
	}
	hasProjectChecks := len(a.projectChecks) > 0
	hasTodoReceipt := a.evidence.HasSuccessfulTodoWrite()
	if !hasProjectChecks && !hasTodoReceipt && !a.requirePostWriteVerification && len(missing) == 0 {
		return finalReadinessCheck{}
	}
	out.applies = true
	for _, check := range a.projectChecks {
		command := strings.TrimSpace(check.Command)
		if command == "" {
			continue
		}
		if !a.evidence.HasSuccessfulCommandAfter(command, writer) {
			out.missingProjectChecks++
			if out.pendingCommand && a.evidence.PendingCheckAfter(command, writer) {
				missing = append(missing, "collect the pending project check before considering another run")
				continue
			}
			missing = append(missing, fmt.Sprintf("run %q from %s after the latest write", command, finalReadinessCheckSource(check)))
		}
	}
	if a.requirePostWriteVerification && !hasProjectChecks && !a.evidence.HasSuccessfulVerificationAfter(writer) {
		out.missingProjectChecks++
		advisory = append(advisory, "consider a relevant test, build, lint, typecheck, parser check, read-back, or git diff --check after the latest write")
	}

	out.advisory = strings.Join(advisory, "; ")
	if len(missing) == 0 {
		return out
	}
	out.reason = strings.Join(missing, "; ")
	return out
}

func finalReadinessIncompleteTodos(items []evidence.TodoStepMatch) string {
	parts := make([]string, 0, len(items))
	for _, item := range items {
		label := strings.TrimSpace(item.Content)
		if label == "" {
			label = fmt.Sprintf("todo %d", item.Index)
		}
		parts = append(parts, fmt.Sprintf("%s: %s", label, item.Status))
	}
	return "latest successful todo_write still has incomplete items: " + strings.Join(parts, ", ")
}

func finalReadinessCheckSource(check instruction.VerifyCheck) string {
	source := strings.TrimSpace(check.SourcePath)
	if source == "" {
		source = "project memory"
	}
	if check.Line > 0 {
		return fmt.Sprintf("%s:%d", source, check.Line)
	}
	return source
}

const (
	readinessRetryNotice      = "Checking unfinished tasks and verification results before finishing."
	readinessPendingNotice    = "The task list still has unfinished items. They have not been marked complete."
	readinessUnverifiedNotice = "Some results remain unverified. Review the tool results before relying on this response."
	readinessFailureNotice    = "A tool action is still failing after a follow-up check. Review the failed tool result before continuing; completed work and the task list have been kept."
)

func finalReadinessRetryMessage(reason string) string {
	return "Host final-answer readiness check failed: " + reason + "\n\nReview the last result against the user's actual goal. A reported error or nonzero exit can itself be the requested observation. In that case report the verified result in the exact requested format, without retrying or claiming the command succeeded. Otherwise continue only necessary, authorized work. Do not repeat successful or one-shot actions. Update tasks only for verified completions and explain what remains pending or blocked."
}

func executorHandoffRetryMessage() string {
	return `You are already in the executor phase; the planner's read-only constraints do not apply to you.

Do not answer as the planner, and do not ask how to trigger the executor.
Use your available tools now to carry out the task. If a write or command is blocked by permissions or workspace boundaries, explain the specific blocker and ask for the needed approval or path.`
}

func hasVisibleFinalAnswer(text string) bool {
	return strings.TrimSpace(text) != ""
}

func emptyFinalRetryMessage() string {
	return "The previous assistant response finished without any visible answer text. Continue the same task now and provide a concise visible answer to the user. Do not send only reasoning content."
}

func streamRecoveryMessage(hasPartialText, hadPartialTool bool) string {
	switch {
	case hadPartialTool:
		return "The previous assistant response was interrupted while a tool call was streaming. Continue the same task now. If a tool is still needed, start a fresh complete tool call from scratch; do not rely on any incomplete tool arguments from the interrupted stream."
	case hasPartialText:
		return "The previous assistant response was interrupted during streaming. Continue the same task after the partial assistant message already shown above. Do not repeat text that is already visible."
	default:
		return "The previous assistant response was interrupted before visible answer text was completed. Continue the same task now and provide the next useful response."
	}
}

type turnReasoning struct {
	content  string
	protocol *string
}

func completionFailure(ctx context.Context, err error) error {
	if ctx.Err() == nil {
		return err
	}
	cancelled := provider.CancellationError(ctx)
	if errors.Is(err, ctx.Err()) && cancelled == ctx.Err() {
		return err
	}
	if provider.ReplayForbidden(err) {
		return errors.Join(err, cancelled)
	}
	return cancelled
}

// stream runs one completion, emitting reasoning and text deltas as typed
// events and collecting complete tool calls. A Message event closes the text
// stream so a sink can re-render the streamed raw text as styled markdown. The
// accumulated text and reasoning are also returned so the caller can round-trip
// reasoning on the next turn.
func (a *Agent) stream(ctx context.Context, turn int, requestID string, frame requestFrame) (string, turnReasoning, string, []provider.ToolCall, *provider.Usage, bool, bool, error) {
	if err := ctx.Err(); err != nil {
		return "", turnReasoning{}, "", nil, nil, false, false, provider.CancellationError(ctx)
	}
	a.refreshRuntimeContext()
	if err := ctx.Err(); err != nil {
		return "", turnReasoning{}, "", nil, nil, false, false, provider.CancellationError(ctx)
	}
	measurement := newRequestMeasurement(requestID, true)
	if runtime := a.runtimeState.Load(); runtime != nil {
		measurement.request.Runtime = *runtime
	}
	messages := a.hydrateImageMessages(ctx, a.withCurrentResultRefs(a.projectTurn(ctx, a.requestMessages())))
	if len(frame.images) != 0 {
		ctx = provider.WithoutRequestReplay(ctx)
	}
	messages = frame.appendTo(messages)
	measurement.request.PromptChars = charsOfMessages(messages)
	measurement.request.ContextEpoch = a.session.ContextEpoch()
	measurement.request.ModelIdentity = a.UsageIdentity()
	turnID, _ := ParentTurn(ctx)
	measurement.request.MainTurnID = turnID
	a.sink.Emit(event.Event{Kind: event.ChildStarted, RequestID: requestID, ParentTurnID: turnID, ChildID: RequestLifecyclePrefix + a.session.ConversationID()})
	defer func() {
		a.session.RecordRequest(measurement.receipt())
		a.sink.Emit(event.Event{Kind: event.ChildDone, RequestID: requestID, ParentTurnID: turnID, ChildID: RequestLifecyclePrefix + a.session.ConversationID(), Usage: measurement.receipt().Usage})
		u := a.session.UsageStats()
		a.sessCacheHit.Store(int64(u.CacheHitTokens))
		a.sessCacheMiss.Store(int64(u.CacheMissTokens))
	}()
	ctx = provider.WithRetryNotify(ctx, func(info provider.RetryInfo) {
		a.sink.Emit(event.Event{Kind: event.Retrying, RetryAttempt: info.Attempt, RetryMax: info.Max})
	})
	// The turn can signal cancellation before it propagates to requestCtx.
	// Read the shared no-replay diagnostic from the context we select on.
	ctx = provider.WithCancellationDiagnostic(ctx)
	requestCtx, cancelRequest := context.WithCancel(ctx)
	defer cancelRequest()
	parentTaskID, _ := ParentTurn(ctx)
	req := provider.Request{
		ParentTaskID:   parentTaskID,
		ConversationID: a.session.ConversationID(),
		ContextEpoch:   a.session.ContextEpoch(),
		RequestID:      requestID,
		Purpose:        provider.RequestPurposeTurn,
		Messages:       messages,
		Tools:          frame.schemas,
		Temperature:    a.temperature,
	}
	req.PromptBytes = &provider.PromptBytes{}
	if err := frame.checkImages(requestCtx, a); err != nil {
		return "", turnReasoning{}, "", nil, nil, false, false, err
	}
	ch, err := a.prov.Stream(requestCtx, req)
	measurement.request.Composition = estimateComposition(*req.PromptBytes)
	if err != nil {
		return "", turnReasoning{}, "", nil, nil, false, false, a.runtimeContextError(completionFailure(ctx, err))
	}

	// A PostLLMCall hook rewrites the whole reasoning block, so when one is wired
	// up we buffer reasoning silently and emit the transformed text once after the
	// stream. With no such hook the reasoning streams live, chunk by chunk, as
	// before — the common case must not lose its live "thinking…" display.
	transformReasoning := a.hooks != nil && a.hooks.HasPostLLMCall()

	var text, reasoning strings.Builder
	var signature string // provider-issued proof for the reasoning (Anthropic thinking)
	var calls []provider.ToolCall
	ids := dispatchIDs{}
	var usage *provider.Usage
	var partialToolStarted bool
	var reasoningReceived bool
	finishReasoning := func() (stored turnReasoning, display string) {
		original := reasoning.String()
		display = original
		if transformReasoning && original != "" {
			display = a.hooks.PostLLMCall(ctx, original, turn)
			if display != "" {
				a.sink.Emit(event.Event{Kind: event.Reasoning, Text: display})
			}
		}
		stored.content = display
		if reasoningReceived {
			stored.protocol = &original
		}
		if signature != "" {
			stored.content = original
		}
		return stored, display
	}
	cancelled := func() (string, turnReasoning, string, []provider.ToolCall, *provider.Usage, bool, bool, error) {
		measurement.finish()
		stored, _ := finishReasoning()
		return text.String(), stored, signature, nil, usage, false, partialToolStarted, provider.CancellationError(ctx)
	}
streamLoop:
	for {
		if ctx.Err() != nil {
			return cancelled()
		}
		var chunk provider.Chunk
		select {
		case <-ctx.Done():
			return cancelled()
		case next, ok := <-ch:
			if !ok {
				measurement.finish()
				break streamLoop
			}
			chunk = next
		}
		if ctx.Err() != nil {
			return cancelled()
		}
		waitingForFirst := measurement.first.IsZero()
		measurement.observe(chunk)
		if waitingForFirst && !measurement.first.IsZero() {
			// Publish the first token without advancing window occupancy mid-stream.
			ms := float64(measurement.first.Sub(measurement.started)) / float64(time.Millisecond)
			a.session.RecordRequest(RequestReceipt{ID: requestID, MainTurnID: turnID, TTFTMs: &ms})
		}
		switch chunk.Type {
		case provider.ChunkDone:
			break streamLoop
		case provider.ChunkReasoning:
			reasoningReceived = true
			reasoning.WriteString(chunk.Text)
			if chunk.Signature != "" {
				signature = chunk.Signature
			}
			if chunk.Text != "" && !transformReasoning {
				a.sink.Emit(event.Event{Kind: event.Reasoning, Text: chunk.Text})
			}
		case provider.ChunkText:
			text.WriteString(chunk.Text)
			a.sink.Emit(event.Event{Kind: event.Text, Text: chunk.Text})
		case provider.ChunkToolCallStart:
			partialToolStarted = true
			// Surface the tool card as soon as the call begins — before its
			// (possibly large) arguments finish streaming — so the user sees it
			// working instead of a stall. executeBatch emits the full dispatch
			// (with args) once the call completes; the frontend merges by ID.
			if tc := chunk.ToolCall; tc != nil && ids.announce(tc.ID) {
				a.sink.Emit(event.Event{Kind: event.ToolDispatch, Tool: event.Tool{
					ID: tc.ID, Name: tc.Name, ReadOnly: a.toolReadOnly(tc.Name), Partial: true,
				}})
			}
		case provider.ChunkToolCall:
			partialToolStarted = true
			if tc := chunk.ToolCall; tc != nil {
				calls = append(calls, ids.complete(*tc))
			}
		case provider.ChunkUsage:
			// The stream contract returns the provider's original receipt. The
			// independent measurement merges snapshots for accounting, not control flow.
			if chunk.Usage != nil {
				usage = chunk.Usage
			}
		case provider.ChunkError:
			streamErr := a.runtimeContextError(chunk.Err)
			if provider.ReplayForbidden(streamErr) {
				// Preserve received progress without offering tools or recovery from
				// an uncertain request, even when it also wraps an interruption.
				cancelRequest()
				stored, _ := finishReasoning()
				return text.String(), stored, signature, nil, usage, false, partialToolStarted, streamErr
			}
			if provider.IsStreamInterrupted(chunk.Err) {
				stored, _ := finishReasoning()
				return text.String(), stored, signature, calls, usage, true, partialToolStarted, chunk.Err
			}
			return "", turnReasoning{}, "", nil, nil, false, false, chunk.Err
		}
	}
	// Release this completion before hooks or the next tool/model iteration.
	// The parent turn context remains live for the rest of the task.
	cancelRequest()
	if ctx.Err() != nil {
		return cancelled()
	}
	// With a PostLLMCall hook, the live stream was suppressed above; transform the
	// full reasoning now and emit it once so the sink never sees the untranslated
	// text. Without a hook this is skipped — the chunk-by-chunk events already fired.
	stored, display := finishReasoning()
	// Close the text stream: a sink may re-render the streamed raw text as
	// styled markdown now that it is complete. Reasoning rides along so the sink
	// has the full chain if it wants it.
	if text.Len() > 0 || display != "" {
		a.sink.Emit(event.Event{Kind: event.Message, Text: text.String(), Reasoning: display})
	}
	return text.String(), stored, signature, calls, usage, false, false, nil
}

func usageHasTokens(u *provider.Usage) bool {
	return u != nil && (u.TotalTokens > 0 || u.PromptTokens > 0 || u.CompletionTokens > 0 || u.CacheHitTokens > 0 || u.CacheMissTokens > 0 || u.ReasoningTokens > 0)
}

func (a *Agent) hydrateImageMessages(ctx context.Context, messages []provider.Message) []provider.Message {
	messages = cloneMessageFileSnapshots(messages)
	if a.imageLoader == nil {
		return messages
	}
	out := append([]provider.Message(nil), messages...)
	for i := range out {
		if len(out[i].Images) == 0 {
			continue
		}
		images := make([]provider.ImageContent, 0, len(out[i].Images))
		for _, image := range out[i].Images {
			// Fresh host-validated snapshots take precedence over older path caches.
			if image.Data != "" {
				images = append(images, image)
				continue
			}
			if cached, ok := a.imageCache[image.Path]; ok {
				images = append(images, cached)
				continue
			}
			hydrated, err := a.imageLoader(ctx, image)
			if err != nil {
				if !a.missingImages[image.Path] {
					a.missingImages[image.Path] = true
					a.sink.Emit(event.Event{Kind: event.Notice, Level: event.LevelWarn, Text: "image attachment is unavailable and was omitted: " + image.Path})
				}
				out[i].Content = appendMissingImagePlaceholder(out[i].Content, image.Path)
				continue
			}
			const maxImageCacheBytes = 24 * 1024 * 1024
			encodedBytes := len(hydrated.Data)
			if encodedBytes <= maxImageCacheBytes {
				if a.imageCacheBytes+encodedBytes > maxImageCacheBytes {
					a.imageCache = map[string]provider.ImageContent{}
					a.imageCacheBytes = 0
				}
				a.imageCache[image.Path] = hydrated
				a.imageCacheBytes += encodedBytes
			}
			images = append(images, hydrated)
		}
		out[i].Images = images
	}
	return out
}

func appendMissingImagePlaceholder(content, path string) string {
	placeholder := "[Historical image unavailable: " + strings.TrimSpace(path) + "]"
	if strings.Contains(content, placeholder) {
		return content
	}
	if strings.TrimSpace(content) == "" {
		return placeholder
	}
	return strings.TrimRight(content, "\n") + "\n\n" + placeholder
}

func (a *Agent) capturePrefixShape(schemas []provider.ToolSchema) PrefixShape {
	return CaptureShape(a.systemPrompt(), schemas, a.session.RewriteVersion())
}

func (a *Agent) requestMessages() []provider.Message {
	msgs := a.session.Messages
	if a.legacySystemPrompt == "" || (len(msgs) != 0 && msgs[0].Role == provider.RoleSystem) {
		return msgs
	}
	prefix := provider.Message{Role: provider.RoleSystem, Content: a.legacySystemPrompt}
	return append([]provider.Message{prefix}, msgs...)
}

func (a *Agent) systemPrompt() string {
	var b strings.Builder
	for _, m := range a.requestMessages() {
		if m.Role != provider.RoleSystem {
			continue
		}
		if b.Len() > 0 {
			b.WriteByte('\n')
		}
		b.WriteString(m.Content)
	}
	return b.String()
}

// executeBatch dispatches one model turn's tool calls. A ToolDispatch event is
// emitted for every call up front, in call order, so a frontend can show the
// timeline chronologically. Contiguous known ReadOnly calls fan out across
// goroutines; unknown and writer calls run as single-call serial segments so
// write/read ordering stays provider-ordered. ToolResult events are emitted
// after the batch in call order, so emission stays serial even when execution
// parallelised.
func (a *Agent) executeBatch(ctx context.Context, calls []provider.ToolCall) []string {
	results, _ := a.executeBatchOutcomes(ctx, calls)
	return results
}

func (a *Agent) executeBatchOutcomes(ctx context.Context, calls []provider.ToolCall) ([]string, []toolOutcome) {
	ctx = withGoalBatch(ctx, a.session, calls)
	if len(calls) > 1 {
		release := a.runtimeTools.store().BeginDelivery()
		defer release()
	}
	for _, c := range calls {
		if ctx.Err() != nil {
			break
		}
		t, ok := a.tools.Get(c.Name)
		ev := event.Tool{ID: c.ID, Name: c.Name, Args: c.Arguments, ReadOnly: ok && t.ReadOnly()}
		if scope := a.turnFileTools(ctx); ok && (scope == nil || scope[c.Name]) {
			if pr, ok := t.(interface {
				ResolveProfile(json.RawMessage) *event.Profile
			}); ok {
				ev.Profile = pr.ResolveProfile(json.RawMessage(c.Arguments))
			}
		}
		if ctx.Err() != nil {
			break
		}
		a.sink.Emit(event.Event{Kind: event.ToolDispatch, Tool: ev})
	}

	batchGuard := dispatchBatch{}
	results := make([]string, len(calls))
	outcomes := make([]toolOutcome, len(calls))
	durations := make([]int64, len(calls))
	var detached atomic.Bool
	run := func(i int) {
		// Check inside the worker too: a parallel call may have waited for a
		// slot while an earlier call cancelled the turn. Keep a result for each
		// skipped call so the stored assistant/tool sequence stays resumable.
		if err := ctx.Err(); err != nil {
			outcomes[i] = toolOutcome{output: "error: " + err.Error(), errMsg: err.Error(), blocked: true}
			results[i] = outcomes[i].output
			return
		}
		// A legacy wait-all batched after a real launch would keep the
		// provider task and foreground lease until the child exits.
		if detached.Load() && waitAll(calls[i]) {
			results[i] = "Wait skipped: the host will deliver the background completion."
			outcomes[i] = toolOutcome{output: results[i]}
			return
		}
		start := time.Now()
		outcomes[i] = a.executeOneWithDiff(ctx, calls[i], batchGuard)
		if outcomes[i].background != nil {
			detached.Store(true)
		}
		durations[i] = time.Since(start).Milliseconds()
		results[i] = outcomes[i].output
	}

	for _, batch := range partitionToolCalls(a.tools, calls) {
		if batch.parallel && batch.end-batch.start > 1 && !provider.SerialTaskTools(ctx) {
			runParallel(batch.start, batch.end, run)
			continue
		}
		for i := batch.start; i < batch.end; i++ {
			run(i)
		}
	}

	// Parallel readers can evict an earlier result before the model has
	// even seen the batch. Do not publish a dead handle as a usable one.
	var live map[string]bool
	for i, c := range calls {
		if len(outcomes[i].refs) > 0 {
			if live == nil {
				live = a.runtimeTools.store().LiveRefs()
			}
			results[i] = markUnavailableRefs(results[i], outcomes[i].refs, live)
			outcomes[i].output = results[i]
		}
		o := outcomes[i]
		t, ok := a.tools.Get(c.Name)
		a.sink.Emit(event.Event{Kind: event.ToolResult, Tool: event.Tool{
			ID:         c.ID,
			Name:       c.Name,
			Args:       c.Arguments,
			Output:     o.output,
			Err:        o.errMsg,
			ReadOnly:   ok && t.ReadOnly(),
			Truncated:  o.truncated,
			DurationMs: durations[i],
			FileDiff:   o.fileDiff,
		}})
		if o.truncated && o.truncMsg != "" {
			a.sink.Emit(event.Event{Kind: event.Notice, Level: event.LevelInfo, Text: o.truncMsg})
		}
	}
	a.applyStormBreaker(calls, outcomes, results)
	return results, outcomes
}

type toolCallBatch struct {
	start    int
	end      int
	parallel bool
}

// partitionToolCalls keeps provider order while letting contiguous known
// read-only tools run together. Unknown and writer tools are single-call serial
// batches so they cannot reorder around reads or produce surprising errors.
// complete_step and todo_write are read-only but never join a parallel run: they
// read the turn's evidence ledger, so every prior call's receipt must be recorded
// before they run.
func partitionToolCalls(r *tool.Registry, calls []provider.ToolCall) []toolCallBatch {
	var batches []toolCallBatch
	for i := 0; i < len(calls); {
		if parallelisable(r, calls[i].Name) {
			start := i
			i++
			for i < len(calls) && parallelisable(r, calls[i].Name) {
				i++
			}
			batches = append(batches, toolCallBatch{start: start, end: i, parallel: true})
			continue
		}
		batches = append(batches, toolCallBatch{start: i, end: i + 1})
		i++
	}
	return batches
}

func parallelisable(r *tool.Registry, name string) bool {
	// Polling consumes data, discovery changes the schema window, and prompts
	// and status updates must arrive in the order requested by the model.
	if dispatchBarrier(name) {
		return false
	}
	t, ok := r.Get(name)
	return ok && t.ReadOnly()
}

func runParallel(start, end int, run func(int)) {
	const maxParallel = 8
	sem := make(chan struct{}, maxParallel)
	var wg sync.WaitGroup
	for i := start; i < end; i++ {
		i := i
		sem <- struct{}{}
		wg.Add(1)
		go func() {
			defer wg.Done()
			defer func() { <-sem }()
			run(i)
		}()
	}
	wg.Wait()
}

// stormBreakThreshold is how many times in a row the same tool may fail the same
// way before the loop stops echoing the raw error back and instead returns a
// directive to change approach. Two natural self-corrections are healthy; the
// third identical failure is a death-spiral — the dominant case being a tool call
// whose arguments are truncated at the output-token ceiling, which the model then
// re-emits (re-worded but still over-long), truncating the same way again.
const stormBreakThreshold = 3

// repeatSuccessBreakThreshold is how many identical write-like successes the
// agent allows before refusing another copy in the same user turn. Two gives the
// model room for a natural self-correction; the third repeat is usually a
// no-op/write loop and should be redirected to a different tool or final answer.
const repeatSuccessBreakThreshold = 2

// applyStormBreaker detects a run of identically-failing turns and, past the
// threshold, rewrites the model-facing result (results[0]) into a directive to
// change approach. It keys on each call's (tool, error) — not its args — because a
// stuck model reworks the arguments cosmetically while failing identically (see
// the stormSig field doc). A turn is a fixation candidate only when every one of
// its calls errored and none was merely blocked by plan mode / permissions (those
// carry a clear, distinct message the model can already act on). Any success, any
// block, or a different batch shape is varied work, so it resets the counter. This
// covers both the single-call spiral and a repeated multi-call batch. The hard
// maxSteps guard remains the ultimate backstop; this just keeps the loop from
// burning that whole budget bouncing off the same failure.
func (a *Agent) applyStormBreaker(calls []provider.ToolCall, outcomes []toolOutcome, results []string) {
	sig, ok := batchStormSignature(calls, outcomes)
	if !ok {
		a.stormSig, a.stormCount = "", 0
		return
	}
	if sig != a.stormSig {
		a.stormSig, a.stormCount = sig, 1
		return
	}
	a.stormCount++
	if a.stormCount < stormBreakThreshold {
		return
	}
	subject := fmt.Sprintf("%q", calls[0].Name)
	short := calls[0].Name
	if len(calls) > 1 {
		subject = fmt.Sprintf("this batch of %d tool calls", len(calls))
		short = fmt.Sprintf("a batch of %d calls", len(calls))
	}
	results[0] = outcomes[0].output + fmt.Sprintf(
		"\n\n[loop guard] %s has now failed %d times in a row with the same error. Re-sending it — even with the wording changed — will not help: the calls keep failing the same way. Change approach: if an argument is being truncated, write less in one call and split the work into several smaller calls; otherwise fix the arguments, use a different tool, or explain the blocker in your final answer.",
		subject, a.stormCount)
	a.sink.Emit(event.Event{Kind: event.Notice, Level: event.LevelWarn, Text: fmt.Sprintf(
		"loop guard: %s failed %d× the same way — nudging the model to change approach",
		short, a.stormCount)})
}

// batchStormSignature returns a per-turn fixation signature — each call's
// (name, error) in order — and ok=true only when every call errored and none was
// merely blocked. ok=false (any success or block) means the turn made varied
// progress, so the caller resets the counter. Only paged tools also key on
// the requested target and cursor; cosmetic rewrites still count as retries.
func batchStormSignature(calls []provider.ToolCall, outcomes []toolOutcome) (string, bool) {
	if len(calls) == 0 {
		return "", false
	}
	var sb strings.Builder
	for i := range calls {
		if outcomes[i].errMsg == "" || outcomes[i].blocked || outcomes[i].drained {
			return "", false
		}
		sb.WriteString(calls[i].Name)
		sb.WriteByte(0)
		if key := pageFailureKey(calls[i]); key != (progressDigest{}) {
			sb.Write(key[:])
		}
		sb.WriteString(outcomes[i].errMsg)
		sb.WriteByte(0)
	}
	return sb.String(), true
}

// toolOutcome is one tool call's result, split into the model-facing output and
// the display-facing notice bits. errMsg is the short failure reason (empty on
// success) — a refused call, an unknown tool, or an execution error — so a sink
// renders the result as failed ("⊘ name <errMsg>" / a red card) instead of OK;
// blocked narrows that to a refusal (plan mode / permission). truncMsg is set
// (without the "· " prefix) when the output was head+tailed.
type toolOutcome struct {
	background  *backgroundLaunch
	readDigest  progressDigest
	fileDiff    event.FileDiff
	drained     bool // consumed a new command page, even if the process failed
	image       queuedImage
	output      string
	blocked     bool
	deniedBy    *toolPermit // only a fresh negative Gate.Check, never a cached or partial result
	pathMissing bool        // a missing read target cannot be fixed by changing pages
	errMsg      string
	truncated   bool
	truncMsg    string
	refs        []string
}

// executeOne runs a single tool call. It is pure with respect to the event sink
// — the caller emits ToolDispatch/ToolResult — so it is safe to invoke from
// parallel goroutines.
func (a *Agent) executeOne(ctx context.Context, call provider.ToolCall) toolOutcome {
	return a.executeOneWithDiff(ctx, call, nil)
}

// Only batch results render diffs. Internal calls still checkpoint when enabled.
func (a *Agent) executeOneWithDiff(ctx context.Context, call provider.ToolCall, batch dispatchBatch) toolOutcome {
	wantDiff := batch != nil
	if scope := a.turnFileTools(ctx); scope != nil && !scope[call.Name] {
		const message = "blocked: outside the user's explicit file tool list for this turn. Use only the listed tools, including for verification."
		return toolOutcome{output: message, blocked: true, errMsg: message}
	}
	permit := a.toolPermit()
	if a.runtimeTools != nil && permit.store == nil {
		return staleToolCall()
	}
	t, ok := a.ToolForCall(ctx, call.Name)
	if !ok {
		return toolOutcome{
			output: fmt.Sprintf("error: unknown tool %q", call.Name),
			errMsg: fmt.Sprintf("unknown tool %q", call.Name),
		}
	}
	if out, blocked := a.repeatedSuccessBlock(call, t); blocked {
		return toolOutcome{
			output:  out,
			blocked: true,
			errMsg:  "blocked by loop guard",
		}
	}
	if a.planMode.Load() && !t.ReadOnly() {
		return toolOutcome{
			output:  fmt.Sprintf("blocked: %q is a writer tool and plan mode is read-only. Keep exploring with read-only tools, then write your plan as your reply — the user will be asked to approve it before any changes are made.", call.Name),
			blocked: true,
			errMsg:  "blocked: plan mode is read-only",
		}
	}
	launchKey, invalid := batch.preflight(t, call)
	if invalid.errMsg != "" {
		return invalid
	}
	// Bind the entire patch to the version present before consent. Keep this
	// preview private; in particular, a denied call must not expose file data.
	var expected []diff.Change
	var previewErr error
	if call.Name == "apply_patch" {
		if pv, ok := t.(interface {
			PreviewChanges(json.RawMessage) ([]diff.Change, error)
		}); ok {
			expected, previewErr = pv.PreviewChanges(json.RawMessage(call.Arguments))
		}
	}
	// A change of approval mode can dismiss a pending prompt. Re-check the
	// new policy once, before any hook or tool runs. Never carry consent
	// across a new session, plan-mode transition or further policy change.
	for attempt := 0; ; attempt++ {
		if permit.gate != nil {
			approvalCtx, declined := commandApproval(ctx, permit, call)
			if declined {
				return toolOutcome{output: "blocked: the user declined this command for this directory. Do not retry through another tool. Report the blocker or continue unrelated allowed work.", blocked: true, errMsg: "blocked by permission policy"}
			}
			readOnly := t.ReadOnly()
			allow, reason, err := permit.gate.Check(approvalCtx, call.Name, json.RawMessage(call.Arguments), readOnly)
			if err != nil {
				return toolOutcome{output: fmt.Sprintf("blocked: %s (%v)", reason, err), blocked: true, errMsg: fmt.Sprintf("blocked: %v", err)}
			}
			if !allow {
				switch call.Name {
				case "exec_command", "bash", "host_command":
					reason += " Command not run; no exit code exists. Do not retry the denied operation through another shell, tool or agent."
				case "read_file":
					reason += " No file access. Changing pagination or retrying this path through another tool is not permitted. Request clarification if the authorized filename is unclear."
				}
				out := toolOutcome{output: "blocked: " + reason, blocked: true, errMsg: "blocked by permission policy"}
				if ctx.Err() == nil && a.denialCurrent(permit, readOnly) {
					snapshot := permit
					out.deniedBy = &snapshot
				}
				return out
			}
		}
		next := a.toolPermit()
		if permit.matches(next) {
			break
		}
		if attempt != 0 || next.epoch != permit.epoch || next.revision != permit.revision+1 || next.gate == nil || (a.runtimeTools != nil && next.store == nil) {
			return staleToolCall()
		}
		permit = next
	}
	// PreToolUse hooks run after permission is granted but before the call: a
	// gating hook (exit 2) refuses it, surfaced to the model like a gate denial.
	if err := ctx.Err(); err != nil {
		return toolOutcome{output: "error: " + err.Error(), errMsg: err.Error(), blocked: true}
	}
	if a.hooks != nil {
		if block, msg := a.hooks.PreToolUse(ctx, call.Name, json.RawMessage(call.Arguments)); block {
			if msg == "" {
				msg = "blocked by a PreToolUse hook"
			}
			return toolOutcome{
				output:  "blocked: " + msg,
				blocked: true,
				errMsg:  "blocked by PreToolUse hook",
			}
		}
	}
	if err := ctx.Err(); err != nil {
		return toolOutcome{output: "error: " + err.Error(), errMsg: err.Error(), blocked: true}
	}
	cctx := withCallContext(ctx, call.ID, a.sink, a.asker)
	switch call.Name {
	case "task", "run_skill", "explore", "research", "review", "security_review":
		cctx = context.WithValue(cctx, delegationKey{}, delegatedAccess{parent: a, permit: permit})
	}
	if call.Name == "workflow" {
		cctx = a.WithWorkflowContext(cctx)
	}
	if call.Name == "apply_patch" {
		if previewErr != nil {
			return toolOutcome{output: "error: " + previewErr.Error(), errMsg: resultstore.ErrorSummary(previewErr.Error())}
		}
		cctx = builtin.WithPatchPreEdit(cctx, func(changes []diff.Change) error {
			if !slices.Equal(expected, changes) {
				return errors.New("patch target changed during approval; read the affected files and prepare a fresh patch")
			}
			if a.onPreEdit != nil {
				for _, change := range changes {
					a.onPreEdit(change)
				}
			}
			return nil
		})
	}
	if a.runtimeTools != nil && a.runtimeTools.BindContext != nil {
		cctx = a.runtimeTools.BindContext(cctx, call.Name, permit.gate)
	}
	if a.evidence != nil {
		cctx = evidence.WithLedger(cctx, a.evidence)
		cctx = evidence.WithSessionMessages(cctx, a.session.Snapshot())
	}
	if len(a.projectChecks) > 0 {
		cctx = instruction.WithChecks(cctx, a.projectChecks)
	}
	if a.jobs != nil {
		cctx = jobs.WithManager(cctx, a.jobs)
	}
	if a.memQueue != nil {
		cctx = memory.WithQueue(cctx, a.memQueue)
	}
	callID := call.ID
	cctx = tool.WithProgress(cctx, func(chunk string) {
		a.sink.Emit(event.Event{Kind: event.ToolProgress, Tool: event.Tool{ID: callID, Output: chunk}})
	})
	if err := cctx.Err(); err != nil {
		return toolOutcome{output: "error: " + err.Error(), errMsg: err.Error(), blocked: true}
	}
	if !permit.matches(a.toolPermit()) {
		return staleToolCall()
	}
	var commandRef string
	if permit.store != nil {
		switch call.Name {
		case "exec_command", "job_output", "write_stdin", "job_kill":
			cctx = builtin.WithCommandArchive(cctx, func(raw string) (string, bool) {
				ref, ok := permit.store.Retain(raw)
				if ok {
					commandRef = ref
				}
				return ref, ok
			})
		}
	}
	preview := func(raw, errMsg string) toolOutcome {
		var out toolOutcome
		out.errMsg = errMsg
		if permit.store == nil {
			out.output, out.truncMsg = truncateToolOutput(raw)
		} else {
			var ref string
			out.output, out.truncMsg, ref = permit.store.TrackedPreview(raw)
			if ref != "" {
				out.refs = []string{ref}
			} else if commandRef != "" {
				out.refs = []string{commandRef}
			} else if call.Name == "workflow" || call.Name == "read_tool_result" {
				out.refs = publishedRefs(permit.store, out.output)
			}
		}
		out.truncated = out.truncMsg != ""
		return out
	}
	var direct directImage
	if call.Name == "view_image" {
		direct.agent, direct.permit, direct.identity = a, permit, a.UsageIdentity()
		cctx = context.WithValue(cctx, directImageKey{}, &direct)
	}
	// Preview only after approval, hooks and permit validation. Share this read
	// with rewind, but keep the diff private until the writer succeeds.
	var fileDiff event.FileDiff
	if pv, ok := t.(tool.Previewer); ok && (wantDiff || a.onPreEdit != nil) && !t.ReadOnly() && call.Name != "apply_patch" {
		if change, err := pv.Preview(json.RawMessage(call.Arguments)); err == nil {
			if a.onPreEdit != nil {
				a.onPreEdit(change)
			}
			if wantDiff && !change.Binary {
				fileDiff = event.FileDiff{Diff: change.Diff, Added: change.Added, Removed: change.Removed}
			}
		}
		if err := cctx.Err(); err != nil {
			return toolOutcome{output: "error: " + err.Error(), errMsg: err.Error(), blocked: true}
		}
		if !permit.matches(a.toolPermit()) {
			return staleToolCall()
		}
	}
	var launch commandEvidence
	if call.Name == "exec_command" {
		cctx = launch.bind(cctx, a, call, t)
	} else if call.Name == "bash" && isBackgroundTaskCall(call.Arguments) {
		cctx = a.observeExtraction(cctx, call, t)
	}
	var background *backgroundLaunch
	if a.backgroundEnabled(ctx) && isBackgroundTool(call) {
		cctx = jobs.WithAdmission(cctx, func(j *jobs.Job) {
			background = &backgroundLaunch{job: j, permit: permit, key: launch.key}
		})
	}
	if launchKey == (progressDigest{}) {
		batch.startingForeground(t, call)
	} else {
		batch.starting(launchKey)
	}
	result, err := t.Execute(cctx, json.RawMessage(call.Arguments))
	if background != nil && err == nil {
		// Legacy tools can include a command description and advice to wait.
		// Neither belongs in an event-driven start receipt.
		result = background.started()
	}
	if launch.blocked != "" {
		return toolOutcome{output: launch.blocked, blocked: true, errMsg: "blocked by loop guard"}
	}
	workflowDenied := call.Name == "workflow" && err == errWorkflowDenied
	var command evidence.CommandUpdate
	if a.evidence != nil && background == nil && !workflowDenied && (call.Name != "complete_step" || err == nil) {
		switch call.Name {
		case "exec_command", "job_output", "write_stdin", "job_kill":
			command = a.recordCommandEvidence(permit, call, result, err, launch.key, launch.atRoot)
		default:
			a.evidence.RecordToolResult(call.Name, json.RawMessage(call.Arguments), result, err, t.ReadOnly(), builtin.PatchPaths)
		}
	}
	// PostToolUse hooks observe the result (they can't block); fired whether the
	// call succeeded or errored, since the tool did run.
	if a.hooks != nil {
		a.hooks.PostToolUse(ctx, call.Name, json.RawMessage(call.Arguments), result)
	}
	if workflowDenied {
		out := preview("blocked: "+err.Error()+"\n"+result, "blocked by permission policy")
		out.blocked = true
		return out
	}
	if err != nil {
		detail := result
		// Malformed-args failures are a transient model JSON glitch (e.g. options
		// written as ["a":"b"] → "invalid character ':' after array element"). The
		// args can't be safely re-parsed, but echoing the tool's schema makes the
		// retry land valid instead of repeating the same broken shape.
		if !json.Valid([]byte(call.Arguments)) {
			detail = strings.TrimRight(detail, "\n") + "\nThe arguments were not valid JSON. Re-emit them exactly per this schema:\n" + string(t.Schema())
		}
		out := preview(fmt.Sprintf("error: %v\n%s", err, detail), resultstore.ErrorSummary(err.Error()))
		out.pathMissing = call.Name == "read_file" && errors.Is(err, fs.ErrNotExist)
		out.drained = command.Drained
		return out
	}
	if command.CompletedWrite != "" {
		a.recordRepeatKey(command.CompletedWrite)
	} else if call.Name != "exec_command" && !(call.Name == "bash" && isBackgroundTaskCall(call.Arguments)) {
		a.recordRepeatSuccess(call, t)
	}
	// A foreground `task` sub-agent just finished — its result is the final answer.
	// (A backgrounded one returns a "Started…" string and stops later in a job, so
	// it doesn't fire here.) SubagentStop lets a hook react to delegated work.
	if a.hooks != nil && call.Name == "task" && !isBackgroundTaskCall(call.Arguments) {
		a.hooks.SubagentStop(ctx, result)
	}
	out := preview(result, "")
	out.background = background
	out.fileDiff = fileDiff
	if out.truncated || len(out.refs) != 0 {
		out.readDigest = fullReadDigest(call.Name, result)
	}
	out.image = direct.image
	return out
}

func (a *Agent) repeatedSuccessBlock(call provider.ToolCall, t tool.Tool) (string, bool) {
	sig, ok := repeatSuccessSignature(call, t)
	if !ok {
		return "", false
	}
	return a.repeatKeyBlock(call.Name, sig)
}

func (a *Agent) repeatKeyBlock(name, sig string) (string, bool) {
	count := a.repeatSuccessCounts[sig]
	limit := repeatSuccessBreakThreshold
	if strings.HasPrefix(sig, extractionPrefix) {
		// A replay may overwrite work done since the first extraction.
		limit = 1
		if job := a.backgroundExtractions[sig]; job != nil {
			switch job.ExecutionStatus() {
			case jobs.Running:
				return "blocked: [loop guard] This extraction is pending. Wait for the existing background job instead of starting another copy.", true
			case jobs.Done:
				count++
			}
		}
	}
	if name == "exec_command" {
		if a.evidence.PendingCommand(sig) {
			return "blocked: [loop guard] This write-like command is still pending. Check job_list and collect job_output on the existing session instead of starting another copy.", true
		}
		if uncertain := a.evidence.UncertainWrites(sig); uncertain > 0 && count+uncertain >= limit {
			return "blocked: [loop guard] This write-like command may already have taken effect. Output was lost despite a zero exit. Check the existing result or workspace before any further changes; do not repeat the write to recover output.", true
		}
	}
	if count < limit {
		return "", false
	}
	if limit == 1 {
		return "blocked: [loop guard] The archive extraction already exited successfully this turn. Inspect the extracted files instead of extracting again. Do not overwrite later changes.", true
	}
	return fmt.Sprintf(
		"blocked: [loop guard] %q has already succeeded %d times with the same write-like arguments in this user turn. Re-running it is unlikely to help and may burn tokens or repeat file writes. Change approach: use edit_file or multi_edit for file changes, verify with a read/test command, or explain the blocker in your final answer.",
		name, count), true
}

func (a *Agent) recordRepeatSuccess(call provider.ToolCall, t tool.Tool) {
	sig, ok := repeatSuccessSignature(call, t)
	if !ok {
		return
	}
	a.recordRepeatKey(sig)
}

func (a *Agent) recordRepeatKey(sig string) {
	if a.repeatSuccessCounts == nil {
		a.repeatSuccessCounts = make(map[string]int)
	}
	a.repeatSuccessCounts[sig]++
}

func repeatSuccessSignature(call provider.ToolCall, t tool.Tool) (string, bool) {
	if t.ReadOnly() {
		return "", false
	}
	switch call.Name {
	case "write_file", "edit_file", "multi_edit", "notebook_edit", "apply_patch":
		return call.Name + "\x00" + canonicalToolArgs(call.Arguments), true
	case "bash", "exec_command":
		var p struct {
			Shell           string `json:"shell"`
			Workdir         string `json:"workdir"`
			Command         string `json:"command"`
			RunInBackground bool   `json:"run_in_background"`
		}
		if err := json.Unmarshal([]byte(call.Arguments), &p); err != nil {
			return "", false
		}
		if !evidence.ShellFileWrite(p.Command) {
			return "", false
		}
		if call.Name == "exec_command" {
			return commandWriteKey(p.Shell, builtin.CommandDirectoryKey(t, p.Workdir), p.Command), true
		}
		// Legacy bash runs in its bound shell and directory, not model-supplied hints.
		if key := extractionWriteKey(call.Name, "", "", p.Command); key != "" {
			return key, true
		}
		if p.RunInBackground {
			return "", false
		}
		return call.Name + "\x00" + p.Shell + "\x00" + p.Workdir + "\x00" + normalizeShellCommand(p.Command), true
	default:
		return "", false
	}
}

func canonicalToolArgs(raw string) string {
	var v any
	if err := json.Unmarshal([]byte(raw), &v); err != nil {
		return strings.TrimSpace(raw)
	}
	b, err := json.Marshal(v)
	if err != nil {
		return strings.TrimSpace(raw)
	}
	var compact bytes.Buffer
	if err := json.Compact(&compact, b); err != nil {
		return string(b)
	}
	return compact.String()
}

func normalizeShellCommand(command string) string {
	return strings.Join(strings.Fields(command), " ")
}

// isBackgroundTaskCall reports whether the caller set run_in_background, so a
// fire-and-return dispatch isn't mistaken for a sub-agent that has stopped.
func isBackgroundTaskCall(args string) bool {
	var p struct {
		RunInBackground bool `json:"run_in_background"`
	}
	_ = json.Unmarshal([]byte(args), &p)
	return p.RunInBackground
}

// toolReadOnly reports a tool's ReadOnly classification by name (false for an
// unknown tool), for stamping early ToolDispatch events.
func (a *Agent) toolReadOnly(name string) bool {
	t, ok := a.tools.Get(name)
	return ok && t.ReadOnly()
}

// firstLine returns s up to its first newline — a one-line failure summary for
// the display Err, while the full error stays in the model-facing output.
func firstLine(s string) string {
	if i := strings.IndexByte(s, '\n'); i >= 0 {
		return s[:i]
	}
	return s
}

// truncateToolOutput head+tails s when it exceeds maxToolOutputBytes, slicing
// on rune boundaries so we never split a multibyte glyph. Returns the possibly
// trimmed body plus a one-line user-facing notice when truncation happened
// (empty when it didn't, without the "· " display prefix).
func truncateToolOutput(s string) (string, string) {
	if len(s) <= maxToolOutputBytes {
		return s, ""
	}
	keep := maxToolOutputBytes / 2
	head := snapToRuneBoundary(s, 0, keep)
	tail := snapToRuneBoundary(s, len(s)-keep, len(s))
	omitted := len(s) - len(head) - len(tail)
	notice := fmt.Sprintf("tool output truncated: %d of %d bytes elided", omitted, len(s))
	body := head + fmt.Sprintf("\n\n…[truncated %d of %d bytes — rerun with narrower args to see the middle]…\n\n", omitted, len(s)) + tail
	return body, notice
}

// snapToRuneBoundary returns s[lo:hi] with the bounds nudged outward until
// both land on rune-start positions.
func snapToRuneBoundary(s string, lo, hi int) string {
	for lo > 0 && !utf8.RuneStart(s[lo]) {
		lo--
	}
	for hi < len(s) && !utf8.RuneStart(s[hi]) {
		hi++
	}
	return s[lo:hi]
}

// finishReasonMessage maps an abnormal finish_reason to a one-line warning,
// returning ok=false for the normal terminations ("stop", "tool_calls") and a
// nil usage. The sink renders the message; the "! " prefix is presentation.
func finishReasonMessage(u *provider.Usage) (string, bool) {
	if u == nil {
		return "", false
	}
	switch u.FinishReason {
	case "length":
		return "response truncated: hit max output tokens", true
	case "content_filter":
		return "response blocked by content filter", true
	case "repetition_truncation":
		return "response truncated: model repetition detected", true
	default:
		return "", false
	}
}

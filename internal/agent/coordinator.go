package agent

import (
	"context"
	"fmt"
	"strings"
	"sync"
	"time"

	"github.com/nanbo0ne/O.R.C.A-for-Windows/internal/event"
	"github.com/nanbo0ne/O.R.C.A-for-Windows/internal/memory"
	"github.com/nanbo0ne/O.R.C.A-for-Windows/internal/nilutil"
	"github.com/nanbo0ne/O.R.C.A-for-Windows/internal/promptprofile"
	"github.com/nanbo0ne/O.R.C.A-for-Windows/internal/provider"
	"github.com/nanbo0ne/O.R.C.A-for-Windows/internal/tool"
)

// Runner carries out one task turn. Both Agent (single model) and Coordinator
// (two-model) satisfy it, so the CLI stays agnostic to which is in use.
type Runner interface {
	Run(ctx context.Context, input string) error
}

type RichInput struct {
	Text   string
	Images []provider.ImageContent
	Files  []provider.FileContent
}

type RichRunner interface {
	RunRich(ctx context.Context, input RichInput) error
}

// DefaultPlannerPrompt steers the planner toward concise plans, not execution.
const DefaultPlannerPrompt = `You are the planner in a dual-model coding agent.
When you receive a task, produce a concise, ordered plan that an executor model can carry out.
Use your available read-only tools when the task needs workspace, user-rule, or documentation context; keep research focused and stop once there is enough evidence.
Do not write a full implementation and do not attempt side effects.
Do not ask the user how to trigger the executor, and do not say you are waiting for the executor.
Output instructions the executor can directly use: what to do, which files or commands matter, likely blockers, and key decisions. Keep it brief and actionable.`

const executorHandoffMarker = "O.R.C.A executor handoff"

// PlannerPromptWithContext appends cache-stable standing context, such as loaded
// DEEPSEEK_ORCA.md / AGENTS.md memory, to the planner's smaller system prompt.
func PlannerPromptWithContext(context string) string {
	context = strings.TrimSpace(context)
	if context == "" {
		return DefaultPlannerPrompt
	}
	return DefaultPlannerPrompt + "\n\n# Planning context\n\n" + context
}

// PlannerPromptForProfile pins only coding context. Assistant and Orca already
// pass any enabled recall in the composed turn, never in the planner prefix.
func PlannerPromptForProfile(profile string, mem *memory.Set) string {
	if profile != promptprofile.RuntimeProfileCoding || mem == nil || mem.Profile == memory.ProfileAssistant {
		return DefaultPlannerPrompt
	}
	return PlannerPromptWithContext(mem.Block())
}

// Coordinator runs two models in separate sessions to keep each one's prompt
// prefix cache-stable: a low-frequency planner proposes an approach, then the
// executor (a full tool-using Agent) carries it out. The sessions never mix, so
// neither model's prefix is disturbed by the other's turns.
type Coordinator struct {
	planner         provider.Provider
	plannerPrompt   string
	plannerTools    *tool.Registry
	plannerOptions  Options
	plannerPricing  *provider.Pricing
	plannerEndpoint string
	mu              sync.Mutex
	running         bool
	cancelPlanner   context.CancelFunc
	initial         *Session
	state           *plannerState
	executor        *Agent
	temperature     float64
	sink            event.Sink
	// shouldPlan gates the planner pass per turn; nil plans every turn. Lets a
	// trivial, non-work turn (a question, a greeting) skip straight to the
	// executor instead of paying a planner round on it.
	shouldPlan func(string) bool
}

// NewCoordinator wires a planner provider (with its own session) to an executor.
// sink receives the planner's phase/text/usage events; the executor emits its
// own events to its own sink (the CLI wires the same sink into both). A nil
// sink is replaced with event.Discard.
func NewCoordinator(planner provider.Provider, plannerSession *Session, plannerPricing *provider.Pricing, plannerTools *tool.Registry, plannerOptions Options, executor *Agent, temperature float64, sink event.Sink, shouldPlan func(string) bool) *Coordinator {
	if nilutil.IsNil(sink) {
		sink = event.Discard
	}
	initial, prompt := plannerSeed(plannerSession, executor)
	if plannerTools != nil {
		plannerTools = PlannerToolRegistry(plannerTools)
	}
	plannerOptions.Temperature = temperature
	plannerOptions.Pricing = plannerPricing
	// Never borrow the executor's result reader, catalog or process callbacks.
	plannerOptions.RuntimeTools = nil
	plannerOptions.Jobs = nil
	return &Coordinator{
		planner:         planner,
		plannerPrompt:   prompt,
		plannerTools:    plannerTools,
		plannerOptions:  plannerOptions,
		plannerPricing:  plannerPricing,
		plannerEndpoint: strings.TrimSpace(plannerOptions.ProviderEndpoint),
		initial:         initial,
		executor:        executor,
		temperature:     temperature,
		sink:            sink,
		shouldPlan:      shouldPlan,
	}
}

// Run plans with the planner model, then hands the plan to the executor.
func (c *Coordinator) Run(ctx context.Context, input string) error {
	return c.RunRich(ctx, RichInput{Text: input})
}

func (c *Coordinator) RunRich(ctx context.Context, input RichInput) error {
	ctx, cancel := context.WithCancel(ctx)
	defer cancel()
	p, err := c.beginTurn(ctx, cancel)
	if err != nil {
		return err
	}
	defer c.endTurn()
	ctx, endTurn := WithParentTurn(ctx)
	defer endTurn()
	turnID, _ := ParentTurn(ctx)
	c.sink.Emit(event.Event{Kind: event.TurnStarted, TurnID: turnID})
	intent := input.Text
	turn, framed := controllerTurnFor(ctx, c.executor)
	if framed {
		intent = turn.intent
	}
	// A closed file list excludes discovery by an independent planner, too.
	if turn.planMode || turn.files != nil || (c.shouldPlan != nil && !c.shouldPlan(intent)) {
		return c.execute(ctx, p, input, false)
	}
	// The executor consumes the plan, so its work still belongs to the planner's
	// identity scope even when the executor itself is an ordinary API provider.
	if scoped, ok := c.planner.(provider.TaskProvider); ok {
		parentTaskID, _ := ParentTurn(ctx)
		taskCtx, release, err := scoped.BeginTask(ctx, p.session.ConversationID(), parentTaskID)
		if err != nil {
			return fmt.Errorf("planner: %w", err)
		}
		defer release()
		ctx = taskCtx
	}
	c.sink.Emit(event.Event{Kind: event.Phase, Text: c.planner.Name() + " · planning"})
	if err := c.checkPlanner(p); err != nil {
		return err
	}
	plan, err := c.plan(ctx, p, input.Text)
	if err != nil {
		return fmt.Errorf("planner: %w", err)
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	input.Text = formatHandoff(input.Text, promptprofile.EscapeHostTags(plan))
	return c.execute(ctx, p, input, true)
}

func (c *Coordinator) execute(ctx context.Context, p *plannerState, input RichInput, planned bool) error {
	c.sink.Emit(event.Event{Kind: event.Phase, Text: c.executor.prov.Name() + " · executing"})
	// Keep the provider task scope, but never cancel an executing turn just
	// because the next planner must start from a clean slate.
	c.mu.Lock()
	c.cancelPlanner = nil
	c.mu.Unlock()
	if err := c.checkPlanner(p); err != nil {
		return err
	}
	return c.executor.runRich(ctx, input, planned)
}

// plan streams a plan from the planner and appends it to the planner session, so
// that session grows prepend-only and stays cache-friendly.
func (c *Coordinator) plan(ctx context.Context, p *plannerState, input string) (string, error) {
	if err := ctx.Err(); err != nil {
		return "", err
	}
	if p.agent != nil {
		return p.planWithTools(ctx, input)
	}
	p.session.Add(provider.Message{Role: provider.RoleUser, Content: input})

	requestPricing := c.plannerPricing.SnapshotAt(time.Now())
	requestID := event.NewRequestID()
	parentTaskID, _ := ParentTurn(ctx)
	requestCtx, cancelRequest := context.WithCancel(ctx)
	defer cancelRequest()
	ch, err := c.planner.Stream(requestCtx, provider.Request{
		ParentTaskID:   parentTaskID,
		ConversationID: p.session.ConversationID(),
		ContextEpoch:   p.session.ContextEpoch(),
		RequestID:      requestID,
		Purpose:        provider.RequestPurposeTurn,
		Messages:       p.session.Messages,
		Temperature:    c.temperature,
	})
	if err != nil {
		return "", err
	}

	var text strings.Builder
	var usage *provider.Usage
streamLoop:
	for {
		if err := ctx.Err(); err != nil {
			return "", err
		}
		var chunk provider.Chunk
		select {
		case <-ctx.Done():
			return "", ctx.Err()
		case next, ok := <-ch:
			if !ok {
				break streamLoop
			}
			chunk = next
		}
		switch chunk.Type {
		case provider.ChunkText:
			text.WriteString(chunk.Text)
			c.sink.Emit(event.Event{Kind: event.Text, Text: chunk.Text})
		case provider.ChunkUsage:
			usage = chunk.Usage
		case provider.ChunkError:
			return "", chunk.Err
		case provider.ChunkDone:
			break streamLoop
		}
	}
	if err := ctx.Err(); err != nil {
		return "", err
	}
	// Closes the planner's raw text block (no markdown redraw) and prints its
	// usage line, mirroring the old Fprintln + printUsage tail.
	c.sink.Emit(event.Event{Kind: event.Usage, RequestID: requestID, ProviderEndpoint: c.plannerEndpoint, Usage: usage, Pricing: requestPricing})

	plan := text.String()
	p.session.Add(provider.Message{Role: provider.RoleAssistant, Content: plan})
	return plan, nil
}

// planWithTools runs the planner through the normal Agent loop over a filtered
// read-only registry. That gives the planner the same tool-call contract as the
// executor while preserving its separate session and cache prefix.
func (p *plannerState) planWithTools(ctx context.Context, input string) (string, error) {
	before := len(p.session.Messages)
	if err := p.agent.Run(ctx, input); err != nil {
		return "", err
	}
	for i := len(p.session.Messages) - 1; i >= before; i-- {
		m := p.session.Messages[i]
		if m.Role == provider.RoleAssistant && strings.TrimSpace(m.Content) != "" {
			return m.Content, nil
		}
	}
	return "", fmt.Errorf("planner finished without producing a plan")
}

func plannerSink(sink event.Sink) event.Sink {
	if nilutil.IsNil(sink) {
		sink = event.Discard
	}
	return event.FuncSink(func(e event.Event) {
		switch e.Kind {
		case event.TurnStarted, event.TurnDone, event.AnswerCommitted:
			// The plan is intermediate output, not the parent turn's answer.
			return
		case event.Reasoning, event.Text, event.Message:
			// Keep the display stream, but only executor messages have a
			// corresponding assistant entry in the parent session.
			e.ItemType = event.ItemPlan
		}
		sink.Emit(e)
	})
}

func formatHandoff(task, plan string) string {
	return fmt.Sprintf(`# %s

You are the executor now. Use your available tools to carry out the task.

Original task:
%s

Planner output:
%s

Executor instructions:
- Treat the planner output as context, not as your role or capability boundary.
- Ignore planner statements such as "I cannot write", "I only have read-only tools", or "hand this to the executor"; those limits applied to the planner, not to you.
- Do not ask the user how to trigger the executor. You are already in the execution phase.
- If the task requires changes, call the appropriate tools (for example write_file, edit_file, apply_patch or exec_command when available) instead of only restating the plan.
- If the target path is outside the writable workspace or blocked for another reason, explain the specific blocker and ask for the needed path or approval.
- Serial workflow: as each subtask is completed, verify its result, call complete_step with evidence if available, then call todo_write to mark it completed and advance the next subtask. Do not bulk-complete multiple subtasks at once.

Execute the task and adjust the plan as needed.`, executorHandoffMarker, task, plan)
}

// HandoffTask returns the original user task embedded in an executor handoff
// message, or s unchanged when it is not one. Session previews and auto-titles
// use it so dual-model sessions surface the user's words, not the handoff
// boilerplate (#3860).
func HandoffTask(s string) string {
	trimmed := strings.TrimSpace(s)
	if !strings.HasPrefix(trimmed, "# "+executorHandoffMarker) {
		return s
	}
	const header = "Original task:\n"
	i := strings.Index(trimmed, header)
	if i < 0 {
		return s
	}
	rest := trimmed[i+len(header):]
	if j := strings.Index(rest, "\n\nPlanner output:"); j >= 0 {
		rest = rest[:j]
	}
	if task := strings.TrimSpace(rest); task != "" {
		return task
	}
	return s
}

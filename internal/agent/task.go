package agent

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"strings"
	"sync/atomic"

	"github.com/nanbo0ne/O.R.C.A-for-Windows/internal/event"
	"github.com/nanbo0ne/O.R.C.A-for-Windows/internal/jobs"
	"github.com/nanbo0ne/O.R.C.A-for-Windows/internal/provider"
	"github.com/nanbo0ne/O.R.C.A-for-Windows/internal/tool"
)

// DefaultTaskSystemPrompt steers a sub-agent toward focused, terse delivery —
// it doesn't see the parent's conversation so it must self-contain.
const DefaultTaskSystemPrompt = `你是由父级编程 Agent 调用的 subagent，只负责完成一个聚焦任务。
术语规则：subagent 是专有名词，任何语言中都必须保留为 subagent，不要翻译成中文称呼。
使用提供的工具进行调查或执行操作。最终只返回一段简洁且自包含的答案；
父级 Agent 只能看到这段答案，看不到你的工具调用或推理过程。
如果必须澄清问题，请以一个精确问题失败返回，不要猜测。`

var subagentMetaTools = []string{
	"task",
	"ask", "bash_output", "wait", "kill_shell",
	// These carry the parent controller's identity, even for read-only calls.
	// Local conversation_search / conversation_history_read keep their own policy.
	"conversation_list", "conversation_read", "conversation_dispatch", "conversation_wait",
	"conversation_status", "conversation_cancel", "conversation_create", "automation_history",
	"exec_command", "write_stdin", "job_list", "job_output", "job_kill",
	"node_repl_exec", "python_repl_exec", "read_tool_result", "tool_search",
	"workflow", "read_pdf", "view_image",
	"list_skills", "present",
	"list_agents", "list_subagent_models",
	"create_goal", "get_goal", "update_goal",
	"request_user_input_async", "send_message_to_user_async",
	"run_skill", "slash_command",
	"read_skill",
	"install_skill",
	"install_source",
	"explore",
	"research",
	"review",
	"security_review",
}

// SubagentMetaTools returns the tool names that spawned agents should not inherit
// from the parent registry. Keep delegation one layer deep and do not share
// mutable process handles, result references or parent interaction callbacks.
func SubagentMetaTools() []string {
	out := make([]string, len(subagentMetaTools))
	copy(out, subagentMetaTools)
	return out
}

// TaskTool spawns a sub-agent in its own session for a focused sub-task. The
// sub-agent runs with a filtered tool whitelist and the same step budget shape
// as the parent (see Execute); its tool calls are forwarded to the parent's
// event stream nested under this call, while only its final assistant message is
// returned to the parent model. Use cases: keep noisy tool sequences (multi-file
// exploration, repeated grep / read_file) out of the parent's context budget, or
// parallel research across independent areas (the parallel-dispatch path picks
// these up only when readOnly, which task is not).
type TaskTool struct {
	prov              provider.Provider
	pricing           *provider.Pricing
	parentReg         *tool.Registry
	foregroundOnly    bool
	maxSteps          int
	contextWindow     int
	softCompactRatio  float64
	compactRatio      float64
	compactForceRatio float64
	temperature       float64
	archiveDir        string
	sysPrompt         string
	gate              Gate
	subagentModel     string
	subagentEffort    string
	resolveProvider   func(modelRef, effort string) (provider.Provider, *provider.Pricing, int, error)
	providerEndpoint  string
	resolveEndpoint   func(modelRef, effort string) string
	transcripts       *SubagentStore
	workspaceRoot     string
	baseModel         string
	baseEffort        string
	identityProfile   func(modelRef, effort string) (string, string)
	visionModel       string
	visionFallback    string
	visionRoute       func() (MediaRoute, error)
	visionMode        string
	visionCapability  func(modelRef string) string
	imageLoader       func(context.Context, provider.ImageContent) (provider.ImageContent, error)
}

// NewTaskTool wires a task tool to the parent agent's environment so its
// sub-agents can use the same provider and tools. sysPrompt is the system
// prompt every sub-agent starts with; pass "" for DefaultTaskSystemPrompt. gate
// is the fallback for headless calls. Interactive delegation instead uses
// the parent's current gate, including policy changes and cancellation.
func NewTaskTool(prov provider.Provider, pricing *provider.Pricing, parentReg *tool.Registry,
	maxSteps, contextWindow int, softCompactRatio, compactRatio, compactForceRatio, temperature float64, archiveDir, sysPrompt string, gate Gate,
	subagentModel, subagentEffort string, resolveProvider func(string, string) (provider.Provider, *provider.Pricing, int, error)) *TaskTool {
	if sysPrompt == "" {
		sysPrompt = DefaultTaskSystemPrompt
	}
	return &TaskTool{
		prov:              prov,
		pricing:           pricing,
		parentReg:         parentReg,
		maxSteps:          maxSteps,
		contextWindow:     contextWindow,
		softCompactRatio:  softCompactRatio,
		compactRatio:      compactRatio,
		compactForceRatio: compactForceRatio,
		temperature:       temperature,
		archiveDir:        archiveDir,
		sysPrompt:         sysPrompt,
		gate:              gate,
		subagentModel:     subagentModel,
		subagentEffort:    subagentEffort,
		resolveProvider:   resolveProvider,
	}
}

// WithTranscripts enables persisted sub-agent transcript continuation for this
// task tool. The base model/effort are the parent provider identity used when no
// subagent override is configured.
func (t *TaskTool) WithTranscripts(store *SubagentStore, workspaceRoot, baseModel, baseEffort string) *TaskTool {
	t.transcripts = store
	t.workspaceRoot = strings.TrimSpace(workspaceRoot)
	t.baseModel = strings.TrimSpace(baseModel)
	t.baseEffort = strings.TrimSpace(baseEffort)
	return t
}

func (t *TaskTool) WithTranscriptIdentityResolver(resolve func(modelRef, effort string) (string, string)) *TaskTool {
	t.identityProfile = resolve
	return t
}

// WithProviderEndpoint records the concrete endpoint used by the default
// subagent provider for provenance-aware cost attribution.
func (t *TaskTool) WithProviderEndpoint(endpoint string) *TaskTool {
	t.providerEndpoint = strings.TrimSpace(endpoint)
	return t
}

// WithProviderEndpointResolver supplies the concrete endpoint for an explicit
// subagent model override without changing the provider resolver contract.
func (t *TaskTool) WithProviderEndpointResolver(resolve func(modelRef, effort string) string) *TaskTool {
	t.resolveEndpoint = resolve
	return t
}

// WithVisionDefault configures the model reference used for image-bearing task
// calls that do not provide an explicit model. It never changes the ordinary
// subagent default and is consulted only when the task includes images.
func (t *TaskTool) WithVisionDefault(modelRef string) *TaskTool {
	t.visionModel = strings.TrimSpace(modelRef)
	return t
}

// WithTaskImageRoute makes the host's routing decision authoritative for
// implicit destinations only. An unavailable role must not fall back to task.
func (t *TaskTool) WithTaskImageRoute(resolve func() (MediaRoute, error)) *TaskTool {
	t.visionRoute = resolve
	return t
}

// WithVisionFallback accepts only a host-verified official fallback, distinct
// from the explicit vision-role override passed to WithVisionDefault.
func (t *TaskTool) WithVisionFallback(modelRef string) *TaskTool {
	t.visionFallback = strings.TrimSpace(modelRef)
	return t
}

func (t *TaskTool) WithVision(mode string, capability func(string) string, loader func(context.Context, provider.ImageContent) (provider.ImageContent, error)) *TaskTool {
	t.visionMode, t.visionCapability, t.imageLoader = strings.ToLower(strings.TrimSpace(mode)), capability, loader
	return t
}

func (t *TaskTool) Name() string { return "task" }

func (t *TaskTool) Description() string {
	const purpose = "Delegate focused work to a sub-agent with its own session and filtered tools. It cannot access parent processes or result handles, REPLs, workflows, media readers, goals, prompts or recursive delegation. Only its final answer is returned."
	if t.foregroundOnly {
		return purpose + " Foreground only."
	}
	return purpose + " If your answer depends on this work, run it in the foreground or call wait before giving the final answer."
}

func (t *TaskTool) Schema() json.RawMessage {
	background := ""
	if !t.foregroundOnly {
		background = `  "run_in_background":{"type":"boolean","description":"Use only when the user explicitly wants background work or the task is independent. If the current answer needs this research, call wait first to collect the result."},
`
	}
	return json.RawMessage(`{
"type":"object",
"properties":{
  "prompt":{"type":"string","description":"What the sub-agent should accomplish. Be specific about the deliverable — the sub-agent does not see this conversation."},
  "description":{"type":"string","description":"Short label for the sub-task (3-7 words). Surfaced in the dispatch line so the user sees what's running."},
  "tools":{"type":"array","items":{"type":"string"},"description":"Optional tool whitelist. Only accessible tools can be inherited. An entirely unavailable list is rejected."},
  "max_steps":{"type":"integer","description":"Optional cap on tool-call rounds. Defaults to half the parent's cap (min 5).","minimum":1},
` + background + `  "model":{"type":"string","description":"Optional model override for the sub-agent (a configured provider/model name)."},
  "effort":{"type":"string","description":"Optional reasoning effort for the sub-agent (e.g. high, max)."},
  "images":{"type":"array","maxItems":8,"items":{"type":"string"},"description":"Optional current-user image names/snapshot paths or workspace image paths (including generated frames). Workspace images require host read and selected-model image-send approval. Only request these when visual inspection is necessary and the selected sub-agent model supports vision."},
  "continue_from":{"type":"string","description":"Optional subagent transcript reference to continue in place. The current kind, prompt persona, tools, model, effort, and workspace must match the saved transcript."},
  "fork_from":{"type":"string","description":"Optional subagent transcript reference to copy into a new transcript before running this task. Mutually exclusive with continue_from."}
},
"required":["prompt"]
}`)
}

// ReadOnly is false: a sub-agent can invoke any whitelisted tool, including
// writers. Conservative classification keeps the parallel-dispatch path from
// running two sub-agents at once and letting their writes race.
func (t *TaskTool) ReadOnly() bool { return false }

// ResolveProfile extracts model/effort from task args and applies config defaults.
func (t *TaskTool) ResolveProfile(args json.RawMessage) *event.Profile {
	var p struct {
		Model  string   `json:"model"`
		Effort string   `json:"effort"`
		Images []string `json:"images"`
	}
	if err := json.Unmarshal(args, &p); err != nil {
		return nil
	}
	model, effort := t.effectiveProfileForImages(p.Model, p.Effort, len(p.Images) > 0)
	if model == "" && (len(p.Images) > 0 || effort == "") {
		return nil
	}
	return &event.Profile{Model: model, Effort: effort}
}

func (t *TaskTool) effectiveProfile(model, effort string) (string, string) {
	return t.effectiveProfileForImages(model, effort, false)
}

func (t *TaskTool) effectiveProfileForImages(model, effort string, hasImages bool) (string, string) {
	model = strings.TrimSpace(model)
	effort = strings.TrimSpace(effort)
	if model == "" && hasImages {
		model = t.defaultImageModel()
	} else if model == "" {
		model = strings.TrimSpace(t.subagentModel)
	}
	if effort == "" {
		effort = strings.TrimSpace(t.subagentEffort)
	}
	return model, effort
}

func (t *TaskTool) defaultImageModel() string {
	return t.defaultImageRoute().Model
}

func (t *TaskTool) defaultImageRoute() MediaRoute {
	if t.visionRoute != nil {
		route, err := t.visionRoute()
		if err != nil || route.Capability == "unsupported" || route.Endpoint == "" {
			return MediaRoute{}
		}
		return route
	}
	if t.visionModel != "" {
		// Legacy hosts may pin their own current model without a catalog.
		// A different provider, however, needs positive vision support.
		if t.visionModel != t.baseModel {
			status := "unknown"
			if t.visionCapability != nil {
				status = t.visionCapability(t.visionModel)
			}
			from, _, _ := strings.Cut(t.baseModel, "/")
			to, _, qualified := strings.Cut(t.visionModel, "/")
			if status == "unsupported" || (qualified && to != from && status != "supported") {
				return MediaRoute{}
			}
		}
		return MediaRoute{Model: t.visionModel}
	}
	if t.baseModel != "" && t.visionCapability != nil && t.visionCapability(t.baseModel) == "supported" {
		return MediaRoute{Model: t.baseModel}
	}
	return MediaRoute{Model: t.visionFallback}
}

func (t *TaskTool) Execute(ctx context.Context, args json.RawMessage) (string, error) {
	var p struct {
		Prompt          string   `json:"prompt"`
		Description     string   `json:"description"`
		Tools           []string `json:"tools"`
		MaxSteps        int      `json:"max_steps"`
		RunInBackground bool     `json:"run_in_background"`
		Model           string   `json:"model"`
		Effort          string   `json:"effort"`
		Images          []string `json:"images"`
		ContinueFrom    string   `json:"continue_from"`
		ForkFrom        string   `json:"fork_from"`
	}
	if err := json.Unmarshal(args, &p); err != nil {
		return "", fmt.Errorf("invalid args: %w", err)
	}
	if p.Prompt == "" {
		return "", fmt.Errorf("prompt is required")
	}
	if p.RunInBackground && (t.foregroundOnly || ctx.Value(collaborationChildKey{}) == true && !t.canCollectBackground()) {
		return "", errors.New("background task unavailable without wait; use foreground delegation")
	}
	var route MediaRoute
	imageCtx := ctx
	if len(p.Images) > 0 && strings.TrimSpace(p.Model) == "" {
		route = t.defaultImageRoute()
		if route.Model == "" {
			return "", fmt.Errorf("image task requires a model; no verified default destination available")
		}
		p.Model = route.Model
		if t.visionRoute != nil {
			imageCtx = withMediaDestination(ctx, route.Model, route.Endpoint, route.FallbackFrom)
		}
	}

	maxSteps := p.MaxSteps
	if maxSteps <= 0 {
		// No explicit cap from the caller: mirror the parent. A finite parent caps
		// the sub-agent at half its budget (min 5) so a delegated sub-task stays
		// shorter than the whole turn; an unbounded parent yields an unbounded
		// sub-agent. The sub-agent shares the parent's ctx, so cancelling the turn
		// stops it, and it compacts its own context — the same bounds the parent has.
		if t.maxSteps > 0 {
			maxSteps = t.maxSteps / 2
			if maxSteps < 5 {
				maxSteps = 5
			}
		}
	}

	subReg := t.buildSubReg(p.Tools)
	if len(p.Tools) > 0 && len(subReg.Names()) == 0 {
		return "", fmt.Errorf("none of the requested tools are available to the sub-agent; keep parent-only operations in the parent session")
	}
	modelRef, effortRef := t.effectiveProfileForImages(p.Model, p.Effort, len(p.Images) > 0)
	selectedImages, err := t.selectImages(imageCtx, p.Images, modelRef)
	if err != nil {
		return "", err
	}
	if route.Model != "" && route != t.defaultImageRoute() {
		return "", fmt.Errorf("image task destination changed during approval; no image sent")
	}
	parentID, parent, _, _ := CallContext(ctx)
	parentTurnID, parentTurnLifetime := ParentTurn(ctx)
	run, err := t.prepareTranscriptRun(subReg, modelRef, effortRef, ParentSession(ctx), parentID, p.ContinueFrom, p.ForkFrom)
	if err != nil {
		return "", err
	}
	prov, pricing, ctxWin, err := t.resolveSubSessionRuntime(modelRef, effortRef)
	if err != nil {
		run.Release()
		return "", fmt.Errorf("sub-agent profile: %w", err)
	}

	finish := func(runCtx context.Context, answer string, err error) (string, error) {
		return t.transcripts.Finish(runCtx, run, answer, err, p.RunInBackground)
	}

	// Background: register a job that runs the sub-agent under the manager's
	// session context (so it survives this turn) and return immediately. The
	// sub-agent's tool activity still streams, nested under this call, because the
	// nested sink captures the parent ID + stream now (not from the job ctx).
	if p.RunInBackground {
		if err := ctx.Err(); err != nil {
			run.Release()
			return "", err
		}
		jm, ok := jobs.ScopeFromContext(ctx)
		if !ok {
			if run != nil {
				run.Release()
			}
			return "", fmt.Errorf("background execution is not available in this context")
		}
		label := p.Description
		if label == "" {
			label = "task"
		}
		if t.transcripts != nil && run != nil && run.Ref != "" {
			if err := t.transcripts.MarkRunning(run); err != nil {
				run.Release()
				return "", err
			}
		}
		if parent != nil {
			// Preserve accounting on the captured parent turn, but don't send
			// nested tool output to a replacement conversation.
			dest := parent
			parent = &requestLifecycleForwarder{target: dest, Sink: event.FuncSink(func(e event.Event) {
				switch e.Kind {
				case event.ChildStarted, event.ChildDone, event.Usage:
					dest.Emit(e)
				default:
					jm.EmitTo(dest, e)
				}
			})}
		}
		childSink, childDone := taskLifecycleSink(parentID, parent, parentTurnID)
		job, err := jm.StartIfActive(ctx, "task", label, func(jobCtx context.Context, _ io.Writer) (string, error) {
			defer childDone()
			defer run.Release()
			if access, ok := ctx.Value(delegationKey{}).(delegatedAccess); ok {
				jobCtx = context.WithValue(jobCtx, delegationKey{}, access)
			}
			jobCtx = carryCommandRefusals(jobCtx, ctx)
			// Carry attribution and its budget lifetime, not foreground cancellation.
			if parentTurnID != "" {
				jobCtx = context.WithValue(jobCtx, parentTurnContextKey{}, parentTurnContext{id: parentTurnID, lifetime: parentTurnLifetime})
			}
			answer, err := t.runSubSession(jobCtx, p.Prompt, selectedImages, subReg, childSink, maxSteps, prov, pricing, t.subagentEndpoint(modelRef, effortRef), ctxWin, run.Session)
			return finish(jobCtx, answer, err)
		})
		if err != nil {
			defer childDone()
			defer run.Release()
			return finish(ctx, "", err)
		}
		if run != nil && run.Ref != "" {
			return fmt.Sprintf("Started background task %q (%s).\nSubagent reference: %s\nIt runs across turns; collect its final answer with wait (or wait will return it once done), and you'll be notified when it finishes. If this task is needed for the current user request, call wait before giving the final answer.", job.ID, label, run.Ref), nil
		}
		return fmt.Sprintf("Started background task %q (%s). It runs across turns; collect its final answer with wait (or wait will return it once done), and you'll be notified when it finishes. If this task is needed for the current user request, call wait before giving the final answer.", job.ID, label), nil
	}

	// Foreground: run synchronously, nesting events under this call.
	defer run.Release()
	childSink, childDone := taskLifecycleSink(parentID, parent, parentTurnID)
	defer childDone()
	answer, err := t.runSubSession(ctx, p.Prompt, selectedImages, subReg, childSink, maxSteps, prov, pricing, t.subagentEndpoint(modelRef, effortRef), ctxWin, run.Session)
	return finish(ctx, answer, err)
}

// Both foreground and background tasks expose the same observed lifecycle.
// Begin only after preparation succeeds, and always pair it with a deferred end.
func taskLifecycleSink(parentID string, parent event.Sink, turn string) (event.Sink, func()) {
	nested := subSinkFor(parentID, parent, turn)
	id := event.NewRequestID()
	var usageReported atomic.Bool
	valid := parent != nil && strings.TrimSpace(turn) != ""
	if valid {
		parent.Emit(event.Event{Kind: event.ChildStarted, TurnID: turn, ParentTurnID: turn, ChildID: id})
	}
	sink := event.FuncSink(func(e event.Event) {
		if e.Kind == event.Usage {
			usageReported.Store(true)
			e.ChildID = id
		}
		nested.Emit(e)
	})
	return &requestLifecycleForwarder{Sink: sink, target: nested}, func() {
		if valid {
			parent.Emit(event.Event{Kind: event.ChildDone, TurnID: turn, ParentTurnID: turn, ChildID: id, ChildUsageReported: usageReported.Load()})
		}
	}
}

func (t *TaskTool) subagentEndpoint(modelRef, effort string) string {
	if t.resolveEndpoint != nil {
		return strings.TrimSpace(t.resolveEndpoint(modelRef, effort))
	}
	return strings.TrimSpace(t.providerEndpoint)
}

func (t *TaskTool) prepareTranscriptRun(subReg *tool.Registry, modelRef, effortRef, parentSession, parentID, continueFrom, forkFrom string) (*SubagentRun, error) {
	continueFrom = strings.TrimSpace(continueFrom)
	forkFrom = strings.TrimSpace(forkFrom)
	parentSession = strings.TrimSpace(parentSession)
	if continueFrom != "" && forkFrom != "" {
		return nil, fmt.Errorf("continue_from and fork_from are mutually exclusive")
	}
	if t.transcripts == nil {
		return nil, fmt.Errorf("subagent transcript store is required")
	}
	// Headless runs (e.g. `orca run`) never mint a session path, so there is
	// no parent session to own a transcript. Run the sub-agent ephemerally —
	// exactly as before persisted transcripts existed — instead of failing the
	// call. Continuation/fork need a persisted owner, so they error here.
	if parentSession == "" {
		if continueFrom != "" || forkFrom != "" {
			return nil, fmt.Errorf("continue_from/fork_from require a persisted session; none is active in this run")
		}
		return EphemeralSubagentRun(t.sysPrompt), nil
	}
	identityModel, identityEffort := t.effectiveIdentity(modelRef, effortRef)
	spec := SubagentSpec{
		Kind:             "task",
		Name:             "task",
		WorkspaceRoot:    t.workspaceRoot,
		ParentSession:    parentSession,
		ParentToolCallID: parentID,
		SystemPrompt:     t.sysPrompt,
		Registry:         subReg,
		Model:            identityModel,
		Effort:           identityEffort,
	}
	if continueFrom != "" || forkFrom != "" {
		if continueFrom != "" {
			return t.transcripts.PrepareContinue(continueFrom, spec)
		}
		return t.transcripts.PrepareFork(forkFrom, spec)
	}
	return t.transcripts.PrepareFresh(spec)
}

func (t *TaskTool) effectiveIdentity(modelRef, effort string) (string, string) {
	if t.identityProfile != nil {
		model, eff := t.identityProfile(modelRef, effort)
		return strings.TrimSpace(model), strings.TrimSpace(eff)
	}
	return t.effectiveModelIdentity(modelRef), t.effectiveEffortIdentity(effort)
}

func (t *TaskTool) effectiveModelIdentity(modelRef string) string {
	if strings.TrimSpace(modelRef) != "" {
		return strings.TrimSpace(modelRef)
	}
	return strings.TrimSpace(t.baseModel)
}

func (t *TaskTool) effectiveEffortIdentity(effort string) string {
	if strings.TrimSpace(effort) != "" {
		return strings.TrimSpace(effort)
	}
	return strings.TrimSpace(t.baseEffort)
}

// buildSubReg returns the sub-agent's tool set: the named whitelist (minus
// subagent/skill meta-tools, to bar recursive nesting), or every parent tool
// except those meta-tools.
func (t *TaskTool) buildSubReg(names []string) *tool.Registry {
	return FilterRegistry(t.parentReg, names, SubagentMetaTools()...)
}

// FilterRegistry builds a sub-registry from parent: the named whitelist (empty =
// every parent tool), minus any excluded names. Used to scope what a spawned
// sub-agent — a `task` sub-agent or a subagent skill — may call, e.g. excluding
// `task` to bar recursive nesting, or restricting to a skill's allowed-tools.
func FilterRegistry(parent *tool.Registry, names []string, exclude ...string) *tool.Registry {
	ex := make(map[string]bool, len(exclude))
	for _, e := range exclude {
		ex[e] = true
	}
	sub := tool.NewRegistry()
	src := names
	if len(src) == 0 {
		src = parent.Names()
	}
	for _, name := range src {
		if ex[name] {
			continue
		}
		if tl, ok := parent.Get(name); ok {
			sub.Add(tl)
		}
	}
	return sub
}

var plannerNonResearchTools = []string{
	"ask",
	"bash_output",
	"complete_step",
	"slash_command",
	"todo_write",
	"wait",
}

// PlannerToolRegistry returns the tool set exposed to the two-model planner:
// read-only research tools only. It deliberately excludes workflow/meta tools
// that are technically read-only but can prompt the user, update visible task
// state, wait on jobs, or expand commands instead of inspecting context.
func PlannerToolRegistry(parent *tool.Registry) *tool.Registry {
	exclude := append(SubagentMetaTools(), plannerNonResearchTools...)
	return FilterReadOnlyRegistry(parent, exclude...)
}

// FilterReadOnlyRegistry builds a sub-registry containing only tools whose
// ReadOnly contract is true, minus explicit exclusions.
func FilterReadOnlyRegistry(parent *tool.Registry, exclude ...string) *tool.Registry {
	ex := make(map[string]bool, len(exclude))
	for _, e := range exclude {
		ex[e] = true
	}
	sub := tool.NewRegistry()
	if parent == nil {
		return sub
	}
	for _, name := range parent.Names() {
		if ex[name] {
			continue
		}
		tl, ok := parent.Get(name)
		if !ok || !tl.ReadOnly() {
			continue
		}
		sub.Add(tl)
	}
	return sub
}

func (t *TaskTool) resolveSubSessionRuntime(modelRef, effort string) (provider.Provider, *provider.Pricing, int, error) {
	prov, pricing, ctxWin := t.prov, t.pricing, t.contextWindow
	if t.resolveProvider != nil && (modelRef != "" || effort != "") {
		p, pr, cw, err := t.resolveProvider(modelRef, effort)
		if err != nil {
			return nil, nil, 0, err
		}
		prov, pricing, ctxWin = p, pr, cw
	}
	return prov, pricing, ctxWin, nil
}

func (t *TaskTool) runSubSession(ctx context.Context, prompt string, images []provider.ImageContent, subReg *tool.Registry, sink event.Sink, maxSteps int, prov provider.Provider, pricing *provider.Pricing, endpoint string, ctxWin int, sess *Session) (string, error) {
	return RunSubAgentWithRichSession(ctx, prov, subReg, sess, RichInput{Text: prompt, Images: images}, Options{
		MaxSteps:          maxSteps,
		Temperature:       t.temperature,
		Pricing:           pricing,
		ProviderEndpoint:  endpoint,
		Gate:              t.gate,
		ContextWindow:     ctxWin,
		SoftCompactRatio:  t.softCompactRatio,
		CompactRatio:      t.compactRatio,
		CompactForceRatio: t.compactForceRatio,
		ArchiveDir:        t.archiveDir,
		ImageLoader:       frozenTaskImageLoader(images),
	}, sink)
}

func FormatSubagentResult(answer, ref string, failed bool) string {
	if ref == "" {
		return answer
	}
	if failed {
		if answer == "" {
			return "Subagent reference (failed): " + ref
		}
		return "Subagent reference (failed): " + ref + "\n\nFinal answer:\n" + answer
	}
	return "Subagent reference: " + ref + "\n\nFinal answer:\n" + answer
}

// RunSubAgentWithSession continues an existing sub-agent session with prompt and
// returns the latest final assistant answer. Fresh sub-agents pass a newly-created
// session; continued sub-agents pass a loaded transcript session.
func RunSubAgentWithSession(ctx context.Context, prov provider.Provider, reg *tool.Registry, sess *Session, prompt string, opts Options, sink event.Sink) (string, error) {
	return RunSubAgentWithRichSession(ctx, prov, reg, sess, RichInput{Text: prompt}, opts, sink)
}

func RunSubAgentWithRichSession(ctx context.Context, prov provider.Provider, reg *tool.Registry, sess *Session, input RichInput, opts Options, sink event.Sink) (string, error) {
	if sess == nil {
		return "", fmt.Errorf("sub-agent session is nil")
	}
	if access, ok := ctx.Value(delegationKey{}).(delegatedAccess); ok {
		access.child = opts.Gate
		opts.Gate = access
		// Foreground tasks must not inherit parent job handles via ctx.
		ctx = jobs.WithManager(ctx, nil)
		if access.permit.store != nil && reg != nil && reg.Len() != 0 {
			reg = FilterRegistry(reg, nil, "read_tool_result")
			opts.RuntimeTools = newResultRuntime(reg)
			defer opts.RuntimeTools.Close()
		}
	}
	sub := New(prov, reg, sess, opts, sink)
	if err := sub.RunRich(ctx, input); err != nil {
		return "", fmt.Errorf("sub-agent: %w", err)
	}
	// Walk the session backwards for the last assistant message with content —
	// that's the sub-agent's final answer. Intermediate assistant messages with
	// tool_calls but no text don't count.
	for i := len(sess.Messages) - 1; i >= 0; i-- {
		m := sess.Messages[i]
		if m.Role == provider.RoleAssistant && strings.TrimSpace(m.Content) != "" {
			return m.Content, nil
		}
	}
	return "", fmt.Errorf("sub-agent finished without producing a final answer")
}

func (t *TaskTool) selectImages(ctx context.Context, names []string, modelRef string) ([]provider.ImageContent, error) {
	if len(names) == 0 {
		return nil, nil
	}
	identity := strings.TrimSpace(modelRef)
	if identity == "" {
		identity = strings.TrimSpace(t.baseModel)
	}
	if len(names) > 8 {
		return nil, fmt.Errorf("a task can include at most 8 images")
	}
	if resolve, ok := ctx.Value(taskImageResolverKey{}).(TaskImageResolver); ok && resolve != nil {
		identity, _ = t.effectiveIdentity(modelRef, "")
		return resolve(ctx, names, identity)
	}
	available := TurnImages(ctx)
	selected := make([]provider.ImageContent, 0, len(names))
	var totalBytes int64
	seen := map[string]bool{}
	for _, name := range names {
		name = strings.TrimSpace(name)
		if name == "" {
			return nil, fmt.Errorf("image name must not be empty")
		}
		var found *provider.ImageContent
		for i := range available {
			if name == available[i].Path || name == available[i].Name {
				found = &available[i]
				break
			}
		}
		if found == nil {
			return nil, fmt.Errorf("image %q is not one of the current user's validated attachments", name)
		}
		if seen[found.Path] {
			continue
		}
		seen[found.Path] = true
		image := *found
		if err := t.checkImagePermission(ctx, "read_file", image.Path); err != nil {
			return nil, err
		}
		if t.imageLoader == nil {
			return nil, fmt.Errorf("image loading is unavailable for subagents")
		}
		hydrated, err := t.imageLoader(ctx, image)
		if err != nil {
			return nil, fmt.Errorf("image %q: %w", name, err)
		}
		// The legacy loader is host-supplied, but still cannot exceed the task's
		// byte budget even when metadata understates the encoded payload size.
		encodedSize := int64(len(hydrated.Data))*3/4 - int64(len(hydrated.Data)-len(strings.TrimRight(hydrated.Data, "=")))
		bytes := max(hydrated.Size, encodedSize)
		totalBytes += bytes
		if bytes > 10*1024*1024 || totalBytes > 20*1024*1024 {
			return nil, fmt.Errorf("task images exceed the 10 MB image or 20 MB total budget")
		}
		selected = append(selected, hydrated)
	}
	identity, _ = t.effectiveIdentity(modelRef, "")
	if err := t.checkImagePermission(ctx, "image_send", identity); err != nil {
		return nil, err
	}
	return selected, nil
}

// NestedSink returns a sink that forwards a sub-agent's tool activity to the
// parent stream, nested under the tool call carried by ctx, so a frontend shows
// it beneath that call (the same nesting `task` uses). Falls back to the given
// sink when ctx carries no call context. Used by subagent skills.
func NestedSink(ctx context.Context, fallback event.Sink) event.Sink {
	parentID, parent, _, ok := CallContext(ctx)
	if !ok || parent == nil {
		return fallback
	}
	parentTurnID, _ := ParentTurn(ctx)
	return subSinkFor(parentID, parent, parentTurnID)
}

// subSink forwards a sub-agent's tool dispatch/result events to the parent's
// event stream, tagged with the parent task call's ID so a frontend nests them
// under it. The sub-agent's own turn/text/reasoning events are dropped;
// usage receipts are forwarded for parent-turn accounting, while tool activity
// (the part worth seeing live) and the final answer (returned by Execute) reach
// the parent. The forwarded call IDs are namespaced
// with the parent ID so a sub-agent call can never collide with a parent call in
// the frontend's dispatch→result matching. Falls back to Discard when there's no
// parent stream (the headless run loop, or a direct Execute in tests).
func subSink(ctx context.Context) event.Sink {
	parentID, parent, _, ok := CallContext(ctx)
	if !ok || parent == nil {
		return event.Discard
	}
	parentTurnID, _ := ParentTurn(ctx)
	return subSinkFor(parentID, parent, parentTurnID)
}

// subSinkFor builds the nesting sink from an already-captured parent ID + stream,
// for the background path where the job runs under a context that no longer
// carries the call context. Falls back to Discard when there's no parent stream.
func subSinkFor(parentID string, parent event.Sink, parentTurnID ...string) event.Sink {
	if parent == nil {
		return event.Discard
	}
	var turn string
	if len(parentTurnID) > 0 {
		turn = parentTurnID[0]
	}
	return &requestLifecycleForwarder{target: parent, parentTurn: turn, Sink: event.FuncSink(func(e event.Event) {
		if len(parentTurnID) > 0 && parentTurnID[0] != "" {
			e.ParentTurnID = parentTurnID[0]
		}
		switch e.Kind {
		case event.ChildStarted, event.ChildDone:
			if IsRequestLifecycle(e) {
				parent.Emit(e)
			}
		case event.ToolDispatch, event.ToolResult:
			e.Tool.ParentID = parentID
			e.Tool.ID = parentID + "/" + e.Tool.ID
			parent.Emit(e)
		case event.Usage:
			if len(parentTurnID) > 0 && strings.TrimSpace(parentTurnID[0]) != "" {
				e.ParentTurnID = strings.TrimSpace(parentTurnID[0])
			}
			parent.Emit(e)
		}
	})}
}

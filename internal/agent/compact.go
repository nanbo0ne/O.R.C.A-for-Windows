package agent

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/nanbo0ne/O.R.C.A-for-Windows/internal/event"
	"github.com/nanbo0ne/O.R.C.A-for-Windows/internal/provider"
)

// Compaction is a low-frequency cache-reset point: the prompt grows append-only
// (high cache hits) until a turn nears compactRatio of the window, then it is
// compacted down to a tail budget. The budget is a fixed token count, not a
// fraction of the window, so a huge window still compacts rarely while a small
// one still lands below the trigger (which is what stops the re-compaction loop).
const (
	defaultSoftCompactRatio     = 0.5   // report growing context here, but keep the cache-stable prefix intact
	defaultCompactRatio         = 0.8   // trigger: prompt at this fraction of the window compacts
	defaultCompactForceRatio    = 0.9   // force compaction at this high-water mark even for low-value folds
	defaultCompactTarget        = 0.5   // safety cap: the kept tail never exceeds this fraction of the window
	defaultTailTokens           = 16384 // verbatim recent-tail budget, in tokens
	minRecentKeep               = 2     // never keep fewer recent messages than this
	minCompactMessages          = 2     // skip compaction below this many compactable messages
	fallbackTokPerChar          = 0.25  // ~4 chars/token, used before any usage is available to calibrate
	compactionFallbackMaxTokens = 4096
	compactionFailureBackoff    = 30 * time.Second
)

type compactionFailureKind string

const (
	compactionModelUnavailable  compactionFailureKind = "model_unavailable"
	compactionEffortUnsupported compactionFailureKind = "effort_unsupported"
	compactionRequestShape      compactionFailureKind = "request_shape_unsupported"
	compactionContextTooLarge   compactionFailureKind = "context_too_large"
	compactionTransient         compactionFailureKind = "transient"
	compactionEmpty             compactionFailureKind = "empty_summary"
	compactionCancelled         compactionFailureKind = "cancelled"
	compactionUnknown           compactionFailureKind = "unknown"
)

type compactionError struct {
	kind compactionFailureKind
	err  error
}

func (e *compactionError) Error() string {
	if e == nil || e.err == nil {
		return "compaction failed"
	}
	switch e.kind {
	case compactionModelUnavailable:
		return "context compaction failed: the selected model is unavailable at this provider endpoint; refresh the model list or switch models. The original history was kept."
	case compactionEffortUnsupported:
		return "context compaction failed: this provider rejected the reasoning setting, including its compatibility retry. The original history was kept."
	case compactionContextTooLarge:
		return "context compaction failed: the selected history is still too large for this model. Start a new context or remove large tool output; the original history was kept."
	case compactionRequestShape:
		return "context compaction failed: this provider rejected the summary request. The original history was kept."
	case compactionTransient:
		return "context compaction failed after a bounded retry because the provider was temporarily unavailable. The original history was kept."
	case compactionEmpty:
		return "context compaction failed because the provider returned an empty summary. The original history was kept."
	case compactionCancelled:
		return "context compaction was cancelled. The original history was kept."
	default:
		return fmt.Sprintf("context compaction failed: %v. The original history was kept.", e.err)
	}
}

func (e *compactionError) Unwrap() error {
	if e == nil {
		return nil
	}
	return e.err
}

// checkpointTag wraps the compaction handoff so the model can distinguish it
// from live user input and later strip or skip it when reasoning about the
// current turn.
const (
	checkpointTagOpen  = "<context-checkpoint>"
	checkpointTagClose = "</context-checkpoint>"
)

// checkpointSystemPrompt instructs the model to write a handoff packet for the
// next LLM that will continue the same task. The shape mirrors what a coding
// agent needs after older turns are dropped: what was done, what is important
// to remember, what remains, and any concrete references needed to continue.
const checkpointSystemPrompt = `你正在执行 CONTEXT CHECKPOINT 压缩。请为另一个将接续任务的大语言模型（LLM）创建一个交接摘要。

目标：让接续模型只看这份摘要，也能无缝继续当前任务。

必须包含：

## 当前进度
已经做了什么，当前推进到哪里，哪些关键决策已经定下。

## 重要上下文与约束
必须保留的用户偏好、项目约束、文件位置、命名规则、行为要求。

## 尚待完成
明确列出下一步要做什么，按优先级从高到低写。

## 继续所需资料
任何关键数据、示例、路径、参考文件、命令、错误信息或注意事项。

要求：
- 简洁、有条理，像交接给下一位执行者
- 不要复述完整对话
- 不要编造不存在的信息
- 如果某项信息不确定，直接说明不确定
- 保留关键专有名词、路径、数字和约束原文
- 输出中文

可选补充：
- 如果用户有明确偏好，也要写进摘要
- 如果有未解决的 bug 或风险，也要写清楚
`

// maybeCompact compacts the session when the last turn's prompt has grown to the
// configured fraction of the context window. It is a no-op when compaction is
// disabled (no window) or usage is unavailable.
func (a *Agent) maybeCompact(ctx context.Context, u *provider.Usage) {
	a.refreshRuntimeContext()
	if a.RuntimeContextConfirmed() {
		if _, measured, _ := a.ContextOccupancy(); !measured {
			return
		}
	}
	if a.ContextWindow() <= 0 || u == nil || u.PromptTokens == 0 {
		return
	}
	if !a.compactionBackoffUntil.IsZero() {
		if time.Now().Before(a.compactionBackoffUntil) {
			return
		}
		a.compactionBackoffUntil = time.Time{}
	}
	high := int(float64(a.ContextWindow()) * a.compactRatio)
	if a.autoCompactCooldown {
		if u.PromptTokens < high {
			a.autoCompactCooldown = false
		} else {
			if !a.compactStuck {
				a.compactStuck = true
				a.sink.Emit(event.Event{Kind: event.Notice, Level: event.LevelWarn, Text: fmt.Sprintf(
					"Auto-compaction paused: context_window=%d is still above the %.0f%% compact threshold immediately after a CONTEXT CHECKPOINT. Raise context_window or reduce large tool output to avoid repeated checkpoints.",
					a.ContextWindow(), a.compactRatio*100)})
			}
			return
		}
	}
	soft := int(float64(a.ContextWindow()) * a.softCompactRatio)
	// Between the soft ratio and the trigger, report growing context once without
	// rewriting the prefix — a compaction here would needlessly crater the cache.
	if u.PromptTokens >= soft && u.PromptTokens < high && !a.softCompactNoticed {
		a.softCompactNoticed = true
		a.sink.Emit(event.Event{Kind: event.Notice, Level: event.LevelInfo, Text: fmt.Sprintf("context reached %.0f%% of window; keeping cache-first prefix until compact threshold %.0f%%", a.softCompactRatio*100, a.compactRatio*100)})
		return
	}
	if u.PromptTokens < high {
		// A turn that sits under the trigger is the breathing room a healthy
		// compaction buys; it clears the stuck latch, the run counter, and the
		// one-shot soft notice.
		a.consecutiveCompacts = 0
		a.compactStuck = false
		a.softCompactNoticed = false
		return
	}
	if a.compactStuck {
		return
	}
	force := u.PromptTokens >= int(float64(a.ContextWindow())*a.compactForceRatio)
	// Prune before folding: when eliding stale tool results alone clears the
	// trigger, this turn's (paid) summarize call is skipped entirely.
	ratio := a.tokPerChar()
	if st, err := a.PruneStaleToolResults(); err == nil && st.Results > 0 {
		saved := int(float64(st.SavedChars) * ratio)
		a.sink.Emit(event.Event{Kind: event.Notice, Level: event.LevelInfo, Text: fmt.Sprintf(
			"pruned %d stale tool results (~%d tokens est.) before compaction", st.Results, saved)})
		if !force && u.PromptTokens-saved < high {
			return
		}
	}
	if err := a.compact(ctx, "auto", "", force); err != nil {
		a.compactionBackoffUntil = time.Now().Add(compactionFailureBackoff)
		a.sink.Emit(event.Event{Kind: event.Notice, Level: event.LevelInfo, Text: fmt.Sprintf("compaction skipped: %v", err)})
		return
	}
	a.autoCompactCooldown = true
	// A healthy compaction drops the prompt under the trigger, so the next turn
	// won't compact. Compacting on consecutive turns means the kept tail alone
	// exceeds the trigger — the system prompt plus one verbatim turn is bigger than
	// the window allows. Re-firing every turn is the loop users hit, so pause
	// auto-compaction and say why, once.
	a.consecutiveCompacts++
	if a.consecutiveCompacts >= 2 {
		a.compactStuck = true
		a.sink.Emit(event.Event{Kind: event.Notice, Level: event.LevelWarn, Text: fmt.Sprintf(
			"context_window=%d is too small for compaction to help (the system prompt plus one turn already exceeds %.0f%% of it); raise context_window or shrink tool output. Auto-compaction paused until the prompt drops.",
			a.ContextWindow(), a.compactRatio*100)})
	}
}

// foldEconomics estimates whether compacting the given region saves enough
// tokens to justify the summarization API call. It returns false when the
// region is too small for the savings to outweigh the extra round-trip cost
// and latency of calling the summarizer.
func foldEconomics(region []provider.Message) bool {
	const minFoldTokens = 400
	return estimateMessagesTokens(region) >= minFoldTokens
}

func estimateMessagesTokens(msgs []provider.Message) int {
	total := 0
	for _, m := range msgs {
		total += 4 // chat-message framing overhead
		total += estimateTextTokens(m.Content)
		total += estimateTextTokens(messageProtocolReasoning(m))
		total += estimateTextTokens(m.Name)
		total += estimateTextTokens(m.ToolCallID)
		for _, image := range m.Images {
			total += estimateImageTokens(image)
		}
		for _, tc := range m.ToolCalls {
			total += 8
			total += estimateTextTokens(tc.ID)
			total += estimateTextTokens(tc.Name)
			total += estimateTextTokens(tc.Arguments)
		}
	}
	return total
}

const (
	estimatedImageTokensPerImage    = 1024
	maxEstimatedImageTokensPerImage = 4096
)

// estimateImageTokens reserves a bounded, provider-independent budget for an
// image. Providers tokenize images differently, so this estimate deliberately
// does not apply a vendor-specific formula or treat base64 length as tokens.
// Persisted image metadata is still counted so unusually long references cannot
// disappear from the compaction estimate.
func estimateImageTokens(image provider.ImageContent) int {
	total := estimatedImageTokensPerImage +
		estimateTextTokens(image.Path) +
		estimateTextTokens(image.Name) +
		estimateTextTokens(image.MediaType)
	if total > maxEstimatedImageTokensPerImage {
		return maxEstimatedImageTokensPerImage
	}
	return total
}

// EstimateContextTokens returns the same conservative message-size estimate used
// by compaction. It is intentionally based on the live session messages rather
// than provider-reported prompt usage: provider usage can include cache/accounting
// details that are useful for billing but too noisy for a UI context-window gauge.
func EstimateContextTokens(msgs []provider.Message) int {
	return estimateMessagesTokens(msgs)
}

func estimateTextTokens(s string) int {
	if s == "" {
		return 0
	}
	// A conservative cross-language approximation: English-ish text trends near
	// four bytes per token, while CJK-heavy text is closer to one rune per token.
	bytes := len(s)
	runes := utf8.RuneCountInString(s)
	byBytes := (bytes + 3) / 4
	if runes > byBytes {
		return runes
	}
	return byBytes
}

// compact summarizes the older middle of the session and replaces it in place:
// the session becomes system + summary + recent tail. The dropped originals are
// archived first, so the full history stays traceable. trigger is "auto" (the
// window threshold) or "manual" (/compact); it rides the Compaction events so a
// frontend can label the card. instructions is optional extra summary guidance
// (the user's `/compact <focus>` text); a PreCompact hook can contribute more.
// force bypasses the fold-economics skip (manual /compact and the force-ratio
// high-water mark always compact). A Started event is emitted before the (network)
// summarize so the UI can show a "compacting…" placeholder, and a Done event
// (carrying the summary) replaces it.
func (a *Agent) compact(ctx context.Context, trigger, instructions string, force bool) error {
	a.refreshRuntimeContext()
	msgs := a.session.Snapshot()
	head, start, ok := a.planCompaction(msgs, minCompactMessages)
	if !ok {
		// A single huge message can still be worth folding. Keep the normal
		// message-count guard for small histories, but let content size decide
		// whether a one-message region has real compaction value.
		head, start, ok = a.planCompaction(msgs, 1)
	}
	if !ok {
		return nil // recent tail already covers everything worth keeping
	}
	// Economic check: skip if the region is too small to justify the summarizer
	// call, unless force (manual /compact or the force-ratio ceiling) demands it.
	if !force && !foldEconomics(msgs[head:start]) {
		return nil
	}
	// Finalize the cut before asking for a summary. Every removed message
	// must be both in the summarizer input and in the optional archive.
	start = checkpointTailStart(msgs, start, a.ContextWindow(), a.tailFloor())
	region := msgs[head:start]
	ctx, release, err := a.beginSummaryTask(ctx)
	if err != nil {
		return err
	}
	defer release()

	a.sink.Emit(event.Event{Kind: event.CompactionStarted, Compaction: event.Compaction{Trigger: trigger}})

	// A PreCompact hook can steer what the checkpoint keeps; its stdout joins any
	// explicit /compact <focus> text.
	if a.hooks != nil {
		if hookInstr := a.hooks.PreCompact(ctx, trigger); hookInstr != "" {
			if instructions != "" {
				instructions += "\n"
			}
			instructions += hookInstr
		}
	}

	checkpoint, err := a.summarize(ctx, region, instructions)
	if err != nil {
		a.emitCompactionAborted(trigger)
		return err
	}

	// Do not create an archive until the provider has returned a valid summary.
	// A failed model request must leave both the live session and its on-disk
	// trace untouched.
	if err := ctx.Err(); err != nil {
		a.emitCompactionAborted(trigger)
		return err
	}
	tail := msgs[start:]
	archived := ""
	if a.archiveDir != "" {
		path, err := archiveMessages(a.archiveDir, region)
		if err != nil {
			a.emitCompactionAborted(trigger)
			return fmt.Errorf("archive: %w", err)
		}
		archived = path
	}

	compacted := make([]provider.Message, 0, head+1+len(tail))
	compacted = append(compacted, msgs[:head]...)
	compacted = append(compacted, provider.Message{
		Role: provider.RoleUser,
		Content: checkpointTagOpen + "\n" +
			"CONTEXT CHECKPOINT\n" +
			checkpoint + "\n" +
			checkpointTagClose,
	})
	compacted = append(compacted, tail...)
	if err := ctx.Err(); err != nil {
		a.emitCompactionAborted(trigger)
		return err
	}
	if err := a.session.commitCompaction(ctx, msgs, compacted, &DisplayEntry{Trigger: trigger, Messages: len(region), Summary: checkpoint, Archive: archived}); err != nil {
		a.emitCompactionAborted(trigger)
		return err
	}

	a.sink.Emit(event.Event{Kind: event.CompactionDone, Compaction: event.Compaction{
		Trigger: trigger, Messages: len(region), Summary: checkpoint, Archive: archived,
	}})
	return nil
}

// emitCompactionAborted resolves a "compacting…" placeholder when a pass fails
// after the Started event: a Done with no summary tells a frontend to drop the
// placeholder. The caller still surfaces the reason (a Notice), so this carries
// no text of its own.
func (a *Agent) emitCompactionAborted(trigger string) {
	a.sink.Emit(event.Event{Kind: event.CompactionDone, Compaction: event.Compaction{Trigger: trigger}})
}

// SummarizeFrom replaces the messages from fromIdx onward with a single summary,
// keeping everything before it verbatim ("summarize from here"). fromIdx is a turn
// boundary (a user message), so the split never severs a tool_call/result pair —
// those live within one turn. A no-op when the region is empty.
func (a *Agent) SummarizeFrom(ctx context.Context, fromIdx int) error {
	msgs := a.session.Snapshot()
	if fromIdx < 0 || fromIdx >= len(msgs) {
		return nil
	}
	ctx, release, err := a.beginSummaryTask(ctx)
	if err != nil {
		return err
	}
	defer release()
	region := msgs[fromIdx:]
	summary, err := a.summarize(ctx, region, "")
	if err != nil {
		return err
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	archived := ""
	if a.archiveDir != "" {
		archived, err = archiveMessages(a.archiveDir, region)
		if err != nil {
			return fmt.Errorf("archive: %w", err)
		}
	}
	next := make([]provider.Message, 0, fromIdx+1)
	next = append(next, msgs[:fromIdx]...)
	next = append(next, provider.Message{
		Role:    provider.RoleUser,
		Content: "Summary of the later conversation (compacted from here on):\n" + summary,
	})
	if err := ctx.Err(); err != nil {
		return err
	}
	if err := a.session.commitCompaction(ctx, msgs, next, &DisplayEntry{Trigger: "from", Messages: len(region), Summary: summary, Archive: archived}); err != nil {
		return err
	}
	a.sink.Emit(event.Event{Kind: event.CompactionDone, Compaction: event.Compaction{Trigger: "from", Messages: len(region), Summary: summary, Archive: archived}})
	a.sink.Emit(event.Event{Kind: event.Notice, Level: event.LevelInfo,
		Text: fmt.Sprintf("summarized %d later messages → summary", len(region))})
	return nil
}

// SummarizeUpTo replaces the messages before toIdx (after the system prompt) with
// a single summary, keeping toIdx onward verbatim ("summarize up to here"). toIdx
// is a turn boundary, so no tool pair is split. A no-op when the region is empty.
func (a *Agent) SummarizeUpTo(ctx context.Context, toIdx int) error {
	msgs := a.session.Snapshot()
	head := 0
	if len(msgs) > 0 && msgs[0].Role == provider.RoleSystem {
		head = 1
	}
	if toIdx <= head || toIdx > len(msgs) {
		return nil
	}
	ctx, release, err := a.beginSummaryTask(ctx)
	if err != nil {
		return err
	}
	defer release()
	region := msgs[head:toIdx]
	summary, err := a.summarize(ctx, region, "")
	if err != nil {
		return err
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	archived := ""
	if a.archiveDir != "" {
		archived, err = archiveMessages(a.archiveDir, region)
		if err != nil {
			return fmt.Errorf("archive: %w", err)
		}
	}
	next := make([]provider.Message, 0, head+1+len(msgs)-toIdx)
	next = append(next, msgs[:head]...)
	next = append(next, provider.Message{
		Role:    provider.RoleUser,
		Content: "Summary of earlier conversation (compacted up to here):\n" + summary,
	})
	next = append(next, msgs[toIdx:]...)
	if err := ctx.Err(); err != nil {
		return err
	}
	if err := a.session.commitCompaction(ctx, msgs, next, &DisplayEntry{Trigger: "up-to", Messages: len(region), Summary: summary, Archive: archived}); err != nil {
		return err
	}
	a.sink.Emit(event.Event{Kind: event.CompactionDone, Compaction: event.Compaction{Trigger: "up-to", Messages: len(region), Summary: summary, Archive: archived}})
	a.sink.Emit(event.Event{Kind: event.Notice, Level: event.LevelInfo,
		Text: fmt.Sprintf("summarized %d earlier messages → summary", len(region))})
	return nil
}

// planCompaction locates the region to summarize. head is the count of leading
// messages preserved verbatim (the system prompt, if any); start is where the
// preserved recent tail begins, so msgs[head:start] is compacted. The tail is
// bounded by a token budget (not a message count), so a few large tool outputs
// can't keep it above the trigger and re-fire compaction every turn. ok is false
// when there is too little to compact.
func (a *Agent) planCompaction(msgs []provider.Message, min int) (head, start int, ok bool) {
	if len(msgs) > 0 && msgs[0].Role == provider.RoleSystem {
		head = 1
	}
	if a.ContextWindow() > 0 {
		budget := defaultTailTokens
		if maxByWin := int(float64(a.ContextWindow()) * defaultCompactTarget); maxByWin < budget {
			budget = maxByWin
		}
		start = tailStart(msgs, head, budget, a.tokPerChar(), a.tailFloor())
	} else {
		// No window to budget against (manual /compact on an unconfigured
		// provider): keep a fixed count of recent messages, aligned off any tool.
		start = len(msgs) - a.tailFloor()
		for start > head && msgs[start].Role == provider.RoleTool {
			start--
		}
	}
	if start < head {
		start = head
	}
	if start-head < min {
		return head, start, false
	}
	return head, start, true
}

func (a *Agent) tailFloor() int {
	if a.recentKeep > minRecentKeep {
		return a.recentKeep
	}
	return minRecentKeep
}

// tailStart walks newest→oldest, growing the verbatim tail until the next
// message would push its token estimate past budgetTokens (but never below
// minKeep messages), then aligns the boundary back off any tool result so the
// tail never begins with an orphan whose assistant tool_calls were summarized
// away.
func tailStart(msgs []provider.Message, head, budgetTokens int, tokPerChar float64, minKeep int) int {
	start := len(msgs)
	acc := 0
	for i := len(msgs) - 1; i > head; i-- {
		c := int(float64(msgChars(msgs[i])) * tokPerChar)
		if len(msgs)-i > minKeep && acc+c > budgetTokens {
			break
		}
		acc += c
		start = i
	}
	// start == len(msgs) when nothing fit the tail (a session too small to have a
	// message after head); there is no msgs[start] to align off, and the caller's
	// minCompactMessages check then no-ops the pass.
	for start > head && start < len(msgs) && msgs[start].Role == provider.RoleTool {
		start--
	}
	return start
}

// tokPerChar derives a tokens-per-character ratio from the last turn's real
// usage so per-message estimates track the provider's tokenizer without a local
// one. Reasoning is excluded from the baseline character count; when sent by
// the provider its token cost is reflected in the observed ratio instead.
// Falls back to ~4 chars/token before
// any usage is known, and ignores absurd ratios.
func (a *Agent) tokPerChar() float64 {
	if _, measured, _ := a.ContextOccupancy(); !measured {
		return fallbackTokPerChar
	}
	s := a.Session()
	s.mu.RLock()
	defer s.mu.RUnlock()
	// The denominator belongs to the measured request, not the history after
	// appending its answer/tools or a later user message. Old receipts lack it.
	r := s.usage.Requests[s.usage.ContextRequestID]
	if r.Usage != nil && r.Usage.PromptTokens > 0 && r.PromptChars > 0 {
		if ratio := float64(r.Usage.PromptTokens) / float64(r.PromptChars); ratio > 0.05 && ratio < 2 {
			return ratio
		}
	}
	return fallbackTokPerChar
}

// msgChars counts the stable content and tool-call characters used to calibrate
// the observed token ratio, independent of provider-specific reasoning replay.
func msgChars(m provider.Message) int {
	n := len(m.Content)
	for _, tc := range m.ToolCalls {
		n += len(tc.Name) + len(tc.Arguments)
	}
	return n
}

func messageProtocolReasoning(m provider.Message) string {
	if m.ProtocolReasoningContent != nil {
		return *m.ProtocolReasoningContent
	}
	return m.ReasoningContent
}

func charsOfMessages(msgs []provider.Message) int {
	n := 0
	for _, m := range msgs {
		n += msgChars(m)
	}
	return n
}

// Include framing, reasoning and images in the tail estimate. The generated
// checkpoint length is unknown; the recent floor and whole tool batches take
// priority over the target. Never trim again after the summary is generated.
func checkpointTailStart(msgs []provider.Message, start, window, minKeep int) int {
	target := int(float64(window) * defaultCompactTarget)
	if target <= 0 || len(msgs)-start <= minKeep {
		return start
	}
	remaining := target - estimateMessagesTokens([]provider.Message{{
		Role: provider.RoleUser, Content: checkpointTagOpen + "\nCONTEXT CHECKPOINT\n\n" + checkpointTagClose,
	}})
	i := len(msgs)
	for i > start {
		remaining -= estimateMessagesTokens(msgs[i-1 : i])
		if remaining < 0 && len(msgs)-i >= minKeep {
			break
		}
		i--
	}
	for i > start && i < len(msgs) && msgs[i].Role == provider.RoleTool {
		i--
	}
	return i
}

// summarize asks the executor's own provider (no tools) to distill the region
// into a checkpoint handoff, returning the collected text. instructions, when
// non-empty, is appended to the system prompt as extra focus guidance (from
// /compact <focus> and/or a PreCompact hook).
func (a *Agent) summarize(ctx context.Context, region []provider.Message, instructions string) (string, error) {
	checkpoint, err := a.summarizeAttempt(ctx, region, instructions, summaryAttempt{})
	if err == nil {
		return checkpoint, nil
	}
	kind := classifyCompactionError(err)
	if provider.ReplayForbidden(err) || kind == compactionModelUnavailable || kind == compactionContextTooLarge || kind == compactionCancelled {
		return "", &compactionError{kind: kind, err: err}
	}

	if kind == compactionEffortUnsupported {
		omit := ""
		checkpoint, fallbackErr := a.summarizeAttempt(ctx, region, instructions, summaryAttempt{
			purpose:        provider.RequestPurposeCompactionFallback,
			effortOverride: &omit,
		})
		if fallbackErr == nil {
			return checkpoint, nil
		}
		return "", &compactionError{kind: fallbackKind(kind, fallbackErr), err: fallbackErr}
	}

	if kind == compactionRequestShape || kind == compactionTransient || kind == compactionEmpty {
		checkpoint, fallbackErr := a.summarizeAttempt(ctx, region, instructions, summaryAttempt{
			purpose:         provider.RequestPurposeCompactionFallback,
			disableThinking: true,
			maxTokens:       compactionFallbackMaxTokens,
			conversation:    true,
		})
		if fallbackErr == nil {
			return checkpoint, nil
		}
		return "", &compactionError{kind: fallbackKind(kind, fallbackErr), err: fallbackErr}
	}

	return "", &compactionError{kind: kind, err: err}
}

type summaryAttempt struct {
	purpose         provider.RequestPurpose
	effortOverride  *string
	disableThinking bool
	maxTokens       int
	conversation    bool
}

// Keep provider identity valid until the checkpoint is committed, including
// manual summaries that do not run inside the normal Agent turn loop.
func (a *Agent) beginSummaryTask(ctx context.Context) (context.Context, func(), error) {
	ctx, endTurn := WithParentTurn(ctx)
	if scoped, ok := a.prov.(provider.TaskProvider); ok {
		parent, _ := ParentTurn(ctx)
		taskCtx, release, err := scoped.BeginTask(ctx, a.session.ConversationID(), parent)
		if err != nil {
			endTurn()
			return nil, nil, err
		}
		return taskCtx, func() { release(); endTurn() }, nil
	}
	return ctx, endTurn, nil
}

func (a *Agent) summarizeAttempt(ctx context.Context, region []provider.Message, instructions string, attempt summaryAttempt) (string, error) {
	// Observe the task's cancellation directly. Its Done channel can close
	// before cancellation propagates to the provider's request context.
	ctx = provider.WithCancellationDiagnostic(ctx)
	requestCtx, cancel := context.WithCancel(ctx)
	defer cancel()
	sys := checkpointSystemPrompt
	if strings.TrimSpace(instructions) != "" {
		sys += "\n\nAdditional focus for this CONTEXT CHECKPOINT (prioritize keeping this):\n" + strings.TrimSpace(instructions)
	}
	if attempt.conversation {
		sys += "\n\nCompatibility fallback: this is an internal continuation for context compression. Do not call tools, request approvals, modify files, or perform external actions. Return only a concise handoff summary."
	}
	requestID := event.NewRequestID()
	measurement := newRequestMeasurement(requestID, false)
	parentTurnID, _ := ParentTurn(ctx)
	a.sink.Emit(event.Event{Kind: event.ChildStarted, RequestID: requestID, ParentTurnID: parentTurnID, ChildID: RequestLifecyclePrefix + a.session.ConversationID()})
	defer func() {
		a.session.RecordRequest(measurement.receipt())
		a.sink.Emit(event.Event{Kind: event.ChildDone, RequestID: requestID, ParentTurnID: parentTurnID, ChildID: RequestLifecyclePrefix + a.session.ConversationID(), Usage: measurement.receipt().Usage})
	}()
	requestPricing := a.pricing.SnapshotAt(time.Now())
	var usage *provider.Usage
	defer func() {
		if usageHasTokens(usage) {
			parentTurnID, _ := ParentTurn(ctx)
			a.sink.Emit(event.Event{Kind: event.Usage, ParentTurnID: parentTurnID, RequestID: requestID, ProviderEndpoint: a.providerEndpoint, Usage: usage, Pricing: requestPricing})
		}
	}()
	parentTaskID, _ := ParentTurn(ctx)
	ch, err := a.prov.Stream(requestCtx, provider.Request{
		ParentTaskID: parentTaskID,
		RequestID:    requestID,
		Purpose:      requestPurpose(attempt.purpose),
		Messages: []provider.Message{
			{Role: provider.RoleSystem, Content: sys},
			{Role: provider.RoleUser, Content: renderTranscript(region)},
		},
		Temperature:             a.temperature,
		MaxTokens:               attempt.maxTokens,
		DisableThinking:         attempt.disableThinking,
		ReasoningEffortOverride: attempt.effortOverride,
	})
	if err != nil {
		return "", completionFailure(ctx, err)
	}

	var b strings.Builder
	for {
		if err := ctx.Err(); err != nil {
			return "", provider.NoRequestReplay(provider.CancellationError(ctx))
		}
		var chunk provider.Chunk
		select {
		case <-ctx.Done():
			return "", provider.NoRequestReplay(provider.CancellationError(ctx))
		case next, ok := <-ch:
			if !ok {
				measurement.finish()
				return "", completionFailure(ctx, provider.NoRequestReplay(errors.New("summary stream ended without a completion marker")))
			}
			chunk = next
		}
		measurement.observe(chunk)
		switch chunk.Type {
		case provider.ChunkText:
			b.WriteString(chunk.Text)
		case provider.ChunkUsage:
			usage = MergeUsage(usage, chunk.Usage)
		case provider.ChunkError:
			if chunk.Err == nil {
				return "", completionFailure(ctx, provider.NoRequestReplay(errors.New("summary stream failed without an error detail")))
			}
			return "", completionFailure(ctx, chunk.Err)
		case provider.ChunkToolCallStart, provider.ChunkToolCall:
			return "", completionFailure(ctx, provider.NoRequestReplay(errors.New("summary response unexpectedly requested a tool")))
		case provider.ChunkDone:
			if err := ctx.Err(); err != nil {
				return "", provider.NoRequestReplay(provider.CancellationError(ctx))
			}
			// A transport can finish successfully with only a filtered or
			// truncated checkpoint. Older providers omit the finish reason.
			if usage != nil && usage.FinishReason != "" && usage.FinishReason != "stop" {
				return "", provider.NoRequestReplay(errors.New("summary did not finish normally"))
			}
			s := strings.TrimSpace(b.String())
			if s == "" {
				return "", fmt.Errorf("summarizer returned empty output")
			}
			return s, nil
		}
	}
}

func requestPurpose(p provider.RequestPurpose) provider.RequestPurpose {
	if p == "" {
		return provider.RequestPurposeCompaction
	}
	return p
}

func fallbackKind(original compactionFailureKind, err error) compactionFailureKind {
	kind := classifyCompactionError(err)
	if kind == compactionUnknown {
		return original
	}
	return kind
}

func classifyCompactionError(err error) compactionFailureKind {
	if err == nil {
		return compactionUnknown
	}
	if errors.Is(err, context.Canceled) || errors.Is(err, context.DeadlineExceeded) {
		return compactionCancelled
	}
	if strings.Contains(strings.ToLower(err.Error()), "summarizer returned empty output") {
		return compactionEmpty
	}
	var apiErr *provider.APIError
	if !errors.As(err, &apiErr) {
		if provider.IsStreamInterrupted(err) {
			return compactionTransient
		}
		return compactionUnknown
	}
	body := strings.ToLower(apiErr.Body)
	if apiErr.Status == 404 && (strings.Contains(body, "model_not_found") || strings.Contains(body, "model not found")) {
		return compactionModelUnavailable
	}
	if apiErr.Status == 400 || apiErr.Status == 422 {
		if containsAny(body, "reasoning_effort", "reasoning effort", "thinking", "unsupported parameter", "invalid effort") {
			return compactionEffortUnsupported
		}
		if containsAny(body, "context length", "context_length", "maximum context", "too many tokens", "prompt is too long") {
			return compactionContextTooLarge
		}
		return compactionRequestShape
	}
	if provider.RetryableStatus(apiErr.Status) {
		return compactionTransient
	}
	return compactionUnknown
}

func containsAny(s string, markers ...string) bool {
	for _, marker := range markers {
		if strings.Contains(s, marker) {
			return true
		}
	}
	return false
}

// renderTranscript flattens messages into a readable transcript for summarization.
func renderTranscript(msgs []provider.Message) string {
	var b strings.Builder
	for _, m := range msgs {
		switch m.Role {
		case provider.RoleUser:
			fmt.Fprintf(&b, "[user]\n%s\n\n", m.Content)
		case provider.RoleAssistant:
			if m.Content != "" {
				fmt.Fprintf(&b, "[assistant]\n%s\n", m.Content)
			}
			for _, tc := range m.ToolCalls {
				fmt.Fprintf(&b, "[assistant calls %s] %s\n", tc.Name, tc.Arguments)
			}
			b.WriteString("\n")
		case provider.RoleTool:
			fmt.Fprintf(&b, "[tool %s result]\n%s\n\n", m.Name, m.Content)
		case provider.RoleSystem:
			fmt.Fprintf(&b, "[system]\n%s\n\n", m.Content)
		}
	}
	return b.String()
}

// archiveMessages writes the dropped originals to a timestamped .jsonl (one
// message per line) under dir, returning the file path.
func archiveMessages(dir string, msgs []provider.Message) (string, error) {
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return "", err
	}
	f, err := os.CreateTemp(dir, time.Now().Format("20060102-150405.000")+"-*.jsonl")
	if err != nil {
		return "", err
	}
	path := f.Name()
	ok := false
	defer func() {
		f.Close()
		if !ok {
			os.Remove(path)
		}
	}()

	enc := json.NewEncoder(f)
	for _, m := range msgs {
		if err := enc.Encode(m); err != nil {
			return "", err
		}
	}
	if err := f.Sync(); err != nil {
		return "", err
	}
	if err := f.Close(); err != nil {
		return "", err
	}
	ok = true
	return path, nil
}

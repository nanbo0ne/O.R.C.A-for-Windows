package agent

import (
	"context"
	"crypto/sha256"
	"encoding/json"
	"path/filepath"
	"slices"
	"strings"
	"sync"

	"github.com/nanbo0ne/O.R.C.A-for-Windows/internal/permission"
	"github.com/nanbo0ne/O.R.C.A-for-Windows/internal/provider"
)

type refusalKey struct{}

// A refusal is not an execution error. Prevent an identical command migrating
// to another shell in this turn, including direct delegation. This supplements
// rather than replaces the policy checks on every other action.
type commandRefusals struct {
	mu     sync.Mutex
	denied map[refusalScope]struct{}
}

type refusalScope struct {
	epoch, revision uint64
	digest          progressDigest
}

func withCommandRefusals(ctx context.Context) context.Context {
	if _, ok := ctx.Value(refusalKey{}).(*commandRefusals); ok {
		return ctx
	}
	return newCommandRefusals(ctx)
}

func newCommandRefusals(ctx context.Context) context.Context {
	return context.WithValue(ctx, refusalKey{}, &commandRefusals{denied: make(map[refusalScope]struct{})})
}

// Pass just the refusal set to background jobs. They have their own lifetime.
func carryCommandRefusals(job, turn context.Context) context.Context {
	if r, ok := turn.Value(refusalKey{}).(*commandRefusals); ok {
		return context.WithValue(job, refusalKey{}, r)
	}
	return job
}

// Observe only the duration of this permission check. A policy denial,
// invalid path, failed tool or expired delegation is not a user refusal.
func commandApproval(ctx context.Context, permit toolPermit, c provider.ToolCall) (context.Context, bool) {
	switch c.Name {
	case "exec_command", "bash", "host_command":
	default:
		return ctx, false
	}
	r, _ := ctx.Value(refusalKey{}).(*commandRefusals)
	if r == nil {
		return ctx, false
	}
	var args struct{ Command string }
	raw := json.RawMessage(c.Arguments)
	if json.Unmarshal(raw, &args) != nil {
		return ctx, false
	}
	cmd := strings.TrimSpace(strings.ReplaceAll(args.Command, "\r\n", "\n"))
	if cmd == "" {
		return ctx, false
	}
	for {
		access, ok := permit.gate.(delegatedAccess)
		if !ok {
			break
		}
		permit = access.permit
	}
	gate, _ := permit.gate.(*permission.Gate)
	dir := gate.CommandDirectory(c.Name, raw)
	key := refusalScope{permit.epoch, permit.revision, sha256.Sum256([]byte(dir + "\x00" + cmd))}
	r.mu.Lock()
	_, blocked := r.denied[key]
	r.mu.Unlock()
	if blocked {
		return ctx, true
	}
	return permission.WithUserRefusalObserver(ctx, func() {
		r.mu.Lock()
		defer r.mu.Unlock()
		r.denied[key] = struct{}{}
	}), false
}

// Formatting and the exec_command caption do not change the action.
// Never let float64 rounding turn a corrected cursor into a repeat.
func failedAction(c provider.ToolCall) string {
	if len(c.Arguments) > 16<<10 {
		return c.Arguments
	}
	fields, ok := progressArgs(c.Arguments)
	if !ok {
		return c.Arguments
	}
	if c.Name == "exec_command" {
		delete(fields, "description")
	}
	b, err := json.Marshal(fields)
	if err != nil {
		return c.Arguments
	}
	return string(b)
}

const (
	denialHintAt  = 3
	denialLimit   = 8
	denialHint    = "All recent tool requests were denied before execution. Do not retry or reroute denied actions. Continue only with clearly permitted work, or explain the permission blocker."
	denialRequest = "All recent tool requests were denied before execution. No more tool calls this turn. Report the permission blocker and the smallest clarification or authorization needed. Use only verified results. Do not claim blocked work succeeded."
	denialNotice  = "Stopped after repeated permission denials. The denied operations did not run."
)

// A delegated gate can return false, nil for an expired parent permit.
// Validate the authority chain, not the wording of the refusal.
func (a *Agent) denialCurrent(permit toolPermit, readOnly bool) bool {
	for {
		if !permit.matches(a.toolPermit()) || (!readOnly && a.planMode.Load()) {
			return false
		}
		d, ok := permit.gate.(delegatedAccess)
		if !ok {
			return true
		}
		a, permit = d.parent, d.permit
	}
}

// A failed call with a corrected argument is a new attempt, not a loop.
// Ignore actionable paging, partial successes and actual command polls.
type unchangedFailures struct {
	deniedBy           *toolPermit
	denied             int
	last               progressDigest
	count              int
	unavailable        bool
	unavailableBatches [5][]progressDigest
	revisited          bool
}

// This fingerprint is only for stalled requests. Never use it to resolve
// a path, cache file contents or carry approval from one operation to another.
func unavailableRead(c provider.ToolCall, out toolOutcome) (string, bool) {
	if c.Name != "read_file" || (!out.pathMissing && !(out.blocked && out.errMsg == "blocked by permission policy")) || len(c.Arguments) > 16<<10 {
		return "", false
	}
	var args struct{ Path string }
	if json.Unmarshal([]byte(c.Arguments), &args) != nil || strings.TrimSpace(args.Path) == "" {
		return "", false
	}
	return filepath.Clean(strings.TrimSpace(args.Path)), true
}

func (u *unchangedFailures) observe(calls []provider.ToolCall, out []toolOutcome) {
	if len(calls) == 0 || len(calls) != len(out) {
		*u = unchangedFailures{}
		return
	}
	h := sha256.New()
	unavailable := true
	var targets []progressDigest
	// Count one completed provider round, never individual parallel refusals.
	deniedBy := out[0].deniedBy
	for i, c := range calls {
		rejected := !out[i].blocked && strings.HasPrefix(out[i].errMsg, rejectedArgs)
		poll := c.Name == "job_output" || c.Name == "write_stdin" || c.Name == "wait"
		if out[i].errMsg == "" || out[i].drained || (poll && !rejected && out[i].deniedBy == nil) {
			*u = unchangedFailures{}
			return
		}
		if out[i].deniedBy == nil || (deniedBy != nil && !deniedBy.matches(*out[i].deniedBy)) {
			deniedBy = nil
		}
		// A preflight rejection has no execution target. Changing values
		// without addressing the same structural error is not progress.
		action, reason := "", out[i].errMsg
		if !rejected {
			action = failedAction(c)
		}
		if path, ok := unavailableRead(c, out[i]); ok {
			action = path
			if out[i].pathMissing {
				reason = "read:missing"
			}
			if len(calls) <= 32 {
				targets = append(targets, sha256.Sum256([]byte(reason+"\x00"+path)))
			}
		} else {
			unavailable = false
		}
		for _, s := range []string{c.Name, action, reason} {
			part := sha256.Sum256([]byte(s))
			h.Write(part[:])
		}
	}
	if deniedBy == nil {
		u.denied = 0
	} else {
		if u.deniedBy != nil && !u.deniedBy.matches(*deniedBy) {
			*u = unchangedFailures{}
		}
		u.denied++
	}
	u.deniedBy = deniedBy
	var key progressDigest
	h.Sum(key[:0])
	if u.last != key || u.unavailable != unavailable {
		u.last, u.count, u.unavailable = key, 0, unavailable
	}
	u.count++
	u.revisited = false
	if !unavailable {
		u.unavailableBatches = [5][]progressDigest{}
		return
	}
	// Grouping guessed variants into one call batch is not progress.
	// Count a target at most once per batch, and only while every read
	// is unavailable. Bound the history even for oversized parallel calls.
	if len(targets) == 0 {
		targets = []progressDigest{key}
	}
	for _, target := range targets {
		seen := 0
		for _, batch := range u.unavailableBatches {
			if slices.Contains(batch, target) {
				seen++
			}
		}
		if seen >= 2 {
			u.revisited = true
			break
		}
	}
	copy(u.unavailableBatches[1:], u.unavailableBatches[:])
	u.unavailableBatches[0] = targets
}

func (a *Agent) shouldWrapUp(p *callProgress, failures unchangedFailures) bool {
	if !p.stalled() && failures.count < 8 && !failures.revisited && failures.denied < denialLimit {
		return false
	}
	if a.evidence != nil && a.evidence.PendingCommand("") {
		return false
	}
	return a.jobs == nil || len(a.jobs.Running()) == 0
}

const stalledRequest = "No new evidence after repeated identical checks. No more tool calls this turn. Answer now from verified results only. If incomplete, state the blocker and the smallest decision needed to continue. Do not claim the task succeeded."
const stalledNotice = "Stopped repeated checks with unchanged results. Progress is preserved."

package agent

import (
	"context"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"reflect"

	"github.com/nanbo0ne/O.R.C.A-for-Windows/internal/evidence"
	"github.com/nanbo0ne/O.R.C.A-for-Windows/internal/jobs"
	"github.com/nanbo0ne/O.R.C.A-for-Windows/internal/provider"
)

type backgroundKey struct{}

// WithBackgroundTurns enables yielding only in the owning desktop executor.
// A nested agent, planner, synchronous transport or bare tool cannot opt in
// by emitting a particular string or inventing a job id.
func WithBackgroundTurns(ctx context.Context, owner *Agent) context.Context {
	return context.WithValue(ctx, backgroundKey{}, owner)
}

func (a *Agent) backgroundEnabled(ctx context.Context) bool {
	return a.jobs != nil && ctx.Value(backgroundKey{}) == a
}

func isBackgroundTool(call provider.ToolCall) bool {
	switch call.Name {
	case "exec_command", "bash", "task":
		return isBackgroundTaskCall(call.Arguments)
	}
	return false
}

func waitAll(call provider.ToolCall) bool {
	if call.Name != "wait" {
		return false
	}
	var args struct {
		IDs []string `json:"job_ids"`
	}
	return (call.Arguments == "" || json.Unmarshal([]byte(call.Arguments), &args) == nil) && len(args.IDs) == 0
}

type backgroundLaunch struct {
	job     *jobs.Job
	permit  toolPermit
	key     string
	index   int
	entryID string
	callID  string
}

func (b *backgroundLaunch) started() string {
	data, _ := json.Marshal(jobs.Receipt{ID: b.job.ID, Status: "started"})
	return string(data)
}

// BackgroundWait is an in-memory capability, never reconstructed from a
// transcript. Returning it unwinds the goal/plan loop and provider task lease.
// The controller can resume a batch once, even if it completed before yield.
type BackgroundWait struct {
	owner            *Agent
	session          *Session
	launches         []backgroundLaunch
	nextStep, length int
	revision         uint64
	turn             controllerTurn
	refusals         *commandRefusals
	timeouts         unchangedFailures
	blocked          bool
}

func (*BackgroundWait) Error() string { return "waiting for background jobs" }

// Only a whole batch of detached commands can extend a timeout streak.
// Retain the ordered action digest, never arguments, output, or a denial.
// ResumeBackground counts the batch only after all its receipts commit.
func (w *BackgroundWait) trackTimeouts(calls []provider.ToolCall, prior unchangedFailures) {
	if len(calls) != len(w.launches) {
		return
	}
	h := sha256.New()
	for _, c := range calls {
		if c.Name != "exec_command" && c.Name != "bash" {
			return
		}
		action := sha256.Sum256([]byte(failedAction(c)))
		h.Write([]byte(c.Name))
		h.Write(action[:])
	}
	h.Sum(w.timeouts.last[:0])
	if w.timeouts.last == prior.last {
		w.timeouts.count = prior.count
	}
}

func (a *Agent) backgroundWait(ctx context.Context, calls []provider.ToolCall, outcomes []toolOutcome, step int) *BackgroundWait {
	if !a.backgroundEnabled(ctx) {
		return nil
	}
	var launches []backgroundLaunch
	blocked := false
	for i, o := range outcomes {
		blocked = blocked || o.blocked
		if o.background == nil {
			continue
		}
		b := *o.background
		b.index = i
		launches = append(launches, b)
	}
	if len(launches) == 0 {
		return nil
	}
	s := a.session
	s.mu.RLock()
	length := len(s.Messages)
	revision := s.historyRevision
	for i := range launches {
		if length < len(calls) || s.display == nil || len(s.display.ContextIDs) != length {
			blocked = true
			break
		}
		b := &launches[i]
		call := calls[b.index]
		b.index += length - len(calls)
		m := s.Messages[b.index]
		if m.Role != provider.RoleTool || m.ToolCallID != call.ID || m.Name != call.Name || m.Content != b.started() {
			blocked = true
		}
		b.entryID = s.display.ContextIDs[b.index]
		b.callID = call.ID
	}
	s.mu.RUnlock()
	turn, _ := controllerTurnFor(ctx, a)
	refusals, _ := ctx.Value(refusalKey{}).(*commandRefusals)
	return &BackgroundWait{owner: a, session: s, launches: launches, nextStep: step, length: length, revision: revision, turn: turn, refusals: refusals, blocked: blocked}
}

func (w *BackgroundWait) Contains(id string) bool {
	for _, b := range w.launches {
		if b.job.ID == id {
			return true
		}
	}
	return false
}

func (w *BackgroundWait) Cancel() {
	for _, b := range w.launches {
		b.job.Cancel()
	}
}

// State checks only terminal events and scope lifetimes. It does not wait,
// lock a controller, read output, or consume the completion.
func (w *BackgroundWait) State() (ready, valid bool) {
	ready = true
	if w.blocked {
		return false, false
	}
	for _, b := range w.launches {
		r, done := b.job.Receipt()
		if !b.job.Current() || r.Status == jobs.Killed {
			return false, false
		}
		ready = ready && done
	}
	return ready, true
}

var ErrStaleBackground = errors.New("background continuation is no longer current")

type backgroundReceipt struct {
	jobs.Receipt
	Read    *backgroundRead `json:"read_tool_result,omitempty"`
	Partial bool            `json:"preview_partial,omitempty"`
}

type backgroundRead struct {
	Ref string `json:"ref"`
}

// Authorized deliberately runs outside controller locks: reading the current
// tool permit can wait for a policy change to finish draining processes.
func (w *BackgroundWait) Authorized(a *Agent) bool {
	if w == nil || w.owner != a || a.Session() != w.session {
		return false
	}
	s := w.session
	s.mu.RLock()
	current := s.historyRevision == w.revision && len(s.Messages) == w.length
	s.mu.RUnlock()
	if !current {
		return false
	}
	permit := a.toolPermit()
	for _, b := range w.launches {
		if !b.job.Current() || !b.permit.matches(permit) {
			return false
		}
	}
	return true
}

// ResumeBackground continues the same executor, not a new planner or user
// prompt. Never carry a released provider lease, approved-plan bypass, image
// approval, or cancellation context across this boundary.
func (a *Agent) ResumeBackground(ctx context.Context, w *BackgroundWait) error {
	if !w.Authorized(a) || !a.backgroundEnabled(ctx) {
		return ErrStaleBackground
	}
	if ready, valid := w.State(); !ready || !valid {
		return ErrStaleBackground
	}
	receipts, err := w.deliver(ctx)
	if err != nil {
		return err
	}
	next := *w
	allTimedOut := next.timeouts.last != (progressDigest{})
	for i, b := range w.launches {
		r := receipts[i]
		allTimedOut = allTimedOut && r.Status == jobs.TimedOut
		// A detached launch is not proof of a foreground command check. Only
		// retain the duplicate-write guard and conservative mutation evidence.
		if r.Status == jobs.Done && b.key != "" {
			a.recordRepeatKey(b.key)
		}
		a.evidence.Record(evidence.Receipt{ToolName: b.job.Kind, Success: r.Status == jobs.Done, Write: b.key != "" || b.job.Kind == "task"})
	}
	if allTimedOut {
		next.timeouts.count++
	} else {
		next.timeouts = unchangedFailures{}
	}
	if w.turn.owner == a {
		ctx = context.WithValue(ctx, controllerTurnKey{}, w.turn)
	}
	if w.refusals != nil {
		ctx = context.WithValue(ctx, refusalKey{}, w.refusals)
	}
	return a.runLoop(ctx, RichInput{}, false, &next)
}

func (w *BackgroundWait) deliver(ctx context.Context) ([]backgroundReceipt, error) {
	a := w.owner
	receipts := make([]backgroundReceipt, len(w.launches))
	release := a.runtimeTools.store().BeginDelivery()
	defer release()
	for i, b := range w.launches {
		r, done := b.job.Receipt()
		if !done || r.Status == jobs.Killed {
			return nil, ErrStaleBackground
		}
		receipts[i].Receipt = r
		// Use only a bounded, sanitized preview. Keep it behind the existing
		// session-scoped read tool and never inline untrusted command text.
		if b.permit.store != nil {
			if p, ok := a.jobs.Preview(r.ID); ok && p.Output != "" {
				if ref, retained := b.permit.store.Retain(p.Output); retained {
					receipts[i].Read = &backgroundRead{Ref: ref}
					receipts[i].Partial = p.Truncated
				}
			}
		}
	}
	return receipts, w.commit(ctx, receipts)
}

// Replace exactly the original tool results under the session writer lock.
// A repeated delivery, edit, rewind or replacement cannot append a second
// tool reply, and cannot attach an old result to a reused provider call id.
func (w *BackgroundWait) commit(ctx context.Context, receipts []backgroundReceipt) error {
	s := w.session
	s.mu.Lock()
	defer s.mu.Unlock()
	if err := ctx.Err(); err != nil {
		return err
	}
	if s.historyRevision != w.revision || len(s.Messages) != w.length || s.display == nil || len(s.display.ContextIDs) != w.length {
		return ErrStaleBackground
	}
	entries := make(map[string]*DisplayEntry, len(w.launches))
	for i := len(s.display.Entries) - 1; i >= 0 && len(entries) < w.length; i-- {
		e := &s.display.Entries[i]
		entries[e.ID] = e
		if e.ID == w.launches[0].entryID {
			break
		}
	}
	for _, b := range w.launches {
		m, e := s.Messages[b.index], entries[b.entryID]
		if s.display.ContextIDs[b.index] != b.entryID || e == nil || m.Role != provider.RoleTool || m.ToolCallID != b.callID ||
			m.Content != b.started() || !reflect.DeepEqual(m, e.Message) {
			return ErrStaleBackground
		}
	}
	// Delivery changes the receipt, not the upstream history. The resumed loop
	// checks this same revision again after acquiring its provider lease.
	for i, b := range w.launches {
		r := receipts[i]
		data, _ := json.Marshal(r)
		m := &s.Messages[b.index]
		m.Content = string(data)
		if r.Read != nil {
			m.ToolResultRefs = []string{r.Read.Ref}
		}
		e := entries[b.entryID]
		e.Message = *m
		if r.Status != jobs.Done {
			e.ToolStatus, e.ToolError = "error", string(r.Status)
		}
	}
	return nil
}

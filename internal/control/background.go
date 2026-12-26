package control

import (
	"context"
	"errors"
	"time"

	"github.com/nanbo0ne/O.R.C.A-for-Windows/internal/agent"
	"github.com/nanbo0ne/O.R.C.A-for-Windows/internal/event"
	"github.com/nanbo0ne/O.R.C.A-for-Windows/internal/jobs"
)

// A successful TurnDone without an AnswerCommitted is otherwise classified
// as interrupted by the lifecycle sink. Waiting is neither a failure nor a
// final answer. The resumed provider task gets its own metered turn ID.
const TurnOutcomeBackground event.TurnOutcome = "background"

type backgroundTurns struct {
	admit     func() (release func(), allowed bool)
	changed   func()
	pending   *pendingBackground
	admitting *pendingBackground
	// Keep only job IDs, never the superseded turn's authority or output.
	timeoutIDs []string
	steers     []backgroundSteer
}

type backgroundSteer struct {
	text, id string
	ack      <-chan error
}

// Text-only submissions have no caller waiting for a delivery error. Retain
// their receipts until the loop closes; SteerDisplay owns its own receipt.
func (c *Controller) steerTextLocked(text, id string) {
	if c.background.admit == nil {
		c.executor.TrySteerRich(agent.RichInput{Text: text}, text, nil, id)
		return
	}
	c.background.steers = append(c.background.steers, backgroundSteer{text: text, id: id})
	c.flushEarlySteersLocked()
}

func (c *Controller) flushEarlySteersLocked() {
	for i := range c.background.steers {
		s := &c.background.steers[i]
		if s.ack == nil {
			s.ack, _ = c.executor.TrySteerRich(agent.RichInput{Text: s.text}, s.text, nil, s.id)
			if s.ack == nil {
				return
			}
		}
	}
}

func (c *Controller) preserveBackgroundSteers(ctx context.Context, err error) error {
	var wait *agent.BackgroundWait
	if !errors.As(err, &wait) {
		return err
	}
	c.mu.Lock()
	steers := c.background.steers
	c.background.steers = nil
	c.mu.Unlock()
	for _, steer := range steers {
		// The executor closes the queue before returning. Consumed inputs
		// have a nil receipt, not a rejection caused by this specific yield.
		if steer.ack != nil && !errors.Is(<-steer.ack, wait) {
			continue
		}
		id, saveErr := wait.RecordSteer(ctx, c.executor, steer.text)
		if saveErr != nil {
			if ctx.Err() != nil {
				wait.Cancel()
			}
			return saveErr
		}
		c.sink.Emit(event.Event{Kind: event.Steer, Text: steer.text, MessageID: id, ItemID: steer.id})
	}
	return err
}

type pendingBackground struct {
	wait                *agent.BackgroundWait
	turn, path          string
	released, scheduled bool
	inputs              []func(context.Context) error
}

func (b *backgroundTurns) resetSession() {
	b.pending, b.admitting = nil, nil
	b.timeoutIDs, b.steers = nil, nil
}

func (c *Controller) BindBackgroundCommandTimeout(source func() time.Duration) {
	if c.jobs != nil {
		c.jobs.SetCommandTimeoutSource(source)
	}
}

// BindBackgroundTurns is desktop opt-in. The host must pin the original tab,
// controller and current identity, keeping its reservation until Running is
// published. Synchronous/CLI transports retain the legacy wait semantics.
func (c *Controller) BindBackgroundTurns(admit func() (func(), bool), changed func()) {
	if c.jobs == nil || c.executor == nil || admit == nil {
		return
	}
	c.mu.Lock()
	c.background = backgroundTurns{admit: admit, changed: changed}
	c.mu.Unlock()
	c.jobs.SetOnChange(c.onJobChange)
}

func (c *Controller) backgroundChanged() {
	c.mu.Lock()
	fn := c.background.changed
	live := !c.retired
	c.mu.Unlock()
	if live && fn != nil {
		fn()
	}
}

func (c *Controller) releaseBackground(turn string) {
	c.mu.Lock()
	if p := c.background.pending; p != nil && p.turn == turn {
		p.released = true
	}
	c.mu.Unlock()
	c.onJobChange()
}

// Completion and TurnDone can arrive in either order. Both call this same
// edge-triggered latch. There is no timer or sleeping model request.
func (c *Controller) onJobChange() {
	c.mu.Lock()
	p := c.background.pending
	if p != nil && p.released && !p.scheduled && !c.retired {
		ready, valid := p.wait.State()
		switch {
		case !valid || c.running || p.turn != c.activeTurnID || p.path != c.sessionPath:
			c.background.pending = nil
		case ready:
			p.scheduled = true
			go c.resumeAfterAdmission(p, c.background.admit)
		}
	}
	c.mu.Unlock()
	c.backgroundChanged()
}

func (c *Controller) resumeAfterAdmission(p *pendingBackground, admit func() (func(), bool)) {
	if !p.wait.Authorized(c.executor) {
		c.abandonBackground(p)
		return
	}
	release, ok := admit()
	if !ok {
		c.abandonBackground(p)
		return
	}
	func() {
		defer release()
		c.startGuarded(func(ctx context.Context) error {
			return c.resumeBackground(ctx, p)
		}, p)
	}()
	c.backgroundChanged()
}

func (c *Controller) abandonBackground(p *pendingBackground) {
	c.mu.Lock()
	if c.background.pending == p {
		c.background.pending = nil
	}
	c.mu.Unlock()
	c.backgroundChanged()
}

func (c *Controller) supersedeBackgroundLocked() {
	p := c.background.pending
	if p == nil {
		return
	}
	c.background.pending = nil
	c.background.timeoutIDs = p.wait.AppendJobIDs(c.background.timeoutIDs)
}

// Called under the normal permission/admission lock, never from an event sink.
func (c *Controller) claimBackgroundLocked(p *pendingBackground) bool {
	if c.background.pending != p {
		return false
	}
	c.background.pending = nil
	ready, valid := p.wait.State()
	return ready && valid && !c.retired && !c.running && !c.paused &&
		p.turn == c.activeTurnID && p.path == c.sessionPath && !c.cancelRequested
}

func (c *Controller) resumeBackground(ctx context.Context, p *pendingBackground) error {
	release, err := c.acquireTurnLease(ctx)
	if err != nil {
		return err
	}
	defer release()
	if c.refreshOnLease && p.path != "" {
		// An automatic turn must not adopt or overwrite a newer transcript.
		// Check the saved version under the same publication lock as Save.
		s := c.executor.Session()
		if !s.WasSavedAt(p.path) || s.WithCurrentFile(p.path, func(string) error { return nil }) != nil {
			return agent.ErrStaleBackground
		}
	}
	if ctx.Err() != nil {
		return ctx.Err()
	}
	c.mu.Lock()
	if c.background.admitting != p || c.retired || c.cancelRequested || c.sessionPath != p.path {
		c.mu.Unlock()
		return agent.ErrStaleBackground
	}
	c.background.admitting = nil
	c.mu.Unlock()
	if len(p.inputs) != 0 {
		return c.runAdmittedInputs(ctx, p)
	}
	ctx = agent.WithParentSession(ctx, c.parentSessionID())
	ctx = c.withTaskImages(ctx, true)
	// Do not run PromptSubmit, auto-plan, seed a new checkpoint, or append
	// user input. Snapshot even if the provider rejects after receipt commit.
	defer func() {
		if err := c.SnapshotActivity(); err != nil {
			c.notice("Could not save the background continuation.")
		}
	}()
	if err := c.executor.ResumeBackground(ctx, p.wait); err != nil {
		return c.preserveBackgroundSteers(ctx, err)
	}
	return c.continueGoal(ctx)
}

// The lease is already held. Each manual request supersedes any preceding
// wait, but only the last request can leave a new continuation armed.
func (c *Controller) runAdmittedInputs(ctx context.Context, p *pendingBackground) error {
	wait := p.wait
	var err error
	for _, submit := range p.inputs {
		if err := ctx.Err(); err != nil {
			return err
		}
		if wait != nil {
			c.mu.Lock()
			c.background.timeoutIDs = wait.AppendJobIDs(c.background.timeoutIDs)
			c.mu.Unlock()
			wait = nil
		}
		err = submit(ctx)
		if err != nil && !errors.As(err, &wait) {
			return err
		}
	}
	return err
}

func (c *Controller) BackgroundJobs() []jobs.Detail {
	if c.jobs == nil {
		return []jobs.Detail{}
	}
	items := c.jobs.Details()
	c.mu.Lock()
	defer c.mu.Unlock()
	if p := c.background.pending; p != nil && !c.retired {
		for i := range items {
			items[i].AutoResume = p.wait.Contains(items[i].ID)
		}
	}
	return items
}

var ErrJobUnavailable = errors.New("background job is unavailable or already finished")

func (c *Controller) BackgroundOutput(id string) (jobs.Preview, error) {
	if c.jobs != nil && !c.Retired() {
		if out, ok := c.jobs.Preview(id); ok {
			return out, nil
		}
	}
	return jobs.Preview{}, ErrJobUnavailable
}

// A single model batch is indivisible. Stopping any member revokes its
// continuation, not the other processes. CancelTurn stops the whole batch.
func (c *Controller) StopBackgroundJob(id string) error {
	c.mu.Lock()
	if c.retired || c.jobs == nil || !c.jobs.Kill(id) {
		c.mu.Unlock()
		return ErrJobUnavailable
	}
	if p := c.background.pending; p != nil && p.wait.Contains(id) {
		c.background.pending = nil
	}
	c.mu.Unlock()
	c.backgroundChanged()
	return nil
}

func (c *Controller) DisableBackgroundResume(id string) error {
	c.mu.Lock()
	p := c.background.pending
	if c.retired || p == nil || !p.wait.Contains(id) {
		c.mu.Unlock()
		return ErrJobUnavailable
	}
	c.background.pending = nil
	c.mu.Unlock()
	c.backgroundChanged()
	return nil
}

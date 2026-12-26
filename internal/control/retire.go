package control

import (
	"context"
	"errors"
	"time"

	"github.com/nanbo0ne/O.R.C.A-for-Windows/internal/agent"
)

var ErrControllerRetired = errors.New("controller identity retired; start a new conversation")

// SnapshotForClose accepts a stale snapshot only if publication left a complete
// recovery copy. Other snapshot callers must still see ErrSessionConflict.
func (c *Controller) SnapshotForClose() (string, error) {
	err := c.Snapshot()
	if path := agent.SessionConflictRecoveryPath(err); path != "" {
		return path, nil
	}
	return "", err
}

// TryRetireIdleForClose reserves the same admission gate as lockTurnStart.
// A failed write must not permanently retire an otherwise usable idle tab.
// Busy controllers still need Retire, WaitIdle and a final snapshot in order.
func (c *Controller) TryRetireIdleForClose() (saved bool, recovery string, err error) {
	if !c.permissionMu.TryLock() {
		return false, "", errors.New("permission update in progress")
	}
	defer c.permissionMu.Unlock()
	if c.Retired() || c.Running() || c.HasActiveExecutions() {
		return false, "", nil
	}
	recovery, err = c.SnapshotForClose()
	if err != nil {
		return false, "", err
	}
	c.Retire()
	return true, recovery, nil
}

// HasActiveExecutions also counts cancelled workers that are still unwinding.
func (c *Controller) HasActiveExecutions() bool {
	return c.jobs != nil && c.jobs.HasActiveExecutions()
}

// Retire permanently closes foreground admission before requesting cancellation.
// It does not claim that an executing tool has stopped; callers must WaitIdle.
func (c *Controller) Retire() {
	c.mu.Lock()
	c.retired = true
	c.mu.Unlock()
	if c.jobs != nil {
		c.jobs.Stop()
	}
	c.Cancel()
}

func (c *Controller) Retired() bool {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.retired
}

// WaitIdle observes actual Runner/Agent completion, including non-cooperative
// synchronous tools. A deadline leaves the controller retired and still running.
func (c *Controller) WaitIdle(ctx context.Context) error {
	ticker := time.NewTicker(10 * time.Millisecond)
	defer ticker.Stop()
	for c.Running() {
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-ticker.C:
		}
	}
	if c.Retired() && c.jobs != nil {
		return c.jobs.WaitStopped(ctx)
	}
	return nil
}

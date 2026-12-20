package control

import (
	"errors"
	"sync"

	"github.com/nanbo0ne/O.R.C.A-for-Windows/internal/permission"
)

// A desktop update reserves each idle controller before saving anything.
// Serialize only the transition into running, never the duration of a turn.
func (c *Controller) lockTurnStart() {
	c.permissionMu.Lock()
	c.mu.Lock()
	c.permissionMu.Unlock()
}

// BeginPermissionUpdate returns a finish function. Pass nil to abort without
// changing live state, or a policy to publish before reopening turn admission.
func (c *Controller) BeginPermissionUpdate() (func(*permission.Policy), error) {
	if !c.permissionMu.TryLock() {
		return nil, errors.New("permission update in progress")
	}
	c.mu.Lock()
	busy := c.running || len(c.approvals) != 0
	retired := c.retired
	c.mu.Unlock()
	if retired || busy || len(c.Jobs()) != 0 {
		c.permissionMu.Unlock()
		if retired {
			return nil, ErrControllerRetired
		}
		return nil, errors.New("finish the current turn and background jobs before changing permissions")
	}

	var once sync.Once
	return func(next *permission.Policy) {
		once.Do(func() {
			defer c.permissionMu.Unlock()
			if next == nil || !c.policy.ReplaceRules(*next) {
				return
			}
			c.mu.Lock()
			interactive := c.interactiveGateEnabled
			c.mu.Unlock()
			if interactive {
				// SetGate expires result handles and resets command/REPL processes.
				c.refreshInteractiveGate(true)
			} else {
				c.resetPlanner(true)
				if c.executor != nil {
					c.executor.ResetToolState()
				}
			}
			if c.jobs != nil {
				c.jobs.Reset()
			}
		})
	}, nil
}

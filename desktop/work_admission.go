package main

import (
	"errors"
	"strings"
	"sync"

	"github.com/nanbo0ne/O.R.C.A-for-Windows/internal/control"
	"github.com/wailsapp/wails/v2/pkg/runtime"
)

var errUpdateWorkAdmission = errors.New("正在准备安装更新，请等待应用重新启动")

// All entrypoints share identity admission, including deferred runtime sends.
// Acquire before submitMu: web logout holds its gate while draining that mutex.
func (a *App) beginIdentityAdmission(tabID string) (func(), error) {
	releaseWeb, err := a.beginWebBetaAdmission(tabID)
	if err != nil {
		return nil, err
	}
	releaseAccount, err := a.beginOrcaAccountAdmission(tabID)
	if err != nil {
		releaseWeb()
		return nil, err
	}
	return func() { releaseAccount(); releaseWeb() }, nil
}

// The read lock covers admission, not the lifetime of a provider call. The
// reservation stays visible until work finishes or publishes Controller.Running.
// No caller carries an RLock into another App method (RWMutex is not recursive).
func (a *App) beginAppWork() (func(), error) {
	if a.updateApplying.Load() {
		return nil, errUpdateWorkAdmission
	}
	a.workAdmission.RLock()
	if a.updateApplying.Load() {
		a.workAdmission.RUnlock()
		return nil, errUpdateWorkAdmission
	}
	a.admittedWork.Add(1)
	a.workAdmission.RUnlock()
	var once sync.Once
	return func() { once.Do(func() { a.admittedWork.Add(-1) }) }, nil
}

// Acquire before verification/snapshots and hold through installer handoff and
// quit. Reject active work rather than cancelling it or waiting for it to end.
func (a *App) acquireUpdateWorkBarrier() (func(bool), error) {
	a.workAdmission.Lock()
	if a.updateApplying.Load() {
		a.workAdmission.Unlock()
		return nil, errUpdateWorkAdmission
	}
	if err := a.updateIdleCheck(); err != nil {
		a.workAdmission.Unlock()
		return nil, err
	}
	a.updateApplying.Store(true)
	return func(success bool) {
		if !success {
			a.updateApplying.Store(false)
		}
		a.workAdmission.Unlock()
	}, nil
}

func (a *App) checkModelAdmission(tab *WorkspaceTab, input string) error {
	switch strings.TrimSpace(input) {
	case "/new", "/clear":
		return nil
	}
	a.mu.RLock()
	defer a.mu.RUnlock()
	if tab.Ctrl != nil && tab.Ctrl.ModelUnavailable() {
		return errDesktopModelNotConnected
	}
	return nil
}

// Resolve an implicit /new target before identity admission can block.
func (a *App) pinNewSessionTab(tabID, input string) string {
	if strings.TrimSpace(tabID) == "" && strings.TrimSpace(input) == "/new" {
		a.mu.RLock()
		defer a.mu.RUnlock()
		return a.activeTabID
	}
	return tabID
}

// The controller starts these management commands in untracked goroutines.
// Transfer a reservation before spawning them so installation cannot overtake
// an accepted compaction or session rewrite. Ordinary turns publish Running.
func (a *App) submitAdmittedController(tabID string, ctrl *control.Controller, display, input string) {
	trimmed := strings.TrimSpace(input)
	if trimmed == "/new" {
		a.submitSlashNewSession(tabID, ctrl)
		return
	}
	if trimmed != "/clear" && trimmed != "/compact" && !strings.HasPrefix(trimmed, "/compact ") {
		ctrl.SubmitDisplay(display, input)
		return
	}
	// Caller already owns a reservation, so a writer cannot install in between.
	a.admittedWork.Add(1)
	go func() {
		defer a.admittedWork.Add(-1)
		var err error
		switch {
		case trimmed == "/clear":
			err = ctrl.ClearSession()
		default:
			err = ctrl.Compact(a.bootContext(), strings.TrimSpace(strings.TrimPrefix(trimmed, "/compact")))
			if err == nil {
				err = ctrl.Snapshot()
			}
		}
		if err != nil {
			a.notice(err.Error())
		}
	}()
}

type sessionRotation struct {
	OldTabID string `json:"oldTabId"`
	NewTabID string `json:"newTabId"`
	Active   bool   `json:"active"`
}

// Running alone misses a turn that started and finished before this worker
// acquired runtimeMu. Pin both the runtime and transcript at admission.
type slashNewSession struct {
	ctrl                    *control.Controller
	generation, epoch       uint64
	scope, topicID, root    string
	sessionID, path, turnID string
}

func (r *slashNewSession) validateLocked(tab *WorkspaceTab, ctrl *control.Controller) error {
	if ctrl != r.ctrl || ctrl.Retired() || tab.runtimeGeneration != r.generation ||
		tab.pendingSubmitEpoch != r.epoch || tab.TopicID != r.topicID || tab.Scope != r.scope || tab.WorkspaceRoot != r.root ||
		ctrl.SessionIdentity() != r.sessionID || ctrl.SessionPath() != r.path ||
		ctrl.TurnStatus().TurnID != r.turnID {
		return errors.New("conversation changed before /new could run; try again")
	}
	if ctrl.HasActiveExecutions() {
		return errors.New("finish or stop background jobs before starting a new session")
	}
	return nil
}

func (a *App) submitSlashNewSession(tabID string, ctrl *control.Controller) {
	a.mu.RLock()
	tab := a.tabByIDLocked(tabID)
	if tab == nil || tab.Ctrl != ctrl || ctrl == nil {
		a.mu.RUnlock()
		return
	}
	status := ctrl.TurnStatus()
	if status.Running {
		a.mu.RUnlock()
		a.noticeForTab(tab.ID, "finish or cancel the current turn before starting a new session")
		return
	}
	request := slashNewSession{
		ctrl: ctrl, generation: tab.runtimeGeneration, epoch: tab.pendingSubmitEpoch,
		scope: tab.Scope, topicID: tab.TopicID, root: tab.WorkspaceRoot,
		sessionID: ctrl.SessionIdentity(), path: ctrl.SessionPath(),
		turnID: status.TurnID,
	}
	err := a.checkNewSessionLocked(tab, ctrl, &request)
	a.mu.RUnlock()
	if err != nil {
		a.noticeForTab(tab.ID, err.Error())
		return
	}
	a.admittedWork.Add(1)
	go func() {
		defer a.admittedWork.Add(-1)
		next, err := a.newSessionForTab(tab, &request)
		if err != nil {
			a.noticeForTab(tab.ID, err.Error())
			return
		}
		a.mu.RLock()
		current := a.tabs[next.ID] == next
		change := sessionRotation{OldTabID: tab.ID, NewTabID: next.ID, Active: a.activeTabLocked() == next}
		a.mu.RUnlock()
		if !current {
			return
		}
		if a.sessionRotatedHook != nil {
			a.sessionRotatedHook(change)
		} else if a.ctx != nil {
			runtime.EventsEmit(a.ctx, "session:rotated", change)
		}
	}()
}

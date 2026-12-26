package main

import (
	"context"
	"errors"
	"strings"
	"time"

	"github.com/nanbo0ne/O.R.C.A-for-Windows/internal/config"
	"github.com/nanbo0ne/O.R.C.A-for-Windows/internal/control"
	"github.com/wailsapp/wails/v2/pkg/runtime"
)

const (
	studioJobsEvent      = "studio:jobs-changed"
	defaultStudioTimeout = 2 * 60 * 60
	maxStudioTimeout     = 24 * 60 * 60
)

// A workspace or tool call must not raise the user's background deadline.
// Read only the desktop profile and snapshot the preference at admission.
func (a *App) StudioBackgroundTimeout() int {
	if n := a.backgroundCommandTimeoutSeconds.Load(); n > 0 {
		return int(n)
	}
	a.configWriteMu.Lock()
	defer a.configWriteMu.Unlock()
	n := defaultStudioTimeout
	if path := config.UserConfigPath(); path != "" && !qaEnabled() {
		if v := config.LoadForEdit(path).Desktop.BackgroundCommandTimeoutSeconds; v > 0 && v <= maxStudioTimeout {
			n = v
		}
	}
	a.backgroundCommandTimeoutSeconds.Store(int64(n))
	return n
}

func (a *App) SetStudioBackgroundTimeout(seconds int) error {
	if seconds < 1 || seconds > maxStudioTimeout || qaEnabled() {
		return errors.New("invalid background timeout")
	}
	a.configWriteMu.Lock()
	defer a.configWriteMu.Unlock()
	cfg, path, err := a.loadDesktopUserConfigForEdit()
	if err != nil {
		return err
	}
	cfg.Desktop.BackgroundCommandTimeoutSeconds = seconds
	if err := cfg.SaveTo(path); err != nil {
		return err
	}
	a.backgroundCommandTimeoutSeconds.Store(int64(seconds))
	return nil
}

type StudioJobView struct {
	ID         string `json:"id"`
	Kind       string `json:"kind"`
	Label      string `json:"label"`
	Status     string `json:"status"`
	StartedAt  int64  `json:"startedAt"`
	FinishedAt int64  `json:"finishedAt"`
	ExitCode   *int   `json:"exitCode,omitempty"`
	AutoResume bool   `json:"autoResume"`
	Truncated  bool   `json:"truncated"`
}

type StudioJobPreview struct {
	Status    string `json:"status"`
	Output    string `json:"output"`
	Truncated bool   `json:"truncated"`
}

// Bind at prepareTabController, not on activation. Never resolve a completion
// against activeTabID, rebuild an outdated tool library, or replay Submit.
func (a *App) bindStudioJobs(tab *WorkspaceTab, ctrl *control.Controller) {
	if tab == nil || ctrl == nil {
		return
	}
	id := tab.ID
	ctrl.BindBackgroundCommandTimeout(func() time.Duration {
		return time.Duration(a.StudioBackgroundTimeout()) * time.Second
	})
	ctrl.BindBackgroundTurns(func() (func(), bool) {
		return a.admitStudioResume(id, tab, ctrl)
	}, func() {
		a.mu.RLock()
		current := a.tabs[id] == tab && tab.Ctrl == ctrl && !tab.closing
		var wire context.Context
		if tab.sink != nil {
			wire = tab.sink.ctx
		}
		a.mu.RUnlock()
		if current && wire != nil && wire.Err() == nil && !a.windowStateClosing.Load() {
			runtime.EventsEmit(wire, studioJobsEvent, map[string]string{"tabId": id})
		}
	})
}

func (a *App) studioResumeCurrent(id string, tab *WorkspaceTab, ctrl *control.Controller) bool {
	a.mu.RLock()
	defer a.mu.RUnlock()
	return a.tabs[id] == tab && tab.Ctrl == ctrl && tab.Ready && !tab.ReadOnly && !tab.modelUnavailable &&
		!tab.closing && !tab.runtimeReconfiguring && tab.pendingSubmitCount == 0 &&
		tab.toolLibraryRevision == a.toolLibraryRevision && !ctrl.Retired() &&
		!a.forceQuit.Load() && !a.windowStateClosing.Load() && (a.ctx == nil || a.ctx.Err() == nil)
}

func (a *App) admitStudioResume(id string, tab *WorkspaceTab, ctrl *control.Controller) (func(), bool) {
	if !a.studioResumeCurrent(id, tab, ctrl) {
		return nil, false
	}
	done, err := a.beginAppWork()
	if err != nil {
		return nil, false
	}
	identity, err := a.beginIdentityAdmission(id)
	if err != nil {
		done()
		return nil, false
	}
	// Same order as SubmitToTab, including the recheck after waiting for
	// submissions. Release before any provider/task work can block shutdown.
	tab.submitMu.Lock()
	release := func() { tab.submitMu.Unlock(); identity(); done() }
	if !a.studioResumeCurrent(id, tab, ctrl) {
		release()
		return nil, false
	}
	return release, true
}

var errStudioJobTab = errors.New("background job conversation unavailable")

// A stale UI handle may not silently fall back to the active conversation.
func (a *App) studioJobController(tabID string) *control.Controller {
	if strings.TrimSpace(tabID) == "" {
		return nil
	}
	a.mu.RLock()
	defer a.mu.RUnlock()
	tab := a.tabs[tabID]
	if tab == nil || tab.ReadOnly || tab.closing || tab.runtimeReconfiguring || tab.Ctrl == nil || tab.Ctrl.Retired() {
		return nil
	}
	return tab.Ctrl
}

func (a *App) StudioJobsForTab(tabID string) []StudioJobView {
	out := []StudioJobView{}
	ctrl := a.studioJobController(tabID)
	if ctrl == nil {
		return out
	}
	for _, j := range ctrl.BackgroundJobs() {
		out = append(out, StudioJobView{ID: j.ID, Kind: j.Kind, Label: j.Label, Status: j.Status, StartedAt: j.StartedAt,
			FinishedAt: j.FinishedAt, ExitCode: j.ExitCode, AutoResume: j.AutoResume, Truncated: j.Truncated})
	}
	if ctrl != a.studioJobController(tabID) {
		return []StudioJobView{}
	}
	return out
}

func (a *App) StudioJobOutput(tabID, jobID string) (StudioJobPreview, error) {
	ctrl := a.studioJobController(tabID)
	if ctrl == nil {
		return StudioJobPreview{}, errStudioJobTab
	}
	out, err := ctrl.BackgroundOutput(jobID)
	if ctrl != a.studioJobController(tabID) {
		return StudioJobPreview{}, errStudioJobTab
	}
	return StudioJobPreview{Status: string(out.Status), Output: out.Output, Truncated: out.Truncated}, err
}

func (a *App) StopStudioJob(tabID, jobID string) error {
	ctrl := a.studioJobController(tabID)
	if ctrl == nil {
		return errStudioJobTab
	}
	return ctrl.StopBackgroundJob(jobID)
}

func (a *App) DisableStudioJobResume(tabID, jobID string) error {
	ctrl := a.studioJobController(tabID)
	if ctrl == nil {
		return errStudioJobTab
	}
	return ctrl.DisableBackgroundResume(jobID)
}

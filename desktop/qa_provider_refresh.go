package main

import (
	"errors"
	"fmt"

	"github.com/nanbo0ne/O.R.C.A-for-Windows/internal/config"
	"github.com/nanbo0ne/O.R.C.A-for-Windows/internal/control"
)

var errQAProviderBusy = errors.New("portable QA: finish or cancel running and queued work before editing providers")

func (a *App) qaEditProviderConfig(mutate func(*config.Config) error) error {
	a.configWriteMu.Lock()
	defer a.configWriteMu.Unlock()
	cfg, path, err := a.loadDesktopUserConfigForEdit()
	if err != nil {
		return err
	}
	if err := mutate(cfg); err != nil {
		return err
	}
	return a.qaCommitProviderChange(func() error { return cfg.SaveTo(path) })
}

func (a *App) qaEditProviderKey(write func() error) error {
	a.configWriteMu.Lock()
	defer a.configWriteMu.Unlock()
	return a.qaCommitProviderChange(write)
}

func (a *App) qaProviderTabIdleLocked(tab *WorkspaceTab) bool {
	return a.tabs[tab.ID] == tab && !tab.closing && !tab.runtimeReconfiguring &&
		tab.pendingSubmitCount == 0 && len(tab.pendingRuntimeSubmits) == 0
}

// Caller holds configWriteMu. Every controller captures the local catalog for
// secondary models too, and providers may share a credential slot. Reserve
// every tab before writing, including builds that could publish an old catalog.
func (a *App) qaCommitProviderChange(write func() error) error {
	done, err := a.beginAppWork()
	if err != nil {
		return err
	}
	defer done()

	a.mu.RLock()
	tabs := make(map[*WorkspaceTab]*control.Controller, len(a.tabs))
	for _, tab := range a.tabs {
		tabs[tab] = nil
	}
	a.mu.RUnlock()
	for tab := range tabs {
		if !tab.runtimeMu.TryLock() {
			return errQAProviderBusy
		}
		defer tab.runtimeMu.Unlock()
		if !tab.submitMu.TryLock() {
			return errQAProviderBusy
		}
		defer tab.submitMu.Unlock()
		a.mu.RLock()
		idle, ctrl := a.qaProviderTabIdleLocked(tab), tab.Ctrl
		a.mu.RUnlock()
		if !idle {
			return errQAProviderBusy
		}
		if ctrl != nil {
			// This also gates direct turn starts on previously acquired
			// controller pointers. Release without changing permissions.
			release, err := ctrl.BeginPermissionUpdate()
			if err != nil {
				return errQAProviderBusy
			}
			defer release(nil)
			tabs[tab] = ctrl
		}
	}

	for _, ctrl := range tabs {
		if ctrl == nil {
			continue
		}
		if ctrl.SessionPath() == "" && ctrl.HasConversationContent() {
			return errors.New("portable QA: cannot replace a controller with an unpinned conversation")
		}
		if err := ctrl.Snapshot(); err != nil {
			return fmt.Errorf("portable QA: cannot preserve conversation before provider change: %w", err)
		}
	}

	// Keep newly opened tabs on one side of the write. Do not close old
	// controllers or boot the replacement while holding the application lock.
	a.mu.Lock()
	if len(tabs) != len(a.tabs) {
		a.mu.Unlock()
		return errQAProviderBusy
	}
	for tab, ctrl := range tabs {
		if !a.qaProviderTabIdleLocked(tab) || tab.Ctrl != ctrl {
			a.mu.Unlock()
			return errQAProviderBusy
		}
	}
	active := a.activeTabLocked()
	if a.ctx != nil && active == nil {
		a.mu.Unlock()
		return errors.New("no active tab")
	}
	if err := write(); err != nil {
		a.mu.Unlock()
		return err
	}
	for tab, ctrl := range tabs {
		if ctrl != nil {
			a.qaDetachControllerLocked(tab)
		}
	}
	var generation uint64
	if a.ctx != nil {
		generation = active.beginRuntimeChangeLocked()
	}
	a.mu.Unlock()
	for _, ctrl := range tabs {
		if ctrl != nil {
			ctrl.Retire()
			ctrl.Close()
		}
	}
	// Background tabs resume their own exact pin via activateQABlankTab.
	if generation != 0 {
		return a.rebuildSettingsTabLocked(active, generation, "")
	}
	return nil
}

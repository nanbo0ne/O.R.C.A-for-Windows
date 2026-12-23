package main

import (
	"errors"
	"os"
	"strconv"
	"strings"

	"github.com/nanbo0ne/O.R.C.A-for-Windows/internal/config"
	"github.com/nanbo0ne/O.R.C.A-for-Windows/internal/control"
	"github.com/nanbo0ne/O.R.C.A-for-Windows/internal/provider/openai"
)

func whaleSignedOutSlot(p *config.ProviderEntry) bool {
	return p.Name == whaleStackProvider && p.Kind == "openai" && p.APIKeyEnv == "" &&
		p.BaseURL == "" && p.ModelsURL == "" && p.BalanceURL == "" && !p.Keyless
}

// WhaleStackSignOut forgets this device only. It never revokes the shared key
// remotely, cancels a running task, or deletes conversation files.
func (a *App) WhaleStackSignOut(requestID string) error {
	if qaEnabled() {
		return errQARestricted
	}
	var detached []*control.Controller
	// SessionEnd hooks may themselves request work admission. Release all state
	// locks before closing already-detached idle controllers.
	defer func() {
		for _, ctrl := range detached {
			ctrl.Close()
		}
	}()
	cutoff, err := strconv.ParseUint(requestID, 10, 64)
	if err != nil || cutoff == 0 {
		return errors.New("whalestack_signout_request")
	}
	a.whaleSignIn.mu.Lock()
	defer a.whaleSignIn.mu.Unlock()
	if cutoff < a.whaleSignIn.latestRequest {
		return errors.New("whalestack_signout_stale")
	}
	if cutoff > a.whaleSignIn.latestRequest {
		a.whaleSignIn.latestRequest = cutoff
	}
	if attempt := a.whaleSignIn.current; attempt != nil {
		attempt.cancel()
		a.whaleSignIn.current = nil
	}
	// Hold admission across the idle check and credential removal. Work already
	// accepted is refused here, not silently moved to a different account.
	a.workAdmission.Lock()
	defer a.workAdmission.Unlock()
	if a.updateApplying.Load() || a.updateIdleCheck() != nil {
		return errors.New("whalestack_signout_busy")
	}
	a.configWriteMu.Lock()
	defer a.configWriteMu.Unlock()
	cfg, path, err := a.loadDesktopUserConfigForEdit()
	if err != nil {
		return errors.New("whalestack_signout_storage")
	}
	if config.ValidateProfileDataPath(whaleStackAccountPath()) != nil {
		return errors.New("whalestack_signout_storage")
	}
	for _, entry := range cfg.Providers {
		if entry.Name != whaleStackProvider && strings.EqualFold(entry.APIKeyEnv, whaleStackKeyEnv) {
			return errors.New("whalestack_signout_shared_credential")
		}
	}
	if entry, ok := cfg.Provider(whaleStackProvider); ok {
		if !entry.IsWhaleStackAccount() && !whaleSignedOutSlot(entry) {
			return errors.New("whalestack_signout_provider_conflict")
		}
		// Empty binding and endpoint prevent legacy-key and anonymous fallback.
		// Keep the model references so unrelated settings and sessions stay intact.
		entry.APIKeyEnv = ""
		entry.WithAPIKey("")
		entry.BaseURL = ""
		entry.ModelsURL = ""
		removeProviderAccess(cfg, whaleStackProvider)
		if err := cfg.SaveTo(path); err != nil {
			return errors.New("whalestack_signout_storage")
		}
	}
	// Discard only controllers that may still carry the old credential. Their
	// session files and model selections are deliberately retained.
	a.mu.Lock()
	var stale []*WorkspaceTab
	for _, tab := range a.tabs {
		if tab == nil {
			continue
		}
		ref := tab.model
		if ref == "" {
			ref = cfg.DefaultModel
		}
		if desktopModelRefsProvider(cfg, ref, whaleStackProvider) {
			stale = append(stale, tab)
		}
	}
	a.mu.Unlock()
	for _, tab := range stale {
		tab.runtimeMu.Lock()
		a.mu.Lock()
		ctrl := tab.Ctrl
		tab.Ctrl = nil
		tab.Ready = false
		tab.StartupErr = "whalestack_signed_out"
		tab.runtimeGeneration++
		a.mu.Unlock()
		if ctrl != nil {
			detached = append(detached, ctrl)
		}
		tab.runtimeMu.Unlock()
	}
	whaleLive.Lock()
	whaleLive.rows = nil
	whaleLive.owner = [32]byte{}
	openai.PublishReasoning(whaleStackProvider, "", "", nil)
	whaleLive.Unlock()
	credentialErr := removeDotEnv(whaleStackKeyEnv)
	accountErr := os.Remove(whaleStackAccountPath())
	if credentialErr != nil || (accountErr != nil && !os.IsNotExist(accountErr)) {
		return errors.New("whalestack_signout_storage")
	}
	return nil
}

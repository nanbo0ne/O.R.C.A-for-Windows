package main

import (
	"fmt"
	"strings"

	"github.com/nanbo0ne/O.R.C.A-for-Windows/internal/boot"
	"github.com/nanbo0ne/O.R.C.A-for-Windows/internal/config"
	"github.com/nanbo0ne/O.R.C.A-for-Windows/internal/orcaaccount"
)

var errDesktopModelNotConnected = fmt.Errorf("%w: connect a model first", boot.ErrUnknownModel)

func reservedAccountProvider(p ProviderView) bool {
	name := strings.TrimSpace(p.Name)
	return name == whaleStackProvider || strings.HasPrefix(name, accountProviderPrefix) ||
		p.Kind == accountProviderKind || strings.EqualFold(strings.TrimSpace(p.APIKeyEnv), whaleStackKeyEnv)
}

// The picker, selection checks and boot.Build each load a separate config.
// Overlay the same owner-scoped catalog on each runtime copy, never on the
// config being saved. A known empty catalog is authoritative, not a cache miss.
func (a *App) desktopModelCatalog(cfg *config.Config) (*config.Config, whaleCatalog) {
	if qaEnabled() {
		return cfg, nil
	}
	runtime := *cfg
	runtime.Providers = append([]config.ProviderEntry(nil), cfg.Providers...)
	runtime.PreserveAccountModelOwners()
	var live whaleCatalog
	if p, ok := runtime.Provider(whaleStackProvider); ok {
		if !p.IsWhaleStackAccount() || !p.Configured() {
			p.Model, p.Models, p.Default = "", nil, ""
		} else {
			live = loadedWhaleCatalog(p.BaseURL, p.APIKey())
			if live != nil {
				applyWhaleCatalog(p, live)
			}
		}
	}
	for i := range runtime.Providers {
		p := &runtime.Providers[i]
		if p.Kind != accountProviderKind {
			continue
		}
		// Account IDs bind subject, group, protocol, endpoint and model.
		// Persisted metadata alone is not evidence of a current login.
		if a.account != nil && p.BaseURL == orcaaccount.Router+"/v1" && p.APIKeyEnv == "" && p.ModelsURL == "" && p.BalanceURL == "" {
			if info, ok := a.account.modelInfo(p.Name, ""); ok && info.Model == p.Model {
				p.Models, p.Default = nil, ""
				continue
			}
		}
		p.Model, p.Models, p.Default = "", nil, ""
	}
	return &runtime, live
}

// Resolve a catalog entry. Runtime authorization is checked again when booting.
func (a *App) resolveDesktopModel(cfg *config.Config, ref string) (*config.ProviderEntry, bool) {
	if qaEnabled() {
		return cfg.ResolveModel(ref)
	}
	runtime, _ := a.desktopModelCatalog(cfg)
	return runtime.ResolveExactModel(ref)
}

// Only a tab without a saved selection can inherit the setup default. Never
// choose a different provider for an existing tab, including legacy bare IDs.
func (a *App) tabModelSelection(cfg *config.Config, ref string) (string, error) {
	if strings.TrimSpace(ref) == "" {
		ref = cfg.DefaultModel
	}
	runtime, _ := a.desktopModelCatalog(cfg)
	p, ok := runtime.ResolveExactModel(ref)
	if !ok {
		return "", boot.ErrUnknownModel
	}
	*cfg = *runtime
	return p.Name + "/" + p.Model, nil
}

// Startup launches the catalog refresh and tab restoration concurrently.
// Join only an existing refresh for a missing signed-in selection. Do not
// initiate discovery, switch owners, or block tabs on other sources.
func (a *App) startupTabModel(cfg *config.Config, ref string) (string, error) {
	if ref = strings.TrimSpace(ref); ref == "" {
		ref = cfg.DefaultModel
	}
	model, err := a.tabModelSelection(cfg, ref)
	if err == nil || !strings.HasPrefix(ref, whaleStackProvider+"/") {
		return model, err
	}
	p, found := cfg.Provider(whaleStackProvider)
	if !found || !p.IsWhaleStackAccount() || !p.Configured() {
		return "", err
	}
	a.whaleSignIn.mu.Lock()
	done := a.whaleSignIn.startupCatalog
	a.whaleSignIn.mu.Unlock()
	if done == nil {
		return "", err
	}
	select {
	case <-done:
		return a.tabModelSelection(cfg, ref)
	case <-a.bootContext().Done():
		return "", err
	}
}

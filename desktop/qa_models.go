package main

import (
	"crypto/rand"
	"errors"
	"net/url"
	"os"
	"path/filepath"
	"strings"

	"github.com/nanbo0ne/O.R.C.A-for-Windows/internal/agent"
	"github.com/nanbo0ne/O.R.C.A-for-Windows/internal/config"
	"github.com/nanbo0ne/O.R.C.A-for-Windows/internal/netclient"
)

var errQALocalModel = errors.New("portable QA: configure a custom OpenAI endpoint on localhost, loopback or a private IP address")

// The build channel is set by the linker, not by profile data or the environment.
func init() {
	if qaEnabled() {
		netclient.EnablePortableQAModelHTTP()
	}
}

func qaLocalURL(raw string) bool {
	u, err := url.Parse(raw)
	return err == nil && netclient.PortableQAModelURLAllowed(u)
}

func qaCredentialAllowed(key string) bool {
	return key != "" && strings.TrimSpace(key) == key && !strings.ContainsAny(key, "=\r\n\x00") &&
		!config.ProfileEnvironmentKey(key) && !strings.EqualFold(key, whaleStackKeyEnv)
}

func qaLocalProvider(p *config.ProviderEntry) bool {
	return p != nil && p.Kind == "openai" && p.Name != whaleStackProvider &&
		qaLocalURL(p.BaseURL) && (p.ModelsURL == "" || qaLocalURL(p.ModelsURL)) &&
		(p.BalanceURL == "" || qaLocalURL(p.BalanceURL)) &&
		(p.APIKeyEnv == "" || qaCredentialAllowed(p.APIKeyEnv))
}

func qaLocalView(p ProviderView) bool {
	return !p.BuiltIn && qaLocalProvider(&config.ProviderEntry{
		Name: p.Name, Kind: p.Kind, BaseURL: p.BaseURL, ModelsURL: p.ModelsURL,
		BalanceURL: p.BalanceURL, APIKeyEnv: p.APIKeyEnv,
	})
}

func qaPrepareModels(cfg *config.Config, model string) error {
	// Restrict secondary model lookups (planner, vision and subagents) too.
	local := cfg.Providers[:0]
	for i := range cfg.Providers {
		p := &cfg.Providers[i]
		if qaLocalProvider(p) && p.Configured() {
			local = append(local, *p)
		}
	}
	cfg.Providers = local
	if _, ok := cfg.ResolveModel(model); !ok {
		return errQALocalModel
	}
	return nil
}

// Config defaults still include official presets. Never let one become a
// controller just because a tab, a legacy preference or a key refers to it.
func qaTabModel(cfg *config.Config, requested string) string {
	for _, ref := range []string{requested, cfg.DefaultModel} {
		if ref == "" {
			continue
		}
		if p, ok := cfg.ResolveModel(ref); ok && qaLocalProvider(p) {
			// A local selection survives credential loss. Only inherited
			// presets or an empty selection should fall through to a default.
			if p.Configured() {
				return p.Name + "/" + p.Model
			}
			if ref == requested {
				return ""
			}
		}
	}
	for i := range cfg.Providers {
		p := &cfg.Providers[i]
		if qaLocalProvider(p) && p.Configured() && p.DefaultModel() != "" &&
			modelProviderAccessAllowed(providerAccessSet(cfg.Desktop.ProviderAccess), p.Name) {
			return p.Name + "/" + p.DefaultModel()
		}
	}
	return ""
}

// Called under runtimeMu on first launch or after removing the last key.
// A ready workspace must neither keep an authenticated controller nor replay
// input queued before the user chose a model.
func (a *App) qaBlankTab(tab *WorkspaceTab, generation uint64, cfg *config.Config) {
	a.mu.Lock()
	if a.tabs[tab.ID] != tab || tab.runtimeGeneration != generation {
		a.mu.Unlock()
		return
	}
	old := tab.Ctrl
	// Keep a local selection through credential loss, but never pin a preset
	// inherited from the normal desktop on a fresh portable workspace.
	if p, ok := cfg.ResolveModel(tab.model); !ok || !qaLocalProvider(p) {
		tab.model = ""
	}
	a.qaDetachControllerLocked(tab)
	a.mu.Unlock()
	if old != nil {
		old.Retire()
		old.Close()
	}
	a.emitReady(a.ctx)
}

func (a *App) qaDetachControllerLocked(tab *WorkspaceTab) {
	tab.SessionPath = tab.currentSessionPath()
	tab.Ctrl = nil
	tab.Label, tab.StartupErr = "", ""
	tab.qaAwaitingModel = true
	tab.Ready = true
	tab.pendingSubmitEpoch++
	tab.pendingRuntimeSubmits = nil
	tab.pendingSubmitCount = 0
	if tab.sink != nil {
		tab.sink.ctx = a.ctx
	}
}

// A pin is authoritative. In particular, a damaged or foreign pin must not
// become a fresh session (or a different branch with the same topic ID).
func qaRecoverSession(entry desktopTabEntry) (*agent.Session, string, error) {
	loc := locationForTopic(entry.Scope, entry.WorkspaceRoot)
	if entry.SessionPath == "" && entry.TopicID != "" {
		entry.SessionPath, _ = loc.findSession(entry.TopicID)
	}
	if entry.SessionPath == "" {
		return nil, "", nil
	}
	if err := validateQATab(entry); err != nil {
		return nil, "", err
	}
	if entry.TopicID == "" || loc.pinnedSession(entry.SessionPath, entry.TopicID) == "" {
		return nil, "", errors.New("portable QA: cannot verify the pinned conversation's owner")
	}
	session, path, ok := loadPinnedTabSession(filepath.Dir(entry.SessionPath), entry.SessionPath)
	if !ok {
		return nil, "", errors.New("portable QA: cannot read the pinned conversation; original preserved")
	}
	return session, path, nil
}

// QAProviderDraft is input only. Never copy it to settings or provider metadata.
type QAProviderDraft struct {
	Create bool   `json:"create"`
	Key    string `json:"key"`
}

func qaFormKey(p ProviderView) (string, error) {
	if p.Name == "" || strings.TrimSpace(p.Name) != p.Name || strings.ContainsAny(p.Name, "/\r\n\x00") || !qaLocalView(p) {
		return "", errQALocalModel
	}
	if p.QADraft == nil {
		return "", nil
	}
	if strings.ContainsAny(p.QADraft.Key, "\r\n\x00") || strings.HasPrefix(p.APIKeyEnv, "#") {
		return "", errQARestricted
	}
	key := strings.TrimSpace(p.QADraft.Key)
	if p.Keyless && key != "" {
		return "", errQARestricted
	}
	return key, nil
}

func (a *App) qaProviderProbeKey(p ProviderView) (string, error) {
	key, err := qaFormKey(p)
	if err != nil || key != "" || p.Keyless || p.APIKeyEnv == "" || (p.QADraft != nil && p.QADraft.Create) {
		return key, err
	}
	a.configWriteMu.Lock()
	defer a.configWriteMu.Unlock()
	cfg := config.LoadForEdit(config.UserConfigPath())
	saved, ok := cfg.Provider(p.Name)
	if !ok || !qaLocalProvider(saved) || saved.Keyless || saved.APIKeyEnv != p.APIKeyEnv ||
		saved.BaseURL != p.BaseURL || saved.ModelsURL != p.ModelsURL {
		return "", nil
	}
	return saved.APIKey(), nil
}

func (a *App) qaSaveProviderForm(p ProviderView) error {
	key, err := qaFormKey(p)
	if err != nil {
		return err
	}
	a.configWriteMu.Lock()
	defer a.configWriteMu.Unlock()
	cfg, path, err := a.loadDesktopUserConfigForEdit()
	if err != nil {
		return err
	}
	old, exists := cfg.Provider(p.Name)
	if (p.QADraft != nil && p.QADraft.Create == exists) || (exists && !qaLocalProvider(old)) {
		return errors.New("portable QA: provider name already exists or the edited provider is no longer available")
	}
	if p.Keyless {
		// Chat resolves APIKeyEnv independently of Keyless.
		p.APIKeyEnv = ""
	} else if p.APIKeyEnv == "" {
		// A fresh slot avoids aliases and keys left by deleted providers.
		// A manually specified environment name may still be shared.
		p.APIKeyEnv = "QA_" + strings.ToUpper(rand.Text()) + "_API_KEY"
	} else if exists && key == "" && strings.EqualFold(old.APIKeyEnv, p.APIKeyEnv) && old.APIKey() != "" &&
		(old.BaseURL != p.BaseURL || old.ModelsURL != p.ModelsURL) {
		return errors.New("portable QA: re-enter the key for the changed endpoint or select keyless access")
	}
	if err := qaSaveProvider(cfg, p); err != nil {
		return err
	}
	restoreConfig, err := qaFileRollback(path)
	if err != nil {
		return err
	}
	var restoreKey func() error
	credentials := config.UserCredentialsPath()
	if key != "" {
		restoreKey, err = qaFileRollback(credentials)
		if err != nil {
			return err
		}
	}
	written := false
	err = a.qaCommitProviderChange(func() error {
		// Never replace credentials before SaveTo checks load errors.
		if err := cfg.SaveTo(path); err != nil {
			return err
		}
		if key != "" {
			if err := upsertEnvFile(credentials, p.APIKeyEnv, key); err != nil {
				return errors.Join(err, restoreConfig())
			}
		}
		written = true
		return nil
	})
	if err != nil && written {
		if restoreKey != nil {
			err = errors.Join(err, restoreKey())
		}
		return errors.Join(err, restoreConfig())
	}
	return err
}

func qaFileRollback(path string) (func() error, error) {
	if err := config.ValidateProfileDataPath(path); err != nil {
		return nil, err
	}
	before, err := os.ReadFile(path)
	if os.IsNotExist(err) {
		return func() error {
			if err := config.ValidateProfileDataPath(path); err != nil {
				return err
			}
			return os.Remove(path)
		}, nil
	}
	if err != nil {
		return nil, err
	}
	return func() error { return atomicWriteEnvFile(path, string(before)) }, nil
}

func qaSaveProvider(c *config.Config, p ProviderView) error {
	if !qaLocalView(p) || strings.Contains(p.Name, "/") {
		return errQALocalModel
	}
	if err := applyProviderView(c, p); err != nil {
		return err
	}
	// Drop inherited access to built-ins, without deleting catalog entries.
	access := c.Desktop.ProviderAccess[:0]
	for _, name := range c.Desktop.ProviderAccess {
		if entry, ok := c.Provider(name); ok && qaLocalProvider(entry) {
			access = append(access, name)
		}
	}
	c.Desktop.ProviderAccess = access
	if entry, ok := c.ResolveModel(c.DefaultModel); !ok || !qaLocalProvider(entry) {
		saved, ok := c.Provider(p.Name)
		if !ok {
			return errQALocalModel
		}
		c.DefaultModel = p.Name + "/" + saved.DefaultModel()
	}
	return nil
}

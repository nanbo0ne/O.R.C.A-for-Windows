package main

import (
	"context"
	"errors"
	"net/http"
	"os"
	"strings"

	"github.com/nanbo0ne/O.R.C.A-for-Windows/internal/config"
	"github.com/nanbo0ne/O.R.C.A-for-Windows/internal/gatewayconnect"
	"github.com/nanbo0ne/O.R.C.A-for-Windows/internal/provider"
	"github.com/nanbo0ne/O.R.C.A-for-Windows/internal/provider/openai"
)

// StudioProviderDraft is input only. A client can echo the original slot as a
// concurrency check, but cannot choose where a newly supplied secret is stored.
type StudioProviderDraft struct {
	Create bool   `json:"create"`
	Key    string `json:"key"`
}

func (StudioProviderDraft) MarshalJSON() ([]byte, error) { return []byte("null"), nil }
func (StudioProviderDraft) String() string               { return "[provider draft]" }
func (StudioProviderDraft) GoString() string             { return "[provider draft]" }

var (
	errStudioReauthorize = errors.New("re-enter the API key for this source or select keyless access")
	errStudioChanged     = errors.New("provider already exists or changed; reopen the editor")
	errStudioSave        = errors.New("could not save provider settings; check the profile and retry")
	errStudioRollback    = errors.New("provider save and rollback failed; check the profile before retrying")
)

func studioSlotTaken(c *config.Config, slot string) bool {
	if slot == "" {
		return false
	}
	if config.IsolatedProfileEnabled() && config.ProfileEnvironmentKey(slot) ||
		config.IsManualProviderKey(slot) || strings.EqualFold(slot, whaleStackKeyEnv) {
		return true
	}
	if _, ok := c.Env(slot); ok {
		return true
	}
	for _, entry := range c.Providers {
		if strings.EqualFold(entry.APIKeyEnv, slot) {
			return true
		}
	}
	for name := range envFileKeys(credentialsPath()) {
		if strings.EqualFold(name, slot) {
			return true
		}
	}
	return false
}

// Caller holds configWriteMu. Never use the client-supplied KeySet/BuiltIn
// flags as proof of ownership, including when probing without saving.
func studioFormKey(c *config.Config, p ProviderView) (string, error) {
	if p.QADraft != nil || reservedAccountProvider(p) || p.Name == "" || strings.TrimSpace(p.Name) != p.Name ||
		strings.ContainsAny(p.Name, "/\r\n\x00") || strings.TrimSpace(p.Kind) == "" {
		return "", errStudioReauthorize
	}
	if _, err := provider.ParseEndpointURL(p.BaseURL); err != nil {
		return "", err
	}
	for _, raw := range []string{p.ModelsURL, p.BalanceURL} {
		if raw != "" {
			if _, err := provider.ParseRequestURL(raw); err != nil {
				return "", err
			}
		}
	}
	saved, exists := c.Provider(p.Name)
	var key string
	if d := p.StudioDraft; d != nil {
		if d.Create == exists {
			return "", errStudioChanged
		}
		var valid bool
		key, valid = gatewayconnect.CleanKey(d.Key)
		if !valid || strings.ContainsAny(d.Key, "\r\n\x00") || key != "" && p.Keyless {
			return "", errStudioReauthorize
		}
	}
	if p.Keyless {
		return "", nil
	}
	if p.APIKeyEnv != "" && (!exists || saved.APIKeyEnv != p.APIKeyEnv ||
		config.IsolatedProfileEnabled() && config.ProfileEnvironmentKey(p.APIKeyEnv)) {
		return "", errStudioReauthorize
	}
	if key != "" {
		// A pasted endpoint or manual ID can accidentally contain the same
		// secret. These fields are displayed, logged and written to TOML.
		for _, value := range []string{p.Name, p.Kind, p.BaseURL, p.ModelsURL, p.BalanceURL, p.Default} {
			if studioKeyInValue(value, key) {
				return "", errStudioReauthorize
			}
		}
		for _, id := range p.Models {
			if studioKeyInValue(id, key) {
				return "", errStudioReauthorize
			}
		}
		return key, nil
	}
	if !studioProviderMatches(saved, p) {
		return "", errStudioReauthorize
	}
	return saved.APIKey(), nil
}

func studioKeyInValue(value, key string) bool {
	// Short local passwords can also be ordinary substrings of model names.
	return key != "" && (value == key || strings.Contains(value, "Bearer "+key) ||
		len(key) >= 8 && strings.Contains(value, key))
}

func studioProfileReady() bool {
	if credentialsPath() == "" || config.UserConfigPath() == "" {
		return false
	}
	for _, path := range []string{credentialsPath(), config.UserConfigPath()} {
		if config.ValidateProfileDataPath(path) != nil {
			return false
		}
		if _, err := os.Lstat(path); !os.IsNotExist(err) && (err != nil || studioPreviewEnabled() && !qaPlainFile(path)) {
			return false
		}
	}
	return true
}

func (a *App) studioProbeAuthorization(p ProviderView) (string, error) {
	a.configWriteMu.Lock()
	defer a.configWriteMu.Unlock()
	if !studioProfileReady() {
		return "", errStudioSave
	}
	return studioFormKey(config.LoadForEdit(config.UserConfigPath()), p)
}

func (a *App) fetchStudioProviderModels(ctx context.Context, p ProviderView) ([]openai.ModelMetadata, error) {
	key, err := a.studioProbeAuthorization(p)
	if err != nil {
		return nil, err
	}
	failed := errors.New("model discovery failed; check the endpoint and API key")
	urls, err := config.BuildModelFetchURLs(p.BaseURL, p.ModelsURL)
	if err != nil {
		return nil, failed
	}
	client := &http.Client{CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}
	for _, endpoint := range urls {
		items, err := openai.FetchModelMetadataWithClient(ctx, client, endpoint, key)
		if openai.IsModelFetchEndpointMiss(err) {
			continue
		}
		if err != nil {
			// The service may echo Authorization in an error body or model ID.
			return nil, failed
		}
		reasoning := make(map[string]openai.CatalogReasoning, len(items))
		for _, item := range items {
			if studioKeyInValue(item.ID, key) {
				return nil, failed
			}
			reasoning[item.ID] = item.Reasoning
		}
		if p.StudioDraft == nil && p.Kind == "openai" {
			openai.PublishReasoning(p.Name, p.BaseURL, key, reasoning)
		}
		return items, nil
	}
	return nil, failed
}

func (a *App) addStudioOfficialProvider(template config.ProviderEntry, raw string) error {
	a.configWriteMu.Lock()
	defer a.configWriteMu.Unlock()
	if !studioProfileReady() {
		return errStudioSave
	}
	c, path, err := a.loadDesktopUserConfigForEdit()
	if err != nil {
		return errStudioSave
	}
	key, valid := gatewayconnect.CleanKey(raw)
	if !valid || strings.ContainsAny(raw, "\r\n\x00") {
		return errStudioReauthorize
	}
	rotate := key != ""
	if old, ok := c.Provider(template.Name); ok {
		// A custom provider may have the same name as a curated preset.
		template.APIKeyEnv = old.APIKeyEnv
		if !studioProviderMatches(old, providerViewFromEntry(template, true, true)) || config.ProfileEnvironmentKey(old.APIKeyEnv) ||
			reservedAccountProvider(providerViewFromEntry(*old, true, true)) {
			return errStudioChanged
		}
		template = *old
		if !rotate {
			key = old.APIKey()
		}
	} else {
		template.APIKeyEnv = ""
	}
	if rotate || template.APIKeyEnv == "" {
		template.APIKeyEnv = template.NewManualAPIKeyEnv()
	}
	if err := c.UpsertProvider(template); err != nil {
		return errStudioSave
	}
	addProviderAccess(c, template.Name)
	return a.commitStudioProvider(c, path, providerViewFromEntry(template, true, true), key, rotate)
}

func (a *App) saveStudioProvider(p ProviderView) error {
	a.configWriteMu.Lock()
	defer a.configWriteMu.Unlock()
	if !studioProfileReady() {
		return errStudioSave
	}
	c, path, err := a.loadDesktopUserConfigForEdit()
	if err != nil {
		return errStudioSave
	}
	key, err := studioFormKey(c, p)
	if err != nil {
		return err
	}
	rotate := p.StudioDraft != nil && strings.TrimSpace(p.StudioDraft.Key) != ""
	p.StudioDraft = nil
	if p.Keyless {
		p.APIKeyEnv = ""
	}
	if err := upsertProviderView(c, p); err != nil {
		return errStudioSave
	}
	if rotate {
		// Allocate after normalization so the owner matches the reloaded entry.
		entry, _ := c.Provider(p.Name)
		entry.APIKeyEnv = entry.NewManualAPIKeyEnv()
		p.APIKeyEnv = entry.APIKeyEnv
	}
	return a.commitStudioProvider(c, path, p, key, rotate)
}

// Stage a new, as-yet unreachable credential before publishing the config.
// If saving, resolving or applying the change fails, restore the exact bytes
// of both files, including the distinction between absent and empty.
func (a *App) commitStudioProvider(c *config.Config, path string, p ProviderView, key string, rotate bool) error {
	restoreConfig, err := qaFileRollback(path)
	if err != nil {
		return errStudioSave
	}
	var restoreKey func() error
	if rotate {
		restoreKey, err = qaFileRollback(credentialsPath())
		if err != nil || upsertDotEnv(p.APIKeyEnv, key) != nil {
			return errStudioSave
		}
	}
	written := c.SaveTo(path) == nil
	if written {
		cfg := config.LoadForEdit(path)
		entry, ok := cfg.Provider(p.Name)
		if ok && entry.Keyless == p.Keyless && entry.APIKeyEnv == p.APIKeyEnv && entry.APIKey() == key &&
			(p.Keyless || studioProviderMatches(entry, p)) && a.rebuild() == nil {
			return nil
		}
	}
	if written {
		err = restoreConfig()
	}
	if restoreKey != nil {
		err = errors.Join(err, restoreKey())
	}
	if err != nil {
		return errStudioRollback
	}
	return errStudioSave
}

func (a *App) clearStudioProviderKey(slot string) error {
	a.configWriteMu.Lock()
	defer a.configWriteMu.Unlock()
	if !studioProfileReady() || slot == "" || config.IsolatedProfileEnabled() && config.ProfileEnvironmentKey(slot) || strings.EqualFold(slot, whaleStackKeyEnv) {
		return errStudioReauthorize
	}
	cfg := config.LoadForEdit(config.UserConfigPath())
	found := false
	for _, saved := range cfg.Providers {
		if strings.EqualFold(saved.APIKeyEnv, slot) {
			if found || !isOfficialBuiltInProvider(saved) || saved.APIKeyEnv != slot || saved.Keyless {
				return errStudioReauthorize
			}
			found = true
		}
	}
	if !found {
		return errStudioReauthorize
	}
	restore, err := qaFileRollback(credentialsPath())
	if err != nil || removeDotEnv(slot) != nil {
		return errStudioSave
	}
	if a.rebuild() != nil {
		if restore() != nil {
			return errStudioRollback
		}
		return errStudioSave
	}
	return nil
}

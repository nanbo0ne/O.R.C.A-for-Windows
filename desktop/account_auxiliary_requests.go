package main

import (
	"context"
	"errors"
	"fmt"
	"net/url"
	"strings"

	"github.com/BurntSushi/toml"
	"github.com/nanbo0ne/O.R.C.A-for-Windows/internal/agent"
	"github.com/nanbo0ne/O.R.C.A-for-Windows/internal/config"
	"github.com/nanbo0ne/O.R.C.A-for-Windows/internal/event"
	"github.com/nanbo0ne/O.R.C.A-for-Windows/internal/netclient"
	"github.com/nanbo0ne/O.R.C.A-for-Windows/internal/provider"
)

const (
	auxiliaryMemory  provider.RequestPurpose = "memory"
	auxiliaryTitle   provider.RequestPurpose = "title"
	auxiliaryWelcome provider.RequestPurpose = "welcome"
	auxiliaryProbe   provider.RequestPurpose = "credential_probe"
)

// Read only persisted user choices. Runtime defaults, workspace overrides and
// migrations must not turn missing consent into permission for background work.
type desktopBackgroundOptIns struct {
	AutoMemory   bool `toml:"assistant_auto_memory_enabled"`
	CheckUpdates bool `toml:"check_updates"`
}

func desktopBackgroundChoices() desktopBackgroundOptIns {
	var user struct {
		Desktop desktopBackgroundOptIns `toml:"desktop"`
	}
	path := config.UserConfigPath()
	if path == "" || config.ValidateProfileDataPath(path) != nil {
		return desktopBackgroundOptIns{}
	}
	if _, err := toml.DecodeFile(path, &user); err != nil {
		return desktopBackgroundOptIns{}
	}
	return user.Desktop
}

func auxiliaryProviderConfigured(entry *config.ProviderEntry) bool {
	if entry == nil || strings.TrimSpace(entry.Name) == "" || strings.TrimSpace(entry.Kind) == "" || !entry.Configured() {
		return false
	}
	switch entry.Kind {
	case "orca-account", "deepseekweb-beta":
		// Their adapters authorize the actual request, not an API key.
		return true
	case "openai", "anthropic":
		if strings.TrimSpace(entry.BaseURL) == "" {
			return false
		}
		if entry.Keyless && entry.Kind == "openai" {
			return true
		}
	}
	return strings.TrimSpace(entry.APIKey()) != ""
}

func exactAuxiliaryProvider(cfg *config.Config, ref string) (*config.ProviderEntry, error) {
	ref = strings.TrimSpace(ref)
	if cfg == nil || ref == "" {
		return nil, errors.New("auxiliary request has no selected model source")
	}
	entry, ok := cfg.ResolveExactModel(ref)
	if qaEnabled() && (!ok || !qaLocalProvider(entry) || !entry.Configured()) {
		return nil, errQALocalModel
	}
	if !ok || !auxiliaryProviderConfigured(entry) {
		return nil, fmt.Errorf("selected auxiliary model %q is unavailable; no other source was used", ref)
	}
	if isWebBetaModel(entry.Name+"/") && entry.Kind != "deepseekweb-beta" {
		return nil, errors.New("selected web model has an invalid provider kind; no API source was used")
	}
	if entry.Keyless && entry.Kind == "openai" {
		// Old configurations can still name a credential slot after switching
		// to keyless. Never forward its contents to the local server.
		entry.WithAPIKey("")
	}
	return entry, nil
}

func automaticAuxiliaryAllowed(entry *config.ProviderEntry) error {
	if qaEnabled() && (!qaLocalProvider(entry) || !entry.Configured()) {
		return errQALocalModel
	}
	if !auxiliaryProviderConfigured(entry) {
		return errors.New("auxiliary model is not configured; no request was sent")
	}
	if entry.Kind == "deepseekweb-beta" || isWebBetaModel(entry.Name+"/") {
		return errors.New("automatic auxiliary requests are unavailable for web models; no other source was used")
	}
	if entry.Keyless {
		endpoint, err := url.Parse(entry.BaseURL)
		if err != nil || !netclient.PortableQAModelURLAllowed(endpoint) || endpoint.RawQuery != "" {
			return errors.New("automatic keyless auxiliary requests require a local endpoint")
		}
	}
	return nil
}

func bindAuxiliaryRequest(ctx context.Context, purpose provider.RequestPurpose, req provider.Request) provider.Request {
	if req.RequestID == "" {
		req.RequestID = event.NewRequestID()
	}
	if req.ParentTaskID == "" {
		req.ParentTaskID, _ = agent.ParentTurn(ctx)
		if req.ParentTaskID == "" {
			req.ParentTaskID = event.NewRequestID()
		}
	}
	req.Purpose = purpose
	return req
}

func collectAuxiliaryText(ctx context.Context, stream <-chan provider.Chunk) (string, error) {
	var text strings.Builder
	for {
		select {
		case <-ctx.Done():
			return "", ctx.Err()
		case chunk, ok := <-stream:
			if !ok {
				if err := ctx.Err(); err != nil {
					return "", err
				}
				return "", provider.NoRequestReplay(errors.New("auxiliary stream ended without completion; request was not replayed"))
			}
			switch chunk.Type {
			case provider.ChunkText:
				text.WriteString(chunk.Text)
			case provider.ChunkDone:
				if err := ctx.Err(); err != nil {
					return "", err
				}
				return text.String(), nil
			case provider.ChunkToolCallStart, provider.ChunkToolCall:
				return "", provider.NoRequestReplay(errors.New("auxiliary requests do not allow tool calls; request was not replayed"))
			case provider.ChunkError:
				if chunk.Err != nil {
					return "", chunk.Err
				}
				return "", provider.NoRequestReplay(errors.New("auxiliary stream failed; request was not replayed"))
			}
		}
	}
}

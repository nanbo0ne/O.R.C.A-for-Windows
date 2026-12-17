// fetch.go — model auto-discovery via the OpenAI-compatible GET /models API.
package config

import (
	"context"
	"fmt"
	"strings"

	"github.com/nanbo0ne/O.R.C.A-for-Windows/internal/provider"
	"github.com/nanbo0ne/O.R.C.A-for-Windows/internal/provider/openai"
)

var knownModelFetchCompatSuffixes = []string{
	"/api/claudecode",
	"/api/anthropic",
	"/apps/anthropic",
	"/api/coding",
	"/claudecode",
	"/anthropic",
	"/step_plan",
	"/coding",
	"/claude",
}

// FetchModels queries the provider's OpenAI-compatible GET /models endpoint and
// returns the available model IDs, sorted alphabetically.
func (e *ProviderEntry) FetchModels(ctx context.Context) ([]string, error) {
	items, err := e.FetchModelMetadata(ctx)
	if err != nil {
		return nil, err
	}
	models := make([]string, 0, len(items))
	for _, item := range items {
		models = append(models, item.ID)
	}
	return models, nil
}

func (e *ProviderEntry) FetchModelMetadata(ctx context.Context) ([]openai.ModelMetadata, error) {
	if e.BaseURL == "" {
		return nil, fmt.Errorf("fetch models: provider %q has no base_url", e.Name)
	}
	// A password-free gateway (LAN facade, local llama.cpp) legitimately has no
	// key; the anonymous path sends no Authorization header. A key-required
	// provider answers 401, which is more actionable than a preflight rejection.
	return e.FetchModelMetadataAnonymous(ctx)
}

// FetchModelMetadataAnonymous reads the catalog without requiring a configured
// key. Local OpenAI-compatible servers (llama.cpp, LM Studio) serve /models
// unauthenticated, and for those endpoints the catalog is the only place the
// loaded context length appears (llama.cpp: meta.n_ctx).
func (e *ProviderEntry) FetchModelMetadataAnonymous(ctx context.Context) ([]openai.ModelMetadata, error) {
	if e.BaseURL == "" {
		return nil, fmt.Errorf("fetch models: provider %q has no base_url", e.Name)
	}
	key := e.APIKey()
	candidates, err := BuildModelFetchURLs(e.BaseURL, e.ModelsURL)
	if err != nil {
		return nil, err
	}
	var lastErr error
	for _, u := range candidates {
		models, err := openai.FetchModelMetadataURL(ctx, u, key)
		if err == nil {
			// Device login commits the relay catalog under its own revision lock.
			if e.Kind == "openai" && e.APIKeyEnv != "WHALESTACK_API_KEY" {
				reasoning := make(map[string]openai.CatalogReasoning, len(models))
				for _, model := range models {
					reasoning[model.ID] = model.Reasoning
				}
				openai.PublishReasoning(e.Name, e.BaseURL, key, reasoning)
			}
			return models, nil
		}
		lastErr = err
		if !openai.IsModelFetchEndpointMiss(err) {
			break
		}
	}
	return nil, lastErr
}

// BuildModelFetchURLs derives likely OpenAI-compatible model-list endpoints.
// It keeps DeepSeek-Orca's historical {base}/models path first, then tries the common
// {base}/v1/models shape used by many aggregators.
func BuildModelFetchURLs(baseURL, override string) ([]string, error) {
	if trimmed := strings.TrimSpace(override); trimmed != "" {
		u, err := provider.ParseRequestURL(trimmed)
		if err != nil {
			return nil, fmt.Errorf("fetch models: models_url: %w", err)
		}
		return []string{u.String()}, nil
	}
	if strings.TrimSpace(baseURL) == "" {
		return nil, fmt.Errorf("fetch models: base_url is required")
	}
	base, err := openai.NormalizeBaseURL(baseURL)
	if err != nil {
		return nil, fmt.Errorf("fetch models: base_url: %w", err)
	}
	var candidates []string
	if endsWithVersionSegment(base) {
		candidates = append(candidates, base+"/models")
		if !strings.HasSuffix(base, "/v1") {
			candidates = append(candidates, base+"/v1/models")
		}
	} else {
		candidates = append(candidates, base+"/models", base+"/v1/models")
	}
	if stripped := stripModelFetchCompatSuffix(base); stripped != "" {
		root := strings.TrimRight(stripped, "/")
		candidates = append(candidates, root+"/models", root+"/v1/models")
	}
	return uniqueStrings(candidates), nil
}

func endsWithVersionSegment(raw string) bool {
	last := raw
	if i := strings.LastIndex(raw, "/"); i >= 0 {
		last = raw[i+1:]
	}
	if len(last) < 2 || last[0] != 'v' {
		return false
	}
	for _, r := range last[1:] {
		if r < '0' || r > '9' {
			return false
		}
	}
	return true
}

func stripModelFetchCompatSuffix(base string) string {
	for _, suffix := range knownModelFetchCompatSuffixes {
		if strings.HasSuffix(base, suffix) {
			return base[:len(base)-len(suffix)]
		}
	}
	return ""
}

func uniqueStrings(in []string) []string {
	out := make([]string, 0, len(in))
	for _, s := range in {
		if s == "" {
			continue
		}
		seen := false
		for _, existing := range out {
			if existing == s {
				seen = true
				break
			}
		}
		if !seen {
			out = append(out, s)
		}
	}
	return out
}

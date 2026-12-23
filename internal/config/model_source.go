package config

import (
	"net/url"
	"strings"
)

const (
	WhaleStackProvider = "鲸栈"
	WhaleStackKeyEnv   = "WHALESTACK_API_KEY"
)

// TrustedWhaleRelay is the only destination for the desktop account secret.
func TrustedWhaleRelay(base string) bool {
	u, err := url.Parse(base)
	return err == nil && u.Scheme == "https" && u.Host == "router.aichat.diy" &&
		u.User == nil && !strings.ContainsAny(base, "?#") &&
		strings.TrimRight(u.EscapedPath(), "/") == "/v1"
}

func (p *ProviderEntry) IsWhaleStackAccount() bool {
	return p != nil && p.Name == WhaleStackProvider && p.Kind == "openai" &&
		p.APIKeyEnv == WhaleStackKeyEnv && !p.Keyless && TrustedWhaleRelay(p.BaseURL) &&
		p.ModelsURL == "" && p.BalanceURL == ""
}

// A workspace cannot turn a persisted account selector into an arbitrary API
// provider, or use the reserved credential under another name (Windows env
// names are case insensitive).
func (p *ProviderEntry) validModelSource() bool {
	if strings.Contains(p.Name, "/") || strings.TrimSpace(p.Name) != p.Name {
		return false
	}
	if p.Name == WhaleStackProvider || strings.EqualFold(strings.TrimSpace(p.APIKeyEnv), WhaleStackKeyEnv) {
		return p.IsWhaleStackAccount()
	}
	return strings.HasPrefix(p.Name, "orca-account-") == (p.Kind == "orca-account")
}

// PreserveAccountModelOwners runs on a runtime copy before unavailable models
// are hidden. Otherwise a custom gateway can become the sole apparent owner
// of a bare ID while account authorization is loading or has been revoked.
func (c *Config) PreserveAccountModelOwners() {
	owners := make(map[string]string)
	for i := range c.Providers {
		p := &c.Providers[i]
		if p.Name != WhaleStackProvider && !strings.HasPrefix(p.Name, "orca-account-") {
			continue
		}
		ids := p.ModelList()
		if p.Name == WhaleStackProvider {
			ids = append([]string{"lens-main", "Chimera_v1"}, ids...)
		}
		for _, id := range ids {
			if prior, claimed := owners[id]; claimed && prior != p.Name {
				owners[id] = "" // Several accounts claimed this ID.
			} else {
				owners[id] = p.Name
			}
		}
	}
	c.accountModelOwners = owners
}

// ResolveExactModel keeps normal provider aliases, but an old bare model ID
// cannot rely on provider order or the newly selected default to break a tie.
func (c *Config) ResolveExactModel(ref string) (*ProviderEntry, bool) {
	ref = strings.TrimSpace(ref)
	e, ok := c.ResolveModel(ref)
	if !ok || e.Model == "" || !e.HasModel(e.Model) {
		return nil, false
	}
	if strings.Contains(ref, "/") {
		return e, true
	}
	if (ref == WhaleStackProvider || strings.HasPrefix(ref, "orca-account-")) && ref != e.Name {
		return nil, false
	}
	for i := range c.Providers {
		p := &c.Providers[i]
		if p.Name == e.Name || !p.HasModel(ref) || c.HiddenDeepSeekCompatibilityEntry(p) {
			continue
		}
		if other, found := c.ResolveModel(p.Name + "/" + ref); found && other.Name != e.Name {
			return nil, false
		}
	}
	return e, true
}

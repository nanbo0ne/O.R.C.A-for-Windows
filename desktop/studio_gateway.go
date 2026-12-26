package main

import (
	"context"
	"errors"
	"fmt"
	"net/url"
	"strings"
	"sync"

	"github.com/nanbo0ne/O.R.C.A-for-Windows/internal/config"
	"github.com/nanbo0ne/O.R.C.A-for-Windows/internal/gatewayconnect"
	"github.com/nanbo0ne/O.R.C.A-for-Windows/internal/modelmeta"
)

type studioSetup struct {
	mu        sync.Mutex
	cancel    context.CancelFunc
	requestID string
}

// Capture the initiating tab before a potentially slow test. A later switch,
// restore, or manual model selection must win over the test result.
type studioModelTarget struct {
	tab        *WorkspaceTab
	generation uint64
}

func (a *App) studioActiveTarget() *studioModelTarget {
	a.mu.RLock()
	id := a.activeTabID
	a.mu.RUnlock()
	return a.studioTarget(id)
}

func (a *App) studioTarget(id string) *studioModelTarget {
	a.mu.RLock()
	defer a.mu.RUnlock()
	t := a.tabs[id]
	if t == nil || id != a.activeTabID || t.ReadOnly || t.closing || t.Scope == scopeAutomation ||
		t.pendingSubmitCount != 0 || t.runtimeReconfiguring || t.Ctrl == nil && (!t.draft || t.SessionPath != "") {
		return nil
	}
	return &studioModelTarget{t, t.runtimeGeneration}
}

type GatewayRequest struct {
	RequestID string   `json:"requestId"`
	Address   string   `json:"address"`
	Model     string   `json:"model"`
	Key       string   `json:"key"`
	TabID     string   `json:"tabId"`
	Default   bool     `json:"makeDefault"`
	Manual    bool     `json:"manual"`
	Enabled   []string `json:"enabled,omitempty"`
}

type GatewayConnection struct {
	Code      string `json:"code"`
	BaseURL   string `json:"baseUrl"`
	ElapsedMS int64  `json:"elapsedMs"`
	Reference string `json:"reference"`
	Applied   bool   `json:"applied"`
}

func (a *App) gatewayClient() (gatewayconnect.Client, error) {
	cfg, _, err := a.loadDesktopUserConfigForEdit()
	if err != nil {
		return gatewayconnect.Client{}, err
	}
	return gatewayconnect.Client{Network: cfg.NetworkProxySpec()}, nil
}

func (a *App) InspectGatewayModels(address, key string) gatewayconnect.Service {
	if qaEnabled() {
		return gatewayconnect.Service{Code: "disabled", Models: []gatewayconnect.Model{}}
	}
	client, err := a.gatewayClient()
	if err != nil {
		return gatewayconnect.Service{Code: "config", Models: []gatewayconnect.Model{}}
	}
	return client.Inspect(a.reqCtx(), address, key)
}

// A cancelled dialog cannot cancel the next dialog's transaction. After a
// successful probe, the save runs to completion and cannot be half-cancelled.
func (a *App) CancelGatewayCheck(id string) bool {
	s := &a.gatewaySetup
	s.mu.Lock()
	defer s.mu.Unlock()
	if id == "" || id != s.requestID || s.cancel == nil {
		return false
	}
	s.cancel()
	return true
}

func (a *App) ConnectGateway(in GatewayRequest) (out GatewayConnection) {
	if qaEnabled() {
		out.Code = "disabled"
		return
	}
	release, err := a.beginAppWork()
	if err != nil {
		out.Code = "busy"
		return
	}
	defer release()
	s := &a.gatewaySetup
	s.mu.Lock()
	if in.RequestID == "" || s.requestID != "" {
		s.mu.Unlock()
		out.Code = "busy"
		return
	}
	ctx, cancel := context.WithCancel(a.reqCtx())
	s.requestID, s.cancel = in.RequestID, cancel
	s.mu.Unlock()
	defer func() {
		cancel()
		s.mu.Lock()
		s.requestID, s.cancel = "", nil
		s.mu.Unlock()
	}()
	target := a.studioTarget(in.TabID)
	client, err := a.gatewayClient()
	if err != nil {
		out.Code = "config"
		return
	}
	probe := client.Probe
	if in.Manual {
		probe = client.ProbeManual
	}
	result := probe(ctx, in.Address, in.Key, in.Model)
	out.Code, out.ElapsedMS, out.BaseURL = result.Code, result.ElapsedMS, result.BaseURL
	s.mu.Lock()
	s.cancel = nil
	s.mu.Unlock()
	if ctx.Err() != nil {
		out.Code = "cancelled"
	}
	if out.Code != "" {
		return
	}
	key, _ := gatewayconnect.CleanKey(in.Key)
	for _, id := range in.Enabled {
		if !gatewayconnect.ValidModel(id) || studioKeyInValue(id, key) || strings.Contains(id, ",") {
			out.Code = "model"
			return
		}
	}
	out.Reference, err = a.saveStudioSelection(result, key, in.Default, in.Enabled)
	if err != nil {
		out.Code = "save"
		return
	}
	// Only the initiating, still-empty conversation follows a new connection.
	// A running tab, the privileged primary or a restored session keeps its pin.
	if target != nil && a.ctx != nil {
		tab := target.tab
		if e := a.applyTabModel(in.TabID, out.Reference, true, target); e == nil {
			a.mu.RLock()
			out.Applied = a.activeTabID == in.TabID && a.tabs[in.TabID] == tab && tab.model == out.Reference && tab.Ctrl != nil && tab.StartupErr == ""
			a.mu.RUnlock()
		}
	}
	return
}

// Only Studio-generated providers with the same endpoint AND credential can
// be extended. Never replace a manually configured provider or borrow its key.
func studioEntry(c *config.Config, r gatewayconnect.Check, key string, enabled []string) (config.ProviderEntry, bool, error) {
	u, err := url.Parse(r.BaseURL)
	if err != nil || u.Host == "" {
		return config.ProviderEntry{}, false, errors.New("invalid model service")
	}
	prefix := strings.ReplaceAll(u.Hostname(), ":", "-")
	direct := gatewayconnect.DirectRoute(u)
	if direct || !strings.Contains(prefix, ".") {
		prefix = "gateway"
	}
	if port := u.Port(); port != "" {
		prefix += "-" + port
	}
	var e config.ProviderEntry
	added := false
	for n := 1; ; n++ {
		name := prefix
		if n > 1 {
			name = fmt.Sprintf("%s-%d", prefix, n)
		}
		p, found := c.Provider(name)
		if !found {
			e = config.ProviderEntry{Name: name, Kind: "openai", BaseURL: r.BaseURL, NoProxy: direct, Keyless: key == ""}
			if key != "" {
				// A fresh reference keeps rollback independent of other credential slots.
				e.APIKeyEnv = e.NewGatewayAPIKeyEnv()
			}
			added = true
			break
		}
		if p.Kind == "openai" && p.BaseURL == r.BaseURL && p.NoProxy == direct && p.ModelsURL == "" && p.BalanceURL == "" &&
			(key == "" && p.Keyless && p.APIKeyEnv == "" || key != "" && !p.Keyless && config.IsGatewayProviderKey(p.APIKeyEnv) && p.APIKey() == key) {
			e = *p
			break
		}
	}
	ids := []string{r.Model}
	ids = append(ids, e.ChatModelList()...)
	// Discovery supplies metadata, not permission to enable the entire catalog.
	// A previously connected source keeps its existing models.
	ids = append(ids, enabled...)
	e.Models = uniqueStrings(ids)
	e.Model, e.Default = "", r.Model
	if len(e.Models) == 1 {
		e.Model, e.Models, e.Default = r.Model, nil, ""
	}
	return e, added, nil
}

// Called after the user config is durable, before releasing configWriteMu.
func (a *App) rememberStudioDefault(ref string) {
	a.mu.Lock()
	defer a.mu.Unlock()
	a.recentPrefs.Model, a.recentPrefs.Effort, a.recentPrefs.UseDefault = ref, nil, true
	if a.ctx != nil {
		a.saveTabsLocked()
	}
}

func (a *App) saveStudioModel(r gatewayconnect.Check, key string, makeDefault bool) (string, error) {
	return a.saveStudioSelection(r, key, makeDefault, nil)
}

func (a *App) saveStudioSelection(r gatewayconnect.Check, key string, makeDefault bool, enabled []string) (string, error) {
	var e config.ProviderEntry
	var restoreCredential func() error
	var ref string
	a.configWriteMu.Lock()
	defer a.configWriteMu.Unlock()
	cfg, path, err := a.loadDesktopUserConfigForEdit()
	if err != nil {
		return "", err
	}
	e, added, err := studioEntry(cfg, r, key, enabled)
	if err != nil {
		return "", err
	}
	if err := cfg.UpsertProvider(e); err != nil {
		return "", err
	}
	addProviderAccess(cfg, e.Name)
	ref = e.Name + "/" + r.Model
	if makeDefault {
		if err = cfg.SetDefaultModel(ref); err != nil {
			return "", err
		}
	}
	cfg.Desktop.OnboardingCompleted = true
	if added && key != "" {
		if err = validateCredentialEdit(credentialsPath(), e.APIKeyEnv, key); err != nil {
			return "", err
		}
		restoreCredential, err = qaFileRollback(credentialsPath())
		if err != nil {
			return "", err
		}
		if err = upsertDotEnv(e.APIKeyEnv, key); err != nil {
			return "", err
		}
	}
	if err = cfg.SaveTo(path); err != nil {
		if restoreCredential != nil {
			err = errors.Join(err, restoreCredential())
		}
		return "", err
	}
	if makeDefault {
		a.rememberStudioDefault(ref)
	}
	// Persist only the selected model's declared constraints. A working tool
	// round trip is not evidence of image or schema support.
	e.Model = r.Model
	known := modelmeta.MetadataFromDiscovery(&e, 0, "", modelmeta.Status(nil), modelmeta.Status(nil), modelmeta.Status(nil), nil)
	for _, item := range r.Catalog {
		if item.ID == r.Model {
			known = modelmeta.MetadataFromDiscovery(&e, item.ContextWindow, item.ContextReason, modelmeta.Status(item.Vision), modelmeta.Status(item.ToolUse), modelmeta.Status(item.StructuredOutput), item.Pricing)
			break
		}
	}
	known.ToolUse = modelmeta.CapabilitySupported
	_ = modelmeta.Load("").Put(known)
	return ref, nil
}

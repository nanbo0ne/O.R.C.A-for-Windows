package main

import (
	"bytes"
	"context"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/nanbo0ne/O.R.C.A-for-Windows/internal/agent"
	"github.com/nanbo0ne/O.R.C.A-for-Windows/internal/config"
	"github.com/nanbo0ne/O.R.C.A-for-Windows/internal/gatewayconnect"
	"github.com/nanbo0ne/O.R.C.A-for-Windows/internal/modelmeta"
	"github.com/nanbo0ne/O.R.C.A-for-Windows/internal/provider"
)

const (
	studioTestModel = "fixture/chat:local"
	studioTestKey   = "synthetic-local-token"
	studioTestCall  = "fixture-call-id"
	studioTestEcho  = "private-error-detail"
)

// Enter the actual portable profile in a child with no inherited credentials.
// Never call startup: only test-owned listeners are used.
func studioLocalProfile(t *testing.T) bool {
	t.Helper()
	if !studioPreviewFixture(t) {
		return false
	}
	dir := t.TempDir()
	t.Chdir(dir)
	channel = studioPreviewChannel
	if err := initializeStudioPreviewAt(dir); err != nil {
		t.Fatal(err)
	}
	for _, path := range studioLocalStatePaths() {
		if rel, err := filepath.Rel(filepath.Join(dir, studioPreviewData), path); err != nil || !filepath.IsLocal(rel) {
			t.Fatal("test state escaped the disposable Studio profile")
		}
	}
	return true
}

func studioLocalStatePaths() []string {
	return []string{config.UserConfigPath(), credentialsPath(), modelmeta.DefaultPath(), filepath.Join(desktopConfigDir(), tabsFileName)}
}

func studioLocalTab(t *testing.T, id string) *WorkspaceTab {
	t.Helper()
	tab := &WorkspaceTab{
		ID: id, Scope: "project", WorkspaceRoot: t.TempDir(), draft: true,
		disabledMCP: map[string]ServerView{"codegraph": {}},
	}
	t.Cleanup(func() {
		if tab.Ctrl != nil {
			tab.Ctrl.Close()
		}
	})
	return tab
}

func studioLocalDraft(t *testing.T) (*App, *WorkspaceTab) {
	t.Helper()
	tab := studioLocalTab(t, "draft")
	a := &App{
		ctx: t.Context(), readyHook: func() {}, sessionGate: newSessionExecutionGate(),
		tabs: map[string]*WorkspaceTab{tab.ID: tab}, tabOrder: []string{tab.ID}, activeTabID: tab.ID,
	}
	return a, tab
}

func TestStudioBackgroundTimeoutPreference(t *testing.T) {
	if !studioLocalProfile(t) {
		return
	}
	a, tab := studioLocalDraft(t)
	if got := a.StudioBackgroundTimeout(); got != 7200 {
		t.Fatalf("initial limit = %d", got)
	}
	for _, n := range []int{1, 86400, 1801} {
		if err := a.SetStudioBackgroundTimeout(n); err != nil {
			t.Fatal(err)
		}
		if got := a.StudioBackgroundTimeout(); got != n {
			t.Fatalf("stored limit = %d, want %d", got, n)
		}
	}
	for _, n := range []int{-1, 0, 86401} {
		if err := a.SetStudioBackgroundTimeout(n); err == nil {
			t.Fatalf("invalid limit accepted: %d", n)
		}
	}
	if got := new(App).StudioBackgroundTimeout(); got != 1801 || tab.Ctrl != nil || !tab.draft {
		t.Fatalf("stored limit = %d; editing must preserve the draft", got)
	}
}

func studioLocalPrivate(t *testing.T, value any) {
	t.Helper()
	wire, err := json.Marshal(value)
	if err != nil {
		t.Fatal(err)
	}
	for _, marker := range []string{studioTestKey, studioTestEcho, studioTestCall} {
		if bytes.Contains(wire, []byte(marker)) {
			t.Errorf("%T leaked a credential, error body or tool call", value)
		}
	}
}

type studioLocalStep struct {
	route string
	key   string
	reply http.HandlerFunc
}

const (
	studioListRoute = "GET /v1/models"
	studioChatRoute = "POST /v1/chat/completions"
)

func studioLocalServer(t *testing.T, steps ...studioLocalStep) string {
	t.Helper()
	var calls atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		i := int(calls.Add(1)) - 1
		if i >= len(steps) || r.Method+" "+r.RequestURI != steps[i].route {
			t.Errorf("unexpected local request #%d", i+1)
			w.WriteHeader(http.StatusBadRequest)
			return
		}
		var auth []string
		if steps[i].key != "" {
			auth = []string{"Bearer " + steps[i].key}
		}
		if !slices.Equal(r.Header.Values("Authorization"), auth) || r.Header.Get("Cookie") != "" ||
			r.Header.Get("Proxy-Authorization") != "" || r.Header.Get("X-Api-Key") != "" {
			t.Errorf("wrong credential on local request #%d", i+1)
			w.WriteHeader(http.StatusUnauthorized)
			return
		}
		steps[i].reply(w, r)
	}))
	t.Cleanup(func() {
		srv.Close()
		if n := int(calls.Load()); n != len(steps) {
			t.Errorf("got %d requests, want %d", n, len(steps))
		}
	})
	return srv.URL
}

func studioLocalList(key string) studioLocalStep {
	return studioLocalStep{studioListRoute, key, func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		fmt.Fprint(w, `{"data":[{"id":"other-chat"},{"id":"`+studioTestModel+`","context_length":16384,"capabilities":{"tools":true,"vision":false}},{"id":"other-chat"},{"id":"text-embedding-test"}]}`)
	}}
}

func studioLocalDelta(w http.ResponseWriter, delta string) {
	w.Header().Set("Content-Type", "text/event-stream")
	fmt.Fprintf(w, "data: {\"choices\":[{\"delta\":%s}]}\n\ndata: [DONE]\n\n", delta)
}

// Echo only the receipt actually returned by the desktop, never a fixed success.
func studioLocalProbe(t *testing.T, key string) []studioLocalStep {
	steps := []studioLocalStep{studioLocalList(key)}
	for _, round := range []int{1, 2} {
		steps = append(steps, studioLocalStep{studioChatRoute, key, func(w http.ResponseWriter, r *http.Request) {
			var req struct {
				Model    string
				Stream   bool
				Tools    []struct{ Function struct{ Name string } }
				Messages []struct {
					Role, Content string
					ToolCallID    string `json:"tool_call_id"`
					ToolCalls     []struct {
						ID       string
						Function struct{ Name, Arguments string }
					} `json:"tool_calls"`
				}
			}
			body, err := io.ReadAll(r.Body)
			if err != nil || json.Unmarshal(body, &req) != nil || bytes.Contains(body, []byte(studioTestKey)) ||
				bytes.Contains(body, []byte("synthetic pinned conversation")) || bytes.Contains(body, []byte("synthetic-cloud-only")) ||
				!req.Stream || req.Model != studioTestModel || len(req.Tools) != 1 || req.Tools[0].Function.Name != "studio_check" ||
				len(req.Messages) != 2*round-1 || req.Messages[0].Role != "user" {
				t.Errorf("invalid or non-isolated probe round %d", round)
				w.WriteHeader(http.StatusBadRequest)
				return
			}
			const args = `{"label":"ready"}`
			if round == 1 {
				studioLocalDelta(w, fmt.Sprintf(`{"tool_calls":[{"index":0,"id":%q,"type":"function","function":{"name":"studio_check","arguments":%q}}]}`, studioTestCall, args))
				return
			}
			call, tool := req.Messages[1], req.Messages[2]
			receipt, err := hex.DecodeString(tool.Content)
			if call.Role != "assistant" || len(call.ToolCalls) != 1 || call.ToolCalls[0].ID != studioTestCall ||
				call.ToolCalls[0].Function.Name != "studio_check" || call.ToolCalls[0].Function.Arguments != args ||
				tool.Role != "tool" || tool.ToolCallID != studioTestCall || err != nil || len(receipt) != 5 {
				t.Error("probe did not pair the tool call with its fresh receipt")
				w.WriteHeader(http.StatusBadRequest)
				return
			}
			studioLocalDelta(w, fmt.Sprintf(`{"content":%q}`, tool.Content))
		}})
	}
	return steps
}

func TestStudioGatewayChatOnlyCredential(t *testing.T) {
	if !studioLocalProfile(t) {
		return
	}
	a, tab := studioLocalDraft(t)
	// The normal fixture starts with a catalog GET. A chat-only credential
	// must be used for exactly the two POSTs, without trying that GET.
	base := studioLocalServer(t, studioLocalProbe(t, studioTestKey)[1:]...)
	out := a.ConnectGateway(GatewayRequest{RequestID: "manual", Address: base + "/v1/chat/completions",
		Model: studioTestModel, Key: "Authorization: Bearer " + studioTestKey, Manual: true, Default: true, TabID: tab.ID})
	if out.Code != "" || !out.Applied || tab.Ctrl == nil || tab.model != out.Reference {
		t.Fatalf("manual failed: code=%s applied=%t", out.Code, out.Applied)
	}
	tab.Ctrl.Close()
	tab.Ctrl = nil
}

func TestStudioGatewayDottedHostsWithSharedModelID(t *testing.T) {
	if !studioLocalProfile(t) {
		return
	}
	a, tab := studioLocalDraft(t)
	const model = "org/lens-main"
	add := func(address, token string, useDefault bool) string {
		t.Helper()
		ref, err := a.saveStudioModel(gatewayconnect.Check{BaseURL: address, Model: model}, token, useDefault)
		if err != nil || !strings.HasSuffix(ref, "/"+model) {
			t.Fatalf("quick config: %v", err)
		}
		return ref
	}
	const teamA = "https://relay.example/team-a/v1"
	const teamB = "https://relay.example/team-b/v1"
	first := add(teamA, studioTestKey, true)
	second := add(teamB, studioTestKey, false)
	third := add(teamA, "other-synthetic-key", false)
	if first == second || first == third || second == third || first != add(teamA, studioTestKey, true) {
		t.Fatal("credentials or identical display IDs merged across sources")
	}
	load := func() *config.Config {
		t.Helper()
		cfg, err := config.LoadForRoot(tab.WorkspaceRoot)
		if err != nil || cfg.DefaultModel != first || cfg.Validate(first) != nil {
			t.Fatal("wrong default on reload")
		}
		return cfg
	}
	cfg := load()
	e, ok := cfg.ResolveExactModel(first)
	if !ok || e.Model != model || e.BaseURL != teamA || e.NoProxy || e.APIKey() != studioTestKey {
		t.Fatal("wrong first provider on reload")
	}
	moved := *e
	moved.BaseURL = teamB
	if moved.Configured() || moved.APIKey() != "" {
		t.Fatal("changing the destination silently authorized a different team")
	}
	p, ok := cfg.Provider(e.Name)
	if !ok {
		t.Fatal("quick entry missing")
	}
	form := providerViewFromEntry(*p, true, true)
	form.StudioDraft = &StudioProviderDraft{Key: "rotated-synthetic-key"}
	if err := a.saveStudioProvider(form); err != nil {
		t.Fatalf("edit quick entry: %v", err)
	}
	cfg = load()
	for _, c := range []struct{ ref, url, key string }{{first, teamA, "rotated-synthetic-key"}, {second, teamB, studioTestKey}, {third, teamA, "other-synthetic-key"}} {
		got, ok := cfg.ResolveExactModel(c.ref)
		if !ok || got.Model != model || got.BaseURL != c.url || got.APIKey() != c.key {
			t.Fatal("rotated credential affected the wrong source")
		}
	}
}

func TestStudioGatewayFirstRunKeyless(t *testing.T) {
	studioLocalFirstRun(t, "")
}

func TestStudioGatewayFirstRunAuthenticated(t *testing.T) {
	studioLocalFirstRun(t, studioTestKey)
}

func studioLocalFirstRun(t *testing.T, key string) {
	t.Helper()
	if !studioLocalProfile(t) {
		return
	}
	a, tab := studioLocalDraft(t)
	if a.account != nil || len(a.Models()) != 0 || a.GetOnboardingState().Completed {
		t.Fatal("new profile already has an account, model or completed onboarding")
	}
	steps := append([]studioLocalStep{studioLocalList(key)}, studioLocalProbe(t, key)...)
	steps = append(steps, studioLocalStep{studioChatRoute, key, func(w http.ResponseWriter, r *http.Request) {
		var req struct {
			Model    string
			Messages []struct{ Role, Content string }
		}
		if json.NewDecoder(r.Body).Decode(&req) != nil || req.Model != studioTestModel || len(req.Messages) == 0 ||
			req.Messages[len(req.Messages)-1].Role != "user" || req.Messages[len(req.Messages)-1].Content != "synthetic question" {
			t.Error("reloaded provider did not send the expected ordinary chat")
		}
		studioLocalDelta(w, `{"content":"synthetic reply"}`)
	}})
	base := studioLocalServer(t, steps...)
	address := base + "/v1/chat/completions"
	token := key
	if key != "" {
		token = " Bearer " + key + " "
	}
	list := a.InspectGatewayModels(address, token)
	studioLocalPrivate(t, list)
	var selected string
	var other bool
	for _, m := range list.Models {
		if m.ID == studioTestModel && m.Context == 16384 && m.Tools != nil && *m.Tools {
			selected = m.ID
		}
		other = other || m.ID == "other-chat"
	}
	if list.Code != "" || list.BaseURL != base+"/v1" || len(list.Models) != 2 || !other || selected == "" {
		t.Fatalf("unexpected model list: code=%q count=%d", list.Code, len(list.Models))
	}
	for _, path := range studioLocalStatePaths() {
		if _, err := os.Stat(path); !os.IsNotExist(err) {
			t.Fatal("catalog inspection alone persisted state")
		}
	}
	out := a.ConnectGateway(GatewayRequest{
		RequestID: "first", Address: address, Model: selected, Key: token, Default: true, TabID: tab.ID,
		Enabled: []string{"other-chat"},
	})
	studioLocalPrivate(t, out)
	if out.Code != "" || out.BaseURL != list.BaseURL || out.Reference == "" || !out.Applied ||
		!tab.Ready || tab.Ctrl == nil || tab.model != out.Reference || tab.StartupErr != "" {
		t.Fatalf("first connection failed: code=%q applied=%t ready=%t", out.Code, out.Applied, tab.Ready)
	}
	tab.Ctrl.Close()
	tab.Ctrl = nil
	studioLocalReload(t, out.Reference, base+"/v1", key)
}

func studioLocalReload(t *testing.T, ref, base, key string) {
	t.Helper()
	a, tab := studioLocalDraft(t)
	cfg, err := config.LoadForRoot(tab.WorkspaceRoot)
	if err != nil || cfg.DefaultModel != ref || !cfg.Desktop.OnboardingCompleted || a.NeedsOnboarding() {
		t.Fatal("first-run state or default did not survive reload")
	}
	if cfg.Validate(ref) != nil {
		t.Fatal("reloaded default was not usable at startup")
	}
	entry, ok := cfg.ResolveExactModel(ref)
	if !ok || entry.Kind != "openai" || entry.BaseURL != base || entry.Model != studioTestModel ||
		!entry.NoProxy || !entry.Configured() || entry.Keyless != (key == "") || entry.APIKey() != key ||
		!slices.Contains(cfg.Desktop.ProviderAccess, entry.Name) {
		t.Fatal("reloaded source, access or authentication changed")
	}
	if key == "" {
		if _, err := os.Stat(credentialsPath()); !os.IsNotExist(err) || entry.APIKeyEnv != "" {
			t.Fatal("keyless model acquired a credential")
		}
	} else {
		if _, exported := os.LookupEnv(entry.APIKeyEnv); exported || !studioGatewayCredential(entry.APIKeyEnv) {
			t.Fatal("credential is not confined to its Studio slot")
		}
		for _, path := range []string{config.UserConfigPath(), modelmeta.DefaultPath()} {
			body, err := os.ReadFile(path)
			if err != nil || bytes.Contains(body, []byte(key)) {
				t.Fatal("missing state or plaintext credential outside the credential store")
			}
		}
	}
	models := a.Models()
	studioLocalPrivate(t, models)
	refs := modelRefsFromView(models)
	if len(models) != 2 || !refs[ref] || !refs[entry.Name+"/other-chat"] {
		t.Fatal("picker lost a model or included a non-chat model")
	}
	for _, m := range models {
		if m.Ref == ref && (!m.ContextWindowConfirmed || m.ContextWindow != 16384 ||
			m.ToolUse != modelmeta.CapabilitySupported || m.Vision != modelmeta.CapabilityUnsupported ||
			m.StructuredOutput != modelmeta.CapabilityUnknown) {
			t.Fatal("selected model lost its context or acquired unsupported capabilities")
		}
		if m.Ref != ref && (m.ContextWindowConfirmed || m.ToolUse == modelmeta.CapabilitySupported) {
			t.Fatal("untested catalog sibling inherited the selected model's probe")
		}
	}
	// Boot a new tab without passing a model or key, so only persisted state
	// can route this ordinary turn back to the expected test listener.
	a.buildTabController(tab)
	if !tab.Ready || tab.Ctrl == nil || tab.model != ref || tab.StartupErr != "" {
		t.Fatal("new controller did not boot the saved selection")
	}
	ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
	defer cancel()
	if err := a.SubmitToTab(tab.ID, "synthetic question"); err != nil || tab.Ctrl.WaitIdle(ctx) != nil {
		t.Fatal("reloaded tab did not complete a turn")
	}
	history := tab.Ctrl.History()
	if len(history) == 0 || history[len(history)-1].Role != provider.RoleAssistant || history[len(history)-1].Content != "synthetic reply" {
		t.Fatal("reloaded tab did not retain the synthetic reply")
	}
}

func TestStudioGatewayDistinctSourcesKeepSession(t *testing.T) {
	if !studioLocalProfile(t) {
		return
	}
	a, tab := studioLocalDraft(t)
	first := studioLocalServer(t, studioLocalProbe(t, "")...)
	steps := append(studioLocalProbe(t, studioTestKey), studioLocalProbe(t, studioTestKey)...)
	second := studioLocalServer(t, append(steps, studioLocalProbe(t, "")...)...)

	// Occupy the first generated name with an unrelated, manually configured cloud.
	cloud := config.ProviderEntry{
		Name: "gateway-" + strings.TrimPrefix(first, "http://127.0.0.1:"), Kind: "openai",
		BaseURL: "https://fixture.invalid/v1", APIKeyEnv: "STUDIO_FAKE_CLOUD", Model: studioTestModel,
	}
	cloudRef := cloud.Name + "/" + studioTestModel
	cfg := config.LoadForEdit(config.UserConfigPath())
	cfg.Providers = []config.ProviderEntry{cloud}
	cfg.DefaultModel = cloudRef
	cfg.Desktop.ProviderAccess = []string{cloud.Name}
	if err := cfg.SaveTo(config.UserConfigPath()); err != nil {
		t.Fatal(err)
	}
	if err := upsertDotEnv(cloud.APIKeyEnv, "synthetic-cloud-only"); err != nil {
		t.Fatal(err)
	}
	connect := func(id, base, key string, makeDefault, apply bool) string {
		t.Helper()
		out := a.ConnectGateway(GatewayRequest{
			RequestID: id, Address: base, Model: studioTestModel, Key: key, TabID: tab.ID, Default: makeDefault,
		})
		studioLocalPrivate(t, out)
		if out.Code != "" || out.Reference == "" || out.Applied != apply {
			t.Fatalf("%s: code=%q applied=%t", id, out.Code, out.Applied)
		}
		return out.Reference
	}
	pinned := connect("first", first, "", false, true)
	if got := config.LoadForEdit(config.UserConfigPath()).DefaultModel; got != cloudRef {
		t.Fatal("adding a non-default source changed the cloud default")
	}
	ctrl := tab.Ctrl
	session := agent.NewSession("")
	session.Add(provider.Message{Role: provider.RoleUser, Content: "synthetic pinned conversation"})
	path := ctrl.SessionPath()
	ctrl.Resume(session, path)
	if !ctrl.HasConversationContent() {
		t.Fatal("missing synthetic conversation")
	}
	keyed := connect("second", second, studioTestKey, true, false)
	if again := connect("repeat", second, studioTestKey, false, false); again != keyed {
		t.Fatal("reconnecting the same endpoint and credential duplicated the source")
	}
	anonymous := connect("anonymous", second, "", false, false)
	if tab.Ctrl != ctrl || tab.model != pinned || ctrl.SessionPath() != path || !ctrl.HasConversationContent() {
		t.Fatal("changing the default replaced the existing conversation")
	}
	cfg, err := config.LoadForRoot(tab.WorkspaceRoot)
	if err != nil || cfg.DefaultModel != keyed {
		t.Fatal("selected default did not survive subsequent connections")
	}
	saved := loadTabsFile()
	if len(saved.Tabs) != 1 || saved.Tabs[0].Model != pinned || saved.Tabs[0].SessionPath != path {
		t.Fatal("persisted tab no longer points to its original model and conversation")
	}
	reopened := &App{recentPrefs: saved.RecentConversationPrefs}
	next := &WorkspaceTab{Scope: "project"}
	reopened.applyRecentPrefsToNewTabLocked(next)
	if selected, err := reopened.startupTabModel(cfg, next.model); err != nil || selected != keyed {
		t.Fatal("new conversation inherited the old pin instead of the new default")
	}
	models := a.ModelsForTab(tab.ID)
	refs := modelRefsFromView(models)
	for _, src := range []struct{ ref, base, key string }{
		{cloudRef, cloud.BaseURL, "synthetic-cloud-only"},
		{pinned, first + "/v1", ""},
		{keyed, second + "/v1", studioTestKey},
		{anonymous, second + "/v1", ""},
	} {
		p, ok := a.resolveDesktopModel(cfg, src.ref)
		if !ok || !refs[src.ref] || p.Model != studioTestModel || p.BaseURL != src.base || p.APIKey() != src.key ||
			!p.Configured() || !slices.Contains(cfg.Desktop.ProviderAccess, p.Name) {
			t.Fatal("same-ID source lost its endpoint, access, credential or picker entry")
		}
	}
	for _, m := range models {
		if m.Current != (m.Ref == pinned) {
			t.Fatal("picker marked a different source current")
		}
	}
	if _, ok := a.resolveDesktopModel(cfg, studioTestModel); ok {
		t.Fatal("ambiguous bare model ID unexpectedly resolved")
	}
}

// Compare both existence and exact bytes, including the synthetic credentials
// file. Do not print either side of a mismatch.
func studioLocalUnchanged(t *testing.T) func() {
	t.Helper()
	before := map[string][]byte{}
	for _, path := range studioLocalStatePaths() {
		data, err := os.ReadFile(path)
		if err != nil && !os.IsNotExist(err) {
			t.Fatal(err)
		}
		before[path] = data
	}
	return func() {
		t.Helper()
		for path, data := range before {
			got, err := os.ReadFile(path)
			if data == nil && os.IsNotExist(err) {
				continue
			}
			if data == nil && err == nil {
				t.Errorf("unsuccessful connection created %s (%d bytes)", filepath.Base(path), len(got))
			} else if err != nil || !bytes.Equal(data, got) {
				t.Errorf("unsuccessful connection modified %s", filepath.Base(path))
			}
		}
	}
}

func studioLocalReject(t *testing.T, a *App, tab *WorkspaceTab, req GatewayRequest, code string) {
	t.Helper()
	unchanged := studioLocalUnchanged(t)
	req.TabID, req.Default = tab.ID, true
	out := a.ConnectGateway(req)
	studioLocalPrivate(t, out)
	if out.Code != code || out.Reference != "" || out.Applied || tab.Ctrl != nil || tab.model != "" {
		t.Errorf("%s: got code=%q applied=%t, want %q and no selection", req.RequestID, out.Code, out.Applied, code)
	}
	unchanged()
}

func TestStudioGatewayRejectsWithoutSaving(t *testing.T) {
	if !studioLocalProfile(t) {
		return
	}
	a, tab := studioLocalDraft(t)
	base := studioLocalServer(t)
	for _, tc := range []struct{ id, address, key, model, code string }{
		{"", base, "", studioTestModel, "busy"},
		{"query", base + "?token=" + studioTestKey, studioTestKey, studioTestModel, "address"},
		{"path", base + "/" + studioTestKey, studioTestKey, studioTestModel, "key"},
		{"key", base, studioTestKey + "\r\nInjected: x", studioTestModel, "key"},
		{"empty", base, studioTestKey, "", "model"},
		{"embedding", base, "", "text-embedding-test", "model"},
		{"echo", base, studioTestKey, "chat-" + studioTestKey, "model"},
	} {
		studioLocalReject(t, a, tab, GatewayRequest{RequestID: tc.id, Address: tc.address, Key: tc.key, Model: tc.model}, tc.code)
	}

	denied := func(w http.ResponseWriter, _ *http.Request) {
		http.Error(w, studioTestEcho+" "+studioTestKey, http.StatusUnauthorized)
	}
	unauthorized := studioLocalServer(t, studioLocalStep{studioListRoute, studioTestKey, denied})
	unchanged := studioLocalUnchanged(t)
	list := a.InspectGatewayModels(unauthorized, studioTestKey)
	studioLocalPrivate(t, list)
	if list.Code != "auth" || len(list.Models) != 0 {
		t.Fatal("catalog did not report an authentication failure")
	}
	unchanged()
	invalidReply := func(w http.ResponseWriter, _ *http.Request) {
		studioLocalDelta(w, `{"content":"`+studioTestEcho+" "+studioTestKey+`"}`)
	}
	for _, tc := range []struct {
		id, code string
		step     int
		reply    http.HandlerFunc
	}{
		{"catalog-denied", "auth", 0, denied},
		{"chat-denied", "auth", 1, denied},
		{"no-tool", "tools", 1, invalidReply},
		{"wrong-receipt", "receipt", 2, invalidReply},
	} {
		steps := studioLocalProbe(t, studioTestKey)[:tc.step+1]
		steps[tc.step].reply = tc.reply
		address := studioLocalServer(t, steps...)
		studioLocalReject(t, a, tab, GatewayRequest{RequestID: tc.id, Address: address, Key: studioTestKey, Model: studioTestModel}, tc.code)
	}
}

func TestStudioGatewayReadOnlySaveRollback(t *testing.T) {
	if !studioLocalProfile(t) {
		return
	}
	a, tab := studioLocalDraft(t)
	// A valid but read-only Windows config fails at publication, after the
	// probe and credential staging. Cover both an absent file and one in use.
	path := config.UserConfigPath()
	if err := config.LoadForEdit(path).SaveTo(path); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(path, 0400); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if err := os.Chmod(path, 0600); err != nil {
			t.Error(err)
		}
	})
	probes := append(studioLocalProbe(t, studioTestKey), studioLocalProbe(t, studioTestKey)...)
	save := studioLocalServer(t, probes...)
	req := GatewayRequest{RequestID: "save-empty", Address: save, Key: studioTestKey, Model: studioTestModel}
	studioLocalReject(t, a, tab, req, "save")
	if err := upsertDotEnv("STUDIO_FAKE_CLOUD", "synthetic-cloud-only"); err != nil {
		t.Fatal(err)
	}
	req.RequestID = "save-existing"
	studioLocalReject(t, a, tab, req, "save")
	entries, err := os.ReadDir(filepath.Dir(path))
	if err != nil {
		t.Fatal(err)
	}
	var staged int
	for _, e := range entries {
		if strings.HasSuffix(e.Name(), ".toml.tmp") {
			staged++
		}
	}
	if staged != 0 {
		t.Errorf("failed publication left %d staged config files", staged)
	}
}

func TestStudioGatewayFirstSaveRollback(t *testing.T) {
	if !studioLocalProfile(t) {
		return
	}
	a, tab := studioLocalDraft(t)
	if err := os.WriteFile(config.UserConfigPath(), []byte("invalid = ["), 0600); err != nil {
		t.Fatal(err)
	}
	base := studioLocalServer(t, studioLocalProbe(t, studioTestKey)...)
	studioLocalReject(t, a, tab, GatewayRequest{RequestID: "first-save", Address: base, Key: studioTestKey, Model: studioTestModel}, "save")
}

func TestStudioGatewayCancelAndRetry(t *testing.T) {
	if !studioLocalProfile(t) {
		return
	}
	a, tab := studioLocalDraft(t)
	ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
	defer cancel()
	a.ctx = ctx
	waiting := make(chan struct{})
	steps := studioLocalProbe(t, studioTestKey)
	steps[2].reply = func(w http.ResponseWriter, r *http.Request) {
		io.Copy(io.Discard, r.Body)
		w.WriteHeader(http.StatusOK)
		w.(http.Flusher).Flush()
		close(waiting)
		select {
		case <-r.Context().Done():
		case <-ctx.Done():
			t.Error("cancelling did not interrupt the in-flight response")
		}
	}
	retry := studioLocalProbe(t, studioTestKey)
	list := retry[0].reply
	retry[0].reply = func(w http.ResponseWriter, r *http.Request) {
		if a.CancelGatewayCheck("first") {
			t.Error("stale dialog cancelled the retry")
		}
		list(w, r)
	}
	base := studioLocalServer(t, append(steps, retry...)...)
	connect := func(id string) GatewayConnection {
		return a.ConnectGateway(GatewayRequest{
			RequestID: id, Address: base, Key: studioTestKey, Model: studioTestModel, Default: true, TabID: tab.ID,
		})
	}
	unchanged := studioLocalUnchanged(t)
	result := make(chan GatewayConnection, 1)
	go func() { result <- connect("first") }()
	select {
	case <-waiting:
	case <-ctx.Done():
		t.Fatal("probe did not reach the receipt round")
	}
	if busy := connect("concurrent"); busy.Code != "busy" || busy.Reference != "" || busy.Applied {
		t.Error("concurrent connection was not rejected")
	}
	if a.CancelGatewayCheck("") || a.CancelGatewayCheck("other") || !a.CancelGatewayCheck("first") {
		t.Error("cancellation did not honor request ownership")
	}
	out := <-result
	studioLocalPrivate(t, out)
	if out.Code != "cancelled" || out.Reference != "" || out.Applied || tab.Ctrl != nil || a.CancelGatewayCheck("first") {
		t.Fatal("cancelled probe committed a selection or remained active")
	}
	unchanged()
	if got := connect("retry"); got.Code != "" || !got.Applied || tab.model != got.Reference || a.CancelGatewayCheck("retry") {
		t.Fatal("cancelled probe blocked or contaminated retry")
	}
}

func TestStudioGatewaySwitchTabDuringProbe(t *testing.T) {
	if !studioLocalProfile(t) {
		return
	}
	a, draft := studioLocalDraft(t)
	other := studioLocalTab(t, "other")
	a.tabs[other.ID] = other
	a.tabOrder = append(a.tabOrder, other.ID)
	steps := studioLocalProbe(t, "")
	receipt := steps[2].reply
	steps[2].reply = func(w http.ResponseWriter, r *http.Request) {
		a.mu.Lock()
		a.activeTabID = other.ID
		a.mu.Unlock()
		receipt(w, r)
	}
	base := studioLocalServer(t, append(steps, studioLocalProbe(t, "")...)...)
	req := GatewayRequest{RequestID: "switch", Address: base, Model: studioTestModel, Default: true, TabID: draft.ID}
	out := a.ConnectGateway(req)
	if out.Code != "" || out.Reference == "" || out.Applied || a.activeTabID != other.ID ||
		draft.Ctrl != nil || other.Ctrl != nil || draft.model != "" || other.model != "" {
		t.Fatal("a late probe captured the old or newly active draft")
	}

	// A restored conversation can still be waiting for its controller.
	other.draft = false
	other.SessionPath = filepath.Join(other.WorkspaceRoot, "synthetic.jsonl")
	other.model = "offline/" + studioTestModel
	req.RequestID, req.TabID = "restore", other.ID
	if models := a.Models(); len(models) != 1 || models[0].Ref != out.Reference {
		t.Fatal("a discovered but unselected model was enabled")
	}
	req.Enabled = []string{"other-chat"}
	if got := a.ConnectGateway(req); got.Code != "" || got.Reference != out.Reference || got.Applied ||
		other.Ctrl != nil || other.model != "offline/"+studioTestModel || other.SessionPath != filepath.Join(other.WorkspaceRoot, "synthetic.jsonl") {
		t.Fatal("connection replaced an offline conversation's pin")
	}

	// Even with the very same active draft, a later manual selection wins.
	a.activeTabID = draft.ID
	source, _, _ := strings.Cut(out.Reference, "/")
	manual := source + "/other-chat"
	next := studioLocalProbe(t, "")
	respond := next[2].reply
	next[2].reply = func(w http.ResponseWriter, r *http.Request) {
		if err := a.SetModelForTab(draft.ID, manual); err != nil {
			t.Error("manual selection failed during the probe")
		}
		respond(w, r)
	}
	req.RequestID, req.TabID, req.Address = "manual", draft.ID, studioLocalServer(t, next...)
	got := a.ConnectGateway(req)
	a.mu.RLock()
	defer a.mu.RUnlock()
	if got.Code != "" || got.Applied || got.Reference == "" || draft.Ctrl == nil || draft.model != manual {
		t.Fatal("late probe displaced a newer manual selection")
	}
}

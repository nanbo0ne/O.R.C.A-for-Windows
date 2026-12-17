package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"math"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"

	"github.com/nanbo0ne/O.R.C.A-for-Windows/internal/agent"
	"github.com/nanbo0ne/O.R.C.A-for-Windows/internal/config"
	"github.com/nanbo0ne/O.R.C.A-for-Windows/internal/control"
	"github.com/nanbo0ne/O.R.C.A-for-Windows/internal/provider"
)

const whaleTestBase = "https://router.aichat.diy/v1"
const whaleTestServer = "request:00000000-0000-4000-8000-000000000001"
const whaleTestWallet = `{"view":"relay-v1","currency":"CNY","key_group_id":3,"balance":{"currency":"CNY","scale":1000000,"balance":9007199254740993,"held":200000,"available":9007199254540993,"gift_balance":800000,"gift_held":100000,"gift_available":700000,"billing_exempt":false},"gift_scopes":[{"group_ids":[3,8,3],"available_micros":400000},{"group_ids":[8],"available_micros":300000}]}`

func whaleInt(n int64) *int64 { return &n }
func whaleReceiptPayload(status string) string {
	r := `{"request_id":"` + whaleTestServer + `","status":"` + status + `"`
	if status == "settled" {
		r += `,"settled_micros":120,"cash_cost_micros":40,"gift_cost_micros":80`
	}
	return strings.TrimSuffix(whaleTestWallet, "}") + `,"receipt":` + r + `}}`
}

func TestWhaleWalletProtocolExactAndScopes(t *testing.T) {
	client := &http.Client{Transport: whaleTransport(func(r *http.Request) (*http.Response, error) {
		if r.URL.String() != whaleTestBase+"/usage?view=relay-v1" || r.Header.Get("Authorization") != "Bearer synthetic-only" || r.Header.Get("Idempotency-Key") != "" {
			t.Fatal("wallet request contract")
		}
		return whaleResponse(whaleTestWallet), nil
	})}
	w, err := fetchWhaleUsage(context.Background(), client, whaleTestBase, "synthetic-only", "", "")
	if err != nil {
		t.Fatal(err)
	}
	v, err := whaleWalletView(w)
	if err != nil || v.CashBalance != "9007199254.740993" || v.CashAvailable != "9007199254.540993" || v.ApplicableGift != "0.400000" || v.GiftAvailable != "0.700000" || len(v.GiftScopes) != 2 || v.GiftScopes[1].Applicable {
		t.Fatalf("wallet: %#v %v", v, err)
	}
	w.Scopes = nil
	v, err = whaleWalletView(w)
	if err != nil || v.GiftScopeKnown || v.ApplicableGift != "" || v.GiftAvailable == "" {
		t.Fatal("unknown scopes must not become zero")
	}
}

func TestWhaleWalletRejectsDowngradeAndUnsafeResponses(t *testing.T) {
	for _, tc := range []struct {
		name, body, want string
		status           int
	}{
		{"legacy", `{"currency":"CNY","balance":{"scale":1000000}}`, "whalestack_wallet_unsupported", 200},
		{"scale", strings.Replace(whaleTestWallet, `"scale":1000000`, `"scale":100`, 1), "whalestack_wallet_protocol", 200},
		{"missing", strings.Replace(whaleTestWallet, `"available":9007199254540993,`, "", 1), "whalestack_wallet_protocol", 200},
		{"fraction", strings.Replace(whaleTestWallet, `"held":200000`, `"held":0.5`, 1), "whalestack_wallet_protocol", 200},
		{"auth", `SECRET_REFLECTED`, "whalestack_wallet_auth", 401},
		{"missing-receipt", `SECRET_REFLECTED`, "whalestack_receipt_not_found", 404},
		{"restricted", `SECRET_REFLECTED`, "whalestack_wallet_restricted", 403},
		{"delay", `SECRET_REFLECTED`, "whalestack_wallet_unavailable", 503},
	} {
		t.Run(tc.name, func(t *testing.T) {
			client := &http.Client{Transport: whaleTransport(func(*http.Request) (*http.Response, error) {
				resp := whaleResponse(tc.body)
				resp.StatusCode = tc.status
				return resp, nil
			})}
			_, err := fetchWhaleUsage(context.Background(), client, whaleTestBase, "synthetic-only", "", "")
			if err == nil || err.Error() != tc.want {
				t.Fatalf("got %v", err)
			}
		})
	}
	for _, base := range []string{"http://router.aichat.diy/v1", "https://router.aichat.diy.evil/v1", "https://u@router.aichat.diy/v1", "https://router.aichat.diy/v1?x=1"} {
		if trustedWhaleRelay(base) {
			t.Fatal("untrusted origin")
		}
	}
	client := &http.Client{Transport: whaleTransport(func(*http.Request) (*http.Response, error) { return nil, errors.New("SECRET_TRANSPORT") })}
	_, err := fetchWhaleUsage(context.Background(), client, whaleTestBase, "synthetic-only", "", "")
	if err == nil || err.Error() != "whalestack_wallet_unavailable" {
		t.Fatal(err)
	}
}

func TestWhaleReceiptQueryIdentityAndSettlementValidation(t *testing.T) {
	for _, status := range []string{"pending", "reconcile", "unknown", "settled"} {
		t.Run(status, func(t *testing.T) {
			client := &http.Client{Transport: whaleTransport(func(r *http.Request) (*http.Response, error) {
				if r.URL.Query().Get("request_id") != whaleTestServer || r.Header.Get("Idempotency-Key") != "" {
					t.Fatal("query identity")
				}
				return whaleResponse(whaleReceiptPayload(status)), nil
			})}
			w, err := fetchWhaleUsage(context.Background(), client, whaleTestBase, "synthetic-only", whaleTestServer, "")
			if err != nil || w.Receipt.Status != status {
				t.Fatal(err)
			}
		})
	}
	for _, body := range []string{
		strings.Replace(whaleReceiptPayload("settled"), `"cash_cost_micros":40`, `"cash_cost_micros":41`, 1),
		strings.Replace(whaleReceiptPayload("settled"), `"settled_micros":120`, `"settled_micros":null`, 1),
		strings.Replace(whaleReceiptPayload("pending"), `"status":"pending"`, `"status":"pending","settled_micros":0`, 1),
		strings.Replace(whaleReceiptPayload("settled"), whaleTestServer, "request:upstream", 1),
	} {
		client := &http.Client{Transport: whaleTransport(func(*http.Request) (*http.Response, error) { return whaleResponse(body), nil })}
		if _, err := fetchWhaleUsage(context.Background(), client, whaleTestBase, "synthetic-only", whaleTestServer, ""); err == nil {
			t.Fatal("invalid settlement accepted")
		}
	}
}

func TestWhaleReceiptRestartDedupAndIsolation(t *testing.T) {
	root := t.TempDir()
	store := newWhaleReceiptStore(root, whaleTestBase, "synthetic-a")
	r, err := store.admit("session-a", "turn-a", "client-a")
	if err != nil {
		t.Fatal(err)
	}
	restarted := newWhaleReceiptStore(root, whaleTestBase, "synthetic-a")
	dup, err := restarted.admit("session-a", "turn-a", "client-a")
	if err != nil || r.Idempotency != dup.Idempotency {
		t.Fatal("restart lost idempotency")
	}
	if err := store.capture(r.Idempotency, whaleTestServer); err != nil {
		t.Fatal(err)
	}
	pending := whaleRelayReceipt{RequestID: whaleTestServer, Status: "pending"}
	if err := store.settle(r.Idempotency, &pending); err != nil {
		t.Fatal(err)
	}
	settled := whaleRelayReceipt{RequestID: whaleTestServer, Status: "settled", Settled: whaleInt(120), Cash: whaleInt(40), Gift: whaleInt(80)}
	if err := restarted.settle(r.Idempotency, &settled); err != nil {
		t.Fatal(err)
	}
	if err := restarted.settle(r.Idempotency, &pending); err != nil {
		t.Fatal(err)
	}
	doc, err := restarted.load()
	if err != nil {
		t.Fatal(err)
	}
	v := aggregateWhaleSession(append(doc.Records, doc.Records...), "session-a")
	if v.Requests != 1 || v.Settled != "0.000120" || v.CashSettled != "0.000040" || v.GiftSettled != "0.000080" || !v.AllTrackedSettled {
		t.Fatalf("bad sum: %#v", v)
	}
	other, err := newWhaleReceiptStore(root, whaleTestBase, "synthetic-b").load()
	if err != nil || len(other.Records) != 0 {
		t.Fatal("account leak")
	}
	if v := aggregateWhaleSession(doc.Records, "session-other"); v.Requests != 0 {
		t.Fatal("session leak")
	}
	raw, err := os.ReadFile(store.path)
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(raw), "synthetic-a") || strings.Contains(string(raw), "Bearer") {
		t.Fatal("secret persisted")
	}
}

func TestWhaleReceiptConcurrentSubrequestsAndPartial(t *testing.T) {
	store := newWhaleReceiptStore(t.TempDir(), whaleTestBase, "synthetic")
	var wg sync.WaitGroup
	for i := 0; i < 20; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			if _, err := store.admit("parent", "turn", ""); err != nil {
				t.Error(err)
			}
		}()
	}
	wg.Wait()
	doc, err := store.load()
	if err != nil || len(doc.Records) != 20 {
		t.Fatal(err, len(doc.Records))
	}
	v := aggregateWhaleSession(doc.Records, "parent")
	if v.UnknownRequests != 20 || v.AllTrackedSettled || v.Scope != "tracked_requests" {
		t.Fatalf("partial: %#v", v)
	}
	rows := []whaleStoredReceipt{
		{ConversationID: "parent", Idempotency: "one", Status: "pending"},
		{ConversationID: "parent", Idempotency: "two", Status: "reconcile"},
		{ConversationID: "parent", Idempotency: "three", Status: "unknown"},
		{ConversationID: "parent", Idempotency: "four", ServerID: whaleTestServer, Status: "settled", Settled: whaleInt(0), Cash: whaleInt(0), Gift: whaleInt(0)},
	}
	v = aggregateWhaleSession(rows, "parent")
	if v.PendingRequests != 1 || v.ReconcileRequests != 1 || v.UnknownRequests != 1 || v.SettledRequests != 1 || v.Settled != "0.000000" {
		t.Fatalf("states: %#v", v)
	}
}

type whaleSyntheticProvider struct {
	run func(context.Context, provider.Request) (<-chan provider.Chunk, error)
}

func (p whaleSyntheticProvider) Name() string { return whaleStackProvider }
func (p whaleSyntheticProvider) Stream(ctx context.Context, r provider.Request) (<-chan provider.Chunk, error) {
	return p.run(ctx, r)
}

func TestWhaleReceiptContextAndWriteBeforeInference(t *testing.T) {
	store := newWhaleReceiptStore(t.TempDir(), whaleTestBase, "synthetic")
	calls := 0
	inner := whaleSyntheticProvider{run: func(ctx context.Context, req provider.Request) (<-chan provider.Chunk, error) {
		calls++
		doc, err := store.load()
		if err != nil || len(doc.Records) != 1 || doc.Records[0].ConversationID != "root-parent" {
			t.Fatal("intent must exist before inference", err)
		}
		return nil, errors.New("synthetic disconnected before headers")
	}}
	p := &whaleReceiptProvider{Provider: inner, store: store}
	ctx := agent.WithParentSession(context.Background(), "root-parent")
	_, _ = p.Stream(ctx, provider.Request{ConversationID: "child-session", ParentTaskID: "root-turn", RequestID: "child-request"})
	doc, err := store.load()
	if err != nil || doc.Records[0].Status != "unknown" || doc.Records[0].ServerID != "" {
		t.Fatal("disconnect is not free")
	}
	block := filepath.Join(t.TempDir(), "not-a-directory")
	if err := os.WriteFile(block, []byte("fixture"), 0600); err != nil {
		t.Fatal(err)
	}
	p.store.path = filepath.Join(block, "receipt.json")
	if _, err := p.Stream(ctx, provider.Request{}); err == nil {
		t.Fatal("inference allowed without durable intent")
	}
	if calls != 1 {
		t.Fatal("storage failure reached inference")
	}
}

func whaleWalletTestApp(t *testing.T) *App {
	t.Helper()
	isolateDesktopUserDirs(t)
	t.Setenv(whaleStackKeyEnv, "synthetic-only")
	path := config.UserConfigPath()
	if err := os.MkdirAll(filepath.Dir(path), 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte("[[providers]]\nname = \"鲸栈\"\nkind = \"openai\"\nbase_url = \""+whaleTestBase+"\"\napi_key_env = \"WHALESTACK_API_KEY\"\nmodel = \"lens-main\"\n"), 0600); err != nil {
		t.Fatal(err)
	}
	return NewApp()
}

func TestWhaleSessionDisconnectRecoveryAndDelayedSettlement(t *testing.T) {
	a := whaleWalletTestApp(t)
	id, err := a.whaleWalletIdentity()
	if err != nil {
		t.Fatal(err)
	}
	r, err := id.store.admit("root-session", "turn-a", "request-a")
	if err != nil {
		t.Fatal(err)
	}
	status := "pending"
	queries := 0
	a.whaleSignIn.client = &http.Client{Transport: whaleTransport(func(req *http.Request) (*http.Response, error) {
		if req.Method != "GET" {
			t.Fatal("recovery replayed inference")
		}
		if req.Header.Get("Idempotency-Key") == "" && req.URL.Query().Get("request_id") == "" {
			return whaleResponse(whaleTestWallet), nil
		}
		queries++
		if queries == 1 && req.Header.Get("Idempotency-Key") != r.Idempotency {
			t.Fatal("lost-header recovery needs original idempotency key")
		}
		if queries > 1 && req.URL.Query().Get("request_id") != whaleTestServer {
			t.Fatal("known server identity not used")
		}
		return whaleResponse(whaleReceiptPayload(status)), nil
	})}
	v := a.whaleSessionCost(id, "root-session")
	if v.Error != "" || v.PendingRequests != 1 || v.SettledRequests != 0 {
		t.Fatalf("pending: %#v", v)
	}
	_ = a.whaleSessionCost(id, "root-session")
	if queries != 1 {
		t.Fatal("pending receipt ignored backoff")
	}
	if err := id.store.update(r.Idempotency, func(r *whaleStoredReceipt) error { r.NextQuery = 0; return nil }); err != nil {
		t.Fatal(err)
	}
	status = "settled"
	v = a.whaleSessionCost(id, "root-session")
	if v.Error != "" || v.Settled != "0.000120" || v.SettledRequests != 1 {
		t.Fatalf("settled: %#v", v)
	}
	v = a.whaleSessionCost(id, "root-session")
	if queries != 2 || v.Settled != "0.000120" {
		t.Fatal("settled query duplicated")
	}
}

func TestWhaleWalletLateAccountResponseIsDiscarded(t *testing.T) {
	a := whaleWalletTestApp(t)
	a.whaleSignIn.client = &http.Client{Transport: whaleTransport(func(*http.Request) (*http.Response, error) {
		t.Setenv(whaleStackKeyEnv, "synthetic-new-account")
		return whaleResponse(whaleTestWallet), nil
	})}
	v := a.WhaleStackWallet()
	if v.Error != "whalestack_wallet_stale" || v.CashBalance != "" || v.GiftAvailable != "" {
		t.Fatal("late account wallet leaked")
	}
	raw, _ := json.Marshal(v)
	if strings.Contains(string(raw), "synthetic") {
		t.Fatal("credential escaped DTO")
	}
}

func TestWhaleWalletRejectsRedirect(t *testing.T) {
	count := 0
	client := &http.Client{Transport: whaleTransport(func(*http.Request) (*http.Response, error) {
		count++
		return &http.Response{StatusCode: 302, Header: http.Header{"Location": {"https://evil.invalid/steal"}}, Body: io.NopCloser(strings.NewReader(""))}, nil
	})}
	if _, err := fetchWhaleUsage(context.Background(), client, whaleTestBase, "synthetic-only", "", ""); err == nil || count != 1 {
		t.Fatal("redirect followed")
	}
}

func TestWhaleLensBrowserVerdictRetainsReceiptAndModelScope(t *testing.T) {
	isolateDesktopUserDirs(t)
	const key = "synthetic-verifier"
	var rows whaleCatalog
	if err := json.Unmarshal([]byte(`[{"id":"lens-main","generation":71,"capabilities":{"reasoning_status":"confirmed","reasoning_efforts":["none","low","high","xhigh"],"default_effort":"xhigh"}}]`), &rows); err != nil {
		t.Fatal(err)
	}
	publishWhaleCatalog(whaleTestBase, key, rows)
	defer publishWhaleCatalog("", "", nil)
	calls := 0
	client := &http.Client{Transport: whaleTransport(func(r *http.Request) (*http.Response, error) {
		calls++
		var body struct {
			Choice string                                     `json:"tool_choice"`
			Tools  []struct{ Function struct{ Name string } } `json:"tools"`
		}
		if r.Header.Get("X-WhaleStack-Receipt") != "1" || r.Header.Get("Idempotency-Key") == "" ||
			json.NewDecoder(r.Body).Decode(&body) != nil || body.Choice != "required" ||
			len(body.Tools) != 1 || body.Tools[0].Function.Name != "browser_verdict" {
			t.Fatal("lost receipt or read-only verifier contract")
		}
		resp := whaleResponse("data: [DONE]\n\n")
		resp.Header = http.Header{"X-Request-Id": {whaleTestServer}}
		return resp, nil
	})}
	p, err := provider.New("openai", provider.Config{Name: whaleStackProvider, BaseURL: whaleTestBase, APIKey: key, Model: "lens-main", Extra: map[string]any{"catalog_effort": true}, HTTPClient: client})
	if err != nil {
		t.Fatal(err)
	}
	if _, ok := p.(*whaleReceiptProvider); !ok || !requiresBrowserToolChoice(&browserUsageProvider{Provider: p}) {
		t.Fatal("signed-in provider lost structured browser capability")
	}
	stream, err := p.Stream(agent.WithParentSession(context.Background(), "qa"), provider.Request{
		ConversationID: "browser-run:qa", ParentTaskID: "turn-1", RequestID: "verifier-1", Purpose: provider.RequestPurposeBrowser,
		Messages: []provider.Message{{Role: provider.RoleUser, Content: "verify synthetic state"}}, Tools: []provider.ToolSchema{browserVerdictSchema}, DisableThinking: true,
	})
	if err != nil {
		t.Fatal(err)
	}
	for chunk := range stream {
		if chunk.Err != nil {
			t.Fatal(chunk.Err)
		}
	}
	publishWhaleCatalog(whaleTestBase, "other-user", rows)
	if calls != 1 || requiresBrowserToolChoice(p) {
		t.Fatal("unexpected replay or stale account capability")
	}
}

func TestWhaleReceiptRegisteredProviderHeadersAndDedup(t *testing.T) {
	isolateDesktopUserDirs(t)
	var keys []string
	p, err := provider.New("openai", provider.Config{Name: whaleStackProvider, BaseURL: whaleTestBase, APIKey: "synthetic-provider", Model: "fixture", HTTPClient: &http.Client{Transport: whaleTransport(func(r *http.Request) (*http.Response, error) {
		if r.Header.Get("X-WhaleStack-Receipt") != "1" || r.Header.Get("Idempotency-Key") == "" {
			t.Fatal("extension headers missing")
		}
		keys = append(keys, r.Header.Get("Idempotency-Key"))
		resp := whaleResponse("data: [DONE]\n\n")
		resp.Header = http.Header{"X-Request-Id": {whaleTestServer}}
		return resp, nil
	})}})
	if err != nil {
		t.Fatal(err)
	}
	ctx := agent.WithParentSession(context.Background(), "root-session")
	for _, req := range []provider.Request{{ConversationID: "root-session", ParentTaskID: "turn-a", RequestID: "a"}, {ConversationID: "root-session", ParentTaskID: "turn-a", RequestID: "a"}, {ConversationID: "child-session", ParentTaskID: "turn-a", RequestID: "child"}} {
		ch, e := p.Stream(ctx, req)
		if e != nil {
			t.Fatal(e)
		}
		for range ch {
		}
	}
	if len(keys) != 3 || keys[0] != keys[1] || keys[0] == keys[2] {
		t.Fatal("logical-request idempotency not stable/independent")
	}
	store := newWhaleReceiptStore(filepath.Dir(config.UserConfigPath()), whaleTestBase, "synthetic-provider")
	doc, err := store.load()
	if err != nil || len(doc.Records) != 2 || doc.Records[1].ConversationID != "root-session" || doc.Records[0].ServerID != whaleTestServer {
		t.Fatalf("registered capture: %#v %v", doc, err)
	}
}

func TestWhaleSessionMissingAndTemporarilyUnavailable(t *testing.T) {
	for _, code := range []int{404, 503, 401, 403} {
		t.Run(http.StatusText(code), func(t *testing.T) {
			a := whaleWalletTestApp(t)
			id, err := a.whaleWalletIdentity()
			if err != nil {
				t.Fatal(err)
			}
			r, err := id.store.admit("root", "turn", "client")
			if err != nil {
				t.Fatal(err)
			}
			if err := id.store.capture(r.Idempotency, whaleTestServer); err != nil {
				t.Fatal(err)
			}
			a.whaleSignIn.client = &http.Client{Transport: whaleTransport(func(req *http.Request) (*http.Response, error) {
				if req.URL.Query().Get("request_id") == "" {
					return whaleResponse(whaleTestWallet), nil
				}
				resp := whaleResponse("PRIVATE_SERVER_ERROR")
				resp.StatusCode = code
				return resp, nil
			})}
			v := a.whaleSessionCost(id, "root")
			if v.Error == "" || v.SettledRequests != 0 || v.AllTrackedSettled {
				t.Fatalf("failure became settled %#v", v)
			}
			if code == 404 && v.UnknownRequests != 1 {
				t.Fatal("missing receipt must be unknown")
			}
			if code == 503 && v.PendingRequests != 1 {
				t.Fatal("transient error must preserve previous evidence")
			}
		})
	}
}

func TestWhaleSessionLegacyServerDoesNotQueryReceipts(t *testing.T) {
	a := whaleWalletTestApp(t)
	id, err := a.whaleWalletIdentity()
	if err != nil {
		t.Fatal(err)
	}
	if _, err := id.store.admit("root", "turn", "client"); err != nil {
		t.Fatal(err)
	}
	count := 0
	a.whaleSignIn.client = &http.Client{Transport: whaleTransport(func(req *http.Request) (*http.Response, error) {
		count++
		if req.Header.Get("Idempotency-Key") != "" || req.URL.Query().Get("request_id") != "" {
			t.Fatal("legacy receipt queried")
		}
		return whaleResponse(`{"currency":"CNY","balance":{"scale":1000000}}`), nil
	})}
	v := a.whaleSessionCost(id, "root")
	if count != 1 || v.Error != "whalestack_wallet_unsupported" || v.UnknownRequests != 1 {
		t.Fatalf("legacy: %#v", v)
	}
}

func TestWhaleReceiptBackoffConflictOverflowAndCorruption(t *testing.T) {
	store := newWhaleReceiptStore(t.TempDir(), whaleTestBase, "synthetic")
	r, err := store.admit("root", "turn", "client")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := store.admit("other", "turn", "client"); err == nil {
		t.Fatal("client identity transferred between sessions")
	}
	if err := store.settle(r.Idempotency, nil); err != nil {
		t.Fatal(err)
	}
	doc, err := store.load()
	if err != nil || doc.Records[0].NextQuery <= 0 || doc.Records[0].Attempts != 1 {
		t.Fatal("backoff not durable")
	}
	rows := []whaleStoredReceipt{
		{ConversationID: "root", Idempotency: "a", ServerID: whaleTestServer, Status: "settled", Settled: whaleInt(math.MaxInt64), Cash: whaleInt(math.MaxInt64), Gift: whaleInt(0)},
		{ConversationID: "root", Idempotency: "b", ServerID: "request:00000000-0000-4000-8000-000000000002", Status: "settled", Settled: whaleInt(1), Cash: whaleInt(1), Gift: whaleInt(0)},
	}
	if v := aggregateWhaleSession(rows, "root"); v.Error == "" || v.Settled != "" {
		t.Fatal("overflow accepted")
	}
	rows[1].ServerID = whaleTestServer
	if v := aggregateWhaleSession(rows, "root"); v.Error != "whalestack_receipt_identity_conflict" {
		t.Fatal("conflicting duplicate accepted")
	}
	if err := os.WriteFile(store.path, []byte(`{"version":1`), 0600); err != nil {
		t.Fatal(err)
	}
	if _, err := store.load(); err == nil {
		t.Fatal("corruption accepted")
	}
}

func TestWhaleSessionWailsTabBindingAndLateSessionChange(t *testing.T) {
	for _, change := range []bool{false, true} {
		t.Run(map[bool]string{false: "current", true: "changed"}[change], func(t *testing.T) {
			a := whaleWalletTestApp(t)
			ctrl := &control.Controller{}
			ctrl.SetSessionPath(filepath.Join(t.TempDir(), "root-session.jsonl"))
			a.tabs = map[string]*WorkspaceTab{"fixture": {ID: "fixture", Ctrl: ctrl}}
			id, err := a.whaleWalletIdentity()
			if err != nil {
				t.Fatal(err)
			}
			if _, err := id.store.admit("root-session", "turn", "client"); err != nil {
				t.Fatal(err)
			}
			a.whaleSignIn.client = &http.Client{Transport: whaleTransport(func(req *http.Request) (*http.Response, error) {
				if req.Header.Get("Idempotency-Key") == "" {
					return whaleResponse(whaleTestWallet), nil
				}
				if change {
					ctrl.SetSessionPath(filepath.Join(t.TempDir(), "new-session.jsonl"))
				}
				return whaleResponse(whaleReceiptPayload("settled")), nil
			})}
			v := a.WhaleStackSessionCost("fixture")
			if change {
				if v.Error != "whalestack_session_stale" || v.Settled != "" || v.Wallet != nil {
					t.Fatal("old session amount published to new session")
				}
			} else if v.Error != "" || v.TabID != "fixture" || v.SessionID != "root-session" || v.Settled != "0.000120" {
				t.Fatalf("Wails binding: %#v", v)
			}
		})
	}
}

func TestWhaleSessionReusesLatestWalletSnapshotDuringCatalogPolling(t *testing.T) {
	a := whaleWalletTestApp(t)
	id, err := a.whaleWalletIdentity()
	if err != nil {
		t.Fatal(err)
	}
	requests := 0
	a.whaleSignIn.client = &http.Client{Transport: whaleTransport(func(req *http.Request) (*http.Response, error) {
		requests++
		a.whaleSignIn.mu.Lock()
		a.whaleSignIn.catalogRevision++
		a.whaleSignIn.mu.Unlock()
		if req.Header.Get("Idempotency-Key") == "" && req.URL.Query().Get("request_id") == "" {
			return whaleResponse(whaleTestWallet), nil
		}
		return whaleResponse(strings.Replace(whaleReceiptPayload("settled"), `"available":9007199254540993`, `"available":1234567`, 1)), nil
	})}
	v := a.whaleSessionCost(id, "root")
	if v.Error != "" || requests != 1 || v.Wallet == nil || v.Wallet.CashAvailable != "9007199254.540993" || !a.whaleWalletStillCurrent(id) {
		t.Fatalf("probe wallet/catalog: %#v requests=%d", v, requests)
	}
	if _, err := id.store.admit("root", "turn", "client"); err != nil {
		t.Fatal(err)
	}
	requests = 0
	v = a.whaleSessionCost(id, "root")
	if v.Error != "" || requests != 2 || v.Wallet == nil || v.Wallet.CashAvailable != "1.234567" || v.Settled != "0.000120" || !a.whaleWalletStillCurrent(id) {
		t.Fatalf("latest wallet/catalog: %#v requests=%d", v, requests)
	}
}

func TestWhaleWalletAuthRequestInvalidatesButCatalogDoesNot(t *testing.T) {
	for _, authChange := range []bool{false, true} {
		t.Run(map[bool]string{false: "catalog", true: "auth"}[authChange], func(t *testing.T) {
			a := whaleWalletTestApp(t)
			a.whaleSignIn.client = &http.Client{Transport: whaleTransport(func(*http.Request) (*http.Response, error) {
				a.whaleSignIn.mu.Lock()
				if authChange {
					a.whaleSignIn.latestRequest++
				} else {
					a.whaleSignIn.catalogRevision++
				}
				a.whaleSignIn.mu.Unlock()
				return whaleResponse(whaleTestWallet), nil
			})}
			v := a.WhaleStackWallet()
			if authChange {
				if v.Error != "whalestack_wallet_stale" || v.CashAvailable != "" {
					t.Fatal("auth transition leaked stale wallet")
				}
			} else if v.Error != "" || v.CashAvailable == "" {
				t.Fatal("catalog polling invalidated wallet")
			}
		})
	}
}

func TestWhaleSessionQueryPreservesAggregationError(t *testing.T) {
	a := whaleWalletTestApp(t)
	id, err := a.whaleWalletIdentity()
	if err != nil {
		t.Fatal(err)
	}
	rows := []whaleStoredReceipt{
		{ConversationID: "root", Idempotency: "a", ServerID: whaleTestServer, Status: "settled", Settled: whaleInt(math.MaxInt64), Cash: whaleInt(math.MaxInt64), Gift: whaleInt(0)},
		{ConversationID: "root", Idempotency: "b", ServerID: "request:00000000-0000-4000-8000-000000000002", Status: "settled", Settled: whaleInt(1), Cash: whaleInt(1), Gift: whaleInt(0)},
	}
	if err := id.store.save(whaleReceiptFile{Version: 1, Owner: id.store.owner, Records: rows}); err != nil {
		t.Fatal(err)
	}
	a.whaleSignIn.client = &http.Client{Transport: whaleTransport(func(*http.Request) (*http.Response, error) { return whaleResponse(whaleTestWallet), nil })}
	v := a.whaleSessionCost(id, "root")
	if v.Error != "whalestack_wallet_protocol" || v.Settled != "" || v.Wallet == nil {
		t.Fatalf("aggregation error suppressed: %#v", v)
	}
}

func TestWhaleReceiptMultipleTurnsBackgroundBrowserAndCompaction(t *testing.T) {
	store := newWhaleReceiptStore(t.TempDir(), whaleTestBase, "synthetic")
	inner := whaleSyntheticProvider{run: func(context.Context, provider.Request) (<-chan provider.Chunk, error) {
		ch := make(chan provider.Chunk)
		close(ch)
		return ch, nil
	}}
	p := &whaleReceiptProvider{Provider: inner, store: store}
	root := agent.WithParentSession(context.Background(), "root-file")
	start := func(p *whaleReceiptProvider, ctx context.Context, namespace, turn, id string, purpose provider.RequestPurpose) {
		t.Helper()
		bound, release, err := p.BeginTask(ctx, namespace, turn)
		if err != nil {
			t.Fatal(err)
		}
		defer release()
		_, err = p.Stream(bound, provider.Request{ConversationID: namespace, ParentTaskID: turn, RequestID: id, Purpose: purpose})
		if err != nil {
			t.Error(err)
		}
	}
	start(p, root, "main-namespace", "turn-1", "main-1", provider.RequestPurposeTurn)
	start(p, root, "main-namespace", "turn-2", "main-2", provider.RequestPurposeTurn)
	start(p, root, "browser-run:synthetic", "turn-2", "browser", provider.RequestPurposeBrowser)
	var wg sync.WaitGroup
	for i := 0; i < 12; i++ {
		wg.Add(1)
		go func(i int) {
			defer wg.Done()
			start(p, context.Background(), fmt.Sprintf("background-%d", i), "turn-1", fmt.Sprintf("child-%d", i), provider.RequestPurposeTurn)
		}(i)
	}
	wg.Wait()
	// Reopening the provider loses all in-memory context. BeginTask supplies the
	// persisted session namespace; compaction Stream itself has neither identity.
	reopened := &whaleReceiptProvider{Provider: inner, store: newWhaleReceiptStore(filepath.Dir(filepath.Dir(store.path)), whaleTestBase, "synthetic")}
	bound, release, err := reopened.BeginTask(context.Background(), "main-namespace", "compact-turn")
	if err != nil {
		t.Fatal(err)
	}
	defer release()
	for _, r := range []provider.Request{{RequestID: "compact", Purpose: provider.RequestPurposeCompaction}, {RequestID: "fallback", Purpose: provider.RequestPurposeCompactionFallback}} {
		if _, err := reopened.Stream(bound, r); err != nil {
			t.Fatal(err)
		}
	}
	doc, err := store.load()
	if err != nil {
		t.Fatal(err)
	}
	if len(doc.Records) != 17 || doc.attributionUnknown() {
		t.Fatalf("lost requests/attribution: %d unknown=%v", len(doc.Records), doc.attributionUnknown())
	}
	for i, r := range doc.Records {
		if r.ConversationID != "root-file" {
			t.Fatalf("misattributed request %s: %s", r.ClientID, r.ConversationID)
		}
		settled := whaleRelayReceipt{RequestID: fmt.Sprintf("request:%064x", i+1), Status: "settled", Settled: whaleInt(120), Cash: whaleInt(40), Gift: whaleInt(80)}
		if err := store.settle(r.Idempotency, &settled); err != nil {
			t.Fatal(err)
		}
	}
	doc, err = store.load()
	if err != nil {
		t.Fatal(err)
	}
	v := aggregateWhaleSession(doc.Records, "root-file")
	if v.Requests != 17 || v.Settled != "0.002040" || !v.AllTrackedSettled {
		t.Fatalf("multi-turn total: %#v", v)
	}
	other := newWhaleReceiptStore(filepath.Dir(filepath.Dir(store.path)), whaleTestBase, "other-synthetic")
	foreign, err := other.load()
	if err != nil || len(foreign.Sessions) != 0 || len(foreign.Turns) != 0 || len(foreign.Records) != 0 {
		t.Fatal("account attribution leaked")
	}
}

func TestWhaleReceiptUnknownNamespaceIsVisibleAndLaterRepaired(t *testing.T) {
	a := whaleWalletTestApp(t)
	id, err := a.whaleWalletIdentity()
	if err != nil {
		t.Fatal(err)
	}
	root, err := id.store.bind("legacy-namespace", "manual-compact", "")
	if err != nil {
		t.Fatal(err)
	}
	r, err := id.store.admit(root, "manual-compact", "compact")
	if err != nil {
		t.Fatal(err)
	}
	if err := id.store.settle(r.Idempotency, &whaleRelayReceipt{RequestID: whaleTestServer, Status: "settled", Settled: whaleInt(120), Cash: whaleInt(40), Gift: whaleInt(80)}); err != nil {
		t.Fatal(err)
	}
	a.whaleSignIn.client = &http.Client{Transport: whaleTransport(func(*http.Request) (*http.Response, error) { return whaleResponse(whaleTestWallet), nil })}
	v := a.whaleSessionCost(id, "root-file")
	if v.Error != "whalestack_receipt_attribution_unknown" || v.AllTrackedSettled {
		t.Fatalf("unassigned charge silently omitted: %#v", v)
	}
	if _, err := id.store.bind("legacy-namespace", "next-main-turn", "root-file"); err != nil {
		t.Fatal(err)
	}
	v = a.whaleSessionCost(id, "root-file")
	if v.Error != "" || v.Requests != 1 || v.Settled != "0.000120" || !v.AllTrackedSettled {
		t.Fatalf("namespace repair: %#v", v)
	}
	if _, err := id.store.bind("legacy-namespace", "different-turn", "other-file"); err == nil {
		t.Fatal("known namespace rebound to different session")
	}
}

func TestWhaleReceiptConflictingHTTPAttemptsRecoverByIdempotency(t *testing.T) {
	a := whaleWalletTestApp(t)
	id, err := a.whaleWalletIdentity()
	if err != nil {
		t.Fatal(err)
	}
	serverB := "request:00000000-0000-4000-8000-000000000002"
	posts := 0
	idem := ""
	p, err := provider.New("openai", provider.Config{Name: whaleStackProvider, BaseURL: whaleTestBase, APIKey: "synthetic-only", Model: "fixture", HTTPClient: &http.Client{Transport: whaleTransport(func(req *http.Request) (*http.Response, error) {
		posts++
		key := req.Header.Get("Idempotency-Key")
		if idem == "" {
			idem = key
		}
		if key == "" || key != idem {
			t.Fatal("retry changed idempotency")
		}
		resp := whaleResponse("data: [DONE]\n\n")
		resp.Header = http.Header{"X-Request-Id": {serverB}}
		if posts == 1 {
			resp.StatusCode = 500
			resp.Header.Set("X-Request-Id", whaleTestServer)
		}
		return resp, nil
	})}})
	if err != nil {
		t.Fatal(err)
	}
	ch, err := p.Stream(agent.WithParentSession(context.Background(), "root"), provider.Request{ConversationID: "namespace", ParentTaskID: "turn", RequestID: "logical"})
	if err != nil {
		t.Fatal(err)
	}
	for range ch {
	}
	restarted := newWhaleReceiptStore(filepath.Dir(filepath.Dir(id.store.path)), id.base, id.key)
	doc, err := restarted.load()
	if err != nil {
		t.Fatal(err)
	}
	if posts != 2 || len(doc.Records) != 1 || !doc.Records[0].IdentityConflict || doc.Records[0].Status != "unknown" {
		t.Fatalf("conflict lost: %#v posts=%d", doc, posts)
	}
	v := aggregateWhaleSession(doc.Records, "root")
	if v.Coverage != "identity_conflict" || v.UnknownRequests != 1 || v.Settled != "" || v.AllTrackedSettled {
		t.Fatalf("conflict counted: %#v", v)
	}
	queries := 0
	a.whaleSignIn.client = &http.Client{Transport: whaleTransport(func(req *http.Request) (*http.Response, error) {
		if req.Method != "GET" || req.URL.Query().Get("request_id") != "" {
			t.Fatal("conflict recovered by replay or first candidate ID")
		}
		if req.Header.Get("Idempotency-Key") == "" {
			return whaleResponse(whaleTestWallet), nil
		}
		queries++
		if req.Header.Get("Idempotency-Key") != idem {
			t.Fatal("wrong recovery identity")
		}
		return whaleResponse(strings.Replace(whaleReceiptPayload("settled"), whaleTestServer, serverB, 1)), nil
	})}
	v = a.whaleSessionCost(id, "root")
	if v.Error != "" || v.Coverage != "tracked_settled" || v.Requests != 1 || v.Settled != "0.000120" || !v.AllTrackedSettled {
		t.Fatalf("authority recovery: %#v", v)
	}
	_ = a.whaleSessionCost(id, "root")
	if queries != 1 {
		t.Fatal("canonical settlement queried or charged twice")
	}
	doc, err = restarted.load()
	if err != nil || doc.Records[0].IdentityConflict || doc.Records[0].ServerID != serverB {
		t.Fatal("canonical mapping not persisted", err)
	}
}

func TestWhaleReceiptIdentityVersionRejectsLateQuery(t *testing.T) {
	store := newWhaleReceiptStore(t.TempDir(), whaleTestBase, "synthetic")
	r, err := store.admit("root", "turn", "logical")
	if err != nil {
		t.Fatal(err)
	}
	if err := store.capture(r.Idempotency, whaleTestServer); err != nil {
		t.Fatal(err)
	}
	doc, _ := store.load()
	old := doc.Records[0]
	serverB := "request:00000000-0000-4000-8000-000000000002"
	if err := store.capture(r.Idempotency, serverB); err != nil {
		t.Fatal(err)
	}
	settled := whaleRelayReceipt{RequestID: whaleTestServer, Status: "settled", Settled: whaleInt(90), Cash: whaleInt(90), Gift: whaleInt(0)}
	if err := store.settleQuery(r.Idempotency, &settled, &old.IdentityVersion, false); err != nil {
		t.Fatal(err)
	}
	doc, _ = store.load()
	if !doc.Records[0].IdentityConflict || doc.Records[0].Settled != nil {
		t.Fatal("late direct-ID result erased conflict")
	}
	old = doc.Records[0]
	if err := store.capture(r.Idempotency, "request:00000000-0000-4000-8000-000000000003"); err != nil {
		t.Fatal(err)
	}
	settled.RequestID = serverB
	if err := store.settleQuery(r.Idempotency, &settled, &old.IdentityVersion, true); err != nil {
		t.Fatal(err)
	}
	doc, _ = store.load()
	if !doc.Records[0].IdentityConflict || doc.Records[0].Settled != nil {
		t.Fatal("late authority result erased newer conflict")
	}
	current := doc.Records[0]
	if err := store.settleQuery(r.Idempotency, &settled, &current.IdentityVersion, true); err != nil {
		t.Fatal(err)
	}
	doc, _ = store.load()
	v := aggregateWhaleSession(doc.Records, "root")
	if v.Settled != "0.000090" || v.Coverage != "tracked_settled" {
		t.Fatal("stable authority failed", v)
	}
	// A later conflicting observation must invalidate even previously settled A.
	if err := store.capture(r.Idempotency, whaleTestServer); err != nil {
		t.Fatal(err)
	}
	doc, _ = store.load()
	v = aggregateWhaleSession(doc.Records, "root")
	if v.Settled != "" || v.Coverage != "identity_conflict" {
		t.Fatal("disputed previous amount retained", v)
	}
}

func TestWhaleReceiptCoverageDistinguishesUnknownFromSettledZero(t *testing.T) {
	v := aggregateWhaleSession(nil, "legacy")
	if v.Coverage != "unknown_history" || v.Settled != "" || v.CashSettled != "" || v.GiftSettled != "" || v.AllTrackedSettled {
		t.Fatalf("unknown history fabricated zero: %#v", v)
	}
	row := whaleStoredReceipt{ConversationID: "root", Idempotency: "logical", ServerID: whaleTestServer, Status: "settled", Settled: whaleInt(0), Cash: whaleInt(0), Gift: whaleInt(0)}
	v = aggregateWhaleSession([]whaleStoredReceipt{row}, "root")
	if v.Coverage != "tracked_settled" || v.Settled != "0.000000" || !v.AllTrackedSettled {
		t.Fatal("authoritative zero lost", v)
	}
	row.Status = "unknown"
	row.Settled, row.Cash, row.Gift = nil, nil, nil
	v = aggregateWhaleSession([]whaleStoredReceipt{row}, "root")
	if v.Coverage != "tracked_partial" || v.Settled != "" || v.AllTrackedSettled {
		t.Fatal("missing settlement fabricated zero", v)
	}
}

func TestWhaleSessionCoverageDoesNotClaimWholeHistory(t *testing.T) {
	a := whaleWalletTestApp(t)
	id, err := a.whaleWalletIdentity()
	if err != nil {
		t.Fatal(err)
	}
	a.whaleSignIn.client = &http.Client{Transport: whaleTransport(func(*http.Request) (*http.Response, error) { return whaleResponse(whaleTestWallet), nil })}
	v := a.whaleSessionCost(id, "legacy-root")
	if v.Error != "" || v.Coverage != "unknown_history" || v.Settled != "" || v.Wallet == nil || v.AllTrackedSettled {
		t.Fatalf("legacy view: %#v", v)
	}
	r, err := id.store.admit("root", "turn", "known")
	if err != nil {
		t.Fatal(err)
	}
	if err := id.store.settle(r.Idempotency, &whaleRelayReceipt{RequestID: whaleTestServer, Status: "settled", Settled: whaleInt(120), Cash: whaleInt(40), Gift: whaleInt(80)}); err != nil {
		t.Fatal(err)
	}
	alias, err := id.store.bind("unassigned-namespace", "unassigned-turn", "")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := id.store.admit(alias, "unassigned-turn", "unassigned"); err != nil {
		t.Fatal(err)
	}
	v = a.whaleSessionCost(id, "root")
	if v.Coverage != "attribution_incomplete" || v.Error != "whalestack_receipt_attribution_unknown" || v.Settled != "0.000120" || v.AllTrackedSettled || v.Requests != 1 {
		t.Fatalf("known subtotal masked missing ownership: %#v", v)
	}
	t.Setenv(whaleStackKeyEnv, "synthetic-rotated-key")
	rotated, err := a.whaleWalletIdentity()
	if err != nil {
		t.Fatal(err)
	}
	v = a.whaleSessionCost(rotated, "root")
	if v.Coverage != "unknown_history" || v.Settled != "" || v.Requests != 0 {
		t.Fatal("key rotation claimed old history or free usage", v)
	}
}

func TestWhaleReceiptCanonicalServerIdentityDeduplicatesAfterConflict(t *testing.T) {
	store := newWhaleReceiptStore(t.TempDir(), whaleTestBase, "synthetic")
	for _, client := range []string{"first", "second"} {
		r, err := store.admit("root", "turn", client)
		if err != nil {
			t.Fatal(err)
		}
		if err := store.capture(r.Idempotency, "request:00000000-0000-4000-8000-000000000002"); err != nil {
			t.Fatal(err)
		}
		if err := store.capture(r.Idempotency, whaleTestServer); err != nil {
			t.Fatal(err)
		}
		doc, err := store.load()
		if err != nil {
			t.Fatal(err)
		}
		var version uint64
		for _, v := range doc.Records {
			if v.Idempotency == r.Idempotency {
				version = v.IdentityVersion
			}
		}
		if err := store.settleQuery(r.Idempotency, &whaleRelayReceipt{RequestID: whaleTestServer, Status: "settled", Settled: whaleInt(120), Cash: whaleInt(40), Gift: whaleInt(80)}, &version, true); err != nil {
			t.Fatal(err)
		}
	}
	doc, err := store.load()
	if err != nil {
		t.Fatal(err)
	}
	v := aggregateWhaleSession(doc.Records, "root")
	if v.Requests != 1 || v.SettledRequests != 1 || v.Settled != "0.000120" || v.Coverage != "tracked_settled" {
		t.Fatalf("same authoritative ID billed twice: %#v", v)
	}
}

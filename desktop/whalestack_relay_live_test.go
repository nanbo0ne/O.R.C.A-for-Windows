//go:build windows && orca_live_qa

package main

import (
	"context"
	"encoding/json"
	"maps"
	"net"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/nanbo0ne/O.R.C.A-for-Windows/internal/agent"
	"github.com/nanbo0ne/O.R.C.A-for-Windows/internal/boot"
	"github.com/nanbo0ne/O.R.C.A-for-Windows/internal/config"
	"github.com/nanbo0ne/O.R.C.A-for-Windows/internal/control"
	"github.com/nanbo0ne/O.R.C.A-for-Windows/internal/provider"
)

// This opt-in integration uses an existing dedicated ordinary QA account.
// The approver checks its own fixture identity and receives only a one-time code.
func authorizedQA(t *testing.T) (*App, string, *config.ProviderEntry) {
	t.Helper()
	dest, file := os.Getenv("ORCA_QA_SSH"), os.Getenv("ORCA_QA_HELPER")
	if !regexp.MustCompile("^[a-z0-9]+@[a-z0-9.-]+$").MatchString(dest) || !regexp.MustCompile("^/[a-zA-Z0-9_/-]+/qa_device_approve[.]py$").MatchString(file) {
		t.Fatal("invalid QA helper")
	}
	key := filepath.Join(os.Getenv("USERPROFILE"), ".ssh", "id_ed25519")
	home := isolateDesktopUserDirs(t)
	t.Setenv("LOCALAPPDATA", filepath.Join(home, "local"))
	t.Setenv(whaleStackKeyEnv, "")
	rel, err := filepath.Rel(home, config.UserConfigPath())
	if err != nil || !filepath.IsLocal(rel) {
		t.Fatal("test profile not isolated")
	}
	ctx, cancel := context.WithTimeout(context.Background(), 120*time.Second)
	defer cancel()
	a := NewApp()
	opened := false
	a.whaleSignIn.openURL = func(address string) { _, err := validateWhaleVerifyURL(address); opened = err == nil }
	d, err := a.WhaleStackStartSignIn("1")
	if err != nil || !opened {
		t.Fatal("device flow failed before approval")
	}
	defer a.WhaleStackCancelSignIn("1")
	cmd := exec.CommandContext(ctx, "ssh.exe", "-o", "BatchMode=yes", "-o", "ConnectTimeout=8", "-o", "StrictHostKeyChecking=yes", "-i", key, dest, "sudo", "-n", "python3", file)
	cmd.Stdin = strings.NewReader(d.Code + "\n")
	if err := cmd.Run(); err != nil {
		t.Fatalf("QA approval did not confirm: %v", err)
	}
	view, err := a.WhaleStackFinishSignIn(d.Device)
	if err != nil || !slices.Contains(view.Models, "lens-main") || !trustedWhaleRelay(view.BaseURL) {
		t.Fatalf("device flow missing local route; authorized=%v local=%v", err == nil, slices.Contains(view.Models, "lens-main"))
	}
	cfg := config.LoadForEdit(config.UserConfigPath())
	entry, ok := cfg.ResolveModel(whaleStackProvider + "/lens-main")
	if !ok || entry.Name != whaleStackProvider || entry.Model != "lens-main" || !trustedWhaleRelay(entry.BaseURL) {
		t.Fatal("unexpected local route")
	}
	return a, home, entry
}

// TestWhaleLiveCatalog is a read-only observer. It never requests a switch,
// changes a preference or submits inference to the billing gateway.
func TestWhaleLiveCatalog(t *testing.T) {
	mode := os.Getenv("ORCA_QA_LENS_READONLY")
	if mode != "snapshot" && mode != "watch" {
		t.Skip("requires an isolated relay QA login and LAN endpoint")
	}
	host := os.Getenv("ORCA_QA_LENS_IP")
	ip := net.ParseIP(host)
	if ip == nil || !ip.IsPrivate() || ip.To4() == nil {
		t.Fatal("expected private IPv4 address")
	}
	a, _, entry := authorizedQA(t)
	a.tabs = map[string]*WorkspaceTab{"qa": {ID: "qa", model: whaleStackProvider + "/lens-main"}}
	transport := &http.Transport{Proxy: nil}
	defer transport.CloseIdleConnections()
	client := &http.Client{Timeout: 4 * time.Second, Transport: transport, CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}
	observe := func() (whaleModel, bool) {
		resp, err := client.Get("http://" + host + ":18182/v1/models")
		if err != nil {
			return whaleModel{}, false
		}
		defer resp.Body.Close()
		var v struct{ Data whaleCatalog }
		if resp.StatusCode == 200 && json.NewDecoder(resp.Body).Decode(&v) == nil {
			for _, m := range v.Data {
				if m.ID == "lens-main" && m.Generation > 0 {
					return m, true
				}
			}
		}
		return whaleModel{}, false
	}
	var last int64
	var count int
	deadline := time.Now().Add(15 * time.Minute)
	if mode == "snapshot" {
		deadline = time.Now().Add(25 * time.Second)
	}
	for time.Now().Before(deadline) {
		if last > 0 {
			time.Sleep(2 * time.Second)
		}
		direct, ok := observe()
		if !ok || direct.Generation == last {
			if last == 0 {
				time.Sleep(2 * time.Second)
			}
			continue
		}
		if _, err := a.WhaleStackRefreshModels(); err != nil {
			time.Sleep(2 * time.Second)
			continue
		}
		var row whaleModel
		for _, m := range loadedWhaleCatalog(entry.BaseURL, entry.APIKey()) {
			if m.ID == "lens-main" {
				row = m
			}
		}
		picker := a.EffortForTab("qa")
		window := 0
		direct.Reasoning = direct.Reasoning.ForLens(direct.ID, direct.OriginalName, direct.Generation)
		for _, m := range a.ModelsForTab("qa") {
			if m.Current && m.ContextSource == "gateway" && m.ContextWindowConfirmed {
				window = m.ContextWindow
			}
		}
		t.Logf("LAN card=%s generation=%d levels=%v default=%s; relay display=%s generation=%d revision=%d status=%s; composer source=%s levels=%v default=%s window=%d",
			direct.OriginalName, direct.Generation, direct.Reasoning.Efforts, direct.Reasoning.Default, row.Display, row.Generation, row.Capabilities.Revision, row.Capabilities.Status, picker.Source, picker.Levels, picker.Default, window)
		if row.Generation != direct.Generation || row.Context <= 0 || window != row.Context {
			time.Sleep(2 * time.Second)
			continue
		}
		if os.Getenv("ORCA_QA_REQUIRE_RELAY_CARDS") == "1" {
			sameWeights := row.Display == direct.OriginalName && regexp.MustCompile("^[a-f0-9]{64}$").MatchString(row.Identity)
			distinct := slices.Equal(row.Capabilities.Distinct, direct.Reasoning.Efforts)
			aliases := maps.Equal(row.Capabilities.Aliases, direct.Reasoning.Aliases)
			t.Logf("published identity=%t independent_levels=%v aliases_verified=%t", sameWeights, row.Capabilities.Distinct, aliases)
			if !sameWeights || !distinct || !aliases || row.Capabilities.Status != "confirmed" || row.Capabilities.Default != direct.Reasoning.Default {
				t.Error("relay did not independently confirm current card")
			}
		}
		if len(direct.Reasoning.Efforts) > 0 {
			if picker.Source != "catalog" || !slices.Equal(picker.Levels, append([]string{"auto"}, direct.Reasoning.Efforts...)) || picker.Default != direct.Reasoning.Default {
				t.Error("picker does not match current engine")
			}
		} else if row.Capabilities.Status == "confirmed" && picker.Supported {
			t.Error("explicit opt-out ignored")
		}
		last = direct.Generation
		count++
		if mode == "snapshot" || count == 4 {
			return
		}
	}
	t.Fatalf("expected live metadata not observed; confirmed generations: %d", count)
}

func TestWhaleLiveOneReceipt(t *testing.T) {
	if os.Getenv("ORCA_QA_RELAY") != "one" {
		t.Skip("requires dedicated QA device approval")
	}
	a, home, entry := authorizedQA(t)
	ctx, cancel := context.WithTimeout(context.Background(), 120*time.Second)
	defer cancel()
	resolved, source := config.CatalogEffortEntry(entry)
	cap := config.EffortCapabilityForEntry(resolved)
	t.Logf("device OK: efforts=%v default=%s source=%s", cap.Levels, cap.Default, source)
	if source != "catalog" || !slices.Contains(cap.Levels, "none") {
		t.Fatal("waiting for confirmed on-server no-thinking mode")
	}
	before := a.WhaleStackWallet()
	if !before.Supported || before.KeyGroupID != 3 || before.BillingExempt == nil || *before.BillingExempt {
		t.Fatalf("wallet not confirmed: %s", before.Error)
	}
	ctrl := &control.Controller{}
	ctrl.SetSessionPath(filepath.Join(home, "live-qa.jsonl"))
	a.tabs = map[string]*WorkspaceTab{"qa": {ID: "qa", Ctrl: ctrl}}
	sid := a.whaleWalletConversation("qa")
	if sid == "" {
		t.Fatal("missing test session")
	}
	entry.Effort = "none"
	p, err := boot.NewProvider(entry)
	if err != nil {
		t.Fatal("provider construction failed")
	}
	stream, err := p.Stream(agent.WithParentSession(ctx, sid), provider.Request{
		ConversationID: sid, RequestID: "probe-1", ParentTaskID: "turn-1", MaxTokens: 16,
		Messages: []provider.Message{{Role: "user", Content: "Reply only with the letters OK."}},
	})
	var output strings.Builder
	var usage *provider.Usage
	failed := err != nil
	if !failed {
		for c := range stream {
			if c.Type == provider.ChunkText {
				output.WriteString(c.Text)
			}
			if c.Usage != nil {
				usage = c.Usage
			}
			if c.Err != nil {
				failed = true
			}
		}
	}
	var bill WhaleStackSessionCostView
	for i := 0; i < 8; i++ {
		bill = a.WhaleStackSessionCost("qa")
		if bill.AllTrackedSettled || bill.Error == "whalestack_wallet_auth" {
			break
		}
		time.Sleep(1500 * time.Millisecond)
	}
	t.Logf("one call: text=%t stream_error=%t usage=%t records=%d settled=%d charge=%s cash=%s gift=%s category=%s", strings.TrimSpace(output.String()) != "", failed, usage != nil, bill.Requests, bill.SettledRequests, bill.Settled, bill.CashSettled, bill.GiftSettled, bill.Error)
	if !bill.AllTrackedSettled || bill.Requests != 1 || bill.SettledRequests != 1 || bill.Wallet == nil {
		t.Fatal("unconfirmed settlement; do not retry")
	}
	id, err := a.whaleWalletIdentity()
	if err != nil {
		t.Fatal("missing test identity")
	}
	doc, err := id.store.load()
	if err != nil || len(doc.Records) != 1 || doc.Records[0].ServerID == "" {
		t.Fatal("receipt not persisted")
	}
	row := doc.Records[0]
	direct, err := fetchWhaleUsage(ctx, a.whaleSignInClient(), id.base, id.key, row.ServerID, "")
	if err != nil || direct.Receipt == nil || direct.Receipt.Status != "settled" || direct.Receipt.Settled == nil || cnyMicros(*direct.Receipt.Settled) != bill.Settled {
		t.Fatal("request ID mismatch")
	}
	after := direct.Balance
	if cnyMicros(*after.Balance+*row.Cash) != before.CashBalance || cnyMicros(*after.GiftBalance+*row.Gift) != before.GiftBalance {
		t.Fatal("wallet deltas do not match split")
	}
	loaded := NewApp()
	loaded.tabs = a.tabs
	again := loaded.WhaleStackSessionCost("qa")
	if !again.AllTrackedSettled || again.Requests != 1 || again.Settled != bill.Settled {
		t.Fatal("reloaded session changed")
	}
	if failed || strings.TrimSpace(output.String()) == "" || usage == nil {
		t.Fatal("missing model response")
	}
	t.Logf("model answered; server IDs, actual cash/gift deltas and reload agree; input=%d output=%d", usage.PromptTokens, usage.CompletionTokens)
}

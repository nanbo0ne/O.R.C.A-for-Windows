package main

import (
	"context"
	"errors"
	"math"
	"path/filepath"
	"sort"
	"time"

	"github.com/nanbo0ne/O.R.C.A-for-Windows/internal/agent"
	"github.com/nanbo0ne/O.R.C.A-for-Windows/internal/config"
	"github.com/nanbo0ne/O.R.C.A-for-Windows/internal/provider"
)

func init() {
	provider.RegisterDecorator(func(cfg provider.Config, p provider.Provider) provider.Provider {
		if cfg.Name != whaleStackProvider || !trustedWhaleRelay(cfg.BaseURL) || cfg.APIKey == "" {
			return p
		}
		return &whaleReceiptProvider{Provider: p, store: newWhaleReceiptStore(filepath.Dir(config.UserConfigPath()), cfg.BaseURL, cfg.APIKey)}
	})
}

type whaleReceiptProvider struct {
	provider.Provider
	store whaleReceiptStore
}

type whaleReceiptTaskKey struct{}

func (p *whaleReceiptProvider) RequiresBrowserToolChoice() bool {
	return requiresBrowserToolChoice(p.Provider)
}

func (p *whaleReceiptProvider) BeginTask(ctx context.Context, conversation, turn string) (context.Context, func(), error) {
	release := func() {}
	if scoped, ok := p.Provider.(provider.TaskProvider); ok {
		bound, done, err := scoped.BeginTask(ctx, conversation, turn)
		if err != nil {
			return nil, nil, err
		}
		ctx, release = bound, done
	}
	parent := agent.ParentSession(ctx)
	if parent == "" {
		parent, _ = ctx.Value(whaleReceiptTaskKey{}).(string)
	}
	root, err := p.store.bind(conversation, turn, parent)
	if err != nil {
		release()
		return nil, nil, err
	}
	return context.WithValue(ctx, whaleReceiptTaskKey{}, root), release, nil
}

func (p *whaleReceiptProvider) Stream(ctx context.Context, req provider.Request) (<-chan provider.Chunk, error) {
	parent := agent.ParentSession(ctx)
	if parent == "" {
		parent, _ = ctx.Value(whaleReceiptTaskKey{}).(string)
	}
	turn := req.ParentTaskID
	if parent, _ := agent.ParentTurn(ctx); parent != "" {
		turn = parent
	}
	conversation, err := p.store.bind(req.ConversationID, turn, parent)
	if err != nil {
		return nil, err
	}
	r, err := p.store.admit(conversation, turn, req.RequestID)
	if err != nil {
		return nil, err
	} // Durable recovery identity must precede inference.
	ctx = provider.WithRelayReceipt(ctx, r.Idempotency)
	ctx = provider.WithHTTPReceiptObserver(ctx, func(e provider.HTTPReceipt) { _ = p.store.capture(r.Idempotency, e.ServerID) })
	return p.Provider.Stream(ctx, req)
}

type whaleWalletIdentity struct {
	base, key   string
	authRequest uint64
	store       whaleReceiptStore
}

func (a *App) whaleWalletIdentity() (whaleWalletIdentity, error) {
	if qaEnabled() {
		return whaleWalletIdentity{}, errQARestricted
	}
	a.whaleSignIn.mu.Lock()
	defer a.whaleSignIn.mu.Unlock()
	cfg := config.LoadForEdit(config.UserConfigPath())
	p, ok := cfg.Provider(whaleStackProvider)
	if !ok || p.APIKey() == "" {
		return whaleWalletIdentity{}, errors.New("whalestack_wallet_auth")
	}
	if !trustedWhaleRelay(p.BaseURL) {
		return whaleWalletIdentity{}, errors.New("whalestack_wallet_invalid")
	}
	return whaleWalletIdentity{base: p.BaseURL, key: p.APIKey(), authRequest: a.whaleSignIn.latestRequest, store: newWhaleReceiptStore(filepath.Dir(config.UserConfigPath()), p.BaseURL, p.APIKey())}, nil
}

func (a *App) whaleWalletStillCurrent(id whaleWalletIdentity) bool {
	current, err := a.whaleWalletIdentity()
	// Catalog polling changes catalogRevision without changing authentication.
	return err == nil && current.authRequest == id.authRequest && current.base == id.base && current.key == id.key
}

func (a *App) whaleWalletContext() (context.Context, context.CancelFunc) {
	ctx := a.ctx
	if ctx == nil {
		ctx = context.Background()
	}
	return context.WithTimeout(ctx, 12*time.Second)
}

func (a *App) WhaleStackWallet() WhaleStackWalletView {
	id, err := a.whaleWalletIdentity()
	if err != nil {
		return WhaleStackWalletView{Error: err.Error()}
	}
	ctx, cancel := a.whaleWalletContext()
	defer cancel()
	w, err := fetchWhaleUsage(ctx, a.whaleSignInClient(), id.base, id.key, "", "")
	if !a.whaleWalletStillCurrent(id) {
		return WhaleStackWalletView{Error: "whalestack_wallet_stale"}
	}
	if err != nil {
		return WhaleStackWalletView{Error: err.Error()}
	}
	v, err := whaleWalletView(w)
	if err != nil {
		return WhaleStackWalletView{Error: err.Error()}
	}
	return v
}

type WhaleStackSessionCostView struct {
	// Coverage never certifies pre-tracking history. tracked_settled means
	// all known records, not a complete historical session bill.
	Coverage          string                `json:"coverage"`
	Wallet            *WhaleStackWalletView `json:"wallet,omitempty"`
	TabID             string                `json:"tabId"`
	SessionID         string                `json:"sessionId"`
	Currency          string                `json:"currency"`
	Scope             string                `json:"scope"`
	Settled           string                `json:"settled"`
	CashSettled       string                `json:"cashSettled"`
	GiftSettled       string                `json:"giftSettled"`
	Requests          int                   `json:"requests"`
	SettledRequests   int                   `json:"settledRequests"`
	PendingRequests   int                   `json:"pendingRequests"`
	ReconcileRequests int                   `json:"reconcileRequests"`
	UnknownRequests   int                   `json:"unknownRequests"`
	AllTrackedSettled bool                  `json:"allTrackedSettled"`
	Error             string                `json:"error"`
}

// Reads metadata only. This does not enumerate historical server activity, and
// cannot reconstruct requests made before receipt tracking was installed.
func (a *App) WhaleStackSessionCost(tabID string) WhaleStackSessionCostView {
	id, err := a.whaleWalletIdentity()
	if err != nil {
		return WhaleStackSessionCostView{Error: err.Error()}
	}
	conversation := a.whaleWalletConversation(tabID)
	if conversation == "" {
		return WhaleStackSessionCostView{Error: "whalestack_session_unavailable"}
	}
	v := a.whaleSessionCost(id, conversation)
	if !a.whaleWalletStillCurrent(id) {
		return WhaleStackSessionCostView{Error: "whalestack_wallet_stale"}
	}
	if a.whaleWalletConversation(tabID) != conversation {
		return WhaleStackSessionCostView{Error: "whalestack_session_stale"}
	}
	v.TabID, v.SessionID = tabID, conversation
	return v
}

func (a *App) whaleWalletConversation(tabID string) string {
	a.mu.RLock()
	tab := a.tabByIDLocked(tabID)
	if tab == nil || tab.Ctrl == nil {
		a.mu.RUnlock()
		return ""
	}
	ctrl := tab.Ctrl
	a.mu.RUnlock()
	return agent.BranchID(ctrl.SessionPath())
}

func (a *App) whaleSessionCost(id whaleWalletIdentity, conversation string) WhaleStackSessionCostView {
	whaleReceiptDiskMu.Lock()
	doc, err := id.store.load()
	whaleReceiptDiskMu.Unlock()
	if err != nil {
		return WhaleStackSessionCostView{Error: err.Error()}
	}
	ctx, cancel := a.whaleWalletContext()
	defer cancel()
	// Always probe extension support before querying individual receipts. Old
	// servers can return HTTP 200 while ignoring view=relay-v1 entirely.
	probe, err := fetchWhaleUsage(ctx, a.whaleSignInClient(), id.base, id.key, "", "")
	var wallet *WhaleStackWalletView
	if err == nil {
		v, _ := whaleWalletView(probe)
		wallet = &v
	}
	queryError := ""
	if err != nil {
		queryError = err.Error()
	} else {
		sort.SliceStable(doc.Records, func(i, j int) bool { return doc.Records[i].NextQuery < doc.Records[j].NextQuery })
		count := 0
		for _, r := range doc.Records {
			if r.ConversationID != conversation || r.Status == "settled" && !r.IdentityConflict || r.NextQuery > time.Now().UnixMilli() {
				continue
			}
			if count == 32 || ctx.Err() != nil {
				break
			}
			count++
			if !a.whaleWalletStillCurrent(id) {
				return WhaleStackSessionCostView{Error: "whalestack_wallet_stale"}
			}
			server, idem := r.ServerID, ""
			if server == "" || r.IdentityConflict {
				server = ""
				idem = r.Idempotency
			}
			w, e := fetchWhaleUsage(ctx, a.whaleSignInClient(), id.base, id.key, server, idem)
			var receipt *whaleRelayReceipt
			if e != nil {
				queryError = e.Error()
				if queryError == "whalestack_receipt_not_found" {
					if missingErr := id.store.missing(r.Idempotency); missingErr != nil {
						return WhaleStackSessionCostView{Error: missingErr.Error()}
					}
				}
			} else {
				receipt = w.Receipt
				v, _ := whaleWalletView(w)
				wallet = &v
			}
			if e = id.store.settleQuery(r.Idempotency, receipt, &r.IdentityVersion, idem != ""); e != nil {
				return WhaleStackSessionCostView{Error: e.Error()}
			}
			if queryError == "whalestack_wallet_auth" || queryError == "whalestack_wallet_restricted" || queryError == "whalestack_wallet_unsupported" {
				break
			}
		}
	}
	whaleReceiptDiskMu.Lock()
	doc, err = id.store.load()
	whaleReceiptDiskMu.Unlock()
	if err != nil {
		return WhaleStackSessionCostView{Error: err.Error()}
	}
	v := aggregateWhaleSession(doc.Records, conversation)
	if doc.attributionUnknown() {
		v.Error, v.AllTrackedSettled = "whalestack_receipt_attribution_unknown", false
		v.Coverage = "attribution_incomplete"
	}
	if v.Error == "" {
		v.Error = queryError
	}
	v.Wallet = wallet
	return v
}

func aggregateWhaleSession(rows []whaleStoredReceipt, conversation string) WhaleStackSessionCostView {
	v := WhaleStackSessionCostView{Currency: "CNY", Scope: "tracked_requests", Coverage: "unknown_history"}
	seen := map[string]whaleStoredReceipt{}
	var total, cash, gift int64
	for _, r := range rows {
		if r.ConversationID != conversation {
			continue
		}
		// A disputed ID is not a deduplication authority or settled evidence.
		if r.IdentityConflict {
			v.Requests++
			v.UnknownRequests++
			v.Coverage, v.Error = "identity_conflict", "whalestack_receipt_identity_conflict"
			continue
		}
		key := "idem:" + r.Idempotency
		if r.ServerID != "" {
			key = "server:" + r.ServerID
		}
		if old, ok := seen[key]; ok {
			if old.Status != r.Status || !sameWhaleAmount(old.Settled, r.Settled) || !sameWhaleAmount(old.Cash, r.Cash) || !sameWhaleAmount(old.Gift, r.Gift) {
				return WhaleStackSessionCostView{Error: "whalestack_receipt_identity_conflict", Scope: "tracked_requests"}
			}
			continue
		}
		seen[key] = r
		v.Requests++
		switch r.Status {
		case "settled":
			if !validWhaleSettlement(whaleRelayReceipt{Status: r.Status, Settled: r.Settled, Cash: r.Cash, Gift: r.Gift}) || r.ServerID == "" || total > math.MaxInt64-*r.Settled {
				return WhaleStackSessionCostView{Error: "whalestack_wallet_protocol"}
			}
			total += *r.Settled
			cash += *r.Cash
			gift += *r.Gift
			v.SettledRequests++
		case "pending":
			v.PendingRequests++
		case "reconcile":
			v.ReconcileRequests++
		default:
			v.UnknownRequests++
		}
	}
	if v.SettledRequests > 0 {
		v.Settled, v.CashSettled, v.GiftSettled = cnyMicros(total), cnyMicros(cash), cnyMicros(gift)
	}
	v.AllTrackedSettled = v.Requests > 0 && v.Requests == v.SettledRequests
	if v.Coverage != "identity_conflict" && v.Requests > 0 {
		v.Coverage = "tracked_partial"
		if v.AllTrackedSettled {
			v.Coverage = "tracked_settled"
		}
	}
	return v
}

func sameWhaleAmount(a, b *int64) bool {
	return a == nil && b == nil || a != nil && b != nil && *a == *b
}

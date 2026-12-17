package main

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"math"
	"net/http"
	"net/url"
	"regexp"
	"strings"
)

var whaleRelayID = regexp.MustCompile(`^request:([0-9a-f]{64}|[0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12})$`)

type whaleRelayReceipt struct {
	RequestID string `json:"request_id"`
	Status    string `json:"status"`
	Settled   *int64 `json:"settled_micros"`
	Cash      *int64 `json:"cash_cost_micros"`
	Gift      *int64 `json:"gift_cost_micros"`
}

type whaleRelayScope struct {
	GroupIDs  []int64 `json:"group_ids"`
	Available *int64  `json:"available_micros"`
}

type whaleRelayUsage struct {
	View     string `json:"view"`
	Currency string `json:"currency"`
	GroupID  int64  `json:"key_group_id"`
	Balance  struct {
		Currency      string `json:"currency"`
		Scale         int64  `json:"scale"`
		Balance       *int64 `json:"balance"`
		Held          *int64 `json:"held"`
		Available     *int64 `json:"available"`
		GiftBalance   *int64 `json:"gift_balance"`
		GiftHeld      *int64 `json:"gift_held"`
		GiftAvailable *int64 `json:"gift_available"`
		BillingExempt *bool  `json:"billing_exempt"`
	} `json:"balance"`
	Scopes  []whaleRelayScope  `json:"gift_scopes"`
	Receipt *whaleRelayReceipt `json:"receipt"`
}

type WhaleStackGiftScope struct {
	GroupIDs   []int64 `json:"groupIds"`
	Available  string  `json:"available"`
	Applicable bool    `json:"applicable"`
}

type WhaleStackWalletView struct {
	Currency       string                `json:"currency"`
	Supported      bool                  `json:"supported"`
	CashBalance    string                `json:"cashBalance"`
	CashAvailable  string                `json:"cashAvailable"`
	CashHeld       string                `json:"cashHeld"`
	GiftBalance    string                `json:"giftBalance"`
	GiftAvailable  string                `json:"giftAvailable"`
	GiftHeld       string                `json:"giftHeld"`
	ApplicableGift string                `json:"applicableGift"`
	GiftScopeKnown bool                  `json:"giftScopeKnown"`
	KeyGroupID     int64                 `json:"keyGroupId"`
	BillingExempt  *bool                 `json:"billingExempt"`
	GiftScopes     []WhaleStackGiftScope `json:"giftScopes"`
	Error          string                `json:"error"`
}

func trustedWhaleRelay(base string) bool {
	u, err := url.Parse(base)
	return err == nil && u.Scheme == "https" && u.Host == "router.aichat.diy" && u.User == nil && u.RawQuery == "" && u.Fragment == "" && strings.TrimRight(u.Path, "/") == "/v1"
}

// Only fixed public categories escape this boundary, never raw transport/body errors.
func fetchWhaleUsage(ctx context.Context, client *http.Client, base, key, serverID, idem string) (whaleRelayUsage, error) {
	var out whaleRelayUsage
	if !trustedWhaleRelay(base) || key == "" || serverID != "" && !whaleRelayID.MatchString(serverID) || serverID != "" && idem != "" {
		return out, errors.New("whalestack_wallet_invalid")
	}
	u := strings.TrimRight(base, "/") + "/usage?view=relay-v1"
	if serverID != "" {
		u += "&request_id=" + url.QueryEscape(serverID)
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, u, nil)
	if err != nil {
		return out, errors.New("whalestack_wallet_invalid")
	}
	req.Header.Set("Authorization", "Bearer "+key)
	req.Header.Set("Accept", "application/json")
	if idem != "" {
		req.Header.Set("Idempotency-Key", idem)
	}
	secure := *client
	secure.CheckRedirect = func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }
	resp, err := secure.Do(req)
	if err != nil {
		return out, errors.New("whalestack_wallet_unavailable")
	}
	defer resp.Body.Close()
	if resp.StatusCode != 200 {
		code := "whalestack_wallet_unavailable"
		switch resp.StatusCode {
		case 401:
			code = "whalestack_wallet_auth"
		case 403:
			code = "whalestack_wallet_restricted"
		case 404:
			code = "whalestack_receipt_not_found"
		case 400:
			code = "whalestack_wallet_invalid"
		}
		return out, errors.New(code)
	}
	raw, err := io.ReadAll(io.LimitReader(resp.Body, (2<<20)+1))
	if err != nil || len(raw) > 2<<20 || json.Unmarshal(raw, &out) != nil {
		return whaleRelayUsage{}, errors.New("whalestack_wallet_protocol")
	}
	if out.View != "relay-v1" {
		return whaleRelayUsage{}, errors.New("whalestack_wallet_unsupported")
	}
	if _, err := whaleWalletView(out); err != nil {
		return whaleRelayUsage{}, err
	}
	if serverID != "" || idem != "" {
		r := out.Receipt
		if r == nil || !whaleRelayID.MatchString(r.RequestID) || serverID != "" && r.RequestID != serverID || !validWhaleSettlement(*r) {
			return whaleRelayUsage{}, errors.New("whalestack_wallet_protocol")
		}
	}
	return out, nil
}

func validWhaleSettlement(r whaleRelayReceipt) bool {
	switch r.Status {
	case "settled":
		return r.Settled != nil && r.Cash != nil && r.Gift != nil && *r.Settled >= 0 && *r.Cash >= 0 && *r.Cash <= *r.Settled && *r.Gift == *r.Settled-*r.Cash
	case "pending", "reconcile", "unknown":
		return r.Settled == nil && r.Cash == nil && r.Gift == nil
	}
	return false
}

func whaleWalletView(w whaleRelayUsage) (WhaleStackWalletView, error) {
	v := WhaleStackWalletView{Currency: "CNY", GiftScopes: []WhaleStackGiftScope{}}
	b := w.Balance
	if w.View != "relay-v1" || w.Currency != "CNY" || b.Currency != "CNY" || b.Scale != 1_000_000 || w.GroupID <= 0 || b.Balance == nil || b.Held == nil || b.Available == nil || b.GiftBalance == nil || b.GiftHeld == nil || b.GiftAvailable == nil || b.BillingExempt == nil {
		return v, errors.New("whalestack_wallet_protocol")
	}
	v.Supported, v.KeyGroupID, v.BillingExempt = true, w.GroupID, b.BillingExempt
	v.CashBalance, v.CashHeld, v.CashAvailable = cnyMicros(*b.Balance), cnyMicros(*b.Held), cnyMicros(*b.Available)
	v.GiftBalance, v.GiftHeld, v.GiftAvailable = cnyMicros(*b.GiftBalance), cnyMicros(*b.GiftHeld), cnyMicros(*b.GiftAvailable)
	v.GiftScopeKnown = w.Scopes != nil
	var applicable int64
	for _, s := range w.Scopes {
		if len(s.GroupIDs) == 0 || s.Available == nil || *s.Available < 0 {
			return WhaleStackWalletView{}, errors.New("whalestack_wallet_protocol")
		}
		match := false
		for _, id := range s.GroupIDs {
			if id <= 0 {
				return WhaleStackWalletView{}, errors.New("whalestack_wallet_protocol")
			}
			match = match || id == w.GroupID
		}
		if match {
			if applicable > math.MaxInt64-*s.Available {
				return WhaleStackWalletView{}, errors.New("whalestack_wallet_protocol")
			}
			applicable += *s.Available
		}
		v.GiftScopes = append(v.GiftScopes, WhaleStackGiftScope{GroupIDs: append([]int64(nil), s.GroupIDs...), Available: cnyMicros(*s.Available), Applicable: match})
	}
	if v.GiftScopeKnown {
		v.ApplicableGift = cnyMicros(applicable)
	}
	return v, nil
}

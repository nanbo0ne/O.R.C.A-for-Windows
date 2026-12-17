package provider

import (
	"context"
	"net/http"
	"sync"
)

// HTTPReceipt contains correlation metadata only, not model input or credentials.
// Each HTTP attempt is reported independently, including failed/retried attempts.
type HTTPReceipt struct {
	ConversationID string
	TurnID         string
	RequestID      string
	Purpose        RequestPurpose
	ServerID       string
	StatusCode     int
	Failed         bool
}

type httpReceiptObserverKey struct{}
type httpReceiptRequestKey struct{}
type relayIdempotencyKey struct{}

var providerDecorators struct {
	sync.RWMutex
	items []func(Config, Provider) Provider
}

// RegisterDecorator is for host init functions; factories still own protocol logic.
func RegisterDecorator(f func(Config, Provider) Provider) {
	providerDecorators.Lock()
	defer providerDecorators.Unlock()
	providerDecorators.items = append(providerDecorators.items, f)
}

func decorateProvider(cfg Config, p Provider) Provider {
	providerDecorators.RLock()
	items := append([]func(Config, Provider) Provider(nil), providerDecorators.items...)
	providerDecorators.RUnlock()
	for _, f := range items {
		p = f(cfg, p)
	}
	return p
}

// WithRelayReceipt preserves one admission identity across transport retries.
func WithRelayReceipt(ctx context.Context, id string) context.Context {
	return context.WithValue(ctx, relayIdempotencyKey{}, id)
}

func applyHTTPReceiptHeaders(req *http.Request) {
	if id, _ := req.Context().Value(relayIdempotencyKey{}).(string); id != "" {
		if req.Header == nil {
			req.Header = make(http.Header)
		}
		req.Header.Set("Idempotency-Key", id)
		req.Header.Set("X-WhaleStack-Receipt", "1")
	}
}

// WithHTTPReceiptObserver installs a host-owned, account-scoped observer. Capture
// the account identity at admission, not by reading the active account later.
// The callback must be concurrency-safe and must not panic.
func WithHTTPReceiptObserver(ctx context.Context, observe func(HTTPReceipt)) context.Context {
	return context.WithValue(ctx, httpReceiptObserverKey{}, observe)
}

// WithHTTPReceiptRequest stores only attribution, never the Request's messages.
func WithHTTPReceiptRequest(ctx context.Context, r Request) context.Context {
	return context.WithValue(ctx, httpReceiptRequestKey{}, HTTPReceipt{
		ConversationID: r.ConversationID, TurnID: r.ParentTaskID,
		RequestID: r.RequestID, Purpose: r.Purpose,
	})
}

func observeHTTPReceipt(ctx context.Context, resp *http.Response, err error) {
	observe, _ := ctx.Value(httpReceiptObserverKey{}).(func(HTTPReceipt))
	if observe == nil {
		return
	}
	r, _ := ctx.Value(httpReceiptRequestKey{}).(HTTPReceipt)
	r.Failed = err != nil
	if resp != nil {
		r.StatusCode = resp.StatusCode
		// This is correlation, not proof of settlement. The host must query its
		// confirmed billing endpoint before treating any ID as a ledger entry.
		r.ServerID = resp.Header.Get("X-Request-Id")
	}
	observe(r)
}

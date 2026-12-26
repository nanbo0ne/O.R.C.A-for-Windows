package billing

import (
	"context"
	"io"
	"net/http"
	"strings"
	"testing"
)

type balanceRoundTrip func(*http.Request) (*http.Response, error)

func (f balanceRoundTrip) RoundTrip(req *http.Request) (*http.Response, error) {
	return f(req)
}

func TestBalanceRequiresNonblankKeyBeforeTransport(t *testing.T) {
	const url = "https://billing.invalid/balance"
	calls := 0
	client := &http.Client{Transport: balanceRoundTrip(func(req *http.Request) (*http.Response, error) {
		calls++
		if req.Header.Get("Authorization") != "Bearer synthetic" {
			t.Error("unexpected authorization")
		}
		return &http.Response{StatusCode: 200, Body: io.NopCloser(strings.NewReader(`{"is_available":true}`))}, nil
	})}
	for _, key := range []string{"", " \t\n"} {
		if b, err := FetchWithClient(context.Background(), client, url, key); err != nil || b != nil || calls != 0 {
			t.Fatalf("missing key: balance=%v err=%v calls=%d", b, err, calls)
		}
	}
	b, err := FetchWithClient(context.Background(), client, url, " synthetic ")
	if err != nil || b == nil || !b.Available || calls != 1 {
		t.Fatalf("configured: balance=%v err=%v calls=%d", b, err, calls)
	}
}

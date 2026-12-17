package provider

import (
	"context"
	"errors"
	"io"
	"net/http"
	"strings"
	"testing"
)

func TestHTTPReceiptMetadataOnly(t *testing.T) {
	var got []HTTPReceipt
	ctx := WithHTTPReceiptObserver(context.Background(), func(r HTTPReceipt) { got = append(got, r) })
	ctx = WithHTTPReceiptRequest(ctx, Request{ConversationID: "session-a", ParentTaskID: "turn-a", RequestID: "local-a", Purpose: RequestPurposeCompaction,
		Messages: []Message{{Content: "PRIVATE_INPUT"}}})
	client := &http.Client{Transport: rtFunc(func(r *http.Request) (*http.Response, error) {
		return &http.Response{StatusCode: 200, Header: http.Header{"X-Request-Id": {"server-a"}}, Body: io.NopCloser(strings.NewReader("PRIVATE_OUTPUT"))}, nil
	})}
	resp, err := SendWithRetry(ctx, client, "fixture", "", newDummyReq)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	if len(got) != 1 || got[0] != (HTTPReceipt{ConversationID: "session-a", TurnID: "turn-a", RequestID: "local-a", Purpose: RequestPurposeCompaction, ServerID: "server-a", StatusCode: 200}) {
		t.Fatalf("unexpected metadata: %#v", got)
	}
	body, _ := io.ReadAll(resp.Body)
	if string(body) != "PRIVATE_OUTPUT" {
		t.Fatal("observer consumed response body")
	}
}

func TestHTTPReceiptFailureAndNoObserver(t *testing.T) {
	observeHTTPReceipt(context.Background(), nil, errors.New("PRIVATE_ERROR"))
	var got HTTPReceipt
	ctx := WithHTTPReceiptObserver(context.Background(), func(r HTTPReceipt) { got = r })
	ctx = WithHTTPReceiptRequest(ctx, Request{RequestID: "local-failure"})
	observeHTTPReceipt(ctx, nil, errors.New("PRIVATE_ERROR"))
	if !got.Failed || got.ServerID != "" || got.StatusCode != 0 || got.RequestID != "local-failure" {
		t.Fatalf("unexpected failure metadata: %#v", got)
	}
}

func TestHTTPReceiptReportsEachAttempt(t *testing.T) {
	var got []HTTPReceipt
	ctx := WithHTTPReceiptObserver(context.Background(), func(r HTTPReceipt) { got = append(got, r) })
	ctx = WithHTTPReceiptRequest(ctx, Request{RequestID: "local-retry"})
	// Reconnects call SendWithRetry again with the same attribution. Two server
	// IDs must survive even though the local request ID remains unchanged.
	for _, id := range []string{"server-one", "server-two"} {
		client := &http.Client{Transport: rtFunc(func(*http.Request) (*http.Response, error) {
			return &http.Response{StatusCode: 200, Header: http.Header{"X-Request-Id": {id}}, Body: io.NopCloser(strings.NewReader(""))}, nil
		})}
		resp, err := SendWithRetry(ctx, client, "fixture", "", newDummyReq)
		if err != nil {
			t.Fatal(err)
		}
		resp.Body.Close()
	}
	if len(got) != 2 || got[0].RequestID != got[1].RequestID || got[0].ServerID == got[1].ServerID {
		t.Fatalf("attempts collapsed: %#v", got)
	}
}

func TestHTTPReceiptIdempotencySurvivesRetry(t *testing.T) {
	var got []HTTPReceipt
	ctx := WithRelayReceipt(context.Background(), "00000000-0000-4000-8000-000000000001")
	ctx = WithHTTPReceiptObserver(ctx, func(r HTTPReceipt) { got = append(got, r) })
	count := 0
	client := &http.Client{Transport: rtFunc(func(r *http.Request) (*http.Response, error) {
		count++
		if r.Header.Get("Idempotency-Key") != "00000000-0000-4000-8000-000000000001" || r.Header.Get("X-WhaleStack-Receipt") != "1" {
			t.Fatal("retry changed admission identity")
		}
		code := 200
		if count == 1 {
			code = 500
		}
		return &http.Response{StatusCode: code, Header: make(http.Header), Body: io.NopCloser(strings.NewReader(""))}, nil
	})}
	resp, err := SendWithRetry(ctx, client, "fixture", "", newDummyReq)
	if err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()
	if count != 2 || len(got) != 2 || got[0].StatusCode != 500 || got[1].StatusCode != 200 {
		t.Fatal("retry receipts missing")
	}
}

func TestHTTPReceiptAlreadyAdmittedDoesNotReplay(t *testing.T) {
	var got HTTPReceipt
	ctx := WithHTTPReceiptObserver(WithRelayReceipt(context.Background(), "stable-fixture"), func(r HTTPReceipt) { got = r })
	count := 0
	client := &http.Client{Transport: rtFunc(func(r *http.Request) (*http.Response, error) {
		count++
		return &http.Response{StatusCode: 409, Header: http.Header{"X-Request-Id": {"request:00000000-0000-4000-8000-000000000001"}}, Body: io.NopCloser(strings.NewReader(`{"error":{"code":"request_already_admitted"}}`))}, nil
	})}
	_, err := SendWithRetry(ctx, client, "fixture", "", newDummyReq)
	if err == nil || count != 1 || got.StatusCode != 409 || got.ServerID == "" {
		t.Fatal("admitted request was retried or correlation lost")
	}
}

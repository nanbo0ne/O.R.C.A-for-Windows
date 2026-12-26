package anthropic

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/nanbo0ne/O.R.C.A-for-Windows/internal/provider"
)

func TestGatewayRejectsMessageRedirect(t *testing.T) {
	var requests, redirected, handlers atomic.Int32
	target := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		redirected.Add(1)
		w.WriteHeader(http.StatusForbidden)
	}))
	defer target.Close()
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		requests.Add(1)
		if r.URL.Path != "/team/v1/messages" || r.Method != http.MethodPost || r.Header.Get("x-api-key") != "test-secret" {
			t.Error("message endpoint, prefix or API key not preserved")
		}
		w.Header().Set("Location", target.URL+"/messages")
		w.WriteHeader(http.StatusTemporaryRedirect)
		_, _ = w.Write([]byte("untrusted-body-test-secret"))
	}))
	defer server.Close()
	shared := server.Client()
	shared.CheckRedirect = func(*http.Request, []*http.Request) error {
		handlers.Add(1)
		return nil
	}
	p, err := New(provider.Config{BaseURL: server.URL + "/team/v1/messages", APIKey: "test-secret", Model: "test", HTTPClient: shared})
	if err != nil {
		t.Fatal(err)
	}
	_, err = p.Stream(t.Context(), provider.Request{Messages: []provider.Message{{Role: provider.RoleUser, Content: "fixture"}}})
	if err == nil || strings.Contains(err.Error(), "test-secret") || requests.Load() != 1 || redirected.Load() != 0 || handlers.Load() != 0 {
		t.Fatalf("unexpected redirect result: error=%v requests=%d redirected=%d handlers=%d", err, requests.Load(), redirected.Load(), handlers.Load())
	}
	if shared.CheckRedirect == nil || shared.CheckRedirect(nil, nil) != nil || handlers.Load() != 1 {
		t.Fatal("original client's redirect policy changed")
	}
}

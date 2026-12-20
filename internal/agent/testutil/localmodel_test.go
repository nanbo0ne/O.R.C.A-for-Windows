package testutil

import (
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"sync/atomic"
	"testing"

	"github.com/nanbo0ne/O.R.C.A-for-Windows/internal/provider/openai"
)

func TestLocalBrowserModelUsesOnlyOptedInCatalog(t *testing.T) {
	var queries, redirects atomic.Int32
	var redirect atomic.Bool
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/v1/models" || r.Method != http.MethodGet || r.Header.Get("Authorization") != "" {
			redirects.Add(1)
			http.Error(w, "unexpected request", http.StatusBadRequest)
			return
		}
		queries.Add(1)
		if redirect.Load() {
			http.Redirect(w, r, "/unexpected", http.StatusFound)
			return
		}
		fmt.Fprint(w, `{"data":[{"id":"lens-main","generation":17,"originalName":"Qwen4-35B-A3B-uncensored-Q5_K_M-engram_Q8","reasoning":{"efforts":["none","low","medium","high","xhigh","max"],"default":"xhigh"}}]}`)
	}))
	defer server.Close()
	base := server.URL + "/v1"
	t.Setenv("ORCA_QA_MODEL_NAME", "lens-main")
	t.Setenv("ORCA_QA_MODEL_URL", base)
	t.Setenv("ORCA_QA_BROWSER_CATALOG", "1")
	_, cleanup, err := LocalModel()
	if err != nil {
		t.Fatal(err)
	}
	cleanup()
	if queries.Load() != 0 {
		t.Fatal("non-browser fixture read catalog")
	}
	p, cleanup, err := LocalBrowserModel(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	card := openai.LiveReasoning(p.Name(), base, "", "lens-main")
	capable := p.(interface{ RequiresBrowserToolChoice() bool })
	if !capable.RequiresBrowserToolChoice() || card.Generation != 17 || len(card.Efforts) != 4 ||
		card.Canonical("medium") != "high" || card.Canonical("max") != "xhigh" {
		t.Error("production capability resolution missing")
	}
	cleanup()
	if capable.RequiresBrowserToolChoice() {
		t.Fatal("capabilities survived isolated fixture cleanup")
	}
	redirect.Store(true)
	if _, closeModel, err := LocalBrowserModel(context.Background()); err == nil {
		closeModel()
		t.Fatal("redirect silently downgraded the test")
	}
	if queries.Load() != 2 || redirects.Load() != 0 {
		t.Fatalf("queries=%d unexpected requests=%d", queries.Load(), redirects.Load())
	}
}

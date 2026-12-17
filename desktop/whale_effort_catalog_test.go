package main

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"reflect"
	"testing"

	"github.com/nanbo0ne/O.R.C.A-for-Windows/internal/boot"
	"github.com/nanbo0ne/O.R.C.A-for-Windows/internal/config"
	"github.com/nanbo0ne/O.R.C.A-for-Windows/internal/provider"
	"github.com/nanbo0ne/O.R.C.A-for-Windows/internal/provider/openai"
)

func TestWhaleLiveEffortToHTTP(t *testing.T) {
	requests := make(chan string, 8)
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/v1/models" {
			fmt.Fprint(w, `{"data":[{"id":"lens-main","generation":31,"capabilities":{"reasoning_status":"confirmed","reasoning_efforts":["none","low","xhigh","max"],"default_effort":"xhigh","reasoning_revision":2}}]}`)
			return
		}
		var body struct {
			Effort string `json:"reasoning_effort"`
		}
		if r.URL.Path != "/v1/chat/completions" || json.NewDecoder(r.Body).Decode(&body) != nil {
			t.Errorf("bad inference path or payload")
		}
		requests <- body.Effort
		w.Header().Set("Content-Type", "text/event-stream")
		fmt.Fprint(w, "data: {\"choices\":[{\"delta\":{\"content\":\"ok\"},\"finish_reason\":\"stop\"}]}\n\ndata: [DONE]\n\n")
	}))
	defer server.Close()
	base := server.URL + "/v1"
	key := "local-synthetic"
	t.Setenv(whaleStackKeyEnv, key)
	entry := &config.ProviderEntry{Name: whaleStackProvider, Kind: "openai", Model: "lens-main", APIKeyEnv: whaleStackKeyEnv, BaseURL: base}
	catalog, err := fetchWhaleCatalog(server.Client(), base, key)
	if err != nil {
		t.Fatal(err)
	}
	publishWhaleCatalog(base, key, catalog)
	defer publishWhaleCatalog("", "", nil)
	check := func(want []string, wantDef, wantSource string) {
		t.Helper()
		e, s := config.CatalogEffortEntry(entry)
		cap := config.EffortCapabilityForEntry(e)
		if !reflect.DeepEqual(cap.Levels, want) || cap.Default != wantDef || s != wantSource {
			t.Fatalf("wrong capability: %+v, source=%s", cap, s)
		}
	}
	send := func(p provider.Provider, want string) {
		t.Helper()
		stream, err := p.Stream(context.Background(), provider.Request{Messages: []provider.Message{{Role: "user", Content: "hi"}}})
		if err != nil {
			t.Fatal(err)
		}
		for range stream {
		}
		select {
		case got := <-requests:
			if got != want {
				t.Fatalf("got %q, want %q", got, want)
			}
		default:
			t.Fatal("no request")
		}
	}
	build := func(level string) provider.Provider {
		e := *entry
		e.Effort = level
		selected, source := config.CatalogEffortEntry(&e)
		if source == "manual" {
			e = *selected
		}
		p, err := boot.NewProvider(&e)
		if err != nil {
			t.Fatal(err)
		}
		return p
	}
	check([]string{"auto", "none", "low", "xhigh", "max"}, "xhigh", "catalog")
	send(build(""), "")
	send(build("none"), "none")
	old := build("max")
	send(old, "max")
	catalog[0].Generation++
	catalog[0].Capabilities.Efforts = []string{"low", "high"}
	catalog[0].Capabilities.Default = "low"
	publishWhaleCatalog(base, key, catalog)
	check([]string{"auto", "low", "high"}, "low", "catalog")
	send(old, "")
	if compatibleTabEffort(entry, ptrEffort("max")) != nil {
		t.Fatal("stale level persisted")
	}
	publishWhaleCatalog(base, "other-owner", catalog)
	check([]string{"auto", "low", "medium", "high", "xhigh", "max"}, "auto", "manual")
	send(build("xhigh"), "xhigh")
	send(build("max"), "max")
}

func TestWhaleConfirmedEffortsAndColdOff(t *testing.T) {
	t.Setenv(whaleStackKeyEnv, "qa-only")
	entry := &config.ProviderEntry{Name: whaleStackProvider, Kind: "openai", Model: "lens-main", BaseURL: "https://qa.invalid/v1", APIKeyEnv: whaleStackKeyEnv}
	defer publishWhaleCatalog("", "", nil)
	publishWhaleCatalog(entry.BaseURL, entry.APIKey(), nil)
	if v := restoreTabEffort(entry, true, ptrEffort("none")); v == nil || *v != "none" {
		t.Fatal("lost preference on cold start")
	}
	if v := restoreTabEffort(entry, false, ptrEffort("none")); v != nil {
		t.Fatal("off carried to a different unknown model")
	}
	var rows whaleCatalog
	if err := json.Unmarshal([]byte(`[{"id":"lens-main","generation":55,"context_length":1048576,"capabilities":{"reasoning_status":"confirmed","reasoning_efforts":["none","low","medium","high","xhigh","max"],"reasoning_aliases":{"medium":"high","max":"xhigh"},"reasoning_distinct_efforts":["none","low","high","xhigh"],"default_effort":"xhigh"}}]`), &rows); err != nil {
		t.Fatal(err)
	}
	publishWhaleCatalog(entry.BaseURL, entry.APIKey(), rows)
	e, source := config.CatalogEffortEntry(entry)
	if source != "catalog" || !reflect.DeepEqual(e.SupportedEfforts, []string{"none", "low", "high", "xhigh"}) {
		t.Fatalf("wrong distinct levels %+v", e.SupportedEfforts)
	}
	for saved, want := range map[string]string{"none": "none", "medium": "high", "max": "xhigh", "high": "high", "": ""} {
		v := restoreTabEffort(entry, true, &saved)
		if v == nil || *v != want {
			t.Errorf("lost effective level of %q", saved)
		}
	}
	rows[0].Capabilities.Distinct = []string{"low", "none", "maximal"}
	publishWhaleCatalog(entry.BaseURL, entry.APIKey(), rows)
	if v := restoreTabEffort(entry, true, ptrEffort("max")); v != nil {
		t.Fatal("alias bypassed current access restrictions")
	}
}

func TestWhaleTransientSlotGap(t *testing.T) {
	a := whaleSignOutFixture(t)
	var calls int
	a.whaleSignIn.client = &http.Client{Transport: whaleTransport(func(*http.Request) (*http.Response, error) {
		calls++
		if calls == 2 {
			return whaleResponse(`{"data":[]}`), nil
		}
		return whaleResponse(fmt.Sprintf(`{"data":[{"id":"lens-main","context_length":%d,"generation":%d}]}`, calls*8192, calls)), nil
	})}
	if _, err := a.WhaleStackRefreshModels(); err != nil {
		t.Fatal(err)
	}
	got, err := a.WhaleStackRefreshModels()
	if err != nil || calls != 3 || got.ModelContextWindows["lens-main"] != 3*8192 {
		t.Fatalf("did not confirm temporary slot gap: calls=%d,err=%v", calls, err)
	}
}

func TestLensEffortCatalogAndExplicitOptOut(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		fmt.Fprint(w, `{"data":[{"id":"slot","reasoning":{"efforts":["none","high","high","bogus","max"],"default":"max"}},{"id":"plain","reasoning":false}]}`)
	}))
	defer server.Close()
	entry := &config.ProviderEntry{Name: "direct-cap-test", Kind: "openai", Model: "slot", BaseURL: server.URL + "/v1"}
	defer openai.PublishReasoning(entry.Name, "", "", nil)
	if _, err := entry.FetchModelMetadata(context.Background()); err != nil {
		t.Fatal(err)
	}
	e, source := config.CatalogEffortEntry(entry)
	if source != "catalog" || e.DefaultEffort != "max" || !reflect.DeepEqual(e.SupportedEfforts, []string{"none", "high", "max"}) {
		t.Fatal("ignored live capabilities")
	}
	entry.Model = "plain"
	e, _ = config.CatalogEffortEntry(entry)
	if config.EffortCapabilityForEntry(e).Supported {
		t.Fatal("overrode explicit false")
	}
	entry.Model = "slot"
	entry.ReasoningProtocol = "none"
	e, _ = config.CatalogEffortEntry(entry)
	if config.EffortCapabilityForEntry(e).Supported {
		t.Fatal("overrode provider setting")
	}
}

func TestDirectAndAccountCatalogAgreeOnCurrentSlots(t *testing.T) {
	const body = `{"data":[{"id":"lens-main","generation":340,"context_length":1048576,"display_name":"Qwen4-35B-A3B-uncensored-Q5_K_M-engram_Q8","capabilities":{"reasoning_status":"confirmed","default_effort":"xhigh","reasoning_efforts":["none","low","medium","high","xhigh","max"]}}]}`
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { fmt.Fprint(w, body) }))
	defer srv.Close()
	e := &config.ProviderEntry{Name: "direct-card", Kind: "openai", Model: "lens-main", BaseURL: srv.URL + "/v1"}
	defer openai.PublishReasoning(e.Name, "", "", nil)
	if _, err := e.FetchModelMetadata(context.Background()); err != nil {
		t.Fatal(err)
	}
	direct := openai.LiveReasoning(e.Name, e.BaseURL, "", e.Model)
	rows, err := fetchWhaleCatalog(srv.Client(), e.BaseURL, "test")
	if err != nil {
		t.Fatal(err)
	}
	publishWhaleCatalog(e.BaseURL, "test", rows)
	defer publishWhaleCatalog("", "", nil)
	acct := openai.LiveReasoning(whaleStackProvider, e.BaseURL, "test", e.Model)
	if !reflect.DeepEqual(direct, acct) || !reflect.DeepEqual(acct.Efforts, []string{"none", "low", "high", "xhigh"}) {
		t.Fatalf("different sources: %+v %+v", direct, acct)
	}
}

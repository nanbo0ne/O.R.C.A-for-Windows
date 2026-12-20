package testutil

import (
	"context"
	"fmt"
	"net"
	"net/http"
	"net/url"
	"os"
	"time"

	"github.com/nanbo0ne/O.R.C.A-for-Windows/internal/provider"
	"github.com/nanbo0ne/O.R.C.A-for-Windows/internal/provider/openai"
)

// LocalModel is only for explicitly opted-in, synthetic acceptance tests. Never
// resolve a hostname, inherit the app's credentials, use a proxy, or follow redirects.
func LocalModel() (provider.Provider, func(), error) {
	return localModel(context.Background(), false)
}

// LocalBrowserModel can also exercise the actual desktop catalog contract.
// The opt-in run must fail rather than silently falling back to generic JSON.
func LocalBrowserModel(ctx context.Context) (provider.Provider, func(), error) {
	return localModel(ctx, os.Getenv("ORCA_QA_BROWSER_CATALOG") == "1")
}

func localModel(ctx context.Context, catalog bool) (provider.Provider, func(), error) {
	raw := os.Getenv("ORCA_QA_MODEL_URL")
	name := os.Getenv("ORCA_QA_MODEL_NAME")
	u, err := url.Parse(raw)
	if err != nil || u.Scheme != "http" || u.Port() == "" || u.Path != "/v1" || u.User != nil || u.RawQuery != "" || u.Fragment != "" || name == "" {
		return nil, nil, fmt.Errorf("expected a local HTTP /v1 endpoint and test model name")
	}
	ip := net.ParseIP(u.Hostname())
	if !ip.IsLoopback() && !ip.IsPrivate() {
		return nil, nil, fmt.Errorf("only literal local IP addresses are permitted")
	}
	tr := &http.Transport{DialContext: (&net.Dialer{Timeout: 5 * time.Second}).DialContext}
	client := &http.Client{Transport: tr, Timeout: 60 * time.Second, CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}
	cfg := provider.Config{Name: "isolated-qa", Model: name, BaseURL: raw, HTTPClient: client}
	if catalog {
		cfg.Name = "isolated-qa-catalog"
		items, err := openai.FetchModelMetadataWithClient(ctx, client, raw+"/models", "")
		if err != nil {
			tr.CloseIdleConnections()
			return nil, nil, fmt.Errorf("isolated model card request failed")
		}
		var card openai.CatalogReasoning
		for _, item := range items {
			if item.ID == name {
				card = item.Reasoning
			}
		}
		if name != "lens-main" || card.Generation <= 0 {
			tr.CloseIdleConnections()
			return nil, nil, fmt.Errorf("current Lens card required for structured acceptance")
		}
		cfg.Extra = map[string]any{"catalog_effort": true}
		openai.PublishReasoning(cfg.Name, raw, "", map[string]openai.CatalogReasoning{name: card})
	}
	closeModel := func() {
		tr.CloseIdleConnections()
		if catalog {
			openai.PublishReasoning(cfg.Name, raw, "", nil)
		}
	}
	p, err := openai.New(cfg)
	if err != nil {
		closeModel()
		return nil, nil, err
	}
	return p, closeModel, nil
}

//go:build windows && production && browserlive

package main

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/nanbo0ne/O.R.C.A-for-Windows/internal/provider"
	openai "github.com/nanbo0ne/O.R.C.A-for-Windows/internal/provider/openai"
)

type browserLiveCatalogTiming struct {
	ElapsedMS int64                   `json:"elapsed_ms"`
	Reasoning openai.CatalogReasoning `json:"reasoning"`
}

func (t *browserLiveTrace) recordCatalog(v browserLiveCatalogTiming) {
	if t == nil {
		return
	}
	t.mu.Lock()
	defer t.mu.Unlock()
	v.Reasoning.Efforts = append([]string(nil), v.Reasoning.Efforts...)
	t.catalog = &v
}

// GET only, no key, no redirect and no proxy (client is the dedicated LAN
// transport). Reuse the adapter's declaration parser; never infer capabilities
// from a model name, or synthesize an effort level missing from the catalog.
func browserLiveLensCatalog(ctx context.Context, client *http.Client, base, model string) (map[string]openai.CatalogReasoning, error) {
	ctx, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, strings.TrimRight(base, "/")+"/models", nil)
	if err != nil {
		return nil, errors.New("Lens catalog request invalid")
	}
	req.Header.Set("Accept", "application/json")
	response, err := client.Do(req)
	if err != nil {
		if ctx.Err() != nil {
			return nil, ctx.Err()
		}
		return nil, errors.New("Lens catalog GET failed")
	}
	defer response.Body.Close()
	if response.StatusCode != http.StatusOK {
		return nil, errors.New("Lens catalog status rejected")
	}
	body, err := io.ReadAll(io.LimitReader(response.Body, 256*1024+1))
	if err != nil || len(body) > 256*1024 {
		return nil, errors.New("Lens catalog body rejected")
	}
	var envelope struct {
		Data []struct {
			ID           string                  `json:"id"`
			Generation   int64                   `json:"generation"`
			OriginalName string                  `json:"originalName"`
			Reasoning    openai.CatalogReasoning `json:"reasoning"`
		} `json:"data"`
	}
	if json.Unmarshal(body, &envelope) != nil {
		return nil, errors.New("Lens catalog JSON rejected")
	}
	var found *openai.CatalogReasoning
	for _, v := range envelope.Data {
		if v.ID == model {
			if found != nil {
				return nil, errors.New("Lens catalog duplicate model")
			}
			copy := v.Reasoning.ForLens(v.ID, v.OriginalName, v.Generation)
			copy.Generation = v.Generation
			found = &copy
		}
	}
	if found == nil {
		return nil, errors.New("Lens catalog requested model missing")
	}
	return map[string]openai.CatalogReasoning{model: *found}, nil
}
func browserLiveReasoningLabel(v string) string {
	if v == "" {
		return "omitted"
	}
	if len(openai.DeclaredReasoning([]string{v}, "").Efforts) == 1 {
		return v
	}
	return "unknown"
}

type browserLiveRoundTripFunc func(*http.Request) (*http.Response, error)

func (f browserLiveRoundTripFunc) RoundTrip(r *http.Request) (*http.Response, error) { return f(r) }

func TestBrowserLiveLensCatalogSynthetic(t *testing.T) {
	for _, raw := range []string{`{"efforts":["none","low","xhigh"],"default":"xhigh"}`, `{"efforts":["high"],"default":"high"}`, `true`, `false`} {
		t.Run(raw, func(t *testing.T) {
			calls := 0
			client := &http.Client{Transport: browserLiveRoundTripFunc(func(r *http.Request) (*http.Response, error) {
				calls++
				if r.Method != "GET" || r.URL.String() != "http://10.23.45.67:18182/v1/models" || r.Header.Get("Authorization") != "" {
					t.Fatal("catalog request changed endpoint, method, or key")
				}
				return &http.Response{StatusCode: 200, Header: make(http.Header), Body: io.NopCloser(strings.NewReader(`{"data":[{"id":"lens-main","reasoning":` + raw + `}]}`))}, nil
			})}
			catalog, err := browserLiveLensCatalog(context.Background(), client, "http://10.23.45.67:18182/v1", "lens-main")
			if err != nil || calls != 1 {
				t.Fatal("synthetic catalog failed", err)
			}
			var want openai.CatalogReasoning
			_ = json.Unmarshal([]byte(raw), &want)
			got, _ := json.Marshal(catalog["lens-main"])
			expected, _ := json.Marshal(want)
			if string(got) != string(expected) {
				t.Fatal("capability inferred instead of declared")
			}
		})
	}
}

func TestBrowserLiveLensCatalogRejectsSynthetic(t *testing.T) {
	for _, body := range []string{`{`, `{"data":[]}`, `{"data":[{"id":"different"}]}`, `{"data":[{"id":"lens-main"},{"id":"lens-main"}]}`, strings.Repeat(" ", 256*1024+1)} {
		client := &http.Client{Transport: browserLiveRoundTripFunc(func(*http.Request) (*http.Response, error) {
			return &http.Response{StatusCode: 200, Header: make(http.Header), Body: io.NopCloser(strings.NewReader(body))}, nil
		})}
		if _, err := browserLiveLensCatalog(context.Background(), client, "http://10.23.45.67:18182/v1", "lens-main"); err == nil {
			t.Fatal("missing, ambiguous or invalid catalog accepted")
		}
	}
	client := browserLiveHTTPClient(false)
	client.Transport.(*http.Transport).CloseIdleConnections()
	calls := 0
	client.Transport = browserLiveRoundTripFunc(func(*http.Request) (*http.Response, error) {
		calls++
		return &http.Response{StatusCode: 302, Header: http.Header{"Location": []string{"http://10.23.45.68:18182/v1/models"}}, Body: io.NopCloser(strings.NewReader(""))}, nil
	})
	if _, err := browserLiveLensCatalog(context.Background(), client, "http://10.23.45.67:18182/v1", "lens-main"); err == nil || calls != 1 {
		t.Fatal("catalog redirect followed")
	}
}

// Uses the real OpenAI adapter with an in-memory transport, not a local socket.
// The none expectation is conditional on the SERVER declaration in each case.
func TestBrowserLiveLensCatalogWireSynthetic(t *testing.T) {
	for _, levels := range [][]string{{"none", "xhigh"}, {"high"}, nil} {
		name := "synthetic-browser-catalog-" + browserID()
		base, key := "http://127.0.0.1:18181/v1", "synthetic-relay-key"
		spec := openai.DeclaredReasoning(levels, "")
		openai.PublishReasoning(name, base, key, map[string]openai.CatalogReasoning{"lens-main": spec})
		func() {
			defer openai.PublishReasoning(name, base, key, nil)
			var wire map[string]json.RawMessage
			client := &http.Client{Transport: browserLiveRoundTripFunc(func(r *http.Request) (*http.Response, error) {
				if err := json.NewDecoder(r.Body).Decode(&wire); err != nil {
					t.Fatal(err)
				}
				return &http.Response{StatusCode: 200, Header: http.Header{"Content-Type": []string{"text/event-stream"}}, Body: io.NopCloser(strings.NewReader("data: {\"choices\":[{\"delta\":{\"content\":\"synthetic\"},\"finish_reason\":\"stop\"}]}\n\ndata: [DONE]\n\n"))}, nil
			})}
			p, err := openai.New(provider.Config{Name: name, BaseURL: base, APIKey: key, Model: "lens-main", HTTPClient: client, Extra: map[string]any{"catalog_effort": true}})
			if err != nil {
				t.Fatal(err)
			}
			ctx, cancel := context.WithTimeout(context.Background(), time.Second)
			defer cancel()
			stream, err := p.Stream(ctx, provider.Request{DisableThinking: true, MaxTokens: 32, Messages: []provider.Message{{Role: provider.RoleUser, Content: "synthetic"}}})
			if err != nil {
				t.Fatal(err)
			}
			for chunk := range stream {
				if chunk.Type == provider.ChunkError {
					t.Fatal("synthetic adapter stream failed")
				}
			}
			var effort string
			_ = json.Unmarshal(wire["reasoning_effort"], &effort)
			want := ""
			for _, v := range spec.Efforts {
				if v == "none" {
					want = "none"
				}
			}
			if effort != want {
				t.Fatalf("catalog DisableThinking contract: got %q want %q", effort, want)
			}
			if _, ok := wire["chat_template_kwargs"]; ok {
				t.Fatal("fixture rewrote model template")
			}
		}()
		if len(openai.LiveReasoning(name, base, key, "lens-main").Efforts) != 0 {
			t.Fatal("test catalog leaked")
		}
	}
}

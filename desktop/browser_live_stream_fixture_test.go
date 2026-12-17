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
)

type browserLiveStreamLimits struct{ firstToken, idle, total time.Duration }

func (l browserLiveStreamLimits) defaults() browserLiveStreamLimits {
	if l.firstToken <= 0 {
		l.firstToken = 90 * time.Second
	}
	if l.idle <= 0 {
		l.idle = 45 * time.Second
	}
	if l.total <= 0 {
		l.total = browserModelResponseTimeout
	}
	return l
}

type browserLiveStreamTimeout struct{ stage string }

func (e *browserLiveStreamTimeout) Error() string {
	return "browser acceptance stream timeout: " + e.stage
}
func (e *browserLiveStreamTimeout) Unwrap() error { return context.DeadlineExceeded }

// Only timings/counters leave this fixture. Never record content, reasoning,
// URL, credentials, request bodies, or raw error strings.
type browserLiveStreamTiming struct {
	Phase             string `json:"phase"`
	QueueMS           int64  `json:"queue_ms"`
	OpenMS            int64  `json:"stream_open_ms"`
	FirstChunkMS      int64  `json:"first_chunk_ms"`
	FirstTokenMS      int64  `json:"first_token_ms"`
	ElapsedMS         int64  `json:"elapsed_ms"`
	TextBytes         int    `json:"text_bytes"`
	ReasoningBytes    int    `json:"reasoning_bytes"`
	ToolCalls         int    `json:"tool_calls"`
	Done              bool   `json:"done"`
	Outcome           string `json:"outcome"`
	DisableThinking   bool   `json:"disable_thinking"`
	ParentRemainingMS int64  `json:"parent_remaining_ms"`
	FirstTokenLimitMS int64  `json:"first_token_limit_ms"`
	IdleLimitMS       int64  `json:"idle_limit_ms"`
	ResponseLimitMS   int64  `json:"response_limit_ms"`
}
type browserLiveHTTPTiming struct {
	HeadersMS       int64  `json:"headers_ms"`
	FirstBodyByteMS int64  `json:"first_body_byte_ms"`
	ElapsedMS       int64  `json:"elapsed_ms"`
	ResponseBytes   int64  `json:"response_bytes"`
	Status          int    `json:"status"`
	Direct          bool   `json:"direct"`
	CatalogEnabled  bool   `json:"catalog_enabled"`
	ReasoningEffort string `json:"reasoning_effort"`
	Outcome         string `json:"outcome"`
}
type browserLiveTimedBody struct {
	io.Reader
	start  time.Time
	timing *browserLiveHTTPTiming
}

func (r *browserLiveTimedBody) Read(b []byte) (int, error) {
	n, e := r.Reader.Read(b)
	if n > 0 {
		if r.timing.FirstBodyByteMS < 0 {
			r.timing.FirstBodyByteMS = time.Since(r.start).Milliseconds()
		}
		r.timing.ResponseBytes += int64(n)
	}
	return n, e
}

func browserLiveHTTPClient(deepseek bool) *http.Client {
	transport := http.DefaultTransport.(*http.Transport).Clone()
	// Both legs of local inference bypass proxy configuration. Hosted HTTPS
	// retains explicit process proxy policy, without reading user config files.
	if !deepseek {
		transport.Proxy = nil
	}
	transport.ResponseHeaderTimeout = 90 * time.Second
	client := &http.Client{Transport: transport, CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}
	if deepseek {
		client.Timeout = 60 * time.Second
	}
	return client
}
func browserLiveStreamOutcome(err error) string {
	var timeout *browserLiveStreamTimeout
	if errors.As(err, &timeout) {
		return timeout.stage + "_timeout"
	}
	if err == nil {
		return "complete"
	}
	return browserLiveFailureCode(err)
}
func (t *browserLiveTrace) recordStream(v browserLiveStreamTiming) {
	if t == nil {
		return
	}
	t.mu.Lock()
	defer t.mu.Unlock()
	if len(t.streams) < 80 {
		t.streams = append(t.streams, v)
	}
}
func (t *browserLiveTrace) recordHTTP(v browserLiveHTTPTiming) {
	if t == nil {
		return
	}
	t.mu.Lock()
	defer t.mu.Unlock()
	if len(t.http) < 80 {
		t.http = append(t.http, v)
	}
}

func (p *browserLiveProvider) stream(ctx context.Context, req provider.Request, queued time.Time) (<-chan provider.Chunk, error) {
	l := p.limits.defaults()
	start := time.Now()
	d := browserLiveStreamTiming{Phase: browserLiveRequestPhase(req), QueueMS: start.Sub(queued).Milliseconds(), FirstChunkMS: -1, FirstTokenMS: -1, DisableThinking: req.DisableThinking}
	d.ParentRemainingMS = -1
	if deadline, ok := ctx.Deadline(); ok {
		d.ParentRemainingMS = time.Until(deadline).Milliseconds()
	}
	d.FirstTokenLimitMS, d.IdleLimitMS, d.ResponseLimitMS = l.firstToken.Milliseconds(), l.idle.Milliseconds(), l.total.Milliseconds()
	streamCtx, cancel := context.WithCancelCause(ctx)
	first := time.AfterFunc(l.firstToken, func() { cancel(&browserLiveStreamTimeout{stage: "first_token"}) })
	total := time.AfterFunc(l.total, func() { cancel(&browserLiveStreamTimeout{stage: "total"}) })
	var usage *provider.Usage
	finish := func(err error) {
		first.Stop()
		total.Stop()
		cancel(context.Canceled)
		d.ElapsedMS = time.Since(start).Milliseconds()
		d.Outcome = browserLiveStreamOutcome(err)
		p.trace.recordStream(d)
		p.trace.fail(err, false)
		p.budget.finish(usage, p.deepseek)
		<-p.serial
	}
	source, err := p.inner.Stream(streamCtx, req)
	d.OpenMS = time.Since(start).Milliseconds()
	if err != nil {
		if streamCtx.Err() != nil {
			err = context.Cause(streamCtx)
		}
		finish(err)
		return nil, err
	}
	out := make(chan provider.Chunk, 64)
	go func() {
		var result error
		defer func() { finish(result); close(out) }()
		idle := time.NewTimer(time.Hour)
		idle.Stop()
		defer idle.Stop()
		sendError := func(e error) {
			select {
			case out <- provider.Chunk{Type: provider.ChunkError, Err: e}:
			case <-ctx.Done():
			case <-time.After(time.Second):
			}
		}
		fail := func(e error) { result = e; sendError(e) }
		for {
			select {
			case <-streamCtx.Done():
				fail(context.Cause(streamCtx))
				return
			case <-idle.C:
				cancel(&browserLiveStreamTimeout{stage: "idle"})
				fail(context.Cause(streamCtx))
				return
			case chunk, ok := <-source:
				if !ok {
					if streamCtx.Err() != nil {
						fail(context.Cause(streamCtx))
					} else {
						fail(io.ErrUnexpectedEOF)
					}
					return
				}
				if streamCtx.Err() != nil {
					fail(context.Cause(streamCtx))
					return
				}
				if d.FirstChunkMS < 0 {
					d.FirstChunkMS = time.Since(start).Milliseconds()
				}
				progress := (chunk.Type == provider.ChunkText || chunk.Type == provider.ChunkReasoning) && chunk.Text != "" || (chunk.Type == provider.ChunkToolCall || chunk.Type == provider.ChunkToolCallStart) && chunk.ToolCall != nil
				if progress {
					if d.FirstTokenMS < 0 {
						d.FirstTokenMS = time.Since(start).Milliseconds()
						first.Stop()
					}
					if !idle.Stop() {
						select {
						case <-idle.C:
						default:
						}
					}
					idle.Reset(l.idle)
				}
				switch chunk.Type {
				case provider.ChunkText:
					d.TextBytes += len(chunk.Text)
				case provider.ChunkReasoning:
					d.ReasoningBytes += len(chunk.Text)
				case provider.ChunkUsage:
					if chunk.Usage != nil {
						copy := *chunk.Usage
						usage = &copy
					}
				case provider.ChunkToolCall:
					if chunk.ToolCall != nil {
						d.ToolCalls++
						p.trace.recordCanvasDecision(*chunk.ToolCall)
					}
				case provider.ChunkError:
					if streamCtx.Err() != nil {
						chunk.Err = context.Cause(streamCtx)
					}
					if chunk.Err == nil {
						chunk.Err = errors.New("browser acceptance source failed")
					}
					result = chunk.Err
				case provider.ChunkDone:
					d.Done = true
				}
				select {
				case out <- chunk:
				case <-streamCtx.Done():
					fail(context.Cause(streamCtx))
					return
				}
				if chunk.Type == provider.ChunkDone || chunk.Type == provider.ChunkError {
					return
				}
			}
		}
	}()
	return out, nil
}

// Channel-only tests: no sockets, local HTTP server, Wails, or model process.
func TestBrowserLiveStreamTimingSynthetic(t *testing.T) {
	for _, kind := range []string{"first_token", "open_stall", "usage_only", "idle", "total", "truncated", "complete", "parent"} {
		t.Run(kind, func(t *testing.T) {
			trace := &browserLiveTrace{}
			limits := browserLiveStreamLimits{firstToken: 100 * time.Millisecond, idle: 100 * time.Millisecond, total: 300 * time.Millisecond}
			if kind == "first_token" || kind == "open_stall" || kind == "usage_only" {
				limits.firstToken = 15 * time.Millisecond
			}
			if kind == "idle" {
				limits.idle = 15 * time.Millisecond
			}
			if kind == "total" {
				limits.total = 30 * time.Millisecond
			}
			ctx, cancel := context.WithCancel(context.Background())
			defer cancel()
			var requested bool
			inner := &controlTestProvider{stream: func(c context.Context, r provider.Request) (<-chan provider.Chunk, error) {
				requested = r.DisableThinking && provider.RequestReplayDisabled(c)
				if kind == "open_stall" {
					<-c.Done()
					return nil, c.Err()
				}
				out := make(chan provider.Chunk)
				go func() {
					defer close(out)
					send := func(v provider.Chunk) bool {
						select {
						case out <- v:
							return true
						case <-c.Done():
							return false
						}
					}
					if kind == "parent" {
						cancel()
						<-c.Done()
						return
					}
					if kind == "first_token" {
						<-c.Done()
						return
					}
					if kind == "usage_only" {
						send(provider.Chunk{Type: provider.ChunkUsage, Usage: &provider.Usage{}})
						<-c.Done()
						return
					}
					if !send(provider.Chunk{Type: provider.ChunkText, Text: `{"satisfied":true,"reason":"synthetic"}`}) {
						return
					}
					if kind == "truncated" {
						return
					}
					if kind == "complete" {
						send(provider.Chunk{Type: provider.ChunkDone})
						return
					}
					if kind == "idle" {
						<-c.Done()
						return
					}
					for {
						select {
						case <-c.Done():
							return
						case <-time.After(3 * time.Millisecond):
							if !send(provider.Chunk{Type: provider.ChunkReasoning, Text: "synthetic progress"}) {
								return
							}
						}
					}
				}()
				return out, nil
			}}
			p := &browserLiveProvider{inner: inner, budget: newBrowserLiveBudget(1, 1), serial: make(chan struct{}, 1), trace: trace, limits: limits, lens: true}
			body, _, err := collectBrowserResponse(ctx, p, nil, nil)
			if !requested {
				t.Fatal("request flags lost")
			}
			if kind == "complete" {
				if err != nil || browserVerifyVerdict(body, nil) != nil {
					t.Fatal("complete verdict rejected", err)
				}
			} else if err == nil {
				t.Fatal("incomplete response accepted")
			}
			if kind == "first_token" || kind == "open_stall" || kind == "usage_only" || kind == "idle" || kind == "total" {
				var timeout *browserLiveStreamTimeout
				stage := kind
				if kind == "open_stall" || kind == "usage_only" {
					stage = "first_token"
				}
				if !errors.As(err, &timeout) || timeout.stage != stage || !errors.Is(err, context.DeadlineExceeded) || errors.Is(err, io.ErrUnexpectedEOF) {
					t.Fatal("timeout became EOF or wrong phase", err)
				}
			}
			if kind == "parent" && !errors.Is(err, context.Canceled) {
				t.Fatal("parent cancel lost", err)
			}
			// Error delivery can precede bookkeeping; wait only for this in-memory stream.
			deadline := time.Now().Add(time.Second)
			for {
				trace.mu.Lock()
				n := len(trace.streams)
				trace.mu.Unlock()
				if n > 0 {
					break
				}
				if time.Now().After(deadline) {
					t.Fatal("missing timing receipt")
				}
				time.Sleep(time.Millisecond)
			}
			var row browserLiveCaseReport
			trace.copyTo(&row)
			if len(row.Streams) != 1 || row.Streams[0].Phase != "completion_verification" || row.Streams[0].Done != (kind == "complete") {
				t.Fatal("bad stream receipt", row.Streams)
			}
			if kind == "first_token" && row.Streams[0].FirstTokenMS != -1 {
				t.Fatal("invented first token")
			}
			wire, _ := json.Marshal(row.Streams)
			if strings.Contains(string(wire), "synthetic progress") || strings.Contains(string(wire), "satisfied") {
				t.Fatal("content leaked into timings")
			}
		})
	}
}

func TestBrowserLiveTransportSynthetic(t *testing.T) {
	client := browserLiveHTTPClient(false)
	transport := client.Transport.(*http.Transport)
	defer transport.CloseIdleConnections()
	if client.Timeout != 0 || transport.Proxy != nil || transport.ResponseHeaderTimeout != 90*time.Second {
		t.Fatal("hidden timeout or proxy on local route")
	}
	paid := browserLiveHTTPClient(true)
	defer paid.Transport.(*http.Transport).CloseIdleConnections()
	if paid.Timeout != 60*time.Second {
		t.Fatal("paid fixture timeout changed")
	}
}

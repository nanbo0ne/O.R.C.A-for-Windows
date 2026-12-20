package provider

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"strings"
	"sync/atomic"
	"syscall"
	"testing"
	"time"
)

type rtFunc func(*http.Request) (*http.Response, error)

func (f rtFunc) RoundTrip(r *http.Request) (*http.Response, error) { return f(r) }

func statusResp(status int, hdr map[string]string) *http.Response {
	h := http.Header{}
	for k, v := range hdr {
		h.Set(k, v)
	}
	return &http.Response{StatusCode: status, Body: io.NopCloser(strings.NewReader("body")), Header: h}
}

func newDummyReq(ctx context.Context) (*http.Request, error) {
	return http.NewRequestWithContext(ctx, http.MethodPost, "http://x/y", nil)
}

func TestRetryableStatus(t *testing.T) {
	for _, s := range []int{408, 429, 500, 502, 503, 504, 529, 599} {
		if !RetryableStatus(s) {
			t.Errorf("status %d should be retryable", s)
		}
	}
	for _, s := range []int{200, 400, 401, 402, 403, 404, 422} {
		if RetryableStatus(s) {
			t.Errorf("status %d should not be retryable", s)
		}
	}
}

func TestWithoutRequestReplayPreservesSingleAdmission(t *testing.T) {
	for _, status := range []int{0, 408, 429, 500, 502, 503, 504} {
		t.Run(fmt.Sprint(status), func(t *testing.T) {
			calls, notices := 0, 0
			cl := &http.Client{Transport: rtFunc(func(r *http.Request) (*http.Response, error) {
				calls++
				if status == 0 {
					return nil, io.ErrUnexpectedEOF
				}
				return statusResp(status, nil), nil
			})}
			ctx := WithRetryNotify(WithoutRequestReplay(context.Background()), func(RetryInfo) { notices++ })
			_, err := SendWithRetry(ctx, cl, "account", "", newDummyReq)
			if err == nil || calls != 1 || notices != 0 {
				t.Fatalf("err=%v calls=%d notices=%d", err, calls, notices)
			}
		})
	}
	if RequestReplayDisabled(context.Background()) {
		t.Fatal("ordinary API requests unexpectedly lost retries")
	}
}

func TestWithoutRequestReplayBlocksRedirects(t *testing.T) {
	for _, code := range []int{301, 302, 303, 307, 308} {
		for _, body := range []string{"", "synthetic image"} {
			t.Run(fmt.Sprintf("%d/%d", code, len(body)), func(t *testing.T) {
				var requests, redirects atomic.Int32
				client := &http.Client{
					CheckRedirect: func(*http.Request, []*http.Request) error {
						redirects.Add(1)
						return nil
					},
					Transport: rtFunc(func(r *http.Request) (*http.Response, error) {
						requests.Add(1)
						if RequestReplayDisabled(r.Context()) && (r.URL.Host != "first.invalid" || r.GetBody != nil) {
							t.Error("non-replayable request was redirected or rewindable")
						}
						if r.Body != nil {
							r.Body.Close()
						}
						if r.URL.Host == "first.invalid" {
							return statusResp(code, map[string]string{"Location": "https://second.invalid/private"}), nil
						}
						return statusResp(200, nil), nil
					}),
				}
				newRequest := func(ctx context.Context) (*http.Request, error) {
					return http.NewRequestWithContext(ctx, "POST", "https://first.invalid/upload", strings.NewReader(body))
				}
				ctx := WithoutRequestReplay(context.Background())
				_, err := SendWithRetry(ctx, client, "test", "", newRequest)
				var apiErr *APIError
				if !ReplayForbidden(err) || !errors.As(err, &apiErr) || apiErr.Status != code || strings.Contains(err.Error(), "private") ||
					requests.Load() != 1 || redirects.Load() != 0 {
					t.Fatalf("err=%v requests=%d redirects=%d", err, requests.Load(), redirects.Load())
				}
				resp, err := SendWithRetry(context.Background(), client, "test", "", newRequest)
				if err != nil {
					t.Fatal(err)
				}
				resp.Body.Close()
				if requests.Load() != 3 || redirects.Load() != 1 {
					t.Fatal("normal request lost the shared client's original redirect policy")
				}
			})
		}
	}
}

func TestWithoutRequestReplayConcurrentSharedClient(t *testing.T) {
	entered, resume := make(chan struct{}), make(chan struct{})
	client := &http.Client{Transport: rtFunc(func(req *http.Request) (*http.Response, error) {
		if req.URL.Path == "/ok" {
			return statusResp(http.StatusOK, nil), nil
		}
		if RequestReplayDisabled(req.Context()) {
			close(entered)
			<-resume
		}
		return statusResp(http.StatusFound, map[string]string{"Location": "/ok"}), nil
	})}
	result := make(chan error, 1)
	go func() {
		resp, err := SendWithRetry(WithoutRequestReplay(t.Context()), client, "test", "", newDummyReq)
		if resp != nil {
			resp.Body.Close()
		}
		result <- err
	}()
	<-entered
	resp, err := SendWithRetry(t.Context(), client, "test", "", newDummyReq)
	close(resume)
	if resp != nil {
		resp.Body.Close()
	}
	if blocked := <-result; !ReplayForbidden(blocked) || err != nil {
		t.Fatalf("blocked request err=%v, normal request err=%v", blocked, err)
	}
}

func TestTransientErr(t *testing.T) {
	if transientErr(nil) {
		t.Error("nil should not be transient")
	}
	if transientErr(context.Canceled) || transientErr(context.DeadlineExceeded) {
		t.Error("ctx cancel/deadline should not be transient")
	}
	if !transientErr(errors.New("connection reset")) {
		t.Error("network-ish error should be transient")
	}
}

func TestIsConnReset(t *testing.T) {
	if IsConnReset(nil) {
		t.Error("nil is not a conn reset")
	}
	if IsConnReset(context.Canceled) || IsConnReset(context.DeadlineExceeded) {
		t.Error("ctx cancel/deadline must not look like a recoverable reset")
	}
	if IsConnReset(errors.New("decode stream: invalid character")) {
		t.Error("a plain protocol error must not be treated as a conn reset")
	}
	for _, err := range []error{
		io.ErrUnexpectedEOF,
		&net.OpError{Op: "read", Err: syscall.ECONNRESET},
		fmt.Errorf("read stream: %w", &net.OpError{Op: "read", Err: errors.New("wsarecv: forcibly closed")}),
	} {
		if !IsConnReset(err) {
			t.Errorf("want conn reset for %v", err)
		}
	}
}

func TestBackoffDelay(t *testing.T) {
	if d := backoffDelay(1, 0); d < 500*time.Millisecond || d >= 750*time.Millisecond {
		t.Errorf("attempt 1 base delay = %v, want [500ms,750ms)", d)
	}
	if d := backoffDelay(20, 0); d > maxBackoff+250*time.Millisecond {
		t.Errorf("delay %v exceeds cap+jitter", d)
	}
	if d := backoffDelay(5, 3*time.Second); d != 3*time.Second {
		t.Errorf("Retry-After should win: %v", d)
	}
	if d := backoffDelay(1, time.Hour); d != maxBackoff {
		t.Errorf("Retry-After should be capped to %v, got %v", maxBackoff, d)
	}
}

func TestSendWithRetryFailsFastOnClientErrors(t *testing.T) {
	for _, status := range []int{400, 402, 422} {
		calls := 0
		cl := &http.Client{Transport: rtFunc(func(r *http.Request) (*http.Response, error) {
			calls++
			return statusResp(status, nil), nil
		})}
		_, err := SendWithRetry(context.Background(), cl, "p", "KEY", newDummyReq)
		if calls != 1 {
			t.Errorf("status %d retried (%d calls), should fail fast", status, calls)
		}
		var apiErr *APIError
		if !errors.As(err, &apiErr) || apiErr.Status != status {
			t.Errorf("status %d: want *APIError with Status=%d, got %v", status, status, err)
		}
	}
}

func TestSendWithRetryAuthError(t *testing.T) {
	calls := 0
	cl := &http.Client{Transport: rtFunc(func(r *http.Request) (*http.Response, error) {
		calls++
		return statusResp(401, nil), nil
	})}
	_, err := SendWithRetry(context.Background(), cl, "deepseek", "DEEPSEEK_API_KEY", newDummyReq)
	if calls != 1 {
		t.Errorf("401 retried (%d calls), should fail fast", calls)
	}
	var authErr *AuthError
	if !errors.As(err, &authErr) || authErr.KeyEnv != "DEEPSEEK_API_KEY" {
		t.Errorf("want *AuthError naming the key env, got %v", err)
	}
}

func TestSendWithRetryRecoversAndNotifies(t *testing.T) {
	calls := 0
	cl := &http.Client{Transport: rtFunc(func(r *http.Request) (*http.Response, error) {
		calls++
		if calls == 1 {
			return statusResp(503, nil), nil
		}
		return statusResp(200, nil), nil
	})}
	var infos []RetryInfo
	ctx := WithRetryNotify(context.Background(), func(i RetryInfo) { infos = append(infos, i) })

	resp, err := SendWithRetry(ctx, cl, "p", "KEY", newDummyReq)
	if err != nil {
		t.Fatalf("should recover after one retry: %v", err)
	}
	if resp.StatusCode != 200 || calls != 2 {
		t.Fatalf("status=%d calls=%d, want 200 after 2 calls", resp.StatusCode, calls)
	}
	if len(infos) != 1 || infos[0].Attempt != 1 || infos[0].Max != MaxRetries {
		t.Fatalf("retry notify = %#v, want one Attempt 1/%d", infos, MaxRetries)
	}
}

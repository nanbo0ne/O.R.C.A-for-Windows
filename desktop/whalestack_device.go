package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"sync"
	"time"

	wruntime "github.com/wailsapp/wails/v2/pkg/runtime"
)

type whaleSignInAttempt struct {
	target    *studioModelTarget
	ctx       context.Context
	cancel    context.CancelFunc
	requestID string
	device    WhaleStackDeviceView
	polling   bool
}

type whaleSignInState struct {
	mu              sync.Mutex
	current         *whaleSignInAttempt
	latestRequest   uint64
	catalogRevision uint64
	startupCatalog  chan struct{}
	// Test dependencies are per App; production always uses the fixed origin.
	client  *http.Client
	openURL func(string)
}

func (a *App) whaleSignInClient() *http.Client {
	transport := http.DefaultTransport
	if a.whaleSignIn.client != nil {
		transport = a.whaleSignIn.client.Transport
	}
	return &http.Client{Timeout: 25 * time.Second, Transport: transport, CheckRedirect: func(*http.Request, []*http.Request) error {
		return http.ErrUseLastResponse
	}}
}

func (a *App) beginWhaleSignIn(requestID string) *whaleSignInAttempt {
	target := a.studioActiveTarget()
	a.whaleSignIn.mu.Lock()
	defer a.whaleSignIn.mu.Unlock()
	parent := a.ctx
	if parent == nil {
		parent = context.Background()
	}
	ctx, cancel := context.WithTimeout(parent, 10*time.Minute)
	next := &whaleSignInAttempt{ctx: ctx, cancel: cancel, requestID: requestID, target: target}
	if requestID != "" {
		id, err := strconv.ParseUint(requestID, 10, 64)
		if err != nil || id <= a.whaleSignIn.latestRequest {
			cancel()
			return next
		}
		a.whaleSignIn.latestRequest = id
	}
	if old := a.whaleSignIn.current; old != nil {
		old.cancel()
	}
	a.whaleSignIn.current = next
	return next
}

func (a *App) endWhaleSignIn(attempt *whaleSignInAttempt) {
	a.whaleSignIn.mu.Lock()
	defer a.whaleSignIn.mu.Unlock()
	attempt.cancel()
	if a.whaleSignIn.current == attempt {
		a.whaleSignIn.current = nil
	}
}

func whaleRequestError(ctx context.Context, err error) error {
	if errors.Is(ctx.Err(), context.Canceled) {
		return errors.New("登录已取消，请重新发起")
	}
	var timeout net.Error
	if errors.Is(ctx.Err(), context.DeadlineExceeded) || (errors.As(err, &timeout) && timeout.Timeout()) {
		return errors.New("登录等待超时，请重新发起")
	}
	return errors.New("登录网络不可用，请检查连接后重试")
}

// Only the exact HTTPS login origin and its desktop approval endpoint may open.
// Do not repair whitespace, credentials, encoded paths, fragments or ports.
func validateWhaleVerifyURL(raw string) (string, error) {
	u, err := url.Parse(raw)
	if err != nil || raw == "" || strings.TrimSpace(raw) != raw || strings.ContainsAny(raw, "\\\r\n\t") ||
		u.Scheme != "https" || u.Host != "login.aichat.diy" || u.User != nil ||
		u.Path != "/desktop" || u.RawPath != "" || u.Fragment != "" || strings.Contains(raw, "#") || u.Opaque != "" {
		return "", errors.New("登录响应包含不合法的授权地址")
	}
	query, err := url.ParseQuery(u.RawQuery)
	if err != nil || strings.Contains(u.RawQuery, "&") || len(query) != 1 || len(query["code"]) != 1 || query.Get("code") == "" {
		return "", errors.New("登录响应包含不合法的授权地址")
	}
	return u.String(), nil
}

func decodeWhaleDevice(reader io.Reader) (WhaleStackDeviceView, error) {
	var wire struct {
		Device    string `json:"device"`
		Code      string `json:"code"`
		Verify    string `json:"verify"`
		VerifyURL string `json:"verifyUrl"`
		ExpiresIn int    `json:"expiresIn"`
	}
	raw, err := io.ReadAll(io.LimitReader(reader, (64<<10)+1))
	if err != nil || len(raw) > 64<<10 || json.Unmarshal(raw, &wire) != nil ||
		strings.TrimSpace(wire.Device) == "" || strings.TrimSpace(wire.Code) == "" ||
		wire.ExpiresIn <= 0 || wire.ExpiresIn > 600 {
		return WhaleStackDeviceView{}, errors.New("登录响应不完整，请稍后再试")
	}
	address := wire.VerifyURL
	if address == "" {
		address = wire.Verify
	}
	if wire.Verify != "" && wire.VerifyURL != "" && wire.Verify != wire.VerifyURL {
		return WhaleStackDeviceView{}, errors.New("登录响应授权地址冲突")
	}
	address, err = validateWhaleVerifyURL(address)
	if err != nil {
		return WhaleStackDeviceView{}, err
	}
	u, _ := url.Parse(address) // validateWhaleVerifyURL already parsed and validated it.
	if u.Query().Get("code") != wire.Code {
		return WhaleStackDeviceView{}, errors.New("登录响应授权码不一致")
	}
	return WhaleStackDeviceView{Device: wire.Device, Code: wire.Code, VerifyURL: address, ExpiresIn: wire.ExpiresIn}, nil
}

// requestID lets cancellation target the initiating UI operation, even before
// the device endpoint returns. It is not a credential or a server device ID.
func (a *App) WhaleStackStartSignIn(requestID string) (WhaleStackDeviceView, error) {
	if qaEnabled() {
		return WhaleStackDeviceView{}, errQARestricted
	}
	if requestID == "" || len(requestID) > 128 {
		return WhaleStackDeviceView{}, errors.New("登录请求无效")
	}
	attempt := a.beginWhaleSignIn(requestID)
	succeeded := false
	defer func() {
		if !succeeded {
			a.endWhaleSignIn(attempt)
		}
	}()
	if attempt.ctx.Err() != nil {
		return WhaleStackDeviceView{}, whaleRequestError(attempt.ctx, attempt.ctx.Err())
	}
	request, _ := http.NewRequestWithContext(attempt.ctx, http.MethodPost, whaleStackOrigin+"/api/app/device", nil)
	request.Header.Set("Accept", "application/json")
	response, err := a.whaleSignInClient().Do(request)
	if err != nil {
		return WhaleStackDeviceView{}, whaleRequestError(attempt.ctx, err)
	}
	defer response.Body.Close()
	if response.StatusCode != http.StatusOK {
		return WhaleStackDeviceView{}, fmt.Errorf("登录服务响应异常（%d）", response.StatusCode)
	}
	device, err := decodeWhaleDevice(response.Body)
	if err != nil {
		return WhaleStackDeviceView{}, err
	}
	a.whaleSignIn.mu.Lock()
	defer a.whaleSignIn.mu.Unlock()
	if a.whaleSignIn.current != attempt || attempt.ctx.Err() != nil {
		return WhaleStackDeviceView{}, whaleRequestError(attempt.ctx, context.Canceled)
	}
	// The server's expiry starts now, but can never extend the outer ten minutes.
	ctx, cancel := context.WithTimeout(attempt.ctx, time.Duration(device.ExpiresIn)*time.Second)
	outerCancel := attempt.cancel
	attempt.ctx, attempt.cancel = ctx, func() { cancel(); outerCancel() }
	attempt.device = device
	a.openWhaleURL(device.VerifyURL)
	succeeded = true
	return device, nil
}

func (a *App) openWhaleURL(address string) {
	if a.whaleSignIn.openURL != nil {
		a.whaleSignIn.openURL(address)
	} else if a.ctx != nil {
		wruntime.BrowserOpenURL(a.ctx, address)
	}
}

func (a *App) WhaleStackCancelSignIn(requestID string) {
	a.whaleSignIn.mu.Lock()
	defer a.whaleSignIn.mu.Unlock()
	// A cancel can arrive before start. Retain only a high-water mark, not an
	// unbounded set of cancelled IDs, and reject all older starts afterwards.
	if id, err := strconv.ParseUint(requestID, 10, 64); err == nil && id > a.whaleSignIn.latestRequest {
		a.whaleSignIn.latestRequest = id
		if attempt := a.whaleSignIn.current; attempt != nil {
			attempt.cancel()
		}
	}
	if attempt := a.whaleSignIn.current; attempt != nil && attempt.requestID == requestID {
		attempt.cancel()
	}
}

func (a *App) WhaleStackReopenSignIn(device string) error {
	if qaEnabled() {
		return errQARestricted
	}
	a.whaleSignIn.mu.Lock()
	defer a.whaleSignIn.mu.Unlock()
	attempt := a.whaleSignIn.current
	if attempt == nil || attempt.device.Device != device || attempt.ctx.Err() != nil {
		return errors.New("登录已失效，请重新发起")
	}
	address, err := validateWhaleVerifyURL(attempt.device.VerifyURL)
	if err != nil {
		return err
	}
	a.openWhaleURL(address)
	return nil
}

func (a *App) WhaleStackFinishSignIn(device string) (ProviderView, error) {
	if qaEnabled() {
		return ProviderView{}, errQARestricted
	}
	a.whaleSignIn.mu.Lock()
	attempt := a.whaleSignIn.current
	if attempt == nil || device == "" || attempt.device.Device != device || attempt.polling {
		a.whaleSignIn.mu.Unlock()
		return ProviderView{}, errors.New("登录请求已失效或正在等待")
	}
	if attempt.ctx.Err() != nil {
		a.whaleSignIn.mu.Unlock()
		return ProviderView{}, whaleRequestError(attempt.ctx, attempt.ctx.Err())
	}
	attempt.polling = true
	a.whaleSignIn.mu.Unlock()
	defer a.endWhaleSignIn(attempt)
	client := a.whaleSignInClient()
	for {
		body, _ := json.Marshal(map[string]string{"device": device})
		request, _ := http.NewRequestWithContext(attempt.ctx, http.MethodPost, whaleStackOrigin+"/api/app/device/poll", bytes.NewReader(body))
		request.Header.Set("Accept", "application/json")
		request.Header.Set("Content-Type", "application/json")
		response, err := client.Do(request)
		if err != nil {
			return ProviderView{}, whaleRequestError(attempt.ctx, err)
		}
		var payload struct {
			Status string `json:"status"`
			whaleStackLogin
		}
		raw, readErr := io.ReadAll(io.LimitReader(response.Body, (64<<10)+1))
		response.Body.Close()
		if response.StatusCode != http.StatusOK {
			return ProviderView{}, fmt.Errorf("登录服务响应异常（%d）", response.StatusCode)
		}
		if readErr != nil || len(raw) > 64<<10 || json.Unmarshal(raw, &payload) != nil {
			return ProviderView{}, errors.New("登录响应格式异常，请重试")
		}
		switch payload.Status {
		case "approved":
			return a.completeWhaleStackSignIn(attempt, client, payload.whaleStackLogin)
		case "pending":
		case "denied", "cancelled", "canceled":
			return ProviderView{}, errors.New("登录授权已取消或拒绝")
		case "expired":
			return ProviderView{}, errors.New("登录等待超时，请重新发起")
		default:
			return ProviderView{}, errors.New("登录响应状态异常，请重试")
		}
		timer := time.NewTimer(2 * time.Second)
		select {
		case <-attempt.ctx.Done():
			timer.Stop()
			return ProviderView{}, whaleRequestError(attempt.ctx, attempt.ctx.Err())
		case <-timer.C:
		}
	}
}

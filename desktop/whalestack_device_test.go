package main

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/nanbo0ne/O.R.C.A-for-Windows/internal/config"
)

type whaleTransport func(*http.Request) (*http.Response, error)

func (f whaleTransport) RoundTrip(r *http.Request) (*http.Response, error) { return f(r) }
func whaleResponse(body string) *http.Response {
	return &http.Response{StatusCode: 200, Body: io.NopCloser(strings.NewReader(body)), Header: make(http.Header)}
}

const syntheticDevice = `{"device":"synthetic-device","code":"TEST-ONLY","expiresIn":600,"verify":"https://login.aichat.diy/desktop?code=TEST-ONLY"}`

func TestWhaleDeviceCompatibilityAndURLPolicy(t *testing.T) {
	for _, fields := range []string{
		`"verify":"https://login.aichat.diy/desktop?code=c"`,
		`"verifyUrl":"https://login.aichat.diy/desktop?code=c"`,
		`"verify":"https://login.aichat.diy/desktop?code=c","verifyUrl":"https://login.aichat.diy/desktop?code=c"`,
	} {
		v, err := decodeWhaleDevice(strings.NewReader(`{"device":"d","code":"c","expiresIn":60,` + fields + `}`))
		if err != nil || v.VerifyURL == "" {
			t.Fatalf("alias rejected: %v", err)
		}
	}
	for _, address := range []string{
		"http://login.aichat.diy/desktop", "https://evil.test/desktop", "https://login.aichat.diy.evil.test/desktop",
		"https://login.aichat.diy@evil.test/desktop", "https://x@login.aichat.diy/desktop", "//login.aichat.diy/desktop",
		"javascript:alert(1)", "https://login.aichat.diy:443/desktop", "https://login.aichat.diy/desktop/",
		"https://login.aichat.diy/%64esktop", "https://login.aichat.diy/desktop#", "https://login.aichat.diy/desktop#x",
		"https://login.aichat.diy/desktop?x=%zz", " https://login.aichat.diy/desktop", "https://login.aichat.diy\\@evil.test/desktop",
		"https://login.aichat.diy/desktop", "https://login.aichat.diy/desktop?",
		"https://login.aichat.diy/desktop?code=", "https://login.aichat.diy/desktop?code=x&code=x",
		"https://login.aichat.diy/desktop?code=x&code=y", "https://login.aichat.diy/desktop?code=x&other=y",
		"https://login.aichat.diy/desktop?Code=x", "https://login.aichat.diy/desktop?code=x&%63ode=y",
	} {
		if _, err := validateWhaleVerifyURL(address); err == nil {
			t.Errorf("unsafe URL accepted: %q", address)
		}
	}
	for _, body := range []string{
		`{"device":"d","code":"c","expiresIn":60,"verify":"https://login.aichat.diy/desktop?a=1","verifyUrl":"https://login.aichat.diy/desktop?a=2"}`,
		`{"device":"d","code":"c","expiresIn":60}`, `{}`, syntheticDevice + `{}`, strings.ReplaceAll(syntheticDevice, `600`, `0`),
		`{"device":"d","code":"c","expiresIn":60,"verify":"https://login.aichat.diy/desktop?code=other"}`,
	} {
		if _, err := decodeWhaleDevice(strings.NewReader(body)); err == nil {
			t.Errorf("bad response accepted: %s", body)
		}
	}
}

func TestWhaleDeviceQueryCodeMustMatchBody(t *testing.T) {
	for _, tc := range []struct {
		query string
		good  bool
	}{
		{"code=TEST-ONLY", true}, {"code=TEST%2DONLY", true},
		{"code=OTHER", false}, {"code=test-only", false}, {"code=TEST-ONLY&code=TEST-ONLY", false},
		{"code=TEST-ONLY&code=OTHER", false}, {"code=TEST-ONLY&unknown=1", false},
		{"code=TEST-ONLY&unknown", false}, {"code=TEST-ONLY&%63ode=TEST-ONLY", false},
		{"unknown=TEST-ONLY", false}, {"code=", false}, {"", false},
		{"code=TEST-ONLY&", false}, {"&code=TEST-ONLY", false},
	} {
		t.Run(tc.query, func(t *testing.T) {
			body := strings.ReplaceAll(syntheticDevice, "?code=TEST-ONLY", "?"+tc.query)
			_, err := decodeWhaleDevice(strings.NewReader(body))
			if (err == nil) != tc.good {
				t.Fatalf("accepted=%v, want %v: %v", err == nil, tc.good, err)
			}
		})
	}
}

func TestWhaleDeviceStartReopenCancel(t *testing.T) {
	opened := 0
	a := &App{}
	a.whaleSignIn.openURL = func(address string) {
		opened++
		if address != "https://login.aichat.diy/desktop?code=TEST-ONLY" {
			t.Fatal(address)
		}
	}
	a.whaleSignIn.client = &http.Client{Transport: whaleTransport(func(r *http.Request) (*http.Response, error) {
		if r.URL.String() != whaleStackOrigin+"/api/app/device" {
			t.Fatal(r.URL)
		}
		return whaleResponse(syntheticDevice), nil
	})}
	device, err := a.WhaleStackStartSignIn("1")
	if err != nil {
		t.Fatal(err)
	}
	if err := a.WhaleStackReopenSignIn(device.Device); err != nil || opened != 2 {
		t.Fatalf("reopen: %v, opens %d", err, opened)
	}
	a.WhaleStackCancelSignIn("1")
	if err := a.WhaleStackReopenSignIn(device.Device); err == nil {
		t.Fatal("reopened cancelled login")
	}
	if _, err := a.WhaleStackFinishSignIn(device.Device); err == nil {
		t.Fatal("finished cancelled login")
	}
	a.WhaleStackCancelSignIn("2")
	if _, err := a.WhaleStackStartSignIn("2"); err == nil || opened != 2 {
		t.Fatal("late start escaped cancellation")
	}
}

func TestWhaleDeviceLateStartCannotOpen(t *testing.T) {
	a := &App{}
	entered, release := make(chan struct{}), make(chan struct{})
	opened := 0
	a.whaleSignIn.openURL = func(string) { opened++ }
	a.whaleSignIn.client = &http.Client{Transport: whaleTransport(func(r *http.Request) (*http.Response, error) {
		close(entered)
		<-release // Deliberately ignore cancellation like a late server reply.
		return whaleResponse(syntheticDevice), nil
	})}
	done := make(chan error, 1)
	go func() { _, err := a.WhaleStackStartSignIn("1"); done <- err }()
	<-entered
	a.WhaleStackCancelSignIn("1")
	newer := a.beginWhaleSignIn("2")
	defer a.endWhaleSignIn(newer)
	close(release)
	if err := <-done; err == nil || opened != 0 {
		t.Fatal("late start opened browser")
	}
	if a.whaleSignIn.current != newer {
		t.Fatal("old cleanup cleared new attempt")
	}
}

func TestWhaleDeviceOutOfOrderStart(t *testing.T) {
	a := &App{}
	newer := a.beginWhaleSignIn("20")
	defer a.endWhaleSignIn(newer)
	for _, id := range []string{"19", "20", "not-a-number"} {
		older := a.beginWhaleSignIn(id)
		if older.ctx.Err() == nil || a.whaleSignIn.current != newer {
			t.Fatal("old/duplicate start replaced current login")
		}
		a.endWhaleSignIn(older)
	}
	a.WhaleStackCancelSignIn("21")
	if newer.ctx.Err() == nil {
		t.Fatal("cancel of a newer request left the old login eligible to write")
	}
	late := a.beginWhaleSignIn("21")
	if late.ctx.Err() == nil {
		t.Fatal("cancel-before-start was forgotten")
	}
}

func TestWhaleDeviceLateCatalogCannotPersist(t *testing.T) {
	isolateDesktopUserDirs(t)
	accountPath := whaleStackAccountPath()
	if err := os.MkdirAll(filepath.Dir(accountPath), 0700); err != nil {
		t.Fatal(err)
	}
	const currentAccount = `{"email":"new@example.invalid","name":"new synthetic account"}`
	if err := os.WriteFile(accountPath, []byte(currentAccount), 0600); err != nil {
		t.Fatal(err)
	}
	for _, action := range []string{"cancel", "replace"} {
		t.Run(action, func(t *testing.T) {
			a := &App{}
			old := a.beginWhaleSignIn("1")
			entered, release := make(chan struct{}), make(chan struct{})
			client := &http.Client{Transport: whaleTransport(func(*http.Request) (*http.Response, error) {
				close(entered)
				<-release
				return whaleResponse(`{"data":[{"1":"synthetic-model"}]}`), nil
			})}
			done := make(chan error, 1)
			go func() {
				_, err := a.completeWhaleStackSignIn(old, client, whaleStackLogin{BaseURL: "https://relay.invalid/v1", APIKey: "synthetic"})
				done <- err
			}()
			<-entered
			if action == "cancel" {
				a.WhaleStackCancelSignIn("1")
			} else {
				next := a.beginWhaleSignIn("2")
				defer a.endWhaleSignIn(next)
			}
			close(release)
			if err := <-done; err == nil || !strings.Contains(err.Error(), "取消") {
				t.Fatalf("late catalog persisted: %v", err)
			}
			if body, err := os.ReadFile(accountPath); err != nil || string(body) != currentAccount {
				t.Fatal("late account overwrote current account")
			}
			if _, err := os.Stat(config.UserConfigPath()); !os.IsNotExist(err) {
				t.Fatal("stale login wrote provider config")
			}
			a.endWhaleSignIn(old)
		})
	}
}

func TestWhaleDevicePollFailuresAndDuplicate(t *testing.T) {
	for _, tc := range []struct{ status, want string }{
		{"denied", "取消"}, {"expired", "超时"}, {"unknown", "响应"},
	} {
		t.Run(tc.status, func(t *testing.T) {
			a := &App{}
			attempt := a.beginWhaleSignIn("1")
			attempt.device.Device = "device"
			a.whaleSignIn.client = &http.Client{Transport: whaleTransport(func(*http.Request) (*http.Response, error) {
				return whaleResponse(fmt.Sprintf(`{"status":%q}`, tc.status)), nil
			})}
			_, err := a.WhaleStackFinishSignIn("device")
			if err == nil || !strings.Contains(err.Error(), tc.want) {
				t.Fatalf("wrong failure: %v", err)
			}
		})
	}
	a := &App{}
	attempt := a.beginWhaleSignIn("1")
	attempt.device.Device = "device"
	entered := make(chan struct{})
	a.whaleSignIn.client = &http.Client{Transport: whaleTransport(func(r *http.Request) (*http.Response, error) {
		close(entered)
		<-r.Context().Done()
		return nil, r.Context().Err()
	})}
	done := make(chan error, 1)
	go func() { _, err := a.WhaleStackFinishSignIn("device"); done <- err }()
	<-entered
	if _, err := a.WhaleStackFinishSignIn("device"); err == nil {
		t.Fatal("duplicate poll accepted")
	}
	a.WhaleStackCancelSignIn("1")
	select {
	case err := <-done:
		if !strings.Contains(err.Error(), "取消") {
			t.Fatal(err)
		}
	case <-time.After(time.Second):
		t.Fatal("cancel did not interrupt network")
	}
	ctx, cancel := context.WithDeadline(context.Background(), time.Now().Add(-time.Second))
	defer cancel()
	if !strings.Contains(whaleRequestError(ctx, ctx.Err()).Error(), "超时") || !strings.Contains(whaleRequestError(context.Background(), errors.New("offline")).Error(), "网络") {
		t.Fatal("failure categories collapsed")
	}
}

func TestWhaleDeviceStartFailureNeverOpensBrowser(t *testing.T) {
	for _, tc := range []struct {
		name, body, want string
		status           int
		network          bool
	}{
		{"malformed", `{}`, "响应", 200, false},
		{"foreign", strings.ReplaceAll(syntheticDevice, "login.aichat.diy", "other.invalid"), "授权", 200, false},
		{"redirect", syntheticDevice, "响应", 302, false},
		{"server-error", syntheticDevice, "响应", 503, false},
		{"offline", "", "网络", 0, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			a := &App{}
			a.whaleSignIn.openURL = func(string) { t.Fatal("opened browser for rejected response") }
			a.whaleSignIn.client = &http.Client{Transport: whaleTransport(func(*http.Request) (*http.Response, error) {
				if tc.network {
					return nil, errors.New("synthetic offline")
				}
				response := whaleResponse(tc.body)
				response.StatusCode = tc.status
				response.Header.Set("Location", "https://other.invalid/desktop")
				return response, nil
			})}
			_, err := a.WhaleStackStartSignIn("1")
			if err == nil || !strings.Contains(err.Error(), tc.want) || a.whaleSignIn.current != nil {
				t.Fatalf("wrong failed start: %v", err)
			}
		})
	}
}

//go:build windows

package browserhost

import (
	"context"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/lxn/win"
	"golang.org/x/sys/windows"
)

// On Windows the ephemeral port range can include Chromium's restricted
// ports (e.g. 6668). Retry allocation, never change browser policy.
func newDocumentTestServer(t *testing.T, handler http.Handler) *httptest.Server {
	t.Helper()
	for i := 0; i < 12; i++ {
		s := httptest.NewUnstartedServer(handler)
		switch s.Listener.Addr().(*net.TCPAddr).Port {
		case 2049, 3659, 4045, 5060, 5061, 6000, 6566, 6665, 6666, 6667, 6668, 6669, 6697, 10080:
			_ = s.Listener.Close()
			continue
		}
		s.Start()
		return s
	}
	t.Fatal("no usable loopback fixture port")
	return nil
}

// Count requests at the receiving origin, not just the final page URL:
// NavigationStarting.PutCancel alone used to leave the old document displayed
// while an unapproved cross-origin redirect still sent a GET to the server.
func TestNativeControlledDocuments(t *testing.T) {
	if os.Getenv("ORCA_BROWSER_NATIVE_TEST") != "1" {
		t.Skip("isolated WebView2 test is opt-in")
	}
	type receipt struct{ method, body string }
	var mu sync.Mutex
	hits := make(map[string][]receipt)
	target := newDocumentTestServer(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, _ := io.ReadAll(io.LimitReader(r.Body, 512))
		dest := r.Header.Get("Sec-Fetch-Dest")
		key := dest + r.URL.Path
		mu.Lock()
		hits[key] = append(hits[key], receipt{r.Method, string(body)})
		mu.Unlock()
		if strings.HasPrefix(r.URL.Path, "/deny") && dest != "iframe" {
			t.Errorf("unapproved request reached the destination: %s %s", r.Method, key)
		}
		w.Header().Set("Cache-Control", "no-store")
		switch r.URL.Path {
		case "/script":
			w.Header().Set("Content-Type", "application/javascript")
			fmt.Fprint(w, "document.title='assets ready'")
		case "/image":
			w.Header().Set("Content-Type", "image/svg+xml")
			fmt.Fprint(w, `<svg xmlns="http://www.w3.org/2000/svg" width="1" height="1"/>`)
		case "/next":
			http.Redirect(w, r, "/deny-chain", 302)
		default:
			fmt.Fprint(w, "<!doctype html><title>destination</title>")
		}
	}))
	defer target.Close()
	// localhost vs 127.0.0.1 exercises a real site transition, still only loopback.
	to := strings.Replace(target.URL, "127.0.0.1", "localhost", 1)
	site := newDocumentTestServer(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Cache-Control", "no-store")
		switch r.URL.Path {
		case "/assets":
			fmt.Fprintf(w, `<!doctype html><title>initial</title><script src="%[1]s/script"></script><iframe src="%[1]s/deny302"></iframe><img src="%[1]s/image">`, to)
		case "/entry":
			fmt.Fprint(w, `<!doctype html><title>source</title><form method="post" id="frm"><input name="value" value="local test"></form>`)
		case "/expired":
			http.Redirect(w, r, to+"/deny-expired", 302)
		case "/chain":
			http.Redirect(w, r, to+"/next", 302)
		case "/deny302", "/ok302", "/manual":
			http.Redirect(w, r, to+r.URL.Path, 302)
		case "/deny307", "/ok307":
			http.Redirect(w, r, to+r.URL.Path, 307)
		case "/deny308", "/ok308":
			http.Redirect(w, r, to+r.URL.Path, 308)
		case "/ok303":
			http.Redirect(w, r, to+r.URL.Path, 303)
		default:
			w.WriteHeader(204)
		}
	}))
	defer site.Close()
	check := func(key, method, body string) {
		t.Helper()
		mu.Lock()
		defer mu.Unlock()
		if got := hits[key]; len(got) != 1 || got[0] != (receipt{method, body}) {
			t.Fatalf("%s = %+v, want exactly one %s %q", key, got, method, body)
		}
	}
	ctx, cancel := context.WithTimeout(context.Background(), 50*time.Second)
	defer cancel()
	const id = "documents"
	events := make(chan Event, 128)
	h := New(func(e Event) {
		switch e.Kind {
		case "loaded", "error", "blocked", "popup":
			select {
			case events <- e:
			case <-ctx.Done():
			}
		}
	})
	expiring, expire := context.WithCancel(ctx)
	defer expire()
	h.SetNavigationEventGuard(func(e Event) bool {
		if e.URL == to+"/deny-expired" && e.TaskID == "expiring" {
			// Force cancellation in the window between a positive native
			// guard decision and the actual redirect request.
			expire()
			return true
		}
		if strings.HasPrefix(e.URL, site.URL+"/") {
			return true
		}
		if !strings.HasPrefix(e.URL, to+"/") {
			return false
		}
		if e.URL == to+"/manual" {
			return e.TaskID == ""
		}
		return !strings.HasPrefix(e.URL, to+"/deny")
	})
	defer func() {
		cleanup, stop := context.WithTimeout(context.Background(), 4*time.Second)
		defer stop()
		_ = h.Close(cleanup, "popup")
		_ = h.Close(cleanup, id)
		_ = h.call(cleanup, func() error { win.DestroyWindow(win.HWND(h.parent)); return nil })
		h.Shutdown()
	}()
	if err := h.call(ctx, func() error {
		h.parent = uintptr(win.CreateWindowEx(0, windows.StringToUTF16Ptr("STATIC"), nil, win.WS_OVERLAPPEDWINDOW, 0, 0, 800, 600, 0, 0, 0, nil))
		if h.parent == 0 {
			return fmt.Errorf("create fixture window")
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	next := func(tab, kind, task string) Event {
		t.Helper()
		select {
		case e := <-events:
			if e.TabID != tab || e.Kind != kind || e.TaskID != task {
				t.Fatalf("want %s %s task %q, got %+v", tab, kind, task, e)
			}
			return e
		case <-time.After(8 * time.Second):
			t.Fatalf("timeout waiting for %s %s", tab, kind)
		}
		return Event{}
	}
	profile := nativeTestProfile(t)
	if err := h.Create(ctx, profile, id, site.URL+"/entry"); err != nil {
		t.Fatal(err)
	}
	if err := h.Present(ctx, Viewport{TabID: id, Width: 640, Height: 480, Scale: 1, Visible: true}); err != nil {
		t.Fatal(err)
	}
	next(id, "loaded", "")
	if err := h.call(ctx, func() error {
		if h.tabs[id].gate != nil {
			return fmt.Errorf("installed on a manual-only tab")
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}

	root, stop := context.WithCancel(ctx)
	defer stop()
	task := WithTaskID(root, "agent")
	navigate := func(path string) {
		t.Helper()
		if err := h.Navigate(task, id, site.URL+path); err != nil {
			t.Fatal(err)
		}
	}
	navigate("/assets")
	if e := next(id, "loaded", "agent"); e.Title != "assets ready" {
		t.Fatalf("script did not run: %+v", e)
	}
	check("script/script", "GET", "")
	check("image/image", "GET", "")
	check("iframe/deny302", "GET", "")

	if _, err := h.cdp(task, id, "Runtime.evaluate", map[string]any{
		"expression": "void window.open('" + to + "/deny-popup','_blank')", "userGesture": true,
	}); err != nil {
		t.Fatal(err)
	}
	if e := next(id, "popup", "agent"); e.URL != to+"/deny-popup" {
		t.Fatalf("unexpected popup: %+v", e)
	}
	for _, path := range []string{"/deny302", "/chain"} {
		navigate(path)
		next(id, "blocked", "agent")
		if e := next(id, "loaded", "agent"); e.Title != "assets ready" {
			t.Fatalf("blocked redirect committed: %+v", e)
		}
	}

	for _, path := range []string{"/deny307", "/deny308", "/ok302", "/ok303", "/ok307", "/ok308"} {
		navigate("/entry")
		next(id, "loaded", "agent")
		if _, err := h.evaluate(task, id, `(()=>{const f=document.getElementById('frm');f.action='`+path+`';f.submit()})()`); err != nil {
			t.Fatal(err)
		}
		if strings.HasPrefix(path, "/deny") {
			next(id, "blocked", "agent")
			if e := next(id, "loaded", "agent"); e.Title != "source" {
				t.Fatalf("blocked POST committed: %+v", e)
			}
			continue
		}
		if e := next(id, "loaded", "agent"); e.Title != "destination" {
			t.Fatalf("approved redirect failed: %+v", e)
		}
		if path == "/ok307" || path == "/ok308" {
			check("document"+path, "POST", "value=local+test")
		} else {
			check("document"+path, "GET", "")
		}
	}
	// Create navigates a newly approved popup before the pointer can be shown.
	if err := h.Create(task, profile, "popup", site.URL+"/deny302"); err != nil {
		t.Fatal(err)
	}
	next("popup", "blocked", "agent")
	next("popup", "loaded", "agent")
	stop()
	if err := h.Navigate(WithTaskID(expiring, "expiring"), id, site.URL+"/expired"); err != nil {
		t.Fatal(err)
	}
	select {
	case e := <-events:
		if e.TaskID != "expiring" || e.TabID != id || expiring.Err() == nil || (e.Kind != "error" && e.Kind != "loaded") {
			t.Fatalf("unexpected cancellation result: %+v", e)
		}
	case <-time.After(8 * time.Second):
		t.Fatal("cancelled redirect stalled the page")
	}
	if err := h.Navigate(ctx, id, site.URL+"/manual"); err != nil {
		t.Fatal(err)
	}
	if e := next(id, "loaded", ""); e.Title != "destination" {
		t.Fatalf("manual redirect failed: %+v", e)
	}
	check("document/manual", "GET", "")
}

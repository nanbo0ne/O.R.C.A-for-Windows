//go:build windows

package browserhost

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"os"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/lxn/win"
	"golang.org/x/sys/windows"
)

func TestNativeEventSourceIsolatedWebView(t *testing.T) {
	if os.Getenv("ORCA_BROWSER_NATIVE_TEST") != "1" {
		t.Skip("isolated WebView2 test is opt-in")
	}
	blockedOrigin := newDocumentTestServer(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		t.Errorf("blocked redirect reached the server: %s %s", r.Method, r.URL.Path)
		fmt.Fprint(w, "<!doctype html><title>unexpected target</title>")
	}))
	defer blockedOrigin.Close()
	redirectStarted, redirectGate := make(chan struct{}), make(chan struct{})
	startRedirect := sync.OnceFunc(func() { close(redirectStarted) })
	releaseRedirect := sync.OnceFunc(func() { close(redirectGate) })
	gate := make(chan struct{})
	release := sync.OnceFunc(func() { close(gate) })
	server := newDocumentTestServer(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/blocked":
			t.Error("cancelled page action reached the denied server endpoint")
		case "/redirect":
			startRedirect()
			<-redirectGate
			http.Redirect(w, r, blockedOrigin.URL+"/target", http.StatusFound)
		case "/gate":
			<-gate
			fmt.Fprint(w, "go")
		case "/start":
			fmt.Fprint(w, `<!doctype html><button onclick="fetch('/gate').then(() => {
				window.open('/child', '_blank');
				location.href='/blocked';
			})">Open</button>`)
		default:
			fmt.Fprint(w, "<!doctype html><title>done</title>")
		}
	}))
	defer server.Close()
	defer releaseRedirect()
	defer release()
	ctx, stop := context.WithTimeout(context.Background(), 30*time.Second)
	defer stop()
	events := make(chan Event, 128)
	denied := make(chan Event, 2)
	h := New(func(e Event) {
		select {
		case events <- e:
		case <-ctx.Done():
		}
	})
	preflight := true
	h.SetNavigationEventGuard(func(e Event) bool {
		if e.URL == server.URL+"/cancel-after-preflight" {
			allow := preflight
			preflight = false
			return allow
		}
		if e.URL == server.URL+"/blocked" || e.URL == blockedOrigin.URL+"/target" {
			select {
			case denied <- e:
			default:
			}
			return false
		}
		return strings.HasPrefix(e.URL, server.URL+"/")
	})
	const id = "fixture"
	defer func() {
		release()
		releaseRedirect()
		cleanup, cancel := context.WithTimeout(context.Background(), 4*time.Second)
		defer cancel()
		_ = h.Close(cleanup, id)
		_ = h.call(cleanup, func() error { win.DestroyWindow(win.HWND(h.parent)); return nil })
		h.Shutdown()
	}()
	if err := h.call(ctx, func() error {
		h.parent = uintptr(win.CreateWindowEx(0, windows.StringToUTF16Ptr("STATIC"), nil, win.WS_OVERLAPPEDWINDOW, 0, 0, 800, 600, 0, 0, 0, nil))
		if h.parent == 0 {
			return fmt.Errorf("create hidden fixture window")
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	next := func(kind string) Event {
		t.Helper()
		timer := time.NewTimer(8 * time.Second)
		defer timer.Stop()
		for {
			select {
			case e := <-events:
				switch e.Kind {
				case "dialog", "popup", "blocked", "error", "loaded":
					if e.Kind != kind || e.TabID != id || e.Generation == 0 || e.DocumentID == "" {
						t.Fatalf("want %s with native source, got %+v", kind, e)
					}
					return e
				}
			case <-timer.C:
				t.Fatalf("timed out waiting for %s", kind)
			}
		}
	}
	if err := h.Create(WithTaskID(ctx, "creator"), nativeTestProfile(t), id, server.URL+"/start"); err != nil {
		t.Fatal(err)
	}
	if err := h.Present(ctx, Viewport{TabID: id, Width: 640, Height: 480, Scale: 1, Visible: true}); err != nil {
		t.Fatal(err)
	}
	if e := next("loaded"); e.TaskID != "creator" {
		t.Fatalf("initial navigation unbound: %+v", e)
	}
	result, err := h.evaluate(ctx, id, `[confirm("test"), prompt("test","sample"), (alert("test"), true)]`)
	if err != nil || string(result) != "[false,null,true]" {
		t.Fatalf("dialog results: %s %v", result, err)
	}
	for _, kind := range []string{"confirm", "prompt", "alert"} {
		if e := next("dialog"); e.TaskID != "creator" || e.DialogKind != kind || e.Error != "" || e.URL != "" {
			t.Fatalf("unexpected dialog event: %+v", e)
		}
	}
	// No ShowControl call for this task: binding must precede native input.
	taskRoot, cancel := context.WithCancel(ctx)
	task := WithTaskID(taskRoot, "first")
	defer cancel()
	o, err := h.Observe(task, id)
	if err != nil || len(o.Elements) != 1 {
		t.Fatalf("observe fixture: %v (%d elements)", err, len(o.Elements))
	}
	if err := h.Execute(task, id, Action{Kind: "click", ElementID: o.Elements[0].ID, Generation: o.Generation, DocumentID: o.DocumentID}); err != nil {
		t.Fatal(err)
	}
	cancel()
	h.ShowControl(id, "first", false)
	h.ShowControl(id, "second", true)
	release()
	for _, kind := range []string{"popup", "blocked"} {
		if e := next(kind); e.TaskID != "first" || e.DocumentID != o.DocumentID || e.Generation <= o.Generation {
			t.Fatalf("delayed %s attributed to manual or new task: %+v", kind, e)
		}
	}
	select {
	case e := <-denied:
		if e.TaskID != "first" || e.DocumentID != o.DocumentID {
			t.Fatalf("guard saw wrong task: %+v", e)
		}
	default:
		t.Fatal("missing synchronous guard")
	}
	h.ShowControl(id, "second", false)
	var local, other int
	if err := h.call(ctx, func() error {
		// Only count descendants of this test's private WebView, never desktop windows.
		var visit func(win.HWND)
		visit = func(parent win.HWND) {
			for w := win.GetWindow(parent, win.GW_CHILD); w != 0; w = win.GetWindow(w, win.GW_HWNDNEXT) {
				if win.GetWindowThreadProcessId(w, nil) == h.thread {
					local++
				} else {
					other++
				}
				visit(w)
			}
		}
		visit(h.tabs[id].hwnd)
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	t.Logf("private WebView child windows: host STA=%d, other threads=%d", local, other)
	// CDP can produce WebView2's user gesture bit without any hardware input.
	// Exercise that exact native callback, with and without fixture-only proof.
	for _, proof := range []bool{false, true, false} {
		if proof {
			if err := h.call(ctx, func() error {
				h.tabs[id].source.gesture = &manualGesture{until: time.Now().Add(gestureWindow), address: server.URL + "/proof", popup: true}
				return nil
			}); err != nil {
				t.Fatal(err)
			}
		}
		if _, err := h.cdp(ctx, id, "Runtime.evaluate", map[string]any{
			"expression": "void window.open('/proof', '_blank')", "userGesture": true,
		}); err != nil {
			t.Fatal(err)
		}
		e := next("popup")
		t.Logf("same-document callback: test hardware proof=%t, WebView2 gesture=%t, source=%q", proof, e.UserInitiated, e.TaskID)
		wantTask := "first"
		if proof && e.UserInitiated {
			wantTask = ""
		}
		if e.DocumentID != o.DocumentID || e.TaskID != wantTask {
			t.Fatalf("unexpected same-document popup: %+v", e)
		}
	}
	if err := h.Navigate(ctx, id, server.URL+"/after"); err != nil {
		t.Fatal(err)
	}
	if e := next("loaded"); e.TaskID != "" || e.DocumentID == o.DocumentID {
		t.Fatalf("manual navigation retained source: %+v", e)
	}
	if err := h.call(ctx, func() error {
		if e, ok := h.tabs[id].popup(server.URL+"/child", true); !ok || e.TaskID != "" {
			return fmt.Errorf("fresh manual document still bound: %+v", e)
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}

	// The service's lease can disappear between direct preflight and
	// NavigationStarting. A refused start never becomes the current native ID.
	if err := h.Navigate(WithTaskID(ctx, "expired"), id, server.URL+"/cancel-after-preflight"); err != nil {
		t.Fatal(err)
	}
	if e := next("blocked"); e.TaskID != "expired" {
		t.Fatalf("refused dispatch lost its owner: %+v", e)
	}
	state, err := h.Command(ctx, id, "state", "")
	var info Tab
	if err != nil || json.Unmarshal([]byte(state), &info) != nil || info.Loading || info.Title != "done" {
		t.Fatalf("denied start left original page unavailable: %s %v", state, err)
	}

	// A response may redirect after its task was released. The guard and
	// async notice must still agree on the initiating task.
	nav, cancelNav := context.WithCancel(ctx)
	defer cancelNav()
	if err := h.Navigate(WithTaskID(nav, "redirect"), id, server.URL+"/redirect"); err != nil {
		t.Fatal(err)
	}
	select {
	case <-redirectStarted:
	case <-ctx.Done():
		t.Fatal("fixture redirect not requested")
	}
	cancelNav()
	h.ShowControl(id, "new", true)
	releaseRedirect()
	blocked := next("blocked")
	select {
	case e := <-denied:
		if e.TaskID != "redirect" || blocked.TaskID != e.TaskID || blocked.Generation != e.Generation ||
			blocked.DocumentID != e.DocumentID || blocked.URL != blockedOrigin.URL+"/target" {
			t.Fatalf("late redirect: guard %+v, event %+v", e, blocked)
		}
	default:
		t.Fatal("redirect was not guarded")
	}
	if e := next("loaded"); e.URL == blocked.URL || e.Title == "unexpected target" {
		t.Fatalf("denied navigation committed: %+v", e)
	}
}

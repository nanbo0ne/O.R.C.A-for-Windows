//go:build windows

package browserhost

import (
	"context"
	"fmt"
	"net/http"
	"os"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"
	"unsafe"

	"github.com/lxn/win"
	"golang.org/x/sys/windows"
)

// Restrict every lookup and message to this fixture's private WebView.
// No desktop enumeration, foreground activation, SendInput or cursor calls.
func postFixtureClick(h *Host, tab *nativeTab, right bool) error {
	if tab.closed || tab.hwnd == 0 || h.parent == 0 || !win.IsChild(win.HWND(h.parent), tab.hwnd) {
		return fmt.Errorf("test tab detached")
	}
	var target win.HWND
	var find func(win.HWND)
	find = func(parent win.HWND) {
		for child := win.GetWindow(parent, win.GW_CHILD); child != 0; child = win.GetWindow(child, win.GW_HWNDNEXT) {
			if !win.IsChild(tab.hwnd, child) || !win.IsWindowVisible(child) {
				continue
			}
			var name [128]uint16
			windows.NewLazySystemDLL("user32.dll").NewProc("GetClassNameW").Call(uintptr(child), uintptr(unsafe.Pointer(&name[0])), 128)

			if windows.UTF16ToString(name[:]) == "Chrome_RenderWidgetHostHWND" {
				target = child
				return
			}
			find(child)
			if target != 0 {
				return
			}
		}
	}
	find(tab.hwnd)
	var rect win.RECT
	if target == 0 || !win.IsChild(tab.hwnd, target) || !win.GetClientRect(target, &rect) || rect.Right < 20 || rect.Bottom < 20 {
		return fmt.Errorf("private WebView2 input child unavailable")
	}
	if win.GetWindowThreadProcessId(target, nil) == h.thread {
		return fmt.Errorf("expected off-STA renderer")
	}
	x := rect.Right / 4
	if right {
		x *= 3
	}
	point := uintptr(x) | uintptr(rect.Bottom/2)<<16
	if win.PostMessage(target, win.WM_MOUSEMOVE, 0, point) == 0 || win.PostMessage(target, win.WM_LBUTTONDOWN, 1, point) == 0 || win.PostMessage(target, win.WM_LBUTTONUP, 0, point) == 0 {
		return fmt.Errorf("could not post isolated click")
	}
	return nil
}

func TestNativeManualTakeoverVisible(t *testing.T) {
	if os.Getenv("ORCA_BROWSER_TAKEOVER_TEST") != "1" {
		t.Skip("small nonactivating private WebView2 fixture is opt-in")
	}
	var same, cross atomic.Int32
	other := newDocumentTestServer(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/cross":
			if r.Method != "GET" {
				t.Errorf("unexpected %s on confirmed link", r.Method)
			}
			cross.Add(1)
		case "/cross-late":
			t.Error("late AI navigation reached the second site")
		}
		w.Header().Set("Cache-Control", "no-store")
		fmt.Fprint(w, "<!doctype html><title>cross</title>")
	}))
	defer other.Close()
	destination := strings.Replace(other.URL, "127.0.0.1", "localhost", 1) + "/cross"
	started, gate := make(chan struct{}), make(chan struct{})
	signal := sync.OnceFunc(func() { close(started) })
	release := sync.OnceFunc(func() { close(gate) })
	site := newDocumentTestServer(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Cache-Control", "no-store")
		if r.URL.Path == "/closing" {
			http.Redirect(w, r, destination+"-late", 302)
			return
		}
		if r.URL.Path == "/hold" {
			signal()
			<-gate
			fmt.Fprint(w, "go")
			return
		}
		if r.URL.Path == "/same" {
			same.Add(1)
			fmt.Fprint(w, "<!doctype html><title>same</title>")
			return
		}
		fmt.Fprintf(w, `<!doctype html><title>fixture</title><style>body{display:flex;margin:0;height:100vh;font:14px sans-serif}a{flex:1;display:grid;place-items:center}</style>
		<a href="/same">Local test A</a><a href="%s">Local test B</a>
		<button style="position:absolute;left:42%%;top:0;width:16%%;height:20px" onclick="fetch('/hold').then(()=>location.assign('%[1]s-late'))">Wait</button>
		<script>document.body.dataset.click="";for(const type of ["mousedown","mouseup","click"])document.addEventListener(type,e=>document.body.dataset.click+=type+":"+e.isTrusted+":"+e.target.tagName+";")</script>`, destination)
	}))
	defer site.Close()
	defer release()
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	root, stop := context.WithCancel(ctx)
	defer stop()
	task := WithTaskID(root, "agent")
	otherRoot, stopOther := context.WithCancel(ctx)
	defer stopOther()
	nextTask := WithTaskID(otherRoot, "second")
	const id = "local"
	events := make(chan Event, 64)
	h := New(func(e Event) {
		switch e.Kind {
		case "loaded", "error", "blocked", "user-input":
			select {
			case events <- e:
			case <-ctx.Done():
			}
		}
	})
	h.SetNavigationEventGuard(func(e Event) bool {
		if e.TaskID == "closing" {
			return e.URL == site.URL+"/closing"
		}
		if e.TaskID == "second" {
			return otherRoot.Err() == nil && e.URL == site.URL+"/entry"
		}
		if e.TaskID != "" {
			return e.TaskID == "agent" && root.Err() == nil && strings.HasPrefix(e.URL, site.URL+"/")
		}
		return strings.HasPrefix(e.URL, destination) || strings.HasPrefix(e.URL, site.URL+"/")
	})
	var process windows.Handle
	defer func() {
		release()
		cleanup, end := context.WithTimeout(context.Background(), 4*time.Second)
		defer end()
		_ = h.Close(cleanup, id)
		_ = h.call(cleanup, func() error { win.DestroyWindow(win.HWND(h.parent)); return nil })
		h.Shutdown()
		// The browser process can briefly retain a metrics file in this
		// fixture's TempDir even after the controller has closed.
		if process != 0 {
			defer windows.CloseHandle(process)
			if status, err := windows.WaitForSingleObject(process, 15000); err != nil || status != windows.WAIT_OBJECT_0 {
				t.Errorf("temporary browser still running: status=%d err=%v", status, err)
			}
		}
	}()
	if err := h.call(ctx, func() error {
		h.parent = uintptr(win.CreateWindowEx(win.WS_EX_NOACTIVATE|win.WS_EX_TOOLWINDOW, windows.StringToUTF16Ptr("STATIC"), nil, win.WS_POPUP|win.WS_CLIPCHILDREN, 60, 60, 360, 140, 0, 0, 0, nil))
		if h.parent == 0 {
			return fmt.Errorf("create isolated parent")
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	if err := h.Create(task, nativeTestProfile(t), id, site.URL+"/entry"); err != nil {
		t.Fatal(err)
	}
	if err := h.Present(ctx, Viewport{TabID: id, Width: 360, Height: 140, Scale: 1, Visible: true}); err != nil {
		t.Fatal(err)
	}
	if err := h.call(ctx, func() error {
		view := h.tabs[id].view
		var pid uint32
		if err := raw(unsafe.Pointer(view), view.Vtbl.GetBrowserProcessId, uintptr(unsafe.Pointer(&pid))); err != nil {
			return err
		}
		handle, err := windows.OpenProcess(windows.SYNCHRONIZE, false, pid)
		if err != nil {
			return err
		}
		process = handle
		win.ShowWindow(win.HWND(h.parent), win.SW_SHOWNOACTIVATE)
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	next := func() Event {
		t.Helper()
		timer := time.NewTimer(4 * time.Second)
		defer timer.Stop()
		for {
			select {
			case e := <-events:
				t.Logf("event=%s title=%s source=%q gesture=%t", e.Kind, e.Title, e.TaskID, e.UserInitiated)
				if e.Kind != "user-input" {
					return e
				}
			case <-timer.C:
				v, err := h.evaluate(ctx, id, "document.body.dataset.click")
				t.Fatalf("timeout, fixture click=%s err=%v", v, err)
			}
		}
	}
	if e := next(); e.Title != "fixture" || e.TaskID != "agent" {
		t.Fatal(e)
	}
	// Start a real agent action but hold its server response until the lease ends.
	o, err := h.Observe(task, id)
	if err != nil {
		t.Fatal(err)
	}
	var button string
	for _, e := range o.Elements {
		if e.Role == "button" {
			button = e.ID
		}
	}
	if button == "" {
		t.Fatal("missing synthetic control")
	}
	if err := h.Execute(task, id, Action{Kind: "click", ElementID: button, DocumentID: o.DocumentID, Generation: o.Generation}); err != nil {
		t.Fatal(err)
	}
	select {
	case <-started:
	case <-ctx.Done():
		t.Fatal("agent did not start delayed request")
	}
	h.ShowControl(id, "agent", true)
	stop()
	h.ShowControl(id, "agent", false)
	// Exercise the same isolated-world target resolution as the hardware
	// path. Only the physical input source itself is supplied by the test.
	proveCrossLink := func() {
		t.Helper()
		if err := h.call(ctx, func() error {
			h.identifyManualLink(h.tabs[id], time.Now(), win.POINT{X: 270, Y: 70}, false, false)
			return nil
		}); err != nil {
			t.Fatal(err)
		}
		if _, err := h.evaluate(ctx, id, "new Promise(done=>requestAnimationFrame(()=>done(true)))"); err != nil {
			t.Fatal(err)
		}
		if err := h.call(ctx, func() error {
			g := h.tabs[id].source.gesture
			if g == nil || g.address != destination || g.popup {
				return fmt.Errorf("unresolved cross-site link: %+v", g)
			}
			return nil
		}); err != nil {
			t.Fatal(err)
		}
	}
	proveCrossLink()
	release()
	if e := next(); e.Kind != "blocked" || e.TaskID != "agent" || e.URL != destination+"-late" {
		t.Fatalf("late navigation wasn't denied: %+v", e)
	}
	// CDP mouse input is indistinguishable from a native user gesture to
	// WebView2. Nothing here goes through the desktop input stack.
	if _, err := h.evaluate(ctx, id, "new Promise(done=>requestAnimationFrame(()=>requestAnimationFrame(()=>done(true))))"); err != nil {
		t.Fatal(err)
	}
	for _, kind := range []string{"mousePressed", "mouseReleased"} {
		if _, err := h.cdp(ctx, id, "Input.dispatchMouseEvent", map[string]any{"type": kind, "button": "left", "clickCount": 1, "x": 30, "y": 30}); err != nil {
			t.Fatal(err)
		}
	}
	if e := next(); e.Kind != "blocked" || e.TaskID != "agent" || e.URL != site.URL+"/same" {
		t.Fatalf("synthetic gesture became manual: %+v", e)
	}
	if evidence, err := h.evaluate(ctx, id, "document.body.dataset.click"); err == nil {
		t.Logf("CDP click evidence=%s", evidence)
	}
	click := func(right, proof bool) Event {
		t.Helper()
		if _, err := h.evaluate(ctx, id, "new Promise(done=>requestAnimationFrame(()=>requestAnimationFrame(()=>done(true))))"); err != nil {
			t.Fatal(err)
		}
		if proof {
			proveCrossLink()
		}
		if err := h.call(ctx, func() error {
			tab := h.tabs[id]
			return postFixtureClick(h, tab, right)
		}); err != nil {
			t.Fatal(err)
		}
		return next()
	}
	for _, right := range []bool{false, true} {
		e := click(right, false)
		if evidence, err := h.evaluate(ctx, id, "document.body.dataset.click"); err == nil {
			t.Logf("HWND click evidence=%s", evidence)
		}
		t.Logf("after cancel right=%v same=%d cross=%d", right, same.Load(), cross.Load())
		want := site.URL + "/same"
		if right {
			want = destination
		}
		if e.Kind != "blocked" || e.TaskID != "agent" || e.URL != want || same.Load() != 0 || cross.Load() != 0 {
			t.Fatalf("unexpected decision for %s: %+v", want, e)
		}
	}
	// Matching the clicked URL still does not authorize a form body.
	proveCrossLink()
	if _, err := h.cdp(ctx, id, "Runtime.evaluate", map[string]any{
		"expression":  `(()=>{const f=document.createElement('form');f.method='post';f.action=document.links[1].href;document.body.append(f);f.submit()})()`,
		"userGesture": true,
	}); err != nil {
		t.Fatal(err)
	}
	if e := next(); e.Title == "cross" || cross.Load() != 0 {
		t.Fatalf("POST inherited the click: %+v", e)
	}

	if e := click(true, true); e.Title != "cross" || e.TaskID != "" || cross.Load() != 1 {
		t.Fatalf("positive control did not recover manual navigation: %+v", e)
	}
	if err := h.Navigate(nextTask, id, site.URL+"/entry"); err != nil {
		t.Fatal(err)
	}
	if e := next(); e.Title != "fixture" || e.TaskID != "second" {
		t.Fatal(e)
	}
	stopOther()
	if _, err := h.Command(ctx, id, "reload", ""); err != nil {
		t.Fatal(err)
	}
	if e := next(); e.Title != "fixture" || e.TaskID != "" {
		t.Fatal(e)
	}
	if e := click(true, false); e.Title != "cross" || cross.Load() != 2 || e.TaskID != "" {
		t.Fatal(e)
	}
	// Closing immediately after the denied redirect must not release the
	// paused follow-up as a side-effect of disconnecting interception.
	if err := h.Navigate(WithTaskID(ctx, "closing"), id, site.URL+"/closing"); err != nil {
		t.Fatal(err)
	}
	if e := next(); e.Kind != "blocked" || e.TaskID != "closing" {
		t.Fatal(e)
	}
	if err := h.Close(ctx, id); err != nil {
		t.Fatal(err)
	}
}

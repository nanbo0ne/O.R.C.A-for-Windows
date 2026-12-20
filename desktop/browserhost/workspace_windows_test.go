//go:build windows

package browserhost

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"image/png"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"testing"
	"time"
	"unsafe"

	"github.com/lxn/win"
	"golang.org/x/sys/windows"
)

func TestNativeWorkspaceNavigationHiddenViewportAndDrag(t *testing.T) {
	if os.Getenv("ORCA_BROWSER_NATIVE_TEST") != "1" {
		t.Skip("isolated native test is opt-in")
	}
	entered, release := make(chan struct{}, 1), make(chan struct{})
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/slow" {
			entered <- struct{}{}
			<-release
		}
		fmt.Fprint(w, `<!doctype html><title>workspace fixture</title><p>search needle</p><form onsubmit="event.preventDefault();document.body.dataset.query=this.querySelector('input').value"><input id="q" type="search"></form><button id="go" onclick="document.body.dataset.clicked='yes';document.body.dataset.clicks=+(document.body.dataset.clicks||0)+1">click</button><canvas width="300" height="200"></canvas><script>const c=document.querySelector('canvas'),x=c.getContext('2d');x.fillStyle='red';x.fillRect(0,0,100,100);c.onmousedown=()=>document.body.dataset.down='yes';c.onmousemove=e=>{if(e.buttons)document.body.dataset.drag='yes'};c.onmouseup=()=>document.body.dataset.up='yes';</script>`)
	}))
	defer server.Close()
	defer func() {
		select {
		case <-release:
		default:
			close(release)
		}
	}()
	ctx, cancel := context.WithTimeout(context.Background(), 60*time.Second)
	defer cancel()
	h := New(nil)
	h.SetNavigationGuard(func(id, url string) bool { return strings.HasPrefix(url, server.URL) })
	if err := h.call(ctx, func() error {
		h.parent = uintptr(win.CreateWindowEx(0, windows.StringToUTF16Ptr("STATIC"), nil, win.WS_OVERLAPPEDWINDOW, 0, 0, 1000, 800, 0, 0, 0, nil))
		if h.parent == 0 {
			return fmt.Errorf("fixture window")
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	defer func() {
		_ = h.call(context.Background(), func() error { win.DestroyWindow(win.HWND(h.parent)); return nil })
		h.Shutdown()
	}()
	createCtx, finish := context.WithCancel(ctx)
	if err := h.Create(createCtx, nativeTestProfile(t), "page", server.URL); err != nil {
		t.Fatal(err)
	}
	finish() // A short-lived task may create a tab, but must not own its lifetime.
	observe := func() Observation {
		t.Helper()
		for ctx.Err() == nil {
			o, e := h.Observe(ctx, "page")
			if e == nil && strings.Contains(o.Text, "search needle") {
				return o
			}
			if e != nil && !errors.Is(e, ErrStaleObservation) {
				t.Fatal(e)
			}
			time.Sleep(25 * time.Millisecond)
		}
		t.Fatal(ctx.Err())
		return Observation{}
	}
	o := observe()
	if err := h.Navigate(ctx, "page", server.URL+"/slow"); err != nil {
		t.Fatal(err)
	}
	select {
	case <-entered:
	case <-ctx.Done():
		t.Fatal(ctx.Err())
	}
	// Race a world request with commit. Some runtimes defer CDP until commit.
	worldDone := make(chan struct{})
	go func() { _, _ = h.isolatedWorld(ctx, "page"); close(worldDone) }()
	time.Sleep(50 * time.Millisecond)
	close(release)
	<-worldDone
	o = observe()
	for i := 0; i < 5; i++ {
		if err := h.Navigate(ctx, "page", fmt.Sprintf("%s/?n=%d", server.URL, i)); err != nil {
			t.Fatal(err)
		}
		o = observe()
	}
	if err := h.Present(ctx, Viewport{TabID: "page", Width: 640, Height: 480, Scale: 1, Visible: true}); err != nil {
		t.Fatal(err)
	}
	for _, invalid := range []Viewport{
		{TabID: "closed", Visible: true, Width: 640, Height: 480, Scale: 1},
		{TabID: "page", Visible: true, Width: 0.1, Height: 480, Scale: 1},
	} {
		if err := h.Present(ctx, invalid); err == nil {
			t.Fatalf("accepted unavailable viewport: %+v", invalid)
		}
		if err := h.call(ctx, func() error {
			tab := h.tabs["page"]
			if tab.pointer.shown || readBool(unsafe.Pointer(tab.controller), tab.controller.Vtbl.GetIsVisible) {
				return fmt.Errorf("stale page or pointer exposed after failed tab change")
			}
			return nil
		}); err != nil {
			t.Fatal(err)
		}
		if err := h.Present(ctx, Viewport{TabID: "page", Width: 640, Height: 480, Scale: 1, Visible: true}); err != nil {
			t.Fatal(err)
		}
	}
	if err := h.Present(ctx, Viewport{Visible: false}); err != nil {
		t.Fatal(err)
	}
	o = observe()
	if len(o.Screenshot) == 0 {
		t.Fatal("folded page lost screenshot")
	}
	restore, err := h.wakeRenderer(ctx, "page")
	if err != nil {
		t.Fatal(err)
	}
	if err = h.Present(ctx, Viewport{TabID: "page", Width: 640, Height: 480, Scale: 1, Visible: true}); err != nil {
		t.Fatal(err)
	}
	restore()
	if err = h.call(ctx, func() error {
		tab := h.tabs["page"]
		if !readBool(unsafe.Pointer(tab.controller), tab.controller.Vtbl.GetIsVisible) {
			return fmt.Errorf("old renderer cleanup hid newer user presentation")
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	if err = h.Present(ctx, Viewport{Visible: false}); err != nil {
		t.Fatal(err)
	}
	img, err := png.Decode(bytes.NewReader(o.Screenshot))
	if err != nil {
		t.Fatal(err)
	}
	first := img.At(0, 0)
	different := false
	for y := 0; y < img.Bounds().Dy(); y += 8 {
		for x := 0; x < img.Bounds().Dx(); x += 8 {
			if img.At(x, y) != first {
				different = true
			}
		}
	}
	if !different {
		t.Fatal("folded screenshot is blank")
	}
	act := func(a Action) {
		t.Helper()
		a.DocumentID = o.DocumentID
		a.Generation = o.Generation
		if err := h.Execute(ctx, "page", a); err != nil {
			t.Fatal(err)
		}
		o = observe()
	}
	act(Action{Kind: "viewport", Width: 900, Height: 700})
	if o.ViewportWidth != 900 || o.ViewportHeight != 700 {
		t.Fatal("page viewport not overridden", o.ViewportWidth, o.ViewportHeight)
	}
	act(Action{Kind: "find", Text: "search needle"})
	var search string
	for _, e := range o.Elements {
		if e.Type == "search" {
			search = e.ID
		}
	}
	act(Action{Kind: "search", ElementID: search, Text: "synthetic query"})
	var button string
	for _, e := range o.Elements {
		if e.Role == "button" {
			button = e.ID
		}
	}
	act(Action{Kind: "dblclick", ElementID: button})
	var canvas Element
	for _, e := range o.Elements {
		if e.Role == "canvas" {
			canvas = e
		}
	}
	act(Action{Kind: "drag", X: canvas.X + 10, Y: canvas.Y + 10, ToX: canvas.X + 150, ToY: canvas.Y + 80})
	data, err := h.evaluate(ctx, "page", "JSON.stringify(document.body.dataset)")
	if err != nil || !strings.Contains(string(data), "drag") || !strings.Contains(string(data), "up") || !strings.Contains(string(data), "clicked") {
		t.Fatal(string(data), err)
	}
	data, err = h.evaluate(ctx, "page", "document.body.dataset.clicks+'|'+document.body.dataset.query")
	if err != nil || string(data) != `"2|synthetic query"` {
		t.Fatal("double click/search did not reach page", string(data), err)
	}
	if _, err = h.Command(ctx, "page", "viewport-restore", ""); err != nil {
		t.Fatal(err)
	}
	o = observe()
	if o.ViewportWidth == 900 {
		t.Fatal("override not restored")
	}
	if err = h.call(ctx, func() error {
		tab := h.tabs["page"]
		if readBool(unsafe.Pointer(tab.controller), tab.controller.Vtbl.GetIsVisible) {
			return fmt.Errorf("agent stole visibility")
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
}

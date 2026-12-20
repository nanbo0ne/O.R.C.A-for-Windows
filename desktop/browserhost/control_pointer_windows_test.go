//go:build windows

package browserhost

import (
	"context"
	"fmt"
	"math"
	"os"
	"testing"
	"time"

	"github.com/lxn/win"
	"golang.org/x/sys/windows"
)

func TestControlPointerPixels(t *testing.T) {
	for _, scale := range []float64{1, 1.25, 1.5, 2, 3} {
		n, buf := pointerBitmap(scale)
		var blue, halo, outline int
		for _, pixel := range buf {
			a, r, g, b := pixel>>24, (pixel>>16)&255, (pixel>>8)&255, pixel&255
			if r > a || g > a || b > a {
				t.Fatal("non-premultiplied pointer")
			}
			if a == 255 && b > 240 && r < 40 && g < 140 {
				blue++
			}
			if a < 128 && a > 10 && b > r {
				halo++
			}
			if r >= 245 && g >= 245 && b >= 245 {
				outline++
			}
		}
		if blue < 100 || halo < 80 || outline < 15 || buf[0] != 0 || buf[n*n-1] != 0 {
			t.Fatalf("scale %g: blue=%d halo=%d outline=%d", scale, blue, halo, outline)
		}
	}
}

func TestNativeControlPointerOverlay(t *testing.T) {
	if os.Getenv("ORCA_BROWSER_POINTER_TEST") != "1" {
		t.Skip("use scripts/test-browser-pointer.ps1 to embed Wails manifest")
	}
	ctx, cancel := context.WithTimeout(context.Background(), 12*time.Second)
	defer cancel()
	h := New(nil)
	defer h.Shutdown()
	if err := h.call(ctx, func() error {
		parent := win.CreateWindowEx(0, windows.StringToUTF16Ptr("STATIC"), nil, win.WS_OVERLAPPEDWINDOW, 0, 0, 900, 650, 0, 0, 0, nil)
		if parent == 0 {
			return fmt.Errorf("test parent HWND")
		}
		h.parent = uintptr(parent)
		h.tabs["owned"] = &nativeTab{id: "owned", hwnd: parent, width: 700, height: 450, zoom: 1, pointer: controlPointer{shown: true, scale: 1.25}}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	defer h.call(ctx, func() error { delete(h.tabs, "owned"); win.DestroyWindow(win.HWND(h.parent)); return nil })
	h.ShowControl("owned", "one", true)
	h.ShowControl("owned", "two", true)
	h.ShowControl("owned", "one", false)
	h.pointControl(WithTaskID(ctx, "two"), "owned", 147, 98, 1.5)
	// A stale action from a previous lease cannot steer the current cursor.
	h.pointControl(WithTaskID(ctx, "one"), "owned", 321, 250, 1.5)
	time.Sleep(200 * time.Millisecond)
	if err := h.call(ctx, func() error {
		p := &h.tabs["owned"].pointer
		if p.lease != "two" || p.window == 0 || p.paintedScale != 1.25 {
			return fmt.Errorf("layer not presented: %+v", p)
		}
		var rect win.RECT
		if !win.GetWindowRect(p.window, &rect) || rect.Right-rect.Left < 50 || math.Abs(p.x*1.25-147*1.5) > 1 || math.Abs(p.y*1.25-98*1.5) > 1 {
			return fmt.Errorf("bad placement: %+v %+v", p, rect)
		}
		style := win.GetWindowLong(p.window, win.GWL_EXSTYLE)
		want := int32(win.WS_EX_LAYERED | win.WS_EX_TRANSPARENT | win.WS_EX_NOACTIVATE)
		if style&want != want {
			return fmt.Errorf("pointer intercepts input: %x", style)
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	h.ShowControl("owned", "two", false)
	if err := h.call(ctx, func() error {
		p := &h.tabs["owned"].pointer
		if p.lease != "" || win.GetWindowLong(p.window, win.GWL_STYLE)&win.WS_VISIBLE != 0 {
			return fmt.Errorf("control ended but cursor remains")
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
}

//go:build windows

package browserhost

import (
	"context"
	"math"
	"time"
	"unsafe"

	"github.com/lxn/win"
	"golang.org/x/sys/windows"
)

// The browser is an HWND above the Wails webview. This non-activating child
// stays clipped to its own tab, passes input through and never touches the DOM
// or the user's system cursor. All fields belong to the browser STA.
type controlPointer struct {
	window                 win.HWND
	lease                  string
	scale, paintedScale    float64
	shown, targeted        bool
	x, y, targetX, targetY float64
	revision               uint64
}

var updatePointerLayer = windows.NewLazySystemDLL("user32.dll").NewProc("UpdateLayeredWindow")

const pointerPadding = 10

func pointerBitmap(scale float64) (int32, []uint32) {
	side := int32(math.Ceil(46 * scale))
	pixels := make([]uint32, side*side)
	shape := [...]struct{ x, y float64 }{
		{0, 0}, {20, 13.6}, {11.5, 14.5}, {16, 22.9}, {11.6, 25.1}, {7.3, 16.6}, {1, 22.5},
	}
	// Signed distance to the arrow gives an antialiased white keyline and
	// soft blue halo without a dedicated graphics device. BGRA is premultiplied.
	for i := range pixels {
		x := (float64(i%int(side))+.5)/scale - pointerPadding
		y := (float64(i/int(side))+.5)/scale - pointerPadding
		inside, distance := false, 100.
		for j, a := range shape {
			b := shape[(j+1)%len(shape)]
			dx, dy := b.x-a.x, b.y-a.y
			u := max(0., min(1., ((x-a.x)*dx+(y-a.y)*dy)/(dx*dx+dy*dy)))
			distance = min(distance, math.Hypot(x-a.x-u*dx, y-a.y-u*dy))
			if (a.y > y) != (b.y > y) && x < a.x+dx*(y-a.y)/dy {
				inside = !inside
			}
		}
		if inside {
			distance = -distance
		}
		fill := min(1., max(0., .5-distance*scale))
		outline := min(1., max(0., .5+(1.45-distance)*scale)) - fill
		fade := min(1., min(x+pointerPadding, y+pointerPadding)/2)
		glow := .56 * math.Exp(-distance*distance/36) * (1 - fill - outline) * fade
		channel := func(n float64) uint32 { return uint32(math.Round(min(255., max(0., n)))) }
		pixels[i] = channel((fill+outline+glow)*255)<<24 | channel(fill*17+outline*255+glow*25)<<16 |
			channel(fill*110+outline*255+glow*142)<<8 | channel((fill+outline+glow)*255)
	}
	return side, pixels
}

func (p *controlPointer) paint(parent win.HWND) bool {
	if p.window != 0 && p.paintedScale == p.scale {
		return true
	}
	if p.window == 0 {
		p.window = win.CreateWindowEx(win.WS_EX_LAYERED|win.WS_EX_TRANSPARENT|win.WS_EX_NOACTIVATE,
			windows.StringToUTF16Ptr("STATIC"), nil, win.WS_CHILD|win.WS_CLIPSIBLINGS, 0, 0, 1, 1, parent, 0, 0, nil)
		if p.window == 0 {
			return false
		}
	}
	side, pixels := pointerBitmap(p.scale)
	dc := win.CreateCompatibleDC(0)
	if dc == 0 {
		return false
	}
	defer win.DeleteDC(dc)
	var bits unsafe.Pointer
	info := win.BITMAPINFOHEADER{BiWidth: side, BiHeight: -side, BiPlanes: 1, BiBitCount: 32}
	info.BiSize = uint32(unsafe.Sizeof(info))
	bitmap := win.CreateDIBSection(dc, &info, win.DIB_RGB_COLORS, &bits, 0, 0)
	if bitmap == 0 {
		return false
	}
	defer win.DeleteObject(win.HGDIOBJ(bitmap))
	if bits == nil {
		return false
	}
	copy(unsafe.Slice((*uint32)(bits), len(pixels)), pixels)
	old := win.SelectObject(dc, win.HGDIOBJ(bitmap))
	defer win.SelectObject(dc, old)
	blend := win.BLENDFUNCTION{SourceConstantAlpha: 255, AlphaFormat: win.AC_SRC_ALPHA}
	size := [2]int32{side, side}
	origin := win.POINT{}
	const ulwAlpha = 2
	ok, _, _ := updatePointerLayer.Call(uintptr(p.window), 0, 0, uintptr(unsafe.Pointer(&size)), uintptr(dc), uintptr(unsafe.Pointer(&origin)), 0, uintptr(unsafe.Pointer(&blend)), ulwAlpha)
	if ok == 0 {
		return false
	}
	p.paintedScale = p.scale
	return true
}

func (p *controlPointer) hide() {
	p.revision++
	if p.window != 0 {
		win.ShowWindow(p.window, win.SW_HIDE)
	}
}

func (p *controlPointer) refresh(t *nativeTab) {
	if !p.shown || p.lease == "" || t.closed || p.scale <= 0 {
		p.hide()
		return
	}
	if !p.targeted {
		p.x, p.y = 24, 24
	}
	if !p.paint(t.hwnd) {
		return
	}
	px := func(at, extent float64) int32 {
		return int32(math.Round((max(0., min(at, extent-1)) - pointerPadding) * p.scale))
	}
	win.SetWindowPos(p.window, win.HWND_TOP, px(p.x, t.width), px(p.y, t.height), 0, 0, win.SWP_NOSIZE|win.SWP_NOACTIVATE|win.SWP_SHOWWINDOW)
}

// ShowControl binds the indicator to one task. A late cleanup from a cancelled
// task cannot remove the next task's pointer.
func (h *Host) ShowControl(id, lease string, active bool) {
	if id == "" || lease == "" {
		return
	}
	ctx, cancel := context.WithTimeout(context.Background(), time.Second)
	defer cancel()
	_ = h.call(ctx, func() error {
		t, err := h.tab(id)
		if err != nil {
			return err
		}
		p := &t.pointer
		if !active && p.lease != lease {
			return nil
		}
		p.revision++
		p.lease = ""
		p.targeted = false
		if active {
			p.lease = lease
		}
		p.refresh(t)
		return nil
	})
}

// Glide without delaying or replaying the approved input. CSS coordinates
// include page zoom, whereas the viewport and arrow use unzoomed DIPs.
func (h *Host) pointControl(ctx context.Context, id string, x, y, dpr float64) {
	lease := TaskIDFromContext(ctx)
	if lease == "" {
		return
	}
	_ = h.post(ctx, func() {
		t, err := h.tab(id)
		if err != nil || t.pointer.lease != lease || ctx.Err() != nil {
			return
		}
		p := &t.pointer
		ratio := t.zoom
		if dpr > 0 && p.scale > 0 {
			ratio = dpr / p.scale
		}
		p.targeted = true
		p.targetX, p.targetY = x*ratio, y*ratio
		p.revision++
		revision := p.revision
		x0, y0 := p.x, p.y
		if !p.shown {
			p.x, p.y = p.targetX, p.targetY
			return
		}
		var tick func(int)
		tick = func(frame int) {
			if revision != p.revision || t.closed || !p.shown {
				return
			}
			f := 1 - math.Pow(1-float64(frame)/6, 3)
			p.x, p.y = x0+(p.targetX-x0)*f, y0+(p.targetY-y0)*f
			p.refresh(t)
			if frame < 6 {
				time.AfterFunc(14*time.Millisecond, func() {
					_ = h.post(context.Background(), func() { tick(frame + 1) })
				})
			}
		}
		tick(1)
	})
}

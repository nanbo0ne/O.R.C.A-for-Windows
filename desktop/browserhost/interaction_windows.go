//go:build windows

package browserhost

import (
	"context"
	"encoding/json"
	"errors"
	"math"
	"time"
	"unsafe"
)

// IsVisible wakes WebView2's renderer, not the hidden child HWND. Never show or
// focus a window here. A newer user presentation supersedes this restoration.
func (h *Host) wakeRenderer(ctx context.Context, id string) (func(), error) {
	var hidden bool
	var revision uint64
	err := h.call(ctx, func() error {
		t, e := h.tab(id)
		if e != nil {
			return e
		}
		revision = t.presentation
		hidden = !readBool(unsafe.Pointer(t.controller), t.controller.Vtbl.GetIsVisible)
		if hidden {
			return raw(unsafe.Pointer(t.controller), t.controller.Vtbl.PutIsVisible, 1)
		}
		return nil
	})
	return func() {
		if hidden {
			cleanup, cancel := context.WithTimeout(context.Background(), time.Second)
			defer cancel()
			_ = h.call(cleanup, func() error {
				t, e := h.tab(id)
				if e != nil {
					return e
				}
				if t.presentation != revision {
					return nil
				}
				return raw(unsafe.Pointer(t.controller), t.controller.Vtbl.PutIsVisible, 0)
			})
		}
	}, err
}

// Metrics are per renderer, independent of panel visibility and window focus.
func (h *Host) setPageViewport(ctx context.Context, id string, width, height int) error {
	if width == 0 && height == 0 {
		_, err := h.cdp(ctx, id, "Emulation.clearDeviceMetricsOverride", map[string]any{})
		return err
	}
	if width < 320 || width > 3840 || height < 200 || height > 2160 {
		return errors.New("viewport requires width 320-3840 and height 200-2160, or both zero to restore")
	}
	_, err := h.cdp(ctx, id, "Emulation.setDeviceMetricsOverride", map[string]any{"width": width, "height": height, "deviceScaleFactor": 1, "mobile": false})
	return err
}

func (h *Host) drag(ctx context.Context, id string, x, y, toX, toY float64, ref string) (err error) {
	if ref != "" {
		key, _ := json.Marshal(ref)
		data, e := h.evaluate(ctx, id, "(()=>{const e=window.__orcaObserved?.get("+string(key)+");if(!e?.isConnected||window.__orcaSig?.get(e)!==window.__orcaSigOf(e))return null;const r=e.getBoundingClientRect();return {x:r.x+r.width/2,y:r.y+r.height/2}})()")
		if e != nil {
			return e
		}
		if string(data) == "null" {
			return ErrStaleObservation
		}
		var p struct{ X, Y float64 }
		if e = json.Unmarshal(data, &p); e != nil {
			return e
		}
		toX, toY = p.X, p.Y
	}
	data, err := h.evaluate(ctx, id, "({width:innerWidth,height:innerHeight,dpr:devicePixelRatio})")
	if err != nil {
		return err
	}
	var size struct{ Width, Height, DPR float64 }
	if err = json.Unmarshal(data, &size); err != nil {
		return err
	}
	if math.IsNaN(toX) || math.IsNaN(toY) || math.IsInf(toX, 0) || math.IsInf(toY, 0) || toX < 0 || toY < 0 || toX >= size.Width || toY >= size.Height || !h.approvedHit(ctx, id, ref, toX, toY) {
		return errors.New("drag destination must be an approved canvas point inside the viewport")
	}
	send := func(c context.Context, kind string, px, py float64, buttons int) error {
		_, e := h.cdp(c, id, "Input.dispatchMouseEvent", map[string]any{"type": kind, "x": px, "y": py, "button": "left", "buttons": buttons, "clickCount": 1})
		return e
	}
	if err = send(ctx, "mousePressed", x, y, 1); err != nil {
		return uncertainBrowserInput(err)
	}
	defer func() {
		if err != nil {
			// Keep the original document/action fence even during cancellation.
			cleanup, cancel := context.WithTimeout(context.WithoutCancel(ctx), time.Second)
			defer cancel()
			_ = send(cleanup, "mouseReleased", x, y, 0)
			err = uncertainBrowserInput(err)
		}
	}()
	h.pointControl(ctx, id, toX, toY, size.DPR)
	for i := 1; i <= 12; i++ {
		f := float64(i) / 12
		if err = send(ctx, "mouseMoved", x+(toX-x)*f, y+(toY-y)*f, 1); err != nil {
			return err
		}
	}
	return send(ctx, "mouseReleased", toX, toY, 0)
}

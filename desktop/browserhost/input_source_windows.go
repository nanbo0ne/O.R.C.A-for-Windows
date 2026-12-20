//go:build windows

package browserhost

import (
	"encoding/json"
	"fmt"
	"time"
	"unsafe"

	"github.com/lxn/win"
	"golang.org/x/sys/windows"
)

// INPUT_MESSAGE_SOURCE. Missing, injected and system-generated messages do
// not prove that a person interacted with this page.
type inputMessageSource struct {
	device uint32
	origin uint32
}

const (
	deviceKeyboard = 1
	deviceMouse    = 2
	originHardware = 1
	gestureWindow  = time.Second
)

var getInputMessageSource = windows.NewLazySystemDLL("user32.dll").NewProc("GetCurrentInputMessageSource")

func inputDevice(message uint32) uint32 {
	switch message {
	case win.WM_KEYDOWN, win.WM_SYSKEYDOWN:
		return deviceKeyboard
	case win.WM_LBUTTONDOWN, win.WM_MBUTTONDOWN, win.WM_LBUTTONDBLCLK:
		return deviceMouse
	}
	return 0
}

// Run on our own STA only. Do not poll global keyboard/mouse state or use a
// system hook. Some WebView2 child windows receive input in another process;
// in that case no proof is available and the task attribution must survive.
func (h *Host) notePhysicalInput(msg *win.MSG) {
	device := inputDevice(msg.Message)
	if device == 0 || msg.HWnd == 0 || getInputMessageSource.Find() != nil {
		return
	}
	var source inputMessageSource
	ok, _, _ := getInputMessageSource.Call(uintptr(unsafe.Pointer(&source)))
	if ok == 0 || source.device != device || source.origin != originHardware {
		return
	}
	age := time.Duration(uint32(windows.DurationSinceBoot()/time.Millisecond)-msg.Time) * time.Millisecond
	if age >= gestureWindow || !win.IsWindowVisible(msg.HWnd) {
		return
	}
	for _, t := range h.tabs {
		if t.hwnd != 0 && (t.hwnd == msg.HWnd || win.IsChild(t.hwnd, msg.HWnd)) {
			if !t.manualRecoveryAllowed() {
				return
			}
			t.source.gesture = nil
			if device == deviceKeyboard && msg.WParam != win.VK_RETURN {
				return
			}
			point := msg.Pt
			if device == deviceMouse && !win.ScreenToClient(t.hwnd, &point) {
				return
			}
			h.identifyManualLink(t, time.Now().Add(-age), point, device == deviceKeyboard, msg.Message == win.WM_MBUTTONDOWN)
			return
		}
	}
}

func (t *nativeTab) manualRecoveryAllowed() bool {
	if t.closed || t.isLoading() || t.pointer.lease != "" || !t.source.page.automated {
		return false
	}
	select {
	case <-t.source.page.done:
		return true
	default:
		return false
	}
}

type manualGesture struct {
	until   time.Time
	address string
	popup   bool
}

// A delayed script navigation can carry IsUserInitiated even after cancellation.
// A physical input timestamp alone must not grant the next arbitrary URL.
// Hit-test in the existing isolated world; never run in the page's JS world.
func (h *Host) identifyManualLink(t *nativeTab, when time.Time, point win.POINT, keyboard, middle bool) {
	if !t.manualRecoveryAllowed() || t.world == 0 || t.gate == nil || !t.gate.ready {
		return
	}
	g := &manualGesture{until: when.Add(gestureWindow)}
	t.source.gesture = g
	target := "document.activeElement"
	if !keyboard {
		target = fmt.Sprintf("document.elementFromPoint(%d/devicePixelRatio,%d/devicePixelRatio)", point.X, point.Y)
	}
	expression := `(()=>{const a=` + target + `?.closest("a[href]");
		if(!(a instanceof HTMLAnchorElement)||a.hasAttribute("download")||a.href.length>8192)return null;
		const url=new URL(a.href);
		if(!["http:","https:"].includes(url.protocol)||url.username||url.password)return null;
		const target=(a.target||document.querySelector("base[target]")?.target||"_self").toLowerCase();
		if(target!=="_self"&&target!=="_blank")return null;
		return {url:url.href,popup:target==="_blank"};
	})()`
	params := map[string]any{"contextId": t.world, "expression": expression, "returnByValue": true}
	world, document, presentation := t.world, t.document, t.presentation
	err := h.cdpAsync(t, "Runtime.evaluate", params, func(data json.RawMessage, err error) {
		if err != nil || t.closed || t.source.gesture != g || t.world != world || t.document != document ||
			t.presentation != presentation || !time.Now().Before(g.until) || !t.manualRecoveryAllowed() {
			return
		}
		var reply struct {
			Result struct {
				Value struct {
					URL   string
					Popup bool
				}
			}
		}
		if json.Unmarshal(data, &reply) == nil {
			g.address = reply.Result.Value.URL
			g.popup = middle || reply.Result.Value.Popup
		}
	})
	if err != nil && t.source.gesture == g {
		t.source.gesture = nil
	}
}

func (t *nativeTab) takeManualGesture(initiated bool, address string, popup bool) bool {
	g := t.source.gesture
	t.source.gesture = nil
	return initiated && g != nil && address != "" && g.address == address && g.popup == popup &&
		time.Now().Before(g.until) && t.manualRecoveryAllowed()
}

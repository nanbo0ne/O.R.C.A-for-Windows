//go:build windows

package browserhost

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
	"unsafe"

	wv "github.com/nanbo0ne/O.R.C.A-for-Windows/desktop/browserhost/internal/webviewabi"
)

// WebResourceRequested(DOCUMENT) also matches iframes and does not expose
// their frame IDs. Fetch pauses only document requests, including every HTTP
// redirect, and identifies both the frame and preceding request. All state
// below is owned by the WebView STA; no network worker or proxy is involved.
type documentGate struct {
	receiver *wv.ICoreWebView2DevToolsProtocolEventReceiver
	token    int64
	root     string
	ready    bool
	permit   documentPermit
}

type documentPermit struct {
	navigation uint64
	owner      eventOwner
	address    string
	previous   string
	allowed    bool
	redirect   bool
}

// Deliberately do not decode or log headers, cookies, or form contents.
type pausedDocument struct {
	RequestID           string `json:"requestId"`
	FrameID             string `json:"frameId"`
	RedirectedRequestID string `json:"redirectedRequestId"`
	ResourceType        string `json:"resourceType"`
	Request             struct {
		URL    string `json:"url"`
		Method string `json:"method"`
	} `json:"request"`
}

// Never inherit an unused approval from a manual visit or another task
// while waiting for the new owner's NavigationStarting callback.
func (g *documentGate) arm(owner eventOwner) {
	if g != nil && owner.automated && g.permit.owner != owner {
		g.permit = documentPermit{owner: owner}
	}
}

func (g *documentGate) navigation(id uint64, owner eventOwner, address string, redirect, allowed bool) {
	if g == nil {
		return
	}
	address, _, _ = strings.Cut(address, "#")
	p := documentPermit{navigation: id, owner: owner, address: address, redirect: redirect, allowed: allowed}
	if redirect && g.permit.navigation == id {
		p.previous = g.permit.previous
	}
	g.permit = p
}

func (g *documentGate) allow(p pausedDocument) bool {
	if p.ResourceType == "" || p.FrameID == "" || g.root == "" || p.RequestID == "" {
		return false
	}
	if p.ResourceType != "Document" || p.FrameID != g.root {
		return true
	}
	a := &g.permit
	// A pending redirect from the preceding navigation cannot consume
	// permission for the next one, even if the destinations are identical.
	if p.RedirectedRequestID != "" && p.RedirectedRequestID != a.previous {
		return false
	}
	if a.navigation != 0 && !a.allowed {
		return false
	}
	if a.owner.automated || a.owner.manualLink {
		if a.owner.manualLink && p.Request.Method != "GET" {
			return false
		}
		address, _, _ := strings.Cut(p.Request.URL, "#")
		if !g.ready || a.navigation == 0 || address == "" || a.address != address || a.redirect != (p.RedirectedRequestID != "") {
			return false
		}
		select {
		case <-a.owner.done:
			return false
		default:
		}
		a.address = "" // one native decision authorizes one request
	}
	a.previous = p.RequestID
	return true
}

var errDocumentGate = errors.New("browser document interception unavailable; reopen the tab before agent control")

func (h *Host) ensureDocumentGate(ctx context.Context, id string) error {
	if TaskIDFromContext(ctx) == "" {
		return nil
	}
	done := make(chan error, 1)
	if err := h.post(ctx, func() {
		t, err := h.tab(id)
		if err != nil {
			done <- err
			return
		}
		h.startDocumentGate(t, func(err error) { done <- err })
	}); err != nil {
		return err
	}
	select {
	case err := <-done:
		return err
	case <-ctx.Done():
		return ctx.Err()
	case <-h.done:
		return errors.New("browser host stopped")
	}
}

func (h *Host) startDocumentGate(t *nativeTab, finish func(error)) {
	if t.gate != nil {
		if t.gate.ready {
			finish(nil)
		} else {
			finish(errDocumentGate)
		}
		return
	}
	g := &documentGate{}
	g.arm(t.source.page)
	t.gate = g
	// Obtain the main frame and subscribe before enabling the first pause.
	// This also runs before the first navigation of a newly approved popup.
	err := h.cdpAsync(t, "Page.getFrameTree", struct{}{}, func(body json.RawMessage, err error) {
		var tree struct {
			FrameTree struct {
				Frame struct {
					ID string `json:"id"`
				} `json:"frame"`
			} `json:"frameTree"`
		}
		if t.closed || err != nil || json.Unmarshal(body, &tree) != nil || tree.FrameTree.Frame.ID == "" {
			finish(errDocumentGate)
			return
		}
		g.root = tree.FrameTree.Frame.ID
		if err := g.subscribe(h, t); err != nil {
			finish(errDocumentGate)
			return
		}
		params := map[string]any{"patterns": []any{map[string]string{"urlPattern": "*", "resourceType": "Document", "requestStage": "Request"}}}
		if err := h.cdpAsync(t, "Fetch.enable", params, func(result json.RawMessage, err error) {
			var reply struct{ Error json.RawMessage }
			if t.closed || err != nil || len(result) == 0 || result[0] != '{' || json.Unmarshal(result, &reply) != nil || reply.Error != nil {
				finish(errDocumentGate)
				return
			}
			g.ready = true
			finish(nil)
		}); err != nil {
			finish(errDocumentGate)
		}
	})
	if err != nil {
		finish(errDocumentGate)
	}
}

func (g *documentGate) subscribe(h *Host, t *nativeTab) error {
	var receiver *wv.ICoreWebView2DevToolsProtocolEventReceiver
	err := raw(unsafe.Pointer(t.view), t.view.Vtbl.GetDevToolsProtocolEventReceiver, uintptr(unsafe.Pointer(ptr("Fetch.requestPaused"))), uintptr(unsafe.Pointer(&receiver)))
	if err != nil || receiver == nil {
		return errDocumentGate
	}
	handler := newCOMCallback(false, func(_ uintptr, arg unsafe.Pointer) uintptr {
		if t.closed {
			return 0
		}
		var p pausedDocument
		if arg != nil {
			a := (*wv.ICoreWebView2DevToolsProtocolEventReceivedEventArgs)(arg)
			if json.Unmarshal([]byte(readString(unsafe.Pointer(a), a.Vtbl.GetParameterObjectAsJson)), &p) != nil {
				g.fail(h, t)
				return 0
			}
		}
		if p.RequestID == "" {
			g.fail(h, t)
			return 0
		}
		// Passing just the ID preserves the browser's method, body, credentials
		// and redirect semantics. Never cancel and reconstruct an approved POST.
		method := "Fetch.continueRequest"
		params := map[string]string{"requestId": p.RequestID}
		if !g.allow(p) {
			method = "Fetch.failRequest"
			params["errorReason"] = "Aborted"
		}
		// An iframe can disappear or a navigation can be superseded before
		// acknowledgement. Its stale request ID must not stop the new page.
		tracked := p.FrameID == g.root && g.permit.owner.automated && g.permit.previous == p.RequestID
		if err := h.cdpAsync(t, method, params, func(_ json.RawMessage, err error) {
			if err != nil && tracked && !t.closed && t.loading && g.permit.previous == p.RequestID {
				g.fail(h, t)
			}
		}); err != nil && tracked {
			g.fail(h, t)
		}
		return 0
	})
	defer handler.release()
	if err = raw(unsafe.Pointer(receiver), receiver.Vtbl.AddDevToolsProtocolEventReceived, handler.pointer(), uintptr(unsafe.Pointer(&g.token))); err != nil {
		_ = raw(unsafe.Pointer(receiver), receiver.Vtbl.Release)
		return err
	}
	g.receiver = receiver
	return nil
}

func (g *documentGate) fail(h *Host, t *nativeTab) {
	if !g.ready {
		return
	}
	g.ready = false
	_ = t.view.Stop()
	e := t.event("error")
	e.TaskID = g.permit.owner.taskID
	e.Error = errDocumentGate.Error()
	h.event(t, e)
}

func (g *documentGate) close() {
	if g == nil || g.receiver == nil {
		return
	}
	// Do not disable Fetch and inadvertently release paused requests.
	r := g.receiver
	g.receiver = nil
	_ = raw(unsafe.Pointer(r), r.Vtbl.RemoveDevToolsProtocolEventReceived, uintptr(g.token))
	_ = raw(unsafe.Pointer(r), r.Vtbl.Release)
}

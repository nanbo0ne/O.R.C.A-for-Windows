//go:build windows

package browserhost

import (
	"context"
	"errors"
	"net/url"
	"slices"
	"strings"
	"time"
)

// Only the STA reads and writes these values. Never retain a task context or
// infer the source when the event worker happens to deliver a notification.
type eventOwner struct {
	taskID     string
	automated  bool
	manualLink bool
	done       <-chan struct{}
}

func ownerFromContext(ctx context.Context) eventOwner {
	task, _ := ctx.Value(taskIDKey{}).(taskBinding)
	return eventOwner{taskID: task.id, automated: task.id != "", done: task.done}
}

func scriptDialogKind(code int32, err error) string {
	if err == nil {
		switch code {
		case 0:
			return "alert"
		case 1:
			return "confirm"
		case 2:
			return "prompt"
		case 3:
			return "beforeunload"
		}
	}
	return "unknown"
}

type eventSource struct {
	page             eventOwner
	navigation       eventOwner
	requests         []*navigationRequest
	previousDocument string
	gesture          *manualGesture
}

type navigationRequest struct {
	address string
	owner   eventOwner
	expires time.Time
}

func (t *nativeTab) event(kind string) Event {
	return Event{TabID: t.id, Kind: kind, TaskID: t.source.page.taskID,
		DocumentID: t.document, Generation: t.generation}
}

func (t *nativeTab) inputEvent(taskID string) Event {
	e := t.event("user-input")
	if taskID == "" {
		taskID = t.pointer.lease
	}
	if taskID != "" {
		e.TaskID = taskID
	}
	return e
}

// Bind before dispatch, independently of whether ShowControl ran or timed out.
// A focus change, cancellation or pointer cleanup is NOT a document boundary:
// even delayed CDP-generated clicks can have IsUserInitiated set by WebView2.
func (t *nativeTab) bindAction(ctx context.Context) {
	owner := ownerFromContext(ctx)
	if owner.taskID == "" {
		owner.taskID = t.pointer.lease
	}
	owner.automated = true
	t.gate.arm(owner)
	t.source.page = owner
	t.source.gesture = nil
}

func (t *nativeTab) popup(address string, userInitiated bool) (Event, bool) {
	e := t.event("popup")
	e.URL, e.UserInitiated = address, userInitiated
	if t.source.previousDocument != "" {
		e.DocumentID = t.source.previousDocument
	}
	if t.takeManualGesture(userInitiated, address, true) {
		e.TaskID = ""
		return e, address != ""
	}
	// Legacy unscoped automation must never fall through to manual opening.
	return e, address != "" && (e.TaskID != "" || (!t.source.page.automated && userInitiated))
}

func (t *nativeTab) requestNavigation(ctx context.Context, address string, dispatch func() error) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	owner := ownerFromContext(ctx)
	t.source.gesture = nil
	if _, action := ctx.Value(actionFenceKey{}).(actionFence); action && !owner.automated {
		owner = t.source.page
	}
	// NavigationStarting supplies the first native ID asynchronously. Two
	// dispatches may precede either callback. Keep their intents separate.
	t.source.pruneRequests()
	if len(t.source.requests) >= 8 {
		return errors.New("browser is still starting previous navigations")
	}
	req := &navigationRequest{address: address, owner: owner, expires: time.Now().Add(10 * time.Second)}
	t.source.requests = append(t.source.requests, req)
	t.gate.arm(owner)
	if err := dispatch(); err != nil {
		t.source.requests = slices.DeleteFunc(t.source.requests, func(r *navigationRequest) bool { return r == req })
		return err
	}
	return nil
}

// Direct Navigate reserves the observation fence before NavigationStarting.
// A denied start has no corresponding current NavigationCompleted callback.
func (t *nativeTab) isLoading() bool {
	if t.loading {
		return true
	}
	t.source.pruneRequests()
	return len(t.source.requests) != 0
}

func (s *eventSource) pruneRequests() {
	now := time.Now()
	s.requests = slices.DeleteFunc(s.requests, func(r *navigationRequest) bool { return !now.Before(r.expires) })
}

func sameNavigationURL(requested, actual string) bool {
	if requested == actual {
		return requested != ""
	}
	// Only for matching dispatches. The guard always sees the actual URI.
	u, err := url.Parse(requested)
	if err != nil || u.Host == "" {
		return false
	}
	u.Host = strings.ToLower(u.Host)
	if u.Scheme == "https" {
		u.Host = strings.TrimSuffix(u.Host, ":443")
	} else if u.Scheme == "http" {
		u.Host = strings.TrimSuffix(u.Host, ":80")
	}
	if u.Path == "" {
		u.Path = "/"
	}
	return u.String() == actual
}

func (t *nativeTab) navigationOwner(id uint64, address string, redirected, userInitiated bool) (eventOwner, bool) {
	if redirected {
		// A superseded redirect must not consult the next task's guard.
		return t.source.navigation, id != 0 && id == t.navigationID
	}
	t.source.pruneRequests()
	for i, req := range t.source.requests {
		if sameNavigationURL(req.address, address) {
			t.source.requests = slices.Delete(t.source.requests, i, i+1)
			return req.owner, true
		}
	}
	// A history command has no destination URI. Never give it precedence
	// over an explicit task navigation, or over a native redirect.
	if len(t.source.requests) == 1 && t.source.requests[0].address == "" {
		req := t.source.requests[0]
		t.source.requests = nil
		return req.owner, true
	}
	if t.takeManualGesture(userInitiated, address, false) {
		return eventOwner{manualLink: true}, true
	}
	return t.source.page, true
}

func (t *nativeTab) commitNavigation(id uint64) {
	if id != 0 && id == t.navigationID {
		t.source.previousDocument = ""
		t.source.page = t.source.navigation
		t.source.page.manualLink = false
		t.source.gesture = nil
	}
}

package agent

import (
	"regexp"
	"slices"
	"strings"

	"github.com/nanbo0ne/O.R.C.A-for-Windows/internal/provider"
	"github.com/nanbo0ne/O.R.C.A-for-Windows/internal/tool/resultstore"
)

// Structured reports can contain several read handles. Match against the
// issuing store, not against user-controlled text that resembles a handle.
func publishedRefs(store *resultstore.Store, body string) []string {
	if !strings.Contains(body, "tr_") {
		return nil
	}
	var refs []string
	for ref := range store.LiveRefs() {
		if strings.Contains(body, ref) {
			refs = append(refs, ref)
		}
	}
	slices.Sort(refs)
	return refs
}

var resultHandle = regexp.MustCompile(`tr_[a-f0-9]{32}`)

// Treat persisted metadata as untrusted. Only rewrite complete, host-shaped
// handles; keep the replacement JSON-safe and no longer than the original.
func markUnavailableRefs(body string, refs []string, live map[string]bool) string {
	var stale map[string]bool
	for _, ref := range refs {
		if len(ref) == 35 && !live[ref] {
			if stale == nil {
				stale = make(map[string]bool)
			}
			stale[ref] = true
		}
	}
	if len(stale) == 0 {
		return body
	}
	return resultHandle.ReplaceAllStringFunc(body, func(ref string) string {
		if stale[ref] {
			return "expired: do not repeat side effects"
		}
		return ref
	})
}

// A replayed session, a resumed child or a long pause can invalidate
// earlier references. Only change the request copy, never the transcript.
func (a *Agent) withCurrentResultRefs(messages []provider.Message) []provider.Message {
	var out []provider.Message
	var live map[string]bool
	for i, m := range messages {
		if len(m.ToolResultRefs) == 0 {
			continue
		}
		if out == nil {
			out = slices.Clone(messages)
			live = a.runtimeTools.store().LiveRefs()
		}
		out[i].ToolResultRefs = nil
		if m.Role == provider.RoleTool {
			out[i].Content = markUnavailableRefs(m.Content, m.ToolResultRefs, live)
		}
	}
	if out != nil {
		return out
	}
	return messages
}

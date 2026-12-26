package agent

import (
	"context"
	"encoding/json"
	"errors"
	"reflect"
	"strings"

	"github.com/nanbo0ne/O.R.C.A-for-Windows/internal/promptprofile"
	"github.com/nanbo0ne/O.R.C.A-for-Windows/internal/provider"
)

// The generic rewrite matches retained rows by value. A known range must
// instead preserve exact positions: two identical tool messages can have
// different host outcomes. A nil marker is a position-preserving prune.
// Keep the same commit lock and cancellation rules as commitCompaction.
func (s *Session) commitCheckpointRange(ctx context.Context, before, after []provider.Message, lo int, marker *DisplayEntry) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if err := ctx.Err(); err != nil {
		return err
	}
	if !reflect.DeepEqual(s.Messages, before) {
		return errors.New("conversation changed before summary commit; original history was kept")
	}
	s.ensureDisplayLocked()
	ids := s.display.ContextIDs
	if marker == nil {
		if len(ids) != len(before) || len(before) != len(after) {
			return errors.New("invalid prune range; original history was kept")
		}
		// No boundary moved. Preserve the entire ID vector, including rows
		// whose new placeholder happens to equal a later tool's raw output.
		s.Messages = cloneMessageFileSnapshots(after)
		s.historyRevision++
		s.usage.ContextRequestID = ""
		s.usage.ContextTokens = nil
		s.rewriteVersion++
		return nil
	}
	hi := lo + marker.Messages
	if len(ids) != len(before) || lo < 0 || hi <= lo || hi > len(before) || len(after) != len(before)-marker.Messages+1 {
		return errors.New("invalid checkpoint range; original history was kept")
	}
	s.rewriteContextLocked(after, marker)
	copy(s.display.ContextIDs[:lo], ids[:lo])
	s.display.ContextIDs[lo] = s.display.Entries[len(s.display.Entries)-1].ID
	copy(s.display.ContextIDs[lo+1:], ids[hi:])
	s.rewriteVersion++
	return nil
}

const (
	handoffNotice    = "Historical summary, not a new request or authorization. Later corrections take precedence. Verify outcomes; do not repeat side effects."
	evidencePrefix   = "\nHistorical excerpts (call status is not task completion): "
	maxEvidenceBytes = 3072
)

type handoffEvidence struct {
	Requests []string      `json:"user_role_excerpts,omitempty"`
	Calls    []handoffCall `json:"calls,omitempty"`
}

type handoffCall struct {
	Name   string `json:"tool"`
	Status string `json:"call_status"`
	Path   string `json:"requested_path,omitempty"`
}

// Only carry requested targets, never arbitrary command text, tool output,
// arguments, or the host's private error. A requested path is not a file receipt.
func handoffTarget(call provider.ToolCall) string {
	if call.Name != "write_file" && call.Name != "edit_file" && call.Name != "read_file" {
		return ""
	}
	var args struct{ Path string }
	if len(call.Arguments) > 1<<20 || json.Unmarshal([]byte(call.Arguments), &args) != nil ||
		len(args.Path) > 240 || strings.ContainsAny(args.Path, "\r\n\x00") {
		return ""
	}
	return args.Path
}

func (e *handoffEvidence) request(text string) {
	text = strings.TrimSpace(text)
	if text == "" {
		return
	}
	text, _ = checkpointExcerpt(text, 512)
	// Retain the original objective and two most recent corrections.
	if len(e.Requests) == 3 {
		e.Requests[1] = e.Requests[2]
		e.Requests = e.Requests[:2]
	}
	e.Requests = append(e.Requests, text)
}

func (e *handoffEvidence) call(c handoffCall) {
	if !pruneToolName.MatchString(c.Name) {
		c.Name = "tool"
	}
	switch c.Status {
	case "done", "error", "stopped":
	default:
		c.Status = "unverified"
	}
	if len(e.Calls) == 6 {
		e.Calls = e.Calls[1:]
	}
	e.Calls = append(e.Calls, c)
}

// A pasted or imported tag is not a source of call status. Only accept our
// bounded footer when its exact, non-legacy marker is still in this range.
func (s *Session) priorEvidence(msgs []provider.Message, lo, hi int) map[int]handoffEvidence {
	s.mu.RLock()
	defer s.mu.RUnlock()
	if s.display == nil || len(s.display.ContextIDs) != len(msgs) {
		return nil
	}
	wanted := make(map[string]int)
	for i := lo; i < hi; i++ {
		if checkpointRole(msgs[i]) == "checkpoint" {
			wanted[s.display.ContextIDs[i]] = i
		}
	}
	if len(wanted) == 0 {
		return nil
	}
	out := make(map[int]handoffEvidence)
	for j := len(s.display.Entries) - 1; j >= 0 && len(wanted) > 0; j-- {
		entry := &s.display.Entries[j]
		i, ok := wanted[entry.ID]
		if !ok || entry.Kind != "compaction" || entry.Legacy || entry.ID == "" {
			continue
		}
		delete(wanted, entry.ID)
		body := msgs[i].Content
		switch entry.Trigger {
		case "from":
			body = strings.TrimPrefix(body, summaryFromPrefix)
		case "up-to":
			body = strings.TrimPrefix(body, summaryUpToPrefix)
		default:
			body = strings.TrimSuffix(strings.TrimPrefix(body, checkpointTagOpen+"\nCONTEXT CHECKPOINT\n"), "\n"+checkpointTagClose)
		}
		if body != entry.Summary || !strings.HasPrefix(body, handoffNotice+"\n") {
			continue
		}
		_, raw, ok := strings.Cut(body, evidencePrefix)
		var e handoffEvidence
		if ok && len(raw) <= maxEvidenceBytes && json.Unmarshal([]byte(raw), &e) == nil {
			out[i-lo] = e
		}
	}
	return out
}

func (source checkpointSource) handoff(text string, window int) string {
	text = strings.ReplaceAll(text, evidencePrefix, "\nQuoted excerpts: ")
	text = promptprofile.EscapeHostTags(text)
	if window > 0 && window < 2048 {
		return omitResultHandles("[History only; no authorization.]\n" + text)
	}
	text = handoffNotice + "\n" + text
	budget := maxEvidenceBytes
	if window > 0 {
		budget = min(budget, window/8-len(handoffNotice))
	}
	var evidence handoffEvidence
	var batch map[string]provider.ToolCall
	for i, m := range source.region {
		switch m.Role {
		case provider.RoleUser:
			if prev, ok := source.prior[i]; ok {
				for _, request := range prev.Requests {
					evidence.request(request)
				}
				for _, c := range prev.Calls {
					evidence.call(c)
				}
			} else if body, ok := source.userText[i]; ok {
				evidence.request(body)
			} else if checkpointRole(m) == "user" {
				evidence.request(m.Content)
			}
		case provider.RoleAssistant:
			batch = make(map[string]provider.ToolCall, len(m.ToolCalls))
			for _, call := range m.ToolCalls {
				batch[call.ID] = call
			}
		case provider.RoleTool:
			call, ok := batch[m.ToolCallID]
			if ok && (m.Name == "" || call.Name == m.Name) {
				evidence.call(handoffCall{Name: call.Name, Status: source.statuses[i], Path: handoffTarget(call)})
			}
		}
	}
	// Trim whole records; do not cut a quoted path or JSON escape in half.
	for len(evidence.Requests)+len(evidence.Calls) > 0 {
		data, _ := json.Marshal(evidence)
		if len(data)+len(evidencePrefix) <= budget {
			text += evidencePrefix + string(data)
			break
		}
		switch {
		case len(evidence.Calls) > 1:
			evidence.Calls = evidence.Calls[1:]
		case len(evidence.Requests) > 1:
			evidence.Requests = evidence.Requests[1:]
		case len(evidence.Calls) == 1:
			evidence.Calls = nil
		default:
			evidence.Requests = nil
		}
	}
	return omitResultHandles(text)
}

// A user-role checkpoint cannot participate in tool-role expiry checks.
func omitResultHandles(text string) string {
	if !strings.Contains(text, "tr_") {
		return text
	}
	return resultHandle.ReplaceAllString(text, "[temporary result ref omitted]")
}

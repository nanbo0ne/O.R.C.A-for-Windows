package agent

import (
	"context"
	"fmt"
	"regexp"
	"slices"
	"strings"

	"github.com/nanbo0ne/O.R.C.A-for-Windows/internal/provider"
)

// Pruning never drops a message or assumes a tool can safely run again.
const (
	prunedMarker    = "[elided tool result — "
	minPruneBytes   = 1024
	maxPrunedRefs   = 16 // keep even the longest placeholder below minPruneBytes
	legacyPruneTail = " bytes dropped to save context; re-run the tool if the data is needed again]"
)

var pruneToolName = regexp.MustCompile(`^[A-Za-z0-9_-]{1,64}$`)

// PruneStats reports one prune pass.
type PruneStats struct {
	Results    int
	SavedChars int
	Archive    string
}

// A summary is not a tool result. Keep the latest live readback in its real
// batch (including any page cursor), only if the extended tail fits the same
// budget. The runtime will check availability and permissions again on replay.
func (a *Agent) readbackTailStart(msgs []provider.Message, head, start int) int {
	budget := defaultTailTokens
	if window := a.ContextWindow(); window > 0 {
		budget = min(budget, int(float64(window)*defaultCompactTarget))
	}
	var live map[string]bool
	for i := len(msgs) - 1; i > head; i-- {
		budget -= estimateMessagesTokens(msgs[i : i+1])
		if budget < 0 {
			break
		}
		if msgs[i].Role != provider.RoleTool || len(msgs[i].ToolResultRefs) == 0 {
			continue
		}
		if live == nil {
			live = a.runtimeTools.store().LiveRefs()
			if len(live) == 0 {
				break
			}
		}
		for _, ref := range msgs[i].ToolResultRefs {
			if !live[ref] || !strings.Contains(msgs[i].Content, ref) {
				continue
			}
			if i >= start {
				return start
			}
			for i > head && msgs[i].Role == provider.RoleTool {
				i--
				budget -= estimateMessagesTokens(msgs[i : i+1])
			}
			if i > head && budget >= 0 && msgs[i].Role == provider.RoleAssistant && checkSummaryBatches(msgs[i:start]) == nil {
				return i
			}
			return start
		}
	}
	return start
}

// PruneStaleToolResults elides tool-result content older than the protected
// recent tail, archiving the originals first. Idempotent; a no-op when
// compaction is disabled (no context window).
func (a *Agent) PruneStaleToolResults() (PruneStats, error) {
	return a.pruneStaleToolResults(context.Background())
}

func (a *Agent) pruneStaleToolResults(ctx context.Context) (PruneStats, error) {
	var st PruneStats
	if err := ctx.Err(); err != nil {
		return st, err
	}
	if a.ContextWindow() <= 0 {
		return st, nil
	}
	s := a.Session()
	s.mu.RLock()
	msgs := slices.Clone(s.Messages)
	s.mu.RUnlock()
	head, start, ok := a.planCompaction(msgs, 1)
	if !ok {
		return st, nil
	}
	var idx []int
	for i := head; i < start; i++ {
		m := msgs[i]
		// An arbitrary tool can print the marker. Only size exempts new
		// placeholders; also retire the old advice to repeat the action.
		if m.Role == provider.RoleTool && (len(m.Content) >= minPruneBytes ||
			strings.HasPrefix(m.Content, prunedMarker) && strings.HasSuffix(m.Content, legacyPruneTail)) {
			idx = append(idx, i)
		}
	}
	if len(idx) == 0 {
		return st, nil
	}
	if a.archiveDir != "" {
		originals := make([]provider.Message, 0, len(idx))
		for _, i := range idx {
			originals = append(originals, msgs[i])
		}
		path, err := archiveMessages(a.archiveDir, originals)
		if err != nil {
			return st, fmt.Errorf("archive: %w", err)
		}
		st.Archive = path
	}
	statuses := s.pruneCallStatuses(idx, msgs)
	next := slices.Clone(msgs)
	for _, i := range idx {
		next[i].Content = prunedToolSummary(msgs[i], statuses[i])
		st.SavedChars += len(msgs[i].Content) - len(next[i].Content)
		st.Results++
	}
	if err := s.commitCheckpointRange(ctx, msgs, next, 0, nil); err != nil {
		return PruneStats{}, err
	}
	return st, nil
}

// Call IDs can repeat across turns. Only the matching display row records
// the host's outcome; never infer it from command output or copy ToolError.
func (s *Session) pruneCallStatuses(idx []int, msgs []provider.Message) map[int]string {
	s.mu.RLock()
	defer s.mu.RUnlock()
	d := s.display
	if d == nil || len(d.ContextIDs) != len(msgs) {
		return nil
	}
	wanted := make(map[string]int, len(idx))
	for _, i := range idx {
		wanted[d.ContextIDs[i]] = i
	}
	statuses := make(map[int]string, len(idx))
	for j := range d.Entries {
		e := &d.Entries[j]
		i, ok := wanted[e.ID]
		if !ok || e.ID == "" || e.Kind != "message" || e.Legacy || e.Message.Role != provider.RoleTool ||
			e.Message.ToolCallID != msgs[i].ToolCallID || e.Message.Name != msgs[i].Name {
			continue
		}
		switch e.ToolStatus {
		case "done", "error", "stopped":
			statuses[i] = e.ToolStatus
		}
	}
	return statuses
}

func prunedToolSummary(m provider.Message, status string) string {
	if len(m.Content) < minPruneBytes {
		return prunedMarker + "ref unverified. Do not repeat actions to recover output.]"
	}
	name := m.Name
	if !pruneToolName.MatchString(name) {
		name = "tool"
	}
	if status == "" {
		status = "unverified"
	}
	var b strings.Builder
	fmt.Fprintf(&b, "%s%s, %d bytes elided; call_status=%s. ", prunedMarker, name, len(m.Content), status)
	// Only host-recorded handles are candidates, even if a legacy body's
	// text happens to contain a live handle. Replay rechecks availability.
	var refs []string
	for _, ref := range m.ToolResultRefs {
		if len(ref) != 35 || !resultHandle.MatchString(ref) || slices.Contains(refs, ref) {
			continue
		}
		if len(refs) == maxPrunedRefs {
			b.WriteString("Additional refs omitted. ")
			break
		}
		refs = append(refs, ref)
	}
	if len(refs) == 0 {
		b.WriteString("No recorded ref; availability unverified. ")
	} else {
		if name == "read_tool_result" {
			// Its ref identifies the source, not this page. The paired call
			// still has the cursor; do not copy search terms from untrusted text.
			b.WriteString("Refs unverified. If live and authorized, reuse the original read_tool_result call's ref, offset, limit and search. Continue via next_offset or next_search_offset. Recorded refs: ")
		} else {
			b.WriteString("Refs unverified; only if still live and authorized, use read_tool_result (offset=0, may be partial) with ref: ")
		}
		b.WriteString(strings.Join(refs, ", "))
		b.WriteString(". ")
	}
	switch name {
	case "exec_command", "write_stdin", "job_output", "job_list", "job_kill":
		b.WriteString("Process outcome unknown; check job_list and job_output if available. ")
	case "bash", "wait", "bash_output", "host_command", "workflow", "task":
		b.WriteString("Call status does not prove completion; verify existing results. ")
	}
	b.WriteString("Do not repeat actions with side effects to recover output.]")
	return b.String()
}

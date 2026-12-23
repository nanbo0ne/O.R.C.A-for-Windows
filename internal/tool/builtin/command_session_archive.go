package builtin

import (
	"context"
	"fmt"
	"strings"
	"unicode/utf8"
)

type commandArchiveKey struct{}
type retainCommandOutput func(string) (string, bool)

// The caller supplies a sink scoped to this tool permit. It is never attached
// to the process: a later poll may belong to a different permission epoch.
func WithCommandArchive(ctx context.Context, retain func(string) (string, bool)) context.Context {
	return context.WithValue(ctx, commandArchiveKey{}, retainCommandOutput(retain))
}

type archivedCommandOutput struct {
	Ref   string `json:"ref"`
	Bytes int    `json:"bytes"`
	From  int64  `json:"from_offset"`
}

func (b *commandBuffer) unreadText() string {
	var out strings.Builder
	out.Grow(b.Len())
	for pos := b.cursor; pos < b.end; {
		block := b.block(pos)
		n := min(int(b.end-pos), len(block))
		out.Write(block[:n])
		pos += int64(n)
	}
	return out.String()
}

func archivedOutputPreview(raw string) string {
	const side = 1024
	if len(raw) <= 2*side {
		return raw
	}
	head, tail := side, len(raw)-side
	for !utf8.RuneStart(raw[head]) {
		head--
	}
	for !utf8.RuneStart(raw[tail]) {
		tail++
	}
	return raw[:head] + fmt.Sprintf("\n[preview: %d UTF-8 bytes omitted]\n", tail-head) + raw[tail:]
}

func (s *commandSession) collectPage(ctx context.Context, at *int64) (commandResult, error) {
	retain, _ := ctx.Value(commandArchiveKey{}).(retainCommandOutput)
	s.mu.Lock()
	defer s.mu.Unlock()
	if err := ctx.Err(); err != nil {
		return commandResult{}, err
	}
	b := &s.output
	// Explicit offsets keep the exact page/replay contract. A streaming
	// reader gets small chunks promptly; archive at exit or high water.
	archive := at == nil && retain != nil && b.Len() > commandPageSize &&
		(s.result.Status != "running" || b.Len() >= commandHighWater)
	var raw string
	if archive {
		raw = b.unreadText()
	}
	r, err := s.readPageLocked(true, at)
	if err != nil {
		return commandResult{}, err
	}
	if archive {
		if ref, ok := retain(raw); ok && ref != "" {
			r.Archive = &archivedCommandOutput{Ref: ref, Bytes: len(raw), From: r.Offset}
			r.Output = archivedOutputPreview(raw)
			b.cursor = b.end
			r.NextOffset = b.end
			r.UnreadBytes, r.HasMore = 0, false
			r.NextAction = "Output preview. Use read_tool_result with archive.ref and offset 0 or search for details; never relaunch to read output."
			if !r.Terminal {
				r.NextAction += " Process still running: call job_output with wait:true."
			}
		} else {
			r.NextAction = "Output not archived; drain job_output without offset on this session_id. Do not restart."
		}
	}
	if r.TotalDropped > 0 || r.OutputError != "" {
		r.NextAction = "Incomplete output; do not infer success from the preview or exit code alone. " + r.NextAction
	}
	return r, nil
}

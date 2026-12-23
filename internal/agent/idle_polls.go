package agent

import (
	"context"
	"encoding/json"
	"time"

	"github.com/nanbo0ne/O.R.C.A-for-Windows/internal/provider"
)

// Per-run pacing for consecutive empty foreground polls. Allow output to
// accumulate before the next dispatch, without rewriting approved arguments,
// issuing extra reads, consuming stdin or manufacturing a terminal result.
type idlePolls struct {
	id     string
	cursor int64
	streak int
	until  time.Time
}

func shortPollID(calls []provider.ToolCall) string {
	if len(calls) != 1 || calls[0].Name != "job_output" || len(calls[0].Arguments) > 4096 {
		return ""
	}
	var req struct {
		ID     string `json:"session_id"`
		Wait   bool   `json:"wait"`
		Yield  *int   `json:"yield_time_ms"`
		Offset *int64 `json:"offset"`
	}
	if json.Unmarshal([]byte(calls[0].Arguments), &req) != nil || req.Offset != nil || req.Wait ||
		(req.Yield != nil && (*req.Yield <= 0 || *req.Yield > 100)) {
		return ""
	}
	return req.ID
}

func (p idlePolls) before(ctx context.Context, calls []provider.ToolCall) string {
	id := shortPollID(calls)
	if d := time.Until(p.until); d > 0 && id != "" && id == p.id {
		timer := time.NewTimer(d)
		defer timer.Stop()
		select {
		case <-timer.C:
		case <-ctx.Done():
		}
	}
	return id
}

func (p *idlePolls) after(id string, outcomes []toolOutcome) {
	prev := *p
	*p = idlePolls{}
	if id == "" || len(outcomes) != 1 {
		return
	}
	out := outcomes[0]
	if out.blocked || out.errMsg != "" || out.truncated || len(out.refs) > 0 || len(out.output) > maxToolOutputBytes {
		return
	}
	var r struct {
		ID       string `json:"session_id"`
		Status   string `json:"status"`
		Terminal bool   `json:"terminal"`
		Exit     *int   `json:"exit_code"`
		More     bool   `json:"has_more"`
		Offset   int64  `json:"offset"`
		Next     int64  `json:"next_offset"`
		Output   string `json:"output"`
		Pending  int    `json:"stdin_pending_bytes"`
		InputErr string `json:"stdin_error"`
		ReadErr  string `json:"output_error"`
		Dropped  int64  `json:"dropped_bytes"`
		Lost     int64  `json:"total_dropped_bytes"`
		Unread   int64  `json:"unread_bytes"`
		Partial  bool   `json:"partial"`
	}
	if json.Unmarshal([]byte(out.output), &r) != nil || r.ID != id || r.Status != "running" ||
		r.Terminal || r.Exit != nil || r.More || r.Next != r.Offset || r.Output != "" ||
		r.Pending != 0 || r.InputErr != "" || r.ReadErr != "" || r.Dropped != 0 || r.Lost != 0 || r.Unread != 0 || r.Partial {
		return
	}
	p.id, p.cursor, p.streak = id, r.Next, 1
	if prev.id == id && prev.cursor == r.Next {
		p.streak = min(prev.streak+1, 5)
		// Only pay the time not already spent on the next model response.
		p.until = time.Now().Add((250 * time.Millisecond) << (p.streak - 2))
	}
}

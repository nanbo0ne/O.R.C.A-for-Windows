package agent

import (
	"context"
	"encoding/json"
	"fmt"
	"time"
)

type clockTool struct{}

func (clockTool) Name() string   { return "clock" }
func (clockTool) ReadOnly() bool { return true }
func (clockTool) Description() string {
	return "Read the host local and UTC clock. Optionally wait up to 30 seconds (cancellable). For processes poll job_output instead."
}
func (clockTool) Schema() json.RawMessage {
	return json.RawMessage(`{"type":"object","additionalProperties":false,"properties":{"wait_ms":{"type":"integer","minimum":0,"maximum":30000}}}`)
}
func (clockTool) Execute(ctx context.Context, raw json.RawMessage) (string, error) {
	var p struct {
		Wait int `json:"wait_ms"`
	}
	if err := json.Unmarshal(raw, &p); err != nil {
		return "", err
	}
	if p.Wait < 0 || p.Wait > 30000 {
		return "", fmt.Errorf("wait_ms must be 0..30000")
	}
	start := time.Now()
	if p.Wait > 0 {
		timer := time.NewTimer(time.Duration(p.Wait) * time.Millisecond)
		defer timer.Stop()
		select {
		case <-ctx.Done():
			return "", ctx.Err()
		case <-timer.C:
		}
	}
	if err := ctx.Err(); err != nil {
		return "", err
	}
	now := time.Now()
	b, err := json.Marshal(map[string]any{"local": now.Format(time.RFC3339Nano), "utc": now.UTC().Format(time.RFC3339Nano), "elapsed_ms": now.Sub(start).Milliseconds()})
	return string(b), err
}

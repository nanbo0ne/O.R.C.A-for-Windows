package builtin

import (
	"context"
	"encoding/json"
	"strings"
	"testing"
	"testing/synctest"
	"time"
	"unicode/utf8"
)

func TestCommandArchiveReassembly(t *testing.T) {
	h := newCommandHarness(t)
	s := waitingCommand(t, h, commandOwner{})
	raw := strings.Repeat("中文行\n", 150000) + "LAST"
	s.Write([]byte(raw))
	finishWaitingCommand(s, "completed")
	params := map[string]any{"session_id": s.id}
	archived := ""
	ctx := WithCommandArchive(t.Context(), func(s string) (string, bool) { archived = s; return "fixture", true })
	r, err := h.call(ctx, "job_output", params)
	if err != nil || r.Archive == nil || r.Archive.Ref != "fixture" || r.Archive.From != 0 || r.Archive.Bytes != len(raw) ||
		archived != raw || r.HasMore || r.UnreadBytes != 0 || r.NextOffset != int64(len(raw)) || !r.Terminal ||
		!utf8.ValidString(r.Output) || len(r.Output) > 2200 || !strings.HasPrefix(r.Output, "中文行") || !strings.HasSuffix(r.Output, "LAST") {
		t.Fatalf("invalid archive: %v, bytes=%d, meta=%+v", err, len(archived), r.Archive)
	}
	again, err := h.call(ctx, "job_output", params)
	if err != nil || again.Output != "" || again.Archive != nil || again.HasMore {
		t.Fatal("already archived output was delivered twice")
	}
	params["offset"] = 0
	replay, err := h.call(ctx, "job_output", params)
	if err != nil || replay.Archive != nil || !strings.HasPrefix(raw, replay.Output) || len(replay.Output) < commandPageSize-3 || replay.HasMore {
		t.Fatal("explicit replay changed the consumed byte range")
	}
}

func TestCommandArchiveFallbackAndOffset(t *testing.T) {
	h := newCommandHarness(t)
	s := waitingCommand(t, h, commandOwner{})
	raw := strings.Repeat("ab", commandPageSize*2)
	s.Write([]byte(raw))
	finishWaitingCommand(s, "completed")
	ctx := WithCommandArchive(t.Context(), func(raw string) (string, bool) { return "", false })
	r, err := h.call(ctx, "job_output", map[string]any{"session_id": s.id})
	if err != nil || !r.HasMore || r.Archive != nil || r.Output != raw[:commandPageSize] || !strings.Contains(r.NextAction, "not archived") {
		t.Fatal("failed retention skipped data")
	}
	copied := ""
	ctx = WithCommandArchive(t.Context(), func(data string) (string, bool) { copied = data; return "fixture", true })
	r, err = h.call(ctx, "job_output", map[string]any{"session_id": s.id, "offset": commandPageSize})
	if err != nil || copied != "" || r.Archive != nil || r.Offset != commandPageSize || !r.HasMore {
		t.Fatal("explicit offset was not respected")
	}
	r, err = h.call(ctx, "job_output", map[string]any{"session_id": s.id})
	if err != nil || r.Archive == nil || r.Archive.From != 2*commandPageSize || copied != raw[2*commandPageSize:] {
		t.Fatal("wrong archive range")
	}
}

func TestCommandArchiveHighWaterAndLoss(t *testing.T) {
	h := newCommandHarness(t)
	s := waitingCommand(t, h, commandOwner{})
	s.Write([]byte(strings.Repeat("x", commandOutputLimit+8192)))
	ctx := WithCommandArchive(t.Context(), func(raw string) (string, bool) { return "fixture", true })
	p := map[string]any{"session_id": s.id, "wait": true}
	r, err := h.call(ctx, "job_output", p)
	if err != nil || r.Terminal || r.Archive == nil || r.Archive.Bytes != commandOutputLimit || r.TotalDropped != 8192 || !strings.Contains(r.NextAction, "Incomplete") ||
		!strings.Contains(r.NextAction, "still running") {
		t.Fatal("pressure omitted lost bytes or reported completion")
	}
	s.Write([]byte("DONE"))
	finishWaitingCommand(s, "completed")
	r, err = h.call(ctx, "job_output", p)
	if err != nil || r.TotalDropped != 8192 || r.Output != "DONE" || !r.Terminal || r.Archive != nil || !strings.Contains(r.NextAction, "Incomplete") {
		t.Fatal("later success masked earlier loss")
	}
}

func TestCommandOutputOnlyHintRequiresCompleteText(t *testing.T) {
	h := newCommandHarness(t)
	s := waitingCommand(t, h, commandOwner{})
	s.Write([]byte("synthetic"))
	finishWaitingCommand(s, "completed")
	p := map[string]any{"session_id": s.id}
	r, err := h.call(t.Context(), "job_output", p)
	if err != nil || r.Output != "synthetic" || !strings.Contains(r.NextAction, "output field") {
		t.Fatalf("command text and metadata not distinguished: %v %v", r, err)
	}
	p["offset"] = 0
	if replay, err := h.call(t.Context(), "job_output", p); err != nil || strings.Contains(replay.NextAction, "output field") {
		t.Fatal("replay was mistaken for new complete output")
	}
}

func TestCommandSilentLongWait(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		h := newCommandHarness(t)
		s := waitingCommand(t, h, commandOwner{})
		go func() {
			time.Sleep(20 * time.Second)
			s.Write([]byte("finished"))
			finishWaitingCommand(s, "completed")
		}()
		start := time.Now()
		r, err := h.call(context.Background(), "job_output", map[string]any{"session_id": s.id, "wait": true})
		if err != nil || time.Since(start) != 20*time.Second || !r.Terminal || r.Output != "finished" || r.Sequence != 1 {
			t.Fatalf("silent wait: %v %+v", err, r)
		}
	})
}

func TestCommandPurposeIsOptionalAndBounded(t *testing.T) {
	h := newCommandHarness(t)
	exec := h.tools["exec_command"].(commandSessionTool)
	for _, tc := range []struct {
		description string
		valid       bool
	}{
		{"列出新建文件", true}, {"", true}, {strings.Repeat("字", 80), true}, {strings.Repeat("a", 81), false}, {"a\nb", false}, {"a\u202eb", false},
	} {
		data, _ := json.Marshal(map[string]string{"description": tc.description, "command": "echo sample"})
		p, err := exec.parse(data)
		if (err == nil) != tc.valid || p.Command != "echo sample" {
			t.Errorf("purpose %q: %v", tc.description, err)
		}
	}
}

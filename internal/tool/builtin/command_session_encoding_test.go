package builtin

import (
	"bytes"
	"encoding/json"
	"io"
	"runtime"
	"strings"
	"testing"
	"testing/iotest"
	"testing/synctest"
	"time"
)

const commandGBKStatus = "\u672a\u5b8c\u6210"

func checkCommandStatusReplay(t *testing.T, h *commandHarness, first commandResult, want string) {
	t.Helper()
	first = h.until(t, first, "")
	offset := len(want) - len(commandGBKStatus)
	again := h.must(t, "job_output", map[string]any{"session_id": first.SessionID, "offset": offset, "yield_time_ms": 0})
	end := int64(len(want))
	if first.Output != want || first.EndOffset != end || first.NextOffset != end || first.TotalDropped != 0 ||
		again.Output != commandGBKStatus || again.Offset != int64(offset) || again.NextOffset != end ||
		again.UnreadOffset == nil || *again.UnreadOffset != end || again.HasMore || again.TotalDropped != 0 {
		t.Fatalf("want %d bytes ending in %q, initial bytes=%d replay=%+v", end, commandGBKStatus, len(first.Output), again)
	}
}

func TestCommandSessionGBKPrefix(t *testing.T) {
	// CP936 bytes for the status. CE B4 alone is also valid UTF-8 (delta).
	raw := []byte{0xce, 0xb4, 0xcd, 0xea, 0xb3, 0xc9}
	// Split immediately after CE B4 at the 32 KiB pipe buffer boundary.
	pad := strings.Repeat("x", (32<<10)-2)
	for _, tc := range []struct {
		name string
		r    io.Reader
		want string
	}{
		{"single", bytes.NewReader(raw), commandGBKStatus},
		{"split", io.MultiReader(bytes.NewReader(raw[:2]), bytes.NewReader(raw[2:])), commandGBKStatus},
		{"bytewise", iotest.OneByteReader(bytes.NewReader(raw)), commandGBKStatus},
		{"ascii-prefix", io.MultiReader(strings.NewReader("status: "), bytes.NewReader(raw)), "status: " + commandGBKStatus},
		{"page-boundary", strings.NewReader(pad + string(raw)), pad + commandGBKStatus},
	} {
		t.Run(tc.name, func(t *testing.T) {
			h := newCommandHarness(t)
			s, err := admitPageFixture(h.m, commandOwner{})
			if err != nil {
				t.Fatal(err)
			}
			if err := s.readOutput(tc.r); err != nil {
				t.Fatal(err)
			}
			s.result.Status = "completed"
			first := h.must(t, "job_output", map[string]any{"session_id": s.id, "yield_time_ms": 0})
			checkCommandStatusReplay(t, h, first, tc.want)
		})
	}
}

func TestCommandSessionGBKPowerShell(t *testing.T) {
	if runtime.GOOS != "windows" {
		t.Skip("Windows PowerShell")
	}
	h := newCommandHarness(t)
	const script = "$b=[Text.Encoding]::GetEncoding(936).GetBytes('" + commandGBKStatus + "'); [Console]::OpenStandardOutput().Write($b,0,$b.Length)"
	first := h.must(t, "exec_command", map[string]any{"shell": "powershell", "command": script, "yield_time_ms": 5000})
	first = h.until(t, first, "")
	if first.Status != "completed" || first.ExitCode == nil || *first.ExitCode != 0 {
		t.Fatalf("PowerShell did not finish: %+v", first)
	}
	checkCommandStatusReplay(t, h, first, commandGBKStatus)
}

func TestCommandSessionEncodingPrompt(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		// A real UTF-8 delta has the same bytes as the ambiguous CP936 prefix.
		// A child waiting for input must not need EOF before its prompt is visible.
		reader, writer := io.Pipe()
		defer reader.Close()
		defer writer.Close()
		s := &commandSession{done: make(chan struct{}), result: commandResult{Status: "running"}}
		finished := make(chan error, 1)
		go func() { finished <- s.readOutput(reader) }()
		const prompt = "\u03b4\u8bf7\u8f93\u5165:"
		const tail = "\u56de\u590d"
		// The first byte of the next rune must survive the timed prompt flush.
		if _, err := io.WriteString(writer, prompt+tail[:1]); err != nil {
			t.Fatal(err)
		}
		synctest.Wait()
		if end := s.snapshot(false).EndOffset; end != 0 {
			t.Fatalf("published %d ambiguous bytes before the probe finished", end)
		}
		start := time.Now()
		text, err := s.collect(t.Context(), 2*time.Second, false, nil)
		if elapsed := time.Since(start); elapsed != commandProbeWait {
			t.Fatalf("prompt waited %v, want %v", elapsed, commandProbeWait)
		}
		var r commandResult
		if err != nil || json.Unmarshal([]byte(text), &r) != nil || r.Output != prompt {
			t.Fatalf("live prompt: %s, err=%v", text, err)
		}
		if _, err := io.WriteString(writer, tail[1:]); err != nil {
			t.Fatal(err)
		}
		writer.Close()
		if err := <-finished; err != nil {
			t.Fatal(err)
		}
		if r := s.snapshot(true); r.Output != tail || r.Offset != int64(len(prompt)) {
			t.Fatalf("lost or duplicated bytes after prompt: %+v", r)
		}
	})
}

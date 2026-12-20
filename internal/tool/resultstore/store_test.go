package resultstore

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"regexp"
	"strings"
	"sync"
	"testing"
	"testing/synctest"
	"time"
	"unicode/utf8"

	"github.com/nanbo0ne/O.R.C.A-for-Windows/internal/tool"
)

var hintPattern = regexp.MustCompile(`read_tool_result (\{"ref":"tr_[0-9a-f]{32}","offset":[0-9]+\})`)

func capture(t *testing.T, s *Store, raw string) request {
	t.Helper()
	body, notice := s.Truncate(raw)
	hint := hintPattern.FindStringSubmatch(body)
	var req request
	if len(hint) != 2 || json.Unmarshal([]byte(hint[1]), &req) != nil || notice == "" {
		t.Fatal("truncated result missing notice or usable reference")
	}
	return req
}

func fetch(t *testing.T, tool tool.Tool, args map[string]any) page {
	t.Helper()
	b, err := json.Marshal(args)
	if err != nil {
		t.Fatal(err)
	}
	out, err := tool.Execute(t.Context(), b)
	if err != nil {
		t.Fatal(err)
	}
	var p page
	if len(out) >= inlineBytes || !utf8.ValidString(out) || json.Unmarshal([]byte(out), &p) != nil {
		t.Fatalf("invalid or oversized page (%d bytes)", len(out))
	}
	if p.Ref != args["ref"] || p.NextOffset != p.Offset+len(p.Text) || p.EOF != (p.NextOffset == p.TotalBytes) {
		t.Fatal("inconsistent reference or offsets")
	}
	return p
}

func unavailable(t *testing.T, s *Store, ref string) {
	t.Helper()
	args, _ := json.Marshal(map[string]string{"ref": ref})
	out, err := s.Tool().Execute(t.Context(), args)
	if out != "" || !errors.Is(err, errUnavailable) {
		t.Fatalf("unexpected lookup: %d bytes, %v", len(out), err)
	}
}

func TestSummaryAndReplay(t *testing.T) {
	s := New()
	defer s.Close()
	for _, raw := range []string{"", "ok", strings.Repeat("x", inlineBytes)} {
		if out, notice := s.Truncate(raw); out != raw || notice != "" {
			t.Fatal("small output changed")
		}
	}
	if len(s.entries) != 0 || s.timer != nil {
		t.Fatal("small output allocated retention state")
	}
	raw := "error: bad input\n" + strings.Repeat("\u4e2d\U0001F600", 5000) + "MIDDLE" +
		strings.Repeat("\u0000", 6000) + "diagnostic"
	body, notice := s.Truncate(raw)
	if !strings.HasPrefix(body, "error: bad input") || !strings.HasSuffix(body, "diagnostic") ||
		!utf8.ValidString(body) || strings.Contains(body, "MIDDLE") || len(body) > 5<<10 ||
		!strings.Contains(notice, fmt.Sprintf("of %d bytes", len(raw))) || strings.Contains(notice, "tr_") {
		t.Fatal("bad preview or notice")
	}
	first := hintPattern.FindStringSubmatch(body)
	if len(first) != 2 {
		t.Fatal("missing replay hint")
	}
	var hint request
	if err := json.Unmarshal([]byte(first[1]), &hint); err != nil {
		t.Fatal(err)
	}
	// The suggested offset skips exactly the previewed prefix.
	if !strings.HasPrefix(body, raw[:hint.Offset]+"\n\n[") || hint.Offset == 0 {
		t.Fatal("invalid hint offset")
	}
	if req := capture(t, s, raw); req.Ref == hint.Ref {
		t.Fatal("identical results shared a reference")
	}
	var replay strings.Builder
	for replay.Len() < len(raw) {
		p := fetch(t, s.Tool(), map[string]any{"ref": hint.Ref, "offset": replay.Len()})
		if p.Offset != replay.Len() || len(p.Text) == 0 || len(p.Text) > maxPageBytes ||
			p.TotalBytes != len(raw) || p.SourceBytes != len(raw) || p.Partial || p.Normalized {
			t.Fatal("replay stalled or incorrect page metadata")
		}
		replay.WriteString(p.Text)
	}
	if replay.String() != raw {
		t.Fatal("byte-for-byte replay failed")
	}
	if ErrorSummary(raw) != "error: bad input" {
		t.Fatal("error status must preserve only the first line")
	}
	for _, raw := range []string{strings.Repeat("\u4e2d", 50000), strings.Repeat("z\xff", 50000)} {
		if line := ErrorSummary(raw); len(line) > 1024 || !utf8.ValidString(line) || !strings.HasSuffix(line, "...") {
			t.Fatal("single-line error status not bounded")
		}
	}
}

func TestAgentIsolationAndRevocation(t *testing.T) {
	a, b := New(), New()
	defer b.Close()
	defer a.Close()
	raw := strings.Repeat("A", inlineBytes+1)
	ref := capture(t, a, raw).Ref
	other := capture(t, b, raw).Ref
	unavailable(t, b, ref)
	unavailable(t, a, other)
	for _, bad := range []string{"", "../" + ref, "C:\\private.txt", "\\\\host\\share", "file:///etc/passwd", ref + "\x00", "tr_" + strings.Repeat("0", 32)} {
		unavailable(t, a, bad)
	}
	reg := tool.NewRegistry()
	reg.Add(a.Tool())
	r, ok := reg.Get(ToolName)
	if !ok || !r.ReadOnly() || !json.Valid(r.Schema()) || len(reg.Schemas()) != 1 {
		t.Fatal("registry contract")
	}
	if _, ok := tool.LookupBuiltin(ToolName); ok {
		t.Fatal("reader must not be a global builtin")
	}
	fetch(t, r, map[string]any{"ref": ref})
	a.Close()
	unavailable(t, a, ref)
	if out, note := a.Truncate(raw); note == "" || hintPattern.MatchString(out) || len(out) >= inlineBytes {
		t.Fatal("closed store issued a new reference or leaked full output")
	}
	if len(a.entries) != 0 || a.timer != nil || a.bytes != 0 {
		t.Fatal("close retained state")
	}
	fetch(t, b.Tool(), map[string]any{"ref": other})
}

func TestIdleExpiryAndFIFO(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		s := New()
		defer s.Close()
		raw := strings.Repeat("x", inlineBytes+1)
		first := capture(t, s, raw).Ref
		time.Sleep(lifetime / 2)
		second := capture(t, s, raw).Ref
		fetch(t, s.Tool(), map[string]any{"ref": first})
		time.Sleep(lifetime / 2)
		synctest.Wait()
		if len(s.entries) != 1 || s.bytes != len(raw) {
			t.Fatal("idle expiry missed the first entry")
		}
		unavailable(t, s, first)
		fetch(t, s.Tool(), map[string]any{"ref": second})
		time.Sleep(lifetime / 2)
		synctest.Wait()
		if len(s.entries) != 0 || s.bytes != 0 || s.timer != nil {
			t.Fatal("last expiration retained memory or timer")
		}
		ref := capture(t, s, raw).Ref
		for range maxResults {
			capture(t, s, raw)
		}
		unavailable(t, s, ref)
		if len(s.entries) != maxResults || s.bytes != maxResults*len(raw) {
			t.Fatal("incorrect FIFO accounting")
		}
	})
}

func TestConcurrentReadersWritersAndClose(t *testing.T) {
	s := New()
	defer s.Close()
	var workers sync.WaitGroup
	start := make(chan struct{})
	for i := range 24 {
		workers.Go(func() {
			raw := fmt.Sprintf("data-%02d:", i) + strings.Repeat("x", inlineBytes)
			body, _ := s.Truncate(raw)
			match := hintPattern.FindStringSubmatch(body)
			var req request
			if len(match) != 2 || json.Unmarshal([]byte(match[1]), &req) != nil {
				t.Error("missing concurrent reference")
				return
			}
			args, _ := json.Marshal(map[string]any{"ref": req.Ref})
			<-start
			for range 10 {
				out, err := s.Tool().Execute(context.Background(), args)
				if errors.Is(err, errUnavailable) && out == "" {
					return
				}
				if err != nil || !strings.Contains(out, raw[:8]) {
					t.Error("failed lookup or mixed entries")
					return
				}
			}
		})
	}
	close(start)
	workers.Wait()
	for i := range 24 {
		workers.Go(func() {
			if i%4 == 0 {
				s.Close()
			} else {
				s.Truncate(strings.Repeat("z", inlineBytes+1))
				_, _ = s.Tool().Execute(context.Background(), []byte(`{"ref":"missing"}`))
			}
		})
	}
	workers.Wait()
	if len(s.entries) != 0 || s.timer != nil || s.bytes != 0 {
		t.Fatal("concurrent close did not clear store")
	}
}

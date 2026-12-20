package builtin

import (
	"bytes"
	"context"
	"encoding/json"
	"runtime"
	"strings"
	"sync"
	"testing"
	"time"
	"unicode/utf8"
)

// Exercise the real admission and tool paths without launching a shell.
// No process goroutine is started, so release its WaitGroup slot here.
func admitPageFixture(m *CommandSessions, owner commandOwner) (*commandSession, error) {
	s := &commandSession{owner: owner, result: commandResult{Status: "running"}}
	if err := m.admit(s); err != nil {
		return nil, err
	}
	m.wg.Done()
	return s, nil
}

func TestCommandSessionPageReplay(t *testing.T) {
	h := newCommandHarness(t)
	s, err := admitPageFixture(h.m, commandOwner{})
	if err != nil {
		t.Fatal(err)
	}
	// A 10-byte pattern splits three- and four-byte characters across both
	// pipe reads and physical blocks. There is no consumer during the burst.
	const unit = "\u4e2d\u6587\U00020000"
	const size = 4 << 20
	text := strings.Repeat(unit, size/len(unit)) + "TAIL"
	if err := s.readOutput(strings.NewReader(text)); err != nil {
		t.Fatal(err)
	}
	s.result.Status = "completed"
	for _, tc := range []struct {
		offset any
		want   string
	}{
		{-1, "nonnegative"}, {1, "splits a UTF-8 character"}, {size + 1, "outside retained"},
		{int64(1<<63 - 1), "outside retained"}, {nil, "invalid"}, {1.5, "invalid"},
	} {
		_, err := h.call(t.Context(), "job_output", map[string]any{"session_id": s.id, "offset": tc.offset})
		if err == nil || !strings.Contains(err.Error(), tc.want) {
			t.Fatalf("offset %v: %v", tc.offset, err)
		}
	}
	other := context.WithValue(t.Context(), commandTestScope{}, "other")
	if _, err := h.call(other, "job_output", map[string]any{"session_id": s.id, "offset": 0}); err == nil {
		t.Fatal("another owner accessed retained pages")
	}
	list, err := h.tools["job_list"].Execute(t.Context(), nil)
	var info []commandResult
	if err != nil || json.Unmarshal([]byte(list), &info) != nil || len(info) != 1 ||
		info[0].Sequence != 0 || info[0].Output != "" || info[0].Offset != 0 || info[0].EndOffset != size {
		t.Fatalf("unexpected list: %.512q, %v", list, err)
	}
	read := func(offset int64) commandResult {
		t.Helper()
		return h.must(t, "job_output", map[string]any{"session_id": s.id, "offset": offset})
	}
	tail := read(size - 4)
	if tail.Output != "TAIL" || tail.Sequence != 1 || tail.NextOffset != size ||
		tail.UnreadOffset == nil || *tail.UnreadOffset != 0 || !tail.HasMore {
		t.Fatalf("preview acknowledged unread output: %+v", tail)
	}
	seq := tail.Sequence
	for off := int64(0); off < size; {
		r := read(off)
		seq++
		if r.Sequence != seq || r.Offset != off || r.NextOffset != off+int64(len(r.Output)) ||
			r.NextOffset > size || r.EndOffset != size || r.FirstOffset != 0 || r.Dropped != 0 ||
			r.TotalDropped != 0 || r.HasMore != (r.NextOffset < size) || r.UnreadOffset != nil ||
			len(r.Output) == 0 || len(r.Output) > commandPageSize || !utf8.ValidString(r.Output) ||
			r.Output != text[off:r.NextOffset] {
			t.Fatalf("incorrect page at %d: seq=%d, next=%d, bytes=%d", off, r.Sequence, r.NextOffset, len(r.Output))
		}
		if off == 0 {
			retry := read(0)
			seq++
			if retry.Output != r.Output || retry.Sequence != seq || retry.UnreadOffset == nil || *retry.UnreadOffset != r.NextOffset {
				t.Fatal("retry skipped or consumed a page")
			}
		}
		off = r.NextOffset
	}
	if replay := read(0); replay.HasMore || replay.UnreadOffset == nil || *replay.UnreadOffset != size || replay.Output == "" {
		t.Fatal("terminal replay changed the consumed cursor")
	}
	if eof := read(size); eof.HasMore || eof.Output != "" || eof.Offset != size || eof.NextOffset != size {
		t.Fatal("terminal poll repeated output")
	}
}

func TestCommandSessionPageWrapAndLoss(t *testing.T) {
	h := newCommandHarness(t)
	s, err := admitPageFixture(h.m, commandOwner{})
	if err != nil {
		t.Fatal(err)
	}
	head := strings.Repeat("a", commandPageSize)
	body := "\u4e2d" + strings.Repeat("b", commandOutputLimit-commandPageSize-3)
	s.Write([]byte(head + body))
	if first := s.snapshot(true); first.Output != head {
		t.Fatal("wrong initial page")
	}
	s.Write([]byte(head)) // only consumed history was displaced
	if r := s.snapshot(false); r.FirstOffset != commandPageSize || r.TotalDropped != 0 {
		t.Fatalf("history eviction counted as loss: %+v", r)
	}
	s.Write([]byte("!")) // lose a whole three-byte rune, not just its first byte
	if _, err := h.call(t.Context(), "job_output", map[string]any{"session_id": s.id, "offset": commandPageSize}); err == nil ||
		!strings.Contains(err.Error(), "outside retained") {
		t.Fatalf("old offset was silently redirected: %v", err)
	}
	peek := h.must(t, "job_output", map[string]any{"session_id": s.id, "offset": commandOutputLimit + commandPageSize})
	if peek.Output != "!" || peek.Dropped != 3 || peek.FirstOffset != commandPageSize+3 || !peek.HasMore {
		t.Fatalf("wrong loss preview: %+v", peek)
	}
	var got strings.Builder
	for {
		r := s.snapshot(true)
		if (got.Len() == 0 && r.Dropped != 3) || (got.Len() > 0 && r.Dropped != 0) || r.TotalDropped != 3 {
			t.Fatalf("loss accounting: delta=%d total=%d", r.Dropped, r.TotalDropped)
		}
		got.WriteString(r.Output)
		if !r.HasMore {
			break
		}
	}
	if got.String() != body[3:]+head+"!" {
		t.Fatal("wrapped bytes out of order")
	}
	s.Write(bytes.Repeat([]byte("x"), commandOutputLimit+19))
	if r := s.snapshot(true); r.Dropped != 19 || r.TotalDropped != 22 {
		t.Fatalf("repeated overflow: delta=%d total=%d", r.Dropped, r.TotalDropped)
	}
}

func TestCommandSessionOwnerBudget(t *testing.T) {
	m := NewCommandSessions(Workspace{}, nil)
	defer m.Close()
	owner := commandOwner{id: "first"}
	var sessions []*commandSession
	allocated := func() int {
		n := 0
		for _, s := range sessions {
			for _, block := range s.output.pages {
				if block != nil {
					n += len(block)
				}
			}
		}
		return n
	}
	for range 8 {
		s, err := admitPageFixture(m, owner)
		if err != nil {
			t.Fatal(err)
		}
		sessions = append(sessions, s)
	}
	if allocated() != 0 {
		t.Fatal("eager allocation for idle commands")
	}
	chunk := bytes.Repeat([]byte("Z"), 4<<20)
	var wg sync.WaitGroup
	for _, s := range sessions {
		wg.Go(func() { s.Write(chunk) })
	}
	wg.Wait()
	for _, s := range sessions {
		s.result.Status = "completed"
		if r := s.snapshot(false); r.FirstOffset != 0 || r.EndOffset != 4<<20 || r.Dropped != 0 {
			t.Fatalf("lost a simultaneous burst: %+v", r)
		}
	}
	if allocated() != 32<<20 {
		t.Fatalf("allocated %d bytes", allocated())
	}
	if _, err := admitPageFixture(m, owner); err == nil || !strings.Contains(err.Error(), "job_output") {
		t.Fatalf("full quota did not block admission with recovery guidance: %v", err)
	}
	// Quotas follow the trusted owner, not the requesting tool or process ID.
	other, err := admitPageFixture(m, commandOwner{id: "second"})
	if err != nil {
		t.Fatal(err)
	}
	other.Write([]byte("independent"))
	other.result.Status = "completed"
	for _, s := range sessions[:2] {
		for range (2 << 20) / commandPageSize {
			if r := s.snapshot(true); len(r.Output) != commandPageSize || r.TotalDropped != 0 {
				t.Fatal("could not drain a half-window")
			}
		}
	}
	if allocated() != 32<<20 {
		t.Fatal("consumed history released before pressure")
	}
	next, err := admitPageFixture(m, owner)
	if err != nil {
		t.Fatal(err)
	}
	sessions = append(sessions, next)
	next.Write(chunk)
	if allocated() != 32<<20 {
		t.Fatalf("reclamation retained %d bytes", allocated())
	}
	for _, s := range sessions[:2] {
		zero := int64(0)
		if _, err := s.readPage(true, &zero); err == nil {
			t.Fatal("reclaimed bytes remained readable")
		}
		r := s.snapshot(true)
		if r.TotalDropped != 0 || r.FirstOffset != 2<<20 || r.Offset != r.FirstOffset || r.Output != string(chunk[:commandPageSize]) {
			t.Fatal("reclamation affected pending data")
		}
	}
	if r := other.snapshot(true); r.Output != "independent" {
		t.Fatal("reclamation affected another owner")
	}
	m.Reset()
	if allocated() != 0 || len(m.sessions) != 0 || other.output.Len() != 0 {
		t.Fatal("reset retained old pages")
	}
}

func TestCommandSessionLivePageAccounting(t *testing.T) {
	// Non-aligned writes and sixfold JSON escapes exercise ring wrap,
	// variable-sized pages and loss while producer and consumer overlap.
	unit := []byte("<>&\u4e2d\U00020000-")
	chunk := 2137 * len(unit)
	data := bytes.Repeat(unit, 2137*440)
	s := &commandSession{
		done:   make(chan struct{}),
		result: commandResult{Status: "running"},
	}
	s.Write(data[:200*chunk])
	var wg sync.WaitGroup
	wg.Go(func() {
		for i := 200 * chunk; i < len(data); i += chunk {
			s.Write(data[i : i+chunk])
			runtime.Gosched()
		}
		s.mu.Lock()
		s.result.Status = "completed"
		close(s.done)
		s.mu.Unlock()
	})
	defer wg.Wait()
	ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
	defer cancel()
	var offset, total int64
	for seq := uint64(1); ; seq++ {
		raw, err := s.collect(ctx, 100*time.Millisecond, false, nil)
		var r commandResult
		if err != nil || len(raw) > 32<<10 || json.Unmarshal([]byte(raw), &r) != nil {
			t.Fatalf("page %d: encoded size=%d, err=%v", seq, len(raw), err)
		}
		total += r.Dropped
		if r.Sequence != seq || r.Offset != offset+r.Dropped || r.TotalDropped != total ||
			r.NextOffset != r.Offset+int64(len(r.Output)) || r.NextOffset > int64(len(data)) ||
			r.HasMore != (r.NextOffset < r.EndOffset) || !bytes.Equal([]byte(r.Output), data[r.Offset:r.NextOffset]) {
			t.Fatalf("sequence=%d offset=%d dropped=%d next=%d total=%d", seq, offset, r.Dropped, r.NextOffset, total)
		}
		offset = r.NextOffset
		if r.Status == "completed" && !r.HasMore {
			break
		}
	}
	if offset != int64(len(data)) || total == 0 {
		t.Fatalf("accounted for %d of %d bytes, lost %d", offset, len(data), total)
	}
}

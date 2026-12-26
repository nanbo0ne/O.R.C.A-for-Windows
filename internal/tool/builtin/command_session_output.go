package builtin

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"time"
	"unicode/utf8"

	fileenc "github.com/nanbo0ne/O.R.C.A-for-Windows/internal/fileutil/encoding"
	"golang.org/x/text/encoding/unicode"
	"golang.org/x/text/transform"
)

const (
	commandOutputLimit = 4 << 20
	commandOwnerLimit  = 32 << 20
	commandPageSize    = 16 << 10
	commandPageCount   = commandOutputLimit / commandPageSize
	commandHighWater   = commandOutputLimit * 3 / 4

	commandProbeBytes = 4 << 10
	commandProbeWait  = 100 * time.Millisecond
)

// A lazy circular window of decoded UTF-8 bytes. All positions are absolute:
// [first, cursor) is replayable history, [cursor, end) is unread. Pipes never
// wait for a consumer, even if the command writes indefinitely.
type commandBuffer struct {
	pages              [commandPageCount]*[commandPageSize]byte
	first, cursor, end int64
	dropped, totalLost int64
}

func (b *commandBuffer) Len() int { return int(b.end - b.cursor) }

func (b *commandBuffer) block(pos int64) []byte {
	i := pos / commandPageSize % commandPageCount
	if b.pages[i] == nil {
		b.pages[i] = new([commandPageSize]byte)
	}
	return b.pages[i][pos%commandPageSize:]
}

func (b *commandBuffer) appendText(p []byte) {
	if skip := len(p) - commandOutputLimit; skip > 0 {
		b.end += int64(skip)
		p = p[skip:]
	}
	for len(p) > 0 {
		n := copy(b.block(b.end), p)
		b.end += int64(n)
		p = p[n:]
	}
	b.first = max(b.first, b.end-commandOutputLimit)
	for b.first < b.end && !utf8.RuneStart(b.block(b.first)[0]) {
		b.first++
	}
	if lost := b.first - b.cursor; lost > 0 {
		b.dropped += lost
		b.totalLost += lost
		b.cursor = b.first
	}
}

// Round outwards to physical blocks. A wrapped interval can share its first
// and last block, but can never own more than commandPageCount blocks.
func commandRetainedBytes(start, end int64) int {
	if start == end {
		return 0
	}
	count := (end-1)/commandPageSize - start/commandPageSize + 1
	return int(min(count, commandPageCount)) * commandPageSize
}

// Called under the session lock only for terminal commands, on admission
// pressure. Never discard an unread byte to make room for a different job.
func (b *commandBuffer) releaseHistory() int {
	freed := commandRetainedBytes(b.first, b.end) - commandRetainedBytes(b.cursor, b.end)
	if freed == 0 {
		return 0
	}
	var keep [commandPageCount]*[commandPageSize]byte
	for pos := b.cursor; pos < b.end; pos += commandPageSize - pos%commandPageSize {
		i := pos / commandPageSize % commandPageCount
		keep[i] = b.pages[i]
	}
	b.pages, b.first = keep, b.cursor
	return freed
}

func (b *commandBuffer) page(start, end int64) string {
	n := int(min(commandPageSize, end-start))
	data := make([]byte, n)
	for i := 0; i < n; {
		i += copy(data[i:], b.block(start+int64(i)))
	}
	// Escaping a control byte (or '<', '>', '&') can expand it sixfold.
	// Leave room for the envelope and errors under the agent's 32 KiB cap.
	for {
		for n > 0 && start+int64(n) < end && !utf8.RuneStart(b.block(start + int64(n))[0]) {
			n--
		}
		text := string(data[:n])
		if n <= 5<<10 {
			return text
		}
		encoded, _ := json.Marshal(text)
		if len(encoded) <= 30<<10 {
			return text
		}
		n /= 2
	}
}

func (s *commandSession) Write(p []byte) (int, error) {
	if s.stream != nil {
		return s.stream.Write(p)
	}
	s.mu.Lock()
	s.output.appendText(p)
	s.notifyLocked()
	// A verbose command should not wake exit waiters on every pipe read.
	if s.pressure != nil && s.output.Len() >= commandHighWater {
		close(s.pressure)
		s.pressure = nil
	}
	s.mu.Unlock()
	return len(p), nil
}

// A child may wait for input after a UTF-8 prompt without a newline. Bound
// the wait for more evidence, and join the flush before reusing its bytes.
func (s *commandSession) readWithProbe(r io.Reader, dst, probe []byte, deadline time.Time) (n int, flushed bool, err error) {
	if len(probe) == 0 {
		n, err = r.Read(dst)
		return n, false, err
	}
	done := make(chan struct{})
	timer := time.AfterFunc(time.Until(deadline), func() {
		s.Write(probe)
		close(done)
	})
	n, err = r.Read(dst)
	if !timer.Stop() {
		<-done
		flushed = true
	}
	return n, flushed, err
}

// Keep the ambiguous non-ASCII prefix across pipe reads. For example, CP936
// CE B4 is valid UTF-8 by itself; a later byte can disambiguate the whole run.
func (s *commandSession) readOutput(r io.Reader) error {
	buf := make([]byte, 32<<10)
	carry, checked, first := 0, 0, true
	var deadline time.Time
	for {
		// [0, checked) is valid UTF-8; [checked, carry) is an incomplete rune.
		n, flushed, err := s.readWithProbe(r, buf[carry:], buf[:checked], deadline)
		data := buf[:carry+n]
		if flushed {
			data = data[checked:]
			checked = 0
		}
		if first && len(data) > 0 {
			if err == nil && ((len(data) == 1 && (data[0] == 0xff || data[0] == 0xfe)) ||
				(len(data) < 3 && bytes.HasPrefix([]byte{0xef, 0xbb, 0xbf}, data))) {
				carry = len(data)
				continue
			}
			kind := fileenc.DetectQuick(data)
			if kind == fileenc.UTF8 {
				kind, _ = fileenc.DetectUTF16NoBOM(data)
			}
			switch kind {
			case fileenc.UTF16LE, fileenc.UTF16BE, fileenc.UTF16LENoBOM, fileenc.UTF16BENoBOM:
				order := unicode.LittleEndian
				if kind == fileenc.UTF16BE || kind == fileenc.UTF16BENoBOM {
					order = unicode.BigEndian
				}
				decoder := unicode.UTF16(order, unicode.UseBOM).NewDecoder()
				_, err = io.Copy(s, decoder.Reader(io.MultiReader(bytes.NewReader(data), r)))
				return err
			case fileenc.UTF8BOM:
				data = data[3:]
			}
			first = false
		}
		// ASCII before the probe is identical in both encodings.
		ready := 0
		if checked == 0 {
			for ready < len(data) && data[ready] < utf8.RuneSelf {
				ready++
			}
		}
		i := max(ready, checked)
		for i < len(data) {
			if !utf8.FullRune(data[i:]) && err == nil {
				break
			}
			ch, size := utf8.DecodeRune(data[i:])
			if ch == utf8.RuneError && size == 1 {
				src := io.MultiReader(bytes.NewReader(data), r)
				_, err = io.Copy(s, transform.NewReader(src, fileenc.Decoder(fileenc.GB18030)))
				return err
			}
			i += size
		}
		if err != nil || i-ready >= commandProbeBytes || checked > 0 && time.Now().After(deadline) {
			ready = i
		} else if checked == 0 && i > ready {
			deadline = time.Now().Add(commandProbeWait)
		}
		if ready > 0 {
			s.Write(data[:ready])
		}
		checked = i - ready
		carry = copy(buf, data[ready:])
		if err != nil {
			if errors.Is(err, io.EOF) {
				return nil
			}
			return err
		}
	}
}

func (s *commandSession) snapshot(consume bool) commandResult {
	r, _ := s.readPage(consume, nil)
	return r
}

func (s *commandSession) readPage(read bool, at *int64) (commandResult, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.readPageLocked(read, at)
}

func (s *commandSession) readPageLocked(read bool, at *int64) (commandResult, error) {
	b := &s.output
	offset := b.cursor
	if at != nil {
		offset = *at
		if offset < b.first || offset > b.end {
			return commandResult{}, fmt.Errorf("offset %d outside retained UTF-8 range %d..%d (end is EOF); omit offset for next unread byte %d", offset, b.first, b.end, b.cursor)
		}
		if offset < b.end && !utf8.RuneStart(b.block(offset)[0]) {
			start := offset
			for start > b.first && !utf8.RuneStart(b.block(start)[0]) {
				start--
			}
			return commandResult{}, fmt.Errorf("offset %d splits a UTF-8 character; use offset %d", offset, start)
		}
	}
	if read {
		s.result.Sequence++
	}
	r := s.result
	r.SessionID, r.Dropped, r.TotalDropped = s.id, b.dropped, b.totalLost
	r.FirstOffset, r.Offset, r.NextOffset, r.EndOffset = b.first, offset, offset, b.end
	if read {
		end := b.end
		if offset < b.cursor {
			end = b.cursor // replay must not straddle the unread cursor
		}
		r.Output = b.page(offset, end)
		r.NextOffset += int64(len(r.Output))
		if offset == b.cursor {
			b.cursor, b.dropped = r.NextOffset, 0
		} else {
			// A preview cannot acknowledge missing output or bypass the
			// final poll required for evidence of command completion.
			unread := b.cursor
			r.UnreadOffset = &unread
		}
	}
	r.Terminal = r.Status != "running"
	r.UnreadBytes = b.Len()
	r.HasMore = r.UnreadBytes > 0
	if read {
		s.reportedRunning = !r.Terminal
		s.terminalRead = r.Terminal
	}
	switch {
	case !r.Terminal && r.UnreadBytes < commandHighWater-commandPageSize:
		r.NextAction = "job_output with wait:true on this session_id; do not restart"
		if !r.StdinClosed {
			r.NextAction += "; use write_stdin if input is needed"
		}
	case r.HasMore:
		r.NextAction = "drain job_output on this session_id without offset"
	default:
		r.NextAction = "terminal; no more output"
		if read && r.Status == "completed" && r.Output != "" && r.Offset == 0 && r.UnreadOffset == nil && r.TotalDropped == 0 && r.OutputError == "" {
			r.NextAction += ". Only the output field is command text. For output-only requests return its value without fences or status metadata."
		}
	}
	return r, nil
}

func (s *commandSession) collect(ctx context.Context, yield time.Duration, initial bool, at *int64) (string, error) {
	threshold := 1
	if initial {
		threshold = commandPageSize
	}
	return s.collectUntil(ctx, yield, threshold, at)
}

func (s *commandSession) collectUntil(ctx context.Context, yield time.Duration, threshold int, at *int64) (string, error) {
	if yield > 0 {
		timer := time.NewTimer(yield)
		defer timer.Stop()
	wait:
		for {
			s.mu.Lock()
			ready := s.result.Status != "running" || at != nil && *at != s.output.cursor ||
				s.output.Len() >= threshold || (threshold == 1 && s.result.InputError != "")
			signal := &s.change
			if threshold == commandHighWater {
				signal = &s.pressure
			}
			if !ready && *signal == nil {
				*signal = make(chan struct{})
			}
			changed := *signal
			s.mu.Unlock()
			if ready {
				break
			}
			select {
			case <-s.done:
				break wait
			case <-timer.C:
				break wait
			case <-ctx.Done():
				return "", ctx.Err()
			case <-changed:
			}
		}
	}
	if err := ctx.Err(); err != nil {
		return "", err
	}
	r, err := s.collectPage(ctx, at)
	if err != nil {
		return "", err
	}
	data, err := json.Marshal(r)
	switch r.Status {
	case "timed_out":
		err = errors.New("command timed out")
	case "canceled":
		err = context.Canceled
	case "failed":
		err = fmt.Errorf("command failed under %s", r.Shell)
		if r.ExitCode != nil {
			err = fmt.Errorf("command exited with code %d under %s", *r.ExitCode, r.Shell)
		}
		if r.OutputError != "" {
			err = fmt.Errorf("read command output: %s", r.OutputError)
		}
	}
	return string(data), err
}

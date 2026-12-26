package jobs

import (
	"strings"
	"unicode/utf8"

	fileenc "github.com/nanbo0ne/O.R.C.A-for-Windows/internal/fileutil/encoding"
)

const streamTail = 64 << 10

// Don't pass a partial UTF-8 character to encoding detection. Otherwise the
// single split character can trigger legacy decoding of the entire stream.
func validEnd(b []byte) []byte {
	for i := len(b) - 1; i >= max(0, len(b)-utf8.UTFMax); i-- {
		if utf8.RuneStart(b[i]) {
			if !utf8.FullRune(b[i:]) {
				return b[:i]
			}
			break
		}
	}
	return b
}

func validStart(b []byte) []byte {
	for len(b) > 0 && !utf8.RuneStart(b[0]) {
		b = b[1:]
	}
	return b
}

// The first bytes remain fixed. Once full, reuse the last 64 KiB in place as
// a ring. A noisy process must not allocate, shift the head, or block on caps.
func (j *Job) captureLocked(p []byte) {
	j.streamSize += int64(len(p))
	n := min(len(p), outputLimit-j.buf.Len())
	j.buf.Write(p[:n])
	p = p[n:]
	if len(p) == 0 {
		return
	}
	j.truncated = true
	tail := j.buf.Bytes()[outputLimit-streamTail:]
	p = p[max(0, len(p)-streamTail):]
	pos := (j.streamSize - outputLimit - int64(len(p))) % streamTail
	n = copy(tail[pos:], p)
	copy(tail, p[n:])
}

func (j *Job) streamLocked(from int64) string {
	b := j.buf.Bytes()
	if from >= j.streamSize || len(b) == 0 {
		return ""
	}
	if j.streamSize <= outputLimit {
		return fileenc.DecodeText(b[from:])
	}
	head := validEnd(b[:outputLimit-streamTail])
	ring := b[outputLimit-streamTail:]
	pos := (j.streamSize - outputLimit) % streamTail
	last := append(make([]byte, 0, streamTail), ring[pos:]...)
	last = validStart(append(last, ring[:pos]...))
	start := j.streamSize - int64(len(last))
	if from >= start {
		return fileenc.DecodeText(last[from-start:])
	}
	prefix := ""
	if from < int64(len(head)) {
		prefix = fileenc.DecodeText(head[from:])
	}
	kind := j.Kind
	if kind != "bash" && kind != "exec_command" {
		kind = "job"
	}
	return prefix + "\n[" + kind + " stream truncated: byte limit reached]\n" + fileenc.DecodeText(last)
}

func clippedResult(s string) string {
	const notice = "\n[job result truncated: byte limit reached]\n"
	end := outputLimit - streamTail - len(notice)
	for end > 0 && !utf8.RuneStart(s[end]) {
		end--
	}
	start := len(s) - streamTail
	for start < len(s) && !utf8.RuneStart(s[start]) {
		start++
	}
	var out strings.Builder
	out.Grow(outputLimit)
	out.WriteString(s[:end])
	out.WriteString(notice)
	out.WriteString(s[start:])
	return out.String()
}

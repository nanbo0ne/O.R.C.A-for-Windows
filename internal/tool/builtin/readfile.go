// Package builtin provides O.R.C.A's compile-time built-in tools. Each tool
// self-registers via init(); main blank-imports this package to wire them in.
package builtin

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"os"
	"strings"
	"unicode/utf8"

	"golang.org/x/text/encoding/unicode"
	"golang.org/x/text/transform"

	fileenc "github.com/nanbo0ne/O.R.C.A-for-Windows/internal/fileutil/encoding"
	"github.com/nanbo0ne/O.R.C.A-for-Windows/internal/tool"
)

const (
	readFileBinaryPeek   = 8 * 1024   // bytes scanned for NUL before reading further
	readFileDetectSample = 256 * 1024 // bytes sampled for encoding detection before streaming
)

func init() { tool.RegisterBuiltin(readFile{}) }

// readFile reads a text file. workDir, when non-empty, is the directory a
// relative path is resolved against (see resolveIn); the zero value registered
// at init resolves against the process working directory.
type readFile struct{ workDir string }

const (
	readFileDefaultLimit = 2000 // lines returned when limit is unset
	readFilePageBytes    = 4 << 20
	readFileLineBytes    = 1 << 20
)

func (readFile) Name() string { return "read_file" }

func (readFile) Description() string {
	return "Read a text file with optional line offset/limit. Output prefixes each line with its 1-based number (e.g. `   42→...`) so subsequent edit_file calls can target exact lines. Follow the trailer to continue at a line or within an oversized line."
}

func (readFile) Schema() json.RawMessage {
	return json.RawMessage(`{
"type":"object",
"properties":{
  "path":{"type":"string","description":"File path"},
  "offset":{"type":"integer","description":"0-based line offset to start reading from (default 0)","minimum":0},
  "line_byte_offset":{"type":"integer","description":"UTF-8 bytes to skip within the first selected line, after decoding. Use the value from an oversized line trailer.","minimum":0},
  "limit":{"type":"integer","description":"Maximum lines to return (default 2000)","minimum":1},
  "include_format":{"type":"boolean","description":"Report the decoded file's final newline (LF, CRLF, CR, none, empty; unknown before EOF)."}
},
"required":["path"]
}`)
}

func (readFile) ReadOnly() bool { return true }

func (r readFile) Execute(ctx context.Context, args json.RawMessage) (string, error) {
	var p struct {
		Path           string `json:"path"`
		Offset         int    `json:"offset,omitempty"`
		Limit          int    `json:"limit,omitempty"`
		LineByteOffset int    `json:"line_byte_offset,omitempty"`
		IncludeFormat  bool   `json:"include_format,omitempty"`
	}
	if err := json.Unmarshal(args, &p); err != nil {
		return "", fmt.Errorf("invalid args: %w", err)
	}
	if p.Path == "" {
		return "", fmt.Errorf("path is required")
	}
	p.Path = resolveIn(r.workDir, p.Path)
	if p.Offset < 0 {
		p.Offset = 0
	}
	if p.Limit <= 0 {
		p.Limit = readFileDefaultLimit
	}
	if p.LineByteOffset < 0 {
		return "", fmt.Errorf("line_byte_offset must be nonnegative")
	}
	if err := ctx.Err(); err != nil {
		return "", err
	}

	// A directory can be os.Open'd but not read as text — catch it up front with
	// an actionable message (and avoid the doubled "read X: read X:" the scanner's
	// error would otherwise produce) so the model switches to the ls tool.
	if info, err := os.Stat(p.Path); err == nil && info.IsDir() {
		return "", fmt.Errorf("%s is a directory, not a file — use the ls tool to list it, or read a specific file inside it", p.Path)
	}

	f, err := os.Open(p.Path)
	if err != nil {
		return "", fmt.Errorf("read %s: %w", p.Path, err)
	}
	defer f.Close()
	var sample textFileSample
	src, err := sample.stream(f)
	if err != nil {
		return "", fmt.Errorf("read %s: %w", p.Path, err)
	}
	if src == nil {
		return "", fmt.Errorf("binary file %s (NUL byte detected); use `bash hexdump` or another tool", p.Path)
	}
	return r.scanPageWithFormat(ctx, src, p.Offset, p.Limit, p.LineByteOffset, p.IncludeFormat)
}

// grep and read_file must use the same decoded byte coordinates. A nil
// stream without an error means binary. Reuse the buffer only after the
// previous stream is consumed or discarded (one sample per directory walk).
type textFileSample struct{ buf []byte }

func (s *textFileSample) stream(f io.Reader) (io.Reader, error) {
	// Peek the first 8 KiB to reject binary files cheaply (a NUL byte) before
	// reading further — keeps a multi-GB archive from being slurped just to be
	// discarded.
	if s.buf == nil {
		s.buf = make([]byte, readFileBinaryPeek)
	}
	peek := s.buf[:readFileBinaryPeek]
	pn, perr := io.ReadFull(f, peek)
	if perr != nil && perr != io.EOF && perr != io.ErrUnexpectedEOF {
		return nil, perr
	}
	peek = peek[:pn]
	peekEOF := perr != nil // whole file fit in the peek (EOF / ErrUnexpectedEOF)

	// BOM check first: UTF-16 files contain 0x00 for every ASCII character, so a
	// naive NUL check would misidentify them as binary.
	switch enc := fileenc.DetectQuick(peek); enc {
	case fileenc.UTF16LE, fileenc.UTF16BE:
		return decodedFileStream(peek, f, enc), nil
	case fileenc.UTF8BOM:
		// Strip the 3-byte BOM; the content is valid UTF-8 and streams directly.
		return io.MultiReader(bytes.NewReader(peek[3:]), f), nil
	}

	// BOM-less UTF-16 (Windows source files) has a NUL for every ASCII char but
	// no BOM, so it reaches here; recognise it by its NUL pattern and decode it
	// rather than rejecting it as binary.
	if k, ok := fileenc.DetectUTF16NoBOM(peek); ok {
		return decodedFileStream(peek, f, k), nil
	}

	if bytes.IndexByte(peek, 0) >= 0 {
		return nil, nil
	}

	// Read up to a bounded sample for encoding detection, then stream the rest —
	// so a large text file isn't slurped whole just to return a few lines.
	head := peek
	if !peekEOF {
		if len(s.buf) < readFileDetectSample {
			s.buf = make([]byte, readFileDetectSample)
			copy(s.buf, peek)
		}
		mn, merr := io.ReadFull(f, s.buf[len(peek):])
		if merr != nil && merr != io.EOF && merr != io.ErrUnexpectedEOF {
			return nil, merr
		}
		head = s.buf[:len(peek)+mn]
		peekEOF = merr != nil
	}

	return decodedFileStream(head, f, detectFileSample(head, peekEOF)), nil
}

// An incomplete final rune in a bounded sample must not switch an entire
// UTF-8 file to GB18030, including files with no newline in the sample.
func detectFileSample(sample []byte, eof bool) fileenc.Kind {
	if !eof {
		for i := max(0, len(sample)-utf8.UTFMax+1); i < len(sample); i++ {
			if !utf8.FullRune(sample[i:]) && utf8.Valid(sample[:i]) {
				sample = sample[:i]
				break
			}
		}
	}
	enc, _ := fileenc.Detect(sample)
	return enc
}

// Decode before splitting into lines. The transformer carries incomplete
// code units (including UTF-16 surrogate pairs) between reads.
func decodedFileStream(head []byte, rest io.Reader, enc fileenc.Kind) io.Reader {
	src := io.MultiReader(bytes.NewReader(head), rest)
	switch enc {
	case fileenc.UTF16LE, fileenc.UTF16BE, fileenc.UTF16LENoBOM, fileenc.UTF16BENoBOM:
		order := unicode.LittleEndian
		if enc == fileenc.UTF16BE || enc == fileenc.UTF16BENoBOM {
			order = unicode.BigEndian
		}
		return transform.NewReader(src, unicode.UTF16(order, unicode.UseBOM).NewDecoder())
	}
	if dec := fileenc.Decoder(enc); dec != nil {
		return transform.NewReader(src, dec)
	}
	return src
}

// scan reads lines from src and returns the formatted output with line numbers.
func (r readFile) scan(src io.Reader, offset, limit int) (string, error) {
	return r.scanPage(context.Background(), src, offset, limit, 0)
}

// ReadLine can hide a non-EOF error following a partial line. Preserve it
// for both grep and read_file, and keep split CRLFs in the same fragment.
func readTextPart(r *bufio.Reader) ([]byte, bool, error) {
	part, err := r.ReadSlice('\n')
	switch {
	case err == bufio.ErrBufferFull:
		if part[len(part)-1] == '\r' {
			if err := r.UnreadByte(); err != nil {
				return nil, false, err
			}
			part = part[:len(part)-1]
		}
		return part, true, nil
	case err == nil:
		part = part[:len(part)-1]
	case err != io.EOF || len(part) == 0:
		return nil, false, err
	}
	return bytes.TrimSuffix(part, []byte{'\r'}), false, nil
}

func (r readFile) scanPage(ctx context.Context, src io.Reader, offset, limit, lineOffset int) (string, error) {
	return r.scanPageWithFormat(ctx, src, offset, limit, lineOffset, false)
}

// Observe decoded bytes before readTextPart removes line endings. A CRLF
// can straddle two reads; no seek or lookahead is needed.
type readFileTail struct{ prev, last byte }

func (t *readFileTail) Write(p []byte) (int, error) {
	if n := len(p); n >= 2 {
		t.prev, t.last = p[n-2], p[n-1]
	} else if n == 1 {
		t.prev, t.last = t.last, p[0]
	}
	return len(p), nil
}

func (t readFileTail) newline() string {
	switch t.last {
	case '\n':
		if t.prev == '\r' {
			return "CRLF"
		}
		return "LF"
	case '\r':
		return "CR"
	default:
		return "none"
	}
}

func (readFile) scanPageWithFormat(ctx context.Context, src io.Reader, offset, limit, lineOffset int, includeFormat bool) (string, error) {
	var tail readFileTail
	if includeFormat {
		src = io.TeeReader(src, &tail)
	}
	reader := bufio.NewReaderSize(src, 64<<10)
	var collected []string
	var line strings.Builder
	lineNo, used := 0, 0
	hasMore, continued := false, false
	skip, nextByte := lineOffset, 0
	for {
		if err := ctx.Err(); err != nil {
			return "", err
		}
		part, more, err := readTextPart(reader)
		if err == io.EOF {
			if !continued {
				break
			}
			// A final unterminated line can exactly fill the reader buffer.
			more = false
		} else if err != nil {
			return "", fmt.Errorf("scan: %w", err)
		}
		if !continued {
			lineNo++
			if len(collected) >= limit {
				hasMore = true
				break
			}
		}
		continued = more
		if lineNo <= offset {
			continue
		}
		n := min(skip, len(part))
		skip -= n
		part = part[n:]
		if lineOffset > 0 && line.Len() == 0 && len(part) != 0 && !utf8.RuneStart(part[0]) {
			return "", fmt.Errorf("line_byte_offset splits a UTF-8 character")
		}
		if line.Len()+len(part) > readFileLineBytes {
			end := readFileLineBytes - line.Len()
			line.Write(part[:end])
			text := line.String()
			for i := max(0, len(text)-utf8.UTFMax+1); i < len(text); i++ {
				if !utf8.FullRuneInString(text[i:]) {
					text = text[:i]
					break
				}
			}
			nextByte = lineOffset + len(text)
			if used+len(text)+24 > readFilePageBytes {
				hasMore, nextByte = true, 0
				break
			}
			collected = append(collected, text)
			break
		}
		line.Write(part)
		if more {
			continue
		}
		if skip != 0 {
			return "", fmt.Errorf("line_byte_offset exceeds the selected line length")
		}
		// Reserve the widest line number, separator and newline as well as text.
		used += line.Len() + 24
		if used > readFilePageBytes {
			hasMore = true
			break
		}
		collected = append(collected, line.String())
		line.Reset()
		lineOffset = 0
	}

	var metadata string
	if includeFormat {
		ending := tail.newline()
		switch {
		case hasMore || nextByte != 0:
			// Buffered reads may extend beyond the page shown to the caller.
			ending = "unknown"
		case lineNo == 0:
			ending = "empty"
		}
		metadata = "\n[read_file metadata: final_newline=" + ending + "]\n"
	}
	if lineNo == 0 {
		return "(empty file)" + metadata, nil
	}
	if len(collected) == 0 {
		return fmt.Sprintf("(offset %d is past EOF — file has %d lines)", offset, lineNo) + metadata, nil
	}

	maxShown := offset + len(collected)
	w := len(fmt.Sprint(maxShown))

	var b strings.Builder
	for i, line := range collected {
		fmt.Fprintf(&b, "%*d→%s\n", w, offset+i+1, line)
	}
	b.WriteString(metadata)
	if nextByte != 0 {
		fmt.Fprintf(&b, "\n[line truncated; pass offset=%d and line_byte_offset=%d to continue this line]\n", maxShown-1, nextByte)
	} else if hasMore {
		fmt.Fprintf(&b, "\n[more lines below; pass offset=%d to continue]\n", offset+len(collected))
	}
	return b.String(), nil
}

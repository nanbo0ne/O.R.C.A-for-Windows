package builtin

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"

	"golang.org/x/text/encoding"
	"golang.org/x/text/transform"

	fileenc "github.com/nanbo0ne/O.R.C.A-for-Windows/internal/fileutil/encoding"
	"github.com/nanbo0ne/O.R.C.A-for-Windows/internal/proc"
	"github.com/nanbo0ne/O.R.C.A-for-Windows/internal/tool"
)

const (
	grepMaxMatches = 200
	grepMaxBytes   = 4 << 20
	grepErrorBytes = 64 << 10
)

func init() { tool.RegisterBuiltin(grepTool{}) }

// grepTool searches files by regex. workDir, when non-empty, is the directory a
// relative path resolves against (see resolveIn). rg, when non-empty, is a
// ripgrep binary the search delegates to instead of the native Go scanner.
type grepTool struct {
	workDir string
	rg      string
}

func (grepTool) Name() string { return "grep" }

func (g grepTool) Description() string {
	if g.rg != "" {
		return "Search for a regular expression in a file, or recursively under a directory — ripgrep-backed, so it honors .gitignore. Returns matching lines as path:line:text, up to 200 per page. Continue with the returned offset on unchanged files."
	}
	return "Search for a regular expression in a file, or recursively under a directory (skips hidden files and files matched by .gitignore). Returns matching lines as path:line:text, up to 200 per page. Continue with the returned offset on unchanged files."
}

func (grepTool) Schema() json.RawMessage {
	return json.RawMessage(`{"type":"object","properties":{"pattern":{"type":"string","description":"Regular expression (RE2 syntax)"},"offset":{"type":"integer","minimum":0,"maximum":1073741824,"description":"Skip this many matching lines across all files."},"path":{"type":"string","description":"File or directory to search (default \".\")"}},"required":["pattern"]}`)
}

func (grepTool) ReadOnly() bool { return true }

func (g grepTool) Execute(ctx context.Context, args json.RawMessage) (string, error) {
	var p struct {
		Pattern string `json:"pattern"`
		Path    string `json:"path"`
		Offset  int    `json:"offset"`
	}
	if err := json.Unmarshal(args, &p); err != nil {
		return "", fmt.Errorf("invalid args: %w", err)
	}
	if p.Pattern == "" {
		return "", fmt.Errorf("pattern is required")
	}
	if p.Offset < 0 || p.Offset > 1<<30 {
		return "", fmt.Errorf("invalid grep offset")
	}
	if err := ctx.Err(); err != nil {
		return "", err
	}
	if p.Path == "" {
		p.Path = "."
	}
	p.Path = resolveIn(g.workDir, p.Path)
	if g.rg != "" {
		return g.runRipgrep(ctx, p.Pattern, p.Path, p.Offset)
	}
	re, err := regexp.Compile(p.Pattern)
	if err != nil {
		return "", fmt.Errorf("invalid pattern: %w", err)
	}

	out := grepResults{skip: p.Offset}

	// searchFile returns io.EOF as a sentinel once the cap is reached.
	searchFile := func(file string) error {
		f, err := os.Open(file)
		if err != nil {
			out.incomplete = true
			return nil // skip unreadable files
		}
		defer f.Close()

		// Peek the first 8 KiB to reject binaries cheaply without reading
		// the entire file into memory. Check BOM first (UTF-16 files have
		// 0x00 for ASCII), then NUL.
		peek := make([]byte, 8*1024)
		n, readErr := io.ReadFull(f, peek)
		if readErr != nil && readErr != io.EOF && readErr != io.ErrUnexpectedEOF {
			out.incomplete = true
			return nil
		}
		peek = peek[:n]

		bomKind := fileenc.DetectQuick(peek)
		if bomKind != fileenc.UTF16LE && bomKind != fileenc.UTF16BE && bomKind != fileenc.UTF8BOM {
			if bytes.IndexByte(peek, 0) >= 0 {
				if _, ok := fileenc.DetectUTF16NoBOM(peek); !ok {
					return nil // binary, skip
				}
			}
		}

		// A pull decoder stops with the scan, even on early quota exit.
		enc := detectFileSample(peek, readErr != nil)
		if enc == fileenc.UTF8BOM {
			peek = peek[3:] // align first-line byte offsets with read_file
		}
		return out.scan(ctx, decodedFileStream(peek, f, enc), file, re)
	}

	info, err := os.Stat(p.Path)
	if err != nil {
		return "", fmt.Errorf("grep %s: %w", p.Path, err)
	}

	if info.IsDir() {
		ig := newWalkIgnorer(p.Path)
		err = filepath.WalkDir(p.Path, func(path string, d os.DirEntry, err error) error {
			if ctx.Err() != nil {
				return ctx.Err() // abort promptly on cancel — a huge tree is interruptible
			}
			if err != nil {
				out.incomplete = true
				return nil
			}
			if d.IsDir() {
				if ig.skip(path, d.Name(), true) {
					return filepath.SkipDir
				}
				ig.enter(path)
				return nil
			}
			if ig.skip(path, d.Name(), false) {
				return nil
			}
			err = searchFile(path)
			if err == io.EOF {
				return filepath.SkipAll
			}
			return err
		})
	} else {
		err = searchFile(p.Path)
	}
	if err != nil && err != io.EOF {
		return "", err
	}
	return out.text(), nil
}

// Both engines use the same output budget. ripgrep supplies matching records
// (nil re); the native engine also needs to count nonmatching lines.
type grepResults struct {
	body          strings.Builder
	skip, skipped int
	count         int
	stop          string
	incomplete    bool
	oversized     bool
}

func (g *grepResults) scan(ctx context.Context, src io.Reader, file string, re *regexp.Regexp) error {
	r := bufio.NewReaderSize(src, 64<<10)
	var pending []byte
	lineNo, column := 0, 0
	for {
		if err := ctx.Err(); err != nil {
			return err
		}
		if len(pending) == 0 {
			if re == nil {
				var err error
				file, lineNo, column, err = readGrepHeader(r)
				if err != nil {
					g.incomplete = g.incomplete || err != io.EOF
					return nil
				}
			} else {
				lineNo++
			}
		}
		part, more, err := readTextPart(r)
		if err == io.EOF && len(pending) == 0 {
			if re == nil {
				g.incomplete = true // header without a body
			}
			return nil
		}
		if err != nil && err != io.EOF {
			g.incomplete = true
			return nil
		}
		oversized := len(pending)+len(part) > readFileLineBytes
		if !oversized && more {
			pending = append(pending, part...)
			continue
		}
		line := part
		if oversized {
			tail := &grepLineTail{ctx: ctx, r: r, part: part, more: more}
			column, err = tail.matchColumn(pending, re, column)
			pending = pending[:0]
			if err != nil {
				if ctx.Err() != nil {
					return ctx.Err()
				}
				g.incomplete = true
				return nil
			}
			if column == 0 {
				continue
			}
		} else {
			if len(pending) != 0 {
				line = append(pending, part...)
				pending = line[:0]
			}
			if re != nil {
				if bytes.IndexByte(line, 0) >= 0 {
					return nil
				}
				if !re.Match(line) {
					continue
				}
			}
		}
		if g.skipped < g.skip {
			g.skipped++
			continue
		}
		if g.count == grepMaxMatches {
			g.stop = fmt.Sprintf("%d matches", grepMaxMatches)
			return io.EOF
		}
		prefix := fmt.Sprintf("%s:%d:", file, lineNo)
		if oversized {
			args, _ := json.Marshal(map[string]any{
				"path": file, "offset": lineNo - 1, "line_byte_offset": column - 1, "limit": 1,
			})
			line = append([]byte("[line over 1 MiB] read_file "), args...)
		}
		if g.body.Len()+len(prefix)+len(line)+1 > grepMaxBytes {
			g.stop = "4 MiB"
			return io.EOF
		}
		if g.count > 0 {
			g.body.WriteByte('\n')
		}
		g.body.WriteString(prefix)
		g.body.Write(line)
		g.oversized = g.oversized || oversized
		g.count++
	}
}

func (g *grepResults) text() string {
	if g.stop != "" {
		fmt.Fprintf(&g.body, "\n... (truncated at %s; pass offset=%d to continue, or narrow the pattern or path)", g.stop, g.skipped+g.count)
	}
	if g.oversized {
		g.body.WriteString("\n[grep incomplete: skipped lines over 1 MiB have read_file locations above; use line_byte_offset=0 for the full line or a different encoding]")
	}
	if g.incomplete {
		g.body.WriteString("\n[grep incomplete: a read failed; narrow the path and check access]")
	}
	if g.body.Len() == 0 {
		return "(no matches)"
	}
	return g.body.String()
}

// grepLineTail exposes only the rest of one decoded line to regexp. Preserve
// read errors because FindReaderIndex treats a reader error as end of input.
type grepLineTail struct {
	ctx  context.Context
	r    *bufio.Reader
	part []byte
	more bool
	err  error
}

// Keep ripgrep's one-based byte column, or find the first native match
// across fragment boundaries. A prefix match can leave unread fragments.
func (s *grepLineTail) matchColumn(prefix []byte, re *regexp.Regexp, column int) (int, error) {
	stream := io.MultiReader(bytes.NewReader(prefix), s)
	if re != nil {
		match := re.FindReaderIndex(bufio.NewReader(stream))
		column = 0
		if match != nil {
			column = match[0] + 1
		}
	} else if column > 1 {
		// ripgrep may report a raw GBK byte column. Only reuse a valid
		// UTF-8 prefix; otherwise follow read_file's decoded line pages.
		before := io.LimitReader(stream, int64(column-1))
		n, err := io.Copy(io.Discard, transform.NewReader(before, encoding.UTF8Validator))
		if err != nil || n != int64(column-1) {
			column = 1
		}
	}
	_, err := io.Copy(io.Discard, s)
	return column, err
}

func (s *grepLineTail) Read(p []byte) (int, error) {
	if s.err != nil {
		return 0, s.err
	}
	if len(s.part) == 0 && s.more {
		if err := s.ctx.Err(); err != nil {
			return 0, err
		}
		s.part, s.more, s.err = readTextPart(s.r)
		if s.err != nil {
			return 0, s.err
		}
	}
	if len(s.part) == 0 {
		return 0, io.EOF
	}
	n := copy(p, s.part)
	s.part = s.part[n:]
	return n, nil
}

// --null separates the filename from the two one-based numeric fields.
// ReadSlice bounds malformed headers and avoids guessing at drive letters
// or colons in a path or match.
func readGrepHeader(r *bufio.Reader) (string, int, int, error) {
	path, err := r.ReadSlice(0)
	if err == io.EOF && len(path) == 0 {
		return "", 0, 0, io.EOF
	}
	if err != nil || len(path) < 2 {
		return "", 0, 0, io.ErrUnexpectedEOF
	}
	file := string(path[:len(path)-1])
	var fields [2]int
	for i := range fields {
		raw, err := r.ReadSlice(':')
		if err != nil {
			return "", 0, 0, io.ErrUnexpectedEOF
		}
		n, err := strconv.Atoi(string(raw[:len(raw)-1]))
		if err != nil || n < 1 {
			return "", 0, 0, io.ErrUnexpectedEOF
		}
		fields[i] = n
	}
	return file, fields[0], fields[1], nil
}

type grepDiagnostics []byte

func (d *grepDiagnostics) Write(p []byte) (int, error) {
	n := min(len(p), grepErrorBytes+1-len(*d))
	*d = append(*d, p[:n]...)
	return len(p), nil
}

// Request the first matching byte column so even a very long match record
// can be recovered with read_file. Normal rows still use path:line:text.
func (g grepTool) runRipgrep(ctx context.Context, pattern, path string, offset int) (string, error) {
	cmd := exec.CommandContext(ctx, g.rg,
		"--no-heading", "--line-number", "--column", "--null", "--with-filename", "--color", "never",
		"--sort", "path", "--regexp", pattern, "--", path)
	proc.HideWindow(cmd)
	stdout, err := cmd.StdoutPipe()
	if err != nil {
		return "", err
	}
	var stderr grepDiagnostics
	cmd.Stderr = &stderr
	if err := cmd.Start(); err != nil {
		return "", fmt.Errorf("ripgrep: %w", err)
	}

	out := grepResults{skip: offset}
	if err := out.scan(ctx, stdout, "", nil); err != nil || out.incomplete {
		_ = cmd.Process.Kill()
	}
	_, _ = io.Copy(io.Discard, stdout) // drain to EOF so Wait neither blocks nor races the reader
	waitErr := cmd.Wait()
	if err := ctx.Err(); err != nil {
		return "", err
	}

	if out.count == 0 && out.stop == "" {
		// ripgrep exits 1 with no output for "no matches"; a real failure (bad
		// pattern, unreadable path) writes a message to stderr.
		if len(stderr) > grepErrorBytes {
			return "", fmt.Errorf("ripgrep: %s\n[diagnostics truncated at 64 KiB]", strings.ToValidUTF8(string(stderr[:grepErrorBytes]), "\uFFFD"))
		}
		if msg := strings.TrimSpace(string(stderr)); msg != "" {
			return "", fmt.Errorf("ripgrep: %s", msg)
		}
	}
	if waitErr != nil && out.stop == "" && (cmd.ProcessState == nil || cmd.ProcessState.ExitCode() != 1) {
		out.incomplete = true
	}
	return out.text(), nil
}

// SearchSpec configures the grep tool's engine. A non-empty RgPath makes grep
// delegate to that ripgrep binary; empty uses the native Go scanner.
type SearchSpec struct {
	RgPath string
}

// ResolveSearch picks the grep engine from config. "native" forces the Go
// scanner; "rg" requires ripgrep (warns and falls back to native if absent);
// "auto"/"" uses ripgrep when found, else native. rgPath overrides the PATH
// lookup. warn (may be nil) receives the fall-back notice for engine="rg".
func ResolveSearch(engine, rgPath string, warn io.Writer) SearchSpec {
	find := func() string {
		if rgPath != "" {
			if fi, err := os.Stat(rgPath); err == nil && !fi.IsDir() {
				return rgPath
			}
			return ""
		}
		if p, err := exec.LookPath("rg"); err == nil {
			return p
		}
		return ""
	}
	switch strings.ToLower(strings.TrimSpace(engine)) {
	case "native":
		return SearchSpec{}
	case "rg":
		if p := find(); p != "" {
			return SearchSpec{RgPath: p}
		}
		if warn != nil {
			fmt.Fprintln(warn, `warning: [tools.search] engine="rg" but ripgrep (rg) was not found; using the native search engine`)
		}
		return SearchSpec{}
	default: // "auto", ""
		return SearchSpec{RgPath: find()}
	}
}

// ConfineSearch returns the grep built-in bound to a resolved search engine,
// overriding the native instance registered at init.
func ConfineSearch(spec SearchSpec) tool.Tool {
	return grepTool{rg: spec.RgPath}
}

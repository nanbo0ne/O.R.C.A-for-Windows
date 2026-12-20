package builtin

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strings"
	"testing"
	"testing/iotest"
	"unicode/utf8"

	"golang.org/x/text/encoding/unicode"
)

func TestUpstreamFetchBounds(t *testing.T) {
	fetch := func(raw, kind string) (string, int) {
		t.Helper()
		r := strings.NewReader(raw)
		resp := &http.Response{Status: "200 OK", Header: http.Header{"Content-Type": []string{kind}}, Body: io.NopCloser(r)}
		out, err := webFetchText(resp)
		if err != nil {
			t.Fatal(err)
		}
		return out, r.Len()
	}
	exact := strings.Repeat("x", webFetchMaxRead)
	if out, _ := fetch(exact, "text/plain"); !strings.HasSuffix(out, exact) || strings.Contains(out, "truncated") {
		t.Fatal("exact cap incorrectly marked partial")
	}
	out, rest := fetch(exact[:webFetchMaxRead-1]+"\u4e2dmore", "text/plain")
	if !utf8.ValidString(out) || !strings.Contains(out, "response truncated") || rest != 5 || strings.Contains(out, "more\n") {
		t.Fatalf("split UTF-8 or unbounded read: %d unread bytes", rest)
	}
	for _, tag := range []string{"<script>", "<style>", "<!--"} {
		html := "<html><p>visible</p>" + tag + "hidden" + exact
		out, _ = fetch(html, "text/html")
		if !strings.Contains(out, "visible") || strings.Contains(out, "hidden") || !strings.Contains(out, "truncated") {
			t.Fatalf("cut inside %s leaked hidden text or lost warning", tag)
		}
	}
	if out, _ := fetch(strings.Repeat(" ", webFetchMaxRead+1), "text/plain"); !strings.Contains(out, "empty body") || !strings.Contains(out, "truncated") {
		t.Fatal("empty reduction hid an upstream cutoff")
	}
}

func TestUpstreamReadFileLineContinuation(t *testing.T) {
	dir := t.TempDir()
	name := filepath.Join(dir, "long.txt")
	const glyph = "\u4e2d"
	long := strings.Repeat(glyph, readFileLineBytes/len(glyph)+111)
	if err := os.WriteFile(name, []byte("head\n"+long+"\r\nend"), 0600); err != nil {
		t.Fatal(err)
	}
	read := func(offset int) (string, error) {
		return (readFile{}).Execute(t.Context(), argsJSON(t, map[string]any{"path": name, "offset": 1, "line_byte_offset": offset}))
	}
	first, err := read(0)
	n := readFileLineBytes - readFileLineBytes%len(glyph)
	if err != nil || !strings.HasPrefix(first, "2\u2192"+long[:n]+"\n") || !strings.Contains(first, fmt.Sprintf("offset=1 and line_byte_offset=%d", n)) {
		t.Fatalf("oversized line not paged in UTF-8: %v (%d bytes)", err, len(first))
	}
	last, err := read(n)
	if err != nil || last != "2\u2192"+long[n:]+"\n3\u2192end\n" {
		t.Fatalf("lost the rest of the line or following lines: %v, %d bytes", err, len(last))
	}
	for _, bad := range []int{-1, n + 1, len(long) + 1} {
		if _, err := read(bad); err == nil {
			t.Fatalf("accepted line_byte_offset %d", bad)
		}
	}
}

func TestUpstreamListingPages(t *testing.T) {
	dir := t.TempDir()
	for i := range listMaxEntries + 2 {
		if err := os.Mkdir(filepath.Join(dir, fmt.Sprintf("folder %04d", i)), 0700); err != nil {
			t.Fatal(err)
		}
	}
	ls := listDir{workDir: dir}
	cursor := fmt.Sprintf("folder %04d", listMaxEntries-1)
	for _, recursive := range []bool{true, false} {
		args := map[string]any{"path": ".", "recursive": recursive}
		first := runTool(t, ls, args)
		if !strings.HasSuffix(first, fmt.Sprintf("pass after=%q to continue)", cursor)) ||
			strings.Count(first, "\n") != listMaxEntries {
			t.Fatal("incorrect first listing page")
		}
		args["after"] = cursor
		second := runTool(t, ls, args)
		if second != fmt.Sprintf("folder %04d/\nfolder %04d/\n", listMaxEntries, listMaxEntries+1) {
			t.Fatalf("bad ls page: %q", second)
		}
		args["after"] = "absent"
		raw, _ := json.Marshal(args)
		if _, err := ls.Execute(t.Context(), raw); err == nil {
			t.Fatal("missing cursor silently accepted")
		}
		canceled, stop := context.WithCancel(t.Context())
		stop()
		if _, err := ls.Execute(canceled, raw); !errors.Is(err, context.Canceled) {
			t.Fatalf("cancel: %v", err)
		}
	}
}

func TestUpstreamReadWindowBudget(t *testing.T) {
	line := strings.Repeat("x", readFileLineBytes-1) + "\n"
	raw := strings.Repeat(line, 6)
	out, err := (readFile{}).scan(strings.NewReader(raw), 0, 1<<30)
	if err != nil || len(out) > readFilePageBytes+128 || !strings.Contains(out, "pass offset=3") {
		t.Fatalf("large window did not stop at a complete line: %d, %v", len(out), err)
	}
	raw = strings.Repeat("y", 64<<10)
	out, err = (readFile{}).scan(strings.NewReader(raw), 0, 3)
	if err != nil || out != "1\u2192"+raw+"\n" {
		t.Fatal("unterminated line at the buffer boundary lost or duplicated")
	}
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	if _, err := (readFile{}).scanPage(ctx, strings.NewReader(raw), 0, 3, 0); !errors.Is(err, context.Canceled) {
		t.Fatal("canceled scan returned data")
	}
}

func TestUpstreamPartialReadAndCRLF(t *testing.T) {
	broken := func() io.Reader {
		return io.MultiReader(strings.NewReader("first\npartial"), iotest.ErrReader(io.ErrUnexpectedEOF))
	}
	if _, err := (readFile{}).scan(broken(), 0, 3); !errors.Is(err, io.ErrUnexpectedEOF) {
		t.Fatalf("lost source read error: %v", err)
	}
	var g grepResults
	if err := g.scan(t.Context(), broken(), "file", regexp.MustCompile(".")); err != nil {
		t.Fatal(err)
	}
	if out := g.text(); !strings.Contains(out, "first") || !strings.Contains(out, "incomplete") || strings.Contains(out, "partial") {
		t.Fatalf("misleading partial grep: %q", out)
	}
	line := strings.Repeat("x", (64<<10)-1)
	src := strings.NewReader(line + "\r\nsecond\r\n")
	out, err := (readFile{}).scan(src, 0, 2)
	if err != nil || out != "1\u2192"+line+"\n2\u2192second\n" {
		t.Fatal("CRLF was split at the reader boundary")
	}
}

func TestUpstreamUTF16Streaming(t *testing.T) {
	raw := strings.Repeat("line \U0001F30F\n", 100000)
	for _, order := range []unicode.Endianness{unicode.LittleEndian, unicode.BigEndian} {
		encoded, err := unicode.UTF16(order, unicode.UseBOM).NewEncoder().Bytes([]byte(raw))
		if err != nil {
			t.Fatal(err)
		}
		// Deliberately split a surrogate pair between readers.
		head := encoded[:14]
		rest := bytes.NewReader(encoded[14:])
		src := decodedFileStream(head, rest, detectFileSample(head, false))
		out, err := (readFile{}).scan(src, 0, 1)
		if err != nil || !strings.Contains(out, "1\u2192line \U0001F30F") || rest.Len() < len(encoded)/2 {
			t.Fatalf("UTF-16 read drained input or broke a character: %q, %v", out, err)
		}
	}
}

func TestUpstreamGrepQuotas(t *testing.T) {
	for _, count := range []int{grepMaxMatches, grepMaxMatches + 1} {
		var g grepResults
		err := g.scan(t.Context(), strings.NewReader(strings.Repeat("file\x001:1:hit\n", count)), "", nil)
		out := g.text()
		if (err == io.EOF) != (count > grepMaxMatches) || strings.Count(out, "hit") != grepMaxMatches ||
			strings.Contains(out, "narrow") != (count > grepMaxMatches) {
			t.Fatalf("incorrect quota at %d", count)
		}
	}
	var g grepResults
	long := strings.Repeat("x", 900<<10) + "match\n"
	err := g.scan(t.Context(), strings.NewReader(strings.Repeat(long, 6)), "file", regexp.MustCompile("match"))
	if err != io.EOF || g.count != 4 || g.body.Len() > grepMaxBytes || !strings.Contains(g.text(), "4 MiB") {
		t.Fatal("grep did not enforce its independent byte budget")
	}
	var stderr grepDiagnostics
	input := bytes.Repeat([]byte("!"), grepErrorBytes*2)
	if n, err := stderr.Write(input); n != len(input) || err != nil || len(stderr) != grepErrorBytes+1 {
		t.Fatal("diagnostics must drain input but keep only the bounded prefix and sentinel")
	}
}

func TestUpstreamGrepPages(t *testing.T) {
	root := t.TempDir()
	for _, name := range []string{"b.txt", "a.txt"} {
		if err := os.WriteFile(filepath.Join(root, name), []byte(strings.Repeat("ignore\nhit\n", 109)), 0600); err != nil {
			t.Fatal(err)
		}
	}
	engines := []grepTool{{}}
	if path, err := exec.LookPath("rg"); err == nil {
		engines = append(engines, grepTool{rg: path})
	}
	for _, engine := range engines {
		args := map[string]any{"path": root, "pattern": "hit"}
		first := runTool(t, engine, args)
		if !strings.Contains(first, "pass offset=200") {
			t.Fatalf("missing grep cursor: %q", first)
		}
		args["offset"] = 200
		next := runTool(t, engine, args)
		lines := append(strings.Split(first, "\n")[:200], strings.Split(next, "\n")...)
		if len(lines) != 218 {
			t.Fatalf("expected 218 matches, got %d", len(lines))
		}
		for i, line := range lines {
			want := fmt.Sprintf("%c.txt:%d:hit", 'a'+i/109, 2*(i%109+1))
			if !strings.HasSuffix(line, want) {
				t.Fatalf("match %d: %q, want %s", i, line, want)
			}
		}
	}
}

func TestUpstreamGrepOversizedLine(t *testing.T) {
	file := filepath.Join(t.TempDir(), "huge.txt")
	raw := "needle " + strings.Repeat("x", readFileLineBytes) + "\nneedle after\n"
	if err := os.WriteFile(file, []byte(raw), 0600); err != nil {
		t.Fatal(err)
	}
	engines := []grepTool{{}}
	if path, err := exec.LookPath("rg"); err == nil {
		engines = append(engines, grepTool{rg: path})
	}
	for _, engine := range engines {
		out := runTool(t, engine, map[string]any{"path": file, "pattern": "needle"})
		if !strings.Contains(out, ":2:needle after") || !strings.Contains(out, "skipped lines") || strings.Contains(out, "no matches") {
			t.Fatalf("grep lost a later hit or mislabeled a partial scan: %d bytes", len(out))
		}
	}
}

func TestUpstreamGlobQuota(t *testing.T) {
	var g globResults
	for i := globMaxResults; i > 0; i-- {
		if !g.add(fmt.Sprintf("%04d.go", i)) {
			t.Fatalf("cut too early at %d", i)
		}
	}
	if out := g.text(); !strings.HasPrefix(out, "0001.go\n") || strings.Contains(out, "truncated") {
		t.Fatal("exact cap or stable order")
	}
	if g.add("additional.go") || !strings.Contains(g.text(), "narrow the directory") {
		t.Fatal("missing guidance for partial glob")
	}
	var huge globResults
	if huge.add(strings.Repeat("x", globMaxBytes+1)) || !strings.Contains(huge.text(), "truncated") {
		t.Fatal("missing glob byte budget")
	}
}

func TestUpstreamGlobDirectoryWindow(t *testing.T) {
	dir := t.TempDir()
	for i := globMaxResults + 5; i > 0; i-- {
		path := filepath.Join(dir, fmt.Sprintf("%04d.txt", i))
		if err := os.WriteFile(path, nil, 0600); err != nil {
			t.Fatal(err)
		}
	}
	for _, pattern := range []string{"*.txt", "**/*.txt"} {
		out := runTool(t, globTool{workDir: dir}, map[string]any{"pattern": pattern})
		lines := strings.Split(out, "\n")
		if len(lines) != globMaxResults+1 || filepath.Base(lines[0]) != "0001.txt" ||
			filepath.Base(lines[globMaxResults-1]) != "1000.txt" || !strings.Contains(lines[globMaxResults], "narrow") {
			t.Fatalf("incorrect lexical window for %q (%d lines)", pattern, len(lines))
		}
		var cursor string
		_, tail, _ := strings.Cut(lines[globMaxResults], "pass after=")
		raw, _, _ := strings.Cut(tail, " to continue, or ")
		if err := json.Unmarshal([]byte(raw), &cursor); err != nil || filepath.Base(cursor) != "1000.txt" {
			t.Fatalf("bad cursor for %q: %q", pattern, raw)
		}
		next := runTool(t, globTool{workDir: dir}, map[string]any{"pattern": pattern, "after": cursor})
		if rows := strings.Split(next, "\n"); len(rows) != 5 || filepath.Base(rows[0]) != "1001.txt" || filepath.Base(rows[4]) != "1005.txt" {
			t.Fatalf("bad second page %q: %q", pattern, next)
		}
		bad, _ := json.Marshal(map[string]any{"pattern": pattern, "after": cursor + ".stale"})
		if _, err := (globTool{workDir: dir}).Execute(t.Context(), bad); err == nil {
			t.Fatal("missing cursor silently accepted")
		}
	}
}

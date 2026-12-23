package builtin

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strings"
	"testing"
	"testing/iotest"

	"golang.org/x/text/encoding/simplifiedchinese"
	"golang.org/x/text/encoding/unicode"
)

func TestGlobMultipleRecursiveSegments(t *testing.T) {
	root := t.TempDir()
	for _, name := range []string{
		"src/a.go", "src/one/b.go", "src/one/two/c.go", "lib/src/one/two/three/d.go",
		"lib/src/one/src/test/e.go", "lib/src/one/test/inner/f.go", "other/g.go", "src/not-go.txt",
	} {
		path := filepath.Join(root, name)
		if err := os.MkdirAll(filepath.Dir(path), 0700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, nil, 0600); err != nil {
			t.Fatal(err)
		}
	}
	for _, tc := range []struct{ pattern, want string }{
		{"**/src/**/*.go", "abcdef"}, {"**/src/**/**/test/**/?.go", "ef"},
		{"**/src/**/test/*.go", "e"}, {"**/src/*/*.go", "be"}, {"**/src/*.go", "a"},
		{"src/*/*.go", "b"},
	} {
		got := runTool(t, globTool{workDir: root}, map[string]any{"pattern": tc.pattern})
		paths := strings.Split(got, "\n")
		if len(paths) != len(tc.want) {
			t.Fatalf("%s returned %v", tc.pattern, paths)
		}
		for _, letter := range tc.want {
			if !strings.Contains(got, string(os.PathSeparator)+string(letter)+".go") {
				t.Fatalf("%s missed %c.go", tc.pattern, letter)
			}
		}
	}
}

func TestGlobRecursiveReadFailure(t *testing.T) {
	root := t.TempDir()
	first := filepath.Join(root, "a.log")
	if err := os.WriteFile(first, nil, 0600); err != nil {
		t.Fatal(err)
	}
	denied := filepath.Join(root, "locked")
	if err := os.Mkdir(denied, 0700); err != nil {
		t.Fatal(err)
	}
	// Simulate WalkDir's second callback for a directory whose entries
	// cannot be listed. No ACL changes, even on Windows or under root.
	for _, after := range []string{"", first} {
		results := globResults{after: after}
		visit := results.visit(t.Context(), root, "*.log")
		failure := &os.PathError{Op: "readdir", Path: denied, Err: os.ErrPermission}
		err := filepath.WalkDir(root, func(path string, d os.DirEntry, err error) error {
			if err := visit(path, d, err); err != nil {
				return err
			}
			if path == denied {
				return visit(path, d, failure)
			}
			return nil
		})
		if !errors.Is(err, os.ErrPermission) || results.after != "" {
			t.Fatalf("walk after %q silently returned a partial page: %v", after, err)
		}
	}
}

func TestGrepOversizeReadFileRecovery(t *testing.T) {
	root := t.TempDir()
	t.Setenv("HOME", root)
	t.Setenv("USERPROFILE", root)
	t.Setenv("XDG_CONFIG_HOME", root)
	t.Setenv("RIPGREP_CONFIG_PATH", "")
	t.Chdir(root)
	file := filepath.Join(root, "part 02-\u65e5\u5fd7.jsonl")
	// A multibyte rune crosses the buffer boundary, and the first
	// oversized line is a nonmatch. There is exactly one large hit.
	pad := strings.Repeat("x", readFileLineBytes-1) + "\u754c" + strings.Repeat("y", readFileLineBytes)
	const hit = "ERR_413"
	data := strings.Repeat(hit+"\r\n", grepMaxMatches) + pad + "\r\n" + pad + hit + "\r\n" + hit + " after"
	if err := os.WriteFile(file, []byte(data), 0600); err != nil {
		t.Fatal(err)
	}
	for _, name := range []string{"native", "ripgrep"} {
		t.Run(name, func(t *testing.T) {
			g := grepTool{workDir: root}
			if name == "ripgrep" {
				rg, err := exec.LookPath("rg")
				if err != nil {
					t.Skip("ripgrep unavailable")
				}
				g.rg = rg
			}
			args := map[string]any{"path": root, "pattern": hit}
			first := runTool(t, g, args)
			if !strings.Contains(first, "pass offset=200") || strings.Contains(first, "read_file") {
				t.Fatal("first page must stop before the oversized hit")
			}
			args["offset"] = grepMaxMatches
			out := runTool(t, g, args)
			lines := strings.Split(out, "\n")
			if len(lines) != 3 || !strings.HasPrefix(lines[0], file+":202:") ||
				lines[1] != file+":203:"+hit+" after" || !strings.HasPrefix(lines[2], "[grep incomplete: ") ||
				!strings.HasSuffix(lines[2], "]") || len(out) > 4096 {
				t.Fatalf("missing location, next match or partial marker: %.600s", out)
			}
			_, raw, ok := strings.Cut(lines[0], "read_file ")
			var loc struct {
				Path   string `json:"path"`
				Offset int    `json:"offset"`
				Byte   int    `json:"line_byte_offset"`
				Limit  int    `json:"limit"`
			}
			if !ok || json.Unmarshal([]byte(raw), &loc) != nil || loc.Path != file ||
				loc.Offset != 201 || loc.Byte != len(pad) || loc.Limit != 1 {
				t.Fatalf("invalid read_file arguments: %q", raw)
			}
			page, err := (readFile{workDir: root}).Execute(t.Context(), json.RawMessage(raw))
			if err != nil || !strings.HasPrefix(page, "202\u2192"+hit+"\n") || strings.Contains(page, "after") {
				t.Fatalf("read_file could not recover match: %.120s, %v", page, err)
			}
			args["offset"] = grepMaxMatches + 1
			if next := runTool(t, g, args); next != lines[1] {
				t.Fatalf("oversized hit not counted exactly once: %.300s", next)
			}
		})
	}
}

func TestGrepOversizeNativeBoundaries(t *testing.T) {
	pad := strings.Repeat("x", readFileLineBytes-1)
	for _, tc := range []struct {
		pattern string
		input   string
		want    int
	}{
		{"^x+", pad + "abc\r\nother", 0},
		{"abc$", pad + "abc\r\nother", len(pad)},
		{"abc$", pad + "abc", len(pad)},
		{"abc$", pad + "abc-more", -1},
		{"abc.other", pad + "abc\nother", -1},
	} {
		var g grepResults
		err := g.scan(t.Context(), strings.NewReader(tc.input), "log", regexp.MustCompile(tc.pattern))
		out := g.text()
		if err != nil || tc.want < 0 && out != "(no matches)" ||
			tc.want >= 0 && !strings.Contains(out, fmt.Sprintf(`"line_byte_offset":%d`, tc.want)) {
			t.Fatalf("pattern %q: %.250s, %v", tc.pattern, out, err)
		}
	}
	var g grepResults
	src := io.MultiReader(strings.NewReader("match"+strings.Repeat("x", 2*readFileLineBytes)), iotest.ErrReader(io.ErrUnexpectedEOF))
	if err := g.scan(t.Context(), src, "log", regexp.MustCompile("^match")); err != nil {
		t.Fatal(err)
	}
	if out := g.text(); !strings.Contains(out, "a read failed") || strings.Contains(out, "read_file") {
		t.Fatalf("partial source published as a complete match: %.300s", out)
	}
}

func TestGrepOversizeDecodedFirstLine(t *testing.T) {
	root := t.TempDir()
	t.Setenv("RIPGREP_CONFIG_PATH", "")
	path := filepath.Join(root, "events.log")
	text := strings.Repeat("\u754c", readFileLineBytes/3+1) + "needle:needle"
	wide, err := unicode.UTF16(unicode.LittleEndian, unicode.UseBOM).NewEncoder().Bytes([]byte(text))
	if err != nil {
		t.Fatal(err)
	}
	for encoding, data := range map[string][]byte{"utf8bom": []byte("\uFEFF" + text), "utf16le": wide} {
		if err := os.WriteFile(path, data, 0600); err != nil {
			t.Fatal(err)
		}
		engines := []grepTool{{}}
		if rg, err := exec.LookPath("rg"); err == nil {
			engines = append(engines, grepTool{rg: rg})
		}
		for _, g := range engines {
			out := runTool(t, g, map[string]any{"path": path, "pattern": "needle"})
			first, _, _ := strings.Cut(out, "\n")
			_, args, _ := strings.Cut(first, "read_file ")
			page, err := (readFile{}).Execute(t.Context(), json.RawMessage(args))
			if err != nil || page != "1\u2192needle:needle\n" || strings.Count(out, "read_file {") != 1 {
				t.Errorf("%s (rg=%t): wrong byte offset or duplicated match: %.100s, %v", encoding, g.rg != "", page, err)
			}
		}
	}
}

type cancelGrepTail struct {
	io.Reader
	cancel context.CancelFunc
}

func (r cancelGrepTail) Read(p []byte) (int, error) {
	r.cancel()
	return r.Reader.Read(p)
}

func TestGrepOversizeCancellation(t *testing.T) {
	for _, pattern := range []string{"^x", "missing"} {
		ctx, cancel := context.WithCancel(t.Context())
		unread := strings.NewReader(strings.Repeat("x", readFileLineBytes))
		src := io.MultiReader(strings.NewReader(strings.Repeat("x", readFileLineBytes+(64<<10))), cancelGrepTail{unread, cancel})
		var g grepResults
		err := g.scan(ctx, src, "log", regexp.MustCompile(pattern))
		cancel()
		if !errors.Is(err, context.Canceled) || unread.Len() == 0 || g.count != 0 {
			t.Fatalf("%s: drained or returned cancelled row: err=%v, unread=%d, rows=%d", pattern, err, unread.Len(), g.count)
		}
	}
}

func TestGrepLegacyAfterASCIIPrefix(t *testing.T) {
	path := filepath.Join(t.TempDir(), "legacy.txt")
	pad := strings.Repeat("a", 9000) + strings.Repeat("\u4e2d", 530000)
	raw, err := simplifiedchinese.GB18030.NewEncoder().Bytes([]byte(pad + "RIGHT_HERE"))
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, raw, 0600); err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct {
		pattern string
		offset  int
	}{{"RIGHT_HERE", len(pad)}, {"\u4e2d", 9000}} {
		out := runTool(t, grepTool{}, map[string]any{"path": path, "pattern": tc.pattern})
		first, _, _ := strings.Cut(out, "\n")
		_, args, ok := strings.Cut(first, "read_file ")
		if !ok || !strings.Contains(args, fmt.Sprintf(`"line_byte_offset":%d`, tc.offset)) {
			t.Fatalf("missing or wrong decoded coordinate: %.200q", first)
		}
		page, err := (readFile{}).Execute(t.Context(), json.RawMessage(args))
		if err != nil || !strings.HasPrefix(page, "1\u2192"+tc.pattern) {
			t.Fatalf("read_file mismatch: %.60q %v", page, err)
		}
	}
}

func TestGrepOversizeLegacyReadFile(t *testing.T) {
	t.Setenv("RIPGREP_CONFIG_PATH", "")
	path := filepath.Join(t.TempDir(), "legacy.log")
	pad := strings.Repeat("\u4e2d", readFileLineBytes/2+2)
	data, err := simplifiedchinese.GB18030.NewEncoder().Bytes([]byte(pad + "END_MARK"))
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, data, 0600); err != nil {
		t.Fatal(err)
	}
	engines := []grepTool{{}}
	if rg, err := exec.LookPath("rg"); err == nil {
		engines = append(engines, grepTool{rg: rg})
	}
	for _, g := range engines {
		out := runTool(t, g, map[string]any{"path": path, "pattern": "END_MARK"})
		first, _, _ := strings.Cut(out, "\n")
		_, raw, _ := strings.Cut(first, "read_file ")
		page, err := (readFile{}).Execute(t.Context(), json.RawMessage(raw))
		if err != nil {
			t.Fatalf("unusable location (rg=%t): %.300s, %v", g.rg != "", first, err)
		}
		if strings.Contains(page, "line truncated") {
			_, trailer, _ := strings.Cut(page, "line_byte_offset=")
			var offset int
			if _, err := fmt.Sscanf(trailer, "%d", &offset); err != nil {
				t.Fatal(err)
			}
			page = runTool(t, readFile{}, map[string]any{"path": path, "offset": 0, "line_byte_offset": offset, "limit": 1})
		}
		if !strings.HasSuffix(page, "END_MARK\n") {
			t.Fatalf("legacy match not recoverable (rg=%t)", g.rg != "")
		}
	}
}

func TestGrepRipgrepPartialRecords(t *testing.T) {
	const complete = "C:\\dir\\test.log\x007:2:a:b\n"
	for _, broken := range []string{
		"bad path", "file\x008:", "file\x008:0:bad\n", "file\x008:5:",
		"file\x008:5:" + strings.Repeat("x", 2*readFileLineBytes),
	} {
		var g grepResults
		src := io.MultiReader(strings.NewReader(complete+broken), iotest.ErrReader(io.ErrUnexpectedEOF))
		if err := g.scan(t.Context(), src, "", nil); err != nil {
			t.Fatal(err)
		}
		out := g.text()
		if g.count != 1 || !strings.HasPrefix(out, "C:\\dir\\test.log:7:a:b\n[grep incomplete: ") || strings.Contains(out, "read_file") {
			t.Fatalf("broken record published or hidden: %.250s", out)
		}
	}
}

package builtin

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"testing/iotest"
)

func TestReadFileIncludeFormat(t *testing.T) {
	r := readFile{workDir: t.TempDir()}
	var schema struct {
		Properties map[string]struct{ Type string }
		Required   []string
	}
	if err := json.Unmarshal(r.Schema(), &schema); err != nil {
		t.Fatal(err)
	}
	if schema.Properties["include_format"].Type != "boolean" || len(schema.Required) != 1 || schema.Required[0] != "path" {
		t.Fatalf("unexpected schema: %s", r.Schema())
	}
	for _, tc := range []struct{ name, data, body, ending string }{
		{"empty", "", "(empty file)", "empty"},
		{"bomOnly", "\xef\xbb\xbf", "(empty file)", "empty"},
		{"unterminated", "one\ntwo", "1\u2192one\n2\u2192two\n", "none"},
		{"mixed", "one\r\ntwo\n", "1\u2192one\n2\u2192two\n", "LF"},
		{"blankLast", "one\n\r\n", "1\u2192one\n2\u2192\n", "CRLF"},
		{"loneCR", "one\r", "1\u2192one\n", "CR"},
		{"utf16le", "\xff\xfe\x2d\x4e\r\x00\n\x00", "1\u2192\u4e2d\n", "CRLF"},
		{"utf16be", "\xfe\xff\x4e\x2d\x00\n", "1\u2192\u4e2d\n", "LF"},
		{"gb18030", "\xd6\xd0\xce\xc4\r\n", "1\u2192\u4e2d\u6587\n", "CRLF"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if err := os.WriteFile(filepath.Join(r.workDir, "sample.txt"), []byte(tc.data), 0600); err != nil {
				t.Fatal(err)
			}
			args := map[string]any{"path": "sample.txt"}
			if got := runTool(t, r, args); got != tc.body {
				t.Fatalf("default output: %q", got)
			}
			args["include_format"] = false
			if got := runTool(t, r, args); got != tc.body {
				t.Fatalf("disabled output: %q", got)
			}
			args["include_format"] = true
			want := tc.body + "\n[read_file metadata: final_newline=" + tc.ending + "]\n"
			if got := runTool(t, r, args); got != want {
				t.Fatalf("got %q, want %q", got, want)
			}
		})
	}
}

func TestReadFileIncludeFormatPaging(t *testing.T) {
	r := readFile{workDir: t.TempDir()}
	path := filepath.Join(r.workDir, "page.txt")
	if err := os.WriteFile(path, []byte("one\ntwo\r\n"), 0600); err != nil {
		t.Fatal(err)
	}
	args := map[string]any{"path": "page.txt", "limit": 1, "include_format": true}
	want := "1\u2192one\n\n[read_file metadata: final_newline=unknown]\n\n[more lines below; pass offset=1 to continue]\n"
	if got := runTool(t, r, args); got != want {
		t.Fatalf("first page: %q", got)
	}
	args["offset"] = 1
	if got := runTool(t, r, args); got != "2\u2192two\n\n[read_file metadata: final_newline=CRLF]\n" {
		t.Fatalf("last page: %q", got)
	}

	if err := os.WriteFile(path, []byte(strings.Repeat("x", readFileLineBytes)+"end\r\n"), 0600); err != nil {
		t.Fatal(err)
	}
	args["offset"] = 0
	got := runTool(t, r, args)
	if !strings.HasSuffix(got, "\n[read_file metadata: final_newline=unknown]\n\n[line truncated; pass offset=0 and line_byte_offset=1048576 to continue this line]\n") {
		t.Fatal("oversized line reported a newline or lost its continuation")
	}
	args["line_byte_offset"] = readFileLineBytes
	if got := runTool(t, r, args); got != "1\u2192end\n\n[read_file metadata: final_newline=CRLF]\n" {
		t.Fatalf("last fragment: %q", got)
	}
}

func TestReadFileIncludeFormatStreaming(t *testing.T) {
	r := readFile{}
	ctx := context.Background()
	prefix := "one\ntwo\n"
	head := prefix + strings.Repeat("x", readFileDetectSample-len(prefix))
	tailErr := errors.New("read beyond encoding sample")
	var sample textFileSample
	src, err := sample.stream(io.MultiReader(strings.NewReader(head), iotest.ErrReader(tailErr)))
	if err != nil {
		t.Fatal(err)
	}
	got, err := r.scanPageWithFormat(ctx, src, 0, 1, 0, true)
	if err != nil || !strings.Contains(got, "final_newline=unknown") {
		t.Fatalf("partial read: %q, %v", got, err)
	}
	src = io.MultiReader(strings.NewReader("one\n"), iotest.ErrReader(tailErr))
	if got, err := r.scanPageWithFormat(ctx, src, 0, 2, 0, true); !errors.Is(err, tailErr) || got != "" {
		t.Fatalf("read error mistaken for EOF: %q, %v", got, err)
	}
	src = strings.NewReader(strings.Repeat("x", (64<<10)-1) + "\r\n")
	if got, err := r.scanPageWithFormat(ctx, src, 0, 1, 0, true); err != nil || !strings.HasSuffix(got, "[read_file metadata: final_newline=CRLF]\n") {
		t.Fatalf("missed CRLF split between reads: %v", err)
	}
}

package hosttools

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"regexp"
	"runtime"
	"strings"
	"testing"
	"testing/iotest"
	"time"
	"unicode/utf8"

	"github.com/nanbo0ne/O.R.C.A-for-Windows/internal/tool/resultstore"
)

func TestUpstreamHostCommandCapture(t *testing.T) {
	const glyph = "\u4e2d"
	input := "BEGIN" + strings.Repeat(glyph, 2<<20) + "END"
	var w hostCommandCapture
	for start := 0; start < len(input); {
		end := min(start+7919, len(input))
		n, err := w.Write([]byte(input[start:end]))
		if err != nil || n != end-start || len(w.data) > hostCommandLimit {
			t.Fatalf("capture did not drain safely: %d, %v", n, err)
		}
		start = end
	}
	for _, b := range []byte("-tail!!") {
		_, _ = w.Write([]byte{b})
	}
	got := w.text()
	if !utf8.ValidString(got) || strings.Contains(got, "\uFFFD") ||
		!strings.HasPrefix(got, "BEGIN"+glyph) || !strings.HasSuffix(got, glyph+"END-tail!!") ||
		strings.Count(got, "host_command output truncated") != 1 || len(got) > hostCommandLimit+128 {
		t.Fatalf("unexpected bounded capture: %d bytes", len(got))
	}
	var exact hostCommandCapture
	_, _ = exact.Write([]byte(strings.Repeat("a", hostCommandLimit)))
	if out := exact.text(); len(out) != hostCommandLimit || strings.Contains(out, "truncated") {
		t.Fatal("exact-limit output was truncated")
	}
}

func TestUpstreamHostCommandFailureAndReplay(t *testing.T) {
	cmd := "printf 'BEGIN%065536dMIDDLE%05242880dEND' 0 0\nexit 7"
	shell := "auto"
	if runtime.GOOS == "windows" {
		shell = "powershell"
		cmd = "[Console]::Out.Write('BEGIN' + ('x' * 65536) + 'MIDDLE' + ('x' * 5242880) + 'END')\nexit 7"
	}
	args, _ := json.Marshal(map[string]string{"command": cmd, "shell": shell})
	ctx, cancel := context.WithTimeout(t.Context(), 30*time.Second)
	defer cancel()
	out, err := (hostCommand{workDir: t.TempDir()}).Execute(ctx, args)
	if err == nil || !strings.Contains(err.Error(), "exit_code=7") || len(out) > hostCommandLimit+128 ||
		!strings.HasPrefix(out, "BEGIN") || !strings.HasSuffix(out, "END") {
		t.Fatalf("command status or stream changed: %v, %d bytes", err, len(out))
	}
	s := resultstore.New()
	defer s.Close()
	preview, _ := s.Truncate("error: " + err.Error() + "\n" + out)
	match := regexp.MustCompile(`"ref":"(tr_[0-9a-f]{32})"`).FindStringSubmatch(preview)
	if len(match) != 2 || !strings.Contains(preview, "host_command output truncated") || strings.Contains(preview, "MIDDLE") {
		t.Fatal("preview did not distinguish collection from result truncation")
	}
	req, _ := json.Marshal(map[string]any{"ref": match[1], "search": "MIDDLE", "limit": 6})
	page, err := s.Tool().Execute(ctx, req)
	if err != nil || !strings.Contains(page, `"text":"MIDDLE"`) || !strings.Contains(page, `"partial":false`) {
		t.Fatalf("captured middle unavailable: %v", err)
	}
}

func TestUpstreamSearchSourceBounds(t *testing.T) {
	const html = `<li class="b_algo"><h2><a href="https://example.test">Example</a></h2><p>snippet</p></li>`
	source := searchSource{Parse: parseBingHTML}
	for _, extra := range []int{-1, 0, 1, 999} {
		r := strings.NewReader(html + strings.Repeat(" ", searchResponseLimit-len(html)+extra))
		rows, err := readSearchResults(r, source, 5)
		if err != nil || len(rows) != 1 || rows[0].Snippet != "snippet" || r.Len() != max(0, extra-1) {
			t.Fatalf("source bounds at %+d: %v, unread=%d", extra, err, r.Len())
		}
		b, _ := json.Marshal(rows)
		if strings.Contains(string(b), `"warning"`) != (extra > 0) {
			t.Fatal("partial response warning missing or on complete page")
		}
	}
	_, err := readSearchResults(strings.NewReader(strings.Repeat(" ", searchResponseLimit+1)), source, 5)
	if err == nil || !strings.Contains(err.Error(), "truncated") {
		t.Fatal("empty truncated search looked complete")
	}
	broken := io.MultiReader(strings.NewReader(html), iotest.ErrReader(io.ErrUnexpectedEOF))
	if _, err := readSearchResults(broken, source, 5); !errors.Is(err, io.ErrUnexpectedEOF) {
		t.Fatal("transport error was treated as successful results")
	}
}

func TestUpstreamPlainTextPaging(t *testing.T) {
	dir := t.TempDir()
	d := documentExtract{workDir: dir}
	read := func(ctx context.Context, offset, size int64) (string, error) {
		args, _ := json.Marshal(map[string]any{"path": "sample.txt", "offset_bytes": offset, "max_bytes": size})
		return d.Execute(ctx, args)
	}
	for _, suffix := range []string{"\u4e2dtext", "\r\ntext", "\U0001F30Fend"} {
		prefix := strings.Repeat("a", 1023)
		raw := prefix + suffix
		if err := os.WriteFile(filepath.Join(dir, "sample.txt"), []byte(raw), 0600); err != nil {
			t.Fatal(err)
		}
		first, err := read(t.Context(), 0, 1024)
		if err != nil || !strings.HasPrefix(first, prefix+"\n[") || !strings.Contains(first, "offset_bytes=1023") {
			t.Fatalf("wrong next offset for %q: %v", suffix, err)
		}
		last, err := read(t.Context(), 1023, 1024)
		if err != nil || last != strings.ReplaceAll(suffix, "\r\n", "\n") {
			t.Fatalf("continuation: %q, %v", last, err)
		}
		whole, err := read(t.Context(), 0, int64(len(raw)))
		if err != nil || whole != prefix+last {
			t.Fatal("exact-size page did not reconstruct source")
		}
	}
	for _, bad := range []int64{-1, 1024, 1 << 60} {
		if _, err := read(t.Context(), bad, 1024); err == nil {
			t.Fatalf("accepted bad offset %d", bad)
		}
	}
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	if _, err := read(ctx, 0, 1024); !errors.Is(err, context.Canceled) {
		t.Fatal("read despite cancellation")
	}
	gb := strings.Repeat("\xd6\xd0", 600)
	if err := os.WriteFile(filepath.Join(dir, "sample.txt"), []byte(gb), 0600); err != nil {
		t.Fatal(err)
	}
	if out, err := read(t.Context(), 0, 1024); err != nil || !strings.Contains(out, "read_file") || strings.Contains(out, "offset_bytes=") {
		t.Fatal("non-UTF-8 document advertised an unsafe byte continuation")
	}
	if err := os.WriteFile(filepath.Join(dir, "sample.txt"), []byte(strings.Repeat("x", plainTextPageLimit)+"TAIL"), 0600); err != nil {
		t.Fatal(err)
	}
	for _, size := range []int64{0, 1<<63 - 1} {
		out, err := read(t.Context(), 0, size)
		want := plainTextPageLimit
		if size == 0 {
			want = 1 << 20
		}
		if err != nil || len(out) > want+128 || !strings.Contains(out, fmt.Sprintf("offset_bytes=%d", want)) {
			t.Fatalf("unbounded or silent plain text cut: %d bytes, %v", len(out), err)
		}
	}
}

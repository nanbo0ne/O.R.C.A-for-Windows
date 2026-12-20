package resultstore

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"testing"
	"unicode/utf8"
)

func TestOffsetsAndLiteralSearch(t *testing.T) {
	s := New()
	defer s.Close()
	const glyph = "\U0001F30F"
	raw := "a" + glyph + glyph + glyph + strings.Repeat(".", inlineBytes) + ".*[literal]\nEND"
	ref := capture(t, s, raw).Ref
	for offset := 1; offset <= len(glyph); offset++ {
		p := fetch(t, s.Tool(), map[string]any{"ref": ref, "offset": offset, "limit": 7})
		if p.Offset != 1 || p.NextOffset != 5 || p.Text != glyph || p.Found != nil {
			t.Fatalf("bad UTF-8 rounding at %d: %+v", offset, p)
		}
	}
	for _, offset := range []int{0, 5, 9} {
		p := fetch(t, s.Tool(), map[string]any{"ref": ref, "offset": offset, "search": glyph + glyph, "limit": 8})
		if offset == 9 {
			if p.Found == nil || *p.Found || p.Text != "" || !p.EOF || p.NextSearchOffset != 0 {
				t.Fatal("search miss returned data")
			}
		} else if p.Found == nil || !*p.Found || p.Text != glyph+glyph || p.NextSearchOffset != max(1, offset)+len(glyph) {
			t.Fatal("overlapping match lost")
		}
	}
	match := ".*[literal]\n"
	p := fetch(t, s.Tool(), map[string]any{"ref": ref, "search": match})
	if !p.EOF || p.Found == nil || !*p.Found || p.Offset != strings.Index(raw, match) || p.Text != match+"END" {
		t.Fatal("literal search near end")
	}
	p = fetch(t, s.Tool(), map[string]any{"ref": ref, "offset": len(raw)})
	if !p.EOF || p.Text != "" {
		t.Fatal("EOF must be an empty page")
	}
}

func TestInvalidAndCanceledRequests(t *testing.T) {
	s := New()
	defer s.Close()
	ref := capture(t, s, strings.Repeat("s", inlineBytes+1)).Ref
	begin := fmt.Sprintf(`{"ref":%q,`, ref)
	for _, args := range []string{
		"", "{", "[]", "null", "{}", `{"ref":1}`, `{"file":"C:\\example"}`,
		begin + `"offset":0}{}`, begin + `"path":"private"}`, begin + `"session":"other"}`,
		begin + `"offset":-1}`, begin + `"offset":999999999}`, begin + `"offset":1.2}`,
		begin + `"offset":9223372036854775809}`, begin + `"limit":3}`, begin + `"limit":4097}`,
		begin + `"search":""}`, begin + `"search":"12345","limit":4}`,
		begin + `"search":"` + strings.Repeat("\u4e2d", 171) + `"}`,
		begin + `"search":"` + "\xff" + `"}`, begin + strings.Repeat(" ", maxArgsBytes) + `"offset":0}`,
	} {
		out, err := s.Tool().Execute(t.Context(), []byte(args))
		if err == nil || out != "" || strings.Contains(err.Error(), ref) || strings.Contains(err.Error(), "private") {
			t.Fatalf("invalid request (%d bytes) leaked data or succeeded: %v", len(args), err)
		}
	}
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	out, err := s.Tool().Execute(ctx, []byte(begin+`"offset":0}`))
	if !errors.Is(err, context.Canceled) || out != "" {
		t.Fatal("canceled read must not yield data")
	}
}

func TestQuotaAndMalformedOutput(t *testing.T) {
	s := New()
	defer s.Close()
	big := strings.Repeat("x", maxResultBytes-1) + "\u4e2dTAIL"
	first := capture(t, s, big).Ref
	p := fetch(t, s.Tool(), map[string]any{"ref": first, "offset": maxResultBytes - 5})
	if !p.Partial || p.SourceBytes != len(big) || p.TotalBytes != maxResultBytes-1 || p.Text != "xxxx" || !p.EOF {
		t.Fatal("unexpected partial retention at a split rune")
	}
	body, notice := s.Truncate(big)
	if !strings.Contains(notice, "only the first") || !strings.HasSuffix(body, "TAIL") || !utf8.ValidString(body) {
		t.Fatal("partial retention missing warning or tail")
	}
	bad := "\xff\xfe" + strings.Repeat("y", inlineBytes) + "\xff"
	req := capture(t, s, bad)
	unavailable(t, s, first)
	if len(s.entries) != 2 || s.bytes > maxStoreBytes {
		t.Fatal("store byte quota not enforced")
	}
	want := strings.ToValidUTF8(bad, "\uFFFD")
	p = fetch(t, s.Tool(), map[string]any{"ref": req.Ref, "limit": 4})
	if !p.Normalized || p.Partial || p.TotalBytes != len(want) || p.Text != want[:4] || p.SourceBytes != len(bad) {
		t.Fatal("malformed bytes were not accounted for")
	}
}

func FuzzUTF8Pages(f *testing.F) {
	f.Add("a\u4e2d\U0001F30Fb", 2, 5)
	f.Add("\xff\xfe\x80", 0, 4)
	f.Add("", 1000, 4096)
	f.Fuzz(func(t *testing.T, content string, offset, limit int) {
		if len(content) > 1<<16 {
			t.Skip()
		}
		text := strings.ToValidUTF8(content, "\uFFFD")
		offset = min(max(0, offset), len(text))
		limit = min(max(utf8.UTFMax, limit), maxPageBytes)
		start := len(prefix(text, offset))
		chunk := prefix(text[start:], limit)
		if start > offset || offset-start >= utf8.UTFMax || !utf8.ValidString(text[:start]) ||
			len(chunk) > limit || !utf8.ValidString(chunk) || (len(chunk) == 0 && start < len(text)) {
			t.Fatal("invalid UTF-8 page boundary")
		}
	})
}

package hosttools

import (
	"strings"
	"testing"
	"unicode/utf8"
)

func TestRuntimeStreamUTF8Limits(t *testing.T) {
	ascii := strings.Repeat("x", maxREPLStream)
	cases := []struct {
		name, raw, want string
	}{
		{"exact", ascii, ascii},
		{"excess", ascii + "y", ascii + replTruncation},
		{"two bytes", ascii[:maxREPLStream-1] + "\u00e9", ascii[:maxREPLStream-1] + replTruncation},
		{"CJK exact", ascii[:maxREPLStream-3] + "\u4e2d", ascii[:maxREPLStream-3] + "\u4e2d"},
		{"CJK split", ascii[:maxREPLStream-2] + "\u4e2d", ascii[:maxREPLStream-2] + replTruncation},
		{"four bytes", ascii[:maxREPLStream-3] + "\U00020000", ascii[:maxREPLStream-3] + replTruncation},
		{"invalid", "a\xffb", "a\ufffdb"},
		{"invalid expansion", strings.Repeat("\xffx", maxREPLStream/2), strings.Repeat("\ufffdx", maxREPLStream/4) + replTruncation},
	}
	var stream replStream
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			const marker = "\x1eend\x1f"
			ready := stream.begin([]byte(marker))
			body := tc.raw + marker + "0"
			for len(body) > 0 {
				n := min(len(body), 8191)
				if wrote, err := stream.Write([]byte(body[:n])); err != nil || wrote != n {
					t.Fatalf("drain: %d, %v", wrote, err)
				}
				body = body[n:]
			}
			select {
			case <-ready:
			default:
				t.Fatal("did not drain to completion")
			}
			got, failed := stream.finish()
			if failed || !utf8.ValidString(got) || got != tc.want {
				t.Fatalf("failed=%v, valid=%v, got %d bytes; want %d", failed, utf8.ValidString(got), len(got), len(tc.want))
			}
		})
	}
}

func TestRuntimeStreamBytewiseUTF8(t *testing.T) {
	var stream replStream
	const text = "\u4e2d\u6587\U00020000"
	const marker = "\x1efence\x1f"
	for _, status := range []byte{'0', '1', '2', '3'} {
		done := stream.begin([]byte(marker))
		for _, b := range []byte(text + marker + string(status) + "ignored") {
			_, _ = stream.Write([]byte{b})
		}
		select {
		case <-done:
		default:
			t.Fatal("missed bytewise fence")
		}
		got, failed := stream.finish()
		if got != text || stream.status != status || failed != (status == '1' || status == '3') {
			t.Fatalf("status %c: got %q, status %c, failed %v", status, got, stream.status, failed)
		}
	}
}

func TestRuntimeBothPipesStayUsable(t *testing.T) {
	for _, sample := range runtimeSamples {
		t.Run(sample.language, func(t *testing.T) {
			_, item := runtimeFixture(t, sample)
			code := "print('a'*1200000); print('b'*1200000,file=sys.stderr)"
			if sample.language == "node" {
				code = "process.stdout.write('a'.repeat(1200000)); process.stderr.write('b'.repeat(1200000))"
			}
			got, err := submit(t.Context(), item, replInput{Code: code, TimeoutSeconds: 10})
			want := strings.Repeat("a", maxREPLStream) + replTruncation + "\nstderr:\n" + strings.Repeat("b", maxREPLStream) + replTruncation
			if err != nil || got != want {
				t.Fatalf("overflow: got %d bytes, want %d; %v", len(got), len(want), err)
			}
			checkREPL(t, t.Context(), item, replInput{Code: sample.fresh}, "1")
		})
	}
}

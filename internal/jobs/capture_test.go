package jobs

import (
	"strings"
	"testing"
	"unicode/utf8"
)

func TestStudioStreamRing(t *testing.T) {
	for _, kind := range []string{"exec_command", "bash"} {
		t.Run(kind, func(t *testing.T) {
			j := &Job{Kind: kind}
			first := "START" + strings.Repeat("终", outputLimit/3-3)
			last := strings.Repeat("文", streamTail) + "END"
			j.captureLocked([]byte(first))
			if got := j.streamLocked(0); got != first {
				t.Fatal("early stream changed")
			}
			for i := 0; i < len(last); i += 9133 {
				j.captureLocked([]byte(last[i:min(len(last), i+9133)]))
			}
			check := func(from int64) {
				got := j.streamLocked(from)
				if strings.Count(got, "stream truncated") != 1 || !strings.HasSuffix(got, "文END") ||
					!utf8.ValidString(got) || strings.Contains(got, "\uFFFD") || len(got) > outputLimit+128 ||
					strings.HasPrefix(got, "START") != (from == 0) {
					t.Fatalf("bad stream after %d (%d bytes)", from, len(got))
				}
			}
			check(0)
			check(int64(len(first)))
			offset := j.streamSize
			j.captureLocked([]byte("追加"))
			if got := j.streamLocked(offset); got != "追加" || j.streamLocked(j.streamSize) != "" {
				t.Fatal("incremental output replayed or dropped")
			}
			j.captureLocked([]byte(last))
			check(0)
			if got := clippedResult(first + last); !utf8.ValidString(got) || len(got) > outputLimit || !strings.HasSuffix(got, "文END") {
				t.Fatal("invalid result snippet")
			}
		})
	}
}

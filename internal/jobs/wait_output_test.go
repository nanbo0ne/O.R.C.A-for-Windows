package jobs

import (
	"context"
	"errors"
	"io"
	"strings"
	"testing"

	"github.com/nanbo0ne/O.R.C.A-for-Windows/internal/event"
	"golang.org/x/text/encoding/simplifiedchinese"
)

func TestWaitFailedBashRetainsDiagnostics(t *testing.T) {
	m := NewManager(event.Discard)
	defer m.Close()
	const status = "exit status 7"
	const first = "first line\n"
	last := strings.Repeat("\u4e2d", 14000) + "middle-marker" + strings.Repeat("x", 40000) + "\n[bash stream truncated: byte limit reached]\n"
	ready, release := make(chan struct{}), make(chan struct{})
	j := m.Start("bash", "synthetic", func(ctx context.Context, w io.Writer) (string, error) {
		io.WriteString(w, first)
		close(ready)
		select {
		case <-ctx.Done():
			return "", ctx.Err()
		case <-release:
		}
		io.WriteString(w, last)
		return "", errors.New(status)
	})
	<-ready
	got, state, ok := m.Output(j.ID)
	close(release)
	if !ok || state != Running || got != first {
		t.Fatalf("incremental read: %q %s %v", got, state, ok)
	}
	for range 2 {
		results := m.Wait(t.Context(), []string{j.ID}, 5)
		if len(results) != 1 || results[0].Status != Failed || results[0].Output != status+"\n"+first+last {
			t.Fatalf("wait lost or duplicated diagnostics: %.160v", results)
		}
	}
	if got, state, ok := m.Output(j.ID); !ok || state != Failed || got != last {
		t.Fatalf("wait changed the incremental cursor: %.80q %s %v", got, state, ok)
	}
}

func TestWaitTerminalOutputPrecedence(t *testing.T) {
	const diagnostic = "\u9519\u8bef\u8be6\u60c5"
	gb, err := simplifiedchinese.GB18030.NewEncoder().String(diagnostic)
	if err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct {
		kind, stream, result string
		state                Status
		want                 string
	}{
		{"bash", gb, "", Failed, "failure\n" + diagnostic},
		{"bash", "", "", Failed, "failure"},
		{"bash", "plain", "", Done, "plain"},
		{"task", "progress", "final answer", Done, "final answer"},
		{"task", "progress", "failure receipt", Failed, "failure receipt"},
	} {
		m := NewManager(event.Discard)
		j := m.Start(tc.kind, "", func(_ context.Context, w io.Writer) (string, error) {
			io.WriteString(w, tc.stream)
			if tc.state == Failed {
				return tc.result, errors.New("failure")
			}
			return tc.result, nil
		})
		got := m.Wait(t.Context(), []string{j.ID}, 5)
		m.Close()
		if len(got) != 1 || got[0].Status != tc.state || got[0].Output != tc.want {
			t.Errorf("%s: got %+v, want %s %q", tc.kind, got, tc.state, tc.want)
		}
	}
}

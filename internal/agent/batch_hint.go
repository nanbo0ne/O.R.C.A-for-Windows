package agent

import (
	"crypto/sha256"
	"encoding/json"
	"regexp"
	"strings"

	"github.com/nanbo0ne/O.R.C.A-for-Windows/internal/provider"
)

// Changing input files is real progress, never a reason to stop a turn.
// Offer one batching suggestion, separate from the identical-result detector.
type serialFiles struct {
	pattern progressDigest
	seen    [4]progressDigest
	count   int
}

var numberedFile = regexp.MustCompile(`[0-9]+(\.[a-zA-Z][a-zA-Z0-9]{0,9}\b)`)

const suggestBatch = "Several commands differ only by numbered filenames. For remaining mechanical work, consider one bounded batch with per-item checks and a resumable manifest. Respect the user's requested method, keep individual review and judgment per item, and never repeat finished work or bypass approval."

func (s *serialFiles) observe(calls []provider.ToolCall, outcomes []toolOutcome) string {
	if s.count == len(s.seen) {
		return ""
	}
	if len(calls) != 1 || len(outcomes) != 1 || outcomes[0].blocked || outcomes[0].errMsg != "" {
		*s = serialFiles{}
		return ""
	}
	c := calls[0]
	switch c.Name {
	case "job_output":
		return ""
	case "bash", "exec_command", "host_command":
	default:
		*s = serialFiles{}
		return ""
	}
	var p struct{ Command, Workdir, Shell string }
	if len(c.Arguments) > 16<<10 || json.Unmarshal([]byte(c.Arguments), &p) != nil || !numberedFile.MatchString(p.Command) {
		*s = serialFiles{}
		return ""
	}
	template := numberedFile.ReplaceAllString(p.Command, "#$1")
	key := sha256.Sum256([]byte(strings.Join([]string{c.Name, p.Shell, p.Workdir, template}, "\x00")))
	if key != s.pattern {
		*s = serialFiles{pattern: key}
	}
	id := sha256.Sum256([]byte(p.Command))
	for _, prev := range s.seen[:s.count] {
		if id == prev {
			return ""
		}
	}
	s.seen[s.count] = id
	s.count++
	if s.count == len(s.seen) {
		return suggestBatch
	}
	return ""
}

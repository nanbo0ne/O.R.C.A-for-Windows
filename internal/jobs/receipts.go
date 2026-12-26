package jobs

import (
	"bytes"
	"context"
	"io"
	"strings"

	fileenc "github.com/nanbo0ne/O.R.C.A-for-Windows/internal/fileutil/encoding"
	"github.com/nanbo0ne/O.R.C.A-for-Windows/internal/monitor"
)

const outputLimit = 4 << 20

// Bound completed desktop output independently of the live process slots.
// Keep the original receipt and job identity visible even after eviction.
func (m *Manager) retainLocked(j *Job, size int) {
	m.retained = append(m.retained, j)
	m.retainedBytes += size
	for m.retainedBytes > 32<<20 {
		old := m.retained[0]
		m.retained[0] = nil
		m.retained = m.retained[1:]
		old.mu.Lock()
		m.retainedBytes -= old.buf.Cap() + len(old.result)
		old.buf = bytes.Buffer{}
		old.readOffset = 0
		old.streamSize = 0
		old.result = ""
		old.truncated = true
		old.mu.Unlock()
	}
}

type admissionKey struct{}

// WithAdmission binds an actual launch to its authorizing tool call. The
// observer runs synchronously, before the worker can finish. Its caller owns
// delivery of the receipt instead of the legacy next-message completion note.
func WithAdmission(ctx context.Context, observe func(*Job)) context.Context {
	return context.WithValue(ctx, admissionKey{}, observe)
}

// SetOnChange installs a single controller callback. It runs outside all job
// and registry locks, and must not wait for jobs or perform model work.
func (m *Manager) SetOnChange(changed func()) {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.changed = changed
	// Bound desktop handles must also be unique across controller rebuilds
	// that have not yet assigned a session path.
	if m.idPrefix == "" {
		m.idPrefix = newPrefix()
	}
}

func (s *Scope) notify() {
	m := s.manager
	m.mu.Lock()
	fn := m.changed
	live := !m.stopped && s == m.current
	m.mu.Unlock()
	if live && fn != nil {
		fn()
	}
}

func safeLabel(label string) string {
	text, changed := monitor.Text(label)
	if changed || len(text) > 320 || strings.ContainsAny(text, "\n\r") {
		return ""
	}
	return text
}

// ReportExit is called only by the tracked process owner after Wait. Neither
// tool input nor output can supply an exit code by printing a marker.
func ReportExit(out io.Writer, code int) {
	if w, ok := out.(jobWriter); ok {
		w.j.mu.Lock()
		w.j.exitCode = &code
		w.j.mu.Unlock()
	}
}

// Receipt deliberately excludes labels, errors, command lines and output.
// Only the explicit output APIs can return the captured data.
type Receipt struct {
	ID        string `json:"job_id"`
	Status    Status `json:"status"`
	ExitCode  *int   `json:"exit_code,omitempty"`
	Truncated bool   `json:"truncated"`
}

func (j *Job) receiptLocked() Receipt {
	r := Receipt{ID: j.ID, Status: j.status, Truncated: j.truncated}
	if j.exitCode != nil && j.status != Running {
		code := *j.exitCode
		r.ExitCode = &code
	}
	return r
}

// Receipt is available only after the worker and its pipes have exited.
func (j *Job) Receipt() (Receipt, bool) {
	select {
	case <-j.done:
		j.mu.Lock()
		defer j.mu.Unlock()
		return j.receiptLocked(), j.owner.root.Err() == nil && !j.owner.retired()
	default:
		return Receipt{}, false
	}
}

func (j *Job) Current() bool {
	return j.owner.root.Err() == nil && !j.owner.retired()
}

func (j *Job) Cancel() bool { return j.owner.Kill(j.ID) }

// QueueTimeouts transfers only terminal timeouts from superseded desktop
// batches to the ordinary completion note. Return the IDs still in flight.
func (m *Manager) QueueTimeouts(ids []string) []string {
	m.mu.Lock()
	defer m.mu.Unlock()
	var pending []string
	for _, id := range ids {
		j := m.jobs[id]
		if j == nil || m.stopped {
			continue
		}
		switch j.ExecutionStatus() {
		case Running:
			pending = append(pending, id)
		case TimedOut:
			m.completed = append(m.completed, id+": "+string(TimedOut))
		}
	}
	return pending
}

type Detail struct {
	View
	FinishedAt int64 `json:"finishedAt"`
	ExitCode   *int  `json:"exitCode,omitempty"`
	Truncated  bool  `json:"truncated"`
	AutoResume bool  `json:"autoResume"`
}

func (m *Manager) Details() []Detail {
	m.mu.Lock()
	defer m.mu.Unlock()
	out := make([]Detail, 0, len(m.order))
	for _, id := range m.order {
		j := m.jobs[id]
		j.mu.Lock()
		r := j.receiptLocked()
		out = append(out, Detail{
			View:       View{ID: id, Kind: j.Kind, Label: j.Label, Status: string(r.Status), StartedAt: j.startedAt},
			FinishedAt: j.finishedAt, ExitCode: r.ExitCode, Truncated: r.Truncated,
		})
		j.mu.Unlock()
	}
	return out
}

type Preview struct {
	Status    Status `json:"status"`
	Output    string `json:"output"`
	Truncated bool   `json:"truncated"`
}

// Preview never advances the agent's incremental reader. Bound and sanitize
// the desktop copy separately from the retained command stream.
func (m *Manager) Preview(id string) (Preview, bool) {
	s := m.scope()
	j := s.get(id)
	if j == nil {
		return Preview{}, false
	}
	j.mu.Lock()
	p := Preview{Status: j.status, Truncated: j.truncated}
	raw := j.result
	if j.buf.Len() != 0 {
		raw = fileenc.DecodeText(validEnd(j.buf.Bytes()[:min(j.buf.Len(), 16<<10)]))
		p.Truncated = p.Truncated || j.buf.Len() > 16<<10
	}
	j.mu.Unlock()
	var partial bool
	p.Output, partial = previewText(raw)
	p.Truncated = p.Truncated || partial
	if s.retired() {
		return Preview{}, false
	}
	return p, true
}

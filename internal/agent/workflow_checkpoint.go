package agent

import (
	"crypto/rand"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
	"sync"

	"github.com/nanbo0ne/O.R.C.A-for-Windows/internal/config"
)

// Step numbers are 1-based. Pending is durable BEFORE executeOne. Only an
// explicit pre-execution block can clear it without advancing Written. An
// error, process death, or failed final save therefore never authorizes replay.
type workflowMark struct {
	Written int  `json:"written,omitempty"`
	Pending int  `json:"pending,omitempty"`
	Done    bool `json:"done,omitempty"`
	// One target hash per committed writer, never a path supplied by state.
	Targets map[int]string `json:"targets,omitempty"`
	// Projected reads that feed a writer. Never persist their contents.
	Inputs map[int]string `json:"inputs,omitempty"`
}

type workflowSnapshot struct {
	Fingerprint string                  `json:"fingerprint"`
	Items       map[string]workflowMark `json:"items"`
	// Repeated edits to one destination supersede its earlier fingerprint.
	Digests map[string]string `json:"digests,omitempty"`
	// Only a budget pause carries checked file versions into the next segment.
	Checked  map[string]string `json:"checked,omitempty"`
	Checksum string            `json:"checksum,omitempty"`
}

// Detect accidental damage to an otherwise parseable progress file. The
// trust boundary is the profile store, not this unkeyed checksum.
func (s workflowSnapshot) checksum() string {
	s.Checksum = ""
	data, _ := json.Marshal(s)
	return bytesHash(data)
}

// Pin the projected value in the next pre-write checkpoint. A legacy mark
// cannot establish what a read preceding a committed write used to return.
func (m *workflowMark) pinInput(step int, value any) bool {
	raw, err := json.Marshal(value)
	if err != nil {
		return false
	}
	digest := bytesHash(raw)
	if prior := m.Inputs[step]; prior != "" || step < m.Written {
		return prior == digest
	}
	if m.Inputs == nil {
		m.Inputs = make(map[int]string)
	}
	m.Inputs[step] = digest
	return true
}

func (m workflowMark) valid(steps []workflowStep) bool {
	if m.Written < 0 || m.Written > len(steps) || (m.Written > 0 && steps[m.Written-1].readOnly) {
		return false
	}
	next := 0
	for i := m.Written; i < len(steps); i++ {
		if !steps[i].readOnly {
			next = i + 1
			break
		}
	}
	if m.Done {
		return m.Pending == 0 && next == 0
	}
	return m.Pending == 0 || m.Pending == next
}

type workflowCheckpoint struct {
	mu     sync.Mutex
	dir    *os.Root
	lock   *os.File
	name   string
	data   workflowSnapshot
	failed error
}

func (c *workflowCheckpoint) close() {
	if c.lock != nil {
		c.lock.Close()
	}
	if c.dir != nil {
		c.dir.Close()
	}
}

// WorkflowCheckpointDir locates the opaque directory a session lifecycle
// owner can move to/from trash after draining the agent. It never creates
// anything. Callers must not merge or overwrite existing checkpoint trees.
func WorkflowCheckpointDir(sessionDir, parentSession string) (string, error) {
	parentSession = strings.TrimSpace(parentSession)
	if !filepath.IsAbs(sessionDir) || parentSession == "" {
		return "", errors.New("checkpoint requires a persisted parent session")
	}
	base := filepath.Join(sessionDir, "workflows")
	dir := filepath.Join(base, bytesHash([]byte(parentSession)))
	for _, path := range []string{sessionDir, base, dir} {
		if err := config.ValidateProfileDataPath(path); err != nil {
			return "", err
		}
		fi, err := os.Lstat(path)
		if !os.IsNotExist(err) && (err != nil || !fi.IsDir()) {
			return "", errors.New("unsafe checkpoint directory")
		}
	}
	return dir, nil
}

func (w *WorkflowTool) openCheckpoint(parent string, p *workflowPlan) (*workflowCheckpoint, error) {
	c := &workflowCheckpoint{data: workflowSnapshot{Items: make(map[string]workflowMark)}}
	if p.ID == "" {
		return c, nil
	}
	dir, err := WorkflowCheckpointDir(w.sessionDir, parent)
	if err != nil {
		return nil, err
	}
	if !filepath.IsAbs(w.root) {
		return nil, errors.New("checkpoint requires an absolute workspace")
	}
	// Operational controls and the return projection can change on resume.
	// Neither tool arguments nor output are persisted.
	identity, err := json.Marshal([]any{"workflow-v1", parent, filepath.Clean(w.root), p.ID, p.Items, p.Steps})
	if err != nil {
		return nil, err
	}
	c.data.Fingerprint = bytesHash(identity)
	c.name = bytesHash([]byte(p.ID)) + ".json"
	for _, item := range p.Items {
		c.data.Items[item["id"].(string)] = workflowMark{}
	}

	if !p.Resume {
		if err := os.MkdirAll(w.sessionDir, 0o700); err != nil {
			return nil, err
		}
	}
	sessions, err := os.OpenRoot(w.sessionDir)
	if err != nil {
		return nil, err
	}
	defer sessions.Close()
	rel, err := filepath.Rel(w.sessionDir, dir)
	if err != nil {
		return nil, err
	}
	if !p.Resume {
		if err := sessions.MkdirAll(rel, 0o700); err != nil {
			return nil, err
		}
	}
	c.dir, err = sessions.OpenRoot(rel)
	if os.IsNotExist(err) && p.Resume {
		return nil, errors.New("no such checkpoint in this session")
	}
	if err != nil {
		return nil, err
	}
	if err := c.acquire(p); err != nil {
		c.close()
		return nil, err
	}
	return c, nil
}

// A session lock survives atomic replacement of the data file. Closing the
// descriptor (including on process exit) releases the OS lock.
func (c *workflowCheckpoint) acquire(plan *workflowPlan) error {
	for _, name := range []string{".lock", c.name} {
		if err := config.ValidateProfileDataPath(filepath.Join(c.dir.Name(), name)); err != nil {
			return err
		}
		fi, err := c.dir.Lstat(name)
		if !os.IsNotExist(err) && (err != nil || !fi.Mode().IsRegular()) {
			return errors.New("unsafe checkpoint file")
		}
	}
	var err error
	c.lock, err = c.dir.OpenFile(".lock", os.O_RDWR|os.O_CREATE, 0o600)
	if err != nil {
		return err
	}
	if err := lockWorkflow(c.lock); err != nil {
		return fmt.Errorf("session busy or lock unavailable: %w", err)
	}
	f, err := c.dir.Open(c.name)
	if os.IsNotExist(err) {
		if plan.Resume {
			return errors.New("no such checkpoint in this session")
		}
		return c.save()
	}
	if err != nil {
		return err
	}
	defer f.Close()
	if !plan.Resume {
		return errors.New("id already exists; use resume:true with the original items and steps")
	}
	// At most 512 steps, including target, digest and continuation hashes.
	const maxState = 192 << 10
	data, err := io.ReadAll(io.LimitReader(f, maxState+1))
	if err != nil {
		return err
	}
	var saved workflowSnapshot
	if len(data) > maxState || json.Unmarshal(data, &saved) != nil || saved.Fingerprint != c.data.Fingerprint ||
		len(saved.Items) != len(c.data.Items) || saved.Checksum != saved.checksum() {
		return errors.New("checkpoint damaged or belongs to a different workspace or plan")
	}
	for id := range c.data.Items {
		m, ok := saved.Items[id]
		if !ok || !m.valid(plan.Steps) {
			return errors.New("invalid checkpoint item")
		}
	}
	c.data = saved
	return nil
}

func (c *workflowCheckpoint) get(id string) workflowMark {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.data.Items[id]
}

func (c *workflowCheckpoint) put(id string, m workflowMark) error {
	return c.commit(id, m, "", "")
}

// Writers and restore scans are serialized. Never carry a segmented check
// into an independent replay after the scan finishes.
func (c *workflowCheckpoint) setChecked(checked map[string]string) error {
	if len(c.data.Checked) == 0 && len(checked) == 0 {
		return nil
	}
	c.data.Checked = checked
	return c.save()
}

func (c *workflowCheckpoint) commit(id string, m workflowMark, target, digest string) error {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.failed != nil {
		return c.failed
	}
	if target != "" && digest != "" {
		if m.Targets == nil {
			m.Targets = make(map[int]string)
		}
		m.Targets[m.Written] = target
		if c.data.Digests == nil {
			c.data.Digests = make(map[string]string)
		}
		c.data.Digests[target] = digest
	}
	c.data.Items[id] = m
	if c.dir != nil {
		c.failed = c.save()
	}
	return c.failed
}

func (c *workflowCheckpoint) save() error {
	c.data.Checksum = c.data.checksum()
	data, err := json.Marshal(c.data)
	if err != nil {
		return err
	}
	if len(data) > 192<<10 {
		return errors.New("workflow checkpoint size limit exceeded")
	}
	tmp := ".state-" + rand.Text()
	f, err := c.dir.OpenFile(tmp, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o600)
	if err != nil {
		return err
	}
	defer c.dir.Remove(tmp)
	if _, err = f.Write(data); err == nil {
		err = f.Sync()
	}
	if err = errors.Join(err, f.Close()); err != nil {
		return err
	}
	// A copy-on-rename-failure fallback could destroy a pending-write marker.
	if err = c.dir.Rename(tmp, c.name); err != nil {
		return err
	}
	return syncWorkflowDir(c.dir)
}

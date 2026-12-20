package agent

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"runtime"
	"strings"

	"golang.org/x/text/encoding"
	"golang.org/x/text/encoding/unicode"
	"golang.org/x/text/transform"

	"github.com/nanbo0ne/O.R.C.A-for-Windows/internal/diff"
	fileenc "github.com/nanbo0ne/O.R.C.A-for-Windows/internal/fileutil/encoding"
	"github.com/nanbo0ne/O.R.C.A-for-Windows/internal/tool"
)

type workflowStampKey struct{}
type workflowProbeKey struct{}

const (
	workflowVerifyBudget = 256 << 20
	workflowVerifyFile   = 64 << 20
)

var errWorkflowBudget = errors.New("workflow verification budget reached; use resume:true with the same id, items and steps")

// Edits can expand the original (including replace_all and encoding changes).
// Leave room for any verifiable edit, but debit only actual bytes read. A
// write_file payload has a smaller bound even with a BOM and legacy encoding.
func (r *workflowRun) canVerifyWrite(name, content string) bool {
	reserve := int64(workflowVerifyFile)
	if name == "write_file" {
		reserve = int64(4*len(content) + 3)
	}
	return r.remainingVerifyBytes >= reserve
}

func (r *workflowRun) pauseVerification(ctx context.Context, row *workflowItemResult) error {
	row.Status = "pending"
	if err := ctx.Err(); err != nil {
		return err
	}
	if len(r.checked) != len(r.verified) {
		row.Status = "review"
		row.Error = "cannot resume bounded verification without stable file versions; review deliveries manually"
		return errors.New(row.Error)
	}
	if err := r.state.setChecked(r.checked); err != nil {
		return fmt.Errorf("checkpoint verification progress: %w", err)
	}
	row.Error = errWorkflowBudget.Error()
	return fmt.Errorf("%w (next: %s/%s)", errWorkflowBudget, row.ID, row.Step)
}

type workflowStamp struct {
	run      *workflowRun
	path     string
	info     os.FileInfo
	expected string
	changed  bool
}

// A resumed or multi-step writer may wait for consent after a previous
// delivery was checked. Do not overwrite a replacement during that wait.
func (s *workflowStamp) ready() bool {
	if s.changed || !s.run.validTarget(s.path) {
		return false
	}
	if previous := s.run.verified[workflowTargetKey(s.path)]; previous != nil {
		info, err := os.Lstat(s.path)
		s.changed = err != nil || !sameWorkflowFile(previous, info)
	}
	return !s.changed
}

type workflowStampedWriter struct {
	tool.Tool
	tool.Previewer
	stamp *workflowStamp
}

// Capture the existing snapshot preview, when enabled. Never preview a second
// time or read the old file just to compute a verification expectation.
func (t *workflowStampedWriter) Preview(args json.RawMessage) (diff.Change, error) {
	if !t.stamp.ready() {
		return diff.Change{}, errors.New("unsafe workflow target")
	}
	change, err := t.Previewer.Preview(args)
	if err == nil {
		t.stamp.expected = bytesHash([]byte(change.NewText))
	}
	return change, err
}

func (t *workflowStampedWriter) Execute(ctx context.Context, args json.RawMessage) (string, error) {
	s := t.stamp
	if err := ctx.Err(); err != nil {
		return "", err
	}
	if !s.ready() {
		return "", errors.New("workflow target changed during approval")
	}
	result, err := t.Tool.Execute(ctx, args)
	if err == nil {
		// Before PostToolUse or any second approval can change the target.
		s.info, _ = os.Lstat(s.path)
	}
	return result, err
}

func (r *workflowRun) validTarget(path string) bool {
	if r.agent.currentGate() == nil || r.agent.runtimeTools.store() != r.details.store {
		return false
	}
	fi, err := os.Lstat(r.root)
	if err != nil || !fi.IsDir() {
		return false
	}
	target, err := r.workspacePath(path, false)
	return err == nil && path == target && target != filepath.Clean(r.root)
}

func workflowTargetKey(path string) string {
	path = filepath.Clean(path)
	if runtime.GOOS == "windows" {
		path = strings.ToLower(path)
	}
	return bytesHash([]byte(path))
}

func sameWorkflowFile(a, b os.FileInfo) bool {
	return a != nil && b != nil && a.Mode().IsRegular() && b.Mode().IsRegular() &&
		os.SameFile(a, b) && a.Size() == b.Size() && a.ModTime().Equal(b.ModTime())
}

type workflowProbe struct {
	run      *workflowRun
	path     string
	expected string
	want     string
	before   os.FileInfo
	digest   string
	version  string
	reused   bool
	deferred bool
}

type workflowProbeReader struct {
	tool.Tool
	probe *workflowProbe
}

// A private digest-only read_file operation. ToolForCall first requires the
// registered built-in; executeOne gates and audits the exact path as usual.
// Neither its result, hooks nor result storage receive the file contents.
func (t *workflowProbeReader) Execute(ctx context.Context, args json.RawMessage) (string, error) {
	p := t.probe
	var input struct {
		Path string `json:"path"`
	}
	if json.Unmarshal(args, &input) != nil || input.Path != p.path || !p.run.validTarget(input.Path) {
		return "", errors.New("workflow verification target changed")
	}
	digest, err := p.hash(ctx)
	if err != nil || p.want != "" && digest != p.want {
		return "", errors.New("workflow delivery could not be verified")
	}
	if err := ctx.Err(); err != nil {
		return "", err
	}
	p.digest = digest
	if p.reused {
		return "workflow output version matched a verified segment", nil
	}
	return "workflow output fingerprint checked", nil
}

// The preview is UTF-8, but the writer preserves the file's encoding.
// For BOM-less text a long ASCII prefix cannot distinguish GB18030 from
// UTF-8. Only accept the GB18030 comparison if the raw stream is not UTF-8.
func workflowPreviewDecoder(head []byte) (transform.Transformer, bool) {
	kind := fileenc.DetectQuick(head)
	if kind == fileenc.UTF8 {
		if k, ok := fileenc.DetectUTF16NoBOM(head); ok {
			kind = k
		}
	}
	switch kind {
	case fileenc.UTF8BOM:
		return unicode.UTF8BOM.NewDecoder(), false
	case fileenc.UTF16LE, fileenc.UTF16LENoBOM:
		return unicode.UTF16(unicode.LittleEndian, unicode.UseBOM).NewDecoder(), false
	case fileenc.UTF16BE, fileenc.UTF16BENoBOM:
		return unicode.UTF16(unicode.BigEndian, unicode.UseBOM).NewDecoder(), false
	default:
		return fileenc.Decoder(fileenc.GB18030), true
	}
}

func (p *workflowProbe) hash(ctx context.Context) (string, error) {
	invalid := errors.New("unstable workflow output")
	rel, err := filepath.Rel(p.run.root, p.path)
	if err != nil || !filepath.IsLocal(rel) {
		return "", invalid
	}
	root, err := os.OpenRoot(p.run.root)
	if err != nil {
		return "", err
	}
	defer root.Close()
	before, err := root.Lstat(rel)
	if err != nil || !sameWorkflowFile(p.before, before) {
		return "", invalid
	}
	f, err := root.Open(rel)
	if err != nil {
		return "", err
	}
	defer f.Close()
	info, err := f.Stat()
	if err != nil || !sameWorkflowFile(before, info) || info.Size() > workflowVerifyFile {
		return "", invalid
	}
	// Only a paused scan can take this path, after fresh read_file approval
	// and a confined open. A replacement or a change (even with restored
	// mtime) invalidates the token and requires a fresh content hash.
	version := workflowFileVersion(f)
	if version != "" {
		p.version = bytesHash([]byte(fmt.Sprintf("%s:%d:%d", version, info.Size(), info.ModTime().UnixNano())))
		if p.want != "" && p.run.state.data.Checked[workflowTargetKey(p.path)] == p.version {
			p.reused = true
			return p.want, nil
		}
	}
	// Bound work across all writes and restore checks, even for preexisting
	// files much larger than the input. Writers never execute in parallel.
	if info.Size() > p.run.remainingVerifyBytes {
		p.deferred = true
		return "", errWorkflowBudget
	}
	p.run.remainingVerifyBytes -= info.Size()
	raw, text := sha256.New(), sha256.New()
	buf := make([]byte, 64<<10)
	var decoder, validator *transform.Writer
	left := info.Size()
	for left > 0 {
		if err := ctx.Err(); err != nil {
			return "", err
		}
		n, err := io.ReadFull(f, buf[:min(left, int64(len(buf)))])
		if err != nil {
			return "", err
		}
		raw.Write(buf[:n])
		if p.expected != "" {
			if decoder == nil {
				tr, fallback := workflowPreviewDecoder(buf[:n])
				decoder = transform.NewWriter(text, tr)
				if fallback {
					validator = transform.NewWriter(io.Discard, encoding.UTF8Validator)
				}
			}
			if validator != nil {
				if _, err := validator.Write(buf[:n]); err != nil {
					validator = nil
				}
			}
			if _, err := decoder.Write(buf[:n]); err != nil {
				return "", err
			}
		}
		left -= int64(n)
	}
	digest := hex.EncodeToString(raw.Sum(nil))
	if p.expected != "" && digest != p.expected {
		// A complete valid UTF-8 stream cannot be reinterpreted as GB18030.
		if validator != nil && validator.Close() == nil {
			return "", invalid
		}
		if decoder == nil || decoder.Close() != nil || hex.EncodeToString(text.Sum(nil)) != p.expected {
			return "", invalid
		}
	}
	after, err := root.Lstat(rel)
	if err != nil || !sameWorkflowFile(info, after) || workflowFileVersion(f) != version {
		return "", invalid
	}
	return digest, nil
}

func (r *workflowRun) verify(ctx context.Context, id, step, path string, stamp *workflowStamp) (string, error) {
	invalid := errors.New("workflow delivery could not be verified")
	if r.wait(ctx) != nil || !r.validTarget(path) {
		return "", invalid
	}
	before, err := os.Lstat(path)
	if err != nil || !before.Mode().IsRegular() {
		return "", invalid
	}
	key := workflowTargetKey(path)
	p := &workflowProbe{run: r, path: path, before: before}
	if stamp != nil {
		if !sameWorkflowFile(before, stamp.info) {
			return "", invalid
		}
		p.expected = stamp.expected
	} else {
		p.want = r.state.data.Digests[key]
		if p.want == "" || before.Size() > workflowVerifyFile {
			return "", invalid
		}
		if before.Size() > r.remainingVerifyBytes && r.state.data.Checked[key] == "" {
			return "", errWorkflowBudget
		}
	}
	args, _ := json.Marshal(map[string]string{"path": path})
	child := workflowStep{ID: "verify:" + step, Tool: "read_file", readOnly: true}
	out := r.call(context.WithValue(ctx, workflowProbeKey{}, p), id, child, string(args), 0)
	if p.deferred && stamp == nil {
		return "", errWorkflowBudget
	}
	after, err := os.Lstat(path)
	if err != nil || out.blocked || out.errMsg != "" || p.digest == "" || ctx.Err() != nil || !r.validTarget(path) || !sameWorkflowFile(before, after) {
		return "", invalid
	}
	r.verified[key] = after
	if p.version != "" {
		r.checked[key] = p.version
	} else {
		delete(r.checked, key)
	}
	return p.digest, nil
}

// Verify all completed effects before the first new dispatch, including
// writers in an item interrupted before its final steps. A stale output
// makes even on_error:continue stop: a later item may target the same file.
func (r *workflowRun) restoreDeliveries(ctx context.Context, rows []workflowItemResult) error {
	checked := make(map[string]bool)
	r.lastRestoredWriter = make(map[string]int)
	valid := true
	for i := range rows {
		row := &rows[i]
		mark := r.state.get(row.ID)
		if mark.Pending != 0 {
			valid = false
			continue
		}
		if mark.Written == 0 {
			continue
		}
		reads := make(map[string]any)
		for j, step := range r.plan.Steps[:mark.Written] {
			if step.readOnly {
				continue
			}
			key := mark.Targets[j+1]
			want := r.state.data.Digests[key]
			if key != "" && want != "" {
				path, err := r.restorePath(ctx, r.plan.Items[i], j, reads)
				if err == nil && workflowTargetKey(path) == key {
					if _, known := checked[key]; !known {
						_, err := r.verify(ctx, row.ID, step.ID, path, nil)
						if errors.Is(err, errWorkflowBudget) {
							if !valid {
								return workflowFailure(ctx)
							}
							row.Step = step.ID
							return r.pauseVerification(ctx, row)
						}
						checked[key] = err == nil
					}
					if checked[key] {
						// The digest records the last delivered version, including
						// writes in a later item after an earlier item failed.
						r.lastRestoredWriter[key] = i
						continue
					}
				}
			}
			row.Status = "review"
			row.Step = step.ID
			row.Error = "delivery missing, changed or unverifiable; review manually, do not replay"
			valid = false
			break
		}
		if mark.Done && row.Status == "pending" {
			row.Status = "skipped"
		}
	}
	if !valid {
		return workflowFailure(ctx)
	}
	return r.state.setChecked(nil)
}

// Only the original plan can supply a target. If a path depends on a
// previous read, re-authorize just the read dependencies to derive it.
func (r *workflowRun) restorePath(ctx context.Context, item map[string]any, index int, reads map[string]any) (string, error) {
	step := r.plan.Steps[index]
	value := step.Args["path"]
	if root, ok := step.Args["$ref"].(string); ok {
		obj, _ := item[strings.TrimPrefix(root, "item.")].(map[string]any)
		value = obj["path"]
	} else if ref, ok := value.(map[string]any); ok {
		key, _ := ref["$ref"].(string)
		if field, ok := strings.CutPrefix(key, "item."); ok {
			value = item[field]
		} else {
			// Read tools accept only scalar arguments. Walk their references
			// backwards, then run just that dependency set in original order.
			need := map[string]bool{key: true}
			for i := index - 1; i >= 0; i-- {
				prior := r.plan.Steps[i]
				if !need[prior.ID] || reads[prior.ID] != nil {
					continue
				}
				for _, arg := range prior.Args {
					obj, _ := arg.(map[string]any)
					if dep, ok := obj["$ref"].(string); ok && !strings.HasPrefix(dep, "item.") {
						need[dep] = true
					}
				}
			}
			for _, prior := range r.plan.Steps[:index] {
				name := prior.ID
				if !prior.readOnly || !need[name] || reads[name] != nil {
					continue
				}
				args, err := r.arguments(prior, item, reads)
				if err != nil || r.wait(ctx) != nil {
					break
				}
				prior.ID = "resolve:" + prior.ID
				out := r.call(ctx, item["id"].(string), prior, args, index)
				if out.blocked || out.errMsg != "" || out.truncated || workflowPartial(prior.Tool, out.output) {
					break
				}
				reads[name] = prior.project(out.output)
			}
			value = reads[key]
		}
	}
	path, ok := value.(string)
	if !ok || path == "" {
		return "", errors.New("unresolved workflow target")
	}
	return r.workspacePath(path, false)
}

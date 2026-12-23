package agent

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/nanbo0ne/O.R.C.A-for-Windows/internal/diff"
	"github.com/nanbo0ne/O.R.C.A-for-Windows/internal/event"
	"github.com/nanbo0ne/O.R.C.A-for-Windows/internal/provider"
	"github.com/nanbo0ne/O.R.C.A-for-Windows/internal/tool"
	"github.com/nanbo0ne/O.R.C.A-for-Windows/internal/tool/builtin"
)

type previewProbe struct {
	fakeTool
	path  string
	reads int
}

func (p *previewProbe) Preview(json.RawMessage) (diff.Change, error) {
	p.reads++
	old, err := os.ReadFile(p.path)
	if err != nil {
		return diff.Change{}, err
	}
	return diff.Build(p.path, string(old), "replacement\n", "edit"), nil
}

func TestWriterPreviewPatchStaysPrivate(t *testing.T) {
	root := t.TempDir()
	path := filepath.Join(root, "fixture.txt")
	workflowFile(t, path, "private-marker\n")
	reg := tool.NewRegistry()
	reg.Add(builtin.NewApplyPatch(root, []string{root}))
	allow := false
	gate := workflowTestGate(func(context.Context, string, json.RawMessage, bool) (bool, string, error) {
		return allow, "denied", nil
	})
	var results int
	a := New(nil, reg, NewSession(""), Options{Gate: gate}, event.FuncSink(func(e event.Event) {
		if e.Tool.FileDiff != (event.FileDiff{}) || strings.Contains(e.Tool.Args+e.Tool.Output+e.Tool.Err+e.Text, "private-marker") {
			t.Errorf("private patch preview on %v", e.Kind)
		}
		if e.Kind == event.ToolResult {
			results++
		}
	}))
	raw, _ := json.Marshal(map[string]string{"patch": "*** Begin Patch\n*** Delete File: fixture.txt\n*** End Patch"})
	calls := []provider.ToolCall{{ID: "patch", Name: "apply_patch", Arguments: string(raw)}}
	if _, out := a.executeBatchOutcomes(t.Context(), calls); !out[0].blocked {
		t.Fatal("denied patch not blocked")
	}
	workflowWantFile(t, path, "private-marker\n")
	allow = true
	if _, out := a.executeBatchOutcomes(t.Context(), calls); out[0].errMsg != "" {
		t.Fatalf("approved patch failed: %s", out[0].errMsg)
	}
	if _, err := os.Stat(path); !errors.Is(err, os.ErrNotExist) || results != 2 {
		t.Fatalf("patch results=%d, stat=%v", results, err)
	}
}

func TestWriterPreviewBlocked(t *testing.T) {
	for _, mode := range []string{"deny", "gate error", "plan", "hook", "cancel"} {
		t.Run(mode, func(t *testing.T) {
			ctx, cancel := context.WithCancel(t.Context())
			defer cancel()
			var calls int32
			p := &previewProbe{fakeTool: fakeTool{name: "write_file", calls: &calls}, path: filepath.Join(t.TempDir(), "fixture")}
			workflowFile(t, p.path, "private-marker\n")
			reg := tool.NewRegistry()
			reg.Add(p)
			gate := workflowTestGate(func(context.Context, string, json.RawMessage, bool) (bool, string, error) {
				switch mode {
				case "gate error":
					return false, "", errors.New("approval failed")
				case "cancel":
					cancel()
				}
				return mode != "deny", "denied", nil
			})
			hooks := &stubHooks{blockPre: map[string]bool{p.Name(): mode == "hook"}}
			var kinds []event.Kind
			a := New(nil, reg, NewSession(""), Options{Gate: gate, Hooks: hooks}, event.FuncSink(func(e event.Event) {
				kinds = append(kinds, e.Kind)
				if e.Tool.FileDiff != (event.FileDiff{}) || strings.Contains(e.Tool.Output+e.Tool.Err+e.Text, "private-marker") {
					t.Errorf("blocked preview leaked on %v", e.Kind)
				}
			}))
			a.SetPreEditHook(func(diff.Change) { t.Error("blocked writer checkpointed") })
			a.SetPlanMode(mode == "plan")
			_, outcomes := a.executeBatchOutcomes(ctx, []provider.ToolCall{{ID: "1", Name: p.Name(), Arguments: "{}"}})
			if !outcomes[0].blocked || calls != 0 || p.reads != 0 || !slices.Equal(kinds, []event.Kind{event.ToolDispatch, event.ToolResult}) {
				t.Fatalf("blocked=%v calls=%d reads=%d events=%v", outcomes[0].blocked, calls, p.reads, kinds)
			}
		})
	}
}

func TestWriterPreviewResults(t *testing.T) {
	for _, checkpoint := range []bool{false, true} {
		t.Run(map[bool]string{true: "rewind", false: "no rewind"}[checkpoint], func(t *testing.T) {
			reg := tool.NewRegistry()
			var writers []*previewProbe
			var calls []provider.ToolCall
			for _, name := range []string{"write_file", "edit_file", "binary"} {
				p := &previewProbe{fakeTool: fakeTool{name: name}, path: filepath.Join(t.TempDir(), "fixture")}
				if name == "edit_file" {
					p.err = errors.New("write failed")
				}
				workflowFile(t, p.path, "before-approval\n")
				writers = append(writers, p)
				reg.Add(p)
				calls = append(calls, provider.ToolCall{ID: name, Name: name, Arguments: "{}"})
			}
			var order []string
			gate := workflowTestGate(func(_ context.Context, name string, _ json.RawMessage, _ bool) (bool, string, error) {
				order = append(order, "gate:"+name)
				w, _ := reg.Get(name)
				content := "approved-" + name + "\n"
				if name == "binary" {
					content += "\x00"
				}
				workflowFile(t, w.(*previewProbe).path, content)
				return true, "", nil
			})
			var snaps []diff.Change
			a := New(nil, reg, NewSession(""), Options{Gate: gate}, event.FuncSink(func(e event.Event) {
				switch e.Kind {
				case event.ToolDispatch:
					order = append(order, "dispatch:"+e.Tool.ID)
				case event.ToolResult:
					order = append(order, "result:"+e.Tool.ID)
					if (e.Tool.Err != "") != (e.Tool.ID == "edit_file") {
						t.Errorf("unexpected result: %+v", e.Tool)
					}
					if e.Tool.ID == "write_file" {
						if !strings.Contains(e.Tool.Diff, "-approved-write_file") || !strings.Contains(e.Tool.Diff, "+replacement") || e.Tool.Added != 1 || e.Tool.Removed != 1 {
							t.Errorf("missing approved diff: %+v", e.Tool)
						}
						return
					}
				}
				if e.Tool.FileDiff != (event.FileDiff{}) {
					t.Errorf("unexpected diff on %v %s", e.Kind, e.Tool.ID)
				}
			}))
			if checkpoint {
				a.SetPreEditHook(func(c diff.Change) { snaps = append(snaps, c) })
			}
			results, _ := a.executeBatchOutcomes(t.Context(), calls)
			want := []string{"dispatch:write_file", "dispatch:edit_file", "dispatch:binary", "gate:write_file", "gate:edit_file", "gate:binary", "result:write_file", "result:edit_file", "result:binary"}
			if !slices.Equal(order, want) || strings.Contains(strings.Join(results, ""), "approved-") {
				t.Fatalf("order=%v results=%v", order, results)
			}
			for _, w := range writers {
				if w.reads != 1 {
					t.Errorf("%s: %d preview reads", w.Name(), w.reads)
				}
			}
			if checkpoint && (len(snaps) != 3 || snaps[0].OldText != "approved-write_file\n" || !snaps[2].Binary) {
				t.Errorf("checkpoints: %+v", snaps)
			}
			if !checkpoint {
				a.executeOne(t.Context(), provider.ToolCall{Name: "binary", Arguments: "{}"})
				if writers[2].reads != 1 {
					t.Error("internal call read an unused preview")
				}
			}
		})
	}
}

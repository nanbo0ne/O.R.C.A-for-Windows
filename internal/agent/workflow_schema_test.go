package agent

import (
	"encoding/json"
	"slices"
	"testing"

	"github.com/nanbo0ne/O.R.C.A-for-Windows/internal/tool"
	"github.com/nanbo0ne/O.R.C.A-for-Windows/internal/tool/builtin"
)

func TestWorkflowOnlyAdvertisesUsableBuiltins(t *testing.T) {
	reg := tool.NewRegistry()
	root := t.TempDir()
	for _, b := range (builtin.Workspace{Dir: root}).Tools("read_file", "ls", "grep") {
		reg.Add(b)
	}
	reg.Add(runtimeFixtureTool{name: "write_file"})
	w := NewWorkflowTool(reg, t.TempDir(), root)
	reg.Add(w)
	var schema struct {
		Properties struct {
			Steps struct {
				Items struct {
					Properties struct{ Tool struct{ Enum []string } }
				}
			}
		}
	}
	if err := json.Unmarshal(w.Schema(), &schema); err != nil {
		t.Fatal(err)
	}
	if got := schema.Properties.Steps.Items.Properties.Tool.Enum; !slices.Equal(got, []string{"read_file", "ls", "grep"}) {
		t.Fatalf("workflow over-advertised unavailable operations: %v", got)
	}
	reg.Remove("ls")
	if _, err := w.parse(json.RawMessage(`{"steps":[{"id":"x","tool":"ls","args":{}}]}`)); err == nil {
		t.Fatal("previously advertised tool bypassed revocation")
	}
}

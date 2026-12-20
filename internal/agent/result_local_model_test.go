package agent

import (
	"context"
	"fmt"
	"math/rand/v2"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/nanbo0ne/O.R.C.A-for-Windows/internal/agent/testutil"
	"github.com/nanbo0ne/O.R.C.A-for-Windows/internal/event"
	"github.com/nanbo0ne/O.R.C.A-for-Windows/internal/provider"
	"github.com/nanbo0ne/O.R.C.A-for-Windows/internal/tool"
)

// No workspace, shell or app credentials are available in this test. The
// hidden marker is generated anew, never supplied in a prompt or preview.
func TestRuntimeLargeResultLocalModel(t *testing.T) {
	if os.Getenv("ORCA_QA_MODEL_URL") == "" || os.Getenv("ORCA_QA_MODEL_NAME") == "" {
		t.Skip("requires an explicitly selected private test endpoint")
	}
	p, closeModel, err := testutil.LocalModel()
	if err != nil {
		t.Fatal(err)
	}
	defer closeModel()
	code := fmt.Sprintf("QA%09d", rand.IntN(1000000000))
	padding := strings.Repeat("sample,accepted,0\n", 3600)
	body := padding + "RECEIPT_ID=" + code + "\n" + padding
	reg := tool.NewRegistry()
	reg.Add(runtimeFixtureTool{name: "generate_report", raw: body})
	rt := newResultRuntime(reg)
	defer rt.Close()
	s := NewSession("Use only the provided tools. For truncated output, use read_tool_result with the returned ref and offset or search. Never rerun a writer just to recover its output.")
	a := New(p, reg, s, Options{RuntimeTools: rt, MaxSteps: 6}, event.Discard)
	ctx, cancel := context.WithTimeout(t.Context(), 90*time.Second)
	defer cancel()
	err = a.Run(WithParentSession(ctx, "synthetic-result-qa"), "请用 generate_report 生成一次报告。找出报告中 RECEIPT_ID= 后面的完整编号。只回答编号，不要重复生成。")
	generated, pages, matched, answered := 0, 0, false, false
	for _, m := range s.Snapshot() {
		switch m.Role {
		case provider.RoleTool:
			switch m.Name {
			case "generate_report":
				generated++
				if strings.Contains(m.Content, code) || len(m.ToolResultRefs) != 1 {
					t.Fatal("preview did not hide the marker or omitted its reference")
				}
			case "read_tool_result":
				pages++
				matched = matched || strings.Contains(m.Content, code)
			}
		case provider.RoleAssistant:
			answered = matched && strings.TrimSpace(m.Content) == code
		}
	}
	t.Logf("source_bytes=%d generated=%d result_pages=%d matched=%t exact_answer=%t", len(body), generated, pages, matched, answered)
	if err != nil || generated != 1 || pages == 0 || !answered {
		t.Fatalf("large result was not correctly retrieved: %T", err)
	}
}

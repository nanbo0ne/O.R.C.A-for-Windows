package permission

import (
	"encoding/json"
	"strings"
	"testing"
)

func TestRiskMutationInputHasNoBody(t *testing.T) {
	// This is the boundary after workflow resolves $ref. An ordinary file
	// write has the same shape, even when workflow returns no read results.
	for _, tc := range []struct {
		name, tool, subject, raw string
	}{
		{"write", "write_file", "out.txt", `{"path":"out.txt","content":"1: PRIVATE customer A, quote 100"}`},
		{"edited", "edit_file", "out.txt", `{"path":"out.txt","old_string":"PRIVATE old","new_string":"PRIVATE new"}`},
		{"multi", "multi_edit", "out.txt", `{"path":"out.txt","edits":[{"old_string":"PRIVATE old","new_string":"PRIVATE new"},{"old_string":"PRIVATE old2","new_string":"","replace_all":true}]}`},
		{"notebook", "notebook_edit", "a.ipynb", `{"path":"a.ipynb","new_source":"PRIVATE cell","source":"PRIVATE alias","cell_id":"PRIVATE ID"}`},
		{"delete", "delete_symbol", "a.go", `{"path":"a.go","name":"PRIVATE_name"}`},
		{"patch", "apply_patch", `["a.txt","b.txt"]`, `{"patch":"*** Begin Patch\n*** Update File: a.txt\n*** Move to: b.txt\n@@\n PRIVATE context\n-PRIVATE old\n+PRIVATE new\n*** End Patch"}`},
		{"patch-input", "apply_patch", `["a.txt"]`, `{"input":"*** Begin Patch\n*** Add File: a.txt\n+PRIVATE\n*** End Patch"}`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			input := RedactedRiskInput(tc.tool, tc.subject, json.RawMessage(tc.raw), false)
			wire, err := json.Marshal(input)
			if err != nil || strings.Contains(string(wire), "PRIVATE") || strings.Contains(string(wire), "Begin Patch") {
				t.Fatal("a file body reached the review request")
			}
			if input.Operation != tc.subject || input.Tool != tc.tool || !json.Valid(input.Arguments) {
				t.Fatal("missing target or redacted metadata")
			}
		})
	}
}

func TestRiskMutationInputDoesNotFallBackToRaw(t *testing.T) {
	for _, tc := range []struct{ tool, subject, raw string }{
		{"write_file", "a.txt", `{"path":"a.txt","Content":"PRIVATE","extra":{"PRIVATE_key":"PRIVATE"}}`},
		{"edit_file", "a.txt", `{"path":"a.txt","new_string":"PRIVATE`},
		{"multi_edit", "a.txt", `{"path":"a.txt","edits":[{"PRIVATE_key":"PRIVATE","nested":["PRIVATE"]}]}`},
		{"apply_patch", "PRIVATE invalid scope", `{"input":"PRIVATE"}`},
		{"apply_patch", `["a.txt"]`, `{"input":"PRIVATE invalid patch"}`},
		{"write_file", "PRIVATE mismatched scope", `{"path":"real.txt","content":"PRIVATE"}`},
		{"write_file", "a.txt", `{"path":"a.txt","content":"prefix` + strings.Repeat("PRIVATE", 4096) + `","extra":"ambiguous"}`},
	} {
		input := RedactedRiskInput(tc.tool, tc.subject, json.RawMessage(tc.raw), false)
		wire, err := json.Marshal(input)
		if err != nil || strings.Contains(string(wire), "PRIVATE") || !input.ManualReview {
			t.Errorf("%s: malformed or ambiguous input escaped the metadata allowlist", tc.tool)
		}
	}
}

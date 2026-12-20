package permission_test

import (
	"encoding/json"
	"testing"

	"github.com/nanbo0ne/O.R.C.A-for-Windows/internal/permission"
	"github.com/nanbo0ne/O.R.C.A-for-Windows/internal/tool/builtin"
)

// Only the external test package depends on builtin. The production package
// receives the exact same parser via the composition root, never via init.
func TestPatchPolicyWithBuiltinParser(t *testing.T) {
	root := t.TempDir()
	p := permission.New("ask", []string{"Edit(src/*)"}, nil, []string{"write_file(private/*)"})
	p.WorkspaceDir = root
	p.PatchPaths = builtin.PatchPaths
	for _, tc := range []struct {
		from, to string
		want     permission.Decision
	}{
		{"src/a", "src/b", permission.Allow},
		{"src/a", "other/b", permission.Ask},
		{"private/a", "src/b", permission.Deny},
		{"src/a", "private/b", permission.Deny},
	} {
		body := "*** Begin Patch\n*** Add File: src/new\n+text\n*** Update File: " + tc.from +
			"\n*** Move to: " + tc.to + "\n@@\n-old\n+new\n*** Delete File: src/gone\n*** End Patch"
		args, _ := json.Marshal(map[string]string{"patch": body})
		d, _ := p.DecideDetailed("apply_patch", false, args)
		scope, err := p.ApprovalSubject("apply_patch", args)
		if err != nil || d != tc.want || p.DecideSubject("apply_patch", false, scope) != tc.want {
			t.Fatalf("move %s -> %s: %v, %q, %v", tc.from, tc.to, d, scope, err)
		}
	}
	if p.Decide("apply_patch", false, []byte(`{"patch":"*** Begin Patch\n*** Add File: src/file\n+text"}`)) != permission.Deny {
		t.Fatal("incomplete patch was not denied")
	}
}

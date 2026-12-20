package hosttools

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// Keep the test entry points bound to the private store and path from
// pausedFixture. In particular, never call the global desktop APIs here.
func modelAutomationList(t *testing.T, a automationAccess) []AutomationView {
	t.Helper()
	out, err := (automationList{a}).Execute(t.Context(), []byte(`{}`))
	var items []AutomationView
	if err != nil || json.Unmarshal([]byte(out), &items) != nil || items == nil {
		t.Fatalf("model list: %q, %v", out, err)
	}
	return items
}

func TestAutomationWorkspaceRegistration(t *testing.T) {
	root := t.TempDir()
	seen := map[string]int{}
	// Inspect only the registered values. Do not resolve their store path.
	for _, registered := range Tools(root) {
		var access automationAccess
		switch b := registered.(type) {
		case automationList:
			access = b.automationAccess
		case automationCancel:
			access = b.automationAccess
		case automationViewTool:
			access = b.automationAccess
		case automationEdit:
			access = b.automationAccess
		default:
			continue
		}
		if access.workDir != root || access.store == nil || access.path == nil {
			t.Fatalf("missing workspace binding: %s", registered.Name())
		}
		seen[registered.Name()]++
	}
	for _, name := range []string{"automation_list", "automation_cancel", "automation_view", "automation_edit"} {
		if seen[name] != 1 {
			t.Errorf("got %d registrations for %s", seen[name], name)
		}
	}
}

func TestAutomationWorkspaceModelListAndCancel(t *testing.T) {
	for _, loaded := range []bool{false, true} {
		t.Run(fmt.Sprintf("loaded=%t", loaded), func(t *testing.T) {
			a := pausedFixture(t, loaded)
			other := a
			other.workDir += "-other"
			before := readPausedFixture(t, a)
			for _, tc := range []struct {
				access automationAccess
				want   string
			}{{a, "automation-1"}, {other, "automation-2"}} {
				got := modelAutomationList(t, tc.access)
				if len(got) != 1 || got[0].ID != tc.want || got[0].Status != "paused" {
					t.Fatalf("wrong owner: %+v", got)
				}
			}
			cancel := automationCancel{a}
			for _, id := range []string{"automation-2", "automation-99"} {
				out, err := cancel.Execute(t.Context(), []byte(fmt.Sprintf(`{"id":%q}`, id)))
				if err != nil || out != "status=not_found result=automation_not_found" {
					t.Fatalf("foreign/missing id distinguished: %q %v", out, err)
				}
			}
			if !bytes.Equal(before, readPausedFixture(t, a)) || a.store.loaded != loaded {
				t.Fatal("read or unauthorized cancel changed the store")
			}
			out, err := cancel.Execute(t.Context(), []byte(`{"id":"automation-1"}`))
			if err != nil || out != "status=cancelled result=automation_cancelled" {
				t.Fatalf("owner could not cancel its inert fixture: %q %v", out, err)
			}
			if a.store.loaded != loaded || (!loaded && len(a.store.items) != 0) {
				t.Fatal("model tools initialized the scheduler")
			}
			if loaded && (a.store.items["automation-1"].Status != "cancelled" ||
				a.store.items["automation-2"].Status != "paused" || len(a.store.items) != 2) {
				t.Fatal("unexpected changes to live registry")
			}
			var rows []map[string]any
			if json.Unmarshal(readPausedFixture(t, a), &rows) != nil || len(rows) != 2 ||
				rows[0]["status"] != "cancelled" || rows[0]["source"] != "PRIVATE-SOURCE" ||
				rows[0]["command"] != "PRIVATE-COMMAND" || rows[1]["status"] != "paused" ||
				rows[1]["message"] != "PRIVATE-MESSAGE" {
				t.Fatal("cancel modified another owner or protected metadata")
			}
		})
	}
}

func TestAutomationWorkspaceNeverAdoptsLegacyOrAmbiguousRows(t *testing.T) {
	a := pausedFixture(t, false)
	var rows []map[string]any
	if err := json.Unmarshal(readPausedFixture(t, a), &rows); err != nil {
		t.Fatal(err)
	}
	// The earliest format had no workDir. The persisted version uses
	// workDir, not a model-selected alias or the process working directory.
	for _, owner := range []string{"", ".", "relative", filepath.Dir(a.workDir),
		filepath.Join(a.workDir, "child"), a.workDir + "/child/..", a.workDir + "-other"} {
		row := rows[0]
		if owner == "" {
			delete(row, "workDir")
		} else {
			row["workDir"] = owner
		}
		raw, err := json.Marshal([]any{row})
		if err != nil {
			t.Fatal(err)
		}
		assertHiddenPausedRecord(t, a, raw)
	}
	rows[0]["workDir"] = a.workDir
	rows[1]["id"] = rows[0]["id"]
	duplicate, _ := json.Marshal(rows)
	assertHiddenPausedRecord(t, a, duplicate)
	rows[0]["work_dir"] = a.workDir + "-other"
	alias, _ := json.Marshal(rows[:1])
	assertHiddenPausedRecord(t, a, alias)
	warm := pausedFixture(t, true)
	disk := readPausedFixture(t, warm)
	original, _ := json.Marshal(warm.workDir)
	foreign, _ := json.Marshal(warm.workDir + "-foreign")
	assertHiddenPausedRecord(t, warm, bytes.Replace(disk, original, foreign, 1))
	warm.store.items["automation-1"].WorkDir = warm.workDir + "-foreign"
	assertHiddenPausedRecord(t, warm, disk)
}

func assertHiddenPausedRecord(t *testing.T, a automationAccess, raw []byte) {
	t.Helper()
	if err := os.WriteFile(a.path(), raw, 0o600); err != nil {
		t.Fatal(err)
	}
	if got := modelAutomationList(t, a); len(got) != 0 {
		t.Fatalf("visible unowned record: %+v", got)
	}
	out, err := (automationCancel{a}).Execute(t.Context(), []byte(`{"id":"automation-1"}`))
	if (err == nil && out != "status=not_found result=automation_not_found") ||
		!bytes.Equal(raw, readPausedFixture(t, a)) {
		t.Fatalf("changed unowned record: %q %v", out, err)
	}
}

func TestAutomationWorkspaceNoOverridesOrFalseSuccess(t *testing.T) {
	a := pausedFixture(t, true)
	before := readPausedFixture(t, a)
	cancel := automationCancel{a}
	for _, attempt := range []string{
		`{"id":"automation-2","id":"automation-1"}`,
		`{"ID":"automation-1"}`, `{"id":"automation-1","workDir":"other"}`,
		`{"id":"automation-1","source":"new"}`, `{"id":null}`, `{"id":"automation-1"}{}`,
	} {
		if out, err := cancel.Execute(t.Context(), []byte(attempt)); err == nil || out != "" {
			t.Fatalf("accepted ambiguous input: %s", attempt)
		}
	}
	if _, err := (automationList{a}).Execute(t.Context(), []byte(`{"workDir":"other"}`)); err == nil {
		t.Fatal("list accepted a model-selected workspace")
	}
	for _, dir := range []string{"", ".", "relative"} {
		missing := a
		missing.workDir = dir
		missing.path = func() string { t.Fatal("touched storage without a workspace"); return "" }
		if got := modelAutomationList(t, missing); len(got) != 0 {
			t.Fatal("missing workspace listed records")
		}
		if out, err := (automationCancel{missing}).Execute(t.Context(), []byte(`{"id":"automation-1"}`)); err != nil || !strings.Contains(out, "not_found") {
			t.Fatalf("missing workspace: %q %v", out, err)
		}
	}
	ctx, stop := context.WithCancel(t.Context())
	stop()
	if _, err := cancel.Execute(ctx, []byte(`{"id":"automation-1"}`)); !errors.Is(err, context.Canceled) {
		t.Fatalf("ignored cancellation: %v", err)
	}
	if err := os.Chmod(a.path(), 0o400); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.Chmod(a.path(), 0o600) })
	if out, err := cancel.Execute(t.Context(), []byte(`{"id":"automation-1"}`)); !errors.Is(err, errAutomationSave) || out != "" {
		t.Fatalf("failed save reported success: %q %v", out, err)
	}
	if a.store.items["automation-1"].Status != "paused" || !bytes.Equal(before, readPausedFixture(t, a)) {
		t.Fatal("failed write changed state")
	}
}

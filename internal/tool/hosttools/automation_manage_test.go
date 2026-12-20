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
	"sync"
	"testing"
	"time"

	"github.com/nanbo0ne/O.R.C.A-for-Windows/internal/permission"
)

// Never use the process-wide registry, loader or a scheduling API in these
// tests. Both persisted rows are inert fixtures in a private temp directory.
func pausedFixture(t *testing.T, loaded bool) automationAccess {
	t.Helper()
	root := t.TempDir()
	path := filepath.Join(t.TempDir(), "paused-fixture.json")
	item := automationItem{
		ID: "automation-1", WorkDir: root, Label: "Synthetic", Status: "paused",
		Action: "host_command", Command: "PRIVATE-COMMAND", Kind: "interval", IntervalSeconds: 300,
		Result: "PRIVATE-RESULT", Error: "PRIVATE-ERROR", CreatedAt: time.Unix(100, 0).UTC(),
	}
	other := automationItem{
		ID: "automation-2", WorkDir: root + "-other", Label: "Other", Status: "paused",
		Action: "notify", Message: "PRIVATE-MESSAGE", Kind: "daily", DailyTime: "10:15",
	}
	row := struct {
		automationItem
		Source string `json:"source"`
	}{item, "PRIVATE-SOURCE"}
	b, err := json.Marshal([]any{row, other})
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, b, 0o600); err != nil {
		t.Fatal(err)
	}
	s := newAutomationStore()
	if loaded {
		s.loaded = true
		s.items[item.ID], s.items[other.ID] = &item, &other
	}
	return automationAccess{root, s, func() string { return path }}
}

func readPausedFixture(t *testing.T, a automationAccess) []byte {
	t.Helper()
	b, err := os.ReadFile(a.path())
	if err != nil {
		t.Fatal(err)
	}
	return b
}

func pausedDetail(t *testing.T, a automationAccess) AutomationDetail {
	t.Helper()
	out, err := (automationViewTool{a}).Execute(t.Context(), []byte(`{"id":"automation-1"}`))
	if err != nil {
		t.Fatal(err)
	}
	var d AutomationDetail
	if json.Unmarshal([]byte(out), &d) != nil || d.ID != "automation-1" || !d.Editable ||
		d.Status != "paused" || len(d.Revision) != 64 || strings.Contains(out, "PRIVATE-") ||
		strings.Contains(out, "workDir") {
		t.Fatalf("unexpected detail: %s", out)
	}
	return d
}

func pausedEdit(rev, change string) json.RawMessage {
	return json.RawMessage(fmt.Sprintf(`{"id":"automation-1","revision":%q,%s}`, rev, change))
}

func TestAutomationManageRegistration(t *testing.T) {
	// Only inspect registration metadata. Never call the production tools.
	seen := map[string]int{}
	for _, b := range Tools(t.TempDir()) {
		if b.Name() != "automation_view" && b.Name() != "automation_edit" {
			continue
		}
		seen[b.Name()]++
		if !json.Valid(b.Schema()) || b.ReadOnly() != (b.Name() == "automation_view") {
			t.Fatalf("invalid metadata for %s", b.Name())
		}
		if b.Name() == "automation_edit" {
			args := pausedEdit(strings.Repeat("a", 64), `"label":"Synthetic"`)
			if got := (permission.Policy{Mode: permission.Ask}).Decide(b.Name(), b.ReadOnly(), args); got != permission.Ask {
				t.Fatalf("edit bypassed ordinary approval: %v", got)
			}
		}
	}
	if seen["automation_view"] != 1 || seen["automation_edit"] != 1 {
		t.Fatalf("unexpected registrations: %v", seen)
	}
}

func TestAutomationManagePausedRoundTrip(t *testing.T) {
	for _, loaded := range []bool{false, true} {
		t.Run(fmt.Sprintf("loaded=%t", loaded), func(t *testing.T) {
			a := pausedFixture(t, loaded)
			before := readPausedFixture(t, a)
			d := pausedDetail(t, a)
			if a.store.loaded != loaded || !bytes.Equal(before, readPausedFixture(t, a)) {
				t.Fatal("view initialized the scheduler or modified storage")
			}
			old := a.store.items[d.ID]
			edit := automationEdit{a}
			out, err := edit.Execute(t.Context(), pausedEdit(d.Revision, `"label":"\u5de1\u68c0 2","interval_seconds":600`))
			if err != nil || strings.Contains(out, "PRIVATE-") {
				t.Fatalf("edit: %q, %v", out, err)
			}
			next := pausedDetail(t, a)
			var returned AutomationDetail
			if json.Unmarshal([]byte(out), &returned) != nil || returned != next {
				t.Fatalf("edit response differs from persisted detail: %s", out)
			}
			if next.Revision == d.Revision || next.IntervalSeconds != 600 || next.Label != "\u5de1\u68c0 2" || next.NextRunAt != "" {
				t.Fatalf("incorrect result: %+v", next)
			}
			if a.store.loaded != loaded || !loaded && len(a.store.items) != 0 {
				t.Fatal("cold management touched live scheduler state")
			}
			if loaded && (old.Label != "Synthetic" || a.store.items[d.ID].cancel != nil) {
				t.Fatal("mutated a retained pointer or attached a worker")
			}
			after := readPausedFixture(t, a)
			var rows []map[string]any
			if json.Unmarshal(before, &rows) != nil {
				t.Fatal("bad fixture")
			}
			rows[0]["label"], rows[0]["interval_seconds"] = next.Label, float64(600)
			want, _ := json.Marshal(rows)
			rows = nil
			if json.Unmarshal(after, &rows) != nil {
				t.Fatal("invalid stored data")
			}
			got, _ := json.Marshal(rows)
			if !bytes.Equal(want, got) {
				t.Fatal("edit altered a protected field, metadata or another workspace")
			}
			if out, err := edit.Execute(t.Context(), pausedEdit(d.Revision, `"label":"Stale"`)); !errors.Is(err, errAutomationConflict) || out != "" {
				t.Fatalf("stale revision accepted: %q, %v", out, err)
			}
		})
	}
}

func TestAutomationManageWorkspaceAndStrictInputs(t *testing.T) {
	a := pausedFixture(t, true)
	before := readPausedFixture(t, a)
	d := pausedDetail(t, a)
	edit := automationEdit{a}
	for _, bad := range []string{
		`"label":""`, `"label":"  "`, `"label":"unsafe\nname"`, `"label":"x\u202ey"`,
		`"label":"$(x)"`, `"label":"../another"`, `"label":"` + strings.Repeat("x", 81) + `"`,
		`"label":17`, `"Label":"other"`, `"id":"automation-2"`, `"label":"test","label":"other"`,
		`"label":"New","interval_seconds":null`, `"interval_seconds":"600"`, `"interval_seconds":0`,
		`"interval_seconds":59`, `"interval_seconds":9223372037`, `"interval_seconds":60.5`,
		`"daily_time":"11:15"`, `"interval_seconds":120,"weekly_time":"01:02","weekly_day":"friday"`,
		`"interval_seconds":300`, `"label":"Synthetic"`,
	} {
		if out, err := edit.Execute(t.Context(), pausedEdit(d.Revision, bad)); err == nil || out != "" {
			t.Errorf("accepted %s", bad)
		}
	}
	for _, key := range []string{"action", "kind", "command", "message", "monitor", "source", "workDir", "workdir", "status", "nextRunAt", "resume", "enabled", "revision"} {
		change := fmt.Sprintf(`"label":"New",%q:"forbidden"`, key)
		if out, err := edit.Execute(t.Context(), pausedEdit(d.Revision, change)); err == nil || out != "" {
			t.Errorf("accepted protected key %q", key)
		}
	}
	for _, raw := range []string{`null`, `{}`, `{"id":"automation-01"}`, `{"id":"automation-1","ID":"automation-1"}`, `{"id":"automation-1","workDir":"."}`, `{"id":"automation-1"}{}`} {
		if _, err := (automationViewTool{a}).Execute(t.Context(), []byte(raw)); err == nil {
			t.Errorf("accepted view args %s", raw)
		}
	}
	for _, root := range []string{"", ".", a.workDir + "-other", filepath.Join(a.workDir, "child"), a.workDir + "/child/.."} {
		foreign := a
		foreign.workDir = root
		if out, err := (automationViewTool{foreign}).Execute(t.Context(), []byte(`{"id":"automation-1"}`)); !errors.Is(err, errAutomationMissing) || out != "" {
			t.Errorf("foreign view: %q, %v", out, err)
		}
		if out, err := (automationEdit{foreign}).Execute(t.Context(), pausedEdit(d.Revision, `"label":"New"`)); !errors.Is(err, errAutomationMissing) || out != "" {
			t.Errorf("foreign edit: %q, %v", out, err)
		}
	}
	if !bytes.Equal(before, readPausedFixture(t, a)) || d != pausedDetail(t, a) {
		t.Fatal("rejected request changed the fixture")
	}
}

func TestAutomationManageExistingFrequencyOnly(t *testing.T) {
	base := automationItem{Status: "paused", Action: "notify", Message: "PRIVATE-MESSAGE", Label: "Synthetic"}
	daily, weekly, monitor := base, base, base
	daily.Kind, daily.DailyTime = "daily", "09:15"
	weekly.Kind, weekly.WeeklyDay, weekly.WeeklyTime = "weekly", "saturday", "12:00"
	monitor.Kind, monitor.IntervalSeconds, monitor.Monitor = "monitor", 600, "PRIVATE-MONITOR"
	for _, tt := range []struct {
		item   automationItem
		change string
		want   string
	}{
		{daily, `"daily_time":"23:59"`, "daily 23:59"},
		{daily, `"daily_time":"24:00"`, ""},
		{daily, `"daily_time":"1:00"`, ""},
		{daily, `"daily_time":"02:30","interval_seconds":60`, ""},
		{weekly, `"weekly_day":"sunday","weekly_time":"00:00"`, "weekly sunday 00:00"},
		{weekly, `"weekly_day":"monday"`, ""},
		{weekly, `"weekly_day":"holiday","weekly_time":"13:00"`, ""},
		{weekly, `"weekly_day":"monday","weekly_time":"03:60"`, ""},
		{monitor, `"interval_seconds":60`, "monitor every 60s"},
		{monitor, `"interval_seconds":-1`, ""},
	} {
		p, err := permission.ParseAutomationArgs(pausedEdit(strings.Repeat("0", 64), tt.change), true)
		if err != nil {
			if tt.want == "" {
				continue
			}
			t.Fatal(err)
		}
		next, err := editedAutomation(tt.item, p)
		if tt.want == "" {
			if err == nil {
				t.Errorf("accepted %s", tt.change)
			}
			continue
		}
		detail := automationDetail(next, "")
		if err != nil || detail.Schedule != tt.want || detail.Monitor != "" ||
			next.Kind != tt.item.Kind || next.Monitor != tt.item.Monitor || next.Message != base.Message ||
			next.Status != "paused" || next.cancel != nil || !next.NextRunAt.IsZero() {
			t.Fatalf("incorrect frequency update for %s: %+v %v", tt.change, detail, err)
		}
	}
	badAction, badSchedule, busy, mixed := daily, daily, daily, daily
	badAction.Action = "unsupported"
	badSchedule.IntervalSeconds = 60
	busy.cancel = func() { t.Error("called cancellation hook") }
	mixed.Command = "PRIVATE-COMMAND"
	for _, item := range []automationItem{badAction, badSchedule, busy, mixed} {
		if _, err := editedAutomation(item, permission.AutomationArgs{Label: &base.Label}); err == nil {
			t.Error("accepted invalid or busy record")
		}
	}
}

func TestAutomationManageFailedCommitIsNotPublished(t *testing.T) {
	a := pausedFixture(t, true)
	d := pausedDetail(t, a)
	before := readPausedFixture(t, a)
	raw := pausedEdit(d.Revision, `"label":"Replacement"`)
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	if out, err := (automationEdit{a}).Execute(ctx, raw); !errors.Is(err, context.Canceled) || out != "" {
		t.Fatalf("cancelled edit: %q %v", out, err)
	}
	if err := os.Chmod(a.path(), 0o400); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.Chmod(a.path(), 0o600) })
	if out, err := (automationEdit{a}).Execute(t.Context(), raw); !errors.Is(err, errAutomationSave) || out != "" {
		t.Fatalf("read-only backing file reported success: %q %v", out, err)
	}
	if !bytes.Equal(before, readPausedFixture(t, a)) || pausedDetail(t, a) != d {
		t.Fatal("failed save changed live or persisted state")
	}
	files, err := os.ReadDir(filepath.Dir(a.path()))
	if err != nil || len(files) != 1 {
		t.Fatal("failed save left temporary files")
	}
}

func TestAutomationManageStorageConflicts(t *testing.T) {
	a := pausedFixture(t, true)
	d := pausedDetail(t, a)
	before := readPausedFixture(t, a)
	for _, changed := range [][]byte{
		bytes.Replace(before, []byte("PRIVATE-SOURCE"), []byte("OTHER-SOURCE"), 1),
		bytes.Replace(before, []byte("PRIVATE-COMMAND"), []byte("OTHER-COMMAND"), 1),
		bytes.Replace(before, []byte("automation-2"), []byte("automation-1"), 1),
		bytes.Replace(before, []byte(`"label":"Synthetic"`), []byte(`"label":"Synthetic","LABEL":"Synthetic"`), 1),
	} {
		if err := os.WriteFile(a.path(), changed, 0o600); err != nil {
			t.Fatal(err)
		}
		out, err := (automationEdit{a}).Execute(t.Context(), pausedEdit(d.Revision, `"label":"Replacement"`))
		if !errors.Is(err, errAutomationConflict) || out != "" || !bytes.Equal(changed, readPausedFixture(t, a)) {
			t.Fatalf("conflicting storage overwritten: %q %v", out, err)
		}
	}
	if err := replaceAutomationSnapshot(t.Context(), a.path(), before, before); !errors.Is(err, errAutomationConflict) {
		t.Fatalf("last-moment file conflict not detected: %v", err)
	}
}

func TestAutomationManageConcurrentEditors(t *testing.T) {
	a := pausedFixture(t, true)
	d := pausedDetail(t, a)
	var wg sync.WaitGroup
	errs := make(chan error, 2)
	for _, change := range []string{`"label":"First"`, `"label":"Second"`} {
		wg.Go(func() {
			_, err := (automationEdit{a}).Execute(t.Context(), pausedEdit(d.Revision, change))
			errs <- err
		})
	}
	wg.Wait()
	e1, e2 := <-errs, <-errs
	if !((e1 == nil && errors.Is(e2, errAutomationConflict)) || (e2 == nil && errors.Is(e1, errAutomationConflict))) {
		t.Fatalf("want one committed edit and one conflict: %v, %v", e1, e2)
	}
	committed := pausedDetail(t, a)
	cold := a
	cold.store = newAutomationStore()
	if committed == d || pausedDetail(t, cold) != committed {
		t.Fatal("disk snapshot does not match the successful edit")
	}
}

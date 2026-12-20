package hosttools

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/nanbo0ne/O.R.C.A-for-Windows/internal/config"
	"github.com/nanbo0ne/O.R.C.A-for-Windows/internal/permission"
)

func automationCreatorForTest(t *testing.T, enabled bool) automationCreate {
	t.Helper()
	settings := config.DefaultToolLibrarySettings()
	settings.HostSystemToolsEnabled = enabled
	for _, tl := range Tools(t.TempDir(), settings) {
		if create, ok := tl.(automationCreate); ok {
			return create
		}
	}
	t.Fatal("automation_create must remain available for reminders")
	return automationCreate{}
}

func TestAutomationCommandToolVisibility(t *testing.T) {
	for _, enabled := range []bool{false, true} {
		create := automationCreatorForTest(t, enabled)
		var schema struct {
			Properties map[string]struct {
				Enum []string `json:"enum"`
			} `json:"properties"`
		}
		if err := json.Unmarshal(create.Schema(), &schema); err != nil {
			t.Fatal(err)
		}
		want := []string{"notify"}
		if enabled {
			want = append(want, "host_command")
		}
		if got := schema.Properties["action"].Enum; !slices.Equal(got, want) {
			t.Errorf("enabled=%t: actions=%v, want %v", enabled, got, want)
		}
		if _, ok := schema.Properties["command"]; ok != enabled {
			t.Errorf("enabled=%t: command property present=%t", enabled, ok)
		}
		if strings.Contains(create.Description(), "host_command") != enabled {
			t.Errorf("enabled=%t: host_command visibility in description is incorrect", enabled)
		}
		if _, ok := schema.Properties["message"]; !ok || create.ReadOnly() {
			t.Error("reminders must retain the message field and require write approval")
		}
	}
}

// Stop at prepare: even a failed assertion cannot add data or start a worker.
func TestAutomationCommandCreateRequiresBothChecks(t *testing.T) {
	args := json.RawMessage(`{"action":"host_command","interval_seconds":60,"monitor":"fixture","command":"SYNTHETIC_ONLY"}`)
	for _, tc := range []struct {
		name             string
		registered, live bool
		readErr, want    error
	}{
		{"disabled", false, false, nil, errAutomationHostDisabled},
		{"stale disabled tool", false, true, nil, errAutomationHostDisabled},
		{"disabled during approval", true, false, nil, errAutomationHostDisabled},
		{"policy error", true, true, errors.New("private fixture"), errAutomationHostPolicy},
		{"enabled", true, true, nil, nil},
	} {
		t.Run(tc.name, func(t *testing.T) {
			create := automationCreatorForTest(t, tc.registered)
			reads := 0
			item, err := create.prepare(args, func(root string) (automationHostPolicy, error) {
				reads++
				if root != create.workDir {
					t.Errorf("checked a different workspace: %q", root)
				}
				return automationHostPolicy{enabled: tc.live}, tc.readErr
			})
			wantReads := 0
			if tc.registered {
				wantReads = 1
			}
			if !errors.Is(err, tc.want) || reads != wantReads {
				t.Fatalf("reads=%d err=%v; want reads=%d err=%v", reads, err, wantReads, tc.want)
			}
			if err != nil {
				if item != nil || strings.Contains(err.Error(), "private fixture") {
					t.Fatal("rejected input returned an item or sensitive diagnostics")
				}
				return
			}
			if item == nil || item.Kind != "monitor" || item.Command != "SYNTHETIC_ONLY" ||
				item.Action != "host_command" || item.WorkDir != create.workDir {
				t.Fatalf("lost command details: %+v", item)
			}
		})
	}
}

func TestAutomationCommandNotifyOnly(t *testing.T) {
	create := automationCreatorForTest(t, false)
	noRead := func(string) (automationHostPolicy, error) {
		t.Fatal("notification-only tool must not consult host settings")
		return automationHostPolicy{}, nil
	}
	for _, input := range []string{
		`{"action":"HOST_COMMAND","command":"fixture","interval_seconds":60}`,
		`{"action":" host_command ","command":"fixture","interval_seconds":60}`,
		`{"action":"notify","message":"fixture","command":"fixture","interval_seconds":60}`,
		`{"action":"notify","Action":"host_command","Command":"fixture","weekly_day":"monday","weekly_time":"12:00"}`,
		`{"action":"host_command","command":"fixture","daily_time":"12:00"}`,
	} {
		if item, err := create.prepare(json.RawMessage(input), noRead); item != nil || err == nil {
			t.Errorf("accepted forged arguments %s", input)
		}
	}
	item, err := create.prepare(json.RawMessage(`{"action":"notify","message":"fixture","interval_seconds":60}`), noRead)
	if err != nil || item == nil || item.Action != "notify" || item.Message != "fixture" || item.Command != "" {
		t.Fatalf("reminder changed: item=%+v err=%v", item, err)
	}
}

func TestAutomationCommandResumeRechecksRecord(t *testing.T) {
	store := newAutomationStore()
	item := &automationItem{ID: "fixture", Action: "host_command", WorkDir: t.TempDir(), Status: "paused"}
	store.items[item.ID] = item
	candidate := func(read automationHostToolsReader) (*automationItem, error) {
		store.mu.Lock()
		defer store.mu.Unlock()
		return store.resumeCandidateLocked(item.ID, read)
	}
	got, err := candidate(func(root string) (automationHostPolicy, error) {
		if root != item.WorkDir {
			t.Error("checked the wrong workspace")
		}
		return automationHostPolicy{}, nil
	})
	if got != nil || !errors.Is(err, errAutomationHostDisabled) || item.Status != "paused" {
		t.Fatalf("disabled resume returned %+v, %v", got, err)
	}
	got, err = candidate(func(string) (automationHostPolicy, error) {
		if !store.mu.TryLock() {
			t.Error("store lock held across policy lookup")
			return automationHostPolicy{}, nil
		}
		defer store.mu.Unlock()
		replacement := *item
		replacement.Label = "changed"
		store.items[item.ID] = &replacement
		return automationHostPolicy{enabled: true}, nil
	})
	if got != nil || !errors.Is(err, errAutomationConflict) {
		t.Fatalf("stale resume returned %+v, %v", got, err)
	}
	store.items[item.ID].Action = "notify"
	if got, err := candidate(nil); err != nil || got != store.items[item.ID] {
		t.Fatalf("reminder depends on host tools: %v", err)
	}
}

func TestAutomationCommandDispatchChecksEveryTime(t *testing.T) {
	root := t.TempDir()
	item := &automationItem{Action: "host_command", WorkDir: root, Status: "paused", Result: "previous"}
	allowed := true
	read := func(dir string) (automationHostPolicy, error) {
		if dir != root {
			t.Fatal("checked the wrong owner")
		}
		return automationHostPolicy{enabled: allowed}, nil
	}
	calls := 0
	stub := func(context.Context, *automationItem) (string, error) {
		calls++
		return "fixture", nil
	}
	ctx := context.Background()
	if out, err := runAutomationCommand(ctx, item, read, stub); err != nil || out != "fixture" || calls != 1 {
		t.Fatalf("enabled dispatch: out=%q err=%v calls=%d", out, err, calls)
	}
	allowed = false
	_, err := runAutomationCommand(ctx, item, read, stub)
	last := time.Unix(123, 0)
	if !errors.Is(err, errAutomationHostDisabled) || !pauseBlockedAutomation(item, err, last) ||
		item.Status != "paused" || item.Error == "" || item.Result != "previous" || item.LastRunAt != last || !item.NextRunAt.IsZero() {
		t.Fatalf("blocked dispatch lost state: item=%+v err=%v", item, err)
	}
	if pauseBlockedAutomation(item, errors.New("ordinary failure"), last) {
		t.Fatal("ordinary failure was treated as a permission change")
	}
	_, err = runAutomationCommand(ctx, item, func(string) (automationHostPolicy, error) {
		return automationHostPolicy{enabled: true}, errors.New("private fixture")
	}, stub)
	if !errors.Is(err, errAutomationHostPolicy) || !pauseBlockedAutomation(item, err, last) ||
		strings.Contains(item.Error, "private fixture") {
		t.Fatalf("policy failure did not pause safely: %v", err)
	}
	cancelCtx, cancel := context.WithCancel(ctx)
	defer cancel()
	_, err = runAutomationCommand(cancelCtx, item, func(string) (automationHostPolicy, error) {
		cancel()
		return automationHostPolicy{enabled: true}, nil
	}, stub)
	if !errors.Is(err, context.Canceled) {
		t.Fatalf("cancelled during policy lookup: %v", err)
	}
	for _, dir := range []string{"", "relative", "//fixture/share", root + "/../outside"} {
		item.WorkDir = dir
		if _, err := runAutomationCommand(ctx, item, read, stub); !errors.Is(err, errAutomationHostPolicy) {
			t.Errorf("invalid legacy workspace %q: %v", dir, err)
		}
	}
	if calls != 1 {
		t.Errorf("blocked dispatch reached native substitute: calls=%d", calls)
	}
}

func TestAutomationCommandSyntheticSettings(t *testing.T) {
	dir := t.TempDir()
	fixture := func(name, text string) string {
		path := filepath.Join(dir, name)
		if err := os.WriteFile(path, []byte("[tool_library]\n"+text+"\n"), 0600); err != nil {
			t.Fatal(err)
		}
		return path
	}
	on := fixture("enabled.toml", "host_system_tools_enabled = true")
	off := fixture("disabled.toml", "host_system_tools_enabled = false")
	unrelated := fixture("unrelated.toml", "web_search_enabled = false")
	invalid := fixture("invalid.toml", "host_system_tools_enabled = 'private fixture'")
	missing := filepath.Join(dir, "missing.toml")
	for _, tc := range []struct {
		sources []string
		want    bool
		wantErr error
	}{
		{[]string{"", missing}, true, nil},
		{[]string{on, off, unrelated, missing}, false, nil},
		{[]string{off, on}, true, nil},
		{[]string{on, invalid}, false, errAutomationHostPolicy},
		{[]string{dir}, false, errAutomationHostPolicy},
	} {
		got, err := automationHostToolsFromSources(tc.sources...)
		if got.enabled != tc.want || !errors.Is(err, tc.wantErr) {
			t.Errorf("sources %v: got %t, %v; want %t, %v", tc.sources, got.enabled, err, tc.want, tc.wantErr)
		}
	}
}

// Only the command policy is being exercised. No store load, timer, approval
// side effect or platform executor is reachable from these test doubles.
func TestAutomationCommandPermissions(t *testing.T) {
	for _, tc := range []struct {
		name, rules string
		deny        bool
	}{
		{"tool deny wins over allow", "mode = 'allow'\nallow = ['host_command']\ndeny = ['host_command']", true},
		{"default deny with creation allowed", "mode = 'deny'\nallow = ['automation_create']", true},
		{"matching command glob", "deny = ['host_command(SYNTHETIC_*)']", true},
		{"matching literal", "deny = ['host_command=SYNTHETIC_ONLY']", true},
		{"different command", "deny = ['host_command(OTHER_*)']", false},
		{"ordinary ask", "mode = 'ask'", false},
		{"host exception to default deny", "mode = 'deny'\nallow = ['automation_create', 'host_command=SYNTHETIC_ONLY']", false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			create := automationCreatorForTest(t, true)
			path := filepath.Join(create.workDir, "synthetic.toml")
			data := "[tool_library]\nhost_system_tools_enabled = true\n[permissions]\n" + tc.rules + "\n"
			if err := os.WriteFile(path, []byte(data), 0600); err != nil {
				t.Fatal(err)
			}
			read := func(root string) (automationHostPolicy, error) {
				if root != create.workDir {
					t.Error("permission lookup used another workspace")
				}
				return automationHostToolsFromSources(path)
			}
			args := json.RawMessage(`{"action":"host_command","command":"SYNTHETIC_ONLY","interval_seconds":60}`)
			var wantErr error
			if tc.deny {
				wantErr = errAutomationHostDenied
			}
			candidate, createErr := create.prepare(args, read)
			if !errors.Is(createErr, wantErr) || (candidate == nil) != tc.deny {
				t.Errorf("creation: deny=%t, err=%v", tc.deny, createErr)
			}
			item := &automationItem{ID: "synthetic", Status: "paused", Action: "host_command", Command: "SYNTHETIC_ONLY", WorkDir: create.workDir}
			store := newAutomationStore()
			store.items[item.ID] = item
			store.mu.Lock()
			resumed, resumeErr := store.resumeCandidateLocked(item.ID, read)
			store.mu.Unlock()
			if !errors.Is(resumeErr, wantErr) || (resumed == nil) != tc.deny {
				t.Errorf("resume: deny=%t, err=%v", tc.deny, resumeErr)
			}
			called := false
			_, runErr := runAutomationCommand(context.Background(), item, read, func(context.Context, *automationItem) (string, error) {
				called = true
				return "stub", nil
			})
			if !errors.Is(runErr, wantErr) || called == tc.deny {
				t.Errorf("dispatch: deny=%t, stub called=%t, err=%v", tc.deny, called, runErr)
			}
			if tc.deny && !pauseBlockedAutomation(item, runErr, time.Time{}) {
				t.Error("permission rejection must pause, not fail or retry")
			}
		})
	}
}

func TestAutomationCommandRevokedAfterApproval(t *testing.T) {
	create := automationCreatorForTest(t, true)
	base := filepath.Join(create.workDir, "base.toml")
	overlay := filepath.Join(create.workDir, "overlay.toml")
	if err := os.WriteFile(overlay, []byte("[permissions]\nallow = ['host_command']\n"), 0600); err != nil {
		t.Fatal(err)
	}
	read := func(string) (automationHostPolicy, error) {
		return automationHostToolsFromSources(base, overlay)
	}
	args := json.RawMessage(`{"action":"host_command","command":"  SYNTHETIC_ONLY  ","interval_seconds":60}`)
	item, err := create.prepare(args, read)
	if err != nil {
		t.Fatal(err)
	}
	item.Status = "paused"
	if err := os.WriteFile(base, []byte("[permissions]\ndeny = ['host_command=SYNTHETIC_ONLY']\n"), 0600); err != nil {
		t.Fatal(err)
	}
	_, err = runAutomationCommand(context.Background(), item, read, func(context.Context, *automationItem) (string, error) {
		t.Fatal("stale approval or whitespace bypassed the new deny")
		return "", nil
	})
	if !errors.Is(err, errAutomationHostDenied) || strings.Contains(err.Error(), "SYNTHETIC_ONLY") {
		t.Fatalf("expected a sanitized permission rejection, got %v", err)
	}
}

func TestAutomationCommandCreationApprovalRemainsIndependent(t *testing.T) {
	create := automationCreatorForTest(t, true)
	args := json.RawMessage(`{"action":"host_command","command":"SYNTHETIC_ONLY","interval_seconds":60}`)
	for _, tc := range []struct {
		deny []string
		want permission.Decision
	}{
		{nil, permission.Ask},
		{[]string{"automation_create"}, permission.Deny},
	} {
		policy := permission.New("ask", []string{"host_command"}, nil, tc.deny)
		if got := policy.Decide(create.Name(), create.ReadOnly(), args); got != tc.want {
			t.Errorf("host allow changed creation decision: got %v, want %v", got, tc.want)
		}
	}
}

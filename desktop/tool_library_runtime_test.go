package main

import (
	"context"
	"errors"
	"io"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/nanbo0ne/O.R.C.A-for-Windows/internal/boot"
	"github.com/nanbo0ne/O.R.C.A-for-Windows/internal/config"
	"github.com/nanbo0ne/O.R.C.A-for-Windows/internal/control"
	"github.com/nanbo0ne/O.R.C.A-for-Windows/internal/jobs"
	"github.com/nanbo0ne/O.R.C.A-for-Windows/internal/provider"
)

// These tests use real Desktop boot and controller submission. This provider
// has no endpoint, credentials, browser, model discovery or network transport.
type libraryProbe struct {
	requests chan provider.Request
	release  chan struct{}
	pause    atomic.Pointer[libraryBuildPause]
}

type libraryBuildPause struct {
	started chan struct{}
	resume  chan struct{}
}

var currentLibraryProbe atomic.Pointer[libraryProbe]

func init() {
	provider.Register("desktop-library-test", func(provider.Config) (provider.Provider, error) {
		if p := currentLibraryProbe.Load(); p != nil {
			if pause := p.pause.Swap(nil); pause != nil {
				close(pause.started)
				select {
				case <-pause.resume:
				case <-time.After(10 * time.Second):
					return nil, errors.New("test build did not resume")
				}
			}
			return p, nil
		}
		return nil, errors.New("missing test provider")
	})
}

func (*libraryProbe) Name() string { return "desktop-library-test" }

func (p *libraryProbe) Stream(ctx context.Context, r provider.Request) (<-chan provider.Chunk, error) {
	select {
	case p.requests <- r:
	case <-ctx.Done():
		return nil, ctx.Err()
	}
	if strings.Contains(r.Messages[len(r.Messages)-1].Content, "hold-fixture") {
		select {
		case <-p.release:
		case <-ctx.Done():
			return nil, ctx.Err()
		}
	}
	out := make(chan provider.Chunk, 2)
	if last := r.Messages[len(r.Messages)-1]; last.Role == provider.RoleUser && strings.Contains(last.Content, "discover-native-fixture") {
		out <- provider.Chunk{Type: provider.ChunkToolCall, ToolCall: &provider.ToolCall{
			ID: "discover-native", Name: "tool_search", Arguments: `{"query":"host_command"}`,
		}}
	} else {
		out <- provider.Chunk{Type: provider.ChunkText, Text: "synthetic answer"}
	}
	out <- provider.Chunk{Type: provider.ChunkDone}
	close(out)
	return out, nil
}

func (p *libraryProbe) next(t *testing.T) provider.Request {
	t.Helper()
	select {
	case r := <-p.requests:
		return r
	case <-time.After(5 * time.Second):
		t.Fatal("no request reached the synthetic provider")
		return provider.Request{}
	}
}

func libraryFixture(t *testing.T) (*App, *libraryProbe) {
	t.Helper()
	home := isolateDesktopUserDirs(t)
	t.Setenv("LOCALAPPDATA", home)
	t.Setenv("XDG_CACHE_HOME", home)
	t.Chdir(home)
	path := config.UserConfigPath()
	if err := os.MkdirAll(filepath.Dir(path), 0700); err != nil {
		t.Fatal(err)
	}
	const raw = `default_model = "fake/synthetic"
[agent]
auto_plan = "off"
[codegraph]
enabled = false
[lsp]
enabled = false
[[providers]]
name = "fake"
kind = "desktop-library-test"
keyless = true
model = "synthetic"
context_window = 65536
`
	if err := os.WriteFile(path, []byte(raw), 0600); err != nil {
		t.Fatal(err)
	}
	probe := &libraryProbe{requests: make(chan provider.Request, 12), release: make(chan struct{})}
	currentLibraryProbe.Store(probe)
	app := &App{
		tabs: map[string]*WorkspaceTab{}, sessionGate: newSessionExecutionGate(),
		ctx: context.Background(), readyHook: func() {},
	}
	app.sessionGate.admit = app.beginAppWork
	app.conversationBroker = NewConversationBroker(app)
	t.Cleanup(func() {
		for _, tab := range app.tabs {
			if ctrl := tab.Ctrl; ctrl != nil {
				ctrl.Cancel()
				waitLibraryIdle(t, ctrl)
				ctrl.Close()
			}
		}
		currentLibraryProbe.Store(nil)
	})
	return app, probe
}

func libraryTab(t *testing.T, app *App, id, scope string) *WorkspaceTab {
	t.Helper()
	tab := &WorkspaceTab{
		ID: id, TopicID: id, Scope: scope, WorkspaceRoot: t.TempDir(), Ready: true,
		model: "fake/synthetic", promptMode: promptModeAssistant, mode: "normal",
		toolApprovalMode: control.ToolApprovalAsk,
	}
	if scope == scopeAutomation {
		main, err := app.ensureAutomationMainTopic()
		if err != nil {
			t.Fatal(err)
		}
		tab.TopicID, tab.WorkspaceRoot = main.ID, automationWorkspaceRoot()
	}
	app.tabs[id] = tab
	app.tabOrder = append(app.tabOrder, id)
	app.activeTabID = id
	dir := t.TempDir()
	built, err := app.prepareTabController(tab, boot.Options{SessionDir: dir, Model: tab.model})
	if err != nil {
		t.Fatal(err)
	}
	tab.SessionPath = filepath.Join(dir, "synthetic.jsonl")
	built.ctrl.SetSessionPath(tab.SessionPath)
	app.mu.Lock()
	built.installLocked(tab)
	app.mu.Unlock()
	return tab
}

func waitLibraryIdle(t *testing.T, c *control.Controller) {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	if err := c.WaitIdle(ctx); err != nil {
		t.Fatal(err)
	}
}

func libraryHas(r provider.Request, name string) bool {
	return slices.ContainsFunc(r.Tools, func(s provider.ToolSchema) bool { return s.Name == name })
}

func TestToolLibraryRefreshBusyAndIndependentTabs(t *testing.T) {
	a, p := libraryFixture(t)
	other := libraryTab(t, a, "other", "project")
	active := libraryTab(t, a, "active", "project")
	old, inactive := active.Ctrl, other.Ctrl
	path, identity := old.SessionPath(), old.SessionIdentity()
	if err := a.SubmitToTab(active.ID, "hold-fixture"); err != nil {
		t.Fatal(err)
	}
	first := p.next(t)
	if !libraryHas(first, "exec_command") || !libraryHas(first, "read_pdf") {
		t.Fatal("fresh assistant did not expose expected tools")
	}
	settings := config.DefaultToolLibrarySettings()
	settings.HostSystemToolsEnabled = false
	if err := a.SetToolLibrarySettings(settings); err != nil {
		t.Fatal(err)
	}
	settings.DocumentToolsEnabled = false
	if err := a.SetToolLibrarySettings(settings); err != nil {
		t.Fatal(err)
	}
	if active.Ctrl != old || !old.Running() || inactive != other.Ctrl {
		t.Fatal("saving replaced a running or unrelated controller")
	}
	close(p.release)
	waitLibraryIdle(t, old)
	if err := a.SubmitDisplayToTab(active.ID, "second", "second"); err != nil {
		t.Fatal(err)
	}
	next := p.next(t)
	waitLibraryIdle(t, active.Ctrl)
	if libraryHas(next, "exec_command") || libraryHas(next, "read_pdf") || !libraryHas(next, "workflow") ||
		strings.Contains(systemPromptFrom(next.Messages), "Use exec_command for commands") {
		t.Fatal("next request saw stale tools or instructions")
	}
	if active.Ctrl == old || active.Ctrl.SessionPath() != path || active.Ctrl.SessionIdentity() != identity ||
		!slices.ContainsFunc(next.Messages, func(m provider.Message) bool { return m.Content == "synthetic answer" }) {
		t.Fatal("refresh lost session identity, path or history")
	}
	fresh := active.Ctrl
	if err := a.SubmitToTab(other.ID, "inactive"); err != nil {
		t.Fatal(err)
	}
	if req := p.next(t); libraryHas(req, "exec_command") || libraryHas(req, "read_pdf") {
		t.Fatal("inactive tab missed pending settings")
	}
	waitLibraryIdle(t, other.Ctrl)
	if inactive == other.Ctrl || active.Ctrl != fresh || a.activeTabID != active.ID {
		t.Fatal("refresh replaced or activated the wrong tab")
	}
	if err := a.SubmitToTab(active.ID, "third"); err != nil {
		t.Fatal(err)
	}
	p.next(t)
	waitLibraryIdle(t, active.Ctrl)
	if active.Ctrl != fresh {
		t.Fatal("unchanged revision rebuilt twice")
	}
}

func TestToolLibraryOrcaRebuildAndLease(t *testing.T) {
	a, p := libraryFixture(t)
	tab := libraryTab(t, a, "orca", scopeAutomation)
	tab.askWorkflow, tab.stepThinking = true, true
	// A stale tab preference alone must never enable trusted automation.
	tab.toolApprovalMode = control.ToolApprovalYolo
	if err := a.rebuild(); err != nil {
		t.Fatal(err)
	}
	if tab.Ctrl.ToolApprovalMode() != control.ToolApprovalAsk || !tab.Ctrl.AskWorkflow() || !tab.Ctrl.StepThinking() {
		t.Fatal("untrusted Orca inherited full access or lost runtime choices")
	}
	grant := true
	tab.automationAccessOverride = &grant
	if err := a.SetEffortForTab(tab.ID, "auto"); err != nil {
		t.Fatal(err)
	}
	if tab.Ctrl.ToolApprovalMode() != control.ToolApprovalYolo {
		t.Fatal("effort rebuild lost the explicit automation grant")
	}
	settings := config.DefaultToolLibrarySettings()
	settings.WebSearchEnabled = false
	if err := a.SetToolLibrarySettings(settings); err != nil {
		t.Fatal(err)
	}
	release, err := a.sessionGate.Acquire(context.Background(), tab.SessionPath)
	if err != nil {
		t.Fatal(err)
	}
	defer release()
	if err := a.SubmitToTab(tab.ID, "check-fixture"); err != nil {
		t.Fatal(err)
	}
	key := canonicalExecutionPath(tab.SessionPath)
	deadline := time.Now().Add(5 * time.Second)
	for {
		a.sessionGate.mu.Lock()
		refs := a.sessionGate.locks[key].refs
		a.sessionGate.mu.Unlock()
		if refs == 2 {
			break
		}
		if len(p.requests) != 0 || time.Now().After(deadline) {
			t.Fatal("replacement controller did not join the tab's execution gate")
		}
		time.Sleep(time.Millisecond)
	}
	release()
	r := p.next(t)
	waitLibraryIdle(t, tab.Ctrl)
	for _, name := range []string{"automation_history", "conversation_list", "conversation_dispatch", "conversation_wait", "conversation_status", "conversation_create", "conversation_cancel", "conversation_read"} {
		if !libraryHas(r, name) {
			t.Errorf("Orca lost %s", name)
		}
	}
	for _, s := range r.Tools {
		if s.Name == "conversation_read" && !strings.Contains(string(s.Parameters), "conversation_id") {
			t.Fatal("conversation_read reverted to the locator-based local tool")
		}
	}
	if libraryHas(r, "bash") || libraryHas(r, "web_search") || tab.Ctrl.ToolApprovalMode() != control.ToolApprovalYolo ||
		!slices.ContainsFunc(r.Messages, func(m provider.Message) bool { return strings.Contains(m.Content, "Conversation index") }) {
		t.Fatal("wrong profile, stale tools, lost grant or missing live conversation index")
	}
}

func TestToolLibraryWorkspaceOverrideAndFailedRefresh(t *testing.T) {
	a, p := libraryFixture(t)
	a.ctx = nil // Synchronous test tab; no Wails frontend.
	tab := libraryTab(t, a, "overlaid", "project")
	project := projectConfigPathForRoot(tab.WorkspaceRoot)
	const overlay = "[tool_library]\nhost_system_tools_enabled = true\n"
	if err := os.WriteFile(project, []byte(overlay), 0600); err != nil {
		t.Fatal(err)
	}
	saved := config.DefaultToolLibrarySettings()
	saved.HostSystemToolsEnabled = false
	saved.WebSearchEnabled = false
	if err := a.SetToolLibrarySettings(saved); err != nil {
		t.Fatal(err)
	}
	effective, err := a.GetToolLibrarySettings()
	if err != nil || !effective.HostSystemToolsEnabled || effective.WebSearchEnabled ||
		!strings.Contains(toolLibraryOverride(saved, effective), "主机系统=开") || toolLibraryOverride(saved, saved) != "" {
		t.Fatalf("override not reported correctly: %+v %v", effective, err)
	}
	if raw, err := os.ReadFile(project); err != nil || string(raw) != overlay {
		t.Fatal("saving global settings modified the workspace override")
	}
	old := tab.Ctrl
	if err := os.WriteFile(project, []byte("[invalid"), 0600); err != nil {
		t.Fatal(err)
	}
	if err := a.SubmitToTab(tab.ID, "must not send"); err == nil || old != tab.Ctrl || old.Running() || len(p.requests) != 0 {
		t.Fatal("failed refresh fell through to stale controller")
	}
	if err := os.WriteFile(project, []byte(overlay), 0600); err != nil {
		t.Fatal(err)
	}
	task := &DispatchTask{ID: "dispatch", Status: "queued", targetTabID: tab.ID, targetCtrl: old, targetSessionPath: old.SessionPath(), done: make(chan struct{})}
	// The replacement controller publishes its committed answer through the
	// tab sink, just as it does for a normal workspace dispatch.
	tab.sink = &tabEventSink{tabID: tab.ID, app: a}
	a.conversationBroker.tasks[task.ID] = task
	a.conversationBroker.runDispatch(task, tab, &sync.Mutex{}, "dispatch-fixture")
	waitForAutosaveIdle(t, tab)
	if task.Status != "completed" || task.Result != "synthetic answer" || task.targetCtrl != tab.Ctrl || tab.Ctrl == old {
		t.Fatalf("dispatch did not bind refreshed target: %s %s", task.Status, task.Error)
	}
	if r := p.next(t); !libraryHas(r, "exec_command") || libraryHas(r, "web_search") || libraryHas(r, "conversation_dispatch") {
		t.Fatal("dispatched request did not use target workspace's effective tools")
	}
	stale := &DispatchTask{Status: "queued", targetCtrl: old, targetSessionPath: old.SessionPath(), done: make(chan struct{})}
	a.conversationBroker.runDispatch(stale, tab, &sync.Mutex{}, "stale")
	if stale.Status != "failed" || len(p.requests) > 0 {
		t.Fatal("stale dispatch continued on an unrelated controller")
	}
}

func TestToolLibrarySaveSupersedesInFlightRefresh(t *testing.T) {
	a, p := libraryFixture(t)
	tab := libraryTab(t, a, "target", "project")
	before := tab.Ctrl
	settings := config.DefaultToolLibrarySettings()
	settings.DocumentToolsEnabled = false
	if err := a.SetToolLibrarySettings(settings); err != nil {
		t.Fatal(err)
	}
	pause := &libraryBuildPause{make(chan struct{}), make(chan struct{})}
	p.pause.Store(pause)
	proceed := sync.OnceFunc(func() { close(pause.resume) })
	defer proceed()
	result := make(chan error, 1)
	go func() { result <- a.SubmitToTab(tab.ID, "stale build") }()
	select {
	case <-pause.started:
	case err := <-result:
		t.Fatalf("submission did not reach rebuild: %v", err)
	case <-time.After(5 * time.Second):
		t.Fatal("no controller build")
	}
	settings.HostSystemToolsEnabled = false
	err := a.SetToolLibrarySettings(settings)
	proceed()
	submitErr := <-result
	if err != nil || !errors.Is(submitErr, errToolLibraryChanged) || tab.Ctrl != before || len(p.requests) != 0 {
		t.Fatalf("stale controller published or input sent: save=%v submit=%v", err, submitErr)
	}
	if err := a.SubmitToTab(tab.ID, "latest"); err != nil {
		t.Fatal(err)
	}
	r := p.next(t)
	waitLibraryIdle(t, tab.Ctrl)
	if libraryHas(r, "exec_command") || libraryHas(r, "read_pdf") || tab.toolLibraryRevision != a.toolLibraryRevision {
		t.Fatal("retry failed to apply latest revision")
	}
}

func TestToolLibraryRefreshPinsImplicitTarget(t *testing.T) {
	a, p := libraryFixture(t)
	other := libraryTab(t, a, "other", "project")
	target := libraryTab(t, a, "target", "project")
	inactive := other.Ctrl
	settings := config.DefaultToolLibrarySettings()
	settings.WebSearchEnabled = false
	if err := a.SetToolLibrarySettings(settings); err != nil {
		t.Fatal(err)
	}
	pause := &libraryBuildPause{make(chan struct{}), make(chan struct{})}
	p.pause.Store(pause)
	proceed := sync.OnceFunc(func() { close(pause.resume) })
	defer proceed()
	result := make(chan error, 1)
	go func() { result <- a.SubmitDisplay("original display", "original input") }()
	select {
	case <-pause.started:
	case err := <-result:
		t.Fatalf("unexpected early return: %v", err)
	case <-time.After(5 * time.Second):
		t.Fatal("no rebuild")
	}
	a.mu.Lock()
	a.activeTabID = other.ID
	a.mu.Unlock()
	proceed()
	if err := <-result; err != nil {
		t.Fatal(err)
	}
	r := p.next(t)
	waitLibraryIdle(t, target.Ctrl)
	if other.Ctrl != inactive || a.activeTabID != other.ID || r.ConversationID != target.Ctrl.SessionIdentity() ||
		libraryHas(r, "web_search") || strings.Contains(systemPromptFrom(r.Messages), "Use web_search to find") {
		t.Fatal("implicit submission switched to the newly focused tab or stale settings")
	}
}

func TestToolLibraryRevocationWinsDuringRebuild(t *testing.T) {
	a, p := libraryFixture(t)
	cfg := config.LoadForEdit(config.UserConfigPath())
	cfg.Desktop.AutomationFullAccess = true
	if err := cfg.SaveTo(config.UserConfigPath()); err != nil {
		t.Fatal(err)
	}
	tab := libraryTab(t, a, "orca", scopeAutomation)
	if tab.Ctrl.ToolApprovalMode() != control.ToolApprovalYolo {
		t.Fatal("test requires initially trusted automation")
	}
	pause := &libraryBuildPause{make(chan struct{}), make(chan struct{})}
	p.pause.Store(pause)
	proceed := sync.OnceFunc(func() { close(pause.resume) })
	defer proceed()
	result := make(chan error, 1)
	go func() { result <- a.rebuild() }()
	select {
	case <-pause.started:
	case err := <-result:
		t.Fatalf("unexpected early return: %v", err)
	case <-time.After(5 * time.Second):
		t.Fatal("no rebuild")
	}
	// Apply the same in-memory revocation without restarting any bot gateway.
	a.mu.Lock()
	revoked := false
	tab.automationAccessOverride = &revoked
	tab.toolApprovalMode = control.ToolApprovalAsk
	tab.Ctrl.SetTrustedAutomationAccess(false)
	a.mu.Unlock()
	proceed()
	if err := <-result; err != nil {
		t.Fatal(err)
	}
	if tab.Ctrl.ToolApprovalMode() != control.ToolApprovalAsk || tab.Ctrl.AutoApproveTools() {
		t.Fatal("stale build restored full access after revocation")
	}
}

func TestToolLibraryFailedSaveDoesNotPublish(t *testing.T) {
	a, _ := libraryFixture(t)
	tab := libraryTab(t, a, "first", "project")
	old := tab.Ctrl
	const invalid = "[invalid"
	if err := os.WriteFile(config.UserConfigPath(), []byte(invalid), 0600); err != nil {
		t.Fatal(err)
	}
	if err := a.SetToolLibrarySettings(ToolLibrarySettings{}); err == nil {
		t.Fatal("malformed config was silently overwritten")
	}
	raw, err := os.ReadFile(config.UserConfigPath())
	if err != nil || string(raw) != invalid || a.toolLibraryRevision != 0 || old != tab.Ctrl {
		t.Fatal("failed save altered the config or published a revision")
	}
}

func TestToolLibraryPatchKeepsOverridesLocal(t *testing.T) {
	a, p := libraryFixture(t)
	tab := libraryTab(t, a, "project", "project")
	otherRoot := t.TempDir()
	path := config.ProjectConfigPath(tab.WorkspaceRoot)
	const overlay = "config_version = 12\n[tool_library]\nhost_system_tools_enabled = true\ndocument_tools_enabled = false\n"
	if err := os.WriteFile(path, []byte(overlay), 0600); err != nil {
		t.Fatal(err)
	}
	off := false
	if err := a.PatchToolLibrarySettings(map[string]*bool{"hostSystemToolsEnabled": &off}); err != nil {
		t.Fatal(err)
	}
	effective, err := a.GetToolLibrarySettings()
	if err != nil || !effective.HostSystemToolsEnabled || effective.DocumentToolsEnabled {
		t.Fatalf("bad layered fixture: %+v %v", effective, err)
	}
	if err := a.PatchToolLibrarySettings(map[string]*bool{"webSearchEnabled": &off}); err != nil {
		t.Fatal(err)
	}
	want := config.DefaultToolLibrarySettings()
	want.HostSystemToolsEnabled, want.WebSearchEnabled = false, false
	check := func() {
		t.Helper()
		global := config.LoadForEdit(config.UserConfigPath()).ToolLibrary
		other, err := readToolLibrary(otherRoot)
		if err != nil || global != want || other != want {
			t.Fatalf("project values leaked across roots: global=%+v other=%+v want=%+v err=%v", global, other, want, err)
		}
		if data, err := os.ReadFile(path); err != nil || string(data) != overlay {
			t.Fatal("project settings changed")
		}
	}
	check()
	// Also protect existing clients that still echo every effective setting.
	draft, err := a.GetToolLibrarySettings()
	if err != nil {
		t.Fatal(err)
	}
	draft.ProactiveToolUseEnabled = false
	if err := a.SetToolLibrarySettings(draft); err != nil {
		t.Fatal(err)
	}
	want.ProactiveToolUseEnabled = false
	check()
	if err := a.SubmitToTab(tab.ID, "discover-native-fixture"); err != nil {
		t.Fatal(err)
	}
	first := p.next(t)
	if !libraryHas(first, "exec_command") || !libraryHas(first, "tool_search") || libraryHas(first, "host_command") ||
		libraryHas(first, "read_pdf") || libraryHas(first, "web_search") {
		t.Fatal("initial catalog must defer the fallback shell and respect the effective project overlays")
	}
	r := p.next(t)
	waitLibraryIdle(t, tab.Ctrl)
	if !libraryHas(r, "host_command") || libraryHas(r, "read_pdf") || libraryHas(r, "web_search") {
		t.Fatal("discovery lost the native fallback or exposed disabled tools")
	}
	// Reversing only the masked user flag must preserve this controller.
	before := tab.Ctrl
	on := true
	if err := a.PatchToolLibrarySettings(map[string]*bool{"hostSystemToolsEnabled": &on}); err != nil {
		t.Fatal(err)
	}
	if err := a.SubmitToTab(tab.ID, "unchanged effective tools"); err != nil {
		t.Fatal(err)
	}
	p.next(t)
	waitLibraryIdle(t, tab.Ctrl)
	if before != tab.Ctrl || tab.toolLibraryRevision != a.toolLibraryRevision {
		t.Fatal("masked change unnecessarily discarded the tab's runtime")
	}
}

func TestToolLibraryPatchConcurrentAndInvalid(t *testing.T) {
	a, _ := libraryFixture(t)
	off := false
	results := make(chan error, 2)
	for _, key := range []string{"webSearchEnabled", "replRuntimeEnabled"} {
		go func() { results <- a.PatchToolLibrarySettings(map[string]*bool{key: &off}) }()
	}
	for range 2 {
		if err := <-results; err != nil {
			t.Fatal(err)
		}
	}
	got, err := a.GetToolLibrarySettings()
	if err != nil || got.WebSearchEnabled || got.REPLRuntimeEnabled || a.toolLibraryRevision != 2 {
		t.Fatalf("concurrent patches lost a write: %+v err=%v", got, err)
	}
	for _, patch := range []map[string]*bool{
		{"DocumentToolsEnabled": &off},
		{"hostSystemToolsEnabled": nil},
		{"documentToolsEnabled": &off, "unknown": &off},
	} {
		if err := a.PatchToolLibrarySettings(patch); err == nil {
			t.Fatalf("accepted invalid patch %v", patch)
		}
	}
	for _, patch := range []map[string]*bool{nil, {}, {"webSearchEnabled": &off}} {
		if err := a.PatchToolLibrarySettings(patch); err != nil {
			t.Fatal(err)
		}
	}
	if after, err := a.GetToolLibrarySettings(); err != nil || after != got || a.toolLibraryRevision != 2 {
		t.Fatal("invalid, empty or idempotent patch changed settings")
	}
}

func TestToolLibraryBackgroundJobAndRetirement(t *testing.T) {
	a, p := libraryFixture(t)
	manager := jobs.NewManager(nil)
	old := control.New(control.Options{Jobs: manager})
	tab := &WorkspaceTab{ID: "busy", Ctrl: old, Scope: "project", WorkspaceRoot: t.TempDir(), Ready: true}
	a.tabs[tab.ID] = tab
	a.activeTabID = tab.ID
	stopped := make(chan struct{})
	manager.Start("task", "synthetic", func(ctx context.Context, _ io.Writer) (string, error) {
		defer close(stopped)
		<-ctx.Done()
		return "", ctx.Err()
	})
	if err := a.SetToolLibrarySettings(ToolLibrarySettings{}); err != nil {
		t.Fatal(err)
	}
	if err := a.SubmitToTab(tab.ID, "busy"); err == nil || tab.Ctrl != old || len(old.Jobs()) != 1 {
		t.Fatal("refresh replaced the controller with live background work")
	}
	select {
	case <-stopped:
		t.Fatal("pending settings cancelled a running job")
	default:
	}
	old.Retire()
	waitLibraryIdle(t, old)
	if err := a.SubmitToTab(tab.ID, "retired"); !errors.Is(err, control.ErrControllerRetired) || len(p.requests) != 0 {
		t.Fatalf("retired controller was revived: %v", err)
	}
}

func TestToolLibraryQueuedSubmissionWaitsForIdleRefresh(t *testing.T) {
	a, p := libraryFixture(t)
	tab := libraryTab(t, a, "queued", "project")
	old := tab.Ctrl
	if err := a.SubmitToTab(tab.ID, "hold-fixture"); err != nil {
		t.Fatal(err)
	}
	if !libraryHas(p.next(t), "exec_command") {
		t.Fatal("expected the default library while the first request was running")
	}
	settings := config.DefaultToolLibrarySettings()
	settings.HostSystemToolsEnabled = false
	if err := a.SetToolLibrarySettings(settings); err != nil {
		t.Fatal(err)
	}
	a.mu.Lock()
	tab.pendingSubmitCount = 2
	epoch := tab.pendingSubmitEpoch
	a.mu.Unlock()
	done := make(chan struct{})
	go func() {
		defer close(done)
		a.drainRuntimeSubmits(tab, []pendingRuntimeSubmit{
			{input: "already accepted", epoch: epoch},
			{input: "also accepted", epoch: epoch},
		})
	}()
	select {
	case <-done:
		t.Fatal("busy refresh dropped the queue")
	case <-time.After(150 * time.Millisecond):
	}
	close(p.release)
	for _, want := range []string{"already accepted", "also accepted"} {
		r := p.next(t)
		if libraryHas(r, "exec_command") || !strings.Contains(r.Messages[len(r.Messages)-1].Content, want) {
			t.Fatal("the queue used the old library or submitted out of order")
		}
	}
	select {
	case <-done:
	case <-time.After(8 * time.Second):
		t.Fatal("queue drain stalled")
	}
	waitLibraryIdle(t, tab.Ctrl)
	if tab.Ctrl == old || tab.pendingSubmitCount != 0 || tab.pendingSubmitEpoch != epoch {
		t.Fatal("tool library or queue ownership changed unexpectedly")
	}
}

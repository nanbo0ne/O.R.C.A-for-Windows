package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/nanbo0ne/O.R.C.A-for-Windows/internal/control"
	"github.com/nanbo0ne/O.R.C.A-for-Windows/internal/plugin"
)

// A mock transport is rejected at dispatch, before any process or network
// operation. Its placeholder and failure expose even an attempted startup.
const sessionMCPConfig = `
[[plugins]]
name = "mockoff"
type = "offline-mock"
[[plugins]]
name = "mockother"
type = "offline-mock"
[[plugins]]
name = "mockmanual"
type = "offline-mock"
auto_start = false
`

// TestSessionMCPProcess is a stdio mock inside this test binary. It only
// implements initialization and discovery; it cannot run a tool.
func TestSessionMCPProcess(t *testing.T) {
	if os.Getenv("ORCA_MCP_SESSION_MOCK") != "1" {
		return
	}
	input, output := json.NewDecoder(os.Stdin), json.NewEncoder(os.Stdout)
	for {
		var req struct {
			ID     *int   `json:"id"`
			Method string `json:"method"`
		}
		if err := input.Decode(&req); err != nil {
			return
		}
		if req.ID == nil {
			continue
		}
		var result json.RawMessage
		switch req.Method {
		case "initialize":
			if marker := os.Getenv("ORCA_MCP_MOCK_WAIT"); marker != "" {
				f, err := os.OpenFile(marker, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0600)
				if err != nil {
					return
				}
				_ = f.Close()
				time.Sleep(15 * time.Second)
			}
			result = json.RawMessage(`{"capabilities":{"tools":{}},"serverInfo":{"name":"mockoff","version":"1"}}`)
		case "tools/list":
			result = json.RawMessage(`{"tools":[{"name":"ping","inputSchema":{"type":"object"}}]}`)
		default:
			return
		}
		if err := output.Encode(map[string]any{"jsonrpc": "2.0", "id": *req.ID, "result": result}); err != nil {
			return
		}
	}
}

func connectedSessionMCPConfig(t *testing.T) string {
	t.Helper()
	bin, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	dir := t.TempDir()
	return strings.Replace(sessionMCPConfig, `type = "offline-mock"`, fmt.Sprintf(`type = "stdio"
command = %q
args = ["-test.run=^TestSessionMCPProcess$"]
env = { ORCA_MCP_SESSION_MOCK = "1", TMP = %q, TEMP = %q, TMPDIR = %q }`, bin, dir, dir, dir), 1)
}

func sessionMCPProject(t *testing.T, tab *WorkspaceTab, raw string) {
	t.Helper()
	if err := os.WriteFile(filepath.Join(tab.WorkspaceRoot, "deepseek-orca.toml"), []byte(raw), 0600); err != nil {
		t.Fatal(err)
	}
}

func assertSessionMCPStatus(t *testing.T, a *App, name, want string) {
	t.Helper()
	for _, server := range a.Capabilities().Servers {
		if server.Name == name {
			if server.Status != want || !server.AutoStart || (want == "disabled" && server.Error != "") {
				t.Fatalf("%s status=%q autoStart=%v error=%q, want %q", name, server.Status, server.AutoStart, server.Error, want)
			}
			return
		}
	}
	t.Fatalf("missing server %s", name)
}

func assertSessionMCPStartup(t *testing.T, c *control.Controller, disabled bool) {
	t.Helper()
	deadline := time.Now().Add(3 * time.Second)
	for {
		failed := map[string]bool{}
		for _, f := range c.Host().Failures() {
			failed[f.Name] = true
		}
		if failed["mockmanual"] || failed["mockoff"] || (disabled && mcpConnected(c, "mockoff")) {
			t.Fatalf("unexpected startup: %v %v", failed, c.Host().ServerNames())
		}
		if failed["mockother"] && (disabled || mcpConnected(c, "mockoff") && slices.Contains(c.ToolNames(), plugin.ToolPrefix("mockoff")+"ping")) {
			break
		}
		if time.Now().After(deadline) {
			t.Fatalf("normal background startup missing: %v", failed)
		}
		time.Sleep(time.Millisecond)
	}
	registered := func(server string) bool {
		for _, name := range c.ToolNames() {
			if strings.HasPrefix(name, plugin.ToolPrefix(server)) {
				return true
			}
		}
		return false
	}
	if registered("mockoff") == disabled || registered("mockmanual") || !registered("mockother") {
		t.Fatalf("wrong MCP tools after rebuild, disabled=%v", disabled)
	}
}

func TestMCPSessionDisableSurvivesRebuilds(t *testing.T) {
	a, _ := libraryFixture(t)
	a.runtimeSwitchHook = func(RuntimeSwitchProgress) {}
	project := connectedSessionMCPConfig(t)
	tab := libraryTab(t, a, "first", "project")
	sessionMCPProject(t, tab, project)
	if err := a.SetEffortForTab(tab.ID, "auto"); err != nil {
		t.Fatal(err)
	}
	assertSessionMCPStartup(t, tab.Ctrl, false)
	assertSessionMCPStatus(t, a, "mockoff", "connected")
	projectConfig := func() []byte {
		t.Helper()
		data, err := os.ReadFile(filepath.Join(tab.WorkspaceRoot, "deepseek-orca.toml"))
		if err != nil {
			t.Fatal(err)
		}
		return data
	}
	// Compare against the project after the initial config migration.
	before := projectConfig()
	if err := a.SetMCPServerEnabled("mockoff", false); err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(before, projectConfig()) {
		t.Fatal("session toggle changed project configuration")
	}
	assertSessionMCPStatus(t, a, "mockoff", "disabled")
	assertSessionMCPStartup(t, tab.Ctrl, true)
	other := libraryTab(t, a, "other", "project")
	sessionMCPProject(t, other, project)
	// Rebuild the background tab while a different conversation is focused.
	tab.model = "fake/previous"
	for _, step := range []struct {
		name string
		run  func() error
	}{
		{"model", func() error { return a.SetModelForTab(tab.ID, "fake/synthetic") }},
		{"effort", func() error { return a.SetEffortForTab(tab.ID, "auto") }},
		{"mode", func() error { return a.SetConversationModeForTab(tab.ID, promptModeCoding) }},
		{"library", func() error {
			a.mu.Lock()
			a.toolLibraryRevision++
			tab.appliedToolLibrary = nil
			a.mu.Unlock()
			_, err := a.refreshToolLibrary(tab, tab.Ctrl)
			return err
		}},
	} {
		old := tab.Ctrl
		if err := step.run(); err != nil {
			t.Fatalf("%s: %v", step.name, err)
		}
		if tab.Ctrl == old || a.activeTabID != other.ID {
			t.Fatalf("%s did not replace the intended controller in place", step.name)
		}
		assertSessionMCPStartup(t, tab.Ctrl, true)
		if !bytes.Equal(before, projectConfig()) {
			t.Fatalf("%s changed project configuration", step.name)
		}
		a.mu.Lock()
		a.activeTabID = tab.ID
		a.mu.Unlock()
		assertSessionMCPStatus(t, a, "mockoff", "disabled")
		a.mu.Lock()
		a.activeTabID = other.ID
		a.mu.Unlock()
	}
	if err := a.SetEffortForTab(other.ID, "auto"); err != nil {
		t.Fatal(err)
	}
	assertSessionMCPStartup(t, other.Ctrl, false)
	a.mu.Lock()
	a.activeTabID = tab.ID
	a.mu.Unlock()
	if err := a.SetMCPServerEnabled("mockoff", true); err != nil {
		t.Fatal(err)
	}
	assertSessionMCPStatus(t, a, "mockoff", "connected")
	if err := a.SetEffortForTab(tab.ID, "auto"); err != nil {
		t.Fatal(err)
	}
	assertSessionMCPStartup(t, tab.Ctrl, false)
	if !bytes.Equal(before, projectConfig()) {
		t.Fatal("project configuration changed after replacement")
	}
}

func TestMCPSessionSlowReconnect(t *testing.T) {
	for _, action := range []string{"switch", "disable"} {
		t.Run(action, func(t *testing.T) {
			a, _ := libraryFixture(t)
			project := connectedSessionMCPConfig(t)
			tab := libraryTab(t, a, "slow", "project")
			sessionMCPProject(t, tab, project)
			if err := a.SetMCPServerEnabled("mockoff", false); err != nil {
				t.Fatal(err)
			}
			marker := filepath.Join(t.TempDir(), "initialize")
			t.Setenv("ORCA_MCP_MOCK_WAIT", marker)
			done := make(chan error, 1)
			go func() { done <- a.ReconnectMCPServer("mockoff") }()
			deadline := time.After(6 * time.Second)
			for {
				if _, err := os.Stat(marker); err == nil {
					break
				}
				select {
				case err := <-done:
					t.Fatalf("mock returned before initialize: %v", err)
				case <-deadline:
					t.Fatal("mock did not enter initialize")
				case <-time.After(5 * time.Millisecond):
				}
			}
			started := time.Now()
			var err error
			if action == "switch" {
				err = a.SetEffortForTab(tab.ID, "auto")
			} else {
				err = a.SetMCPServerEnabled("mockoff", false)
			}
			if err != nil {
				t.Fatal(err)
			}
			select {
			case err := <-done:
				if !errors.Is(err, context.Canceled) {
					t.Fatalf("superseded reconnect: %v", err)
				}
			case <-time.After(5 * time.Second):
				t.Fatal("handshake outlived its controller or revocation")
			}
			if time.Since(started) >= 12*time.Second {
				t.Fatal("slow handshake blocked the tab")
			}
			assertSessionMCPStatus(t, a, "mockoff", "disabled")
			if mcpConnected(tab.Ctrl, "mockoff") || slices.Contains(tab.Ctrl.ToolNames(), plugin.ToolPrefix("mockoff")+"ping") {
				t.Fatal("superseded reconnect left tools on the tab")
			}
		})
	}
}

func TestMCPSessionDisableWithReplacementInFlight(t *testing.T) {
	a, p := libraryFixture(t)
	tab := libraryTab(t, a, "switching", "project")
	sessionMCPProject(t, tab, sessionMCPConfig)
	before := tab.Ctrl
	proceed, rebuilt := pauseLifecycleBuild(t, p, func() error { return a.SetEffortForTab(tab.ID, "auto") })
	toggled := make(chan error, 1)
	started := make(chan struct{})
	go func() {
		close(started)
		toggled <- a.SetMCPServerEnabled("mockoff", false)
	}()
	<-started
	proceed()
	for _, done := range []<-chan error{rebuilt, toggled} {
		select {
		case err := <-done:
			if err != nil {
				t.Fatal(err)
			}
		case <-time.After(10 * time.Second):
			t.Fatal("MCP toggle and replacement did not finish")
		}
	}
	if before == tab.Ctrl {
		t.Fatal("expected a replacement controller")
	}
	assertSessionMCPStatus(t, a, "mockoff", "disabled")
	for _, name := range tab.Ctrl.ToolNames() {
		if strings.HasPrefix(name, plugin.ToolPrefix("mockoff")) {
			t.Fatalf("replaced controller retained %s", name)
		}
	}
	if err := a.SetEffortForTab(tab.ID, "auto"); err != nil {
		t.Fatal(err)
	}
	assertSessionMCPStartup(t, tab.Ctrl, true)
}

func TestMCPSessionDisableDuringInitializationAndRefresh(t *testing.T) {
	a, _ := libraryFixture(t)
	tab := libraryTab(t, a, "first", "project")
	sessionMCPProject(t, tab, sessionMCPConfig)
	assertSessionMCPStatus(t, a, "mockoff", "initializing")
	if err := a.SetMCPServerEnabled("mockoff", false); err != nil {
		t.Fatal(err)
	}
	assertSessionMCPStatus(t, a, "mockoff", "disabled")
	tab.Ctrl.Host().RecordFailure(plugin.Spec{Name: "mockoff", Type: "offline-mock"}, errors.New("late failure"))
	assertSessionMCPStatus(t, a, "mockoff", "disabled")
	sessionMCPProject(t, tab, "# temporary empty project config\n")
	_ = a.Capabilities()
	sessionMCPProject(t, tab, sessionMCPConfig)
	assertSessionMCPStatus(t, a, "mockoff", "disabled")
	if err := a.SetMCPServerEnabled("mockoff", true); err == nil {
		t.Fatal("mock reconnect succeeded")
	}
	assertSessionMCPStatus(t, a, "mockoff", "disabled")
	if err := a.SetEffortForTab(tab.ID, "auto"); err != nil {
		t.Fatal(err)
	}
	assertSessionMCPStartup(t, tab.Ctrl, true)
}

package main

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"

	"github.com/BurntSushi/toml"

	"github.com/nanbo0ne/O.R.C.A-for-Windows/internal/boot"
	"github.com/nanbo0ne/O.R.C.A-for-Windows/internal/config"
	"github.com/nanbo0ne/O.R.C.A-for-Windows/internal/control"
	"github.com/nanbo0ne/O.R.C.A-for-Windows/internal/product"
)

type ToolLibrarySettings = config.ToolLibraryConfig

func (a *App) GetToolLibrarySettings() (ToolLibrarySettings, error) {
	return readToolLibrary(a.activeWorkspaceRoot())
}

// LoadForRoot also runs provider migrations. Opening the library or checking
// for overrides must not rewrite project files or load credentials/plugins.
func readToolLibrary(root string) (ToolLibrarySettings, error) {
	sources := []string{config.LegacyUserConfigPath(), config.UserConfigPath()}
	if !config.IsolatedProfileEnabled() {
		sources = append(sources, filepath.Join(root, product.LegacyProjectConfigName))
	}
	sources = append(sources, config.ProjectConfigPath(root))
	return readToolLibrarySources(sources...)
}

func readToolLibrarySources(sources ...string) (ToolLibrarySettings, error) {
	var cfg struct {
		Library ToolLibrarySettings `toml:"tool_library"`
	}
	cfg.Library = config.DefaultToolLibrarySettings()
	for _, source := range sources {
		if source == "" {
			continue
		}
		if err := config.ValidateProfileDataPath(source); err != nil {
			return config.DefaultToolLibrarySettings(), err
		}
		if _, err := toml.DecodeFile(source, &cfg); err != nil && !os.IsNotExist(err) {
			return config.DefaultToolLibrarySettings(), err
		}
	}
	return config.NormalizeToolLibrarySettings(cfg.Library), nil
}

// Only the seven documented wire names may be patched. Pointers distinguish
// explicit false from a missing key and let us reject JSON null.
func toolLibraryFields(s *ToolLibrarySettings) map[string]*bool {
	return map[string]*bool{
		"threadManagementEnabled":   &s.ThreadManagementEnabled,
		"webSearchEnabled":          &s.WebSearchEnabled,
		"replRuntimeEnabled":        &s.REPLRuntimeEnabled,
		"documentToolsEnabled":      &s.DocumentToolsEnabled,
		"hostSystemToolsEnabled":    &s.HostSystemToolsEnabled,
		"conversationSearchEnabled": &s.ConversationSearchEnabled,
		"proactiveToolUseEnabled":   &s.ProactiveToolUseEnabled,
	}
}

func (a *App) PatchToolLibrarySettings(changes map[string]*bool) error {
	if len(changes) == 0 {
		return nil
	}
	known := toolLibraryFields(&ToolLibrarySettings{})
	for key, value := range changes {
		if known[key] == nil || value == nil {
			return errors.New("invalid tool library setting")
		}
	}
	return a.updateToolLibrary(changes, nil)
}

// Older clients submit the entire effective workspace view. Never copy
// unchanged project overlays from that view into the user's preferences.
func (a *App) SetToolLibrarySettings(settings ToolLibrarySettings) error {
	return a.updateToolLibrary(nil, &settings)
}

func (a *App) updateToolLibrary(changes map[string]*bool, legacy *ToolLibrarySettings) error {
	done, err := a.beginAppWork()
	if err != nil {
		return err
	}
	defer done()
	a.mu.RLock()
	tab := a.activeTabLocked()
	var id, root string
	if tab != nil {
		id, root = tab.ID, tab.WorkspaceRoot
	}
	a.mu.RUnlock()
	a.configWriteMu.Lock()
	settings, err := a.saveToolLibraryLocked(root, changes, legacy)
	a.configWriteMu.Unlock()
	if err != nil {
		return err
	}
	if id != "" {
		message := "工具库设置已保存，各对话将在下次空闲提交时生效。"
		if effective, err := readToolLibrary(root); err != nil {
			message += " 当前工作区配置读取失败，请检查配置后重试。"
		} else if warning := toolLibraryOverride(settings, effective); warning != "" {
			message += " " + warning
		}
		a.noticeForTab(id, message)
	}
	return nil
}

func (a *App) saveToolLibraryLocked(root string, changes map[string]*bool, legacy *ToolLibrarySettings) (ToolLibrarySettings, error) {
	if legacy != nil {
		effective, err := readToolLibrary(root)
		if err != nil {
			return ToolLibrarySettings{}, err
		}
		changes = toolLibraryFields(legacy)
		for key, current := range toolLibraryFields(&effective) {
			if *changes[key] == *current {
				delete(changes, key)
			}
		}
	}
	path := config.UserConfigPath()
	if path == "" {
		return ToolLibrarySettings{}, errors.New("cannot resolve user config directory")
	}
	// Merge against the latest user layers under the write lock. Even a
	// different window saving since the panel opened cannot lose other keys.
	settings, err := readToolLibrarySources(config.LegacyUserConfigPath(), path)
	if err != nil {
		return ToolLibrarySettings{}, err
	}
	previous := settings
	fields := toolLibraryFields(&settings)
	for key, value := range changes {
		*fields[key] = *value
	}
	settings = config.NormalizeToolLibrarySettings(settings)
	if settings == previous {
		return settings, nil
	}
	// A project config is an overlay, never the template for a user-wide save.
	source := path
	if _, err := os.Stat(path); os.IsNotExist(err) {
		if legacy := config.LegacyUserConfigPath(); legacy != "" {
			if _, err := os.Stat(legacy); err == nil {
				source = legacy
			}
		}
	} else if err != nil {
		return ToolLibrarySettings{}, err
	}
	cfg := config.LoadForEdit(source)
	normalizeLegacyDesktopProviderAccessForSettings(cfg, source)
	cfg.ToolLibrary = settings
	if err := cfg.SaveTo(path); err != nil {
		return ToolLibrarySettings{}, err
	}
	a.mu.Lock()
	a.savedToolLibrary = settings
	a.toolLibraryRevision++
	a.mu.Unlock()
	return settings, nil
}

func toolLibraryOverride(saved, effective ToolLibrarySettings) string {
	var names []string
	for _, group := range []struct {
		name             string
		saved, effective bool
	}{
		{"主机系统", saved.HostSystemToolsEnabled, effective.HostSystemToolsEnabled},
		{"文档", saved.DocumentToolsEnabled, effective.DocumentToolsEnabled},
		{"运行时", saved.REPLRuntimeEnabled, effective.REPLRuntimeEnabled},
		{"联网搜索", saved.WebSearchEnabled, effective.WebSearchEnabled},
		{"会话检索", saved.ConversationSearchEnabled, effective.ConversationSearchEnabled},
		{"线程管理", saved.ThreadManagementEnabled, effective.ThreadManagementEnabled},
		{"主动使用工具", saved.ProactiveToolUseEnabled, effective.ProactiveToolUseEnabled},
	} {
		if group.saved != group.effective {
			state := "关"
			if group.effective {
				state = "开"
			}
			names = append(names, group.name+"="+state)
		}
	}
	if len(names) == 0 {
		return ""
	}
	return "当前工作区配置覆盖了用户设置，实际生效：" + strings.Join(names, "、") + "。"
}

// Resolve implicit targets before a potentially slow rebuild. Focus can move
// to a different project while its predecessor is preparing the next turn.
func (a *App) toolLibrarySubmitTarget(id string) string {
	if strings.TrimSpace(id) != "" {
		return id
	}
	a.mu.RLock()
	defer a.mu.RUnlock()
	return a.activeTabID
}

// Identity admission records the controller pointer. Refresh before entering it,
// not after. Session management and in-flight steering keep their own lifecycle.
func (a *App) beginToolLibraryAdmission(tabID, input string) (func(), error) {
	trimmed := strings.TrimSpace(input)
	if trimmed == "/new" || trimmed == "/clear" || trimmed == "/compact" || strings.HasPrefix(trimmed, "/compact ") {
		return a.beginIdentityAdmission(tabID)
	}
	a.mu.RLock()
	tab := a.tabByIDLocked(tabID)
	var expected *control.Controller
	if tab != nil && !tab.ReadOnly && !tab.runtimeReconfiguring && tab.toolLibraryRevision != a.toolLibraryRevision {
		expected = tab.Ctrl
	}
	a.mu.RUnlock()
	if expected == nil {
		return a.beginIdentityAdmission(tabID)
	}
	ctrl, err := a.refreshToolLibrary(tab, expected)
	if err != nil {
		return nil, err
	}
	release, err := a.beginIdentityAdmission(tabID)
	if err != nil {
		return nil, err
	}
	a.mu.RLock()
	live := a.tabByIDLocked(tabID) == tab && tab.Ctrl == ctrl && !tab.ReadOnly &&
		tab.toolLibraryRevision == a.toolLibraryRevision
	a.mu.RUnlock()
	if !live {
		release()
		return nil, errToolLibraryChanged
	}
	return release, nil
}

var errToolLibraryChanged = errors.New("工具库刷新期间对话或设置已变化，请重试。")
var errToolLibraryBusy = errors.New("工具库设置待生效，请等当前对话及后台任务完成后再提交。")

// A library-only refresh stays on the same model, session and workspace. Do
// not snapshot the old controller over a newer transcript from another owner.
func (a *App) refreshToolLibrary(tab *WorkspaceTab, expected *control.Controller) (*control.Controller, error) {
	tab.runtimeMu.Lock()
	defer tab.runtimeMu.Unlock()
	a.mu.RLock()
	if a.tabs[tab.ID] != tab || tab.Ctrl != expected || expected == nil || tab.ReadOnly || tab.runtimeReconfiguring {
		a.mu.RUnlock()
		return nil, errToolLibraryChanged
	}
	generation, revision := tab.runtimeGeneration, a.toolLibraryRevision
	current := tab.toolLibraryRevision == revision
	applied := tab.appliedToolLibrary
	model, effort := tab.model, cloneStringPtr(tab.effort)
	root, topic := tab.WorkspaceRoot, tab.TopicID
	a.mu.RUnlock()
	if expected.Retired() {
		return nil, control.ErrControllerRetired
	}
	if current {
		return expected, nil
	}
	// A project can mask the entire change. Keep process state, result refs
	// and session approvals when the effective library has not changed.
	if applied != nil {
		effective, err := readToolLibrary(root)
		if err != nil {
			return nil, fmt.Errorf("工具库配置读取失败，本次未发送：%w", err)
		}
		if effective == *applied {
			a.mu.Lock()
			if a.tabs[tab.ID] != tab || tab.Ctrl != expected || tab.runtimeGeneration != generation ||
				tab.TopicID != topic || tab.WorkspaceRoot != root || tab.ReadOnly || a.toolLibraryRevision != revision || expected.Retired() {
				a.mu.Unlock()
				return nil, errToolLibraryChanged
			}
			tab.toolLibraryRevision = revision
			saved := a.savedToolLibrary
			a.mu.Unlock()
			if warning := toolLibraryOverride(saved, effective); warning != "" {
				a.noticeForTab(tab.ID, warning)
			}
			return expected, nil
		}
	}
	status := expected.TurnStatus()
	if status.Running || len(expected.Jobs()) != 0 {
		return nil, errToolLibraryBusy
	}
	path, session := expected.SessionPath(), expected.SessionIdentity()
	built, err := a.prepareTabController(tab, boot.Options{Model: model, EffortOverride: effort})
	if err != nil {
		return nil, fmt.Errorf("工具库刷新失败，本次未发送：%w", err)
	}
	ctrl := built.ctrl
	oldIdentity, newIdentity := expected.ContextMetadata(), ctrl.ContextMetadata()
	if oldIdentity.ModelRef != "" && (oldIdentity.ModelRef != newIdentity.ModelRef || oldIdentity.ProviderKind != newIdentity.ProviderKind) {
		ctrl.Close()
		return nil, errToolLibraryChanged
	}
	resumeWithControllerSystem(ctrl, expected.History(), path, expected)
	a.mu.Lock()
	if a.tabs[tab.ID] != tab || tab.Ctrl != expected || tab.runtimeGeneration != generation ||
		tab.TopicID != topic || tab.WorkspaceRoot != root || tab.ReadOnly || a.toolLibraryRevision != revision ||
		expected.Retired() || expected.Running() || expected.TurnStatus().TurnID != status.TurnID ||
		expected.SessionIdentity() != session || expected.SessionPath() != path || len(expected.Jobs()) != 0 {
		a.mu.Unlock()
		ctrl.Close()
		return nil, errToolLibraryChanged
	}
	built.installLocked(tab)
	tab.Label = ctrl.Label()
	saved := a.savedToolLibrary
	a.mu.Unlock()
	expected.Close()
	if warning := toolLibraryOverride(saved, built.library); warning != "" {
		a.noticeForTab(tab.ID, warning)
	}
	a.emitReady(a.ctx)
	return ctrl, nil
}

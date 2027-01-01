package main

import (
	"context"
	"fmt"

	"github.com/nanbo0ne/O.R.C.A-for-Windows/internal/boot"
	"github.com/nanbo0ne/O.R.C.A-for-Windows/internal/config"
	"github.com/nanbo0ne/O.R.C.A-for-Windows/internal/control"
	"github.com/nanbo0ne/O.R.C.A-for-Windows/internal/memory"
)

// Keep the version with the candidate, not the tab: an unsuccessful or
// superseded build must never acknowledge settings on the live controller.
type tabControllerBuild struct {
	ctrl           *control.Controller
	promptSource   string
	revision       uint64
	library        ToolLibrarySettings
	fullAccess     bool
	mainAutomation bool
}

// All initial and replacement Desktop tab controllers use the same identity,
// broker and lease wiring. Bot controllers have their own lifecycle.
func (a *App) prepareTabController(tab *WorkspaceTab, opts boot.Options) (tabControllerBuild, error) {
	a.mu.RLock()
	built := tabControllerBuild{revision: a.toolLibraryRevision}
	id, topic := tab.ID, tab.TopicID
	// The target may be a background tab. Never share the mutable drawer map
	// with boot, or carry a server's configuration into another conversation.
	if len(tab.disabledMCP) != 0 {
		disabled := make(map[string]bool, len(tab.disabledMCP)+len(opts.DisabledMCP))
		for name, off := range opts.DisabledMCP {
			disabled[name] = off
		}
		for name := range tab.disabledMCP {
			disabled[name] = true
		}
		opts.DisabledMCP = disabled
	}
	orca := tab.Scope == scopeAutomation
	owner := orca && !tab.ReadOnly && !tab.closing && a.tabs[id] == tab
	root := tab.WorkspaceRoot
	if tab.sink != nil {
		opts.Sink = tab.sink
	}
	if opts.WorkspaceRoot == "" {
		opts.WorkspaceRoot = tab.WorkspaceRoot
	}
	if opts.SessionDir == "" {
		opts.SessionDir = tabSessionDir(tab)
	}
	if orca || opts.RuntimeProfile == "" {
		opts.RuntimeProfile = currentTabPromptMode(tab)
	}
	a.mu.RUnlock()

	opts.MemoryProfile = conversationMemoryProfile(opts.RuntimeProfile)
	if usesAssistantMemory(opts.RuntimeProfile) {
		if store, err := memory.EnsureCanonicalAssistantStore(config.MemoryUserDir()); err == nil {
			opts.AssistantMemoryStoreDir = store.Dir
		} else {
			a.noticeForTab(id, fmt.Sprintf("could not prepare shared assistant profile: %v", err))
		}
	}
	opts.TurnLease = a.sessionGate.Acquire
	opts.RefreshOnLease = true
	// A historical viewer can still build its controller. Only the live main
	// binding receives cross-conversation tools, context or a trusted grant.
	built.mainAutomation = owner && topic != "" && topic == automationMainTopicID() &&
		sameHistoryPath(root, automationWorkspaceRoot()) && sameHistoryPath(opts.WorkspaceRoot, root)
	if built.mainAutomation {
		if broker := a.conversationBroker; broker != nil {
			opts.ExtraTools = append(opts.ExtraTools, broker.Tools(id, topic)...)
			opts.TurnContext = func() string { return broker.Index(topic) }
		}
		opts.ExtraTools = append(opts.ExtraTools, automationHistoryTool{
			topicID: topic,
			currentPath: func() string {
				a.mu.RLock()
				defer a.mu.RUnlock()
				return tab.currentSessionPath()
			},
		})
	}
	// Observe the very config boot uses, including project overrides.
	opts.OfflineWhenUnconfigured = true
	prepare := opts.PrepareRuntimeProviders
	opts.PrepareRuntimeProviders = func(ctx context.Context, cfg *config.Config, model string) ([]config.ProviderEntry, error) {
		if qaEnabled() {
			if err := qaPrepareModels(cfg, model); err != nil {
				return nil, err
			}
		} else {
			runtime, _ := a.desktopModelCatalog(cfg)
			entry, ok := runtime.ResolveExactModel(model)
			if !ok {
				return nil, boot.ErrUnknownModel
			}
			if !modelProviderAccessAllowed(providerAccessSet(runtime.Desktop.ProviderAccess), entry.Name) {
				return nil, errDesktopModelNotConnected
			}
			built.promptSource = assistantMemorySourceID(entry)
			*cfg = *runtime
		}
		built.fullAccess = cfg.Desktop.AutomationFullAccess
		built.library = cfg.ToolLibrary
		if prepare != nil {
			return prepare(ctx, cfg, model)
		}
		return nil, nil
	}
	ctrl, err := a.buildController(a.bootContext(), opts, id)
	if err != nil {
		return tabControllerBuild{}, err
	}
	a.bindControllerDisplayRecorder(ctrl)
	a.bindStudioJobs(tab, ctrl)
	ctrl.EnableInteractiveApproval()
	built.ctrl = ctrl
	return built, nil
}

// Caller has checked the generation and holds a.mu. Read the latest runtime
// choices here, so a revocation during a slow build wins before publication.
func (b tabControllerBuild) installLocked(tab *WorkspaceTab) {
	ctrl := b.ctrl
	applyTabModeToController(ctrl, tab.mode)
	applyTabToolApprovalModeToController(ctrl, tab.toolApprovalMode)
	if tab.Scope == scopeAutomation {
		if !b.mainAutomation {
			tab.ReadOnly = true
		}
		granted := b.fullAccess
		if tab.automationAccessOverride != nil {
			granted = *tab.automationAccessOverride
		}
		ctrl.SetTrustedAutomationAccess(granted && !tab.ReadOnly)
		tab.toolApprovalMode = ctrl.ToolApprovalMode()
	}
	ctrl.SetAskWorkflow(tab.askWorkflow)
	ctrl.SetStepThinking(tab.stepThinking)
	ctrl.SetGoal(tab.goal)
	tab.nextPrompt.stop()
	tab.nextPrompt = nextPromptState{source: b.promptSource}
	tab.Ctrl = ctrl
	tab.modelUnavailable = false
	tab.toolLibraryRevision = b.revision
	library := b.library
	tab.appliedToolLibrary = &library
}

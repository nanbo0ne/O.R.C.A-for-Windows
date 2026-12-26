package main

import (
	"bytes"
	"context"
	"crypto/rand"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"mime"
	"net/http"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	goruntime "runtime"
	"sort"
	"strings"
	"sync"
	"sync/atomic"
	"time"
	"unicode/utf8"

	"github.com/wailsapp/wails/v2/pkg/runtime"

	"github.com/nanbo0ne/O.R.C.A-for-Windows/desktop/computeruse"
	"github.com/nanbo0ne/O.R.C.A-for-Windows/internal/agent"
	"github.com/nanbo0ne/O.R.C.A-for-Windows/internal/boot"
	"github.com/nanbo0ne/O.R.C.A-for-Windows/internal/bot"
	"github.com/nanbo0ne/O.R.C.A-for-Windows/internal/config"
	"github.com/nanbo0ne/O.R.C.A-for-Windows/internal/control"
	"github.com/nanbo0ne/O.R.C.A-for-Windows/internal/event"
	"github.com/nanbo0ne/O.R.C.A-for-Windows/internal/fileref"
	fileenc "github.com/nanbo0ne/O.R.C.A-for-Windows/internal/fileutil/encoding"
	"github.com/nanbo0ne/O.R.C.A-for-Windows/internal/i18n"
	"github.com/nanbo0ne/O.R.C.A-for-Windows/internal/localai"
	"github.com/nanbo0ne/O.R.C.A-for-Windows/internal/mcpdiag"
	"github.com/nanbo0ne/O.R.C.A-for-Windows/internal/memory"
	"github.com/nanbo0ne/O.R.C.A-for-Windows/internal/modelmeta"
	"github.com/nanbo0ne/O.R.C.A-for-Windows/internal/plugin"
	"github.com/nanbo0ne/O.R.C.A-for-Windows/internal/product"
	"github.com/nanbo0ne/O.R.C.A-for-Windows/internal/provider"
	"github.com/nanbo0ne/O.R.C.A-for-Windows/internal/skill"
	"github.com/nanbo0ne/O.R.C.A-for-Windows/internal/tool/hosttools"
)

// eventChannel is the Wails runtime event name the frontend subscribes to for the
// agent's typed event stream. One channel carries every event kind; the payload's
// `kind` field discriminates — the desktop analogue of the serve transport's SSE
// `data:` frames.
const eventChannel = "agent:event"
const runtimeSwitchEventChannel = "runtime:switch-progress"

// singleInstanceID is used by Wails to route a second desktop launch back to the
// running instance. Keep it stable across releases so launcher/Dock/taskbar
// reopen behavior remains predictable on every platform.
const singleInstanceID = product.SingleInstanceID

// App is the Wails-bound application object: the desktop frontend's command
// surface. Its exported methods (Submit/Cancel/Approve/…) are generated into JS
// bindings. The app manages multiple WorkspaceTabs — each with its own controller
// scoped to a project workspace — and routes commands to the active tab. Events
// flow the other way: each tab's controller emits to a tabEventSink that
// forwards events tagged with tabId to the webview via runtime.EventsEmit.
type App struct {
	ctx        context.Context
	monitor    workMonitor
	tabRestore sync.WaitGroup

	// mu protects the tab map, tabOrder, activeTabID, and per-tab fields that are read
	// from bound methods. All bound methods that touch a controller use activeCtrl().
	mu                     sync.RWMutex
	tabs                   map[string]*WorkspaceTab
	mcpConnecting          map[mcpConnectKey]bool // present while connecting; false once revoked
	tabOrder               []string
	activeTabID            string
	recentPrefs            recentConversationPrefs
	closedTopicModels      map[string]string
	deepSeekModelVersion   int
	modelMigrationErr      string
	modelMigrationProjects map[string]string
	modelMigrationSnapshot *desktopModelSnapshot
	qaTabsPath             string
	readyHook              func()
	runtimeSwitchHook      func(RuntimeSwitchProgress)
	toolLibraryRevision    uint64 // protected by mu; only published after saving
	savedToolLibrary       ToolLibrarySettings
	sessionRotatedHook     func(sessionRotation)

	forceQuit           atomic.Bool
	backgroundMaximised atomic.Bool
	trayReady           bool
	tray                *desktopTray
	installerShutdown   installerShutdownListener

	mediaTokens *mediaTokenStore
	botInstalls map[string]*botInstallSession

	botGateway               *bot.BotGateway
	botGatewayCancel         context.CancelFunc
	botGatewayRestartPending bool
	botRuntimeStatus         string
	botRuntimeErr            string
	conversationBroker       *ConversationBroker
	sessionGate              *sessionExecutionGate

	sideChatMu      sync.Mutex
	sideChatCancels map[string]sideChatCancel

	assistantMemoryMu            sync.Mutex
	assistantMemoryWorkerRunning bool
	assistantMemoryTimer         *time.Timer
	balanceMu                    sync.Mutex
	balanceCache                 map[string]balanceCacheEntry
	balanceInflight              map[string]chan struct{}
	sessionInfoMu                sync.Mutex
	sessionInfoCache             map[string]sessionInfoCacheEntry
	updateMu                     sync.RWMutex
	updateURL                    string
	updatePending                *pendingDesktopUpdate
	updateState                  updateProgress
	updateCancel                 context.CancelFunc
	updateApplying               atomic.Bool
	windowStateClosing           atomic.Bool
	windowStateMu                sync.Mutex
	workAdmission                sync.RWMutex
	admittedWork                 atomic.Int64
	configWriteMu                sync.Mutex

	backgroundCommandTimeoutSeconds atomic.Int64

	gatewaySetup     studioSetup
	visionProbeMu    sync.Mutex
	visionProbeRunMu sync.Mutex
	visionProbing    map[string]bool
	localAIMu        sync.Mutex
	localAI          *localai.Manager
	localServer      *localai.RuntimeServer
	computerUse      *computeruse.Service
	browser          *browserService
	account          *accountDesktop
	whaleSignIn      whaleSignInState
}

type balanceCacheEntry struct {
	info      BalanceInfo
	expiresAt time.Time
}

type sessionInfoCacheEntry struct {
	infos     []agent.SessionInfo
	expiresAt time.Time
}

// mediaTokenEntry holds metadata for a workspace media file served via temporary URL.
type mediaTokenEntry struct {
	absPath   string
	filename  string
	mime      string
	kind      string
	size      int64
	modTime   time.Time
	createdAt time.Time
	expiresAt time.Time
}

// mediaTokenStore manages temporary tokens that grant access to workspace files
// through the AssetServer middleware. Tokens expire after a fixed TTL and are
// capped at a maximum count; creating a new token evicts the oldest entry when
// the store is full.
type mediaTokenStore struct {
	mu    sync.Mutex
	byTok map[string]*mediaTokenEntry
	order []string // oldest first
	maxN  int
	ttl   time.Duration
}

const mediaTokenMax = 256

func newMediaTokenStore() *mediaTokenStore {
	return &mediaTokenStore{
		byTok: map[string]*mediaTokenEntry{},
		maxN:  mediaTokenMax,
		ttl:   10 * time.Minute,
	}
}

func (s *mediaTokenStore) cleanupLocked() {
	now := time.Now()
	for len(s.order) > 0 {
		tok := s.order[0]
		e := s.byTok[tok]
		if e == nil {
			s.order = s.order[1:]
			continue
		}
		if !now.Before(e.expiresAt) {
			delete(s.byTok, tok)
			s.order = s.order[1:]
			continue
		}
		break
	}
	for len(s.order) > s.maxN {
		oldest := s.order[0]
		delete(s.byTok, oldest)
		s.order = s.order[1:]
	}
}

func (s *mediaTokenStore) create(absPath, filename, mime, kind string, size int64, modTime time.Time) string {
	s.mu.Lock()
	defer s.mu.Unlock()

	s.cleanupLocked()

	tok := make([]byte, 16)
	if _, err := rand.Read(tok); err != nil {
		panic("crypto/rand.Read failed: " + err.Error())
	}
	token := hex.EncodeToString(tok)

	now := time.Now()
	s.byTok[token] = &mediaTokenEntry{
		absPath:   absPath,
		filename:  filename,
		mime:      mime,
		kind:      kind,
		size:      size,
		modTime:   modTime,
		createdAt: now,
		expiresAt: now.Add(s.ttl),
	}
	s.order = append(s.order, token)

	// Trim oldest if the new token pushed us over the limit.
	for len(s.order) > s.maxN {
		oldest := s.order[0]
		delete(s.byTok, oldest)
		s.order = s.order[1:]
	}

	return token
}

func (s *mediaTokenStore) get(token string) *mediaTokenEntry {
	s.mu.Lock()
	defer s.mu.Unlock()
	e := s.byTok[token]
	if e == nil {
		return nil
	}
	if time.Now().After(e.expiresAt) {
		delete(s.byTok, token)
		return nil
	}
	return e
}

func (a *App) ensureMediaTokenStore() *mediaTokenStore {
	a.mu.Lock()
	defer a.mu.Unlock()
	if a.mediaTokens == nil {
		a.mediaTokens = newMediaTokenStore()
	}
	return a.mediaTokens
}

// workspaceMediaMiddleware returns an HTTP middleware that intercepts
// /__orca_workspace_media/{token}/{filename} requests and serves the
// corresponding workspace file. All other paths pass through to the Wails
// default asset handler unchanged.
func (a *App) workspaceMediaMiddleware() func(http.Handler) http.Handler {
	return func(next http.Handler) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			prefix := "/__orca_workspace_media/"
			if !strings.HasPrefix(r.URL.Path, prefix) {
				next.ServeHTTP(w, r)
				return
			}

			if r.Method != http.MethodGet && r.Method != http.MethodHead {
				w.WriteHeader(http.StatusMethodNotAllowed)
				return
			}

			rest := strings.TrimPrefix(r.URL.Path, prefix)
			parts := strings.SplitN(rest, "/", 2)
			if len(parts) == 0 || parts[0] == "" {
				http.NotFound(w, r)
				return
			}
			token := parts[0]

			entry := a.ensureMediaTokenStore().get(token)
			if entry == nil {
				http.NotFound(w, r)
				return
			}

			f, err := os.Open(entry.absPath)
			if err != nil {
				http.NotFound(w, r)
				return
			}
			defer f.Close()

			w.Header().Set("Content-Type", entry.mime)
			w.Header().Set("Content-Disposition", mime.FormatMediaType("inline", map[string]string{"filename": entry.filename}))
			w.Header().Set("X-Content-Type-Options", "nosniff")
			w.Header().Set("Cache-Control", "private, max-age=600")
			http.ServeContent(w, r, entry.filename, entry.modTime, f)
		})
	}
}

// NewApp constructs the bound object. Tabs are restored in startup from the
// last session's desktop-tabs.json.
func NewApp() *App {
	a := &App{
		tabs:             map[string]*WorkspaceTab{},
		mediaTokens:      newMediaTokenStore(),
		botInstalls:      map[string]*botInstallSession{},
		sideChatCancels:  map[string]sideChatCancel{},
		balanceCache:     map[string]balanceCacheEntry{},
		balanceInflight:  map[string]chan struct{}{},
		sessionInfoCache: map[string]sessionInfoCacheEntry{},
		visionProbing:    map[string]bool{},
		sessionGate:      newSessionExecutionGate(),
	}
	a.sessionGate.admit = a.beginAppWork
	a.conversationBroker = NewConversationBroker(a)
	a.localServer = localai.NewRuntimeServer(a.emitLocalRuntimeStatus)
	a.computerUse = computeruse.NewService(computeruse.NewPlatformBackend(), a.onComputerUseEvent)
	a.initBrowser()
	return a
}

func (a *App) bootContext() context.Context {
	if a.ctx != nil {
		return a.ctx
	}
	return context.Background()
}

// Platform exposes the native OS to the frontend so chrome/layout affordances can
// stay platform-scoped instead of relying on browser user-agent guesses.
func (a *App) Platform() string {
	return goruntime.GOOS
}

// startup runs once the webview process is up, before the frontend can issue any
// bound call. It captures the Wails context (needed for EventsEmit), then kicks
// off the initialization in a background goroutine so the webview loads immediately.
func (a *App) startup(ctx context.Context) {
	a.ctx = ctx
	if !qaEnabled() {
		a.startOrcaAccount()
	}
	hosttools.SetAutomationWorkAdmission(a.beginAppWork)
	installSystemQuitHook()
	a.startTray()
	if !qaEnabled() && !studioPreviewEnabled() {
		a.startInstallerShutdownListener()
	}

	a.whaleStackRefreshOnStartup()
	a.tabRestore.Go(a.restoreOrBuildTabs)
	if qaEnabled() {
		return
	}
	go a.startDesktopBotGatewayOnStartup()
	go a.runWelcomeSuggestionScheduler()
}

func (a *App) beforeClose(ctx context.Context) bool {
	if a.forceQuit.Swap(false) || consumeSystemQuitRequested() {
		a.markActiveAssistantMemoryPending(false)
		a.saveWindowStateSync(ctx, true)
		return false
	}
	cfg, _, err := a.loadDesktopUserConfigForEdit()
	if err != nil {
		cfg = config.LoadForEdit(config.UserConfigPath())
	}
	a.markActiveAssistantMemoryPending(false)
	if cfg.DesktopCloseBehavior() == "background" {
		state, ok := a.saveWindowStateSync(ctx, false)
		if ok {
			a.backgroundMaximised.Store(state.Maximised)
		}
		a.snapshotAllTabs()
		hideForBackground(ctx)
		return true
	}
	a.saveWindowStateSync(ctx, true)
	return false
}

func (a *App) showMainWindow() {
	if a.ctx != nil {
		showFromBackground(a.ctx, a.backgroundMaximised.Swap(false))
	}
}

func (a *App) secondInstanceLaunch() {
	a.showMainWindow()
}

func (a *App) quitApp() {
	if a.ctx == nil {
		return
	}
	a.forceQuit.Store(true)
	runtime.Quit(a.ctx)
}

// RestartApp launches the same executable after a short grace period and then
// follows the normal Wails shutdown path. The delay lets the current instance
// release its single-instance lock after snapshots and sidecars are closed.
func (a *App) RestartApp() error {
	exe, err := os.Executable()
	if err != nil {
		return err
	}
	args := make([]string, 0, len(os.Args))
	for _, arg := range os.Args[1:] {
		if !strings.HasPrefix(arg, restartWaitArgPrefix) {
			args = append(args, arg)
		}
	}
	args = append(args, restartWaitArgPrefix+"1800")
	cmd := exec.Command(exe, args...)
	cmd.Dir = filepath.Dir(exe)
	if qaEnabled() {
		cmd.Env = qaRestartEnv
	} else if studioPreviewEnabled() {
		cmd.Env = studioPreviewRestartEnv
	}
	if err := cmd.Start(); err != nil {
		return err
	}
	a.quitApp()
	return nil
}

func hideForBackground(ctx context.Context) {
	if backgroundCloseUsesApplicationHide(goruntime.GOOS) {
		runtime.Hide(ctx)
		return
	}
	runtime.WindowHide(ctx)
}

func showFromBackground(ctx context.Context, wasMaximised bool) {
	if backgroundCloseUsesApplicationHide(goruntime.GOOS) {
		runtime.Show(ctx)
	}
	plan := backgroundRestorePlanFor(goruntime.GOOS, wasMaximised)
	if plan.maximiseBeforeShow {
		runtime.WindowMaximise(ctx)
	}
	runtime.WindowShow(ctx)
	if plan.unminimiseAfterShow {
		runtime.WindowUnminimise(ctx)
	}
}

func backgroundCloseUsesApplicationHide(goos string) bool {
	return goos == "darwin"
}

type backgroundRestorePlan struct {
	maximiseBeforeShow  bool
	unminimiseAfterShow bool
}

func backgroundRestorePlanFor(goos string, wasMaximised bool) backgroundRestorePlan {
	if backgroundRestoreShouldMaximise(goos, wasMaximised) {
		return backgroundRestorePlan{maximiseBeforeShow: true}
	}
	return backgroundRestorePlan{unminimiseAfterShow: true}
}

func backgroundRestoreShouldMaximise(goos string, wasMaximised bool) bool {
	return wasMaximised && !backgroundCloseUsesApplicationHide(goos)
}

// Collapse duplicate owners, not transcripts. Keep the selected entry's pin
// and preferences, otherwise prefer a pinned entry over an unbound one.
func (f *desktopTabsFile) reconcileMainTabs(mainID string) error {
	if mainID == "" {
		return nil
	}
	owner, copies := -1, 0
	for i, entry := range f.Tabs {
		if entry.Scope != scopeAutomation || strings.TrimSpace(entry.TopicID) != mainID {
			continue
		}
		copies++
		if owner < 0 || (f.Tabs[owner].ID != f.ActiveTab &&
			(entry.ID == f.ActiveTab || (f.Tabs[owner].SessionPath == "" && entry.SessionPath != ""))) {
			owner = i
		}
	}
	if copies < 2 {
		return nil
	}
	// Preserve all pins, goals and unknown fields before the first automatic
	// save. Never overwrite an earlier recovery file or rewrite a segment.
	if f.modelMigrationSnapshot == nil || len(f.modelMigrationSnapshot.raw) == 0 {
		return fmt.Errorf("missing original tab state for Orca recovery")
	}
	backup := filepath.Join(desktopConfigDir(), tabsFileName+".pre-single-orca-"+newTabID()+".bak")
	if err := replaceDesktopModelSnapshot(backup, nil, f.modelMigrationSnapshot.raw); err != nil {
		return fmt.Errorf("back up duplicate Orca tabs: %w", err)
	}
	kept := f.Tabs[:0]
	for i, entry := range f.Tabs {
		if i != owner && entry.Scope == scopeAutomation && strings.TrimSpace(entry.TopicID) == mainID {
			continue
		}
		kept = append(kept, entry)
	}
	f.Tabs = kept
	return nil
}

// restoreOrBuildTabs restores the tabs from the last session, or creates a
// default independent-workspace tab on first launch.
func (a *App) restoreOrBuildTabs() {
	cfg, err := config.Load()
	if err != nil {
		a.stopDesktopModelStartup(err)
		return
	}
	startupConfig := *cfg
	ctx := a.ctx
	var leakedTestTopics map[string]struct{}
	if !qaEnabled() {
		ensureWorkspace()
		leakedTestTopics = a.cleanupLeakedBootReviewSessions()
	}
	if !qaEnabled() && assistantMemoryFeatureAvailable("") {
		defer func() { a.schedulePendingAssistantMemories() }()
	}

	mainAutomationTopic, _ := a.ensureAutomationMainTopic()
	// Load i18n from the first available config.
	// Prefer DesktopLanguage (desktop UI setting) over Language (CLI setting),
	// so the user's language choice in desktop settings takes effect.
	lang := cfg.DesktopLanguage()
	if lang == "" {
		lang = cfg.Language
	}
	i18n.DetectLanguage(lang)

	var f desktopTabsFile
	if qaEnabled() {
		f, err = a.loadQATabs()
		if err != nil {
			a.stopDesktopModelStartup(err)
			return
		}
	} else {
		f = loadTabsFile()
	}
	if migrateMimoCredentialsV10(&startupConfig, f) {
		// Re-read the process-visible credentials after the one-time split so the
		// controllers built below never observe the legacy shared key.
		cfg, err = config.Load()
		if err != nil {
			a.stopDesktopModelStartup(err)
			return
		}
		startupConfig = *cfg
	}
	if !qaEnabled() {
		a.migrateDesktopModels(&f, &startupConfig)
		normalizeLegacyMimoDesktopState(&startupConfig, &f, currentMimoCredentialSource())
	}
	if err := f.reconcileMainTabs(mainAutomationTopic.ID); err != nil {
		a.stopDesktopModelStartup(err)
		return
	}
	if len(leakedTestTopics) > 0 {
		kept := f.Tabs[:0]
		for _, entry := range f.Tabs {
			if _, leaked := leakedTestTopics[entry.TopicID]; leaked {
				if f.ActiveTab == entry.ID {
					f.ActiveTab = ""
				}
				continue
			}
			kept = append(kept, entry)
		}
		f.Tabs = kept
	}
	a.mu.Lock()
	a.recentPrefs = f.RecentConversationPrefs
	a.closedTopicModels = f.ClosedTopicModels
	a.deepSeekModelVersion = f.DeepSeekModelVersion
	if !a.recentPrefs.ModeInitialized {
		a.recentPrefs.PromptMode = promptModeAssistant
		a.recentPrefs.ModeInitialized = true
	}
	a.recentPrefs.PromptMode = normalizeProductPromptMode(a.recentPrefs.PromptMode, a.recentPrefs.EnhancedMode)
	a.recentPrefs.EnhancedMode = false
	a.mu.Unlock()
	if len(f.Tabs) > 0 {
		toBuild := make([]*WorkspaceTab, 0, len(f.Tabs))
		for _, entry := range f.Tabs {
			a.mu.Lock()
			id := a.restoredTabIDLocked(entry.ID)
			a.trackDesktopModelTabRestore(entry, id)
			a.mu.Unlock()

			var forkErr error
			if entry.Scope == scopeAutomation && (mainAutomationTopic.ID == "" || strings.TrimSpace(entry.TopicID) != mainAutomationTopic.ID) {
				entry.Mode, entry.ToolApprovalMode = "", ""
				forkErr = recoverPinnedAutomationFork(&entry, mainAutomationTopic.ID)
				if forkErr == nil {
					entry.Scope = "global"
				}
			}
			var tab *WorkspaceTab
			if forkErr != nil {
				// Keep the original pin for retry. Never boot an unverified
				// transcript or replace it with a blank independent session.
				tab = &WorkspaceTab{
					ID: id, Scope: scopeAutomation, WorkspaceRoot: entry.WorkspaceRoot,
					TopicID: entry.TopicID, TopicTitle: forkTopicTitle(automationMainTopicTitle),
					ReadOnly: true, StartupErr: forkErr.Error(), disabledMCP: map[string]ServerView{},
				}
			} else if entry.Scope == scopeAutomation {
				tab = a.createTabEntryWithID(scopeAutomation, automationWorkspaceRoot(), mainAutomationTopic.ID, id)
			} else if entry.Scope == "project" {
				tab = a.createTabEntryWithID(entry.Scope, entry.WorkspaceRoot, entry.TopicID, id)
			} else {
				topicID := strings.TrimSpace(entry.TopicID)
				if topicID == "" {
					topicID = newTopicID()
				}
				workspaceRoot := independentWorkspaceRoot(topicID)
				if root, err := ensureIndependentWorkspaceRoot(topicID); err == nil {
					workspaceRoot = root
				}
				tab = a.createTabEntryWithID("global", workspaceRoot, topicID, id)
			}
			tab.model = entry.Model
			if tab.Scope == scopeAutomation && !tab.ReadOnly {
				requested := strings.TrimSpace(startupConfig.Bot.Model)
				if requested == "" {
					requested = strings.TrimSpace(entry.Model)
				}
				if resolved, _, ok := startupConfig.ResolveModelWithFallback(requested); ok {
					tab.model = resolved
				}
			}
			tab.effort = cloneStringPtr(entry.Effort)
			tab.mode = persistedTabMode(entry.Mode)
			tab.goal = strings.TrimSpace(entry.Goal)
			tab.toolApprovalMode = normalizeToolApprovalMode(entry.ToolApprovalMode)
			if tab.toolApprovalMode == control.ToolApprovalAsk && tabModeHasAutoApproveTools(entry.Mode) {
				tab.toolApprovalMode = control.ToolApprovalYolo
			}
			tab.askWorkflow = entry.AskWorkflow
			tab.stepThinking = entry.StepThinking
			if tab.Scope == scopeAutomation && !tab.ReadOnly {
				tab.promptMode = promptModeOrca
				if startupConfig.Desktop.AutomationFullAccess {
					tab.toolApprovalMode = control.ToolApprovalYolo
				}
			} else {
				tab.promptMode = normalizeProductPromptMode(entry.PromptMode, entry.EnhancedMode)
			}
			tab.enhancedMode = false
			tab.SessionPath = strings.TrimSpace(entry.SessionPath)
			tab.draft = restoredConversationDraft(tab, entry)
			if tab.draft {
				tab.TopicTitle = defaultTopicTitle
			}
			tab.sink = &tabEventSink{tabID: tab.ID, app: a, ctx: ctx}
			a.mu.Lock()
			a.tabs[tab.ID] = tab
			a.tabOrder = append(a.tabOrder, tab.ID)
			a.mu.Unlock()
			if forkErr == nil {
				toBuild = append(toBuild, tab)
			}
		}
		a.mu.Lock()
		if _, ok := a.tabs[f.ActiveTab]; ok {
			a.activeTabID = f.ActiveTab
		} else {
			ordered := a.orderedTabIDsLocked()
			if len(ordered) > 0 {
				a.activeTabID = ordered[0]
			}
		}
		a.mu.Unlock()
		a.mu.Lock()
		a.saveTabsLocked()
		a.mu.Unlock()
		for _, tab := range toBuild {
			a.startTabControllerBuild(tab)
		}
		return
	}

	// First launch: create a default independent-workspace tab.
	topicID := newTopicID()
	workspaceRoot := independentWorkspaceRoot(topicID)
	if root, err := ensureIndependentWorkspaceRoot(topicID); err == nil {
		workspaceRoot = root
	}
	tab := a.createTabEntry("global", workspaceRoot, topicID)
	tab.sink = &tabEventSink{tabID: tab.ID, app: a, ctx: ctx}
	tab.TopicTitle = defaultTopicTitle
	tab.draft = true
	a.mu.Lock()
	a.tabs[tab.ID] = tab
	a.tabOrder = append(a.tabOrder, tab.ID)
	a.activeTabID = tab.ID
	a.mu.Unlock()
	a.startTabControllerBuild(tab)
}

func (a *App) createTabEntry(scope, workspaceRoot, topicID string) *WorkspaceTab {
	return a.createTabEntryWithID(scope, workspaceRoot, topicID, newTabID())
}

func (a *App) createTabEntryWithID(scope, workspaceRoot, topicID, id string) *WorkspaceTab {
	if scope == scopeAutomation {
		workspaceRoot = automationWorkspaceRoot()
		if strings.TrimSpace(topicID) == "" {
			if mainTopic, err := a.ensureAutomationMainTopic(); err == nil {
				topicID = mainTopic.ID
			}
		}
	} else if scope != "project" {
		scope = "global"
		if strings.TrimSpace(topicID) == "" {
			topicID = newTopicID()
		}
		if root, err := ensureIndependentWorkspaceRoot(topicID); err == nil {
			workspaceRoot = root
		} else if strings.TrimSpace(workspaceRoot) == "" {
			workspaceRoot = independentWorkspaceRoot(topicID)
		}
	}
	tab := &WorkspaceTab{
		ID:               id,
		Scope:            scope,
		WorkspaceRoot:    workspaceRoot,
		TopicID:          topicID,
		TopicTitle:       topicTitleForTab(scope, workspaceRoot, topicID),
		mode:             "normal",
		toolApprovalMode: control.ToolApprovalAsk,
		disabledMCP:      map[string]ServerView{},
	}
	a.applyRecentPrefsToNewTabLocked(tab)
	if scope == scopeAutomation {
		tab.promptMode = promptModeOrca
		tab.enhancedMode = false
		tab.ReadOnly = !isAutomationMainTopic(topicID)
	}
	return tab
}

func (a *App) applyRecentPrefsToNewTabLocked(tab *WorkspaceTab) {
	if tab == nil {
		return
	}
	prefs := a.recentPrefs
	if model := strings.TrimSpace(prefs.Model); model != "" {
		tab.model = model
	}
	tab.effort = cloneStringPtr(prefs.Effort)
	if prefs.UseDefault && tab.Scope != scopeAutomation {
		// Resolve the actual workspace default at build time. A conversation
		// pinned to another model must not change the next new conversation.
		tab.model, tab.effort = "", nil
	}
	if approval := persistedToolApprovalMode(prefs.ToolApprovalMode); approval != "" {
		tab.toolApprovalMode = approval
	}
	tab.promptMode = normalizeProductPromptMode(prefs.PromptMode, prefs.EnhancedMode)
	tab.enhancedMode = false
	tab.mode = "normal"
	tab.goal = ""
	tab.askWorkflow = false
	tab.stepThinking = false
}

// A model is a property of the conversation, not the last active window.
// Only keep a qualified selector while the topic has no open tab.
func closedTopicModelKey(scope, root, topicID string) string {
	if scope == "project" {
		root = normalizeProjectRoot(root)
		if goruntime.GOOS == "windows" {
			root = strings.ToLower(root)
		}
	}
	return topicSummaryKey(scope, root, topicID)
}

func (a *App) rememberClosedTopicModelLocked(tab *WorkspaceTab) {
	if tab == nil || tab.draft || tab.TopicID == "" || tab.Scope == scopeAutomation || qaEnabled() {
		return
	}
	if source, model, ok := strings.Cut(tab.model, "/"); !ok || source == "" || model == "" {
		return
	}
	if a.closedTopicModels == nil {
		a.closedTopicModels = make(map[string]string)
	}
	a.closedTopicModels[closedTopicModelKey(tab.Scope, tab.WorkspaceRoot, tab.TopicID)] = tab.model
}

func (a *App) rememberConversationPrefsLocked(tab *WorkspaceTab) {
	if tab == nil || tab.Scope == scopeAutomation {
		return
	}
	a.recentPrefs = recentConversationPrefs{
		UseDefault:       a.recentPrefs.UseDefault,
		Model:            strings.TrimSpace(tab.model),
		Effort:           cloneStringPtr(tab.effort),
		ToolApprovalMode: persistedToolApprovalMode(currentTabToolApprovalMode(tab)),
		PromptMode:       currentTabPromptMode(tab),
		EnhancedMode:     tabPromptModeIsEnhanced(tab),
		ModeInitialized:  true,
	}
}

func (a *App) persistConversationPrefs(tabID string, tab *WorkspaceTab) {
	a.mu.Lock()
	defer a.mu.Unlock()
	if tab == nil || a.tabs[tabID] != tab {
		return
	}
	a.rememberConversationPrefsLocked(tab)
	a.saveTabsLocked()
}

func (a *App) snapshotAllTabs() {
	a.mu.RLock()
	controllers := make([]*control.Controller, 0, len(a.tabs))
	for _, t := range a.tabs {
		if t.Ctrl != nil {
			controllers = append(controllers, t.Ctrl)
		}
	}
	a.mu.RUnlock()
	for _, ctrl := range controllers {
		if err := ctrl.Snapshot(); err != nil {
			slog.Warn("background: could not save conversation", "err", err)
		}
	}
}

// shutdown closes application resources after beforeClose has handled the final
// window-state capture.
func (a *App) shutdown(context.Context) {
	a.stopOrcaAccount()
	if a.browser != nil {
		a.browser.shutdown()
	}
	a.stopInstallerShutdownListener()
	// OnShutdown runs after Wails has begun tearing down the native window. Close
	// late frontend saves without querying that invalid window again.
	a.closeWindowStateSaves()
	_ = a.CancelUpdateDownload()
	a.stopDesktopBotGateway()
	if a.computerUse != nil {
		_ = a.computerUse.Stop("application shutdown")
	}
	if a.localServer != nil {
		_ = a.localServer.Stop()
	}
	a.stopTray()

	type closingTab struct {
		ctrl   *control.Controller
		memory assistantMemoryCandidate
	}
	a.mu.RLock()
	tabs := make([]closingTab, 0, len(a.tabs))
	for _, t := range a.tabs {
		tabs = append(tabs, closingTab{t.Ctrl, a.assistantMemoryCandidateForTabLocked(t)})
	}
	a.mu.RUnlock()

	// Cancel all controllers before waiting: a coordinator can be waiting on
	// another tab. Wails already cancelled the UI context, so share a bounded
	// drain deadline across the tabs and snapshot after the final tool events.
	for _, t := range tabs {
		if t.ctrl != nil {
			t.ctrl.Retire()
		}
	}
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	for _, t := range tabs {
		if t.ctrl != nil && !finishRetiredController(ctx, t.ctrl) {
			continue
		}
		if assistantMemoryAvailable() && usesAssistantMemory(t.memory.PromptMode) {
			a.markAssistantMemoryPendingForCandidate(t.memory, false)
		}
	}
}

// finishRetiredController returns true only for a final, current snapshot.
func finishRetiredController(ctx context.Context, ctrl *control.Controller) bool {
	save := func() bool {
		recovery, err := ctrl.SnapshotForClose()
		if err != nil {
			slog.Warn("shutdown: could not save conversation", "err", err)
			return false
		}
		if recovery != "" {
			slog.Warn("shutdown: preserved conflicting conversation", "recovery", recovery)
			return false
		}
		return true
	}
	if err := ctrl.WaitIdle(ctx); err != nil {
		// Close waits indefinitely for jobs. Take a best-effort snapshot now
		// and leave cleanup with the job instead of blocking the whole app.
		slog.Warn("shutdown: work still draining at snapshot", "err", err)
		save()
		go func() {
			_ = ctrl.WaitIdle(context.Background())
			save()
			ctrl.Close()
		}()
		return false
	}
	ok := save()
	ctrl.Close()
	return ok
}

// domReady is called (via OnDomReady) after the webview finishes loading its DOM
// but before the window is shown (StartHidden). It restores the saved window
// position and size, then calls WindowShow so the user never sees the default
// size/position flash.
func (a *App) domReady(_ context.Context) {
	state, ok := loadWindowState()
	if ok {
		// Validate saved position against current screens. Wails v2 doesn't
		// expose per-screen origin (x,y offsets) so we can only do a basic
		// sanity check: ensure the window origin falls within a generous
		// estimate of the screen area. If the user unplugged an external
		// display, negative or out-of-bounds coordinates are caught here.
		valid := state.X >= 0 && state.Y >= 0
		if valid {
			screens, err := runtime.ScreenGetAll(a.ctx)
			if err == nil && len(screens) > 0 {
				maxW, maxH := 0, 0
				for _, sc := range screens {
					if sc.Size.Width > maxW {
						maxW = sc.Size.Width
					}
					if sc.Size.Height > maxH {
						maxH = sc.Size.Height
					}
				}
				if state.X > maxW*2 || state.Y > maxH*2 {
					valid = false
				}
			}
		}
		if valid {
			runtime.WindowSetPosition(a.ctx, state.X, state.Y)
		} else {
			runtime.WindowCenter(a.ctx)
		}
	} else {
		runtime.WindowCenter(a.ctx)
	}

	if ok && state.Maximised {
		runtime.WindowMaximise(a.ctx)
	}

	runtime.WindowShow(a.ctx)
}

// --- bound command surface (frontend → controller) ---
// Each method guards on a nil controller so a pre-startup or failed-build call
// returns a descriptive error instead of panicking or silently dropping input.

// Submit runs raw user input as a turn; slash commands and @-references are
// resolved by the controller. Output arrives asynchronously on eventChannel.
func (a *App) Submit(input string) error {
	return a.SubmitToTab("", input)
}

// Take identity admission first. No caller may wait on runtimeMu while
// holding submitMu: rebuilds and queued sends acquire them in that order.
func (a *App) lockSubmission(tabID string) (*WorkspaceTab, error) {
	tab := a.tabByID(tabID)
	if tab == nil {
		return nil, workspaceNotReadyErr(nil)
	}
	tab.submitMu.Lock()
	a.mu.RLock()
	live := a.tabs[tab.ID] == tab && !tab.closing
	a.mu.RUnlock()
	if !live {
		tab.submitMu.Unlock()
		return nil, fmt.Errorf("conversation is closing")
	}
	return tab, nil
}

func (a *App) SubmitToTab(tabID, input string) error {
	done, err := a.beginAppWork()
	if err != nil {
		return err
	}
	defer done()
	tabID = a.pinNewSessionTab(tabID, input)
	tabID = a.toolLibrarySubmitTarget(tabID)
	releaseIdentity, err := a.beginToolLibraryAdmission(tabID, input)
	if err != nil {
		return err
	}
	defer releaseIdentity()
	if tab := a.tabByID(tabID); tab != nil && tab.ReadOnly {
		return fmt.Errorf("此自动化历史为只读，请在 Orca 主对话中继续。")
	}
	trimmed := strings.TrimSpace(input)
	tab, err := a.lockSubmission(tabID)
	if err != nil {
		return err
	}
	tabID = tab.ID
	if a.queueSubmitDuringRuntimeReconfigure(tabID, pendingRuntimeSubmit{input: input}) {
		tab.submitMu.Unlock()
		return nil
	}
	if trimmed == "/effort" || strings.HasPrefix(trimmed, "/effort ") {
		tab.submitMu.Unlock()
		a.runEffortCommandForTab(tabID, trimmed)
		return nil
	}
	defer tab.submitMu.Unlock()
	ctrl := a.ctrlByTabID(tabID)
	if ctrl == nil {
		return workspaceNotReadyErr(a.tabByID(tabID))
	}
	if err := a.checkModelAdmission(tab, input); err != nil {
		return err
	}
	a.submitAdmittedController(tabID, ctrl, input, input)
	return nil
}

// RunShell executes a shell command directly (bypassing the model) and streams
// output as events on eventChannel.
func (a *App) RunShell(command string) {
	a.RunShellForTab("", command)
}

func (a *App) RunShellForTab(tabID, command string) {
	done, err := a.beginAppWork()
	if err != nil {
		a.noticeForTab(tabID, err.Error())
		return
	}
	defer done()
	releaseIdentity, err := a.beginIdentityAdmission(tabID)
	if err != nil {
		a.noticeForTab(tabID, err.Error())
		return
	}
	defer releaseIdentity()
	if tab := a.tabByID(tabID); tab != nil && tab.ReadOnly {
		a.noticeForTab(tab.ID, "此自动化历史为只读，请在 Orca 主对话中继续。")
		return
	}
	tab, err := a.lockSubmission(tabID)
	if err != nil {
		a.noticeForTab(tabID, err.Error())
		return
	}
	defer tab.submitMu.Unlock()
	a.mu.RLock()
	ctrl, switching := tab.Ctrl, tab.runtimeReconfiguring
	a.mu.RUnlock()
	if switching {
		a.noticeForTab(tab.ID, "conversation is being reconfigured; try again")
		return
	}
	if ctrl != nil {
		ctrl.RunShell(command)
	}
}

// SubmitDisplay runs input as a turn while recording a shorter UI-only display
// string for the saved desktop transcript. The model still receives input.
func (a *App) SubmitDisplay(display, input string) error {
	return a.SubmitDisplayToTab("", display, input)
}

func (a *App) SubmitDisplayToTab(tabID, display, input string) error {
	done, err := a.beginAppWork()
	if err != nil {
		return err
	}
	defer done()
	tabID = a.pinNewSessionTab(tabID, input)
	tabID = a.toolLibrarySubmitTarget(tabID)
	releaseIdentity, err := a.beginToolLibraryAdmission(tabID, input)
	if err != nil {
		return err
	}
	defer releaseIdentity()
	if tab := a.tabByID(tabID); tab != nil && tab.ReadOnly {
		return fmt.Errorf("此自动化历史为只读，请在 Orca 主对话中继续。")
	}
	tab, err := a.lockSubmission(tabID)
	if err != nil {
		return err
	}
	defer tab.submitMu.Unlock()
	tabID = tab.ID
	if a.queueSubmitDuringRuntimeReconfigure(tabID, pendingRuntimeSubmit{display: display, input: input}) {
		return nil
	}
	ctrl := a.ctrlByTabID(tabID)
	if ctrl == nil {
		return workspaceNotReadyErr(a.tabByID(tabID))
	}
	if err := a.checkModelAdmission(tab, input); err != nil {
		return err
	}
	if strings.TrimSpace(input) != "/new" {
		a.mu.Lock()
		if tab := a.tabByIDLocked(tabID); tab != nil {
			a.rememberConversationPrefsLocked(tab)
			a.saveTabsLocked()
		}
		a.mu.Unlock()
	}
	a.submitAdmittedController(tabID, ctrl, display, input)
	return nil
}

func (a *App) queueSubmitDuringRuntimeReconfigure(tabID string, pending pendingRuntimeSubmit) bool {
	a.mu.Lock()
	defer a.mu.Unlock()
	tab := a.tabByIDLocked(tabID)
	if tab == nil || !tab.runtimeReconfiguring {
		return false
	}
	if tab.pendingSubmitCount == 0 {
		tab.pendingSubmitEpoch++
	}
	pending.epoch = tab.pendingSubmitEpoch
	pending.generation = tab.runtimeGeneration
	tab.pendingSubmitCount++
	tab.pendingRuntimeSubmits = append(tab.pendingRuntimeSubmits, pending)
	return true
}

func (a *App) bindControllerDisplayRecorder(ctrl *control.Controller) {
	if ctrl == nil {
		return
	}
	ctrl.SetDisplayRecorder(func(content, display string) {
		dir := ctrl.SessionDir()
		if dir == "" {
			dir = config.SessionDir()
		}
		_ = recordSessionDisplay(dir, ctrl.SessionPath(), content, display)
	})
}

// Cancel aborts the in-flight turn.
func (a *App) Cancel() {
	a.CancelTab("")
}

func (a *App) CancelTab(tabID string) {
	if ctrl := a.ctrlByTabID(tabID); ctrl != nil {
		ctrl.Cancel()
	}
}

type CancelAck = control.CancelAck

// RequestCancelTab acknowledges whether a running turn accepted cancellation.
// Completion still arrives through turn_completed(cancelled).
func (a *App) RequestCancelTab(tabID string) CancelAck {
	return a.RequestCancelTurnForTab(tabID, "")
}

func pendingSubmitID(tab *WorkspaceTab) string {
	return fmt.Sprintf("queued-%s-%d", tab.ID, tab.pendingSubmitEpoch)
}

func (a *App) TurnStatusForTab(tabID string) control.TurnStatus {
	a.mu.RLock()
	defer a.mu.RUnlock()
	tab := a.tabByIDLocked(tabID)
	if tab == nil {
		return control.TurnStatus{}
	}
	var status control.TurnStatus
	if tab.Ctrl != nil {
		status = tab.Ctrl.TurnStatus()
	}
	if !status.Running && tab.pendingSubmitCount > 0 {
		return control.TurnStatus{Running: true, TurnID: pendingSubmitID(tab)}
	}
	return status
}

func (a *App) RequestCancelTurnForTab(tabID, turnID string) CancelAck {
	tab := a.tabByID(tabID)
	if tab == nil {
		return CancelAck{}
	}
	tab.submitMu.Lock()
	defer tab.submitMu.Unlock()
	a.mu.Lock()
	if a.tabs[tab.ID] != tab {
		a.mu.Unlock()
		return CancelAck{}
	}
	ctrl := tab.Ctrl
	var status control.TurnStatus
	if ctrl != nil {
		status = ctrl.TurnStatus()
	}
	pendingID := pendingSubmitID(tab)
	queued := tab.pendingSubmitCount > 0
	// A queued admission retains its identity while that exact turn executes.
	if turnID != "" && turnID == tab.launchedPendingID && status.TurnID == tab.launchedPendingTurn {
		turnID = status.TurnID
	}
	// Never clear a successor's queue when a stale turn cancellation arrives.
	if turnID != "" && turnID != status.TurnID && !(queued && turnID == pendingID) {
		a.mu.Unlock()
		return CancelAck{TurnStatus: status}
	}
	if queued {
		tab.pendingSubmitEpoch++
		tab.pendingSubmitCount = 0
		tab.pendingRuntimeSubmits = nil
	}
	a.mu.Unlock()
	if queued && !status.Running {
		return CancelAck{Accepted: true, TurnStatus: control.TurnStatus{TurnID: pendingID, Outcome: event.TurnOutcomeCancelled}}
	}
	if ctrl == nil {
		return CancelAck{}
	}
	return ctrl.CancelTurn(turnID)
}

// Steer sends mid-turn guidance to the agent without interrupting the in-flight request.
func (a *App) Steer(text string) {
	a.SteerForTab("", text)
}

// SteerForTab sends mid-turn guidance to a specific tab's agent.
func (a *App) SteerForTab(tabID, text string) {
	done, err := a.beginAppWork()
	if err != nil {
		a.notice(err.Error())
		return
	}
	defer done()
	tabID = a.pinNewSessionTab(tabID, text)
	tabID = a.toolLibrarySubmitTarget(tabID)
	releaseIdentity, err := a.beginIdentityAdmission(tabID)
	if err != nil {
		a.noticeForTab(tabID, err.Error())
		return
	}
	ctrl := a.ctrlByTabID(tabID)
	steered := ctrl != nil && ctrl.SteerRunning(text)
	releaseIdentity()
	if ctrl != nil && !steered {
		// An idle steer is a new submission and needs the same settings refresh.
		if err := a.SubmitToTab(tabID, text); err != nil {
			a.noticeForTab(tabID, err.Error())
		}
	}
}

// SteerDisplayForTab preserves visible attachments and rejects stale guidance.
func (a *App) SteerDisplayForTab(tabID, display, input, expectedTurn, id string) error {
	done, err := a.beginAppWork()
	if err != nil {
		return err
	}
	defer done()
	releaseIdentity, err := a.beginIdentityAdmission(tabID)
	if err != nil {
		return err
	}
	defer releaseIdentity()
	ctrl := a.ctrlByTabID(tabID)
	if ctrl == nil {
		return fmt.Errorf("conversation is not ready; your draft is preserved")
	}
	return ctrl.SteerDisplay(input, display, expectedTurn, id)
}

// Approve answers a pending approval_request by ID: allow runs the call, session
// also remembers the grant for the rest of the session.
func (a *App) Approve(id string, allow, session, persist bool) {
	ctrl := a.ctrlByTabID("")
	if ctrl != nil {
		ctrl.Approve(id, allow, session, persist)
	}
}

// ApproveTab is like Approve but scoped to a specific tab.
func (a *App) ApproveTab(tabID, id string, allow, session, persist bool) {
	if a.conversationBroker != nil {
		routed := a.conversationBroker.ApproveForSource(tabID, id, allow, session, persist)
		if routed != bot.ResponseNotOwned {
			return
		}
	}
	ctrl := a.ctrlByTabID(tabID)
	if ctrl != nil {
		ctrl.Approve(id, allow, session, persist)
	}
}

// ReplayPendingPrompts asks every tab's controller to re-emit any approval/ask
// prompt that is currently blocking its run loop. The frontend calls this once
// its event subscription is live (on load/reconnect) so a session that was
// already awaiting confirmation rebuilds its modal instead of showing a
// "waiting" status with no way to answer — and no way to stop.
func (a *App) ReplayPendingPrompts() {
	a.mu.RLock()
	tabs := make([]*WorkspaceTab, 0, len(a.tabs))
	for _, t := range a.tabs {
		tabs = append(tabs, t)
	}
	a.mu.RUnlock()
	for _, t := range tabs {
		if t.Ctrl != nil {
			t.Ctrl.ReplayPendingPrompts()
		}
	}
}

// SetPlanMode toggles the read-only plan axis while preserving the current
// tool-auto-approval axis.
func (a *App) SetPlanMode(on bool) {
	a.setPlanModeForTab("", on)
}

func (a *App) setPlanModeForTab(tabID string, on bool) {
	current := a.currentModeForTab(tabID)
	a.SetModeForTab(tabID, tabModeFromAxes(on, tabModeHasAutoApproveTools(current)))
}

// SetMode applies a composer gating mode ("plan" | "yolo" | "plan-yolo" |
// anything else =
// normal) in one call, so a turn submitted right after the switch can't race a
// half-applied plan/tool-auto-approval pair.
func (a *App) SetMode(mode string) {
	a.SetModeForTab("", mode)
}

func (a *App) SetModeForTab(tabID, mode string) {
	normalized := normalizeTabMode(mode)
	a.mu.Lock()
	tab := a.tabByIDLocked(tabID)
	if tab == nil {
		a.mu.Unlock()
		return
	}
	tab.mode = normalized
	tab.toolApprovalMode = normalizeToolApprovalMode(tab.toolApprovalMode)
	if tabModeHasAutoApproveTools(normalized) {
		tab.toolApprovalMode = control.ToolApprovalYolo
	} else if tab.toolApprovalMode == control.ToolApprovalYolo {
		tab.toolApprovalMode = control.ToolApprovalAsk
	}
	ctrl := tab.Ctrl
	approvalMode := tab.toolApprovalMode
	tabIDForSave := tab.ID
	a.mu.Unlock()
	applyTabModeToController(ctrl, normalized)
	applyTabToolApprovalModeToController(ctrl, approvalMode)
	a.mu.Lock()
	if a.tabs[tabIDForSave] == tab {
		a.saveTabsLocked()
	}
	a.mu.Unlock()
}

func applyTabModeToController(ctrl *control.Controller, mode string) {
	if ctrl == nil {
		return
	}
	switch normalizeTabMode(mode) {
	case "plan":
		ctrl.SetMode(true, false)
	case "yolo":
		ctrl.SetMode(false, true)
	case "plan-yolo":
		ctrl.SetMode(true, true)
	default:
		ctrl.SetMode(false, false)
	}
}

func applyTabToolApprovalModeToController(ctrl *control.Controller, mode string) {
	if ctrl == nil {
		return
	}
	ctrl.SetToolApprovalMode(normalizeToolApprovalMode(mode))
}

func (a *App) currentModeForTab(tabID string) string {
	a.mu.RLock()
	tab := a.tabByIDLocked(tabID)
	mode := "normal"
	if tab != nil {
		mode = currentTabMode(tab)
	}
	a.mu.RUnlock()
	return mode
}

func normalizeCollaborationMode(mode string) string {
	switch strings.ToLower(strings.TrimSpace(mode)) {
	case "plan":
		return "plan"
	case "goal":
		return "goal"
	default:
		return "normal"
	}
}

func (a *App) SetCollaborationMode(mode string) {
	a.SetCollaborationModeForTab("", mode)
}

func (a *App) SetCollaborationModeForTab(tabID, mode string) {
	mode = normalizeCollaborationMode(mode)
	a.mu.Lock()
	tab := a.tabByIDLocked(tabID)
	if tab == nil {
		a.mu.Unlock()
		return
	}
	approvalMode := currentTabToolApprovalMode(tab)
	switch mode {
	case "plan":
		tab.mode = tabModeFromAxes(true, approvalMode == control.ToolApprovalYolo)
		tab.goal = ""
	case "goal":
		tab.mode = tabModeFromAxes(false, approvalMode == control.ToolApprovalYolo)
	default:
		tab.mode = tabModeFromAxes(false, approvalMode == control.ToolApprovalYolo)
		tab.goal = ""
	}
	ctrl := tab.Ctrl
	goal := tab.goal
	plan := tabModeHasPlan(tab.mode)
	tabIDForSave := tab.ID
	a.mu.Unlock()
	if ctrl != nil {
		ctrl.SetPlanMode(plan)
		ctrl.SetGoal(goal)
	}
	a.mu.Lock()
	if a.tabs[tabIDForSave] == tab {
		a.saveTabsLocked()
	}
	a.mu.Unlock()
}

// QuestionAnswer is the frontend's reply to one question in an ask_request.
type QuestionAnswer struct {
	QuestionID string   `json:"questionId"`
	Selected   []string `json:"selected"`
}

// AnswerQuestion resolves a pending ask_request (the `ask` tool) by ID with the
// user's selections per question.
func (a *App) AnswerQuestion(id string, answers []QuestionAnswer) {
	a.AnswerQuestionForTab("", id, answers)
}

func (a *App) AnswerQuestionForTab(tabID, id string, answers []QuestionAnswer) {
	out := make([]event.AskAnswer, len(answers))
	for i, an := range answers {
		out[i] = event.AskAnswer{QuestionID: an.QuestionID, Selected: an.Selected}
	}
	if a.conversationBroker != nil {
		routed := a.conversationBroker.AnswerForSource(tabID, id, out)
		if routed != bot.ResponseNotOwned {
			return
		}
	}
	ctrl := a.ctrlByTabID(tabID)
	if ctrl == nil {
		return
	}
	ctrl.AnswerQuestion(id, out)
}

// Compact runs one compaction pass on demand.
// Compact runs a plain compaction pass (the "compact now" button). Focus-guided
// compaction goes through Submit("/compact <focus>") instead.
func (a *App) Compact() error {
	done, err := a.beginAppWork()
	if err != nil {
		return err
	}
	defer done()
	a.mu.RLock()
	ctrl := a.activeCtrlLocked()
	a.mu.RUnlock()
	if ctrl == nil {
		return nil
	}
	return ctrl.Compact(a.ctx, "")
}

// workspaceNotReadyErr names why a session action arrived before the tab's
// controller existed: still starting, or failed to start. Silently returning
// nil here swallowed the click with no feedback (#3938).
func workspaceNotReadyErr(tab *WorkspaceTab) error {
	if qaEnabled() && tab != nil && tab.Ready && tab.StartupErr == "" && tab.Ctrl == nil {
		return errQALocalModel
	}
	if tab != nil && strings.TrimSpace(tab.StartupErr) != "" {
		return fmt.Errorf("workspace failed to start: %s", tab.StartupErr)
	}
	if tab != nil && tab.Ready && tab.Ctrl == nil && tab.draft {
		return errDesktopModelNotConnected
	}
	return fmt.Errorf("workspace is still starting")
}

// NewSession snapshots the current conversation and rotates to a fresh one.
func (a *App) NewSession() error {
	done, err := a.beginAppWork()
	if err != nil {
		return err
	}
	defer done()
	tab := a.activeTab()
	if tab == nil {
		return workspaceNotReadyErr(tab)
	}
	_, err = a.newSessionForTab(tab, nil)
	return err
}

// The UI action follows the active tab. An admitted /new instead belongs to
// its original tab, even if focus has moved before the worker runs.
func (a *App) newSessionForTab(tab *WorkspaceTab, submitted *slashNewSession) (*WorkspaceTab, error) {
	if submitted != nil {
		// A queue drain can start just before its runtime rebuild unlocks.
		tab.runtimeMu.Lock()
	} else if !tab.runtimeMu.TryLock() {
		return nil, fmt.Errorf("conversation is being reconfigured; try again")
	}
	defer tab.runtimeMu.Unlock()
	a.mu.RLock()
	ctrl := tab.Ctrl
	scope, topicID, root := tab.Scope, tab.TopicID, tab.WorkspaceRoot
	err := a.checkNewSessionLocked(tab, ctrl, submitted)
	a.mu.RUnlock()
	if err != nil {
		return nil, err
	}

	hasPages := a.browser.topicHasPages(tab.ID, topicID, scope, root)
	if !hasPages && !messagesHaveConversationContent(ctrl.History()) {
		if submitted != nil {
			a.mu.RLock()
			err := a.checkNewSessionLocked(tab, ctrl, submitted)
			a.mu.RUnlock()
			if err != nil {
				return nil, err
			}
		}
		tab.resetSessionTelemetry(ctrl.SessionIdentity())
		a.persistTabSessionPath(tab, ctrl.SessionPath())
		return tab, nil
	}

	// Project transcripts normally rotate in place. Browser pages belong to
	// the topic, so a fresh transcript alone would inherit the old pages.
	if scope == "global" || (scope == "project" && hasPages) {
		if err := ctrl.Snapshot(); err != nil {
			return nil, err
		}
		a.mu.Lock()
		if err := a.checkNewSessionLocked(tab, ctrl, submitted); err != nil {
			a.mu.Unlock()
			return nil, err
		}
		if tab.Scope != scope || tab.TopicID != topicID || tab.WorkspaceRoot != root {
			a.mu.Unlock()
			return nil, fmt.Errorf("conversation changed while starting a new session; try again")
		}
		next, err := a.installBlankTabLocked(scope, root, tab)
		a.mu.Unlock()
		if err != nil {
			return nil, err
		}
		a.releaseDetachedTab(tab, true)
		a.startTabControllerBuild(next)
		a.emitProjectTreeChanged()
		return next, nil
	}

	a.mu.Lock()
	if err := a.checkNewSessionLocked(tab, ctrl, submitted); err != nil {
		a.mu.Unlock()
		return nil, err
	}
	if a.activeTabLocked() == tab {
		a.rememberConversationPrefsLocked(tab)
	}
	a.mu.Unlock()
	if err := ctrl.NewSession(); err != nil {
		return nil, err
	}
	tab.resetSessionTelemetry(ctrl.SessionIdentity())
	a.mu.Lock()
	tab.mode = "normal"
	tab.goal = ""
	tab.askWorkflow = false
	tab.stepThinking = false
	a.saveTabsLocked()
	a.mu.Unlock()
	ctrl.SetPlanMode(false)
	ctrl.SetGoal("")
	ctrl.SetAskWorkflow(false)
	ctrl.SetStepThinking(false)
	a.persistTabSessionPath(tab, ctrl.SessionPath())
	return tab, nil
}

func (a *App) checkNewSessionLocked(tab *WorkspaceTab, ctrl *control.Controller, submitted *slashNewSession) error {
	if a.tabs[tab.ID] != tab || tab.Ctrl != ctrl || tab.runtimeReconfiguring || (submitted == nil && a.activeTabLocked() != tab) {
		return fmt.Errorf("conversation changed while starting a new session; try again")
	}
	if ctrl == nil {
		return workspaceNotReadyErr(tab)
	}
	if submitted != nil {
		if err := submitted.validateLocked(tab, ctrl); err != nil {
			return err
		}
	}
	if tab.ReadOnly {
		return fmt.Errorf("cannot start a new session in a read-only conversation")
	}
	if ctrl.Running() || tab.pendingSubmitCount != 0 {
		return fmt.Errorf("finish or cancel the current turn before starting a new session")
	}
	return nil
}

func messagesHaveConversationContent(messages []provider.Message) bool {
	for _, msg := range messages {
		if msg.Role != provider.RoleSystem {
			return true
		}
	}
	return false
}

// ClearSession discards the current conversation and rotates to a fresh unsaved one.
func (a *App) ClearSession() error {
	done, err := a.beginAppWork()
	if err != nil {
		return err
	}
	defer done()
	a.mu.RLock()
	tab := a.activeTabLocked()
	ctrl := a.activeCtrlLocked()
	a.mu.RUnlock()
	if ctrl == nil {
		return workspaceNotReadyErr(tab)
	}
	if err := ctrl.ClearSession(); err != nil {
		return err
	}
	if tab != nil {
		tab.resetSessionTelemetry(ctrl.SessionIdentity())
	}
	a.persistTabSessionPath(tab, ctrl.SessionPath())
	return nil
}

// CheckpointMeta summarises one rewind point (a user turn) for the desktop.
type CheckpointMeta struct {
	Turn            int      `json:"turn"`
	Prompt          string   `json:"prompt"`
	Files           []string `json:"files"` // paths changed during the turn
	Time            int64    `json:"time"`  // unix milliseconds
	CanCode         bool     `json:"canCode"`
	CanConversation bool     `json:"canConversation"`
}

// Checkpoints lists the session's rewind points, oldest first, for the rewind UI.
func (a *App) Checkpoints() []CheckpointMeta {
	return a.CheckpointsForTab("")
}

func (a *App) CheckpointsForTab(tabID string) []CheckpointMeta {
	a.mu.RLock()
	var ctrl *control.Controller
	if tab := a.tabByIDLocked(tabID); tab != nil {
		ctrl = tab.Ctrl
	}
	a.mu.RUnlock()
	if ctrl == nil {
		return []CheckpointMeta{}
	}
	metas := ctrl.Checkpoints()
	out := make([]CheckpointMeta, 0, len(metas))
	for _, m := range metas {
		out = append(out, CheckpointMeta{
			Turn:            m.Turn,
			Prompt:          m.Prompt,
			Files:           m.Paths,
			Time:            m.Time.UnixMilli(),
			CanCode:         len(m.Paths) > 0,
			CanConversation: ctrl.CheckpointHasBoundary(m.Turn),
		})
	}
	// RestoreCode(turn) reverts every file touched in this turn or any later one, so
	// a turn can rewind code even when it changed no files itself — as long as a
	// later turn did. Propagate CanCode backwards over the oldest-first list.
	hasCodeAfter := false
	for i := len(out) - 1; i >= 0; i-- {
		if len(out[i].Files) > 0 {
			hasCodeAfter = true
		}
		out[i].CanCode = hasCodeAfter
	}
	return out
}

// Rewind restores the session to the start of turn. scope is "code",
// "conversation", or "both" (anything else is treated as "both"). The frontend
// re-reads History after this resolves.
func (a *App) Rewind(turn int, scope string) error {
	releaseWork, admissionErr := a.beginAppWork()
	if admissionErr != nil {
		return admissionErr
	}
	defer releaseWork()
	a.mu.RLock()
	tab := a.activeTabLocked()
	var ctrl *control.Controller
	if tab != nil {
		ctrl = tab.Ctrl
	}
	a.mu.RUnlock()
	if ctrl == nil {
		return nil
	}
	s := control.RewindBoth
	switch scope {
	case "code":
		s = control.RewindCode
	case "conversation":
		s = control.RewindConversation
	}
	if err := ctrl.Rewind(turn, s); err != nil {
		return err
	}
	if tab != nil && (s == control.RewindConversation || s == control.RewindBoth) {
		tab.rewindTelemetryBefore(turn)
		tab.telemMu.Lock()
		tab.telemetrySessionID = ctrl.SessionIdentity()
		tab.telemMu.Unlock()
		if sp := ctrl.SessionPath(); sp != "" {
			tab.persistTelemetry(sp)
		}
	}
	return nil
}

// Fork branches the conversation at the start of turn into a new session tab
// (preserving the current tab), keeping code intact, and switches to the new tab.
func (a *App) Fork(turn int) (TabMeta, error) {
	releaseWork, admissionErr := a.beginAppWork()
	if admissionErr != nil {
		return TabMeta{}, admissionErr
	}
	defer releaseWork()
	a.mu.RLock()
	sourceTab := a.activeTabLocked()
	ctrl := a.activeCtrlLocked()
	if sourceTab == nil || ctrl == nil {
		a.mu.RUnlock()
		return TabMeta{}, nil
	}
	if sourceTab.Scope == scopeAutomation {
		state, err := sourceTab.replacementStateLocked(0)
		child := &WorkspaceTab{
			Scope:            "global",
			TopicID:          newTopicID(),
			TopicTitle:       forkTopicTitle(sourceTab.TopicTitle),
			model:            sourceTab.model,
			effort:           cloneStringPtr(sourceTab.effort),
			mode:             "normal",
			toolApprovalMode: control.ToolApprovalAsk,
			promptMode:       normalizeProductPromptMode(promptModeCoding, false),
			disabledMCP:      map[string]ServerView{},
		}
		root := sourceTab.WorkspaceRoot
		a.mu.RUnlock()
		if err != nil {
			return TabMeta{}, err
		}
		if err := a.forkAutomationPrefix(sourceTab, state, root, turn, child); err != nil {
			return TabMeta{}, err
		}
		return a.openForkTab(child)
	}
	scope := sourceTab.Scope
	workspaceRoot := sourceTab.WorkspaceRoot
	sourceWorkspaceRoot := sourceTab.WorkspaceRoot
	sourceTitle := sourceTab.TopicTitle
	model := sourceTab.model
	effort := cloneStringPtr(sourceTab.effort)
	mode := currentTabMode(sourceTab)
	disabledMCP := cloneServerViewMap(sourceTab.disabledMCP)
	mcpOrder := append([]string(nil), sourceTab.mcpOrder...)
	a.mu.RUnlock()

	newPath, err := ctrl.ForkSession(turn, "")
	if err != nil {
		return TabMeta{}, err
	}
	topicID := newTopicID()
	topicTitle := forkTopicTitle(sourceTitle)
	titleRoot := workspaceRoot
	if scope == "global" {
		titleRoot = ""
		if root, err := ensureIndependentWorkspaceRoot(topicID); err == nil {
			workspaceRoot = root
		} else {
			workspaceRoot = independentWorkspaceRoot(topicID)
		}
		if migratedPath, err := migrateForkSessionToWorkspace(newPath, sourceWorkspaceRoot, workspaceRoot); err == nil {
			newPath = migratedPath
		} else {
			return TabMeta{}, err
		}
	}
	if err := setTopicTitle(titleRoot, topicID, topicTitle); err != nil {
		return TabMeta{}, err
	}
	m, _ := agent.EnsureBranchMeta(newPath)
	m.Scope = scope
	m.WorkspaceRoot = workspaceRoot
	m.TopicID = topicID
	m.TopicTitle = topicTitle
	if err := agent.SaveBranchMeta(newPath, m); err != nil {
		return TabMeta{}, err
	}

	return a.openForkTab(&WorkspaceTab{
		Scope:         scope,
		WorkspaceRoot: workspaceRoot,
		TopicID:       topicID,
		TopicTitle:    topicTitle,
		SessionPath:   newPath,
		model:         model,
		effort:        effort,
		mode:          mode,
		disabledMCP:   disabledMCP,
		mcpOrder:      mcpOrder,
	})
}

func (a *App) openForkTab(tab *WorkspaceTab) (TabMeta, error) {
	a.mu.Lock()
	tabID := a.newUniqueTabIDLocked()
	tab.ID = tabID
	tab.sink = &tabEventSink{tabID: tabID, app: a}
	a.tabs[tabID] = tab
	a.tabOrder = append(a.tabOrder, tabID)
	previous := a.activeTabID
	a.setActiveTabLocked(tabID)
	if err := a.saveTabsLocked(); err != nil {
		a.setActiveTabLocked(previous)
		delete(a.tabs, tabID)
		a.removeTabOrderLocked(tabID)
		a.mu.Unlock()
		return TabMeta{}, err
	}
	meta := a.tabMeta(tab, true)
	a.mu.Unlock()

	a.emitProjectTreeChanged()
	a.startTabControllerBuild(tab)
	return meta, nil
}

func migrateForkSessionToWorkspace(sessionPath, sourceWorkspaceRoot, workspaceRoot string) (string, error) {
	sessionPath = strings.TrimSpace(sessionPath)
	workspaceRoot = strings.TrimSpace(workspaceRoot)
	if sessionPath == "" || workspaceRoot == "" {
		return sessionPath, nil
	}
	targetDir := desktopSessionDir(workspaceRoot)
	if filepath.Clean(filepath.Dir(sessionPath)) == filepath.Clean(targetDir) {
		return sessionPath, nil
	}
	loaded, err := agent.LoadSession(sessionPath)
	if err != nil {
		return "", err
	}
	if err := copyForkAttachments(loaded, sourceWorkspaceRoot, workspaceRoot); err != nil {
		return "", err
	}
	targetPath := filepath.Join(targetDir, filepath.Base(sessionPath))
	if _, err := os.Stat(targetPath); err == nil {
		targetPath = agent.NewSessionPath(targetDir, strings.TrimSuffix(filepath.Base(sessionPath), filepath.Ext(sessionPath)))
	} else if !os.IsNotExist(err) {
		return "", err
	}
	if err := loaded.Save(targetPath); err != nil {
		return "", err
	}
	return targetPath, nil
}

// SummarizeFrom / SummarizeUpTo compress the conversation from / up to the start
// of turn into one summary (Claude Code's "summarize from/up to here"), keeping
// code intact. The frontend re-reads History after this resolves.
func (a *App) SummarizeFrom(turn int) error {
	a.mu.RLock()
	ctrl := a.activeCtrlLocked()
	a.mu.RUnlock()
	if ctrl == nil {
		return nil
	}
	return ctrl.SummarizeFrom(a.ctx, turn)
}

func (a *App) SummarizeUpTo(turn int) error {
	a.mu.RLock()
	ctrl := a.activeCtrlLocked()
	a.mu.RUnlock()
	if ctrl == nil {
		return nil
	}
	return ctrl.SummarizeUpTo(a.ctx, turn)
}

// SessionMeta summarises one saved session for the history panel.
type SessionMeta struct {
	Path           string `json:"path"`
	Preview        string `json:"preview"`         // first user message
	Title          string `json:"title,omitempty"` // user-chosen name, when set (overrides preview)
	Turns          int    `json:"turns"`
	CreatedAt      int64  `json:"createdAt"`      // unix milliseconds
	LastActivityAt int64  `json:"lastActivityAt"` // unix milliseconds
	ModTime        int64  `json:"modTime"`        // compatibility alias for lastActivityAt
	DeletedAt      int64  `json:"deletedAt,omitempty"`
	Current        bool   `json:"current"`
	Open           bool   `json:"open"`
	Scope          string `json:"scope,omitempty"`
	WorkspaceRoot  string `json:"workspaceRoot,omitempty"`
	TopicID        string `json:"topicId,omitempty"`
	TopicTitle     string `json:"topicTitle,omitempty"`
}

type WorkspaceMeta struct {
	Path    string `json:"path"`
	Name    string `json:"name"`
	Current bool   `json:"current"`
}

func controllerSessionDir(ctrl *control.Controller) string {
	if ctrl != nil {
		if dir := ctrl.SessionDir(); dir != "" {
			return dir
		}
	}
	return desktopSessionDir("")
}

func tabSessionDir(tab *WorkspaceTab) string {
	if tab != nil {
		if tab.Ctrl != nil {
			if dir := tab.Ctrl.SessionDir(); dir != "" {
				return dir
			}
		}
		if dir := tabPinnedSessionDir(tab.SessionPath); dir != "" {
			return dir
		}
		if tab.WorkspaceRoot != "" {
			return desktopSessionDir(tab.WorkspaceRoot)
		}
	}
	return desktopSessionDir("")
}

func (a *App) activeSessionDir() string {
	a.mu.RLock()
	tab := a.activeTabLocked()
	dir := tabSessionDir(tab)
	a.mu.RUnlock()
	return dir
}

// ListSessions returns the saved sessions newest-first for the history panel,
// marking the one the current conversation is writing to and attaching any
// user-chosen titles.
func (a *App) ListSessions() []SessionMeta {
	dir := a.activeSessionDir()
	infos, err := a.cachedSessionInfos(dir)
	if err != nil {
		return []SessionMeta{}
	}
	titles := loadSessionTitles(dir)
	open := a.openSessionPaths(dir)
	active := a.activeSessionPath(dir)
	out := make([]SessionMeta, 0, len(infos))
	for _, s := range infos {
		_, isOpen := open[s.Path]
		out = append(out, sessionMetaFromInfo(s, titles[filepath.Base(s.Path)], s.Path == active, isOpen, 0))
	}
	return out
}

// ListTrashedSessions returns sessions that were moved to the local trash,
// newest-deleted first. These can be previewed, restored, or permanently purged.
func (a *App) ListTrashedSessions() []SessionMeta {
	out := []SessionMeta{}
	for _, dir := range a.trashSessionDirs() {
		paths, err := listTrashedSessionFiles(dir)
		if err != nil {
			continue
		}
		titles := loadSessionTitles(dir)
		for _, path := range paths {
			if item, ok := trashedSessionInfo(path, titles[filepath.Base(path)]); ok {
				out = append(out, item)
			}
		}
	}
	sort.Slice(out, func(i, j int) bool {
		if out[i].DeletedAt == out[j].DeletedAt {
			return out[i].LastActivityAt > out[j].LastActivityAt
		}
		return out[i].DeletedAt > out[j].DeletedAt
	})
	return out
}

func (a *App) trashedSessionDir(path string) (string, error) {
	if !filepath.IsAbs(path) {
		return "", fmt.Errorf("trash item requires its full path")
	}
	// A selected item already identifies its directory. Avoid rescanning all
	// independent workspaces on every preview, restore and purge.
	dir := filepath.Dir(filepath.Dir(filepath.Dir(filepath.Clean(path))))
	known := stringSliceHas(a.knownSessionDirs(), dir)
	if !known && !strings.HasPrefix(filepath.Base(filepath.Dir(dir)), independentSessionPrefix()) {
		return "", fmt.Errorf("trashed session path outside known session dirs: %s", path)
	}
	root, err := openHistoryDirectory(filepath.Dir(path))
	if err != nil {
		return "", err
	}
	defer root.Close()
	if _, _, _, err := validateTrashedSessionPath(dir, path); err != nil {
		return "", err
	}
	return dir, nil
}

func (a *App) sessionDirForPath(path string) (string, string, error) {
	for _, dir := range a.knownSessionDirs() {
		sessionPath, _, err := validateSessionPath(dir, path)
		if err == nil {
			return dir, sessionPath, nil
		}
	}
	return "", "", fmt.Errorf("session path outside known session dirs: %s", path)
}

func sessionMetaFromInfo(s agent.SessionInfo, title string, current, open bool, deletedAt int64) SessionMeta {
	return SessionMeta{
		Path:           s.Path,
		Preview:        s.Preview,
		Title:          title,
		Turns:          s.Turns,
		CreatedAt:      s.CreatedAt.UnixMilli(),
		LastActivityAt: s.LastActivityAt.UnixMilli(),
		ModTime:        s.LastActivityAt.UnixMilli(),
		DeletedAt:      deletedAt,
		Current:        current,
		Open:           open,
		Scope:          s.Scope,
		WorkspaceRoot:  s.WorkspaceRoot,
		TopicID:        s.TopicID,
		TopicTitle:     s.TopicTitle,
	}
}

// DeleteSession moves a saved session to the local trash. It refuses any open
// session because tab auto-save would recreate or append to the file later.
func (a *App) DeleteSession(path string) error {
	dir := a.activeSessionDir()
	sessionPath, key, err := validateSessionPath(dir, path)
	if err != nil {
		return err
	}
	if _, ok := a.openSessionPaths(dir)[sessionPath]; ok {
		return errActiveSession
	}
	if err := trashSessionArtifacts(dir, sessionPath, key); err != nil {
		return err
	}
	a.emitProjectTreeChanged()
	return nil
}

func (a *App) openSessionPaths(dir string) map[string]struct{} {
	a.mu.RLock()
	paths := make([]string, 0, len(a.tabs))
	for _, tab := range a.tabs {
		if tab != nil {
			paths = append(paths, tab.currentSessionPath())
		}
	}
	a.mu.RUnlock()

	out := make(map[string]struct{}, len(paths))
	for _, path := range paths {
		currentPath, _, err := validateSessionPath(dir, path)
		if err == nil {
			out[currentPath] = struct{}{}
		}
	}
	return out
}

func (a *App) activeSessionPath(dir string) string {
	a.mu.RLock()
	var path string
	if tab := a.tabs[a.activeTabID]; tab != nil {
		path = tab.currentSessionPath()
	}
	a.mu.RUnlock()
	currentPath, _, err := validateSessionPath(dir, path)
	if err != nil {
		return ""
	}
	return currentPath
}

// RestoreSession moves a trashed session back into the saved-session list.
func (a *App) RestoreSession(path string) error {
	dir, err := a.trashedSessionDir(path)
	if err != nil {
		return err
	}
	if err := restoreIndexedSession(dir, path); err != nil {
		return err
	}
	a.emitProjectTreeChanged()
	return nil
}

func restoreIndexedSession(dir, path string) error {
	sessionTrashMu.Lock()
	defer sessionTrashMu.Unlock()
	_, key, _, err := validateTrashedSessionPath(dir, path)
	if err != nil {
		return err
	}
	if err := restoreTrashedSessionFile(dir, path); err != nil {
		return err
	}
	return restoreSessionTopicIndex(dir, filepath.Join(dir, key))
}

// PurgeTrashedSession permanently removes a trashed session and its title/display
// sidecars.
func (a *App) PurgeTrashedSession(path string) error {
	dir, err := a.trashedSessionDir(path)
	if err != nil {
		return err
	}
	return a.purgeIndexedSession(dir, path)
}

// RenameSession sets a custom display name for a session (empty clears it back to
// the preview). It only affects the history panel; the file on disk is unchanged.
func (a *App) RenameSession(path, title string) error {
	return setSessionTitle(a.activeSessionDir(), path, title)
}

// ResumeSession snapshots the current conversation, then loads the session at
// path and continues it on the active tab. The model and working folder are
// unchanged; only the transcript is swapped. Returns the resumed messages for
// the frontend to render.
func (a *App) ResumeSession(path string) ([]HistoryMessage, error) {
	return a.ResumeSessionForTab("", path)
}

// A turn can start and finish while a replacement provider is being built.
// Compare its identity as well as checking for work at both boundaries.
type tabReplacement struct {
	ctrl                *control.Controller
	turn, session, path string
}

// Caller holds a.mu. Only submissions explicitly reserved for this build
// may follow it. A draining queue still owns work after the slice is cleared.
func (tab *WorkspaceTab) replacementStateLocked(reservedFor uint64) (tabReplacement, error) {
	state := tabReplacement{ctrl: tab.Ctrl}
	if tab.closing || tab.pendingSubmitCount != len(tab.pendingRuntimeSubmits) {
		return state, fmt.Errorf("finish or cancel queued work before changing conversation settings or history")
	}
	for _, pending := range tab.pendingRuntimeSubmits {
		if reservedFor == 0 || pending.generation != reservedFor {
			return state, fmt.Errorf("finish or cancel queued work before changing conversation settings or history")
		}
	}
	if ctrl := tab.Ctrl; ctrl != nil {
		status := ctrl.TurnStatus()
		if ctrl.Retired() {
			return state, control.ErrControllerRetired
		}
		if status.Running || ctrl.HasActiveExecutions() {
			return state, fmt.Errorf("finish or cancel the current turn and background jobs before changing conversation settings or history")
		}
		state.turn, state.session, state.path = status.TurnID, ctrl.SessionIdentity(), ctrl.SessionPath()
	}
	return state, nil
}

func (s tabReplacement) validateLocked(tab *WorkspaceTab) error {
	var reservedFor uint64
	if tab.runtimeReconfiguring {
		reservedFor = tab.runtimeGeneration
	}
	current, err := tab.replacementStateLocked(reservedFor)
	if err != nil {
		return err
	}
	if current != s {
		return fmt.Errorf("conversation changed during reconfiguration; try again")
	}
	return nil
}

func (a *App) beginTabReplacement(tab *WorkspaceTab) (tabReplacement, uint64, error) {
	tab.submitMu.Lock()
	defer tab.submitMu.Unlock()
	a.mu.Lock()
	defer a.mu.Unlock()
	if a.tabs[tab.ID] != tab {
		return tabReplacement{}, 0, fmt.Errorf("conversation closed")
	}
	state, err := tab.replacementStateLocked(0)
	if err != nil {
		return state, 0, err
	}
	return state, tab.beginRuntimeChangeLocked(), nil
}

func (a *App) validateTabReplacement(tab *WorkspaceTab, state tabReplacement) error {
	a.mu.RLock()
	defer a.mu.RUnlock()
	if a.tabs[tab.ID] != tab {
		return fmt.Errorf("conversation closed")
	}
	return state.validateLocked(tab)
}

// ResumeSessionForTab is the tab-scoped form of ResumeSession. History rows
// carry scope/workspace/topic metadata, so callers that opened or selected a
// matching tab should resume on that exact controller instead of whichever tab is
// active by the time the async call reaches the backend.
func (a *App) ResumeSessionForTab(tabID, path string) ([]HistoryMessage, error) {
	releaseWork, admissionErr := a.beginAppWork()
	if admissionErr != nil {
		return nil, admissionErr
	}
	defer releaseWork()
	tab := a.tabByID(tabID)
	if tab == nil {
		return []HistoryMessage{}, fmt.Errorf("tab is not ready")
	}
	if !tab.runtimeMu.TryLock() {
		return nil, fmt.Errorf("conversation is being reconfigured; try again")
	}
	defer tab.runtimeMu.Unlock()
	tab.submitMu.Lock()
	defer tab.submitMu.Unlock()
	a.mu.RLock()
	if a.tabs[tab.ID] != tab || tab.runtimeReconfiguring || tab.ReadOnly ||
		(tab.Ctrl == nil && (tabID != tab.ID || !tab.canSelectOfflineBranchLocked())) {
		a.mu.RUnlock()
		return nil, fmt.Errorf("conversation is not available for resume")
	}
	state, err := tab.replacementStateLocked(0)
	if err == nil && state.ctrl == nil {
		entry := desktopTabEntry{ID: tab.ID, Scope: tab.Scope, WorkspaceRoot: tab.WorkspaceRoot, TopicID: tab.TopicID, SessionPath: path}
		original, generation := tab.SessionPath, tab.runtimeGeneration
		a.mu.RUnlock()
		messages, err := readSelectedHistoryBranch(entry)
		if err != nil {
			return nil, err
		}
		a.mu.Lock()
		defer a.mu.Unlock()
		if a.tabs[entry.ID] != tab || tab.ID != entry.ID || tab.Scope != entry.Scope || tab.WorkspaceRoot != entry.WorkspaceRoot ||
			tab.TopicID != entry.TopicID || tab.SessionPath != original || tab.runtimeGeneration != generation ||
			tab.runtimeReconfiguring || tab.ReadOnly || !tab.canSelectOfflineBranchLocked() {
			return nil, fmt.Errorf("conversation changed while loading history")
		}
		if err := state.validateLocked(tab); err != nil {
			return nil, err
		}
		// No controller is installed. Publish the selection only if the exact
		// pin used by restart and manual model selection can also be saved.
		tab.SessionPath = path
		if err := a.saveTabsLocked(); err != nil {
			tab.SessionPath = original
			return nil, fmt.Errorf("could not save the selected history branch")
		}
		return messages, nil
	}
	a.mu.RUnlock()
	if err != nil {
		return nil, err
	}
	ctrl := state.ctrl
	sessionPath, _, err := validateSessionPath(controllerSessionDir(ctrl), path)
	if err != nil {
		return nil, err
	}
	loaded, err := agent.LoadSession(sessionPath)
	if err != nil {
		return nil, err
	}
	if err := ctrl.Snapshot(); err != nil {
		return nil, err
	}
	a.mu.RLock()
	if a.tabs[tab.ID] != tab || tab.runtimeReconfiguring {
		a.mu.RUnlock()
		return nil, fmt.Errorf("conversation changed while loading history")
	}
	err = state.validateLocked(tab)
	a.mu.RUnlock()
	if err != nil {
		return nil, err
	}
	ctrl.Resume(loaded, sessionPath)
	a.rememberTabSessionPath(tab, sessionPath)
	return a.HistoryForTab(tab.ID), nil
}

// PreviewSession reads a saved session for display only. It does not snapshot or
// swap the active controller, so the history drawer can call it while a turn runs.
func (a *App) PreviewSession(path string) ([]HistoryMessage, error) {
	if filepath.Base(filepath.Dir(filepath.Dir(path))) == sessionTrashDir {
		dir, err := a.trashedSessionDir(path)
		if err != nil {
			return nil, err
		}
		return previewSessionMessages(dir, path)
	}
	sessionDir, sessionPath, err := a.sessionDirForPath(path)
	if err != nil {
		return nil, err
	}
	return previewSessionMessages(sessionDir, sessionPath)
}

// PickWorkspace opens a folder chooser and, on a pick, opens a new project tab
// scoped to that folder. Returns the chosen path ("" if cancelled).
func (a *App) PickWorkspace() (string, error) {
	return a.PickWorkspaceKeepingDrafts(nil)
}

func (a *App) PickWorkspaceKeepingDrafts(keep []string) (string, error) {
	if a.ctx == nil {
		return "", nil
	}
	cur, _ := os.Getwd()
	a.mu.RLock()
	if tab := a.activeTabLocked(); tab != nil && tab.WorkspaceRoot != "" {
		cur = tab.WorkspaceRoot
	}
	a.mu.RUnlock()
	dir, err := runtime.OpenDirectoryDialog(a.ctx, runtime.OpenDialogOptions{
		Title:            "Choose working folder",
		DefaultDirectory: dialogDefaultDirectory(cur),
	})
	if err != nil || dir == "" {
		return "", err
	}
	return a.SwitchWorkspaceKeepingDrafts(dir, keep)
}

func dialogDefaultDirectory(preferred string) string {
	if dir := nearestExistingDirectory(preferred); dir != "" {
		return dir
	}
	if cwd, err := os.Getwd(); err == nil {
		if dir := nearestExistingDirectory(cwd); dir != "" {
			return dir
		}
	}
	if home, err := os.UserHomeDir(); err == nil {
		if dir := nearestExistingDirectory(home); dir != "" {
			return dir
		}
	}
	return ""
}

func nearestExistingDirectory(path string) string {
	path = strings.TrimSpace(path)
	if path == "" {
		return ""
	}
	if abs, err := filepath.Abs(path); err == nil {
		path = abs
	}
	for {
		info, err := os.Stat(path)
		if err == nil {
			if info.IsDir() {
				return path
			}
			path = filepath.Dir(path)
			continue
		}
		parent := filepath.Dir(path)
		if parent == path {
			return ""
		}
		path = parent
	}
}

func (a *App) ListWorkspaces() []WorkspaceMeta {
	migrateLegacyWorkspacesIntoProjects()
	activeRoot := ""
	cur, _ := os.Getwd()
	a.mu.RLock()
	if tab := a.activeTabLocked(); tab != nil && tab.WorkspaceRoot != "" {
		activeRoot = normalizeProjectRoot(tab.WorkspaceRoot)
	}
	a.mu.RUnlock()
	if activeRoot == "" {
		activeRoot = normalizeProjectRoot(cur)
	}
	projects := loadProjectsFile().Projects
	out := make([]WorkspaceMeta, 0, len(projects))
	for _, project := range projects {
		out = append(out, WorkspaceMeta{
			Path:    project.Root,
			Name:    projectDisplayName(project),
			Current: activeRoot != "" && project.Root == activeRoot,
		})
	}
	return out
}

func (a *App) RemoveWorkspace(dir string) error {
	if dir == "" {
		return fmt.Errorf("workspace path is required")
	}
	dir = normalizeProjectRoot(dir)
	if qaEnabled() {
		if err := checkQAStateTarget(workspaceStatePath()); err != nil {
			return err
		}
	}
	forgetWorkspace(dir)
	if err := removeProject(dir); err != nil {
		return err
	}
	// If the removed workspace was the active one, clear the pointer
	// so we don't leave a stale reference to a deleted project.
	if loadWorkspace() == dir {
		if remaining := loadProjectsFile(); len(remaining.Projects) > 0 {
			// Fall back to the first remaining project
			if qaEnabled() {
				if err := validateQAWorkspace(remaining.Projects[0].Root); err != nil {
					return err
				}
			}
			saveWorkspace(remaining.Projects[0].Root)
		} else {
			// No projects left; clear the active pointer entirely
			clearWorkspace()
		}
	}
	a.emitProjectTreeChanged()
	return nil
}

func migrateLegacyWorkspacesIntoProjects() {
	legacy := loadWorkspaces()
	if len(legacy) == 0 {
		return
	}
	f := loadProjectsFile()
	seen := make(map[string]bool, len(f.Projects)+len(legacy))
	for _, p := range f.Projects {
		seen[p.Root] = true
	}
	changed := false
	for _, path := range legacy {
		if qaEnabled() && validateQAWorkspace(path) != nil {
			continue
		}
		root := normalizeProjectRoot(path)
		if root == "" || seen[root] {
			continue
		}
		f.Projects = append(f.Projects, desktopProject{Root: root})
		seen[root] = true
		changed = true
	}
	if changed {
		_ = saveProjectsFile(f)
	}
}

func workspaceName(path string) string {
	name := filepath.Base(path)
	if name == "." || name == string(filepath.Separator) || name == "" {
		return path
	}
	return name
}

func (a *App) SwitchWorkspace(dir string) (string, error) {
	return a.SwitchWorkspaceKeepingDrafts(dir, nil)
}

func (a *App) SwitchWorkspaceKeepingDrafts(dir string, keep []string) (string, error) {
	if qaEnabled() {
		if dir == "" {
			dir = filepath.Join(qaProfileRoot, "workspace")
		}
		if err := validateQAWorkspace(dir); err != nil {
			return "", err
		}
	}
	if dir == "" {
		home, err := os.UserHomeDir()
		if err != nil {
			return "", err
		}
		dir = home
	}
	if abs, err := filepath.Abs(dir); err == nil {
		dir = abs
	}
	info, err := os.Stat(dir)
	if err != nil {
		return "", err
	}
	if !info.IsDir() {
		return "", fmt.Errorf("%s is not a directory", dir)
	}
	if !qaEnabled() {
		saveWorkspace(dir)
	}

	// Register the folder immediately, but leave the first tab as a draft.
	meta, err := a.EnsureBlankTabKeepingDrafts("project", dir, keep)
	if err != nil {
		return "", err
	}
	return meta.WorkspaceRoot, nil
}

// HistoryMessage is one prior turn, for the frontend to repopulate its transcript
// after a reload.
type HistoryMessage struct {
	Role              string             `json:"role"`
	Content           string             `json:"content"`
	Reasoning         string             `json:"reasoning,omitempty"`
	Level             string             `json:"level,omitempty"`
	ToolCalls         []HistoryToolCall  `json:"toolCalls,omitempty"`
	ToolCallID        string             `json:"toolCallId,omitempty"`
	ToolName          string             `json:"toolName,omitempty"`
	ToolStatus        string             `json:"toolStatus,omitempty"`
	ToolError         string             `json:"toolError,omitempty"`
	Pending           bool               `json:"pending,omitempty"`
	Trigger           string             `json:"trigger,omitempty"`
	Messages          int                `json:"messages,omitempty"`
	Summary           string             `json:"summary,omitempty"`
	Archive           string             `json:"archive,omitempty"`
	TurnID            string             `json:"turnId,omitempty"`
	ItemID            string             `json:"itemId,omitempty"`
	MessageID         string             `json:"messageId,omitempty"`
	Final             bool               `json:"final,omitempty"`
	Outcome           event.TurnOutcome  `json:"outcome,omitempty"`
	ElapsedMs         int64              `json:"elapsedMs,omitempty"`
	Tokens            int                `json:"tokens,omitempty"`
	Cost              float64            `json:"cost,omitempty"`
	Currency          string             `json:"currency,omitempty"`
	CostAvailable     bool               `json:"costAvailable"`
	FinalMessageID    string             `json:"finalMessageId,omitempty"`
	SwitchID          string             `json:"switchId,omitempty"`
	SwitchFromMode    string             `json:"switchFromMode,omitempty"`
	SwitchToMode      string             `json:"switchToMode,omitempty"`
	SwitchAppliedMode string             `json:"switchAppliedMode,omitempty"`
	SwitchPhase       RuntimeSwitchPhase `json:"switchPhase,omitempty"`
	SwitchProgress    int                `json:"switchProgress,omitempty"`
	SwitchStartedAt   int64              `json:"switchStartedAt,omitempty"`
	SwitchCompletedAt int64              `json:"switchCompletedAt,omitempty"`
	SwitchError       string             `json:"switchError,omitempty"`
}

type HistoryToolCall struct {
	ID        string `json:"id"`
	Name      string `json:"name"`
	Arguments string `json:"arguments"`
}

// History returns the session's message log.
func (a *App) History() []HistoryMessage {
	return a.HistoryForTab("")
}

func (a *App) HistoryForTab(tabID string) []HistoryMessage {
	a.mu.RLock()
	tab := a.tabByIDLocked(tabID)
	if tab == nil {
		a.mu.RUnlock()
		return []HistoryMessage{}
	}
	ctrl := tab.Ctrl
	entry := desktopTabEntry{Scope: tab.Scope, WorkspaceRoot: tab.WorkspaceRoot, TopicID: tab.TopicID, SessionPath: tab.SessionPath}
	failed := tab.StartupErr != "" && !tab.ReadOnly
	a.mu.RUnlock()
	if ctrl == nil {
		if failed && entry.Scope != scopeAutomation {
			return recoveredHistory(entry)
		}
		return []HistoryMessage{}
	}
	if entry.Scope == scopeAutomation && isAutomationMainTopic(entry.TopicID) {
		segments := automationTopicSegments(entry.TopicID)
		if len(segments) > 1 {
			out := make([]HistoryMessage, 0)
			currentPath := filepath.Clean(ctrl.SessionPath())
			for index, segment := range segments {
				if index > 0 {
					out = append(out, HistoryMessage{Role: "phase", Content: fmt.Sprintf("Orca 新对话段 · %s", segment.CreatedAt.Local().Format("01-02 15:04"))})
				}
				var entries []agent.DisplayEntry
				if strings.EqualFold(filepath.Clean(segment.Path), currentPath) {
					entries = ctrl.DisplayHistory()
				} else if session, err := agent.LoadSession(segment.Path); err == nil {
					entries = session.DisplaySnapshot()
				}
				if len(entries) == 0 {
					continue
				}
				telemetry := loadTelemetry(segment.Path + ".telemetry.json")
				out = append(out, displayHistoryMessages(entries, sessionDisplayResolver(filepath.Dir(segment.Path), segment.Path), telemetry.Turns, telemetry.RuntimeSwitches)...)
			}
			return out
		}
	}
	telemetry := loadTelemetry(ctrl.SessionPath() + ".telemetry.json")
	return displayHistoryMessages(ctrl.DisplayHistory(), sessionDisplayResolver(controllerSessionDir(ctrl), ctrl.SessionPath()), telemetry.Turns, telemetry.RuntimeSwitches)
}

func displayHistoryMessages(entries []agent.DisplayEntry, resolve func(string) string, turns []turnTelemetryRecord, switches []RuntimeSwitchRecord) []HistoryMessage {
	msgs := make([]provider.Message, len(entries))
	positions := make(map[string]int, len(entries))
	for i, e := range entries {
		positions[e.ID] = i + 1
		msgs[i] = e.Message
		if e.Kind == "compaction" {
			msgs[i] = provider.Message{Role: provider.Role("compaction"), Content: e.Summary}
		}
	}
	anchored := append([]RuntimeSwitchRecord(nil), switches...)
	for i := range anchored {
		if id := anchored[i].DisplayAfterID; id != "" {
			position, exists := positions[id]
			if !exists {
				// A removed branch anchor must not point at unrelated history.
				anchored[i].MessageIndex = len(entries) + 1
				continue
			}
			anchored[i].MessageIndex = position
		}
	}
	return historyMessagesWithTurnsAndSwitches(msgs, resolve, turns, anchored, entries)
}

func historyMessages(msgs []provider.Message, resolveUserContent func(string) string) []HistoryMessage {
	return historyMessagesWithTurns(msgs, resolveUserContent, nil)
}

func historyMessagesWithTurns(msgs []provider.Message, resolveUserContent func(string) string, turns []turnTelemetryRecord) []HistoryMessage {
	return historyMessagesWithTurnsAndSwitches(msgs, resolveUserContent, turns, nil)
}

func historyMessagesWithTurnsAndSwitches(msgs []provider.Message, resolveUserContent func(string) string, turns []turnTelemetryRecord, runtimeSwitches []RuntimeSwitchRecord, display ...[]agent.DisplayEntry) []HistoryMessage {
	out := make([]HistoryMessage, 0, len(msgs))
	switches := append([]RuntimeSwitchRecord(nil), runtimeSwitches...)
	sort.SliceStable(switches, func(i, j int) bool {
		if switches[i].MessageIndex == switches[j].MessageIndex {
			return switches[i].StartedAt < switches[j].StartedAt
		}
		return switches[i].MessageIndex < switches[j].MessageIndex
	})
	switchIndex := 0
	appendSwitchesAt := func(messageIndex int) {
		for switchIndex < len(switches) && switches[switchIndex].MessageIndex <= messageIndex {
			record := switches[switchIndex]
			out = append(out, HistoryMessage{
				Role: "mode_switch", SwitchID: record.ID,
				SwitchFromMode: record.FromMode, SwitchToMode: record.ToMode,
				SwitchAppliedMode: record.AppliedMode, SwitchPhase: record.Phase,
				SwitchProgress: record.Progress, SwitchStartedAt: record.StartedAt,
				SwitchCompletedAt: record.CompletedAt, SwitchError: record.Error,
			})
			switchIndex++
		}
	}
	turnIndex := -1
	assistantOrdinal := 0
	appendTurnStats := func() {
		if turnIndex < 0 || turnIndex >= len(turns) {
			return
		}
		turn := turns[turnIndex]
		if turn.Outcome == "" {
			return
		}
		out = append(out, HistoryMessage{Role: "turn_stats", TurnID: turn.TurnID, Outcome: turn.Outcome, ElapsedMs: turn.ElapsedMs, Tokens: turn.Tokens, Cost: turn.Cost, Currency: turn.Currency, CostAvailable: turn.CostAvailable, FinalMessageID: turn.FinalMessageID})
	}
	for messageIndex, m := range msgs {
		content := m.Content
		steerText, steer := agent.SteerDisplayText(content)
		if m.Role == provider.RoleUser && !steer {
			content = resolveUserContent(m.Content)
			if control.IsSyntheticUserMessage(content) {
				continue
			}
			appendTurnStats()
			appendSwitchesAt(messageIndex)
			turnIndex++
			assistantOrdinal = 0
		} else {
			appendSwitchesAt(messageIndex)
		}
		reasoning := ""
		if m.Role == provider.RoleAssistant {
			reasoning = m.ReasoningContent
		}
		hm := HistoryMessage{Role: string(m.Role), Content: content, Reasoning: reasoning}
		if steer && m.Role == provider.RoleUser {
			hm.Role, hm.Content = "steer", steerText
		}
		if len(display) > 0 && messageIndex < len(display[0]) {
			e := display[0][messageIndex]
			hm.MessageID = e.ID
			hm.ToolStatus, hm.ToolError = e.ToolStatus, e.ToolError
			if e.DisplayText != "" {
				hm.Content = e.DisplayText
			}
			if e.Kind == "compaction" {
				hm.Trigger, hm.Messages, hm.Summary, hm.Archive = e.Trigger, e.Messages, e.Summary, e.Archive
				if e.Legacy {
					hm.Level = "legacy"
				}
			}
		}
		if turnIndex >= 0 && turnIndex < len(turns) {
			turn := turns[turnIndex]
			hm.TurnID = turn.TurnID
			if m.Role == provider.RoleAssistant && (strings.TrimSpace(content) != "" || strings.TrimSpace(reasoning) != "") {
				for _, item := range turn.Items {
					if item.Type == event.ItemAgentMessage && item.MessageOrdinal == assistantOrdinal {
						hm.ItemID = item.ItemID
						hm.MessageID = item.MessageID
						hm.Final = item.MessageID != "" && item.MessageID == turn.FinalMessageID
						break
					}
				}
				assistantOrdinal++
			}
		}
		if m.Role == provider.RoleAssistant && len(m.ToolCalls) > 0 {
			hm.ToolCalls = make([]HistoryToolCall, len(m.ToolCalls))
			for i, tc := range m.ToolCalls {
				hm.ToolCalls[i] = HistoryToolCall{ID: tc.ID, Name: tc.Name, Arguments: tc.Arguments}
			}
		}
		if m.Role == provider.RoleTool {
			hm.ToolCallID = m.ToolCallID
			hm.ToolName = m.Name
		}
		out = append(out, hm)
	}
	appendTurnStats()
	appendSwitchesAt(len(msgs))
	return out
}

func previewSessionMessages(sessionDir, path string) ([]HistoryMessage, error) {
	sessionPath, _, err := validateSessionPath(sessionDir, path)
	if err != nil {
		return nil, err
	}
	if out, ok, err := previewEventSessionMessages(sessionPath); ok || err != nil {
		return out, err
	}
	loaded, err := agent.LoadSession(sessionPath)
	if err != nil {
		return nil, err
	}
	return displayHistoryMessages(loaded.DisplaySnapshot(), sessionDisplayResolver(sessionDir, sessionPath), nil, nil), nil
}

type previewEventRecord struct {
	Kind             string             `json:"kind"`
	Type             string             `json:"type"`
	Role             string             `json:"role"`
	Text             string             `json:"text"`
	Content          string             `json:"content"`
	Reasoning        string             `json:"reasoning"`
	ReasoningContent string             `json:"reasoningContent"`
	Level            string             `json:"level"`
	ToolCalls        []previewToolCall  `json:"toolCalls"`
	CallID           string             `json:"callId"`
	ToolCallID       string             `json:"toolCallId"`
	ToolName         string             `json:"toolName"`
	Name             string             `json:"name"`
	Output           string             `json:"output"`
	Compaction       *previewCompaction `json:"compaction"`
	Trigger          string             `json:"trigger"`
	Messages         int                `json:"messages"`
	Summary          string             `json:"summary"`
	Archive          string             `json:"archive"`
}

type previewToolCall struct {
	ID        string `json:"id"`
	Name      string `json:"name"`
	Arguments string `json:"arguments"`
	Function  struct {
		Name      string `json:"name"`
		Arguments string `json:"arguments"`
	} `json:"function"`
}

type previewCompaction struct {
	Trigger  string `json:"trigger"`
	Messages int    `json:"messages"`
	Summary  string `json:"summary"`
	Archive  string `json:"archive"`
}

func previewEventSessionMessages(path string) ([]HistoryMessage, bool, error) {
	f, err := os.Open(path)
	if err != nil {
		return nil, false, err
	}
	defer f.Close()

	dec := json.NewDecoder(f)
	out := []HistoryMessage{}
	toolName := map[string]string{}
	sawEvent := false
	for {
		var rec previewEventRecord
		if err := dec.Decode(&rec); err != nil {
			if errors.Is(err, io.EOF) {
				break
			}
			if sawEvent {
				return out, true, nil
			}
			return nil, false, nil
		}
		eventName := strings.TrimSpace(rec.Kind)
		if eventName == "" {
			eventName = strings.TrimSpace(rec.Type)
		}
		if eventName == "" {
			continue
		}
		sawEvent = true
		switch eventName {
		case "user.message":
			if rec.Text != "" {
				out = append(out, HistoryMessage{Role: "user", Content: rec.Text})
			}
		case "model.final":
			hm := HistoryMessage{Role: "assistant", Content: rec.Content, Reasoning: firstNonEmpty(rec.Reasoning, rec.ReasoningContent)}
			for _, tc := range rec.ToolCalls {
				id := tc.ID
				name := firstNonEmpty(tc.Name, tc.Function.Name)
				args := firstNonEmpty(tc.Arguments, tc.Function.Arguments)
				hm.ToolCalls = append(hm.ToolCalls, HistoryToolCall{ID: id, Name: name, Arguments: args})
				if id != "" {
					toolName[id] = name
				}
			}
			out = append(out, hm)
		case "tool.result":
			callID := firstNonEmpty(rec.CallID, rec.ToolCallID)
			out = append(out, HistoryMessage{
				Role:       "tool",
				ToolCallID: callID,
				ToolName:   firstNonEmpty(rec.ToolName, rec.Name, toolName[callID]),
				Content:    firstNonEmpty(rec.Output, rec.Content),
			})
		case "phase":
			out = append(out, HistoryMessage{Role: "phase", Content: firstNonEmpty(rec.Text, rec.Content)})
		case "notice":
			level := rec.Level
			if level != "warn" {
				level = "info"
			}
			out = append(out, HistoryMessage{Role: "notice", Level: level, Content: firstNonEmpty(rec.Text, rec.Content)})
		case "compaction_started":
			c := rec.compactionPayload()
			out = append(out, HistoryMessage{Role: "compaction", Pending: true, Trigger: c.Trigger})
		case "compaction_done":
			c := rec.compactionPayload()
			out = append(out, HistoryMessage{
				Role:     "compaction",
				Trigger:  c.Trigger,
				Messages: c.Messages,
				Summary:  c.Summary,
				Archive:  c.Archive,
			})
		}
	}
	return out, sawEvent, nil
}

func (r previewEventRecord) compactionPayload() previewCompaction {
	if r.Compaction != nil {
		return *r.Compaction
	}
	return previewCompaction{Trigger: r.Trigger, Messages: r.Messages, Summary: r.Summary, Archive: r.Archive}
}

func firstNonEmpty(values ...string) string {
	for _, value := range values {
		if value != "" {
			return value
		}
	}
	return ""
}

// ContextInfo is the prompt-vs-window gauge payload plus session totals. Used
// and Window both zero means no context-window data yet.
type ContextInfo struct {
	Composition          *agent.ContextComposition `json:"composition,omitempty"`
	SessionStats         agent.SessionStats        `json:"sessionStats"`
	ContextUsedAvailable bool                      `json:"contextUsedAvailable"`
	ContextUsedSource    string                    `json:"contextUsedSource"`
	Used                 int                       `json:"used"`
	Window               int                       `json:"window"`
	WindowConfirmed      bool                      `json:"windowConfirmed"`
	WindowSource         string                    `json:"windowSource,omitempty"`
	ModelRef             string                    `json:"modelRef,omitempty"`
	SessionTokens        int                       `json:"sessionTokens"`
	CompactRatio         float64                   `json:"compactRatio,omitempty"`

	PromptTokens             int  `json:"promptTokens,omitempty"`
	CompletionTokens         int  `json:"completionTokens,omitempty"`
	TotalTokens              int  `json:"totalTokens,omitempty"`
	ReasoningTokens          int  `json:"reasoningTokens,omitempty"`
	ReasoningTokensAvailable bool `json:"reasoningTokensAvailable,omitempty"`
	CacheHitTokens           int  `json:"cacheHitTokens,omitempty"`
	CacheMissTokens          int  `json:"cacheMissTokens,omitempty"`

	SessionPromptTokens             int     `json:"sessionPromptTokens,omitempty"`
	SessionCompletionTokens         int     `json:"sessionCompletionTokens,omitempty"`
	SessionReasoningTokens          int     `json:"sessionReasoningTokens,omitempty"`
	SessionReasoningTokensAvailable bool    `json:"sessionReasoningTokensAvailable,omitempty"`
	SessionReasoningTokensPartial   bool    `json:"sessionReasoningTokensPartial,omitempty"`
	SessionCacheHitTokens           int     `json:"sessionCacheHitTokens,omitempty"`
	SessionCacheMissTokens          int     `json:"sessionCacheMissTokens,omitempty"`
	RequestCount                    int     `json:"requestCount,omitempty"`
	ElapsedMs                       int64   `json:"elapsedMs,omitempty"`
	SessionCost                     float64 `json:"sessionCost,omitempty"`
	CostAvailable                   bool    `json:"costAvailable"`
	SessionCurrency                 string  `json:"sessionCurrency,omitempty"`
	SessionCostUsd                  float64 `json:"sessionCostUsd,omitempty"`
}

// ContextUsage returns the latest context-window gauge numbers.
func (a *App) ContextUsage() ContextInfo {
	return a.ContextUsageForTab("")
}

func (a *App) ContextUsageForTab(tabID string) ContextInfo {
	a.mu.RLock()
	tab := a.tabByIDLocked(tabID)
	var ctrl *control.Controller
	if tab != nil {
		ctrl = tab.Ctrl
	}
	a.mu.RUnlock()

	var info ContextInfo
	info.Composition = ctrl.ContextComposition("")
	var telemetry tabTelemetrySnapshot
	if tab != nil {
		telemetry = compatibleSessionTelemetry(ctrl, tab.telemetrySnapshot())
		stats, usage := sessionStatistics(ctrl, telemetry)
		info.SessionStats = stats
		info.SessionTokens = usage.TotalTokens
		info.SessionPromptTokens = usage.PromptTokens
		info.SessionCompletionTokens = usage.CompletionTokens
		info.SessionReasoningTokens = usage.ReasoningTokens
		info.SessionReasoningTokensAvailable = usage.ReasoningTokensAvailable
		info.SessionReasoningTokensPartial = usage.ReasoningTokensPartial
		info.SessionCacheHitTokens = usage.CacheHitTokens
		info.SessionCacheMissTokens = usage.CacheMissTokens
		info.RequestCount = usage.RequestCount
		info.ElapsedMs = usage.ElapsedMs
		info.SessionCost = usage.SessionCost
		info.CostAvailable = usage.CostAvailable
		info.SessionCurrency = usage.SessionCurrency
		info.SessionCostUsd = usage.SessionCostUsd
		if last, ok := lastUsageTelemetryEvent(telemetry.UsageEvents); ok {
			info.PromptTokens = last.PromptTokens
			info.CompletionTokens = last.CompletionTokens
			info.TotalTokens = last.TotalTokens
			info.ReasoningTokens = last.ReasoningTokens
			info.CacheHitTokens = last.CacheHitTokens
			info.CacheMissTokens = last.CacheMissTokens
		}
	}
	if ctrl == nil {
		info.Used, info.ContextUsedAvailable, info.ContextUsedSource = contextUsageView(ctrl, telemetry, info.Used)
		return info
	}
	contextMetadata := ctrl.ContextMetadata()
	info.WindowConfirmed = contextMetadata.Confirmed
	info.WindowSource = contextMetadata.Source
	info.ModelRef = contextMetadata.ModelRef
	pricingAvailable, _ := ctrl.PricingInfo()
	info.CostAvailable = info.CostAvailable && pricingAvailable
	if messagesHaveConversationContent(ctrl.History()) {
		used, window := ctrl.ContextSnapshot()
		info.Used = used
		info.Window = window
	} else {
		_, window := ctrl.ContextSnapshot()
		info.Used = 0
		info.Window = window
	}
	info.CompactRatio = ctrl.CompactRatio()
	info.Used, info.ContextUsedAvailable, info.ContextUsedSource = contextUsageView(ctrl, telemetry, info.Used)
	if u := ctrl.LastUsage(); u != nil {
		info.PromptTokens = u.PromptTokens
		info.CompletionTokens = u.CompletionTokens
		info.TotalTokens = u.TotalTokens
		info.ReasoningTokens = u.ReasoningTokens
		info.ReasoningTokensAvailable = u.ReasoningTokensAvailable || u.ReasoningTokens > 0
		info.CacheHitTokens = u.CacheHitTokens
		info.CacheMissTokens = u.CacheMissTokens
	}
	return info
}

// BalanceInfo is the wallet-balance readout for the status bar. Available is true
// only when a balance was fetched; Display is the formatted amount (e.g. "¥110.00")
// and is "" when the active provider declares no balance_url — the frontend then
// omits the readout. Err carries a fetch failure for an optional tooltip.
type BalanceInfo struct {
	Available bool   `json:"available"`
	Display   string `json:"display"`
	Err       string `json:"err,omitempty"`
	Loading   bool   `json:"loading,omitempty"`
}

// Balance queries the active provider's wallet balance (a network call). It
// returns an empty (unavailable) readout when no provider balance_url is set, the
// controller is down, or the fetch fails — so the status bar simply shows nothing
// rather than an error.
func (a *App) Balance() BalanceInfo {
	return a.BalanceForTab("")
}

const (
	balanceCacheTTL      = 60 * time.Second
	balanceErrorCacheTTL = 15 * time.Second
	sessionInfoCacheTTL  = 3 * time.Second
)

func (a *App) cachedSessionInfos(dir string) ([]agent.SessionInfo, error) {
	dir = strings.TrimSpace(dir)
	if dir == "" {
		return nil, nil
	}
	now := time.Now()
	a.sessionInfoMu.Lock()
	if a.sessionInfoCache == nil {
		a.sessionInfoCache = map[string]sessionInfoCacheEntry{}
	}
	if cached, ok := a.sessionInfoCache[dir]; ok && now.Before(cached.expiresAt) {
		out := append([]agent.SessionInfo(nil), cached.infos...)
		a.sessionInfoMu.Unlock()
		return out, nil
	}
	a.sessionInfoMu.Unlock()

	infos, err := agent.ListSessions(dir)
	if err != nil {
		return nil, err
	}
	copied := append([]agent.SessionInfo(nil), infos...)
	a.sessionInfoMu.Lock()
	a.sessionInfoCache[dir] = sessionInfoCacheEntry{infos: copied, expiresAt: time.Now().Add(sessionInfoCacheTTL)}
	a.sessionInfoMu.Unlock()
	return append([]agent.SessionInfo(nil), copied...), nil
}

func (a *App) invalidateSessionInfoCache() {
	a.sessionInfoMu.Lock()
	a.sessionInfoCache = map[string]sessionInfoCacheEntry{}
	a.sessionInfoMu.Unlock()
}

func (a *App) BalanceForTab(tabID string) BalanceInfo {
	if qaEnabled() {
		return BalanceInfo{}
	}
	key, ctrl := a.balanceTarget(tabID)
	if ctrl == nil {
		return BalanceInfo{}
	}
	if key == "" {
		key = tabID
	}
	if key == "" {
		key = "active"
	}
	for {
		now := time.Now()
		a.balanceMu.Lock()
		if a.balanceCache == nil {
			a.balanceCache = map[string]balanceCacheEntry{}
		}
		if a.balanceInflight == nil {
			a.balanceInflight = map[string]chan struct{}{}
		}
		if cached, ok := a.balanceCache[key]; ok && now.Before(cached.expiresAt) {
			a.balanceMu.Unlock()
			return cached.info
		}
		if wait := a.balanceInflight[key]; wait != nil {
			a.balanceMu.Unlock()
			select {
			case <-wait:
				continue
			case <-a.bootContext().Done():
				return BalanceInfo{}
			}
		}
		wait := make(chan struct{})
		a.balanceInflight[key] = wait
		a.balanceMu.Unlock()

		info := fetchBalanceInfo(a.bootContext(), ctrl)
		ttl := balanceCacheTTL
		if info.Err != "" {
			ttl = balanceErrorCacheTTL
		}
		a.balanceMu.Lock()
		a.balanceCache[key] = balanceCacheEntry{info: info, expiresAt: time.Now().Add(ttl)}
		delete(a.balanceInflight, key)
		close(wait)
		a.balanceMu.Unlock()
		return info
	}
}

func fetchBalanceInfo(ctx context.Context, ctrl *control.Controller) BalanceInfo {
	b, err := ctrl.Balance(ctx)
	if err != nil {
		return BalanceInfo{Err: err.Error()}
	}
	if b == nil {
		return BalanceInfo{} // provider declares no balance endpoint
	}
	return BalanceInfo{Available: true, Display: b.Display()}
}

func (a *App) balanceTarget(tabID string) (string, *control.Controller) {
	a.mu.RLock()
	defer a.mu.RUnlock()
	var tab *WorkspaceTab
	if strings.TrimSpace(tabID) != "" {
		tab = a.tabs[tabID]
	} else {
		tab = a.activeTabLocked()
	}
	if tab == nil || tab.Ctrl == nil {
		return "", nil
	}
	key := strings.TrimSpace(tab.model)
	if key == "" {
		key = strings.TrimSpace(tab.Label)
	}
	if key == "" {
		key = tab.ID
	}
	return key, tab.Ctrl
}

// JobView is one running background job (bash/task started with
// run_in_background) for the status-bar indicator.
type JobView struct {
	ID        string `json:"id"`
	Kind      string `json:"kind"`
	Label     string `json:"label"`
	Status    string `json:"status"`
	StartedAt int64  `json:"startedAt"`
}

// Jobs returns the still-running background jobs for the status bar. It refreshes
// on demand (mount, turn end, and on each notice the frontend receives).
func (a *App) Jobs() []JobView {
	out := []JobView{}
	ctrl := a.ctrlByTabID("")
	return a.jobsForCtrl(ctrl, out)
}

func (a *App) JobsForTab(tabID string) []JobView {
	out := []JobView{}
	ctrl := a.ctrlByTabID(tabID)
	return a.jobsForCtrl(ctrl, out)
}

func (a *App) jobsForCtrl(ctrl *control.Controller, out []JobView) []JobView {
	if ctrl == nil {
		return out
	}
	for _, v := range ctrl.Jobs() {
		out = append(out, JobView{ID: v.ID, Kind: v.Kind, Label: v.Label, Status: v.Status, StartedAt: v.StartedAt})
	}
	return out
}

// Meta describes the session for the frontend's header and status line.
type Meta struct {
	Label                        string `json:"label"`
	Ready                        bool   `json:"ready"`
	StartupErr                   string `json:"startupErr,omitempty"`
	ModelUnavailable             bool   `json:"modelUnavailable,omitempty"`
	NeedsModel                   bool   `json:"needsModel,omitempty"`
	EventChannel                 string `json:"eventChannel"`
	Cwd                          string `json:"cwd"`
	AutoApproveTools             bool   `json:"autoApproveTools"`
	Bypass                       bool   `json:"bypass"` // legacy JSON key for YOLO/full-access tool auto-approval
	ToolApprovalMode             string `json:"toolApprovalMode"`
	AskWorkflow                  bool   `json:"askWorkflowEnabled"`
	StepThinking                 bool   `json:"stepThinkingEnabled"`
	PromptMode                   string `json:"promptMode"`
	EnhancedMode                 bool   `json:"enhancedModeEnabled"`
	Paused                       bool   `json:"paused"`
	Goal                         string `json:"goal,omitempty"`
	GoalStatus                   string `json:"goalStatus,omitempty"`
	ReadOnly                     bool   `json:"readOnly,omitempty"`
	AutomationFullAccessApproved bool   `json:"automationFullAccessApproved"`
}

// Meta reports the model label, readiness, any startup error, the working
// directory (for the status line), and the runtime event channel the frontend
// subscribes to.
func (a *App) Meta() Meta {
	return a.MetaForTab("")
}

func (a *App) MetaForTab(tabID string) Meta {
	tab := a.tabByID(tabID)
	if tab == nil {
		return Meta{EventChannel: eventChannel, StartupErr: a.desktopModelError(nil)}
	}
	migrationErr := a.desktopModelError(tab)
	automationApproved := false
	if cfg, err := config.Load(); err == nil {
		automationApproved = cfg.Desktop.AutomationFullAccess
	}
	a.mu.RLock()
	defer a.mu.RUnlock()
	cwd := tab.WorkspaceRoot
	if cwd == "" {
		cwd, _ = os.Getwd()
	}
	autoApproveTools := tab.Ctrl != nil && tab.Ctrl.AutoApproveTools()
	toolApprovalMode := currentTabToolApprovalMode(tab)
	goal := currentTabGoal(tab)
	goalStatus := currentTabGoalStatus(tab)
	startupErr := tab.StartupErr
	if migrationErr != "" {
		startupErr = migrationErr
	}
	return Meta{
		Label:                        tab.Label,
		Ready:                        tab.Ready,
		StartupErr:                   startupErr,
		ModelUnavailable:             tab.modelUnavailable && tab.StartupErr != "" && migrationErr == "",
		NeedsModel:                   !qaEnabled() && tab.Ready && (tab.Ctrl != nil && tab.Ctrl.ModelUnavailable() || tab.Ctrl == nil && tab.draft) && startupErr == "" && !tab.ReadOnly,
		EventChannel:                 eventChannel,
		Cwd:                          cwd,
		AutoApproveTools:             autoApproveTools,
		Bypass:                       autoApproveTools,
		ToolApprovalMode:             toolApprovalMode,
		AskWorkflow:                  tab.askWorkflow,
		StepThinking:                 tab.stepThinking,
		PromptMode:                   currentTabPromptMode(tab),
		EnhancedMode:                 tabPromptModeIsEnhanced(tab),
		Paused:                       tab.Ctrl != nil && tab.Ctrl.Paused(),
		Goal:                         goal,
		GoalStatus:                   goalStatus,
		ReadOnly:                     tab.ReadOnly,
		AutomationFullAccessApproved: automationApproved,
	}
}

func (a *App) PauseTab(tabID string) {
	a.setTabBrowserAwarePause(tabID, true)
}

func (a *App) ResumeTab(tabID string) {
	releaseWork, admissionErr := a.beginAppWork()
	if admissionErr != nil {
		a.notice(admissionErr.Error())
		return
	}
	defer releaseWork()
	a.setTabBrowserAwarePause(tabID, false)
}

func (a *App) SetGoal(goal string) {
	a.SetGoalForTab("", goal)
}

func (a *App) SetGoalForTab(tabID, goal string) {
	releaseWork, admissionErr := a.beginAppWork()
	if admissionErr != nil {
		a.notice(admissionErr.Error())
		return
	}
	defer releaseWork()
	goal = strings.TrimSpace(goal)
	a.mu.Lock()
	tab := a.tabByIDLocked(tabID)
	if tab == nil {
		a.mu.Unlock()
		return
	}
	tab.goal = goal
	if goal != "" {
		tab.mode = tabModeFromAxes(false, currentTabToolApprovalMode(tab) == control.ToolApprovalYolo)
	}
	ctrl := tab.Ctrl
	plan := tabModeHasPlan(tab.mode)
	tabIDForSave := tab.ID
	a.mu.Unlock()
	if ctrl != nil {
		ctrl.SetPlanMode(plan)
		ctrl.SetGoal(goal)
	}
	a.mu.Lock()
	if a.tabs[tabIDForSave] == tab {
		a.saveTabsLocked()
	}
	a.mu.Unlock()
}

func (a *App) ClearGoal() {
	a.SetGoal("")
}

func (a *App) ClearGoalForTab(tabID string) {
	a.SetGoalForTab(tabID, "")
}

// SetAutoApproveTools toggles YOLO/full-access tool auto-approval:
// approval-gated tool calls run without asking, while ask questions and plan
// approvals still wait for the user. Runtime-only — not written to config.
func (a *App) SetAutoApproveTools(on bool) {
	if on {
		a.SetToolApprovalModeForTab("", control.ToolApprovalYolo)
		return
	}
	a.SetToolApprovalModeForTab("", control.ToolApprovalAsk)
}

func (a *App) setAutoApproveToolsForTab(tabID string, on bool) {
	if on {
		a.SetToolApprovalModeForTab(tabID, control.ToolApprovalYolo)
		return
	}
	a.SetToolApprovalModeForTab(tabID, control.ToolApprovalAsk)
}

// SetBypass is the legacy Wails binding for SetAutoApproveTools.
func (a *App) SetBypass(on bool) {
	a.SetAutoApproveTools(on)
}

func (a *App) SetToolApprovalMode(mode string) {
	a.SetToolApprovalModeForTab("", mode)
}

func (a *App) SetToolApprovalModeForTab(tabID, mode string) {
	mode = normalizeToolApprovalMode(mode)
	a.mu.Lock()
	tab := a.tabByIDLocked(tabID)
	if tab == nil {
		a.mu.Unlock()
		return
	}
	tab.toolApprovalMode = mode
	tab.mode = tabModeFromAxes(tabModeHasPlan(currentTabMode(tab)), mode == control.ToolApprovalYolo)
	ctrl := tab.Ctrl
	a.mu.Unlock()
	applyTabToolApprovalModeToController(ctrl, mode)
	a.persistConversationPrefs(tab.ID, tab)
}

func (a *App) SetAskWorkflowForTab(tabID string, enabled bool) error {
	a.mu.Lock()
	tab := a.tabByIDLocked(tabID)
	if tab == nil {
		a.mu.Unlock()
		return nil
	}
	tab.askWorkflow = enabled
	ctrl := tab.Ctrl
	a.mu.Unlock()
	if ctrl != nil {
		ctrl.SetAskWorkflow(enabled)
	}
	a.mu.Lock()
	if a.tabs[tab.ID] == tab {
		a.saveTabsLocked()
	}
	a.mu.Unlock()
	return nil
}

func (a *App) SetStepThinkingForTab(tabID string, enabled bool) error {
	a.mu.Lock()
	tab := a.tabByIDLocked(tabID)
	if tab == nil {
		a.mu.Unlock()
		return nil
	}
	tab.stepThinking = enabled
	ctrl := tab.Ctrl
	a.mu.Unlock()
	if ctrl != nil {
		ctrl.SetStepThinking(enabled)
	}
	a.mu.Lock()
	if a.tabs[tab.ID] == tab {
		a.saveTabsLocked()
	}
	a.mu.Unlock()
	return nil
}

func (a *App) SetEnhancedModeForTab(tabID string, enabled bool) error {
	return a.SetConversationModeForTab(tabID, promptModeCoding)
}

func (a *App) SetPromptModeForTab(tabID string, mode string) error {
	return a.SetConversationModeForTab(tabID, mode)
}

type RuntimeSwitchResult struct {
	RequestedMode string `json:"requestedMode"`
	AppliedMode   string `json:"appliedMode"`
	Generation    uint64 `json:"generation"`
	Completed     bool   `json:"completed"`
}

func (a *App) RequestConversationModeForTab(tabID string, mode string) (RuntimeSwitchResult, error) {
	requested, err := validateProductPromptMode(mode)
	if err != nil {
		return RuntimeSwitchResult{}, err
	}
	if err := a.SetConversationModeForTab(tabID, requested); err != nil {
		return RuntimeSwitchResult{RequestedMode: requested}, err
	}
	tab := a.tabByID(tabID)
	if tab == nil {
		return RuntimeSwitchResult{RequestedMode: requested}, nil
	}
	a.mu.RLock()
	result := RuntimeSwitchResult{
		RequestedMode: requested,
		AppliedMode:   currentTabPromptMode(tab),
		Generation:    tab.runtimeGeneration,
		Completed:     !tab.runtimeReconfiguring,
	}
	a.mu.RUnlock()
	return result, nil
}

func (a *App) emitRuntimeSwitchProgress(progress RuntimeSwitchProgress) {
	if a.runtimeSwitchHook != nil {
		a.runtimeSwitchHook(progress)
		return
	}
	if a.ctx != nil {
		runtime.EventsEmit(a.ctx, runtimeSwitchEventChannel, progress)
	}
}

func (a *App) persistRuntimeSwitches(tab *WorkspaceTab) {
	a.mu.RLock()
	defer a.mu.RUnlock()
	if tab == nil || a.tabs[tab.ID] != tab || tab.closing {
		return
	}
	path := tab.currentSessionPath()
	if path == "" {
		return
	}
	tab.persistTelemetry(path)
}

func messagesHaveVisibleConversationContent(messages []provider.Message) bool {
	for _, message := range messages {
		switch message.Role {
		case provider.RoleUser:
			content := strings.TrimSpace(message.Content)
			if content != "" && !control.IsSyntheticUserMessage(content) {
				return true
			}
		case provider.RoleAssistant:
			if strings.TrimSpace(message.Content) != "" || strings.TrimSpace(message.ReasoningContent) != "" {
				return true
			}
		}
	}
	return false
}

func (a *App) SetConversationModeForTab(tabID string, mode string) (retErr error) {
	releaseWork, admissionErr := a.beginAppWork()
	if admissionErr != nil {
		return admissionErr
	}
	defer releaseWork()
	if tab := a.tabByID(tabID); tab != nil && tab.Scope == scopeAutomation {
		if strings.ToLower(strings.TrimSpace(mode)) == promptModeOrca {
			return nil
		}
		return fmt.Errorf("Orca does not expose a conversation mode selector")
	}
	var err error
	mode, err = validateProductPromptMode(mode)
	if err != nil {
		return err
	}
	tab := a.tabByID(tabID)
	if tab == nil {
		return nil
	}
	a.mu.RLock()
	alreadyCurrent := currentTabPromptMode(tab) == mode
	reconfiguring := tab.runtimeReconfiguring
	a.mu.RUnlock()
	if alreadyCurrent && !reconfiguring {
		return nil
	}
	state, generation, err := a.beginTabReplacement(tab)
	if err != nil {
		return err
	}
	tab.runtimeMu.Lock()
	defer tab.runtimeMu.Unlock()
	success := false
	defer func() { a.finishTabRuntimeReconfigure(tab, generation, success) }()
	if !a.tabRuntimeGenerationCurrent(tab, generation) {
		return nil
	}
	if currentTabPromptMode(tab) == mode {
		success = true
		return nil
	}
	if err := a.validateTabReplacement(tab, state); err != nil {
		return err
	}
	oldCtrl := state.ctrl
	fromMode := currentTabPromptMode(tab)
	startedAt := time.Now().UnixMilli()
	switchID := fmt.Sprintf("mode-switch-%s-%d-%d", tab.ID, generation, startedAt)
	history := []provider.Message(nil)
	displayAfterID := ""
	if oldCtrl != nil {
		history = oldCtrl.History()
		if entries := oldCtrl.DisplayHistory(); len(entries) > 0 {
			displayAfterID = entries[len(entries)-1].ID
		}
	}
	recorded := messagesHaveVisibleConversationContent(history)
	tab.telemMu.Lock()
	checkpointTurn := tab.currentTelemetryTurn
	tab.telemMu.Unlock()
	if recorded {
		tab.startRuntimeSwitch(RuntimeSwitchRecord{
			ID: switchID, Generation: generation, FromMode: fromMode, ToMode: mode,
			AppliedMode: fromMode, Phase: RuntimeSwitchPreparing, Progress: 10,
			MessageIndex: len(history), DisplayAfterID: displayAfterID, CheckpointTurn: checkpointTurn, StartedAt: startedAt,
		})
		a.persistRuntimeSwitches(tab)
	}
	terminal := false
	lastProgress := 10
	emitPhase := func(phase RuntimeSwitchPhase, progress int, appliedMode, errorText string) {
		if !runtimeSwitchTerminal(phase) {
			lastProgress = progress
		}
		now := time.Now().UnixMilli()
		completedAt := int64(0)
		if runtimeSwitchTerminal(phase) {
			completedAt = now
			terminal = true
		}
		if recorded {
			if updated, ok := tab.updateRuntimeSwitch(switchID, phase, progress, appliedMode, errorText, now); ok {
				completedAt = updated.CompletedAt
			}
			a.persistRuntimeSwitches(tab)
		}
		a.emitRuntimeSwitchProgress(RuntimeSwitchProgress{
			TabID: tab.ID, SwitchID: switchID, Generation: generation,
			FromMode: fromMode, ToMode: mode, AppliedMode: appliedMode,
			Phase: phase, Progress: progress, Recorded: recorded,
			StartedAt: startedAt, CompletedAt: completedAt, Error: errorText,
		})
	}
	emitPhase(RuntimeSwitchPreparing, 10, fromMode, "")
	defer func() {
		if terminal {
			return
		}
		appliedMode := currentTabPromptMode(tab)
		if retErr != nil {
			emitPhase(RuntimeSwitchFailed, lastProgress, appliedMode, retErr.Error())
			return
		}
		emitPhase(RuntimeSwitchInterrupted, lastProgress, appliedMode, "mode switch was superseded before completion")
	}()
	emitPhase(RuntimeSwitchBuilding, 35, fromMode, "")
	built, err := a.prepareTabController(tab, boot.Options{
		Model:          tab.model,
		EffortOverride: cloneStringPtr(tab.effort),
		RuntimeProfile: mode,
	})
	if err != nil {
		return err
	}
	emitPhase(RuntimeSwitchRestoring, 70, fromMode, "")
	newCtrl := built.ctrl
	if err := a.validateTabReplacement(tab, state); err != nil {
		newCtrl.Close()
		return err
	}

	var carried []provider.Message
	prevPath := ""
	if oldCtrl != nil {
		prevPath = oldCtrl.SessionPath()
		_ = oldCtrl.Snapshot()
		carried = oldCtrl.History()
	}
	path := agent.ContinueSessionPath(prevPath, newCtrl.SessionDir(), newCtrl.Label())
	resumeWithControllerSystem(newCtrl, carried, path, oldCtrl)
	emitPhase(RuntimeSwitchSwapping, 90, fromMode, "")

	a.mu.Lock()
	if current := a.tabs[tab.ID]; current != tab || tab.runtimeGeneration != generation {
		closed := current != tab
		a.mu.Unlock()
		newCtrl.Close()
		if closed {
			return fmt.Errorf("conversation closed while switching mode")
		}
		return nil
	}
	if err := state.validateLocked(tab); err != nil {
		a.mu.Unlock()
		newCtrl.Close()
		return err
	}
	built.installLocked(tab)
	tab.promptMode = mode
	tab.enhancedMode = false
	tab.Label = newCtrl.Label()
	tab.StartupErr = ""
	tab.Ready = true
	a.rememberConversationPrefsLocked(tab)
	tab.persistInstalledPathLocked(path)
	a.saveTabsLocked()
	a.mu.Unlock()
	if oldCtrl != nil {
		oldCtrl.Close()
	}
	success = true
	emitPhase(RuntimeSwitchCompleted, 100, mode, "")
	return nil
}

func conversationMemoryProfile(mode string) string {
	if usesAssistantMemory(mode) {
		return memory.ProfileAssistant
	}
	return memory.ProfileSharedAgent
}

func usesAssistantMemory(mode string) bool {
	return mode == promptModeAssistant || mode == promptModeOrca
}

// CommandInfo describes one available slash command for the composer's "/" menu.
type CommandInfo struct {
	Name        string `json:"name"` // without the leading slash
	Description string `json:"description"`
	Hint        string `json:"hint,omitempty"` // argument hint, if any
	Kind        string `json:"kind"`           // "builtin" | "custom" | "mcp"
}

// Commands lists the slash commands available this session — built-in actions,
// custom commands (.orca/commands), and MCP prompts — for the composer's "/"
// autocomplete menu.
func (a *App) Commands() []CommandInfo {
	out := []CommandInfo{
		{Name: "new", Description: i18n.M.CmdNew, Kind: "builtin"},
		{Name: "clear", Description: i18n.M.CmdClear, Kind: "builtin"},
		{Name: "compact", Description: i18n.M.CmdCompact, Kind: "builtin"},
		{Name: "model", Description: i18n.M.CmdModel, Kind: "builtin"},
		{Name: "provider", Description: i18n.M.CmdProvider, Kind: "builtin"},
		{Name: "effort", Description: i18n.M.CmdEffort, Kind: "builtin"},
		{Name: "memory", Description: i18n.M.CmdMemory, Kind: "builtin"},
		{Name: "goal", Description: i18n.M.CmdGoal, Kind: "builtin"},
		{Name: "remember", Description: i18n.M.CmdRemember, Kind: "builtin"},
		{Name: "mcp", Description: i18n.M.CmdMcp, Kind: "builtin"},
		{Name: "hooks", Description: i18n.M.CmdHooks, Kind: "builtin"},
		{Name: "theme", Description: i18n.M.CmdTheme, Kind: "builtin"},
		{Name: "skill", Description: i18n.M.CmdSkill, Kind: "builtin"},
	}
	a.mu.RLock()
	ctrl := a.activeCtrlLocked()
	a.mu.RUnlock()
	if ctrl == nil {
		return out
	}
	// Skills are invocable as /<name> (the model runs inline ones; subagent ones
	// run isolated). Listing them here is what surfaces /init, /explore, … in the
	// composer's slash menu; selecting one submits "/<name>", which the controller
	// resolves via RunSkill.
	for _, s := range ctrl.Skills() {
		out = append(out, CommandInfo{Name: s.Name, Description: s.Description, Kind: "skill"})
	}
	for _, c := range ctrl.Commands() {
		out = append(out, CommandInfo{Name: c.Name, Description: c.Description, Hint: c.ArgHint, Kind: "custom"})
	}
	if h := ctrl.Host(); h != nil {
		for _, p := range h.Prompts() {
			out = append(out, CommandInfo{Name: p.Name, Description: p.Description, Kind: "mcp"})
		}
	}
	return out
}

// SlashArgItem is one sub-command / argument suggestion for the composer's slash
// menu (the part after the command word). Mirrors the CLI's arg completion via
// the shared control.SlashArgItems, so desktop and CLI offer the same hints.
type SlashArgItem struct {
	Label   string `json:"label"`
	Insert  string `json:"insert"`
	Hint    string `json:"hint"`
	Descend bool   `json:"descend"`
}

// SlashArgsResult carries the suggestions plus the byte offset in the input where
// the current token begins, so the composer replaces just that token.
type SlashArgsResult struct {
	Items []SlashArgItem `json:"items"`
	From  int            `json:"from"`
}

// SlashArgs completes the arguments of a management slash command (/mcp, /model,
// /skill, /hooks) for the composer — the same logic the chat TUI uses. Empty
// Items means the input has no structured arguments to complete.
func (a *App) SlashArgs(input string) SlashArgsResult {
	a.mu.RLock()
	ctrl := a.activeCtrlLocked()
	model := ""
	if tab := a.activeTabLocked(); tab != nil {
		model = tab.model
	}
	a.mu.RUnlock()
	if ctrl == nil {
		return SlashArgsResult{Items: []SlashArgItem{}}
	}
	data := control.ArgData{
		Skills:          ctrl.Skills(),
		DisabledSkills:  ctrl.DisabledSkills(),
		ConfiguredMCP:   ctrl.ConfiguredMCPNames(),
		DisconnectedMCP: ctrl.DisconnectedMCPNames(),
		CurrentModel:    model,
	}
	seen := map[string]bool{}
	for _, m := range a.Models() {
		data.ModelRefs = append(data.ModelRefs, m.Ref)
		if m.Provider != "" && !seen[m.Provider] {
			seen[m.Provider] = true
			data.ProviderNames = append(data.ProviderNames, m.Provider)
		}
		if m.Current {
			data.CurrentProvider = m.Provider
		}
	}
	if h := ctrl.Host(); h != nil {
		data.ServerNames = h.ServerNames()
	}
	items, from := control.SlashArgItems(input, data)
	// Non-nil so it serializes as a JSON array, never null — the frontend filters
	// over it directly.
	out := SlashArgsResult{Items: []SlashArgItem{}, From: from}
	for _, it := range items {
		out.Items = append(out.Items, SlashArgItem{Label: it.Label, Insert: it.Insert, Hint: it.Hint, Descend: it.Descend})
	}
	return out
}

// CapabilitiesView is the MCP & Skills drawer's data: connected/failed MCP
// servers and the discoverable skills, the GUI counterpart to `/mcp` + `/skill`.
type CapabilitiesView struct {
	Servers    []ServerView    `json:"servers"`
	Skills     []SkillView     `json:"skills"`
	SkillRoots []SkillRootView `json:"skillRoots"`
}

// ServerView is one MCP server for the drawer. Status is "connected" (with
// tool/prompt/resource counts), "deferred" (lazy/on-demand startup enabled),
// "failed" (with the connection error), "initializing" (background startup in
// progress), or "disabled".
type ServerView struct {
	Name           string     `json:"name"`
	Transport      string     `json:"transport"`
	Status         string     `json:"status"`
	BuiltIn        bool       `json:"builtIn,omitempty"`
	Configured     bool       `json:"configured,omitempty"`
	AutoStart      bool       `json:"autoStart"`
	Tier           string     `json:"tier,omitempty"`
	Command        string     `json:"command,omitempty"`
	Args           []string   `json:"args,omitempty"`
	URL            string     `json:"url,omitempty"`
	EnvKeys        []string   `json:"envKeys,omitempty"`
	Tools          int        `json:"tools"`
	Prompts        int        `json:"prompts"`
	Resources      int        `json:"resources"`
	Error          string     `json:"error,omitempty"`
	ToolList       []ToolView `json:"toolList,omitempty"`
	AuthStatus     string     `json:"authStatus,omitempty"`
	AuthURL        string     `json:"authUrl,omitempty"`
	AuthConfigured bool       `json:"authConfigured,omitempty"`
}

type ToolView struct {
	Name        string `json:"name"`
	Description string `json:"description"`
}

// SkillView is one discoverable skill for the drawer.
type SkillView struct {
	Name        string `json:"name"`
	Description string `json:"description"`
	Scope       string `json:"scope"`
	RunAs       string `json:"runAs"`
	Enabled     bool   `json:"enabled"`
}

type SkillRootSkillView struct {
	Name        string `json:"name"`
	Description string `json:"description"`
	Scope       string `json:"scope"`
	RunAs       string `json:"runAs"`
}

// SkillRootView is one skill discovery root for the drawer's Sources section.
type SkillRootView struct {
	Dir        string               `json:"dir"`
	Scope      string               `json:"scope"`
	Priority   int                  `json:"priority"`
	Status     string               `json:"status"`
	Configured bool                 `json:"configured"`
	Removable  bool                 `json:"removable"`
	Skills     int                  `json:"skills"`
	SkillItems []SkillRootSkillView `json:"skillItems,omitempty"`
	Warning    string               `json:"warning,omitempty"`
}

// Capabilities projects the session's MCP servers (connected + failed) and skills
// for the MCP & Skills drawer. Non-nil slices so the frontend can map over them.
func (a *App) Capabilities() CapabilitiesView {
	out := CapabilitiesView{Servers: []ServerView{}, Skills: []SkillView{}, SkillRoots: []SkillRootView{}}
	a.mu.RLock()
	tab := a.activeTabLocked()
	if tab == nil || tab.Ctrl == nil {
		a.mu.RUnlock()
		return out
	}
	ctrl, root := tab.Ctrl, tab.WorkspaceRoot
	disabled := cloneServerViewMap(tab.disabledMCP)
	order := append([]string(nil), tab.mcpOrder...)
	a.mu.RUnlock()
	seen := map[string]bool{}
	var loadedCfg *config.Config
	configured := map[string]config.PluginEntry{}
	var configuredEntries []config.PluginEntry
	if cfg, err := config.LoadForRoot(root); err == nil {
		loadedCfg = cfg
		configuredEntries = append(configuredEntries, cfg.Plugins...)
		for _, p := range configuredEntries {
			configured[p.Name] = p
		}
	}
	if h := ctrl.Host(); h != nil {
		for _, s := range h.Servers() {
			if _, off := disabled[s.Name]; off {
				continue
			}
			seen[s.Name] = true
			view := ServerView{
				Name: s.Name, Transport: s.Transport, Status: "connected",
				BuiltIn: s.Name == "codegraph",
				Tools:   s.Tools, Prompts: s.Prompts, Resources: s.Resources,
				ToolList: pluginToolsToView(s.ToolList),
			}
			if p, ok := configured[s.Name]; ok {
				view = withPluginConfig(view, p)
			} else if s.Name == "codegraph" && loadedCfg != nil {
				view = withCodegraphConfig(view, loadedCfg.Codegraph)
			}
			out.Servers = append(out.Servers, view)
		}
		for _, f := range h.Failures() {
			if _, off := disabled[f.Name]; off {
				continue
			}
			seen[f.Name] = true
			view := ServerView{
				Name: f.Name, Transport: f.Transport, Status: "failed", BuiltIn: f.Name == "codegraph", Error: f.Error,
			}
			if p, ok := configured[f.Name]; ok {
				view = withPluginConfig(view, p)
			} else if f.Name == "codegraph" && loadedCfg != nil {
				view = withCodegraphConfig(view, loadedCfg.Codegraph)
			}
			out.Servers = append(out.Servers, view)
		}
	}
	// Configured servers that are neither connected nor failed are either lazy
	// (deferred), background/eager (initializing), or toggled off this session.
	if len(configuredEntries) > 0 || loadedCfg != nil {
		for _, p := range configuredEntries {
			if seen[p.Name] {
				continue
			}
			if s, ok := disabled[p.Name]; ok {
				s.Status = "disabled"
				s = withPluginConfig(s, p)
				s.Error = ""
				out.Servers = append(out.Servers, s)
				seen[p.Name] = true
				continue
			}
			status := "disabled"
			if p.ShouldAutoStart() {
				switch p.ResolvedTier() {
				case "background", "eager":
					status = "initializing"
				default:
					status = "deferred"
				}
			}
			out.Servers = append(out.Servers, withPluginConfig(ServerView{Name: p.Name, Status: status}, p))
			seen[p.Name] = true
		}
		if loadedCfg != nil && !seen["codegraph"] {
			status := "disabled"
			if loadedCfg.Codegraph.Enabled {
				status = "initializing"
			}
			if s, ok := disabled["codegraph"]; ok {
				s.Status = "disabled"
				s.Transport = "stdio"
				s.BuiltIn = true
				s = withCodegraphConfig(s, loadedCfg.Codegraph)
				s.Error = ""
				out.Servers = append(out.Servers, s)
			} else {
				out.Servers = append(out.Servers, withCodegraphConfig(ServerView{Name: "codegraph", Status: status}, loadedCfg.Codegraph))
			}
			seen["codegraph"] = true
		}
	}
	out.Servers = orderServerViews(out.Servers, order)

	// A refresh can race a toggle or see an incomplete configuration.
	// Only explicit user actions change the session's disabled set.
	a.mu.Lock()
	if tab.Ctrl == ctrl {
		tab.mcpOrder = mergeServerOrder(tab.mcpOrder, out.Servers)
	}
	a.mu.Unlock()

	for _, s := range ctrl.AllSkills() {
		out.Skills = append(out.Skills, SkillView{
			Name: s.Name, Description: s.Description,
			Scope: string(s.Scope), RunAs: string(s.RunAs),
			Enabled: ctrl.SkillEnabled(s.Name),
		})
	}
	out.SkillRoots = skillRootsView()
	return out
}

func withPluginConfig(v ServerView, p config.PluginEntry) ServerView {
	tt := p.Type
	if tt == "" {
		tt = "stdio"
	}
	v.Transport = tt
	v.Configured = true
	v.AutoStart = p.ShouldAutoStart()
	v.Tier = p.ResolvedTier()
	v.Command = p.Command
	v.Args = append([]string(nil), p.Args...)
	v.URL = p.URL
	v.AuthConfigured = mcpdiag.HasAuthConfig(p.Headers, p.Env, p.URL)
	if len(p.Env) > 0 {
		v.EnvKeys = make([]string, 0, len(p.Env))
		for k := range p.Env {
			v.EnvKeys = append(v.EnvKeys, k)
		}
		sort.Strings(v.EnvKeys)
	}
	auth := mcpdiag.DiagnoseAuth(v.Transport, v.Status, v.Error, v.URL, v.AuthConfigured)
	v.AuthStatus = auth.Status
	v.AuthURL = auth.URL
	return v
}

func withCodegraphConfig(v ServerView, c config.CodegraphConfig) ServerView {
	v.Name = "codegraph"
	v.Transport = "stdio"
	v.BuiltIn = true
	v.Configured = true
	v.AutoStart = c.ShouldAutoStart()
	v.Tier = c.ResolvedTier()
	v.AuthStatus = mcpdiag.AuthNone
	return v
}

func skillRootsView() []SkillRootView {
	cwd, _ := os.Getwd()
	cfg, _ := config.Load()
	userCfg := config.LoadForEdit(config.UserConfigPath())
	var custom []string
	var excluded []string
	maxDepth := 3
	if cfg != nil {
		custom = cfg.SkillCustomPaths()
		excluded = cfg.SkillExcludedPaths()
		maxDepth = cfg.SkillMaxDepth()
	}
	st := skill.New(skill.Options{ProjectRoot: cwd, CustomPaths: custom, ExcludedPaths: excluded, MaxDepth: maxDepth, DisableBuiltins: true, Stderr: io.Discard})
	counts := map[string]int{}
	skillItems := map[string][]SkillRootSkillView{}
	roots := st.Roots()
	for _, sk := range st.List() {
		root := skillDisplayRoot(sk, roots)
		counts[root]++
		skillItems[root] = append(skillItems[root], SkillRootSkillView{
			Name:        sk.Name,
			Description: sk.Description,
			Scope:       string(sk.Scope),
			RunAs:       string(sk.RunAs),
		})
	}
	for root := range skillItems {
		sort.Slice(skillItems[root], func(i, j int) bool {
			return skillItems[root][i].Name < skillItems[root][j].Name
		})
	}
	userConfigured := map[string]bool{}
	if userCfg != nil {
		for _, p := range userCfg.Skills.Paths {
			userConfigured[config.CanonicalSkillPath(p)] = true
		}
	}
	out := []SkillRootView{}
	for _, r := range roots {
		dir := config.CanonicalSkillPath(r.Dir)
		view := SkillRootView{
			Dir:        r.Dir,
			Scope:      string(r.Scope),
			Priority:   r.Priority + 1,
			Status:     string(r.Status),
			Configured: r.Scope == skill.ScopeCustom && userConfigured[dir],
			Removable:  true,
			Skills:     counts[dir],
			SkillItems: skillItems[dir],
		}
		out = append(out, view)
	}
	if userCfg != nil {
		for _, p := range userCfg.Skills.Paths {
			if rootActive(out, p) {
				continue
			}
			out = append(out, SkillRootView{
				Dir:        p,
				Scope:      string(skill.ScopeCustom),
				Status:     "inactive",
				Configured: true,
				Removable:  true,
				Warning:    "configured in user config but not active in this workspace; project [skills].paths may override it",
			})
		}
	}
	return out
}

func rootActive(roots []SkillRootView, path string) bool {
	want := config.CanonicalSkillPath(path)
	for _, r := range roots {
		if r.Scope == string(skill.ScopeCustom) && config.CanonicalSkillPath(r.Dir) == want {
			return true
		}
	}
	return false
}

// PickSkillFolder opens a directory picker for adding custom skill roots. It only
// returns a path; AddSkillPath performs normalization and writes config.
func (a *App) PickSkillFolder() (string, error) {
	if a.ctx == nil {
		return "", nil
	}
	cur, _ := os.Getwd()
	dir, err := runtime.OpenDirectoryDialog(a.ctx, runtime.OpenDialogOptions{
		Title:            "Choose skills folder",
		DefaultDirectory: dialogDefaultDirectory(cur),
	})
	if err != nil || dir == "" {
		return "", err
	}
	return normalizeSkillPath(dir), nil
}

// AddSkillPath adds a custom skill root to the user config and rebuilds the
// controller so the skills index and slash menu reflect it immediately.
func (a *App) AddSkillPath(path string) error {
	path = normalizeSkillPath(path)
	workspaceRoot := a.activeWorkspaceRoot()
	return a.applyConfigChange(func(c *config.Config) error {
		if isConventionSkillRoot(path, workspaceRoot) {
			return c.RestoreSkillPath(path)
		}
		return c.AddSkillPath(path)
	})
}

// RemoveSkillPath removes a skill source from the user config and rebuilds. For
// convention roots, it records a pseudo-delete in excluded_paths.
func (a *App) RemoveSkillPath(path string) error {
	path = normalizeSkillPath(path)
	return a.applyConfigChange(func(c *config.Config) error {
		removed, err := c.RemoveSkillPath(path)
		if err != nil || removed {
			return err
		}
		return c.ExcludeSkillPath(path)
	})
}

// RefreshSkills rebuilds the controller without changing config, reloading skill
// discovery, the system prompt index, and slash completions.
func (a *App) RefreshSkills() error {
	return a.rebuild()
}

// SetSkillEnabled persists a skill toggle and rebuilds the controller so the
// prompt index, slash menu, and skill tools reflect it immediately.
func (a *App) SetSkillEnabled(name string, enabled bool) error {
	return a.applyConfigChange(func(c *config.Config) error {
		return c.SetSkillEnabled(name, enabled)
	})
}

func normalizeSkillPath(path string) string {
	path = strings.TrimSpace(path)
	if path == "" {
		return ""
	}
	if path == "~" || strings.HasPrefix(path, "~/") || strings.HasPrefix(path, `~\`) {
		if home, err := os.UserHomeDir(); err == nil {
			if path == "~" {
				path = home
			} else {
				path = filepath.Join(home, path[2:])
			}
		}
	}
	if abs, err := filepath.Abs(path); err == nil {
		path = abs
	}
	info, err := os.Stat(path)
	if err != nil {
		return filepath.Clean(path)
	}
	if info.Mode().IsRegular() {
		if filepath.Base(path) == skill.SkillFile {
			return filepath.Clean(filepath.Dir(filepath.Dir(path)))
		}
		return filepath.Clean(filepath.Dir(path))
	}
	if info.IsDir() {
		if _, err := os.Stat(filepath.Join(path, skill.SkillFile)); err == nil {
			return filepath.Clean(filepath.Dir(path))
		}
	}
	return filepath.Clean(path)
}

func isConventionSkillRoot(path, workspaceRoot string) bool {
	want := config.CanonicalSkillPath(path)
	if want == "" {
		return false
	}
	bases := []string{workspaceRoot}
	if home, err := os.UserHomeDir(); err == nil {
		bases = append(bases, home)
	}
	for _, base := range bases {
		base = strings.TrimSpace(base)
		if base == "" {
			continue
		}
		for _, dir := range config.ConventionDirs {
			if want == config.CanonicalSkillPath(filepath.Join(base, dir, skill.SkillsDirname)) {
				return true
			}
		}
	}
	return false
}

func skillRootPath(path string) string {
	if filepath.Base(path) == skill.SkillFile {
		return filepath.Dir(path)
	}
	return path
}

func skillDisplayRoot(sk skill.Skill, roots []skill.Root) string {
	cleanPath := filepath.Clean(sk.Path)
	for _, r := range roots {
		if r.Scope != sk.Scope {
			continue
		}
		cleanRoot := filepath.Clean(r.Dir)
		prefix := cleanRoot + string(filepath.Separator)
		if cleanPath == cleanRoot || strings.HasPrefix(cleanPath, prefix) {
			return config.CanonicalSkillPath(r.Dir)
		}
	}
	return config.CanonicalSkillPath(filepath.Dir(skillRootPath(sk.Path)))
}

// MCPServerInput is the drawer's "add server" form. Transport is "stdio" (Command
// + Args + Env) or "http"/"sse" (URL). Mirrors config.PluginEntry's writable shape.
type MCPServerInput struct {
	Name      string            `json:"name"`
	Transport string            `json:"transport"`
	Command   string            `json:"command"`
	Args      []string          `json:"args"`
	URL       string            `json:"url"`
	Env       map[string]string `json:"env"`
}

// AddMCPServer connects a server live and persists it to config (Customize → MCP →
// Add). Returns the number of tools it exposed.
func (a *App) AddMCPServer(in MCPServerInput) (int, error) {
	ctrl := a.activeCtrl()
	if ctrl == nil {
		return 0, fmt.Errorf("no active session")
	}
	entry := config.PluginEntry{
		Name:    in.Name,
		Type:    normalizeMCPTransport(in.Transport),
		Command: in.Command,
		Args:    in.Args,
		URL:     in.URL,
		Env:     in.Env,
	}
	entry, _ = config.NormalizePluginCommandLine(entry)
	if err := a.saveDesktopMCPServer(entry); err != nil {
		return 0, err
	}
	return ctrl.ConnectMCPServer(entry)
}

// UpdateMCPServer edits a persisted external MCP server. The name is the stable
// identity; callers must remove + add if they want to rename a server.
func (a *App) UpdateMCPServer(name string, in MCPServerInput) error {
	if name == "codegraph" {
		return fmt.Errorf("codegraph is built in; configure it with [codegraph]")
	}
	ctrl := a.activeCtrl()
	if ctrl == nil {
		return fmt.Errorf("no active session")
	}
	if strings.TrimSpace(in.Name) != "" && strings.TrimSpace(in.Name) != name {
		return fmt.Errorf("renaming MCP servers is not supported; remove and add a new server")
	}
	updated, found, err := a.desktopMCPServerForEdit(name)
	if err != nil {
		return err
	}
	if !found {
		return fmt.Errorf("no configured MCP server named %q", name)
	}
	updated.Type = normalizeMCPTransport(in.Transport)
	updated.Command = strings.TrimSpace(in.Command)
	updated.Args = append([]string(nil), in.Args...)
	updated.URL = strings.TrimSpace(in.URL)
	updated.Tier = ""
	if in.Env != nil {
		updated.Env = in.Env
	}
	updated, _ = config.NormalizePluginCommandLine(updated)
	if updated.Type == "stdio" {
		updated.URL = ""
	} else {
		updated.Command = ""
		updated.Args = nil
	}
	if err := a.saveDesktopMCPServer(updated); err != nil {
		return err
	}

	a.mu.RLock()
	tab := a.activeTabLocked()
	sessionDisabled := false
	if tab != nil {
		_, sessionDisabled = tab.disabledMCP[name]
	}
	a.mu.RUnlock()
	wasConnected := mcpConnected(ctrl, name)
	wasFailed := mcpFailed(ctrl, name)
	if wasConnected {
		ctrl.DisconnectMCPServer(name)
	}
	if !sessionDisabled && (wasConnected || wasFailed || updated.ResolvedTier() != "lazy") {
		if _, err := ctrl.ConnectMCPServer(updated); err != nil {
			recordMCPFailure(ctrl, updated, err)
			return nil
		}
	}
	return nil
}

// RemoveMCPServer disconnects a live server and drops it from config (the row's ✕).
func (a *App) RemoveMCPServer(name string) error {
	if name == "codegraph" {
		return fmt.Errorf("codegraph is built in; it cannot be removed")
	}
	tab := a.activeTab()
	if tab == nil || tab.Ctrl == nil {
		return fmt.Errorf("no active session")
	}
	disconnected := tab.Ctrl.DisconnectMCPServer(name)
	removed, err := a.removeDesktopMCPServer(name)
	if err != nil {
		return err
	}
	if disconnected || removed {
		a.mu.Lock()
		delete(tab.disabledMCP, name)
		tab.mcpOrder = removeServerOrder(tab.mcpOrder, name)
		a.mu.Unlock()
		return nil
	}
	return fmt.Errorf("no MCP server named %q", name)
}

// ReconnectMCPServer disconnects the server if it is already connected (to force
// a fresh handshake and tool re-registration), then reconnects.  Failures are
// recorded on the Host so the UI can render them.
func (a *App) ReconnectMCPServer(name string) error {
	return a.connectSessionMCP(name, true)
}

// ClearMCPServerAuthentication removes local auth-like config for one MCP and
// clears the current session's cached connection failure. It does not remove the
// server itself or try to sign the user out of the third-party browser session.
func (a *App) ClearMCPServerAuthentication(name string) error {
	if name == "codegraph" {
		return fmt.Errorf("codegraph is built in; it has no stored MCP authentication")
	}
	ctrl := a.activeCtrl()
	if ctrl == nil {
		return fmt.Errorf("no active session")
	}
	if _, _, _, err := config.ClearPluginAuthenticationInSource(name); err != nil {
		return err
	}
	ctrl.DisconnectMCPServer(name)
	if h := ctrl.Host(); h != nil {
		h.ClearFailure(name)
	}
	return nil
}

// Serialize toggles with controller replacement on the original tab. Never
// hold the app lock while waiting for a build or talking to a server.
func (a *App) lockMCPTab() (*WorkspaceTab, error) {
	tab := a.activeTab()
	if tab == nil {
		return nil, fmt.Errorf("no active session")
	}
	tab.runtimeMu.Lock()
	a.mu.RLock()
	live := a.tabs[tab.ID] == tab && !tab.closing && tab.Ctrl != nil
	a.mu.RUnlock()
	if !live {
		tab.runtimeMu.Unlock()
		return nil, fmt.Errorf("no active session")
	}
	return tab, nil
}

// SetMCPServerEnabled is the connector toggle: on reconnects a configured server
// for this session, off disconnects it (config untouched either way — like Claude
// Code's per-conversation enable/disable, it resets on the next session start).
func (a *App) SetMCPServerEnabled(name string, enabled bool) error {
	if enabled && name != "codegraph" {
		return a.connectSessionMCP(name, false)
	}
	tab, err := a.lockMCPTab()
	if err != nil {
		return err
	}
	defer tab.runtimeMu.Unlock()
	if name == "codegraph" {
		return a.setCodegraphEnabled(tab, enabled)
	}
	// Lazy and initializing servers have no live or failed host row yet.
	s, found := findMCPServerView(tab.Ctrl, name)
	a.mu.Lock()
	key := mcpConnectKey{tab.Ctrl, name}
	if a.mcpConnecting[key] {
		a.mcpConnecting[key] = false
	}
	if !found {
		s = tab.disabledMCP[name]
	}
	s.Name, s.Status, s.Error = name, "disabled", ""
	if tab.disabledMCP == nil {
		tab.disabledMCP = map[string]ServerView{}
	}
	tab.disabledMCP[name] = s
	tab.mcpOrder = mergeServerOrder(tab.mcpOrder, []ServerView{s})
	a.mu.Unlock()
	tab.Ctrl.DisconnectMCPServer(name)
	return nil
}

type mcpConnectKey struct {
	ctrl *control.Controller
	name string
}

// Keep the opt-out until the handshake succeeds on the original controller.
// A slow connection must not hold runtimeMu or block a model change.
func (a *App) connectSessionMCP(name string, reconnect bool) error {
	tab, err := a.lockMCPTab()
	if err != nil {
		return err
	}
	ctrl, root := tab.Ctrl, tab.WorkspaceRoot
	key := mcpConnectKey{ctrl, name}
	a.mu.Lock()
	if _, pending := a.mcpConnecting[key]; pending {
		a.mu.Unlock()
		tab.runtimeMu.Unlock()
		return fmt.Errorf("MCP server %q is already connecting", name)
	}
	if a.mcpConnecting == nil {
		a.mcpConnecting = make(map[mcpConnectKey]bool)
	}
	a.mcpConnecting[key] = true
	a.mu.Unlock()
	if reconnect && mcpConnected(ctrl, name) {
		ctrl.DisconnectMCPServer(name)
	}
	tab.runtimeMu.Unlock()

	_, err = connectConfiguredMCPServer(ctrl, root, name)

	tab.runtimeMu.Lock()
	defer tab.runtimeMu.Unlock()
	a.mu.Lock()
	current := a.mcpConnecting[key] && a.tabs[tab.ID] == tab && !tab.closing && tab.Ctrl == ctrl
	delete(a.mcpConnecting, key)
	if current && err == nil {
		delete(tab.disabledMCP, name)
	}
	a.mu.Unlock()
	if !current {
		if err == nil {
			ctrl.DisconnectMCPServer(name)
		}
		return context.Canceled
	}
	if reconnect && err != nil {
		recordMCPFailure(ctrl, config.PluginEntry{Name: name}, err)
	}
	return err
}

func connectConfiguredMCPServer(ctrl *control.Controller, root, name string) (int, error) {
	cfg, err := config.LoadForRoot(root)
	if err != nil {
		return 0, err
	}
	for _, p := range cfg.Plugins {
		if p.Name == name {
			return ctrl.ConnectMCPServer(p)
		}
	}
	if name == "codegraph" {
		return ctrl.ConnectCodegraphMCPServer(cfg)
	}
	return 0, fmt.Errorf("no configured MCP server named %q", name)
}

// SetMCPServerTier is kept for old desktop bindings. New config writes drop the
// retired tier field; for CodeGraph this now means "enable and start in the
// background".
func (a *App) SetMCPServerTier(name, tier string) error {
	if name == "codegraph" {
		return a.setCodegraphTier(tier)
	}
	tier = normalizeMCPTier(tier)
	updated, found, err := a.desktopMCPServerForEdit(name)
	if err != nil {
		return err
	}
	if !found {
		return fmt.Errorf("no configured MCP server named %q", name)
	}
	updated.Tier = tier
	if !updated.ShouldAutoStart() {
		on := true
		updated.AutoStart = &on
	}
	if err := a.saveDesktopMCPServer(updated); err != nil {
		return err
	}
	tab := a.activeTab()
	if tier != "lazy" && tab != nil && tab.Ctrl != nil && !mcpConnected(tab.Ctrl, name) {
		if _, err := tab.Ctrl.ConnectMCPServer(updated); err != nil {
			recordMCPFailure(tab.Ctrl, updated, err)
			return nil
		}
		a.mu.Lock()
		delete(tab.disabledMCP, name)
		a.mu.Unlock()
	}
	return nil
}

func (a *App) setCodegraphEnabled(tab *WorkspaceTab, enabled bool) error {
	cfg, path, err := a.loadDesktopUserConfigForEdit()
	if err != nil {
		return err
	}
	cfg.Codegraph.Enabled = enabled
	if err := cfg.SaveTo(path); err != nil {
		return err
	}
	if err := a.syncProjectCodegraphOverride(cfg.Codegraph); err != nil {
		return err
	}
	if enabled {
		a.mu.Lock()
		delete(tab.disabledMCP, "codegraph")
		a.mu.Unlock()
		if _, err := tab.Ctrl.ConnectCodegraphMCPServer(cfg); err != nil {
			recordCodegraphFailure(tab.Ctrl, cfg.Codegraph, err)
			return nil
		}
		return nil
	}
	if h := tab.Ctrl.Host(); h != nil {
		h.ClearFailure("codegraph")
	}
	tab.Ctrl.DisconnectMCPServer("codegraph")
	s := withCodegraphConfig(ServerView{Name: "codegraph", Status: "disabled"}, cfg.Codegraph)
	a.mu.Lock()
	if tab.disabledMCP == nil {
		tab.disabledMCP = map[string]ServerView{}
	}
	tab.disabledMCP["codegraph"] = s
	tab.mcpOrder = mergeServerOrder(tab.mcpOrder, []ServerView{s})
	a.mu.Unlock()
	return nil
}

func (a *App) setCodegraphTier(_ string) error {
	cfg, path, err := a.loadDesktopUserConfigForEdit()
	if err != nil {
		return err
	}
	cfg.Codegraph.Enabled = true
	cfg.Codegraph.Tier = ""
	if err := cfg.SaveTo(path); err != nil {
		return err
	}
	if err := a.syncProjectCodegraphOverride(cfg.Codegraph); err != nil {
		return err
	}
	tab := a.activeTab()
	if tab == nil || tab.Ctrl == nil {
		return nil
	}
	a.mu.Lock()
	delete(tab.disabledMCP, "codegraph")
	a.mu.Unlock()
	if !mcpConnected(tab.Ctrl, "codegraph") {
		if _, err := tab.Ctrl.ConnectCodegraphMCPServer(cfg); err != nil {
			recordCodegraphFailure(tab.Ctrl, cfg.Codegraph, err)
			return nil
		}
	}
	return nil
}

func (a *App) desktopMCPServerForEdit(name string) (config.PluginEntry, bool, error) {
	cfg, _, err := a.loadDesktopUserConfigForEdit()
	if err != nil {
		return config.PluginEntry{}, false, err
	}
	if p, ok := findPluginEntry(cfg.Plugins, name); ok {
		return p, true, nil
	}
	if merged, err := config.LoadForRoot(a.activeWorkspaceRoot()); err == nil {
		if p, ok := findPluginEntry(merged.Plugins, name); ok {
			return p, true, nil
		}
	}
	return config.PluginEntry{}, false, nil
}

func (a *App) saveDesktopMCPServer(entry config.PluginEntry) error {
	cfg, path, err := a.loadDesktopUserConfigForEdit()
	if err != nil {
		return err
	}
	if err := cfg.UpsertPlugin(entry); err != nil {
		return err
	}
	if err := cfg.SaveTo(path); err != nil {
		return err
	}
	_, err = a.removeProjectMCPOverride(entry.Name)
	return err
}

func (a *App) removeDesktopMCPServer(name string) (bool, error) {
	removed := false
	cfg, path, err := a.loadDesktopUserConfigForEdit()
	if err != nil {
		return false, err
	}
	if cfg.RemovePlugin(name) {
		removed = true
		if err := cfg.SaveTo(path); err != nil {
			return false, err
		}
	}
	projectRemoved, err := a.removeProjectMCPOverride(name)
	if err != nil {
		return removed, err
	}
	return removed || projectRemoved, nil
}

func (a *App) removeProjectMCPOverride(name string) (bool, error) {
	path := projectConfigPathForRoot(a.activeWorkspaceRoot())
	userPath := config.UserConfigPath()
	if path == "" || sameConfigPath(path, userPath) {
		return false, nil
	}
	if _, err := os.Stat(path); err != nil {
		if os.IsNotExist(err) {
			return false, nil
		}
		return false, err
	}
	cfg := config.LoadForEdit(path)
	if !cfg.RemovePlugin(name) {
		return false, nil
	}
	if err := cfg.SaveTo(path); err != nil {
		return false, err
	}
	return true, nil
}

func (a *App) syncProjectCodegraphOverride(c config.CodegraphConfig) error {
	path := projectConfigPathForRoot(a.activeWorkspaceRoot())
	userPath := config.UserConfigPath()
	if path == "" || sameConfigPath(path, userPath) {
		return nil
	}
	if _, err := os.Stat(path); err != nil {
		if os.IsNotExist(err) {
			return nil
		}
		return err
	}
	cfg := config.LoadForEdit(path)
	cfg.Codegraph = c
	return cfg.SaveTo(path)
}

func findPluginEntry(entries []config.PluginEntry, name string) (config.PluginEntry, bool) {
	for _, p := range entries {
		if p.Name == name {
			return p, true
		}
	}
	return config.PluginEntry{}, false
}

func normalizeMCPTier(tier string) string {
	switch strings.ToLower(strings.TrimSpace(tier)) {
	case "eager":
		return "eager"
	case "background":
		return "background"
	case "":
		return "background"
	default:
		return "lazy"
	}
}

func normalizeMCPTransport(transport string) string {
	switch strings.ToLower(strings.TrimSpace(transport)) {
	case "http", "streamable-http":
		return "http"
	case "sse":
		return "sse"
	default:
		return "stdio"
	}
}

func mcpConnected(ctrl *control.Controller, name string) bool {
	if ctrl == nil || ctrl.Host() == nil {
		return false
	}
	for _, s := range ctrl.Host().Servers() {
		if s.Name == name {
			return true
		}
	}
	return false
}

func mcpFailed(ctrl *control.Controller, name string) bool {
	if ctrl == nil || ctrl.Host() == nil {
		return false
	}
	for _, f := range ctrl.Host().Failures() {
		if f.Name == name {
			return true
		}
	}
	return false
}

func recordMCPFailure(ctrl *control.Controller, e config.PluginEntry, err error) {
	if ctrl == nil || ctrl.Host() == nil || err == nil {
		return
	}
	exp := e.ExpandedPlugin()
	ctrl.Host().RecordFailure(plugin.Spec{
		Name:    exp.Name,
		Type:    exp.Type,
		Command: exp.Command,
		Args:    exp.Args,
		Env:     exp.Env,
		URL:     exp.URL,
		Headers: exp.Headers,
	}, err)
}

func recordCodegraphFailure(ctrl *control.Controller, c config.CodegraphConfig, err error) {
	if ctrl == nil || ctrl.Host() == nil || err == nil {
		return
	}
	cmd := strings.TrimSpace(c.Path)
	if cmd == "" {
		cmd = "codegraph"
	}
	ctrl.Host().RecordFailure(plugin.Spec{
		Name:    "codegraph",
		Type:    "stdio",
		Command: cmd,
		Args:    []string{"serve", "--mcp"},
	}, err)
}

func findMCPServerView(ctrl *control.Controller, name string) (ServerView, bool) {
	if ctrl == nil || ctrl.Host() == nil {
		return ServerView{}, false
	}
	for _, s := range ctrl.Host().Servers() {
		if s.Name == name {
			return ServerView{
				Name: s.Name, Transport: s.Transport, Status: "connected",
				Tools: s.Tools, Prompts: s.Prompts, Resources: s.Resources,
				ToolList: pluginToolsToView(s.ToolList),
			}, true
		}
	}
	for _, f := range ctrl.Host().Failures() {
		if f.Name == name {
			return ServerView{Name: f.Name, Transport: f.Transport, Status: "failed", Error: f.Error}, true
		}
	}
	return ServerView{}, false
}

func pluginToolsToView(tools []plugin.ToolInfo) []ToolView {
	if len(tools) == 0 {
		return nil
	}
	out := make([]ToolView, 0, len(tools))
	for _, t := range tools {
		out = append(out, ToolView{Name: t.Name, Description: t.Description})
	}
	return out
}

func orderServerViews(servers []ServerView, order []string) []ServerView {
	pos := make(map[string]int, len(order))
	for i, name := range order {
		pos[name] = i
	}
	sort.SliceStable(servers, func(i, j int) bool {
		pi, iok := pos[servers[i].Name]
		pj, jok := pos[servers[j].Name]
		switch {
		case iok && jok:
			return pi < pj
		case iok:
			return true
		case jok:
			return false
		default:
			return false
		}
	})
	return servers
}

func mergeServerOrder(order []string, servers []ServerView) []string {
	seen := make(map[string]bool, len(order)+len(servers))
	next := make([]string, 0, len(order)+len(servers))
	for _, name := range order {
		if name == "" || seen[name] {
			continue
		}
		seen[name] = true
		next = append(next, name)
	}
	for _, s := range servers {
		if s.Name == "" || seen[s.Name] {
			continue
		}
		seen[s.Name] = true
		next = append(next, s.Name)
	}
	return next
}

func removeServerOrder(order []string, name string) []string {
	if name == "" || len(order) == 0 {
		return order
	}
	next := order[:0]
	for _, n := range order {
		if n != name {
			next = append(next, n)
		}
	}
	return next
}

// ModelInfo is one (provider, model) the bottom switcher can pick. Ref ("provider/
// model") is what SetModel takes; Provider/Model are for display.
type ModelInfo struct {
	DisplayName            string `json:"displayName,omitempty"`
	Ref                    string `json:"ref"`
	Provider               string `json:"provider"`
	Model                  string `json:"model"`
	Current                bool   `json:"current"`
	ContextWindow          int    `json:"contextWindow"`
	ContextWindowConfirmed bool   `json:"contextWindowConfirmed"`
	ContextSource          string `json:"contextSource,omitempty"`
	Vision                 string `json:"vision"`
	ToolUse                string `json:"toolUse"`
	StructuredOutput       string `json:"structuredOutput"`
	PricingAvailable       bool   `json:"pricingAvailable"`
	Currency               string `json:"currency,omitempty"`
	MetadataSource         string `json:"metadataSource,omitempty"`
}

type EffortInfo struct {
	Source    string   `json:"source,omitempty"`
	Supported bool     `json:"supported"`
	Current   string   `json:"current"`
	Default   string   `json:"default"`
	Levels    []string `json:"levels"`
}

// Models flattens the configured providers into their (provider, model) pairs —
// the switcher's options — marking the active one. A vendor with a `models` list
// yields one entry per model, all sharing the same endpoint/key. Unconfigured
// providers are skipped. Result is non-nil: the frontend reads .length, so a nil
// slice (JSON null) would crash the switcher on an empty list.
func (a *App) Models() []ModelInfo {
	return a.ModelsForTab("")
}

func (a *App) ModelsForTab(tabID string) []ModelInfo {
	a.mu.RLock()
	curModel := ""
	workspaceRoot := ""
	if tab := a.tabByIDLocked(tabID); tab != nil {
		curModel = tab.model
		workspaceRoot = tab.WorkspaceRoot
	}
	a.mu.RUnlock()
	cfg, err := config.LoadForRoot(workspaceRoot)
	if err != nil {
		return []ModelInfo{}
	}
	cfg, rows := a.desktopModelCatalog(cfg)
	if entry, ok := cfg.ResolveExactModel(curModel); ok {
		curModel = entry.Name + "/" + entry.Model
	}
	access := providerAccessSet(cfg.Desktop.ProviderAccess)
	out := []ModelInfo{}
	metadataStore := modelmeta.Load("")
	for i := range cfg.Providers {
		p := &cfg.Providers[i]
		if qaEnabled() && !qaLocalProvider(p) {
			continue
		}
		if p.Kind == accountProviderKind {
			if a.account != nil && p.Model != "" && p.Configured() {
				if info, ok := a.account.modelInfo(p.Name, curModel); ok && info.Model == p.Model {
					out = append(out, info)
				}
			}
			continue
		}
		if cfg.HiddenDeepSeekCompatibilityEntry(p) {
			continue
		}
		if !modelProviderAccessAllowed(access, p.Name) || !p.Configured() {
			continue
		}
		modelIDs := p.ChatModelList()
		var live map[string]whaleModel
		if p.IsWhaleStackAccount() && rows != nil {
			live = make(map[string]whaleModel, len(rows))
			for _, row := range rows {
				live[row.ID] = row
			}
		}
		for _, m := range modelIDs {
			ref := p.Name + "/" + m
			entry := *p
			entry.Model = m
			resolved := modelmeta.Resolve(&entry, metadataStore)
			info := ModelInfo{
				Ref: ref, Provider: p.Name, Model: m, Current: ref == curModel, ContextWindow: resolved.ContextWindow,
				ContextWindowConfirmed: resolved.ContextConfirmed, ContextSource: resolved.ContextSource, Vision: resolved.Vision,
				ToolUse: resolved.ToolUse, StructuredOutput: resolved.StructuredOutput, PricingAvailable: resolved.PricingAvailable,
				Currency: resolved.Currency, MetadataSource: resolved.MetadataSource,
			}
			if row, ok := live[m]; ok {
				info.DisplayName = row.Display
				if row.ID == "lens-main" && row.Generation > 0 {
					info.ContextWindowConfirmed = row.Context > 0
					info.ContextWindow = row.Context
					info.ContextSource = "gateway"
					info.ToolUse = "unknown"
					info.StructuredOutput = "unknown"
				}
			}
			out = append(out, info)
		}
	}
	return out
}

func modelProviderAccessAllowed(access map[string]bool, name string) bool {
	if len(access) == 0 {
		return true
	}
	name = strings.TrimSpace(name)
	if access[name] {
		return true
	}
	canonical := config.CanonicalDesktopOfficialProviderName(name)
	if canonical != name {
		if _, curated := config.ProviderPresetByID(canonical); curated {
			return false
		}
	}
	if access[canonical] {
		return true
	}
	_, curated := config.ProviderPresetByID(canonical)
	return !curated
}

// SetModel switches the active model and carries the current conversation into the
// new model's session, so the chat continues seamlessly and subsequent turns use
// the new model. No-op if name is already active or the controller is down.
func (a *App) SetModel(name string) error {
	return a.SetModelForTab("", name)
}

func (a *App) SetModelForTab(tabID, name string) error {
	return a.setModelForTab(tabID, name, false)
}

func unusedAccountTab(ctrl *control.Controller) bool {
	if ctrl == nil || ctrl.Running() || ctrl.Turn() != 0 || ctrl.HasConversationContent() {
		return false
	}
	// The first blank topic already owns a filename. A saved transcript (or
	// an unreadable path) must still be left on its original model.
	if p := ctrl.SessionPath(); p != "" {
		_, err := os.Stat(p)
		return os.IsNotExist(err)
	}
	return true
}

func (a *App) setModelForTab(tabID, name string, onlyEmpty bool) error {
	return a.applyTabModel(tabID, name, onlyEmpty, nil)
}

// Caller holds a.mu. Stage only the fields used by saveTabsLocked; leave the
// installed controller and its runtime state untouched until the write commits.
func (a *App) saveTabModelLocked(tab *WorkspaceTab, model string, effort *string, path string, remember bool) error {
	oldModel, oldEffort, oldPath, oldPrefs := tab.model, tab.effort, tab.SessionPath, a.recentPrefs
	tab.model, tab.effort = model, cloneStringPtr(effort)
	if path != "" {
		tab.SessionPath = path
	}
	if remember {
		a.rememberConversationPrefsLocked(tab)
	}
	if err := a.writeTabsLocked(true); err != nil {
		tab.model, tab.effort, tab.SessionPath, a.recentPrefs = oldModel, oldEffort, oldPath, oldPrefs
		return fmt.Errorf("save conversation model: %w", err)
	}
	return nil
}

func (a *App) applyTabModel(tabID, name string, onlyEmpty bool, target *studioModelTarget) error {
	releaseWork, admissionErr := a.beginAppWork()
	if admissionErr != nil {
		return admissionErr
	}
	defer releaseWork()
	if a.ctx == nil || name == "" {
		return nil
	}
	tab := a.tabByID(tabID)
	if tab == nil {
		return nil
	}
	a.mu.RLock()
	alreadyCurrent := name == tab.model && (tab.Ctrl != nil && !tab.Ctrl.ModelUnavailable() || !tab.Ready && target == nil) && !tab.qaAwaitingModel && tab.StartupErr == ""
	reconfiguring := tab.runtimeReconfiguring
	stale := target != nil && (target.tab != tab || tab.runtimeGeneration != target.generation || a.activeTabID != tab.ID || tab.Scope == scopeAutomation)
	a.mu.RUnlock()
	if stale || alreadyCurrent && !reconfiguring {
		return nil
	}
	if tab.Scope == scopeAutomation {
		a.mu.RLock()
		_, err := tab.replacementStateLocked(0)
		a.mu.RUnlock()
		if err != nil {
			return err
		}
		return a.SetAutomationModel(name)
	}
	state, generation, err := a.beginTabReplacement(tab)
	if err != nil {
		return err
	}
	tab.runtimeMu.Lock()
	defer tab.runtimeMu.Unlock()
	recoverTab := !onlyEmpty && state.ctrl == nil
	success, delegated := false, false
	defer func() {
		if !delegated {
			a.finishTabRuntimeReconfigure(tab, generation, success)
		}
	}()
	if !a.tabRuntimeGenerationCurrent(tab, generation) {
		return nil
	}
	a.mu.RLock()
	freshDraft := target != nil && state.ctrl == nil && tab.draft && tab.SessionPath == ""
	stale = target != nil && (generation != target.generation+1 || a.activeTabID != tab.ID)
	a.mu.RUnlock()
	if stale || onlyEmpty && !freshDraft && !unusedAccountTab(state.ctrl) || (name == tab.model && tab.Ctrl != nil && !tab.Ctrl.ModelUnavailable() && !tab.qaAwaitingModel && tab.StartupErr == "") {
		success = true
		return nil
	}
	if err := a.validateTabReplacement(tab, state); err != nil {
		return err
	}
	cfg, err := config.LoadForRoot(tab.WorkspaceRoot)
	if err != nil {
		return err
	}
	entry, ok := a.resolveDesktopModel(cfg, name)
	if !ok {
		if providerName, _, hasModel := strings.Cut(name, "/"); hasModel {
			if providerEntry, found := cfg.Provider(providerName); found && !modelProviderAccessAllowed(providerAccessSet(cfg.Desktop.ProviderAccess), providerEntry.Name) {
				return fmt.Errorf("model %q is not available because provider %q is not added", name, providerEntry.Name)
			}
		}
		return fmt.Errorf("unknown model %q", name)
	}
	if !modelProviderAccessAllowed(providerAccessSet(cfg.Desktop.ProviderAccess), entry.Name) {
		return fmt.Errorf("model %q is not available because provider %q is not added", name, entry.Name)
	}
	name = entry.Name + "/" + entry.Model
	if recoverTab {
		// The pinned-session rebuild owns completion of this generation.
		delegated = true
		return a.rebuildSettingsTabLocked(tab, generation, name)
	}
	effortOverride := compatibleTabEffort(entry, tab.effort)

	var carried []provider.Message
	prevPath := ""
	oldCtrl := tab.Ctrl
	if oldCtrl != nil {
		prevPath = oldCtrl.SessionPath()
		if err := oldCtrl.Snapshot(); err != nil {
			return fmt.Errorf("save conversation before changing model: %w", err)
		}
		carried = oldCtrl.History()
	}

	built, err := a.prepareTabController(tab, boot.Options{
		Model:          name,
		EffortOverride: cloneStringPtr(effortOverride),
	})
	if err != nil {
		return err
	}
	newCtrl := built.ctrl

	path := agent.ContinueSessionPath(prevPath, newCtrl.SessionDir(), newCtrl.Label())
	resumeWithControllerSystem(newCtrl, carried, path, oldCtrl)
	a.mu.Lock()
	if current := a.tabs[tab.ID]; current != tab || tab.runtimeGeneration != generation {
		closed := current != tab
		a.mu.Unlock()
		newCtrl.Close()
		if closed {
			return fmt.Errorf("conversation closed while changing model")
		}
		return nil
	}
	if err := state.validateLocked(tab); err != nil {
		a.mu.Unlock()
		newCtrl.Close()
		return err
	}
	if target != nil && a.activeTabID != tab.ID {
		a.mu.Unlock()
		newCtrl.Close()
		return nil
	}
	if err := a.saveTabModelLocked(tab, name, effortOverride, path, target == nil); err != nil {
		a.mu.Unlock()
		newCtrl.Close()
		return err
	}
	built.installLocked(tab)
	tab.qaAwaitingModel = false
	tab.Label = newCtrl.Label()
	tab.StartupErr = ""
	tab.Ready = true
	tab.persistInstalledPathLocked(path)
	a.mu.Unlock()
	if oldCtrl != nil {
		oldCtrl.Close()
	}
	success = true
	return nil
}

func (a *App) Effort() EffortInfo {
	return a.EffortForTab("")
}

func (a *App) EffortForTab(tabID string) EffortInfo {
	entry, source, err := a.providerEffortForTab(tabID)
	if err != nil {
		return EffortInfo{Current: "auto", Levels: []string{}}
	}
	cap := config.EffortCapabilityForEntry(entry)
	if !cap.Supported {
		return EffortInfo{Supported: false, Current: "auto", Default: cap.Default, Levels: []string{}}
	}
	levels := cap.Levels
	if levels == nil {
		levels = []string{}
	}
	return EffortInfo{Supported: true, Source: source, Current: config.EffortDisplay(entry), Default: cap.Default, Levels: levels}
}

// Only probe an already configured local catalog on an explicit picker open.
// WhaleStack refreshes through the revision-checked signed-in account path.
func (a *App) RefreshEffortCatalog(tabID string) error {
	if qaEnabled() {
		return nil
	}
	entry, source, err := a.providerEffortForTab(tabID)
	if err != nil || entry.Name == whaleStackProvider || entry.Kind != "openai" || source == "" || entry.APIKey() != "" {
		return err
	}
	ctx, cancel := context.WithTimeout(a.bootContext(), 4*time.Second)
	defer cancel()
	_, err = entry.FetchModelMetadata(ctx)
	return err
}

func (a *App) SetEffort(level string) error {
	return a.SetEffortForTab("", level)
}

func (a *App) SetEffortForTab(tabID, level string) error {
	releaseWork, admissionErr := a.beginAppWork()
	if admissionErr != nil {
		return admissionErr
	}
	defer releaseWork()
	tab := a.tabByID(tabID)
	if tab == nil {
		if strings.TrimSpace(tabID) == "" {
			entry, err := a.currentProviderEntryForTab("")
			if err != nil {
				return err
			}
			effort, err := config.NormalizeEffort(entry, level)
			if err != nil {
				return err
			}
			return a.applyProviderEffortConfig(entry, effort)
		}
		return fmt.Errorf("tab %q not found", tabID)
	}
	state, generation, err := a.beginTabReplacement(tab)
	if err != nil {
		return err
	}
	tab.runtimeMu.Lock()
	defer tab.runtimeMu.Unlock()
	success := false
	defer func() { a.finishTabRuntimeReconfigure(tab, generation, success) }()
	if !a.tabRuntimeGenerationCurrent(tab, generation) {
		return fmt.Errorf("conversation settings changed while saving effort; try again")
	}
	if err := a.validateTabReplacement(tab, state); err != nil {
		return err
	}
	entry, err := a.currentProviderEntryForTab(tab.ID)
	if err != nil {
		return err
	}
	effort, err := config.NormalizeEffort(entry, level)
	if err != nil {
		return err
	}
	var carried []provider.Message
	prevPath := ""
	oldCtrl := tab.Ctrl
	if oldCtrl != nil {
		prevPath = oldCtrl.SessionPath()
		_ = oldCtrl.Snapshot()
		carried = oldCtrl.History()
	}
	built, err := a.prepareTabController(tab, boot.Options{
		Model:          tab.model,
		EffortOverride: &effort,
	})
	if err != nil {
		return err
	}
	newCtrl := built.ctrl
	path := agent.ContinueSessionPath(prevPath, newCtrl.SessionDir(), newCtrl.Label())
	resumeWithControllerSystem(newCtrl, carried, path, oldCtrl)
	a.mu.Lock()
	if current := a.tabs[tab.ID]; current != tab || tab.runtimeGeneration != generation {
		closed := current != tab
		a.mu.Unlock()
		newCtrl.Close()
		if closed {
			return fmt.Errorf("conversation closed while changing effort")
		}
		return fmt.Errorf("conversation settings changed while saving effort; try again")
	}
	if err := state.validateLocked(tab); err != nil {
		a.mu.Unlock()
		newCtrl.Close()
		return err
	}
	oldEffort, oldLabel, oldStartupErr, oldReady, oldPrefs := tab.effort, tab.Label, tab.StartupErr, tab.Ready, a.recentPrefs
	tab.Ctrl = newCtrl
	tab.effort = &effort
	tab.Label = newCtrl.Label()
	tab.StartupErr = ""
	tab.Ready = true
	a.rememberConversationPrefsLocked(tab)
	if err := a.saveTabsLocked(); err != nil {
		tab.Ctrl, tab.effort, tab.Label, tab.StartupErr, tab.Ready, a.recentPrefs = oldCtrl, oldEffort, oldLabel, oldStartupErr, oldReady, oldPrefs
		a.mu.Unlock()
		newCtrl.Close()
		return fmt.Errorf("save conversation effort: %w", err)
	}
	built.installLocked(tab)
	tab.persistInstalledPathLocked(path)
	a.mu.Unlock()
	if oldCtrl != nil {
		oldCtrl.Close()
	}
	success = true
	return nil
}

func (a *App) applyProviderEffortConfig(entry *config.ProviderEntry, effort string) error {
	return a.applyConfigChange(func(cfg *config.Config) error {
		if _, ok := cfg.Provider(entry.Name); !ok {
			if err := cfg.UpsertProvider(*entry); err != nil {
				return err
			}
		}
		if entry.Kind == "anthropic" && effort != "" && entry.Thinking == "" {
			if err := cfg.SetProviderThinking(entry.Name, "adaptive"); err != nil {
				return err
			}
		}
		for _, name := range providerEffortTargetNames(cfg, entry) {
			if err := cfg.SetProviderEffort(name, effort); err != nil {
				return err
			}
		}
		return nil
	})
}

func providerEffortTargetNames(cfg *config.Config, entry *config.ProviderEntry) []string {
	if cfg == nil || entry == nil {
		return nil
	}
	out := []string{entry.Name}
	seen := map[string]bool{entry.Name: true}
	kind := officialProviderKindFromEntry(*entry)
	if kind == "" {
		return out
	}
	var family []string
	switch kind {
	case "deepseek":
		family = []string{"deepseek", "deepseek-flash", "deepseek-pro"}
	case "mimo-token-plan":
		family = []string{"mimo-token-plan", "mimo-pro", "mimo-flash"}
	case "mimo-api":
		family = []string{"mimo-api"}
	}
	for _, name := range family {
		if seen[name] {
			continue
		}
		p, ok := cfg.Provider(name)
		if !ok || officialProviderKindFromEntry(*p) != kind {
			continue
		}
		seen[name] = true
		out = append(out, name)
	}
	return out
}

// DirEntry is one entry in the "@" file-reference menu.
type DirEntry struct {
	Name  string `json:"name"`
	IsDir bool   `json:"isDir"`
}

// FilePreview is a bounded, read-only file payload for the workspace side panel.
type FilePreview struct {
	Path      string `json:"path"`
	Body      string `json:"body"`
	Size      int64  `json:"size"`
	Truncated bool   `json:"truncated"`
	Binary    bool   `json:"binary"`
	Kind      string `json:"kind,omitempty"`
	Mime      string `json:"mime,omitempty"`
	URL       string `json:"url,omitempty"`
	Err       string `json:"err,omitempty"`
}

type WorkspaceChangeView struct {
	Path         string   `json:"path"`
	OldPath      string   `json:"oldPath,omitempty"`
	Sources      []string `json:"sources"`
	GitStatus    string   `json:"gitStatus,omitempty"`
	Turns        []int    `json:"turns,omitempty"`
	LatestPrompt string   `json:"latestPrompt,omitempty"`
	LatestTime   int64    `json:"latestTime,omitempty"`
}

type WorkspaceChangesView struct {
	Files        []WorkspaceChangeView `json:"files"`
	GitAvailable bool                  `json:"gitAvailable"`
	GitErr       string                `json:"gitErr,omitempty"`
	GitBranch    string                `json:"gitBranch,omitempty"`
}

// workspaceNoiseNames are local cache/vendor entries hidden from the file tree
// and "@" menu regardless of where they appear.
var workspaceNoiseNames = map[string]bool{
	".codex":       true,
	".codegraph":   true,
	".DS_Store":    true,
	".git":         true,
	".npm":         true,
	".pnpm-store":  true,
	"node_modules": true,
	"Thumbs.db":    true,
}

var workspaceNoiseDirs = map[string]bool{
	"bin":                      true,
	"desktop/build":            true,
	"desktop/frontend/dist":    true,
	"desktop/frontend/wailsjs": true,
	"dist":                     true,
	"npm/.stage":               true,
	"site/.astro":              true,
	"site/dist":                true,
	"stage":                    true,
	"tmp":                      true,
}

const filePreviewLimit = 256 * 1024
const fileRefSearchLimit = 20

var previewMediaMIMEs = map[string]string{
	".bmp":  "image/bmp",
	".gif":  "image/gif",
	".jpeg": "image/jpeg",
	".jpg":  "image/jpeg",
	".pdf":  "application/pdf",
	".png":  "image/png",
	".svg":  "image/svg+xml",
	".webp": "image/webp",
}

func trimUTF8PartialSuffix(data []byte) []byte {
	if utf8.Valid(data) {
		return data
	}
	for i := len(data) - 1; i >= 0 && len(data)-i <= utf8.UTFMax; i-- {
		if !utf8.RuneStart(data[i]) {
			continue
		}
		if !utf8.Valid(data[:i]) || utf8.FullRune(data[i:]) {
			return data
		}
		return data[:i]
	}
	return data
}

func previewMediaKind(path string) (kind string, mime string) {
	mime = previewMediaMIMEs[strings.ToLower(filepath.Ext(path))]
	if mime == "" {
		return "", ""
	}
	if strings.HasPrefix(mime, "image/") {
		return "image", mime
	}
	if mime == "application/pdf" {
		return "pdf", mime
	}
	return "", ""
}

func workspaceEntryRel(rel, name string) string {
	rel = strings.Trim(filepath.ToSlash(rel), "/")
	if rel == "" || rel == "." {
		return name
	}
	return rel + "/" + name
}

func skipWorkspaceEntry(rel, name string, isDir bool) bool {
	if workspaceNoiseNames[name] {
		return true
	}
	return isDir && workspaceNoiseDirs[workspaceEntryRel(rel, name)]
}

func (a *App) activeWorkspaceBase() (string, error) {
	root := a.activeWorkspaceRoot()
	if strings.TrimSpace(root) == "" || root == "." {
		return os.Getwd()
	}
	if abs, err := filepath.Abs(root); err == nil {
		root = abs
	}
	return filepath.Clean(root), nil
}

func (a *App) workspacePath(rel string) (string, bool, error) {
	base, err := a.activeWorkspaceBase()
	if err != nil {
		return "", false, err
	}
	return workspacePathForBase(base, rel)
}

func workspacePath(rel string) (string, bool, error) {
	base, err := os.Getwd()
	if err != nil {
		return "", false, err
	}
	return workspacePathForBase(base, rel)
}

func workspacePathForBase(base, rel string) (string, bool, error) {
	base = filepath.Clean(base)
	if rel == "" {
		return "", false, os.ErrInvalid
	}
	path := rel
	if !filepath.IsAbs(path) {
		path = filepath.Join(base, rel)
	}
	path = filepath.Clean(path)
	r, err := filepath.Rel(base, path)
	if err != nil {
		return "", false, err
	}
	if r == ".." || strings.HasPrefix(r, ".."+string(os.PathSeparator)) {
		return "", false, os.ErrPermission
	}
	return path, true, nil
}

// ListDir lists one directory level (directories first, then files, each
// alphabetical) for the "@" file-reference menu. rel resolves against the active
// tab workspace. The menu navigates one level at a time, never recursively —
// bounded for huge trees.
func (a *App) ListDir(rel string) []DirEntry {
	base, err := a.activeWorkspaceBase()
	if err != nil {
		return []DirEntry{}
	}
	dir := base
	if rel != "" {
		path, ok, err := workspacePathForBase(base, rel)
		if err != nil || !ok {
			return []DirEntry{}
		}
		dir = path
	}
	es, err := os.ReadDir(dir)
	if err != nil {
		return []DirEntry{}
	}
	dirs, files := []DirEntry{}, []DirEntry{}
	for _, e := range es {
		name := e.Name()
		if skipWorkspaceEntry(rel, name, e.IsDir()) {
			continue
		}
		if e.IsDir() {
			dirs = append(dirs, DirEntry{Name: name, IsDir: true})
			continue
		}
		info, err := e.Info()
		if err != nil || !info.Mode().IsRegular() {
			continue
		}
		files = append(files, DirEntry{Name: name, IsDir: false})
	}
	sort.Slice(dirs, func(i, j int) bool { return strings.ToLower(dirs[i].Name) < strings.ToLower(dirs[j].Name) })
	sort.Slice(files, func(i, j int) bool { return strings.ToLower(files[i].Name) < strings.ToLower(files[j].Name) })
	return append(dirs, files...)
}

// SearchFileRefs finds workspace files by basename for bare "@token" completion.
func (a *App) SearchFileRefs(query string) []DirEntry {
	base, err := a.activeWorkspaceBase()
	if err != nil {
		return nil
	}
	results := fileref.Search(base, query, fileRefSearchLimit)
	out := make([]DirEntry, 0, len(results))
	for _, r := range results {
		out = append(out, DirEntry{Name: r.Path, IsDir: r.IsDir})
	}
	return out
}

// ReadFile returns a small text preview for a file under the current workspace.
func (a *App) ReadFile(rel string) FilePreview {
	out := FilePreview{Path: rel}
	path, ok, err := a.workspacePath(rel)
	if err != nil || !ok {
		out.Err = "invalid path"
		return out
	}
	info, err := os.Stat(path)
	if err != nil {
		out.Err = err.Error()
		return out
	}
	if info.IsDir() {
		out.Err = "path is a directory"
		return out
	}
	if !info.Mode().IsRegular() {
		out.Err = "path is not a regular file"
		return out
	}
	out.Size = info.Size()
	if kind, mime := previewMediaKind(path); kind != "" {
		token := a.ensureMediaTokenStore().create(path, info.Name(), mime, kind, info.Size(), info.ModTime())
		out.Kind = kind
		out.Mime = mime
		out.URL = "/__orca_workspace_media/" + token + "/" + url.PathEscape(info.Name())
		return out
	}
	f, err := os.Open(path)
	if err != nil {
		out.Err = err.Error()
		return out
	}
	defer f.Close()

	buf := make([]byte, filePreviewLimit+1)
	n, err := f.Read(buf)
	if err != nil && err != io.EOF {
		out.Err = err.Error()
		return out
	}
	data := buf[:n]
	if len(data) > filePreviewLimit {
		data = data[:filePreviewLimit]
		out.Truncated = true
	}

	// Check for BOM first (just the first 2-3 bytes — always complete
	// even at a truncation boundary). BOM-prefixed files skip the NUL
	// check since UTF-16 normally contains 0x00 for ASCII characters.
	bomKind := fileenc.DetectQuick(data)
	if bomKind != fileenc.UTF8 {
		enc, _ := fileenc.Detect(data)
		if enc == fileenc.LossyUTF8 {
			out.Binary = true
			return out
		}
		decoded := fileenc.Decode(data, enc)
		out.Body = string(decoded)
		return out
	}

	// No BOM — NUL in raw bytes is a binary signal.
	if bytes.Contains(data, []byte{0}) {
		out.Binary = true
		return out
	}

	// Trim any partial multi-byte rune at the truncation boundary BEFORE
	// encoding detection. Without this, a large UTF-8 file truncated
	// mid-character would fail utf8.Valid and be misdetected as GB18030
	// or LossyUTF8, producing mojibake or a false binary classification.
	if out.Truncated {
		data = trimUTF8PartialSuffix(data)
	}
	enc, _ := fileenc.Detect(data)
	if enc == fileenc.LossyUTF8 {
		out.Binary = true
		return out
	}
	out.Body = string(fileenc.Decode(data, enc))
	return out
}

// OpenWorkspacePath opens ordinary documents and only locates other safe entries.
func (a *App) OpenWorkspacePath(tabID, rel string) error {
	return dispatchWorkspaceDelivery(rel, a.deliveryForTab(tabID), openWorkspacePath, revealWorkspaceDelivery)
}

// RevealWorkspacePath shows a workspace file in the native file manager.
func (a *App) RevealWorkspacePath(tabID, rel string) error {
	return dispatchWorkspaceDelivery(rel, a.deliveryForTab(tabID), nil, revealWorkspaceDelivery)
}

// RevealPath shows an arbitrary absolute path in the native file manager.
func (a *App) RevealPath(path string) error {
	path = strings.TrimSpace(path)
	if path == "" {
		return os.ErrInvalid
	}
	if abs, err := filepath.Abs(path); err == nil {
		path = abs
	}
	return revealPath(path)
}

// OpenPath is for explicit native file actions, not links in generated text.
func (a *App) OpenPath(path string) error {
	path = strings.TrimSpace(path)
	if path == "" {
		return os.ErrInvalid
	}
	if abs, err := filepath.Abs(path); err == nil {
		path = abs
	}
	return openExplicitPath(path)
}

// OpenPathWith shows the platform's "open with" chooser for a file.
func (a *App) OpenPathWith(path string) error {
	path = strings.TrimSpace(path)
	if path == "" {
		return os.ErrInvalid
	}
	if abs, err := filepath.Abs(path); err == nil {
		path = abs
	}
	switch goruntime.GOOS {
	case "windows":
		return exec.Command("rundll32.exe", "shell32.dll,OpenAs_RunDLL", path).Start()
	case "darwin":
		return exec.Command("open", "-R", path).Start()
	default:
		return exec.Command("xdg-open", filepath.Dir(path)).Start()
	}
}

func openExplicitPath(path string) error {
	switch goruntime.GOOS {
	case "darwin":
		return exec.Command("open", path).Start()
	case "windows":
		return exec.Command("cmd", "/c", "start", "", path).Start()
	default:
		return exec.Command("xdg-open", path).Start()
	}
}

func revealPath(path string) error {
	switch goruntime.GOOS {
	case "darwin":
		return exec.Command("open", "-R", path).Start()
	case "windows":
		return exec.Command("explorer", "/select,", path).Start()
	default:
		dir := path
		if info, err := os.Stat(path); err == nil && !info.IsDir() {
			dir = filepath.Dir(path)
		}
		return exec.Command("xdg-open", dir).Start()
	}
}

func (a *App) notice(text string) {
	a.noticeForTab("", text)
}

func (a *App) noticeForTab(tabID, text string) {
	tab := a.tabByID(tabID)
	if tab != nil && tab.sink != nil {
		tab.sink.Emit(event.Event{Kind: event.Notice, Level: event.LevelInfo, Text: text})
	}
}

func (a *App) runEffortCommand(input string) {
	a.runEffortCommandForTab("", input)
}

func (a *App) runEffortCommandForTab(tabID, input string) {
	entry, err := a.currentProviderEntryForTab(tabID)
	if err != nil {
		a.noticeForTab(tabID, "effort: "+err.Error())
		return
	}
	cap := config.EffortCapabilityForEntry(entry)
	if !cap.Supported {
		a.noticeForTab(tabID, fmt.Sprintf("effort is not configurable for %s", entry.Name))
		return
	}
	args := strings.Fields(input)
	if len(args) < 2 {
		a.noticeForTab(tabID, fmt.Sprintf("effort for %s: %s (default: %s; options: %s)", entry.Name, config.EffortDisplay(entry), cap.Default, strings.Join(cap.Levels, "|")))
		return
	}
	if len(args) > 2 {
		a.noticeForTab(tabID, "usage: /effort "+strings.Join(cap.Levels, "|"))
		return
	}
	effort, err := config.NormalizeEffort(entry, args[1])
	if err != nil {
		a.noticeForTab(tabID, err.Error())
		return
	}
	if err := a.SetEffortForTab(tabID, args[1]); err != nil {
		a.noticeForTab(tabID, "effort: "+err.Error())
		return
	}
	display := effort
	if display == "" {
		display = "auto"
	}
	a.noticeForTab(tabID, fmt.Sprintf("effort for %s set to %s", entry.Name, display))
}

func (a *App) currentProviderEntry() (*config.ProviderEntry, error) {
	return a.currentProviderEntryForTab("")
}

func (a *App) currentProviderEntryForTab(tabID string) (*config.ProviderEntry, error) {
	entry, _, err := a.providerEffortForTab(tabID)
	return entry, err
}

func (a *App) providerEffortForTab(tabID string) (*config.ProviderEntry, string, error) {
	a.mu.RLock()
	ref := ""
	workspaceRoot := ""
	effortOverride := (*string)(nil)
	if tab := a.tabByIDLocked(tabID); tab != nil {
		ref = tab.model
		workspaceRoot = tab.WorkspaceRoot
		effortOverride = cloneStringPtr(tab.effort)
	}
	a.mu.RUnlock()
	cfg, err := config.LoadForRoot(workspaceRoot)
	if err != nil {
		return nil, "", err
	}
	if strings.TrimSpace(ref) == "" {
		ref = cfg.DefaultModel
	}
	cfg, _ = a.desktopModelCatalog(cfg)
	entry, ok := cfg.ResolveExactModel(ref)
	if !ok {
		return nil, "", boot.ErrUnknownModel
	}
	entry, source := config.CatalogEffortEntry(entry)
	if normalized := compatibleTabEffort(entry, effortOverride); normalized != nil {
		entry.Effort = *normalized
	}
	return entry, source, nil
}

// SavePastedImage stores a browser clipboard image data URL under the active
// tab's workspace .orca/attachments and returns the relative @-reference path.
func (a *App) SavePastedImage(dataURL string) (string, error) {
	return control.SaveImageDataURLAt(a.activeWorkspaceRoot(), dataURL)
}

// SaveClipboardImage reads the native OS clipboard image under the active tab's
// workspace .orca/attachments and returns the relative @-reference path.
func (a *App) SaveClipboardImage() (string, error) {
	return control.SaveClipboardImageAt(a.activeWorkspaceRoot())
}

// ReadClipboardFilePaths returns all file paths currently exposed by the native
// clipboard (CF_HDROP on Windows). WebView clipboard APIs frequently expose
// only the first file from an Explorer multi-selection.
func (a *App) ReadClipboardFilePaths() ([]string, error) {
	return readClipboardFilePaths()
}

// SavePastedFile stores a dropped non-image file (the browser exposes its bytes
// as a data URL but not a real path) under the active tab's workspace
// .orca/attachments and returns the relative @-reference path.
func (a *App) SavePastedFile(name, dataURL string) (string, error) {
	return control.SaveAttachmentDataURLAt(a.activeWorkspaceRoot(), name, dataURL)
}

// PickExportFile opens the native save dialog and returns the selected path. It
// returns "" when the user cancels.
func (a *App) PickExportFile(defaultFilename, mimeType string) (string, error) {
	if a.ctx == nil {
		return "", nil
	}
	defaultFilename = safeExportFilename(defaultFilename)
	ext := strings.ToLower(filepath.Ext(defaultFilename))
	path, err := runtime.SaveFileDialog(a.ctx, runtime.SaveDialogOptions{
		Title:                "Export session",
		DefaultDirectory:     dialogDefaultDirectory(a.activeWorkspaceRoot()),
		DefaultFilename:      defaultFilename,
		CanCreateDirectories: true,
		Filters:              exportFileFilters(mimeType, ext),
	})
	if err != nil || path == "" {
		return "", err
	}
	if ext != "" && filepath.Ext(path) == "" {
		path += ext
	}
	return path, nil
}

// SaveExportFile writes an exported session payload to a path previously picked
// by PickExportFile. An empty path is treated as a cancelled export.
func (a *App) SaveExportFile(path, payload string, base64Encoded bool) error {
	if strings.TrimSpace(path) == "" {
		return nil
	}
	var data []byte
	var err error
	if base64Encoded {
		data, err = base64.StdEncoding.DecodeString(payload)
		if err != nil {
			return fmt.Errorf("decode export payload: %w", err)
		}
	} else {
		data = []byte(payload)
	}
	if err := os.WriteFile(path, data, 0o644); err != nil {
		return err
	}
	return nil
}

func safeExportFilename(name string) string {
	name = strings.TrimSpace(name)
	if name == "" {
		return "orca-session.md"
	}
	return filepath.Base(name)
}

func exportFileFilters(mimeType, ext string) []runtime.FileFilter {
	switch mimeType {
	case "text/markdown":
		return []runtime.FileFilter{{DisplayName: "Markdown (*.md)", Pattern: "*.md"}}
	case "application/json":
		return []runtime.FileFilter{{DisplayName: "JSON (*.json)", Pattern: "*.json"}}
	case "application/pdf":
		return []runtime.FileFilter{{DisplayName: "PDF (*.pdf)", Pattern: "*.pdf"}}
	case "image/png":
		return []runtime.FileFilter{{DisplayName: "PNG image (*.png)", Pattern: "*.png"}}
	}
	if ext != "" {
		return []runtime.FileFilter{{DisplayName: strings.ToUpper(strings.TrimPrefix(ext, ".")) + " files (*" + ext + ")", Pattern: "*" + ext}}
	}
	return []runtime.FileFilter{{DisplayName: "All files (*.*)", Pattern: "*.*"}}
}

// AttachmentDataURL returns a safe data URL for a stored image attachment.
func (a *App) AttachmentDataURL(path string) (string, error) {
	return control.ImageDataURLAt(path, a.activeWorkspaceRoot())
}

// DroppedItem is one OS-dropped file resolved into a composer context entry: an
// in-tree file becomes a workspace @reference (read in place, no copy), while an
// image or out-of-tree file is copied into .orca/attachments.
type DroppedItem struct {
	Kind       string `json:"kind"` // "workspace" | "attachment"
	Path       string `json:"path"`
	IsDir      bool   `json:"isDir,omitempty"`
	PreviewURL string `json:"previewUrl,omitempty"`
}

// AttachDropped turns an absolute path from the native file-drop bridge into a
// composer context entry. Images are stored as attachments so the chip shows a
// thumbnail; other in-workspace files are referenced relatively (no copy); files
// outside the workspace are copied into .orca/attachments.
func (a *App) AttachDropped(path string) (DroppedItem, error) {
	var item DroppedItem
	workspaceRoot := a.activeWorkspaceRoot()
	info, err := os.Lstat(path)
	if err != nil {
		return DroppedItem{}, err
	}
	if isImageExt(path) {
		if rel, saveErr := control.SaveImageFileAt(path, workspaceRoot); saveErr == nil {
			preview, _ := control.ImageDataURLAt(rel, workspaceRoot)
			item = DroppedItem{Kind: "attachment", Path: rel, PreviewURL: preview}
			return item, nil
		}
	}
	if rel, ok := workspaceRelativeIn(path, workspaceRoot); ok {
		item = DroppedItem{Kind: "workspace", Path: rel, IsDir: info.IsDir()}
		return item, nil
	}
	if info.IsDir() {
		return DroppedItem{}, fmt.Errorf("can only attach files from outside the workspace")
	}
	rel, err := control.SaveAttachmentFileAt(path, workspaceRoot)
	if err != nil {
		return DroppedItem{}, err
	}
	return DroppedItem{Kind: "attachment", Path: rel}, nil
}

func isImageExt(path string) bool {
	switch strings.ToLower(filepath.Ext(path)) {
	case ".png", ".jpg", ".jpeg", ".gif", ".webp":
		return true
	}
	return false
}

func workspaceRelativeIn(path, workspaceRoot string) (string, bool) {
	root := workspaceRoot
	if !filepath.IsAbs(root) {
		abs, err := filepath.Abs(root)
		if err != nil {
			return "", false
		}
		root = abs
	}
	rel, err := filepath.Rel(root, path)
	if err != nil {
		return "", false
	}
	if rel == ".." || strings.HasPrefix(rel, ".."+string(filepath.Separator)) || filepath.IsAbs(rel) {
		return "", false
	}
	return filepath.ToSlash(rel), true
}

// --- memory panel (frontend ⇄ controller) ---

// MemoryDoc is one loaded doc-memory file for the panel: path, scope, and body.
type MemoryDoc struct {
	Path  string `json:"path"`
	Scope string `json:"scope"`
	Body  string `json:"body"`
}

// MemoryFact is one saved auto-memory, surfaced read-only in the panel.
type MemoryFact struct {
	Name           string  `json:"name"`
	Title          string  `json:"title,omitempty"`
	Description    string  `json:"description"`
	Type           string  `json:"type"`
	Body           string  `json:"body"`
	Profile        string  `json:"profile"`
	Source         string  `json:"source,omitempty"`
	CreatedAt      string  `json:"createdAt,omitempty"`
	UpdatedAt      string  `json:"updatedAt,omitempty"`
	Confidence     float64 `json:"confidence,omitempty"`
	LastEvidenceAt string  `json:"lastEvidenceAt,omitempty"`
}

// MemoryScope is one writable quick-add target (scope id + the file it writes to).
type MemoryScope struct {
	Scope string `json:"scope"`
	Path  string `json:"path"`
}

// MemoryView is the whole memory panel payload: hierarchical docs, saved facts,
// and the writable scopes for the quick-add selector.
type MemoryView struct {
	Docs      []MemoryDoc   `json:"docs"`
	Facts     []MemoryFact  `json:"facts"`
	Scopes    []MemoryScope `json:"scopes"`
	StoreDir  string        `json:"storeDir"`
	Available bool          `json:"available"`
}

// writableScopes are the quick-add targets the panel offers, broad → specific.
var writableScopes = []memory.Scope{memory.ScopeUser, memory.ScopeProject, memory.ScopeLocal}

// Memory returns the loaded memory for the panel: the ORCA.md hierarchy, the
// saved auto-memories, and the writable scopes. Read-only; mutations go through
// Remember / SaveDoc.
func (a *App) Memory() MemoryView {
	// Always return non-nil slices: a nil Go slice marshals to JSON `null`, which
	// would crash the panel's `view.facts.length` / `.map`.
	view := MemoryView{Docs: []MemoryDoc{}, Facts: []MemoryFact{}, Scopes: []MemoryScope{}}
	a.mu.RLock()
	ctrl := a.activeCtrlLocked()
	a.mu.RUnlock()
	if ctrl == nil {
		return view
	}
	set := ctrl.Memory()
	if set == nil {
		return view
	}
	view.StoreDir = set.Store.Dir
	view.Available = true
	for _, d := range set.Docs {
		view.Docs = append(view.Docs, MemoryDoc{Path: d.Path, Scope: string(d.Scope), Body: d.Body})
	}
	for _, pf := range set.ListProfiled() {
		f := pf.Memory
		view.Facts = append(view.Facts, MemoryFact{
			Name: f.Name, Title: f.Title, Description: f.Description, Type: string(f.Type), Body: f.Body, Profile: pf.Profile,
			Source: f.Source, CreatedAt: f.CreatedAt, UpdatedAt: f.UpdatedAt, Confidence: f.Confidence, LastEvidenceAt: f.LastEvidenceAt,
		})
	}
	for _, sc := range writableScopes {
		if p := set.DocPath(sc); p != "" { // user scope yields "" when no config dir
			view.Scopes = append(view.Scopes, MemoryScope{Scope: string(sc), Path: p})
		}
	}
	return view
}

// Remember quick-adds a one-line note to the doc-memory file for scope — the
// panel's explicit "remember" action, equivalent to typing "/remember <note>".
// An unknown scope falls back to project. Returns the file written.
func (a *App) Remember(scope, note string) (string, error) {
	a.mu.RLock()
	ctrl := a.activeCtrlLocked()
	a.mu.RUnlock()
	if ctrl == nil {
		return "", nil
	}
	return ctrl.QuickAdd(parseScope(scope), note)
}

// Forget deletes a saved auto-memory by name — the panel's delete action for a
// fact the model owns. A no-op when no controller is attached.
func (a *App) Forget(name string) error {
	a.mu.RLock()
	ctrl := a.activeCtrlLocked()
	a.mu.RUnlock()
	if ctrl == nil {
		return nil
	}
	return ctrl.ForgetMemory(name)
}

// SaveDoc overwrites a memory doc with the panel editor's contents. The controller
// validates path against the recognized memory files. Returns the file written.
func (a *App) SaveDoc(path, body string) (string, error) {
	a.mu.RLock()
	ctrl := a.activeCtrlLocked()
	a.mu.RUnlock()
	if ctrl == nil {
		return "", nil
	}
	return ctrl.SaveDoc(path, body)
}

// parseScope maps a frontend scope id to a memory.Scope, defaulting to project.
func parseScope(s string) memory.Scope {
	switch memory.Scope(s) {
	case memory.ScopeUser:
		return memory.ScopeUser
	case memory.ScopeLocal:
		return memory.ScopeLocal
	default:
		return memory.ScopeProject
	}
}

// NativeConfirmRequest is the payload for ConfirmAction — a native OS confirmation
// dialog that replaces web-style confirm() for destructive or important actions.
type NativeConfirmRequest struct {
	Title        string `json:"title"`
	Message      string `json:"message"`
	Detail       string `json:"detail"`
	ConfirmLabel string `json:"confirmLabel"`
	CancelLabel  string `json:"cancelLabel"`
	Destructive  bool   `json:"destructive"`
}

// ConfirmAction shows a native confirmation dialog and returns true when the user
// clicks the confirm button. For destructive actions the dialog type is Warning so
// the platform can apply its danger styling (red tint on macOS, etc.).
func (a *App) ConfirmAction(req NativeConfirmRequest) (bool, error) {
	if a.ctx == nil {
		return false, nil
	}
	dialogType := runtime.QuestionDialog
	if req.Destructive {
		dialogType = runtime.WarningDialog
	}
	confirm := req.ConfirmLabel
	if confirm == "" {
		confirm = "OK"
	}
	cancel := req.CancelLabel
	if cancel == "" {
		cancel = "Cancel"
	}
	title := req.Title
	if title == "" {
		title = req.Message
	}
	body := req.Message
	if req.Detail != "" {
		if body != "" {
			body += "\n\n" + req.Detail
		} else {
			body = req.Detail
		}
	}
	defaultBtn := confirm
	if req.Destructive {
		// On destructive actions, make cancel the default so Enter / Space
		// does NOT accidentally confirm. ESC always maps to CancelButton.
		defaultBtn = cancel
	}
	result, err := runtime.MessageDialog(a.ctx, runtime.MessageDialogOptions{
		Type:          dialogType,
		Title:         title,
		Message:       body,
		Buttons:       []string{confirm, cancel},
		DefaultButton: defaultBtn,
		CancelButton:  cancel,
	})
	if err != nil {
		return false, err
	}
	return result == confirm, nil
}

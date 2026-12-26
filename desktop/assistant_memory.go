package main

import (
	"context"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"sync"
	"time"

	"github.com/nanbo0ne/O.R.C.A-for-Windows/internal/agent"
	"github.com/nanbo0ne/O.R.C.A-for-Windows/internal/boot"
	"github.com/nanbo0ne/O.R.C.A-for-Windows/internal/config"
	"github.com/nanbo0ne/O.R.C.A-for-Windows/internal/control"
	"github.com/nanbo0ne/O.R.C.A-for-Windows/internal/fileutil"
	"github.com/nanbo0ne/O.R.C.A-for-Windows/internal/memory"
	"github.com/nanbo0ne/O.R.C.A-for-Windows/internal/netclient"
	"github.com/nanbo0ne/O.R.C.A-for-Windows/internal/provider"
)

type AssistantMemorySettings struct {
	AssistantAutoMemoryEnabled   bool `json:"assistantAutoMemoryEnabled"`
	AssistantMemoryRecallEnabled bool `json:"assistantMemoryRecallEnabled"`
}

type assistantMemoryPendingFile struct {
	Items   map[string]assistantMemoryPendingItem `json:"items"`
	loadErr error
}

type assistantMemoryPendingItem struct {
	SessionPath           string `json:"sessionPath"`
	TopicID               string `json:"topicID"`
	WorkspaceRoot         string `json:"workspaceRoot"`
	Model                 string `json:"model,omitempty"`
	SourceID              string `json:"sourceID,omitempty"`
	LastProcessedMessages int    `json:"lastProcessedMessages"`
	LastQueuedMessages    int    `json:"lastQueuedMessages,omitempty"`
	MarkedAt              int64  `json:"markedAt"`
	LastAttemptAt         int64  `json:"lastAttemptAt,omitempty"`
	LastErrorAt           int64  `json:"lastErrorAt,omitempty"`
	RetryCount            int    `json:"retryCount,omitempty"`
	Status                string `json:"status"`
	Error                 string `json:"error,omitempty"`
}

type assistantMemoryCandidate struct {
	SessionPath   string
	TopicID       string
	WorkspaceRoot string
	PromptMode    string
	Model         string
}

type assistantMemoryUpdate struct {
	Action      string  `json:"action"`
	Name        string  `json:"name"`
	Title       string  `json:"title"`
	Description string  `json:"description"`
	Type        string  `json:"type"`
	Body        string  `json:"body"`
	Confidence  float64 `json:"confidence"`
	Reason      string  `json:"reason"`
}

type assistantMemoryResponse struct {
	Action      string                  `json:"action"`
	Name        string                  `json:"name"`
	Title       string                  `json:"title"`
	Description string                  `json:"description"`
	Type        string                  `json:"type"`
	Body        string                  `json:"body"`
	Confidence  float64                 `json:"confidence"`
	Reason      string                  `json:"reason"`
	Memories    []assistantMemoryUpdate `json:"memories"`
}

func (a *App) GetAssistantMemorySettings() (AssistantMemorySettings, error) {
	cfg, _, err := a.loadDesktopUserConfigForEdit()
	if err != nil {
		return AssistantMemorySettings{AssistantMemoryRecallEnabled: true}, err
	}
	return AssistantMemorySettings{
		AssistantAutoMemoryEnabled:   config.UserAllowsAssistantAutoMemory() && cfg.DesktopAssistantAutoMemoryEnabled(),
		AssistantMemoryRecallEnabled: cfg.DesktopAssistantMemoryRecallEnabled(),
	}, nil
}

func (a *App) SetAssistantMemorySettings(settings AssistantMemorySettings) error {
	if err := a.saveAssistantMemorySettings(settings); err != nil {
		return err
	}
	a.mu.RLock()
	tabs := make([]*WorkspaceTab, 0, len(a.tabs))
	for _, tab := range a.tabs {
		tabs = append(tabs, tab)
	}
	a.mu.RUnlock()
	for _, tab := range tabs {
		if tab != nil && usesAssistantMemory(currentTabPromptMode(tab)) && tab.Ctrl != nil {
			tab.Ctrl.SetMemoryReminder(settings.AssistantMemoryRecallEnabled)
		}
	}
	return nil
}

func (a *App) saveAssistantMemorySettings(settings AssistantMemorySettings) error {
	a.assistantMemoryMu.Lock()
	defer a.assistantMemoryMu.Unlock()
	enabling := settings.AssistantAutoMemoryEnabled && !config.UserAllowsAssistantAutoMemory()
	if enabling {
		// A previous opt-out might have been made by editing the user file.
		// Invalidate stale work before persisting permission to run it again.
		if err := a.stopPendingAssistantMemoriesLocked(); err != nil {
			return err
		}
		if err := a.baselineOpenAssistantMemoriesLocked(); err != nil {
			return err
		}
	}
	if err := a.applyConfigOnly(func(c *config.Config) error {
		if err := c.SetDesktopAssistantAutoMemory(settings.AssistantAutoMemoryEnabled); err != nil {
			return err
		}
		return c.SetDesktopAssistantMemoryRecall(settings.AssistantMemoryRecallEnabled)
	}); err != nil {
		return err
	}
	if !settings.AssistantAutoMemoryEnabled {
		return a.stopPendingAssistantMemoriesLocked()
	}
	return nil
}

func (a *App) ClearAssistantMemories() error {
	a.assistantMemoryMu.Lock()
	err := a.stopPendingAssistantMemoriesLocked()
	if err == nil {
		err = memory.ClearAssistantStores(config.MemoryUserDir())
	}
	a.assistantMemoryMu.Unlock()
	if err != nil {
		return err
	}
	a.mu.RLock()
	tabs := make([]*WorkspaceTab, 0, len(a.tabs))
	for _, tab := range a.tabs {
		tabs = append(tabs, tab)
	}
	a.mu.RUnlock()
	for _, tab := range tabs {
		if tab != nil && tab.Ctrl != nil {
			tab.Ctrl.RefreshMemory()
		}
	}
	return nil
}

func assistantMemoryStatePath() string {
	if config.IsolatedProfileEnabled() {
		return filepath.Join(filepath.Dir(config.UserConfigPath()), "assistant-memory-pending.json")
	}
	return filepath.Join(desktopConfigDir(), "assistant-memory-pending.json")
}

// Each app runs at most one memory worker. Keep only a live request's cancel
// handle; never hold the queue mutex across the provider's Stream call.
var assistantMemoryStreams sync.Map // *App -> context.CancelCauseFunc

func (a *App) stopPendingAssistantMemoriesLocked() error {
	if a.assistantMemoryTimer != nil {
		a.assistantMemoryTimer.Stop()
		a.assistantMemoryTimer = nil
	}
	if cancel, ok := assistantMemoryStreams.Load(a); ok {
		cancel.(context.CancelCauseFunc)(errAssistantMemoryNotAuthorized)
	}
	f := loadAssistantMemoryPendingFile()
	if f.loadErr != nil {
		return f.loadErr
	}
	changed := false
	for key, item := range f.Items {
		// Unknown gaps (including time spent opted out) must not be sent
		// when a closed session is next visited, even for a completed task.
		if item.SourceID != "" {
			item.SourceID = ""
			changed = true
		}
		switch item.Status {
		case "pending", "running", "failed":
			item.ignoreQueuedMessages()
			changed = true
		}
		f.Items[key] = item
	}
	if changed {
		return saveAssistantMemoryPendingFile(f)
	}
	return nil
}

// Only snapshot open assistant tabs on explicit opt-in. No history scan is
// needed for dormant tasks: their invalidated source forces a fresh cursor.
func (a *App) baselineOpenAssistantMemoriesLocked() error {
	a.mu.RLock()
	var open []assistantMemoryCandidate
	for _, tab := range a.tabs {
		c := a.assistantMemoryCandidateForTabLocked(tab)
		if usesAssistantMemory(c.PromptMode) && c.SessionPath != "" {
			open = append(open, c)
		}
	}
	a.mu.RUnlock()
	if len(open) == 0 {
		return nil
	}
	f := loadAssistantMemoryPendingFile()
	for _, c := range open {
		key := canonicalTabSessionPath(c.SessionPath)
		item := assistantMemoryPendingItem{
			SessionPath: key, TopicID: c.TopicID, WorkspaceRoot: c.WorkspaceRoot,
			Model: c.Model, Status: "ignored",
		}
		// Pin only local routing metadata before granting permission. A
		// missing source leaves a blank ID, forcing a fresh cursor later.
		if cfg, err := config.LoadForRoot(c.WorkspaceRoot); err == nil {
			if entry, ok := cfg.ResolveExactModel(c.Model); ok {
				_, total, err := assistantMemoryMessagesSince(key, 0)
				if err != nil {
					f.Items[key] = item
					continue
				}
				item.SourceID = assistantMemorySourceID(entry)
				item.LastProcessedMessages, item.LastQueuedMessages = total, total
			}
		}
		f.Items[key] = item
	}
	return saveAssistantMemoryPendingFile(f)
}

func (item *assistantMemoryPendingItem) ignoreQueuedMessages() {
	item.LastProcessedMessages = max(item.LastProcessedMessages, item.LastQueuedMessages)
	item.Status, item.Error = "ignored", ""
}

func loadAssistantMemoryPendingFile() assistantMemoryPendingFile {
	out := assistantMemoryPendingFile{Items: map[string]assistantMemoryPendingItem{}}
	path := assistantMemoryStatePath()
	if err := config.ValidateProfileDataPath(path); err != nil {
		out.loadErr = err
		return out
	}
	b, err := os.ReadFile(path)
	if err != nil {
		if !os.IsNotExist(err) {
			out.loadErr = err
		}
		return out
	}
	out.Items = nil
	if err := json.Unmarshal(b, &out); err != nil || out.Items == nil {
		// A damaged cursor must not cause a resend from message zero.
		out.Items = map[string]assistantMemoryPendingItem{}
		out.loadErr = errors.New("automatic memory queue is unreadable")
	}
	return out
}

func saveAssistantMemoryPendingFile(f assistantMemoryPendingFile) error {
	if f.loadErr != nil {
		return f.loadErr
	}
	if f.Items == nil {
		f.Items = map[string]assistantMemoryPendingItem{}
	}
	path := assistantMemoryStatePath()
	if err := config.ValidateProfileDataPath(path); err != nil {
		return err
	}
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		return err
	}
	b, err := json.MarshalIndent(f, "", "  ")
	if err != nil {
		return err
	}
	tmp, err := os.CreateTemp(filepath.Dir(path), ".assistant-memory-*.tmp")
	if err != nil {
		return err
	}
	defer os.Remove(tmp.Name())
	if _, err := tmp.Write(b); err != nil {
		tmp.Close()
		return err
	}
	if err := tmp.Close(); err != nil {
		return err
	}
	return fileutil.ReplaceFile(tmp.Name(), path)
}

func (a *App) assistantMemoryCandidateForTabLocked(tab *WorkspaceTab) assistantMemoryCandidate {
	if tab == nil {
		return assistantMemoryCandidate{}
	}
	path := strings.TrimSpace(tab.SessionPath)
	if path == "" && tab.Ctrl != nil {
		path = strings.TrimSpace(tab.Ctrl.SessionPath())
	}
	return assistantMemoryCandidate{
		SessionPath:   path,
		TopicID:       strings.TrimSpace(tab.TopicID),
		WorkspaceRoot: strings.TrimSpace(tab.WorkspaceRoot),
		PromptMode:    currentTabPromptMode(tab),
		Model:         strings.TrimSpace(tab.model),
	}
}

func (a *App) markAssistantMemoryPendingForCandidate(c assistantMemoryCandidate, runNow bool) {
	if !assistantMemoryFeatureAvailable(c.WorkspaceRoot) {
		return
	}
	if !usesAssistantMemory(c.PromptMode) || strings.TrimSpace(c.SessionPath) == "" {
		return
	}
	model := strings.TrimSpace(c.Model)
	entry, err := assistantMemoryProvider(c.WorkspaceRoot, model)
	if err != nil {
		return
	}
	sourceID := assistantMemorySourceID(entry)
	_, totalMessages, err := assistantMemoryMessagesSince(c.SessionPath, 0)
	if err != nil || totalMessages == 0 {
		return
	}
	a.assistantMemoryMu.Lock()
	if !config.UserAllowsAssistantAutoMemory() {
		a.assistantMemoryMu.Unlock()
		return
	}
	f := loadAssistantMemoryPendingFile()
	if f.loadErr != nil {
		a.assistantMemoryMu.Unlock()
		return
	}
	key := canonicalTabSessionPath(c.SessionPath)
	item, exists := f.Items[key]
	if exists && (item.SourceID != sourceID || item.WorkspaceRoot != c.WorkspaceRoot || item.TopicID != c.TopicID) {
		// No per-message source attribution exists. Start the new source after
		// this snapshot rather than handing it earlier, possibly mixed history.
		item = assistantMemoryPendingItem{LastProcessedMessages: totalMessages}
	}
	if item.LastProcessedMessages < 0 {
		item.LastProcessedMessages = 0
	}
	if item.Status == "running" && totalMessages == item.LastQueuedMessages {
		a.assistantMemoryMu.Unlock()
		return
	}
	if (item.Status == "failed" || item.Status == "ignored") && totalMessages <= item.LastQueuedMessages {
		status := item.Status
		f.Items[key] = item
		_ = saveAssistantMemoryPendingFile(f)
		a.assistantMemoryMu.Unlock()
		if runNow && status == "failed" {
			a.schedulePendingAssistantMemories()
		}
		return
	}
	item.SessionPath = key
	item.TopicID = c.TopicID
	item.WorkspaceRoot = c.WorkspaceRoot
	item.Model = model
	item.SourceID = sourceID
	item.LastQueuedMessages = totalMessages
	item.MarkedAt = max(time.Now().UnixMilli(), item.MarkedAt+1)
	item.Status = "pending"
	if totalMessages <= item.LastProcessedMessages {
		item.Status = "done"
	}
	item.LastAttemptAt = 0
	item.LastErrorAt = 0
	item.RetryCount = 0
	item.Error = ""
	f.Items[key] = item
	err = saveAssistantMemoryPendingFile(f)
	a.assistantMemoryMu.Unlock()
	if err == nil && runNow && item.Status == "pending" {
		a.schedulePendingAssistantMemories()
	}
}

func (a *App) markActiveAssistantMemoryPending(runNow bool) {
	a.mu.RLock()
	c := a.assistantMemoryCandidateForTabLocked(a.activeTabLocked())
	a.mu.RUnlock()
	a.markAssistantMemoryPendingForCandidate(c, runNow)
}

const assistantMemoryIdleDelay = 8 * time.Second

func (a *App) schedulePendingAssistantMemories() {
	if !assistantMemoryFeatureAvailable("") {
		return
	}
	a.assistantMemoryMu.Lock()
	if !config.UserAllowsAssistantAutoMemory() {
		a.assistantMemoryMu.Unlock()
		return
	}
	if a.assistantMemoryTimer != nil {
		a.assistantMemoryTimer.Stop()
	}
	a.assistantMemoryTimer = time.AfterFunc(assistantMemoryIdleDelay, func() {
		a.startPendingAssistantMemoriesIfIdle()
	})
	a.assistantMemoryMu.Unlock()
}

func (a *App) startPendingAssistantMemoriesIfIdle() {
	if !assistantMemoryFeatureAvailable("") || !config.UserAllowsAssistantAutoMemory() {
		return
	}
	a.assistantMemoryMu.Lock()
	if a.assistantMemoryWorkerRunning {
		a.assistantMemoryMu.Unlock()
		return
	}
	if a.anyTabRunning() {
		a.assistantMemoryMu.Unlock()
		a.schedulePendingAssistantMemories()
		return
	}
	a.assistantMemoryWorkerRunning = true
	a.assistantMemoryMu.Unlock()
	go func() {
		shouldReschedule := false
		defer func() {
			a.assistantMemoryMu.Lock()
			a.assistantMemoryWorkerRunning = false
			a.assistantMemoryMu.Unlock()
			if (shouldReschedule && config.UserAllowsAssistantAutoMemory()) || a.hasRunnableAssistantMemoryPending() {
				a.schedulePendingAssistantMemories()
			}
		}()
		shouldReschedule = a.processPendingAssistantMemories()
	}()
}

func (a *App) anyTabRunning() bool {
	a.mu.RLock()
	for _, tab := range a.tabs {
		if tab != nil && tab.Ctrl != nil && tab.Ctrl.Running() {
			a.mu.RUnlock()
			return true
		}
	}
	gw := a.botGateway
	a.mu.RUnlock()
	return gw != nil && gw.ActiveCount() > 0
}

func (a *App) hasRunnableAssistantMemoryPending() bool {
	a.assistantMemoryMu.Lock()
	defer a.assistantMemoryMu.Unlock()
	if !config.UserAllowsAssistantAutoMemory() {
		return false
	}
	f := loadAssistantMemoryPendingFile()
	now := time.Now()
	for _, item := range f.Items {
		if item.runnable(now) {
			return true
		}
	}
	return false
}

func (a *App) processPendingAssistantMemories() bool {
	done, err := a.beginAppWork()
	if err != nil {
		return true
	}
	defer done()
	for {
		if a.anyTabRunning() {
			return true
		}
		key, item, ok := a.claimNextAssistantMemoryPending()
		if !ok {
			return false
		}
		err := a.processAssistantMemoryItem(&item)
		a.finishAssistantMemoryPending(key, item, err)
	}
}

func (a *App) claimNextAssistantMemoryPending() (string, assistantMemoryPendingItem, bool) {
	a.assistantMemoryMu.Lock()
	defer a.assistantMemoryMu.Unlock()
	if !config.UserAllowsAssistantAutoMemory() {
		return "", assistantMemoryPendingItem{}, false
	}
	f := loadAssistantMemoryPendingFile()
	now := time.Now()
	for key, item := range f.Items {
		if !item.runnable(now) {
			continue
		}
		item.Status = "running"
		item.LastAttemptAt = now.UnixMilli()
		item.Error = ""
		f.Items[key] = item
		if err := saveAssistantMemoryPendingFile(f); err != nil {
			return "", assistantMemoryPendingItem{}, false
		}
		return key, item, true
	}
	return "", assistantMemoryPendingItem{}, false
}

func (item assistantMemoryPendingItem) runnable(now time.Time) bool {
	if item.Status != "pending" && !(item.Status == "failed" && assistantMemoryShouldRetry(item, now)) {
		return false
	}
	_, err := item.currentProvider()
	return err == nil
}

func (a *App) finishAssistantMemoryPending(key string, item assistantMemoryPendingItem, err error) {
	a.assistantMemoryMu.Lock()
	defer a.assistantMemoryMu.Unlock()
	f := loadAssistantMemoryPendingFile()
	current, exists := f.Items[key]
	if !exists || current.Status == "ignored" || current.SourceID != item.SourceID ||
		current.WorkspaceRoot != item.WorkspaceRoot || current.TopicID != item.TopicID {
		return
	}
	// If a newer tab switch marked the same session while generation was running,
	// keep its pending state so the new messages are processed by a later pass.
	if current.Status == "pending" && current.MarkedAt > item.MarkedAt {
		if item.LastProcessedMessages > current.LastProcessedMessages {
			current.LastProcessedMessages = item.LastProcessedMessages
			f.Items[key] = current
			_ = saveAssistantMemoryPendingFile(f)
		}
		return
	}
	if errors.Is(err, errAssistantMemoryNotAuthorized) {
		item.ignoreQueuedMessages()
	} else if err != nil {
		item.Status = "failed"
		item.Error = err.Error()
		item.RetryCount++
		item.LastErrorAt = time.Now().UnixMilli()
		if item.RetryCount >= assistantMemoryMaxRetries {
			item.Status = "ignored"
		}
	} else {
		item.Status = "done"
		item.Error = ""
		item.RetryCount = 0
		item.LastErrorAt = 0
	}
	f.Items[key] = item
	_ = saveAssistantMemoryPendingFile(f)
}

const assistantMemoryMaxRetries = 5

func assistantMemoryRetryDelay(retryCount int) time.Duration {
	if retryCount <= 0 {
		return 0
	}
	delays := []time.Duration{
		10 * time.Minute,
		time.Hour,
		6 * time.Hour,
		24 * time.Hour,
		24 * time.Hour,
	}
	if retryCount > len(delays) {
		return delays[len(delays)-1]
	}
	return delays[retryCount-1]
}

func assistantMemoryShouldRetry(item assistantMemoryPendingItem, now time.Time) bool {
	if item.RetryCount >= assistantMemoryMaxRetries {
		return false
	}
	if item.LastErrorAt <= 0 {
		return true
	}
	return now.UnixMilli()-item.LastErrorAt >= assistantMemoryRetryDelay(item.RetryCount).Milliseconds()
}

func (a *App) processAssistantMemoryItem(item *assistantMemoryPendingItem) error {
	sessionPath := strings.TrimSpace(item.SessionPath)
	if sessionPath == "" {
		return nil
	}
	if _, err := item.currentProvider(); err != nil {
		return err
	}
	msgs, total, err := assistantMemoryMessagesSince(sessionPath, item.LastProcessedMessages)
	if err != nil {
		return err
	}
	// Never include messages appended after this task was queued.
	total = min(total, item.LastQueuedMessages)
	msgs = msgs[:min(len(msgs), max(0, total-item.LastProcessedMessages))]
	if len(msgs) == 0 {
		item.LastProcessedMessages = total
		return nil
	}
	updates, err := a.generateAssistantMemoryUpdates(*item, msgs)
	if err != nil {
		return err
	}
	// Order the final check and local writes with revocation and clearing.
	a.assistantMemoryMu.Lock()
	defer a.assistantMemoryMu.Unlock()
	if !a.assistantMemoryStillAuthorizedLocked(*item) {
		// A newer same-source marker may have superseded this completed
		// request. Advance its cursor without committing a stale response.
		item.LastProcessedMessages = total
		return errAssistantMemoryNotAuthorized
	}
	store := memory.AssistantStoreFor(config.MemoryUserDir(), item.WorkspaceRoot)
	if isAutomationWorkspaceRoot(item.WorkspaceRoot) {
		if canonical, err := memory.EnsureCanonicalAssistantStore(config.MemoryUserDir()); err == nil {
			store = canonical
		}
	}
	now := memory.NowRFC3339()
	for _, update := range updates {
		if !assistantMemoryUpdateAllowed(update) {
			continue
		}
		name := update.Name
		if name == "" {
			name = update.Title
		}
		if name == "" {
			name = update.Description
		}
		switch strings.ToLower(strings.TrimSpace(update.Action)) {
		case "forget":
			if name != "" {
				_ = store.Delete(name)
			}
		case "create", "update":
			existing := assistantMemoryFindSimilar(store, update)
			if existing.Name != "" {
				name = existing.Name
			}
			createdAt := now
			if existing.CreatedAt != "" {
				createdAt = existing.CreatedAt
			}
			_, err := store.Save(memory.Memory{
				Name:           name,
				Title:          update.Title,
				Description:    update.Description,
				Type:           memory.NormalizeType(update.Type),
				Body:           update.Body,
				Source:         "auto",
				CreatedAt:      createdAt,
				UpdatedAt:      now,
				Confidence:     update.Confidence,
				LastEvidenceAt: now,
			})
			if err != nil {
				return err
			}
		}
	}
	item.LastProcessedMessages = total
	return nil
}

func assistantMemoryMessagesSince(sessionPath string, processed int) ([]provider.Message, int, error) {
	s, err := agent.LoadSession(sessionPath)
	if err != nil {
		if os.IsNotExist(err) {
			return nil, processed, nil
		}
		return nil, processed, err
	}
	var real []provider.Message
	for _, m := range s.Snapshot() {
		if m.Role == provider.RoleUser {
			m.Content = control.StripComposePrefixes(m.Content)
		}
		if !assistantMemoryRealMessage(m) {
			continue
		}
		real = append(real, provider.Message{Role: m.Role, Content: strings.TrimSpace(m.Content)})
	}
	if processed < 0 {
		processed = 0
	}
	if processed > len(real) {
		processed = len(real)
	}
	return real[processed:], len(real), nil
}

func assistantMemoryRealMessage(m provider.Message) bool {
	content := strings.TrimSpace(m.Content)
	if content == "" {
		return false
	}
	if m.Role != provider.RoleUser && m.Role != provider.RoleAssistant {
		return false
	}
	if strings.HasPrefix(content, "<system-reminder>") ||
		strings.HasPrefix(content, "<workflow-reminder>") ||
		strings.HasPrefix(content, "<context-checkpoint>") ||
		strings.HasPrefix(content, "<memory-update>") ||
		strings.HasPrefix(content, "<background-jobs>") ||
		control.IsSyntheticUserMessage(content) {
		return false
	}
	return true
}

func assistantMemoryFeatureAvailable(workspaceRoot string) bool {
	if assistantMemoryAvailable() || isAutomationWorkspaceRoot(workspaceRoot) {
		return true
	}
	return strings.TrimSpace(workspaceRoot) == "" && strings.TrimSpace(automationWorkspaceRoot()) != ""
}

func isAutomationWorkspaceRoot(root string) bool {
	root = strings.TrimSpace(root)
	automationRoot := strings.TrimSpace(automationWorkspaceRoot())
	if root == "" || automationRoot == "" {
		return false
	}
	a, errA := filepath.Abs(root)
	b, errB := filepath.Abs(automationRoot)
	return errA == nil && errB == nil && filepath.Clean(a) == filepath.Clean(b)
}

func (a *App) generateAssistantMemoryUpdates(item assistantMemoryPendingItem, msgs []provider.Message) ([]assistantMemoryUpdate, error) {
	entry, err := item.currentProvider()
	if err != nil {
		return nil, err
	}
	proxy := netclient.ProxySpec{Mode: netclient.ModeAuto}
	if entry.NoProxy || entry.Keyless {
		proxy.Mode = netclient.ModeOff
	}
	prov, err := boot.NewProviderWithProxy(entry, proxy)
	if err != nil {
		return nil, err
	}
	ctx, cancel := context.WithTimeout(a.bootContext(), 45*time.Second)
	defer cancel()
	req := provider.Request{
		Temperature: 0,
		MaxTokens:   1200,
		Messages: []provider.Message{
			{Role: provider.RoleSystem, Content: assistantMemoryUpdateSystemPrompt},
			{Role: provider.RoleUser, Content: assistantMemoryUpdateUserPrompt(msgs)},
		},
	}
	req = bindAuxiliaryRequest(ctx, auxiliaryMemory, req)
	ctx, stop := context.WithCancelCause(ctx)
	defer stop(nil)
	a.assistantMemoryMu.Lock()
	authorized := a.assistantMemoryStillAuthorizedLocked(item)
	if authorized {
		assistantMemoryStreams.Store(a, stop)
	}
	a.assistantMemoryMu.Unlock()
	if !authorized {
		return nil, errAssistantMemoryNotAuthorized
	}
	defer assistantMemoryStreams.Delete(a)
	ch, err := prov.Stream(ctx, req)
	if errors.Is(context.Cause(ctx), errAssistantMemoryNotAuthorized) {
		return nil, errAssistantMemoryNotAuthorized
	}
	if err != nil {
		return nil, err
	}
	text, err := collectAuxiliaryText(ctx, ch)
	if errors.Is(context.Cause(ctx), errAssistantMemoryNotAuthorized) {
		return nil, errAssistantMemoryNotAuthorized
	}
	if err != nil {
		return nil, err
	}
	return parseAssistantMemoryUpdates(text)
}

var errAssistantMemoryNotAuthorized = errors.New("automatic memory is disabled or its original model is unavailable")

func assistantMemoryProvider(workspaceRoot, modelRef string) (*config.ProviderEntry, error) {
	if !assistantMemoryFeatureAvailable(workspaceRoot) || !config.UserAllowsAssistantAutoMemory() {
		return nil, errAssistantMemoryNotAuthorized
	}
	cfg, err := config.LoadForRoot(workspaceRoot)
	if err != nil || !cfg.DesktopAssistantAutoMemoryEnabled() {
		return nil, errAssistantMemoryNotAuthorized
	}
	entry, err := exactAuxiliaryProvider(cfg, modelRef)
	if err != nil || entry.Name+"/"+entry.Model != modelRef || automaticAuxiliaryAllowed(entry) != nil {
		return nil, errAssistantMemoryNotAuthorized
	}
	return entry, nil
}

func assistantMemorySourceID(entry *config.ProviderEntry) string {
	// Pin the routing identity, never the credential itself.
	source := strings.Join([]string{entry.Name, entry.Kind, entry.BaseURL, entry.Model, entry.APIKeyEnv, fmt.Sprint(entry.Keyless)}, "\x00")
	return fmt.Sprintf("%x", sha256.Sum256([]byte(source)))
}

func (item assistantMemoryPendingItem) currentProvider() (*config.ProviderEntry, error) {
	if item.SourceID == "" {
		return nil, errAssistantMemoryNotAuthorized
	}
	entry, err := assistantMemoryProvider(item.WorkspaceRoot, item.Model)
	if err != nil || assistantMemorySourceID(entry) != item.SourceID {
		return nil, errAssistantMemoryNotAuthorized
	}
	return entry, nil
}

func (a *App) assistantMemoryStillAuthorizedLocked(item assistantMemoryPendingItem) bool {
	if _, err := item.currentProvider(); err != nil {
		return false
	}
	current := loadAssistantMemoryPendingFile().Items[item.SessionPath]
	return current.Status == "running" && current.SourceID == item.SourceID &&
		current.WorkspaceRoot == item.WorkspaceRoot && current.TopicID == item.TopicID &&
		current.MarkedAt == item.MarkedAt && current.LastAttemptAt == item.LastAttemptAt
}

const assistantMemoryUpdateSystemPrompt = `You update Orca's private assistant-mode profile memory.

Return strict JSON only. Do not use tools. Do not include Markdown fences.

Output schema:
{"memories":[{"action":"none|create|update|forget","name":"kebab-case","title":"short label","description":"one-line future-use hook","type":"user|feedback|project|reference","body":"short Markdown memory focused on how to help later","confidence":0.0,"reason":"brief evidence"}]}

Remember only durable, useful personalization: stable preferences, communication style, language preference, interests, working/learning style, ongoing projects or goals, repeated problem patterns, and explicit "remember this" requests.

Do not remember one-off questions, short-term plans, transient emotions, ordinary chat flow, full conversation content, passwords, API keys, account identifiers, payment details, precise addresses, government IDs, medical/health profiles, political/religious identity, or other sensitive personal profiling.

If the user says not to remember something, or asks to forget something, return a forget action when it maps to an existing memory, otherwise none.

Use confidence >= 0.75 only when the memory is clearly durable and helpful for future conversations. Prefer none over speculative profile building.`

func assistantMemoryUpdateUserPrompt(msgs []provider.Message) string {
	var b strings.Builder
	// The shared index may contain records learned through other sources.
	b.WriteString("New real user/assistant messages since the last memory update:\n")
	for _, m := range msgs {
		role := "assistant"
		if m.Role == provider.RoleUser {
			role = "user"
		}
		content := strings.TrimSpace(m.Content)
		if len(content) > 4000 {
			content = content[:4000] + "\n[truncated]"
		}
		fmt.Fprintf(&b, "\n<message role=%q>\n%s\n</message>\n", role, content)
	}
	return b.String()
}

func parseAssistantMemoryUpdates(text string) ([]assistantMemoryUpdate, error) {
	text = strings.TrimSpace(text)
	text = strings.TrimPrefix(text, "```json")
	text = strings.TrimPrefix(text, "```")
	text = strings.TrimSuffix(text, "```")
	text = strings.TrimSpace(text)
	if text == "" {
		return nil, nil
	}
	var resp assistantMemoryResponse
	if err := json.Unmarshal([]byte(text), &resp); err != nil {
		var one assistantMemoryUpdate
		if err2 := json.Unmarshal([]byte(text), &one); err2 != nil {
			return nil, err
		}
		resp.Memories = []assistantMemoryUpdate{one}
	}
	if len(resp.Memories) == 0 && resp.Action != "" {
		resp.Memories = []assistantMemoryUpdate{{
			Action: resp.Action, Name: resp.Name, Title: resp.Title, Description: resp.Description,
			Type: resp.Type, Body: resp.Body, Confidence: resp.Confidence, Reason: resp.Reason,
		}}
	}
	return resp.Memories, nil
}

var sensitiveAssistantMemoryRe = regexp.MustCompile(`(?i)(password|passcode|api[_ -]?key|secret|token|credential|private[_ -]?key|身份证|护照|银行卡|信用卡|支付|密码|密钥|住址|家庭住址|medical|diagnosis|religion|political)`)

func assistantMemoryUpdateAllowed(update assistantMemoryUpdate) bool {
	action := strings.ToLower(strings.TrimSpace(update.Action))
	if action == "" || action == "none" {
		return false
	}
	if action == "forget" {
		return strings.TrimSpace(update.Name) != "" || strings.TrimSpace(update.Description) != ""
	}
	if action != "create" && action != "update" {
		return false
	}
	if update.Confidence < 0.75 {
		return false
	}
	if strings.TrimSpace(update.Description) == "" || strings.TrimSpace(update.Body) == "" {
		return false
	}
	combined := update.Title + "\n" + update.Description + "\n" + update.Body
	return !sensitiveAssistantMemoryRe.MatchString(combined)
}

func assistantMemoryFindSimilar(store memory.Store, update assistantMemoryUpdate) memory.Memory {
	target := strings.ToLower(strings.TrimSpace(update.Name))
	if target != "" && store.Exists(target) {
		for _, m := range store.List() {
			if strings.EqualFold(m.Name, target) {
				return m
			}
		}
	}
	desc := strings.ToLower(strings.TrimSpace(update.Description))
	title := strings.ToLower(strings.TrimSpace(update.Title))
	for _, m := range store.List() {
		if title != "" && strings.EqualFold(strings.TrimSpace(m.Title), strings.TrimSpace(update.Title)) {
			return m
		}
		if desc != "" && strings.EqualFold(strings.TrimSpace(m.Description), strings.TrimSpace(update.Description)) {
			return m
		}
	}
	return memory.Memory{}
}

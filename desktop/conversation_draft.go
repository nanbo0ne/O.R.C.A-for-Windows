package main

import (
	"log/slog"
	"os"
	"strings"
	"time"

	"github.com/nanbo0ne/O.R.C.A-for-Windows/internal/control"
)

// Tabs own the workspace, browser and composer before a conversation exists.
// Previous builds indexed the automatic placeholder as soon as a tab opened.
// Recognize only a provably empty placeholder, never delete or relabel history.
func restoredConversationDraft(tab *WorkspaceTab, entry desktopTabEntry) bool {
	if tab.ReadOnly || tab.Scope == scopeAutomation || tab.TopicID == "" {
		return false
	}
	if !entry.Draft {
		root := topicTitleRoot(tab.Scope, tab.WorkspaceRoot)
		if !isDraftPlaceholder(tab.TopicTitle, loadTopicTitleSource(root, tab.TopicID)) {
			return false
		}
	}
	loc := locationForTopic(tab.Scope, tab.WorkspaceRoot)
	if entry.SessionPath != "" {
		pinned := loc.pinnedSession(entry.SessionPath, tab.TopicID)
		if pinned == "" {
			return false
		}
		if _, err := os.Lstat(pinned); !os.IsNotExist(err) {
			return false
		}
	}
	path, _ := loc.findSession(tab.TopicID)
	return path == ""
}

func isDraftPlaceholder(title, source string) bool {
	return title == defaultTopicTitle && (source == topicTitleSourceAuto || source == topicTitleSourceDraft)
}

// Persist only the classification of a previously indexed placeholder. Keep
// the topic key and title intact, including for clients upgrading in place.
func markClosedPlaceholder(tab *WorkspaceTab) error {
	root := topicTitleRoot(tab.Scope, tab.WorkspaceRoot)
	topicIndexMu.Lock()
	defer topicIndexMu.Unlock()
	if loadTopicTitle(root, tab.TopicID) != defaultTopicTitle || loadTopicTitleSource(root, tab.TopicID) != topicTitleSourceAuto {
		return nil
	}
	if path, _ := locationForTopic(tab.Scope, tab.WorkspaceRoot).findSession(tab.TopicID); path != "" {
		return nil
	}
	return setTopicTitleSource(root, tab.TopicID, topicTitleSourceDraft)
}

// Called on the agent's TurnStarted receipt, not on composer input, a slash
// command, a queued request, or a provider rebuild. The first response may
// fail or be cancelled; a submitted conversation must still be reachable.
func (a *App) publishConversationDraft(tab *WorkspaceTab, ctrl *control.Controller) {
	if tab == nil || ctrl == nil {
		return
	}
	a.mu.Lock()
	defer a.mu.Unlock()
	if a.tabs[tab.ID] != tab || tab.Ctrl != ctrl || !tab.draft || tab.closing {
		return
	}
	if err := a.publishConversationDraftLocked(tab); err != nil {
		slog.Warn("could not add conversation to sidebar", "err", err)
	}
}

// The first successful snapshot and final close retry a failed index write.
func (a *App) publishConversationDraftLocked(tab *WorkspaceTab) error {
	root := topicTitleRoot(tab.Scope, tab.WorkspaceRoot)
	title, source := strings.TrimSpace(tab.TopicTitle), topicTitleSourceAuto
	if loadTopicTitleSource(root, tab.TopicID) == topicTitleSourceManual {
		source = topicTitleSourceManual
	} else if title == "" || title == "Global" {
		title = defaultTopicTitle
	}
	if err := setTopicCreatedAt(root, tab.TopicID, time.Now().UnixMilli()); err != nil {
		slog.Warn("could not record conversation start", "err", err)
	}
	if err := ensureTopicIndexed(tab.Scope, tab.WorkspaceRoot, tab.TopicID, title, source); err != nil {
		return err
	}
	tab.draft = false
	tab.TopicTitle = title
	if err := a.saveTabsLocked(); err != nil {
		slog.Warn("could not persist submitted tab", "err", err)
	}
	return nil
}

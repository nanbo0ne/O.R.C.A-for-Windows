package main

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"time"

	"github.com/nanbo0ne/O.R.C.A-for-Windows/internal/agent"
	"github.com/nanbo0ne/O.R.C.A-for-Windows/internal/provider"
)

type automationSegment struct {
	Path      string
	CreatedAt time.Time
	UpdatedAt time.Time
	info      os.FileInfo // Only model queries pin a candidate's original identity.
}

func automationTopicSegments(topicID string) []automationSegment {
	dir := desktopSessionDir(automationWorkspaceRoot())
	entries, err := os.ReadDir(dir)
	if err != nil {
		return nil
	}
	segments := make([]automationSegment, 0)
	for _, entry := range entries {
		if entry.IsDir() || !strings.EqualFold(filepath.Ext(entry.Name()), ".jsonl") {
			continue
		}
		path := filepath.Join(dir, entry.Name())
		meta, ok, err := agent.LoadBranchMeta(path)
		if err != nil || !ok || meta.Scope != scopeAutomation || meta.TopicID != topicID {
			continue
		}
		updated := meta.UpdatedAt
		created := meta.CreatedAt
		if stat, statErr := os.Stat(path); statErr == nil {
			if updated.IsZero() {
				updated = stat.ModTime()
			}
			if created.IsZero() {
				created = stat.ModTime()
			}
		}
		segments = append(segments, automationSegment{Path: path, CreatedAt: created, UpdatedAt: updated})
	}
	sortAutomationSegments(segments)
	return segments
}

func sortAutomationSegments(segments []automationSegment) {
	sort.SliceStable(segments, func(i, j int) bool {
		ai, aj := segments[i].CreatedAt, segments[j].CreatedAt
		if ai.Equal(aj) {
			return segments[i].Path < segments[j].Path
		}
		return ai.Before(aj)
	})
}

type automationHistoryTool struct {
	topicID     string
	currentPath func() string
}

func (automationHistoryTool) Name() string { return "automation_history" }
func (automationHistoryTool) Description() string {
	return "Search and read earlier logical segments from the Orca automation conversation. Use only when the current request actually depends on older Orca context. Read-only."
}
func (automationHistoryTool) Schema() json.RawMessage {
	return json.RawMessage(`{"type":"object","properties":{"query":{"type":"string","description":"Optional words to search in earlier user and assistant messages."},"limit":{"type":"integer","minimum":1,"maximum":20}},"additionalProperties":false}`)
}
func (automationHistoryTool) ReadOnly() bool { return true }
func (t automationHistoryTool) Execute(ctx context.Context, args json.RawMessage) (string, error) {
	if err := ctx.Err(); err != nil {
		return "", err
	}
	var search string
	limit := 8
	if len(args) != 0 && (!decodeHistoryFields(args, map[string]any{"query": &search, "limit": &limit}, false) || limit < 1 || limit > 20) {
		return "", errors.New("invalid automation_history arguments")
	}
	history, err := t.openHistory()
	if err != nil {
		return "", err
	}
	defer history.dir.Close()
	segments, err := history.earlierSegments(ctx)
	if err != nil {
		return "", err
	}
	query := strings.ToLower(strings.TrimSpace(search))
	type result struct {
		Segment   int    `json:"segment"`
		UpdatedAt string `json:"updatedAt,omitempty"`
		Role      string `json:"role"`
		Content   string `json:"content"`
	}
	results := make([]result, 0, limit)
	for segmentIndex := len(segments) - 1; segmentIndex >= 0 && len(results) < limit; segmentIndex-- {
		if err := ctx.Err(); err != nil {
			return "", err
		}
		messages := history.messages(ctx, segments[segmentIndex])
		for messageIndex := len(messages) - 1; messageIndex >= 0 && len(results) < limit; messageIndex-- {
			message := messages[messageIndex]
			if message.Role != provider.RoleUser && message.Role != provider.RoleAssistant {
				continue
			}
			content := strings.TrimSpace(message.Content)
			if content == "" || (query != "" && !strings.Contains(strings.ToLower(content), query)) {
				continue
			}
			if len([]rune(content)) > 1200 {
				content = string([]rune(content)[:1200]) + "..."
			}
			results = append(results, result{Segment: segmentIndex + 1, UpdatedAt: segments[segmentIndex].UpdatedAt.Format(time.RFC3339), Role: string(message.Role), Content: content})
		}
	}
	if err := ctx.Err(); err != nil {
		return "", err
	}
	if !history.stillCurrent(t.currentPath()) {
		return "", errAutomationHistoryScope
	}
	payload, err := json.MarshalIndent(map[string]any{"query": search, "results": results}, "", "  ")
	return string(payload), err
}

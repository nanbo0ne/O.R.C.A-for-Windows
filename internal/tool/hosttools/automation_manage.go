package hosttools

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"math"
	"path/filepath"
	"strings"
	"time"

	"github.com/nanbo0ne/O.R.C.A-for-Windows/internal/permission"
	"github.com/nanbo0ne/O.R.C.A-for-Windows/internal/tool"
)

type automationAccess struct {
	workDir string
	store   *automationStore
	path    func() string
}

type automationViewTool struct{ automationAccess }
type automationEdit struct{ automationAccess }

func modelAutomationAccess(workDir string) automationAccess {
	return automationAccess{workDir: workDir, store: automations, path: automationFilePath}
}

// NewAutomationView binds the workspace on the host, never from model input.
func NewAutomationView(workDir string) tool.Tool {
	return automationViewTool{modelAutomationAccess(workDir)}
}

// NewAutomationEdit must be dispatched through the normal non-read-only gate.
func NewAutomationEdit(workDir string) tool.Tool {
	return automationEdit{modelAutomationAccess(workDir)}
}

func (automationViewTool) Name() string   { return "automation_view" }
func (automationViewTool) ReadOnly() bool { return true }
func (automationViewTool) Description() string {
	return "View one existing automation in this workspace, including its schedule, status and revision for editing. Does not start or resume it."
}
func (automationViewTool) Schema() json.RawMessage {
	return json.RawMessage(`{"type":"object","properties":{"id":{"type":"string"}},"required":["id"],"additionalProperties":false}`)
}
func (a automationViewTool) Execute(ctx context.Context, raw json.RawMessage) (string, error) {
	p, err := permission.ParseAutomationArgs(raw, false)
	if err != nil {
		return "", err
	}
	return a.manage(ctx, p, false)
}

func (automationEdit) Name() string   { return "automation_edit" }
func (automationEdit) ReadOnly() bool { return false }
func (automationEdit) Description() string {
	return "Edit a paused automation in this workspace using its latest automation_view revision. Change only the label or its existing schedule: interval_seconds for interval/monitor, daily_time for daily, weekly_day and weekly_time together for weekly. Never creates, starts or changes the action."
}
func (automationEdit) Schema() json.RawMessage {
	return json.RawMessage(`{"type":"object","properties":{"id":{"type":"string"},"revision":{"type":"string","description":"Exact revision from automation_view."},"label":{"type":"string","minLength":1,"maxLength":80},"interval_seconds":{"type":"integer","minimum":60,"maximum":9223372036},"daily_time":{"type":"string","description":"Local HH:MM."},"weekly_day":{"type":"string","enum":["monday","tuesday","wednesday","thursday","friday","saturday","sunday"]},"weekly_time":{"type":"string","description":"Local HH:MM."}},"required":["id","revision"],"additionalProperties":false}`)
}
func (a automationEdit) Execute(ctx context.Context, raw json.RawMessage) (string, error) {
	p, err := permission.ParseAutomationArgs(raw, true)
	if err != nil {
		return "", err
	}
	return a.manage(ctx, p, true)
}

func sameAutomationWorkspace(root, stored string) bool {
	// filepath.Rel uses the native volume and case rules. Never resolve an
	// unowned or relative record against the process working directory.
	for _, path := range []string{root, stored} {
		if !filepath.IsAbs(path) || strings.ContainsAny(path, "\x00\r\n") ||
			strings.Contains(filepath.ToSlash(path)+"/", "/../") {
			return false
		}
	}
	rel, err := filepath.Rel(root, stored)
	return err == nil && rel == "."
}

func validAutomationClock(clock string) bool {
	t, err := time.Parse("15:04", clock)
	return err == nil && t.Format("15:04") == clock
}

func validAutomationFrequency(item automationItem) bool {
	interval := item.IntervalSeconds != 0
	daily := item.DailyTime != ""
	weekly := item.WeeklyDay != "" || item.WeeklyTime != ""
	if (item.Kind == "monitor") != (strings.TrimSpace(item.Monitor) != "") {
		return false
	}
	switch item.Kind {
	case "interval", "monitor":
		return !daily && !weekly && item.IntervalSeconds >= 60 && int64(item.IntervalSeconds) <= math.MaxInt64/int64(time.Second)
	case "daily":
		return !interval && !weekly && validAutomationClock(item.DailyTime)
	case "weekly":
		return !interval && !daily && parseWeekday(item.WeeklyDay) >= 0 && validAutomationClock(item.WeeklyTime)
	}
	return false
}

func automationEditable(item automationItem) bool {
	if item.Status != "paused" || item.cancel != nil || !validAutomationFrequency(item) {
		return false
	}
	switch item.Action {
	case "notify":
		return strings.TrimSpace(item.Message) != "" && item.Command == ""
	case "host_command":
		return strings.TrimSpace(item.Command) != "" && item.Message == ""
	default:
		return false
	}
}

func editedAutomation(item automationItem, p permission.AutomationArgs) (automationItem, error) {
	if !automationEditable(item) {
		return item, errors.New("only a paused automation with a supported schedule can be edited")
	}
	if (p.IntervalSeconds != nil && item.Kind != "interval" && item.Kind != "monitor") ||
		(p.DailyTime != nil && item.Kind != "daily") || (p.WeeklyDay == nil) != (p.WeeklyTime == nil) ||
		(p.WeeklyDay != nil && item.Kind != "weekly") {
		return item, errors.New("frequency fields must match the existing schedule kind")
	}
	next := item
	if p.Label != nil {
		next.Label = *p.Label
	}
	if p.IntervalSeconds != nil {
		next.IntervalSeconds = *p.IntervalSeconds
	}
	if p.DailyTime != nil {
		next.DailyTime = *p.DailyTime
	}
	if p.WeeklyDay != nil {
		next.WeeklyDay, next.WeeklyTime = *p.WeeklyDay, *p.WeeklyTime
	}
	if !validAutomationFrequency(next) {
		return item, errors.New("invalid automation frequency")
	}
	return next, nil
}

// AutomationDetail deliberately omits commands, messages, paths and raw output.
type AutomationDetail struct {
	AutomationView
	Revision string `json:"revision"`
	Editable bool   `json:"editable"`
}

func automationDetail(item automationItem, revision string) AutomationDetail {
	view := automationView(item)
	view.Result, view.Error, view.Monitor = "", "", ""
	if item.Kind == "monitor" {
		view.Schedule = fmt.Sprintf("monitor every %ds", item.IntervalSeconds)
	}
	return AutomationDetail{view, revision, automationEditable(item)}
}

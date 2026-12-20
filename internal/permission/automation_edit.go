package permission

import (
	"bytes"
	"encoding/hex"
	"encoding/json"
	"errors"
	"math"
	"strconv"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"
)

// RequiresExplicitApproval also applies to host-side approval shortcuts:
// an approved plan or a mode change is not a decision on this particular edit.
func RequiresExplicitApproval(tool string) bool {
	return tool == "automation_edit"
}

// AutomationArgs is the wire contract shared by approval and execution.
// Scope comes from the host; neither a workspace nor an action is an argument.
type AutomationArgs struct {
	ID              string  `json:"id"`
	Revision        string  `json:"revision,omitempty"`
	Label           *string `json:"label,omitempty"`
	IntervalSeconds *int    `json:"interval_seconds,omitempty"`
	DailyTime       *string `json:"daily_time,omitempty"`
	WeeklyDay       *string `json:"weekly_day,omitempty"`
	WeeklyTime      *string `json:"weekly_time,omitempty"`
}

// ParseAutomationArgs accepts an ID alone for view/cancel, or a versioned
// change for edit. Reject case aliases, duplicates and explicit nulls before
// encoding/json can collapse them into a different approval subject.
func ParseAutomationArgs(raw json.RawMessage, edit bool) (AutomationArgs, error) {
	var p AutomationArgs
	invalid := errors.New("invalid or ambiguous automation arguments")
	if !utf8.Valid(raw) || !json.Valid(raw) {
		return p, invalid
	}
	fields := map[string]any{"id": &p.ID}
	if edit {
		fields["revision"] = &p.Revision
		fields["label"] = &p.Label
		fields["interval_seconds"] = &p.IntervalSeconds
		fields["daily_time"] = &p.DailyTime
		fields["weekly_day"] = &p.WeeklyDay
		fields["weekly_time"] = &p.WeeklyTime
	}
	d := json.NewDecoder(bytes.NewReader(raw))
	if first, _ := d.Token(); first != json.Delim('{') {
		return p, invalid
	}
	for d.More() {
		k, _ := d.Token()
		key, _ := k.(string)
		dst, ok := fields[key]
		var value json.RawMessage
		if !ok || d.Decode(&value) != nil || string(value) == "null" || json.Unmarshal(value, dst) != nil {
			return p, invalid
		}
		delete(fields, key)
	}
	if !ValidAutomationID(p.ID) {
		return p, errors.New("invalid automation id")
	}
	if !edit {
		return p, nil
	}
	if len(p.Revision) != 64 {
		return p, errors.New("automation_edit requires the revision from automation_view")
	}
	if _, err := hex.DecodeString(p.Revision); err != nil {
		return p, invalid
	}
	if p.Label != nil && !validAutomationLabel(*p.Label) {
		return p, errors.New("use a short, single-line automation label with letters or digits")
	}
	switch {
	case p.IntervalSeconds != nil:
		if *p.IntervalSeconds < 60 || int64(*p.IntervalSeconds) > math.MaxInt64/int64(time.Second) ||
			p.DailyTime != nil || p.WeeklyDay != nil || p.WeeklyTime != nil {
			return p, invalid
		}
	case p.DailyTime != nil:
		if !validAutomationClock(*p.DailyTime) || p.WeeklyDay != nil || p.WeeklyTime != nil {
			return p, invalid
		}
	case p.WeeklyDay != nil || p.WeeklyTime != nil:
		if p.WeeklyDay == nil || p.WeeklyTime == nil || !validAutomationClock(*p.WeeklyTime) {
			return p, invalid
		}
		switch *p.WeeklyDay {
		case "monday", "tuesday", "wednesday", "thursday", "friday", "saturday", "sunday":
		default:
			return p, invalid
		}
	case p.Label == nil:
		return p, errors.New("automation_edit requires at least one change")
	}
	return p, nil
}

// ValidAutomationID matches both the original in-memory and persisted IDs.
func ValidAutomationID(id string) bool {
	n, err := strconv.Atoi(strings.TrimPrefix(id, "automation-"))
	return err == nil && n > 0 && id == "automation-"+strconv.Itoa(n)
}

func validAutomationClock(clock string) bool {
	t, err := time.Parse("15:04", clock)
	return err == nil && t.Format("15:04") == clock
}

func validAutomationLabel(label string) bool {
	if strings.TrimSpace(label) != label || utf8.RuneCountInString(label) > 80 {
		return false
	}
	hasName := false
	for _, r := range label {
		switch {
		case unicode.IsLetter(r), unicode.IsDigit(r):
			hasName = true
		case unicode.IsMark(r), strings.ContainsRune(" _-.()[]:,\u00b7\uff08\uff09\uff1a\u3001\u3010\u3011", r):
		default:
			return false
		}
	}
	return hasName
}

func (p Policy) decideAutomationEdit(subject string) (Decision, DecisionSource) {
	edit, err := ParseAutomationArgs(json.RawMessage(subject), true)
	if err != nil || scopeJSON(edit) != subject || p.Mode == Deny ||
		matchAny(p.Deny, "automation_edit", edit.ID) || matchAny(p.Deny, "automation_edit", subject) {
		return Deny, DecisionDenyRule
	}
	// Neither an old allow rule nor automatic risk review can approve an edit.
	// An explicit ask also fails closed when no approver is connected.
	return Ask, DecisionAskRule
}

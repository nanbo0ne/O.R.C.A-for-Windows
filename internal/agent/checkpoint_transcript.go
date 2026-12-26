package agent

import (
	"encoding/json"
	"slices"
	"strings"
	"unicode/utf8"

	"github.com/nanbo0ne/O.R.C.A-for-Windows/internal/promptprofile"
	"github.com/nanbo0ne/O.R.C.A-for-Windows/internal/provider"
)

type checkpointSource struct {
	owner    *Session
	region   []provider.Message
	statuses map[int]string
	userText map[int]string
	prior    map[int]handoffEvidence
}

// Only the retained range participates. Display identity supplies call status
// and provenance, never a replacement prompt or previously archived text.
func (s *Session) checkpointSource(msgs []provider.Message, lo, hi int) checkpointSource {
	region := slices.Clone(msgs[lo:hi])
	users, _ := s.composedUsers(msgs, "")
	userText := make(map[int]string)
	var tools []int
	var seenCall bool
	for i, m := range region {
		switch m.Role {
		case provider.RoleUser:
			if visible, ok := users[lo+i]; ok {
				_, region[i].Content = promptprofile.SplitRecall(m.Content)
				// Display text can include UI-only attachment references.
				// Only quote a suffix already present on the wire.
				userText[i] = ""
				suffix := (promptprofile.TurnInputs{User: visible}).Compose()
				if strings.HasSuffix(region[i].Content, suffix) {
					userText[i] = suffix
				}
			}
			region[i].Content = promptprofile.LegacyUserContext(region[i].Content)
		case provider.RoleAssistant:
			seenCall = len(m.ToolCalls) > 0
		case provider.RoleTool:
			if seenCall {
				tools = append(tools, lo+i)
			}
		}
	}
	statuses := make(map[int]string, len(tools))
	if len(tools) > 0 {
		for index, status := range s.pruneCallStatuses(tools, msgs) {
			statuses[index-lo] = status
		}
	}
	return checkpointSource{owner: s, region: region, statuses: statuses, userText: userText, prior: s.priorEvidence(msgs, lo, hi)}
}

// Exactly one JSON record per historical item. Never marshal provider.Message:
// signed reasoning, attachment payloads and local metadata are not a transcript.
type transcriptRow struct {
	Role       string   `json:"role"`
	ID         string   `json:"call_id,omitempty"`
	Name       string   `json:"name,omitempty"`
	Status     string   `json:"call_status,omitempty"`
	Content    string   `json:"content,omitempty"`
	Background string   `json:"historical_background,omitempty"`
	Omitted    int      `json:"omitted_bytes,omitempty"`
	Files      []string `json:"attachments,omitempty"`
}

// Slice before encoding so a multi-megabyte tool result never needs a JSON copy.
func checkpointExcerpt(text string, limit int) (string, int) {
	if len(text) <= limit {
		return text, 0
	}
	head, tail := limit*2/3, len(text)-limit/3
	for head > 0 && !utf8.RuneStart(text[head]) {
		head--
	}
	for tail < len(text) && !utf8.RuneStart(text[tail]) {
		tail++
	}
	return text[:head] + "\n[...omitted...]\n" + text[tail:], tail - head
}

func checkpointRole(m provider.Message) string {
	if m.Role == provider.RoleUser && (legacyContextCheckpoint(m) ||
		strings.HasPrefix(m.Content, summaryFromPrefix) || strings.HasPrefix(m.Content, summaryUpToPrefix)) {
		return "checkpoint"
	}
	return string(m.Role)
}

func renderTranscript(msgs []provider.Message) string {
	return (checkpointSource{region: msgs}).render(0)
}

func (source checkpointSource) render(window int) string {
	msgs := source.region
	// Reserve most of the request for user constraints and assistant progress.
	// This is a byte allowance for tool excerpts, not a compaction trigger.
	fields := 0
	for _, m := range msgs {
		if m.Role == provider.RoleTool {
			fields++
		}
		fields += len(m.ToolCalls)
	}
	if window <= 0 {
		window = 1 << 20
	}
	limit := max(128, min(8192, window/2/max(fields, 1)))
	var b strings.Builder
	enc := json.NewEncoder(&b)
	for i, m := range msgs {
		row := transcriptRow{Role: checkpointRole(m), Content: m.Content}
		switch m.Role {
		case provider.RoleUser:
			if body, ok := source.userText[i]; ok {
				row.Background, row.Content = strings.TrimSpace(strings.TrimSuffix(m.Content, body)), body
			}
			for _, f := range m.Files {
				row.Files = append(row.Files, f.Name)
			}
			for _, img := range m.Images {
				row.Files = append(row.Files, img.Name)
			}
		case provider.RoleTool:
			row.ID, row.Name, row.Status = m.ToolCallID, m.Name, source.statuses[i]
			if row.Status == "" {
				row.Status = "unverified"
			}
			row.Content, row.Omitted = checkpointExcerpt(m.Content, limit)
		case provider.RoleAssistant:
			if m.Content != "" || len(m.ToolCalls) == 0 {
				_ = enc.Encode(row)
			}
			for _, tc := range m.ToolCalls {
				args, omitted := checkpointExcerpt(tc.Arguments, limit)
				_ = enc.Encode(transcriptRow{Role: "call", ID: tc.ID, Name: tc.Name, Content: args, Omitted: omitted})
			}
			continue
		case provider.RoleSystem:
			row.Role = "historical_system"
		default:
			continue
		}
		_ = enc.Encode(row)
	}
	return omitResultHandles(b.String())
}

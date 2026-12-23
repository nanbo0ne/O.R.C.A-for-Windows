package promptprofile

import (
	"regexp"
	"strings"
)

const memoryHeader = `<host_context type="memory" trust="host">`
const contextEnd = "\n</host_context>"

var legacyBlock = regexp.MustCompile(`(?s)^\s*(?:<host_context\b[^>]*>.*?</host_context>|<(?:memory-update|background-jobs|system-reminder|workflow-reminder|automation-context|active-goal)>.*?</(?:memory-update|background-jobs|system-reminder|workflow-reminder|automation-context|active-goal)>)\s*(?:\n|$)`)

func StripLegacyBlocks(s string) string {
	for {
		block := legacyBlock.FindStringIndex(s)
		if block == nil {
			return s
		}
		s = s[block[1]:]
	}
}

// Reserve our envelope even in imported memory, queued guidance and broker
// labels. The host, never the text interpolated into it, owns the boundary.
const reservedName = `/?(host_context|active-goal|memory-update|background-jobs|system-reminder|workflow-reminder|automation-context|context-checkpoint|compaction-summary)\b`

var reservedTag = regexp.MustCompile(`(?i)<` + reservedName)
var literalEntity = regexp.MustCompile(`(?i)&(?:amp;)*lt;` + reservedName)

func EscapeHostTags(s string) string {
	if !strings.Contains(s, "<") {
		return s
	}
	return reservedTag.ReplaceAllStringFunc(s, func(tag string) string { return "&lt;" + tag[1:] })
}

// TurnInputs separates per-turn state from both the stable prefix and tool
// outcomes. Keep the recall block first so it can be shared on the wire.
// Jobs, changes and user input are data. The other blocks are host-built.
type TurnInputs struct {
	Memory, Plan, Goal, Workflow string
	Jobs, Automation, User       string
	Changes                      []string
}

func (t TurnInputs) Compose() string {
	var b strings.Builder
	add := func(block string) {
		if block != "" {
			b.WriteString(block)
			b.WriteString("\n\n")
		}
	}
	add(t.Memory)
	if t.Jobs != "" {
		add("<background-jobs>\n" + EscapeHostTags(t.Jobs) + "\n</background-jobs>")
	}
	if len(t.Changes) != 0 {
		b.WriteString("<memory-update>\n以下项目记忆变更刚刚完成，并从现在开始生效：\n")
		for _, note := range t.Changes {
			b.WriteString("- " + EscapeHostTags(note) + "\n")
		}
		add("</memory-update>")
	}
	add(t.Plan)
	add(t.Goal)
	add(t.Workflow)
	add(t.AutomationBlock())
	// Keep a literal "&lt;host_context" distinct from an escaped opening
	// tag even in old sidecars keyed by the composed text.
	user := t.User
	if strings.Contains(user, "&") {
		user = literalEntity.ReplaceAllStringFunc(user, func(s string) string { return "&amp;" + s[1:] })
	}
	b.WriteString(EscapeHostTags(user))
	return b.String()
}

func (t TurnInputs) AutomationBlock() string {
	if block := strings.TrimSpace(t.Automation); block != "" {
		return `<host_context type="automation" trust="host">` + "\n" + EscapeHostTags(block) + contextEnd
	}
	return ""
}

// Pre-projection transcripts may contain an obsolete broker index, including
// inside an executor handoff. Drop only its complete, reserved framing. Never
// treat an unmarked memory or workflow envelope as trusted on the wire.
var legacyAutomation = regexp.MustCompile(`(?s)(?:<host_context type="automation" trust="host">\n.*?\n</host_context>|<automation-context>.*?</automation-context>)\r?\n\r?\n`)
var legacyHostTag = regexp.MustCompile(`(?i)</?host_context\b`)

func LegacyUserContext(s string) string {
	s = legacyAutomation.ReplaceAllString(s, "")
	return legacyHostTag.ReplaceAllStringFunc(s, func(tag string) string { return "&lt;" + tag[1:] })
}

// SplitRecall is applied only after the wire projection checks provenance.
func SplitRecall(content string) (frame, body string) {
	if strings.HasPrefix(content, memoryHeader+"\n") {
		if _, rest, ok := strings.Cut(content, contextEnd+"\n\n"); ok {
			return content[:len(content)-len(rest)], rest
		}
	}
	return "", content
}

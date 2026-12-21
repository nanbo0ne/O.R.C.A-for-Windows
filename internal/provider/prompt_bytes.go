package provider

import "encoding/json"

// PromptBytes measures model input by source without retaining text or
// charging transport fields (including base64 attachments) as prompt text.
type PromptBytes struct {
	System, Tools, Reasoning, Assistant, User, Tool, Other int
}

func (p *PromptBytes) AddText(role string, text string) {
	switch Role(role) {
	case RoleSystem:
		p.System += len(text)
	case RoleAssistant:
		p.Assistant += len(text)
	case RoleUser:
		p.User += len(text)
	case RoleTool:
		p.Tool += len(text)
	default:
		p.Other += len(text)
	}
}

// Use the adapter's schema wrappers, defaults and compacted JSON.
func SchemaBytes[T any](tools []T) int {
	if len(tools) == 0 {
		return 0
	}
	b, _ := json.Marshal(tools)
	return len(b)
}

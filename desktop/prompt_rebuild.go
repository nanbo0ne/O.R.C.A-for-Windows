package main

import (
	"strings"

	"github.com/nanbo0ne/O.R.C.A-for-Windows/internal/agent"
	"github.com/nanbo0ne/O.R.C.A-for-Windows/internal/control"
	"github.com/nanbo0ne/O.R.C.A-for-Windows/internal/provider"
)

func resumeWithControllerSystem(ctrl *control.Controller, carried []provider.Message, path string, previous ...*control.Controller) {
	if ctrl == nil {
		return
	}
	if len(carried) == 0 {
		if path != "" {
			ctrl.SetSessionPath(path)
		}
		return
	}
	// Only the leading system slot belongs to the host. Legacy checkpoints
	// start at the first user message; the agent supplies their prefix on
	// the wire. Later system messages are part of the conversation.
	messages := carried
	if carried[0].Role == provider.RoleSystem {
		messages = withFreshSystemPrompt(carried, systemPromptFrom(ctrl.History()))
	}
	session := &agent.Session{Messages: messages}
	if len(previous) > 0 && previous[0] != nil {
		session = previous[0].SessionWithContext(messages)
	}
	ctrl.Resume(session, path)
}

func systemPromptFrom(messages []provider.Message) string {
	if len(messages) > 0 && messages[0].Role == provider.RoleSystem {
		return messages[0].Content
	}
	return ""
}

func withFreshSystemPrompt(messages []provider.Message, system string) []provider.Message {
	// Replace the entire slot even when the new controller has no prompt.
	// Never inherit a previous role's instructions, signatures or attachments.
	host := provider.Message{Role: provider.RoleSystem, Content: system}
	if len(messages) > 0 && messages[0].Role == provider.RoleSystem {
		out := append([]provider.Message(nil), messages...)
		out[0] = host
		return out
	}
	if strings.TrimSpace(system) == "" {
		return messages
	}
	return append([]provider.Message{host}, messages...)
}

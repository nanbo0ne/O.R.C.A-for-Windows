package agent

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
	"unicode/utf8"

	"github.com/nanbo0ne/O.R.C.A-for-Windows/internal/event"
	"github.com/nanbo0ne/O.R.C.A-for-Windows/internal/tool"
)

type asyncAsker interface {
	AskAsync(context.Context, []event.AskQuestion, func([]event.AskAnswer) string) error
}

func RegisterInteractiveTools(reg *tool.Registry) {
	reg.Add(optionalQuestion{})
	reg.Add(progressMessage{})
}

type optionalQuestion struct{}

func (optionalQuestion) Name() string   { return "request_user_input_async" }
func (optionalQuestion) ReadOnly() bool { return true }
func (optionalQuestion) Description() string {
	return "Post one optional preference card in this conversation and continue independent work. Replies arrive as user guidance during this turn only. Never use this to request authorization. Use ask for a blocking decision."
}
func (optionalQuestion) Schema() json.RawMessage { return NewAskTool().Schema() }
func (optionalQuestion) Execute(ctx context.Context, raw json.RawMessage) (string, error) {
	return askQuestions(ctx, raw, true)
}

type progressMessage struct{}

func (progressMessage) Name() string   { return "send_message_to_user_async" }
func (progressMessage) ReadOnly() bool { return true }
func (progressMessage) Description() string {
	return "Post a short, important factual progress update in this conversation only. Not a system notification, question, request for permissions, or final answer. Do not include secrets."
}
func (progressMessage) Schema() json.RawMessage {
	return json.RawMessage(`{"type":"object","properties":{"message":{"type":"string","minLength":1,"maxLength":600}},"required":["message"],"additionalProperties":false}`)
}
func (progressMessage) Execute(ctx context.Context, raw json.RawMessage) (string, error) {
	var p struct {
		Message string `json:"message"`
	}
	if err := json.Unmarshal(raw, &p); err != nil {
		return "", err
	}
	message := strings.TrimSpace(p.Message)
	if message == "" || utf8.RuneCountInString(message) > 600 {
		return "", errors.New("expected a message of 1 to 600 characters")
	}
	if err := ctx.Err(); err != nil {
		return "", err
	}
	_, sink, asker, ok := CallContext(ctx)
	if !ok || sink == nil || asker == nil {
		return "", errors.New("no interactive session; message was not posted")
	}
	sink.Emit(event.Event{Kind: event.Notice, Level: event.LevelInfo, Text: "O.R.C.A. · " + message})
	return "Posted to this conversation.", nil
}

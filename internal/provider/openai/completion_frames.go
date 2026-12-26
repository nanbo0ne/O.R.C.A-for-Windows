package openai

import (
	"bufio"
	"bytes"
	"encoding/json"
	"errors"
	"io"
	"strings"
)

const (
	maxStreamEvent = 1 << 20
	maxJSONReply   = 8 << 20
)

// Some servers ignore stream=true or send an incorrect Content-Type. Inspect
// the first nonblank line rather than issuing a second (potentially billed) POST.
type completionFrames struct {
	scanner    *bufio.Scanner
	started    bool
	whole      bool
	errorEvent bool
}

func newCompletionFrames(r io.Reader) *completionFrames {
	s := bufio.NewScanner(r)
	s.Buffer(make([]byte, 0, 64*1024), maxJSONReply)
	return &completionFrames{scanner: s}
}

// A nil frame without an error means EOF, not a successful completion.
func (f *completionFrames) next() ([]byte, error) {
	var data []byte
	for f.scanner.Scan() {
		line := bytes.TrimSpace(f.scanner.Bytes())
		if !f.started {
			line = bytes.TrimSpace(bytes.TrimPrefix(line, []byte("\ufeff")))
			if len(line) == 0 {
				continue
			}
			f.started = true
			f.whole = line[0] == '{'
		}
		if f.whole {
			if len(data)+len(line)+1 > maxJSONReply {
				return nil, errors.New("JSON completion too large")
			}
			data = append(data, line...)
			data = append(data, '\n')
			continue
		}
		if len(line) == 0 {
			if len(data) > 0 {
				return data, nil
			}
			if f.errorEvent {
				return nil, errors.New("server sent an error event")
			}
			continue
		}
		field, value, _ := bytes.Cut(line, []byte(":"))
		value = bytes.TrimSpace(value)
		switch string(field) {
		case "event":
			f.errorEvent = bytes.Equal(value, []byte("error"))
		case "data":
			if len(value) == 0 && len(data) == 0 {
				continue
			}
			if len(data)+len(value)+1 > maxStreamEvent {
				return nil, errors.New("stream event too large")
			}
			// Keep supporting endpoints that omit the SSE blank line between
			// self-contained deltas. Join multiline data fields only within an event.
			if len(data) == 0 && (bytes.Equal(value, []byte("[DONE]")) || json.Valid(value)) {
				return value, nil
			}
			data = append(data, value...)
			data = append(data, '\n')
		case "", "id", "retry": // comment, event id or reconnect hint
		default:
			if !bytes.Contains(line, []byte(":")) || line[0] == '<' {
				return nil, errors.New("unexpected chat completion response")
			}
		}
	}
	if f.errorEvent && len(data) == 0 {
		return nil, errors.New("server sent an error event")
	}
	return data, f.scanner.Err()
}

type streamResponse struct {
	Choices []struct {
		Delta        *responseMessage `json:"delta"`
		Message      *responseMessage `json:"message"`
		FinishReason *string          `json:"finish_reason"`
	} `json:"choices"`
	Usage   *wireUsage      `json:"usage"`
	Error   json.RawMessage `json:"error"`
	Message string          `json:"message"`
}

type responseMessage struct {
	Role             string             `json:"role"`
	Content          string             `json:"content"`
	ReasoningContent *string            `json:"reasoning_content"`
	Reasoning        json.RawMessage    `json:"reasoning"`
	ToolCalls        []responseToolCall `json:"tool_calls"`
}

func (m responseMessage) reasoning() *string {
	// vLLM renamed reasoning_content to reasoning. Do not emit both aliases
	// or discard a deliberately empty DeepSeek reasoning block.
	if len(m.Reasoning) > 0 && m.Reasoning[0] == '"' && (m.ReasoningContent == nil || *m.ReasoningContent == "") {
		var reason string
		if json.Unmarshal(m.Reasoning, &reason) == nil {
			return &reason
		}
	}
	return m.ReasoningContent
}

func (r streamResponse) errorMessage(errorEvent bool) string {
	if len(r.Error) == 0 || string(r.Error) == "null" {
		if errorEvent {
			if strings.TrimSpace(r.Message) != "" {
				return r.Message
			}
			return "server sent an error event"
		}
		return ""
	}
	var e struct {
		Message string `json:"message"`
	}
	if r.Error[0] == '"' {
		_ = json.Unmarshal(r.Error, &e.Message)
	} else {
		_ = json.Unmarshal(r.Error, &e)
	}
	if strings.TrimSpace(e.Message) == "" {
		return "server reported a completion error"
	}
	return e.Message
}

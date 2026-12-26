package openai

import (
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"slices"
	"strings"

	"github.com/nanbo0ne/O.R.C.A-for-Windows/internal/provider"
)

// A missing delta index is not index zero. Full messages, unlike deltas, have
// an ordered array of independent calls and need no index at all.
type responseToolCall struct {
	Index    *int   `json:"index"`
	ID       string `json:"id"`
	Type     string `json:"type"`
	Function struct {
		Name      string          `json:"name"`
		Arguments json.RawMessage `json:"arguments"`
	} `json:"function"`
}

func (tc responseToolCall) arguments() (string, error) {
	raw := tc.Function.Arguments
	if len(raw) == 0 || string(raw) == "null" {
		return "", nil
	}
	if raw[0] == '{' {
		return string(raw), nil // preserve numeric precision and original keys
	}
	var fragment string
	if err := json.Unmarshal(raw, &fragment); err != nil {
		return "", errors.New("invalid tool argument fragment")
	}
	return fragment, nil
}

type pendingTool struct {
	id, name string
	args     strings.Builder
	started  bool
}

type pendingTools map[int]*pendingTool

func (p pendingTools) index(tc responseToolCall, pos int, full bool) (int, error) {
	if full {
		return pos, nil
	}
	if tc.Index != nil {
		if *tc.Index < 0 {
			return 0, errors.New("negative tool call index")
		}
		return *tc.Index, nil
	}
	if tc.ID != "" {
		for index, cur := range p {
			if tc.ID == cur.id {
				return index, nil
			}
		}
	}
	if len(p) == 0 || pos > 0 || (tc.ID != "" && tc.Function.Name != "") {
		for index := 0; ; index++ {
			if p[index] == nil {
				return index, nil
			}
		}
	}
	if len(p) == 1 {
		for index := range p {
			return index, nil
		}
	}
	return 0, errors.New("ambiguous tool call delta without index or matching id")
}

func (p pendingTools) add(tc responseToolCall, pos int, full bool) (*provider.ToolCall, error) {
	if tc.Type != "" && tc.Type != "function" {
		return nil, errors.New("unsupported tool call type")
	}
	index, err := p.index(tc, pos, full)
	if err != nil {
		return nil, err
	}
	fragment, err := tc.arguments()
	if err != nil {
		return nil, err
	}
	cur := p[index]
	if cur == nil {
		cur = &pendingTool{}
		p[index] = cur
	}
	// LM Studio can split the id and name as well as the arguments. Other
	// servers repeat the same metadata with every argument fragment.
	if tc.ID != "" && tc.ID != cur.id {
		if cur.started {
			return nil, errors.New("tool call id changed after start")
		}
		cur.id += tc.ID
	}
	if name := tc.Function.Name; name != "" && name != cur.name {
		if cur.started {
			return nil, errors.New("tool call name changed after start")
		}
		cur.name += name
	}
	cur.args.WriteString(fragment)
	// Missing IDs are assigned only once the server can no longer supply one.
	// Never give the UI a provisional id that differs from the completed call.
	if !cur.started && cur.id != "" && cur.name != "" && cur.args.Len() > 0 {
		cur.started = true
		return &provider.ToolCall{ID: cur.id, Name: cur.name}, nil
	}
	return nil, nil
}

// Validate the entire batch before releasing any executable call. Missing
// arguments are not equivalent to an explicitly supplied empty object.
func (p pendingTools) complete(finish string) ([]int, error) {
	if len(p) == 0 {
		if finish == "tool_calls" {
			return nil, errors.New("tool call finish without a tool call")
		}
		return nil, nil
	}
	if finish != "" && finish != "stop" && finish != "tool_calls" {
		return nil, errors.New("tool calls ended without a successful finish")
	}
	used := make(map[string]bool, len(p))
	for _, cur := range p {
		args := cur.args.String()
		if strings.TrimSpace(cur.name) == "" || !strings.HasPrefix(strings.TrimSpace(args), "{") || !json.Valid([]byte(args)) {
			return nil, errors.New("missing tool name or invalid JSON object arguments")
		}
		if cur.id != "" {
			if used[cur.id] {
				return nil, errors.New("duplicate tool call id")
			}
			used[cur.id] = true
		}
	}
	order := slices.Sorted(maps.Keys(p))
	for _, index := range order {
		cur := p[index]
		if cur.id == "" {
			cur.id = fmt.Sprintf("call_%d", index)
			for suffix := 1; used[cur.id]; suffix++ {
				cur.id = fmt.Sprintf("call_%d_%d", index, suffix)
			}
			used[cur.id] = true
		}
	}
	return order, nil
}

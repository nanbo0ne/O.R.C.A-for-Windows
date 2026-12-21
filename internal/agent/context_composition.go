package agent

import (
	"github.com/nanbo0ne/O.R.C.A-for-Windows/internal/provider"
)

// ContextComposition holds estimated token weights, not billed tokens.
type ContextComposition struct {
	System    int `json:"system"`
	Tools     int `json:"tools"`
	Reasoning int `json:"reasoning"`
	Assistant int `json:"assistant"`
	User      int `json:"user"`
	Tool      int `json:"tool"`
	Other     int `json:"other"`
}

func estimateComposition(p provider.PromptBytes) *ContextComposition {
	if p == (provider.PromptBytes{}) {
		return nil
	}
	// Round only once per category; keep a short nonempty source visible.
	weight := func(n int) int {
		if n == 0 {
			return 0
		}
		return max(1, estimateTokensFromBytes(n))
	}
	return &ContextComposition{
		System: weight(p.System), Tools: weight(p.Tools), Reasoning: weight(p.Reasoning),
		Assistant: weight(p.Assistant), User: weight(p.User), Tool: weight(p.Tool), Other: weight(p.Other),
	}
}

// ContextComposition follows the same invalidation boundary as occupancy.
// Events supply an ID so auxiliary receipts cannot masquerade as main input.
func (s *Session) ContextComposition(requestID string) *ContextComposition {
	s.mu.RLock()
	defer s.mu.RUnlock()
	id := s.usage.ContextRequestID
	if id == "" || requestID != "" && requestID != id {
		return nil
	}
	r := s.usage.Requests[id]
	if !r.Context || r.Composition == nil {
		return nil
	}
	c := *r.Composition
	return &c
}

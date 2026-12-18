package agent

// TurnPerformance covers the main model calls of one user turn. Auxiliary
// requests remain in session totals, but must not inflate interactive speed.
type TurnPerformance struct {
	TurnID           string   `json:"turnId"`
	TTFTMs           *float64 `json:"ttftMs"`
	OutputTPS        *float64 `json:"outputTPS"`
	DecodeMs         float64  `json:"decodeMs"`
	CompletionTokens int      `json:"completionTokens"`
	ReasoningTokens  *int     `json:"reasoningTokens"`
	ReasoningMs      *float64 `json:"reasoningMs"`
	ReasoningPartial bool     `json:"reasoningPartial"`
	Samples          int      `json:"samples"`
	Requests         int      `json:"requests"`
}

func (u *sessionUsage) latestPerformance() *TurnPerformance {
	// Display boundaries survive compaction, save/reload and prefix forks.
	// Select the turn first, even when it has no tokens yet.
	var id string
	var boundary int
	for turn, n := range u.TurnBoundaries {
		if n > boundary {
			id, boundary = turn, n
		} else if n == boundary {
			id = "" // Ambiguous legacy boundaries cannot identify a turn.
		}
	}
	if id == "" {
		return nil
	}
	p := &TurnPerformance{TurnID: id}
	var measuredTokens int
	for _, key := range u.Order {
		r := u.Requests[key]
		if r.MainTurnID != "" {
			if r.MainTurnID != id {
				continue
			}
		} else if !r.Context || r.HistoryBoundary == nil || *r.HistoryBoundary < boundary {
			continue // Pre-upgrade main requests have only a display boundary.
		}
		p.Requests++
		if p.TTFTMs == nil {
			p.TTFTMs = copyMeasurement(r.TTFTMs)
		}
		usage := r.Usage
		// A missing timer does not invalidate the receipt. Only matched
		// (tokens, elapsed) pairs may contribute to speed, however.
		if usage != nil && usage.CompletionTokens > 0 {
			// Provider completion counts already include reasoning.
			p.CompletionTokens += usage.CompletionTokens
			if r.DecodeMs != nil && *r.DecodeMs > 0 {
				p.Samples++
				p.DecodeMs += *r.DecodeMs
				measuredTokens += usage.CompletionTokens
			}
		}
		known := usage != nil && (usage.ReasoningTokensAvailable || usage.ReasoningTokens > 0)
		if known {
			if p.ReasoningTokens == nil {
				p.ReasoningTokens = new(int)
			}
			*p.ReasoningTokens += usage.ReasoningTokens
		} else {
			p.ReasoningPartial = true
		}
		if r.ReasoningMs != nil || known && usage.ReasoningTokens == 0 {
			if p.ReasoningMs == nil {
				p.ReasoningMs = new(float64)
			}
			if r.ReasoningMs != nil {
				*p.ReasoningMs += *r.ReasoningMs
			}
		} else {
			p.ReasoningPartial = true
		}
	}
	if p.DecodeMs > 0 {
		tps := float64(measuredTokens) * 1000 / p.DecodeMs
		p.OutputTPS = &tps
	}
	return p
}

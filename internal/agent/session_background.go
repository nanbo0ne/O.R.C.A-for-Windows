package agent

import (
	"context"

	"github.com/nanbo0ne/O.R.C.A-for-Windows/internal/provider"
)

// AppendJobIDs lets the session track superseded jobs without retaining the
// continuation, tool permits or a copy of the entire job registry.
func (w *BackgroundWait) AppendJobIDs(ids []string) []string {
	for _, launch := range w.launches {
		ids = append(ids, launch.job.ID)
	}
	return ids
}

// RecordSteer appends accepted text after the complete tool batch, before
// publishing the wait. Only this append may advance the parked history fence.
func (w *BackgroundWait) RecordSteer(ctx context.Context, a *Agent, text string) (string, error) {
	if w.owner != a || a.Session() != w.session {
		return "", ErrStaleBackground
	}
	s := w.session
	s.mu.Lock()
	defer s.mu.Unlock()
	if err := ctx.Err(); err != nil {
		return "", err
	}
	if s.historyRevision != w.revision || len(s.Messages) != w.length {
		return "", ErrStaleBackground
	}
	id := s.addMessageLocked(provider.Message{Role: provider.RoleUser, Content: midTurnSteerMessage(text)}, text, false)
	w.length++
	return id, nil
}

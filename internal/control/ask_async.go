package control

import (
	"context"
	"errors"

	"github.com/nanbo0ne/O.R.C.A-for-Windows/internal/agent"
	"github.com/nanbo0ne/O.R.C.A-for-Windows/internal/event"
)

// An optional question never pauses the task clock or holds the approval
// mutex while waiting. A later approval takes priority in the desktop UI.
func (c *Controller) AskAsync(ctx context.Context, questions []event.AskQuestion, format func([]event.AskAnswer) string) error {
	turn, life := agent.ParentTurn(ctx)
	if turn == "" || life == nil || format == nil || ctx.Err() != nil {
		return errors.New("optional questions require a live turn")
	}
	if !c.promptMu.TryLock() {
		return errors.New("another decision is pending")
	}
	defer c.promptMu.Unlock()
	c.mu.Lock()
	if !c.running || c.cancelRequested || c.activeTurnID != turn || len(c.asks) != 0 || len(c.approvals) != 0 || c.executor == nil || life.Err() != nil {
		c.mu.Unlock()
		return errors.New("turn ended or a question is already pending")
	}
	id := nextPromptID()
	c.asks[id] = pendingAsk{turn: turn, questions: questions, format: format}
	c.mu.Unlock()
	context.AfterFunc(life, func() {
		c.mu.Lock()
		delete(c.asks, id)
		c.mu.Unlock()
	})
	c.sink.Emit(event.Event{Kind: event.AskRequest, TurnID: turn, Ask: event.Ask{ID: id, Async: true, Questions: questions}})
	return nil
}

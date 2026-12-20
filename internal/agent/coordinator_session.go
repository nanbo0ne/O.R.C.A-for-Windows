package agent

import (
	"context"
	"errors"

	"github.com/nanbo0ne/O.R.C.A-for-Windows/internal/nilutil"
	"github.com/nanbo0ne/O.R.C.A-for-Windows/internal/provider"
)

// Planner history and paging references belong to a particular executor
// lifetime. A restored session can reuse both the path and conversation ID;
// its tool permit still advances, even when the executor has no result store.
type plannerState struct {
	session *Session
	agent   *Agent
	owner   string
	parent  string
	permit  toolPermit
}

func (p *plannerState) close() {
	if p != nil && p.agent != nil {
		p.agent.runtimeTools.Close()
	}
}

// ResetPlanner retires only the private planning state, never the executor.
// It may run during a pending provider request or permission prompt.
func (c *Coordinator) ResetPlanner() {
	c.mu.Lock()
	p, cancel := c.state, c.cancelPlanner
	c.state, c.initial, c.cancelPlanner = nil, nil, nil
	c.mu.Unlock()
	if cancel != nil {
		cancel()
	}
	p.close()
}

func (c *Coordinator) beginTurn(ctx context.Context, cancel context.CancelFunc) (*plannerState, error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.running {
		return nil, errors.New("coordinator turn already running")
	}
	if c.executor == nil || c.executor.Session() == nil {
		return nil, errors.New("coordinator requires an executor session")
	}
	permit := c.executor.toolPermit()
	if c.executor.runtimeTools != nil && permit.store == nil {
		return nil, errors.New("executor tool runtime closed")
	}
	owner, parent := c.executor.Session().ConversationID(), ParentSession(ctx)
	p := c.state
	if p == nil || p.owner != owner || p.parent != parent || !p.permit.matches(permit) {
		p.close()
		session := c.initial
		c.initial = nil
		if session == nil {
			session = NewSession(c.plannerPrompt)
		}
		p = &plannerState{session: session, owner: owner, parent: parent, permit: permit}
		if c.plannerTools != nil {
			reg := c.plannerTools
			opts := c.plannerOptions
			if permit.store != nil && reg.Len() != 0 {
				reg = FilterRegistry(reg, nil)
				opts.RuntimeTools = newResultRuntime(reg)
			}
			if nilutil.IsNil(opts.Gate) {
				opts.Gate = nil
			}
			opts.Gate = delegatedAccess{parent: c.executor, permit: permit, child: opts.Gate}
			opts.PauseWait = func(ctx context.Context) error {
				if wait := c.plannerOptions.PauseWait; wait != nil {
					if err := wait(ctx); err != nil {
						return err
					}
				}
				return c.checkPlanner(p)
			}
			p.agent = New(c.planner, reg, session, opts, plannerSink(c.sink))
		}
		c.state = p
	}
	c.running = true
	c.cancelPlanner = cancel
	return p, nil
}

func (c *Coordinator) endTurn() {
	c.mu.Lock()
	c.running = false
	c.cancelPlanner = nil
	c.mu.Unlock()
}

func (c *Coordinator) checkPlanner(p *plannerState) error {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.state != p || !p.permit.matches(c.executor.toolPermit()) || p.owner != c.executor.Session().ConversationID() {
		return errors.New("planner session or permissions changed; retry the turn")
	}
	return nil
}

func plannerSeed(s *Session, executor *Agent) (*Session, string) {
	if s == nil || executor != nil && s == executor.Session() {
		return NewSession(DefaultPlannerPrompt), DefaultPlannerPrompt
	}
	var prompt string
	if ms := s.Snapshot(); len(ms) > 0 && ms[0].Role == provider.RoleSystem {
		prompt = ms[0].Content
	}
	// Only a fresh, independent seed can be adopted. No previous owner can
	// be established for an externally supplied planner transcript.
	if s.HasContent() {
		s = NewSession(prompt)
	}
	return s, prompt
}

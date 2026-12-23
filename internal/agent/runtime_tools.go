package agent

import (
	"context"
	"sync"

	"github.com/nanbo0ne/O.R.C.A-for-Windows/internal/jobs"
	"github.com/nanbo0ne/O.R.C.A-for-Windows/internal/provider"
	"github.com/nanbo0ne/O.R.C.A-for-Windows/internal/tool"
	"github.com/nanbo0ne/O.R.C.A-for-Windows/internal/tool/resultstore"
)

// RuntimeTools owns capabilities that must never outlive their controller or
// cross a session / permission boundary. A caller keeps the store it started
// with, so a late result cannot be retained by a new conversation.
type RuntimeTools struct {
	mu             sync.Mutex
	reg            *tool.Registry
	results        *resultstore.Store
	catalog        *ToolSearch
	ResetProcesses func()
	CloseProcesses func()
	BindContext    func(context.Context, string, Gate) context.Context
	DrainCommands  func(context.Context, string) string
}

func newResultRuntime(reg *tool.Registry) *RuntimeTools {
	r := &RuntimeTools{reg: reg, results: resultstore.New()}
	reg.Add(r.results.Tool())
	return r
}

// FocusLocalTools enables progressive discovery and returns the names that
// need indexing in the stable prompt. The registry and gates stay intact.
func (r *RuntimeTools) FocusLocalTools() []string {
	if r == nil || r.catalog == nil {
		return nil
	}
	r.catalog.EnableFocusedSurface()
	return r.catalog.DeferredLocalNames()
}

func (a *Agent) commandNotice(ctx context.Context) string {
	if a.runtimeTools == nil || a.runtimeTools.DrainCommands == nil {
		return ""
	}
	if a.jobs != nil {
		ctx = jobs.WithManager(ctx, a.jobs)
	}
	return a.runtimeTools.DrainCommands(ctx, ParentSession(ctx))
}

func NewRuntimeTools(reg *tool.Registry) *RuntimeTools {
	r := newResultRuntime(reg)
	r.catalog = NewToolSearch(reg)
	reg.Add(r.catalog)
	reg.Add(clockTool{})
	for _, op := range []goalTool{"create_goal", "get_goal", "update_goal"} {
		reg.Add(op)
	}
	return r
}

func (r *RuntimeTools) store() *resultstore.Store {
	if r == nil {
		return nil
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.results
}

func (r *RuntimeTools) Close() {
	r.reset(true)
}

func (r *RuntimeTools) reset(closing bool) {
	if r == nil {
		return
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.results == nil {
		return
	}
	r.results.Close()
	r.results = nil
	if r.catalog != nil {
		r.catalog.reset()
	}
	if closing {
		if r.CloseProcesses != nil {
			r.CloseProcesses()
		}
		return
	}
	if r.ResetProcesses != nil {
		r.ResetProcesses()
	}
	r.results = resultstore.New()
	r.reg.Add(r.results.Tool())
}

func (a *Agent) ResetToolState() {
	a.invalidateToolState()
	// Only session boundaries retire legacy background jobs. Drain their
	// event sinks without holding the permission lock.
	if a.jobs != nil {
		a.jobs.Reset()
	}
}

func (a *Agent) invalidateToolState() {
	a.gateMu.Lock()
	defer a.gateMu.Unlock()
	a.toolEpoch++
	a.runtimeTools.reset(false)
	a.evidence.RetireCommands()
}

type toolPermit struct {
	gate            Gate
	store           *resultstore.Store
	epoch, revision uint64
}

func (a *Agent) toolPermit() toolPermit {
	a.gateMu.RLock()
	defer a.gateMu.RUnlock()
	return toolPermit{gate: a.gate, store: a.runtimeTools.store(), epoch: a.toolEpoch, revision: a.gateRevision}
}

func (p toolPermit) matches(other toolPermit) bool {
	return p.epoch == other.epoch && p.revision == other.revision && p.store == other.store
}

func staleToolCall() toolOutcome {
	return toolOutcome{output: "blocked: session or tool permissions changed; issue a new request", errMsg: "tool context changed", blocked: true}
}

func (a *Agent) currentGate() Gate {
	a.gateMu.RLock()
	defer a.gateMu.RUnlock()
	return a.gate
}

func (a *Agent) toolSchemas() []provider.ToolSchema {
	if a.runtimeTools != nil && a.runtimeTools.catalog != nil {
		return a.runtimeTools.catalog.Schemas()
	}
	return a.tools.Schemas()
}

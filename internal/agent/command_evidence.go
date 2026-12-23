package agent

import (
	"context"
	"encoding/json"
	"errors"
	"strings"

	"github.com/nanbo0ne/O.R.C.A-for-Windows/internal/evidence"
	"github.com/nanbo0ne/O.R.C.A-for-Windows/internal/jobs"
	"github.com/nanbo0ne/O.R.C.A-for-Windows/internal/provider"
	"github.com/nanbo0ne/O.R.C.A-for-Windows/internal/tool"
	"github.com/nanbo0ne/O.R.C.A-for-Windows/internal/tool/builtin"
)

type commandEvidence struct {
	key, blocked string
	atRoot       bool
}

const extractionPrefix = "extract\x00"

func extractionWriteKey(tool, shell, dir, command string) string {
	if extraction := evidence.ArchiveExtractionKey(command); extraction != "" {
		return extractionPrefix + tool + "\x00" + shell + "\x00" + dir + "\x00" + extraction
	}
	return ""
}

func (a *Agent) observeExtraction(ctx context.Context, call provider.ToolCall, t tool.Tool) context.Context {
	key, _ := repeatSuccessSignature(call, t)
	if !strings.HasPrefix(key, extractionPrefix) {
		return ctx
	}
	return builtin.WithBashJobObserver(ctx, func(job *jobs.Job) {
		if a.backgroundExtractions == nil {
			a.backgroundExtractions = make(map[string]*jobs.Job)
		}
		a.backgroundExtractions[key] = job
	})
}

func commandWriteKey(shell, dir, command string) string {
	if key := extractionWriteKey("exec_command", shell, dir, command); key != "" {
		return key
	}
	// Quoted whitespace and line breaks can change the bytes being written.
	return "exec_command\x00" + shell + "\x00" + dir + "\x00" + strings.TrimSpace(command)
}

func (l *commandEvidence) bind(ctx context.Context, a *Agent, call provider.ToolCall, t tool.Tool) context.Context {
	var args struct{ Command, Workdir string }
	if json.Unmarshal([]byte(call.Arguments), &args) != nil {
		return ctx
	}
	l.atRoot = args.Workdir == "" || args.Workdir == "."
	l.key, _ = repeatSuccessSignature(call, t)
	return builtin.WithCommandLaunchCheck(ctx, func(shell, dir string, root bool) error {
		l.atRoot = root
		if l.key != "" {
			l.key = commandWriteKey(shell, dir, args.Command)
			if reason, blocked := a.repeatKeyBlock(call.Name, l.key); blocked {
				l.blocked = reason
				return errors.New(reason)
			}
		}
		return nil
	})
}

// Serialize only the receipt commit with gate changes, never the actual
// command or poll. A relaxed gate preserves the same live process store.
func (a *Agent) recordCommandEvidence(permit toolPermit, call provider.ToolCall, result string, err error, key string, atRoot ...bool) evidence.CommandUpdate {
	a.gateMu.RLock()
	defer a.gateMu.RUnlock()
	if permit.epoch != a.toolEpoch || permit.store != a.runtimeTools.store() ||
		(permit.store == nil && permit.revision != a.gateRevision) {
		return evidence.CommandUpdate{}
	}
	return a.evidence.RecordCommandResult(call.Name, json.RawMessage(call.Arguments), result, err, key, atRoot...)
}

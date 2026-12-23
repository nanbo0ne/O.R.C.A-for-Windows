package permission

import (
	"encoding/json"
	"path/filepath"
	"runtime"
	"strings"
)

func (g *Gate) snapshotRules() Policy {
	g.mu.Lock()
	defer g.mu.Unlock()
	return g.Policy.Snapshot()
}

// Child and controller must ask about the same operation. Never substitute a
// parent's fallback Allow, bypass or a different workspace for a child's Ask.
func (g *Gate) CanRelayApproval(parent *Gate, name string, args json.RawMessage, readOnly bool) bool {
	if g == nil || g.Approver != nil || g.Bypass || g.AutoReviewer != nil ||
		parent == nil || parent.Approver == nil || parent.Bypass || delegationTool(name) {
		return false
	}
	child, owner := g.snapshotRules(), parent.snapshotRules()
	if child.WorkspaceDir != owner.WorkspaceDir {
		return false
	}
	subject, err := child.ApprovalSubject(name, args)
	if err != nil {
		return false
	}
	d, source := child.DecideSubjectDetailed(name, readOnly, subject)
	if d != Ask || source != DecisionAskRule {
		return false
	}
	target, err := owner.ApprovalSubject(name, args)
	if err != nil || target != subject {
		return false
	}
	d, source = owner.DecideSubjectDetailed(name, readOnly, target)
	return d == Ask && source == DecisionAskRule
}

// CommandDirectory uses the same relative path base as the approval subject.
// Legacy shells cannot select a workdir in their arguments.
func (g *Gate) CommandDirectory(name string, args json.RawMessage) string {
	var scope commandScope
	if name == "exec_command" {
		_ = json.Unmarshal(args, &scope)
	}
	if scope.Workdir == "" {
		scope.Workdir = "."
	}
	dir := filepath.Clean(scope.Workdir)
	if g != nil {
		dir = g.snapshotRules().fileSubject(dir)
	}
	if runtime.GOOS == "windows" {
		dir = strings.ToLower(dir)
	}
	return dir
}

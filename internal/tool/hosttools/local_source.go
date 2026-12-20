package hosttools

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"runtime"
	"strings"

	"github.com/nanbo0ne/O.R.C.A-for-Windows/internal/agent"
	"github.com/nanbo0ne/O.R.C.A-for-Windows/internal/nilutil"
	"github.com/nanbo0ne/O.R.C.A-for-Windows/internal/permission"
)

type workspaceReadGateKey struct{}
type workspaceReadGate struct{ gate agent.Gate }

// WithWorkspaceReadGate binds a host-owned interactive read_file gate to this turn.
// It does not authorize image export; that always uses TaskImageResolver.
func WithWorkspaceReadGate(ctx context.Context, gate agent.Gate) context.Context {
	return context.WithValue(ctx, workspaceReadGateKey{}, workspaceReadGate{gate})
}

// Fold restrictive rules only. A different spelling must never widen a grant.
func workspaceRuleSubject(s string) string {
	s = strings.TrimPrefix(filepath.ToSlash(s), "./")
	if runtime.GOOS == "windows" || runtime.GOOS == "darwin" {
		s = strings.ToLower(s)
	}
	return s
}

func workspaceReadRestrictions(rules []permission.Rule) []permission.Rule {
	var out []permission.Rule
	for _, rule := range rules {
		if rule.Tool == "read_file" {
			rule.Subject = workspaceRuleSubject(rule.Subject)
			out = append(out, rule)
		}
	}
	return out
}

func approveWorkspaceRead(ctx context.Context, gate agent.Gate, root, rel, purpose string, vision bool) error {
	if host, ok := ctx.Value(workspaceReadGateKey{}).(workspaceReadGate); ok {
		gate = host.gate
	}
	if nilutil.IsNil(gate) {
		return fmt.Errorf("workspace read_file permission gate is unavailable")
	}
	path := filepath.Join(root, rel)
	// A relative deny/ask must not disappear when a workspace path is
	// normalized to an absolute path (or vice versa).
	if g, ok := gate.(*permission.Gate); ok {
		restrictions := permission.Policy{Deny: workspaceReadRestrictions(g.Policy.Deny), Ask: workspaceReadRestrictions(g.Policy.Ask)}
		ask := false
		for _, alias := range []string{path, rel} {
			_, source := restrictions.DecideSubjectDetailed("read_file", !vision, workspaceRuleSubject(alias))
			if source == permission.DecisionDenyRule {
				return fmt.Errorf("read_file denied by workspace path policy")
			}
			ask = ask || source == permission.DecisionAskRule
		}
		if !g.Bypass && nilutil.IsNil(g.Approver) && (ask || g.Policy.DecideSubject("read_file", !vision, path) == permission.Ask) {
			return fmt.Errorf("workspace read_file approval requires an interactive host")
		}
		if ask && !g.Bypass {
			// Keep the actual path on the card. Never copy a live gate or
			// mutate its policy to turn an equivalent alias into an Ask.
			local := permission.NewGate(permission.Policy{Ask: []permission.Rule{{Tool: "read_file"}}}, g.Approver)
			local.OnRemember = g.OnRemember
			gate = local
		}
	}
	args, _ := json.Marshal(map[string]any{"path": path, "workspace_path": filepath.ToSlash(rel), "purpose": purpose, "render_for_vision": vision})
	allowed, reason, err := gate.Check(ctx, "read_file", args, !vision)
	if err != nil {
		return err
	}
	if !allowed {
		return fmt.Errorf("read_file denied: %s", reason)
	}
	return ctx.Err()
}

func localSourcePath(workDir, name string) (string, string, error) {
	if strings.TrimSpace(workDir) == "" || strings.TrimSpace(name) != name || strings.ContainsAny(name, "\x00\r\n") {
		return "", "", fmt.Errorf("a local workspace file path is required")
	}
	root, err := filepath.Abs(workDir)
	if err != nil {
		return "", "", err
	}
	if strings.HasPrefix(filepath.ToSlash(root), "//") || strings.HasPrefix(filepath.ToSlash(name), "//") {
		return "", "", fmt.Errorf("network and device paths are unavailable for workspace files")
	}
	rel := name
	if filepath.IsAbs(name) {
		rel, err = filepath.Rel(root, name)
	}
	if err != nil || !filepath.IsLocal(rel) || strings.Contains(rel, ":") || (runtime.GOOS != "windows" && strings.Contains(rel, "\\")) {
		return "", "", fmt.Errorf("invalid or external workspace path")
	}
	rel = filepath.Clean(rel)
	for _, part := range strings.Split(filepath.ToSlash(rel), "/") {
		switch strings.ToLower(part) {
		case ".git", ".orca", ".deepseek-orca":
			return "", "", fmt.Errorf("workspace path is in private workspace storage")
		}
		if runtime.GOOS == "windows" {
			// Device names can have an extension (NUL.pdf, COM1.report.pdf).
			stem, _, _ := strings.Cut(part, ".")
			if (stem != "" && !filepath.IsLocal(strings.TrimRight(stem, " "))) || strings.TrimRight(part, " .") != part || strings.Contains(part, "~") {
				return "", "", fmt.Errorf("ambiguous Windows workspace path")
			}
		}
	}
	return root, rel, nil
}

// Pin every directory before inspecting its child, including the workspace's
// ancestors. os.Root alone permits links to other paths inside the same root.
func openLocalParent(dir string) (*os.Root, error) {
	anchor := filepath.VolumeName(dir) + string(filepath.Separator)
	rel, err := filepath.Rel(anchor, dir)
	if err != nil {
		return nil, err
	}
	root, err := os.OpenRoot(anchor)
	if err != nil {
		return nil, err
	}
	for _, part := range strings.Split(filepath.ToSlash(rel), "/") {
		if part == "." {
			continue
		}
		before, err := root.Lstat(part)
		if err != nil || !before.IsDir() || localFileLink(before) {
			root.Close()
			return nil, fmt.Errorf("workspace directory is missing or is a link/reparse point")
		}
		next, err := root.OpenRoot(part)
		root.Close()
		if err != nil {
			return nil, err
		}
		opened, err := next.Stat(".")
		if err != nil || !os.SameFile(before, opened) || localFileLink(opened) {
			next.Close()
			return nil, fmt.Errorf("workspace directory changed during open")
		}
		root = next
	}
	return root, nil
}

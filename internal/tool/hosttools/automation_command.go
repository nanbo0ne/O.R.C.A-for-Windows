package hosttools

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/BurntSushi/toml"

	"github.com/nanbo0ne/O.R.C.A-for-Windows/internal/config"
	"github.com/nanbo0ne/O.R.C.A-for-Windows/internal/permission"
	"github.com/nanbo0ne/O.R.C.A-for-Windows/internal/product"
)

var (
	errAutomationHostDisabled = errors.New("host_command automation blocked: host system tools are disabled in this workspace")
	errAutomationHostDenied   = errors.New("host_command automation blocked by workspace permission policy")
	errAutomationHostPolicy   = errors.New("host_command automation blocked: cannot verify workspace host system tools settings")
)

type automationHostPolicy struct {
	enabled bool
	policy  permission.Policy
}

type automationHostToolsReader func(root string) (automationHostPolicy, error)

// Match desktop.readToolLibrary precedence without loading providers, running
// migrations or using the active tab's settings for a different workspace.
func readAutomationHostTools(root string) (automationHostPolicy, error) {
	user, project := config.UserConfigPath(), config.ProjectConfigPath(root)
	if user == "" || project == "" {
		return automationHostPolicy{}, errAutomationHostPolicy
	}
	sources := []string{config.LegacyUserConfigPath(), user}
	if !config.IsolatedProfileEnabled() {
		sources = append(sources, filepath.Join(root, product.LegacyProjectConfigName))
	}
	return automationHostToolsFromSources(append(sources, project)...)
}

func automationHostToolsFromSources(sources ...string) (automationHostPolicy, error) {
	var cfg struct {
		Library     config.ToolLibraryConfig `toml:"tool_library"`
		Permissions config.PermissionsConfig `toml:"permissions"`
	}
	cfg.Library = config.DefaultToolLibrarySettings()
	for _, source := range sources {
		if source == "" {
			continue
		}
		if err := config.ValidateProfileDataPath(source); err != nil {
			return automationHostPolicy{}, errAutomationHostPolicy
		}
		if _, err := toml.DecodeFile(source, &cfg); err != nil && !os.IsNotExist(err) {
			return automationHostPolicy{}, errAutomationHostPolicy
		}
	}
	p := cfg.Permissions
	return automationHostPolicy{
		enabled: config.NormalizeToolLibrarySettings(cfg.Library).HostSystemToolsEnabled,
		policy:  permission.New(p.Mode, p.Allow, p.Ask, p.Deny),
	}, nil
}

func checkAutomationHostTools(root, command string, read automationHostToolsReader) error {
	if read == nil || !sameAutomationWorkspace(root, root) || strings.HasPrefix(filepath.ToSlash(root), "//") {
		return errAutomationHostPolicy
	}
	settings, err := read(root)
	if err != nil {
		// Never forward config paths or parser diagnostics into automation history.
		return errAutomationHostPolicy
	}
	if !settings.enabled {
		return errAutomationHostDisabled
	}
	// This is a veto, not a grant: automation_create still has its own gate.
	// Check both the original subject and the trimmed text used by host_command.
	trimmed := strings.TrimSpace(command)
	if settings.policy.DecideSubject("host_command", false, command) == permission.Deny ||
		(trimmed != command && settings.policy.DecideSubject("host_command", false, trimmed) == permission.Deny) {
		return errAutomationHostDenied
	}
	return nil
}

// Drop the store lock for settings I/O. An edit replaces the pointer; a
// cancellation changes the status. Neither may inherit the old decision.
func (s *automationStore) resumeCandidateLocked(id string, read automationHostToolsReader) (*automationItem, error) {
	item := s.items[id]
	if item == nil || item.Status != "paused" {
		return nil, fmt.Errorf("automation %q is not paused or does not exist", id)
	}
	if item.Action == "host_command" {
		root, command := item.WorkDir, item.Command
		s.mu.Unlock()
		err := checkAutomationHostTools(root, command, read)
		s.mu.Lock()
		if err != nil {
			return nil, err
		}
		if s.items[id] != item || item.Status != "paused" {
			return nil, errAutomationConflict
		}
	}
	return item, nil
}

// Every invocation, including a timer restored from disk, must pass this
// check immediately before native dispatch. No approval is cached on the item.
func runAutomationCommand(ctx context.Context, item *automationItem, read automationHostToolsReader, run func(context.Context, *automationItem) (string, error)) (string, error) {
	if err := ctx.Err(); err != nil {
		return "", err
	}
	if err := checkAutomationHostTools(item.WorkDir, item.Command, read); err != nil {
		return "", err
	}
	if err := ctx.Err(); err != nil {
		return "", err
	}
	return run(ctx, item)
}

// A blocked tick is not a failed run. Keep the prior output and timestamp
// and require explicit resume instead of retrying after a settings change.
func pauseBlockedAutomation(item *automationItem, err error, lastRun time.Time) bool {
	if !errors.Is(err, errAutomationHostDisabled) && !errors.Is(err, errAutomationHostPolicy) && !errors.Is(err, errAutomationHostDenied) {
		return false
	}
	item.Status = "paused"
	item.Error = err.Error()
	item.LastRunAt = lastRun
	item.NextRunAt = time.Time{}
	return true
}

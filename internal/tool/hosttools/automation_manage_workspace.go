package hosttools

import (
	"context"
	"encoding/json"
	"errors"
	"time"

	"github.com/nanbo0ne/O.R.C.A-for-Windows/internal/permission"
)

// Model tools do not use the desktop's global list/cancel APIs. Apart from
// lacking an owner check, those APIs can start workers on the first read.
func (a automationList) Execute(ctx context.Context, args json.RawMessage) (string, error) {
	var object map[string]json.RawMessage
	if len(args) > 0 && (json.Unmarshal(args, &object) != nil || object == nil || len(object) != 0) {
		return "", errors.New("automation_list takes no arguments")
	}
	if !sameAutomationWorkspace(a.workDir, a.workDir) {
		return "[]", nil
	}
	items, err := a.workspaceItems(ctx)
	if err != nil {
		return "", err
	}
	sortAutomationItems(items)
	b, err := json.MarshalIndent(automationViews(items), "", "  ")
	return string(b), err
}

func (a automationAccess) workspaceItems(ctx context.Context) ([]automationItem, error) {
	a.store.mu.Lock()
	defer a.store.mu.Unlock()
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	disk, err := readAutomationSnapshot(a.path())
	if errors.Is(err, errAutomationMissing) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	var items []automationItem
	for id := range disk.byID {
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		if item, err := disk.selectLocked(a, id, false); err == nil {
			item.cancel = nil
			items = append(items, item)
		}
	}
	return items, nil
}

func (a automationCancel) Execute(ctx context.Context, raw json.RawMessage) (string, error) {
	p, err := permission.ParseAutomationArgs(raw, false)
	if err != nil {
		return "", err
	}
	err = a.cancelOwned(ctx, p.ID)
	if errors.Is(err, errAutomationMissing) {
		return "status=not_found result=automation_not_found", nil
	}
	if err != nil {
		return "", err
	}
	return "status=cancelled result=automation_cancelled", nil
}

func (a automationAccess) cancelOwned(ctx context.Context, id string) error {
	if !sameAutomationWorkspace(a.workDir, a.workDir) {
		return errAutomationMissing
	}
	a.store.mu.Lock()
	defer a.store.mu.Unlock()
	if err := ctx.Err(); err != nil {
		return err
	}
	disk, err := readAutomationSnapshot(a.path())
	if err != nil {
		return err
	}
	item, err := disk.selectLocked(a, id, true)
	if err != nil {
		return err
	}
	stop := item.cancel
	item.Status, item.NextRunAt, item.cancel = "cancelled", time.Time{}, nil
	disk.fields["status"], _ = json.Marshal(item.Status)
	disk.fields["nextRunAt"], _ = json.Marshal(item.NextRunAt)
	if err := disk.commit(ctx, item); err != nil {
		return err
	}
	if a.store.loaded {
		// Detach the old worker's pointer before cancelling it. Its teardown
		// must not overwrite the new status in the shared registry.
		a.store.items[id] = &item
		if stop != nil {
			stop()
		}
	}
	return nil
}

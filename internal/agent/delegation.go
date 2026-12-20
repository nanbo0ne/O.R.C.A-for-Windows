package agent

import (
	"context"
	"encoding/json"
)

type delegationKey struct{}

// A child may outlive the foreground call. Enforce the narrower child
// policy before asking the parent, then revalidate after any dialog.
type delegatedAccess struct {
	parent *Agent
	permit toolPermit
	child  Gate
}

func (d delegatedAccess) Check(ctx context.Context, name string, args json.RawMessage, readOnly bool) (bool, string, error) {
	const stale = "delegation expired: parent session or permissions changed"
	valid := func() bool {
		return d.permit.matches(d.parent.toolPermit()) && (readOnly || !d.parent.planMode.Load())
	}
	if !valid() {
		return false, stale, nil
	}
	for _, gate := range []Gate{d.child, d.permit.gate} {
		if gate == nil {
			continue
		}
		if allow, reason, err := gate.Check(ctx, name, args, readOnly); err != nil || !allow {
			return false, reason, err
		}
		if !valid() {
			return false, stale, nil
		}
	}
	if err := ctx.Err(); err != nil {
		return false, "delegated operation cancelled", err
	}
	return true, "", nil
}

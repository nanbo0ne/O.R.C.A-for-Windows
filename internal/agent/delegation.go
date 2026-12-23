package agent

import (
	"context"
	"encoding/json"

	"github.com/nanbo0ne/O.R.C.A-for-Windows/internal/permission"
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
	for i, gate := range []Gate{d.child, d.permit.gate} {
		if gate == nil {
			continue
		}
		allow, reason, err := gate.Check(ctx, name, args, readOnly)
		if err != nil {
			return false, reason, err
		}
		if !allow {
			// A headless child's explicit Ask is not an approval. Let only
			// a live parent with the equivalent Ask resolve it, exactly once.
			child, _ := d.child.(*permission.Gate)
			parent, _ := d.permit.gate.(*permission.Gate)
			if i != 0 || ctx.Err() != nil || !child.CanRelayApproval(parent, name, args, readOnly) {
				return false, reason, nil
			}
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

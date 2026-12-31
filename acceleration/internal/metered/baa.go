package metered

import (
	"context"
	"errors"
	"fmt"

	"github.com/GetStream/Vision-Agents/acceleration/internal/options"
	"github.com/GetStream/Vision-Agents/acceleration/internal/routing"
	"github.com/GetStream/Vision-Agents/acceleration/internal/stack"
)

// ErrNoBAA is work that needs a business associate agreement refused a vendor the deployment has
// signed none with. It is always marked routing.ErrRequest.
var ErrNoBAA = errors.New("not available with hipaa")

// DataPolicies says what an app requires of what happens to the data of all its work.
// *policy.Enforcer is one.
type DataPolicies interface {
	DataPolicy(ctx context.Context, customerID string) (options.DataPolicy, error)
}

// BAAs keeps work that needs a business associate agreement from a vendor without one. Work
// needs one when its owner's attribution says so, an agent's, or its app's policy does. The zero
// value has none signed and asks no policy.
type BAAs struct {
	Signed   routing.BAAs
	Policies DataPolicies
}

// refuse is why owner may not hand feature's data to vendor, nil when they may. own is the
// customer's own account there, which no agreement of the deployment is on. What only removes
// data, or reads back what the vendor already holds, is not asked about.
func (b BAAs) refuse(ctx context.Context, owner routing.Owner, feature, vendor string, own bool) error {
	if !own && b.Signed.Cover(vendor) {
		return nil
	}
	needed := owner.HIPAA
	if !needed && b.Policies != nil {
		policy, err := b.Policies.DataPolicy(ctx, owner.CustomerID)
		if err != nil {
			return err
		}
		needed = policy.NeedsBAA()
	}
	switch {
	case !needed:
		return nil
	case own:
		return routing.Refused(stack.Wrap(fmt.Errorf("%s on your own %s account is %w, because the BAA of this deployment does not cover your account",
			feature, vendor, ErrNoBAA)))
	}
	return routing.Refused(stack.Wrap(fmt.Errorf("%s is %w, because its provider %s has no signed BAA with this deployment", feature, ErrNoBAA, vendor)))
}

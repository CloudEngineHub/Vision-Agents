package policy

import (
	"cmp"

	"github.com/GetStream/Vision-Agents/acceleration/internal/usage"
)

// inForce is the settings in force for an organization and the tier they are of, as its
// standing last said, for checks made on the work's own path rather than here, such as a
// channel's (dlc.Gate). Nil with no organization, an app's own account, money not enforced,
// or no standing read yet: nothing is read for it, so a text or a call costs no read. unfunded
// says the usage service's standing shows no paid credit; with no usage service it is false.
// available is what is left of its balance after every hold.
func (m *money) inForce(organization string) (limits *usage.Limits, tier string, unfunded bool, available int64) {
	if organization == "" || !billed(organization) || m.off() {
		return nil, "", false, 0
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	acct := m.accounts[organization]
	if acct == nil || acct.read.IsZero() {
		return nil, "", false, 0
	}
	// A pass replaces the standing whole, never its maps in place, so this is safe to share.
	standing := acct.standing.Limits
	return &standing, cmp.Or(acct.standing.OrganizationTier, acct.standing.Tier.Name),
		m.billing(organization) && !acct.standing.Funded, acct.available(organization)
}

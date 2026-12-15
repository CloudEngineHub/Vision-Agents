package usagereport

import (
	"time"

	"github.com/GetStream/Vision-Agents/acceleration/internal/api/deps"
	"github.com/GetStream/Vision-Agents/acceleration/internal/api/usagereport/controller"
	"github.com/GetStream/Vision-Agents/acceleration/internal/policy"
)

// DefaultReportTimeout bounds one page of a report. It is longer than the 5 s that spend reads
// take, because one page sums up to 31 days of the events of every organization.
const DefaultReportTimeout = 30 * time.Second

// Deps holds what the usage report feature runs on: the core process container plus the policy
// enforcer, which reads the usage service.
type Deps struct {
	deps.Container
	policies      *policy.Enforcer
	reportTimeout time.Duration
}

// NewDeps builds the usage report feature's Deps. policies may be nil.
func NewDeps(container deps.Container, policies *policy.Enforcer, reportTimeout time.Duration) Deps {
	return Deps{Container: container, policies: policies, reportTimeout: reportTimeout}
}

// ReportTimeout is how long the controllers wait for one page of a report.
func (d Deps) ReportTimeout() time.Duration {
	return d.reportTimeout
}

// Policies is the policy enforcer, or nil on a deployment that has none.
func (d Deps) Policies() *policy.Enforcer {
	return d.policies
}

var _ controller.Deps = Deps{}

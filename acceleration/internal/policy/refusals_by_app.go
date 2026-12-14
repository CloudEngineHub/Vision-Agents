package policy

import (
	"github.com/prometheus/client_golang/prometheus"
	"github.com/prometheus/client_golang/prometheus/promauto"
)

var refusalsByApp = promauto.NewCounterVec(prometheus.CounterOpts{
	Namespace: "router",
	Name:      "limit_refusals_by_app_total",
	Help: "Admissions of an app over a money limit (kind: no_credit, spend_hard_limit or spend_limit), by " +
		"organization and app, for the organizations limits.refusals_by_app_organizations " +
		"(ROUTER_LIMITS_REFUSALS_BY_APP_ORGANIZATIONS) names. The app's paid work is refused, its free work " +
		"(free models, guest tokens) still runs, and one turn can add more than one",
}, []string{"organization", "app", "kind"})

// RefusalsByApp is a Settings.LimitHits publisher that counts the hits of a few organizations
// in router_limit_refusals_by_app_total.
type RefusalsByApp struct {
	organizations map[string]bool
}

// NewRefusalsByApp returns a publisher for these organizations, or nil when the list is empty.
func NewRefusalsByApp(organizations []string) *RefusalsByApp {
	if len(organizations) == 0 {
		return nil
	}
	counted := make(map[string]bool, len(organizations))
	for _, organization := range organizations {
		counted[organization] = true
	}
	return &RefusalsByApp{organizations: counted}
}

// Publish counts one hit of the organizations it was given. A hit in shadow admitted the work, so
// it is no outage and is not counted.
func (r *RefusalsByApp) Publish(hit LimitHit) {
	if !hit.Enforced || !r.organizations[hit.OrganizationID] {
		return
	}
	refusalsByApp.WithLabelValues(hit.OrganizationID, hit.AppID, hit.Kind).Inc()
}

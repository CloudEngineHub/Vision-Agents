package routing

import (
	"github.com/prometheus/client_golang/prometheus"
	"github.com/prometheus/client_golang/prometheus/promauto"
)

var (
	policyRoutingDecisions = promauto.NewCounterVec(prometheus.CounterOpts{
		Namespace: "router",
		Name:      "policy_routing_decisions_total",
		Help:      "Policy-aware provider routing evaluations by modality, rollout mode, outcome, and bounded reason",
	}, []string{"modality", "mode", "outcome", "reason"})

	policyRoutingShadowDivergence = promauto.NewCounterVec(prometheus.CounterOpts{
		Namespace: "router",
		Name:      "policy_routing_shadow_divergence_total",
		Help:      "Requests where shadow policy routing diverged from legacy candidate selection",
	}, []string{"modality", "purpose"})

	policyRoutingLegacyAliasBindings = promauto.NewGaugeVec(prometheus.GaugeOpts{
		Namespace: "router",
		Name:      "policy_routing_legacy_alias_bindings",
		Help:      "Explicit provider account bindings currently resolved through a migration legacy_api_key_env alias",
	}, []string{"modality", "provider"})

	policyRoutingCostCardEvents = promauto.NewCounterVec(prometheus.CounterOpts{
		Namespace: "router",
		Name:      "policy_routing_cost_card_events_total",
		Help:      "Private operator cost-card pricing lookups by modality and status (matched, withdrawn, missing)",
	}, []string{"modality", "status"})
)

func countPolicyDecision(modality Modality, mode RolloutMode, outcome, reason string) {
	if mode == "" {
		mode = RolloutEnforce
	}
	if reason == "" {
		reason = "ok"
	}
	policyRoutingDecisions.WithLabelValues(string(modality), string(mode), outcome, reason).Inc()
}

func countShadowDivergence(modality Modality, purpose WorkloadUse) {
	if purpose == "" {
		purpose = UseGeneral
	}
	policyRoutingShadowDivergence.WithLabelValues(string(modality), string(purpose)).Inc()
}

func setLegacyAliasBindings(modality Modality, cfg ModalityConfig, aliases map[string]string) {
	counts := map[string]int{}
	for _, provider := range cfg.Providers {
		if _, ok := aliases[bindingKeyOf(provider)]; ok {
			counts[provider.Provider]++
		}
	}
	for provider, n := range counts {
		policyRoutingLegacyAliasBindings.WithLabelValues(string(modality), provider).Set(float64(n))
	}
}

func countCostCardEvent(modality Modality, status string) {
	policyRoutingCostCardEvents.WithLabelValues(string(modality), status).Inc()
}

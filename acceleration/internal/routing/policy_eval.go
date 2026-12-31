package routing

import (
	"cmp"
	"fmt"
	"slices"
	"strings"
	"time"

	"github.com/GetStream/Vision-Agents/acceleration/internal/options"
	"github.com/GetStream/Vision-Agents/acceleration/internal/pricing"
)

// RolloutMode controls how profile-backed provider account selection is applied.
type RolloutMode string

const (
	RolloutLegacy  RolloutMode = "legacy"
	RolloutShadow  RolloutMode = "shadow"
	RolloutEnforce RolloutMode = "enforce"
)

// RolloutPolicy scopes shadow comparison and enforcement by mode, app, region, and operation.
type RolloutPolicy struct {
	Mode              RolloutMode
	EnforceApps       []string
	EnforceRegions    []string
	EnforceOperations []string
}

// EffectiveMode reports whether profile-backed enforcement or shadow comparison applies to a
// request with the given app, region, and operation. An unset Mode enforces explicit bindings
// directly (used by unit tests and direct router construction).
func (p RolloutPolicy) EffectiveMode(appID, region, operation string) RolloutMode {
	switch p.Mode {
	case "":
		return RolloutEnforce
	case RolloutLegacy:
		return RolloutLegacy
	case RolloutShadow:
		if p.matchesScope(appID, region, operation) && (len(p.EnforceApps) > 0 || len(p.EnforceRegions) > 0 || len(p.EnforceOperations) > 0) {
			return RolloutEnforce
		}
		return RolloutShadow
	case RolloutEnforce:
		if len(p.EnforceApps) == 0 && len(p.EnforceRegions) == 0 && len(p.EnforceOperations) == 0 {
			return RolloutEnforce
		}
		if p.matchesScope(appID, region, operation) {
			return RolloutEnforce
		}
		return RolloutShadow
	default:
		return RolloutLegacy
	}
}

func (p RolloutPolicy) matchesScope(appID, region, operation string) bool {
	if len(p.EnforceApps) > 0 && (appID == "" || !slices.Contains(p.EnforceApps, appID)) {
		return false
	}
	if len(p.EnforceRegions) > 0 && (region == "" || !slices.Contains(p.EnforceRegions, region)) {
		return false
	}
	if len(p.EnforceOperations) > 0 && (operation == "" || !slices.Contains(p.EnforceOperations, operation)) {
		return false
	}
	return true
}

// EffectivePolicy is the normalized compliance, geography, and purpose constraint evaluated
// against one concrete binding.
type EffectivePolicy struct {
	DataPolicy           options.DataPolicy
	Region               string
	Purpose              WorkloadUse
	RequireStorageRegion bool
	Operation            string
}

// EffectivePolicyFor builds the EffectivePolicy for a request and resolved work region.
func EffectivePolicyFor(region string, policy options.DataPolicy, hipaa bool, operation string) EffectivePolicy {
	if hipaa && (policy.HIPAA == nil || !*policy.HIPAA) {
		t := true
		policy.HIPAA = &t
	}
	purpose := UseGeneral
	if hipaa || policy.NeedsBAA() {
		purpose = UseApprovedHIPAA
	}
	return EffectivePolicy{
		DataPolicy:           policy,
		Region:               cmp.Or(region, policy.Region, pricing.DefaultRegion),
		Purpose:              purpose,
		RequireStorageRegion: policy.Region != "",
		Operation:            operation,
	}
}

// PolicyVerdict is the result of evaluating one concrete binding against an EffectivePolicy.
type PolicyVerdict struct {
	Allowed bool
	Reason  string
	Detail  string
}

// EvaluateBinding checks whether a single concrete ProviderConfig binding satisfies every
// requirement of eff on its own. Guarantees are evaluated strictly per binding — never
// unioned across multiple bindings of the same model.
func EvaluateBinding(cfg ProviderConfig, eff EffectivePolicy, now time.Time) PolicyVerdict {
	if now.IsZero() {
		now = time.Now().UTC()
	}
	targetRegion := cmp.Or(eff.Region, eff.DataPolicy.Region, pricing.DefaultRegion)
	if regionOf(cfg) != targetRegion {
		return PolicyVerdict{
			Allowed: false,
			Reason:  "region_mismatch",
			Detail:  fmt.Sprintf("region %q", targetRegion),
		}
	}

	if cfg.Binding.Explicit && !cfg.BYOK {
		if cfg.Binding.Revoked {
			return PolicyVerdict{
				Allowed: false,
				Reason:  "revoked",
				Detail:  "account is revoked",
			}
		}
		if !cfg.Binding.EvidenceExpiresAt.IsZero() && now.After(cfg.Binding.EvidenceExpiresAt) {
			return PolicyVerdict{
				Allowed: false,
				Reason:  "evidence_expired",
				Detail:  "account authorization evidence has expired",
			}
		}
		if eff.Operation != "" && cfg.Binding.Operation != "" && cfg.Binding.Operation != eff.Operation {
			return PolicyVerdict{
				Allowed: false,
				Reason:  "operation_mismatch",
				Detail:  fmt.Sprintf("operation %q", eff.Operation),
			}
		}
		purpose := eff.Purpose
		if purpose == "" {
			if eff.DataPolicy.NeedsBAA() {
				purpose = UseApprovedHIPAA
			} else {
				purpose = UseGeneral
			}
		}
		if !cfg.Binding.AllowsUse(purpose) {
			return PolicyVerdict{
				Allowed: false,
				Reason:  "purpose_denied",
				Detail:  fmt.Sprintf("purpose %q is not authorized on this account", purpose),
			}
		}
		strictRegion := eff.DataPolicy.Region != "" || eff.RequireStorageRegion
		if proc := cfg.Binding.ProcessingRegion; proc != "" {
			if strings.EqualFold(proc, "global") && strictRegion {
				return PolicyVerdict{
					Allowed: false,
					Reason:  "processing_region",
					Detail:  fmt.Sprintf("processing region %q cannot satisfy strict regional residency %q", proc, targetRegion),
				}
			}
			if !strings.EqualFold(proc, "global") && proc != targetRegion {
				return PolicyVerdict{
					Allowed: false,
					Reason:  "processing_region",
					Detail:  fmt.Sprintf("processing region %q does not match %q", proc, targetRegion),
				}
			}
		}
		if storage := cfg.Binding.StorageRegion; storage != "" && strictRegion {
			if strings.EqualFold(storage, "global") || storage != targetRegion {
				return PolicyVerdict{
					Allowed: false,
					Reason:  "storage_region",
					Detail:  fmt.Sprintf("storage region %q does not match %q", storage, targetRegion),
				}
			}
		}
	}

	// Single-binding contractual conjunction: BAA + training + retention must all hold on this
	// exact binding.
	if !cfg.Permits(eff.DataPolicy) {
		if eff.DataPolicy.NeedsBAA() && !cfg.BAA {
			return PolicyVerdict{
				Allowed: false,
				Reason:  "baa_required",
				Detail:  "hipaa true",
			}
		}
		if eff.DataPolicy.AllowTraining != nil && !*eff.DataPolicy.AllowTraining && cfg.DataPolicy.TrainsOnData != options.ClaimNo {
			return PolicyVerdict{
				Allowed: false,
				Reason:  "training_not_allowed",
				Detail:  "allow_training false",
			}
		}
		if eff.DataPolicy.Retention != "" {
			return PolicyVerdict{
				Allowed: false,
				Reason:  "retention_exceeded",
				Detail:  fmt.Sprintf("retention %q", eff.DataPolicy.Retention),
			}
		}
		return PolicyVerdict{
			Allowed: false,
			Reason:  "policy_denied",
			Detail:  "data policy",
		}
	}

	return PolicyVerdict{Allowed: true}
}

// ShadowComparison captures metadata differences between legacy-style candidate evaluation
// and binding-aware policy evaluation during shadow rollout. It performs zero outbound calls.
type ShadowComparison struct {
	LegacyTop    string
	PolicyTop    string
	LegacyCount  int
	PolicyCount  int
	Diverged     bool
	PolicyDenied bool
}

// CompareShadow compares the top candidate and candidate counts of legacy vs policy-routed
// candidate slices on metadata alone.
func CompareShadow(legacyCandidates, policyCandidates []Candidate) ShadowComparison {
	diff := ShadowComparison{
		LegacyCount:  len(legacyCandidates),
		PolicyCount:  len(policyCandidates),
		PolicyDenied: len(legacyCandidates) > 0 && len(policyCandidates) == 0,
	}
	if len(legacyCandidates) > 0 {
		diff.LegacyTop = bindingKeyOf(legacyCandidates[0].Config)
	}
	if len(policyCandidates) > 0 {
		diff.PolicyTop = bindingKeyOf(policyCandidates[0].Config)
	}
	diff.Diverged = diff.LegacyTop != diff.PolicyTop || diff.LegacyCount != diff.PolicyCount
	return diff
}

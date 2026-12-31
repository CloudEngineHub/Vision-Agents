package embed

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"slices"

	"github.com/GetStream/Vision-Agents/acceleration/internal/knowledge"
	"github.com/GetStream/Vision-Agents/acceleration/internal/options"
	"github.com/GetStream/Vision-Agents/acceleration/internal/pricing"
	"github.com/GetStream/Vision-Agents/acceleration/internal/stack"
)

// ErrNoCompliantEmbedder says no configured embedding binding satisfies the request's region
// and compliance policy, so the work must not fall back to an uncertified global key.
var ErrNoCompliantEmbedder = errors.New("embed: no compliant embedding account is configured for this region and data policy")

// PolicyScope carries the knowledge operation's region and compliance requirements through
// context so a PolicyEmbedder selects a compliant account binding instead of sharing one
// global OPENAI_API_KEY across HIPAA or regional workloads.
type PolicyScope struct {
	Region string
	HIPAA  bool
	Policy options.DataPolicy
}

type policyScopeKey struct{}

// WithPolicyScope attaches scope to ctx for downstream knowledge embedding calls.
func WithPolicyScope(ctx context.Context, scope PolicyScope) context.Context {
	return context.WithValue(ctx, policyScopeKey{}, scope)
}

// PolicyScopeFrom returns the attached PolicyScope, if any.
func PolicyScopeFrom(ctx context.Context) (PolicyScope, bool) {
	scope, ok := ctx.Value(policyScopeKey{}).(PolicyScope)
	return scope, ok
}

// PolicyRoute binds one concrete embedding client to its authorized region, purpose and
// data-handling guarantees.
type PolicyRoute struct {
	AccountID    string
	Region       string
	AllowedUses  []string
	BAA          bool
	DataHandling options.DataHandling
	Embedder     knowledge.Embedder
}

func (r PolicyRoute) matches(scope PolicyScope) bool {
	if r.Embedder == nil {
		return false
	}
	targetRegion := cmp.Or(scope.Region, scope.Policy.Region, pricing.DefaultRegion)
	if cmp.Or(r.Region, pricing.DefaultRegion) != targetRegion {
		return false
	}
	needsHIPAA := scope.HIPAA || scope.Policy.NeedsBAA()
	purpose := "general"
	if needsHIPAA {
		purpose = "approved_hipaa"
	}
	if len(r.AllowedUses) > 0 && !slices.Contains(r.AllowedUses, purpose) {
		return false
	}
	if needsHIPAA && !r.BAA {
		return false
	}
	if scope.Policy.AllowTraining != nil && !*scope.Policy.AllowTraining && r.DataHandling.TrainsOnData != options.ClaimNo {
		return false
	}
	if scope.Policy.Retention != "" {
		if !(options.DataPolicy{Retention: scope.Policy.Retention}).SatisfiedBy(r.DataHandling) {
			return false
		}
	}
	return true
}

// PolicyEmbedder dispatches knowledge embedding calls to a policy- and region-matched
// embedding binding. When no explicit route matches, it falls back to Fallback ONLY for
// non-HIPAA default-region general workloads and refuses restricted or non-default-region
// requests so they never leak to an uncertified global OPENAI_API_KEY.
type PolicyEmbedder struct {
	Routes   []PolicyRoute
	Fallback knowledge.Embedder
}

var _ knowledge.Embedder = (*PolicyEmbedder)(nil)

// Embed selects the first compliant embedding binding for ctx's PolicyScope and embeds texts.
func (p *PolicyEmbedder) Embed(ctx context.Context, texts []string) ([][]float32, error) {
	scope, hasScope := PolicyScopeFrom(ctx)
	if !hasScope {
		scope = PolicyScope{Region: pricing.DefaultRegion}
	}
	for _, route := range p.Routes {
		if route.matches(scope) {
			return route.Embedder.Embed(ctx, texts)
		}
	}
	needsHIPAA := scope.HIPAA || scope.Policy.NeedsBAA()
	targetRegion := cmp.Or(scope.Region, scope.Policy.Region, pricing.DefaultRegion)
	if needsHIPAA || targetRegion != pricing.DefaultRegion || scope.Policy.Asks() {
		return nil, stack.Wrap(fmt.Errorf("%w (region=%s, hipaa=%t)", ErrNoCompliantEmbedder, targetRegion, needsHIPAA))
	}
	if p.Fallback == nil {
		return nil, stack.Wrap(ErrNoAPIKey)
	}
	return p.Fallback.Embed(ctx, texts)
}

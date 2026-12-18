//go:build integration

package policy

import (
	"time"

	"github.com/GetStream/Vision-Agents/acceleration/internal/config"
	"github.com/GetStream/Vision-Agents/acceleration/internal/routing"
	"github.com/GetStream/Vision-Agents/acceleration/internal/store"
	"github.com/GetStream/Vision-Agents/acceleration/internal/usage"
)

func (s *PolicySuite) TestATierAllowedModelsListRestrictsAdmittedModels() {
	tierName := "tier-" + s.org
	s.usage().SetTier(s.T(), usage.Tier{
		Name:     tierName,
		FailMode: usage.FailOpen,
		Limits: usage.Limits{
			AllowedModels: []string{"openai/gpt-5-mini", "google/gemini-2.5-flash"},
		},
	})
	enforcer := s.billed()
	s.joinTier(enforcer, s.app, s.org, tierName)
	s.read(enforcer.Enforcer, s.org)

	admitted := s.admit(enforcer.Enforcer, s.app)

	s.Equal([]string{"openai/gpt-5-mini", "google/gemini-2.5-flash"}, admitted.Models)
	kept, err := admitted.Allowed([]routing.ProviderConfig{
		{Provider: "openai", Model: "gpt-5-mini"},
		{Provider: "openai", Model: "gpt-6.3-astra"},
	})
	s.Require().NoError(err)
	s.Equal([]routing.ProviderConfig{{Provider: "openai", Model: "gpt-5-mini"}}, kept)
	_, err = admitted.Allowed([]routing.ProviderConfig{{Provider: "openai", Model: "gpt-6.3-astra"}})
	s.ErrorIs(err, routing.ErrModelNotAllowed)
}

func (s *PolicySuite) TestATierAllowedModelsListIntersectsWithOrgAndAppPolicies() {
	tierName := "tier-" + s.org
	s.usage().SetTier(s.T(), usage.Tier{
		Name:     tierName,
		FailMode: usage.FailOpen,
		Limits: usage.Limits{
			AllowedModels: []string{"openai/gpt-5-mini", "google/gemini-2.5-flash", "anthropic/claude-haiku-4"},
		},
	})
	enforcer := s.billed()
	s.joinTier(enforcer, s.app, s.org, tierName)
	s.Require().NoError(enforcer.Save(s.ctx, store.ScopeOrganization, s.org, store.PolicyDocument{
		AllowedModels: &[]string{"openai/gpt-5-mini", "anthropic/claude-haiku-4", "openai/gpt-6.3-astra"},
	}))
	s.Require().NoError(enforcer.Save(s.ctx, store.ScopeApp, s.app, store.PolicyDocument{
		AllowedModels: &[]string{"openai/gpt-5-mini", "openai/gpt-6.3-astra"},
	}))
	s.read(enforcer.Enforcer, s.org)

	admitted := s.admit(enforcer.Enforcer, s.app)

	s.Equal([]string{"openai/gpt-5-mini"}, admitted.Models)
}

func (s *PolicySuite) TestDisjointTierAndPolicyAllowedModelsAllowNothing() {
	tierName := "tier-" + s.org
	s.usage().SetTier(s.T(), usage.Tier{
		Name:     tierName,
		FailMode: usage.FailOpen,
		Limits: usage.Limits{
			AllowedModels: []string{"openai/gpt-5-mini"},
		},
	})
	enforcer := s.billed()
	s.joinTier(enforcer, s.app, s.org, tierName)
	s.Require().NoError(enforcer.Save(s.ctx, store.ScopeOrganization, s.org, store.PolicyDocument{
		AllowedModels: &[]string{"anthropic/claude-opus-5-5"},
	}))
	s.read(enforcer.Enforcer, s.org)

	admitted := s.admit(enforcer.Enforcer, s.app)

	s.NotNil(admitted.Models, "an empty intersection must stay non-nil so the router refuses every model")
	s.Empty(admitted.Models)
	_, err := admitted.Allowed([]routing.ProviderConfig{{Provider: "openai", Model: "gpt-5-mini"}})
	s.ErrorIs(err, routing.ErrModelNotAllowed)
}

func (s *PolicySuite) TestAnAccountOverrideReplacesTheTiersAllowedModels() {
	tierName := "tier-" + s.org
	s.usage().SetTier(s.T(), usage.Tier{
		Name:     tierName,
		FailMode: usage.FailOpen,
		Limits: usage.Limits{
			AllowedModels: []string{"openai/gpt-5-mini"},
		},
	})
	s.usage().SetLimits(s.T(), s.org, usage.Limits{
		AllowedModels: []string{"anthropic/claude-haiku-4"},
	})
	enforcer := s.billed()
	s.joinTier(enforcer, s.app, s.org, tierName)
	s.read(enforcer.Enforcer, s.org)

	admitted := s.admit(enforcer.Enforcer, s.app)

	s.Equal([]string{"anthropic/claude-haiku-4"}, admitted.Models)
}

func (s *PolicySuite) TestMaxRequestCostRefusesEstimatesAboveTheTiersCap() {
	tierName := "tier-" + s.org
	s.usage().SetTier(s.T(), usage.Tier{
		Name:     tierName,
		FailMode: usage.FailOpen,
		Limits: usage.Limits{
			MaxRequestCostMicros: new(int64(500_000)),
		},
	})
	s.usage().Credit(s.T(), s.org, 10_000_000)
	enforcer := s.billed()
	s.joinTier(enforcer, s.app, s.org, tierName)
	s.read(enforcer.Enforcer, s.org)

	s.NoError(enforcer.Reserve(s.owner(), newID(), 500_000, time.Minute), "an estimate equal to the cap is admitted")
	err := enforcer.Reserve(s.owner(), newID(), 500_001, time.Minute)
	s.Require().ErrorIs(err, ErrSystemLimit)
	s.Equal("system_limit_reached", Code(err))
	s.Contains(err.Error(), "exceeds the tier's per-request limit of $0.50")
	s.EqualValues(500_000, pending(enforcer.Enforcer, s.org), "a refusal holds nothing")

	s.usage().SetLimits(s.T(), s.org, usage.Limits{MaxRequestCostMicros: new(int64(0))})
	s.read(enforcer.Enforcer, s.org)
	s.NoError(enforcer.Reserve(s.owner(), newID(), 1_000_000, time.Minute), "overriding the cap to 0 lifts it")
}

func (s *PolicySuite) TestMaxRequestCostInShadowLogsWouldRefuseAndHolds() {
	tierName := "tier-" + s.org
	s.usage().SetTier(s.T(), usage.Tier{
		Name:     tierName,
		FailMode: usage.FailOpen,
		Limits: usage.Limits{
			MaxRequestCostMicros: new(int64(500_000)),
		},
	})
	s.usage().Credit(s.T(), s.org, 10_000_000)
	enforcer := s.billed(func(settings *Settings) { settings.Mode = config.LimitsShadow })
	s.joinTier(enforcer, s.app, s.org, tierName)
	s.read(enforcer.Enforcer, s.org)

	s.NoError(enforcer.Reserve(s.owner(), newID(), 1_000_000, time.Minute))

	s.EqualValues(1_000_000, pending(enforcer.Enforcer, s.org), "shadow holds what it would refuse")
	s.Contains(enforcer.logs.String(), "would refuse")
	s.Contains(enforcer.logs.String(), "reason=max_request_cost")
}

func (s *PolicySuite) TestAnUnfundedAccountCannotReservePastItsAvailableBalance() {
	s.usage().Trial(s.T(), s.org, 5_000_000)
	enforcer := s.billed()
	s.joinTier(enforcer, s.app, s.org, openTier)
	s.read(enforcer.Enforcer, s.org)

	s.ErrorIs(enforcer.Reserve(s.owner(), newID(), 6_000_000, time.Minute), ErrNoCredits, "a single estimate larger than the trial balance is refused")
	s.Zero(pending(enforcer.Enforcer, s.org), "a refusal holds nothing")

	lease := newID()
	s.Require().NoError(enforcer.Reserve(s.owner(), lease, 4_000_000, time.Minute))
	s.ErrorIs(enforcer.Reserve(s.owner(), newID(), 1_500_000, time.Minute), ErrNoCredits, "only $1.00 remains available")
	s.EqualValues(4_000_000, pending(enforcer.Enforcer, s.org))

	s.Require().NoError(enforcer.Reserve(s.owner(), lease, 4_000_000, time.Minute), "renewing an existing lease does not count against itself")
	s.Require().NoError(enforcer.Reserve(s.owner(), newID(), 1_000_000, time.Minute), "an estimate equal to the remaining balance is admitted")
	s.EqualValues(5_000_000, pending(enforcer.Enforcer, s.org))
	s.ErrorIs(enforcer.Reserve(s.owner(), newID(), 10_000, time.Minute), ErrNoCredits)
}

func (s *PolicySuite) TestAnUnfundedAccountOvershootInShadowLogsWouldRefuseAndHolds() {
	s.usage().Trial(s.T(), s.org, 5_000_000)
	enforcer := s.billed(func(settings *Settings) { settings.Mode = config.LimitsShadow })
	s.joinTier(enforcer, s.app, s.org, openTier)
	s.read(enforcer.Enforcer, s.org)

	s.NoError(enforcer.Reserve(s.owner(), newID(), 6_000_000, time.Minute))

	s.EqualValues(6_000_000, pending(enforcer.Enforcer, s.org))
	s.Contains(enforcer.logs.String(), "would refuse")
	s.Contains(enforcer.logs.String(), "reason=no_credit")
}

func (s *PolicySuite) TestAFundedAccountMayStillOvershootOnItsLastUnit() {
	s.usage().Credit(s.T(), s.org, 5_000_000)
	enforcer := s.billed()
	s.joinTier(enforcer, s.app, s.org, openTier)
	s.read(enforcer.Enforcer, s.org)

	s.Require().NoError(enforcer.Reserve(s.owner(), newID(), 4_000_000, time.Minute))
	s.NoError(enforcer.Reserve(s.owner(), newID(), 2_000_000, time.Minute), "a funded account admits its last unit while any room is left")
	s.EqualValues(-1_000_000, available(enforcer.Enforcer, s.org))
	s.ErrorIs(enforcer.Reserve(s.owner(), newID(), 1_000_000, time.Minute), ErrNoCredits)
}

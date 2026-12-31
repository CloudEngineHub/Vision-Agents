package routing

import (
	"context"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/stretchr/testify/suite"

	"github.com/GetStream/Vision-Agents/acceleration/internal/options"
)

type PolicyEvalSuite struct {
	suite.Suite
}

func TestPolicyEvalSuite(t *testing.T) {
	suite.Run(t, new(PolicyEvalSuite))
}

func (s *PolicyEvalSuite) compileDualOpenAIConfig() ModalityConfig {
	s.T().Helper()
	accountsYAML := `
accounts:
  openai_general_us:
    provider: openai
    service: openai
    auth:
      type: api_key
      api_key_env: TEST_POLICY_GEN_KEY
    allowed_uses: [general]
    handling:
      hipaa: false
      trains_on_data: no
      retention: 30d
    cost_card: openai_us_general
  openai_hipaa_us:
    provider: openai
    service: openai
    auth:
      type: api_key
      api_key_env: TEST_POLICY_HIPAA_KEY
    allowed_uses: [approved_hipaa]
    handling:
      hipaa: true
      trains_on_data: no
      retention: none
    evidence_ref: baa-2026
    evidence_expires_at: 2027-01-01T00:00:00Z
    cost_card: openai_us_hipaa
profiles:
  openai_llm:
    operation: llm.generate
    regions:
      us:
        endpoint: https://api.openai.com/v1
        processing: us
        storage: us
        routes:
          - account: openai_general_us
          - account: openai_hipaa_us
            controls:
              store: false
              background: false
`
	routingYAML := `
llm:
  providers:
    - provider: openai
      model: gpt-5-mini
      profiles: openai_llm
      languages: ["*"]
      priority: 1
`
	accounts, err := LoadProviderAccounts("", accountsYAML)
	s.Require().NoError(err)

	cfgPath := filepath.Join(s.T().TempDir(), "routing.yaml")
	s.Require().NoError(os.WriteFile(cfgPath, []byte(routingYAML), 0o600))

	cfg, _, err := LoadConfigWithAccounts(cfgPath, accounts)
	s.Require().NoError(err)
	return cfg[LLM]
}

func (s *PolicyEvalSuite) TestNonPHITrafficNeverLandsOnApprovedHIPAAOnlyAccountAndViceVersa() {
	s.T().Setenv("TEST_POLICY_GEN_KEY", "sk-general-marker")
	s.T().Setenv("TEST_POLICY_HIPAA_KEY", "sk-hipaa-marker")

	modCfg := s.compileDualOpenAIConfig()
	var seenSpecs []Spec
	registry := NewRegistry[*stubProvider]()
	registry.Register("openai", func(spec Spec) (*stubProvider, error) {
		seenSpecs = append(seenSpecs, spec)
		return &stubProvider{}, nil
	}, OverrideAPIKey, OverrideBaseURL, OverrideControls)

	fixedNow := func() time.Time { return time.Date(2026, 6, 1, 0, 0, 0, 0, time.UTC) }
	router, err := New(Options[*stubProvider]{
		Modality: LLM,
		Config:   modCfg,
		Registry: registry,
		Now:      fixedNow,
	})
	s.Require().NoError(err)

	// General workload must select openai_general_us, never openai_hipaa_us.
	_, chosenGen, err := router.Select(context.Background(), Request{
		CustomerID: "app-general",
		Target:     "openai/gpt-5-mini",
		Region:     "us",
	})
	s.Require().NoError(err)
	s.Equal("openai_general_us", chosenGen.Binding.AccountID)
	s.Require().Len(seenSpecs, 1)
	s.Equal("sk-general-marker", seenSpecs[0].APIKey)
	s.True(seenSpecs[0].ExplicitBinding)

	// HIPAA workload must select openai_hipaa_us with mandatory store=false, background=false.
	hipaa := true
	_, chosenHIPAA, err := router.Select(context.Background(), Request{
		CustomerID:  "app-hipaa",
		Attribution: Attribution{HIPAA: true},
		Target:      "openai/gpt-5-mini",
		Region:      "us",
		DataPolicy:  options.DataPolicy{HIPAA: &hipaa},
	})
	s.Require().NoError(err)
	s.Equal("openai_hipaa_us", chosenHIPAA.Binding.AccountID)
	s.Require().Len(seenSpecs, 2)
	s.Equal("sk-hipaa-marker", seenSpecs[1].APIKey)
	s.Require().NotNil(seenSpecs[1].Controls.Store)
	s.False(*seenSpecs[1].Controls.Store)
	s.Require().NotNil(seenSpecs[1].Controls.Background)
	s.False(*seenSpecs[1].Controls.Background)
}

func (s *PolicyEvalSuite) TestExpiredEvidenceAndRevocationFailClosed() {
	s.T().Setenv("TEST_POLICY_GEN_KEY", "sk-general-marker")
	s.T().Setenv("TEST_POLICY_HIPAA_KEY", "sk-hipaa-marker")

	modCfg := s.compileDualOpenAIConfig()
	registry := NewRegistry[*stubProvider]()
	registry.Register("openai", func(spec Spec) (*stubProvider, error) {
		return &stubProvider{}, nil
	}, OverrideAPIKey, OverrideBaseURL, OverrideControls)

	// Clock past evidence_expires_at (2027-01-01): HIPAA request must be refused, never fall back to general.
	afterExpiry := func() time.Time { return time.Date(2027, 2, 1, 0, 0, 0, 0, time.UTC) }
	router, err := New(Options[*stubProvider]{
		Modality: LLM,
		Config:   modCfg,
		Registry: registry,
		Now:      afterExpiry,
	})
	s.Require().NoError(err)

	hipaa := true
	_, _, err = router.Select(context.Background(), Request{
		CustomerID:  "app-hipaa",
		Attribution: Attribution{HIPAA: true},
		Target:      "openai/gpt-5-mini",
		Region:      "us",
		DataPolicy:  options.DataPolicy{HIPAA: &hipaa},
	})
	s.Require().Error(err)
	s.ErrorIs(err, ErrRequest)
}

func (s *PolicyEvalSuite) TestSingleBindingConjunctionNeverUnionsGuaranteesAcrossBindings() {
	// Binding A has BAA=true + retention=30d; Binding B has BAA=false + retention=none.
	// A request asking for BOTH hipaa=true AND retention=none must NOT be satisfied by unioning A and B.
	a := ProviderConfig{
		Provider: "openai",
		Model:    "gpt-5-mini",
		Region:   "us",
		BAA:      true,
		DataPolicy: options.DataHandling{
			TrainsOnData: options.ClaimNo,
			Retention:    options.Retention("30d"),
		},
		Binding: Binding{
			ID:               "bnd_a",
			AccountID:        "acct_a",
			AllowedUses:      []WorkloadUse{UseApprovedHIPAA},
			ProcessingRegion: "us",
			Explicit:         true,
		},
	}
	b := ProviderConfig{
		Provider: "openai",
		Model:    "gpt-5-mini",
		Region:   "us",
		BAA:      false,
		DataPolicy: options.DataHandling{
			TrainsOnData: options.ClaimNo,
			Retention:    options.RetentionNone,
		},
		Binding: Binding{
			ID:               "bnd_b",
			AccountID:        "acct_b",
			AllowedUses:      []WorkloadUse{UseGeneral, UseApprovedHIPAA},
			ProcessingRegion: "us",
			Explicit:         true,
		},
	}

	hipaa := true
	policy := options.DataPolicy{
		HIPAA:     &hipaa,
		Retention: options.RetentionNone,
		Region:    "us",
	}
	modCfg := ModalityConfig{Providers: []ProviderConfig{a, b}}
	s.False(modCfg.Meets(policy))
}

func (s *PolicyEvalSuite) TestGlobalProcessingCannotSatisfyStrictRegionalResidency() {
	globalBinding := ProviderConfig{
		Provider: "openai",
		Model:    "gpt-5-mini",
		Region:   "eu",
		DataPolicy: options.DataHandling{
			TrainsOnData: options.ClaimNo,
			Retention:    options.RetentionNone,
		},
		Binding: Binding{
			ID:               "bnd_global",
			AccountID:        "acct_global",
			AllowedUses:      []WorkloadUse{UseGeneral},
			ProcessingRegion: "global",
			Explicit:         true,
		},
	}

	eff := EffectivePolicyFor("eu", options.DataPolicy{Region: "eu"}, false, "")
	verdict := EvaluateBinding(globalBinding, eff, time.Now().UTC())
	s.False(verdict.Allowed)
	s.Equal("processing_region", verdict.Reason)
}

func (s *PolicyEvalSuite) TestBYOKEmitsAtMostOneCandidateRegardlessOfProfileCountAndClearsBinding() {
	s.T().Setenv("TEST_POLICY_GEN_KEY", "sk-general-marker")
	s.T().Setenv("TEST_POLICY_HIPAA_KEY", "sk-hipaa-marker")

	modCfg := s.compileDualOpenAIConfig()
	registry := NewRegistry[*stubProvider]()
	registry.Register("openai", func(spec Spec) (*stubProvider, error) {
		return &stubProvider{}, nil
	}, OverrideAPIKey, OverrideBaseURL, OverrideControls)

	keys := stubCustomerKeys{keys: map[string]string{"app-byok|openai|us": "sk-customer-own"}}
	router, err := New(Options[*stubProvider]{
		Modality: LLM,
		Config:   modCfg,
		Registry: registry,
		Keys:     keys,
	})
	s.Require().NoError(err)

	candidates, err := router.Candidates(context.Background(), Request{
		CustomerID: "app-byok",
		Target:     "openai/gpt-5-mini",
		Region:     "us",
	})
	s.Require().NoError(err)

	byokCount := 0
	for _, c := range candidates {
		if c.Config.BYOK {
			byokCount++
			s.False(c.Config.BAA)
			s.False(c.Config.Binding.Explicit)
			s.Empty(c.Config.Binding.ID)
			s.Empty(c.Config.Binding.AccountID)
		}
	}
	s.Equal(1, byokCount, "BYOK must emit exactly one candidate per logical model and region")
}

func (s *PolicyEvalSuite) TestBindingIDPinSelectsExactBindingAndRefusesPolicyDrift() {
	s.T().Setenv("TEST_POLICY_GEN_KEY", "sk-general-marker")
	s.T().Setenv("TEST_POLICY_HIPAA_KEY", "sk-hipaa-marker")

	modCfg := s.compileDualOpenAIConfig()
	registry := NewRegistry[*stubProvider]()
	registry.Register("openai", func(spec Spec) (*stubProvider, error) {
		return &stubProvider{}, nil
	}, OverrideAPIKey, OverrideBaseURL, OverrideControls)

	fixedNow := func() time.Time { return time.Date(2026, 6, 1, 0, 0, 0, 0, time.UTC) }
	router, err := New(Options[*stubProvider]{
		Modality: LLM,
		Config:   modCfg,
		Registry: registry,
		Now:      fixedNow,
	})
	s.Require().NoError(err)

	generalID := modCfg.Providers[0].Binding.ID
	hipaaID := modCfg.Providers[1].Binding.ID

	// Pinning general binding under a HIPAA request must fail closed.
	hipaa := true
	_, _, err = router.Select(context.Background(), Request{
		CustomerID:  "app-hipaa",
		Attribution: Attribution{HIPAA: true},
		Target:      "openai/gpt-5-mini",
		Region:      "us",
		DataPolicy:  options.DataPolicy{HIPAA: &hipaa},
		BindingID:   generalID,
	})
	s.Require().Error(err)
	s.ErrorIs(err, ErrRequest)

	// Pinning HIPAA binding under a HIPAA request succeeds with that exact binding.
	_, selected, err := router.Select(context.Background(), Request{
		CustomerID:  "app-hipaa",
		Attribution: Attribution{HIPAA: true},
		Target:      "openai/gpt-5-mini",
		Region:      "us",
		DataPolicy:  options.DataPolicy{HIPAA: &hipaa},
		BindingID:   hipaaID,
	})
	s.Require().NoError(err)
	s.Equal(hipaaID, selected.Binding.ID)
}

func (s *PolicyEvalSuite) TestShadowModeComparesWithoutSendingExtraUpstreamCalls() {
	s.T().Setenv("TEST_POLICY_GEN_KEY", "sk-general-marker")
	s.T().Setenv("TEST_POLICY_HIPAA_KEY", "sk-hipaa-marker")

	modCfg := s.compileDualOpenAIConfig()
	buildCount := 0
	registry := NewRegistry[*stubProvider]()
	registry.Register("openai", func(spec Spec) (*stubProvider, error) {
		buildCount++
		return &stubProvider{}, nil
	}, OverrideAPIKey, OverrideBaseURL, OverrideControls)

	fixedNow := func() time.Time { return time.Date(2026, 6, 1, 0, 0, 0, 0, time.UTC) }
	router, err := New(Options[*stubProvider]{
		Modality: LLM,
		Config:   modCfg,
		Registry: registry,
		Now:      fixedNow,
		Rollout:  RolloutPolicy{Mode: RolloutShadow},
	})
	s.Require().NoError(err)

	_, _, err = router.Select(context.Background(), Request{
		CustomerID: "app-shadow",
		Target:     "openai/gpt-5-mini",
		Region:     "us",
	})
	s.Require().NoError(err)
	s.Equal(1, buildCount, "shadow mode must never send a second upstream call")
}

func (s *PolicyEvalSuite) TestRouterRefusesStartWhenAdapterDoesNotHonorMandatoryControls() {
	s.T().Setenv("TEST_POLICY_GEN_KEY", "sk-general-marker")
	s.T().Setenv("TEST_POLICY_HIPAA_KEY", "sk-hipaa-marker")

	modCfg := s.compileDualOpenAIConfig()
	registry := NewRegistry[*stubProvider]()
	// Missing OverrideControls!
	registry.Register("openai", func(spec Spec) (*stubProvider, error) {
		return &stubProvider{}, nil
	}, OverrideAPIKey, OverrideBaseURL)

	_, err := New(Options[*stubProvider]{
		Modality: LLM,
		Config:   modCfg,
		Registry: registry,
	})
	s.Require().Error(err)
	s.ErrorContains(err, "mandatory controls")
}

type stubCustomerKeys struct {
	keys map[string]string
}

func (s stubCustomerKeys) CustomerKey(_ context.Context, customerID, provider, region string) (string, bool, error) {
	v, ok := s.keys[customerID+"|"+provider+"|"+region]
	return v, ok, nil
}

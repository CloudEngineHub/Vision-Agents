package routing

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/stretchr/testify/suite"

	"github.com/GetStream/Vision-Agents/acceleration/internal/options"
	"github.com/GetStream/Vision-Agents/acceleration/internal/pricing"
	"github.com/GetStream/Vision-Agents/acceleration/internal/usage"
)

type PolicyE2ESuite struct {
	suite.Suite
}

func TestPolicyE2ESuite(t *testing.T) {
	suite.Run(t, new(PolicyE2ESuite))
}

func (s *PolicyE2ESuite) TestCommittedExampleProviderAccountsOverlayLoadsAndCompilesCleanly() {
	s.T().Setenv("OPENAI_API_KEY_GENERAL_US", "sk-example-gen")
	s.T().Setenv("OPENAI_API_KEY_HIPAA_US", "sk-example-hipaa")
	s.T().Setenv("DEEPGRAM_API_KEY_US", "dg-example-us")
	s.T().Setenv("VERTEX_PROJECT_ID_EU_HIPAA", "gcp-eu-hipaa-proj")

	accounts, err := LoadProviderAccounts("provider-accounts.example.yaml", "")
	s.Require().NoError(err)
	s.Require().NotNil(accounts)
	s.Equal("example-v1", accounts.Revision)

	routingPath := filepath.Join(s.T().TempDir(), "router.yaml")
	s.Require().NoError(os.WriteFile(routingPath, []byte(`
llm:
  providers:
    - provider: openai
      model: gpt-5-mini
      profiles: openai_llm
      languages: ["*"]
      priority: 1
    - provider: vertex
      model: gemini-2.5-flash
      profiles: vertex_llm
      languages: ["*"]
      priority: 2
stt:
  providers:
    - provider: deepgram
      model: nova-3
      profiles: deepgram_stt
      languages: ["en"]
      priority: 1
`), 0o600))

	cfg, _, err := LoadConfigWithAccounts(routingPath, accounts)
	s.Require().NoError(err)

	report := CheckAccounts(cfg, accounts, time.Date(2026, 6, 1, 0, 0, 0, 0, time.UTC))
	s.True(report.OK(), "expected healthy example overlay, got issues: %v", report.Issues)
	s.Len(cfg[LLM].Providers, 3) // openai general US + openai hipaa US + vertex EU HIPAA
	s.Len(cfg[STT].Providers, 2) // deepgram standard + deepgram hipaa_opt_out
}

func (s *PolicyE2ESuite) TestFullMatrixCanaryRolloutRotationAccountingAndRollbackCompatibility() {
	// Start with general US primary unset so it falls back to legacy alias OPENAI_API_KEY,
	// and dedicated HIPAA key set.
	s.T().Setenv("OPENAI_API_KEY", "sk-legacy-general-key")
	s.T().Setenv("OPENAI_API_KEY_GENERAL_US", "")
	s.Require().NoError(os.Unsetenv("OPENAI_API_KEY_GENERAL_US"))
	s.T().Setenv("OPENAI_API_KEY_HIPAA_US", "sk-dedicated-hipaa-key")
	s.T().Setenv("DEEPGRAM_API_KEY_US", "dg-us-key")
	s.T().Setenv("VERTEX_PROJECT_ID_EU_HIPAA", "gcp-eu-hipaa-proj")

	accounts, err := LoadProviderAccounts("provider-accounts.example.yaml", "")
	s.Require().NoError(err)

	routingPath := filepath.Join(s.T().TempDir(), "router.yaml")
	s.Require().NoError(os.WriteFile(routingPath, []byte(`
llm:
  providers:
    - provider: openai
      model: gpt-5-mini
      profiles: openai_llm
      languages: ["*"]
      priority: 1
    - provider: vertex
      model: gemini-2.5-flash
      profiles: vertex_llm
      languages: ["*"]
      priority: 2
`), 0o600))

	cfg, _, err := LoadConfigWithAccounts(routingPath, accounts)
	s.Require().NoError(err)

	var seen []Spec
	registry := NewRegistry[*stubProvider]()
	registry.Register("openai", func(spec Spec) (*stubProvider, error) {
		seen = append(seen, spec)
		return &stubProvider{}, nil
	}, OverrideAPIKey, OverrideBaseURL, OverrideControls)
	registry.Register("vertex", func(spec Spec) (*stubProvider, error) {
		seen = append(seen, spec)
		return &stubProvider{}, nil
	}, OverrideBaseURL, OverrideProjectID)

	sellList, err := pricing.NewList("sell-v1", []pricing.Entry{
		pricing.Priced(pricing.Entry{
			Modality: string(LLM),
			Provider: "openai",
			Model:    "gpt-5-mini",
			Region:   pricing.RegionUS,
			Rates:    map[pricing.Meter]pricing.Rate{pricing.InputTokens: {USD: 2.00, Per: 1_000_000}},
		}),
	}, nil)
	s.Require().NoError(err)

	costList, err := pricing.NewCostList("cc-v1", []pricing.CostCardEntry{
		{
			CostCard: "openai_us_general",
			Modality: string(LLM),
			Provider: "openai",
			Model:    "gpt-5-mini",
			Region:   pricing.RegionUS,
			Rates:    map[pricing.Meter]pricing.Rate{pricing.InputTokens: {USD: 2.00, Per: 1_000_000}},
		},
		{
			CostCard: "openai_us_hipaa",
			Modality: string(LLM),
			Provider: "openai",
			Model:    "gpt-5-mini",
			Region:   pricing.RegionUS,
			Rates:    map[pricing.Meter]pricing.Rate{pricing.InputTokens: {USD: 2.20, Per: 1_000_000}},
		},
	}, nil)
	s.Require().NoError(err)

	nowFn := func() time.Time { return time.Date(2026, 6, 1, 0, 0, 0, 0, time.UTC) }
	router, err := New(Options[*stubProvider]{
		Modality: LLM,
		Config:   cfg[LLM],
		Registry: registry,
		Pricer:   sellList,
		Now:      nowFn,
		// Canary enforce app-canary while app-other stays in shadow.
		Rollout: RolloutPolicy{
			Mode:        RolloutShadow,
			EnforceApps: []string{"app-canary"},
		},
	})
	s.Require().NoError(err)
	router.SetCostPricer(costList)

	// 1. Canary general US request uses legacy alias before primary rotation.
	_, chosenGen, err := router.Select(context.Background(), Request{
		CustomerID: "app-canary",
		Target:     "openai/gpt-5-mini",
		Region:     pricing.RegionUS,
	})
	s.Require().NoError(err)
	s.Equal("openai_general_us", chosenGen.Binding.AccountID)
	s.Equal("sk-legacy-general-key", seen[len(seen)-1].APIKey)

	// 2. Canary HIPAA US request routes exclusively to dedicated HIPAA account + controls.
	hipaa := true
	_, chosenHIPAA, err := router.Select(context.Background(), Request{
		CustomerID:  "app-canary",
		Attribution: Attribution{HIPAA: true},
		Target:      "openai/gpt-5-mini",
		Region:      pricing.RegionUS,
		DataPolicy:  options.DataPolicy{HIPAA: &hipaa},
	})
	s.Require().NoError(err)
	s.Equal("openai_hipaa_us", chosenHIPAA.Binding.AccountID)
	s.Equal("sk-dedicated-hipaa-key", seen[len(seen)-1].APIKey)
	s.NotNil(seen[len(seen)-1].Controls.Store)
	s.False(*seen[len(seen)-1].Controls.Store)

	// 3. EU HIPAA Vertex workload receives explicit project_env ProjectID.
	_, chosenVertex, err := router.Select(context.Background(), Request{
		CustomerID:  "app-canary",
		Attribution: Attribution{HIPAA: true},
		Target:      "vertex/gemini-2.5-flash",
		Region:      pricing.RegionEU,
		DataPolicy:  options.DataPolicy{HIPAA: &hipaa, Region: pricing.RegionEU},
	})
	s.Require().NoError(err)
	s.Equal("vertex_eu_hipaa", chosenVertex.Binding.AccountID)
	s.Equal("gcp-eu-hipaa-proj", seen[len(seen)-1].ProjectID)

	// 4. Dual accounting produces identical customer charge (2160) with distinct vendor cost (2000 vs 2200)
	// and ships cleanly with optional omitempty fields.
	genRow, _ := router.recorder.price(chosenGen, Stat{
		Owner:     Owner{CustomerID: "app-canary", Attribution: Attribution{OrganizationID: "org-1"}},
		UsageID:   uuid.New(),
		StartedAt: nowFn(),
		Usage:     Usage{InputTokens: 1_000},
		Success:   true,
	})
	hipaaRow, _ := router.recorder.price(chosenHIPAA, Stat{
		Owner:     Owner{CustomerID: "app-canary", Attribution: Attribution{OrganizationID: "org-2", HIPAA: true}},
		UsageID:   uuid.New(),
		StartedAt: nowFn(),
		Usage:     Usage{InputTokens: 1_000},
		Success:   true,
	})
	s.Equal(int64(2160), genRow.CostMicros)
	s.Equal(int64(2000), genRow.BaseCostMicros)
	s.Equal(int64(2160), hipaaRow.CostMicros)
	s.Equal(int64(2200), hipaaRow.BaseCostMicros)

	// 5. Rollback compatibility: legacy event omits new attribution keys via omitempty, and older
	// reader decoding JSON without attribution fields succeeds cleanly.
	legacyEv := usage.Event{
		UsageID:        uuid.New(),
		OccurredAt:     nowFn(),
		OrganizationID: "org-legacy",
		AppID:          "app-legacy",
		APIKey:         "key-1",
		Meter:          string(LLM),
		CostMicros:     100,
		Billable:       true,
		Source:         "router/us/old",
	}
	encoded, err := json.Marshal(legacyEv)
	s.Require().NoError(err)
	s.NotContains(string(encoded), "binding_id")
	s.NotContains(string(encoded), "cost_card")

	var decoded usage.Event
	s.Require().NoError(json.Unmarshal(encoded, &decoded))
	s.Equal(legacyEv.UsageID, decoded.UsageID)
	s.Empty(decoded.BindingID)
	s.Empty(decoded.CostCard)

	// 6. Key rotation: once primary env is populated, it takes over exclusively without merging legacy key.
	s.T().Setenv("OPENAI_API_KEY_GENERAL_US", "sk-rotated-primary-key")
	routerRotated, err := New(Options[*stubProvider]{
		Modality: LLM,
		Config:   cfg[LLM],
		Registry: registry,
		Now:      nowFn,
	})
	s.Require().NoError(err)
	_, _, err = routerRotated.Select(context.Background(), Request{
		CustomerID: "app-canary",
		Target:     "openai/gpt-5-mini",
		Region:     pricing.RegionUS,
	})
	s.Require().NoError(err)
	s.Equal("sk-rotated-primary-key", seen[len(seen)-1].APIKey)
}

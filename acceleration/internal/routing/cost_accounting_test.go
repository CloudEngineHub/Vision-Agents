package routing

import (
	"context"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/stretchr/testify/suite"

	"github.com/GetStream/Vision-Agents/acceleration/internal/pricing"
	"github.com/GetStream/Vision-Agents/acceleration/prices"
)

type CostAccountingSuite struct {
	suite.Suite
}

func TestCostAccountingSuite(t *testing.T) {
	suite.Run(t, new(CostAccountingSuite))
}

func (s *CostAccountingSuite) TestPairedUSFixtureRecordsIdenticalCustomerChargeAndDistinctVendorCostsAndAbsorbedRetry() {
	// Customer sell catalog: $2.00/1M input * 1.08 = $2.16/1M -> 2160 micros per 1,000 tokens.
	sellList, err := pricing.NewList("sell-v1", []pricing.Entry{
		pricing.Priced(pricing.Entry{
			Modality: string(LLM),
			Provider: "openai",
			Model:    "gpt-5-mini",
			Region:   pricing.RegionUS,
			Rates:    map[pricing.Meter]pricing.Rate{pricing.InputTokens: {USD: 2.00, Per: 1_000_000}},
		}),
		pricing.Priced(pricing.Entry{
			Modality: string(LLM),
			Provider: "openai",
			Model:    "gpt-5-mini",
			Region:   pricing.RegionUS,
			BYOK:     true,
			Rates:    map[pricing.Meter]pricing.Rate{pricing.InputTokens: {USD: 2.00, Per: 1_000_000}},
		}),
	}, nil)
	s.Require().NoError(err)

	// Private Cost Cards:
	// - openai_us_general: $2.00/1M (2000 micros per 1,000 tokens)
	// - openai_us_hipaa:   $2.20/1M (2200 micros per 1,000 tokens; 4000 tokens at $0.11/1M = 440, or at $2.20/1M = 8800)
	// - openai_us_hipaa_retry: $0.11/1M -> 4000 tokens = 440 micros (matches exact 440 absorbed retry example)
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
		{
			CostCard: "openai_us_hipaa_fast",
			Modality: string(LLM),
			Provider: "openai",
			Model:    "gpt-5-mini",
			Region:   pricing.RegionUS,
			Rates:    map[pricing.Meter]pricing.Rate{pricing.InputTokens: {USD: 0.11, Per: 1_000_000}},
		},
	}, nil)
	s.Require().NoError(err)

	recorder := newRecorder(LLM, nil, nil, nil, nil, sellList, nil)
	recorder.SetCostPricer(costList)

	generalCfg := ProviderConfig{
		Provider: "openai",
		Model:    "gpt-5-mini",
		Region:   pricing.RegionUS,
		Binding: Binding{
			ID:                "bnd_gen_us",
			Revision:          "rev_1",
			AccountID:         "openai_general_us",
			Processor:         "openai",
			InvoiceAccountRef: "inv_openai_general_us",
			CostCard:          "openai_us_general",
			CostRegion:        pricing.RegionUS,
			Operation:         "llm.generate",
			Explicit:          true,
		},
	}
	hipaaCfg := ProviderConfig{
		Provider: "openai",
		Model:    "gpt-5-mini",
		Region:   pricing.RegionUS,
		BAA:      true,
		Binding: Binding{
			ID:                "bnd_hipaa_us",
			Revision:          "rev_1",
			AccountID:         "openai_hipaa_us",
			Processor:         "openai",
			InvoiceAccountRef: "inv_openai_hipaa_us",
			CostCard:          "openai_us_hipaa",
			CostRegion:        pricing.RegionUS,
			Operation:         "llm.generate",
			Explicit:          true,
		},
	}

	now := time.Date(2026, 11, 2, 12, 0, 0, 0, time.UTC)

	// 1. General US billable request: customer charge 2160, vendor cost 2000.
	genRow, _ := recorder.price(generalCfg, Stat{
		Owner:         Owner{CustomerID: "app-1", Attribution: Attribution{OrganizationID: "org-1"}, Tags: Tags{"env": "prod"}},
		UsageID:       uuid.New(),
		StartedAt:     now,
		Usage:         Usage{InputTokens: 1_000},
		LogicalWorkID: "work-1",
		AttemptID:     "att-1",
		Success:       true,
	})
	s.Equal(int64(2160), genRow.CostMicros)
	s.Equal(int64(2000), genRow.BaseCostMicros)
	s.True(genRow.Billable)
	s.Equal("bnd_gen_us", genRow.BindingID)
	s.Equal("inv_openai_general_us", genRow.InvoiceAccountRef)
	s.Equal("openai_us_general", genRow.CostCard)
	s.Equal("cc-v1", genRow.CostVersion)
	s.Equal("work-1", genRow.LogicalWorkID)
	s.Equal("att-1", genRow.AttemptID)
	// Internal attribution must never leak into customer Tags.
	s.Equal(map[string]string{"env": "prod"}, genRow.Tags)

	// 2. HIPAA US billable request: SAME customer charge 2160, HIGHER vendor cost 2200.
	hipaaRow, _ := recorder.price(hipaaCfg, Stat{
		Owner:         Owner{CustomerID: "app-2", Attribution: Attribution{OrganizationID: "org-2", HIPAA: true}},
		UsageID:       uuid.New(),
		StartedAt:     now,
		Usage:         Usage{InputTokens: 1_000},
		LogicalWorkID: "work-2",
		AttemptID:     "att-1",
		Success:       true,
	})
	s.Equal(int64(2160), hipaaRow.CostMicros)
	s.Equal(int64(2200), hipaaRow.BaseCostMicros)
	s.True(hipaaRow.Billable)
	s.Equal("bnd_hipaa_us", hipaaRow.BindingID)
	s.Equal("inv_openai_hipaa_us", hipaaRow.InvoiceAccountRef)
	s.Equal("openai_us_hipaa", hipaaRow.CostCard)
	s.Equal("cc-v1", hipaaRow.CostVersion)

	// 3. Absorbed 4000-token retry (Free: true): 0 customer charge, 440 vendor cost preserved!
	retryCfg := hipaaCfg
	retryCfg.Binding.CostCard = "openai_us_hipaa_fast"
	retryRow, _ := recorder.price(retryCfg, Stat{
		Owner:         Owner{CustomerID: "app-2", Attribution: Attribution{OrganizationID: "org-2", HIPAA: true}},
		UsageID:       uuid.New(),
		StartedAt:     now,
		Usage:         Usage{InputTokens: 4_000},
		Free:          true,
		LogicalWorkID: "work-2",
		AttemptID:     "att-retry-1",
		Success:       false,
	})
	s.Equal(int64(0), retryRow.CostMicros)
	s.False(retryRow.Billable)
	s.Equal(int64(440), retryRow.BaseCostMicros)

	// 4. CostElsewhere zeroes vendor cost so another row carrying the cost is not double-counted.
	elsewhereRow, _ := recorder.price(hipaaCfg, Stat{
		Owner:         Owner{CustomerID: "app-2", Attribution: Attribution{OrganizationID: "org-2"}},
		UsageID:       uuid.New(),
		StartedAt:     now,
		Usage:         Usage{InputTokens: 1_000},
		Free:          true,
		CostElsewhere: true,
	})
	s.Equal(int64(0), elsewhereRow.CostMicros)
	s.Equal(int64(0), elsewhereRow.BaseCostMicros)

	// 5. BYOK charges customer BYOK fee (20% of $2.00 = 400 micros) and records 0 managed vendor cost.
	byokCfg := hipaaCfg
	byokCfg.BYOK = true
	byokRow, _ := recorder.price(byokCfg, Stat{
		Owner:     Owner{CustomerID: "app-byok", Attribution: Attribution{OrganizationID: "org-3"}},
		UsageID:   uuid.New(),
		StartedAt: now,
		Usage:     Usage{InputTokens: 1_000},
		Success:   true,
	})
	s.Equal(int64(400), byokRow.CostMicros)
	s.Equal(int64(0), byokRow.BaseCostMicros)
	s.Empty(byokRow.CostCard)
	s.Empty(byokRow.InvoiceAccountRef)
	s.Empty(byokRow.BindingID)

	// 6. Shipped usage.Event carries all attribution fields without altering UsageID.
	ev := eventOf(hipaaRow, "router/us/pod-1")
	s.Equal(hipaaRow.UsageID, ev.UsageID)
	s.Equal("bnd_hipaa_us", ev.BindingID)
	s.Equal("rev_1", ev.BindingRevision)
	s.Equal("openai", ev.Processor)
	s.Equal("inv_openai_hipaa_us", ev.InvoiceAccountRef)
	s.Equal("openai_us_hipaa", ev.CostCard)
	s.Equal("cc-v1", ev.CostVersion)
	s.Equal(pricing.RegionUS, ev.CostRegion)
	s.Equal("llm.generate", ev.Operation)
	s.Equal("work-2", ev.LogicalWorkID)
	s.Equal("att-1", ev.AttemptID)
}

type fakeReserverGate struct {
	reserved []int64
}

func (f *fakeReserverGate) Admit(context.Context, Owner) (Admission, error) {
	return Admission{}, nil
}
func (f *fakeReserverGate) Reserve(_ Owner, _ uuid.UUID, micros int64, _ time.Duration) error {
	f.reserved = append(f.reserved, micros)
	return nil
}
func (f *fakeReserverGate) Release(uuid.UUID) {}

func (s *CostAccountingSuite) TestPrivacyPolicyPriceAttributesPriceReserveAndDetectNegativeMargin() {
	s.T().Setenv("TEST_OAI_GEN_US", "sk-gen")
	s.T().Setenv("TEST_OAI_HIPAA_US", "sk-hipaa")

	accounts, err := ParseProviderAccounts([]byte(`
revision: privacy-pricing-v1
accounts:
  openai_general_us:
    provider: openai
    service: openai
    cost_card: openai_us_general
    auth:
      type: api_key
      api_key_env: TEST_OAI_GEN_US
    allowed_uses: [general]
    handling:
      hipaa: false
      trains_on_data: no
      retention: 30d
  openai_hipaa_us:
    provider: openai
    service: openai
    cost_card: openai_us_hipaa
    auth:
      type: api_key
      api_key_env: TEST_OAI_HIPAA_US
    allowed_uses: [approved_hipaa]
    handling:
      hipaa: true
      trains_on_data: no
      retention: none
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
            endpoint: https://us.api.openai.com/v1
            price_attributes:
              data_residency: us
            controls:
              store: false
              background: false
`))
	s.Require().NoError(err)

	cfg, _, err := parseFileWithAccounts([]byte(`
llm:
  providers:
    - provider: openai
      model: gpt-6.3-astra
      profiles: openai_llm
      languages: ["*"]
`), accounts)
	s.Require().NoError(err)
	s.Require().Len(cfg[LLM].Providers, 2)
	generalCfg := cfg[LLM].Providers[0]
	hipaaCfg := cfg[LLM].Providers[1]
	s.Empty(generalCfg.Binding.PriceAttributes)
	s.Equal(map[string]string{"data_residency": "us"}, hipaaCfg.Binding.PriceAttributes)

	// Items(cfg) emits BOTH the standard US sell item and the US data-residency sell item.
	s.Len(Items(cfg), 2)

	sellList, err := pricing.NewList("vendor", prices.Vendor().Entries, nil)
	s.Require().NoError(err)
	costList, err := pricing.NewCostList("cc-v1", []pricing.CostCardEntry{
		{
			CostCard: "openai_us_general", Modality: string(LLM), Provider: "openai", Model: "gpt-6.3-astra", Region: pricing.RegionUS,
			Rates: map[pricing.Meter]pricing.Rate{
				pricing.InputTokens:  {USD: 8.0, Per: 1_000_000},
				pricing.OutputTokens: {USD: 40.0, Per: 1_000_000},
			},
		},
		{
			CostCard: "openai_us_hipaa", Modality: string(LLM), Provider: "openai", Model: "gpt-6.3-astra", Region: pricing.RegionUS,
			When: map[string]string{"data_residency": "us"},
			Rates: map[pricing.Meter]pricing.Rate{
				pricing.InputTokens:  {USD: 8.8, Per: 1_000_000},
				pricing.OutputTokens: {USD: 44.0, Per: 1_000_000},
			},
		},
	}, nil)
	s.Require().NoError(err)

	// With price_attributes={data_residency: us}, CheckAccountsWithPricing is completely green.
	okReport := CheckAccountsWithPricing(cfg, accounts, sellList, costList, time.Now().UTC())
	s.True(okReport.OK(), "unexpected issues: %v", okReport.Issues)

	gate := &fakeReserverGate{}
	writer := NewWriter(WriterOptions{Gate: gate})
	defer writer.Close(s.T().Context())
	recorder := newRecorder(LLM, nil, nil, gate, writer, sellList, nil)
	recorder.SetCostPricer(costList)

	// Standard US request: $8.00/1M vendor -> $8.64/1M customer (8,640 micros per 1k tokens).
	genRow, _ := recorder.price(generalCfg, Stat{Usage: Usage{InputTokens: 1_000}, Success: true})
	s.Equal(int64(8_640), genRow.CostMicros)
	s.Equal(int64(8_000), genRow.BaseCostMicros)
	s.Equal("llm-openai-gpt-6-3-astra-us", genRow.SKU)
	s.Empty(genRow.Attributes)

	// HIPAA US data-residency request: $8.80/1M vendor -> $9.504/1M customer (9,504 micros per 1k tokens).
	hipaaRow, _ := recorder.price(hipaaCfg, Stat{Usage: Usage{InputTokens: 1_000}, Success: true})
	s.Equal(int64(9_504), hipaaRow.CostMicros)
	s.Equal(int64(8_800), hipaaRow.BaseCostMicros)
	s.Greater(hipaaRow.CostMicros, hipaaRow.BaseCostMicros, "privacy binding must preserve positive margin")
	s.Equal("llm-openai-gpt-6-3-astra-data-residency-us-us", hipaaRow.SKU)
	s.Equal(map[string]string{"data_residency": "us"}, hipaaRow.Attributes)

	// Combined privacy attribute + runtime service_tier=priority -> exact 2.2x rate ($19.008/1M = 19,008 micros).
	priorityRow, _ := recorder.price(hipaaCfg, Stat{
		Usage:      Usage{InputTokens: 1_000},
		Attributes: map[string]string{"service_tier": "priority"},
		Success:    true,
	})
	s.Equal(int64(19_008), priorityRow.CostMicros)
	s.Equal("llm-openai-gpt-6-3-astra-data-residency-us-service-tier-priority-us", priorityRow.SKU)
	s.Equal(map[string]string{"data_residency": "us", "service_tier": "priority"}, priorityRow.Attributes)

	// QuoteStat and Reserve both price at the higher privacy-policy sell rate.
	s.Equal(int64(9_504), recorder.Quote(hipaaCfg, Usage{InputTokens: 1_000}).CostMicros)
	s.Require().NoError(recorder.Reserve(hipaaCfg, Owner{CustomerID: "app-hipaa"}, uuid.New(), pricing.Quantities{pricing.InputTokens: 1_000}, time.Minute))
	// Writer with no store/live doesn't record, so verify QuoteStat directly too:
	s.Equal(int64(8_640), recorder.Quote(generalCfg, Usage{InputTokens: 1_000}).CostMicros)

	// Now remove price_attributes from hipaaCfg while keeping its +10% cost card:
	// CheckAccountsWithPricing MUST flag negative margin ($8.80 vendor > $8.64 customer sell)!
	badCfg := Config{LLM: ModalityConfig{Providers: []ProviderConfig{generalCfg, hipaaCfg}}}
	badCfg[LLM].Providers[1].Binding.PriceAttributes = nil
	// Cost card without `when` matches the attribute-less binding at $8.80/1M.
	badCostList, err := pricing.NewCostList("cc-bad", []pricing.CostCardEntry{
		{
			CostCard: "openai_us_general", Modality: string(LLM), Provider: "openai", Model: "gpt-6.3-astra", Region: pricing.RegionUS,
			Rates: map[pricing.Meter]pricing.Rate{pricing.InputTokens: {USD: 8.0, Per: 1_000_000}},
		},
		{
			CostCard: "openai_us_hipaa", Modality: string(LLM), Provider: "openai", Model: "gpt-6.3-astra", Region: pricing.RegionUS,
			Rates: map[pricing.Meter]pricing.Rate{pricing.InputTokens: {USD: 8.8, Per: 1_000_000}},
		},
	}, nil)
	s.Require().NoError(err)
	badReport := CheckAccountsWithPricing(badCfg, accounts, sellList, badCostList, time.Now().UTC())
	s.False(badReport.OK())
	s.Require().NotEmpty(badReport.Issues)
	s.Contains(badReport.Issues[0], "negative margin")
}

func (s *CostAccountingSuite) TestPriceAttributesRejectsPrivateInternalKeys() {
	for _, forbidden := range []string{"account_id", "binding_id", "cost_card", "invoice_account_ref", "api_key"} {
		_, err := ParseProviderAccounts([]byte(`
revision: bad-attr
accounts:
  a1:
    provider: openai
    auth: {type: api_key, api_key_env: SOME_KEY}
    allowed_uses: [general]
    handling: {trains_on_data: no, retention: none}
profiles:
  p1:
    operation: llm.generate
    price_attributes:
      ` + forbidden + `: leaked
    regions:
      us:
        accounts: [a1]
`))
		s.Require().Error(err, "forbidden key %q must be rejected", forbidden)
		s.ErrorContains(err, "reserved")
	}
}

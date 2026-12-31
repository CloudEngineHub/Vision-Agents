//go:build integration

package store

import (
	"time"

	"github.com/google/uuid"

	"github.com/GetStream/Vision-Agents/acceleration/internal/pricing"
)

func (s *StoreSuite) TestCostCardsInsertActiveAndLoadListRoundTrip() {
	now := time.Now().UTC().Truncate(time.Microsecond)
	err := s.store.CostCards.Insert(s.ctx,
		CostCardEntry{
			CostCard:    "openai_us_general",
			Change:      "cc-v1",
			Modality:    "llm",
			Provider:    "openai",
			Model:       "gpt-5-mini",
			Region:      pricing.RegionUS,
			Rates:       map[pricing.Meter]pricing.Rate{pricing.InputTokens: {USD: 2.00, Per: 1_000_000}},
			EffectiveAt: now.Add(-time.Hour),
		},
		CostCardEntry{
			CostCard:    "openai_us_hipaa",
			Change:      "cc-v1",
			Modality:    "llm",
			Provider:    "openai",
			Model:       "gpt-5-mini",
			Region:      pricing.RegionUS,
			Rates:       map[pricing.Meter]pricing.Rate{pricing.InputTokens: {USD: 2.20, Per: 1_000_000}},
			EffectiveAt: now.Add(-time.Hour),
		},
	)
	s.Require().NoError(err)

	list, err := s.store.CostCards.LoadList(s.ctx, now, nil)
	s.Require().NoError(err)

	qGen := list.QuoteCost(pricing.CostItem{CostCard: "openai_us_general", Modality: "llm", Provider: "openai", Model: "gpt-5-mini", Region: pricing.RegionUS}, pricing.Quantities{pricing.InputTokens: 1_000})
	s.True(qGen.Matched)
	s.Equal(int64(2000), qGen.VendorCostMicros)

	qHipaa := list.QuoteCost(pricing.CostItem{CostCard: "openai_us_hipaa", Modality: "llm", Provider: "openai", Model: "gpt-5-mini", Region: pricing.RegionUS}, pricing.Quantities{pricing.InputTokens: 1_000})
	s.True(qHipaa.Matched)
	s.Equal(int64(2200), qHipaa.VendorCostMicros)
}

func (s *StoreSuite) TestRequestsPersistAndReadBackCostAttributionColumns() {
	id := uuid.New()
	_, err := s.store.Requests.InsertMany(s.ctx, []Request{{
		UsageID:           id,
		Modality:          "llm",
		CustomerID:        "app-cost-1",
		OrganizationID:    "org-cost-1",
		OrganizationTier:  "verified",
		APIKey:            "key-1",
		Provider:          "openai",
		Model:             "gpt-5-mini",
		Region:            pricing.RegionUS,
		StartedAt:         time.Now().UTC(),
		InputTokens:       1_000,
		CostMicros:        2160,
		BaseCostMicros:    2200,
		Billable:          true,
		Success:           true,
		BindingID:         "bnd_hipaa_us",
		BindingRevision:   "rev_1",
		Processor:         "openai",
		InvoiceAccountRef: "inv_openai_hipaa_us",
		CostCard:          "openai_us_hipaa",
		CostVersion:       "cc-v1",
		CostRegion:        pricing.RegionUS,
		Operation:         "llm.generate",
		LogicalWorkID:     "work-99",
		AttemptID:         "att-1",
	}})
	s.Require().NoError(err)

	var got Request
	err = s.store.shard.NewSelect().Model(&got).Where("usage_id = ?", id).Scan(s.ctx)
	s.Require().NoError(err)
	s.Equal("bnd_hipaa_us", got.BindingID)
	s.Equal("rev_1", got.BindingRevision)
	s.Equal("openai", got.Processor)
	s.Equal("inv_openai_hipaa_us", got.InvoiceAccountRef)
	s.Equal("openai_us_hipaa", got.CostCard)
	s.Equal("cc-v1", got.CostVersion)
	s.Equal(pricing.RegionUS, got.CostRegion)
	s.Equal("llm.generate", got.Operation)
	s.Equal("work-99", got.LogicalWorkID)
	s.Equal("att-1", got.AttemptID)
}

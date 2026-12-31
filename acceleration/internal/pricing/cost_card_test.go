package pricing

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/stretchr/testify/suite"
)

type CostCardSuite struct {
	suite.Suite
}

func TestCostCardSuite(t *testing.T) {
	suite.Run(t, new(CostCardSuite))
}

func (s *CostCardSuite) TestPairedUSFixtureKeepsCustomerSellPriceFixedWhileVendorCostDiffersByCard() {
	// Customer sell catalog: $2.00/1M input tokens * 1.08x = $2.16/1M -> 2160 micros for 1000k tokens.
	sellEntries := []Entry{
		Priced(Entry{
			Modality: "llm",
			Provider: "openai",
			Model:    "gpt-5-mini",
			Region:   RegionUS,
			Rates: map[Meter]Rate{
				InputTokens: {USD: 2.00, Per: 1_000_000},
			},
		}),
	}
	sellList, err := NewList("sell-v1", sellEntries, nil)
	s.Require().NoError(err)

	// Private operator Cost Cards: general US = $2.00/1M (2000 micros), HIPAA US = $2.20/1M (2200 micros).
	costList, err := NewCostList("cost-v1", []CostCardEntry{
		{
			CostCard: "openai_us_general",
			Modality: "llm",
			Provider: "openai",
			Model:    "gpt-5-mini",
			Region:   RegionUS,
			Rates: map[Meter]Rate{
				InputTokens: {USD: 2.00, Per: 1_000_000},
			},
		},
		{
			CostCard: "openai_us_hipaa",
			Modality: "llm",
			Provider: "openai",
			Model:    "gpt-5-mini",
			Region:   RegionUS,
			Rates: map[Meter]Rate{
				InputTokens: {USD: 2.20, Per: 1_000_000},
			},
		},
	}, nil)
	s.Require().NoError(err)

	used := Quantities{InputTokens: 1_000} // 1,000 tokens -> 2.16 -> wait: 1M * 1e-6 = 1 dollar = 1e6 micros!
	// 1,000,000 tokens at $2.00/1M = $2.00 = 2_000_000 micros; 1,000 tokens = 2,000 micros!
	sellQuote := sellList.Quote(Item{Modality: "llm", Provider: "openai", Model: "gpt-5-mini", Region: RegionUS}, used)
	s.Equal(int64(2160), sellQuote.CostMicros)

	genCost := costList.QuoteCost(CostItem{CostCard: "openai_us_general", Modality: "llm", Provider: "openai", Model: "gpt-5-mini", Region: RegionUS}, used)
	s.True(genCost.Matched)
	s.Equal(int64(2000), genCost.VendorCostMicros)
	s.Equal("cost-v1", genCost.Version)

	hipaaCost := costList.QuoteCost(CostItem{CostCard: "openai_us_hipaa", Modality: "llm", Provider: "openai", Model: "gpt-5-mini", Region: RegionUS}, used)
	s.True(hipaaCost.Matched)
	s.Equal(int64(2200), hipaaCost.VendorCostMicros)
	s.Equal("cost-v1", hipaaCost.Version)

	// Re-checking sell quote confirms private cost cards never mutate customer prices.
	s.Equal(int64(2160), sellList.Quote(Item{Modality: "llm", Provider: "openai", Model: "gpt-5-mini", Region: RegionUS}, used).CostMicros)
}

func (s *CostCardSuite) TestWithdrawnCostCardDoesNotUseStaleRates() {
	costList, err := NewCostList("cost-v2", []CostCardEntry{
		{
			CostCard:  "openai_us_hipaa",
			Modality:  "llm",
			Provider:  "openai",
			Model:     "gpt-5-mini",
			Region:    RegionUS,
			Withdrawn: true,
			Version:   "withdraw-1",
		},
	}, nil)
	s.Require().NoError(err)

	item := CostItem{CostCard: "openai_us_hipaa", Modality: "llm", Provider: "openai", Model: "gpt-5-mini", Region: RegionUS}
	s.False(costList.CoversCost(item))
	q := costList.QuoteCost(item, Quantities{InputTokens: 1_000})
	s.True(q.Withdrawn)
	s.False(q.Matched)
	s.Equal(int64(0), q.VendorCostMicros)
	s.Equal("withdraw-1", q.Version)
}

func (s *CostCardSuite) TestActiveCostListPinnedSnapshotSurvivesMidStreamReload() {
	v1, err := NewCostList("cost-v1", []CostCardEntry{
		{
			CostCard: "openai_us_hipaa",
			Modality: "llm",
			Provider: "openai",
			Model:    "gpt-5-mini",
			Region:   RegionUS,
			Rates:    map[Meter]Rate{InputTokens: {USD: 2.20, Per: 1_000_000}},
		},
	}, nil)
	s.Require().NoError(err)

	v2, err := NewCostList("cost-v2", []CostCardEntry{
		{
			CostCard: "openai_us_hipaa",
			Modality: "llm",
			Provider: "openai",
			Model:    "gpt-5-mini",
			Region:   RegionUS,
			Rates:    map[Meter]Rate{InputTokens: {USD: 3.00, Per: 1_000_000}},
		},
	}, nil)
	s.Require().NoError(err)

	active := NewActiveCostList(v1)
	pinned := active.Snapshot()
	active.Swap(v2)

	item := CostItem{CostCard: "openai_us_hipaa", Modality: "llm", Provider: "openai", Model: "gpt-5-mini", Region: RegionUS}
	s.Equal(int64(2200), pinned.QuoteCost(item, Quantities{InputTokens: 1_000}).VendorCostMicros)
	s.Equal(int64(3000), active.QuoteCost(item, Quantities{InputTokens: 1_000}).VendorCostMicros)
}

func (s *CostCardSuite) TestMultiDimensionalWhenDisambiguatedByUnionEntry() {
	base := Entry{
		Modality: "llm", Provider: "openai", Model: "gpt-6.3-astra", Region: RegionUS,
		Rates: map[Meter]Rate{InputTokens: {USD: 8.0, Per: 1_000_000}},
	}
	flex := base
	flex.When = map[string]string{"service_tier": "flex"}
	flex.Rates = map[Meter]Rate{InputTokens: {USD: 4.0, Per: 1_000_000}}

	residency := base
	residency.When = map[string]string{"data_residency": "us"}
	residency.Rates = map[Meter]Rate{InputTokens: {USD: 8.8, Per: 1_000_000}}

	both := base
	both.When = map[string]string{"data_residency": "us", "service_tier": "flex"}
	both.Rates = map[Meter]Rate{InputTokens: {USD: 4.4, Per: 1_000_000}}

	// Without the combined union entry, orthogonal 1-key conditions remain refused.
	_, err := NewList("v1", []Entry{Priced(base), Priced(flex), Priced(residency)}, nil)
	s.Require().Error(err)
	s.ErrorContains(err, "same number of conditions")

	// With the union entry present, every attribute combination resolves unambiguously.
	list, err := NewList("v1", []Entry{Priced(base), Priced(flex), Priced(residency), Priced(both)}, nil)
	s.Require().NoError(err)

	used := Quantities{InputTokens: 1_000}
	s.Equal(int64(8_640), list.Quote(Item{Modality: "llm", Provider: "openai", Model: "gpt-6.3-astra", Region: RegionUS}, used).CostMicros)
	s.Equal(int64(4_320), list.Quote(Item{Modality: "llm", Provider: "openai", Model: "gpt-6.3-astra", Region: RegionUS, Attributes: map[string]string{"service_tier": "flex"}}, used).CostMicros)
	s.Equal(int64(9_504), list.Quote(Item{Modality: "llm", Provider: "openai", Model: "gpt-6.3-astra", Region: RegionUS, Attributes: map[string]string{"data_residency": "us"}}, used).CostMicros)
	s.Equal(int64(4_752), list.Quote(Item{Modality: "llm", Provider: "openai", Model: "gpt-6.3-astra", Region: RegionUS, Attributes: map[string]string{"data_residency": "us", "service_tier": "flex"}}, used).CostMicros)

	// Same disambiguation applies to private CostLists.
	costList, err := NewCostList("cc-v1", []CostCardEntry{
		{CostCard: "cc", Modality: "llm", Provider: "openai", Model: "gpt-6.3-astra", Region: RegionUS, Rates: base.Rates},
		{CostCard: "cc", Modality: "llm", Provider: "openai", Model: "gpt-6.3-astra", Region: RegionUS, When: flex.When, Rates: flex.Rates},
		{CostCard: "cc", Modality: "llm", Provider: "openai", Model: "gpt-6.3-astra", Region: RegionUS, When: residency.When, Rates: residency.Rates},
		{CostCard: "cc", Modality: "llm", Provider: "openai", Model: "gpt-6.3-astra", Region: RegionUS, When: both.When, Rates: both.Rates},
	}, nil)
	s.Require().NoError(err)
	s.Equal(int64(4_400), costList.QuoteCost(CostItem{
		CostCard: "cc", Modality: "llm", Provider: "openai", Model: "gpt-6.3-astra", Region: RegionUS,
		Attributes: map[string]string{"data_residency": "us", "service_tier": "flex"},
	}, used).VendorCostMicros)
}

func (s *CostCardSuite) TestActiveCostListReloadKeepsSnapshotOnErrorAndSwapsOnSuccess() {
	v1, err := NewCostList("v1", []CostCardEntry{{
		CostCard: "cc", Modality: "llm", Provider: "openai", Model: "gpt-6.3-astra", Region: RegionUS,
		Rates: map[Meter]Rate{InputTokens: {USD: 8.0, Per: 1_000_000}},
	}}, nil)
	s.Require().NoError(err)
	v2, err := NewCostList("v2", []CostCardEntry{{
		CostCard: "cc", Modality: "llm", Provider: "openai", Model: "gpt-6.3-astra", Region: RegionUS,
		Rates: map[Meter]Rate{InputTokens: {USD: 8.8, Per: 1_000_000}},
	}}, nil)
	s.Require().NoError(err)

	active := NewActiveCostList(v1)
	item := CostItem{CostCard: "cc", Modality: "llm", Provider: "openai", Model: "gpt-6.3-astra", Region: RegionUS}

	err = active.Reload(context.Background(), func(context.Context, time.Time) (*CostList, error) {
		return nil, errors.New("db unavailable")
	}, nil)
	s.Require().Error(err)
	s.Equal(int64(8_000), active.QuoteCost(item, Quantities{InputTokens: 1_000}).VendorCostMicros)

	err = active.Reload(context.Background(), func(context.Context, time.Time) (*CostList, error) {
		return v2, nil
	}, nil)
	s.Require().NoError(err)
	s.Equal(int64(8_800), active.QuoteCost(item, Quantities{InputTokens: 1_000}).VendorCostMicros)
}

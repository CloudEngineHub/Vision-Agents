package api

import (
	"cmp"
	"context"
	"maps"
	"net/http"
	"slices"
	"strings"
	"time"

	"github.com/danielgtaylor/huma/v2"

	apirouting "github.com/GetStream/Vision-Agents/acceleration/internal/api/routing"
	"github.com/GetStream/Vision-Agents/acceleration/internal/pricing"
	"github.com/GetStream/Vision-Agents/acceleration/internal/routing"
	"github.com/GetStream/Vision-Agents/acceleration/prices"
)

// pricesTag puts the price list customers read in the SDKs.
const pricesTag = "Prices"

// Price is what one item costs a customer: the price every row of its work is debited at. The
// vendor's cost is never shown.
type Price struct {
	PriceItem
	SKU         string               `json:"sku,omitempty" doc:"The SKU of the item. It does not change when the price changes, and each usage event of the work records it. It is absent for a model that the deployment runs itself and that no price change prices."`
	Free        bool                 `json:"free" doc:"If true, the work is free."`
	Local       bool                 `json:"local" doc:"If true, the deployment runs the model itself. With no rates, the work is free."`
	Rates       map[string]PriceRate `json:"rates,omitempty" doc:"The charges to a customer, by meter."`
	Tiers       []PriceTier          `json:"tiers,omitempty" doc:"The charges to a customer for long prompts."`
	Change      string               `json:"change,omitempty" doc:"The price change that set the price. For an entry in force, it is the price_version of each usage row that it prices. It is absent for a model that the deployment runs itself and that no price change prices."`
	EffectiveAt *time.Time           `json:"effective_at,omitempty" doc:"The time when the price took effect or takes effect. It is absent if no price change set it."`
	Withdrawn   bool                 `json:"withdrawn,omitempty" doc:"It is present only in upcoming. If true, the router stops pricing the item from effective_at."`
	Description string               `json:"description,omitempty" doc:"It is present only in upcoming. The reason for the price change."`
}

func (*Price) TransformSchema(_ huma.Registry, schema *huma.Schema) *huma.Schema {
	schema.Description = "The price of one item: a model of a provider in a modality and a region, with the " +
		"customer's own key (byok) or without it, under the attributes in when. The router charges each usage row " +
		"of the work at these rates. X-Stream-Cost-Micros shows the charge. A byok price is a fee: the vendor bills the customer " +
		"for the work."
	return schema
}

// Prices is the price list in force, and what scheduled changes will set later, at the rates
// customers are charged.
type Prices struct {
	At       time.Time `json:"at" doc:"The time of the read."`
	Entries  []Price   `json:"entries" nullable:"false" doc:"All items with a price now, by modality, provider, model and region. The BYOK price of an item comes after its price without BYOK."`
	Upcoming []Price   `json:"upcoming" nullable:"false" doc:"The prices from the price changes after at, soonest first."`
}

type getPricesRequest struct {
	Modality string `query:"modality" doc:"Only the items of this modality, for example llm, stt, tts, sms or phone."`
	Region   string `query:"region" doc:"Only the items of this region, for example us or eu."`
}

type pricesResponse struct{ Body Prices }

func (s *Server) registerPrices(route *apirouting.Router) {
	route.Get("/prices", apirouting.LegacyHumaController(huma.Operation{
		OperationID: "getPrices",
		Summary:     "Get the price list",
		Description: "Gets the prices of all items of this router, at the rates that customers pay. The " +
			"router calculates the X-Stream-Cost-Micros header of each response from these rates. A rate is a price in USD for the number of " +
			"units in `per` of its meter. The router prices a long prompt fully at the rates of its tier. The router prices each " +
			"item in its `region`, and work with the customer's own key at its `byok` price, a fee in " +
			"addition to the bill of the vendor. There is no fallback to the price of another region or of the " +
			"other `byok` state. The response also has the prices of the scheduled price changes, soonest first, " +
			"with their reasons and the items that they withdraw. A change on another router shows within 30 " +
			"seconds. All customers have the same prices. A client device can call it.",
		Tags:       []string{pricesTag},
		Extensions: map[string]any{clientAccessibleExtension: true},
		Errors:     []int{http.StatusBadRequest, http.StatusUnauthorized, http.StatusForbidden},
	}, s.getPrices))
}

func (s *Server) getPrices(_ context.Context, request *getPricesRequest) (*pricesResponse, error) {
	var list *pricing.List
	var upcoming []pricing.UpcomingEntry
	switch {
	case s.prices != nil:
		list, upcoming = s.prices.List(), s.prices.Upcoming()
	default:
		own, ok := s.pricer.(*pricing.List)
		if !ok {
			return nil, errNoPriceList
		}
		list = own
	}
	local := routing.LocalItems(s.routedConfig())
	wanted := func(item PriceItem) bool {
		return (request.Modality == "" || item.Modality == request.Modality) && (request.Region == "" || item.Region == request.Region)
	}
	answer := Prices{At: time.Now().UTC(), Entries: []Price{}, Upcoming: []Price{}}
	for _, entry := range list.Entries() {
		if price := toPrice(entry, entry.EffectiveAt); wanted(price.PriceItem) {
			answer.Entries = append(answer.Entries, price)
		}
	}
	for _, price := range upcomingPrices(upcoming, local) {
		if wanted(price.PriceItem) {
			answer.Upcoming = append(answer.Upcoming, price)
		}
	}
	return &pricesResponse{Body: answer}, nil
}

// toPrice is an entry at the price a customer is charged: never the vendor's cost.
func toPrice(entry pricing.Entry, effectiveAt time.Time) Price {
	price := Price{
		PriceItem: priceItemOfEntry(entry), SKU: entry.SKU, Free: entry.Free, Local: entry.Local,
		Rates: priceRates(entry.Prices), Tiers: priceTiers(entry.PriceTiers), Change: entry.Version,
	}
	if !effectiveAt.IsZero() {
		at := effectiveAt.UTC()
		price.EffectiveAt = &at
	}
	return price
}

// upcomingPrices is what the scheduled changes will set, soonest first: every entry a change
// writes or withdraws. Of two changes taking effect at one moment and writing one item, the
// later name's entry is the one in force, as the list in force reads them.
func upcomingPrices(upcoming []pricing.UpcomingEntry, local []pricing.Item) []Price {
	moments := map[int64]time.Time{}
	for _, entry := range upcoming {
		moments[entry.EffectiveAt.UnixMicro()] = entry.EffectiveAt
	}
	var answer []Price
	for _, moment := range slices.Sorted(maps.Keys(moments)) {
		at := moments[moment]
		var set []Price
		written := map[string]int{}
		for _, entry := range upcoming {
			if entry.EffectiveAt.UnixMicro() != moment {
				continue
			}
			name := prices.Name(entry.Entry)
			entry.Local = isLocal(entry.Entry, local)
			price := toPrice(entry.Entry, at)
			price.Withdrawn, price.Description = entry.Withdrawn, entry.Reason
			if entry.Withdrawn {
				price.Rates, price.Tiers = nil, nil
			}
			if i, ok := written[name]; ok {
				set[i] = price
				continue
			}
			written[name] = len(set)
			set = append(set, price)
		}
		slices.SortStableFunc(set, func(a, b Price) int {
			return cmp.Or(strings.Compare(a.Modality, b.Modality), strings.Compare(a.Provider, b.Provider),
				strings.Compare(a.Model, b.Model), strings.Compare(priceItemName(a.PriceItem), priceItemName(b.PriceItem)))
		})
		answer = append(answer, set...)
	}
	return answer
}

package usage

import (
	"net/url"
	"strconv"
	"time"
)

// The reports: every organization's totals per UTC day, which the router reads with the
// ingest token.
const (
	PathUsageDays  = "/v1/reports/usage-days"
	PathCreditDays = "/v1/reports/credit-days"
	PathCostDays   = "/v1/reports/cost-days"
)

// The tiers a usage report can be narrowed to: the two the gateway sends, from the organization's Agents
// verification. An event recorded with no tier has `default`, which only the unfiltered report returns.
const (
	TierVerified    = "verified"
	TierNotVerified = "not-verified"
)

const (
	// MaxReportDays is the longest range of days one report reads.
	MaxReportDays = 31
	// MaxReportPage is the most rows one page of a report holds.
	MaxReportPage = 500
)

// DayQuery picks one page of a report: the UTC days from From to To, both included, and at most
// Limit rows after Cursor. Cursor is the next_cursor of the page before.
type DayQuery struct {
	From, To time.Time
	Limit    int
	Cursor   string
}

// Values returns the query parameters that the usage service reads.
func (q DayQuery) Values() url.Values {
	values := url.Values{"from": {q.From.UTC().Format(time.DateOnly)}, "to": {q.To.UTC().Format(time.DateOnly)}}
	if q.Limit > 0 {
		values.Set("limit", strconv.Itoa(q.Limit))
	}
	if q.Cursor != "" {
		values.Set("cursor", q.Cursor)
	}
	return values
}

// UsageDay is the usage of one app of an organization for one meter and model on one UTC day.
type UsageDay struct {
	Day                   string `json:"day" format:"date" doc:"The UTC day, as YYYY-MM-DD."`
	OrganizationID        string `json:"organization_id"`
	AppID                 string `json:"app_id"`
	Meter                 string `json:"meter" doc:"The kind of work, such as llm, stt, tts, sts or phone."`
	Provider              string `json:"provider"`
	Model                 string `json:"model"`
	BYOK                  bool   `json:"byok" doc:"If true, the work ran on the organization's own provider key."`
	OrganizationTier      string `json:"organization_tier" doc:"The tier recorded on the events, such as verified or not-verified, or default when none was known. A day with events of more than one tier has one item for each tier."`
	ChargedMicros         int64  `json:"charged_micros" doc:"What the organization was charged for the billable events, in micros of a US dollar."`
	VendorCostMicros      int64  `json:"vendor_cost_micros" doc:"What the vendor charged for all the events, billable or not, in micros of a US dollar."`
	InputTokens           int64  `json:"input_tokens" doc:"The input tokens, without cached input tokens and tokens written to the cache."`
	CachedInputTokens     int64  `json:"cached_input_tokens" doc:"The input tokens read from the provider's cache."`
	CacheWriteInputTokens int64  `json:"cache_write_input_tokens" doc:"The input tokens written to the provider's cache."`
	OutputTokens          int64  `json:"output_tokens"`
	AudioMs               int64  `json:"audio_ms" doc:"The audio processed or produced, in milliseconds."`
	Characters            int64  `json:"characters" doc:"The characters processed, such as text sent to a voice model."`
	Requests              int64  `json:"requests" doc:"The number of usage events."`
}

// UsageDayPage is one page of a usage report.
type UsageDayPage struct {
	Items      []UsageDay `json:"items"`
	HasMore    bool       `json:"has_more"`
	NextCursor string     `json:"next_cursor,omitempty"`
}

// CreditDay is the credit entries of one kind that an organization got on one UTC day.
type CreditDay struct {
	Day            string     `json:"day" format:"date" doc:"The UTC day, as YYYY-MM-DD."`
	OrganizationID string     `json:"organization_id"`
	Kind           CreditKind `json:"kind" enum:"top_up,grant,trial,refund,dispute,dispute_reversal,adjustment"`
	AmountMicros   int64      `json:"amount_micros" doc:"The entries summed, in micros of a US dollar. A refund or a dispute is below 0."`
	Entries        int64      `json:"entries" doc:"The number of credit entries."`
}

// CreditDayPage is one page of a credit report.
type CreditDayPage struct {
	Items      []CreditDay `json:"items"`
	HasMore    bool        `json:"has_more"`
	NextCursor string      `json:"next_cursor,omitempty"`
}

// CostDay is one operator finance/margin row per UTC day grouped by provider account
// invoice attribution, private cost card, region, binding, meter, provider, model and BYOK.
// Available only on the manage-key report endpoint.
type CostDay struct {
	Day                      string `json:"day" format:"date" doc:"The UTC day, as YYYY-MM-DD."`
	Processor                string `json:"processor" doc:"The legal data processor or vendor service name."`
	InvoiceAccountRef        string `json:"invoice_account_ref" doc:"Opaque vendor invoice account reference."`
	CostCard                 string `json:"cost_card" doc:"Private operator cost card identifier."`
	CostRegion               string `json:"cost_region" doc:"Routing/cost region of the binding."`
	BindingID                string `json:"binding_id" doc:"Opaque compiled binding identifier."`
	Meter                    string `json:"meter" doc:"The kind of work, such as llm, stt, tts, sts or phone."`
	Provider                 string `json:"provider"`
	Model                    string `json:"model"`
	BYOK                     bool   `json:"byok" doc:"If true, the work ran on the organization's own provider key."`
	ChargedMicros            int64  `json:"charged_micros" doc:"Customer-billed amount for billable events, in micros of a US dollar."`
	VendorCostMicros         int64  `json:"vendor_cost_micros" doc:"Operator vendor cost across all events (including absorbed free retries/hedges), in micros of a US dollar."`
	AbsorbedVendorCostMicros int64  `json:"absorbed_vendor_cost_micros" doc:"Operator vendor cost of non-billable absorbed work (retries, hedges, free work), in micros of a US dollar."`
	InputTokens              int64  `json:"input_tokens"`
	CachedInputTokens        int64  `json:"cached_input_tokens"`
	CacheWriteInputTokens    int64  `json:"cache_write_input_tokens"`
	OutputTokens             int64  `json:"output_tokens"`
	AudioMs                  int64  `json:"audio_ms"`
	Characters               int64  `json:"characters"`
	Requests                 int64  `json:"requests"`
}

// CostDayPage is one page of the manage-only operator cost attribution report.
type CostDayPage struct {
	Items      []CostDay `json:"items"`
	HasMore    bool      `json:"has_more"`
	NextCursor string    `json:"next_cursor,omitempty"`
}

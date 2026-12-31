package ledger

import (
	"context"
	"fmt"
	"time"

	"github.com/uptrace/bun"

	"github.com/GetStream/Vision-Agents/acceleration/internal/usage"
)

// UsageDayKey is what a usage day groups events by. Days are UTC dates, at midnight UTC.
type UsageDayKey struct {
	Day              time.Time `bun:"day" json:"d"`
	OrganizationID   string    `bun:"organization_id" json:"o"`
	AppID            string    `bun:"app_id" json:"a"`
	Meter            string    `bun:"meter" json:"mt"`
	Provider         string    `bun:"provider" json:"p"`
	Model            string    `bun:"model" json:"m"`
	BYOK             bool      `bun:"byok" json:"b"`
	OrganizationTier string    `bun:"organization_tier" json:"t"`
}

// UsageDay is the total of one key's events. Amounts are in micros of a US dollar.
type UsageDay struct {
	UsageDayKey
	// ChargedMicros counts billable events only, as the account's spend does.
	ChargedMicros int64 `bun:"charged_micros"`
	// VendorCostMicros counts every event, since a free event still cost what the vendor charged.
	VendorCostMicros      int64 `bun:"vendor_cost_micros"`
	InputTokens           int64 `bun:"input_tokens"`
	CachedInputTokens     int64 `bun:"cached_input_tokens"`
	CacheWriteInputTokens int64 `bun:"cache_write_input_tokens"`
	OutputTokens          int64 `bun:"output_tokens"`
	AudioMs               int64 `bun:"audio_ms"`
	Characters            int64 `bun:"characters"`
	Requests              int64 `bun:"requests"`
}

// Contract returns the day as the usage.UsageDay that the service sends.
func (d UsageDay) Contract() usage.UsageDay {
	return usage.UsageDay{
		Day: d.Day.UTC().Format(time.DateOnly), OrganizationID: d.OrganizationID, AppID: d.AppID, Meter: d.Meter,
		Provider: d.Provider, Model: d.Model, BYOK: d.BYOK, OrganizationTier: d.OrganizationTier,
		ChargedMicros: d.ChargedMicros, VendorCostMicros: d.VendorCostMicros,
		InputTokens: d.InputTokens, CachedInputTokens: d.CachedInputTokens, CacheWriteInputTokens: d.CacheWriteInputTokens,
		OutputTokens: d.OutputTokens, AudioMs: d.AudioMs, Characters: d.Characters, Requests: d.Requests,
	}
}

// UsageDayFilter picks the usage days of every organization. From and To are UTC days, both
// included; only their date counts.
type UsageDayFilter struct {
	From, To time.Time
	// OrganizationTier keeps the events of one tier; empty keeps every tier.
	OrganizationTier string
	After            *UsageDayKey
	Limit            int
}

const (
	// usageDay is the UTC date of an event, whatever the session's time zone.
	usageDay = "(occurred_at AT TIME ZONE 'UTC')::date"
	// usageDayColumns are the rest of UsageDayKey's columns, in the order the days are sorted.
	usageDayColumns = "organization_id, app_id, meter, provider, model, byok, organization_tier"
	usageDayKey     = usageDay + ", " + usageDayColumns
)

// UsageDays returns the usage days the filter picks, in key order, at most Limit of them.
// It also returns true when more days follow.
func (l *Ledger) UsageDays(ctx context.Context, filter UsageDayFilter) ([]UsageDay, bool, error) {
	var rows []UsageDay
	if err := l.usageDaysQuery(filter).Scan(ctx, &rows); err != nil {
		return nil, false, fmt.Errorf("ledger: usage days: %w", err)
	}
	more := len(rows) > filter.Limit
	return rows[:min(len(rows), filter.Limit)], more, nil
}

// usageDaysQuery is the read of UsageDays, kept apart so a test can ask Postgres for its plan.
func (l *Ledger) usageDaysQuery(filter UsageDayFilter) *bun.SelectQuery {
	start, end := dayRange(filter.From, filter.To)
	// A SUM over no values, such as the charge of free events only, is NULL, and bun reads it as 0.
	query := l.db.NewSelect().Model((*UsageEvent)(nil)).
		ColumnExpr(usageDay+asDay+usageDayColumns).
		ColumnExpr("(SUM(cost_micros) FILTER (WHERE billable))::bigint AS charged_micros").
		ColumnExpr("SUM(base_cost_micros)::bigint AS vendor_cost_micros").
		ColumnExpr("SUM((quantities->>'input_tokens')::bigint)::bigint AS input_tokens").
		ColumnExpr("SUM((quantities->>'cached_input_tokens')::bigint)::bigint AS cached_input_tokens").
		ColumnExpr("(COALESCE(SUM((quantities->>'cache_write_input_tokens')::bigint), 0) + COALESCE(SUM((quantities->>'cache_write_1h_input_tokens')::bigint), 0))::bigint AS cache_write_input_tokens").
		ColumnExpr("SUM((quantities->>'output_tokens')::bigint)::bigint AS output_tokens").
		ColumnExpr("SUM((quantities->>'audio_ms')::bigint)::bigint AS audio_ms").
		ColumnExpr("SUM((quantities->>'characters')::bigint)::bigint AS characters").
		ColumnExpr("count(*) AS requests").
		Where("occurred_at >= ? AND occurred_at < ?", start, end)
	if filter.OrganizationTier != "" {
		query = query.Where("organization_tier = ?", filter.OrganizationTier)
	}
	if after := filter.After; after != nil {
		// The row comparison cannot narrow the scan, so the days before the cursor's are left out here.
		query = query.Where("occurred_at >= ?", afterStart(after.Day))
		query = query.Where("("+usageDayKey+") > (?::date, ?, ?, ?, ?, ?, ?, ?)", after.Day.UTC().Format(time.DateOnly),
			after.OrganizationID, after.AppID, after.Meter, after.Provider, after.Model, after.BYOK, after.OrganizationTier)
	}
	return query.GroupExpr(usageDayKey).OrderExpr(usageDayKey).Limit(filter.Limit + 1)
}

// CreditDayKey is what a credit day groups credit entries by. Days are UTC dates, at midnight UTC.
type CreditDayKey struct {
	Day            time.Time        `bun:"day" json:"d"`
	OrganizationID string           `bun:"organization_id" json:"o"`
	Kind           usage.CreditKind `bun:"kind" json:"k"`
}

// CreditDay is the total of one key's credit entries, in micros of a US dollar.
type CreditDay struct {
	CreditDayKey
	AmountMicros int64 `bun:"amount_micros"`
	Entries      int64 `bun:"entries"`
}

// Contract returns the day as the usage.CreditDay that the service sends.
func (d CreditDay) Contract() usage.CreditDay {
	return usage.CreditDay{
		Day: d.Day.UTC().Format(time.DateOnly), OrganizationID: d.OrganizationID, Kind: d.Kind,
		AmountMicros: d.AmountMicros, Entries: d.Entries,
	}
}

// CreditDayFilter picks the credit days of every organization. From and To are UTC days, both
// included; only their date counts.
type CreditDayFilter struct {
	From, To time.Time
	After    *CreditDayKey
	Limit    int
}

const (
	// creditDay is the UTC date of a credit entry, whatever the session's time zone.
	creditDay = "(created_at AT TIME ZONE 'UTC')::date"
	// creditDayColumns are the rest of CreditDayKey's columns, in the order the days are sorted.
	creditDayColumns = "organization_id, kind"
	creditDayKey     = creditDay + ", " + creditDayColumns
)

// CreditDays returns the credit days the filter picks, of every kind, in key order, at most Limit
// of them. It also returns true when more days follow.
func (l *Ledger) CreditDays(ctx context.Context, filter CreditDayFilter) ([]CreditDay, bool, error) {
	var rows []CreditDay
	if err := l.creditDaysQuery(filter).Scan(ctx, &rows); err != nil {
		return nil, false, fmt.Errorf("ledger: credit days: %w", err)
	}
	more := len(rows) > filter.Limit
	return rows[:min(len(rows), filter.Limit)], more, nil
}

// creditDaysQuery is the read of CreditDays, kept apart so a test can ask Postgres for its plan.
func (l *Ledger) creditDaysQuery(filter CreditDayFilter) *bun.SelectQuery {
	start, end := dayRange(filter.From, filter.To)
	query := l.db.NewSelect().Model((*CreditEntry)(nil)).
		ColumnExpr(creditDay+asDay+creditDayColumns).
		ColumnExpr("SUM(amount_micros)::bigint AS amount_micros").
		ColumnExpr("count(*) AS entries").
		Where("created_at >= ? AND created_at < ?", start, end)
	if after := filter.After; after != nil {
		query = query.Where("created_at >= ?", afterStart(after.Day))
		query = query.Where("("+creditDayKey+") > (?::date, ?, ?)", after.Day.UTC().Format(time.DateOnly), after.OrganizationID, after.Kind)
	}
	return query.GroupExpr(creditDayKey).OrderExpr(creditDayKey).Limit(filter.Limit + 1)
}

// asDay names a key's date column after the `bun:"day"` tag of both key structs.
const asDay = " AS day, "

// afterStart is the start of the UTC day of a cursor's day.
func afterStart(day time.Time) time.Time {
	start, _ := usage.Window(usage.Daily, day)
	return start
}

// dayRange is the instants from the start of the UTC day of from to the end of the UTC day of to.
func dayRange(from, to time.Time) (start, end time.Time) {
	start, _ = usage.Window(usage.Daily, from)
	_, end = usage.Window(usage.Daily, to)
	return start, end
}

// CostDayKey is what a cost day groups events by. Days are UTC dates, at midnight UTC.
type CostDayKey struct {
	Day               time.Time `bun:"day" json:"d"`
	Processor         string    `bun:"processor" json:"pr"`
	InvoiceAccountRef string    `bun:"invoice_account_ref" json:"ia"`
	CostCard          string    `bun:"cost_card" json:"cc"`
	CostRegion        string    `bun:"cost_region" json:"cr"`
	BindingID         string    `bun:"binding_id" json:"bi"`
	Meter             string    `bun:"meter" json:"mt"`
	Provider          string    `bun:"provider" json:"p"`
	Model             string    `bun:"model" json:"m"`
	BYOK              bool      `bun:"byok" json:"b"`
}

// CostDay is the operator cost and margin reconciliation total of one CostDayKey.
type CostDay struct {
	CostDayKey
	ChargedMicros            int64 `bun:"charged_micros"`
	VendorCostMicros         int64 `bun:"vendor_cost_micros"`
	AbsorbedVendorCostMicros int64 `bun:"absorbed_vendor_cost_micros"`
	InputTokens              int64 `bun:"input_tokens"`
	CachedInputTokens        int64 `bun:"cached_input_tokens"`
	CacheWriteInputTokens    int64 `bun:"cache_write_input_tokens"`
	OutputTokens             int64 `bun:"output_tokens"`
	AudioMs                  int64 `bun:"audio_ms"`
	Characters               int64 `bun:"characters"`
	Requests                 int64 `bun:"requests"`
}

// Contract returns the day as the usage.CostDay that the manage API sends.
func (d CostDay) Contract() usage.CostDay {
	return usage.CostDay{
		Day: d.Day.UTC().Format(time.DateOnly), Processor: d.Processor, InvoiceAccountRef: d.InvoiceAccountRef,
		CostCard: d.CostCard, CostRegion: d.CostRegion, BindingID: d.BindingID,
		Meter: d.Meter, Provider: d.Provider, Model: d.Model, BYOK: d.BYOK,
		ChargedMicros: d.ChargedMicros, VendorCostMicros: d.VendorCostMicros, AbsorbedVendorCostMicros: d.AbsorbedVendorCostMicros,
		InputTokens: d.InputTokens, CachedInputTokens: d.CachedInputTokens, CacheWriteInputTokens: d.CacheWriteInputTokens,
		OutputTokens: d.OutputTokens, AudioMs: d.AudioMs, Characters: d.Characters, Requests: d.Requests,
	}
}

// CostDayFilter picks operator cost attribution days. From and To are UTC days, both included.
type CostDayFilter struct {
	From, To time.Time
	After    *CostDayKey
	Limit    int
}

const (
	costDayColumns = "processor, invoice_account_ref, cost_card, cost_region, binding_id, meter, provider, model, byok"
	costDayKey     = usageDay + ", " + costDayColumns
)

// CostDays returns the operator cost attribution days the filter picks, in full composite
// key order, at most Limit of them. It also returns true when more rows follow.
func (l *Ledger) CostDays(ctx context.Context, filter CostDayFilter) ([]CostDay, bool, error) {
	var rows []CostDay
	if err := l.costDaysQuery(filter).Scan(ctx, &rows); err != nil {
		return nil, false, fmt.Errorf("ledger: cost days: %w", err)
	}
	more := len(rows) > filter.Limit
	return rows[:min(len(rows), filter.Limit)], more, nil
}

func (l *Ledger) costDaysQuery(filter CostDayFilter) *bun.SelectQuery {
	start, end := dayRange(filter.From, filter.To)
	query := l.db.NewSelect().Model((*UsageEvent)(nil)).
		ColumnExpr(usageDay+asDay+costDayColumns).
		ColumnExpr("(SUM(cost_micros) FILTER (WHERE billable))::bigint AS charged_micros").
		ColumnExpr("SUM(base_cost_micros)::bigint AS vendor_cost_micros").
		ColumnExpr("(SUM(base_cost_micros) FILTER (WHERE NOT billable))::bigint AS absorbed_vendor_cost_micros").
		ColumnExpr("SUM((quantities->>'input_tokens')::bigint)::bigint AS input_tokens").
		ColumnExpr("SUM((quantities->>'cached_input_tokens')::bigint)::bigint AS cached_input_tokens").
		ColumnExpr("(COALESCE(SUM((quantities->>'cache_write_input_tokens')::bigint), 0) + COALESCE(SUM((quantities->>'cache_write_1h_input_tokens')::bigint), 0))::bigint AS cache_write_input_tokens").
		ColumnExpr("SUM((quantities->>'output_tokens')::bigint)::bigint AS output_tokens").
		ColumnExpr("SUM((quantities->>'audio_ms')::bigint)::bigint AS audio_ms").
		ColumnExpr("SUM((quantities->>'characters')::bigint)::bigint AS characters").
		ColumnExpr("count(*) AS requests").
		Where("occurred_at >= ? AND occurred_at < ?", start, end)
	if after := filter.After; after != nil {
		query = query.Where("occurred_at >= ?", afterStart(after.Day))
		query = query.Where("("+costDayKey+") > (?::date, ?, ?, ?, ?, ?, ?, ?, ?, ?)",
			after.Day.UTC().Format(time.DateOnly),
			after.Processor, after.InvoiceAccountRef, after.CostCard, after.CostRegion, after.BindingID,
			after.Meter, after.Provider, after.Model, after.BYOK)
	}
	return query.GroupExpr(costDayKey).OrderExpr(costDayKey).Limit(filter.Limit + 1)
}

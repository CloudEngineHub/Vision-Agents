package server

import (
	"context"
	"fmt"
	"net/http"
	"time"

	"github.com/danielgtaylor/huma/v2"

	"github.com/GetStream/Vision-Agents/acceleration/internal/errcode"
	"github.com/GetStream/Vision-Agents/acceleration/internal/usage"
	"github.com/GetStream/Vision-Agents/acceleration/internal/usage/ledger"
)

// codeValidationFailed is the code of a report's date, range, limit or tier that it refuses.
const codeValidationFailed = errcode.ValidationFailed

// reportNote ends the description of every report.
const reportNote = " The router reads it with the ingest token."

var errReportCursor = invalidRequest("the cursor was made for another report or for other query values: send the same values as the request that returned the cursor, or leave cursor out to start again")

// registerReports declares the reports of every organization's totals per UTC day.
func (s *Server) registerReports(api huma.API) {
	security := []map[string][]string{{ingestScheme: {}}}
	failures := []int{http.StatusBadRequest, http.StatusUnauthorized, http.StatusServiceUnavailable}
	huma.Register(api, huma.Operation{
		OperationID: "listUsageDays", Method: http.MethodGet, Path: usage.PathUsageDays,
		Summary: "List the usage of every organization per UTC day",
		Description: "Sums the usage events of each UTC day in the range between from and to. Each row is one organization, app, " +
			"meter, provider, model, byok and organization_tier, sorted by day, then by those fields in the order listed. A day with " +
			"no usage has no rows. The totals of a past day can still grow, because events can arrive after the day ends." + reportNote,
		Tags: []string{tag}, Security: security, Errors: failures,
	}, s.listUsageDays)
	huma.Register(api, huma.Operation{
		OperationID: "listCreditDays", Method: http.MethodGet, Path: usage.PathCreditDays,
		Summary: "List the credit of every organization per UTC day",
		Description: "Sums the credit entries of every kind of each UTC day in the range between from and to. Each row is one " +
			"organization and kind, sorted by day, then by those fields in the order listed. A day with no credit entries has no rows. " +
			"Each entry counts on the UTC day its write started, so an entry written around midnight can still appear on the past day after it commits." + reportNote,
		Tags: []string{tag}, Security: security, Errors: failures,
	}, s.listCreditDays)
	huma.Register(api, huma.Operation{
		OperationID: "listCostDays", Method: http.MethodGet, Path: usage.PathCostDays,
		Summary: "List operator vendor cost and customer revenue attribution per UTC day",
		Description: "Sums customer charges, total operator vendor cost and absorbed non-billable vendor cost per UTC day grouped by " +
			"processor, invoice_account_ref, cost_card, cost_region, binding_id, meter, provider, model and byok. Reached only with the manage key.",
		Tags: []string{tag}, Security: manageSecurity,
		Errors: []int{http.StatusBadRequest, http.StatusUnauthorized, http.StatusNotFound, http.StatusServiceUnavailable},
	}, s.listCostDays)
}

// DayRange holds the query parameters of a report. Its bounds have no Huma tags: a tag fails
// with 422, and a report must answer 400.
type DayRange struct {
	From   string `query:"from" required:"true" doc:"The first UTC day, as YYYY-MM-DD."`
	To     string `query:"to" required:"true" doc:"The last UTC day, as YYYY-MM-DD. It must not be before from. The range must have 31 days or fewer."`
	Limit  int    `query:"limit" default:"500" doc:"The most rows on the page, from 1 to 500."`
	Cursor string `query:"cursor" doc:"The next_cursor of the page before. Set the other parameters as for that page."`
}

// reportQuery is what a page was read with. The cursor keeps it, so the next page can be
// checked against the same values.
type reportQuery struct {
	Report string `json:"r"`
	From   string `json:"f"`
	To     string `json:"t"`
	Tier   string `json:"o,omitempty"`
}

// reportCursor is where a page of a report ended, and what it was read with.
type reportCursor[P any] struct {
	Position P           `json:"p"`
	Query    reportQuery `json:"q"`
}

// parse is the days the request names, or the 400 that says which parameter is wrong.
func (r DayRange) parse() (from, to time.Time, err error) {
	var ok bool
	if from, ok = parseDay(r.From); !ok {
		return from, to, badQuery("from must be a date as YYYY-MM-DD, such as 2026-12-01")
	}
	if to, ok = parseDay(r.To); !ok {
		return from, to, badQuery("to must be a date as YYYY-MM-DD, such as 2026-12-31")
	}
	switch {
	case to.Before(from):
		return from, to, badQuery("to must not be before from")
	case to.Sub(from) >= usage.MaxReportDays*24*time.Hour:
		return from, to, badQuery(fmt.Sprintf("the range between from and to must have %d days or fewer", usage.MaxReportDays))
	case r.Limit < 1 || r.Limit > usage.MaxReportPage:
		return from, to, badQuery(fmt.Sprintf("limit must be from 1 to %d", usage.MaxReportPage))
	}
	return from, to, nil
}

// parseDay reads a YYYY-MM-DD date. A day before year 1 is no date: Postgres has no such day.
func parseDay(value string) (time.Time, bool) {
	day, err := time.Parse(time.DateOnly, value)
	return day, err == nil && day.Year() >= 1
}

// badQuery is the 400 that says which query parameter is wrong.
func badQuery(message string) *apiError {
	return problem(http.StatusBadRequest, codeValidationFailed, message)
}

// positionAfter returns where the page after cursor starts, or nil for the first page.
// It refuses a cursor that came from another report or from other parameters, or whose day is
// outside from..to.
func positionAfter[P any](cursor string, query reportQuery, from, to time.Time, dayOf func(P) time.Time) (*P, error) {
	if cursor == "" {
		return nil, nil
	}
	var read reportCursor[P]
	if err := decodeCursor(cursor, &read); err != nil {
		return nil, err
	}
	if day := dayOf(read.Position); read.Query != query || day.Before(from) || day.After(to) {
		return nil, errReportCursor
	}
	return &read.Position, nil
}

type listUsageDaysInput struct {
	DayRange
	OrganizationTier string `query:"organization_tier" doc:"Only the rows of this tier: \"verified\" or \"not-verified\". By default, the report has the rows of every tier."`
}

type listUsageDaysOutput struct {
	Body usage.UsageDayPage
}

func (s *Server) listUsageDays(ctx context.Context, input *listUsageDaysInput) (*listUsageDaysOutput, error) {
	from, to, err := input.parse()
	if err != nil {
		return nil, err
	}
	switch input.OrganizationTier {
	case "", usage.TierVerified, usage.TierNotVerified:
	default:
		return nil, badQuery(fmt.Sprintf("organization_tier must be %q or %q", usage.TierVerified, usage.TierNotVerified))
	}
	query := reportQuery{Report: usage.PathUsageDays, From: input.From, To: input.To, Tier: input.OrganizationTier}
	after, err := positionAfter(input.Cursor, query, from, to, func(k ledger.UsageDayKey) time.Time { return k.Day })
	if err != nil {
		return nil, err
	}
	rows, more, err := s.ledger.UsageDays(ctx, ledger.UsageDayFilter{
		From: from, To: to, OrganizationTier: input.OrganizationTier, After: after, Limit: input.Limit,
	})
	if err != nil {
		return nil, s.failed(err, "read usage days")
	}
	page := usage.UsageDayPage{Items: make([]usage.UsageDay, 0, len(rows)), HasMore: more}
	for _, row := range rows {
		page.Items = append(page.Items, row.Contract())
	}
	if more {
		page.NextCursor = encodeCursor(reportCursor[ledger.UsageDayKey]{Position: rows[len(rows)-1].UsageDayKey, Query: query})
	}
	return &listUsageDaysOutput{Body: page}, nil
}

type listCreditDaysOutput struct {
	Body usage.CreditDayPage
}

func (s *Server) listCreditDays(ctx context.Context, input *DayRange) (*listCreditDaysOutput, error) {
	from, to, err := input.parse()
	if err != nil {
		return nil, err
	}
	query := reportQuery{Report: usage.PathCreditDays, From: input.From, To: input.To}
	after, err := positionAfter(input.Cursor, query, from, to, func(k ledger.CreditDayKey) time.Time { return k.Day })
	if err != nil {
		return nil, err
	}
	rows, more, err := s.ledger.CreditDays(ctx, ledger.CreditDayFilter{From: from, To: to, After: after, Limit: input.Limit})
	if err != nil {
		return nil, s.failed(err, "read credit days")
	}
	page := usage.CreditDayPage{Items: make([]usage.CreditDay, 0, len(rows)), HasMore: more}
	for _, row := range rows {
		page.Items = append(page.Items, row.Contract())
	}
	if more {
		page.NextCursor = encodeCursor(reportCursor[ledger.CreditDayKey]{Position: rows[len(rows)-1].CreditDayKey, Query: query})
	}
	return &listCreditDaysOutput{Body: page}, nil
}

type listCostDaysOutput struct {
	Body usage.CostDayPage
}

func (s *Server) listCostDays(ctx context.Context, input *DayRange) (*listCostDaysOutput, error) {
	from, to, err := input.parse()
	if err != nil {
		return nil, err
	}
	query := reportQuery{Report: usage.PathCostDays, From: input.From, To: input.To}
	after, err := positionAfter(input.Cursor, query, from, to, func(k ledger.CostDayKey) time.Time { return k.Day })
	if err != nil {
		return nil, err
	}
	rows, more, err := s.ledger.CostDays(ctx, ledger.CostDayFilter{From: from, To: to, After: after, Limit: input.Limit})
	if err != nil {
		return nil, s.failed(err, "read cost days")
	}
	page := usage.CostDayPage{Items: make([]usage.CostDay, 0, len(rows)), HasMore: more}
	for _, row := range rows {
		page.Items = append(page.Items, row.Contract())
	}
	if more {
		page.NextCursor = encodeCursor(reportCursor[ledger.CostDayKey]{Position: rows[len(rows)-1].CostDayKey, Query: query})
	}
	return &listCostDaysOutput{Body: page}, nil
}

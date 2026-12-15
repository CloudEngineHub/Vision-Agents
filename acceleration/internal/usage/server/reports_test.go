//go:build integration

package server_test

import (
	"encoding/base64"
	"encoding/json"
	"fmt"
	"net/http"
	"net/url"
	"slices"
	"time"

	"github.com/google/uuid"

	"github.com/GetStream/Vision-Agents/acceleration/internal/usage"
	"github.com/GetStream/Vision-Agents/acceleration/internal/usage/ledger"
	"github.com/GetStream/Vision-Agents/acceleration/internal/usage/server"
	"github.com/GetStream/Vision-Agents/acceleration/internal/usage/usagetest"
)

// reportDay is the noon of the UTC day the report tests read; it is fixed, so no test depends on
// the time it runs at.
var reportDay = time.Date(2026, 11, 2, 12, 0, 0, 0, time.UTC)

// report reads path with query, with the ingest token, and returns the status and the answer.
func (s *ServerSuite) report(path, query string) (int, []byte) {
	return s.read(path+"?"+query, "Authorization", "Bearer "+s.service.Token)
}

// usageDays reads the usage report with query and expects a page.
func (s *ServerSuite) usageDays(query string) (usage.UsageDayPage, []byte) {
	status, answer := s.report(usage.PathUsageDays, query)
	s.Require().Equal(http.StatusOK, status, "%s: %s", query, answer)
	var page usage.UsageDayPage
	s.Require().NoError(json.Unmarshal(answer, &page), string(answer))
	return page, answer
}

// creditDays reads the credit report with query and expects a page.
func (s *ServerSuite) creditDays(query string) usage.CreditDayPage {
	status, answer := s.report(usage.PathCreditDays, query)
	s.Require().Equal(http.StatusOK, status, "%s: %s", query, answer)
	var page usage.CreditDayPage
	s.Require().NoError(json.Unmarshal(answer, &page), string(answer))
	return page
}

// refusedReport reads path with query and expects a 400.
func (s *ServerSuite) refusedReport(path, query string) failure {
	status, answer := s.report(path, query)
	s.Require().Equal(http.StatusBadRequest, status, "%s?%s: %s", path, query, answer)
	var answered failure
	s.Require().NoError(json.Unmarshal(answer, &answered), string(answer))
	return answered
}

// spendAt records an event of organization with its time set to at, then applies change.
func (s *ServerSuite) spendAt(organization string, at time.Time, change ...func(*usage.Event)) {
	ack := s.ship(usagetest.Event(organization, append([]func(*usage.Event){func(e *usage.Event) { e.OccurredAt = at }}, change...)...))
	s.Require().Equal(1, ack.Accepted, ack.Rejected)
}

// creditAt writes a credit entry of organization and moves it to at.
func (s *ServerSuite) creditAt(organization string, kind usage.CreditKind, amount int64, at time.Time) {
	var entry usage.CreditEntry
	s.ok(http.StatusCreated, &entry, http.MethodPost, "/v1/manage/accounts/"+organization+"/credits",
		server.CreditRequest{Kind: kind, AmountMicros: amount}, key()...)
	_, err := s.service.Ledger.DB().NewUpdate().Model((*ledger.CreditEntry)(nil)).Set("created_at = ?", at).Where("id = ?", entry.ID).Exec(s.ctx)
	s.Require().NoError(err)
}

func (s *ServerSuite) TestTheReportsTakeOnlyTheIngestToken() {
	for _, path := range []string{usage.PathUsageDays, usage.PathCreditDays} {
		for _, headers := range [][]string{
			{},
			{"Authorization", "Bearer wrong"},
			{"Authorization", "Bearer " + s.service.ManageKey},
			{"X-Manage-Key", s.service.ManageKey},
		} {
			status, answer := s.read(path+"?from=2026-11-02&to=2026-11-02", headers...)
			s.Equal(http.StatusUnauthorized, status, "%s with %v: %s", path, headers, answer)
		}
	}
}

func (s *ServerSuite) TestTheUsageReportSumsEachDayWithoutUsersOrCalls() {
	other := s.organization + "-b"
	user, call := "user-"+uuid.NewString(), "call-"+uuid.NewString()
	verified := func(e *usage.Event) {
		e.OrganizationTier, e.AppID, e.Model, e.UserID, e.CallID = usage.TierVerified, "a1", "m1", user, call
	}
	s.spendAt(s.organization, reportDay, verified, func(e *usage.Event) {
		e.Quantities = map[string]int64{
			"input_tokens": 100, "cached_input_tokens": 40, "cache_write_input_tokens": 15, "cache_write_1h_input_tokens": 5,
			"output_tokens": 20, "audio_ms": 250, "characters": 18,
		}
	})
	s.spendAt(s.organization, reportDay.Add(11*time.Hour+59*time.Minute), verified, func(e *usage.Event) {
		e.Billable, e.CostMicros, e.BaseCostMicros = false, 500, 300
	})
	s.spendAt(s.organization, reportDay.Add(12*time.Hour), verified)
	s.spendAt(other, reportDay, func(e *usage.Event) { e.OrganizationTier, e.BYOK = usage.TierNotVerified, true })
	s.spendAt(s.organization, reportDay.Add(-12*time.Hour-time.Microsecond), verified)
	s.spendAt(s.organization, reportDay.Add(36*time.Hour), verified)

	page, answer := s.usageDays("from=2026-11-02&to=2026-11-03")

	row := usage.UsageDay{
		Day: "2026-11-02", OrganizationID: s.organization, AppID: "a1", Meter: "llm", Provider: "openai", Model: "m1",
		OrganizationTier: usage.TierVerified, ChargedMicros: 1000, VendorCostMicros: 1100,
		InputTokens: 200, CachedInputTokens: 40, CacheWriteInputTokens: 20, OutputTokens: 40, AudioMs: 250, Characters: 18, Requests: 2,
	}
	next := usage.UsageDay{
		Day: "2026-11-03", OrganizationID: s.organization, AppID: "a1", Meter: "llm", Provider: "openai", Model: "m1",
		OrganizationTier: usage.TierVerified, ChargedMicros: 1000, VendorCostMicros: 800, InputTokens: 100, OutputTokens: 20, Requests: 1,
	}
	s.Equal(usage.UsageDayPage{Items: []usage.UsageDay{row, {
		Day: "2026-11-02", OrganizationID: other, AppID: "app", Meter: "llm", Provider: "openai", Model: "gpt-test", BYOK: true,
		OrganizationTier: usage.TierNotVerified, ChargedMicros: 1000, VendorCostMicros: 800, InputTokens: 100, OutputTokens: 20, Requests: 1,
	}, next}}, page)
	var raw struct {
		Items []map[string]json.RawMessage `json:"items"`
	}
	s.Require().NoError(json.Unmarshal(answer, &raw))
	for _, item := range raw.Items {
		keys := make([]string, 0, len(item))
		for key := range item {
			keys = append(keys, key)
		}
		slices.Sort(keys)
		s.Equal([]string{
			"app_id", "audio_ms", "byok", "cache_write_input_tokens", "cached_input_tokens", "characters", "charged_micros", "day",
			"input_tokens", "meter", "model", "organization_id", "organization_tier", "output_tokens", "provider", "requests", "vendor_cost_micros",
		}, keys)
	}
	s.NotContains(string(answer), user)
	s.NotContains(string(answer), call)
}

func (s *ServerSuite) TestTheUsageReportKeepsTheTierAsked() {
	s.spendAt(s.organization, reportDay, func(e *usage.Event) { e.OrganizationTier = usage.TierVerified })
	s.spendAt(s.organization, reportDay, func(e *usage.Event) { e.OrganizationTier = usage.TierNotVerified })
	s.spendAt(s.organization, reportDay, func(e *usage.Event) { e.OrganizationTier = usage.DefaultTier })
	tiers := func(page usage.UsageDayPage) []string {
		var tiers []string
		for _, item := range page.Items {
			tiers = append(tiers, item.OrganizationTier)
		}
		return tiers
	}

	verified, _ := s.usageDays("from=2026-11-02&to=2026-11-02&organization_tier=verified")
	notVerified, _ := s.usageDays("from=2026-11-02&to=2026-11-02&organization_tier=not-verified")
	every, _ := s.usageDays("from=2026-11-02&to=2026-11-02")

	s.Equal([]string{usage.TierVerified}, tiers(verified))
	s.Equal([]string{usage.TierNotVerified}, tiers(notVerified))
	s.Equal([]string{usage.DefaultTier, usage.TierNotVerified, usage.TierVerified}, tiers(every))
}

func (s *ServerSuite) TestTheUsageReportPagesWithItsCursor() {
	for _, app := range []string{"a1", "a2", "a3"} {
		s.spendAt(s.organization, reportDay, func(e *usage.Event) { e.AppID = app })
	}
	query := "from=2026-11-02&to=2026-11-02&limit=2"

	first, _ := s.usageDays(query)
	second, _ := s.usageDays(query + "&cursor=" + first.NextCursor)

	s.Require().Len(first.Items, 2)
	s.True(first.HasMore)
	s.Equal([]string{"a1", "a2"}, []string{first.Items[0].AppID, first.Items[1].AppID})
	s.Require().Len(second.Items, 1)
	s.Equal("a3", second.Items[0].AppID)
	s.False(second.HasMore)
	s.Empty(second.NextCursor)
}

// errReportCursorAnswer is the 400 for a cursor that does not belong to the read.
var errReportCursorAnswer = failure{Status: http.StatusBadRequest, Code: "invalid_request",
	Detail: "the cursor was made for another report or for other query values: send the same values as the request that returned the cursor, or leave cursor out to start again"}

func (s *ServerSuite) TestACursorOfAnotherReadIsRefused() {
	for _, app := range []string{"a1", "a2"} {
		s.spendAt(s.organization, reportDay, func(e *usage.Event) { e.AppID = app })
	}
	first, _ := s.usageDays("from=2026-11-02&to=2026-11-02&limit=1")
	s.Require().NotEmpty(first.NextCursor)
	other := errReportCursorAnswer

	for _, query := range []string{
		"from=2026-11-01&to=2026-11-02",
		"from=2026-11-02&to=2026-11-03",
		"from=2026-11-02&to=2026-11-02&organization_tier=verified",
	} {
		s.Equal(other, s.refusedReport(usage.PathUsageDays, query+"&cursor="+first.NextCursor), query)
	}
	s.Equal(other, s.refusedReport(usage.PathCreditDays, "from=2026-11-02&to=2026-11-02&cursor="+first.NextCursor))
}

func (s *ServerSuite) TestACreditCursorOfAnotherReadIsRefused() {
	s.creditAt(s.organization, usage.CreditTopUp, 5_000_000, reportDay)
	s.creditAt(s.organization, usage.CreditGrant, 300_000, reportDay)
	first := s.creditDays("from=2026-11-02&to=2026-11-02&limit=1")
	s.Require().NotEmpty(first.NextCursor)

	for _, query := range []string{"from=2026-11-01&to=2026-11-02", "from=2026-11-02&to=2026-11-03"} {
		s.Equal(errReportCursorAnswer, s.refusedReport(usage.PathCreditDays, query+"&cursor="+first.NextCursor), query)
	}
	s.Equal(errReportCursorAnswer, s.refusedReport(usage.PathUsageDays, "from=2026-11-02&to=2026-11-02&cursor="+first.NextCursor))
	s.Equal(1, len(s.creditDays("from=2026-11-02&to=2026-11-02&limit=1&cursor="+first.NextCursor).Items), "the same read continues")
}

// dayCursor is a cursor of path, read with from and to, whose position is day.
func (s *ServerSuite) dayCursor(path, from, to, day string) string {
	query := map[string]any{"r": path, "f": from, "t": to}
	encoded, err := json.Marshal(map[string]any{"p": map[string]any{"d": day + "T00:00:00Z"}, "q": query})
	s.Require().NoError(err)
	return base64.RawURLEncoding.EncodeToString(encoded)
}

// A page can end on no day outside from..to, so such a cursor is refused. A day before year 1
// is one of them: Postgres has no such day, and the read would fail with a 503.
func (s *ServerSuite) TestACursorWithADayOutsideTheRangeIsRefused() {
	for _, path := range []string{usage.PathUsageDays, usage.PathCreditDays} {
		for _, day := range []string{"0000-01-01", "0001-01-01", "2026-11-01", "2026-11-05", "9999-12-31"} {
			query := "from=2026-11-02&to=2026-11-04&cursor=" + s.dayCursor(path, "2026-11-02", "2026-11-04", day)
			s.Equal(errReportCursorAnswer, s.refusedReport(path, query), "%s %s", path, day)
		}
		for _, day := range []string{"2026-11-02", "2026-11-03", "2026-11-04"} {
			query := "from=2026-11-02&to=2026-11-04&cursor=" + s.dayCursor(path, "2026-11-02", "2026-11-04", day)
			status, answer := s.report(path, query)
			s.Equal(http.StatusOK, status, "%s %s: %s", path, day, answer)
		}
	}
}

// The first and the last day Postgres has are days a range can start and end on.
func (s *ServerSuite) TestARangeAtTheEndsOfTheCalendarIsRead() {
	for _, path := range []string{usage.PathUsageDays, usage.PathCreditDays} {
		for _, days := range [][2]string{{"0001-01-01", "0001-01-02"}, {"9999-12-01", "9999-12-31"}} {
			query := "from=" + days[0] + "&to=" + days[1] + "&cursor=" + s.dayCursor(path, days[0], days[1], days[0])
			status, answer := s.report(path, query)
			s.Equal(http.StatusOK, status, "%s %v: %s", path, days, answer)
		}
	}
}

func (s *ServerSuite) TestACursorThatDoesNotDecodeIsRefusedWithoutTheDecodersText() {
	want := failure{Status: http.StatusBadRequest, Code: "invalid_request", Detail: "cursor must be the next_cursor of a page of this list"}
	for _, cursor := range []string{
		"not base64!",
		base64.RawURLEncoding.EncodeToString([]byte(`[1]`)),
		base64.RawURLEncoding.EncodeToString([]byte(`{"p":`)),
		base64.RawURLEncoding.EncodeToString([]byte(`{"p":{"d":"yesterday"}}`)),
	} {
		query := "from=2026-11-02&to=2026-11-02&cursor=" + url.QueryEscape(cursor)
		s.Equal(want, s.refusedReport(usage.PathUsageDays, query), cursor)
		s.Equal(want, s.refusedReport(usage.PathCreditDays, query), cursor)
	}
}

// validationFailed is the 400 a report answers for a date, range, limit or tier it refuses.
func validationFailed(detail string) failure {
	return failure{Status: http.StatusBadRequest, Code: "validation_failed", Detail: detail}
}

func (s *ServerSuite) TestAReportRefusesADayThatIsNotADate() {
	for query, detail := range map[string]string{
		"from=2026-11-31&to=2026-12-01":           "from must be a date as YYYY-MM-DD, such as 2026-12-01",
		"from=11/02/2026&to=2026-11-03":           "from must be a date as YYYY-MM-DD, such as 2026-12-01",
		"from=2026-11-02&to=2026-11-03T00:00:00Z": "to must be a date as YYYY-MM-DD, such as 2026-12-31",
		"from=2026-11-02&to=2026-13-01":           "to must be a date as YYYY-MM-DD, such as 2026-12-31",
		"from=2026-11-2&to=2026-11-03":            "from must be a date as YYYY-MM-DD, such as 2026-12-01",
		"from=2026-11-02&to=2026-11-3":            "to must be a date as YYYY-MM-DD, such as 2026-12-31",
		"from=0000-01-01&to=0000-01-02":           "from must be a date as YYYY-MM-DD, such as 2026-12-01",
		"from=0000-12-31&to=0001-01-01":           "from must be a date as YYYY-MM-DD, such as 2026-12-01",
		"from=0001-01-01&to=0000-12-31":           "to must be a date as YYYY-MM-DD, such as 2026-12-31",
	} {
		s.Equal(validationFailed(detail), s.refusedReport(usage.PathUsageDays, query), query)
		s.Equal(validationFailed(detail), s.refusedReport(usage.PathCreditDays, query), query)
	}
}

// A parameter that is missing or has the wrong type is refused by Huma, as the service's
// description says, not by the report.
func (s *ServerSuite) TestAReportAnswers422ForAMissingDayOrALimitThatIsNotANumber() {
	for _, path := range []string{usage.PathUsageDays, usage.PathCreditDays} {
		for _, query := range []string{"to=2026-11-02", "from=2026-11-02", "from=&to=2026-11-02", "from=2026-11-02&to=", "from=2026-11-02&to=2026-11-02&limit=abc"} {
			status, answer := s.report(path, query)
			s.Equal(http.StatusUnprocessableEntity, status, "%s?%s: %s", path, query, answer)
		}
	}
}

func (s *ServerSuite) TestAReportRefusesToBeforeFrom() {
	s.usageDays("from=2026-11-02&to=2026-11-02")
	s.creditDays("from=2026-11-02&to=2026-11-02")

	for _, path := range []string{usage.PathUsageDays, usage.PathCreditDays} {
		s.Equal(validationFailed("to must not be before from"), s.refusedReport(path, "from=2026-11-02&to=2026-11-01"), path)
	}
}

func (s *ServerSuite) TestAReportReadsAtMost31Days() {
	s.spendAt(s.organization, time.Date(2026, 12, 1, 23, 0, 0, 0, time.UTC))
	page, _ := s.usageDays("from=2026-11-01&to=2026-12-01")
	s.Require().Len(page.Items, 1, "the 31st day is read")
	s.creditDays("from=2026-11-01&to=2026-12-01")

	tooLong := validationFailed("the range between from and to must have 31 days or fewer")
	for _, path := range []string{usage.PathUsageDays, usage.PathCreditDays} {
		s.Equal(tooLong, s.refusedReport(path, "from=2026-11-01&to=2026-12-02"), path)
	}
}

func (s *ServerSuite) TestAReportPageHoldsAtMost500Rows() {
	events := make([]usage.Event, usage.MaxReportPage+1)
	for i := range events {
		events[i] = usagetest.Event(s.organization, func(e *usage.Event) { e.OccurredAt, e.AppID = reportDay, fmt.Sprintf("a%04d", i) })
	}
	ack, err := s.service.Client.Ship(s.ctx, events)
	s.Require().NoError(err)
	s.Require().Equal(len(events), ack.Accepted)

	byDefault, _ := s.usageDays("from=2026-11-02&to=2026-11-02")
	most, _ := s.usageDays("from=2026-11-02&to=2026-11-02&limit=500")

	s.Len(byDefault.Items, usage.MaxReportPage)
	s.True(byDefault.HasMore)
	s.Len(most.Items, usage.MaxReportPage)
	outOfRange := validationFailed("limit must be from 1 to 500")
	for _, limit := range []string{"0", "-1", "501"} {
		for _, path := range []string{usage.PathUsageDays, usage.PathCreditDays} {
			s.Equal(outOfRange, s.refusedReport(path, "from=2026-11-02&to=2026-11-02&limit="+limit), "%s %s", path, limit)
		}
	}
}

func (s *ServerSuite) TestTheUsageReportRefusesATierItDoesNotKnow() {
	want := validationFailed(`organization_tier must be "verified" or "not-verified"`)
	for _, tier := range []string{usage.DefaultTier, "tier-a", "Verified", "verified ", "not_verified"} {
		query := "from=2026-11-02&to=2026-11-02&organization_tier=" + url.QueryEscape(tier)
		s.Equal(want, s.refusedReport(usage.PathUsageDays, query), tier)
	}
}

func (s *ServerSuite) TestTheCreditReportSumsEachKindOfEachDay() {
	other := s.organization + "-b"
	s.creditAt(s.organization, usage.CreditTopUp, 5_000_000, reportDay)
	s.creditAt(s.organization, usage.CreditTopUp, 2_000_000, reportDay.Add(11*time.Hour))
	s.creditAt(s.organization, usage.CreditRefund, -1_000_000, reportDay)
	s.creditAt(s.organization, usage.CreditGrant, 300_000, reportDay.Add(12*time.Hour))
	s.creditAt(other, usage.CreditTrial, 100_000, reportDay)
	s.creditAt(s.organization, usage.CreditGrant, 900_000, reportDay.Add(-13*time.Hour))

	first := s.creditDays("from=2026-11-02&to=2026-11-03&limit=3")
	second := s.creditDays("from=2026-11-02&to=2026-11-03&limit=3&cursor=" + first.NextCursor)

	s.Equal(usage.CreditDayPage{Items: []usage.CreditDay{
		{Day: "2026-11-02", OrganizationID: s.organization, Kind: usage.CreditRefund, AmountMicros: -1_000_000, Entries: 1},
		{Day: "2026-11-02", OrganizationID: s.organization, Kind: usage.CreditTopUp, AmountMicros: 7_000_000, Entries: 2},
		{Day: "2026-11-02", OrganizationID: other, Kind: usage.CreditTrial, AmountMicros: 100_000, Entries: 1},
	}, HasMore: true, NextCursor: first.NextCursor}, first)
	s.Equal(usage.CreditDayPage{Items: []usage.CreditDay{
		{Day: "2026-11-03", OrganizationID: s.organization, Kind: usage.CreditGrant, AmountMicros: 300_000, Entries: 1},
	}}, second)
}

func (s *ServerSuite) TestAReportIsA503WhenTheDatabaseFails() {
	s.Require().NoError(s.service.Ledger.DB().Close())

	for _, path := range []string{usage.PathUsageDays, usage.PathCreditDays} {
		status, answer := s.report(path, "from=2026-11-02&to=2026-11-02")
		s.Equal(http.StatusServiceUnavailable, status, "%s: %s", path, answer)
		var answered failure
		s.Require().NoError(json.Unmarshal(answer, &answered), string(answer))
		s.Equal(failure{Status: http.StatusServiceUnavailable, Detail: "the service's database failed; try again"}, answered)
	}
}

//go:build integration

package api

import (
	"encoding/json"
	"fmt"
	"maps"
	"net/http"
	"net/url"
	"slices"
	"time"

	"github.com/GetStream/Vision-Agents/acceleration/internal/api/usagereport/payload"
	"github.com/GetStream/Vision-Agents/acceleration/internal/auth"
	"github.com/GetStream/Vision-Agents/acceleration/internal/usage"
	"github.com/GetStream/Vision-Agents/acceleration/internal/usage/ledger"
)

// creditUnread is the log line of a credit report the usage service did not give.
const creditUnread = "could not read the credit of every organization from the usage service"

func creditPath(from, to time.Time, query string) string {
	return "/v1/manage/credits?from=" + from.Format(time.DateOnly) + "&to=" + to.Format(time.DateOnly) + query
}

// credit writes a credit entry of organization as an operator does, then moves it to noon of day.
// The usage service dates an entry when it is written, and a test needs it on a past day.
func (s *OpsUsageSuite) credit(organization string, kind usage.CreditKind, micros int64, day time.Time) {
	body := map[string]any{"kind": kind, "amount_micros": micros, "reference": "pay-" + organization, "note": "note-" + organization}
	s.Require().Equal(http.StatusCreated, s.usage.Manage(s.T(), http.MethodPost, "/accounts/"+organization+"/credits", body))
	moved, err := s.usage.Ledger.DB().NewUpdate().Model((*ledger.CreditEntry)(nil)).Set("created_at = ?", day.Add(12*time.Hour)).
		Where("organization_id = ? AND created_at > now() - interval '1 hour'", organization).Exec(s.T().Context())
	s.Require().NoError(err)
	rows, err := moved.RowsAffected()
	s.Require().NoError(err)
	s.Require().EqualValues(1, rows)
}

// Defect: entries of two days, organizations or kinds summed into one item.
func (s *OpsUsageSuite) TestEachCreditItemSumsTheEntriesOfItsDayOrganizationAndKind() {
	day := daysAgo(500, 20)
	next, before := day.AddDate(0, 0, 1), day.AddDate(0, 0, -1)
	first, second := "a-"+s.utils.uuid(), "b-"+s.utils.uuid()
	s.credit(first, usage.CreditTopUp, 5000, day)
	s.credit(first, usage.CreditTopUp, 2000, day)
	s.credit(first, usage.CreditGrant, 1000, day)
	s.credit(first, usage.CreditTrial, 300, day)
	s.credit(first, usage.CreditRefund, -700, day)
	s.credit(first, usage.CreditDispute, -100, day)
	s.credit(first, usage.CreditDisputeReversal, 100, day)
	s.credit(first, usage.CreditAdjustment, -50, day)
	s.credit(second, usage.CreditGrant, 400, day)
	s.credit(first, usage.CreditGrant, 10, next)
	s.credit(first, usage.CreditGrant, 99, before)

	var page payload.CreditDayPage
	s.Require().Equal(http.StatusOK, s.staff.do(http.MethodGet, creditPath(day, next, ""), nil, &page))

	item := func(on time.Time, organization string, kind usage.CreditKind, amount, entries int64) payload.CreditDay {
		return payload.CreditDay{OrganizationId: organization, Day: on.Format(time.DateOnly), Kind: string(kind), AmountMicros: amount, Entries: entries}
	}
	s.Equal([]payload.CreditDay{
		item(day, first, usage.CreditAdjustment, -50, 1),
		item(day, first, usage.CreditDispute, -100, 1),
		item(day, first, usage.CreditDisputeReversal, 100, 1),
		item(day, first, usage.CreditGrant, 1000, 1),
		item(day, first, usage.CreditRefund, -700, 1),
		item(day, first, usage.CreditTopUp, 7000, 2),
		item(day, first, usage.CreditTrial, 300, 1),
		item(day, second, usage.CreditGrant, 400, 1),
		item(next, first, usage.CreditGrant, 10, 1),
	}, page.Items)
}

// Defect: a field the usage service sends one day (a reference, a note, an actor) passed on to
// the caller, or a field renamed in the answer.
func (s *OpsUsageSuite) TestACreditItemHasOnlyItsTotals() {
	day := daysAgo(540, 20)
	organization := "org-" + s.utils.uuid()
	s.credit(organization, usage.CreditTopUp, 1000, day)

	status, payload := s.staff.call(http.MethodGet, creditPath(day, day, ""), nil)

	s.Require().Equal(http.StatusOK, status, string(payload))
	var page struct {
		Items []map[string]json.RawMessage `json:"items"`
	}
	s.Require().NoError(json.Unmarshal(payload, &page))
	s.Require().Len(page.Items, 1)
	s.Equal([]string{"amount_micros", "day", "entries", "kind", "organization_id"}, slices.Sorted(maps.Keys(page.Items[0])))
	s.NotContains(string(payload), "pay-")
	s.NotContains(string(payload), "note-")
	s.NotContains(string(payload), "usagetest")
}

// Defect: a cursor not passed on, so a page repeats the first.
func (s *OpsUsageSuite) TestCreditPagesFollowTheCursorAndLoseOrRepeatNoItem() {
	day := daysAgo(580, 20)
	prefix := s.utils.uuid()
	var organizations []string
	for i := range 5 {
		organizations = append(organizations, fmt.Sprintf("%s-%d", prefix, i))
		s.credit(organizations[i], usage.CreditGrant, 100, day)
	}

	var pages [][]payload.CreditDay
	path := creditPath(day, day, "&limit=2")
	for {
		var page payload.CreditDayPage
		s.Require().Equal(http.StatusOK, s.staff.do(http.MethodGet, path, nil, &page))
		pages = append(pages, page.Items)
		if page.NextCursor == nil {
			s.False(page.HasMore)
			break
		}
		s.Require().True(page.HasMore)
		s.Require().Less(len(pages), 5, "the pages do not end")
		path = creditPath(day, day, "&limit=2&cursor="+url.QueryEscape(*page.NextCursor))
	}

	s.Equal([]int{2, 2, 1}, []int{len(pages[0]), len(pages[1]), len(pages[2])})
	var read []string
	for _, page := range pages {
		for _, item := range page {
			read = append(read, item.OrganizationId)
		}
	}
	s.Equal(organizations, read)
	for _, limit := range []string{"&limit=0", "&limit=501"} {
		status, payload := s.staff.call(http.MethodGet, creditPath(day, day, limit), nil)
		s.Equal(http.StatusBadRequest, status, string(payload))
		s.Contains(string(payload), `"code":"validation_failed"`, limit)
	}
	s.Equal(http.StatusOK, s.staff.do(http.MethodGet, creditPath(day, day, "&limit=500"), nil, nil), "the largest limit")
}

// Defect: a range over 31 days sent to the usage service, whose 400 the router answers as a 503.
func (s *OpsUsageSuite) TestTheCreditRangeHasAtMost31DaysFromYear1() {
	from := daysAgo(620, 0)

	s.Equal(http.StatusOK, s.staff.do(http.MethodGet, creditPath(from, from.AddDate(0, 0, 30), ""), nil, nil))
	s.refusedRange(creditPath(from, from.AddDate(0, 0, 31), ""), "query.to", "the range between from and to must have 31 days or fewer")
	s.refusedRange(creditPath(from, from.AddDate(0, 0, -1), ""), "query.to", "to must not be before from")
	s.refusedRange("/v1/manage/credits?from=0000-12-31&to=0001-01-01", "query.from", "from must be 0001-01-01 or later")
	status, payload := s.staff.call(http.MethodGet, "/v1/manage/credits?from=0001-01-01&to=0001-01-01", nil)
	s.Equal(http.StatusOK, status, string(payload))
	var answer map[string]json.RawMessage
	s.Require().NoError(json.Unmarshal(payload, &answer), string(payload))
	delete(answer, "duration")
	s.Equal(map[string]json.RawMessage{"items": json.RawMessage(`[]`), "has_more": json.RawMessage(`false`)}, answer, "the first day Postgres has")
	for _, path := range []string{"/v1/manage/credits?from=2026-1-5&to=2026-01-05", "/v1/manage/credits?from=2026-01-05&to=2026-1-5"} {
		status, payload := s.staff.call(http.MethodGet, path, nil)
		s.Equal(http.StatusBadRequest, status, path)
		s.Contains(string(payload), `"code":"validation_failed"`, path)
	}
}

// Defect: a cursor for another range answered with a 503.
func (s *OpsUsageSuite) TestACreditCursorForOtherValuesIsRefusedWithAFixedText() {
	day := daysAgo(660, 20)
	prefix := s.utils.uuid()
	s.credit(prefix+"-x", usage.CreditGrant, 100, day)
	s.credit(prefix+"-y", usage.CreditGrant, 100, day)
	var first payload.CreditDayPage
	s.Require().Equal(http.StatusOK, s.staff.do(http.MethodGet, creditPath(day, day, "&limit=1"), nil, &first))
	s.Require().NotNil(first.NextCursor)
	cursor := "&cursor=" + url.QueryEscape(*first.NextCursor)
	message := "cursor does not match this request: set cursor to the next_cursor of the previous page, with the same from and to"

	s.refused(creditPath(day, day.AddDate(0, 0, 1), "&limit=1"+cursor), message)
	s.refused(creditPath(day, day, "&cursor=not-base64!"), message)
	var second payload.CreditDayPage
	s.Require().Equal(http.StatusOK, s.staff.do(http.MethodGet, creditPath(day, day, "&limit=1"+cursor), nil, &second))
	s.Require().Len(second.Items, 1)
	s.Equal(prefix+"-y", second.Items[0].OrganizationId)
}

// Defect: a usage service that fails answered with a body that has its text or its host.
func (s *OpsUsageSuite) TestAUsageServiceThatDoesNotGiveTheCreditIsA503WithAFixedText() {
	s.unavailableReport(func(query string) string { return creditPath(daysAgo(30, 0), daysAgo(30, 0), query) }, creditUnread)
}

// Defect: a caller that hangs up logged as a failure of the usage service, at error level.
func (s *OpsUsageSuite) TestACallerThatLeavesTheCreditIsNotLoggedAsAFailure() {
	day := daysAgo(30, 0)
	s.leaves(creditPath(day, day, ""), usage.PathCreditDays, creditUnread)
}

// Defect: an app's credentials can read the operation, or an activity:read token is refused.
func (s *OpsUsageSuite) TestOnlyAManagementTokenReadsTheCredit() {
	path := creditPath(daysAgo(30, 0), daysAgo(30, 0), "")
	reader := s.manageClient(auth.ScopeActivityRead, "job:"+s.utils.uuid(), "Credit Job")

	s.Equal(http.StatusUnauthorized, s.serverClient.do(http.MethodGet, path, nil, nil))
	s.Equal(http.StatusUnauthorized, s.client.do(http.MethodGet, path, nil, nil))
	s.Equal(http.StatusUnauthorized, s.unauthenticatedClient.do(http.MethodGet, path, nil, nil))
	s.Equal(http.StatusOK, reader.do(http.MethodGet, path, nil, nil))
	s.Equal(http.StatusOK, s.staff.do(http.MethodGet, path, nil, nil))
}

// Defect: a deployment with no usage service answering an empty 200, which reads as no credit.
func (s *OpsActivitySuite) TestTheCreditOfADeploymentWithNoUsageServiceIsNotConfigured() {
	day := daysAgo(30, 0)

	status, payload := s.staff.call(http.MethodGet, creditPath(day, day, ""), nil)

	s.Equal(http.StatusBadRequest, status)
	s.JSONEq(`{"message":"this deployment has no usage service, so it cannot read the usage or the credit reports: send the request to a deployment that has one","type":"invalid_request","code":"not_configured","context":{"feature":"usage"}}`,
		errorOf(s.T(), payload))
}

// Defect: a usage service that never answers keeps the credit report open with no end.
func (s *OpsUsageStalledSuite) TestAUsageServiceThatNeverAnswersTheCreditIsA503AfterTheTimeout() {
	day := daysAgo(30, 0)
	s.stalls(creditPath(day, day, ""), creditUnread)
}

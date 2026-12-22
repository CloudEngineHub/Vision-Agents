//go:build integration

package api

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"maps"
	"net/http"
	"net/url"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"github.com/GetStream/Vision-Agents/acceleration/internal/api/usagereport"
	"github.com/GetStream/Vision-Agents/acceleration/internal/api/usagereport/payload"
	"github.com/GetStream/Vision-Agents/acceleration/internal/auth"
	"github.com/GetStream/Vision-Agents/acceleration/internal/errcode"
	"github.com/GetStream/Vision-Agents/acceleration/internal/usage"
	"github.com/GetStream/Vision-Agents/acceleration/internal/usage/usagetest"
)

// OpsUsageSuite is Stream staff reading every organization's usage per day from the suite's own
// usage service. Every test writes its events on days no other test reads.
type OpsUsageSuite struct {
	opsActivityReader
	logged *lockedLog
}

func TestOpsUsageSuite(t *testing.T) {
	runSuite(t, new(OpsUsageSuite))
}

func (s *OpsUsageSuite) SetupSuite() {
	s.limited = true
	s.logged = &lockedLog{}
	s.logs = s.logged
	s.opsActivityReader.SetupSuite()
}

// usageUnread is the log line of a usage report the usage service did not give.
const usageUnread = "could not read the usage of every organization from the usage service"

func usagePath(from, to time.Time, query string) string {
	return "/v1/manage/usage?from=" + from.Format(time.DateOnly) + "&to=" + to.Format(time.DateOnly) + query
}

// spend ships one event of organization at noon of day, as the router ships one.
func (s *OpsUsageSuite) spend(organization string, day time.Time, change func(*usage.Event)) {
	s.usage.Spend(s.T(), organization, 1000, func(event *usage.Event) {
		event.OccurredAt, event.OrganizationTier = day.Add(12*time.Hour), usage.TierVerified
		change(event)
	})
}

// walkUsage is every page from from to to, following next_cursor, with query sent on each.
func (s *OpsUsageSuite) walkUsage(from, to time.Time, query string) []payload.UsageDayPage {
	var pages []payload.UsageDayPage
	path := usagePath(from, to, query)
	for {
		var page payload.UsageDayPage
		s.Require().Equal(http.StatusOK, s.staff.do(http.MethodGet, path, nil, &page))
		pages = append(pages, page)
		if !page.HasMore {
			s.Nil(page.NextCursor)
			return pages
		}
		s.Require().Less(len(pages), 20, "the pages do not end")
		s.Require().NotNil(page.NextCursor)
		path = usagePath(from, to, query+"&cursor="+url.QueryEscape(*page.NextCursor))
	}
}

func usageItems(pages []payload.UsageDayPage) []payload.UsageDay {
	var items []payload.UsageDay
	for _, page := range pages {
		items = append(items, page.Items...)
	}
	return items
}

func appsOf(items []payload.UsageDay) []string {
	var apps []string
	for _, item := range items {
		apps = append(apps, item.AppId)
	}
	return apps
}

// Defect: events summed across apps, models, byok, tiers or days; a non-billable event charged;
// tokens or requests miscounted; a day outside the range listed; or a field copied into another.
func (s *OpsUsageSuite) TestEachItemSumsTheEventsOfItsDayAppModelByokAndTier() {
	day := daysAgo(40, 20)
	next, before := day.AddDate(0, 0, 1), day.AddDate(0, 0, -1)
	organization := "org-" + s.utils.uuid()
	s.spend(organization, day, func(e *usage.Event) { e.AppID, e.CostMicros, e.BaseCostMicros = "a1", 1000, 800 })
	s.spend(organization, day, func(e *usage.Event) {
		e.AppID, e.CostMicros, e.BaseCostMicros = "a1", 3000, 2000
		e.Quantities = map[string]int64{
			"input_tokens": 50, "cached_input_tokens": 30, "cache_write_input_tokens": 12, "cache_write_1h_input_tokens": 8,
			"output_tokens": 10,
		}
	})
	s.spend(organization, day, func(e *usage.Event) {
		e.AppID, e.CostMicros, e.BaseCostMicros, e.Billable = "a1", 500, 400, false
		e.Quantities = map[string]int64{"input_tokens": 10, "output_tokens": 1}
	})
	s.spend(organization, day, func(e *usage.Event) { e.AppID, e.CostMicros, e.BaseCostMicros, e.BYOK = "a1", 0, 700, true })
	s.spend(organization, day, func(e *usage.Event) { e.AppID, e.OrganizationTier = "a1", usage.TierNotVerified })
	s.spend(organization, day, func(e *usage.Event) { e.AppID, e.Model = "a1", "gpt-other" })
	s.spend(organization, day, func(e *usage.Event) {
		e.AppID, e.Meter, e.Provider, e.Model = "a1", "tts", "elevenlabs", "flash"
		e.Quantities = map[string]int64{"audio_ms": 2400, "characters": 85}
	})
	s.spend(organization, day, func(e *usage.Event) { e.AppID, e.Provider, e.BaseCostMicros = "a2", "anthropic", 600 })
	s.spend(organization, next, func(e *usage.Event) { e.AppID, e.BaseCostMicros = "a1", 900 })
	s.spend(organization, before, func(e *usage.Event) { e.AppID = "a1" })

	pages := s.walkUsage(day, next, "")

	item := func(on time.Time, app, meter, provider, model string, byok bool, tier string, charged, vendor, input, cached, cacheWrite, output, audioMs, characters, requests int64) payload.UsageDay {
		return payload.UsageDay{
			OrganizationId: organization, AppId: app, Day: on.Format(time.DateOnly), Meter: meter, Provider: provider, Model: model, Byok: byok,
			OrganizationTier: tier, ChargedMicros: charged, VendorCostMicros: vendor,
			InputTokens: input, CachedInputTokens: cached, CacheWriteInputTokens: cacheWrite, OutputTokens: output,
			AudioMs: audioMs, Characters: characters, Requests: requests,
		}
	}
	s.Equal([]payload.UsageDay{
		item(day, "a1", "llm", "openai", "gpt-other", false, usage.TierVerified, 1000, 1000, 100, 0, 0, 20, 0, 0, 1),
		item(day, "a1", "llm", "openai", "gpt-test", false, usage.TierNotVerified, 1000, 1000, 100, 0, 0, 20, 0, 0, 1),
		item(day, "a1", "llm", "openai", "gpt-test", false, usage.TierVerified, 4000, 3200, 160, 30, 20, 31, 0, 0, 3),
		item(day, "a1", "llm", "openai", "gpt-test", true, usage.TierVerified, 0, 700, 100, 0, 0, 20, 0, 0, 1),
		item(day, "a1", "tts", "elevenlabs", "flash", false, usage.TierVerified, 1000, 1000, 0, 0, 0, 0, 2400, 85, 1),
		item(day, "a2", "llm", "anthropic", "gpt-test", false, usage.TierVerified, 1000, 600, 100, 0, 0, 20, 0, 0, 1),
		item(next, "a1", "llm", "openai", "gpt-test", false, usage.TierVerified, 1000, 900, 100, 0, 0, 20, 0, 0, 1),
	}, usageItems(pages))
}

// Defect: a field the usage service sends one day (a user_id, a call_id) passed on to the caller,
// or a field renamed in the answer.
func (s *OpsUsageSuite) TestAnItemHasOnlyItsTotalsAndNoUserOrCall() {
	day := daysAgo(70, 20)
	s.spend("org-"+s.utils.uuid(), day, func(e *usage.Event) { e.UserID, e.CallID = "user-1", "call-1" })

	status, payload := s.staff.call(http.MethodGet, usagePath(day, day, ""), nil)

	s.Require().Equal(http.StatusOK, status, string(payload))
	var page struct {
		Items []map[string]json.RawMessage `json:"items"`
	}
	s.Require().NoError(json.Unmarshal(payload, &page))
	s.Require().Len(page.Items, 1)
	s.Equal([]string{
		"app_id", "audio_ms", "byok", "cache_write_input_tokens", "cached_input_tokens", "characters", "charged_micros", "day",
		"input_tokens", "meter", "model", "organization_id", "organization_tier", "output_tokens", "provider", "requests", "vendor_cost_micros",
	}, slices.Sorted(maps.Keys(page.Items[0])))
	s.NotContains(string(payload), "user-1")
	s.NotContains(string(payload), "call-1")
}

// Defect: organization_tier not sent to the usage service, so both tiers are listed, or a tier
// that is no tier read as no filter.
func (s *OpsUsageSuite) TestOrganizationTierKeepsOnlyTheItemsOfThatTier() {
	day := daysAgo(100, 20)
	organization := "org-" + s.utils.uuid()
	s.spend(organization, day, func(e *usage.Event) { e.AppID = "v" })
	s.spend(organization, day, func(e *usage.Event) { e.AppID, e.OrganizationTier = "n", usage.TierNotVerified })

	s.Equal([]string{"v"}, appsOf(usageItems(s.walkUsage(day, day, "&organization_tier=verified"))))
	s.Equal([]string{"n"}, appsOf(usageItems(s.walkUsage(day, day, "&organization_tier=not-verified"))))
	s.Equal([]string{"n", "v"}, appsOf(usageItems(s.walkUsage(day, day, ""))))
	status, payload := s.staff.call(http.MethodGet, usagePath(day, day, "&organization_tier=gold"), nil)
	s.Equal(http.StatusBadRequest, status, string(payload))
	s.Contains(string(payload), `"code":"validation_failed"`)
}

// Defect: limit not sent, so a page holds every item; a cursor not passed on, so a page repeats
// the first; or has_more and next_cursor wrong on the last page.
func (s *OpsUsageSuite) TestPagesFollowTheCursorAndLoseOrRepeatNoItem() {
	day := daysAgo(150, 20)
	organization := "org-" + s.utils.uuid()
	for i := range 5 {
		s.spend(organization, day, func(e *usage.Event) { e.AppID = fmt.Sprintf("a%d", i) })
	}

	pages := s.walkUsage(day, day, "&limit=2")

	s.Require().Len(pages, 3)
	s.Equal([]int{2, 2, 1}, []int{len(pages[0].Items), len(pages[1].Items), len(pages[2].Items)})
	s.Equal([]string{"a0", "a1", "a2", "a3", "a4"}, appsOf(usageItems(pages)))
}

// Defect: a page with no limit holding another number of items than 500, or a limit over 500
// sent on to the usage service.
func (s *OpsUsageSuite) TestAPageHoldsFiveHundredItemsUnlessALimitIsSet() {
	day := daysAgo(200, 20)
	organization := "org-" + s.utils.uuid()
	events := make([]usage.Event, 0, usage.MaxReportPage+1)
	for i := range usage.MaxReportPage + 1 {
		events = append(events, s.usageEvent(organization, day, fmt.Sprintf("a%04d", i)))
	}
	ack, err := s.usage.Client.Ship(s.T().Context(), events)
	s.Require().NoError(err)
	s.Require().Empty(ack.Rejected)

	var page payload.UsageDayPage
	s.Require().Equal(http.StatusOK, s.staff.do(http.MethodGet, usagePath(day, day, ""), nil, &page))

	s.Len(page.Items, 500)
	s.True(page.HasMore)
	status, payload := s.staff.call(http.MethodGet, usagePath(day, day, "&limit=501"), nil)
	s.Equal(http.StatusBadRequest, status, string(payload))
	s.Equal(http.StatusOK, s.staff.do(http.MethodGet, usagePath(day, day, "&limit=500"), nil, nil), "the largest limit")
}

func (s *OpsUsageSuite) usageEvent(organization string, day time.Time, app string) usage.Event {
	return usagetest.Event(organization, func(e *usage.Event) {
		e.OccurredAt, e.OrganizationTier, e.AppID = day.Add(12*time.Hour), usage.TierVerified, app
	})
}

// Defect: a range over 31 days sent to the usage service, which refuses it with a 400 that the
// router answers as a 503; a reversed range read; or a year-0 day answered with a 503.
func (s *OpsUsageSuite) TestTheRangeHasAtMost31DaysFromYear1() {
	from := daysAgo(300, 0)

	s.Equal(http.StatusOK, s.staff.do(http.MethodGet, usagePath(from, from.AddDate(0, 0, 30), ""), nil, nil))
	s.refusedRange(usagePath(from, from.AddDate(0, 0, 31), ""), "query.to", "the range between from and to must have 31 days or fewer")
	s.refusedRange(usagePath(from, from.AddDate(0, 0, -1), ""), "query.to", "to must not be before from")
	s.refusedRange("/v1/manage/usage?from=0000-01-01&to=0000-01-02", "query.from", "from must be 0001-01-01 or later")
	s.refusedRange("/v1/manage/usage?from=0000-12-31&to=0001-01-01", "query.from", "from must be 0001-01-01 or later")
	s.Equal(http.StatusOK, s.staff.do(http.MethodGet, "/v1/manage/usage?from=0001-01-01&to=0001-01-01", nil, nil), "the first day Postgres has")
}

// Defect: a day with no usage answered with "items":null, which the spec does not allow.
func (s *OpsUsageSuite) TestADayWithNoUsageHasAnEmptyItemsArray() {
	status, payload := s.staff.call(http.MethodGet, "/v1/manage/usage?from=0001-01-02&to=0001-01-02", nil)
	s.Equal(http.StatusOK, status, string(payload))
	s.Contains(string(payload), `"items":[]`)
}

// Defect: a day written without its leading zeros accepted as a day, so the cursor and the usage
// service read another text than the caller sent.
func (s *OpsUsageSuite) TestADayIsWrittenAsYYYYMMDD() {
	for _, path := range []string{
		"/v1/manage/usage?from=2026-1-5&to=2026-01-05",
		"/v1/manage/usage?from=2026-01-05&to=2026-1-5",
	} {
		status, payload := s.staff.call(http.MethodGet, path, nil)
		s.Equal(http.StatusBadRequest, status, path)
		s.Contains(string(payload), `"code":"validation_failed"`, path)
	}
}

// errorOf returns the error object of payload without its doc_url, after it checks that the doc_url
// is the one of the error's code. The only other key in the answer is duration.
func errorOf(t *testing.T, payload []byte) string {
	var answer map[string]json.RawMessage
	require.NoError(t, json.Unmarshal(payload, &answer), string(payload))
	require.Equal(t, []string{"duration", "error"}, slices.Sorted(maps.Keys(answer)), string(payload))
	var failure map[string]json.RawMessage
	require.NoError(t, json.Unmarshal(answer["error"], &failure), string(payload))
	var code, docURL string
	require.NoError(t, json.Unmarshal(failure["code"], &code), string(payload))
	require.NoError(t, json.Unmarshal(failure["doc_url"], &docURL), string(payload))
	require.Equal(t, errcode.DocURL(code), docURL, string(payload))
	delete(failure, "doc_url")
	stripped, err := json.Marshal(failure)
	require.NoError(t, err)
	return string(stripped)
}

// refused asserts path is a 400 invalid_request with exactly message.
func (s *OpsUsageSuite) refused(path, message string) {
	status, payload := s.staff.call(http.MethodGet, path, nil)
	s.Equal(http.StatusBadRequest, status, path)
	s.JSONEq(`{"message":"`+message+`","type":"invalid_request","code":"invalid_request"}`, errorOf(s.T(), payload), path)
}

// refusedRange asserts path is a 400 validation_failed that names field in exception_fields with
// message, as the refusal of a range is.
func (s *OpsUsageSuite) refusedRange(path, field, message string) {
	status, payload := s.staff.call(http.MethodGet, path, nil)
	s.Equal(http.StatusBadRequest, status, path)
	s.JSONEq(`{"message":"validation failed: `+message+` (`+field+`)","type":"invalid_request","code":"validation_failed","exception_fields":{"`+field+`":"`+message+`"}}`, errorOf(s.T(), payload), path)
}

// Defect: a cursor for other values, or one the usage service never handed out, answered with
// a 503 or with the usage service's own text.
func (s *OpsUsageSuite) TestACursorForOtherValuesIsRefusedWithAFixedText() {
	day := daysAgo(250, 20)
	organization := "org-" + s.utils.uuid()
	s.spend(organization, day, func(e *usage.Event) { e.AppID = "x" })
	s.spend(organization, day, func(e *usage.Event) { e.AppID = "y" })
	var first payload.UsageDayPage
	s.Require().Equal(http.StatusOK, s.staff.do(http.MethodGet, usagePath(day, day, "&limit=1&organization_tier=verified"), nil, &first))
	s.Require().NotNil(first.NextCursor)
	cursor := "&cursor=" + url.QueryEscape(*first.NextCursor)
	message := "cursor does not match this request: set cursor to the next_cursor of the previous page, with the same from, to and organization_tier"

	s.refused(usagePath(day, day, "&limit=1&organization_tier=not-verified"+cursor), message)
	s.refused(usagePath(day, day.AddDate(0, 0, 1), "&limit=1&organization_tier=verified"+cursor), message)
	s.refused(usagePath(day, day, "&cursor=not-base64!"), message)
	var second payload.UsageDayPage
	s.Require().Equal(http.StatusOK, s.staff.do(http.MethodGet, usagePath(day, day, "&limit=1&organization_tier=verified"+cursor), nil, &second))
	s.Equal([]string{"y"}, appsOf(second.Items))
}

// Defect: a usage service that fails, is gone, is too old to have the report or refuses the
// request answered with an empty 200, a 500, or a body with the service's text or host.
func (s *OpsUsageSuite) TestAUsageServiceThatDoesNotGiveTheReportIsA503WithAFixedText() {
	s.unavailableReport(func(query string) string { return usagePath(daysAgo(30, 0), daysAgo(30, 0), query) }, usageUnread)
}

// unavailableReport asserts that each failure of the usage service makes the report at path a
// fixed 503, with the line unread in the log.
func (s *OpsUsageSuite) unavailableReport(path func(query string) string, unread string) {
	// The caller can fix a refused cursor by sending a valid one. No other failure is the caller's fault.
	cursor := "&cursor=" + url.QueryEscape(base64.RawURLEncoding.EncodeToString([]byte(`{}`)))
	answers := map[string]http.HandlerFunc{
		"failing": func(w http.ResponseWriter, _ *http.Request) {
			http.Error(w, "ledger failed at db.internal:5432", http.StatusInternalServerError)
		},
		"older": http.NotFound,
		"refusing": func(w http.ResponseWriter, _ *http.Request) {
			http.Error(w, `{"detail":"from is wrong at db.internal"}`, http.StatusBadRequest)
		},
	}
	defer s.usageFront.answer.Store(nil)
	for name, answer := range answers {
		s.usageFront.answer.Store(&answer)
		s.unavailable(name, path(""), unread)
		if name != "refusing" {
			s.unavailable(name+" with a cursor", path(cursor), unread)
		}
	}
	s.usageFront.answer.Store(nil)
	s.usageFront.down.Store(true)
	defer s.usageFront.down.Store(false)
	s.unavailable("down", path(""), unread)
	s.unavailable("down with a cursor", path(cursor), unread)
	s.usageFront.down.Store(false)
	s.Equal(http.StatusOK, s.staff.do(http.MethodGet, path(""), nil, nil), "once the service answers again")
}

// unavailable asserts that a read of path now is the fixed 503, and that the router logged unread
// at error level, under the request id the caller can report.
func (s *OpsUsageSuite) unavailable(name, path, unread string) {
	logged := len(s.logged.String())
	id := s.utils.uuid()

	status, payload := s.getUsage(path, id)

	s.Equal(http.StatusServiceUnavailable, status, name)
	s.JSONEq(`{"message":"the usage service is not available now: try again later","type":"unavailable","code":"unavailable"}`,
		errorOf(s.T(), payload), name)
	var line string
	for l := range strings.Lines(s.logged.String()[logged:]) {
		if strings.Contains(l, `msg="`+unread+`"`) {
			line = l
		}
	}
	s.Contains(line, "level=ERROR", name)
	s.Contains(line, "request_id="+id, name)
	s.Contains(line, "error=\"usage: ", name)
}

// getUsage is a staff read of path sent under requestID.
func (s *OpsUsageSuite) getUsage(path, requestID string) (int, []byte) {
	request, err := http.NewRequestWithContext(s.T().Context(), http.MethodGet, s.server.URL+path, nil)
	s.Require().NoError(err)
	request.Header = s.staff.header.Clone()
	request.Header.Set(RequestIDHeader, requestID)
	response, err := s.server.Client().Do(request)
	s.Require().NoError(err)
	defer response.Body.Close()
	payload, err := readAll(response)
	s.Require().NoError(err)
	return response.StatusCode, payload
}

// Defect: the report waiting longer or shorter than the 30 seconds the router allows one page.
func (s *OpsUsageSuite) TestARouterWaitsThirtySecondsForAPage() {
	s.Equal(30*time.Second, usagereport.DefaultReportTimeout)
	s.Equal(usagereport.DefaultReportTimeout, s.router.usageReportTimeout)
}

// Defect: a caller that hangs up logged as a failure of the usage service, at error level.
func (s *OpsUsageSuite) TestACallerThatLeavesIsNotLoggedAsAFailure() {
	day := daysAgo(30, 0)
	s.leaves(usagePath(day, day, ""), usage.PathUsageDays, usageUnread)
}

// leaves asserts that a caller that hangs up while the report at path is read is logged as a
// request, not as a failure of the usage service. report is the usage service's path that the report
// at path reads, such as usage.PathUsageDays.
func (s *OpsUsageSuite) leaves(path, report, unread string) {
	reached := make(chan struct{}, 1)
	var answer http.HandlerFunc = func(w http.ResponseWriter, r *http.Request) {
		// The suite's policies also read the usage service every 100 ms, so only the report's own call is held.
		if r.URL.Path != report {
			s.usageFront.service.ServeHTTP(w, r)
			return
		}
		reached <- struct{}{}
		<-r.Context().Done()
	}
	s.usageFront.answer.Store(&answer)
	defer s.usageFront.answer.Store(nil)
	logged := len(s.logged.String())
	ctx, cancel := context.WithCancel(s.T().Context())
	defer cancel()
	id := s.utils.uuid()
	request, err := http.NewRequestWithContext(ctx, http.MethodGet, s.server.URL+path, nil)
	s.Require().NoError(err)
	request.Header = s.staff.header.Clone()
	request.Header.Set(RequestIDHeader, id)
	go func() {
		if response, err := s.server.Client().Do(request); err == nil {
			response.Body.Close() //nolint:errcheck // the response is not needed
		}
	}()

	select {
	case <-reached:
	case <-time.After(10 * time.Second):
		s.FailNow("the usage service was not asked")
	}
	cancel()

	line := s.logged.accessLine(s.T(), id)
	s.Contains(line, "level=INFO", line)
	s.Contains(line, " status=400 ", "the report was not cut by the hang-up: %s", line)
	s.NotContains(s.logged.String()[logged:], unread)
}

// Defect: the operation reached with an app's credentials, which would show vendor cost to apps,
// or refused to the activity reader it is for.
func (s *OpsUsageSuite) TestOnlyAManagementTokenReadsTheUsage() {
	path := usagePath(daysAgo(30, 0), daysAgo(30, 0), "")
	reader := s.manageClient(auth.ScopeActivityRead, "job:"+s.utils.uuid(), "Usage Job")

	s.Equal(http.StatusUnauthorized, s.serverClient.do(http.MethodGet, path, nil, nil))
	s.Equal(http.StatusUnauthorized, s.client.do(http.MethodGet, path, nil, nil))
	s.Equal(http.StatusUnauthorized, s.unauthenticatedClient.do(http.MethodGet, path, nil, nil))
	s.Equal(http.StatusOK, reader.do(http.MethodGet, path, nil, nil))
	s.Equal(http.StatusOK, s.staff.do(http.MethodGet, path, nil, nil))
}

// Defect: a deployment with no usage service answering an empty 200, which reads as no usage.
func (s *OpsActivitySuite) TestTheUsageOfADeploymentWithNoUsageServiceIsNotConfigured() {
	day := daysAgo(30, 0)

	status, payload := s.staff.call(http.MethodGet, usagePath(day, day, ""), nil)

	s.Equal(http.StatusBadRequest, status)
	s.JSONEq(`{"message":"this deployment has no usage service, so it cannot read the usage or the credit reports: send the request to a deployment that has one","type":"invalid_request","code":"not_configured","context":{"feature":"usage"}}`,
		errorOf(s.T(), payload))
}

// OpsUsageStalledSuite is OpsUsageSuite with a report that waits 200 ms for the usage service.
type OpsUsageStalledSuite struct {
	opsActivityReader
	logged *lockedLog
}

func TestOpsUsageStalledSuite(t *testing.T) {
	runSuite(t, new(OpsUsageStalledSuite))
}

func (s *OpsUsageStalledSuite) SetupSuite() {
	s.limited = true
	s.usageReportTimeout = 200 * time.Millisecond
	s.logged = &lockedLog{}
	s.logs = s.logged
	s.opsActivityReader.SetupSuite()
}

// Defect: a usage service that never answers holding the report open for good, or answered with
// anything but the fixed 503 and an error line.
func (s *OpsUsageStalledSuite) TestAUsageServiceThatNeverAnswersIsA503AfterTheTimeout() {
	day := daysAgo(30, 0)
	s.stalls(usagePath(day, day, ""), usageUnread)
}

// stalls asserts that the report at path gives up on a usage service that never answers.
func (s *OpsUsageStalledSuite) stalls(path, unread string) {
	stall := make(chan struct{})
	s.usageFront.stalled.Store(&stall)
	defer func() {
		s.usageFront.stalled.Store(nil)
		close(stall)
	}()
	ctx, cancel := context.WithTimeout(s.T().Context(), 10*time.Second)
	defer cancel()
	request, err := http.NewRequestWithContext(ctx, http.MethodGet, s.server.URL+path, nil)
	s.Require().NoError(err)
	request.Header = s.staff.header.Clone()

	response, err := s.server.Client().Do(request)

	s.Require().NoError(err, "the report did not give up on the usage service")
	defer response.Body.Close()
	payload, err := readAll(response)
	s.Require().NoError(err)
	s.Equal(http.StatusServiceUnavailable, response.StatusCode, string(payload))
	s.JSONEq(`{"message":"the usage service is not available now: try again later","type":"unavailable","code":"unavailable"}`,
		errorOf(s.T(), payload))
	s.Contains(s.logged.String(), unread)
}

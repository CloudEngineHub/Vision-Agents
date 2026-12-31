//go:build integration

package server_test

import (
	"encoding/json"
	"io"
	"net/http"
	"net/url"
	"time"

	"github.com/google/uuid"

	"github.com/GetStream/Vision-Agents/acceleration/internal/usage"
	"github.com/GetStream/Vision-Agents/acceleration/internal/usage/usagetest"
)

func (s *ServerSuite) manageReport(path, query string) (int, []byte) {
	req, err := http.NewRequest(http.MethodGet, s.service.URL+path+"?"+query, nil)
	s.Require().NoError(err)
	req.Header.Set("X-Manage-Key", s.service.ManageKey)
	req.Header.Set("X-Stream-Actor-Id", "finance-bot")
	resp, err := http.DefaultClient.Do(req)
	s.Require().NoError(err)
	defer resp.Body.Close()
	body, err := io.ReadAll(resp.Body)
	s.Require().NoError(err)
	return resp.StatusCode, body
}

func (s *ServerSuite) costDays(query string) usage.CostDayPage {
	status, answer := s.manageReport(usage.PathCostDays, query)
	s.Require().Equal(http.StatusOK, status, "%s: %s", query, answer)
	var page usage.CostDayPage
	s.Require().NoError(json.Unmarshal(answer, &page), string(answer))
	return page
}

func (s *ServerSuite) TestCostDaysRequiresManageKeyAndRefusesIngestToken() {
	day := reportDay.Format(time.DateOnly)
	query := "from=" + day + "&to=" + day

	// Ingest token must be rejected (401) because cost-days exposes internal margin and account attribution.
	status, _ := s.report(usage.PathCostDays, query)
	s.Equal(http.StatusUnauthorized, status)

	// Manage key succeeds.
	page := s.costDays(query)
	s.Empty(page.Items)
}

func (s *ServerSuite) TestCostDaysAggregatesByAccountCardAndPaginatesWithCompositeCursorAndIdempotentReplay() {
	day := reportDay.Format(time.DateOnly)
	genID := uuid.New()
	hipaaID := uuid.New()
	retryID := uuid.New()

	// Ship general, HIPAA, and absorbed retry events.
	evGen := usagetest.Event("org-1", func(e *usage.Event) {
		e.UsageID = genID
		e.OccurredAt = reportDay
		e.Provider = "openai"
		e.Model = "gpt-5-mini"
		e.CostMicros = 2160
		e.BaseCostMicros = 2000
		e.Billable = true
		e.Processor = "openai"
		e.InvoiceAccountRef = "inv_openai_general_us"
		e.CostCard = "openai_us_general"
		e.CostVersion = "cc-v1"
		e.CostRegion = "us"
		e.BindingID = "bnd_gen_us"
	})
	evHIPAA := usagetest.Event("org-2", func(e *usage.Event) {
		e.UsageID = hipaaID
		e.OccurredAt = reportDay
		e.Provider = "openai"
		e.Model = "gpt-5-mini"
		e.CostMicros = 2160
		e.BaseCostMicros = 2200
		e.Billable = true
		e.Processor = "openai"
		e.InvoiceAccountRef = "inv_openai_hipaa_us"
		e.CostCard = "openai_us_hipaa"
		e.CostVersion = "cc-v1"
		e.CostRegion = "us"
		e.BindingID = "bnd_hipaa_us"
	})
	evRetry := usagetest.Event("org-2", func(e *usage.Event) {
		e.UsageID = retryID
		e.OccurredAt = reportDay
		e.Provider = "openai"
		e.Model = "gpt-5-mini"
		e.CostMicros = 0
		e.BaseCostMicros = 440
		e.Billable = false
		e.Processor = "openai"
		e.InvoiceAccountRef = "inv_openai_hipaa_us"
		e.CostCard = "openai_us_hipaa"
		e.CostVersion = "cc-v1"
		e.CostRegion = "us"
		e.BindingID = "bnd_hipaa_us"
	})

	ack := s.ship(evGen, evHIPAA, evRetry)
	s.Require().Equal(3, ack.Accepted)

	// Replaying the exact same batch must be idempotent (0 new accepted, 3 duplicates).
	replay := s.ship(evGen, evHIPAA, evRetry)
	s.Require().Equal(0, replay.Accepted)
	s.Require().Equal(3, replay.Duplicates)

	// Paginate 1 row at a time using composite cursor to verify cursor stability across both rows.
	page1 := s.costDays("from=" + day + "&to=" + day + "&limit=1")
	s.Require().Len(page1.Items, 1)
	s.True(page1.HasMore)
	s.NotEmpty(page1.NextCursor)

	page2 := s.costDays("from=" + day + "&to=" + day + "&limit=1&cursor=" + url.QueryEscape(page1.NextCursor))
	s.Require().Len(page2.Items, 1)
	s.False(page2.HasMore)

	byInv := map[string]usage.CostDay{
		page1.Items[0].InvoiceAccountRef: page1.Items[0],
		page2.Items[0].InvoiceAccountRef: page2.Items[0],
	}

	genRow := byInv["inv_openai_general_us"]
	s.Equal(int64(2160), genRow.ChargedMicros)
	s.Equal(int64(2000), genRow.VendorCostMicros)
	s.Equal(int64(0), genRow.AbsorbedVendorCostMicros)
	s.Equal(int64(1), genRow.Requests)

	hipaaRow := byInv["inv_openai_hipaa_us"]
	s.Equal(int64(2160), hipaaRow.ChargedMicros)
	s.Equal(int64(2640), hipaaRow.VendorCostMicros)
	s.Equal(int64(440), hipaaRow.AbsorbedVendorCostMicros)
	s.Equal(int64(2), hipaaRow.Requests)

	// UsageDays remains unchanged and sums accurately alongside CostDays.
	usagePage, _ := s.usageDays("from=" + day + "&to=" + day)
	s.Require().Len(usagePage.Items, 2)
}

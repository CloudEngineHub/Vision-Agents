//go:build integration

package limitnotice

import (
	"log/slog"
	"time"

	"github.com/google/uuid"

	"github.com/GetStream/Vision-Agents/acceleration/internal/store"
)

// spentAt writes a billable request for organization at an exact UTC timestamp on provider.
func (s *AnomalySuite) spentAt(organization, provider string, at time.Time, cost int64) {
	_, err := s.db.Requests.InsertMany(s.ctx, []store.Request{{
		UsageID: uuid.Must(uuid.NewV7()), Modality: "llm", CustomerID: "app-" + organization, OrganizationID: organization,
		Provider: provider, Model: "m", StartedAt: at.UTC(), CostMicros: cost, Billable: true, Success: true,
	}})
	s.Require().NoError(err)
}

func (s *AnomalySuite) anomaliesWithCeiling(ceilingMicros int64) *Anomalies {
	anomalies := NewAnomalies(AnomalyOptions{
		Store: s.db, Sender: s.sender(s.db), Logger: slog.New(slog.DiscardHandler),
		Every:                     20 * time.Millisecond,
		PlatformHourlyAlertMicros: ceilingMicros,
		Now: func() time.Time {
			s.reads.Add(1)
			return *s.clock.Load()
		},
	})
	s.T().Cleanup(anomalies.Close)
	return anomalies
}

// Twenty brand-new organizations spending $5 each across providers ($100 in one UTC hour) must
// trigger the platform hourly burn-rate alert even though no single org meets the per-org
// 7-day baseline or $20 daily floor.
func (s *AnomalySuite) TestTwentyBrandNewOrgsSpendingFiveDollarsEachTriggerThePlatformHourlyAlert() {
	hour := today.Truncate(time.Hour)
	for i := range 20 {
		provider := "openai"
		if i%2 == 1 {
			provider = "anthropic"
		}
		s.spentAt(organization(), provider, hour.Add(time.Duration(i)*time.Minute), 5_000_000)
	}

	s.anomalies().Start()
	s.checked(0)

	posts := s.slack.posts()
	s.Require().Len(posts, 1)
	s.Contains(posts[0], "2026-03-10 15:00 UTC")
	s.Contains(posts[0], "$100.00")
	s.Contains(posts[0], "20 organizations")
	s.Contains(posts[0], "no-baseline hourly threshold")
}

// Relative platform hourly alerts compare against the 7-day median for the same UTC hour with
// a $50 floor.
func (s *AnomalySuite) TestRelativePlatformHourlyAlertUsesFiveTimesMedianWithFiftyDollarFloor() {
	hour := today.Truncate(time.Hour)
	// Seed a $12/hr baseline at 15:00 UTC across the previous 7 days.
	for daysAgo := 1; daysAgo <= anomalyDays; daysAgo++ {
		s.spentAt(organization(), "openai", hour.AddDate(0, 0, -daysAgo).Add(10*time.Minute), 12_000_000)
	}

	// $59.99 is just under 5x ($60): stays quiet.
	s.spentAt(organization(), "openai", hour.Add(5*time.Minute), 59_990_000)
	a := s.anomalies()
	a.Start()
	s.checked(0)
	s.Empty(s.slack.posts())

	// Adding $0.01 reaches $60.00 (5.0x baseline, >= $50 floor) and triggers once.
	s.spentAt(organization(), "anthropic", hour.Add(6*time.Minute), 10_000)
	s.Require().Eventually(func() bool { return len(s.slack.posts()) == 1 }, settleFor, time.Millisecond)

	posts := s.slack.posts()
	s.Contains(posts[0], "$60.00")
	s.Contains(posts[0], "2 organizations")
	s.Contains(posts[0], "5.0x its 7-day median for this hour ($12.00)")
}

// Even when spend is > 5x the 7-day hourly median, an hour under the $50 floor stays quiet.
func (s *AnomalySuite) TestRelativePlatformHourlyAlertBelowFiftyDollarFloorStaysQuiet() {
	hour := today.Truncate(time.Hour)
	for daysAgo := 1; daysAgo <= anomalyDays; daysAgo++ {
		s.spentAt(organization(), "openai", hour.AddDate(0, 0, -daysAgo).Add(10*time.Minute), 5_000_000)
	}
	s.spentAt(organization(), "openai", hour.Add(5*time.Minute), 49_990_000)

	s.anomalies().Start()
	s.checked(0)

	s.Empty(s.slack.posts())
}

// An absolute PlatformHourlyAlertMicros ceiling triggers an alert even below $50/$100 and
// deduplicates to once per UTC hour across repeated checks and router restarts.
func (s *AnomalySuite) TestAbsolutePlatformHourlyAlertTriggersAndDeduplicatesOncePerUTCHour() {
	hour := today.Truncate(time.Hour)
	s.spentAt(organization(), "openai", hour.Add(5*time.Minute), 10_000_000)
	s.spentAt(organization(), "anthropic", hour.Add(10*time.Minute), 10_000_000)
	s.spentAt(organization(), "openai", hour.Add(15*time.Minute), 10_000_000)

	first := s.anomaliesWithCeiling(30_000_000)
	first.Start()
	s.checked(0)
	s.checked(s.reads.Load())
	s.Require().Len(s.slack.posts(), 1, "repeated ticks in the same hour post once")
	s.Contains(s.slack.posts()[0], "2026-03-10 15:00 UTC")
	s.Contains(s.slack.posts()[0], "$30.00")
	s.Contains(s.slack.posts()[0], "3 organizations")
	s.Contains(s.slack.posts()[0], "$30.00 hourly ceiling")
	first.Close()

	// A second router started in the same UTC hour posts nothing.
	second := s.anomaliesWithCeiling(30_000_000)
	second.Start()
	s.checked(s.reads.Load())
	s.Len(s.slack.posts(), 1)

	// Moving to the next UTC hour with another $30 burst posts a new alert for that hour.
	nextHour := hour.Add(time.Hour)
	s.clock.Store(&nextHour)
	s.spentAt(organization(), "openai", nextHour.Add(5*time.Minute), 30_000_000)
	s.Require().Eventually(func() bool { return len(s.slack.posts()) == 2 }, settleFor, time.Millisecond)
	s.Contains(s.slack.posts()[1], "2026-03-10 16:00 UTC")
}

// A burst near the end of an hour (e.g. :55) is caught on the next hour's check.
func (s *AnomalySuite) TestLateBurstInPreviousUTCHourIsCaughtOnNextHourCheck() {
	prevHour := today.Truncate(time.Hour).Add(-time.Hour)
	for i := range 10 {
		s.spentAt(organization(), "openai", prevHour.Add(55*time.Minute+time.Duration(i)*time.Second), 10_000_000)
	}
	at := today.Truncate(time.Hour).Add(5 * time.Minute)
	s.clock.Store(&at)

	s.anomalies().Start()
	s.checked(0)

	posts := s.slack.posts()
	s.Require().Len(posts, 1)
	s.Contains(posts[0], "2026-03-10 14:00 UTC")
	s.Contains(posts[0], "$100.00")
	s.Contains(posts[0], "10 organizations")
}

func (s *AnomalySuite) TestQuietHourBelowPlatformThresholdsPostsNothing() {
	hour := today.Truncate(time.Hour)
	for i := range 5 {
		s.spentAt(organization(), "openai", hour.Add(time.Duration(i)*time.Minute), 5_000_000)
	}

	s.anomalies().Start()
	s.checked(0)

	s.Empty(s.slack.posts())
}

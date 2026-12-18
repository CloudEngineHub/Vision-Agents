package policy

import (
	"bytes"
	"context"
	"log/slog"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/prometheus/client_golang/prometheus/testutil"
	"github.com/stretchr/testify/suite"

	"github.com/GetStream/Vision-Agents/acceleration/internal/config"
	"github.com/GetStream/Vision-Agents/acceleration/internal/errcode"
	"github.com/GetStream/Vision-Agents/acceleration/internal/routing"
	"github.com/GetStream/Vision-Agents/acceleration/internal/usage"
)

type UnfundedSuite struct {
	suite.Suite
	clock time.Time
}

func TestUnfundedSuite(t *testing.T) {
	suite.Run(t, new(UnfundedSuite))
}

func (s *UnfundedSuite) SetupTest() {
	s.clock = time.Date(2026, 12, 17, 15, 30, 0, 0, time.UTC)
}

func (s *UnfundedSuite) newEnforcer(mode config.LimitsMode, hourly, daily int64, logger *slog.Logger) *Enforcer {
	if logger == nil {
		logger = slog.New(slog.DiscardHandler)
	}
	settings := Settings{
		Mode:                      mode,
		Usage:                     &usage.Client{},
		Fresh:                     time.Hour,
		MaxStale:                  time.Hour,
		PendingTTL:                time.Hour,
		Now:                       func() time.Time { return s.clock },
		UnfundedHourlyLimitMicros: hourly,
		UnfundedDailyLimitMicros:  daily,
	}.withDefaults()
	e := &Enforcer{
		logger:    logger,
		settings:  settings,
		decisions: map[string]decision{},
		tiers:     map[string]tierSeen{},
		now:       time.Now,
	}
	m := &e.money
	m.enforcer, m.settings = e, settings
	m.accounts, m.holdOf, m.failModes = map[string]*account{}, map[uuid.UUID]string{}, map[string]usage.FailMode{}
	m.unfunded.init(settings, logger)
	s.T().Cleanup(m.forgetFolded)
	return e
}

func (s *UnfundedSuite) seedOrg(e *Enforcer, app, org string, funded bool, balanceMicros int64) routing.Owner {
	now := time.Now()
	e.mu.Lock()
	e.decisions[app] = decision{organization: org, read: now, used: now}
	e.mu.Unlock()
	e.money.mu.Lock()
	e.money.accounts[org] = &account{
		standing: usage.Standing{
			OrganizationID: org,
			Status:         usage.AccountActive,
			BalanceMicros:  balanceMicros,
			Funded:         funded,
		},
		read:   now,
		wanted: now,
		used:   now,
		holds:  map[uuid.UUID]*hold{},
	}
	e.money.mu.Unlock()
	return routing.Owner{CustomerID: app, Attribution: routing.Attribution{OrganizationID: org}}
}

func (s *UnfundedSuite) TestHourlyCapRefusesUnfundedOrgsAndNeverRefusesFundedOrgs() {
	e := s.newEnforcer(config.LimitsEnforce, 10_000_000, 0, nil)
	trial := s.seedOrg(e, "app-trial", "org-trial", false, 50_000_000)
	paying := s.seedOrg(e, "app-paid", "org-paid", true, 50_000_000)

	e.Settle(trial, uuid.Must(uuid.NewV7()), 6_000_000)
	admitted, err := e.Admit(context.Background(), trial)
	s.Require().NoError(err)
	s.NoError(admitted.Spend, "under the hourly cap")

	before := testutil.ToFloat64(unfundedCircuitBreakerRefusals.WithLabelValues("hourly"))
	e.Settle(trial, uuid.Must(uuid.NewV7()), 4_000_000)

	admitted, err = e.Admit(context.Background(), trial)
	s.Require().NoError(err)
	s.Require().ErrorIs(admitted.Spend, ErrSystemLimit)
	s.Equal(errcode.SystemLimitReached, Code(admitted.Spend))
	s.Equal("the deployment reached its hourly trial spend limit: add credit to continue", admitted.Spend.Error())

	reserveErr := e.Reserve(trial, uuid.Must(uuid.NewV7()), 1_000_000, time.Minute)
	s.Require().ErrorIs(reserveErr, ErrSystemLimit)
	s.Equal(before+2, testutil.ToFloat64(unfundedCircuitBreakerRefusals.WithLabelValues("hourly")))

	// A funded organization is never refused by the trial circuit breaker.
	admitted, err = e.Admit(context.Background(), paying)
	s.Require().NoError(err)
	s.NoError(admitted.Spend)
	s.NoError(e.Reserve(paying, uuid.Must(uuid.NewV7()), 1_000_000, time.Minute))
}

func (s *UnfundedSuite) TestDailyCapRefusesUnfundedOrgsAcrossHoursAndResetsOnUTCDayRollover() {
	e := s.newEnforcer(config.LimitsEnforce, 10_000_000, 15_000_000, nil)
	trial := s.seedOrg(e, "app-trial", "org-trial", false, 50_000_000)
	paying := s.seedOrg(e, "app-paid", "org-paid", true, 50_000_000)

	// Spend $8 in hour 15: under both caps.
	e.Settle(trial, uuid.Must(uuid.NewV7()), 8_000_000)
	admitted, err := e.Admit(context.Background(), trial)
	s.Require().NoError(err)
	s.NoError(admitted.Spend)

	// Roll into hour 16 (same UTC day): hourly resets to 0, daily stays at $8.
	s.clock = s.clock.Add(time.Hour)
	beforeDaily := testutil.ToFloat64(unfundedCircuitBreakerRefusals.WithLabelValues("daily"))
	e.Settle(trial, uuid.Must(uuid.NewV7()), 7_000_000)

	admitted, err = e.Admit(context.Background(), trial)
	s.Require().NoError(err)
	s.Require().ErrorIs(admitted.Spend, ErrSystemLimit)
	s.Equal("the deployment reached its daily trial spend limit: add credit to continue", admitted.Spend.Error())
	s.Equal(beforeDaily+1, testutil.ToFloat64(unfundedCircuitBreakerRefusals.WithLabelValues("daily")))

	// Funded org remains unaffected.
	admitted, err = e.Admit(context.Background(), paying)
	s.Require().NoError(err)
	s.NoError(admitted.Spend)

	// Roll into the next UTC day: both windows reset.
	s.clock = time.Date(2026, 12, 18, 0, 5, 0, 0, time.UTC)
	admitted, err = e.Admit(context.Background(), trial)
	s.Require().NoError(err)
	s.NoError(admitted.Spend)
}

func (s *UnfundedSuite) TestMultipleUnfundedOrgsAccumulateIntoTheSameGlobalCounter() {
	e := s.newEnforcer(config.LimitsEnforce, 100_000_000, 0, nil)
	for i := range 20 {
		id := uuid.NewString()
		owner := s.seedOrg(e, "app-"+id, "org-"+id, false, 10_000_000)
		admitted, err := e.Admit(context.Background(), owner)
		s.Require().NoError(err)
		s.Require().NoError(admitted.Spend, "org %d admitted before cap is reached", i)
		e.Settle(owner, uuid.Must(uuid.NewV7()), 5_000_000)
	}

	// A 21st brand-new unfunded org with $0 of its own spend is immediately refused.
	fresh := s.seedOrg(e, "app-fresh", "org-fresh", false, 10_000_000)
	admitted, err := e.Admit(context.Background(), fresh)
	s.Require().NoError(err)
	s.Require().ErrorIs(admitted.Spend, ErrSystemLimit)
	s.ErrorIs(e.Reserve(fresh, uuid.Must(uuid.NewV7()), 1_000_000, time.Minute), ErrSystemLimit)

	// A funded org is still admitted.
	paying := s.seedOrg(e, "app-paid", "org-paid", true, 10_000_000)
	admitted, err = e.Admit(context.Background(), paying)
	s.Require().NoError(err)
	s.NoError(admitted.Spend)
}

func (s *UnfundedSuite) TestFundedOrgSpendDoesNotIncrementUnfundedBreaker() {
	e := s.newEnforcer(config.LimitsEnforce, 10_000_000, 10_000_000, nil)
	paying := s.seedOrg(e, "app-paid", "org-paid", true, 100_000_000)
	trial := s.seedOrg(e, "app-trial", "org-trial", false, 10_000_000)

	e.Settle(paying, uuid.Must(uuid.NewV7()), 50_000_000)

	admitted, err := e.Admit(context.Background(), trial)
	s.Require().NoError(err)
	s.NoError(admitted.Spend)
}

func (s *UnfundedSuite) TestDuplicateSettleCountsOnceAndReserveAloneDoesNotCount() {
	e := s.newEnforcer(config.LimitsEnforce, 10_000_000, 0, nil)
	trial := s.seedOrg(e, "app-trial", "org-trial", false, 50_000_000)

	id := uuid.Must(uuid.NewV7())
	s.Require().NoError(e.Reserve(trial, id, 10_000_000, time.Minute))
	admitted, err := e.Admit(context.Background(), trial)
	s.Require().NoError(err)
	s.NoError(admitted.Spend, "unsettled reservation does not trip the breaker")

	// Settle twice under the same usage id: only counted once ($6 < $10).
	e.Settle(trial, id, 6_000_000)
	e.Settle(trial, id, 6_000_000)
	admitted, err = e.Admit(context.Background(), trial)
	s.Require().NoError(err)
	s.NoError(admitted.Spend, "duplicate settle is not double-counted")

	// A second distinct usage id of $4 crosses the $10 cap.
	e.Settle(trial, uuid.Must(uuid.NewV7()), 4_000_000)
	admitted, err = e.Admit(context.Background(), trial)
	s.Require().NoError(err)
	s.ErrorIs(admitted.Spend, ErrSystemLimit)
}

func (s *UnfundedSuite) TestUTCHourRolloverResetsHourlyCounter() {
	e := s.newEnforcer(config.LimitsEnforce, 10_000_000, 0, nil)
	trial := s.seedOrg(e, "app-trial", "org-trial", false, 50_000_000)

	e.Settle(trial, uuid.Must(uuid.NewV7()), 10_000_000)
	admitted, err := e.Admit(context.Background(), trial)
	s.Require().NoError(err)
	s.Require().ErrorIs(admitted.Spend, ErrSystemLimit)

	s.clock = s.clock.Add(time.Hour)
	admitted, err = e.Admit(context.Background(), trial)
	s.Require().NoError(err)
	s.NoError(admitted.Spend)
}

func (s *UnfundedSuite) TestShadowModeCountsAndLogsWithoutRefusing() {
	var logs bytes.Buffer
	logger := slog.New(slog.NewTextHandler(&logs, nil))
	e := s.newEnforcer(config.LimitsShadow, 10_000_000, 0, logger)
	trial := s.seedOrg(e, "app-trial", "org-trial", false, 50_000_000)

	beforeWould := testutil.ToFloat64(wouldRefuse.WithLabelValues(reasonUnfundedHourly))
	beforeRefused := testutil.ToFloat64(unfundedCircuitBreakerRefusals.WithLabelValues("hourly"))

	e.Settle(trial, uuid.Must(uuid.NewV7()), 10_000_000)

	admitted, err := e.Admit(context.Background(), trial)
	s.Require().NoError(err)
	s.NoError(admitted.Spend)
	s.NoError(e.Reserve(trial, uuid.Must(uuid.NewV7()), 1_000_000, time.Minute))
	s.Equal(beforeWould+2, testutil.ToFloat64(wouldRefuse.WithLabelValues(reasonUnfundedHourly)))
	s.Equal(beforeRefused, testutil.ToFloat64(unfundedCircuitBreakerRefusals.WithLabelValues("hourly")))
	s.Contains(logs.String(), "would refuse")
	s.Contains(logs.String(), reasonUnfundedHourly)
}

func (s *UnfundedSuite) TestLimitsOffDisablesTheUnfundedCircuitBreaker() {
	e := s.newEnforcer(config.LimitsOff, 1_000_000, 1_000_000, nil)
	trial := s.seedOrg(e, "app-trial", "org-trial", false, 50_000_000)

	e.Settle(trial, uuid.Must(uuid.NewV7()), 50_000_000)

	admitted, err := e.Admit(context.Background(), trial)
	s.Require().NoError(err)
	s.NoError(admitted.Spend)
}

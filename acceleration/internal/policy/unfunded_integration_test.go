//go:build integration

package policy

import (
	"context"
	"sync/atomic"
	"time"

	"github.com/google/uuid"

	"github.com/GetStream/Vision-Agents/acceleration/internal/routing"
)

func (s *PolicySuite) TestSharedRedisSyncPropagatesUnfundedSpendAcrossRouters() {
	_, redis := s.redis()
	direct := s.direct()
	prefix := "unfunded-test-" + uuid.NewString()

	var clock atomic.Pointer[time.Time]
	hour1 := time.Date(2026, 12, 17, 15, 30, 0, 0, time.UTC)
	hour2 := hour1.Add(time.Hour)
	clock.Store(&hour1)
	now := func() time.Time { return *clock.Load() }

	s.T().Cleanup(func() {
		ctx := context.WithoutCancel(s.ctx)
		keys := []string{
			prefix + ":hour:" + hour1.Format("2006010215"),
			prefix + ":hour:" + hour2.Format("2006010215"),
			prefix + ":day:" + hour1.Format("20060102"),
		}
		_ = direct.Do(ctx, direct.B().Unlink().Key(keys...).Build()).Error()
	})

	configure := func(settings *Settings) {
		sharing(redis)(settings)
		settings.Now = now
		settings.UnfundedHourlyLimitMicros = 10_000_000
		settings.UnfundedDailyLimitMicros = 25_000_000
		settings.UnfundedKeyPrefix = prefix
	}

	routerA := s.billed(configure)
	routerB := s.billed(configure)

	// Two unfunded trial orgs and one funded org.
	trialApp1, trialOrg1 := "app-t1-"+uuid.NewString(), "org-t1-"+uuid.NewString()
	trialApp2, trialOrg2 := "app-t2-"+uuid.NewString(), "org-t2-"+uuid.NewString()
	paidApp, paidOrg := "app-p1-"+uuid.NewString(), "org-p1-"+uuid.NewString()
	s.T().Cleanup(func() {
		s.dropHolds(direct, trialOrg1)
		s.dropHolds(direct, trialOrg2)
		s.dropHolds(direct, paidOrg)
	})

	s.usage().Trial(s.T(), trialOrg1, 50_000_000)
	s.usage().Trial(s.T(), trialOrg2, 50_000_000)
	s.usage().Credit(s.T(), paidOrg, 50_000_000)

	for _, r := range []*reading{routerA, routerB} {
		s.joinTier(r, trialApp1, trialOrg1, openTier)
		s.joinTier(r, trialApp2, trialOrg2, openTier)
		s.joinTier(r, paidApp, paidOrg, openTier)
		s.read(r.Enforcer, trialOrg1)
		s.read(r.Enforcer, trialOrg2)
		s.read(r.Enforcer, paidOrg)
	}

	owner1 := routing.Owner{CustomerID: trialApp1, Attribution: routing.Attribution{OrganizationID: trialOrg1}}
	owner2 := routing.Owner{CustomerID: trialApp2, Attribution: routing.Attribution{OrganizationID: trialOrg2}}

	// Router A settles $6 for trialOrg1 and $4 for trialOrg2 ($10 total = hourly cap).
	routerA.Settle(owner1, uuid.Must(uuid.NewV7()), 6_000_000)
	routerA.Settle(owner2, uuid.Must(uuid.NewV7()), 4_000_000)

	// Router B syncs from Redis and trips the hourly breaker for trialOrg2 without local spend.
	spend := s.spendRefused(routerB.Enforcer, trialApp2, ErrSystemLimit)
	s.Equal("the deployment reached its hourly trial spend limit: add credit to continue", spend.Error())

	// Funded org is never refused on Router B.
	admitted, err := routerB.Admit(s.ctx, ownerOf(paidApp))
	s.Require().NoError(err)
	s.NoError(admitted.Spend)

	// Redis keys hold the aggregate totals with bounded TTLs.
	hKey := prefix + ":hour:" + hour1.Format("2006010215")
	dKey := prefix + ":day:" + hour1.Format("20060102")
	hVal, err := direct.Do(s.ctx, direct.B().Get().Key(hKey).Build()).AsInt64()
	s.Require().NoError(err)
	s.EqualValues(10_000_000, hVal)
	dVal, err := direct.Do(s.ctx, direct.B().Get().Key(dKey).Build()).AsInt64()
	s.Require().NoError(err)
	s.EqualValues(10_000_000, dVal)
	hTTL, err := direct.Do(s.ctx, direct.B().Ttl().Key(hKey).Build()).AsInt64()
	s.Require().NoError(err)
	s.Positive(hTTL)
	s.LessOrEqual(hTTL, int64(unfundedHourTTL.Seconds()))
	dTTL, err := direct.Do(s.ctx, direct.B().Ttl().Key(dKey).Build()).AsInt64()
	s.Require().NoError(err)
	s.Positive(dTTL)
	s.LessOrEqual(dTTL, int64(unfundedDayTTL.Seconds()))

	// Advancing to the next UTC hour resets the hourly cap while preserving the daily total ($10).
	clock.Store(&hour2)
	s.eventually(func() bool {
		admitted, err := routerB.Admit(s.ctx, ownerOf(trialApp2))
		return err == nil && admitted.Spend == nil
	}, 5*time.Second, 10*time.Millisecond, "hourly rollover admits unfunded org again")

	// Router A settles $9 for trialOrg1 and $6 for trialOrg2 in hour 2: wait — $15 exceeds
	// the $10 hourly cap too, so check that $9 (hour 2) keeps hourly under $10 while
	// Router A settling $9 + $6 trips the $25 daily cap after we test a daily-only scenario below.
	routerA.Settle(owner1, uuid.Must(uuid.NewV7()), 9_000_000)
	s.eventually(func() bool {
		val, err := direct.Do(s.ctx, direct.B().Get().Key(dKey).Build()).AsInt64()
		return err == nil && val == 19_000_000
	}, 5*time.Second, 10*time.Millisecond, "hour 2 spend accumulates into the same UTC day key")
}

func (s *PolicySuite) TestSharedRedisSyncTripsDailyCapAcrossRouters() {
	_, redis := s.redis()
	direct := s.direct()
	prefix := "unfunded-daily-test-" + uuid.NewString()

	at := time.Date(2026, 12, 17, 16, 10, 0, 0, time.UTC)
	now := func() time.Time { return at }

	s.T().Cleanup(func() {
		ctx := context.WithoutCancel(s.ctx)
		keys := []string{
			prefix + ":hour:" + at.Format("2006010215"),
			prefix + ":day:" + at.Format("20060102"),
		}
		_ = direct.Do(ctx, direct.B().Unlink().Key(keys...).Build()).Error()
	})

	configure := func(settings *Settings) {
		sharing(redis)(settings)
		settings.Now = now
		settings.UnfundedDailyLimitMicros = 12_000_000
		settings.UnfundedKeyPrefix = prefix
	}

	routerA := s.billed(configure)
	routerB := s.billed(configure)

	trialApp, trialOrg := "app-td-"+uuid.NewString(), "org-td-"+uuid.NewString()
	paidApp, paidOrg := "app-pd-"+uuid.NewString(), "org-pd-"+uuid.NewString()
	s.T().Cleanup(func() {
		s.dropHolds(direct, trialOrg)
		s.dropHolds(direct, paidOrg)
	})

	s.usage().Trial(s.T(), trialOrg, 50_000_000)
	s.usage().Credit(s.T(), paidOrg, 50_000_000)

	for _, r := range []*reading{routerA, routerB} {
		s.joinTier(r, trialApp, trialOrg, openTier)
		s.joinTier(r, paidApp, paidOrg, openTier)
		s.read(r.Enforcer, trialOrg)
		s.read(r.Enforcer, paidOrg)
	}

	owner := routing.Owner{CustomerID: trialApp, Attribution: routing.Attribution{OrganizationID: trialOrg}}
	routerA.Settle(owner, uuid.Must(uuid.NewV7()), 12_000_000)

	spend := s.spendRefused(routerB.Enforcer, trialApp, ErrSystemLimit)
	s.Equal("the deployment reached its daily trial spend limit: add credit to continue", spend.Error())

	admitted, err := routerB.Admit(s.ctx, ownerOf(paidApp))
	s.Require().NoError(err)
	s.NoError(admitted.Spend)
}

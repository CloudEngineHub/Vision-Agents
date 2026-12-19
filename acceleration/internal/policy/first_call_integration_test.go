//go:build integration

package policy

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/google/uuid"
	"github.com/prometheus/client_golang/prometheus/testutil"
	"github.com/uptrace/bun"

	"github.com/GetStream/Vision-Agents/acceleration/internal/routing"
	"github.com/GetStream/Vision-Agents/acceleration/internal/store"
	"github.com/GetStream/Vision-Agents/acceleration/internal/usage"
	"github.com/GetStream/Vision-Agents/acceleration/internal/usage/usagetest"
)

// unjoined writes an organization's tier without telling the enforcer, so the first admission
// is the first the enforcer hears of the organization, as for an API call with no session.
type unjoined struct{}

func (unjoined) Join(context.Context, string, string) {}

// patient is a billed enforcer whose first admission waits as long as a loaded machine needs for
// the first standing to land. The standing lands after the limits, so only a wait for the
// standing itself finds it.
func (s *PolicySuite) patient() *reading {
	enforcer := s.billed(func(settings *Settings) { settings.FirstRead = readTimeout })
	enforcer.front.standingsAfter.Store(int64(300 * time.Millisecond))
	return enforcer
}

// learnTier makes the enforcer learn the fail mode of a tier, as a standing of another
// organization on that tier would. The organization under test is then the first call of a tier
// the enforcer already knows.
func (s *PolicySuite) learnTier(enforcer *reading, tier string, mode usage.FailMode) {
	stamp := uuid.NewString()
	app, org := "learn-app-"+stamp, learnOrg+stamp
	s.registerApp(s.store, app, org)
	s.joinTier(enforcer, app, org, tier)
	s.eventually(func() bool {
		_, _ = enforcer.Admit(s.ctx, ownerOf(app))
		enforcer.money.mu.Lock()
		defer enforcer.money.mu.Unlock()
		return enforcer.money.failModes[tier] == mode
	}, 5*time.Second, 20*time.Millisecond, "the tier's fail mode is learned")
}

func (s *PolicySuite) TestAnUnfundedAccountsFirstCallCannotReservePastItsBalance() {
	s.usage().Trial(s.T(), s.org, 5_000_000)
	enforcer := s.patient()
	s.joinTier(unjoined{}, s.app, s.org, openTier)

	s.Require().NoError(s.admit(enforcer.Enforcer, s.app).Spend)
	err := enforcer.Reserve(s.owner(), newID(), 6_000_000, time.Minute)

	s.Require().ErrorIs(err, ErrNoCredits, "the first estimate larger than the trial balance is refused")
	s.Equal(errNoBalance.Error(), err.Error())
	s.Zero(pending(enforcer.Enforcer, s.org), "a refusal holds nothing")
	s.NoError(enforcer.Reserve(s.owner(), newID(), 5_000_000, time.Minute), "an estimate equal to the balance is admitted")
}

func (s *PolicySuite) TestTheFirstCallIsHeldToTheTiersPerRequestCap() {
	tierName := "tier-" + s.org
	s.usage().SetTier(s.T(), usage.Tier{
		Name: tierName, FailMode: usage.FailOpen, Limits: usage.Limits{MaxRequestCostMicros: new(int64(500_000))},
	})
	s.usage().Credit(s.T(), s.org, 10_000_000)
	enforcer := s.patient()
	s.joinTier(unjoined{}, s.app, s.org, tierName)

	s.Require().NoError(s.admit(enforcer.Enforcer, s.app).Spend)
	err := enforcer.Reserve(s.owner(), newID(), 500_001, time.Minute)

	s.Require().ErrorIs(err, ErrSystemLimit)
	s.Contains(err.Error(), "exceeds the tier's per-request limit of $0.50")
}

func (s *PolicySuite) TestTheTiersModelListAppliesToTheFirstCall() {
	tierName := "tier-" + s.org
	s.usage().SetTier(s.T(), usage.Tier{
		Name: tierName, FailMode: usage.FailOpen, Limits: usage.Limits{AllowedModels: []string{"openai/gpt-5-mini"}},
	})
	s.usage().Credit(s.T(), s.org, 10_000_000)
	enforcer := s.patient()
	s.joinTier(unjoined{}, s.app, s.org, tierName)

	admitted := s.admit(enforcer.Enforcer, s.app)

	s.Equal([]string{"openai/gpt-5-mini"}, admitted.Models)
	_, err := admitted.Allowed([]routing.ProviderConfig{{Provider: "anthropic", Model: "claude-opus-5"}})
	s.ErrorIs(err, routing.ErrModelNotAllowed)
}

// A funded organization's first call is admitted as it was before the first read was waited for.
func (s *PolicySuite) TestAFundedAccountsFirstCallIsAdmittedOnTheStandingItWaitedFor() {
	s.usage().Credit(s.T(), s.org, 10_000_000)
	enforcer := s.patient()
	s.joinTier(unjoined{}, s.app, s.org, closedTier)

	started := time.Now()
	s.NoError(s.admit(enforcer.Enforcer, s.app).Spend)
	s.Less(time.Since(started), readTimeout/2, "the wait ends when the standing lands, not at FirstRead")
	s.NoError(enforcer.Reserve(s.owner(), newID(), 2_000_000, time.Minute))
	s.EqualValues(8_000_000, available(enforcer.Enforcer, s.org), "the standing landed before the admission answered")
}

// A usage service that accepts connections and never answers costs the first call FirstRead,
// once. The next call is answered at once, and when the service answers again, the standing
// admits. FirstRead bounds the wait for the limits and the standing together. The test sets it
// below the 5 s a read may take, so a wait for the whole read fails the test.
func (s *PolicySuite) TestAFirstCallWaitsAtMostFirstReadForAStandingThatDoesNotLand() {
	const firstRead = 500 * time.Millisecond
	s.usage().Credit(s.T(), s.org, 10_000_000)
	enforcer := s.billed(func(settings *Settings) { settings.MaxStale, settings.FirstRead = time.Minute, firstRead })
	s.learnTier(enforcer, closedTier, usage.FailClosed)
	enforcer.front.stalled.Store(true)
	defer enforcer.front.stalled.Store(false)
	s.joinTier(unjoined{}, s.app, s.org, closedTier)

	started := time.Now()
	spend := s.admit(enforcer.Enforcer, s.app).Spend
	waited := time.Since(started)

	s.GreaterOrEqual(waited, firstRead, "it waited for the first read")
	s.Less(waited, firstRead+300*time.Millisecond, "for FirstRead in all, not for the read")
	s.Require().ErrorIs(spend, ErrNoCredits)
	s.Equal(errUnreadable.Error(), spend.Error(), "a closed tier refuses at once, not after MaxStale")
	s.True(Transient(spend), "it passes once the standing can be read")

	started = time.Now()
	s.ErrorIs(s.admit(enforcer.Enforcer, s.app).Spend, ErrNoCredits)
	s.Less(time.Since(started), firstRead, "the next does not wait on the read under way")

	enforcer.front.stalled.Store(false)
	s.eventually(func() bool { return s.admit(enforcer.Enforcer, s.app).Spend == nil }, 5*time.Second, 10*time.Millisecond,
		"admitted once the standing lands")
}

// Until a standing names a tier, a router that cannot read the tier list does not know that tier's
// fail mode. A first call whose read misses the wait is then admitted for up to MaxStale, because
// the tier may fail open.
func (s *PolicySuite) TestAFirstCallOfATierNotLearnedYetIsAdmittedWhenItsReadDoesNotLand() {
	for _, tier := range []string{closedTier, openTier} {
		s.Run(tier, func() {
			stamp := uuid.NewString()
			app, org := "cold-app-"+stamp, "cold-org-"+stamp
			s.registerApp(s.store, app, org)
			enforcer := s.untiered(func(settings *Settings) { settings.MaxStale, settings.FirstRead = time.Minute, 100*time.Millisecond })
			enforcer.front.stalled.Store(true)
			defer enforcer.front.stalled.Store(false)
			s.joinTier(unjoined{}, app, org, tier)

			s.NoError(s.admit(enforcer.Enforcer, app).Spend, "as on base, unread for less than MaxStale")
			s.NoError(s.admit(enforcer.Enforcer, app).Spend, "the next call too")
			s.NoError(enforcer.Reserve(ownerOf(app), newID(), 1_000_000, time.Minute))
		})
	}
}

// A tier whose fail mode is known to be open admits a first call whose read does not land, as a
// closed one refuses it (TestAFirstCallWaitsAtMostFirstReadForAStandingThatDoesNotLand).
func (s *PolicySuite) TestAFirstCallOfAKnownOpenTierIsAdmittedWhenItsReadDoesNotLand() {
	enforcer := s.billed(func(settings *Settings) { settings.MaxStale, settings.FirstRead = time.Minute, 100*time.Millisecond })
	s.learnTier(enforcer, openTier, usage.FailOpen)
	enforcer.front.stalled.Store(true)
	defer enforcer.front.stalled.Store(false)
	s.joinTier(unjoined{}, s.app, s.org, openTier)

	s.NoError(s.admit(enforcer.Enforcer, s.app).Spend)
	s.NoError(enforcer.Reserve(s.owner(), newID(), 1_000_000, time.Minute))
}

// The router reads every tier's fail mode when it starts. A first call whose read does not land in
// time then follows its tier at once, as for a tier a standing already told the router about.
func (s *PolicySuite) TestAFirstCallOfAClosedTierIsRefusedAtOnceRightAfterStart() {
	enforcer := s.listedOnce()

	spend := s.coldFirstCall(enforcer, closedTier)

	s.Require().ErrorIs(spend, ErrNoCredits)
	s.Equal(errUnreadable.Error(), spend.Error())
}

func (s *PolicySuite) TestAFirstCallOfAnOpenTierIsAdmittedRightAfterStart() {
	enforcer := s.listedOnce()

	s.NoError(s.coldFirstCall(enforcer, openTier))
}

// A standing never names a tier for an organization with no tier, so only the tier list gives its
// fail mode. That is the default tier's, and it fails closed when there is no default row.
func (s *PolicySuite) TestAFirstCallWithNoTierFollowsTheDefaultTierRightAfterStart() {
	enforcer := s.listedOnce()

	spend := s.coldFirstCall(enforcer, "")

	s.Require().ErrorIs(spend, ErrNoCredits)
	s.Equal(errUnreadable.Error(), spend.Error())
}

func (s *PolicySuite) TestAFirstCallOfATierWithNoRowFollowsTheDefaultTierRightAfterStart() {
	enforcer := s.listedOnce()

	spend := s.coldFirstCall(enforcer, rowlessTier)

	s.Require().ErrorIs(spend, ErrNoCredits)
	s.Equal(errUnreadable.Error(), spend.Error())
}

// A router that has read the tier list but not yet the organization's own tier does not know which
// row answers for it. A first call whose read misses the wait is then admitted for up to MaxStale,
// as on a router with no tier list, since its tier may fail open. Here every slot of first
// standings is busy, so nothing reads the organization's tier.
func (s *PolicySuite) TestAFirstCallWhoseTierIsNotReadYetIsAdmittedWhenEverySlotIsBusy() {
	enforcer, hold := s.hung(func(settings *Settings) { settings.MaxStale, settings.FirstRead = time.Minute, 100*time.Millisecond })
	s.tiersRead(enforcer, 5*time.Second)
	s.hangStandingSlots(enforcer, hold, cap(enforcer.money.standingSlots))
	s.joinTier(unjoined{}, s.app, s.org, openTier)

	spend := s.admit(enforcer.Enforcer, s.app).Spend

	_, read := enforcer.knownTier(s.org)
	s.Require().False(read, "the organization's tier is not read yet")
	s.NoError(spend)
}

// A first call whose read of the organization's tier fails is admitted for up to MaxStale too: a
// tier that could not be read is not the same as no tier.
func (s *PolicySuite) TestAFirstCallWhoseTierCannotBeReadIsAdmittedWhenItsReadDoesNotLand() {
	own, err := store.Open(s.dsn)
	s.Require().NoError(err)
	s.T().Cleanup(func() { s.Require().NoError(own.Close()) })
	failing := &tierFail{prefix: unreadableOrg}
	own.GlobalDB().AddQueryHook(failing)
	enforcer := s.billedOn(own, func(settings *Settings) { settings.MaxStale, settings.FirstRead = time.Minute, 100*time.Millisecond })
	s.tiersRead(enforcer, 5*time.Second)
	stamp := uuid.NewString()
	app, org := "unreadable-app-"+stamp, unreadableOrg+stamp
	s.joinTier(unjoined{}, app, org, openTier)
	enforcer.front.stalled.Store(true)
	defer enforcer.front.stalled.Store(false)

	spend := s.admit(enforcer.Enforcer, app).Spend

	s.Require().Positive(failing.failed.Load(), "the organization's tier read failed")
	s.NoError(spend)
}

// A default row that fails open applies to an organization with no tier.
func (s *PolicySuite) TestAnOpenDefaultRowAdmitsAFirstCallWithNoTier() {
	_, enforcer := s.ownDefaultRow(usage.FailOpen, usage.Tier{Name: closedTier, FailMode: usage.FailClosed})

	s.NoError(s.coldFirstCall(enforcer, ""))
}

// A default row that fails open applies to a tier with no row.
func (s *PolicySuite) TestAnOpenDefaultRowAdmitsAFirstCallOfATierWithNoRow() {
	_, enforcer := s.ownDefaultRow(usage.FailOpen, usage.Tier{Name: closedTier, FailMode: usage.FailClosed})

	s.NoError(s.coldFirstCall(enforcer, rowlessTier))
}

// A tier with its own row keeps its own fail mode beside an open default row.
func (s *PolicySuite) TestAnOpenDefaultRowLeavesAClosedTierWithARowClosed() {
	_, enforcer := s.ownDefaultRow(usage.FailOpen, usage.Tier{Name: closedTier, FailMode: usage.FailClosed})

	s.ErrorIs(s.coldFirstCall(enforcer, closedTier), ErrNoCredits)
}

// A router whose first read of the tiers fails reads them again on a later tick.
func (s *PolicySuite) TestTheTiersAreReadAgainAfterAFailedRead() {
	enforcer := s.untiered(func(settings *Settings) {
		settings.MaxStale, settings.FirstRead, settings.Fresh = time.Minute, 100*time.Millisecond, 100*time.Millisecond
	})
	s.eventually(func() bool { return strings.Contains(enforcer.logs.String(), tiersReadFailed) },
		5*time.Second, 5*time.Millisecond, "the first read fails")
	s.NoError(s.coldFirstCall(enforcer, closedTier), "as on base while no tier is known")

	enforcer.front.tiersGone.Store(false)

	s.tiersRead(enforcer, 5*time.Second)
	s.ErrorIs(s.coldFirstCall(enforcer, closedTier), ErrNoCredits)
}

// tiersReadFailed starts the log line of a failed tier read.
const tiersReadFailed = "could not read the tiers"

// A usage service without the tier route fails the tier read every Fresh; a failed read of
// standings is still logged beside it.
func (s *PolicySuite) TestAFailedStandingsReadIsLoggedWhileTheTierReadFails() {
	enforcer := s.untiered(func(settings *Settings) {
		settings.MaxStale, settings.FirstRead, settings.Fresh = time.Minute, 50*time.Millisecond, 50*time.Millisecond
	})
	enforcer.front.standingsDown.Store(true)
	s.eventually(func() bool { return strings.Contains(enforcer.logs.String(), tiersReadFailed) },
		5*time.Second, 5*time.Millisecond, "the tier read fails and is logged")
	s.joinTier(unjoined{}, s.app, s.org, openTier)

	s.admit(enforcer.Enforcer, s.app)

	s.eventually(func() bool {
		return strings.Contains(enforcer.logs.String(), "could not read organizations' standings")
	},
		5*time.Second, 5*time.Millisecond, "the standings read fails and is logged")
}

// A tier read that fails every Fresh is logged once a minute, not every Fresh.
func (s *PolicySuite) TestAFailingTierReadIsLoggedOnceAMinute() {
	enforcer := s.untiered(func(settings *Settings) { settings.Fresh = 20 * time.Millisecond })
	s.eventually(func() bool { return enforcer.front.tiers.Load() >= 5 }, 5*time.Second, 5*time.Millisecond,
		"the tier read has failed five times")

	s.Equal(1, strings.Count(enforcer.logs.String(), tiersReadFailed))
}

// Every failed tier read is counted, though the log line comes once a minute.
func (s *PolicySuite) TestEveryFailedTierReadIsCounted() {
	before := testutil.ToFloat64(refreshErrors)
	enforcer := s.untiered(func(settings *Settings) { settings.Fresh = 20 * time.Millisecond })
	s.eventually(func() bool { return enforcer.front.tiers.Load() >= 5 }, 5*time.Second, 5*time.Millisecond,
		"the tier read has failed five times")
	reads := enforcer.front.tiers.Load()

	s.GreaterOrEqual(testutil.ToFloat64(refreshErrors)-before, float64(reads-1))
}

// A standings read that fails on several Freshes in a row logs one line, not one per failure.
func (s *PolicySuite) TestRepeatedFailingStandingsReadsLogOneLineNotOnePerFailure() {
	enforcer := s.untiered(func(settings *Settings) { settings.Fresh = 20 * time.Millisecond })
	enforcer.front.standingsDown.Store(true)
	s.admit(enforcer.Enforcer, s.app)
	s.eventually(func() bool { return enforcer.front.standings.Load() >= 5 }, 5*time.Second, 5*time.Millisecond,
		"the standings read has failed five times")
	time.Sleep(100 * time.Millisecond)

	s.Equal(1, strings.Count(enforcer.logs.String(), "could not read organizations' standings"))
}

// A read of the tiers that the usage service never answers is given up after readTimeout, five
// seconds, so a later tick reads them.
func (s *PolicySuite) TestATierReadThatIsNeverAnsweredIsGivenUpAndReadAgain() {
	service := s.usage()
	f := s.front(service)
	never := make(chan struct{})
	f.tiersHold.Store(&never)
	enforcer := s.billedThrough(f, service, s.store, func(settings *Settings) { settings.Fresh = 100 * time.Millisecond })
	s.eventually(func() bool { return f.tiersHeld.Load() == 1 }, 5*time.Second, time.Millisecond, "the first read is held")

	s.tiersRead(enforcer, 10*time.Second)
}

// The tier list is read again every Fresh. With Fresh at 50 ms, a read every 500 ms (ten times
// Fresh) makes only three reads in 1.2 s, so the test fails. A read every two to four times Fresh
// still makes six, so the test does not catch that.
func (s *PolicySuite) TestTheTiersAreReadAgainEveryFresh() {
	enforcer := s.billed(func(settings *Settings) { settings.Fresh = 50 * time.Millisecond })

	s.eventually(func() bool { return enforcer.front.tiers.Load() >= 6 }, 1200*time.Millisecond, 5*time.Millisecond,
		"six reads of the tier list within 1.2 s")
}

// A tier changed after the router started has the fail mode of the newest read.
func (s *PolicySuite) TestATierChangedAfterStartFollowsTheNewerRead() {
	tier := s.ownTier(usage.FailClosed)
	enforcer := s.billed(func(settings *Settings) {
		settings.MaxStale, settings.FirstRead, settings.Fresh = time.Minute, 100*time.Millisecond, 100*time.Millisecond
	})
	s.tiersRead(enforcer, 5*time.Second)
	s.ErrorIs(s.coldFirstCall(enforcer, tier), ErrNoCredits)

	s.ownTier(usage.FailOpen)

	s.eventually(func() bool { return s.coldFirstCall(enforcer, tier) == nil }, 5*time.Second, 20*time.Millisecond,
		"admitted once a later read finds the tier open")
}

// A tier deleted after the router started follows the default tier, which fails closed in these
// tests.
func (s *PolicySuite) TestATierDeletedAfterStartFollowsTheDefaultTier() {
	tier := s.ownTier(usage.FailOpen)
	enforcer := s.billed(func(settings *Settings) {
		settings.MaxStale, settings.FirstRead, settings.Fresh = time.Minute, 100*time.Millisecond, 100*time.Millisecond
	})
	// No standing lands, so only the tier list can tell the router that the tier is gone.
	enforcer.front.standingsDown.Store(true)
	s.tiersRead(enforcer, 5*time.Second)
	s.NoError(s.coldFirstCall(enforcer, tier))

	s.deleteTier(s.usage(), tier)

	s.eventually(func() bool { return errors.Is(s.coldFirstCall(enforcer, tier), ErrNoCredits) }, 5*time.Second, 20*time.Millisecond,
		"refused once a later read finds no row for the tier")
}

// A standing that lands after the tier list was read overrides the list's fail mode for its tier.
func (s *PolicySuite) TestAStandingThatLandsAfterTheTiersWereReadOverridesThem() {
	tier := s.ownTier(usage.FailOpen)
	enforcer := s.listedOnce()

	s.ownTier(usage.FailClosed)
	s.learnTier(enforcer, tier, usage.FailClosed)

	s.ErrorIs(s.coldFirstCall(enforcer, tier), ErrNoCredits)
}

// A standing that lands while the tier list is being read is newer than the list, as when an
// operator closes the tier meanwhile. Its fail mode stays when the list lands.
func (s *PolicySuite) TestAStandingThatLandsWhileTheTiersAreReadKeepsItsFailMode() {
	tier := s.ownTier(usage.FailOpen)
	enforcer := s.listedOnce()
	land := s.readTiersHeld(enforcer)

	s.ownTier(usage.FailClosed)
	s.learnTier(enforcer, tier, usage.FailClosed)
	land()

	s.ErrorIs(s.coldFirstCall(enforcer, tier), ErrNoCredits)
}

// A standing asked for before the tier list was read, but answered after it, is newer than the
// list too: what counts is when the standing landed.
func (s *PolicySuite) TestAStandingAnsweredAfterTheTiersWereReadKeepsItsFailMode() {
	tier := s.ownTier(usage.FailOpen)
	enforcer := s.listedOnce()
	gate := newStandingsGate(1)
	gate.openRest()
	enforcer.front.standingsGate.Store(gate)
	defer gate.openFirst()
	org := learnOrg + uuid.NewString()
	s.joinTier(unjoined{}, "", org, tier)
	enforcer.money.want(org)
	s.eventually(func() bool { return gate.holdingFirst.Load() == 1 }, 5*time.Second, time.Millisecond, "the standing is asked for")
	land := s.readTiersHeld(enforcer)

	s.ownTier(usage.FailClosed)
	gate.openFirst()
	s.eventually(func() bool {
		enforcer.money.mu.Lock()
		defer enforcer.money.mu.Unlock()
		return enforcer.money.failModes[tier] == usage.FailClosed
	}, 5*time.Second, 5*time.Millisecond, "the standing lands")
	land()

	s.ErrorIs(s.coldFirstCall(enforcer, tier), ErrNoCredits)
}

// A tier list read after a standing landed is the newer, so it replaces the standing's fail mode.
func (s *PolicySuite) TestTheTiersReadAfterAStandingLandedReplaceItsFailMode() {
	tier := s.ownTier(usage.FailOpen)
	enforcer := s.listedOnce()
	s.ownTier(usage.FailClosed)
	s.learnTierOnce(enforcer, tier)

	s.ownTier(usage.FailOpen)
	enforcer.money.tiersPass(s.ctx)

	s.NoError(s.coldFirstCall(enforcer, tier))
}

// A tier deleted after a standing named it follows the default tier once the tiers are read
// again, which fails closed in these tests.
func (s *PolicySuite) TestATierDeletedAfterAStandingNamedItFollowsTheDefaultTier() {
	tier := s.ownTier(usage.FailOpen)
	enforcer := s.listedOnce()
	s.learnTierOnce(enforcer, tier)

	s.deleteTier(s.usage(), tier)
	enforcer.money.tiersPass(s.ctx)

	s.ErrorIs(s.coldFirstCall(enforcer, tier), ErrNoCredits)
}

// An organization with no tier follows the default tier. A standing of the default tier that lands
// after the tier list was read counts for it, as for an organization on the default tier.
func (s *PolicySuite) TestADefaultTierStandingThatLandsAfterTheTiersWereReadCountsForNoTier() {
	service, enforcer := s.ownDefaultRow(usage.FailOpen)

	service.SetTier(s.T(), usage.Tier{Name: usage.DefaultTier, FailMode: usage.FailClosed})
	s.learnTier(enforcer, usage.DefaultTier, usage.FailClosed)

	s.refusedWithNoTierAndOnTheDefaultTier(enforcer)
}

// A standing of the default tier that lands while the tier list is read is newer than the list, so
// it counts for an organization with no tier too.
func (s *PolicySuite) TestADefaultTierStandingThatLandsWhileTheTiersAreReadCountsForNoTier() {
	service, enforcer := s.ownDefaultRow(usage.FailOpen)
	land := s.readTiersHeld(enforcer)

	service.SetTier(s.T(), usage.Tier{Name: usage.DefaultTier, FailMode: usage.FailClosed})
	s.learnTier(enforcer, usage.DefaultTier, usage.FailClosed)
	land()

	s.refusedWithNoTierAndOnTheDefaultTier(enforcer)
}

// A tier list read after a standing of the default tier landed is the newer, so its default row
// counts for an organization with no tier and for one on the default tier.
func (s *PolicySuite) TestTheTiersReadAfterADefaultTierStandingLandedCountForNoTier() {
	service, enforcer := s.ownDefaultRow(usage.FailOpen)
	s.learnTierOnce(enforcer, usage.DefaultTier)

	service.SetTier(s.T(), usage.Tier{Name: usage.DefaultTier, FailMode: usage.FailClosed})
	enforcer.money.tiersPass(s.ctx)

	s.refusedWithNoTierAndOnTheDefaultTier(enforcer)
}

// A standing of a tier with no row carries the default row, so a standing of it that lands after
// one of the default tier counts for an organization with no tier.
func (s *PolicySuite) TestAStandingOfATierWithNoRowThatLandsAfterADefaultTierStandingCountsForNoTier() {
	service, enforcer := s.ownDefaultRow(usage.FailClosed)
	s.forget(enforcer, s.learnTierOnce(enforcer, usage.DefaultTier))

	service.SetTier(s.T(), usage.Tier{Name: usage.DefaultTier, FailMode: usage.FailOpen})
	s.learnTierOnce(enforcer, rowlessTier)

	s.NoError(s.coldFirstCall(enforcer, ""))
}

// A standing of a tier with no row that lands while the tier list is read is newer than the list,
// so it counts for an organization with no tier.
func (s *PolicySuite) TestAStandingOfATierWithNoRowThatLandsWhileTheTiersAreReadCountsForNoTier() {
	service, enforcer := s.ownDefaultRow(usage.FailOpen)
	land := s.readTiersHeld(enforcer)

	service.SetTier(s.T(), usage.Tier{Name: usage.DefaultTier, FailMode: usage.FailClosed})
	s.learnTierOnce(enforcer, rowlessTier)
	land()

	s.ErrorIs(s.coldFirstCall(enforcer, ""), ErrNoCredits)
}

// A tier with a row of its own keeps its fail mode under its own name, so its standing leaves the
// default tier's alone.
func (s *PolicySuite) TestAStandingOfATierWithItsOwnRowLeavesTheDefaultTiersFailMode() {
	_, enforcer := s.ownDefaultRow(usage.FailClosed, usage.Tier{Name: openTier, FailMode: usage.FailOpen})

	s.learnTierOnce(enforcer, openTier)

	s.ErrorIs(s.coldFirstCall(enforcer, ""), ErrNoCredits)
}

// A tier can lose its row after the tier list was read. A standing of the tier then carries the
// default row, so the tier's mode from the list goes at once: here an open tier whose default row
// fails closed.
func (s *PolicySuite) TestAFirstCallOfATierDeletedAfterTheTiersWereReadFollowsTheDefaultTier() {
	_, enforcer := s.deletedAfterListed()

	s.ErrorIs(s.coldFirstCall(enforcer, openTier), ErrNoCredits)
}

func (s *PolicySuite) TestTheAdmissionOfAnAccountNeverReadOnATierDeletedAfterTheTiersWereReadIsRefused() {
	_, enforcer := s.deletedAfterListed(maxStale(300 * time.Millisecond))
	s.downOnTier(enforcer, openTier)

	s.refusedAdmission(s.unreadAdmission(enforcer))
}

func (s *PolicySuite) TestTheLimitsOfAnAccountNeverReadOnATierDeletedAfterTheTiersWereReadAreRefused() {
	s.limitApp()
	_, enforcer := s.deletedAfterListed()
	s.downOnTier(enforcer, openTier)

	s.EqualError(s.limitedAdmission(enforcer), balanceCannotRead)
}

func (s *PolicySuite) TestASandboxOfAnAccountNeverReadOnATierDeletedAfterTheTiersWereReadIsRefused() {
	_, enforcer := s.deletedAfterListed(maxStale(300 * time.Millisecond))
	s.downOnTier(enforcer, openTier)

	s.refusedSandbox(s.unreadSandbox(enforcer))
}

// A tier list read that started before a standing found the tier without its row is older than
// the standing, so it does not bring back the tier's open mode.
func (s *PolicySuite) TestATierListReadBeforeAStandingFoundTheTierDeletedKeepsItsOpenModeGone() {
	enforcer := s.deletedWhileListRead(usage.FailClosed, usage.Tier{Name: openTier, FailMode: usage.FailOpen})

	s.ErrorIs(s.coldFirstCall(enforcer, openTier), ErrNoCredits)
}

// The same holds for a closed tier whose default row fails open: the tier admits once its closed
// mode is gone.
func (s *PolicySuite) TestATierListReadBeforeAStandingFoundTheTierDeletedKeepsItsClosedModeGone() {
	enforcer := s.deletedWhileListRead(usage.FailOpen, usage.Tier{Name: closedTier, FailMode: usage.FailClosed})

	s.NoError(s.coldFirstCall(enforcer, closedTier))
}

// A tier list read after the tier got its row back is newer than the standing that found it
// gone, so the tier follows its own row again.
func (s *PolicySuite) TestATierThatGetsItsRowBackFollowsItOnceTheTiersAreReadAgain() {
	service, enforcer := s.deletedAfterListed()

	service.SetTier(s.T(), usage.Tier{Name: openTier, FailMode: usage.FailOpen})
	enforcer.money.tiersPass(s.ctx)

	s.NoError(s.coldFirstCall(enforcer, openTier))
}

// deletedAfterListed is an enforcer that read the tier list of a usage service of the test's own,
// whose default row fails closed, while openTier was open. Then the tier lost its row and a
// standing of it landed.
func (s *PolicySuite) deletedAfterListed(change ...func(*Settings)) (*usagetest.Service, *reading) {
	service := s.ownUsage(usage.FailClosed, usage.Tier{Name: openTier, FailMode: usage.FailOpen})
	enforcer := s.listedOn(service, change...)
	s.deleteTier(service, openTier)
	s.learnTierOnce(enforcer, openTier)
	return service, enforcer
}

// deletedWhileListRead is an enforcer whose usage service has a default row failing as mode beside
// tier. A read of the tier list starts, then the tier loses its row and a standing of it lands,
// and only then does the list read land.
func (s *PolicySuite) deletedWhileListRead(mode usage.FailMode, tier usage.Tier) *reading {
	service := s.ownUsage(mode, tier)
	enforcer := s.listedOn(service)
	land := s.readTiersHeld(enforcer)
	s.deleteTier(service, tier.Name)
	s.learnTierOnce(enforcer, tier.Name)
	land()
	return enforcer
}

// deleteTier deletes a tier's row from the usage service.
func (s *PolicySuite) deleteTier(service *usagetest.Service, tier string) {
	s.Equal(http.StatusNoContent, service.Manage(s.T(), http.MethodDelete, "/tiers/"+tier, nil))
}

// refusedWithNoTierAndOnTheDefaultTier checks that a cold first call is refused at once both for an
// organization with no tier and for one on the default tier.
func (s *PolicySuite) refusedWithNoTierAndOnTheDefaultTier(enforcer *reading) {
	s.ErrorIs(s.coldFirstCall(enforcer, ""), ErrNoCredits, "no tier")
	s.ErrorIs(s.coldFirstCall(enforcer, usage.DefaultTier), ErrNoCredits, "the default tier")
}

// ownUsage is a usage service of the test's own, whose default row fails as mode, beside the other
// tiers given.
func (s *PolicySuite) ownUsage(mode usage.FailMode, tiers ...usage.Tier) *usagetest.Service {
	service := usagetest.Start(s.T(), usagetest.Options{
		DSN: usagetest.Database(s.T(), fmt.Sprintf("usage_policy_tiers_%d", s.workerID)), ManageKey: "manage-" + uuid.NewString(),
		Logger: slog.New(slog.DiscardHandler),
	})
	for _, tier := range append([]usage.Tier{{Name: usage.DefaultTier, FailMode: mode}}, tiers...) {
		service.SetTier(s.T(), tier)
	}
	return service
}

// ownDefaultRow is ownUsage and an enforcer that has read its tier list.
func (s *PolicySuite) ownDefaultRow(mode usage.FailMode, tiers ...usage.Tier) (*usagetest.Service, *reading) {
	service := s.ownUsage(mode, tiers...)
	return service, s.listedOn(service)
}

// learnTierOnce makes the enforcer learn the fail mode of a tier from one standing, and holds every
// standings call after it, so no standing of the tier lands later. It waits for the standing
// itself, since the tier list may already give the same fail mode. It returns the organization
// whose standing it was.
func (s *PolicySuite) learnTierOnce(enforcer *reading, tier string) string {
	gate := newStandingsGate(1)
	gate.openFirst()
	enforcer.front.standingsGate.Store(gate)
	s.T().Cleanup(gate.openRest)
	org := learnOrg + uuid.NewString()
	s.joinTier(unjoined{}, "", org, tier)
	enforcer.money.want(org)
	s.eventually(func() bool {
		enforcer.money.mu.Lock()
		defer enforcer.money.mu.Unlock()
		return !enforcer.money.accounts[org].read.IsZero()
	}, 5*time.Second, 5*time.Millisecond, "a standing of the tier lands")
	return org
}

// forget drops an organization's account, so no later pass reads its standing again.
func (s *PolicySuite) forget(enforcer *reading, org string) {
	enforcer.money.mu.Lock()
	defer enforcer.money.mu.Unlock()
	delete(enforcer.money.accounts, org)
}

// listedOnce is a billed enforcer that has read the tier list.
func (s *PolicySuite) listedOnce() *reading {
	return s.listedOn(s.usage())
}

// listedOn is an enforcer reading service that has read its tier list, with settings changed
// after its own. Fresh is one minute so only the read made at start can answer, not a later tick.
func (s *PolicySuite) listedOn(service *usagetest.Service, change ...func(*Settings)) *reading {
	enforcer := s.billedThrough(s.front(service), service, s.store, append([]func(*Settings){func(settings *Settings) {
		settings.MaxStale, settings.FirstRead, settings.Fresh = time.Minute, 100*time.Millisecond, time.Minute
	}}, change...)...)
	s.tiersRead(enforcer, 5*time.Second)
	return enforcer
}

// ownTier sets a tier of the test's own to mode and returns its name.
func (s *PolicySuite) ownTier(mode usage.FailMode) string {
	tier := "tier-" + s.org
	s.usage().SetTier(s.T(), usage.Tier{Name: tier, FailMode: mode})
	return tier
}

// readTiersHeld starts a read of the tier list whose answer, read from the service at once, is
// held until land is called. land returns once the read is applied.
func (s *PolicySuite) readTiersHeld(enforcer *reading) (land func()) {
	hold := make(chan struct{})
	var once sync.Once
	release := func() { once.Do(func() { close(hold) }) }
	s.T().Cleanup(release)
	held := enforcer.front.tiersHeld.Load()
	enforcer.front.tiersHold.Store(&hold)
	applied := make(chan struct{})
	go func() {
		defer close(applied)
		enforcer.money.tiersPass(s.ctx)
	}()
	s.eventually(func() bool { return enforcer.front.tiersHeld.Load() > held }, 5*time.Second, time.Millisecond, "the tier list is read")
	return func() {
		release()
		select {
		case <-applied:
		case <-time.After(2 * readTimeout):
			s.FailNow("the tier list read never returned")
		}
	}
}

// tiersRead waits up to within for the enforcer to read the tier list.
func (s *PolicySuite) tiersRead(enforcer *reading, within time.Duration) {
	s.eventually(func() bool {
		enforcer.money.mu.Lock()
		defer enforcer.money.mu.Unlock()
		return enforcer.money.tiersListed
	}, within, 5*time.Millisecond, "the tiers are read")
}

// coldFirstCall returns the spend result of the first call of a new organization while the usage
// service answers nothing. The organization is on tier, or on no tier when tier is empty.
func (s *PolicySuite) coldFirstCall(enforcer *reading, tier string) error {
	stamp := uuid.NewString()
	app, org := "cold-app-"+stamp, "cold-org-"+stamp
	s.joinTier(unjoined{}, app, org, tier)
	// The router reads the organization's tier first, so the answer does not hang on that read
	// landing within FirstRead on a slow machine.
	enforcer.tier(s.ctx, org)
	enforcer.front.stalled.Store(true)
	defer enforcer.front.stalled.Store(false)
	return s.admit(enforcer.Enforcer, app).Spend
}

// A cold organization on a tier not learned yet is refused once it has gone unread for MaxStale:
// the default tier answers because no tier row is known.
func (s *PolicySuite) TestAFirstCallOfATierNotLearnedYetFollowsTheDefaultOnceUnreadForMaxStale() {
	enforcer := s.untiered(func(settings *Settings) {
		settings.MaxStale, settings.FirstRead = 300*time.Millisecond, 50*time.Millisecond
	})
	enforcer.front.stalled.Store(true)
	defer enforcer.front.stalled.Store(false)
	s.joinTier(unjoined{}, s.app, s.org, openTier)

	s.NoError(s.admit(enforcer.Enforcer, s.app).Spend)
	var spend error
	s.eventually(func() bool {
		spend = s.admit(enforcer.Enforcer, s.app).Spend
		return spend != nil
	}, 5*time.Second, 20*time.Millisecond, "refused once unread for MaxStale")
	s.Equal(errUnreadable.Error(), spend.Error())
}

// Work reserved with no admission before it (a booking after its own read, for example) keeps to
// MaxStale. Once an admission waited in vain for the first standing, a reservation follows the
// tier at once as well.
func (s *PolicySuite) TestAReservationOnAnAccountNeverReadFollowsTheTierOnceAnAdmissionMissedIt() {
	enforcer := s.billed(maxStale(time.Minute))
	s.learnTier(enforcer, closedTier, usage.FailClosed)
	enforcer.front.stalled.Store(true)
	// The front cannot close while a call is stalled, so the test releases it.
	defer enforcer.front.stalled.Store(false)
	s.joinTier(unjoined{}, s.app, s.org, closedTier)

	s.NoError(enforcer.Reserve(s.owner(), newID(), 1_000_000, time.Minute), "unread for less than MaxStale")
	s.ErrorIs(s.admit(enforcer.Enforcer, s.app).Spend, ErrNoCredits)
	err := enforcer.Reserve(s.owner(), newID(), 1_000_000, time.Minute)

	s.Require().ErrorIs(err, ErrNoCredits)
	s.Equal(errUnreadable.Error(), err.Error())
}

// An account dropped after its idle time starts unread again, on a tier the router knows to fail
// closed. A reservation on it keeps to MaxStale, because no admission waited in vain.
func (s *PolicySuite) TestAReservationOnAKnownClosedTierWaitsForMaxStaleUntilAnAdmissionMissed() {
	s.usage().Credit(s.T(), s.org, 10_000_000)
	enforcer := s.billed(maxStale(time.Minute))
	s.learnTier(enforcer, closedTier, usage.FailClosed)
	s.joinTier(enforcer, s.app, s.org, closedTier)
	s.read(enforcer.Enforcer, s.org)
	s.forget(enforcer, s.org)
	enforcer.front.stalled.Store(true)
	defer enforcer.front.stalled.Store(false)

	s.NoError(enforcer.Reserve(s.owner(), newID(), 1_000_000, time.Minute))
}

func (s *PolicySuite) TestAReservationOnAnAccountUnreadForMaxStaleFollowsTheTier() {
	enforcer := s.billed(maxStale(500 * time.Millisecond))
	enforcer.front.stalled.Store(true)
	defer enforcer.front.stalled.Store(false)
	s.joinTier(unjoined{}, s.app, s.org, closedTier)

	s.NoError(enforcer.Reserve(s.owner(), newID(), 1_000_000, time.Minute), "unread for less than MaxStale")
	var err error
	s.eventually(func() bool {
		err = enforcer.Reserve(s.owner(), newID(), 1_000_000, time.Minute)
		return err != nil
	}, 5*time.Second, 20*time.Millisecond, "refused once unread for MaxStale")

	s.Require().ErrorIs(err, ErrNoCredits)
	s.Equal(errUnreadable.Error(), err.Error())
}

// First calls that arrive together share one wait: none of them waits past FirstRead.
func (s *PolicySuite) TestFirstCallsThatArriveTogetherShareOneWait() {
	enforcer := s.billed(maxStale(time.Minute))
	s.learnTier(enforcer, closedTier, usage.FailClosed)
	enforcer.front.stalled.Store(true)
	defer enforcer.front.stalled.Store(false)
	s.joinTier(unjoined{}, s.app, s.org, closedTier)

	const calls = 8
	learned := enforcer.front.standings.Load()
	spends := make(chan error, calls)
	started := time.Now()
	var wg sync.WaitGroup
	for range calls {
		wg.Go(func() {
			admitted, err := enforcer.Admit(s.ctx, ownerOf(s.app))
			spends <- errors.Join(err, admitted.Spend)
		})
	}
	wg.Wait()
	close(spends)

	s.Less(time.Since(started), defaultFirstRead+300*time.Millisecond)
	for spend := range spends {
		s.Require().ErrorIs(spend, ErrNoCredits)
		s.Equal(errUnreadable.Error(), spend.Error())
	}
	s.LessOrEqual(enforcer.front.standings.Load()-learned, int64(2), "the money loop's read and one batch, not one read each")
}

// First calls of several organizations, several each, arrive together. Each one answers when its
// standing lands, not when FirstRead runs out.
func (s *PolicySuite) TestFirstCallsThatArriveTogetherAllAnswerWhenTheirStandingsLand() {
	enforcer := s.patient()
	apps := []string{s.app}
	s.usage().Credit(s.T(), s.org, 10_000_000)
	s.joinTier(unjoined{}, s.app, s.org, openTier)
	for range 2 {
		stamp := uuid.NewString()
		app, org := "together-app-"+stamp, "together-org-"+stamp
		s.usage().Credit(s.T(), org, 10_000_000)
		s.joinTier(unjoined{}, app, org, openTier)
		apps = append(apps, app)
	}

	started := time.Now()
	var wg sync.WaitGroup
	spends := make(chan error, 3*len(apps))
	for _, app := range apps {
		for range 3 {
			wg.Go(func() {
				admitted, err := enforcer.Admit(s.ctx, ownerOf(app))
				spends <- errors.Join(err, admitted.Spend)
			})
		}
	}
	wg.Wait()
	close(spends)

	s.Less(time.Since(started), readTimeout/2, "every call answers when its standing lands")
	for spend := range spends {
		s.NoError(spend)
	}
}

// An account dropped after its idle time is read again before its next call, as a first call is,
// although the app's decision is still kept.
func (s *PolicySuite) TestAnAccountDroppedAfterItsIdleTimeIsReadAgainBeforeItsNextCall() {
	s.usage().Trial(s.T(), s.org, 5_000_000)
	enforcer := s.patient()
	s.joinTier(enforcer, s.app, s.org, openTier)
	s.read(enforcer.Enforcer, s.org)
	s.forget(enforcer, s.org)

	s.Require().NoError(s.admit(enforcer.Enforcer, s.app).Spend)
	err := enforcer.Reserve(s.owner(), newID(), 6_000_000, time.Minute)

	s.Require().ErrorIs(err, ErrNoCredits)
	s.Equal(errNoBalance.Error(), err.Error())
}

// After a router starts, the first calls of many organizations arrive together. Their first
// standings are read in a few batches, so a healthy usage service answers all of them in time,
// even on a tier known to fail closed, and with far fewer calls than one per organization.
func (s *PolicySuite) TestABurstOfFirstCallsIsAdmittedOnAHealthyServiceWhoseStandingsTakeTime() {
	enforcer := s.billed(func(settings *Settings) { settings.MaxStale, settings.FirstRead = time.Minute, time.Second })
	s.learnTier(enforcer, closedTier, usage.FailClosed)
	enforcer.front.standingsAfter.Store(int64(300 * time.Millisecond))
	apps := s.fundedOnClosedTier(60)
	before := enforcer.front.standings.Load()

	s.Zero(s.unansweredFirstCalls(enforcer, apps, 0), allAnswered)
	s.LessOrEqual(enforcer.front.standings.Load()-before, int64(20), "the standings are read in batches")
}

// More first calls than one standings call asks about arrive while every batch is being read.
// The next batch reads one call's worth and leaves the rest to batches of their own, read beside
// it: with the burst gathered behind busy slots, the service holds one standings call per chunk
// at the same time. The money loop's own read is held up, so only first standings are read. No
// step waits a duration the machine's load can stretch: each waits for a state.
func (s *PolicySuite) TestFirstCallsBeyondOneStandingsCallAreReadBesideEachOther() {
	enforcer, hold := s.hung(maxStale(time.Minute))
	s.holdMoneyLoop(enforcer, hold)
	slots := cap(enforcer.money.standingSlots)
	gate := newStandingsGate(slots)
	enforcer.front.standingsGate.Store(gate)
	defer gate.openFirst()
	defer gate.openRest()
	burst := s.windowOrgs(3*standingsChunk + standingsChunk/2)
	earlyOrgs := s.windowOrgs(slots)

	// Each early organization is asked once the one before it holds its slot, so every slot is busy.
	for i, org := range earlyOrgs {
		enforcer.money.askStanding(org)
		s.eventually(func() bool { return gate.holdingFirst.Load() == int64(i+1) }, 10*time.Second, time.Millisecond, "batch %d holds its slot", i)
	}
	asked := make([]chan struct{}, len(burst))
	for i, org := range burst {
		asked[i] = enforcer.money.askStanding(org)
	}

	// The early batches end, and the burst's chunks are read: the service holds all four at once.
	gate.openFirst()
	s.eventually(func() bool { return gate.restPeak.Load() == 4 }, 10*time.Second, time.Millisecond, "the four chunks of the burst are read at the same time")
	gate.openRest()
	s.allRead(asked)
}

// Eight batches of first standings are read at once: with seven hung, the next first call still
// has its standing read in time.
func (s *PolicySuite) TestEightBatchesOfFirstStandingsAreReadAtOnce() {
	enforcer, hold := s.hung(func(settings *Settings) { settings.MaxStale, settings.FirstRead = time.Minute, readTimeout })
	s.learnTier(enforcer, closedTier, usage.FailClosed)
	s.hangStandingSlots(enforcer, hold, 7)
	s.usage().Credit(s.T(), s.org, 10_000_000)
	s.joinTier(unjoined{}, s.app, s.org, closedTier)

	started := time.Now()
	spend := s.admit(enforcer.Enforcer, s.app).Spend

	s.NoError(spend)
	s.Less(time.Since(started), readTimeout/2, "the call does not wait for a hung batch's slot")
}

// First calls of new organizations keep arriving while every slot is busy. They wait for the next
// free slot, never behind batches gathered before them, so none waits past FirstRead. The money
// loop's own read is held up, so only the first standings can land in time.
func (s *PolicySuite) TestASteadyStreamOfFirstCallsIsAdmittedWhileEverySlotIsBusy() {
	enforcer, hold := s.hung(func(settings *Settings) { settings.MaxStale, settings.FirstRead = time.Minute, time.Second })
	s.learnTier(enforcer, closedTier, usage.FailClosed)
	s.holdMoneyLoop(enforcer, hold)
	enforcer.front.standingsAfter.Store(int64(300 * time.Millisecond))
	apps := s.fundedOnClosedTier(120)

	s.Zero(s.unansweredFirstCalls(enforcer, apps, 10*time.Millisecond), allAnswered)
}

// fundedOnClosedTier is that many apps, each of an organization of its own with credit, on the
// closed tier, that the enforcer has not heard of.
func (s *PolicySuite) fundedOnClosedTier(organizations int) []string {
	apps := make([]string, organizations)
	for i := range organizations {
		stamp := uuid.NewString()
		apps[i] = "burst-app-" + stamp
		org := "burst-org-" + stamp
		s.usage().Credit(s.T(), org, 10_000_000)
		s.joinTier(unjoined{}, apps[i], org, closedTier)
	}
	return apps
}

// unansweredFirstCalls admits each app once, starting one call every gap, and returns how many
// calls had their billed work refused or waited out FirstRead: a call whose standing did not land
// in time is admitted while the router has not learned its tier, so only the wait shows it.
func (s *PolicySuite) unansweredFirstCalls(enforcer *reading, apps []string, gap time.Duration) int64 {
	var unanswered atomic.Int64
	var wg sync.WaitGroup
	for _, app := range apps {
		wg.Go(func() {
			started := time.Now()
			admitted, err := enforcer.Admit(s.ctx, ownerOf(app))
			if err != nil || admitted.Spend != nil || time.Since(started) >= enforcer.settings.FirstRead {
				unanswered.Add(1)
			}
		})
		time.Sleep(gap)
	}
	wg.Wait()
	return unanswered.Load()
}

// During an outage, a first call that waited in vain for its standing costs that wait once.
// Later calls do not wait again, also after the read they could have joined has ended.
func (s *PolicySuite) TestAFirstStandingThatDidNotLandIsNotWaitedForAgain() {
	const firstRead = 200 * time.Millisecond
	s.usage().Credit(s.T(), s.org, 10_000_000)
	enforcer := s.billed(func(settings *Settings) { settings.MaxStale, settings.FirstRead = time.Minute, firstRead })
	s.learnTier(enforcer, openTier, usage.FailOpen)
	enforcer.front.stalled.Store(true)
	defer enforcer.front.stalled.Store(false)
	s.joinTier(unjoined{}, s.app, s.org, openTier)

	started := time.Now()
	s.NoError(s.admit(enforcer.Enforcer, s.app).Spend)
	s.GreaterOrEqual(time.Since(started), firstRead, "the first call waits")

	// The read under way fails, and the service hangs again.
	enforcer.front.down.Store(true)
	enforcer.front.stalled.Store(false)
	s.eventually(func() bool {
		enforcer.money.mu.Lock()
		defer enforcer.money.mu.Unlock()
		return enforcer.money.accounts[s.org].standingReading == nil
	}, 5*time.Second, 5*time.Millisecond, "the first read ends")
	enforcer.front.stalled.Store(true)
	enforcer.front.down.Store(false)

	for range 3 {
		started = time.Now()
		s.NoError(s.admit(enforcer.Enforcer, s.app).Spend)
		s.Less(time.Since(started), 50*time.Millisecond, "a later call does not wait")
	}
}

// A usage service that fails at once is a first standing that did not land: on a tier known to
// fail closed, the first call is refused at once.
func (s *PolicySuite) TestAFirstStandingThatFailsAtOnceRefusesAFirstCallOfAClosedTier() {
	s.usage().Credit(s.T(), s.org, 10_000_000)
	enforcer := s.billed(func(settings *Settings) { settings.MaxStale, settings.FirstRead = time.Minute, readTimeout })
	s.learnTier(enforcer, closedTier, usage.FailClosed)
	enforcer.front.down.Store(true)
	s.joinTier(unjoined{}, s.app, s.org, closedTier)

	started := time.Now()
	spend := s.admit(enforcer.Enforcer, s.app).Spend

	s.Less(time.Since(started), readTimeout/2, "it does not wait for FirstRead")
	s.Require().ErrorIs(spend, ErrNoCredits)
	s.Equal(errUnreadable.Error(), spend.Error())
}

// A caller that hangs up during the wait for the first standing did not wait in vain. A
// reservation right after it, with the read still under way, keeps to MaxStale.
func (s *PolicySuite) TestACallerThatHangsUpDuringTheFirstWaitDoesNotMarkItMissed() {
	s.usage().Credit(s.T(), s.org, 10_000_000)
	enforcer := s.billed(maxStale(time.Minute))
	s.learnTier(enforcer, closedTier, usage.FailClosed)
	enforcer.front.standingsAfter.Store(int64(200 * time.Millisecond))
	s.joinTier(unjoined{}, s.app, s.org, closedTier)

	ctx, cancel := context.WithTimeout(s.ctx, 20*time.Millisecond)
	defer cancel()
	_, _ = enforcer.Admit(ctx, ownerOf(s.app))

	s.NoError(enforcer.Reserve(s.owner(), newID(), 1_000_000, time.Minute))
}

// An account whose standing has landed is never read again before an admission: the money loop
// keeps it.
func (s *PolicySuite) TestAnAccountAlreadyReadIsAdmittedWithNoReadOfItsOwn() {
	s.usage().Credit(s.T(), s.org, 10_000_000)
	enforcer := s.billed(func(settings *Settings) { settings.Fresh, settings.MaxStale = time.Hour, 2*time.Hour })
	s.joinTier(enforcer, s.app, s.org, openTier)
	s.eventually(func() bool {
		enforcer.money.mu.Lock()
		defer enforcer.money.mu.Unlock()
		acct := enforcer.money.accounts[s.org]
		return acct != nil && !acct.read.IsZero()
	}, 5*time.Second, 5*time.Millisecond, "the money loop reads the account")
	read := enforcer.front.standings.Load()

	for range 3 {
		s.NoError(s.admit(enforcer.Enforcer, s.app).Spend)
	}

	s.Equal(read, enforcer.front.standings.Load())
}

const (
	// hungOrg starts the id of an organization whose reads a tierHold holds.
	hungOrg = "hung-org-"
	// learnOrg starts the id of an organization whose standing teaches the enforcer a tier.
	learnOrg = "learn-org-"
	// unreadableOrg starts the id of an organization whose tier reads a tierFail fails.
	unreadableOrg = "unreadable-org-"
	// allAnswered is what a test of many first calls expects of every one.
	allAnswered = "every funded first call is admitted on its standing"
)

// tierFail is a query hook that fails each read of the tier of an organization whose id has
// prefix, as a Postgres blip would. failed counts the reads it failed.
type tierFail struct {
	prefix string
	failed atomic.Int64
}

func (h *tierFail) BeforeQuery(ctx context.Context, event *bun.QueryEvent) context.Context {
	if strings.Contains(event.Query, `"tier"`) && strings.Contains(event.Query, h.prefix) {
		h.failed.Add(1)
		cancelled, cancel := context.WithCancel(ctx)
		cancel()
		return cancelled
	}
	return ctx
}

func (*tierFail) AfterQuery(context.Context, *bun.QueryEvent) {}

// tierHold is a query hook that holds each read naming an organization whose id has prefix until
// the read's context ends, as a store read that hangs. holding counts the reads it held.
type tierHold struct {
	prefix  string
	release chan struct{}
	holding atomic.Int64
}

func (h *tierHold) BeforeQuery(ctx context.Context, event *bun.QueryEvent) context.Context {
	if strings.Contains(event.Query, `"organizations"`) && strings.Contains(event.Query, h.prefix) {
		h.holding.Add(1)
		select {
		case <-ctx.Done():
		case <-h.release:
		}
	}
	return ctx
}

func (*tierHold) AfterQuery(context.Context, *bun.QueryEvent) {}

// hung is a billed enforcer whose store holds each read of an organization named "hung-org-..."
// until the read's context ends.
func (s *PolicySuite) hung(change ...func(*Settings)) (*reading, *tierHold) {
	own, err := store.Open(s.dsn)
	s.Require().NoError(err)
	s.T().Cleanup(func() { s.Require().NoError(own.Close()) })
	hold := &tierHold{prefix: hungOrg, release: make(chan struct{})}
	own.GlobalDB().AddQueryHook(hold)
	enforcer := s.billedOn(own, change...)
	// Registered after the enforcer, so it runs before the enforcer closes.
	s.T().Cleanup(func() { close(hold.release) })
	return enforcer, hold
}

// holdMoneyLoop holds up the money loop's read in the tier read of an organization it is asked to
// read, so it lands no standing until the test ends.
func (s *PolicySuite) holdMoneyLoop(enforcer *reading, hold *tierHold) {
	held := hold.holding.Load()
	stuck := hungOrg + uuid.NewString()
	s.joinTier(unjoined{}, "", stuck, closedTier)
	enforcer.money.want(stuck)
	s.eventually(func() bool { return hold.holding.Load() > held }, 5*time.Second, 5*time.Millisecond, "the money loop's read is held")
}

// hangStandingSlots takes that many slots of first standings with a batch whose tier read hangs.
// The money loop is held first, so every read the hold counts is a batch's, and each organization
// is asked only once the previous one's batch holds its slot.
func (s *PolicySuite) hangStandingSlots(enforcer *reading, hold *tierHold, slots int) {
	s.holdMoneyLoop(enforcer, hold)
	base := hold.holding.Load()
	for i := range slots {
		org := hungOrg + uuid.NewString()
		s.joinTier(unjoined{}, "", org, closedTier)
		enforcer.money.askStanding(org)
		s.eventually(func() bool { return hold.holding.Load() > base+int64(i) }, 5*time.Second, time.Millisecond, "batch %d holds its slot", i)
	}
}

// No more than eight batches of first standings are read at once: with eight hung, the next first
// standing waits for a slot.
func (s *PolicySuite) TestANinthBatchOfFirstStandingsWaitsForASlot() {
	enforcer, hold := s.hung(maxStale(time.Minute))
	s.hangStandingSlots(enforcer, hold, 8)
	s.joinTier(unjoined{}, s.app, s.org, closedTier)

	reading := enforcer.money.askStanding(s.org)
	s.Require().NotNil(reading)

	s.never(func() bool {
		select {
		case <-reading:
			return true
		default:
			return false
		}
	}, 500*time.Millisecond, 5*time.Millisecond, "a ninth batch is read while eight hold every slot")
}

// A batch of first standings whose read of an organization's tier hangs gives its slot back
// after readTimeout, so the first calls after it still have their standings read.
func (s *PolicySuite) TestABatchWhoseTierReadHangsGivesItsSlotBack() {
	enforcer, hold := s.hung(func(settings *Settings) { settings.MaxStale, settings.FirstRead = time.Minute, 2*readTimeout })
	s.learnTier(enforcer, closedTier, usage.FailClosed)
	s.hangStandingSlots(enforcer, hold, cap(enforcer.money.standingSlots))
	s.usage().Credit(s.T(), s.org, 10_000_000)
	s.joinTier(unjoined{}, s.app, s.org, closedTier)

	started := time.Now()
	spend := s.admit(enforcer.Enforcer, s.app).Spend

	s.NoError(spend, "the standing is read once a slot is given back")
	s.Less(time.Since(started), readTimeout+readTimeout/2)
}

// A first call waiting for a slot when the router stops answers at once rather than at the end
// of FirstRead.
func (s *PolicySuite) TestAFirstCallWaitingForASlotAnswersOnceTheEnforcerCloses() {
	enforcer, hold := s.hung(func(settings *Settings) { settings.MaxStale, settings.FirstRead = time.Minute, 2*readTimeout })
	s.hangStandingSlots(enforcer, hold, cap(enforcer.money.standingSlots))
	s.joinTier(unjoined{}, s.app, s.org, closedTier)
	answered := make(chan time.Time, 1)
	go func() {
		_, _ = enforcer.Admit(s.ctx, ownerOf(s.app))
		answered <- time.Now()
	}()
	s.eventually(func() bool {
		enforcer.money.mu.Lock()
		defer enforcer.money.mu.Unlock()
		return slices.Contains(enforcer.money.standingQueue, s.org)
	}, 5*time.Second, 5*time.Millisecond, "the first call waits for a slot")

	closed := time.Now()
	enforcer.Close()

	select {
	case at := <-answered:
		s.Less(at.Sub(closed), readTimeout)
	case <-time.After(3 * readTimeout):
		s.FailNow("the first call never answered")
	}
}

// windowOrgs is that many organizations on the closed tier, each of which a first standing can be
// asked for.
func (s *PolicySuite) windowOrgs(n int) []string {
	orgs := make([]string, n)
	for i := range orgs {
		orgs[i] = "window-org-" + uuid.NewString()
		s.joinTier(unjoined{}, "", orgs[i], closedTier)
	}
	return orgs
}

// allRead waits until every first standing asked for has been read.
func (s *PolicySuite) allRead(asked []chan struct{}) {
	s.T().Helper()
	for _, reading := range asked {
		select {
		case <-reading:
		case <-time.After(readTimeout):
			s.FailNow("a first standing was never read")
		}
	}
}

// First standings asked within firstWindow of each other are read in one standings call. The
// money loop's own read is held up first, so every call the front counts is a batch's. A run
// whose asks the scheduler spread over more than half the window says nothing, so it is tried
// again with new organizations.
func (s *PolicySuite) TestFirstStandingsAskedWithinTheWindowAreReadInOneCall() {
	enforcer, hold := s.hung(func(settings *Settings) { settings.Fresh, settings.MaxStale = time.Hour, 2*time.Hour })
	s.holdMoneyLoop(enforcer, hold)
	for range 5 {
		orgs := s.windowOrgs(3)
		before := enforcer.front.standings.Load()
		started := time.Now()
		var asked []chan struct{}
		for i, org := range orgs {
			if i > 0 {
				time.Sleep(time.Millisecond)
			}
			asked = append(asked, enforcer.money.askStanding(org))
		}
		spread := time.Since(started)
		s.allRead(asked)
		if spread < firstWindow/2 {
			s.Equal(int64(1), enforcer.front.standings.Load()-before)
			return
		}
	}
	s.FailNow("the asks never fit in the window")
}

// First standings asked over several windows are read in one call per window, not one per
// organization. The money loop's own read is held up first, as above. A batch starts only once the
// one before it has been taken, firstWindow later at the earliest, so the calls never pass the
// windows in the span of the asks. A run whose asks the scheduler stretched past half as much again
// as planned allows nearly one call per organization, so it says nothing and is tried again. The
// fifth run is checked as it is, so a loaded machine never fails the bound a correct run keeps.
func (s *PolicySuite) TestAStreamOfFirstStandingsIsReadInOneCallPerWindow() {
	enforcer, hold := s.hung(func(settings *Settings) { settings.Fresh, settings.MaxStale = time.Hour, 2*time.Hour })
	s.holdMoneyLoop(enforcer, hold)
	const gap = firstWindow / 3
	for attempt := range 5 {
		orgs := s.windowOrgs(40)
		before := enforcer.front.standings.Load()
		started := time.Now()
		var asked []chan struct{}
		for _, org := range orgs {
			asked = append(asked, enforcer.money.askStanding(org))
			time.Sleep(gap)
		}
		span := time.Since(started)
		s.allRead(asked)
		if span > time.Duration(len(orgs))*gap*3/2 && attempt < 4 {
			continue
		}
		s.LessOrEqual(enforcer.front.standings.Load()-before, int64(span/firstWindow)+1, "one call per firstWindow, not one per organization")
		return
	}
}

// With no usage service there is no paid credit to read, so no organization counts as unfunded
// and its work is reserved as on main.
func (s *PolicySuite) TestNoOrganizationCountsAsUnfundedWithNoUsageService() {
	enforcer := s.newEnforcer(s.store, nil)
	s.joinTier(enforcer, s.app, s.org, openTier)
	s.read(enforcer, s.org)

	admitted := s.admit(enforcer, s.app)

	s.Require().NotNil(admitted.Limits, "the standing is read")
	s.False(admitted.Unfunded)
}

// slowReads delays every select that names org, except its tier read, as a slow limits read.
type slowReads struct {
	org   string
	delay time.Duration
}

func (h *slowReads) BeforeQuery(ctx context.Context, event *bun.QueryEvent) context.Context {
	if strings.Contains(event.Query, h.org) && !strings.Contains(event.Query, `"organizations"`) &&
		strings.HasPrefix(strings.TrimSpace(event.Query), "SELECT") {
		select {
		case <-time.After(h.delay):
		case <-ctx.Done():
		}
	}
	return ctx
}

func (*slowReads) AfterQuery(context.Context, *bun.QueryEvent) {}

func (s *PolicySuite) slowLimits(delay time.Duration, change ...func(*Settings)) (*reading, *tierHold) {
	own, err := store.Open(s.dsn)
	s.Require().NoError(err)
	s.T().Cleanup(func() { s.Require().NoError(own.Close()) })
	hold := &tierHold{prefix: hungOrg, release: make(chan struct{})}
	own.GlobalDB().AddQueryHook(hold)
	slow := &slowReads{org: s.org, delay: delay}
	own.GlobalDB().AddQueryHook(slow)
	own.ShardDB().AddQueryHook(slow)
	enforcer := s.billedOn(own, change...)
	s.T().Cleanup(func() { close(hold.release) })
	return enforcer, hold
}

// The standing is asked beside the limits read, not after it: a standing that takes 500 ms lands
// within a FirstRead of one second although the limits read takes 700 ms.
func (s *PolicySuite) TestAFirstStandingIsAskedBesideASlowLimitsRead() {
	s.usage().Credit(s.T(), s.org, 10_000_000)
	enforcer, hold := s.slowLimits(700*time.Millisecond, func(settings *Settings) {
		settings.MaxStale, settings.FirstRead = time.Minute, time.Second
	})
	s.learnTier(enforcer, closedTier, usage.FailClosed)
	s.holdMoneyLoop(enforcer, hold)
	enforcer.front.standingsAfter.Store(int64(500 * time.Millisecond))
	s.joinTier(unjoined{}, s.app, s.org, closedTier)

	s.NoError(s.admit(enforcer.Enforcer, s.app).Spend)
	s.EqualValues(10_000_000, available(enforcer.Enforcer, s.org), "the standing asked beside the limits read landed within FirstRead")
}

// A limits read and a standing that both hang cost the first call FirstRead in all, not each.
func (s *PolicySuite) TestASlowLimitsReadAndAStalledStandingCostFirstReadInAll() {
	const firstRead = 500 * time.Millisecond
	s.usage().Credit(s.T(), s.org, 10_000_000)
	enforcer, hold := s.slowLimits(2*time.Second, func(settings *Settings) {
		settings.MaxStale, settings.FirstRead = time.Minute, firstRead
	})
	s.learnTier(enforcer, closedTier, usage.FailClosed)
	s.holdMoneyLoop(enforcer, hold)
	enforcer.front.stalled.Store(true)
	defer enforcer.front.stalled.Store(false)
	s.joinTier(unjoined{}, s.app, s.org, closedTier)

	started := time.Now()
	s.admit(enforcer.Enforcer, s.app)
	waited := time.Since(started)
	s.Less(waited, firstRead+300*time.Millisecond, "FirstRead bounds the limits and the standing together")
}

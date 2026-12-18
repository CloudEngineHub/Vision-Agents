//go:build integration

package policy

import (
	"context"
	"errors"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/google/uuid"
	"github.com/uptrace/bun"

	"github.com/GetStream/Vision-Agents/acceleration/internal/routing"
	"github.com/GetStream/Vision-Agents/acceleration/internal/store"
	"github.com/GetStream/Vision-Agents/acceleration/internal/usage"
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
	app, org := "learn-app-"+stamp, "learn-org-"+stamp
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

// Right after a router starts, it knows no tier's fail mode. A first call whose read does not
// land in time is then admitted until MaxStale, as before the first read was waited for. It is
// not refused, because the tier may fail open.
func (s *PolicySuite) TestAFirstCallOfATierNotLearnedYetIsAdmittedWhenItsReadDoesNotLand() {
	for _, tier := range []string{closedTier, openTier} {
		s.Run(tier, func() {
			stamp := uuid.NewString()
			app, org := "cold-app-"+stamp, "cold-org-"+stamp
			s.registerApp(s.store, app, org)
			enforcer := s.billed(func(settings *Settings) { settings.MaxStale, settings.FirstRead = time.Minute, 100*time.Millisecond })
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

// A cold organization on a tier not learned yet is refused once it has gone unread for MaxStale:
// the default tier answers because no tier row is known.
func (s *PolicySuite) TestAFirstCallOfATierNotLearnedYetFollowsTheDefaultOnceUnreadForMaxStale() {
	enforcer := s.billed(func(settings *Settings) {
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
	enforcer := s.billed(func(settings *Settings) { settings.MaxStale = time.Minute })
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
	enforcer := s.billed(func(settings *Settings) { settings.MaxStale = time.Minute })
	s.learnTier(enforcer, closedTier, usage.FailClosed)
	s.joinTier(enforcer, s.app, s.org, closedTier)
	s.read(enforcer.Enforcer, s.org)
	enforcer.money.mu.Lock()
	delete(enforcer.money.accounts, s.org)
	enforcer.money.mu.Unlock()
	enforcer.front.stalled.Store(true)
	defer enforcer.front.stalled.Store(false)

	s.NoError(enforcer.Reserve(s.owner(), newID(), 1_000_000, time.Minute))
}

func (s *PolicySuite) TestAReservationOnAnAccountUnreadForMaxStaleFollowsTheTier() {
	enforcer := s.billed(func(settings *Settings) { settings.MaxStale = 500 * time.Millisecond })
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
	enforcer := s.billed(func(settings *Settings) { settings.MaxStale = time.Minute })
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
	enforcer.money.mu.Lock()
	delete(enforcer.money.accounts, s.org)
	enforcer.money.mu.Unlock()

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
	enforcer, hold := s.hung(func(settings *Settings) { settings.MaxStale = time.Minute })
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
	enforcer := s.billed(func(settings *Settings) { settings.MaxStale = time.Minute })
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
	// allAnswered is what a test of many first calls expects of every one.
	allAnswered = "every funded first call is admitted on its standing"
)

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
	enforcer, hold := s.hung(func(settings *Settings) { settings.MaxStale = time.Minute })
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

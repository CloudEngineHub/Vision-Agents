//go:build integration

package policy

import (
	"context"
	"errors"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/google/uuid"
	"github.com/prometheus/client_golang/prometheus/testutil"
	"github.com/redis/rueidis"
	"github.com/redis/rueidis/rueidishook"

	"github.com/GetStream/Vision-Agents/acceleration/internal/config"
	"github.com/GetStream/Vision-Agents/acceleration/internal/routing"
	"github.com/GetStream/Vision-Agents/acceleration/internal/store"
	"github.com/GetStream/Vision-Agents/acceleration/internal/testenv"
	"github.com/GetStream/Vision-Agents/acceleration/internal/usage"
)

// unfundedPair starts two routers that share holds through Redis, each through its own proxy. The
// organization has only trial credit of the given balance, and both routers have read it.
func (s *PolicySuite) unfundedPair(balance int64, change ...func(*Settings)) (a, b *reading, proxyA *testenv.RedisProxy) {
	s.usage().Trial(s.T(), s.org, balance)
	proxyA, redisA := s.redis()
	_, redisB := s.redis()
	return s.sharer(redisA, change...), s.sharer(redisB, change...), proxyA
}

// manualFlush sets the flush interval to an hour, so only the test's own flushPass writes holds
// to Redis.
func manualFlush(settings *Settings) { settings.FlushEvery = time.Hour }

// keepSettled keeps a pending settled cost for a minute, so a pause of the test does not outlive
// PendingTTL and drop it before the test reads it.
func keepSettled(settings *Settings) { settings.PendingTTL = time.Minute }

// longBound is the bound the timing tests give a reservation: a slow machine that stalls the test
// for a second does not use it up. A test that calls lengthenBound is in SequentialTests.
const longBound = 5 * time.Second

// lengthenBound gives each reservation of the test longBound, and puts the default back after it.
func (s *PolicySuite) lengthenBound() {
	s.T().Cleanup(SetReserveTimeout(longBound))
}

// reserveTimed reserves, and answers the error and how long the reservation took, measured around
// the call itself, so a paused test goroutine does not count against the bound.
func (s *PolicySuite) reserveTimed(a *reading, id uuid.UUID, micros int64) <-chan timedAnswer {
	answered := make(chan timedAnswer, 1)
	go func() {
		started := time.Now()
		err := a.Reserve(s.owner(), id, micros, time.Minute)
		answered <- timedAnswer{err: err, took: time.Since(started)}
	}()
	return answered
}

type timedAnswer struct {
	err  error
	took time.Duration
}

// race has each router try to reserve units of unit, all starting together, and says how many
// were admitted and how many were refused because Redis did not check them in time.
func (s *PolicySuite) race(routers []*reading, units int, unit int64) (admitted, unchecked int64) {
	var admits, unchecks atomic.Int64
	start := make(chan struct{})
	var tries sync.WaitGroup
	for _, router := range routers {
		for range units {
			tries.Go(func() {
				<-start
				switch err := router.Reserve(s.owner(), newID(), unit, time.Minute); {
				case err == nil:
					admits.Add(1)
				case errors.Is(err, ErrSpendCheckUnavailable):
					unchecks.Add(1)
				}
			})
		}
	}
	close(start)
	tries.Wait()
	return admits.Load(), unchecks.Load()
}

// sharedField is what the organization's shared hash holds for one router's hold of id: its
// micros, or "" when it holds nothing.
func (s *PolicySuite) sharedField(enforcer *Enforcer, id uuid.UUID) string {
	return s.heldIn(s.org, enforcer, id)
}

// heldIn is what the shared hash of an organization, or of an app in none, holds for one
// router's hold of id: its micros, or "" when it holds nothing.
func (s *PolicySuite) heldIn(organization string, enforcer *Enforcer, id uuid.UUID) string {
	client := s.direct()
	hash := HoldKey(usage.SubjectRef{OrganizationID: organization, Subject: usage.SubjectOrganization})
	value, err := client.Do(s.ctx, client.B().Hget().Key(hash).Field(id.String()+":"+enforcer.money.instance).Build()).ToString()
	if rueidis.IsRedisNil(err) {
		return ""
	}
	s.Require().NoError(err)
	micros, _, _ := strings.Cut(value, ":")
	return micros
}

// checkingAny is whether the shared Redis is checking any reservation of the router's.
func checkingAny(enforcer *Enforcer) bool {
	enforcer.money.mu.Lock()
	defer enforcer.money.mu.Unlock()
	return len(enforcer.money.checking) > 0
}

// checking is whether the shared Redis is checking a reservation of id.
func checking(enforcer *Enforcer, id uuid.UUID) bool {
	enforcer.money.mu.Lock()
	defer enforcer.money.mu.Unlock()
	return enforcer.money.checking[id] > 0
}

// waiting is how many reservations of the organization wait for their turn on the router.
func waiting(enforcer *Enforcer, organization string) int {
	enforcer.money.mu.Lock()
	defer enforcer.money.mu.Unlock()
	t := enforcer.money.turns[organization]
	if t == nil {
		return 0
	}
	return t.users - len(t.token)
}

// firstScriptHeld holds the first script a router sends to Redis until release is closed.
type firstScriptHeld struct {
	roundTrips
	taken   atomic.Bool
	entered chan struct{}
	release chan struct{}
}

func (h *firstScriptHeld) Do(client rueidis.Client, ctx context.Context, cmd rueidis.Completed) rueidis.RedisResult {
	if name := cmd.Commands()[0]; (name == "EVALSHA" || name == "EVAL") && h.taken.CompareAndSwap(false, true) {
		close(h.entered)
		<-h.release
	}
	return client.Do(ctx, cmd)
}

func (s *PolicySuite) TestTwoRoutersRacingNeverReserveMoreThanTheBalance() {
	const unit, units = 100_000, 10
	a, b, _ := s.unfundedPair(units * unit)

	admitted, unchecked := s.race([]*reading{a, b}, units, unit)

	s.LessOrEqual(admitted, int64(units), "the balance covers ten units, wherever they are asked")
	// Each router checks one reservation at a time, so on a slow machine the last ones in line run
	// out of their bound; none is refused for credit while credit is left.
	s.GreaterOrEqual(admitted+unchecked, int64(units), "every unit the balance covers is admitted, or refused as unchecked")
	s.EqualValues(admitted*unit, pending(a.Enforcer, s.org)+pending(b.Enforcer, s.org), "and the routers hold what was admitted")
}

func (s *PolicySuite) TestAReservationIsCheckedAfterTheOnesBeforeItOnItsRouter() {
	const unit, units = 100_000, 10
	s.usage().Trial(s.T(), s.org, units*unit)
	_, redisA := s.redis()
	_, redisB := s.redis()
	held := &firstScriptHeld{entered: make(chan struct{}), release: make(chan struct{})}
	a := s.sharer(rueidishook.WithHook(redisA, held), manualFlush)
	b := s.sharer(redisB, manualFlush)
	var admitted, answered atomic.Int64
	var tries sync.WaitGroup
	try := func() {
		tries.Go(func() {
			if a.Reserve(s.owner(), newID(), unit, time.Minute) == nil {
				admitted.Add(1)
			}
			answered.Add(1)
		})
	}

	try()
	select {
	case <-held.entered:
	case <-time.After(reserveTimeout):
		close(held.release)
		s.FailNow("the first reservation sent no script")
	}
	for range units - 1 {
		try()
	}
	// The later ones are either queued behind the first or answered, before the other router asks.
	s.eventually(func() bool { return waiting(a.Enforcer, s.org)+int(answered.Load()) == units-1 }, reserveTimeout, time.Millisecond)
	if b.Reserve(s.owner(), newID(), unit, time.Minute) == nil {
		admitted.Add(1)
	}
	close(held.release)
	tries.Wait()

	s.LessOrEqual(admitted.Load(), int64(units), "the first is checked against what the later ones left, wherever they reached Redis first")
}

func (s *PolicySuite) TestAnUnfundedReservationIsInRedisWhenItIsAdmitted() {
	a, b, _ := s.unfundedPair(1_000_000, manualFlush)
	id := newID()

	s.Require().NoError(a.Reserve(s.owner(), id, 600_000, time.Minute))

	s.Equal("600000", s.sharedField(a.Enforcer, id), "written by the reservation, with no flush")
	s.ErrorIs(b.Reserve(s.owner(), newID(), 400_001, time.Minute), ErrNoCredits, "so the other router counts it at once")
	s.NoError(b.Reserve(s.owner(), newID(), 400_000, time.Minute), "an estimate equal to what is left is admitted")
	s.EqualValues(400_000, pending(b.Enforcer, s.org))
}

func (s *PolicySuite) TestARenewalIsNotRefusedForItsOwnAmount() {
	a, _, _ := s.unfundedPair(1_000_000, manualFlush)
	lease := newID()
	s.Require().NoError(a.Reserve(s.owner(), lease, 800_000, time.Minute))

	s.NoError(a.Reserve(s.owner(), lease, 800_000, time.Minute), "its own first reservation is no reason to refuse it")
	s.EqualValues(800_000, pending(a.Enforcer, s.org))
}

func (s *PolicySuite) TestARefusedRenewalKeepsTheFirstHold() {
	a, b, _ := s.unfundedPair(1_000_000, manualFlush)
	lease := newID()
	s.Require().NoError(a.Reserve(s.owner(), lease, 800_000, time.Minute))
	s.Require().NoError(b.Reserve(s.owner(), newID(), 200_000, time.Minute))

	refused := a.Reserve(s.owner(), lease, 900_000, time.Minute)

	s.ErrorIs(refused, ErrNoCredits, "the other router's 0.20 leaves 0.80")
	s.False(Transient(refused))
	s.EqualValues(800_000, pending(a.Enforcer, s.org), "a refused renewal keeps the first until it expires")
	s.Equal("800000", s.sharedField(a.Enforcer, lease), "and so does Redis")
	a.money.flushPass(s.ctx)
	s.Equal("800000", s.sharedField(a.Enforcer, lease), "the flush writes what this router holds")
	s.consistent(a.Enforcer, s.org)
}

func (s *PolicySuite) TestTheSameWorkOnASecondRouterIsCheckedAsOnMainOnceItHasReadTheFirst() {
	a, b, _ := s.unfundedPair(1_000_000)
	work := newID()
	s.Require().NoError(a.Reserve(s.owner(), work, 600_000, time.Minute))
	s.eventually(func() bool { return remoteHeld(b.Enforcer, s.org) == 600_000 }, 2*time.Second, 5*time.Millisecond,
		"the other router has read it, and counts it in its admissions")

	s.ErrorIs(b.Reserve(s.owner(), work, 600_000, time.Minute), ErrNoCredits, "what it last read counts the first copy, as on main")
}

func (s *PolicySuite) TestTheReserveScriptCountsTheSameWorkOnAnotherRouterOnce() {
	a, b, _ := s.unfundedPair(1_000_000, manualFlush)
	work := newID()
	s.Require().NoError(a.Reserve(s.owner(), work, 600_000, time.Minute))

	s.NoError(b.Reserve(s.owner(), work, 600_000, time.Minute), "a double submit is answered as a renewal is")
}

func (s *PolicySuite) TestAnotherRouterSeesTheEstimateUntilTheSettledCostIsFlushed() {
	a, b, _ := s.unfundedPair(1_000_000, manualFlush, keepSettled)
	id := newID()
	s.Require().NoError(a.Reserve(s.owner(), id, 500_000, time.Minute))

	a.Settle(s.owner(), id, 200_000)

	s.ErrorIs(b.Reserve(s.owner(), newID(), 800_000, time.Minute), ErrNoCredits, "the estimate is in Redis until the flush")
	a.money.flushPass(s.ctx)
	s.Equal("200000", s.sharedField(a.Enforcer, id))
	s.NoError(b.Reserve(s.owner(), newID(), 800_000, time.Minute), "the cost once it is")
}

func (s *PolicySuite) TestAReleasedReservationLeavesRedisWithTheNextFlush() {
	a, b, _ := s.unfundedPair(1_000_000, manualFlush)
	id := newID()
	s.Require().NoError(a.Reserve(s.owner(), id, 600_000, time.Minute))

	a.Release(id)

	s.Equal("600000", s.sharedField(a.Enforcer, id), "until the flush")
	a.money.flushPass(s.ctx)
	s.Empty(s.sharedField(a.Enforcer, id), "no reservation is left behind in Redis")
	s.NoError(b.Reserve(s.owner(), newID(), 1_000_000, time.Minute))
}

func (s *PolicySuite) TestTheHoldsOfARouterThatStoppedExpireByRedisClock() {
	a, b, proxyA := s.unfundedPair(1_000_000, manualFlush)
	// The ttl is long enough that router b tries once before router a's hold expires, even on a
	// slow machine.
	const ttl = time.Second
	s.Require().NoError(a.Reserve(s.owner(), newID(), 600_000, ttl))
	reserved := time.Now()
	proxyA.Stop()

	s.ErrorIs(b.Reserve(s.owner(), newID(), 600_000, time.Minute), ErrNoCredits)
	var admitted time.Time
	s.eventually(func() bool {
		if b.Reserve(s.owner(), newID(), 600_000, time.Minute) != nil {
			return false
		}
		admitted = time.Now()
		return true
	}, 3*ttl, 20*time.Millisecond, "the stopped router's hold expires in Redis")
	s.GreaterOrEqual(admitted.Sub(reserved), ttl-100*time.Millisecond, "at its ttl, not before")
}

func (s *PolicySuite) TestAReservationRedisCannotCheckIsRefusedAsUnchecked() {
	a, _, proxyA := s.unfundedPair(1_000_000)
	proxyA.Stop()

	refused := a.Reserve(s.owner(), newID(), 100_000, time.Minute)

	s.ErrorIs(refused, ErrSpendCheckUnavailable, "refused at once, not once a hold waited FlushMaxLag")
	s.True(Transient(refused), "worth a retry")
	s.Equal("spend_check_unavailable", Code(refused))
	s.Equal("the router cannot check the spend now: try again later", refused.Error())
	s.Zero(pending(a.Enforcer, s.org), "the refusal holds nothing")
	s.Contains(a.logs.String(), "could not check a reservation against the other routers' holds")
}

// appInNoOrganization is an app of the test's own in no organization, named by suffix.
func (s *PolicySuite) appInNoOrganization(suffix string) routing.Owner {
	return routing.Owner{CustomerID: s.app + suffix, Attribution: routing.Attribution{APIKey: "key-a"}}
}

// shortLag refuses billable work once a hold has waited 200 ms unshared.
func shortLag(settings *Settings) { settings.FlushMaxLag = 200 * time.Millisecond }

// goUnshared shares a hold of an app in no organization, takes the router's Redis down, lets go
// of the hold, and waits until that change has waited FlushMaxLag unshared.
func (s *PolicySuite) goUnshared(enforcer *reading, proxy *testenv.RedisProxy) {
	other := s.appInNoOrganization("-unshared")
	s.T().Cleanup(func() { s.dropHolds(s.direct(), other.CustomerID) })
	id := newID()
	s.Require().NoError(enforcer.Reserve(other, id, 1_000, time.Minute))
	s.eventually(func() bool { return s.heldIn(other.CustomerID, enforcer.Enforcer, id) != "" }, 2*time.Second, 5*time.Millisecond, "the hold is shared")
	proxy.Stop()
	enforcer.Release(id)
	s.eventually(func() bool {
		enforcer.money.mu.Lock()
		defer enforcer.money.mu.Unlock()
		return enforcer.money.unshared(time.Now())
	}, 3*time.Second, 5*time.Millisecond, "the release waits unshared")
}

func (s *PolicySuite) TestAReservationWhileHoldsGoUnsharedIsUnheldForAnOrganizationWithNoPaidCredit() {
	a, _, proxyA := s.unfundedPair(1_000_000, shortLag)
	s.goUnshared(a, proxyA)

	refused := a.Reserve(s.owner(), newID(), 100_000, time.Minute)

	s.ErrorIs(refused, ErrSpendCheckUnavailable)
	s.True(Transient(refused), "worth a retry")
	s.True(Unheld(refused), "the shared Redis cannot hold it either")
}

func (s *PolicySuite) TestAnUnreadOrganizationWhileHoldsGoUnsharedIsNotUnheld() {
	s.usage().Trial(s.T(), s.org, 1_000_000)
	proxy, redis := s.redis()
	enforcer := s.billed(sharing(redis), shortLag)
	s.T().Cleanup(func() { s.dropHolds(s.direct(), s.org) })
	enforcer.front.standingsDown.Store(true)
	s.joinTier(enforcer, s.app, s.org, openTier)
	s.goUnshared(enforcer, proxy)

	refused := enforcer.Reserve(s.owner(), newID(), 100_000, time.Minute)

	s.ErrorIs(refused, ErrSpendCheckUnavailable)
	s.False(Unheld(refused), "with no standing read, nothing says it has no paid credit")
}

func (s *PolicySuite) TestAnAppInNoOrganizationWhileHoldsGoUnsharedIsNotUnheld() {
	proxy, redis := s.redis()
	enforcer := s.sharer(redis, shortLag)
	free := s.appInNoOrganization("-free")
	s.T().Cleanup(func() { s.dropHolds(s.direct(), free.CustomerID) })
	s.Require().NoError(enforcer.Reserve(free, newID(), 100_000, time.Minute))
	s.read(enforcer.Enforcer, appAccount(free.CustomerID))
	s.goUnshared(enforcer, proxy)

	refused := enforcer.Reserve(free, newID(), 100_000, time.Minute)

	s.ErrorIs(refused, ErrSpendCheckUnavailable)
	s.False(Unheld(refused), "an app in no organization pays nothing, so it has no balance to keep within")
}

func (s *PolicySuite) TestAReservationRedisCannotCheckIsCountedAsHoldsUnchecked() {
	a, _, proxyA := s.unfundedPair(1_000_000)
	proxyA.Stop()
	unchecked := holdsRefused.WithLabelValues("holds_unchecked")
	before := testutil.ToFloat64(unchecked)

	s.Require().ErrorIs(a.Reserve(s.owner(), newID(), 100_000, time.Minute), ErrSpendCheckUnavailable)

	s.Equal(1.0, testutil.ToFloat64(unchecked)-before)
}

func (s *PolicySuite) TestARenewalRedisCannotCheckIsRefusedAndKeepsTheFirst() {
	a, _, proxyA := s.unfundedPair(1_000_000)
	lease := newID()
	s.Require().NoError(a.Reserve(s.owner(), lease, 300_000, time.Minute))
	proxyA.Stop()

	renewal := a.Reserve(s.owner(), lease, 300_000, time.Minute)

	s.ErrorIs(renewal, ErrSpendCheckUnavailable)
	s.True(Transient(renewal), "so a lease refused this way keeps its session")
	s.EqualValues(300_000, pending(a.Enforcer, s.org), "the refused renewal keeps the first")
	s.consistent(a.Enforcer, s.org)
}

func (s *PolicySuite) TestAReservationRedisAnswersLateIsRefusedAndTheFlushDeletesItsWrite() {
	a, _, proxyA := s.unfundedPair(1_000_000, manualFlush)
	id := newID()
	proxyA.Held.Store(true)

	started := time.Now()
	refused := a.Reserve(s.owner(), id, 600_000, time.Minute)
	answered := time.Since(started)
	proxyA.Held.Store(false)

	s.ErrorIs(refused, ErrSpendCheckUnavailable)
	s.GreaterOrEqual(answered, reserveTimeout, "it waits its bound")
	s.Less(answered, 2*time.Second, "and no longer")
	s.Zero(pending(a.Enforcer, s.org), "the refusal holds nothing here")
	s.eventually(func() bool { return s.sharedField(a.Enforcer, id) == "600000" }, 2*time.Second, 5*time.Millisecond,
		"the late reply wrote it")
	a.money.flushPass(s.ctx)
	s.Empty(s.sharedField(a.Enforcer, id), "the flush deletes what the late reply wrote")
}

func (s *PolicySuite) TestARenewalForLessThatRedisAnswersLateLeavesTheFirstAmountInRedis() {
	a, b, proxyA := s.unfundedPair(1_000_000, manualFlush)
	lease := newID()
	s.Require().NoError(a.Reserve(s.owner(), lease, 800_000, time.Minute))
	proxyA.Held.Store(true)
	s.Require().ErrorIs(a.Reserve(s.owner(), lease, 300_000, time.Minute), ErrSpendCheckUnavailable)
	s.Require().EqualValues(800_000, pending(a.Enforcer, s.org), "the refused renewal keeps the first")
	// The late script runs once the proxy lets it through, before anything this router sends after it.
	proxyA.Held.Store(false)
	holds := a.money.settings.Holds
	s.Require().NoError(holds.Do(s.ctx, holds.B().Ping().Build()).Error())

	s.Equal("800000", s.sharedField(a.Enforcer, lease), "the late script does not write the smaller amount over the first")
	s.ErrorIs(b.Reserve(s.owner(), newID(), 600_000, time.Minute), ErrNoCredits, "so the other router still counts 0.80")
}

func (s *PolicySuite) TestTwoRefusedRenewalsOfOneIdOnOneRouterKeepTheFirstHold() {
	s.lengthenBound()
	a, b, proxyA := s.unfundedPair(1_000_000, manualFlush)
	s.Require().NoError(b.Reserve(s.owner(), newID(), 600_000, time.Minute))
	lease := newID()
	s.Require().NoError(a.Reserve(s.owner(), lease, 100_000, time.Minute))
	proxyA.Held.Store(true)
	first, second := make(chan error, 1), make(chan error, 1)
	go func() { first <- a.Reserve(s.owner(), lease, 500_000, time.Minute) }()
	s.eventually(func() bool { return checking(a.Enforcer, lease) }, time.Second, time.Millisecond)
	go func() { second <- a.Reserve(s.owner(), lease, 450_000, time.Minute) }()
	s.eventually(func() bool { return waiting(a.Enforcer, s.org) == 1 }, time.Second, time.Millisecond)

	proxyA.Held.Store(false)

	s.ErrorIs(<-first, ErrNoCredits, "0.40 is left for the first renewal's 0.50")
	s.ErrorIs(<-second, ErrNoCredits, "and the second is checked against the same")
	s.EqualValues(100_000, pending(a.Enforcer, s.org), "the first hold is kept, not the first renewal Redis refused")
	a.money.flushPass(s.ctx)
	s.Equal("100000", s.sharedField(a.Enforcer, lease), "and the flush writes it")
}

func (s *PolicySuite) TestAFlushPlannedBeforeARenewalLandsBeforeIt() {
	a, _, _ := s.unfundedPair(1_000_000, manualFlush)
	leases := []uuid.UUID{newID(), newID()}
	for _, lease := range leases {
		s.Require().NoError(a.Reserve(s.owner(), lease, 100_000, time.Minute))
	}
	// The pass has taken the first amounts. Its write reaches Redis only after both renewals are
	// asked.
	plans, taken := a.money.planFlush(time.Now())
	renewed := make(chan error, len(leases))
	go func() { renewed <- a.Reserve(s.owner(), leases[0], 400_000, time.Minute) }()
	s.eventually(func() bool { return checking(a.Enforcer, leases[0]) }, time.Second, time.Millisecond)
	go func() { renewed <- a.Reserve(s.owner(), leases[1], 400_000, time.Minute) }()
	s.eventually(func() bool { return waiting(a.Enforcer, s.org) == 1 }, time.Second, time.Millisecond)
	time.Sleep(50 * time.Millisecond)
	s.Empty(renewed, "the renewals wait for the pass")

	execs := make([]rueidis.LuaExec, 0, len(plans))
	for key, plan := range plans {
		execs = append(execs, rueidis.LuaExec{Keys: []string{key}, Args: append([]string{a.money.instance}, plan.args...)})
	}
	for _, result := range holdsScript.ExecMulti(s.ctx, s.direct(), execs...) {
		s.Require().NoError(result.Error())
	}
	answers := map[string]int64{}
	for key := range plans {
		answers[key] = 0
	}
	a.money.landFlush(plans, taken, answers, nil)

	for range leases {
		s.NoError(<-renewed)
	}
	for _, lease := range leases {
		s.Equal("400000", s.sharedField(a.Enforcer, lease), "each renewal is written after the older amount")
	}
}

func (s *PolicySuite) TestARenewalWaitingOnAPassThatNeverLandsIsRefusedInTime() {
	a, _, _ := s.unfundedPair(1_000_000, manualFlush)
	lease := newID()
	s.Require().NoError(a.Reserve(s.owner(), lease, 100_000, time.Minute))
	_, taken := a.money.planFlush(time.Now())
	s.Require().Contains(taken, lease)

	started := time.Now()
	refused := a.Reserve(s.owner(), lease, 400_000, time.Minute)

	s.ErrorIs(refused, ErrSpendCheckUnavailable)
	s.Less(time.Since(started), 2*time.Second, "the wait is within the bound")
	s.EqualValues(100_000, pending(a.Enforcer, s.org), "the first is kept")
}

func (s *PolicySuite) TestAReservationSettledWhileRedisRefusesItKeepsItsCost() {
	a, b, proxyA := s.unfundedPair(1_000_000, manualFlush, keepSettled)
	s.Require().NoError(b.Reserve(s.owner(), newID(), 600_000, time.Minute))
	id := newID()
	proxyA.Held.Store(true)
	answered := make(chan error, 1)
	go func() { answered <- a.Reserve(s.owner(), id, 500_000, time.Minute) }()
	s.eventually(func() bool { return checking(a.Enforcer, id) }, time.Second, time.Millisecond)

	a.Settle(s.owner(), id, 300_000)
	proxyA.Held.Store(false)

	s.ErrorIs(<-answered, ErrNoCredits, "0.40 is left for the 0.50 asked")
	s.EqualValues(300_000, pending(a.Enforcer, s.org), "the settled cost stays")
	s.consistent(a.Enforcer, s.org)
}

func (s *PolicySuite) TestAReservationReleasedWhileRedisRefusesItStaysGone() {
	a, b, proxyA := s.unfundedPair(1_000_000, manualFlush)
	s.Require().NoError(b.Reserve(s.owner(), newID(), 600_000, time.Minute))
	lease := newID()
	s.Require().NoError(a.Reserve(s.owner(), lease, 100_000, time.Minute))
	proxyA.Held.Store(true)
	answered := make(chan error, 1)
	go func() { answered <- a.Reserve(s.owner(), lease, 500_000, time.Minute) }()
	s.eventually(func() bool { return checking(a.Enforcer, lease) }, time.Second, time.Millisecond)

	a.Release(lease)
	proxyA.Held.Store(false)

	s.ErrorIs(<-answered, ErrNoCredits, "the renewal's 0.50 does not fit in the 0.40 left")
	s.Zero(pending(a.Enforcer, s.org), "the refusal does not bring back the first hold the release let go of")
	s.consistent(a.Enforcer, s.org)
}

func (s *PolicySuite) TestNoFlushTakesAHoldWhileRedisChecksIt() {
	a, _, proxyA := s.unfundedPair(1_000_000, manualFlush)
	id := newID()
	proxyA.Held.Store(true)
	reserved := make(chan error, 1)
	go func() { reserved <- a.Reserve(s.owner(), id, 600_000, time.Minute) }()
	s.eventually(func() bool { return checking(a.Enforcer, id) }, time.Second, time.Millisecond)
	a.Release(id)

	plans, taken := a.money.planFlush(time.Now())
	failed := map[string]bool{}
	for key := range plans {
		failed[key] = true
	}
	a.money.landFlush(plans, taken, nil, failed)
	proxyA.Held.Store(false)

	s.NotContains(taken, id, "a flush taken now could land before the script's write")
	s.NoError(<-reserved, "the script admitted it before it heard of the release")
	s.Equal("600000", s.sharedField(a.Enforcer, id))
	a.money.flushPass(s.ctx)
	s.Empty(s.sharedField(a.Enforcer, id), "the release reaches Redis after the script")
	s.Zero(pending(a.Enforcer, s.org))
}

func (s *PolicySuite) TestACheckOnlyReservationCountsTheOtherRoutersHolds() {
	a, b, _ := s.unfundedPair(1_000_000, keepSettled)
	s.Require().NoError(b.Reserve(s.owner(), newID(), 300_000, time.Minute))
	id := newID()
	s.Require().NoError(a.Reserve(s.owner(), id, 400_000, time.Minute))
	a.Settle(s.owner(), id, 400_000)
	s.eventually(func() bool { return remoteHeld(a.Enforcer, s.org) == 300_000 }, 2*time.Second, 5*time.Millisecond)

	s.ErrorIs(a.Reserve(s.owner(), id, 400_000, time.Minute), ErrNoCredits, "1.00 less 0.40 here and 0.30 there leaves 0.30")
}

func (s *PolicySuite) TestACheckOnlyReservationDoesNotWaitForTheCheckOfAnother() {
	a, _, proxyA := s.unfundedPair(1_000_000, manualFlush, keepSettled)
	settled := newID()
	s.Require().NoError(a.Reserve(s.owner(), settled, 100_000, time.Minute))
	a.Settle(s.owner(), settled, 100_000)
	s.holdTurn(a, proxyA)
	defer proxyA.Held.Store(false)

	s.NoError(a.Reserve(s.owner(), settled, 100_000, time.Minute), "a recorded id holds nothing new, so memory answers it")
}

func (s *PolicySuite) TestARefusalByTheReserveScriptIsALimitHit() {
	var hits limitHits
	a, b, _ := s.unfundedPair(1_000_000, manualFlush, func(settings *Settings) { settings.LimitHits = &hits })
	s.Require().NoError(b.Reserve(s.owner(), newID(), 600_000, time.Minute))
	before := len(hits.all())

	s.Require().ErrorIs(a.Reserve(s.owner(), newID(), 500_000, time.Minute), ErrNoCredits)

	got := hits.all()[before:]
	s.Require().Len(got, 1)
	s.Equal(store.LimitNoCredit, got[0].Kind)
	s.True(got[0].Enforced)
}

func (s *PolicySuite) TestAReservationOnAStoppedEnforcerIsRefusedAsUnchecked() {
	a, _, _ := s.unfundedPair(1_000_000, manualFlush)
	a.money.stop()

	s.ErrorIs(a.Reserve(s.owner(), newID(), 100_000, time.Minute), ErrSpendCheckUnavailable)
}

func (s *PolicySuite) TestAReservationWaitingForItsTurnIsRefusedWhenTheEnforcerStops() {
	a, _, proxyA := s.unfundedPair(1_000_000, manualFlush)
	s.holdTurn(a, proxyA)
	defer proxyA.Held.Store(false)
	answered := make(chan error, 1)
	started := time.Now()
	go func() { answered <- a.Reserve(s.owner(), newID(), 100_000, time.Minute) }()
	s.eventually(func() bool { return waiting(a.Enforcer, s.org) == 1 }, time.Second, time.Millisecond)

	a.money.stop()

	s.ErrorIs(<-answered, ErrSpendCheckUnavailable)
	s.Less(time.Since(started), reserveTimeout, "at once, not at the end of its bound")
}

func (s *PolicySuite) TestAReservationWaitingForItsTurnIsAnsweredWithinOneBound() {
	s.lengthenBound()
	a, _, proxyA := s.unfundedPair(1_000_000, manualFlush)
	s.holdTurn(a, proxyA)
	defer proxyA.Held.Store(false)

	got := <-s.reserveTimed(a, newID(), 100_000)

	s.ErrorIs(got.err, ErrSpendCheckUnavailable)
	// A reservation that waited a whole bound for the turn and then took one more for its script
	// answers after two.
	s.Less(got.took, longBound*3/2, "the wait for the turn is inside the bound, not a bound of its own")
	s.Zero(waiting(a.Enforcer, s.org), "and it no longer waits")
}

// holdTurn starts a reservation of a new id on router a whose check Redis does not answer while
// proxyA is held, so it keeps the organization's turn on a.
func (s *PolicySuite) holdTurn(a *reading, proxyA *testenv.RedisProxy) {
	proxyA.Held.Store(true)
	go func() { _ = a.Reserve(s.owner(), newID(), 100_000, time.Minute) }()
	s.eventually(func() bool { return checkingAny(a.Enforcer) }, time.Second, time.Millisecond)
}

func (s *PolicySuite) TestARenewalWaitingForItsTurnWhileItsHoldIsSettledOnlyChecks() {
	a, _, proxyA := s.unfundedPair(1_000_000, manualFlush, keepSettled)
	lease := newID()
	s.Require().NoError(a.Reserve(s.owner(), lease, 100_000, time.Minute))
	s.holdTurn(a, proxyA)
	renewed := make(chan error, 1)
	go func() { renewed <- a.Reserve(s.owner(), lease, 300_000, time.Minute) }()
	s.eventually(func() bool { return waiting(a.Enforcer, s.org) == 1 }, time.Second, time.Millisecond)

	a.Settle(s.owner(), lease, 200_000)
	proxyA.Held.Store(false)

	s.NoError(<-renewed)
	s.eventually(func() bool { return !checkingAny(a.Enforcer) }, time.Second, time.Millisecond)
	s.EqualValues(200_000+100_000, pending(a.Enforcer, s.org), "the settled cost and the other check's hold, and nothing new")
}

func (s *PolicySuite) TestARenewalWaitingForItsTurnWhileItsHoldIsReleasedReservesAnew() {
	a, _, proxyA := s.unfundedPair(1_000_000, manualFlush)
	lease := newID()
	s.Require().NoError(a.Reserve(s.owner(), lease, 100_000, time.Minute))
	s.holdTurn(a, proxyA)
	renewed := make(chan error, 1)
	go func() { renewed <- a.Reserve(s.owner(), lease, 300_000, time.Minute) }()
	s.eventually(func() bool { return waiting(a.Enforcer, s.org) == 1 }, time.Second, time.Millisecond)

	a.Release(lease)
	proxyA.Held.Store(false)

	s.NoError(<-renewed)
	s.eventually(func() bool { return !checkingAny(a.Enforcer) }, time.Second, time.Millisecond)
	s.EqualValues(300_000+100_000, pending(a.Enforcer, s.org), "the renewal and the other check's hold")
	s.Equal("300000", s.sharedField(a.Enforcer, lease), "written by its own check")
}

func (s *PolicySuite) TestAReservationMemoryRefusesIsNotQueuedBehindAnotherCheck() {
	a, b, proxyA := s.unfundedPair(1_000_000)
	s.Require().NoError(b.Reserve(s.owner(), newID(), 600_000, time.Minute))
	s.eventually(func() bool { return remoteHeld(a.Enforcer, s.org) == 600_000 }, 2*time.Second, 5*time.Millisecond)
	s.holdTurn(a, proxyA)
	defer proxyA.Held.Store(false)

	s.ErrorIs(a.Reserve(s.owner(), newID(), 400_000, time.Minute), ErrNoCredits, "0.60 there and 0.10 here leave 0.30, and memory says so at once")
}

func (s *PolicySuite) TestATurnIsForgottenOnceNoReservationWantsIt() {
	a, _, _ := s.unfundedPair(1_000_000, manualFlush)
	leave, err := a.money.takeTurn(s.ctx, s.org)
	s.Require().NoError(err)

	s.Require().ErrorIs(a.Reserve(s.owner(), newID(), 100_000, time.Minute), ErrSpendCheckUnavailable, "this one gives up waiting")
	leave()

	a.money.mu.Lock()
	defer a.money.mu.Unlock()
	s.Empty(a.money.turns, "neither the turn's holder nor the reservation that gave up leaves it behind")
}

func (s *PolicySuite) TestTheWaitForAPassAndTheScriptShareOneBound() {
	s.lengthenBound()
	a, _, proxyA := s.unfundedPair(1_000_000, manualFlush)
	lease := newID()
	s.Require().NoError(a.Reserve(s.owner(), lease, 100_000, time.Minute))
	plans, taken := a.money.planFlush(time.Now())
	answered := s.reserveTimed(a, lease, 400_000)
	s.eventually(func() bool { return checking(a.Enforcer, lease) }, time.Second, time.Millisecond)
	time.Sleep(longBound * 8 / 10)

	proxyA.Held.Store(true)
	defer proxyA.Held.Store(false)
	a.money.landFlush(plans, taken, map[string]int64{}, nil)

	got := <-answered
	s.ErrorIs(got.err, ErrSpendCheckUnavailable)
	// The script gets the 0.2 of the bound that is left and answers after one bound. With a bound
	// of its own it would answer after 1.8.
	s.Less(got.took, longBound*14/10, "the script gets what is left of the bound, not a bound of its own")
}

// A reservation that gets its turn late has the rest of its bound for the script.
func (s *PolicySuite) TestAReservationThatGetsItsTurnLateHasTheRestOfItsBoundForTheScript() {
	s.lengthenBound()
	a, _, proxyA := s.unfundedPair(1_000_000, manualFlush)
	s.holdTurn(a, proxyA)
	defer proxyA.Held.Store(false)
	// The holder gives up at its own bound; this one waits for it, then its script hangs too.
	time.Sleep(longBound / 10)

	got := <-s.reserveTimed(a, newID(), 100_000)

	s.ErrorIs(got.err, ErrSpendCheckUnavailable)
	// The turn comes after 0.9 of the bound, so the script has 0.1: the answer is after one bound.
	// With a bound of its own for the script it would come after 1.9.
	s.Less(got.took, longBound*145/100, "the turn wait and the script share one bound")
}

func (s *PolicySuite) TestTheBoundOfAReservationIsHalfAFlushTimeout() {
	s.Equal(500*time.Millisecond, reserveTimeout)
}

func (s *PolicySuite) TestAReservationTheScriptRefusesLeavesNoTraceOfItsId() {
	a, b, _ := s.unfundedPair(1_000_000, manualFlush)
	s.Require().NoError(b.Reserve(s.owner(), newID(), 600_000, time.Minute))
	id := newID()

	s.Require().ErrorIs(a.Reserve(s.owner(), id, 500_000, time.Minute), ErrNoCredits)

	a.money.mu.Lock()
	defer a.money.mu.Unlock()
	s.NotContains(a.money.holdOf, id)
}

func (s *PolicySuite) TestARefusedRenewalPutsBackAHoldOfTheAppsOwnAccount() {
	a, b, _ := s.unfundedPair(1_000_000, manualFlush)
	alone := s.appInNoOrganization("-alone")
	s.T().Cleanup(func() { s.dropHolds(s.direct(), alone.CustomerID) })
	lease := newID()
	s.Require().NoError(a.Reserve(alone, lease, 100_000, time.Minute))
	a.money.flushPass(s.ctx)
	s.Require().Equal("100000", s.heldIn(alone.CustomerID, a.Enforcer, lease), "the app's own hold is shared")
	// Router a has not read this hold, so its memory admits the renewal and Redis refuses it.
	s.Require().NoError(b.Reserve(s.owner(), newID(), 600_000, time.Minute))
	a.Join(s.ctx, alone.CustomerID, s.org)

	s.Require().ErrorIs(a.Reserve(alone, lease, 500_000, time.Minute), ErrNoCredits, "the organization's renewal is refused")

	s.EqualValues(100_000, pending(a.Enforcer, appAccount(alone.CustomerID)), "the app's own hold is back")
	a.money.flushPass(s.ctx)
	s.Equal("100000", s.heldIn(alone.CustomerID, a.Enforcer, lease), "and stays in Redis after the flush")
	a.Release(lease)
	s.Zero(pending(a.Enforcer, appAccount(alone.CustomerID)), "and a release lets go of it there")
}

// A pass that landed leaves nothing for a later check of the same id to wait on.
func (s *PolicySuite) TestALandedFlushLeavesNoPassBehind() {
	a, _, _ := s.unfundedPair(1_000_000, manualFlush)
	id := newID()
	s.Require().NoError(a.Reserve(s.owner(), id, 100_000, time.Minute))
	a.Release(id)

	a.money.flushPass(s.ctx)

	a.money.mu.Lock()
	defer a.money.mu.Unlock()
	s.Empty(a.money.flushing, "no id keeps a pass that landed")
}

// A flush whose answer is lost may still have written the field, so a release later deletes it.
func (s *PolicySuite) TestAFieldAFailedFlushMayHaveWrittenIsDeletedOnRelease() {
	s.usage().Credit(s.T(), s.org, 1_000_000)
	proxy, redis := s.redis()
	a := s.sharer(redis, manualFlush)
	id := newID()
	s.Require().NoError(a.Reserve(s.owner(), id, 100_000, time.Minute))
	proxy.Held.Store(true)
	a.money.flushPass(s.ctx)
	proxy.Held.Store(false)
	s.eventually(func() bool { return s.sharedField(a.Enforcer, id) == "100000" }, 2*time.Second, 5*time.Millisecond,
		"the flush's write landed after its answer was given up")

	a.Release(id)
	a.money.flushPass(s.ctx)

	s.Empty(s.sharedField(a.Enforcer, id), "the release reaches Redis")
	s.Empty(s.hashesHolding(a.Enforcer, id), "in every hash the failed flush may have written to, the organization's and each grant's")
}

// hashesHolding lists the shared hashes of the test's organization that hold this router's field for id.
func (s *PolicySuite) hashesHolding(enforcer *Enforcer, id uuid.UUID) []string {
	client := s.direct()
	field := id.String() + ":" + enforcer.money.instance
	var holding []string
	s.eachHold(client, s.org, func(hash string) {
		has, err := client.Do(s.ctx, client.B().Hexists().Key(hash).Field(field).Build()).AsBool()
		s.Require().NoError(err)
		if has {
			holding = append(holding, hash)
		}
	})
	return holding
}

// The turn is one per organization: a turn that is held never delays another organization.
func (s *PolicySuite) TestAnotherOrganizationNeverWaitsForThisOnesTurn() {
	a, _, _ := s.unfundedPair(1_000_000, manualFlush)
	otherApp, otherOrg := "app-turn-"+uuid.NewString(), "org-turn-"+uuid.NewString()
	s.T().Cleanup(func() { s.dropHolds(s.direct(), otherOrg) })
	s.usage().Trial(s.T(), otherOrg, 1_000_000)
	s.joinTier(a, otherApp, otherOrg, openTier)
	s.read(a.Enforcer, otherOrg)
	other := routing.Owner{CustomerID: otherApp, Attribution: routing.Attribution{OrganizationID: otherOrg, APIKey: "key-a"}}
	leave, err := a.money.takeTurn(s.ctx, s.org)
	s.Require().NoError(err)
	defer leave()

	// Under a turn shared by both organizations this waits out its bound and is refused.
	s.NoError(a.Reserve(other, newID(), 100_000, time.Minute), "another organization's turn is its own")
	s.EqualValues(100_000, pending(a.Enforcer, otherOrg))
}

// A reservation whose app joins another organization while it waits for its turn holds the turn
// of the organization it left, so it is refused rather than checked beside that one's own check.
func (s *PolicySuite) TestAReservationWhoseAppMovesWhileItWaitsForItsTurnIsRefusedAsUnchecked() {
	a, _, proxyA := s.unfundedPair(1_000_000, manualFlush)
	otherApp, otherOrg := "app-turn-"+uuid.NewString(), "org-turn-"+uuid.NewString()
	s.T().Cleanup(func() { s.dropHolds(s.direct(), otherOrg) })
	s.usage().Trial(s.T(), otherOrg, 1_000_000)
	s.joinTier(a, otherApp, otherOrg, openTier)
	s.read(a.Enforcer, otherOrg)
	mover := routing.Owner{CustomerID: s.app + "-mover", Attribution: routing.Attribution{OrganizationID: s.org, APIKey: "key-a"}}
	s.joinTier(a, mover.CustomerID, s.org, openTier)
	s.eventually(func() bool { _, ok := a.decided(mover.CustomerID); return ok }, 2*time.Second, time.Millisecond, "the app's policies are read")
	s.holdTurn(a, proxyA)
	id := newID()
	answered := make(chan error, 1)
	go func() { answered <- a.Reserve(mover, id, 100_000, time.Minute) }()
	s.eventually(func() bool { return waiting(a.Enforcer, s.org) == 1 }, time.Second, time.Millisecond)

	// The app moves the way an upsert through the management API moves it.
	s.Require().NoError(s.store.Apps.Upsert(s.ctx, &store.App{ID: mover.CustomerID, OrganizationID: otherOrg, Name: mover.CustomerID}))
	a.DropOrganization("", mover.CustomerID)
	a.Join(s.ctx, mover.CustomerID, otherOrg)
	s.eventually(func() bool { return a.accountOf(mover) == otherOrg }, 2*time.Second, time.Millisecond, "the app is in the organization it joined")
	proxyA.Held.Store(false)

	s.ErrorIs(<-answered, ErrSpendCheckUnavailable, "its turn is the organization it left")
	s.Zero(pending(a.Enforcer, otherOrg), "nothing is held in the organization it joined")
	s.Empty(s.heldIn(otherOrg, a.Enforcer, id), "and nothing is written to that organization's hash")
	s.NoError(a.Reserve(mover, id, 100_000, time.Minute), "a retry takes the turn of the organization it joined")
	s.EqualValues(100_000, pending(a.Enforcer, otherOrg))
}

func (s *PolicySuite) TestTheReserveScriptCountsEveryOtherRoutersLiveHold() {
	client := s.direct()
	key := holdPrefix + ":{script-" + newID().String() + "}:organization"
	s.T().Cleanup(func() { _ = client.Do(s.ctx, client.B().Del().Key(key).Build()).Error() })
	holds := func(router string, args ...string) {
		s.Require().NoError(holdsScript.Exec(s.ctx, client, []string{key}, append([]string{router}, args...)).Error())
	}
	reserve := func(id, micros string, room int64) []int64 {
		answered, err := reserveScript.Exec(s.ctx, client, []string{key},
			[]string{"a", id, micros + ":60000", strconv.FormatInt(room, 10)}).AsIntSlice()
		s.Require().NoError(err)
		return answered
	}
	holds("b", "u1", "300:60000", "fold", "200:60000")
	holds("c", "u2", "100:60000")
	holds("a", "mine", "7000:60000")
	// This field expired in 1970. No script counts it, and only the flush's script drops it.
	s.Require().NoError(client.Do(s.ctx, client.B().Hset().Key(key).FieldValue().FieldValue("gone:b", "5000:1").Build()).Error())

	s.Equal([]int64{0, 600}, reserve("new", "401", 1_000), "the other routers' 600 leave 400; this router's own field is its room's")
	s.Equal([]int64{1, 600}, reserve("new", "400", 1_000), "an estimate equal to what is left is written")
	s.Equal([]int64{1, 300}, reserve("u1", "700", 1_000), "another router's hold of the same id is not counted")
	fresh := key + ":fresh"
	s.T().Cleanup(func() { _ = client.Do(s.ctx, client.B().Del().Key(fresh).Build()).Error() })
	s.Require().NoError(reserveScript.Exec(s.ctx, client, []string{fresh}, []string{"a", "new", "1:60000", "1"}).Error())
	expires, err := client.Do(s.ctx, client.B().Pttl().Key(fresh).Build()).AsInt64()
	s.Require().NoError(err)
	s.Positive(expires, "a hash the script made expires with its last field")
	kept, err := client.Do(s.ctx, client.B().Hexists().Key(key).Field("gone:b").Build()).AsBool()
	s.Require().NoError(err)
	s.True(kept, "the reserve script leaves the expired field to the flush")
	values, err := holdsScript.Exec(s.ctx, client, []string{key}, []string{"b"}).AsIntSlice()
	s.Require().NoError(err)
	s.Equal([]int64{100 + 7_000 + 400 + 700, 6}, values, "a router on the flush alone reads what the script wrote")
	kept, err = client.Do(s.ctx, client.B().Hexists().Key(key).Field("gone:b").Build()).AsBool()
	s.Require().NoError(err)
	s.False(kept, "and the flush drops the expired field")
}

func (s *PolicySuite) TestTheReserveScriptNeverLowersThisRoutersFieldForTheId() {
	client := s.direct()
	key := holdPrefix + ":{script-" + newID().String() + "}:organization"
	s.T().Cleanup(func() { _ = client.Do(s.ctx, client.B().Del().Key(key).Build()).Error() })
	s.Require().NoError(holdsScript.Exec(s.ctx, client, []string{key}, []string{"a", "lease", "7000:60000"}).Error())

	answered, err := reserveScript.Exec(s.ctx, client, []string{key}, []string{"a", "lease", "300:1000", "10000"}).AsIntSlice()

	s.Require().NoError(err)
	s.Equal([]int64{1, 0}, answered, "the smaller renewal is admitted")
	value, err := client.Do(s.ctx, client.B().Hget().Key(key).Field("lease:a").Build()).ToString()
	s.Require().NoError(err)
	micros, expires, _ := strings.Cut(value, ":")
	s.Equal("7000", micros, "the field keeps the larger amount")
	at, err := client.Do(s.ctx, client.B().Time().Build()).AsStrSlice()
	s.Require().NoError(err)
	now, _ := strconv.ParseInt(at[0], 10, 64)
	until, _ := strconv.ParseInt(expires, 10, 64)
	s.Greater(until, now*1000+30_000, "and the later expiry, as the first was to live a minute")
}

// countedPair is unfundedPair with router a's round trips to Redis counted, once a has read
// router b's hold of held.
func (s *PolicySuite) countedPair(balance, held int64) (a *reading, counted *roundTrips) {
	s.usage().Trial(s.T(), s.org, balance)
	_, redisA := s.redis()
	_, redisB := s.redis()
	counted = &roundTrips{}
	a = s.sharer(rueidishook.WithHook(redisA, counted), manualFlush)
	b := s.sharer(redisB, manualFlush)
	s.Require().NoError(b.Reserve(s.owner(), newID(), held, time.Minute))
	a.money.flushPass(s.ctx)
	s.Require().EqualValues(held, remoteHeld(a.Enforcer, s.org))
	return a, counted
}

func (s *PolicySuite) TestAReservationMemoryRefusesNeverAsksRedis() {
	a, counted := s.countedPair(1_000_000, 600_000)
	before := counted.sent.Load()

	s.ErrorIs(a.Reserve(s.owner(), newID(), 400_001, time.Minute), ErrNoCredits, "the other router's 0.60, as last read, leaves 0.40")

	s.Zero(counted.sent.Load()-before, "refused from memory, as on main")
}

func (s *PolicySuite) TestAReservationMemoryAdmitsAsksRedisOnce() {
	a, counted := s.countedPair(1_000_000, 600_000)
	before := counted.sent.Load()

	s.NoError(a.Reserve(s.owner(), newID(), 400_000, time.Minute))

	s.EqualValues(1, counted.sent.Load()-before, "one round trip, the script")
}

func (s *PolicySuite) TestAFundedReservationNeverAsksRedis() {
	_, redis := s.redis()
	counted := &roundTrips{}
	s.usage().Credit(s.T(), s.org, 1_000_000)
	enforcer := s.sharer(rueidishook.WithHook(redis, counted), manualFlush)
	before := counted.sent.Load()

	s.NoError(enforcer.Reserve(s.owner(), newID(), 900_000, time.Minute))
	s.NoError(enforcer.Reserve(s.owner(), newID(), 900_000, time.Minute), "a funded account may overshoot on its last unit")

	s.Zero(counted.sent.Load()-before, "answered from memory")
}

func (s *PolicySuite) TestAnUnfundedReservationInShadowIsAnsweredFromMemory() {
	a, b, _ := s.unfundedPair(1_000_000, func(settings *Settings) { settings.Mode = config.LimitsShadow })
	s.Require().NoError(a.Reserve(s.owner(), newID(), 600_000, time.Minute))
	s.eventually(func() bool { return remoteHeld(b.Enforcer, s.org) == 600_000 }, 2*time.Second, 5*time.Millisecond)

	s.NoError(b.Reserve(s.owner(), newID(), 500_000, time.Minute), "logged, not refused")

	s.EqualValues(500_000, pending(b.Enforcer, s.org), "and held")
	s.Contains(b.logs.String(), "would refuse")
	s.Contains(b.logs.String(), "reason=no_credit", "counting what the other router last flushed")
}

func (s *PolicySuite) TestAnUnfundedReservationWithLimitsOffHoldsNothing() {
	s.usage().Trial(s.T(), s.org, 1_000_000)
	proxy, redis := s.redis()
	enforcer := s.billed(sharing(redis), func(settings *Settings) { settings.Mode = config.LimitsOff })
	s.joinTier(enforcer, s.app, s.org, openTier)
	proxy.Held.Store(true)
	defer proxy.Held.Store(false)

	started := time.Now()
	s.NoError(enforcer.Reserve(s.owner(), newID(), 2_000_000, time.Minute))

	s.Less(time.Since(started), reserveTimeout, "limits off ask Redis nothing")
	s.Zero(pending(enforcer.Enforcer, s.org))
}

func (s *PolicySuite) TestAnUnreadUnfundedReservationIsAnsweredFromMemory() {
	s.usage().Trial(s.T(), s.org, 1_000_000)
	proxy, redis := s.redis()
	enforcer := s.billed(sharing(redis), manualFlush)
	s.T().Cleanup(func() { s.dropHolds(s.direct(), s.org) })
	enforcer.front.standingsDown.Store(true)
	s.joinTier(enforcer, s.app, s.org, openTier)
	proxy.Held.Store(true)
	defer proxy.Held.Store(false)

	started := time.Now()
	err := enforcer.Reserve(s.owner(), newID(), 2_000_000, time.Minute)

	s.NoError(err, "no standing yet, so no balance to check")
	s.Less(time.Since(started), reserveTimeout, "an unread standing asks Redis nothing")
	s.EqualValues(2_000_000, pending(enforcer.Enforcer, s.org))
}

func (s *PolicySuite) TestTheRequestCostCapRefusesAnUnfundedReservationWithoutRedis() {
	s.usage().SetLimits(s.T(), s.org, usage.Limits{MaxRequestCostMicros: new(int64(500_000))})
	a, _, proxyA := s.unfundedPair(1_000_000)
	proxyA.Held.Store(true)
	defer proxyA.Held.Store(false)

	started := time.Now()
	err := a.Reserve(s.owner(), newID(), 500_001, time.Minute)

	s.ErrorIs(err, ErrSystemLimit)
	s.Less(time.Since(started), reserveTimeout, "the cap refuses before Redis is asked")
	s.Zero(pending(a.Enforcer, s.org))
}

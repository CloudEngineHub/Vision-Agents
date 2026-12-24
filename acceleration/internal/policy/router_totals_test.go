package policy

import (
	"math"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/redis/rueidis"
	"github.com/stretchr/testify/suite"

	"github.com/GetStream/Vision-Agents/acceleration/internal/routing"
	"github.com/GetStream/Vision-Agents/acceleration/internal/store"
	"github.com/GetStream/Vision-Agents/acceleration/internal/usage"
)

// RouterTotalsSuite checks what a router sends as its total under each shared key, with no Redis:
// the plans of the flush and the tracker behind them.
type RouterTotalsSuite struct {
	suite.Suite
	now time.Time
}

func TestRouterTotalsSuite(t *testing.T) { suite.Run(t, new(RouterTotalsSuite)) }

func (s *RouterTotalsSuite) SetupTest() { s.now = time.Now() }

const (
	// heldUser is a user of heldApp, and otherOrg an organization a hold can move to.
	heldUser = "user-1"
	otherOrg = "org-2"
	// cappedTotal is the largest total totals.lua takes, for a minute, at version 2.
	cappedTotal = "999999999999999:60000:2"
)

// noRedis stands in for the shared Redis of a test that only plans flushes, so holds are noted as
// changed. Any call to it panics.
type noRedis struct{ rueidis.Client }

// sharer is an enforcer that notes its holds' changes for a flush, which the test plans by hand.
func (s *RouterTotalsSuite) sharer() (*Enforcer, *account) {
	e, acct := holding(s.T())
	e.money.settings.Holds = noRedis{}
	e.money.settings.HoldRefresh, e.money.settings.Fresh, e.money.settings.Idle = time.Hour, time.Second, time.Hour
	e.money.refreshedAt = s.now
	return e, acct
}

// total parses a total as totals.lua takes it.
func (s *RouterTotalsSuite) total(value string) (micros, ttl int64, version uint64) {
	parts := strings.Split(value, ":")
	s.Require().Len(parts, 3, value)
	micros, err := strconv.ParseInt(parts[0], 10, 64)
	s.Require().NoError(err)
	ttl, err = strconv.ParseInt(parts[1], 10, 64)
	s.Require().NoError(err)
	version, err = strconv.ParseUint(parts[2], 10, 64)
	s.Require().NoError(err)
	return micros, ttl, version
}

// flush plans a pass, lands it as if every key was written, and returns each key's total in micros.
func (s *RouterTotalsSuite) flush(e *Enforcer) map[string]int64 {
	plans, taken := e.money.planFlush(s.now)
	answers := map[string]int64{}
	sent := map[string]int64{}
	for key, plan := range plans {
		answers[key] = 0
		sent[key], _, _ = s.total(plan.total)
	}
	e.money.landFlush(plans, taken, answers, nil)
	return sent
}

func orgKey(organization string) string {
	return HoldKey(usage.SubjectRef{OrganizationID: organization, Subject: usage.SubjectOrganization})
}

func appKey(organization, app string) string {
	return HoldKey(usage.SubjectRef{OrganizationID: organization, Subject: usage.SubjectApp, AppID: app})
}

func userKey(organization, app, user string) string {
	return HoldKey(usage.SubjectRef{OrganizationID: organization, Subject: usage.SubjectUser, AppID: app, UserID: user})
}

func (s *RouterTotalsSuite) TestAFlushSendsTheSumOfTheHoldsUnderEachKey() {
	e, _ := s.sharer()
	spend(e, 300)
	spend(e, 200)

	sent := s.flush(e)

	s.EqualValues(500, sent[orgKey(heldOrg)], "both holds count under the organization")
}

func (s *RouterTotalsSuite) TestAKeyGetsACallWhenOnlyItsTotalChanged() {
	e, _ := s.sharer()
	e.money.settings.HoldRefresh = 100 * time.Hour
	spend(e, 300)
	s.flush(e)

	// The hold's share stops with no change noted for it.
	plans, _ := e.money.planFlush(s.now.Add(2 * e.money.settings.PendingTTL))

	s.Require().Contains(plans, orgKey(heldOrg), "the lower total is sent though no hold changed")
	micros, _, _ := s.total(plans[orgKey(heldOrg)].total)
	s.Zero(micros)
	s.Empty(plans[orgKey(heldOrg)].args, "and no field of a hold changes")
}

func (s *RouterTotalsSuite) TestAKeyWhoseCallFailedIsSentAgain() {
	e, _ := s.sharer()
	spend(e, 300)
	plans, taken := e.money.planFlush(s.now)
	failed := map[string]bool{}
	for key := range plans {
		failed[key] = true
	}
	e.money.landFlush(plans, taken, nil, failed)
	e.money.mu.Lock()
	clear(e.money.dirty)
	e.money.mu.Unlock()

	again, _ := e.money.planFlush(s.now)

	s.Require().Contains(again, orgKey(heldOrg), "the whole total goes again, with no hold left to write")
	micros, _, _ := s.total(again[orgKey(heldOrg)].total)
	s.EqualValues(300, micros)
}

func (s *RouterTotalsSuite) TestAWrittenKeyIsNotSentAgainUntilItChanges() {
	e, _ := s.sharer()
	spend(e, 300)
	s.flush(e)

	plans, _ := e.money.planFlush(s.now)

	s.Empty(plans, "nothing changed and no refresh is due")
}

func (s *RouterTotalsSuite) TestARefreshSendsZeroForAKeyWithNoHoldAndSkipsAnIdleAccount() {
	e, acct := s.sharer()
	acct.used = s.now
	idle := "org-idle"
	e.Settle(routing.Owner{CustomerID: "app-2", Attribution: routing.Attribution{OrganizationID: idle}}, uuid.Must(uuid.NewV7()), 400)
	s.flush(e)
	e.money.refreshedAt = s.now.Add(-2 * e.money.settings.HoldRefresh)
	e.money.accounts[idle].used = s.now.Add(-2 * e.money.settings.Idle)

	sent := s.flush(e)

	s.Contains(sent, orgKey(heldOrg), "a key in use with no hold gets its total too")
	s.Zero(sent[orgKey(heldOrg)])
	s.NotContains(sent, orgKey(idle), "the refresh reads no key of an idle account, as before")
}

func (s *RouterTotalsSuite) TestARefreshSendsTheTotalOnEveryKeyItReads() {
	e, acct := s.sharer()
	acct.used, acct.limited = s.now, true
	owner := routing.Owner{CustomerID: heldApp, Attribution: routing.Attribution{OrganizationID: heldOrg, UserID: heldUser}}
	id := uuid.Must(uuid.NewV7())
	e.Settle(owner, id, 400)
	h := acct.holds[id]
	h.grants, h.granted = []int64{42}, true
	acct.grants = []grantState{{grant: store.LimitGrant{ID: 42}}}
	acct.subjects = map[string]*subjectSpend{}
	for _, counter := range h.subjects {
		acct.subjects[counter] = &subjectSpend{used: s.now}
	}
	s.flush(e)
	e.money.refreshedAt = s.now.Add(-2 * e.money.settings.HoldRefresh)

	sent := s.flush(e)

	s.Equal(map[string]int64{orgKey(heldOrg): 400, appKey(heldOrg, heldApp): 400, userKey(heldOrg, heldApp, heldUser): 400, grantKey(heldOrg, 42): 400}, sent,
		"the organization, each limited subject and the grant, each with the hold")
}

func (s *RouterTotalsSuite) TestARefreshOfManyUsersOfAnOrganizationWithNoLimitsMakesOneCallAsBefore() {
	e, acct := s.sharer()
	for i := range 10_000 {
		owner := routing.Owner{CustomerID: heldApp, Attribution: routing.Attribution{OrganizationID: heldOrg, UserID: "user-" + strconv.Itoa(i)}}
		e.Settle(owner, uuid.Must(uuid.NewV7()), 100)
	}
	s.flush(e)
	acct.used = s.now
	e.money.refreshedAt = s.now.Add(-2 * e.money.settings.HoldRefresh)

	refresh, _ := e.money.planFlush(s.now)

	s.Len(refresh, 1, "the organization's key, as the release before plans")
	s.Require().Contains(refresh, orgKey(heldOrg))
	micros, _, _ := s.total(refresh[orgKey(heldOrg)].total)
	s.EqualValues(1_000_000, micros)
}

func (s *RouterTotalsSuite) TestEveryPassCarriesANewerVersion() {
	e, _ := s.sharer()
	spend(e, 300)
	first, _ := e.money.planFlush(s.now)

	second, _ := e.money.planFlush(s.now)

	_, _, older := s.total(first[orgKey(heldOrg)].total)
	_, _, newer := s.total(second[orgKey(heldOrg)].total)
	s.Greater(newer, older, "a pass planned later is never written over by one planned before")
}

func (s *RouterTotalsSuite) TestAGrantedHoldCountsUnderItsGrantUntilItIsLetGo() {
	e, acct := s.sharer()
	id := spend(e, 300)
	acct.holds[id].grants, acct.holds[id].granted = []int64{42}, true
	grant := grantKey(heldOrg, 42)
	s.EqualValues(300, s.flush(e)[grant], "it counts under its grant")

	acct.holds[id].granted, acct.holds[id].grantsLetGo = false, s.now.Add(-3*e.money.settings.Fresh)
	e.money.touch(heldOrg, id, s.now)

	sent := s.flush(e)
	s.Contains(sent, grant)
	s.Zero(sent[grant], "once let go here and on every router's read, the grant's total drops")
	s.EqualValues(300, sent[orgKey(heldOrg)], "while it still counts under the organization")
}

func (s *RouterTotalsSuite) TestAHoldThatMovesLeavesTheTotalsOfItsOldAccount() {
	e, acct := s.sharer()
	id := spend(e, 300)
	s.flush(e)
	moved := otherOrg
	e.money.accounts[moved] = &account{holds: map[uuid.UUID]*hold{id: acct.holds[id]}}
	delete(acct.holds, id)
	e.money.holdOf[id] = moved
	held := e.money.accounts[moved].holds[id]
	held.subjects = []string{usage.SubjectRef{OrganizationID: moved, Subject: usage.SubjectOrganization}.Key(usage.CounterPrefix)}
	e.money.touch(moved, id, s.now)

	sent := s.flush(e)

	s.Contains(sent, orgKey(heldOrg))
	s.Zero(sent[orgKey(heldOrg)], "the old organization's total drops")
	s.EqualValues(300, sent[orgKey(moved)], "and the new one counts it")
}

func (s *RouterTotalsSuite) TestAFoldKeepsTheTotalItsHoldsHad() {
	e, acct := s.sharer()
	first, second := spend(e, 300), spend(e, 200)
	s.flush(e)
	e.money.mu.Lock()
	s.Require().True(e.money.fold(acct, first))
	s.Require().True(e.money.fold(acct, second))
	e.money.mu.Unlock()

	sent := s.flush(e)

	s.EqualValues(500, sent[orgKey(heldOrg)], "the folded holds count once, under the hold they joined")
}

func (s *RouterTotalsSuite) TestATotalLivesUntilItsLongestShareStops() {
	var t totals
	key, a, b := orgKey(heldOrg), uuid.New(), uuid.New()
	t.keep(a, map[string]share{key: {micros: 100, until: s.now.Add(time.Minute)}}, 1)
	t.keep(b, map[string]share{key: {micros: 200, until: s.now.Add(10 * time.Minute)}}, 1)

	micros, ttl, _ := s.total(t.value(key, s.now, 1))
	s.EqualValues(300, micros)
	s.EqualValues((10 * time.Minute).Milliseconds(), ttl, "it lives as long as the longest share")

	t.keep(b, map[string]share{key: {micros: 200, until: s.now.Add(2 * time.Minute)}}, 2)
	_, ttl, _ = s.total(t.value(key, s.now, 2))
	s.EqualValues((2 * time.Minute).Milliseconds(), ttl, "and no longer once that share is shorter")
}

func (s *RouterTotalsSuite) TestAShareThatStopsLowersTheTotal() {
	var t totals
	key, a, b := orgKey(heldOrg), uuid.New(), uuid.New()
	t.keep(a, map[string]share{key: {micros: 100, until: s.now.Add(time.Second)}}, 1)
	t.keep(b, map[string]share{key: {micros: 200, until: s.now.Add(time.Minute)}}, 1)
	t.written(key, 1)

	t.expire(s.now.Add(2*time.Second), 2)

	micros, ttl, _ := s.total(t.value(key, s.now.Add(2*time.Second), 2))
	s.EqualValues(200, micros)
	s.EqualValues((58 * time.Second).Milliseconds(), ttl)
	s.True(t.unsent[key], "so the lower total is sent")
}

func (s *RouterTotalsSuite) TestAShareMadeLongerIsNotDroppedAtItsFirstEnd() {
	var t totals
	key, a := orgKey(heldOrg), uuid.New()
	t.keep(a, map[string]share{key: {micros: 100, until: s.now.Add(time.Second)}}, 1)
	t.keep(a, map[string]share{key: {micros: 100, until: s.now.Add(time.Minute)}}, 2)

	t.expire(s.now.Add(2*time.Second), 3)

	micros, _, _ := s.total(t.value(key, s.now.Add(2*time.Second), 3))
	s.EqualValues(100, micros, "a renewed lease counts until its new end")
}

func (s *RouterTotalsSuite) TestATotalLivesAtMostADay() {
	var t totals
	key := orgKey(heldOrg)
	t.keep(uuid.New(), map[string]share{key: {micros: 100, until: s.now.Add(48 * time.Hour)}}, 1)

	_, ttl, _ := s.total(t.value(key, s.now, 1))

	s.EqualValues(86_400_000, ttl, "the most totals.lua takes, so the script never refuses the write")
}

func (s *RouterTotalsSuite) TestATotalOfNothingIsZero() {
	var t totals

	s.Equal("0:1:7", t.value(orgKey(heldOrg), s.now, 7), "a total of 0 removes the router's field")
}

func (s *RouterTotalsSuite) TestARaisedShareKeepsTheLargerAmountAndEnd() {
	var t totals
	key, a := orgKey(heldOrg), uuid.New()
	t.keep(a, map[string]share{key: {micros: 800, until: s.now.Add(time.Minute)}}, 1)

	t.raise(key, a, share{micros: 300, until: s.now.Add(2 * time.Minute)}, 2)

	micros, ttl, _ := s.total(t.value(key, s.now, 2))
	s.EqualValues(800, micros, "a renewal for less counts the first amount until a flush writes it")
	s.EqualValues((2 * time.Minute).Milliseconds(), ttl, "and the later end")
	t.raise(key, a, share{micros: 900, until: s.now.Add(30 * time.Second)}, 3)
	micros, ttl, _ = s.total(t.value(key, s.now, 3))
	s.EqualValues(900, micros)
	s.EqualValues((2 * time.Minute).Milliseconds(), ttl, "a larger renewal for less time keeps the later end")
}

func (s *RouterTotalsSuite) TestAKeyChangedAfterAPassWasPlannedStaysUnsent() {
	var t totals
	key, id := orgKey(heldOrg), uuid.New()
	t.keep(id, map[string]share{key: {micros: 100, until: s.now.Add(time.Minute)}}, 3)

	t.written(key, 2)

	s.True(t.unsent[key], "the pass that landed did not carry the change")
	t.written(key, 3)
	s.False(t.unsent[key])
	t.keep(id, nil, 5)
	t.written(key, 4)
	s.True(t.unsent[key], "nor a share taken away after it")
}

func (s *RouterTotalsSuite) TestAShareEndingNowHasStopped() {
	var t totals
	key := orgKey(heldOrg)
	t.keep(uuid.New(), map[string]share{key: {micros: 100, until: s.now.Add(time.Second)}}, 1)

	t.expire(s.now.Add(time.Second), 2)

	s.Equal("0:1:2", t.value(key, s.now.Add(time.Second), 2), "as the flush stops sharing a hold at its end")
}

func (s *RouterTotalsSuite) TestAKeyWithNoShareIsForgottenOnceItsZeroIsWritten() {
	var t totals
	key, a := orgKey(heldOrg), uuid.New()
	t.keep(a, map[string]share{key: {micros: 100, until: s.now.Add(time.Minute)}}, 1)
	t.keep(a, nil, 2)
	s.Contains(t.keys, key, "its zero is not written yet")

	t.written(key, 2)

	s.NotContains(t.keys, key)
	s.NotContains(t.of, a)
}

func (s *RouterTotalsSuite) TestARenewedLeaseNeverGrowsTheHeapsPastABound() {
	var t totals
	key, lease, other := orgKey(heldOrg), uuid.New(), uuid.New()
	t.keep(other, map[string]share{key: {micros: 50, until: s.now.Add(time.Hour)}}, 1)
	for i := range 5_000 {
		t.keep(lease, map[string]share{key: {micros: 100, until: s.now.Add(time.Minute + time.Duration(i)*time.Millisecond)}}, uint64(i+2))
	}

	s.LessOrEqual(len(t.ends.items), 2*2+1024, "two shares")
	s.LessOrEqual(len(t.keys[key].latest.items), 2*2+16)
	micros, ttl, _ := s.total(t.value(key, s.now, 6_000))
	s.EqualValues(150, micros)
	s.EqualValues(time.Hour.Milliseconds(), ttl)
	t.expire(s.now.Add(2*time.Minute), 6_001)
	micros, _, _ = s.total(t.value(key, s.now.Add(2*time.Minute), 6_001))
	s.EqualValues(50, micros, "the lease's last end still lowers the total after the heaps were rebuilt")
}

func (s *RouterTotalsSuite) TestHoldsThatComeAndGoNeverGrowTheHeapsPastABound() {
	var t totals
	key, kept := orgKey(heldOrg), uuid.New()
	t.keep(kept, map[string]share{key: {micros: 50, until: s.now.Add(time.Hour)}}, 1)
	for i := range 5_000 {
		id := uuid.New()
		t.keep(id, map[string]share{key: {micros: 100, until: s.now.Add(time.Minute)}}, uint64(2*i+2))
		t.keep(id, nil, uint64(2*i+3))
	}

	s.LessOrEqual(len(t.ends.items), 2*1+1024, "one share is left")
	s.Equal("50:3600000:20000", t.value(key, s.now, 20_000))
}

func (s *RouterTotalsSuite) TestAShareOfMoreThanFifteenDigitsIsSentAsTheLargestTotalTheScriptTakes() {
	var t totals
	key := orgKey(heldOrg)
	t.keep(uuid.New(), map[string]share{key: {micros: 2_000_000_000_000_000, until: s.now.Add(time.Minute)}}, 1)

	s.Equal(cappedTotal, t.value(key, s.now, 2), "totals.lua refuses a 16th digit, and the whole call with it")
}

func (s *RouterTotalsSuite) TestSharesThatAddUpPastFifteenDigitsAreSentAsTheLargestTotal() {
	var t totals
	key := orgKey(heldOrg)
	t.keep(uuid.New(), map[string]share{key: {micros: 600_000_000_000_000, until: s.now.Add(time.Minute)}}, 1)
	t.keep(uuid.New(), map[string]share{key: {micros: 600_000_000_000_000, until: s.now.Add(time.Minute)}}, 1)

	s.Equal(cappedTotal, t.value(key, s.now, 2))
}

func (s *RouterTotalsSuite) TestSharesThatAddUpPastInt64AreNeverSentAsZero() {
	var t totals
	key := orgKey(heldOrg)
	t.keep(uuid.New(), map[string]share{key: {micros: math.MaxInt64, until: s.now.Add(time.Minute)}}, 1)
	t.keep(uuid.New(), map[string]share{key: {micros: math.MaxInt64, until: s.now.Add(time.Minute)}}, 1)

	s.Equal(cappedTotal, t.value(key, s.now, 2), "a 0 would remove the router's field")
}

func (s *RouterTotalsSuite) TestTheSumIsExactAgainOnceSharesPastInt64Leave() {
	var t totals
	key, big, other, small := orgKey(heldOrg), uuid.New(), uuid.New(), uuid.New()
	t.keep(big, map[string]share{key: {micros: math.MaxInt64, until: s.now.Add(time.Minute)}}, 1)
	t.keep(other, map[string]share{key: {micros: math.MaxInt64, until: s.now.Add(time.Minute)}}, 1)
	// The three shares add up to exactly 2^64.
	t.keep(small, map[string]share{key: {micros: 2, until: s.now.Add(time.Minute)}}, 1)
	s.Equal(cappedTotal, t.value(key, s.now, 2), "a sum with no low bits left is still past the cap")

	t.keep(big, nil, 3)
	t.keep(other, nil, 3)

	s.Equal("2:60000:4", t.value(key, s.now, 4), "the small share is what is left")
}

// share puts a share of a hold of its own under key in the router's totals, as a pass would.
func (s *RouterTotalsSuite) share(e *Enforcer, key string, sh share) {
	m := &e.money
	m.mu.Lock()
	defer m.mu.Unlock()
	m.version++
	m.totals.keep(uuid.New(), map[string]share{key: sh}, m.version)
}

// check starts a trial check of a new hold of micros, as reserve does under m.mu: the hold is
// touched first, then the check starts. The lock is let go even when the check panics.
func (s *RouterTotalsSuite) check(e *Enforcer, acct *account, micros int64) *sharedCheck {
	m := &e.money
	id := uuid.Must(uuid.NewV7())
	held := &hold{micros: micros, expires: time.Now().Add(time.Minute)}
	m.mu.Lock()
	defer m.mu.Unlock()
	acct.holds[id] = held
	m.holdOf[id] = heldOrg
	m.touch(heldOrg, id, time.Now())
	return m.startCheck(sharedCheck{key: heldOrg, id: id, held: held})
}

func (s *RouterTotalsSuite) TestACheckSendsAtMostTheLargestTotalTheScriptTakes() {
	e, acct := s.sharer()
	s.share(e, orgKey(heldOrg), share{micros: 2_000_000_000_000_000, until: time.Now().Add(time.Hour)})

	c := s.check(e, acct, 500)

	micros, _, _ := strings.Cut(c.total, ":")
	s.Equal("999999999999999", micros, "the trial check's total is capped as a flush's is")
}

func (s *RouterTotalsSuite) TestAShareACheckExpiresAfterAPassWasPlannedStaysUnsentWhenThePassLands() {
	e, acct := s.sharer()
	m := &e.money
	other := orgKey(otherOrg)
	ended := time.Now().Add(-time.Millisecond)
	s.share(e, other, share{micros: 100, until: ended})
	s.share(e, other, share{micros: 200, until: time.Now().Add(time.Hour)})
	// The pass is planned before the short share ends, so it carries both shares.
	plans, taken := m.planFlush(ended.Add(-time.Minute))
	s.Require().Contains(plans, other)
	micros, _, _ := s.total(plans[other].total)
	s.Require().EqualValues(300, micros)

	s.check(e, acct, 50)
	answers := map[string]int64{}
	for key := range plans {
		answers[key] = 0
	}
	m.landFlush(plans, taken, answers, nil)

	s.True(m.totals.unsent[other], "the check took the ended share out after the pass carried it, so the lower total still goes")
}

func (s *RouterTotalsSuite) TestEachKeysFieldAndTotalLiveUntilTheHoldsShareThereEnds() {
	e, acct := s.sharer()
	id := spend(e, 300)
	h := acct.holds[id]
	h.grants, h.granted = []int64{42}, true

	plans, _ := e.money.planFlush(s.now)

	subject := e.money.sharedUntil(h).Sub(s.now).Milliseconds()
	grant := e.money.grantSharedUntil(h).Sub(s.now).Milliseconds()
	s.Require().NotEqual(subject, grant, "a granted hold is shared longer under its grant")
	s.Equal([]string{id.String(), "300:" + strconv.FormatInt(subject, 10)}, plans[orgKey(heldOrg)].args, "the field under the organization, as before")
	_, ttl, _ := s.total(plans[orgKey(heldOrg)].total)
	s.EqualValues(subject, ttl, "and the total there")
	s.Equal([]string{id.String(), "300:" + strconv.FormatInt(grant, 10)}, plans[grantKey(heldOrg, 42)].args, "the field under the grant, as before")
	_, ttl, _ = s.total(plans[grantKey(heldOrg, 42)].total)
	s.EqualValues(grant, ttl, "and the total there")
}

func (s *RouterTotalsSuite) TestAShareEndingWithinAMillisecondIsSentWithATTLOfOne() {
	var t totals
	key := orgKey(heldOrg)
	t.keep(uuid.New(), map[string]share{key: {micros: 100, until: s.now.Add(500 * time.Microsecond)}}, 1)

	s.Equal("100:1:2", t.value(key, s.now, 2), "totals.lua refuses a ttl of 0, and the whole call with it")
}

func (s *RouterTotalsSuite) TestAHoldThatMovesLeavesEveryKeyOfItsOldAccount() {
	var t totals
	id, until := uuid.New(), s.now.Add(time.Minute)
	old := []string{
		orgKey(heldOrg),
		appKey(heldOrg, heldApp),
		userKey(heldOrg, heldApp, heldUser),
	}
	t.keep(id, map[string]share{old[0]: {100, until}, old[1]: {100, until}, old[2]: {100, until}}, 1)

	t.keep(id, map[string]share{orgKey(otherOrg): {100, until}}, 2)

	s.Equal("0:1:3", t.value(old[0], s.now, 3))
	s.Equal("0:1:3", t.value(old[1], s.now, 3))
	s.Equal("0:1:3", t.value(old[2], s.now, 3))
	s.Equal("100:60000:3", t.value(orgKey(otherOrg), s.now, 3))
}

func (s *RouterTotalsSuite) TestEveryKeyWhoseShareStoppedGetsACall() {
	e, _ := s.sharer()
	e.money.settings.HoldRefresh = 100 * time.Hour
	spend(e, 300)
	s.flush(e)

	plans, _ := e.money.planFlush(s.now.Add(2 * e.money.settings.PendingTTL))

	app := appKey(heldOrg, heldApp)
	s.Require().Contains(plans, orgKey(heldOrg))
	s.Require().Contains(plans, app)
	micros, _, _ := s.total(plans[orgKey(heldOrg)].total)
	s.Zero(micros, "the organization's total drops")
	micros, _, _ = s.total(plans[app].total)
	s.Zero(micros, "and the app's")
}

func (s *RouterTotalsSuite) TestACompactedHeapKeepsTheEndOfEveryShare() {
	var t totals
	key, lease := orgKey(heldOrg), uuid.New()
	t.keep(uuid.New(), map[string]share{key: {micros: 10, until: s.now.Add(time.Hour)}}, 1)
	t.keep(uuid.New(), map[string]share{key: {micros: 20, until: s.now.Add(2 * time.Hour)}}, 1)
	for i := range 5_000 {
		t.keep(lease, map[string]share{key: {micros: 100, until: s.now.Add(time.Minute + time.Duration(i)*time.Millisecond)}}, uint64(i+2))
	}

	k := t.keys[key]
	s.Require().Len(k.shares, 3)
	for id := range k.shares {
		s.True(slices.ContainsFunc(t.ends.items, func(e expiry) bool { return e.id == id && k.live(e) }), "an end for every share")
		s.True(slices.ContainsFunc(k.latest.items, func(e expiry) bool { return e.id == id && k.live(e) }), "a latest end for every share")
	}
	t.expire(s.now.Add(90*time.Minute), 6_000)
	s.Equal("20:1800000:6000", t.value(key, s.now.Add(90*time.Minute), 6_000), "the lease and the first share have ended")
}

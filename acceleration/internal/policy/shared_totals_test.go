//go:build integration

package policy

import (
	"strconv"
	"strings"
	"time"

	"github.com/google/uuid"
	"github.com/redis/rueidis"

	"github.com/GetStream/Vision-Agents/acceleration/internal/routing"
)

// dropTotals deletes every hash of the routers' totals of the organization, as Redis losing its
// data does to it, and nothing of anyone else's.
func (s *PolicySuite) dropTotals(client rueidis.Client, organization string) int {
	dropped := 0
	s.eachKey(client, holdTotalsPrefix, organization, func(hash string) {
		s.Require().NoError(client.Do(s.ctx, client.B().Del().Key(hash).Build()).Error())
		dropped++
	})
	return dropped
}

// redisMillis is the shared Redis's clock, in unix ms.
func (s *PolicySuite) redisMillis(client rueidis.Client) int64 {
	clock, err := client.Do(s.ctx, client.B().Time().Build()).AsStrSlice()
	s.Require().NoError(err)
	seconds, _ := strconv.ParseInt(clock[0], 10, 64)
	micros, _ := strconv.ParseInt(clock[1], 10, 64)
	return seconds*1000 + micros/1000
}

// heldByRouter returns what each router holds under every shared key of the organization that has a
// live hold. It reads both formats: the per-hold fields, which routers read today, and the router's
// total. Both maps use the hold keys, so they compare.
func (s *PolicySuite) heldByRouter(organization string) (fields, totals map[string]map[string]int64) {
	client := s.direct()
	now := s.redisMillis(client)
	read := func(prefix string, router func(field string) string) map[string]map[string]int64 {
		out := map[string]map[string]int64{}
		s.eachKey(client, prefix, organization, func(hash string) {
			all, err := client.Do(s.ctx, client.B().Hgetall().Key(hash).Build()).AsStrMap()
			s.Require().NoError(err)
			key := holdPrefix + strings.TrimPrefix(hash, prefix)
			for field, value := range all {
				parts := strings.Split(value, ":")
				micros, _ := strconv.ParseInt(parts[0], 10, 64)
				expires, _ := strconv.ParseInt(parts[1], 10, 64)
				if expires <= now || micros == 0 {
					continue
				}
				if out[key] == nil {
					out[key] = map[string]int64{}
				}
				out[key][router(field)] += micros
			}
		})
		return out
	}
	fields = read(holdPrefix, func(field string) string { return field[strings.LastIndex(field, ":")+1:] })
	totals = read(holdTotalsPrefix, func(field string) string { return field })
	return fields, totals
}

// totalIn is the router's total under the organization's key in Redis, and its expiry in unix ms;
// "" when it has none.
func (s *PolicySuite) totalIn(organization string, enforcer *Enforcer) (string, int64) {
	client := s.direct()
	value, err := client.Do(s.ctx, client.B().Hget().Key(totalsKey(orgKey(organization))).Field(enforcer.money.instance).Build()).ToString()
	if rueidis.IsRedisNil(err) {
		return "", 0
	}
	s.Require().NoError(err)
	parts := strings.Split(value, ":")
	expires, _ := strconv.ParseInt(parts[1], 10, 64)
	return parts[0], expires
}

// flushBoth writes everything both routers have to write.
func (s *PolicySuite) flushBoth(a, b *reading) {
	a.money.flushPass(s.ctx)
	b.money.flushPass(s.ctx)
}

// writePass sends a planned pass of the router's straight to the shared Redis, past its proxy, and
// lands it as written.
func (s *PolicySuite) writePass(r *reading, plans map[string]*keyPlan, taken map[uuid.UUID]flushing) {
	execs := make([]rueidis.LuaExec, 0, len(plans))
	answers := map[string]int64{}
	for key, plan := range plans {
		execs = append(execs, plan.exec(key, r.money.instance))
		answers[key] = 0
	}
	for _, result := range holdsScript.ExecMulti(s.ctx, s.direct(), execs...) {
		s.Require().NoError(result.Error())
	}
	r.money.landFlush(plans, taken, answers, nil)
}

// userOwner is the suite's owner as one of the app's users, so its holds count under a user key too.
func (s *PolicySuite) userOwner() routing.Owner {
	owner := s.owner()
	owner.UserID = "user-" + uuid.NewString()
	return owner
}

func (s *PolicySuite) TestTheTotalsSayWhatTheHoldsSayAcrossChecksFlushesSettlesReleasesAndExpiry() {
	a, b, _ := s.unfundedPair(1_000_000, manualFlush, keepSettled)
	user := s.userOwner()
	same := func(why string) {
		s.T().Helper()
		fields, totals := s.heldByRouter(s.org)
		s.Equal(fields, totals, why)
	}

	first, second := newID(), newID()
	s.Require().NoError(a.Reserve(user, first, 300_000, time.Minute))
	s.Require().NoError(b.Reserve(s.owner(), second, 200_000, time.Minute))
	same("each check writes the router's total with its hold")

	s.flushBoth(a, b)
	same("a flush writes the totals under every key the holds go to")

	a.Settle(user, first, 250_000)
	b.Release(second)
	s.flushBoth(a, b)
	same("a settled cost replaces the estimate and a release leaves both")

	const short = 300 * time.Millisecond
	s.Require().NoError(a.Reserve(user, newID(), 100_000, short))
	s.flushBoth(a, b)
	same("a short lease counts in both")
	ends := time.Now().Add(short)
	s.eventually(func() bool {
		fields, _ := s.heldByRouter(s.org)
		return time.Now().After(ends) && fields[orgKey(s.org)][a.money.instance] == 250_000
	}, 3*time.Second, 20*time.Millisecond, "the lease's field expires by Redis clock")
	s.flushBoth(a, b)
	same("and the next flush takes it out of the total")
}

func (s *PolicySuite) TestAnAdmittedCheckWritesTheRoutersTotalBeforeAnyFlush() {
	a, b, _ := s.unfundedPair(1_000_000, manualFlush)
	client := s.direct()

	before := s.redisMillis(client)
	s.Require().NoError(a.Reserve(s.owner(), newID(), 300_000, time.Minute))
	after := s.redisMillis(client)
	total, expires := s.totalIn(s.org, a.Enforcer)
	s.Equal("300000", total)
	ends := time.Minute + reserveTimeout
	s.GreaterOrEqual(expires, before+ends.Milliseconds()-200, "it lives a bound past the hold, as a late reply's field may")
	s.LessOrEqual(expires, after+ends.Milliseconds(), "and no longer")
	s.Require().NoError(a.Reserve(s.owner(), newID(), 200_000, time.Minute))
	total, _ = s.totalIn(s.org, a.Enforcer)
	s.Equal("500000", total, "the second check sends the router's whole total")
	total, _ = s.totalIn(s.org, b.Enforcer)
	s.Empty(total, "and leaves the other router's field alone")
}

func (s *PolicySuite) TestACheckLeavesOutAHoldThatHasExpired() {
	a, _, _ := s.unfundedPair(1_000_000, manualFlush)
	const short = 200 * time.Millisecond
	s.Require().NoError(a.Reserve(s.owner(), newID(), 300_000, short))
	// A checked hold is shared for reserveTimeout past its end, to cover a reply that lands late.
	ends := time.Now().Add(short + reserveTimeout)
	for time.Now().Before(ends) {
		time.Sleep(10 * time.Millisecond)
	}

	s.Require().NoError(a.Reserve(s.owner(), newID(), 100_000, time.Minute))

	total, _ := s.totalIn(s.org, a.Enforcer)
	s.Equal("100000", total, "with no flush between, the check's total still drops the lease that ended")
}

func (s *PolicySuite) TestAFlushPlannedWhileACheckRunsCountsTheCheckedHold() {
	a, b, proxyA := s.unfundedPair(1_000_000, manualFlush)
	s.Require().NoError(b.Reserve(s.owner(), newID(), 600_000, time.Minute))
	s.Require().NoError(a.Reserve(s.owner(), newID(), 100_000, time.Minute))
	proxyA.Held.Store(true)
	checked := newID()
	answered := make(chan error, 1)
	go func() { answered <- a.Reserve(s.owner(), checked, 500_000, time.Minute) }()
	s.eventually(func() bool { return checking(a.Enforcer, checked) }, time.Second, time.Millisecond)

	plans, taken := a.money.planFlush(time.Now())
	failed := map[string]bool{}
	for key := range plans {
		failed[key] = true
	}
	a.money.landFlush(plans, taken, nil, failed)
	proxyA.Held.Store(false)

	s.Require().Contains(plans, orgKey(s.org))
	micros, _, _ := strings.Cut(plans[orgKey(s.org)].total, ":")
	s.Equal("600000", micros, "a total sent while the check runs never leaves the checked hold out")
	s.ErrorIs(<-answered, ErrNoCredits, "0.30 is left for the 0.50 asked")
	a.money.flushPass(s.ctx)
	total, _ := s.totalIn(s.org, a.Enforcer)
	s.Equal("100000", total, "the refused hold leaves the total on the next flush")
}

func (s *PolicySuite) TestAFlushTotalCoversACheckWhoseReplyLandsAfterIt() {
	s.lengthenBound()
	a, _, proxyA := s.unfundedPair(1_000_000, manualFlush)
	proxyA.Held.Store(true)
	id := newID()
	answered := make(chan error, 1)
	go func() { answered <- a.Reserve(s.owner(), id, 300_000, time.Minute) }()
	s.eventually(func() bool { return checking(a.Enforcer, id) }, time.Second, time.Millisecond)

	// The flush planned while the check runs reaches Redis first and stores a newer total.
	plans, taken := a.money.planFlush(time.Now())
	s.writePass(a, plans, taken)
	// The held reply lands later, so its hold field ends later than the hold.
	time.Sleep(300 * time.Millisecond)
	proxyA.Held.Store(false)
	s.Require().NoError(<-answered)

	client := s.direct()
	field, err := client.Do(s.ctx, client.B().Hget().Key(orgKey(s.org)).Field(id.String()+":"+a.money.instance).Build()).ToString()
	s.Require().NoError(err)
	fieldExpires, _ := strconv.ParseInt(strings.Split(field, ":")[1], 10, 64)
	total, totalExpires := s.totalIn(s.org, a.Enforcer)
	s.Equal("300000", total, "the stored total counts the admitted hold")
	s.GreaterOrEqual(totalExpires, fieldExpires, "and lives at least as long as the field the late reply wrote")
}

func (s *PolicySuite) TestALateCheckReplyNeverWritesOverANewerTotal() {
	a, _, proxyA := s.unfundedPair(1_000_000, manualFlush, keepSettled)
	lease := newID()
	s.Require().NoError(a.Reserve(s.owner(), lease, 800_000, time.Minute))
	proxyA.Held.Store(true)
	s.Require().ErrorIs(a.Reserve(s.owner(), lease, 300_000, time.Minute), ErrSpendCheckUnavailable)
	a.Settle(s.owner(), lease, 100_000)

	// The flush planned after the check reaches Redis first, past the proxy that holds the check.
	plans, taken := a.money.planFlush(time.Now())
	s.writePass(a, plans, taken)
	proxyA.Held.Store(false)
	holds := a.money.settings.Holds
	s.Require().NoError(holds.Do(s.ctx, holds.B().Ping().Build()).Error())

	total, _ := s.totalIn(s.org, a.Enforcer)
	s.Equal("100000", total, "the late check's older total of 0.80 does not replace the settled cost")
}

// refresh runs one flush pass of the router with a refresh due.
func (s *PolicySuite) refresh(r *reading) {
	r.money.mu.Lock()
	r.money.refreshedAt = time.Time{}
	r.money.mu.Unlock()
	r.money.flushPass(s.ctx)
}

// exists reports whether the shared Redis has key.
func (s *PolicySuite) exists(key string) bool {
	client := s.direct()
	n, err := client.Do(s.ctx, client.B().Exists().Key(key).Build()).AsInt64()
	s.Require().NoError(err)
	return n == 1
}

// limitedSharer is a sharer whose organization has a limit on the app, read before it returns, so
// the refresh reads the key of every subject it holds work for.
func (s *PolicySuite) limitedSharer() *reading {
	_, redis := s.redis()
	s.usage().Credit(s.T(), s.org, 100_000_000)
	s.limitApp()
	a := s.sharer(redis, manualFlush)
	s.eventually(func() bool {
		a.money.mu.Lock()
		defer a.money.mu.Unlock()
		acct := a.money.accounts[s.org]
		return acct != nil && acct.limited
	}, 5*time.Second, 5*time.Millisecond, "the limits are read")
	return a
}

// userKeys are the keys of the user's shared holds and of the routers' totals beside them.
func (s *PolicySuite) userKeys(owner routing.Owner) (holds, totals string) {
	holds = userKey(s.org, s.app, owner.UserID)
	return holds, totalsKey(holds)
}

func (s *PolicySuite) TestARefreshBringsBackTheOrganizationsTotalRedisLost() {
	_, redis := s.redis()
	s.usage().Credit(s.T(), s.org, 100_000_000)
	a := s.sharer(redis, manualFlush)
	user := s.userOwner()
	s.Require().NoError(a.Reserve(user, newID(), 1_000, time.Minute))
	a.money.flushPass(s.ctx)
	s.Require().Positive(s.dropTotals(s.direct(), s.org))

	s.refresh(a)

	fields, totals := s.heldByRouter(s.org)
	s.Require().Greater(len(fields), 1, "the hold has a field under the user's key too")
	s.Equal(map[string]map[string]int64{orgKey(s.org): fields[orgKey(s.org)]}, totals,
		"the organization's total is back; a key no account reads comes back with its next change")
}

func (s *PolicySuite) TestARefreshBringsBackEveryTotalOfALimitedOrganizationRedisLost() {
	a := s.limitedSharer()
	s.Require().NoError(a.Reserve(s.userOwner(), newID(), 1_000, time.Minute))
	a.money.flushPass(s.ctx)
	s.Require().Positive(s.dropTotals(s.direct(), s.org))

	s.refresh(a)

	fields, totals := s.heldByRouter(s.org)
	s.Require().Greater(len(fields), 1)
	s.Equal(fields, totals, "the organization's and each limited subject's total are back")
}

func (s *PolicySuite) TestARefreshNeverWritesBackAForgottenUserOfAnOrganizationWithNoLimits() {
	_, redis := s.redis()
	s.usage().Credit(s.T(), s.org, 100_000_000)
	a := s.sharer(redis, manualFlush)
	user := s.userOwner()
	s.Require().NoError(a.Reserve(user, newID(), 1_000, time.Minute))
	a.money.flushPass(s.ctx)
	holds, totals := s.userKeys(user)
	s.Require().True(s.exists(totals))
	client := s.direct()
	s.Require().NoError(client.Do(s.ctx, client.B().Del().Key(holds, totals).Build()).Error())

	s.refresh(a)

	s.False(s.exists(holds), "as before, a refresh writes no hold field")
	s.False(s.exists(totals), "nor the user's total, though the hold is live")
}

func (s *PolicySuite) TestAForgottenUserOfALimitedOrganizationIsGoneOnceItsHoldsEnd() {
	a := s.limitedSharer()
	user := s.userOwner()
	id := newID()
	s.Require().NoError(a.Reserve(user, id, 1_000, time.Minute))
	a.money.flushPass(s.ctx)
	holds, totals := s.userKeys(user)
	client := s.direct()
	s.Require().NoError(client.Do(s.ctx, client.B().Del().Key(holds, totals).Build()).Error())
	s.refresh(a)
	s.Require().True(s.exists(totals), "a refresh writes the total back while the user's hold is live")

	a.Release(id)
	a.money.flushPass(s.ctx)
	s.refresh(a)

	s.False(s.exists(holds), "once the hold ends, nothing is left under the user")
	s.False(s.exists(totals), "and no refresh writes the total back")
}

func (s *PolicySuite) TestARefreshRemovesAStaleTotalOfTheRouter() {
	_, redis := s.redis()
	s.usage().Credit(s.T(), s.org, 100_000_000)
	a := s.sharer(redis, manualFlush)
	client := s.direct()
	// A late reply writes a total after the router's field was removed, so no stored version
	// rejects it.
	s.Require().NoError(client.Do(s.ctx, client.B().Hset().Key(totalsKey(orgKey(s.org))).
		FieldValue().FieldValue(a.money.instance, "900:"+strconv.FormatInt(s.redisMillis(client)+60_000, 10)+":1").Build()).Error())

	s.eventually(func() bool {
		a.money.flushPass(s.ctx)
		total, _ := s.totalIn(s.org, a.Enforcer)
		return total == ""
	}, 2*time.Second, 20*time.Millisecond, "the refresh sends the router's total of 0, which removes it")
}

func (s *PolicySuite) TestATotalSharedPastADayStillLands() {
	_, redis := s.redis()
	s.usage().Credit(s.T(), s.org, 100_000_000)
	a := s.sharer(redis, manualFlush, func(settings *Settings) { settings.PendingTTL = 48 * time.Hour })
	client := s.direct()

	before := s.redisMillis(client)
	a.Settle(s.owner(), newID(), 1_000)
	a.money.flushPass(s.ctx)
	after := s.redisMillis(client)

	total, expires := s.totalIn(s.org, a.Enforcer)
	s.Equal("1000", total, "the script takes the total, so the flush of both formats lands")
	s.GreaterOrEqual(expires, before+maxTotalTTL.Milliseconds()-1_000)
	s.LessOrEqual(expires, after+maxTotalTTL.Milliseconds(), "it lives a day, and the next refresh sends it again")
}

func (s *PolicySuite) TestTheTotalOfARouterLivesUntilItsLongestHold() {
	_, redis := s.redis()
	s.usage().Credit(s.T(), s.org, 100_000_000)
	a := s.sharer(redis, manualFlush)
	client := s.direct()

	before := s.redisMillis(client)
	s.Require().NoError(a.Reserve(s.owner(), newID(), 1_000, time.Minute))
	s.Require().NoError(a.Reserve(s.owner(), newID(), 1_000, 2*time.Minute))
	a.money.flushPass(s.ctx)
	after := s.redisMillis(client)

	_, expires := s.totalIn(s.org, a.Enforcer)
	s.GreaterOrEqual(expires, before+(2*time.Minute).Milliseconds()-1_000, "a stopped router's total counts until its longest hold ends")
	s.LessOrEqual(expires, after+(2*time.Minute).Milliseconds(), "and not after")
}

func (s *PolicySuite) TestTheTotalsMatchTheHoldsAfterRacingChecksAndFlushes() {
	const unit, units = 100_000, 10
	a, b, _ := s.unfundedPair(units * unit)

	s.race([]*reading{a, b}, units, unit)

	settled := func(r *reading) bool {
		r.money.mu.Lock()
		defer r.money.mu.Unlock()
		return len(r.money.checking) == 0 && len(r.money.dirty) == 0 && len(r.money.totals.unsent) == 0
	}
	s.eventually(func() bool { return settled(a) && settled(b) }, 5*time.Second, 5*time.Millisecond, "both routers write all they hold")
	fields, totals := s.heldByRouter(s.org)
	s.Equal(fields, totals, "each router's total is the sum of its holds, whatever order the writes landed in")
}

func (s *PolicySuite) TestAHoldPastTheLargestTotalIsWrittenAndKeepsOtherOrganizationsAdmitted() {
	const lag = 300 * time.Millisecond
	s.usage().Credit(s.T(), s.org, 1_000_000)
	_, redis := s.redis()
	a := s.sharer(redis, manualFlush, func(settings *Settings) { settings.FlushMaxLag = lag })
	otherOrg, otherApp := "org-other-"+uuid.NewString(), "app-other-"+uuid.NewString()
	s.joinTier(a, otherApp, otherOrg, openTier)
	s.usage().Credit(s.T(), otherOrg, 1_000_000)
	other := routing.Owner{CustomerID: otherApp, Attribution: routing.Attribution{OrganizationID: otherOrg, APIKey: "key-other"}}
	s.eventually(func() bool {
		err := a.Reserve(other, newID(), 1_000, time.Minute)
		a.money.flushPass(s.ctx)
		return err == nil
	}, 10*time.Second, 20*time.Millisecond, "the other organization is admitted before")

	// A funded organization's estimate has no balance to stay under.
	huge := newID()
	s.Require().NoError(a.Reserve(s.owner(), huge, 2_000_000_000_000_000, time.Minute))
	a.money.flushPass(s.ctx)

	a.money.mu.Lock()
	_, dirty := a.money.dirty[huge]
	a.money.mu.Unlock()
	s.False(dirty, "one flush writes the hold")
	fields, totals := s.heldByRouter(s.org)
	s.EqualValues(2_000_000_000_000_000, fields[orgKey(s.org)][a.money.instance], "with its whole amount in its field")
	s.EqualValues(999_999_999_999_999, totals[orgKey(s.org)][a.money.instance], "and the largest total the script takes")
	time.Sleep(lag + 100*time.Millisecond)
	a.money.flushPass(s.ctx)
	s.NoError(a.Reserve(other, newID(), 1_000, time.Minute), "past FlushMaxLag the router still admits the other organization")
}

func (s *PolicySuite) TestAPassPlannedBeforeACheckNeverReplacesTheChecksTotal() {
	a, _, _ := s.unfundedPair(1_000_000, manualFlush)
	s.Require().NoError(a.Reserve(s.owner(), newID(), 100_000, time.Minute))
	plans, taken := a.money.planFlush(time.Now())
	s.Require().Contains(plans, orgKey(s.org))

	s.Require().NoError(a.Reserve(s.owner(), newID(), 200_000, time.Minute))
	total, _ := s.totalIn(s.org, a.Enforcer)
	s.Require().Equal("300000", total)
	s.writePass(a, plans, taken)

	total, _ = s.totalIn(s.org, a.Enforcer)
	s.Equal("300000", total, "the pass planned before the check carries an older version, so its total of 0.10 is ignored")
}

func (s *PolicySuite) TestAFlushWhileARenewalForLessIsCheckedSendsTheLargerAmount() {
	a, _, proxyA := s.unfundedPair(1_000_000, manualFlush)
	lease := newID()
	s.Require().NoError(a.Reserve(s.owner(), lease, 800_000, time.Minute))
	a.money.flushPass(s.ctx)
	proxyA.Held.Store(true)
	defer proxyA.Held.Store(false)
	answered := make(chan error, 1)
	go func() { answered <- a.Reserve(s.owner(), lease, 300_000, time.Minute) }()
	s.eventually(func() bool { return checking(a.Enforcer, lease) }, time.Second, time.Millisecond)

	plans, taken := a.money.planFlush(time.Now())
	failed := map[string]bool{}
	for key := range plans {
		failed[key] = true
	}
	a.money.landFlush(plans, taken, nil, failed)
	proxyA.Held.Store(false)
	select {
	case <-answered:
	case <-time.After(5 * time.Second):
		s.FailNow("the renewal never answered")
	}

	s.Require().Contains(plans, orgKey(s.org))
	micros, _, _ := strings.Cut(plans[orgKey(s.org)].total, ":")
	s.Equal("800000", micros, "Redis still holds 0.80 for the lease, so the total never says less")
}

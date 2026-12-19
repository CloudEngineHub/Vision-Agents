//go:build integration

package policy

import (
	"context"
	"log/slog"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/google/uuid"
	"github.com/uptrace/bun"

	"github.com/GetStream/Vision-Agents/acceleration/internal/config"
	"github.com/GetStream/Vision-Agents/acceleration/internal/store"
)

// tierReads counts the reads of organizations.tier a store makes.
type tierReads struct{ reads atomic.Int64 }

func (*tierReads) BeforeQuery(ctx context.Context, _ *bun.QueryEvent) context.Context { return ctx }

func (r *tierReads) AfterQuery(_ context.Context, event *bun.QueryEvent) {
	if strings.HasPrefix(strings.TrimSpace(event.Query), "SELECT") && strings.Contains(event.Query, `"organizations"`) {
		r.reads.Add(1)
	}
}

// tiered is an Enforcer of its own, over a store of its own, on a clock the test moves.
type tiered struct {
	enforcer *Enforcer
	store    *store.Store
	reads    *tierReads
	clock    time.Time
}

func (s *PolicySuite) tiered() *tiered {
	db, err := store.Open(s.dsn)
	s.Require().NoError(err)
	reads := &tierReads{}
	db.GlobalDB().AddQueryHook(reads)
	configs := db
	enforcer := s.newEnforcer(configs, slog.New(slog.DiscardHandler))
	t := &tiered{enforcer: enforcer, store: db, reads: reads, clock: time.Now()}
	enforcer.now = func() time.Time { return t.clock }
	s.T().Cleanup(func() { _ = db.Close() })
	return t
}

func (s *PolicySuite) TestAnOrganizationWithNoTierIsReadOncePerTTL() {
	t := s.tiered()

	for range 200 {
		admitted, err := t.enforcer.Attribute(s.ctx, s.app)
		s.Require().NoError(err)
		s.Require().Empty(admitted.OrganizationTier)
	}

	s.EqualValues(1, t.reads.reads.Load(), "the miss is remembered")
}

func (s *PolicySuite) TestARecordedTierIsReadAgainOnceTheTTLHasPassed() {
	t := s.tiered()
	s.Require().NoError(s.store.Organizations.Upsert(s.ctx, &store.Organization{ID: s.org, Name: s.org, Tier: "tier-a"}))
	s.Require().Equal("tier-a", t.enforcer.tier(s.ctx, s.org))
	s.Require().NoError(s.store.Organizations.Upsert(s.ctx, &store.Organization{ID: s.org, Name: s.org, Tier: "tier-b"}))

	s.Equal("tier-a", t.enforcer.tier(s.ctx, s.org), "believed for the TTL")
	t.clock = t.clock.Add(tierTTL)
	s.Equal("tier-b", t.enforcer.tier(s.ctx, s.org), "the updated tier, once the TTL has passed")
}

func (s *PolicySuite) TestDropOrganizationInvalidatesCachedTierImmediately() {
	t := s.tiered()
	s.Require().NoError(s.store.Organizations.Upsert(s.ctx, &store.Organization{ID: s.org, Name: s.org, Tier: "tier-a"}))
	s.Require().Equal("tier-a", t.enforcer.tier(s.ctx, s.org))
	s.Require().NoError(s.store.Organizations.Upsert(s.ctx, &store.Organization{ID: s.org, Name: s.org, Tier: "tier-b"}))

	t.enforcer.DropOrganization(s.org, "")

	s.Equal("tier-b", t.enforcer.tier(s.ctx, s.org), "management upsert drops the cached tier immediately")
}

func (s *PolicySuite) TestAFailedReadKeepsTheLastTier() {
	t := s.tiered()
	s.Require().NoError(s.store.Organizations.Upsert(s.ctx, &store.Organization{ID: s.org, Name: s.org, Tier: "tier-a"}))
	s.Require().Equal("tier-a", t.enforcer.tier(s.ctx, s.org))
	s.Require().NoError(t.store.Close())
	t.clock = t.clock.Add(tierTTL)

	s.Equal("tier-a", t.enforcer.tier(s.ctx, s.org))
	_, read := t.enforcer.knownTier(s.org)
	s.True(read, "a tier read once stays read when a later read fails")
}

func (s *PolicySuite) TestDropTierClearsCachedTierWithoutTouchingOtherOrgsOrDecisions() {
	otherOrg, otherApp := "org-other-"+uuid.NewString(), "app-other-"+uuid.NewString()
	s.Require().NoError(s.store.Organizations.Upsert(s.ctx, &store.Organization{ID: s.org, Name: s.org, Tier: "tier-a"}))
	s.Require().NoError(s.store.Organizations.Upsert(s.ctx, &store.Organization{ID: otherOrg, Name: otherOrg, Tier: "tier-a"}))
	s.Require().NoError(s.store.Apps.Insert(s.ctx, &store.App{ID: otherApp, OrganizationID: otherOrg, Name: otherApp}))

	t := s.tiered()
	_, err := t.enforcer.Admit(s.ctx, ownerOf(s.app))
	s.Require().NoError(err)
	_, err = t.enforcer.Admit(s.ctx, ownerOf(otherApp))
	s.Require().NoError(err)
	s.Require().Equal("tier-a", t.enforcer.tier(s.ctx, s.org))
	s.Require().Equal("tier-a", t.enforcer.tier(s.ctx, otherOrg))

	s.Require().NoError(s.store.Organizations.Upsert(s.ctx, &store.Organization{ID: s.org, Name: s.org, Tier: "tier-b"}))
	s.Require().NoError(s.store.Organizations.Upsert(s.ctx, &store.Organization{ID: otherOrg, Name: otherOrg, Tier: "tier-b"}))

	(*Enforcer)(nil).DropTier(s.org, "tier-b")
	t.enforcer.tiersMu.Lock()
	emptyDone := make(chan struct{})
	go func() {
		t.enforcer.DropTier("", "tier-b")
		close(emptyDone)
	}()
	var fastEmpty bool
	select {
	case <-emptyDone:
		fastEmpty = true
	case <-time.After(100 * time.Millisecond):
	}
	t.enforcer.tiersMu.Unlock()
	s.True(fastEmpty, "empty DropTier returns before acquiring tiersMu")
	<-emptyDone
	s.Equal("tier-a", t.enforcer.tier(s.ctx, s.org), "empty and nil DropTier leave the cache intact")

	t.enforcer.DropTier(s.org, "tier-b")

	admitted, err := t.enforcer.Attribute(s.ctx, s.app)
	s.Require().NoError(err)
	s.Equal("tier-b", admitted.OrganizationTier)
	s.Equal("tier-a", t.enforcer.tier(s.ctx, otherOrg), "other organizations keep their cached tier")

	t.enforcer.mu.Lock()
	_, hasApp := t.enforcer.decisions[s.app]
	_, hasOtherApp := t.enforcer.decisions[otherApp]
	t.enforcer.mu.Unlock()
	s.True(hasApp, "DropTier leaves app decisions intact")
	s.True(hasOtherApp, "DropTier leaves other organizations' decisions intact")
}

func (s *PolicySuite) TestDropTierWakesMoneyStandingsOnTrackedOrganizationOnly() {
	enforcer := s.billed(func(settings *Settings) { settings.Fresh, settings.Idle = time.Hour, time.Hour })
	s.joinTier(enforcer, s.app, s.org, openTier)
	s.read(enforcer.Enforcer, s.org)

	s.Require().NoError(s.store.Organizations.Upsert(s.ctx, &store.Organization{ID: s.org, Name: s.org, Tier: closedTier}))
	before := enforcer.front.standings.Load()

	enforcer.DropTier(s.org, closedTier)

	s.eventually(func() bool {
		enforcer.money.mu.Lock()
		defer enforcer.money.mu.Unlock()
		acct := enforcer.money.accounts[s.org]
		return acct != nil && acct.standing.OrganizationTier == closedTier
	}, 5*time.Second, 10*time.Millisecond)
	s.Greater(enforcer.front.standings.Load(), before)

	enforcer.money.stop()
	for len(enforcer.money.kick) > 0 {
		<-enforcer.money.kick
	}
	for len(enforcer.money.kickLimits) > 0 {
		<-enforcer.money.kickLimits
	}

	enforcer.DropTier("org-untracked-"+uuid.NewString(), "tier-b")
	s.Empty(enforcer.money.kick)
	(*money)(nil).tierChanged(s.org)
	offMoney := &money{
		settings: Settings{Mode: config.LimitsOff},
		accounts: map[string]*account{s.org: {}},
		kick:     make(chan struct{}, 1),
	}
	offMoney.tierChanged(s.org)
	s.Empty(offMoney.kick)
	enforcer.money.tierChanged("")
	s.Empty(enforcer.money.kick)

	enforcer.DropTier(s.org, "tier-other")
	s.Len(enforcer.money.kick, 1)
	s.Empty(enforcer.money.kickLimits)
}

func (s *PolicySuite) TestDropTierSkipsWhenCachedTierMatchesExpectedAndDropsOtherwise() {
	t := s.tiered()
	s.Require().NoError(s.store.Organizations.Upsert(s.ctx, &store.Organization{ID: s.org, Name: s.org, Tier: "tier-a"}))
	s.Require().Equal("tier-a", t.enforcer.tier(s.ctx, s.org))
	s.Require().NoError(s.store.Organizations.Upsert(s.ctx, &store.Organization{ID: s.org, Name: s.org, Tier: "tier-other"}))

	// Fresh matching entry keeps the cached tier without re-reading Postgres.
	readsBefore := t.reads.reads.Load()
	t.enforcer.DropTier(s.org, "tier-a")
	s.Equal("tier-a", t.enforcer.tier(s.ctx, s.org), "fresh matching expected tier must keep cached tier")
	s.Equal(readsBefore, t.reads.reads.Load(), "fresh matching expected tier must not query Postgres")

	// Empty expected drops even when cached tier is empty.
	emptyOrg := "org-empty-" + uuid.NewString()
	s.Require().Equal("", t.enforcer.tier(s.ctx, emptyOrg))
	s.Require().NoError(s.store.Organizations.Upsert(s.ctx, &store.Organization{ID: emptyOrg, Name: emptyOrg, Tier: "tier-b"}))
	t.enforcer.DropTier(emptyOrg, "")
	s.Equal("tier-b", t.enforcer.tier(s.ctx, emptyOrg), "empty expected drops even an empty cached tier")

	// Mismatched expected drops cache and reads the updated Postgres tier.
	t.enforcer.DropTier(s.org, "tier-b")
	s.Equal("tier-other", t.enforcer.tier(s.ctx, s.org))

	// Expired matching entry clears the cached tier instead of retaining it across store errors.
	t.clock = t.clock.Add(tierTTL)
	t.enforcer.DropTier(s.org, "tier-other")
	s.Require().NoError(t.store.Close())
	s.Empty(t.enforcer.tier(s.ctx, s.org), "expired matching entry must be deleted from cache")

	// A matching entry, fresh or expired, avoids waking the money loop; a mismatched one wakes it.
	var clockMu sync.Mutex
	clock := time.Now()
	enforcer := s.billed(func(settings *Settings) { settings.Fresh, settings.Idle = time.Hour, time.Hour })
	enforcer.now = func() time.Time {
		clockMu.Lock()
		defer clockMu.Unlock()
		return clock
	}
	s.joinTier(enforcer, s.app, s.org, openTier)
	s.read(enforcer.Enforcer, s.org)
	enforcer.money.stop()
	for len(enforcer.money.kick) > 0 {
		<-enforcer.money.kick
	}
	enforcer.DropTier(s.org, openTier)
	s.Empty(enforcer.money.kick)

	clockMu.Lock()
	clock = clock.Add(tierTTL)
	clockMu.Unlock()
	enforcer.DropTier(s.org, openTier)
	s.Empty(enforcer.money.kick, "an expired entry with the same tier must not wake the money loop")

	s.Equal(openTier, enforcer.tier(s.ctx, s.org))
	enforcer.DropTier(s.org, closedTier)
	s.Len(enforcer.money.kick, 1)
}

// pauseTierReadHook holds matching SELECT queries on organizations after Postgres answers
// so tests can interleave DropTier or DropOrganization before tier() reacquires tiersMu.
type pauseTierReadHook struct {
	orgID     string
	mu        sync.Mutex
	remaining int
	held      chan chan struct{}
	done      chan struct{}
}

func newPauseTierReadHook(orgID string) *pauseTierReadHook {
	return &pauseTierReadHook{
		orgID: orgID,
		held:  make(chan chan struct{}),
		done:  make(chan struct{}),
	}
}

func (h *pauseTierReadHook) arm(count int) {
	h.mu.Lock()
	h.remaining = count
	h.mu.Unlock()
}

func (h *pauseTierReadHook) BeforeQuery(ctx context.Context, _ *bun.QueryEvent) context.Context {
	return ctx
}

func (h *pauseTierReadHook) AfterQuery(_ context.Context, event *bun.QueryEvent) {
	if !strings.HasPrefix(strings.TrimSpace(event.Query), "SELECT") || !strings.Contains(event.Query, `"organizations"`) || !strings.Contains(event.Query, h.orgID) {
		return
	}
	h.mu.Lock()
	if h.remaining <= 0 {
		h.mu.Unlock()
		return
	}
	h.remaining--
	h.mu.Unlock()

	gate := make(chan struct{})
	select {
	case h.held <- gate:
	case <-h.done:
		return
	}
	select {
	case <-gate:
	case <-h.done:
	}
}

func (s *PolicySuite) TestInFlightTierReadOverlappingDropTierDiscardsStaleResultAndUpdatesStandings() {
	db, err := store.Open(s.dsn)
	s.Require().NoError(err)
	s.T().Cleanup(func() { _ = db.Close() })

	hook := newPauseTierReadHook(s.org)
	db.GlobalDB().AddQueryHook(hook)
	s.T().Cleanup(func() { close(hook.done) })

	var clockMu sync.Mutex
	clock := time.Now()
	enforcer := s.billedOn(db, func(settings *Settings) { settings.Fresh, settings.Idle = time.Hour, time.Hour })
	enforcer.now = func() time.Time {
		clockMu.Lock()
		defer clockMu.Unlock()
		return clock
	}

	s.joinTier(enforcer, s.app, s.org, openTier)
	s.read(enforcer.Enforcer, s.org)
	s.eventually(func() bool {
		enforcer.money.mu.Lock()
		defer enforcer.money.mu.Unlock()
		acct := enforcer.money.accounts[s.org]
		return acct != nil && acct.standing.OrganizationTier == openTier
	}, 5*time.Second, 10*time.Millisecond)

	clockMu.Lock()
	clock = clock.Add(tierTTL)
	clockMu.Unlock()
	hook.arm(1)

	type attrResult struct {
		tier string
		err  error
	}
	res := make(chan attrResult, 1)
	go func() {
		admitted, attrErr := enforcer.Attribute(s.ctx, s.app)
		res <- attrResult{tier: admitted.OrganizationTier, err: attrErr}
	}()

	var gate chan struct{}
	select {
	case gate = <-hook.held:
	case <-time.After(5 * time.Second):
		s.FailNow("expected in-flight tier read to pause")
	}

	s.Require().NoError(s.store.Organizations.Upsert(s.ctx, &store.Organization{ID: s.org, Name: s.org, Tier: closedTier}))
	enforcer.DropTier(s.org, closedTier)
	close(gate)

	var got attrResult
	select {
	case got = <-res:
	case <-time.After(5 * time.Second):
		s.FailNow("expected Attribute to finish")
	}
	s.Require().NoError(got.err)
	s.Equal(closedTier, got.tier)
	s.Equal(closedTier, enforcer.tier(s.ctx, s.org))

	s.eventually(func() bool {
		enforcer.money.mu.Lock()
		defer enforcer.money.mu.Unlock()
		acct := enforcer.money.accounts[s.org]
		return acct != nil && acct.standing.OrganizationTier == closedTier
	}, 5*time.Second, 10*time.Millisecond)
}

func (s *PolicySuite) TestInFlightTierReadOverlappingDropOrganizationDiscardsStaleResult() {
	t := s.tiered()
	hook := newPauseTierReadHook(s.org)
	t.store.GlobalDB().AddQueryHook(hook)
	s.T().Cleanup(func() { close(hook.done) })

	s.Require().NoError(s.store.Organizations.Upsert(s.ctx, &store.Organization{ID: s.org, Name: s.org, Tier: openTier}))
	hook.arm(1)

	res := make(chan string, 1)
	go func() {
		res <- t.enforcer.tier(s.ctx, s.org)
	}()

	var gate chan struct{}
	select {
	case gate = <-hook.held:
	case <-time.After(5 * time.Second):
		s.FailNow("expected in-flight tier read to pause")
	}

	s.Require().NoError(s.store.Organizations.Upsert(s.ctx, &store.Organization{ID: s.org, Name: s.org, Tier: closedTier}))
	t.enforcer.DropOrganization(s.org, "")
	close(gate)

	select {
	case got := <-res:
		s.Equal(closedTier, got)
	case <-time.After(5 * time.Second):
		s.FailNow("expected tier read to finish")
	}

	// Verify closedTier was cached rather than overwritten by a later DB change.
	s.Require().NoError(s.store.Organizations.Upsert(s.ctx, &store.Organization{ID: s.org, Name: s.org, Tier: "tier-c"}))
	s.Equal(closedTier, t.enforcer.tier(s.ctx, s.org))
}

func (s *PolicySuite) TestInFlightTierReadExhaustingRetriesDoesNotCacheStaleResult() {
	t := s.tiered()
	hook := newPauseTierReadHook(s.org)
	t.store.GlobalDB().AddQueryHook(hook)
	s.T().Cleanup(func() { close(hook.done) })

	s.Require().NoError(s.store.Organizations.Upsert(s.ctx, &store.Organization{ID: s.org, Name: s.org, Tier: openTier}))
	hook.arm(maxTierReadAttempts)

	res := make(chan string, 1)
	go func() {
		res <- t.enforcer.tier(s.ctx, s.org)
	}()

	for attempt := range maxTierReadAttempts {
		var gate chan struct{}
		select {
		case gate = <-hook.held:
		case <-time.After(5 * time.Second):
			s.FailNow("expected tier read attempt to pause")
		}
		if attempt == maxTierReadAttempts-1 {
			s.Require().NoError(s.store.Organizations.Upsert(s.ctx, &store.Organization{ID: s.org, Name: s.org, Tier: "tier-d"}))
		}
		t.enforcer.DropTier(s.org, "")
		close(gate)
	}

	select {
	case got := <-res:
		s.Equal("tier-d", got)
	case <-time.After(5 * time.Second):
		s.FailNow("expected tier read to finish")
	}

	// Fallback read must not cache so subsequent reads see the latest persisted tier.
	s.Require().NoError(s.store.Organizations.Upsert(s.ctx, &store.Organization{ID: s.org, Name: s.org, Tier: "tier-e"}))
	s.Equal("tier-e", t.enforcer.tier(s.ctx, s.org))

	// If the final fallback read fails, tier returns the last cached tier without error.
	t.clock = t.clock.Add(tierTTL)
	hook.arm(maxTierReadAttempts)
	res = make(chan string, 1)
	go func() {
		res <- t.enforcer.tier(s.ctx, s.org)
	}()
	for attempt := range maxTierReadAttempts {
		var gate chan struct{}
		select {
		case gate = <-hook.held:
		case <-time.After(5 * time.Second):
			s.FailNow("expected tier read attempt to pause before fallback error")
		}
		if attempt == maxTierReadAttempts-1 {
			s.Require().NoError(t.store.Close())
		}
		t.enforcer.DropTier(s.org, "")
		close(gate)
	}
	select {
	case got := <-res:
		s.Empty(got)
	case <-time.After(5 * time.Second):
		s.FailNow("expected tier read fallback on store error to finish")
	}
}

func (s *PolicySuite) TestInFlightTierReadOverlappingMatchingDropTierWhenExpiredDiscardsStaleResult() {
	t := s.tiered()
	hook := newPauseTierReadHook(s.org)
	t.store.GlobalDB().AddQueryHook(hook)
	s.T().Cleanup(func() { close(hook.done) })

	var clockMu sync.Mutex
	clock := time.Now()
	t.enforcer.now = func() time.Time {
		clockMu.Lock()
		defer clockMu.Unlock()
		return clock
	}

	s.Require().NoError(s.store.Organizations.Upsert(s.ctx, &store.Organization{ID: s.org, Name: s.org, Tier: "tier-b"}))
	s.Require().Equal("tier-b", t.enforcer.tier(s.ctx, s.org))

	s.Require().NoError(s.store.Organizations.Upsert(s.ctx, &store.Organization{ID: s.org, Name: s.org, Tier: "tier-a"}))
	clockMu.Lock()
	clock = clock.Add(tierTTL)
	clockMu.Unlock()
	hook.arm(1)

	res := make(chan string, 1)
	go func() {
		res <- t.enforcer.tier(s.ctx, s.org)
	}()

	var gate chan struct{}
	select {
	case gate = <-hook.held:
	case <-time.After(5 * time.Second):
		s.FailNow("expected in-flight tier read to pause")
	}

	s.Require().NoError(s.store.Organizations.Upsert(s.ctx, &store.Organization{ID: s.org, Name: s.org, Tier: "tier-b"}))
	t.enforcer.DropTier(s.org, "tier-b")
	close(gate)

	select {
	case got := <-res:
		s.Equal("tier-b", got)
	case <-time.After(5 * time.Second):
		s.FailNow("expected tier read to finish")
	}

	// Verify tier-b was cached rather than stale tier-a.
	s.Require().NoError(s.store.Organizations.Upsert(s.ctx, &store.Organization{ID: s.org, Name: s.org, Tier: "tier-c"}))
	s.Equal("tier-b", t.enforcer.tier(s.ctx, s.org))
}

func (s *PolicySuite) TestInFlightTierReadOverlappingMatchingDropTierWhenFreshDiscardsStaleResult() {
	t := s.tiered()
	hook := newPauseTierReadHook(s.org)
	t.store.GlobalDB().AddQueryHook(hook)
	s.T().Cleanup(func() { close(hook.done) })

	s.Require().NoError(s.store.Organizations.Upsert(s.ctx, &store.Organization{ID: s.org, Name: s.org, Tier: "tier-a"}))
	hook.arm(1)

	res := make(chan string, 1)
	go func() {
		res <- t.enforcer.tier(s.ctx, s.org)
	}()

	var gate chan struct{}
	select {
	case gate = <-hook.held:
	case <-time.After(5 * time.Second):
		s.FailNow("expected in-flight tier read to pause")
	}

	s.Require().NoError(s.store.Organizations.Upsert(s.ctx, &store.Organization{ID: s.org, Name: s.org, Tier: "tier-b"}))
	s.Require().Equal("tier-b", t.enforcer.tier(s.ctx, s.org))

	t.enforcer.DropTier(s.org, "tier-b")
	close(gate)

	select {
	case got := <-res:
		s.Equal("tier-b", got)
	case <-time.After(5 * time.Second):
		s.FailNow("expected tier read to finish")
	}
	s.EqualValues(2, t.reads.reads.Load(), "retry should reuse the fresh cached tier-b without re-reading Postgres")

	// Verify fresh tier-b stayed cached rather than being overwritten by stale tier-a.
	s.Require().NoError(s.store.Organizations.Upsert(s.ctx, &store.Organization{ID: s.org, Name: s.org, Tier: "tier-c"}))
	s.Equal("tier-b", t.enforcer.tier(s.ctx, s.org))
	s.EqualValues(2, t.reads.reads.Load())
}

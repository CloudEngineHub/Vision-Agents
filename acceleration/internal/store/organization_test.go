//go:build integration

package store

import (
	"bytes"
	"context"
	"net"
	"net/url"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/google/uuid"
	"github.com/uptrace/bun"
)

func (s *StoreSuite) TestAnOrganizationNeedsANameAndIsGivenAnID() {
	s.Error(s.store.Organizations.Insert(s.ctx, &Organization{}))

	first, second := Organization{Name: "acme"}, Organization{Name: "acme"}
	s.Require().NoError(s.store.Organizations.Insert(s.ctx, &first))
	s.Require().NoError(s.store.Organizations.Insert(s.ctx, &second))
	s.NotEmpty(first.ID)
	s.NotEqual(first.ID, second.ID, "a name is not an organization's identity")
}

func (s *StoreSuite) TestOrganizationQueryBudgets() {
	s.Equal(1, s.countQueries(func() { s.Require().NoError(s.store.Organizations.Insert(s.ctx, &Organization{Name: "acme"})) }))
}

func (s *StoreSuite) TestAnOrganizationHasTheTierItWasLastWrittenWith() {
	id := "org-" + uuid.NewString()
	tier, err := s.store.Organizations.Tier(s.ctx, id)
	s.Require().NoError(err)
	s.Empty(tier, "an organization nobody wrote has none")

	s.Require().NoError(s.store.Organizations.Upsert(s.ctx, &Organization{ID: id, Name: "acme", Tier: "tier-a"}))
	s.Require().NoError(s.store.Organizations.Upsert(s.ctx, &Organization{ID: id, Name: "acme", Tier: "tier-b"}))

	tier, err = s.store.Organizations.Tier(s.ctx, id)
	s.Require().NoError(err)
	s.Equal("tier-b", tier)
}

func (s *StoreSuite) TestUpsertingAnOrganizationChangesItsNameAndTierAndKeepsWhenItWasCreated() {
	id := "org-" + uuid.NewString()
	first := Organization{ID: id, Name: "before", Tier: "tier-a"}
	s.Require().NoError(s.store.Organizations.Upsert(s.ctx, &first))
	s.Require().NoError(s.store.Organizations.Upsert(s.ctx, &Organization{ID: id, Name: "after", Tier: ""}))

	got, err := s.store.Organizations.Get(s.ctx, id)
	s.Require().NoError(err)
	s.Equal("after", got.Name)
	s.Empty(got.Tier, "a tier left out is cleared")
	s.WithinDuration(first.CreatedAt, got.CreatedAt, time.Millisecond)
}

func (s *StoreSuite) TestEnsuringAnOrganizationChangesNothingItAlreadyHas() {
	id := "org-" + uuid.NewString()
	s.Require().NoError(s.store.Organizations.Upsert(s.ctx, &Organization{ID: id, Name: "acme", Tier: "tier-a"}))

	s.Require().NoError(s.store.Organizations.Ensure(s.ctx, id))

	got, err := s.store.Organizations.Get(s.ctx, id)
	s.Require().NoError(err)
	s.Equal("acme", got.Name)
	s.Equal("tier-a", got.Tier)
	_, err = s.store.Organizations.Get(s.ctx, "org-"+uuid.NewString())
	s.ErrorIs(err, ErrNoOrganization)
}

func (s *StoreSuite) TestNamingAnOrganizationAddsItOrRenamesItAndKeepsItsTier() {
	id := "org-" + uuid.NewString()
	s.Require().NoError(s.store.Organizations.Named(s.ctx, id, "acme"))
	got, err := s.store.Organizations.Get(s.ctx, id)
	s.Require().NoError(err)
	s.Equal("acme", got.Name, "an organization nobody wrote is added")

	s.Require().NoError(s.store.Organizations.Upsert(s.ctx, &Organization{ID: id, Name: "acme", Tier: "tier-a"}))
	s.Require().NoError(s.store.Organizations.Named(s.ctx, id, "Acme Inc"))
	got, err = s.store.Organizations.Get(s.ctx, id)
	s.Require().NoError(err)
	s.Equal("Acme Inc", got.Name)
	s.Equal("tier-a", got.Tier)
}

func (s *StoreSuite) TestNamingAnOrganizationWritesOnlyANameThisProcessDidNotWrite() {
	id := "org-" + uuid.NewString()
	s.Equal(1, s.countQueries(func() { s.Require().NoError(s.store.Organizations.Named(s.ctx, id, "acme")) }))
	s.Equal(0, s.countQueries(func() { s.Require().NoError(s.store.Organizations.Named(s.ctx, id, "acme")) }))
	s.Equal(1, s.countQueries(func() { s.Require().NoError(s.store.Organizations.Named(s.ctx, id, "Acme Inc")) }))
	s.Equal(0, s.countQueries(func() { s.Require().NoError(s.store.Organizations.Named(s.ctx, id, "")) }),
		"no name is no write")
}

func (s *StoreSuite) TestOrganizationTierQueryBudgets() {
	id := "org-" + uuid.NewString()
	s.Equal(1, s.countQueries(func() {
		s.Require().NoError(s.store.Organizations.Upsert(s.ctx, &Organization{ID: id, Name: "acme", Tier: "pro"}))
	}))
	s.Equal(1, s.countQueries(func() {
		tier, err := s.store.Organizations.Tier(s.ctx, id)
		s.Require().NoError(err)
		s.Equal("pro", tier)
	}))
	s.Equal(0, s.countQueries(func() {
		tier, err := s.store.Organizations.Tier(s.ctx, "")
		s.Require().NoError(err)
		s.Empty(tier)
	}), "no organization is no query")
}

type organizationWriteHook struct{ queries, rows atomic.Int64 }

func (*organizationWriteHook) BeforeQuery(ctx context.Context, _ *bun.QueryEvent) context.Context {
	return ctx
}

func (h *organizationWriteHook) AfterQuery(_ context.Context, event *bun.QueryEvent) {
	if strings.Contains(event.Query, `INSERT INTO "organizations"`) && event.Result != nil {
		h.queries.Add(1)
		if affected, err := event.Result.RowsAffected(); err == nil {
			h.rows.Add(affected)
		}
	}
}

func (s *StoreSuite) TestSettingAnOrganizationsTierCreatesAPlaceholderAndUpdatesWithoutChangingName() {
	id := "org-" + uuid.NewString()
	changed, err := s.store.Organizations.SetTier(s.ctx, id, "tier-a")
	s.Require().NoError(err)
	s.True(changed)
	got, err := s.store.Organizations.Get(s.ctx, id)
	s.Require().NoError(err)
	s.Equal(Organization{ID: id, Name: id, Tier: "tier-a", CreatedAt: got.CreatedAt}, got)

	s.Require().NoError(s.store.Organizations.Upsert(s.ctx, &Organization{ID: id, Name: "Acme Inc", Tier: "tier-a"}))
	changed, err = s.store.Organizations.SetTier(s.ctx, id, "tier-b")
	s.Require().NoError(err)
	s.True(changed)
	got, err = s.store.Organizations.Get(s.ctx, id)
	s.Require().NoError(err)
	s.Equal("Acme Inc", got.Name)
	s.Equal("tier-b", got.Tier)
}

func (s *StoreSuite) TestSettingAnOrganizationsTierSkipsCachedAndUnchangedWritesAndIgnoresBlanks() {
	id := "org-" + uuid.NewString()
	s.Equal(0, s.countQueries(func() {
		changed, err := s.store.Organizations.SetTier(s.ctx, "", "tier-a")
		s.Require().NoError(err)
		s.False(changed)
	}))
	s.Equal(0, s.countQueries(func() {
		changed, err := s.store.Organizations.SetTier(s.ctx, id, "")
		s.Require().NoError(err)
		s.False(changed)
	}))
	_, err := s.store.Organizations.Get(s.ctx, id)
	s.ErrorIs(err, ErrNoOrganization)

	s.Equal(1, s.countQueries(func() {
		changed, err := s.store.Organizations.SetTier(s.ctx, id, "tier-a")
		s.Require().NoError(err)
		s.True(changed)
	}))
	s.Equal(0, s.countQueries(func() {
		changed, err := s.store.Organizations.SetTier(s.ctx, id, "tier-a")
		s.Require().NoError(err)
		s.False(changed)
	}))

	lock := s.store.Organizations.tierLock(id)
	lock.Lock()
	fastDone := make(chan bool, 1)
	go func() {
		changed, err := s.store.Organizations.SetTier(s.ctx, id, "tier-a")
		fastDone <- err == nil && !changed
	}()
	var fast bool
	select {
	case fast = <-fastDone:
	case <-time.After(100 * time.Millisecond):
	}
	lock.Unlock()
	s.True(fast, "cached SetTier returns before acquiring tierLock")
	if !fast {
		s.True(<-fastDone)
	}

	other, err := s.openRouter()
	s.Require().NoError(err)
	defer func() { s.NoError(other.Close()) }()
	hook := &organizationWriteHook{}
	other.GlobalDB().AddQueryHook(hook)

	changed, err := other.Organizations.SetTier(s.ctx, id, "tier-a")
	s.Require().NoError(err)
	s.True(changed, "SetTier reports true whenever Postgres was checked")
	s.EqualValues(1, hook.queries.Load())
	s.EqualValues(0, hook.rows.Load(), "matching tier in Postgres updates zero rows")
	changed, err = other.Organizations.SetTier(s.ctx, id, "tier-a")
	s.Require().NoError(err)
	s.False(changed)
	s.EqualValues(1, hook.queries.Load())
	changed, err = other.Organizations.SetTier(s.ctx, id, "tier-b")
	s.Require().NoError(err)
	s.True(changed)
	s.EqualValues(2, hook.queries.Load())
	s.EqualValues(1, hook.rows.Load())
}

func (s *StoreSuite) TestSettingAnOrganizationsTierRetriesAfterDatabaseError() {
	id := "org-" + uuid.NewString()
	cancelled, cancel := context.WithCancel(s.ctx)
	cancel()

	changed, err := s.store.Organizations.SetTier(cancelled, id, "tier-a")
	s.Require().Error(err)
	s.False(changed)
	s.Equal(1, s.countQueries(func() {
		changed, err := s.store.Organizations.SetTier(s.ctx, id, "tier-a")
		s.Require().NoError(err)
		s.True(changed)
	}))
	got, err := s.store.Organizations.Get(s.ctx, id)
	s.Require().NoError(err)
	s.Equal("tier-a", got.Tier)
}

func (s *StoreSuite) TestUpsertAndTierKeepTieredCacheCoherent() {
	id := "org-" + uuid.NewString()
	writesOne := func() {
		s.Equal(1, s.countQueries(func() {
			changed, err := s.store.Organizations.SetTier(s.ctx, id, "tier-a")
			s.Require().NoError(err)
			s.True(changed)
		}))
	}
	changed, err := s.store.Organizations.SetTier(s.ctx, id, "tier-a")
	s.Require().NoError(err)
	s.True(changed)
	s.Require().NoError(s.store.Organizations.Upsert(s.ctx, &Organization{ID: id, Name: "Acme", Tier: "tier-b"}))
	writesOne()
	s.Require().NoError(s.store.Organizations.Upsert(s.ctx, &Organization{ID: id, Name: "Acme", Tier: ""}))
	writesOne()
}

type pauseOrganizationWriteHook struct {
	mu                       sync.Mutex
	beforeArmed, afterArmed  bool
	entered, release         chan struct{}
}

func (h *pauseOrganizationWriteHook) armBefore() (entered, release chan struct{}) {
	entered, release = make(chan struct{}), make(chan struct{})
	h.mu.Lock()
	h.beforeArmed, h.afterArmed, h.entered, h.release = true, false, entered, release
	h.mu.Unlock()
	return entered, release
}

func (h *pauseOrganizationWriteHook) armAfter() (entered, release chan struct{}) {
	entered, release = make(chan struct{}), make(chan struct{})
	h.mu.Lock()
	h.beforeArmed, h.afterArmed, h.entered, h.release = false, true, entered, release
	h.mu.Unlock()
	return entered, release
}

func (h *pauseOrganizationWriteHook) BeforeQuery(ctx context.Context, event *bun.QueryEvent) context.Context {
	if strings.Contains(event.Query, `INSERT INTO "organizations"`) {
		h.mu.Lock()
		armed, entered, release := h.beforeArmed, h.entered, h.release
		h.beforeArmed = false
		h.mu.Unlock()
		if armed {
			close(entered)
			select {
			case <-release:
			case <-time.After(5 * time.Second):
			}
		}
	}
	return ctx
}

func (h *pauseOrganizationWriteHook) AfterQuery(_ context.Context, event *bun.QueryEvent) {
	if strings.Contains(event.Query, `INSERT INTO "organizations"`) {
		h.mu.Lock()
		armed, entered, release := h.afterArmed, h.entered, h.release
		h.afterArmed = false
		h.mu.Unlock()
		if armed {
			close(entered)
			select {
			case <-release:
			case <-time.After(5 * time.Second):
			}
		}
	}
}

func (s *StoreSuite) TestSettingAnOrganizationsTierExpiresAfterTierTTLForCrossPodUpdates() {
	id, start := "org-"+uuid.NewString(), time.Now()
	changed, err := s.store.Organizations.SetTier(s.ctx, id, "tier-a")
	s.Require().NoError(err)
	s.True(changed)
	after := time.Now()
	s.True(s.store.Organizations.tiered.Holds("", id, "tier-a", start.Add(time.Minute-time.Second)))
	s.False(s.store.Organizations.tiered.Holds("", id, "tier-a", after.Add(time.Minute)))

	podA, err := s.openRouter()
	s.Require().NoError(err)
	defer func() { s.NoError(podA.Close()) }()
	podB, err := s.openRouter()
	s.Require().NoError(err)
	defer func() { s.NoError(podB.Close()) }()
	podA.Organizations.tierTTL = 50 * time.Millisecond
	hook := &organizationWriteHook{}
	podA.GlobalDB().AddQueryHook(hook)

	changed, err = podA.Organizations.SetTier(s.ctx, id, "tier-a")
	s.Require().NoError(err)
	s.True(changed, "SetTier checked Postgres even when row already has tier-a")
	s.EqualValues(1, hook.queries.Load())
	s.EqualValues(0, hook.rows.Load())
	s.Eventually(func() bool {
		return !podA.Organizations.tiered.Holds("", id, "tier-a", time.Now())
	}, settleFor, 10*time.Millisecond)
	changed, err = podA.Organizations.SetTier(s.ctx, id, "tier-a")
	s.Require().NoError(err)
	s.True(changed, "after TTL expiry SetTier checks Postgres again")
	s.EqualValues(2, hook.queries.Load())
	s.EqualValues(0, hook.rows.Load())

	s.Require().NoError(podB.Organizations.Upsert(s.ctx, &Organization{ID: id, Name: "Acme", Tier: "tier-b"}))

	var updated bool
	s.Eventually(func() bool {
		changed, err := podA.Organizations.SetTier(s.ctx, id, "tier-a")
		if err != nil {
			return false
		}
		if changed {
			updated = true
		}
		got, err := s.store.Organizations.Get(s.ctx, id)
		return err == nil && got.Tier == "tier-a"
	}, settleFor, 10*time.Millisecond)
	s.True(updated)
}

func (s *StoreSuite) TestConcurrentSetTierSerializesCacheAndPostgres() {
	id := "org-" + uuid.NewString()
	router, err := s.openRouter()
	s.Require().NoError(err)
	defer func() { s.NoError(router.Close()) }()
	hook := &pauseOrganizationWriteHook{}
	router.GlobalDB().AddQueryHook(hook)

	entered, release := hook.armAfter()
	type setResult struct {
		changed bool
		err     error
	}
	resA := make(chan setResult, 1)
	go func() {
		c, e := router.Organizations.SetTier(s.ctx, id, "tier-a")
		resA <- setResult{c, e}
	}()
	<-entered

	resB := make(chan setResult, 1)
	go func() {
		c, e := router.Organizations.SetTier(s.ctx, id, "tier-b")
		resB <- setResult{c, e}
	}()

	select {
	case b := <-resB:
		close(release)
		s.Require().NoError(b.err)
		a := <-resA
		s.Require().NoError(a.err)
		s.FailNow("concurrent SetTier finished before in-flight SetTier unlocked")
	case <-time.After(30 * time.Millisecond):
		close(release)
		a := <-resA
		b := <-resB
		s.Require().NoError(a.err)
		s.True(a.changed)
		s.Require().NoError(b.err)
		s.True(b.changed)
	}

	got, err := s.store.Organizations.Get(s.ctx, id)
	s.Require().NoError(err)
	s.Equal("tier-b", got.Tier)
	s.True(router.Organizations.tiered.Holds("", id, "tier-b", time.Now()))
	changed, err := router.Organizations.SetTier(s.ctx, id, "tier-a")
	s.Require().NoError(err)
	s.True(changed)
	got, err = s.store.Organizations.Get(s.ctx, id)
	s.Require().NoError(err)
	s.Equal("tier-a", got.Tier)
}

func (s *StoreSuite) TestConcurrentSetTierAndUpsertStayCoherent() {
	id := "org-" + uuid.NewString()
	router, err := s.openRouter()
	s.Require().NoError(err)
	defer func() { s.NoError(router.Close()) }()
	hook := &pauseOrganizationWriteHook{}
	router.GlobalDB().AddQueryHook(hook)

	entered, release := hook.armAfter()
	errSet := make(chan error, 1)
	go func() {
		_, err := router.Organizations.SetTier(s.ctx, id, "tier-a")
		errSet <- err
	}()
	<-entered

	doneUpsert := make(chan error, 1)
	go func() {
		doneUpsert <- router.Organizations.Upsert(s.ctx, &Organization{ID: id, Name: "Acme", Tier: "tier-b"})
	}()

	select {
	case err := <-doneUpsert:
		close(release)
		s.Require().NoError(err)
		s.Require().NoError(<-errSet)
		s.FailNow("concurrent Upsert finished before in-flight SetTier unlocked")
	case <-time.After(30 * time.Millisecond):
		close(release)
		s.Require().NoError(<-errSet)
		s.Require().NoError(<-doneUpsert)
	}

	got, err := s.store.Organizations.Get(s.ctx, id)
	s.Require().NoError(err)
	s.Equal("tier-b", got.Tier)
	s.False(router.Organizations.tiered.Holds("", id, "tier-a", time.Now()))
	changed, err := router.Organizations.SetTier(s.ctx, id, "tier-a")
	s.Require().NoError(err)
	s.True(changed)
	got, err = s.store.Organizations.Get(s.ctx, id)
	s.Require().NoError(err)
	s.Equal("tier-a", got.Tier)
}

func (s *StoreSuite) TestConcurrentIdenticalSetTierWritesOnce() {
	id := "org-" + uuid.NewString()
	router, err := s.openRouter()
	s.Require().NoError(err)
	defer func() { s.NoError(router.Close()) }()
	pauseHook := &pauseOrganizationWriteHook{}
	writeHook := &organizationWriteHook{}
	router.GlobalDB().AddQueryHook(pauseHook)
	router.GlobalDB().AddQueryHook(writeHook)

	entered, release := pauseHook.armBefore()
	var wg sync.WaitGroup
	errs := make([]error, 5)
	changed := make([]bool, 5)
	wg.Go(func() { changed[0], errs[0] = router.Organizations.SetTier(s.ctx, id, "verified") })
	<-entered
	for i := 1; i < len(errs); i++ {
		wg.Go(func() { changed[i], errs[i] = router.Organizations.SetTier(s.ctx, id, "verified") })
	}
	// Let waiting callers pass the unlocked Holds check and park on tierLock before release.
	time.Sleep(20 * time.Millisecond)
	close(release)
	wg.Wait()

	changedCount := 0
	for i, err := range errs {
		s.Require().NoError(err)
		if changed[i] {
			changedCount++
		}
	}
	s.Equal(1, changedCount)
	s.EqualValues(1, writeHook.queries.Load())
}

func (s *StoreSuite) openDropReplyStore(id, trigger string) (*Store, func(bool)) {
	parsed, err := url.Parse(s.dsn)
	s.Require().NoError(err)

	ln, err := net.Listen("tcp", "127.0.0.1:0")
	s.Require().NoError(err)

	proxiedURL := *parsed
	proxiedURL.Host = ln.Addr().String()

	var armed atomic.Bool
	var wg sync.WaitGroup

	pod, err := Open(proxiedURL.String())
	s.Require().NoError(err)
	s.T().Cleanup(func() {
		_ = pod.Close()
		_ = ln.Close()
		wg.Wait()
	})

	wg.Go(func() {
		for {
			clientConn, err := ln.Accept()
			if err != nil {
				return
			}
			wg.Go(func() {
				defer func() { _ = clientConn.Close() }()
				serverConn, err := net.Dial("tcp", parsed.Host)
				if err != nil {
					return
				}
				defer func() { _ = serverConn.Close() }()

				sawTarget := make(chan struct{})
				var once sync.Once
				wg.Go(func() {
					buf := make([]byte, 16*1024)
					for {
						n, err := clientConn.Read(buf)
						if n > 0 {
							if armed.Load() && bytes.Contains(buf[:n], []byte(trigger)) {
								once.Do(func() { close(sawTarget) })
							}
							if _, werr := serverConn.Write(buf[:n]); werr != nil {
								return
							}
						}
						if err != nil {
							_ = serverConn.Close()
							return
						}
					}
				})

				buf := make([]byte, 16*1024)
				for {
					n, err := serverConn.Read(buf)
					if n > 0 {
						select {
						case <-sawTarget:
							// Wait for Postgres to commit before dropping the reply so the driver returns an error after commit.
							if got, gerr := s.store.Organizations.Get(s.ctx, id); gerr == nil && got.Tier == trigger {
								_ = clientConn.Close()
								return
							}
						default:
						}
						if _, werr := clientConn.Write(buf[:n]); werr != nil {
							return
						}
					}
					if err != nil {
						return
					}
				}
			})
		}
	})

	return pod, armed.Store
}

func (s *StoreSuite) TestSetTierClearsCachedTierWhenCommitReplyIsLost() {
	id := "org-" + uuid.NewString()
	pod, arm := s.openDropReplyStore(id, "tier-b")

	changed, err := pod.Organizations.SetTier(s.ctx, id, "tier-a")
	s.Require().NoError(err)
	s.True(changed)

	arm(true)
	changed, err = pod.Organizations.SetTier(s.ctx, id, "tier-b")
	s.Require().Error(err)
	s.False(changed)
	arm(false)

	got, err := s.store.Organizations.Get(s.ctx, id)
	s.Require().NoError(err)
	s.Require().Equal("tier-b", got.Tier)

	changed, err = pod.Organizations.SetTier(s.ctx, id, "tier-a")
	s.Require().NoError(err)
	s.True(changed)
	got, err = s.store.Organizations.Get(s.ctx, id)
	s.Require().NoError(err)
	s.Equal("tier-a", got.Tier)
}

func (s *StoreSuite) TestUpsertClearsCachedTierWhenCommitReplyIsLost() {
	id := "org-" + uuid.NewString()
	pod, arm := s.openDropReplyStore(id, "tier-b")

	changed, err := pod.Organizations.SetTier(s.ctx, id, "tier-a")
	s.Require().NoError(err)
	s.True(changed)

	arm(true)
	err = pod.Organizations.Upsert(s.ctx, &Organization{ID: id, Name: "Acme", Tier: "tier-b"})
	s.Require().Error(err)
	arm(false)

	got, err := s.store.Organizations.Get(s.ctx, id)
	s.Require().NoError(err)
	s.Require().Equal("tier-b", got.Tier)

	changed, err = pod.Organizations.SetTier(s.ctx, id, "tier-a")
	s.Require().NoError(err)
	s.True(changed)
	got, err = s.store.Organizations.Get(s.ctx, id)
	s.Require().NoError(err)
	s.Equal("tier-a", got.Tier)
}

func (s *StoreSuite) TestUpsertPreservingTierKeepsExistingTierWhenEmptyAndReplacesWhenSet() {
	id := "org-" + uuid.NewString()
	created := Organization{ID: id, Name: "Acme", Tier: ""}
	s.Require().NoError(s.store.Organizations.UpsertPreservingTier(s.ctx, &created))
	s.Empty(created.Tier)

	changed, err := s.store.Organizations.SetTier(s.ctx, id, "tier-a")
	s.Require().NoError(err)
	s.True(changed)

	preserved := Organization{ID: id, Name: "Acme Inc", Tier: ""}
	s.Require().NoError(s.store.Organizations.UpsertPreservingTier(s.ctx, &preserved))
	s.Equal("tier-a", preserved.Tier)
	s.WithinDuration(created.CreatedAt, preserved.CreatedAt, time.Millisecond)

	got, err := s.store.Organizations.Get(s.ctx, id)
	s.Require().NoError(err)
	s.Equal("Acme Inc", got.Name)
	s.Equal("tier-a", got.Tier)
	s.False(s.store.Organizations.tiered.Holds("", id, "tier-a", time.Now()))

	replaced := Organization{ID: id, Name: "Acme Co", Tier: "tier-b"}
	s.Require().NoError(s.store.Organizations.UpsertPreservingTier(s.ctx, &replaced))
	s.Equal("tier-b", replaced.Tier)
	got, err = s.store.Organizations.Get(s.ctx, id)
	s.Require().NoError(err)
	s.Equal("Acme Co", got.Name)
	s.Equal("tier-b", got.Tier)

	changed, err = s.store.Organizations.SetTier(s.ctx, id, "tier-c")
	s.Require().NoError(err)
	s.True(changed)
	cancelled, cancel := context.WithCancel(s.ctx)
	cancel()
	s.Error(s.store.Organizations.UpsertPreservingTier(cancelled, &Organization{ID: id, Name: "Acme Err"}))
	s.False(s.store.Organizations.tiered.Holds("", id, "tier-c", time.Now()))
}

func (s *StoreSuite) TestConcurrentSetTierAndUpsertPreservingTierStayCoherent() {
	id := "org-" + uuid.NewString()
	router, err := s.openRouter()
	s.Require().NoError(err)
	defer func() { s.NoError(router.Close()) }()
	hook := &pauseOrganizationWriteHook{}
	router.GlobalDB().AddQueryHook(hook)

	entered, release := hook.armAfter()
	errSet := make(chan error, 1)
	go func() {
		_, err := router.Organizations.SetTier(s.ctx, id, "tier-a")
		errSet <- err
	}()
	<-entered

	preserved := Organization{ID: id, Name: "Acme Inc"}
	doneUpsert := make(chan error, 1)
	go func() {
		doneUpsert <- router.Organizations.UpsertPreservingTier(s.ctx, &preserved)
	}()

	select {
	case err := <-doneUpsert:
		close(release)
		s.Require().NoError(err)
		s.Require().NoError(<-errSet)
		s.FailNow("concurrent UpsertPreservingTier finished before in-flight SetTier unlocked")
	case <-time.After(30 * time.Millisecond):
		close(release)
		s.Require().NoError(<-errSet)
		s.Require().NoError(<-doneUpsert)
	}

	s.Equal("tier-a", preserved.Tier)
	got, err := s.store.Organizations.Get(s.ctx, id)
	s.Require().NoError(err)
	s.Equal("Acme Inc", got.Name)
	s.Equal("tier-a", got.Tier)
	s.False(router.Organizations.tiered.Holds("", id, "tier-a", time.Now()))
}

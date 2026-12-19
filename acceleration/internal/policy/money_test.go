//go:build integration

package policy

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"maps"
	"net"
	"net/http"
	"net/http/httptest"
	"net/http/httputil"
	"net/url"
	"os"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/google/uuid"
	"github.com/prometheus/client_golang/prometheus/testutil"
	"github.com/redis/rueidis"
	"github.com/uptrace/bun"

	"github.com/GetStream/Vision-Agents/acceleration/internal/config"
	"github.com/GetStream/Vision-Agents/acceleration/internal/routing"
	"github.com/GetStream/Vision-Agents/acceleration/internal/store"
	"github.com/GetStream/Vision-Agents/acceleration/internal/testenv/redisready"
	"github.com/GetStream/Vision-Agents/acceleration/internal/usage"
	"github.com/GetStream/Vision-Agents/acceleration/internal/usage/usagetest"
)

// The tiers the money tests read: one whose row admits billable work it cannot bill, one whose
// row refuses it, and one with no row, which the default tier answers for.
const (
	openTier    = "tier-a"
	closedTier  = "tier-b"
	rowlessTier = "tier-unknown"
)

// startUsage runs the money tests' usage service for the suite: the real one, on a database of
// the suite's own, with its management API. Every test has organizations of its own.
func (s *PolicySuite) startUsage() {
	s.service = usagetest.Start(s.T(), usagetest.Options{
		DSN: usagetest.Database(s.T(), fmt.Sprintf("usage_policy_%d", s.workerID)), ManageKey: "manage-" + uuid.NewString(),
		Logger: slog.New(slog.DiscardHandler),
	})
	s.service.SetTier(s.T(), usage.Tier{Name: openTier, FailMode: usage.FailOpen})
	s.service.SetTier(s.T(), usage.Tier{Name: closedTier, FailMode: usage.FailClosed})
}

func (s *PolicySuite) usage() *usagetest.Service { return s.service }

// front is the usage service as an enforcer reaches it: the real one, through a proxy the test
// can take down, which counts the standings, windows and tier list calls made through it. It counts them as its client
// makes them (RoundTrip), not as they reach the proxy, so a count is final once its callers have
// returned: the request of a call one gave up on can reach the proxy after.
type front struct {
	server *httptest.Server
	down   atomic.Bool
	// windowsDown drops the reads of usage windows alone. standingsDown drops the reads of
	// standings alone.
	windowsDown, standingsDown atomic.Bool
	// tiersGone answers the tier list with a 404, as a usage service that does not serve it yet.
	tiersGone atomic.Bool
	// standingsAfter delays each standings call by that many nanoseconds, so the limits of an
	// account land before its standing does.
	standingsAfter atomic.Int64
	// stalled holds every call until it is cleared or its caller gives up, as a service that
	// accepts connections and never answers.
	stalled   atomic.Bool
	standings atomic.Int64
	windows   atomic.Int64
	tiers     atomic.Int64
	// standingsGate, when set, holds each standings call that reaches the service until the gate
	// opens.
	standingsGate atomic.Pointer[standingsGate]
	// tiersHold, when set, holds the next tier list answer, already read from the service, until
	// the channel closes or its caller gives up. tiersHeld counts the answers it held.
	tiersHold atomic.Pointer[chan struct{}]
	tiersHeld atomic.Int64
}

// standingsGate holds standings calls until it is opened: the first `first` calls until openFirst,
// the rest until openRest. It counts the calls each group holds at once, and the most the rest held.
type standingsGate struct {
	first                   int64
	started                 atomic.Int64
	holdingFirst            atomic.Int64
	holdingRest, restPeak   atomic.Int64
	firstOpened, restOpened chan struct{}
	firstOnce, restOnce     sync.Once
}

func newStandingsGate(first int) *standingsGate {
	return &standingsGate{first: int64(first), firstOpened: make(chan struct{}), restOpened: make(chan struct{})}
}

// openFirst lets the first calls through. It can be called again.
func (g *standingsGate) openFirst() { g.firstOnce.Do(func() { close(g.firstOpened) }) }

// openRest lets the later calls through. It can be called again.
func (g *standingsGate) openRest() { g.restOnce.Do(func() { close(g.restOpened) }) }

// hold waits for the gate to open for the call that reaches it, or for its caller to give up.
func (g *standingsGate) hold(ctx context.Context) {
	if g.started.Add(1) <= g.first {
		g.holdingFirst.Add(1)
		defer g.holdingFirst.Add(-1)
		select {
		case <-g.firstOpened:
		case <-ctx.Done():
		}
		return
	}
	now := g.holdingRest.Add(1)
	defer g.holdingRest.Add(-1)
	for peak := g.restPeak.Load(); now > peak && !g.restPeak.CompareAndSwap(peak, now); peak = g.restPeak.Load() {
	}
	select {
	case <-g.restOpened:
	case <-ctx.Done():
	}
}

func (s *PolicySuite) front(service *usagetest.Service) *front {
	target, err := url.Parse(service.URL)
	s.Require().NoError(err)
	proxy := httputil.NewSingleHostReverseProxy(target)
	f := &front{}
	f.server = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		for f.stalled.Load() && r.Context().Err() == nil {
			time.Sleep(time.Millisecond)
		}
		if r.URL.Path == usage.PathStandings {
			if gate := f.standingsGate.Load(); gate != nil {
				gate.hold(r.Context())
			}
			time.Sleep(time.Duration(f.standingsAfter.Load()))
		}
		if f.down.Load() || (f.windowsDown.Load() && r.URL.Path == usage.PathWindows) ||
			(f.standingsDown.Load() && r.URL.Path == usage.PathStandings) {
			// The connection drops, as it does when the service is gone.
			panic(http.ErrAbortHandler)
		}
		if f.tiersGone.Load() && r.URL.Path == usage.PathTiers {
			http.NotFound(w, r)
			return
		}
		if r.URL.Path == usage.PathTiers {
			if hold := f.tiersHold.Swap(nil); hold != nil {
				read := httptest.NewRecorder()
				proxy.ServeHTTP(read, r)
				f.tiersHeld.Add(1)
				select {
				case <-*hold:
				case <-r.Context().Done():
					return
				}
				maps.Copy(w.Header(), read.Header())
				w.WriteHeader(read.Code)
				_, _ = w.Write(read.Body.Bytes())
				return
			}
		}
		proxy.ServeHTTP(w, r)
	}))
	s.T().Cleanup(f.server.Close)
	return f
}

// client is a usage client for service through the front, which counts the calls it makes.
func (f *front) client(s *PolicySuite, service *usagetest.Service) *usage.Client {
	client, err := usage.NewClient(usage.ClientOptions{URL: f.server.URL, Token: service.Token, HTTP: &http.Client{Transport: f}})
	s.Require().NoError(err)
	return client
}

func (f *front) RoundTrip(r *http.Request) (*http.Response, error) {
	switch r.URL.Path {
	case usage.PathStandings:
		f.standings.Add(1)
	case usage.PathWindows:
		f.windows.Add(1)
	case usage.PathTiers:
		f.tiers.Add(1)
	}
	return http.DefaultTransport.RoundTrip(r)
}

// logs is a log buffer safe to read while the enforcer writes to it.
type logs struct {
	mu  sync.Mutex
	buf bytes.Buffer
}

func (l *logs) Write(p []byte) (int, error) {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.buf.Write(p)
}

func (l *logs) String() string {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.buf.String()
}

// reading is an enforcer reading money from the suite's usage service through a front of its
// own, and what it logged.
type reading struct {
	*Enforcer
	front *front
	logs  *logs
}

func (s *PolicySuite) billed(change ...func(*Settings)) *reading {
	configs := s.store
	return s.billedOn(configs, change...)
}

// billedOn is billed, reading its policies and the shard through configs.
func (s *PolicySuite) billedOn(configs *store.Store, change ...func(*Settings)) *reading {
	service := s.usage()
	return s.billedThrough(s.front(service), service, configs, change...)
}

// untiered is a billed enforcer whose usage service cannot list the tiers until the test clears
// front.tiersGone.
func (s *PolicySuite) untiered(change ...func(*Settings)) *reading {
	service := s.usage()
	f := s.front(service)
	f.tiersGone.Store(true)
	return s.billedThrough(f, service, s.store, change...)
}

// billedThrough is an enforcer reading service through f.
func (s *PolicySuite) billedThrough(f *front, service *usagetest.Service, configs *store.Store, change ...func(*Settings)) *reading {
	client := f.client(s, service)
	written := &logs{}
	logger := slog.New(slog.NewTextHandler(written, &slog.HandlerOptions{Level: slog.LevelInfo}))
	enforcer := s.newEnforcer(configs, logger, append([]func(*Settings){func(settings *Settings) { settings.Usage = client }}, change...)...)
	return &reading{Enforcer: enforcer, front: f, logs: written}
}

// admit is Admit, which must refuse nothing outright.
func (s *PolicySuite) admit(enforcer *Enforcer, appID string) routing.Admission {
	admitted, err := enforcer.Admit(s.ctx, ownerOf(appID))
	s.Require().NoError(err)
	return admitted
}

// read waits for the organization's account to have landed a read asked since now. A read
// stamps when it landed, so the first to land since now may have been asked before; the pass
// after it was asked after.
func (s *PolicySuite) read(enforcer *Enforcer, organization string) {
	since := time.Now()
	for range 2 {
		s.eventually(func() bool {
			_, _ = enforcer.Admit(s.ctx, ownerOf(s.app))
			enforcer.money.mu.Lock()
			defer enforcer.money.mu.Unlock()
			acct := enforcer.money.accounts[organization]
			if acct == nil || !acct.read.After(since) {
				return false
			}
			since = acct.read
			return true
		}, 5*time.Second, 5*time.Millisecond, "the account is read")
	}
}

// pending is what the account still holds in either ledger.
func pending(enforcer *Enforcer, key string) int64 {
	return heldWhere(enforcer, key, func(*hold) bool { return true })
}

// balanceHeld is what the account holds against its balance and spend hard limit.
func balanceHeld(enforcer *Enforcer, key string) int64 {
	return heldWhere(enforcer, key, func(h *hold) bool { return h.balance })
}

// balanceFailedAt is when the account's balance read last failed.
func balanceFailedAt(enforcer *Enforcer, key string) time.Time {
	enforcer.money.mu.Lock()
	defer enforcer.money.mu.Unlock()
	return enforcer.money.accounts[key].balanceFailed
}

// limitsReadAt is when the account's limits last landed.
func limitsReadAt(enforcer *Enforcer, key string) time.Time {
	enforcer.money.mu.Lock()
	defer enforcer.money.mu.Unlock()
	return enforcer.money.accounts[key].limitsRead
}

// limitsHeld is what the account holds against the customer's limits.
func limitsHeld(enforcer *Enforcer, key string) int64 {
	return heldWhere(enforcer, key, func(h *hold) bool { return h.limits })
}

func heldWhere(enforcer *Enforcer, key string, counts func(*hold) bool) int64 {
	enforcer.money.mu.Lock()
	defer enforcer.money.mu.Unlock()
	acct := enforcer.money.accounts[key]
	if acct == nil {
		return 0
	}
	var sum int64
	for _, held := range acct.holds {
		if counts(held) {
			sum += held.micros
		}
	}
	return sum
}

// consistent checks that the running totals admission reads are what the holds add up to.
func (s *PolicySuite) consistent(enforcer *Enforcer, key string) {
	enforcer.money.mu.Lock()
	defer enforcer.money.mu.Unlock()
	acct := enforcer.money.accounts[key]
	if acct == nil {
		return
	}
	again := &account{}
	for _, held := range acct.holds {
		again.count(held, 1)
	}
	s.Equal(again.held, acct.held, "the balance's running total")
	if len(again.windows)+len(acct.windows) > 0 {
		s.Equal(again.windows, acct.windows, "the windows' running totals")
	}
}

// available is the organization's balance as an admission counts it: the standing's, less what
// is held.
func available(enforcer *Enforcer, organization string) int64 {
	enforcer.money.mu.Lock()
	defer enforcer.money.mu.Unlock()
	acct := enforcer.money.accounts[organization]
	if acct == nil {
		return 0
	}
	return acct.standing.BalanceMicros - acct.held
}

// owner is who the app's work is recorded under.
func (s *PolicySuite) owner() routing.Owner {
	return routing.Owner{CustomerID: s.app, Attribution: routing.Attribution{OrganizationID: s.org, APIKey: "key-a"}}
}

func (s *PolicySuite) TestAnOrganizationWithNoCreditMayNotSpend() {
	for _, tier := range []string{usage.DefaultTier, openTier} {
		s.Run(tier, func() {
			s.SetupTest()
			// An account unread for MaxStale is refused as unreadable, which is an ErrNoCredits too,
			// so a first read slow on a loaded machine would answer for the balance's own refusal.
			enforcer := s.billed(maxStale(time.Minute))
			s.joinTier(enforcer, s.app, s.org, tier)

			spend := s.spendRefused(enforcer.Enforcer, s.app, ErrNoCredits)

			s.ErrorContains(spend, "add credit", "every tier is prepaid, so no tier skips the check")
		})
	}
}

func (s *PolicySuite) TestAGrantLetsItSpend() {
	enforcer := s.billed()
	s.joinTier(enforcer, s.app, s.org, openTier)
	s.spendRefused(enforcer.Enforcer, s.app, ErrNoCredits)

	s.usage().Credit(s.T(), s.org, 1_000_000)

	s.eventually(func() bool { return s.admit(enforcer.Enforcer, s.app).Spend == nil }, 5*time.Second, 10*time.Millisecond)
}

func (s *PolicySuite) TestASuspendedOrganizationIsRefusedOutright() {
	enforcer := s.billed()
	s.usage().Credit(s.T(), s.org, 1_000_000)
	s.joinTier(enforcer, s.app, s.org, openTier)
	s.read(enforcer.Enforcer, s.org)

	s.usage().Suspend(s.T(), s.org, "chargeback on the card")

	var refused error
	s.eventually(func() bool {
		_, refused = enforcer.Admit(s.ctx, ownerOf(s.app))
		return errors.Is(refused, ErrSuspended)
	}, 5*time.Second, 10*time.Millisecond)
	s.NotContains(refused.Error(), "chargeback", "why stays with the operator")
	s.Contains(enforcer.logs.String(), "chargeback", "and is in the log")

	s.usage().Restore(s.T(), s.org)

	s.eventually(func() bool {
		_, err := enforcer.Admit(s.ctx, ownerOf(s.app))
		return err == nil
	}, 5*time.Second, 10*time.Millisecond)
}

func (s *PolicySuite) TestAnAppLimitIsMeasuredInTheBackground() {
	// A store of the test's own, so the hook is on before anything reads through it.
	db, err := store.Open(s.dsn)
	s.Require().NoError(err)
	s.T().Cleanup(func() { _ = db.Close() })
	reads := &requestReads{}
	db.GlobalDB().AddQueryHook(reads)
	configs := db
	enforcer := s.newEnforcer(configs, nil)
	s.limit(store.Limit{Subject: usage.SubjectApp, Level: store.LevelApp, OrganizationID: s.org, AppID: s.app, LimitMicros: 1_000_000})
	s.spend(s.app, 1_500_000)

	spend := s.spendRefused(enforcer, s.app, ErrBudgetSpent)
	s.ErrorContains(spend, `the daily limit of $1.00 on the app with ID "`+s.app+`"`)
	enforcer.Close()
	before := reads.reads.Load()
	for range 100 {
		s.ErrorIs(s.admit(enforcer, s.app).Spend, ErrBudgetSpent)
	}

	s.Equal(before, reads.reads.Load(), "no request row is summed on the request path")
}

// requestReads counts the reads of requests a store makes.
type requestReads struct{ reads atomic.Int64 }

func (*requestReads) BeforeQuery(ctx context.Context, _ *bun.QueryEvent) context.Context { return ctx }

func (r *requestReads) AfterQuery(_ context.Context, event *bun.QueryEvent) {
	if strings.HasPrefix(strings.TrimSpace(event.Query), "SELECT") && strings.Contains(event.Query, "requests") {
		r.reads.Add(1)
	}
}

// spendHardLimit is a spend hard limit of daily and monthly micros, nil for none.
func spendHardLimit(daily, monthly *int64) usage.Limits {
	return usage.Limits{SpendHardLimit: &usage.SpendHardLimit{DailyMicros: daily, MonthlyMicros: monthly}}
}

func (s *PolicySuite) TestTheDailySpendHardLimitRefusesBillableWork() {
	enforcer := s.billed()
	s.usage().Credit(s.T(), s.org, 100_000_000)
	s.usage().SetLimits(s.T(), s.org, spendHardLimit(new(int64(1_000_000)), nil))
	s.joinTier(enforcer, s.app, s.org, openTier)

	s.usage().Spend(s.T(), s.org, 1_000_000)

	spend := s.spendRefused(enforcer.Enforcer, s.app, ErrSystemLimit)
	s.NotErrorIs(spend, ErrNoCredits, "$99 of credit is left")
	_, midnight := usage.Window(usage.Daily, time.Now())
	s.Equal(fmt.Sprintf("the organization reached its daily spend hard limit of $1.00, and the limit resets at %s",
		midnight.Format(time.RFC3339)), spend.Error())
}

func (s *PolicySuite) TestTheMonthlySpendHardLimitNamesTheMonth() {
	enforcer := s.billed()
	s.usage().Credit(s.T(), s.org, 10_000_000_000)
	s.usage().SetLimits(s.T(), s.org, spendHardLimit(nil, new(int64(2_500_000_000))))
	s.joinTier(enforcer, s.app, s.org, openTier)

	s.usage().Spend(s.T(), s.org, 2_500_000_000)

	spend := s.spendRefused(enforcer.Enforcer, s.app, ErrSystemLimit)
	_, nextMonth := usage.Window(usage.Monthly, time.Now())
	s.Equal(fmt.Sprintf("the organization reached its monthly spend hard limit of $2,500.00, and the limit resets at %s",
		nextMonth.Format(time.RFC3339)), spend.Error())
	s.Equal(1, nextMonth.Day())
}

func (s *PolicySuite) TestAHoldCountsAgainstTheSpendHardLimit() {
	enforcer := s.billed()
	s.usage().Credit(s.T(), s.org, 100_000_000)
	s.usage().SetLimits(s.T(), s.org, spendHardLimit(new(int64(1_000_000)), nil))
	s.joinTier(enforcer, s.app, s.org, openTier)
	s.read(enforcer.Enforcer, s.org)
	s.Require().NoError(s.admit(enforcer.Enforcer, s.app).Spend)

	enforcer.Settle(s.owner(), uuid.Must(uuid.NewV7()), 1_000_000)

	s.ErrorIs(s.admit(enforcer.Enforcer, s.app).Spend, ErrSystemLimit, "with no write and no read")
}

// admitRunning is AdmitRunning for the suite's owner, which must refuse nothing outright.
func (s *PolicySuite) admitRunning(enforcer *Enforcer) routing.Admission {
	admitted, err := enforcer.AdmitRunning(s.ctx, s.owner())
	s.Require().NoError(err)
	return admitted
}

func (s *PolicySuite) TestWorkAlreadyRunningIsNotRefusedForCreditOtherWorkSetsAside() {
	enforcer := s.billed()
	s.usage().Credit(s.T(), s.org, 1_000_000)
	s.joinTier(enforcer, s.app, s.org, openTier)
	s.read(enforcer.Enforcer, s.org)

	s.Require().NoError(enforcer.Reserve(s.owner(), newID(), 1_500_000, time.Minute))

	s.ErrorIs(s.admit(enforcer.Enforcer, s.app).Spend, ErrNoCredits, "new work is refused for what is set aside")
	s.NoError(s.admitRunning(enforcer.Enforcer).Spend, "what runs goes on: $1.00 of credit is left")
}

func (s *PolicySuite) TestWorkAlreadyRunningIsRefusedOnceItsCreditIsSpent() {
	enforcer := s.billed()
	s.usage().Credit(s.T(), s.org, 1_000_000)
	s.joinTier(enforcer, s.app, s.org, openTier)
	s.read(enforcer.Enforcer, s.org)
	s.Require().NoError(s.admitRunning(enforcer.Enforcer).Spend)

	enforcer.Settle(s.owner(), newID(), 1_000_000)

	s.ErrorIs(s.admitRunning(enforcer.Enforcer).Spend, ErrNoCredits, "spent here, before the usage service has the row")
}

func (s *PolicySuite) TestWorkAlreadyRunningIsRefusedAtTheSpendHardLimitOnlyOnceItIsSpent() {
	enforcer := s.billed()
	s.usage().Credit(s.T(), s.org, 100_000_000)
	s.usage().SetLimits(s.T(), s.org, spendHardLimit(new(int64(1_000_000)), nil))
	s.joinTier(enforcer, s.app, s.org, openTier)
	s.read(enforcer.Enforcer, s.org)
	s.Require().NoError(enforcer.Reserve(s.owner(), newID(), 1_500_000, time.Minute))
	s.Require().ErrorIs(s.admit(enforcer.Enforcer, s.app).Spend, ErrSystemLimit, "new work is refused for what is set aside")
	s.Require().NoError(s.admitRunning(enforcer.Enforcer).Spend, "what runs is not")

	s.usage().Spend(s.T(), s.org, 1_000_000)

	s.eventually(func() bool { return errors.Is(s.admitRunning(enforcer.Enforcer).Spend, ErrSystemLimit) }, 5*time.Second,
		10*time.Millisecond, "refused once the limit is spent")
}

func (s *PolicySuite) TestWorkAlreadyRunningIsRefusedAtACustomersLimitOnlyOnceItIsSpent() {
	s.limit(store.Limit{Subject: usage.SubjectApp, Level: store.LevelApp, OrganizationID: s.org, AppID: s.app, LimitMicros: 1_000_000})
	s.Require().NoError(s.enforcer.Reserve(s.owner(), newID(), 1_500_000, time.Minute))
	s.spendRefused(s.enforcer, s.app, ErrBudgetSpent)
	s.Require().NoError(s.admitRunning(s.enforcer).Spend, "what runs is not refused for what is set aside")

	s.spend(s.app, 1_000_000)

	s.eventually(func() bool { return errors.Is(s.admitRunning(s.enforcer).Spend, ErrBudgetSpent) }, 5*time.Second,
		10*time.Millisecond, "refused once the limit is spent")
}

func (s *PolicySuite) TestWorkAlreadyRunningLeavesTheGrantsItsWorkIsRecordedOn() {
	s.limit(store.Limit{Subject: usage.SubjectApp, Level: store.LevelApp, OrganizationID: s.org, AppID: s.app, LimitMicros: 1_000_000})
	grant := store.LimitGrant{OrganizationID: s.org, Subject: usage.SubjectApp, AppID: s.app, AmountMicros: 2_000_000, Reason: "launch", Actor: "test"}
	s.Require().NoError(s.store.LimitGrants.Insert(s.ctx, &grant, store.LimitAudit{CustomerID: s.app, Source: store.AuditSourceAPI}))
	s.Require().NoError(s.enforcer.Reserve(s.owner(), newID(), 1_500_000, time.Minute))
	s.eventually(func() bool {
		admitted, err := s.enforcer.Admit(s.ctx, s.owner())
		return err == nil && admitted.Spend == nil && len(admitted.Grants) == 1
	}, 5*time.Second, 10*time.Millisecond, "admitted on the grant past the limit its hold spent")
	s.Require().NoError(s.admitRunning(s.enforcer).Spend)

	drawn := s.enforcer.Settle(s.owner(), newID(), 100_000)

	s.Equal([]int64{grant.ID}, drawn, "the row names what its admission chose, not what the check of running work saw")
}

func (s *PolicySuite) TestTheSpendHardLimitStartsAgainAtMidnightUTC() {
	var clock atomic.Pointer[time.Time]
	enforcer := s.billed(func(settings *Settings) {
		settings.Now = func() time.Time {
			if moved := clock.Load(); moved != nil {
				return *moved
			}
			return time.Now()
		}
	})
	s.usage().Credit(s.T(), s.org, 100_000_000)
	s.usage().SetLimits(s.T(), s.org, spendHardLimit(new(int64(1_000_000)), nil))
	s.joinTier(enforcer, s.app, s.org, openTier)
	s.usage().Spend(s.T(), s.org, 1_000_000)
	s.spendRefused(enforcer.Enforcer, s.app, ErrSystemLimit)

	_, midnight := usage.Window(usage.Daily, time.Now())
	tomorrow := midnight.Add(time.Second)
	clock.Store(&tomorrow)

	s.NoError(s.admit(enforcer.Enforcer, s.app).Spend, "the standing still counts yesterday's window, which counts as nothing today")
}

func (s *PolicySuite) TestAnOverrideRaisesTheSpendHardLimit() {
	enforcer := s.billed()
	s.usage().Credit(s.T(), s.org, 100_000_000)
	s.usage().SetLimits(s.T(), s.org, spendHardLimit(new(int64(1_000_000)), nil))
	s.joinTier(enforcer, s.app, s.org, openTier)
	s.usage().Spend(s.T(), s.org, 1_000_000)
	s.spendRefused(enforcer.Enforcer, s.app, ErrSystemLimit)

	s.usage().SetLimits(s.T(), s.org, spendHardLimit(new(int64(2_000_000)), nil))
	s.eventually(func() bool { return s.admit(enforcer.Enforcer, s.app).Spend == nil }, 5*time.Second, 10*time.Millisecond, "raised")

	s.usage().SetLimits(s.T(), s.org, spendHardLimit(new(int64(1_000_000)), nil))
	s.spendRefused(enforcer.Enforcer, s.app, ErrSystemLimit)
	s.usage().SetLimits(s.T(), s.org, usage.Limits{})
	s.eventually(func() bool { return s.admit(enforcer.Enforcer, s.app).Spend == nil }, 5*time.Second, 10*time.Millisecond,
		"back to the tier's, which has none")
}

func (s *PolicySuite) TestShadowModeAdmitsAndLogs() {
	for name, arrange := range map[string]func(organization string){
		"no credit": func(string) {},
		"the spend hard limit": func(organization string) {
			s.usage().Credit(s.T(), organization, 100_000_000)
			s.usage().SetLimits(s.T(), organization, spendHardLimit(new(int64(1_000_000)), nil))
			s.usage().Spend(s.T(), organization, 1_000_000)
		},
		"a suspension": func(organization string) {
			s.usage().Credit(s.T(), organization, 100_000_000)
			s.usage().Suspend(s.T(), organization, "a test")
		},
	} {
		s.Run(name, func() {
			s.SetupTest()
			enforcer := s.billed(func(settings *Settings) { settings.Mode = config.LimitsShadow })
			arrange(s.org)
			s.joinTier(enforcer, s.app, s.org, openTier)
			s.read(enforcer.Enforcer, s.org)

			s.eventually(func() bool {
				return strings.Contains(enforcer.logs.String(), "would refuse")
			}, 5*time.Second, 10*time.Millisecond)
			admitted, err := enforcer.Admit(s.ctx, ownerOf(s.app))
			s.NoError(err)
			s.NoError(admitted.Spend)
			s.Contains(enforcer.logs.String(), "organization="+s.org)
		})
	}
}

func (s *PolicySuite) TestOffModeChecksNothing() {
	enforcer := s.billed(func(settings *Settings) { settings.Mode = config.LimitsOff })
	s.usage().Suspend(s.T(), s.org, "a test")
	s.joinTier(enforcer, s.app, s.org, closedTier)

	s.never(func() bool {
		admitted, err := enforcer.Admit(s.ctx, ownerOf(s.app))
		return err != nil || admitted.Spend != nil
	}, 300*time.Millisecond, 10*time.Millisecond, "a suspended organization with no credit is admitted")
	s.Zero(enforcer.front.standings.Load(), "nothing is read")
}

func (s *PolicySuite) TestOneCallReadsEveryOrganization() {
	enforcer := s.billed(func(settings *Settings) { settings.Fresh, settings.Idle = time.Hour, time.Hour })
	organizations := make([]string, 150)
	for i := range organizations {
		organizations[i] = fmt.Sprintf("%s-%03d", s.org, i)
		s.joinTier(enforcer, fmt.Sprintf("%s-%03d", s.app, i), organizations[i], openTier)
	}
	s.eventually(func() bool {
		for _, organization := range organizations {
			enforcer.money.mu.Lock()
			acct := enforcer.money.accounts[organization]
			read := acct != nil && !acct.read.IsZero()
			enforcer.money.mu.Unlock()
			if !read {
				enforcer.money.wake()
				return false
			}
		}
		return true
	}, 10*time.Second, 20*time.Millisecond)
	// The test makes the next pass itself, so the loop's own cannot be counted with it: stop
	// waits for the loop's passes, which counted their calls as they made them.
	enforcer.money.stop()
	before := enforcer.front.standings.Load()

	enforcer.money.pass(s.ctx)

	s.EqualValues(2, enforcer.front.standings.Load()-before, "150 organizations are two calls of 100")
}

func (s *PolicySuite) TestAnOldAccountAnswersAtOnce() {
	enforcer := s.billed()
	s.usage().Credit(s.T(), s.org, 1_000_000)
	s.joinTier(enforcer, s.app, s.org, openTier)
	s.read(enforcer.Enforcer, s.org)
	// A service that never answers: an admission waiting on it would wait readTimeout.
	enforcer.front.stalled.Store(true)
	s.usage().Credit(s.T(), s.org, -1_000_000)

	started := time.Now()
	for range 1_000 {
		s.Require().NoError(s.admit(enforcer.Enforcer, s.app).Spend, "the old standing")
	}
	s.Less(time.Since(started), time.Second, "nothing waits on the usage service")

	enforcer.front.stalled.Store(false)
	s.spendRefused(enforcer.Enforcer, s.app, ErrNoCredits)
}

func (s *PolicySuite) TestAMissReadsThePoliciesNowAndTheMoneyLater() {
	no := false
	s.save(store.ScopeApp, s.app, store.PolicyDocument{
		DataPolicy:    store.PolicyDataPolicy{AllowTraining: &no},
		AllowedModels: &[]string{"openai/gpt-5.6-luna"},
	})
	// An account never read admits until it has gone unread for MaxStale, which the admission
	// itself can outlast: it waits FirstRead (250 ms) for the first read of the limits, and on a
	// loaded machine for the policies, so it needs a MaxStale far past both.
	enforcer := s.billed(maxStale(time.Minute))
	enforcer.front.down.Store(true)

	admitted, err := enforcer.Admit(s.ctx, ownerOf(s.app))

	s.Require().NoError(err)
	s.Require().NotNil(admitted.DataPolicy.AllowTraining)
	s.False(*admitted.DataPolicy.AllowTraining)
	s.Equal([]string{"openai/gpt-5.6-luna"}, admitted.Models)
	s.NoError(admitted.Spend, "no money read yet admits")
}

func (s *PolicySuite) TestJoinWarmsTheDecisionAndTheAccount() {
	no := false
	s.save(store.ScopeApp, s.app, store.PolicyDocument{DataPolicy: store.PolicyDataPolicy{AllowTraining: &no}})
	enforcer := s.billed()

	s.joinTier(enforcer, s.app, s.org, openTier)
	s.eventually(func() bool {
		enforcer.money.mu.Lock()
		defer enforcer.money.mu.Unlock()
		acct := enforcer.money.accounts[s.org]
		_, decided := enforcer.decided(s.app)
		return decided && acct != nil && !acct.read.IsZero()
	}, 5*time.Second, 5*time.Millisecond, "both are read without a request asking")

	locked, err := s.store.GlobalDB().BeginTx(s.ctx, nil)
	s.Require().NoError(err)
	defer locked.Rollback() //nolint:errcheck // nothing was written
	_, err = locked.ExecContext(s.ctx, "LOCK TABLE policies IN ACCESS EXCLUSIVE MODE")
	s.Require().NoError(err)
	started := time.Now()
	admitted, err := enforcer.Admit(s.ctx, ownerOf(s.app))
	elapsed := time.Since(started)

	s.Require().NoError(err)
	s.Less(elapsed, joinTimeout, "answered from memory with the policies locked, not after a read of them gives up")
	s.Require().NotNil(admitted.DataPolicy.AllowTraining)
	s.False(*admitted.DataPolicy.AllowTraining, "the app's floor")
	s.ErrorIs(admitted.Spend, ErrNoCredits, "the account's balance, which is nothing")
}

func (s *PolicySuite) TestSpendRecordedHereCountsAtOnce() {
	enforcer := s.billed()
	s.usage().Credit(s.T(), s.org, 1_000_000)
	s.joinTier(enforcer, s.app, s.org, openTier)
	s.read(enforcer.Enforcer, s.org)
	s.Require().NoError(s.admit(enforcer.Enforcer, s.app).Spend)

	enforcer.Settle(s.owner(), uuid.Must(uuid.NewV7()), 1_000_000)

	s.ErrorIs(s.admit(enforcer.Enforcer, s.app).Spend, ErrNoCredits, "with no write and no read")
}

func (s *PolicySuite) TestAHoldIsKeptUntilAReadAfterItsAck() {
	// A hold is dropped once PendingTTL passes unacked, which the two reads before the check can
	// outlast on a loaded machine; it is let go here by the ack alone.
	enforcer := s.billed(func(settings *Settings) { settings.PendingTTL = time.Hour })
	s.usage().Credit(s.T(), s.org, 3_000_000)
	s.joinTier(enforcer, s.app, s.org, openTier)
	s.read(enforcer.Enforcer, s.org)
	var over atomic.Int64
	sampling, stop := make(chan struct{}), make(chan struct{})
	go func() {
		defer close(sampling)
		for {
			select {
			case <-stop:
				return
			case <-time.After(5 * time.Millisecond):
				_, _ = enforcer.Admit(s.ctx, ownerOf(s.app))
				over.Store(max(over.Load(), available(enforcer.Enforcer, s.org)))
			}
		}
	}()
	usageID := uuid.Must(uuid.NewV7())

	enforcer.Settle(s.owner(), usageID, 1_000_000)
	event := s.usage().Spend(s.T(), s.org, 1_000_000, func(event *usage.Event) { event.UsageID = usageID })
	s.read(enforcer.Enforcer, s.org)
	s.EqualValues(1_000_000, pending(enforcer.Enforcer, s.org), "the ledger has the row, and nobody said so")
	enforcer.Acked([]routing.Acked{{UsageID: event.UsageID, OrganizationID: s.org, CostMicros: 1_000_000}})
	s.eventually(func() bool { return pending(enforcer.Enforcer, s.org) == 0 }, 5*time.Second, 5*time.Millisecond,
		"let go once a read asked for after the ack has landed")
	close(stop)
	<-sampling

	s.EqualValues(2_000_000, available(enforcer.Enforcer, s.org))
	s.LessOrEqual(over.Load(), int64(2_000_000), "never more than is truly left: counted twice for a while, never zero times")
}

func (s *PolicySuite) TestSpentTwiceUnderOneUsageIDHoldsOnce() {
	enforcer := s.billed()
	usageID := uuid.Must(uuid.NewV7())

	enforcer.Settle(s.owner(), usageID, 1_000_000)
	enforcer.Settle(s.owner(), usageID, 1_000_000)

	s.EqualValues(1_000_000, pending(enforcer.Enforcer, s.org))
}

func (s *PolicySuite) TestAnUnackedHoldExpires() {
	enforcer := s.billed()
	s.joinTier(enforcer, s.app, s.org, openTier)

	enforcer.Settle(s.owner(), uuid.Must(uuid.NewV7()), 1_250_000)

	s.eventually(func() bool { return pending(enforcer.Enforcer, s.org) == 0 }, 5*time.Second, 10*time.Millisecond)
	s.eventually(func() bool {
		return strings.Contains(enforcer.logs.String(), "expired before the usage service was known to count it") &&
			strings.Contains(enforcer.logs.String(), "micros=1250000")
	}, 5*time.Second, 10*time.Millisecond, "and how much is logged")
}

func (s *PolicySuite) TestAHoldOutlivesAnOutageOfTheUsageService() {
	// PendingTTL is the subject, so it is short; a second is what the standing read after the
	// recovery, which takes a few hundred ms on a loaded machine, fits in with the timer to spare.
	const ttl = time.Second
	for _, acked := range []bool{false, true} {
		s.Run(fmt.Sprintf("acked %t", acked), func() {
			s.SetupTest()
			enforcer := s.billed(func(settings *Settings) { settings.PendingTTL = ttl })
			s.usage().Credit(s.T(), s.org, 1_000_000)
			s.joinTier(enforcer, s.app, s.org, openTier)
			s.read(enforcer.Enforcer, s.org)
			usageID := uuid.Must(uuid.NewV7())
			enforcer.Settle(s.owner(), usageID, 1_000_000)
			s.Require().ErrorIs(s.admit(enforcer.Enforcer, s.app).Spend, ErrNoCredits)
			enforcer.front.down.Store(true)
			if acked {
				enforcer.Acked([]routing.Acked{{UsageID: usageID, OrganizationID: s.org, CostMicros: 1_000_000}})
			}

			app := s.app
			s.never(func() bool { return s.admit(enforcer.Enforcer, app).Spend == nil }, 2*ttl, 10*time.Millisecond,
				"an open tier answers on its last balance, less what was spent since, however long the outage")
			s.EqualValues(1_000_000, balanceHeld(enforcer.Enforcer, s.org))
			s.Contains(enforcer.logs.String(), "with no read of its balance to count it, so it is kept")

			enforcer.front.down.Store(false)
			recovered := time.Now()
			s.read(enforcer.Enforcer, s.org)
			if acked {
				s.eventually(func() bool { return balanceHeld(enforcer.Enforcer, s.org) == 0 }, 5*time.Second, 10*time.Millisecond,
					"an acked row is in the first standing asked for after the ack")
				s.NotContains(enforcer.logs.String(), "expired before")
				return
			}
			// A hold goes once a read asked after PendingTTL from the last failed read lands, so
			// what is asserted runs from that failure, not from a count of milliseconds a slow
			// read on a loaded machine may use up.
			timer := balanceFailedAt(enforcer.Enforcer, s.org).Add(ttl)
			held := balanceHeld(enforcer.Enforcer, s.org)
			if time.Now().Before(timer) {
				s.EqualValues(1_000_000, held, "the first read after an outage may come before the sweeper ships the backlog")
			}
			s.never(func() bool { return balanceHeld(enforcer.Enforcer, s.org) == 0 && time.Now().Before(timer) },
				time.Until(timer), 10*time.Millisecond, "its timer starts again from the recovery")
			s.eventually(func() bool { return balanceHeld(enforcer.Enforcer, s.org) == 0 }, 5*time.Second, 10*time.Millisecond,
				"let go PendingTTL after the recovery, once a read lands")
			s.GreaterOrEqual(time.Since(recovered), ttl-quick.Fresh, "from the last failed read, at most Fresh before")
			s.Contains(enforcer.logs.String(), "expired before the usage service was known to count it")
			s.consistent(enforcer.Enforcer, s.org)
		})
	}
}

func (s *PolicySuite) TestAnUnackedHoldGoesOnceTheShardSaysItShipped() {
	enforcer := s.billed(func(settings *Settings) { settings.PendingTTL = time.Hour })
	s.usage().Credit(s.T(), s.org, 1_000_000)
	s.joinTier(enforcer, s.app, s.org, openTier)
	s.read(enforcer.Enforcer, s.org)
	usageID := uuid.Must(uuid.NewV7())
	enforcer.Settle(s.owner(), usageID, 1_000_000)
	s.Require().ErrorIs(s.admit(enforcer.Enforcer, s.app).Spend, ErrNoCredits)

	// Another router's sweeper ships the row, so no ack of it reaches this one.
	_, err := s.store.Requests.InsertMany(s.ctx, []store.Request{{
		UsageID: usageID, Modality: "llm", CustomerID: s.app, Provider: "openai", Model: "gpt-5.6-luna",
		StartedAt: time.Now().UTC(), CostMicros: 1_000_000, Success: true, ToShip: true,
	}})
	s.Require().NoError(err)
	s.Require().NoError(s.store.Requests.Ship(s.ctx, []uuid.UUID{usageID}, nil))

	s.eventually(func() bool { return balanceHeld(enforcer.Enforcer, s.org) == 0 }, 5*time.Second, 10*time.Millisecond,
		"let go once a standing asked for after the shard said so lands, long before its timer")
	s.NotContains(enforcer.logs.String(), "expired before")
}

func (s *PolicySuite) TestAShardThatDoesNotAnswerKeepsUnackedHolds() {
	db, err := store.Open(s.dsn)
	s.Require().NoError(err)
	configs := db
	enforcer := s.billedOn(configs)
	s.usage().Credit(s.T(), s.org, 1_000_000)
	s.joinTier(enforcer, s.app, s.org, openTier)
	s.read(enforcer.Enforcer, s.org)
	enforcer.Settle(s.owner(), uuid.Must(uuid.NewV7()), 400_000)

	// Postgres is gone while the usage service answers: the writer could not have written
	// the row, nor a sweeper shipped it.
	s.Require().NoError(db.Close())

	s.never(func() bool { return balanceHeld(enforcer.Enforcer, s.org) == 0 }, 4*quick.PendingTTL, 10*time.Millisecond,
		"its timer starts again at every pass the shard does not answer")
	s.Contains(enforcer.logs.String(), "past its pending_ttl with no read of its balance to count it, so it is kept")
}

func (s *PolicySuite) TestBalanceHoldsGoOnTheStandingsWhileLimitsCannotBeRead() {
	enforcer := s.billed()
	s.usage().Credit(s.T(), s.org, 1_000_000)
	s.limit(store.Limit{Subject: usage.SubjectApp, Level: store.LevelApp, OrganizationID: s.org, AppID: s.app, LimitMicros: 10_000_000})
	s.joinTier(enforcer, s.app, s.org, openTier)
	s.read(enforcer.Enforcer, s.org)
	s.admit(enforcer.Enforcer, s.app)
	enforcer.front.windowsDown.Store(true)

	usageID := uuid.Must(uuid.NewV7())
	enforcer.Settle(s.owner(), usageID, 400_000)
	enforcer.Acked([]routing.Acked{{UsageID: usageID, OrganizationID: s.org, CostMicros: 400_000}})

	s.eventually(func() bool { return balanceHeld(enforcer.Enforcer, s.org) == 0 }, 5*time.Second, 10*time.Millisecond,
		"the balance counts it once the usage service does")
	s.NoError(s.admit(enforcer.Enforcer, s.app).Spend, "no insufficient_credits for spend the balance already counts")
	s.EqualValues(400_000, limitsHeld(enforcer.Enforcer, s.org), "the limits wait for a read of their subjects that counts it")

	enforcer.front.windowsDown.Store(false)
	s.eventually(func() bool { return limitsHeld(enforcer.Enforcer, s.org) == 0 }, 10*time.Second, 10*time.Millisecond,
		"and let it go once one lands")
	s.consistent(enforcer.Enforcer, s.org)
}

// counted is an enforcer reading the customer's limits from the counters of a usage service of
// the test's own, which mirrors its windows to the suites' Redis.
func (s *PolicySuite) counted() (*Enforcer, *usagetest.Service, rueidis.Client) {
	service := usagetest.Start(s.T(), usagetest.Options{
		DSN: usagetest.Database(s.T(), fmt.Sprintf("usage_policy_counters_%d", s.workerID)), RedisURL: usagetest.RedisURL(s.T()),
		ManageKey: "manage-" + uuid.NewString(), Logger: slog.New(slog.DiscardHandler),
	})
	counters := usagetest.Redis(s.T())
	configs := s.store
	enforcer := s.newEnforcer(configs, nil, func(settings *Settings) {
		settings.Usage, settings.Counters, settings.Fresh = service.Client, counters, time.Hour
		// The first admission waits for its read however slow the machine, so it is answered on
		// what the counters say, never on the tier's fail mode.
		settings.MaxStale, settings.FirstRead = 2*time.Hour, readTimeout
	})
	return enforcer, service, counters
}

// cuttable is the suites' Redis behind a TCP proxy the test can cut, as a Redis that stopped
// answering: every connection through it is closed, and new ones are refused.
type cuttable struct {
	listener net.Listener
	cut      atomic.Bool
	mu       sync.Mutex
	conns    []net.Conn
}

func (s *PolicySuite) cuttableRedis() (*cuttable, rueidis.Client) {
	target := os.Getenv("ROUTER_REDIS_ADDR")
	if target == "" {
		s.T().Skip("ROUTER_REDIS_ADDR not set")
	}
	listener, err := net.Listen("tcp", "127.0.0.1:0")
	s.Require().NoError(err)
	c := &cuttable{listener: listener}
	s.T().Cleanup(func() {
		_ = listener.Close()
		c.sever()
	})
	go func() {
		for {
			conn, err := listener.Accept()
			if err != nil {
				return
			}
			if c.cut.Load() {
				_ = conn.Close()
				continue
			}
			upstream, err := net.Dial("tcp", target)
			if err != nil {
				_ = conn.Close()
				continue
			}
			c.mu.Lock()
			if c.cut.Load() {
				// sever may have run while this connection was dialed, and it closes only the ones it sees.
				c.mu.Unlock()
				_ = conn.Close()
				_ = upstream.Close()
				continue
			}
			c.conns = append(c.conns, conn, upstream)
			c.mu.Unlock()
			go func() { _, _ = io.Copy(upstream, conn); _ = upstream.Close() }()
			go func() { _, _ = io.Copy(conn, upstream); _ = conn.Close() }()
		}
	}()
	options, err := rueidis.ParseURL("redis://" + listener.Addr().String() + "/" + strconv.Itoa(usagetest.RedisDB))
	s.Require().NoError(err)
	options.DisableCache = true
	client, err := redisready.NewClient(options)
	s.Require().NoError(err)
	s.T().Cleanup(client.Close)
	return c, client
}

// sever cuts every connection through the proxy, and every one after.
func (c *cuttable) sever() {
	c.cut.Store(true)
	c.mu.Lock()
	defer c.mu.Unlock()
	for _, conn := range c.conns {
		_ = conn.Close()
	}
	c.conns = nil
}

func (s *PolicySuite) TestCountersThatFailAreReadThroughTheService() {
	service := usagetest.Start(s.T(), usagetest.Options{
		DSN: usagetest.Database(s.T(), fmt.Sprintf("usage_policy_counters_%d", s.workerID)), RedisURL: usagetest.RedisURL(s.T()),
		ManageKey: "manage-" + uuid.NewString(), Logger: slog.New(slog.DiscardHandler),
	})
	redis, counters := s.cuttableRedis()
	configs := s.store
	front := s.front(service)
	windows := &front.windows
	client := front.client(s, service)
	enforcer := s.newEnforcer(configs, nil, func(settings *Settings) {
		settings.Usage, settings.Counters, settings.Fresh, settings.MaxStale = client, counters, time.Hour, 2*time.Hour
		settings.FirstRead = readTimeout
	})
	s.limit(store.Limit{Subject: usage.SubjectApp, Level: store.LevelApp, OrganizationID: s.org, AppID: s.app, LimitMicros: 1_000_000})
	service.Credit(s.T(), s.org, 10_000_000)
	// The app spends before its first read so its counter exists. A missing counter is read
	// through the service too, and such a read could land after the spend below.
	service.Spend(s.T(), s.org, 500_000, func(event *usage.Event) { event.AppID = s.app })
	s.joinTier(enforcer, s.app, s.org, openTier)
	s.Require().NoError(s.admit(enforcer, s.app).Spend, "read from the counters")
	before := windows.Load()
	s.Require().Zero(before, "the service was not asked while the counters answered")

	// A pass that fails on the counters reads the service once, and that read must see the spend:
	// the service holds its answers from the cut until the spend is in.
	front.stalled.Store(true)
	redis.sever()
	service.Spend(s.T(), s.org, 500_000, func(event *usage.Event) { event.AppID = s.app })
	front.stalled.Store(false)

	s.spendRefused(enforcer, s.app, ErrBudgetSpent)
	s.Greater(windows.Load(), before, "the service was asked for the counters")
	enforcer.money.mu.Lock()
	failed := enforcer.money.accounts[s.org].countersFailed
	enforcer.money.mu.Unlock()
	s.False(failed.IsZero(), "and is read instead of them for Fresh")
}

func (s *PolicySuite) TestALimitIsReadFromTheCounters() {
	enforcer, service, _ := s.counted()
	s.limit(store.Limit{Subject: usage.SubjectAPIKey, Level: store.LevelAPIKey, OrganizationID: s.org, AppID: s.app,
		APIKey: "key-a", LimitMicros: 1_000_000})
	service.Credit(s.T(), s.org, 10_000_000)
	s.joinTier(enforcer, s.app, s.org, openTier)
	s.NoError(s.admit(enforcer, s.app).Spend)

	service.Spend(s.T(), s.org, 1_000_000, func(event *usage.Event) { event.AppID, event.APIKey = s.app, "key-a" })

	var spend error
	s.eventually(func() bool {
		admitted, err := enforcer.Admit(s.ctx, s.owner())
		spend = admitted.Spend
		return err == nil && errors.Is(spend, ErrBudgetSpent)
	}, 5*time.Second, 10*time.Millisecond, "the counters are read every SpendEvery, though Fresh is an hour")
	s.ErrorContains(spend, `on the key "key-a" of the app with ID "`+s.app+`"`)
}

func (s *PolicySuite) TestAMissingCounterIsReadThroughTheService() {
	enforcer, service, counters := s.counted()
	s.limit(store.Limit{Subject: usage.SubjectApp, Level: store.LevelApp, OrganizationID: s.org, AppID: s.app, LimitMicros: 1_000_000})
	service.Credit(s.T(), s.org, 10_000_000)
	service.Spend(s.T(), s.org, 1_000_000, func(event *usage.Event) { event.AppID = s.app })
	key := usage.SubjectRef{OrganizationID: s.org, Subject: usage.SubjectApp, AppID: s.app}.Key(usage.CounterPrefix)
	s.Require().NoError(counters.Do(s.ctx, counters.B().Del().Key(key).Build()).Error(), "as a Redis that lost it")
	s.joinTier(enforcer, s.app, s.org, openTier)

	s.spendRefused(enforcer, s.app, ErrBudgetSpent)
	exists, err := counters.Do(s.ctx, counters.B().Exists().Key(key).Build()).AsInt64()
	s.Require().NoError(err)
	s.EqualValues(1, exists, "the service wrote the counter again")
}

func (s *PolicySuite) TestAMirroredAckLetsTheLimitsHoldGoOnTheNextCounterRead() {
	enforcer, service, _ := s.counted()
	s.limit(store.Limit{Subject: usage.SubjectApp, Level: store.LevelApp, OrganizationID: s.org, AppID: s.app, LimitMicros: 5_000_000})
	service.Credit(s.T(), s.org, 10_000_000)
	s.joinTier(enforcer, s.app, s.org, openTier)
	s.admit(enforcer, s.app)
	usageID := uuid.Must(uuid.NewV7())
	enforcer.Settle(s.owner(), usageID, 400_000)
	s.EqualValues(400_000, limitsHeld(enforcer, s.org))

	service.Spend(s.T(), s.org, 400_000, func(event *usage.Event) { event.UsageID, event.AppID = usageID, s.app })
	enforcer.Acked([]routing.Acked{{UsageID: usageID, OrganizationID: s.org, CostMicros: 400_000, Mirrored: true}})

	s.eventually(func() bool { return limitsHeld(enforcer, s.org) == 0 }, 5*time.Second, 10*time.Millisecond,
		"a counter read after the ack counts the row")
	s.consistent(enforcer, s.org)
}

func (s *PolicySuite) TestWithNoCountersALimitReadsTheUsageService() {
	enforcer := s.billed()
	s.usage().Credit(s.T(), s.org, 10_000_000)
	s.limit(store.Limit{Subject: usage.SubjectAPIKey, Level: store.LevelApp, OrganizationID: s.org, AppID: s.app, LimitMicros: 1_000_000})
	s.joinTier(enforcer, s.app, s.org, openTier)
	s.usage().Spend(s.T(), s.org, 1_000_000, func(event *usage.Event) { event.AppID, event.APIKey = s.app, "key-a" })

	var spend error
	s.eventually(func() bool {
		admitted, err := enforcer.Admit(s.ctx, s.owner())
		spend = admitted.Spend
		return err == nil && errors.Is(spend, ErrBudgetSpent)
	}, 5*time.Second, 10*time.Millisecond, "the key's spend is the usage service's")
	s.ErrorContains(spend, `on each key of the app with ID "`+s.app+`" is reached for the key "key-a"`)
	s.NoError(s.admit(enforcer.Enforcer, s.app).Spend, "work no key started is not the key's")
}

func (s *PolicySuite) TestAHoldMadeBeforeMidnightCountsAgainstTheBalanceButNotTheNewDay() {
	var clock atomic.Pointer[time.Time]
	enforcer := s.billed(func(settings *Settings) {
		settings.PendingTTL = time.Hour
		settings.Now = func() time.Time {
			if moved := clock.Load(); moved != nil {
				return *moved
			}
			return time.Now()
		}
	})
	s.usage().Credit(s.T(), s.org, 10_000_000)
	s.usage().SetLimits(s.T(), s.org, spendHardLimit(new(int64(1_000_000)), nil))
	s.limit(store.Limit{Subject: usage.SubjectApp, Level: store.LevelApp, OrganizationID: s.org, AppID: s.app, LimitMicros: 5_000_000})
	s.joinTier(enforcer, s.app, s.org, openTier)
	s.read(enforcer.Enforcer, s.org)
	enforcer.front.down.Store(true)
	enforcer.Settle(s.owner(), uuid.Must(uuid.NewV7()), 1_000_000)
	s.ErrorIs(s.admit(enforcer.Enforcer, s.app).Spend, ErrSystemLimit, "today's limit counts today's hold")

	_, midnight := usage.Window(usage.Daily, time.Now())
	tomorrow := midnight.Add(time.Second)
	clock.Store(&tomorrow)

	s.NoError(s.admit(enforcer.Enforcer, s.app).Spend, "yesterday's hold is not spent against today's limit")
	s.EqualValues(9_000_000, available(enforcer.Enforcer, s.org), "but the balance still counts it")
	enforcer.money.mu.Lock()
	acct := enforcer.money.accounts[s.org]
	app := usage.SubjectRef{OrganizationID: s.org, Subject: usage.SubjectApp, AppID: s.app}
	today := acct.heldAgainst(app, usage.Daily, tomorrow)
	yesterday := acct.heldAgainst(app, usage.Daily, midnight.Add(-time.Second))
	enforcer.money.mu.Unlock()
	s.Zero(today, "nor against today's limit")
	s.EqualValues(1_000_000, yesterday, "it stays in the window it was made in")
}

func (s *PolicySuite) TestAnAccountKeepsAtMostSoManyHoldsApart() {
	enforcer := s.billed()
	s.joinTier(enforcer, s.app, s.org, openTier)
	s.read(enforcer.Enforcer, s.org)
	enforcer.front.down.Store(true)
	ids := s.fold(enforcer)

	s.EqualValues(3*len(ids), pending(enforcer.Enforcer, s.org), "folding them counts the same money")
	s.consistent(enforcer.Enforcer, s.org)
	s.Contains(enforcer.logs.String(), "so the oldest is folded")

	enforcer.Settle(s.owner(), ids[0], 3)
	s.EqualValues(3*len(ids), pending(enforcer.Enforcer, s.org), "a folded row recorded again is held once")
	s.consistent(enforcer.Enforcer, s.org)
}

func (s *PolicySuite) TestAFoldedHoldKeepsItsAck() {
	for _, when := range []string{"before folding", "after folding"} {
		s.Run(when, func() {
			s.SetupTest()
			enforcer := s.billed(func(settings *Settings) { settings.PendingTTL = time.Hour })
			s.usage().Credit(s.T(), s.org, 1_000_000_000)
			s.joinTier(enforcer, s.app, s.org, openTier)
			s.read(enforcer.Enforcer, s.org)
			enforcer.front.down.Store(true)
			var ids []uuid.UUID
			if when == "before folding" {
				ids = s.hold(enforcer, maxHolds+10)
				s.ack(enforcer, ids)
				s.folded(enforcer)
			} else {
				ids = s.fold(enforcer)
				s.ack(enforcer, ids)
			}
			s.consistent(enforcer.Enforcer, s.org)

			enforcer.front.down.Store(false)
			s.eventually(func() bool { return balanceHeld(enforcer.Enforcer, s.org) == 0 }, 5*time.Second, 10*time.Millisecond,
				"every acked row goes with the first standing after its ack, folded or not")
			s.NotContains(enforcer.logs.String(), "expired before", "an acked fold is not taken for one the ledger never had")
			s.consistent(enforcer.Enforcer, s.org)
		})
	}
}

func (s *PolicySuite) TestAPolicyReadThatFailsAdmitsOnceAndIsNotKept() {
	configs := s.store
	enforcer := s.newEnforcer(configs, nil)
	locked, err := s.store.GlobalDB().BeginTx(s.ctx, nil)
	s.Require().NoError(err)
	defer locked.Rollback() //nolint:errcheck // nothing was written
	_, err = locked.ExecContext(s.ctx, "LOCK TABLE policies IN ACCESS EXCLUSIVE MODE")
	s.Require().NoError(err)

	started := time.Now()
	admitted, err := enforcer.Admit(s.ctx, ownerOf(s.app))

	s.Require().NoError(err, "admitted on a read that did not land")
	s.NoError(admitted.Spend)
	s.Less(time.Since(started), 2*joinTimeout, "bounded by its own timeout")
	_, kept := enforcer.decided(s.app)
	s.False(kept, "nothing unread is kept to answer the next request")

	s.Require().NoError(locked.Rollback())
	_, err = enforcer.Admit(s.ctx, ownerOf(s.app))
	s.Require().NoError(err)
	_, kept = enforcer.decided(s.app)
	s.True(kept, "the next request reads them, and keeps what it read")
}

// hold holds n rows of 3 micros each against the suite's organization.
func (s *PolicySuite) hold(enforcer *reading, n int) []uuid.UUID {
	ids := make([]uuid.UUID, n)
	for i := range ids {
		ids[i] = uuid.Must(uuid.NewV7())
		enforcer.Settle(s.owner(), ids[i], 3)
	}
	return ids
}

// fold holds more rows than an account keeps apart and waits for the oldest to be folded.
func (s *PolicySuite) fold(enforcer *reading) []uuid.UUID {
	ids := s.hold(enforcer, maxHolds+10)
	s.folded(enforcer)
	return ids
}

func (s *PolicySuite) folded(enforcer *reading) {
	s.eventually(func() bool {
		enforcer.money.mu.Lock()
		defer enforcer.money.mu.Unlock()
		return len(enforcer.money.accounts[s.org].folded) > 0
	}, 5*time.Second, 10*time.Millisecond, "the oldest are folded")
}

func (s *PolicySuite) ack(enforcer *reading, ids []uuid.UUID) {
	acked := make([]routing.Acked, len(ids))
	for i, id := range ids {
		acked[i] = routing.Acked{UsageID: id, OrganizationID: s.org, CostMicros: 3}
	}
	enforcer.Acked(acked)
}

// lockLimits holds the limits table from another session until the test ends.
func (s *PolicySuite) lockLimits() {
	locked, err := s.store.GlobalDB().BeginTx(s.ctx, nil)
	s.Require().NoError(err)
	s.T().Cleanup(func() { _ = locked.Rollback() })
	_, err = locked.ExecContext(s.ctx, "LOCK TABLE limits IN ACCESS EXCLUSIVE MODE")
	s.Require().NoError(err)
}

func (s *PolicySuite) TestPastMaxStaleLimitsThatCannotBeReadFollowTheTier() {
	for tier, refused := range map[string]bool{closedTier: true, openTier: false} {
		s.Run(tier, func() {
			s.SetupTest()
			enforcer := s.billed()
			s.usage().Credit(s.T(), s.org, 1_000_000)
			s.limit(store.Limit{Subject: usage.SubjectApp, Level: store.LevelApp, OrganizationID: s.org, AppID: s.app, LimitMicros: 1_000_000})
			s.joinTier(enforcer, s.app, s.org, tier)
			s.read(enforcer.Enforcer, s.org)
			s.Require().NoError(s.admit(enforcer.Enforcer, s.app).Spend)
			s.lockLimits()

			// The settings' clock only says which day a limit counts in, not how old a read is, so
			// staleness is judged against the stamp of the last read of the limits: a refusal
			// counts against the test only while that read is no older than MaxStale, however long
			// a loaded machine took to get here from it.
			app, organization := s.app, s.org
			var within int
			s.never(func() bool {
				refused := s.admit(enforcer.Enforcer, app).Spend != nil
				if time.Since(limitsReadAt(enforcer.Enforcer, organization)) > quick.MaxStale {
					return false
				}
				within++
				return refused
			}, quick.MaxStale/2, 10*time.Millisecond, "within MaxStale the last limits read answer")
			s.Positive(within, "the last limits read was still within MaxStale when the window began")
			if !refused {
				s.never(func() bool { return s.admit(enforcer.Enforcer, app).Spend != nil }, 3*quick.MaxStale, 10*time.Millisecond,
					"an open tier admits on the last limits read, however old")
				return
			}
			spend := s.spendRefused(enforcer.Enforcer, app, ErrBudgetSpent)
			s.ErrorContains(spend, "cannot read the spend limits")
			s.NotErrorIs(spend, ErrNoCredits, "the balance is read on time while the limits wait on Postgres")
			s.read(enforcer.Enforcer, organization)
		})
	}
}

// A limit on a subject the work does not belong to leaves the account's own limits read as the
// only thing to go stale: no subject of the work waits on a read that fails with them.
func (s *PolicySuite) TestPastMaxStaleLimitsOfAnAccountWhoseWorkNeedsNoSubjectFollowTheTier() {
	enforcer := s.billed()
	s.usage().Credit(s.T(), s.org, 1_000_000)
	s.limit(store.Limit{Subject: usage.SubjectUser, Level: store.LevelApp, OrganizationID: s.org, AppID: s.app, LimitMicros: 1_000_000})
	s.joinTier(enforcer, s.app, s.org, closedTier)
	s.read(enforcer.Enforcer, s.org)
	s.Require().NoError(s.admit(enforcer.Enforcer, s.app).Spend, "work with no user is under no user's limit")
	s.lockLimits()

	spend := s.spendRefused(enforcer.Enforcer, s.app, ErrBudgetSpent)
	s.ErrorContains(spend, "cannot read the spend limits")
	s.NotErrorIs(spend, ErrNoCredits, "the balance is read on time while the limits wait on Postgres")
	s.GreaterOrEqual(time.Since(limitsReadAt(enforcer.Enforcer, s.org)), quick.MaxStale, "after the limits went unread for MaxStale")
}

func (s *PolicySuite) TestAFreshRoutersFirstAdmissionReadsTheLimitFirst() {
	s.limit(store.Limit{Subject: usage.SubjectUser, Level: store.LevelApp, OrganizationID: s.org, AppID: s.app, LimitMicros: 500_000})
	s.spendAs(store.Request{CustomerID: s.app, UserID: "u1", CostMicros: 600_000})
	configs := s.store
	enforcer := s.newEnforcer(configs, nil, func(settings *Settings) { settings.Fresh, settings.SumEvery = time.Hour, time.Hour })

	admitted, err := enforcer.Admit(s.ctx, routing.Owner{CustomerID: s.app, Attribution: routing.Attribution{UserID: "u1"}})

	s.Require().NoError(err)
	s.ErrorIs(admitted.Spend, ErrUserLimit, "the first admission, with the loops an hour away")
}

func (s *PolicySuite) TestASubjectSeenAgainAfterIdleIsReadBeforeItsAdmission() {
	s.limit(store.Limit{Subject: usage.SubjectApp, Level: store.LevelApp, OrganizationID: s.org, AppID: s.app, LimitMicros: 1_000_000})
	s.spend(s.app, 400_000)
	configs := s.store
	enforcer := s.newEnforcer(configs, nil, idle, func(settings *Settings) { settings.SumEvery = time.Hour })
	s.Require().NoError(s.admit(enforcer, s.app).Spend)
	s.eventually(func() bool {
		enforcer.money.mu.Lock()
		defer enforcer.money.mu.Unlock()
		return enforcer.money.accounts[s.org] == nil
	}, 5*time.Second, 10*time.Millisecond, "dropped once unused for Idle")

	s.spend(s.app, 700_000)

	s.ErrorIs(s.admit(enforcer, s.app).Spend, ErrBudgetSpent, "read again at its next admission, with the sums an hour away")
}

func (s *PolicySuite) TestLimitsNeverReadAdmitWhateverTheTier() {
	enforcer := s.billed(func(settings *Settings) { settings.Idle = time.Minute })
	s.usage().Credit(s.T(), s.org, 1_000_000)
	s.limit(store.Limit{Subject: usage.SubjectApp, Level: store.LevelApp, OrganizationID: s.org, AppID: s.app, LimitMicros: 1_000_000})
	s.lockLimits()
	s.joinTier(enforcer, s.app, s.org, closedTier)
	s.eventually(func() bool {
		enforcer.money.mu.Lock()
		defer enforcer.money.mu.Unlock()
		acct := enforcer.money.accounts[s.org]
		return acct != nil && !acct.read.IsZero()
	}, 5*time.Second, 5*time.Millisecond, "the standing is read; the limits wait on Postgres")

	started := time.Now()
	spend := s.admit(enforcer.Enforcer, s.app).Spend
	waited := time.Since(started)

	s.GreaterOrEqual(waited, defaultFirstRead, "it waited for the first read")
	s.Less(waited, 4*defaultFirstRead, "for FirstRead, not for the read")
	s.NoError(spend, "a closed tier admits on limits never read, until they land")
	started = time.Now()
	s.NoError(s.admit(enforcer.Enforcer, s.app).Spend)
	s.Less(time.Since(started), defaultFirstRead, "the next waits on the read under way no longer than its own")
}

func (s *PolicySuite) TestASubjectsFirstReadThatDoesNotLandFollowsTheTier() {
	for tier, refused := range map[string]bool{closedTier: true, openTier: false} {
		s.Run(tier, func() {
			s.SetupTest()
			enforcer := s.billed(func(settings *Settings) { settings.Idle = time.Minute })
			s.usage().Credit(s.T(), s.org, 1_000_000)
			s.limit(store.Limit{Subject: usage.SubjectApp, Level: store.LevelApp, OrganizationID: s.org, AppID: s.app, LimitMicros: 1_000_000})
			enforcer.front.windowsDown.Store(true)
			s.joinTier(enforcer, s.app, s.org, tier)
			s.eventually(func() bool {
				enforcer.money.mu.Lock()
				defer enforcer.money.mu.Unlock()
				acct := enforcer.money.accounts[s.org]
				return acct != nil && !acct.read.IsZero() && acct.limited
			}, 5*time.Second, 5*time.Millisecond, "the standing and the limits are read; the app's spend cannot be")

			spend := s.admit(enforcer.Enforcer, s.app).Spend

			if !refused {
				s.NoError(spend, "an open tier admits")
				return
			}
			s.ErrorIs(spend, ErrBudgetSpent)
			s.ErrorContains(spend, "cannot read the spend limits")
		})
	}
}

func (s *PolicySuite) TestWithNoUsageServiceLimitsThatCannotBeReadAdmit() {
	s.limit(store.Limit{Subject: usage.SubjectApp, Level: store.LevelApp, OrganizationID: s.org, AppID: s.app, LimitMicros: 1_000_000})
	s.Require().NoError(s.admit(s.enforcer, s.app).Spend)
	s.lockLimits()

	app := s.app
	s.never(func() bool { return s.admit(s.enforcer, app).Spend != nil }, 3*quick.MaxStale, 10*time.Millisecond,
		"a self-hosted router has no tier, and admits on the last limits read")
}

// limitsReads counts the reads of the limits table a store makes.
type limitsReads struct{ reads atomic.Int64 }

func (*limitsReads) BeforeQuery(ctx context.Context, _ *bun.QueryEvent) context.Context { return ctx }

func (r *limitsReads) AfterQuery(_ context.Context, event *bun.QueryEvent) {
	if strings.Contains(event.Query, `FROM "limits"`) {
		r.reads.Add(1)
	}
}

func (s *PolicySuite) TestAColdStartReadsItsFirstAccountsInBatches() {
	// Policies cached in Redis, as a router has them, so the admissions reach their first read
	// of money together rather than as each read of its policies lands.
	db, err := redisready.Retry(os.Getenv("ROUTER_REDIS_ADDR"), func() (*store.Store, error) {
		return store.OpenShards(store.Options{DSN: s.dsn, Redis: store.Redis{Address: os.Getenv("ROUTER_REDIS_ADDR")}})
	})
	s.Require().NoError(err)
	s.T().Cleanup(func() { _ = db.Close() })
	reads := &limitsReads{}
	db.GlobalDB().AddQueryHook(reads)
	configs := db
	// The loops read nothing on their own, and an admission waits for its read as long as the
	// read may take, however slow a loaded machine makes the batch, with the balance not read
	// yet refusing nothing. Spend is read from the usage service, whose windows a first read asks
	// for every subject it reads, even those a pass of the limits loop read first.
	billed := s.billedOn(configs, func(settings *Settings) {
		settings.Fresh, settings.SpendEvery, settings.SumEvery, settings.FirstRead = time.Hour, time.Hour, time.Hour, readTimeout
		settings.MaxStale = time.Hour
	})
	enforcer := billed.Enforcer
	const accounts = 60
	apps := make([]string, accounts)
	for i := range apps {
		apps[i] = fmt.Sprintf("%s-%02d", s.app, i)
		organization := fmt.Sprintf("%s-%02d", s.org, i)
		s.registerApp(s.store, apps[i], organization)
		s.limit(store.Limit{Subject: usage.SubjectApp, Level: store.LevelApp, OrganizationID: organization, AppID: apps[i], LimitMicros: 1})
		s.usage().Credit(s.T(), organization, 1_000_000)
		s.usage().Spend(s.T(), organization, 1, func(event *usage.Event) { event.AppID = apps[i] })
		_, _, _, err := enforcer.policies(s.ctx, apps[i])
		s.Require().NoError(err)
		_, err = configs.Policies.HasUsers(s.ctx, apps[i])
		s.Require().NoError(err)
	}
	before, windowsBefore := reads.reads.Load(), billed.front.windows.Load()

	var refused atomic.Int64
	var admitting sync.WaitGroup
	for _, app := range apps {
		admitting.Go(func() {
			admitted, err := enforcer.Admit(s.ctx, ownerOf(app))
			if err == nil && errors.Is(admitted.Spend, ErrBudgetSpent) {
				refused.Add(1)
			}
		})
	}
	admitting.Wait()

	s.EqualValues(accounts, refused.Load(), "every first admission read its limit and spend first")
	s.LessOrEqual(reads.reads.Load()-before, int64(accounts/10), "in batches, not a read of the limits per account")
	s.LessOrEqual(billed.front.windows.Load()-windowsBefore, int64(accounts/10), "in batches, not a read of the spend per account")
}

func (s *PolicySuite) TestAChangedLimitIsHeldToTheLastSpendReadAtOnce() {
	configs := s.store
	enforcer := s.newEnforcer(configs, nil, func(settings *Settings) { settings.SumEvery = time.Hour })
	limit := s.limit(store.Limit{Subject: usage.SubjectApp, Level: store.LevelApp, OrganizationID: s.org, AppID: s.app, LimitMicros: 2_000_000})
	s.spend(s.app, 1_500_000)
	key := usage.SubjectRef{OrganizationID: s.org, Subject: usage.SubjectApp, AppID: s.app}.Key(usage.CounterPrefix)
	s.eventually(func() bool {
		// The subjects are those of the admissions made once the limits were read.
		s.Require().NoError(s.admit(enforcer, s.app).Spend)
		enforcer.money.mu.Lock()
		defer enforcer.money.mu.Unlock()
		acct := enforcer.money.accounts[s.org]
		return acct != nil && acct.subjects[key] != nil && !acct.subjects[key].read.IsZero()
	}, 5*time.Second, 10*time.Millisecond, "summed once, when the subject was first seen")

	lower := int64(1_000_000)
	_, err := s.store.Limits.Update(s.ctx, s.org, limit.ID, store.LimitChange{LimitMicros: &lower, UpdatedBy: "test"},
		store.LimitAudit{CustomerID: s.app, Source: store.AuditSourceAPI})
	s.Require().NoError(err)

	s.spendRefused(enforcer, s.app, ErrBudgetSpent)
}

func (s *PolicySuite) TestAnAppInNoOrganizationLetsGoOfItsHoldOnceWritten() {
	enforcer := s.billed()
	alone := routing.Owner{CustomerID: s.app + "-alone", Attribution: routing.Attribution{APIKey: "key-a"}}
	usageID := uuid.Must(uuid.NewV7())
	enforcer.Settle(alone, usageID, 1_000_000)
	s.Require().EqualValues(1_000_000, pending(enforcer.Enforcer, appAccount(alone.CustomerID)))

	enforcer.Written([]routing.Acked{{UsageID: usageID, CostMicros: 1_000_000}})

	s.eventually(func() bool { return pending(enforcer.Enforcer, appAccount(alone.CustomerID)) == 0 }, 5*time.Second, 10*time.Millisecond,
		"the usage service never ships a row with no organization, so the shard is its ledger")
}

func (s *PolicySuite) TestAnOrganizationsHoldWaitsForTheUsageServiceNotTheShard() {
	enforcer := s.billed()
	s.joinTier(enforcer, s.app, s.org, openTier)
	usageID := uuid.Must(uuid.NewV7())
	enforcer.Settle(s.owner(), usageID, 1_000_000)

	enforcer.Written([]routing.Acked{{UsageID: usageID, OrganizationID: s.org, CostMicros: 1_000_000}})

	enforcer.money.mu.Lock()
	defer enforcer.money.mu.Unlock()
	s.True(enforcer.money.accounts[s.org].holds[usageID].ackedAt.IsZero(), "the balance is the usage service's")
}

func (s *PolicySuite) TestShadowCountsEveryRefusalAndSaysWhatItRead() {
	enforcer := s.billed(func(settings *Settings) { settings.Mode = config.LimitsShadow })
	s.joinTier(enforcer, s.app, s.org, openTier)
	s.read(enforcer.Enforcer, s.org)
	before := testutil.ToFloat64(wouldRefuse.WithLabelValues(reasonNoCredit))

	for range 5 {
		s.NoError(s.admit(enforcer.Enforcer, s.app).Spend)
	}

	s.GreaterOrEqual(testutil.ToFloat64(wouldRefuse.WithLabelValues(reasonNoCredit))-before, 5.0, "every one, though the log is throttled")
	logged := enforcer.logs.String()
	s.Equal(1, strings.Count(logged, `msg="would refuse"`), "once a minute per organization and reason")
	for _, field := range []string{"balance_micros=0", "held_micros=0", "read_age=", "organization=" + s.org, "app=" + s.app} {
		s.Contains(logged, field)
	}
}

func (s *PolicySuite) TestShadowNeverSaysASuspendedOrganizationWasRefused() {
	enforcer := s.billed(func(settings *Settings) { settings.Mode = config.LimitsShadow })
	s.usage().Credit(s.T(), s.org, 1_000_000)
	s.usage().Suspend(s.T(), s.org, "a test")
	s.joinTier(enforcer, s.app, s.org, openTier)
	s.read(enforcer.Enforcer, s.org)

	s.NoError(s.admit(enforcer.Enforcer, s.app).Spend)

	s.Contains(enforcer.logs.String(), "reason=suspended")
	s.Contains(enforcer.logs.String(), `status_reason="a test"`)
	s.NotContains(enforcer.logs.String(), "refused a suspended")
}

func (s *PolicySuite) TestAnAppsOwnAccountIsNamedAsTheApp() {
	s.Equal([]any{"app", "app-1"}, who(appAccount("app-1")))
	s.Equal([]any{"organization", "org-1"}, who("org-1"))
}

func (s *PolicySuite) TestAnAckForAnotherReplicasRowIsIgnored() {
	enforcer := s.billed()
	usageID := uuid.Must(uuid.NewV7())
	enforcer.Settle(s.owner(), usageID, 1_000_000)

	enforcer.Acked([]routing.Acked{{UsageID: uuid.Must(uuid.NewV7()), OrganizationID: s.org, CostMicros: 7}})
	enforcer.Acked([]routing.Acked{{UsageID: uuid.Must(uuid.NewV7()), OrganizationID: "org-elsewhere", CostMicros: 7}})

	s.EqualValues(1_000_000, pending(enforcer.Enforcer, s.org))
	enforcer.money.mu.Lock()
	defer enforcer.money.mu.Unlock()
	s.True(enforcer.money.accounts[s.org].holds[usageID].ackedAt.IsZero(), "the hold is not the row acked")
}

func (s *PolicySuite) TestPastMaxStaleAClosedTierIsRefusedBillableWork() {
	for tier, refused := range map[string]bool{closedTier: true, rowlessTier: true, openTier: false} {
		s.Run(tier, func() {
			s.SetupTest()
			enforcer := s.billed()
			s.usage().Credit(s.T(), s.org, 1_000_000)
			s.joinTier(enforcer, s.app, s.org, tier)
			s.read(enforcer.Enforcer, s.org)
			s.Require().NoError(s.admit(enforcer.Enforcer, s.app).Spend)

			enforcer.front.down.Store(true)

			if !refused {
				s.never(func() bool { return s.admit(enforcer.Enforcer, s.app).Spend != nil }, 500*time.Millisecond, 10*time.Millisecond,
					"its row admits work while the balance cannot be read")
				return
			}
			spend := s.spendRefused(enforcer.Enforcer, s.app, ErrNoCredits)
			s.ErrorContains(spend, "cannot read the balance")
		})
	}
}

func (s *PolicySuite) TestAnAccountNeverReadFollowsItsTiersFailMode() {
	learned := s.billed()
	s.joinTier(learned.Enforcer, s.app, s.org, openTier)
	s.read(learned.Enforcer, s.org)
	other := s.app + "-other"
	s.registerApp(s.store, other, s.org+"-other")
	learned.front.down.Store(true)

	s.joinTier(learned.Enforcer, other, s.org+"-other", openTier)
	s.never(func() bool { return s.admit(learned.Enforcer, other).Spend != nil }, 500*time.Millisecond, 10*time.Millisecond,
		"a tier whose row was read open admits an organization not read yet")

	// Unread for a second before the default fails closed, so its first admission comes before
	// that however slow the machine.
	unknown := s.untiered(maxStale(time.Second))
	unknown.front.down.Store(true)
	s.joinTier(unknown.Enforcer, s.app, s.org, openTier)
	s.NoError(s.admit(unknown.Enforcer, s.app).Spend, "admitted until the first read is due")
	spend := s.spendRefused(unknown.Enforcer, s.app, ErrNoCredits)
	s.ErrorContains(spend, "cannot read the balance", "past MaxStale with no row ever read, the default fails closed")
}

const (
	sandboxCannotRead = "the router cannot read the sandbox limits of the organization: try again later"
	balanceCannotRead = "the router cannot read the balance of the organization: try again later"
	limitsCannotRead  = "the router cannot read the spend limits of the organization: try again later"
)

// The sandbox of an organization never read follows its tier's fail mode from the tier list once
// it has gone unread for MaxStale. With no tier list the tier's fail mode is unknown, and the
// sandbox is refused as before the list was read.
func (s *PolicySuite) TestASandboxOfAnAccountNeverReadOnAnOpenTierIsAllowed() {
	s.NoError(s.neverReadSandbox(true, openTier))
}

func (s *PolicySuite) TestASandboxOfAnAccountNeverReadOnAClosedTierIsRefused() {
	err := s.neverReadSandbox(true, closedTier)

	s.ErrorIs(err, ErrSandboxLimit)
	s.EqualError(err, sandboxCannotRead)
}

func (s *PolicySuite) TestASandboxOfAnAccountNeverReadWithNoTierListIsRefused() {
	err := s.neverReadSandbox(false, openTier)

	s.ErrorIs(err, ErrSandboxLimit)
	s.EqualError(err, sandboxCannotRead)
}

func (s *PolicySuite) neverReadSandbox(listed bool, tier string) error {
	return s.unreadSandbox(s.neverRead(listed, tier, maxStale(300*time.Millisecond)))
}

// unreadForMaxStale waits until the account under test has gone unread for MaxStale.
func (s *PolicySuite) unreadForMaxStale(enforcer *reading) {
	s.eventually(func() bool {
		enforcer.money.mu.Lock()
		defer enforcer.money.mu.Unlock()
		return time.Since(enforcer.money.accounts[s.org].wanted) > enforcer.money.settings.MaxStale
	}, 5*time.Second, 10*time.Millisecond, "the account has gone unread for MaxStale")
}

// The limits of an organization never read follow its tier's fail mode from the tier list while
// the spend they bound cannot be read. With no tier list the tier's fail mode is unknown, and the
// organization is refused as before the list was read.
func (s *PolicySuite) TestTheLimitsOfAnAccountNeverReadOnAnOpenTierAreAdmitted() {
	s.NoError(s.neverReadLimits(true, openTier))
}

func (s *PolicySuite) TestTheLimitsOfAnAccountNeverReadOnAClosedTierAreRefused() {
	s.EqualError(s.neverReadLimits(true, closedTier), balanceCannotRead)
}

func (s *PolicySuite) TestTheLimitsOfAnAccountNeverReadWithNoTierListAreRefused() {
	s.EqualError(s.neverReadLimits(false, openTier), limitsCannotRead)
}

func (s *PolicySuite) neverReadLimits(listed bool, tier string) error {
	s.limitApp()
	enforcer := s.neverRead(listed, tier, maxStale(time.Minute))
	return s.limitedAdmission(enforcer)
}

// limitApp gives the app under test a spend limit, so its organization is limited.
func (s *PolicySuite) limitApp() {
	s.limit(store.Limit{Subject: usage.SubjectApp, Level: store.LevelApp, OrganizationID: s.org, AppID: s.app, LimitMicros: 1_000_000})
}

// limitedAdmission is the spend result of an admission once the limits are read; the standing and
// the app's spend cannot be.
func (s *PolicySuite) limitedAdmission(enforcer *reading) error {
	s.eventually(func() bool {
		enforcer.money.mu.Lock()
		defer enforcer.money.mu.Unlock()
		return enforcer.money.accounts[s.org].limited
	}, 5*time.Second, 5*time.Millisecond, "the limits are read; the standing and the app's spend cannot be")

	return s.admit(enforcer.Enforcer, s.app).Spend
}

// neverRead is a billed enforcer whose usage service is down, with the organization under test on
// tier and its tier read from Postgres. listed says whether the enforcer read the tier list first.
func (s *PolicySuite) neverRead(listed bool, tier string, change func(*Settings)) *reading {
	enforcer := s.untiered(change)
	if listed {
		enforcer.front.tiersGone.Store(false)
		s.tiersRead(enforcer, 5*time.Second)
	}
	s.downOnTier(enforcer, tier)
	return enforcer
}

// downOnTier takes the usage service down and puts the organization under test on tier, read
// from Postgres.
func (s *PolicySuite) downOnTier(enforcer *reading, tier string) {
	enforcer.front.down.Store(true)
	s.joinTier(enforcer, s.app, s.org, tier)
	// Read the tier here: the standings gate may hold a background pass for the whole read timeout,
	// longer than the wait below.
	enforcer.tier(s.ctx, s.org)
	s.eventually(func() bool {
		_, read := enforcer.knownTier(s.org)
		return read
	}, 5*time.Second, 5*time.Millisecond, "the organization's tier is read")
}

// With no tier list ever read, a standing of the default tier names only the tier it came from.
// An organization never read on no tier, or on a tier with no row, keeps the answer given before
// the tier list existed: past MaxStale it is refused, whatever the standing's fail mode. An
// organization on the default tier follows the standing. Each row goes through the three callers
// of failsClosed: admission, the limits check and a sandbox start.

// unlistedDefault is a billed enforcer whose tier list cannot be read, and which has learned a
// standing, of a tier named learned, whose default row fails as mode. The organization under test is
// never read, on tier.
func (s *PolicySuite) unlistedDefault(learned, tier string, mode usage.FailMode, change func(*Settings)) *reading {
	service := s.ownUsage(mode)
	f := s.front(service)
	f.tiersGone.Store(true)
	enforcer := s.billedThrough(f, service, s.store, change)
	s.learnTierOnce(enforcer, learned)
	s.downOnTier(enforcer, tier)
	return enforcer
}

func (s *PolicySuite) unlistedAdmission(learned, tier string, mode usage.FailMode) error {
	return s.unreadAdmission(s.unlistedDefault(learned, tier, mode, maxStale(300*time.Millisecond)))
}

func (s *PolicySuite) unlistedLimits(learned, tier string, mode usage.FailMode) error {
	s.limitApp()
	return s.limitedAdmission(s.unlistedDefault(learned, tier, mode, maxStale(time.Minute)))
}

func (s *PolicySuite) unlistedSandbox(learned, tier string, mode usage.FailMode) error {
	return s.unreadSandbox(s.unlistedDefault(learned, tier, mode, maxStale(300*time.Millisecond)))
}

// maxStale is a change of an enforcer's settings.
func maxStale(d time.Duration) func(*Settings) {
	return func(settings *Settings) { settings.MaxStale = d }
}

// unreadAdmission is the spend result of an admission once the account under test has gone unread
// for MaxStale, which must be the short one.
func (s *PolicySuite) unreadAdmission(enforcer *reading) error {
	s.unreadForMaxStale(enforcer)
	return s.admit(enforcer.Enforcer, s.app).Spend
}

func (s *PolicySuite) unreadSandbox(enforcer *reading) error {
	s.unreadForMaxStale(enforcer)
	return s.sandboxAllowed(enforcer.Enforcer, SandboxAsk{})
}

func (s *PolicySuite) refusedAdmission(err error) {
	s.ErrorIs(err, ErrNoCredits)
	s.EqualError(err, balanceCannotRead)
}

func (s *PolicySuite) refusedSandbox(err error) {
	s.ErrorIs(err, ErrSandboxLimit)
	s.EqualError(err, sandboxCannotRead)
}

func (s *PolicySuite) TestTheAdmissionOfAnAccountNeverReadOnNoTierWithNoTierListIsRefusedAfterAnOpenDefaultTierStanding() {
	s.refusedAdmission(s.unlistedAdmission(usage.DefaultTier, "", usage.FailOpen))
}

func (s *PolicySuite) TestTheAdmissionOfAnAccountNeverReadOnNoTierWithNoTierListIsRefusedAfterAClosedDefaultTierStanding() {
	s.refusedAdmission(s.unlistedAdmission(usage.DefaultTier, "", usage.FailClosed))
}

func (s *PolicySuite) TestTheAdmissionOfAnAccountNeverReadOnATierWithNoRowWithNoTierListIsRefusedAfterAnOpenDefaultTierStanding() {
	s.refusedAdmission(s.unlistedAdmission(usage.DefaultTier, rowlessTier, usage.FailOpen))
}

func (s *PolicySuite) TestTheAdmissionOfAnAccountNeverReadOnATierWithNoRowWithNoTierListIsRefusedAfterAClosedDefaultTierStanding() {
	s.refusedAdmission(s.unlistedAdmission(usage.DefaultTier, rowlessTier, usage.FailClosed))
}

func (s *PolicySuite) TestTheAdmissionOfAnAccountNeverReadOnTheDefaultTierWithNoTierListIsAdmittedAfterAnOpenDefaultTierStanding() {
	s.NoError(s.unlistedAdmission(usage.DefaultTier, usage.DefaultTier, usage.FailOpen))
}

func (s *PolicySuite) TestTheAdmissionOfAnAccountNeverReadOnTheDefaultTierWithNoTierListIsRefusedAfterAClosedDefaultTierStanding() {
	s.refusedAdmission(s.unlistedAdmission(usage.DefaultTier, usage.DefaultTier, usage.FailClosed))
}

func (s *PolicySuite) TestTheLimitsOfAnAccountNeverReadOnNoTierWithNoTierListIsRefusedAfterAnOpenDefaultTierStanding() {
	s.EqualError(s.unlistedLimits(usage.DefaultTier, "", usage.FailOpen), limitsCannotRead)
}

func (s *PolicySuite) TestTheLimitsOfAnAccountNeverReadOnNoTierWithNoTierListIsRefusedAfterAClosedDefaultTierStanding() {
	s.EqualError(s.unlistedLimits(usage.DefaultTier, "", usage.FailClosed), limitsCannotRead)
}

func (s *PolicySuite) TestTheLimitsOfAnAccountNeverReadOnATierWithNoRowWithNoTierListIsRefusedAfterAnOpenDefaultTierStanding() {
	s.EqualError(s.unlistedLimits(usage.DefaultTier, rowlessTier, usage.FailOpen), limitsCannotRead)
}

func (s *PolicySuite) TestTheLimitsOfAnAccountNeverReadOnATierWithNoRowWithNoTierListIsRefusedAfterAClosedDefaultTierStanding() {
	s.EqualError(s.unlistedLimits(usage.DefaultTier, rowlessTier, usage.FailClosed), limitsCannotRead)
}

func (s *PolicySuite) TestTheLimitsOfAnAccountNeverReadOnTheDefaultTierWithNoTierListIsAdmittedAfterAnOpenDefaultTierStanding() {
	s.NoError(s.unlistedLimits(usage.DefaultTier, usage.DefaultTier, usage.FailOpen))
}

func (s *PolicySuite) TestTheLimitsOfAnAccountNeverReadOnTheDefaultTierWithNoTierListIsRefusedAfterAClosedDefaultTierStanding() {
	s.EqualError(s.unlistedLimits(usage.DefaultTier, usage.DefaultTier, usage.FailClosed), balanceCannotRead)
}

func (s *PolicySuite) TestTheSandboxOfAnAccountNeverReadOnNoTierWithNoTierListIsRefusedAfterAnOpenDefaultTierStanding() {
	s.refusedSandbox(s.unlistedSandbox(usage.DefaultTier, "", usage.FailOpen))
}

func (s *PolicySuite) TestTheSandboxOfAnAccountNeverReadOnNoTierWithNoTierListIsRefusedAfterAClosedDefaultTierStanding() {
	s.refusedSandbox(s.unlistedSandbox(usage.DefaultTier, "", usage.FailClosed))
}

func (s *PolicySuite) TestTheSandboxOfAnAccountNeverReadOnATierWithNoRowWithNoTierListIsRefusedAfterAnOpenDefaultTierStanding() {
	s.refusedSandbox(s.unlistedSandbox(usage.DefaultTier, rowlessTier, usage.FailOpen))
}

func (s *PolicySuite) TestTheSandboxOfAnAccountNeverReadOnATierWithNoRowWithNoTierListIsRefusedAfterAClosedDefaultTierStanding() {
	s.refusedSandbox(s.unlistedSandbox(usage.DefaultTier, rowlessTier, usage.FailClosed))
}

func (s *PolicySuite) TestTheSandboxOfAnAccountNeverReadOnTheDefaultTierWithNoTierListIsAdmittedAfterAnOpenDefaultTierStanding() {
	s.NoError(s.unlistedSandbox(usage.DefaultTier, usage.DefaultTier, usage.FailOpen))
}

func (s *PolicySuite) TestTheSandboxOfAnAccountNeverReadOnTheDefaultTierWithNoTierListIsRefusedAfterAClosedDefaultTierStanding() {
	s.refusedSandbox(s.unlistedSandbox(usage.DefaultTier, usage.DefaultTier, usage.FailClosed))
}

// A standing of a tier with no row carries the default row, and counts as the default tier's, not
// as the tier's own. With no tier list read it makes no organization known (the rows above). With
// one read, a standing of the default tier that lands after it is the newer answer for an
// organization on a tier with no row.

// closedAfterRowless is a billed enforcer that read its tier list with the default row open, then
// learned a standing of a tier with no row, and then, once the default row failed closed, a
// standing of the default tier. The organization under test is never read, on tier.
func (s *PolicySuite) closedAfterRowless(tier string, stale time.Duration) *reading {
	service := s.ownUsage(usage.FailOpen)
	enforcer := s.billedThrough(s.front(service), service, s.store, maxStale(stale), func(settings *Settings) { settings.Fresh = time.Minute })
	s.tiersRead(enforcer, 5*time.Second)
	s.forget(enforcer, s.learnTierOnce(enforcer, rowlessTier))
	service.SetTier(s.T(), usage.Tier{Name: usage.DefaultTier, FailMode: usage.FailClosed})
	s.learnTierOnce(enforcer, usage.DefaultTier)
	s.downOnTier(enforcer, tier)
	return enforcer
}

func (s *PolicySuite) TestTheAdmissionOfAnAccountNeverReadOnATierWithNoRowIsRefusedAfterANewerDefaultTierStanding() {
	s.refusedAdmission(s.unreadAdmission(s.closedAfterRowless(rowlessTier, 300*time.Millisecond)))
}

func (s *PolicySuite) TestTheLimitsOfAnAccountNeverReadOnATierWithNoRowAreRefusedAfterANewerDefaultTierStanding() {
	s.limitApp()
	s.EqualError(s.limitedAdmission(s.closedAfterRowless(rowlessTier, time.Minute)), balanceCannotRead)
}

func (s *PolicySuite) TestTheSandboxOfAnAccountNeverReadOnATierWithNoRowIsRefusedAfterANewerDefaultTierStanding() {
	s.refusedSandbox(s.unreadSandbox(s.closedAfterRowless(rowlessTier, 300*time.Millisecond)))
}

func (s *PolicySuite) TestTheAdmissionOfAnAccountNeverReadOnATierWithNoRowWithNoTierListIsRefusedAfterAStandingOfATierWithNoRow() {
	s.refusedAdmission(s.unlistedAdmission(rowlessTier, rowlessTier, usage.FailOpen))
}

func (s *PolicySuite) TestTheLimitsOfAnAccountNeverReadOnATierWithNoRowWithNoTierListAreRefusedAfterAStandingOfATierWithNoRow() {
	s.EqualError(s.unlistedLimits(rowlessTier, rowlessTier, usage.FailOpen), limitsCannotRead)
}

func (s *PolicySuite) TestTheSandboxOfAnAccountNeverReadOnATierWithNoRowWithNoTierListIsRefusedAfterAStandingOfATierWithNoRow() {
	s.refusedSandbox(s.unlistedSandbox(rowlessTier, rowlessTier, usage.FailOpen))
}

func (s *PolicySuite) TestTheAdmissionOfAnAccountNeverReadOnNoTierWithNoTierListIsRefusedAfterAStandingOfATierWithNoRow() {
	s.refusedAdmission(s.unlistedAdmission(rowlessTier, "", usage.FailOpen))
}

func (s *PolicySuite) TestTheLimitsOfAnAccountNeverReadOnNoTierWithNoTierListAreRefusedAfterAStandingOfATierWithNoRow() {
	s.EqualError(s.unlistedLimits(rowlessTier, "", usage.FailOpen), limitsCannotRead)
}

func (s *PolicySuite) TestTheSandboxOfAnAccountNeverReadOnNoTierWithNoTierListIsRefusedAfterAStandingOfATierWithNoRow() {
	s.refusedSandbox(s.unlistedSandbox(rowlessTier, "", usage.FailOpen))
}

func (s *PolicySuite) TestWithNoUsageServiceLimitsAreReadFromPostgres() {
	s.limit(store.Limit{Subject: usage.SubjectOrganization, Level: store.LevelOrganization, OrganizationID: s.org, LimitMicros: 1_000_000})
	s.never(func() bool { return s.admit(s.enforcer, s.app).Spend != nil }, 200*time.Millisecond, 10*time.Millisecond,
		"no credit is checked: the organization has none and is admitted")

	s.spend(s.app, 1_000_000)

	s.spendRefused(s.enforcer, s.app, ErrBudgetSpent)
}

func (s *PolicySuite) TestWithNoUsageServiceAWrittenRowLetsItsHoldGo() {
	s.limit(store.Limit{Subject: usage.SubjectApp, Level: store.LevelApp, OrganizationID: s.org, AppID: s.app, LimitMicros: 2_000_000})
	s.admit(s.enforcer, s.app)
	usageID := uuid.Must(uuid.NewV7())
	s.enforcer.Settle(s.owner(), usageID, 1_500_000)
	s.Require().NoError(s.admit(s.enforcer, s.app).Spend)
	s.spendAs(store.Request{UsageID: usageID, CustomerID: s.app, CostMicros: 1_500_000})

	s.enforcer.Written([]routing.Acked{{UsageID: usageID, OrganizationID: s.org, CostMicros: 1_500_000}})

	s.eventually(func() bool { return pending(s.enforcer, s.org) == 0 }, 5*time.Second, 10*time.Millisecond)
	s.NoError(s.admit(s.enforcer, s.app).Spend, "counted once, in the shard")
}

func (s *PolicySuite) TestAnAppInNoOrganizationKeepsToItsOwnLimit() {
	alone := s.app + "-alone"
	s.limit(store.Limit{Subject: usage.SubjectApp, Level: store.LevelApp, OrganizationID: alone, AppID: alone, LimitMicros: 1_000_000})
	s.spend(alone, 1_000_000)

	s.spendRefused(s.enforcer, alone, ErrBudgetSpent)
	for _, enforcer := range []*Enforcer{s.enforcer, s.billed().Enforcer} {
		s.ErrorIs(s.spendRefused(enforcer, alone, ErrBudgetSpent), ErrBudgetSpent,
			"with or without a usage service, which is never asked about an app that bills nobody")
	}
}

// An app in no organization is its own organization, which no other app is in: one seen under
// an organization whose id is the app's is another customer's.
func (s *PolicySuite) TestAnAppInNoOrganizationCountsOnlyItselfTowardItsOrganizationsLimit() {
	alone, stranger := s.app+"-alone", s.app+"-stranger"
	s.registerApp(s.store, stranger, alone)
	s.limit(store.Limit{Subject: usage.SubjectOrganization, Level: store.LevelOrganization, OrganizationID: alone, LimitMicros: 1_000_000})
	s.spend(stranger, 1_000_000)

	s.never(func() bool { return s.admit(s.enforcer, alone).Spend != nil }, 300*time.Millisecond, 10*time.Millisecond,
		"what another customer's app spent is not the app's")
	s.spend(alone, 1_000_000)
	s.spendRefused(s.enforcer, alone, ErrBudgetSpent)
}

// An organization's limit counts the apps seen under it, not an app whose id is the
// organization's, which is another customer's.
func (s *PolicySuite) TestAnOrganizationCountsNoAppWhoseIdIsItsOwn() {
	s.limit(store.Limit{Subject: usage.SubjectOrganization, Level: store.LevelOrganization, OrganizationID: s.org, LimitMicros: 1_000_000})
	s.spend(s.org, 1_000_000)

	s.never(func() bool { return s.admit(s.enforcer, s.app).Spend != nil }, 300*time.Millisecond, 10*time.Millisecond,
		"what an app of the organization's id spent is not the organization's")
	s.spend(s.app, 1_000_000)
	s.spendRefused(s.enforcer, s.app, ErrBudgetSpent)
}

func (s *PolicySuite) TestAnAppInNoOrganizationWithNoLimitIsNeverRefused() {
	enforcer := s.billed()
	alone := s.app + "-alone"

	s.never(func() bool { return s.admit(enforcer.Enforcer, alone).Spend != nil }, 400*time.Millisecond, 10*time.Millisecond,
		"no organization is no credit to read, and its tier's fail mode never applies")
	s.Zero(enforcer.front.standings.Load())
}

func (s *PolicySuite) TestAnIdleDecisionIsDropped() {
	configs := s.store
	enforcer := s.newEnforcer(configs, nil, idle)
	s.admit(enforcer, s.app)
	_, kept := enforcer.decided(s.app)
	s.Require().True(kept)

	s.eventually(func() bool {
		_, kept := enforcer.decided(s.app)
		return !kept
	}, 5*time.Second, 10*time.Millisecond, "dropped once unused for Idle")
}

func (s *PolicySuite) TestCreditGrantedAfterZeroIsAdmittedAtOnce() {
	var hits limitHits
	enforcer := s.billed(func(settings *Settings) {
		settings.Fresh = time.Hour
		settings.MaxStale = 2 * time.Hour
		settings.LimitHits = &hits
	})
	s.joinTier(enforcer, s.app, s.org, openTier)
	s.eventually(func() bool {
		enforcer.money.mu.Lock()
		defer enforcer.money.mu.Unlock()
		acct := enforcer.money.accounts[s.org]
		return acct != nil && !acct.read.IsZero()
	}, 5*time.Second, 5*time.Millisecond, "the initial pass reads zero")

	s.usage().Credit(s.T(), s.org, 5_000_000)

	s.NoError(s.admit(enforcer.Enforcer, s.app).Spend, "live recheck sees the credit before refusing")
	s.Empty(hits.all(), "no false no_credit hit is published")
}

func (s *PolicySuite) TestZeroBalanceRecheckIsCoalesced() {
	enforcer := s.billed(func(settings *Settings) {
		settings.Fresh = time.Hour
		settings.MaxStale = 2 * time.Hour
	})
	s.joinTier(enforcer, s.app, s.org, openTier)
	s.eventually(func() bool {
		enforcer.money.mu.Lock()
		defer enforcer.money.mu.Unlock()
		acct := enforcer.money.accounts[s.org]
		return acct != nil && !acct.read.IsZero()
	}, 5*time.Second, 5*time.Millisecond, "the initial pass reads zero")

	// The first check's read is held until every admission below has begun, so they all overlap it.
	// They call the check directly, because Admit first reads the app's policies from the store when they are not cached, and on a slow machine those reads spread the admissions out so they no longer overlap.
	gate := newStandingsGate(1)
	enforcer.front.standingsGate.Store(gate)
	defer gate.openFirst()
	gate.openRest()
	first := make(chan bool, 1)
	go func() { first <- enforcer.money.recheckBalance(s.ctx, s.org, time.Now()) }()
	s.eventually(func() bool { return gate.holdingFirst.Load() == 1 }, 5*time.Second, time.Millisecond, "the first check's read is held")

	before := enforcer.front.standings.Load()
	const admissions = 8
	var began, wg sync.WaitGroup
	began.Add(admissions)
	wg.Add(admissions)
	for range admissions {
		go func() {
			defer wg.Done()
			since := time.Now()
			began.Done()
			enforcer.money.recheckBalance(s.ctx, s.org, since)
		}()
	}
	late := time.Now()
	began.Wait()
	gate.openFirst()
	wg.Wait()
	// Only a read that landed moves standingFrom; one that hit recheckTimeout (1 s) does not, so a standings read slower than that fails here.
	s.eventually(func() bool {
		enforcer.money.mu.Lock()
		defer enforcer.money.mu.Unlock()
		return !enforcer.money.accounts[s.org].standingFrom.Before(late)
	}, 5*time.Second, time.Millisecond, "the shared read did not land within recheckTimeout")
	s.True(<-first, "the first check's own read serves it")
	// An admission that began after a read was asked waits for the next, which every admission
	// that began meanwhile shares.
	s.EqualValues(1, enforcer.front.standings.Load()-before, "concurrent admissions share the live checks")
	s.True(enforcer.money.recheckBalance(s.ctx, s.org, late), "an admission that began before the shared read was asked is served by it")
	s.EqualValues(1, enforcer.front.standings.Load()-before, "an admission that arrives after the shared read landed asks no read of its own")
}

func (s *PolicySuite) TestCreditGrantedRightAfterARecheckOfZeroIsAdmitted() {
	enforcer := s.billed(func(settings *Settings) {
		settings.Fresh = time.Hour
		settings.MaxStale = 2 * time.Hour
	})
	s.joinTier(enforcer, s.app, s.org, openTier)
	s.eventually(func() bool {
		enforcer.money.mu.Lock()
		defer enforcer.money.mu.Unlock()
		acct := enforcer.money.accounts[s.org]
		return acct != nil && !acct.read.IsZero()
	}, 5*time.Second, 5*time.Millisecond, "the initial pass reads zero")
	s.ErrorIs(s.admit(enforcer.Enforcer, s.app).Spend, ErrNoCredits, "the live check reads zero too")

	s.usage().Credit(s.T(), s.org, 5_000_000)

	s.NoError(s.admit(enforcer.Enforcer, s.app).Spend, "a check of zero made before the credit landed does not refuse an admission after it")
}

// A live check before a refusal for no credit waits up to recheckTimeout, longer than FirstRead,
// so credit that a slow usage service reports still admits.
func (s *PolicySuite) TestARecheckOfZeroWaitsPastFirstReadForASlowStanding() {
	enforcer := s.billed(func(settings *Settings) {
		settings.Fresh = time.Hour
		settings.MaxStale = 2 * time.Hour
	})
	s.joinTier(enforcer, s.app, s.org, openTier)
	s.eventually(func() bool {
		enforcer.money.mu.Lock()
		defer enforcer.money.mu.Unlock()
		acct := enforcer.money.accounts[s.org]
		return acct != nil && !acct.read.IsZero()
	}, 5*time.Second, 5*time.Millisecond, "the initial pass reads zero")
	s.usage().Credit(s.T(), s.org, 5_000_000)
	enforcer.front.standingsAfter.Store(int64(600 * time.Millisecond))

	s.NoError(s.admit(enforcer.Enforcer, s.app).Spend, "the live check waits past FirstRead for the credit")
}

func (s *PolicySuite) TestAnOlderStandingReadDoesNotOverwriteANewerOne() {
	enforcer := s.billed(func(settings *Settings) {
		settings.Fresh = time.Hour
		settings.MaxStale = 2 * time.Hour
	})
	s.joinTier(enforcer, s.app, s.org, openTier)
	s.eventually(func() bool {
		enforcer.money.mu.Lock()
		defer enforcer.money.mu.Unlock()
		acct := enforcer.money.accounts[s.org]
		return acct != nil && !acct.read.IsZero()
	}, 5*time.Second, 5*time.Millisecond, "the initial pass reads zero")

	staleFrom := time.Now().Add(-time.Minute)
	s.usage().Credit(s.T(), s.org, 5_000_000)
	standing, ok, err := enforcer.Standing(s.ctx, s.org)
	s.Require().NoError(err)
	s.Require().True(ok)
	s.EqualValues(5_000_000, standing.BalanceMicros)

	enforcer.money.landed(
		[]string{s.org},
		map[string]usage.Standing{s.org: {OrganizationID: s.org, Status: usage.AccountActive, BalanceMicros: 0}},
		map[string]time.Time{s.org: time.Now()},
		nil,
		staleFrom,
	)

	s.NoError(s.admit(enforcer.Enforcer, s.app).Spend, "an older pass cannot overwrite a newer standing")
}

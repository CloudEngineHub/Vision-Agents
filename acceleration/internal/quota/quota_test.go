//go:build integration

package quota

import (
	"bytes"
	"context"
	"fmt"
	"io"
	"log/slog"
	"net"
	"os"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/redis/rueidis"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"github.com/stretchr/testify/suite"

	_ "github.com/GetStream/Vision-Agents/acceleration/internal/testenv"

	"github.com/GetStream/Vision-Agents/acceleration/internal/routing"
	"github.com/GetStream/Vision-Agents/acceleration/internal/testenv/redisready"
)

// AddressEnvVar is where the tests look for a Redis to run against.
const AddressEnvVar = "ROUTER_REDIS_ADDR"

type QuotaSuite struct {
	suite.Suite
	redis rueidis.Client
	ctx   context.Context
	// customer and caller are unique per test so parallel runs cannot collide on keys, and
	// so no test has to clean up after itself.
	customer string
	caller   routing.Caller
}

func TestQuotaSuite(t *testing.T) {
	suite.Run(t, new(QuotaSuite))
}

func (s *QuotaSuite) SetupSuite() {
	address := os.Getenv(AddressEnvVar)
	if address == "" {
		s.T().Skipf("%s not set", AddressEnvVar)
	}

	client, err := redisready.NewClient(rueidis.ClientOption{
		InitAddress:  []string{address},
		DisableCache: true,
	})
	s.Require().NoError(err)
	s.redis = client
	s.ctx = context.Background()
	s.Require().NoError(client.Do(s.ctx, client.B().Ping().Build()).Error())
}

func (s *QuotaSuite) TearDownSuite() {
	if s.redis != nil {
		s.redis.Close()
	}
}

func (s *QuotaSuite) SetupTest() {
	unique := time.Now().UnixNano()
	s.customer = fmt.Sprintf("customer-%d", unique)
	s.caller = routing.Caller{
		UserID:   fmt.Sprintf("user-%d", unique),
		IP:       fmt.Sprintf("192.0.2.%d", unique%256),
		Verified: true,
	}
}

// limiter returns a Limiter over the shared Redis with the given allowance.
func (s *QuotaSuite) limiter(messages, tokens int64) *Limiter {
	return s.limiterWith(Limits{MessagesPerDay: messages, TokensPerDay: tokens}, nil)
}

func (s *QuotaSuite) TestACallerUnderTheirAllowanceIsAllowed() {
	limiter := s.limiter(3, 0)
	limiter.Debit(s.ctx, s.customer, s.caller, 10)
	limiter.Debit(s.ctx, s.customer, s.caller, 10)

	s.NoError(s.allow(limiter, s.customer, s.caller))
}

func (s *QuotaSuite) TestTheMessageAfterTheLastOneIsRefused() {
	limiter := s.limiter(3, 0)
	for range 3 {
		s.Require().NoError(s.allow(limiter, s.customer, s.caller))
		limiter.Debit(s.ctx, s.customer, s.caller, 10)
	}

	s.ErrorIs(s.allow(limiter, s.customer, s.caller), ErrExhausted)
}

func (s *QuotaSuite) TestOneEnormousRequestSpendsTheDayBeforeTheMessagesRunOut() {
	// The point of the token limit: a caller with 200 messages left and no tokens is done.
	limiter := s.limiter(200, 1_000)
	limiter.Debit(s.ctx, s.customer, s.caller, 1_000)

	err := s.allow(limiter, s.customer, s.caller)

	s.ErrorIs(err, ErrExhausted)
	s.Contains(err.Error(), "tokens", "the caller should be told which limit they reached")
}

func (s *QuotaSuite) TestTwoUsersOfOneCustomerDoNotShareAnAllowance() {
	limiter := s.limiter(1, 0)
	spent := routing.Caller{UserID: s.caller.UserID}
	limiter.Debit(s.ctx, s.customer, spent, 10)
	s.Require().ErrorIs(s.allow(limiter, s.customer, spent), ErrExhausted)

	other := routing.Caller{UserID: s.caller.UserID + "-other"}

	s.NoError(s.allow(limiter, s.customer, other))
}

func (s *QuotaSuite) TestTwoCustomersMayNameTheSameUser() {
	// A user id belongs to the customer who minted it, so the same name under two of them
	// is two people and gets two allowances.
	limiter := s.limiter(1, 0)
	spent := routing.Caller{UserID: s.caller.UserID}
	limiter.Debit(s.ctx, s.customer, spent, 10)
	s.Require().ErrorIs(s.allow(limiter, s.customer, spent), ErrExhausted)

	s.NoError(s.allow(limiter, s.customer+"-other", spent))
}

func (s *QuotaSuite) TestTheAddressIsCountedWhenTheUserIsFresh() {
	// A backend minting a new user id per request still has one address to answer for.
	limiter := s.limiter(1, 0)
	limiter.Debit(s.ctx, s.customer, routing.Caller{UserID: "first", IP: s.caller.IP}, 10)

	err := s.allow(limiter, s.customer, routing.Caller{UserID: "second", IP: s.caller.IP})

	s.ErrorIs(err, ErrExhausted)
}

func (s *QuotaSuite) TestTheAddressesOfOneIPv6NetworkSpendOneDay() {
	limiter := s.limiter(1, 0)
	limiter.Debit(s.ctx, s.customer, routing.Caller{UserID: "first", IP: "2001:db8:0:1::1"}, 10)

	err := s.allow(limiter, s.customer, routing.Caller{UserID: "second", IP: "2001:db8:0:1:ffff:ffff:ffff:ffff"})

	s.Require().ErrorIs(err, ErrExhausted)
	s.NoError(s.allow(limiter, s.customer, routing.Caller{UserID: "third", IP: "2001:db8:0:2::1"}))
}

func (s *QuotaSuite) TestAnIPv4AddressSpendsADayOfItsOwnHoweverItIsWritten() {
	limiter := s.limiter(1, 0)
	limiter.Debit(s.ctx, s.customer, routing.Caller{UserID: "first", IP: "192.0.2.1"}, 10)

	err := s.allow(limiter, s.customer, routing.Caller{UserID: "second", IP: "::ffff:192.0.2.1"})

	s.Require().ErrorIs(err, ErrExhausted)
	s.NoError(s.allow(limiter, s.customer, routing.Caller{UserID: "third", IP: "192.0.2.2"}))
	s.NoError(s.allow(limiter, s.customer, routing.Caller{UserID: "fourth", IP: "::ffff:192.0.2.2"}))
}

func (s *QuotaSuite) TestAnAddressThatCannotBeReadIsCountedAsItIsWritten() {
	limiter := s.limiter(1, 0)
	limiter.Debit(s.ctx, s.customer, routing.Caller{UserID: "first", IP: "unreadable"}, 10)

	err := s.allow(limiter, s.customer, routing.Caller{UserID: "second", IP: "unreadable"})

	s.Require().ErrorIs(err, ErrExhausted)
	s.NoError(s.allow(limiter, s.customer, routing.Caller{UserID: "third", IP: "unreadable too"}))
}

func (s *QuotaSuite) TestUsersWithNoAddressDoNotShareOne() {
	limiter := s.limiter(1, 0)
	limiter.Debit(s.ctx, s.customer, routing.Caller{UserID: "first"}, 10)

	s.Require().ErrorIs(s.allow(limiter, s.customer, routing.Caller{UserID: "first"}), ErrExhausted)
	s.NoError(s.allow(limiter, s.customer, routing.Caller{UserID: "second"}))
}

func (s *QuotaSuite) TestNobodyToCountAgainstIsNotCounted() {
	// A customer's own backend, which is trusted with its own spend.
	limiter := s.limiter(1, 1)
	backend := routing.Caller{}
	limiter.Debit(s.ctx, s.customer, backend, 10_000)
	limiter.Debit(s.ctx, s.customer, backend, 10_000)

	s.NoError(s.allow(limiter, s.customer, backend))
}

func (s *QuotaSuite) TestALimitOfZeroIsNotEnforced() {
	// Messages off, tokens on: the count still climbs, and only the token limit refuses.
	limiter := s.limiter(0, 100)
	for range 5 {
		limiter.Debit(s.ctx, s.customer, s.caller, 10)
	}
	s.Require().NoError(s.allow(limiter, s.customer, s.caller))

	limiter.Debit(s.ctx, s.customer, s.caller, 50)

	s.ErrorIs(s.allow(limiter, s.customer, s.caller), ErrExhausted)
}

func (s *QuotaSuite) TestADebitCountsBothMessagesAndTokens() {
	limiter := s.limiter(10, 1_000)
	limiter.Debit(s.ctx, s.customer, s.caller, 250)
	limiter.Debit(s.ctx, s.customer, s.caller, 250)
	s.written(limiter)

	spent, err := limiter.spent(s.ctx, deviceKeys(s.customer, s.caller, time.Now())[0])

	s.Require().NoError(err)
	s.EqualValues(2, spent[0].messages)
	s.EqualValues(500, spent[0].tokens)
}

func (s *QuotaSuite) TestADaysCountersExpireOnTheirOwn() {
	limiter := s.limiterWith(Limits{MessagesPerDay: 10}, s.appQuota(Limits{MessagesPerDay: 10}))
	limiter.Debit(s.ctx, s.customer, s.caller, 10)
	s.written(limiter)

	keys := append(deviceKeys(s.customer, s.caller, time.Now()), customerKey(s.customer, s.caller.UserID, time.Now()))
	s.Len(keys, 3)
	for _, key := range keys {
		ttl, err := s.redis.Do(s.ctx, s.redis.B().Ttl().Key(key).Build()).AsInt64()
		s.Require().NoError(err)
		s.Positive(ttl, "a day's counters should not outlive their retention")
		s.LessOrEqual(ttl, int64(retention.Seconds()))
	}
}

func (s *QuotaSuite) TestALimiterNeedsSomewhereToCount() {
	_, err := New(nil, Limits{MessagesPerDay: 1}, nil, slog.Default())

	s.Require().Error(err)
	s.Contains(err.Error(), "redis")
}

func (s *QuotaSuite) TestANilLimiterAllowsEverything() {
	// What a deployment with no Redis to count in runs with.
	var limiter *Limiter

	limiter.Debit(s.ctx, s.customer, s.caller, 10_000)

	s.NoError(s.allow(limiter, s.customer, s.caller))
}

// written waits for the debits limiter is still writing to Redis.
func (s *QuotaSuite) written(limiter *Limiter) {
	limiter.writes.Wait()
}

// allow is Allow without the status, for the tests that ask only whether a caller may go on.
func (s *QuotaSuite) allow(limiter *Limiter, customerID string, caller routing.Caller) error {
	_, err := limiter.Allow(s.ctx, customerID, caller)
	return err
}

// limitsByCustomer is a Source that knows a few apps' quotas, and named users' by
// "<app>/<user>", and has no opinion about anybody else's.
type limitsByCustomer map[string]Limits

func (l limitsByCustomer) Quota(_ context.Context, customerID, userID string, defaults Limits) Quota {
	if limits, ok := l[customerID+"/"+userID]; ok {
		by := Setter{Level: LevelUser, ID: userID}
		return Quota{Messages: Limit{PerDay: limits.MessagesPerDay, By: by}, Tokens: Limit{PerDay: limits.TokensPerDay, By: by}}
	}
	if limits, ok := l[customerID]; ok {
		by := Setter{Level: LevelApp, ID: customerID}
		return Quota{Messages: Limit{PerDay: limits.MessagesPerDay, By: by}, Tokens: Limit{PerDay: limits.TokensPerDay, By: by}}
	}
	return Default(defaults)
}

// appQuota is a source in which the suite's app set limits for its users.
func (s *QuotaSuite) appQuota(limits Limits) limitsByCustomer {
	return limitsByCustomer{s.customer: limits}
}

func (s *QuotaSuite) limiterWith(defaults Limits, source Source) *Limiter {
	limiter, err := New(s.redis, defaults, source, slog.Default())
	s.Require().NoError(err)
	return limiter
}

func (s *QuotaSuite) TestEachAppsUsersAreHeldToTheirAppsOwnLimit() {
	other := s.customer + "-other"
	limiter := s.limiterWith(Limits{MessagesPerDay: 100}, limitsByCustomer{s.customer: {MessagesPerDay: 5}})
	for range 5 {
		s.Require().NoError(s.allow(limiter, s.customer, s.caller))
		limiter.Debit(s.ctx, s.customer, s.caller, 10)
		limiter.Debit(s.ctx, other, s.caller, 10)
	}

	s.ErrorIs(s.allow(limiter, s.customer, s.caller), ErrExhausted, "the app allows five")
	s.NoError(s.allow(limiter, other, s.caller), "the other app is held to the deployment's hundred")
}

func (s *QuotaSuite) TestTheDeploymentsLimitHoldsWhereNoPolicySetsOne() {
	// A source with no opinion leaves the deployment's three messages a day.
	limiter := s.limiterWith(Limits{MessagesPerDay: 3}, limitsByCustomer{})
	allowed := 0
	for s.allow(limiter, s.customer, s.caller) == nil && allowed < 10 {
		allowed++
		limiter.Debit(s.ctx, s.customer, s.caller, 10)
	}

	s.Equal(3, allowed)
}

func (s *QuotaSuite) TestACustomersOwnProcessIsNeverCounted() {
	// A backend naming the user it acts for is still the customer's own process.
	limiter := s.limiter(1, 1)
	backend := routing.Caller{UserID: s.caller.UserID, IP: s.caller.IP, ServerSide: true}
	limiter.Debit(s.ctx, s.customer, backend, 10_000)
	limiter.Debit(s.ctx, s.customer, backend, 10_000)

	s.NoError(s.allow(limiter, s.customer, backend))
	s.NoError(s.allow(limiter, s.customer, s.caller),
		"what a backend spent for a user is not the user's")
}

func (s *QuotaSuite) TestAnAddressIsCountedPerApp() {
	limiter := s.limiter(1, 0)
	address := routing.Caller{IP: s.caller.IP}
	limiter.Debit(s.ctx, s.customer, address, 10)
	s.Require().ErrorIs(s.allow(limiter, s.customer, address), ErrExhausted)

	s.NoError(s.allow(limiter, s.customer+"-other", address),
		"each app sets its own limit, so one address is counted once per app")
}

func (s *QuotaSuite) TestACallerIsToldWhatIsLeftOfTheirDay() {
	limiter := s.limiter(5, 0)
	limiter.Debit(s.ctx, s.customer, s.caller, 10)
	limiter.Debit(s.ctx, s.customer, s.caller, 10)

	status, err := limiter.Allow(s.ctx, s.customer, s.caller)

	s.Require().NoError(err)
	s.EqualValues(5, status.Limit)
	s.EqualValues(3, status.Remaining)
	now := time.Now().UTC()
	s.Equal(time.Date(now.Year(), now.Month(), now.Day()+1, 0, 0, 0, 0, time.UTC), status.Reset)
}

func (s *QuotaSuite) TestACallerIsToldAboutTheLimitNearestToRefusingThem() {
	// Nine of ten messages left, and a tenth of the tokens: the tokens refuse first.
	limiter := s.limiter(10, 1_000)
	limiter.Debit(s.ctx, s.customer, s.caller, 900)

	status, err := limiter.Allow(s.ctx, s.customer, s.caller)

	s.Require().NoError(err)
	s.EqualValues(1_000, status.Limit)
	s.EqualValues(100, status.Remaining)
}

func (s *QuotaSuite) TestARefusedCallerIsToldNothingIsLeft() {
	limiter := s.limiter(1, 0)
	limiter.Debit(s.ctx, s.customer, s.caller, 10)

	status, err := limiter.Allow(s.ctx, s.customer, s.caller)

	s.Require().ErrorIs(err, ErrExhausted)
	s.EqualValues(1, status.Limit)
	s.Zero(status.Remaining)
}

func (s *QuotaSuite) TestACustomerHeldToNoLimitIsNotCounted() {
	// A deployment with no default, and an app that set none: nothing to enforce, so nothing
	// is written either, which is what such a deployment did before it had a Limiter at all.
	limiter := s.limiterWith(Limits{}, limitsByCustomer{})
	limiter.Debit(s.ctx, s.customer, s.caller, 10)

	status, err := limiter.Allow(s.ctx, s.customer, s.caller)

	s.Require().NoError(err)
	s.Zero(status, "an uncounted caller is told nothing")
	for _, key := range append(deviceKeys(s.customer, s.caller, time.Now()), customerKey(s.customer, s.caller.UserID, time.Now())) {
		exists, err := s.redis.Do(s.ctx, s.redis.B().Exists().Key(key).Build()).AsInt64()
		s.Require().NoError(err)
		s.Zero(exists, "nothing is counted for %s", key)
	}
}

func (s *QuotaSuite) TestAnAppsLimitHoldsWhereTheDeploymentHasNone() {
	limiter := s.limiterWith(Limits{}, limitsByCustomer{s.customer: {MessagesPerDay: 1}})
	s.Require().NoError(s.allow(limiter, s.customer, s.caller))
	limiter.Debit(s.ctx, s.customer, s.caller, 10)

	s.ErrorIs(s.allow(limiter, s.customer, s.caller), ErrExhausted)
}

// stalledSource is a Source whose store answers only once the lookup is given up on, or
// after a minute when nothing gives it up.
type stalledSource struct{}

func (stalledSource) Quota(ctx context.Context, _, _ string, _ Limits) Quota {
	select {
	case <-ctx.Done():
	case <-time.After(time.Minute):
	}
	return Default(Limits{MessagesPerDay: 1})
}

func (s *QuotaSuite) TestADebitWaitsNoLongerThanItsTimeoutForTheLimits() {
	// The debit runs on the goroutine draining a finished response, which a stalled policy
	// store must not hold past the debit's own timeout.
	limiter := s.limiterWith(Limits{}, stalledSource{})
	started := time.Now()

	limiter.Debit(context.Background(), s.customer, s.caller, 10)

	s.Less(time.Since(started), writeTimeout+time.Second)
}

func (s *QuotaSuite) TestADebitWhoseLimitsWereSlowToReadIsStillCounted() {
	// Reading the limits used up the whole wait, and the response they count was answered
	// all the same: what it cost is counted once it reaches Redis.
	limiter := s.limiterWith(Limits{}, stalledSource{})

	limiter.Debit(context.Background(), s.customer, s.caller, 10)

	s.EventuallyWithT(func(c *assert.CollectT) {
		spent, err := limiter.spent(s.ctx, deviceKeys(s.customer, s.caller, time.Now())...)
		require.NoError(c, err)
		assert.Equal(c, []spend{{messages: 1, tokens: 10}, {messages: 1, tokens: 10}}, spent)
	}, writeTimeout, 10*time.Millisecond)
}

func (s *QuotaSuite) TestADebitWaitsNoLongerThanItsTimeoutForTheLimitsAndRedisTogether() {
	// A Redis too busy to answer, after limits that took the whole wait to read, must not
	// hold the goroutine draining a finished response past the debit's own timeout either.
	slow := newSlowRedis(s.T(), os.Getenv(AddressEnvVar))
	client, err := rueidis.NewClient(rueidis.ClientOption{InitAddress: []string{slow.address()}, DisableCache: true})
	s.Require().NoError(err)
	s.T().Cleanup(client.Close)
	limiter, err := New(client, Limits{}, stalledSource{}, slog.Default())
	s.Require().NoError(err)
	slow.hold()
	started := time.Now()

	limiter.Debit(context.Background(), s.customer, s.caller, 10)

	s.Less(time.Since(started), writeTimeout+time.Second)
	slow.release()
}

// slowRedis passes a test's commands to the suite's Redis on connections of its own, and
// holds the replies back while it is held: a Redis too busy to answer, that no other suite
// sharing the server feels.
type slowRedis struct {
	listener net.Listener
	mu       sync.Mutex
	// open is closed while replies pass.
	open  chan struct{}
	conns []net.Conn
}

func newSlowRedis(t *testing.T, target string) *slowRedis {
	listener, err := net.Listen("tcp", "127.0.0.1:0")
	require.NoError(t, err)
	open := make(chan struct{})
	close(open)
	redis := &slowRedis{listener: listener, open: open}
	t.Cleanup(redis.close)
	go func() {
		for {
			client, err := listener.Accept()
			if err != nil {
				return
			}
			server, err := net.Dial("tcp", target)
			if err != nil {
				_ = client.Close()
				continue
			}
			redis.mu.Lock()
			redis.conns = append(redis.conns, client, server)
			redis.mu.Unlock()
			go func() { _, _ = io.Copy(server, client) }()
			go redis.reply(client, server)
		}
	}()
	return redis
}

func (r *slowRedis) address() string { return r.listener.Addr().String() }

// hold keeps every reply back until release.
func (r *slowRedis) hold() {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.open = make(chan struct{})
}

func (r *slowRedis) release() {
	r.mu.Lock()
	defer r.mu.Unlock()
	select {
	case <-r.open:
	default:
		close(r.open)
	}
}

func (r *slowRedis) gate() chan struct{} {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.open
}

func (r *slowRedis) reply(client, server net.Conn) {
	buffer := make([]byte, 32<<10)
	for {
		n, err := server.Read(buffer)
		if n > 0 {
			<-r.gate()
			if _, err := client.Write(buffer[:n]); err != nil {
				return
			}
		}
		if err != nil {
			return
		}
	}
}

func (r *slowRedis) close() {
	r.release()
	_ = r.listener.Close()
	r.mu.Lock()
	defer r.mu.Unlock()
	for _, conn := range r.conns {
		_ = conn.Close()
	}
}

// backend is the app's own process acting for the suite's user.
func (s *QuotaSuite) backend() routing.Caller {
	return routing.Caller{UserID: s.caller.UserID, IP: s.caller.IP, ServerSide: true}
}

func (s *QuotaSuite) TestTheDeploymentsDefaultsStillSkipABackend() {
	limiter := s.limiter(1, 1)
	limiter.Debit(s.ctx, s.customer, s.backend(), 10_000)

	for _, key := range append(deviceKeys(s.customer, s.caller, time.Now()), customerKey(s.customer, s.caller.UserID, time.Now())) {
		exists, err := s.redis.Do(s.ctx, s.redis.B().Exists().Key(key).Build()).AsInt64()
		s.Require().NoError(err)
		s.Zero(exists, "a backend's work is in no bucket of the deployment's: %s", key)
	}
	s.NoError(s.allow(limiter, s.customer, s.caller))
}

func (s *QuotaSuite) TestACustomerQuotaCountsABackendForTheUser() {
	limiter := s.limiterWith(Limits{MessagesPerDay: 100}, s.appQuota(Limits{MessagesPerDay: 2}))
	s.Require().NoError(s.allow(limiter, s.customer, s.caller))
	limiter.Debit(s.ctx, s.customer, s.caller, 10)
	s.Require().NoError(s.allow(limiter, s.customer, s.backend()))
	limiter.Debit(s.ctx, s.customer, s.backend(), 10)

	s.ErrorIs(s.allow(limiter, s.customer, s.caller), ErrExhausted, "from the user's device")
	s.ErrorIs(s.allow(limiter, s.customer, s.backend()), ErrExhausted, "from the app's backend")
	s.NoError(s.allow(limiter, s.customer, routing.Caller{UserID: s.caller.UserID + "-other"}),
		"another user of the same app has a day of their own")
}

func (s *QuotaSuite) TestARefusalNamesWhoseQuotaItIs() {
	limiter := s.limiterWith(Limits{}, limitsByCustomer{
		s.customer:                         {MessagesPerDay: 1},
		s.customer + "/" + s.caller.UserID: {MessagesPerDay: 1},
	})
	other := routing.Caller{UserID: s.caller.UserID + "-other"}
	limiter.Debit(s.ctx, s.customer, s.backend(), 10)
	limiter.Debit(s.ctx, s.customer, other, 10)

	own := s.allow(limiter, s.customer, s.backend())
	apps := s.allow(limiter, s.customer, other)

	s.Require().ErrorIs(own, ErrExhausted)
	s.Contains(own.Error(), "set for the user: try again on the next UTC day")
	s.Require().ErrorIs(apps, ErrExhausted)
	s.Contains(apps.Error(), `set for each user of the app: try again on the next UTC day`)
}

func (s *QuotaSuite) TestARefusalNamesALimitOfTheOrganization() {
	organization := "org-" + s.customer
	limiter := s.limiterWith(Limits{}, sourceFunc(func(context.Context, string, string, Limits) Quota {
		return Quota{Messages: Limit{PerDay: 1, By: Setter{Level: LevelOrganization, ID: organization}}, Tokens: Limit{PerDay: 1_000}}
	}))
	limiter.Debit(s.ctx, s.customer, s.caller, 10)

	err := s.allow(limiter, s.customer, s.caller)

	s.Require().ErrorIs(err, ErrExhausted)
	s.Contains(err.Error(), "set for each user of the organization: try again on the next UTC day")
	s.NotContains(err.Error(), organization)
}

func (s *QuotaSuite) TestTheDeploymentsTokensStillSkipABackendUnderACustomersMessages() {
	// The app set the messages only, so the tokens stay the deployment's, and count devices only.
	limiter := s.limiterWith(Limits{}, sourceFunc(func(context.Context, string, string, Limits) Quota {
		return Quota{Messages: Limit{PerDay: 3, By: Setter{Level: LevelApp, ID: s.customer}}, Tokens: Limit{PerDay: 1_000}}
	}))
	limiter.Debit(s.ctx, s.customer, s.backend(), 5_000)

	s.NoError(s.allow(limiter, s.customer, s.caller), "the backend's tokens are not the device's")
	limiter.Debit(s.ctx, s.customer, s.backend(), 10)
	limiter.Debit(s.ctx, s.customer, s.caller, 10)
	err := s.allow(limiter, s.customer, s.caller)
	s.Require().ErrorIs(err, ErrExhausted, "three messages counted, two of them the backend's")
	s.Contains(err.Error(), "of 3 messages set for each user of the app")
}

func (s *QuotaSuite) TestUsersBehindOneAddressEachHaveTheCustomersQuota() {
	// An office, or a carrier's NAT: the customer's quota is each user's, not the address's.
	limiter := s.limiterWith(Limits{}, s.appQuota(Limits{MessagesPerDay: 1}))
	limiter.Debit(s.ctx, s.customer, routing.Caller{UserID: "first", IP: s.caller.IP, Verified: true}, 10)

	s.NoError(s.allow(limiter, s.customer, routing.Caller{UserID: "second", IP: s.caller.IP, Verified: true}))
	err := s.allow(limiter, s.customer, routing.Caller{UserID: "first", IP: s.caller.IP, Verified: true})
	s.Require().ErrorIs(err, ErrExhausted, "the user who spent it is held to it")
	s.Contains(err.Error(), `set for each user of the app: try again on the next UTC day`)
}

func (s *QuotaSuite) TestAnAddressStillAnswersForTheDeploymentsLimit() {
	// The app set the messages, so the tokens are the deployment's, and the address answers
	// for those.
	limiter := s.limiterWith(Limits{}, sourceFunc(func(context.Context, string, string, Limits) Quota {
		return Quota{Messages: Limit{PerDay: 5, By: Setter{Level: LevelApp, ID: s.customer}}, Tokens: Limit{PerDay: 100}}
	}))
	limiter.Debit(s.ctx, s.customer, routing.Caller{UserID: "first", IP: s.caller.IP}, 100)

	err := s.allow(limiter, s.customer, routing.Caller{UserID: "second", IP: s.caller.IP})
	s.Require().ErrorIs(err, ErrExhausted, "a fresh user id behind a spent address")
	s.Contains(err.Error(), "of 100 tokens set by the router")
	s.NoError(s.allow(limiter, s.customer, routing.Caller{UserID: "second", IP: s.caller.IP, ServerSide: true}),
		"a backend has no address of its user's to answer for")
}

func (s *QuotaSuite) TestTodayIsWhatTheCustomersQuotaCounted() {
	limiter := s.limiterWith(Limits{}, s.appQuota(Limits{MessagesPerDay: 10}))
	limiter.Debit(s.ctx, s.customer, s.caller, 100)
	limiter.Debit(s.ctx, s.customer, s.backend(), 50)
	s.written(limiter)

	messages, tokens, reset, err := limiter.Today(s.ctx, s.customer, s.caller.UserID)

	s.Require().NoError(err)
	s.EqualValues(2, messages)
	s.EqualValues(150, tokens)
	s.Equal(nextMidnight(time.Now()), reset)
}

func (s *QuotaSuite) TestUserKeysAreEveryBucketAUserIsCountedIn() {
	// The app's messages count the user, and the deployment's tokens count the address too.
	limiter := s.limiterWith(Limits{}, sourceFunc(func(context.Context, string, string, Limits) Quota {
		return Quota{Messages: Limit{PerDay: 1, By: Setter{Level: LevelApp, ID: s.customer}}, Tokens: Limit{PerDay: 10}}
	}))
	limiter.Debit(s.ctx, s.customer, s.caller, 10)
	s.Require().ErrorIs(s.allow(limiter, s.customer, s.caller), ErrExhausted)

	s.written(limiter)
	for _, key := range UserKeys(s.customer, s.caller.UserID, time.Now()) {
		s.Require().NoError(s.redis.Do(s.ctx, s.redis.B().Del().Key(key).Build()).Error())
	}
	limiter.refresh(s.ctx)

	elsewhere := s.caller
	elsewhere.IP = "198.51.100.7"
	s.NoError(s.allow(limiter, s.customer, elsewhere), "nothing counts against them but the address they used")
	s.ErrorIs(s.allow(limiter, s.customer, s.caller), ErrExhausted, "which still answers for itself")
}

// spendWays are the two ways a response is counted against a caller.
var spendWays = map[string]func(s *QuotaSuite, limiter *Limiter, caller routing.Caller){
	"debit": func(s *QuotaSuite, limiter *Limiter, caller routing.Caller) {
		limiter.Debit(s.ctx, s.customer, caller, 10)
	},
	"reserve": func(s *QuotaSuite, limiter *Limiter, caller routing.Caller) {
		hold, _, err := limiter.Reserve(s.ctx, s.customer, caller, 0)
		s.Require().NoError(err)
		hold.Commit(s.ctx, 10)
	},
}

func (s *QuotaSuite) TestAnUnverifiedNameNeverSpendsAVerifiedUsersDay() {
	for name, spend := range spendWays {
		s.Run(name, func() {
			s.SetupTest()
			limiter := s.limiter(2, 0)
			defer limiter.Close()
			claimed := routing.Caller{UserID: s.caller.UserID, IP: "198.51.100.1"}
			for range 2 {
				spend(s, limiter, claimed)
			}
			s.written(limiter)

			s.ErrorIs(s.allow(limiter, s.customer, claimed), ErrExhausted, "the name used up its own day")
			s.NoError(s.allow(limiter, s.customer, s.caller), "the user whose id it claimed still has theirs")
		})
	}
}

func (s *QuotaSuite) TestAVerifiedUsersSpendKeepsCountingInTheKeyItAlwaysDid() {
	limiter := s.limiter(5, 0)
	defer limiter.Close()
	limiter.Debit(s.ctx, s.customer, s.caller, 10)
	s.written(limiter)

	// The key as it was written before unverified names got a bucket of their own, so a count
	// in use at deploy time keeps being read.
	key := "quota:" + time.Now().UTC().Format("20060102") + ":user:" + s.customer + ":" + s.caller.UserID
	messages, err := s.redis.Do(s.ctx, s.redis.B().Hget().Key(key).Field(messagesField).Build()).AsInt64()
	s.Require().NoError(err)
	s.EqualValues(1, messages)
}

func (s *QuotaSuite) TestUnverifiedCallersWithTheSameNameShareTheirOwnBucket() {
	for name, spend := range spendWays {
		s.Run(name, func() {
			s.SetupTest()
			limiter := s.limiter(2, 0)
			defer limiter.Close()
			for range 2 {
				spend(s, limiter, routing.Caller{UserID: s.caller.UserID, IP: "198.51.100.2"})
			}
			s.written(limiter)

			elsewhere := routing.Caller{UserID: s.caller.UserID, IP: "198.51.100.3"}
			s.ErrorIs(s.allow(limiter, s.customer, elsewhere), ErrExhausted, "from another address, the same name")
			other := routing.Caller{UserID: s.caller.UserID + "-other", IP: "198.51.100.3"}
			s.NoError(s.allow(limiter, s.customer, other), "another name has its own")
		})
	}
}

func (s *QuotaSuite) TestCallersWithoutAnyNameAreCountedByAddressOnly() {
	for name, spend := range spendWays {
		for _, verified := range []bool{false, true} {
			s.Run(fmt.Sprintf("%s verified=%t", name, verified), func() {
				s.SetupTest()
				limiter := s.limiter(2, 0)
				defer limiter.Close()
				nameless := routing.Caller{IP: "198.51.100.7", Verified: verified}
				for range 2 {
					spend(s, limiter, nameless)
				}
				s.written(limiter)

				s.ErrorIs(s.allow(limiter, s.customer, nameless), ErrExhausted, "the address used up its day")
				elsewhere := routing.Caller{IP: "198.51.100.8", Verified: verified}
				s.NoError(s.allow(limiter, s.customer, elsewhere), "another address, no name, shares nothing")
				for _, kind := range []string{"user", "unverified"} {
					keys, err := s.redis.Do(s.ctx, s.redis.B().Keys().Pattern("quota:*:"+kind+":"+s.customer+":*").Build()).AsStrSlice()
					s.Require().NoError(err)
					s.Empty(keys, "no name, so no "+kind+" bucket")
				}
			})
		}
	}
}

func (s *QuotaSuite) TestUserKeysIncludeTheBucketOfAnUnverifiedName() {
	limiter := s.limiter(2, 0)
	defer limiter.Close()
	limiter.Debit(s.ctx, s.customer, routing.Caller{UserID: s.caller.UserID, IP: "198.51.100.4"}, 10)
	s.written(limiter)

	for _, key := range UserKeys(s.customer, s.caller.UserID, time.Now()) {
		s.Require().NoError(s.redis.Do(s.ctx, s.redis.B().Del().Key(key).Build()).Error())
	}
	limiter.refresh(s.ctx)

	spent, err := limiter.spent(s.ctx, userKey(s.customer, s.caller.UserID, false, time.Now()))
	s.Require().NoError(err)
	s.Equal([]spend{{}}, spent, "forgetting a user leaves no count under their id")
}

func (s *QuotaSuite) TestTheEffectiveQuotaIsTheSources() {
	limiter := s.limiterWith(Limits{MessagesPerDay: 7}, s.appQuota(Limits{TokensPerDay: 9}))

	held := limiter.Effective(s.ctx, s.customer, s.caller.UserID)

	s.EqualValues(9, held.Tokens.PerDay)
	s.Equal(Setter{Level: LevelApp, ID: s.customer}, held.Tokens.By)
	var none *Limiter
	s.Zero(none.Effective(s.ctx, s.customer, s.caller.UserID), "a deployment that counts nothing enforces nothing")
}

func (s *QuotaSuite) TestAnAnonymousNameIsNotHeldToThatUsersOwnQuota() {
	// The user's own quota of 0 is no cap; a device going by their name without a token is
	// held to the app's one message instead, and spends nothing of the user's day.
	limiter := s.limiterWith(Limits{}, limitsByCustomer{
		s.customer:                         {MessagesPerDay: 1},
		s.customer + "/" + s.caller.UserID: {MessagesPerDay: 0},
	})
	impostor := routing.Caller{UserID: s.caller.UserID, IP: "198.51.100.7"}
	limiter.Debit(s.ctx, s.customer, impostor, 10)

	err := s.allow(limiter, s.customer, impostor)

	s.Require().ErrorIs(err, ErrExhausted)
	s.Contains(err.Error(), `set for each user of the app: try again on the next UTC day`)
	exists, err := s.redis.Do(s.ctx, s.redis.B().Exists().Key(customerKey(s.customer, s.caller.UserID, time.Now())).Build()).AsInt64()
	s.Require().NoError(err)
	s.Zero(exists, "the user's own day is untouched")
	s.NoError(s.allow(limiter, s.customer, s.caller), "the verified user keeps their own quota")
}

// sourceFunc is a Source written inline.
type sourceFunc func(ctx context.Context, customerID, userID string, defaults Limits) Quota

func (f sourceFunc) Quota(ctx context.Context, customerID, userID string, defaults Limits) Quota {
	return f(ctx, customerID, userID, defaults)
}

// unreadSource is a Source whose user's own quota could not be read: it knows the limits it
// is given and marks the answer Unread.
func unreadSource(known Quota) sourceFunc {
	return func(_ context.Context, _, _ string, _ Limits) Quota {
		known.Unread = true
		return known
	}
}

func (s *QuotaSuite) TestADebitIsCountedInTheCustomersBucketWhenTheUsersOwnQuotaCouldNotBeRead() {
	// Only the user's own policy sets a limit, and reading it failed: the app's quota is all
	// that is known, and it is none. What the user spent still reaches the customer's bucket.
	appLimit := Quota{Messages: Limit{PerDay: 2, By: Setter{Level: LevelApp, ID: s.customer}}}
	cases := []struct {
		name       string
		known      Quota
		caller     routing.Caller
		wantWarned int
	}{
		{name: "a device caller, nothing else known", caller: s.caller, wantWarned: 1},
		{name: "a customer's backend, nothing else known", caller: routing.Caller{UserID: s.caller.UserID, ServerSide: true}, wantWarned: 1},
		{name: "the deployment's limit alone is known", known: Quota{Tokens: Limit{PerDay: 100}}, caller: s.caller, wantWarned: 1},
		{name: "the app's limit is known, so no bucket was skipped", known: appLimit, caller: s.caller},
	}
	for _, tc := range cases {
		s.Run(tc.name, func() {
			customer := s.customer + "-" + strings.ReplaceAll(tc.name, " ", "-")
			var logs bytes.Buffer
			limiter, err := New(s.redis, Limits{}, unreadSource(tc.known), slog.New(slog.NewTextHandler(&logs, nil)))
			s.Require().NoError(err)

			limiter.Debit(s.ctx, customer, tc.caller, 10)
			s.written(limiter)

			spent, err := limiter.spent(s.ctx, customerKey(customer, tc.caller.UserID, time.Now()))
			s.Require().NoError(err)
			s.Equal(spend{messages: 1, tokens: 10}, spent[0])
			s.Equal(tc.wantWarned, strings.Count(logs.String(), "level=WARN"), logs.String())
		})
	}
}

func (s *QuotaSuite) TestTheWarningForAnUnreadUsersQuotaIsLoggedOncePerCustomerAWindow() {
	var logs bytes.Buffer
	limiter, err := New(s.redis, Limits{}, unreadSource(Quota{}), slog.New(slog.NewTextHandler(&logs, nil)))
	s.Require().NoError(err)
	other := s.customer + "-other"

	for range 20 {
		limiter.Debit(s.ctx, s.customer, s.caller, 10)
	}
	s.Equal(1, strings.Count(logs.String(), "level=WARN"), "twenty debits of one customer log once")

	limiter.Debit(s.ctx, other, s.caller, 10)
	s.Equal(2, strings.Count(logs.String(), "level=WARN"), "another customer still logs")
	s.written(limiter)

	spent, err := limiter.spent(s.ctx, customerKey(s.customer, s.caller.UserID, time.Now()))
	s.Require().NoError(err)
	s.Equal(spend{messages: 20, tokens: 200}, spent[0], "every debit is counted, though the log is throttled")
}

func (s *QuotaSuite) TestADebitStillCountsADeviceCallersAddressWhenTheUsersOwnQuotaCouldNotBeRead() {
	limiter := s.limiterWith(Limits{}, unreadSource(Quota{}))

	limiter.Debit(s.ctx, s.customer, s.caller, 10)
	s.written(limiter)

	spent, err := limiter.spent(s.ctx, deviceKeys(s.customer, s.caller, time.Now())...)
	s.Require().NoError(err)
	s.Equal([]spend{{messages: 1, tokens: 10}, {messages: 1, tokens: 10}}, spent)
}

func (s *QuotaSuite) TestADebitCountsNothingForAUserHeldToNoLimitWhoseQuotaWasRead() {
	// The control: a quota that was read and sets nothing is not counted, as before.
	var logs bytes.Buffer
	limiter, err := New(s.redis, Limits{}, sourceFunc(func(context.Context, string, string, Limits) Quota { return Quota{} }),
		slog.New(slog.NewTextHandler(&logs, nil)))
	s.Require().NoError(err)

	limiter.Debit(s.ctx, s.customer, s.caller, 10)

	keys := append(deviceKeys(s.customer, s.caller, time.Now()), customerKey(s.customer, s.caller.UserID, time.Now()))
	for _, key := range keys {
		exists, err := s.redis.Do(s.ctx, s.redis.B().Exists().Key(key).Build()).AsInt64()
		s.Require().NoError(err)
		s.Zero(exists, key)
	}
	s.Empty(logs.String())
}

func (s *QuotaSuite) TestARequestWhoseUsersOwnQuotaCouldNotBeReadIsStillAllowed() {
	// Admission stays open on an unread policy; only the debit changed.
	limiter := s.limiterWith(Limits{}, unreadSource(Quota{}))
	limiter.Debit(s.ctx, s.customer, s.caller, 10)

	s.NoError(s.allow(limiter, s.customer, s.caller))
}

func (s *QuotaSuite) TestConcurrentReserveAdmitsAtMostOneMessage() {
	const workers = 20
	limiter := s.limiter(1, 0)
	defer limiter.Close()

	start := make(chan struct{})
	var admitted atomic.Int64
	var refused atomic.Int64
	var wg sync.WaitGroup
	holds := make(chan *Reservation, workers)
	for range workers {
		wg.Add(1)
		go func() {
			defer wg.Done()
			<-start
			hold, _, err := limiter.Reserve(s.ctx, s.customer, s.caller, 0)
			if err == nil {
				admitted.Add(1)
				holds <- hold
				return
			}
			if strings.Contains(err.Error(), ErrExhausted.Error()) {
				refused.Add(1)
			}
		}()
	}
	close(start)
	wg.Wait()
	close(holds)
	for hold := range holds {
		hold.Commit(s.ctx, 15)
	}
	s.written(limiter)

	s.EqualValues(1, admitted.Load())
	s.EqualValues(workers-1, refused.Load())
	spent, err := limiter.spent(s.ctx, deviceKeys(s.customer, s.caller, time.Now())...)
	s.Require().NoError(err)
	s.Equal([]spend{{messages: 1, tokens: 15}, {messages: 1, tokens: 15}}, spent)
}

func (s *QuotaSuite) TestConcurrentReserveAcrossRoutersAdmitsAtMostOneMessage() {
	const routers = 8
	limiters := make([]*Limiter, routers)
	for i := range routers {
		limiters[i] = s.limiter(1, 0)
		defer limiters[i].Close()
	}

	start := make(chan struct{})
	var admitted atomic.Int64
	var wg sync.WaitGroup
	for i := range routers {
		wg.Add(1)
		go func(l *Limiter) {
			defer wg.Done()
			<-start
			hold, _, err := l.Reserve(s.ctx, s.customer, s.caller, 0)
			if err == nil {
				admitted.Add(1)
				hold.Commit(s.ctx, 10)
			}
		}(limiters[i])
	}
	close(start)
	wg.Wait()

	s.EqualValues(1, admitted.Load())
}

func (s *QuotaSuite) TestConcurrentReserveEnforcesTokensPerDayAndReconcilesOnCommit() {
	const workers = 12
	limiter := s.limiter(0, 100)
	defer limiter.Close()

	start := make(chan struct{})
	var admitted atomic.Int64
	var wg sync.WaitGroup
	holds := make(chan *Reservation, workers)
	for range workers {
		wg.Add(1)
		go func() {
			defer wg.Done()
			<-start
			hold, _, err := limiter.Reserve(s.ctx, s.customer, s.caller, 200)
			if err == nil {
				admitted.Add(1)
				holds <- hold
			}
		}()
	}
	close(start)
	wg.Wait()
	close(holds)

	s.Require().EqualValues(1, admitted.Load(), "at most one concurrent caller is admitted while the token hold fills the allowance")
	first := <-holds
	// Reconcile down from the 100-token hold to 30 actual tokens: room opens up again.
	first.Commit(s.ctx, 30)
	s.written(limiter)

	second, _, err := limiter.Reserve(s.ctx, s.customer, s.caller, 200)
	s.Require().NoError(err, "after reconciling down to 30 tokens, a second request fits under 100")
	second.Commit(s.ctx, 80)
	s.written(limiter)

	_, _, err = limiter.Reserve(s.ctx, s.customer, s.caller, 200)
	s.ErrorIs(err, ErrExhausted, "110 committed tokens exhausts the 100-token daily allowance")
}

func (s *QuotaSuite) TestReserveReleaseReturnsMessageAndTokens() {
	limiter := s.limiter(1, 100)
	defer limiter.Close()

	hold, _, err := limiter.Reserve(s.ctx, s.customer, s.caller, 100)
	s.Require().NoError(err)
	_, _, err = limiter.Reserve(s.ctx, s.customer, s.caller, 100)
	s.Require().ErrorIs(err, ErrExhausted, "held while in flight")

	hold.Release(s.ctx)
	s.written(limiter)

	again, _, err := limiter.Reserve(s.ctx, s.customer, s.caller, 100)
	s.Require().NoError(err, "releasing restores the allowance")
	again.Commit(s.ctx, 25)
	s.written(limiter)

	spent, err := limiter.spent(s.ctx, deviceKeys(s.customer, s.caller, time.Now())...)
	s.Require().NoError(err)
	s.Equal([]spend{{messages: 1, tokens: 25}, {messages: 1, tokens: 25}}, spent)
}

func (s *QuotaSuite) TestReserveRollsBackAdmittedBucketsWhenAnotherBucketIsExhausted() {
	// Exhaust the address bucket with another user id, then try Reserve with s.caller:
	// s.caller's own user bucket must be rolled back so s.caller from a different IP still has its day.
	limiter := s.limiter(1, 0)
	defer limiter.Close()
	other := routing.Caller{UserID: s.caller.UserID + "-other", IP: s.caller.IP, Verified: true}
	limiter.Debit(s.ctx, s.customer, other, 10)
	s.written(limiter)

	_, _, err := limiter.Reserve(s.ctx, s.customer, s.caller, 0)
	s.Require().ErrorIs(err, ErrExhausted)
	s.written(limiter)

	elsewhere := s.caller
	elsewhere.IP = "198.51.100.42"
	hold, _, err := limiter.Reserve(s.ctx, s.customer, elsewhere, 0)
	s.Require().NoError(err, "the user's own bucket was rolled back when the address bucket refused")
	hold.Commit(s.ctx, 10)
}

func (s *QuotaSuite) TestReserveFailsOpenWhenRedisDoesNotAnswer() {
	limiter, slow := s.slowLimiter(Limits{MessagesPerDay: 1})
	defer limiter.Close()
	slow.hold()
	defer slow.release()

	ctx, cancel := context.WithTimeout(s.ctx, 200*time.Millisecond)
	defer cancel()
	started := time.Now()
	hold, status, err := limiter.Reserve(ctx, s.customer, s.caller, 50)

	s.Require().NoError(err, "an unresponsive Redis fails open")
	s.Zero(status)
	s.Less(time.Since(started), time.Second)
	hold.Release(s.ctx)
}

func (s *QuotaSuite) TestReserveUnderACustomerQuotaStillCountsDeviceAddressBuckets() {
	// A verified device user held to a customer-set quota still counts into its device user and
	// address buckets so an address-only check observes the spend, matching Debit.
	limiter := s.limiterWith(Limits{}, s.appQuota(Limits{MessagesPerDay: 2}))
	defer limiter.Close()

	hold, _, err := limiter.Reserve(s.ctx, s.customer, s.caller, 0)
	s.Require().NoError(err)
	hold.Commit(s.ctx, 15)
	s.written(limiter)

	spent, err := limiter.spent(s.ctx, deviceKeys(s.customer, s.caller, time.Now())...)
	s.Require().NoError(err)
	s.Equal([]spend{{messages: 1, tokens: 15}, {messages: 1, tokens: 15}}, spent)
}

func (s *QuotaSuite) TestReserveSetsTTLOnReservedKeys() {
	limiter := s.limiter(2, 0)
	defer limiter.Close()

	hold, _, err := limiter.Reserve(s.ctx, s.customer, s.caller, 0)
	s.Require().NoError(err)
	defer hold.Release(s.ctx)

	for _, key := range deviceKeys(s.customer, s.caller, time.Now()) {
		ttl, err := s.redis.Do(s.ctx, s.redis.B().Ttl().Key(key).Build()).AsInt64()
		s.Require().NoError(err)
		s.Positive(ttl, "reserved key %s must carry a TTL before Commit", key)
		s.LessOrEqual(ttl, int64(retention.Seconds()))
	}
}

func (s *QuotaSuite) TestReleaseDoesNotCreateDeletedKeys() {
	limiter := s.limiter(2, 0)
	defer limiter.Close()

	hold, _, err := limiter.Reserve(s.ctx, s.customer, s.caller, 0)
	s.Require().NoError(err)
	keys := deviceKeys(s.customer, s.caller, time.Now())
	for _, key := range keys {
		s.Require().NoError(s.redis.Do(s.ctx, s.redis.B().Del().Key(key).Build()).Error())
	}

	hold.Release(s.ctx)
	s.written(limiter)

	for _, key := range keys {
		exists, err := s.redis.Do(s.ctx, s.redis.B().Exists().Key(key).Build()).AsInt64()
		s.Require().NoError(err)
		s.Zero(exists, "releasing a deleted key must not recreate it")
	}
}

func (s *QuotaSuite) TestReleaseClampsMessagesAtZero() {
	limiter := s.limiter(2, 100)
	defer limiter.Close()

	hold, _, err := limiter.Reserve(s.ctx, s.customer, s.caller, 50)
	s.Require().NoError(err)
	keys := deviceKeys(s.customer, s.caller, time.Now())
	for _, key := range keys {
		s.Require().NoError(s.redis.Do(s.ctx, s.redis.B().Hset().Key(key).FieldValue().
			FieldValue(messagesField, "0").FieldValue(tokensField, "0").Build()).Error())
	}

	hold.Release(s.ctx)
	s.written(limiter)

	for _, key := range keys {
		rawMsg, err := s.redis.Do(s.ctx, s.redis.B().Hget().Key(key).Field(messagesField).Build()).ToString()
		s.Require().NoError(err)
		s.Equal("0", rawMsg, "releasing when messages is already 0 must clamp at 0")
		rawTok, err := s.redis.Do(s.ctx, s.redis.B().Hget().Key(key).Field(tokensField).Build()).ToString()
		s.Require().NoError(err)
		s.Equal("0", rawTok, "releasing when tokens is already 0 must clamp at 0")
	}
}

func (s *QuotaSuite) TestCommitIsIdempotentAndPreventsRelease() {
	limiter := s.limiter(2, 0)
	defer limiter.Close()

	hold, _, err := limiter.Reserve(s.ctx, s.customer, s.caller, 0)
	s.Require().NoError(err)

	hold.Commit(s.ctx, 25)
	hold.Commit(s.ctx, 25)
	hold.Release(s.ctx)
	s.written(limiter)

	spent, err := limiter.spent(s.ctx, deviceKeys(s.customer, s.caller, time.Now())...)
	s.Require().NoError(err)
	s.Equal([]spend{{messages: 1, tokens: 25}, {messages: 1, tokens: 25}}, spent)
}

func (s *QuotaSuite) TestCommitAfterFailOpenReserveDebitsOnceRedisRecovers() {
	limiter := s.limiter(2, 0)
	defer limiter.Close()

	canceled, cancel := context.WithCancel(s.ctx)
	cancel()
	hold, _, err := limiter.Reserve(canceled, s.customer, s.caller, 0)
	s.Require().NoError(err)

	hold.Commit(s.ctx, 42)
	s.written(limiter)

	spent, err := limiter.spent(s.ctx, deviceKeys(s.customer, s.caller, time.Now())...)
	s.Require().NoError(err)
	s.Equal([]spend{{messages: 1, tokens: 42}, {messages: 1, tokens: 42}}, spent)
}

func (s *QuotaSuite) TestReserveUnderUnreadPolicyCountsCustomerBucket() {
	limiter := s.limiterWith(Limits{}, unreadSource(Quota{}))
	defer limiter.Close()

	hold, _, err := limiter.Reserve(s.ctx, s.customer, s.caller, 0)
	s.Require().NoError(err)
	hold.Commit(s.ctx, 10)
	s.written(limiter)

	spent, err := limiter.spent(s.ctx, customerKey(s.customer, s.caller.UserID, time.Now()))
	s.Require().NoError(err)
	s.Equal(spend{messages: 1, tokens: 10}, spent[0])
}

func (s *QuotaSuite) TestReserveCapsTokenHoldAtTokensPerDay() {
	limiter := s.limiter(0, 100)
	defer limiter.Close()

	hold, _, err := limiter.Reserve(s.ctx, s.customer, s.caller, 200)
	s.Require().NoError(err)
	defer hold.Release(s.ctx)

	spent, err := limiter.spent(s.ctx, deviceKeys(s.customer, s.caller, time.Now())...)
	s.Require().NoError(err)
	s.Equal([]spend{{messages: 1, tokens: 100}, {messages: 1, tokens: 100}}, spent)
}

type delayedHincrby struct {
	rueidis.Client
	delay time.Duration
}

func (d delayedHincrby) DoMulti(ctx context.Context, commands ...rueidis.Completed) []rueidis.RedisResult {
	if len(commands) > 0 && commands[0].Commands()[0] == "HINCRBY" {
		time.Sleep(d.delay)
	}
	return d.Client.DoMulti(ctx, commands...)
}

func (s *QuotaSuite) TestReserveWaitsForPendingDebit() {
	limiter, err := New(delayedHincrby{Client: s.redis, delay: 150 * time.Millisecond}, Limits{MessagesPerDay: 1}, nil, slog.Default())
	s.Require().NoError(err)
	defer limiter.Close()

	limiter.Debit(s.ctx, s.customer, s.caller, 10)
	_, _, err = limiter.Reserve(s.ctx, s.customer, s.caller, 0)

	s.ErrorIs(err, ErrExhausted, "Reserve must wait for a pending local write before checking Redis")
}

func (s *QuotaSuite) TestOutOfOrderConcurrentShrinksAndObserveDoNotCorruptLocalCopy() {
	// Two overlapping negative-delta settles finishing out of order must not leave the local
	// copy pinned to the earlier stale-high total, and an out-of-order observe must not move
	// remote backwards.
	limiter := s.limiter(5, 100)
	defer limiter.Close()
	keys := deviceKeys(s.customer, s.caller, time.Now())

	// Seed Redis with 2 messages and 50 tokens (the final ground truth after both shrinks).
	for _, key := range keys {
		s.Require().NoError(s.redis.Do(s.ctx, s.redis.B().Hset().Key(key).FieldValue().
			FieldValue(messagesField, "2").FieldValue(tokensField, "50").Build()).Error())
	}

	now := time.Now()
	// Out-of-order observe: newer {2, 200} arrives before older {1, 80}.
	for _, key := range keys {
		limiter.observe(key, spend{messages: 2, tokens: 200}, now)
		limiter.observe(key, spend{messages: 1, tokens: 80}, now)
	}
	status, err := limiter.Allow(s.ctx, s.customer, s.caller)
	s.Require().ErrorIs(err, ErrExhausted, "out-of-order observe must not move remote backwards from 200 to 80")
	s.Zero(status.Remaining)

	// Two overlapping negative-delta writes: write1 got stale-high {2, 120}, write2 got {2, 50}.
	// write2 settles first, then write1 settles second with stale {2, 120}.
	b1, _ := limiter.bumpDelta(keys, 0, []int64{-80, -80}, now)
	b2, _ := limiter.bumpDelta(keys, 0, []int64{-70, -70}, now)
	limiter.settleDelta(b2, 0, []int64{-70, -70}, []spend{{messages: 2, tokens: 50}, {messages: 2, tokens: 50}}, now)
	limiter.writes.Done()
	limiter.settleDelta(b1, 0, []int64{-80, -80}, []spend{{messages: 2, tokens: 120}, {messages: 2, tokens: 120}}, now)
	limiter.writes.Done()

	status, err = limiter.Allow(s.ctx, s.customer, s.caller)
	s.Require().NoError(err, "overlapping out-of-order shrinks must reread Redis rather than keeping stale-high 120")
	s.EqualValues(50, status.Remaining)
}

func (s *QuotaSuite) TestObserveAfterOverlappingShrinksDoesNotRePinStaleRemote() {
	// Two Reserve(60) calls bring remote tokens to 120; two concurrent Commit(10) calls
	// overlap as shrinks, leaving Redis at {2, 20} and clearing held.read. A third Reserve(10)
	// before Allow() calls observe({3, 30}) which must replace, not atLeast, the stale 120.
	limiter, slow := s.slowLimiter(Limits{MessagesPerDay: 100, TokensPerDay: 100})
	defer limiter.Close()

	first, _, err := limiter.Reserve(s.ctx, s.customer, s.caller, 60)
	s.Require().NoError(err)
	second, _, err := limiter.Reserve(s.ctx, s.customer, s.caller, 60)
	s.Require().NoError(err)

	// Hold Redis replies so both Commit(-50) calls overlap in bumpDelta (held.overlap = true).
	slow.hold()
	first.Commit(s.ctx, 10)
	second.Commit(s.ctx, 10)
	slow.release()
	s.written(limiter)

	// Run a third Reserve(10) BEFORE Allow() so observe({3, 30}) runs while held.read is zero.
	third, _, err := limiter.Reserve(s.ctx, s.customer, s.caller, 10)
	s.Require().NoError(err)
	defer third.Release(s.ctx)

	status, err := limiter.Allow(s.ctx, s.customer, s.caller)
	s.Require().NoError(err, "observe after cleared held.read must not re-pin stale 120")
	s.EqualValues(70, status.Remaining)
}

func (s *QuotaSuite) TestCancelledReserveThenReleaseLeavesZero() {
	// Preload reserve.lua on Redis, then hold the reply via slowRedis so the script executes
	// on Redis while the caller cancels mid-flight. Reserve detaches caller cancellation,
	// receives the reply once released, and Release gives the hold back.
	limiter, slow := s.slowLimiter(Limits{MessagesPerDay: 5, TokensPerDay: 100})
	defer limiter.Close()
	warmup, _, err := limiter.Reserve(s.ctx, s.customer+"-warmup", s.caller, 10)
	s.Require().NoError(err)
	warmup.Release(s.ctx)
	s.written(limiter)

	slow.hold()
	reqCtx, cancel := context.WithCancel(s.ctx)
	defer cancel()
	type reserved struct {
		hold *Reservation
		err  error
	}
	done := make(chan reserved, 1)
	go func() {
		hold, _, err := limiter.Reserve(reqCtx, s.customer, s.caller, 50)
		done <- reserved{hold: hold, err: err}
	}()

	// Wait until Redis has actually executed reserve.lua while its reply is still held.
	keys := deviceKeys(s.customer, s.caller, time.Now())
	s.Require().Eventually(func() bool {
		msgs, err := s.redis.Do(s.ctx, s.redis.B().Hget().Key(keys[0]).Field(messagesField).Build()).AsInt64()
		return err == nil && msgs == 1
	}, 2*time.Second, 5*time.Millisecond, "reserve.lua never executed on Redis")

	cancel()
	time.AfterFunc(40*time.Millisecond, slow.release)
	got := <-done
	s.Require().NoError(got.err)
	got.hold.Release(s.ctx)
	s.written(limiter)

	spent, err := limiter.spent(s.ctx, keys...)
	s.Require().NoError(err)
	s.Equal([]spend{{messages: 0, tokens: 0}, {messages: 0, tokens: 0}}, spent)
}

func (s *QuotaSuite) TestTimedOutReserveThenCommitCountsOnce() {
	// Preload reserve.lua on Redis, then hold the reply past the caller's deadline so
	// Reserve times out after Redis executes the script. Commit(30) reconciles via adjust.lua
	// instead of double-debiting.
	limiter, slow := s.slowLimiter(Limits{MessagesPerDay: 5, TokensPerDay: 100})
	defer limiter.Close()
	warmup, _, err := limiter.Reserve(s.ctx, s.customer+"-warmup", s.caller, 10)
	s.Require().NoError(err)
	warmup.Release(s.ctx)
	s.written(limiter)

	slow.hold()
	reqCtx, cancel := context.WithTimeout(s.ctx, 200*time.Millisecond)
	defer cancel()

	hold, _, err := limiter.Reserve(reqCtx, s.customer, s.caller, 50)
	s.Require().NoError(err)
	keys := deviceKeys(s.customer, s.caller, time.Now())
	s.Require().Eventually(func() bool {
		msgs, err := s.redis.Do(s.ctx, s.redis.B().Hget().Key(keys[0]).Field(messagesField).Build()).AsInt64()
		return err == nil && msgs == 1
	}, 2*time.Second, 5*time.Millisecond, "reserve.lua never executed on Redis")

	slow.release()
	hold.Commit(s.ctx, 30)
	s.written(limiter)

	spent, err := limiter.spent(s.ctx, keys...)
	s.Require().NoError(err)
	s.Equal([]spend{{messages: 1, tokens: 30}, {messages: 1, tokens: 30}}, spent)
}

func (s *QuotaSuite) TestAddTokensOnUnreservedReservationCountsTokens() {
	limiter := s.limiter(5, 100)
	defer limiter.Close()

	canceled, cancel := context.WithCancel(s.ctx)
	cancel()
	hold, _, err := limiter.Reserve(canceled, s.customer, s.caller, 50)
	s.Require().NoError(err)

	hold.AddTokens(s.ctx, 15)
	hold.Commit(s.ctx, 42)
	s.written(limiter)

	spent, err := limiter.spent(s.ctx, deviceKeys(s.customer, s.caller, time.Now())...)
	s.Require().NoError(err)
	s.Equal([]spend{{messages: 1, tokens: 57}, {messages: 1, tokens: 57}}, spent)
}

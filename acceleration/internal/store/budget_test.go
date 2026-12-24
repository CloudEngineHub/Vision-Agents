//go:build integration

package store

import (
	"context"
	"errors"
	"os"
	"strings"
	"sync/atomic"
	"time"

	"github.com/redis/rueidis"
	"github.com/redis/rueidis/rueidisaside"
	"github.com/uptrace/bun"
)

// redisAddressVar is where the tests look for a Redis to run against.
const redisAddressVar = "ROUTER_REDIS_ADDR"

// redisFamilies are the prefixes of every key the store keeps in Redis.
var redisFamilies = []string{"appcfg:", "turns:", "call_events:", "floor_checks:", refusedPrefix, usersPrefix}

// redis is the Redis the suite's store caches in, or none when the tests have none.
func (s *StoreSuite) redis() Redis {
	return s.redisAt(os.Getenv(redisAddressVar))
}

// redisAt points at address under the suite's own Redis key prefix.
func (s *StoreSuite) redisAt(address string) Redis {
	return Redis{Address: address, KeyPrefix: s.redisPrefix}
}

// forgetRedis deletes every key the store keeps, so a row cached by one test is not read by
// the next after SetupTest deleted it. When the suite has its own key prefix, one Lua script
// clears only keys under that prefix, leaving other parallel suites, packages, and
// rueidisaside's own client marker untouched.
const forgetPrefixKeysScript = `
local keys = redis.call('KEYS', ARGV[1])
for i = 1, #keys, 500 do
  redis.call('UNLINK', unpack(keys, i, math.min(i + 499, #keys)))
end
return #keys
`

func (s *StoreSuite) forgetRedis() {
	if s.store.cache == nil {
		return
	}
	client := s.store.cache.Client()
	if s.redisPrefix != "" {
		s.Require().NoError(client.Do(s.ctx, client.B().Eval().Script(forgetPrefixKeysScript).Numkeys(0).Arg(s.redisPrefix+"*").Build()).Error())
		if s.store.Users != nil {
			s.store.Users.seen.Clear()
		}
		return
	}
	for _, family := range redisFamilies {
		var cursor uint64
		for {
			entry, err := client.Do(s.ctx, client.B().Scan().Cursor(cursor).Match(family+"*").Count(1000).Build()).AsScanEntry()
			s.Require().NoError(err)
			if len(entry.Elements) > 0 {
				s.Require().NoError(client.Do(s.ctx, client.B().Del().Key(entry.Elements...).Build()).Error())
			}
			if cursor = entry.Cursor; cursor == 0 {
				break
			}
		}
	}
}

// queryCount counts the queries bun sends through it.
type queryCount struct{ sent atomic.Int64 }

func (*queryCount) BeforeQuery(ctx context.Context, _ *bun.QueryEvent) context.Context { return ctx }
func (q *queryCount) AfterQuery(context.Context, *bun.QueryEvent)                      { q.sent.Add(1) }

// testQueries counts the queries sent on the context of the test that runs now, and those sent on a
// context that carries no test run, so a query on context.Background() is counted. It leaves out two
// kinds: the store's own work, such as its checks on a commit whose answer was lost (marked by
// storeWorkKey), and a goroutine that an earlier test left running, which sends on that test's context.
// A budget measures one call, so it counts neither.
type testQueries struct {
	test atomic.Pointer[testRun]
	sent atomic.Int64
}

// testRun marks the context of one run of one test.
type testRun struct{ name string }

type testRunKey struct{}

// storeWorkKey marks the context of the store's own background work (Store.closing and what it
// derives), which no call under test makes.
type storeWorkKey struct{}

// oneStatement is the cheapest statement a budget test sends.
const oneStatement = "SELECT 1"

// isStoreWork says ctx is the context of the store's own background work.
func isStoreWork(ctx context.Context) bool { return ctx.Value(storeWorkKey{}) != nil }

// runOf is the test run whose context ctx comes from, or nil.
func runOf(ctx context.Context) *testRun {
	run, _ := ctx.Value(testRunKey{}).(*testRun)
	return run
}

func (*testQueries) BeforeQuery(ctx context.Context, _ *bun.QueryEvent) context.Context { return ctx }
func (q *testQueries) AfterQuery(ctx context.Context, _ *bun.QueryEvent) {
	if run := runOf(ctx); run == q.test.Load() || run == nil && !isStoreWork(ctx) {
		q.sent.Add(1)
	}
}

// countQueries is how many statements run sent to Postgres, on every database the store holds.
func (s *StoreSuite) countQueries(run func()) int {
	before := s.queries.sent.Load()
	run()
	return int(s.queries.sent.Load() - before)
}

// retryDeadline bounds the waits for the store's own retries, and stays below commitWait, so the
// store giving up on a lost commit cannot be what ends a wait.
const retryDeadline = commitWait * 2 / 3

// waitForRetries waits until every retry the store started has ended, or ctx is done.
func (s *StoreSuite) waitForRetries(ctx context.Context) {
	ended := make(chan struct{})
	go func() {
		s.store.retrying.Wait()
		close(ended)
	}()
	select {
	case <-ended:
	case <-ctx.Done():
		s.FailNow("the store's retry did not end")
	}
	s.Zero(s.store.activeRetries.Load(), "a retry still runs")
}

// The store checks a commit whose answer was lost on its own context, so a budget open at the same
// time does not count those checks, or the deletions that follow them.
func (s *StoreSuite) TestABudgetLeavesOutTheQueriesTheStoreSendsOnItsOwn() {
	if s.store.cache == nil {
		s.T().Skipf("%s not set", redisAddressVar)
	}
	ctx, cancel := context.WithTimeout(s.ctx, retryDeadline)
	defer cancel()
	polls := make(chan struct{}, 2)
	s.afterEach("pg_xact_status", func(string) {
		select {
		case polls <- struct{}{}:
		default:
		}
	})
	open, xid := s.beginRunningTransaction()
	var queries int
	trips := s.countRedis(func() {
		queries = s.countQueries(func() {
			s.store.forgetLater([]string{cacheKey("probe", newID())}, errors.New("no answer"), xid)
			// The store starts its second check only after the first has passed every query hook, so
			// after two checks the counter has seen at least one. Its three deletions came before.
			for range 2 {
				select {
				case <-polls:
				case <-ctx.Done():
					s.FailNow("the store never asked Postgres whether the commit had ended")
				}
			}
			_, err := s.store.global.ExecContext(s.ctx, oneStatement)
			s.Require().NoError(err)
		})
	})
	// The store keeps checking until the transaction ends, and it must not outlive the test.
	s.Require().NoError(open.Rollback())
	s.waitForRetries(ctx)
	s.Equal(1, queries, "only the query the call sent")
	s.Zero(trips, "no Redis trip: the store's deletions are its own")
}

// A deletion the store retries is a Redis trip the store makes on its own, not one the call makes.
func (s *StoreSuite) TestABudgetLeavesOutTheRedisTripsTheStoreMakesOnItsOwn() {
	if s.store.cache == nil {
		s.T().Skipf("%s not set", redisAddressVar)
	}
	ctx, cancel := context.WithTimeout(s.ctx, retryDeadline)
	defer cancel()
	name := cacheKey("probe", newID())
	client := s.store.cache.Client()
	s.Require().NoError(client.Do(s.ctx, client.B().Set().Key(s.store.redisKey(name)).Value("cached").Build()).Error())
	trips := s.countRedis(func() {
		s.store.forgetLater([]string{name}, errors.New("no answer"), 0)
		s.waitForRetries(ctx)
	})
	left, err := client.Do(s.ctx, client.B().Exists().Key(s.store.redisKey(name)).Build()).AsInt64()
	s.Require().NoError(err)
	s.Zero(left, "the store deleted the key inside the window")
	s.Zero(trips)
}

// A query on a context with no test run is the call's own, so a budget counts it.
func (s *StoreSuite) TestABudgetCountsAQueryOnAContextWithNoRun() {
	for name, ctx := range map[string]context.Context{"background": context.Background(), "todo": context.TODO()} {
		s.Equal(1, s.countQueries(func() {
			_, err := s.store.global.ExecContext(ctx, oneStatement)
			s.Require().NoError(err)
		}), name)
	}
}

// A goroutine that an earlier run left running sends on that run's context. go test -count runs each
// test more than once, so an earlier run of this same test counts as an earlier run too.
func (s *StoreSuite) TestABudgetLeavesOutTheQueriesOfAnEarlierRun() {
	earlier := context.WithValue(context.Background(), testRunKey{}, &testRun{name: runOf(s.ctx).name})
	send := func() {
		for _, ctx := range []context.Context{earlier, s.ctx} {
			_, err := s.store.global.ExecContext(ctx, oneStatement)
			s.Require().NoError(err)
		}
	}
	s.Equal(1, s.countQueries(send), "only the query this run sent")
	s.Equal(1, s.statementsLike(oneStatement, send), "only the statement this run sent")
}

// countEveryQuery hooks the suite's counter into every database the store holds, and marks the
// store's own background context, so neither counter counts what the store sends on it.
func (s *StoreSuite) countEveryQuery() {
	s.store.closing = context.WithValue(s.store.closing, storeWorkKey{}, true)
	databases := []*bun.DB{s.store.global, s.store.locks}
	if s.store.Sharded() {
		databases = append(databases, s.store.shard)
	}
	for _, db := range databases {
		db.AddQueryHook(&s.queries)
	}
}

// statementsOf counts the statements starting with prefix that the test sends while it is active.
type statementsOf struct {
	prefix string
	test   *testRun
	active atomic.Bool
	sent   atomic.Int64
}

func (c *statementsOf) BeforeQuery(ctx context.Context, _ *bun.QueryEvent) context.Context {
	return ctx
}

func (c *statementsOf) AfterQuery(ctx context.Context, event *bun.QueryEvent) {
	if c.active.Load() && runOf(ctx) == c.test && strings.HasPrefix(event.Query, c.prefix) {
		c.sent.Add(1)
	}
}

// statementsLike is how many statements starting with prefix run sends, on every database the
// store holds: how many batches a batched write took.
func (s *StoreSuite) statementsLike(prefix string, run func()) int {
	counter := &statementsOf{prefix: prefix, test: runOf(s.ctx)}
	databases := []*bun.DB{s.store.global}
	if s.store.Sharded() {
		databases = append(databases, s.store.shard)
	}
	for _, db := range databases {
		db.AddQueryHook(counter)
	}
	counter.active.Store(true)
	run()
	counter.active.Store(false)
	return int(counter.sent.Load())
}

// roundTrips counts what the store sends Redis: a command, or a pipeline of them, is one.
type roundTrips struct{ sent atomic.Int64 }

func (r *roundTrips) Do(client rueidis.Client, ctx context.Context, cmd rueidis.Completed) rueidis.RedisResult {
	if !asideMarker(cmd) {
		r.sent.Add(1)
	}
	return client.Do(ctx, cmd)
}

// asideMarker says cmd writes the marker rueidisaside keeps for this client, which it refreshes
// on its own every few seconds: not a round trip the store makes, but one that lands in a
// counted window now and then.
func asideMarker(cmd rueidis.Completed) bool {
	parts := cmd.Commands()
	return len(parts) > 1 && parts[0] == "SET" && strings.HasPrefix(parts[1], rueidisaside.PlaceholderPrefix)
}

func (r *roundTrips) DoMulti(client rueidis.Client, ctx context.Context, multi ...rueidis.Completed) []rueidis.RedisResult {
	if !isStoreWork(ctx) {
		r.sent.Add(1)
	}
	return client.DoMulti(ctx, multi...)
}

func (r *roundTrips) DoCache(client rueidis.Client, ctx context.Context, cmd rueidis.Cacheable, ttl time.Duration) rueidis.RedisResult {
	result := client.DoCache(ctx, cmd, ttl)
	if !result.IsCacheHit() {
		r.sent.Add(1)
	}
	return result
}

func (r *roundTrips) DoMultiCache(client rueidis.Client, ctx context.Context, multi ...rueidis.CacheableTTL) []rueidis.RedisResult {
	results := client.DoMultiCache(ctx, multi...)
	for _, result := range results {
		if !result.IsCacheHit() {
			r.sent.Add(1)
			break
		}
	}
	return results
}

func (r *roundTrips) Receive(client rueidis.Client, ctx context.Context, subscribe rueidis.Completed, fn func(msg rueidis.PubSubMessage)) error {
	r.sent.Add(1)
	return client.Receive(ctx, subscribe, fn)
}

func (r *roundTrips) DoStream(client rueidis.Client, ctx context.Context, cmd rueidis.Completed) rueidis.RedisResultStream {
	r.sent.Add(1)
	return client.DoStream(ctx, cmd)
}

func (r *roundTrips) DoMultiStream(client rueidis.Client, ctx context.Context, multi ...rueidis.Completed) rueidis.MultiRedisResultStream {
	r.sent.Add(1)
	return client.DoMultiStream(ctx, multi...)
}

// countRedis is how many round trips run made to Redis. A read answered from the local cache
// rueidis keeps did not cross the network and is not counted.
func (s *StoreSuite) countRedis(run func()) int {
	before := s.roundTrips.sent.Load()
	run()
	return int(s.roundTrips.sent.Load() - before)
}

// redisTrips is the n round trips a method makes to Redis when the suite has one, and none
// when it has not.
func (s *StoreSuite) redisTrips(n int) int {
	if s.store.cache == nil {
		return 0
	}
	return n
}

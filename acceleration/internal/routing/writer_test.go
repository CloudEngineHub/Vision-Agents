//go:build integration

package routing

import (
	"bytes"
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"log/slog"
	"os"
	"regexp"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/getsentry/sentry-go"
	"github.com/google/uuid"
	"github.com/prometheus/client_golang/prometheus"
	"github.com/prometheus/client_golang/prometheus/testutil"
	"github.com/stretchr/testify/suite"
	"github.com/uptrace/bun"

	"github.com/GetStream/Vision-Agents/acceleration/internal/alerts"
	"github.com/GetStream/Vision-Agents/acceleration/internal/live"
	"github.com/GetStream/Vision-Agents/acceleration/internal/store"
	"github.com/GetStream/Vision-Agents/acceleration/internal/testenv"
	"github.com/GetStream/Vision-Agents/acceleration/internal/testenv/redisready"
	"github.com/GetStream/Vision-Agents/acceleration/internal/usage"
	"github.com/GetStream/Vision-Agents/acceleration/internal/usage/usagetest"
)

// WriterSuite runs the writer against a database of its own, since it empties requests and
// locks the table, and the shared Redis, under a customer of each test's own. The shipping
// tests run the real usage service, on a database of its own, behind an httptest server.
type WriterSuite struct {
	suite.Suite
	ctx      context.Context
	store    *store.Store
	live     *live.Client
	logs     *lockedBuffer
	logger   *slog.Logger
	customer string
	// organization is the test's own, which its rows are billed to.
	organization string
	usageDSN     string
}

func TestWriterSuite(t *testing.T) {
	suite.Run(t, new(WriterSuite))
}

func (s *WriterSuite) SetupSuite() {
	s.ctx = context.Background()
	dsn := os.Getenv("ROUTER_POSTGRES_DSN")
	if dsn == "" {
		s.T().Skip("ROUTER_POSTGRES_DSN is not set")
	}
	address := os.Getenv("ROUTER_REDIS_ADDR")
	if address == "" {
		s.T().Skip("ROUTER_REDIS_ADDR is not set")
	}

	own, err := store.Open(testenv.Database(dsn, "writer"))
	s.Require().NoError(err)
	var database string
	s.Require().NoError(own.GlobalDB().QueryRowContext(s.ctx, "SELECT current_database()").Scan(&database))
	s.Require().True(strings.HasSuffix(database, "_test"), "refusing to drop the schema of %s, which is not a test database", database)
	_, err = own.GlobalDB().ExecContext(s.ctx, "DROP SCHEMA public CASCADE; CREATE SCHEMA public")
	s.Require().NoError(err)
	s.Require().NoError(own.Migrate(s.ctx))
	s.store = own

	s.live, err = redisready.Retry(address, func() (*live.Client, error) { return live.New(live.Options{Address: address}) })
	s.Require().NoError(err)
	s.usageDSN = usagetest.Database(s.T(), "writer_usage")
}

func (s *WriterSuite) TearDownSuite() {
	if s.live != nil {
		s.live.Close()
	}
	if s.store != nil {
		s.Require().NoError(s.store.Close())
	}
}

func (s *WriterSuite) SetupTest() {
	_, err := s.store.ShardDB().ExecContext(s.ctx, "TRUNCATE requests")
	s.Require().NoError(err)
	s.logs = &lockedBuffer{}
	// Redacted as the router's log is, which a lost row must come through whole.
	s.logger = slog.New(slog.NewTextHandler(s.logs, &slog.HandlerOptions{ReplaceAttr: store.RedactLogAttr}))
	s.customer = "writer-" + uuid.NewString()
	s.organization = usagetest.Organization()
}

// lockedBuffer is a log the writer writes while the test reads it.
type lockedBuffer struct {
	mu  sync.Mutex
	buf bytes.Buffer
}

func (b *lockedBuffer) Write(p []byte) (int, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.buf.Write(p)
}

func (b *lockedBuffer) String() string {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.buf.String()
}

// newWriter is a writer over the suite's store and Redis, closed when the test ends.
func (s *WriterSuite) newWriter(change func(*WriterOptions)) *Writer {
	options := WriterOptions{Store: s.store, Live: s.live, Logger: s.logger}
	if change != nil {
		change(&options)
	}
	writer := NewWriter(options)
	s.T().Cleanup(func() {
		ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
		defer cancel()
		writer.Close(ctx)
	})
	return writer
}

// downWriter is a writer whose Postgres refuses every connection, as one that is down does,
// over the suite's Redis. It is closed when the test ends, losing what it holds.
func (s *WriterSuite) downWriter(change func(*WriterOptions)) *Writer {
	down, err := store.Open("postgres://postgres:postgres@127.0.0.1:1/down_test?sslmode=disable")
	s.Require().NoError(err)
	options := WriterOptions{Store: down, Live: s.live, Logger: s.logger}
	if change != nil {
		change(&options)
	}
	writer := NewWriter(options)
	s.T().Cleanup(func() {
		ctx, cancel := context.WithTimeout(context.Background(), 200*time.Millisecond)
		defer cancel()
		writer.Close(ctx)
		s.Require().NoError(down.Close())
	})
	return writer
}

// counted waits until the test's customer's live llm counters hold n requests, and returns them.
func (s *WriterSuite) counted(n int64) live.CustomerUsage {
	var used live.CustomerUsage
	s.Require().Eventually(func() bool {
		var err error
		used, err = s.live.Usage(s.ctx, "llm", s.customer)
		return err == nil && used.Requests == n
	}, 5*time.Second, 10*time.Millisecond, "want %d requests counted", n)
	return used
}

// row is a row of the test's customer with a usage id of its own.
func (s *WriterSuite) row(change func(*store.Request)) queued {
	request := store.Request{
		UsageID: uuid.Must(uuid.NewV7()), Modality: "llm", CustomerID: s.customer,
		Provider: "openai", Model: "gpt", StartedAt: time.Now().UTC(), OutputTokens: 10, CostMicros: 25, Success: true,
	}
	if change != nil {
		change(&request)
	}
	return queued{request: request}
}

// rows is what the test's customer has in requests.
func (s *WriterSuite) rows() []store.Request {
	var rows []store.Request
	s.Require().NoError(s.store.ShardDB().NewSelect().Model(&rows).Where("customer_id = ?", s.customer).Order("id").Scan(s.ctx))
	return rows
}

// written waits until the test's customer has n rows, and returns them.
func (s *WriterSuite) written(n int) []store.Request {
	var rows []store.Request
	s.Require().Eventually(func() bool {
		rows = s.rows()
		return len(rows) == n
	}, 10*time.Second, 20*time.Millisecond, "want %d rows", n)
	return rows
}

// lock holds every write to requests until the returned function is called, as a Postgres
// that stopped answering would.
func (s *WriterSuite) lock() (release func()) {
	tx, err := s.store.ShardDB().BeginTx(s.ctx, nil)
	s.Require().NoError(err)
	_, err = tx.ExecContext(s.ctx, "LOCK TABLE requests IN ACCESS EXCLUSIVE MODE")
	s.Require().NoError(err)
	var once sync.Once
	release = func() { once.Do(func() { _ = tx.Rollback() }) }
	s.T().Cleanup(release)
	return release
}

// waitsOnTheLock waits until a write to requests is blocked on the lock.
// Without this, an empty queue would look the same as a writer held back by the lock.
func (s *WriterSuite) waitsOnTheLock() {
	s.Require().Eventually(func() bool {
		var waiting int
		err := s.store.ShardDB().QueryRowContext(s.ctx, `SELECT count(*) FROM pg_stat_activity
			WHERE datname = current_database() AND pid <> pg_backend_pid() AND wait_event_type = 'Lock'
			AND query ILIKE 'INSERT INTO "requests"%'`).Scan(&waiting)
		return err == nil && waiting > 0
	}, 10*time.Second, 10*time.Millisecond, "a write to requests waits on the lock")
}

// risen waits until counter has gone up by at least by since it read before.
func (s *WriterSuite) risen(counter prometheus.Collector, before, by float64) {
	s.Require().Eventually(func() bool {
		return testutil.ToFloat64(counter)-before >= by
	}, 10*time.Second, 10*time.Millisecond)
}

// holding is a gate that keeps the writer in its first row's admission until released, so
// whatever is queued meanwhile leaves the queue as one batch.
type holding struct {
	release chan struct{}
}

func (h holding) Admit(ctx context.Context, _ Owner) (Admission, error) {
	select {
	case <-h.release:
	case <-ctx.Done():
	}
	return Admission{}, nil
}

// heldProvider names the row hold queues.
const heldProvider = "held"

// hold queues a row whose admission keeps the writer busy until the returned function is
// called.
func (s *WriterSuite) hold(writer *Writer) (release func()) {
	gate := holding{release: make(chan struct{})}
	first := s.row(func(request *store.Request) { request.Provider = heldProvider })
	first.gate = gate
	s.Require().True(writer.enqueue(first))
	s.Require().Eventually(func() bool { return writer.inFlight.Load() == 1 }, 5*time.Second, time.Millisecond)
	return func() { close(gate.release) }
}

// stalledLive is a live client whose Redis stops answering once it has connected, as one too
// slow to be of use does, until the test ends.
func (s *WriterSuite) stalledLive() (*live.Client, *testenv.RedisProxy) {
	proxy := testenv.NewRedisProxy(s.T(), os.Getenv("ROUTER_REDIS_ADDR"))
	// No background refresh, whose own timeout would close the stalled connection.
	client, err := live.New(live.Options{Address: proxy.Addr(), Refresh: -1})
	s.Require().NoError(err)
	// One answered round trip first, so the connection the test's rows use is already open.
	warm := s.row(nil)
	s.Require().NoError(client.RecordRequests(s.ctx, warm.live()))
	proxy.Held.Store(true)
	s.T().Cleanup(func() {
		proxy.Held.Store(false)
		client.Close()
	})
	return client, proxy
}

// lostRow is the row a "usage row lost" line carries, decoded as replaying it would.
var lostRow = regexp.MustCompile(`msg="usage row lost".* row_hex=([0-9a-f]+)`)

// recording captures what an alerts loop sends to Sentry, through a real client with no DSN
// whose BeforeSend keeps each event and drops it.
type recording struct {
	mu     sync.Mutex
	events []*sentry.Event
}

func (r *recording) hub(s *WriterSuite) *sentry.Hub {
	client, err := sentry.NewClient(sentry.ClientOptions{
		BeforeSend: func(event *sentry.Event, _ *sentry.EventHint) *sentry.Event {
			r.mu.Lock()
			defer r.mu.Unlock()
			r.events = append(r.events, event)
			return nil
		},
	})
	s.Require().NoError(err)
	return sentry.NewHub(client, sentry.NewScope())
}

// alerted is the events of the alert named.
func (r *recording) alerted(name string) []*sentry.Event {
	r.mu.Lock()
	defer r.mu.Unlock()
	var named []*sentry.Event
	for _, event := range r.events {
		if event.Tags["usage_alert"] == name {
			named = append(named, event)
		}
	}
	return named
}

// condition is the router's alert condition named, checked by a loop that allows one event of
// it every limit.
func condition(name string, limit time.Duration) alerts.Condition {
	for _, condition := range Alerts(limit) {
		if condition.Name == name {
			return condition
		}
	}
	panic("no router alert is named " + name)
}

func (s *WriterSuite) TestARowIsWrittenOnce() {
	before := testutil.ToFloat64(usageWritten)
	writer := s.newWriter(nil)
	row := s.row(nil)

	s.Require().True(writer.enqueue(row))

	rows := s.written(1)
	s.Equal(row.request.UsageID, rows[0].UsageID)
	s.EqualValues(25, rows[0].CostMicros)
	s.risen(usageWritten, before, 1)
}

func (s *WriterSuite) TestTheSameUsageIDIsWrittenOnce() {
	before := testutil.ToFloat64(usageDuplicates)
	writer := s.newWriter(nil)
	first := s.row(nil)
	again := s.row(func(request *store.Request) { request.UsageID = first.request.UsageID })

	writer.enqueue(first)
	writer.enqueue(again)

	s.risen(usageDuplicates, before, 1)
	s.Len(s.written(1), 1)
	s.Equal(1.0, testutil.ToFloat64(usageDuplicates)-before)
}

func (s *WriterSuite) TestAFailedBatchIsRetriedUntilWritten() {
	errorsBefore := testutil.ToFloat64(usageWriteErrors)
	writer := s.newWriter(func(options *WriterOptions) { options.WriteTimeout = 200 * time.Millisecond })
	release := s.lock()
	sent := []queued{s.row(nil), s.row(nil), s.row(nil)}
	for _, row := range sent {
		s.Require().True(writer.enqueue(row))
	}

	s.risen(usageWriteErrors, errorsBefore, 1)
	release()

	rows := s.written(3)
	for i, row := range sent {
		s.Equal(row.request.UsageID, rows[i].UsageID, "each row written once, in the order recorded")
	}
	s.Contains(s.logs.String(), "could not write usage rows, trying again")
}

func (s *WriterSuite) TestRecordNeverWaitsOnTheDatabase() {
	// The writer's store has no lock or statement timeout and one connection, which its first write
	// keeps: a query that a Record made would wait until the test lets go of the lock.
	own, err := store.Open(testenv.Database(os.Getenv("ROUTER_POSTGRES_DSN"), "writer") + "&lock_timeout=0&statement_timeout=0&read_timeout=1m")
	s.Require().NoError(err)
	s.T().Cleanup(func() { s.Require().NoError(own.Close()) })
	own.ShardDB().DB.SetMaxOpenConns(1)
	own.GlobalDB().DB.SetMaxOpenConns(1)
	writer := s.newWriter(func(options *WriterOptions) { options.Store = own; options.WriteTimeout = time.Minute })
	recorder := NewRecorderOn(STT, writer, nil, s.logger)
	config := ProviderConfig{Provider: "deepgram", Model: "flux", Price: Price{PerAudioHour: 0.6}}
	release := s.lock()
	started := time.Now()
	stat := Stat{Owner: Owner{CustomerID: s.customer}, StartedAt: started, Usage: Usage{AudioMs: 1000}, Success: true}
	s.Require().True(writer.enqueue(s.row(nil)))
	s.waitsOnTheLock()

	recorded := make(chan struct{})
	go func() {
		defer close(recorded)
		for range 1000 {
			recorder.Record(config, stat)
		}
	}()
	// The writer's store has no lock timeout, so a Record that waits on Postgres stays stuck until
	// the test lets go of the lock. A second is over 200 times what the thousand take on a loaded
	// runner, and a Record that waits even 3 ms each time takes longer.
	select {
	case <-recorded:
	case <-time.After(time.Second):
		s.FailNow("a thousand stats were not queued within a second while Postgres is stuck, so Record waits on it")
	}

	s.EqualValues(1001, writer.pending(), "every stat is held in memory, none written")
	release()
	s.written(1001)
}

func (s *WriterSuite) TestAFullQueueLosesTheRowLoudly() {
	lostBefore := testutil.ToFloat64(usageLost.WithLabelValues(lostQueueFull))
	microsBefore := testutil.ToFloat64(usageLostMicros)
	writer := s.newWriter(func(options *WriterOptions) { options.QueueSize = 1 })
	release := s.lock()
	sent := []queued{s.row(nil), s.row(nil), s.row(nil)}

	var lost []uuid.UUID
	for _, row := range sent {
		if !writer.enqueue(row) {
			lost = append(lost, row.request.UsageID)
		}
	}

	s.Require().NotEmpty(lost, "a queue of one cannot take three rows while the first is stuck")
	// A row past the queue is lost by the writer's first stage, which counts it and then logs it.
	for _, id := range lost {
		s.Require().Eventually(func() bool { return strings.Contains(s.logs.String(), "usage_id="+id.String()) },
			5*time.Second, time.Millisecond)
	}
	s.Equal(float64(len(lost)), testutil.ToFloat64(usageLost.WithLabelValues(lostQueueFull))-lostBefore)
	s.Equal(float64(25*len(lost)), testutil.ToFloat64(usageLostMicros)-microsBefore)
	s.Contains(s.logs.String(), `msg="usage row lost" reason=queue_full`)
	release()
	s.written(len(sent) - len(lost))
}

func (s *WriterSuite) TestARowLostToAFullQueueStillReachesTheLiveCounters() {
	lostBefore := testutil.ToFloat64(usageLost.WithLabelValues(lostQueueFull))
	writer := s.downWriter(func(options *WriterOptions) { options.QueueSize = 1 })

	for i := range 3 {
		writer.enqueue(s.row(nil))
		s.counted(int64(i + 1))
	}

	s.risen(usageLost.WithLabelValues(lostQueueFull), lostBefore, 2)
	used := s.counted(3)
	s.EqualValues(75, used.CostMicros, "quotas and spend see every row, written or not")
}

// liveFailed starts the line a writer logs when a live round trip fails.
const liveFailed = `msg="could not update live counters"`

// liveTimedOut is the line a writer that is not closing logs when a live round trip times out.
const liveTimedOut = `level=ERROR msg="could not update live counters" rows=1 error="live: record request: context deadline exceeded"`

// stalledWriteTimeout ends a stalled live call well after any test's setup and well before
// the 30 s the tests wait for it; the Redis client's own 10 s socket limit only ends it sooner.
const stalledWriteTimeout = 15 * time.Second

// stuckOnRedis enqueues a row and waits until the live stage has sent it to the stalled proxy,
// so every row after it waits behind that round trip.
func (s *WriterSuite) stuckOnRedis(writer *Writer, proxy *testenv.RedisProxy) {
	arrived := proxy.Arrived.Load()
	s.Require().True(writer.enqueue(s.row(nil)))
	s.Require().Eventually(func() bool {
		return len(writer.counting) == 0 && len(writer.queue) == 0 && proxy.Arrived.Load() > arrived
	}, 5*time.Second, time.Millisecond)
}

// idle waits until the test's customer has n rows and the writer holds none, so a row
// enqueued next is kept by a small queue.
func (s *WriterSuite) idle(writer *Writer, n int) {
	s.written(n)
	s.Require().Eventually(func() bool { return writer.pending() == 0 }, 5*time.Second, time.Millisecond)
}

// skipped waits until usageLiveSkipped has risen by exactly n since before, and stays there.
func (s *WriterSuite) skipped(before, n float64) {
	s.Require().Eventually(func() bool { return testutil.ToFloat64(usageLiveSkipped)-before == n },
		2*stalledWriteTimeout, 10*time.Millisecond, "want %v rows skipped", n)
	s.Never(func() bool { return testutil.ToFloat64(usageLiveSkipped)-before != n },
		300*time.Millisecond, 10*time.Millisecond, "want %v rows skipped", n)
}

func (s *WriterSuite) TestAStalledRedisHoldsNoRowBackFromPostgres() {
	lostBefore := testutil.ToFloat64(usageLost.WithLabelValues(lostQueueFull))
	skippedBefore := testutil.ToFloat64(usageLiveSkipped)
	stalled, proxy := s.stalledLive()
	writer := s.newWriter(func(options *WriterOptions) {
		options.Live = stalled
		options.QueueSize = 4
		options.WriteTimeout = stalledWriteTimeout
	})

	started := time.Now()
	s.stuckOnRedis(writer, proxy)
	for i := range 9 {
		s.Require().True(writer.enqueue(s.row(nil)), "row %d is kept", i)
		s.written(i + 2)
	}

	s.Less(time.Since(started), 5*time.Second, "no row waits on the round trip Redis never answers")
	s.Equal(lostBefore, testutil.ToFloat64(usageLost.WithLabelValues(lostQueueFull)), "no row is lost")
	// The live queue holds QueueSize of the nine rows behind the stuck one, and skips the rest.
	s.skipped(skippedBefore, 5)
}

func (s *WriterSuite) TestCloseWritesTheRowsAndSkipsTheLiveCountersOfAStalledRedis() {
	lostBefore := testutil.ToFloat64(usageLost.WithLabelValues(lostShutdown))
	skippedBefore := testutil.ToFloat64(usageLiveSkipped)
	stalled, proxy := s.stalledLive()
	writer := NewWriter(WriterOptions{Store: s.store, Live: stalled, Logger: s.logger, WriteTimeout: stalledWriteTimeout})
	s.stuckOnRedis(writer, proxy)
	for range 49 {
		s.Require().True(writer.enqueue(s.row(nil)))
	}

	ctx, cancel := context.WithTimeout(s.ctx, 30*time.Second)
	defer cancel()
	started := time.Now()
	writer.Close(ctx)

	// Close waits at most for the round trip in flight, which stops at the write timeout.
	s.Less(time.Since(started), stalledWriteTimeout+time.Second, "Close does not wait for Redis to answer")
	s.Len(s.rows(), 50, "every row queued before Close is written")
	s.Equal(lostBefore, testutil.ToFloat64(usageLost.WithLabelValues(lostShutdown)))
	// The 49 behind the stuck round trip are skipped, not sent to Redis, by the time Close returns.
	s.Equal(49.0, testutil.ToFloat64(usageLiveSkipped)-skippedBefore)
}

func (s *WriterSuite) TestACloseThatTimesOutSkipsTheWrittenRowsAndLosesTheRest() {
	lostBefore := testutil.ToFloat64(usageLost.WithLabelValues(lostShutdown))
	skippedBefore := testutil.ToFloat64(usageLiveSkipped)
	stalled, proxy := s.stalledLive()
	writer := NewWriter(WriterOptions{Store: s.store, Live: stalled, Logger: s.logger, WriteTimeout: stalledWriteTimeout})
	s.stuckOnRedis(writer, proxy)
	for range 3 {
		s.Require().True(writer.enqueue(s.row(nil)))
	}
	s.written(4)
	release := s.lock()
	for range 2 {
		s.Require().True(writer.enqueue(s.row(nil)))
	}
	s.waitsOnTheLock()

	ctx, cancel := context.WithTimeout(s.ctx, 300*time.Millisecond)
	defer cancel()
	writer.Close(ctx)
	release()

	s.Equal(2.0, testutil.ToFloat64(usageLost.WithLabelValues(lostShutdown))-lostBefore)
	// The three written behind the stuck round trip are skipped; the two lost are not.
	s.skipped(skippedBefore, 3)
}

func (s *WriterSuite) TestARowPostgresRefusesIsLostNotSkipped() {
	skippedBefore := testutil.ToFloat64(usageLiveSkipped)
	invalidBefore := testutil.ToFloat64(usageLost.WithLabelValues(lostInvalid))
	stalled, proxy := s.stalledLive()
	writer := NewWriter(WriterOptions{Store: s.store, Live: stalled, Logger: s.logger, WriteTimeout: stalledWriteTimeout})
	s.stuckOnRedis(writer, proxy)
	s.Require().True(writer.enqueue(s.row(func(request *store.Request) { request.AgentID = tooBigToIndex() })))
	s.Require().True(writer.enqueue(s.row(nil)))
	s.Require().True(writer.enqueue(s.row(nil)))
	s.written(3)
	s.risen(usageLost.WithLabelValues(lostInvalid), invalidBefore, 1)

	ctx, cancel := context.WithTimeout(s.ctx, 30*time.Second)
	defer cancel()
	writer.Close(ctx)

	// Of the three behind the stuck round trip, the two written are skipped; the refused one is lost.
	s.skipped(skippedBefore, 2)
}

// fillLiveQueue sends a stuck row and then two written rows that fill a live queue of two.
func (s *WriterSuite) fillLiveQueue() (*Writer, *testenv.RedisProxy) {
	stalled, proxy := s.stalledLive()
	writer := NewWriter(WriterOptions{Store: s.store, Live: stalled, Logger: s.logger, QueueSize: 2, WriteTimeout: stalledWriteTimeout})
	s.stuckOnRedis(writer, proxy)
	for i := range 2 {
		s.idle(writer, i+1)
		s.Require().True(writer.enqueue(s.row(nil)))
	}
	s.written(3)
	return writer, proxy
}

func (s *WriterSuite) TestARefusedRowTheLiveQueueHadNoRoomForIsLostNotSkipped() {
	skippedBefore := testutil.ToFloat64(usageLiveSkipped)
	invalidBefore := testutil.ToFloat64(usageLost.WithLabelValues(lostInvalid))
	writer, _ := s.fillLiveQueue()
	s.Require().True(writer.enqueue(s.row(func(request *store.Request) { request.AgentID = tooBigToIndex() })))
	s.risen(usageLost.WithLabelValues(lostInvalid), invalidBefore, 1)

	ctx, cancel := context.WithTimeout(s.ctx, 30*time.Second)
	defer cancel()
	writer.Close(ctx)

	// The two written rows in the live queue are skipped; the refused one is lost, not skipped.
	s.Equal(2.0, testutil.ToFloat64(usageLiveSkipped)-skippedBefore)
}

func (s *WriterSuite) TestRowsTheLiveQueueHadNoRoomForAndACloseTimeoutLostAreNotSkipped() {
	skippedBefore := testutil.ToFloat64(usageLiveSkipped)
	lostBefore := testutil.ToFloat64(usageLost.WithLabelValues(lostShutdown))
	writer, _ := s.fillLiveQueue()
	release := s.lock()
	s.Require().True(writer.enqueue(s.row(nil)))
	s.Require().True(writer.enqueue(s.row(nil)))
	s.waitsOnTheLock()

	ctx, cancel := context.WithTimeout(s.ctx, 300*time.Millisecond)
	defer cancel()
	writer.Close(ctx)
	release()

	s.Equal(2.0, testutil.ToFloat64(usageLost.WithLabelValues(lostShutdown))-lostBefore)
	// Only the two written rows in the live queue are skipped.
	s.skipped(skippedBefore, 2)
}

func (s *WriterSuite) TestALiveOnlyWriterCountsEachRowOnce() {
	writer := NewWriter(WriterOptions{Live: s.live, Logger: s.logger})
	s.T().Cleanup(func() {
		ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
		defer cancel()
		writer.Close(ctx)
	})
	for range 3 {
		writer.enqueue(s.row(nil))
	}

	s.counted(3)
	s.Never(func() bool {
		used, err := s.live.Usage(s.ctx, "llm", s.customer)
		return err != nil || used.Requests != 3
	}, 300*time.Millisecond, 10*time.Millisecond, "each row is counted live once")
}

func (s *WriterSuite) TestARowLostToAFullQueueIsNotSkipped() {
	skippedBefore := testutil.ToFloat64(usageLiveSkipped)
	stalled, proxy := s.stalledLive()
	writer := NewWriter(WriterOptions{Store: s.store, Live: stalled, Logger: s.logger, QueueSize: 1, WriteTimeout: stalledWriteTimeout})
	s.stuckOnRedis(writer, proxy)
	s.idle(writer, 1)
	s.Require().True(writer.enqueue(s.row(nil)))
	s.idle(writer, 2)
	release := s.lock()
	s.Require().True(writer.enqueue(s.row(nil)))
	s.waitsOnTheLock()
	s.Require().False(writer.enqueue(s.row(nil)), "a queue of one is full")
	release()

	ctx, cancel := context.WithTimeout(s.ctx, 30*time.Second)
	defer cancel()
	writer.Close(ctx)

	s.Require().Empty(writer.counting)
	// Two written rows are skipped: the one waiting in the live queue and the one the live queue
	// had no room for. The row lost to the full writer queue is not.
	s.Equal(2.0, testutil.ToFloat64(usageLiveSkipped)-skippedBefore)
}

func (s *WriterSuite) TestARowStillQueuedAtACloseTimeoutIsLostNotSkipped() {
	skippedBefore := testutil.ToFloat64(usageLiveSkipped)
	lostBefore := testutil.ToFloat64(usageLost.WithLabelValues(lostShutdown))
	stalled, proxy := s.stalledLive()
	writer := NewWriter(WriterOptions{Store: s.store, Live: stalled, Logger: s.logger, WriteTimeout: stalledWriteTimeout})
	s.stuckOnRedis(writer, proxy)
	s.written(1)
	release := s.lock()
	s.Require().True(writer.enqueue(s.row(nil)))
	s.waitsOnTheLock()
	s.Require().True(writer.enqueue(s.row(nil)))
	s.Require().Eventually(func() bool { return len(writer.prepared) == 1 }, 5*time.Second, time.Millisecond)

	ctx, cancel := context.WithTimeout(s.ctx, 300*time.Millisecond)
	defer cancel()
	writer.Close(ctx)
	release()

	s.Equal(2.0, testutil.ToFloat64(usageLost.WithLabelValues(lostShutdown))-lostBefore)
	s.Require().Eventually(func() bool { return len(writer.counting) == 0 }, 2*stalledWriteTimeout, 10*time.Millisecond)
	s.Never(func() bool { return testutil.ToFloat64(usageLiveSkipped) != skippedBefore },
		300*time.Millisecond, 10*time.Millisecond, "a lost row is not skipped")
}

func (s *WriterSuite) TestARowNotKeptThatWaitsForTheLiveStageAtCloseIsNotSkipped() {
	skippedBefore := testutil.ToFloat64(usageLiveSkipped)
	stalled, proxy := s.stalledLive()
	proxy.Held.Store(false)
	writer := NewWriter(WriterOptions{Store: s.store, Live: stalled, Logger: s.logger, QueueSize: 1, WriteTimeout: stalledWriteTimeout})
	release := s.lock()
	s.Require().True(writer.enqueue(s.row(nil)))
	s.waitsOnTheLock()
	// The warm-up in stalledLive counted one row already.
	s.counted(2)

	proxy.Held.Store(true)
	arrived := proxy.Arrived.Load()
	s.Require().False(writer.enqueue(s.row(nil)))
	s.Require().Eventually(func() bool { return proxy.Arrived.Load() > arrived && len(writer.counting) == 0 },
		5*time.Second, time.Millisecond)
	s.Require().False(writer.enqueue(s.row(nil)))
	s.Require().Eventually(func() bool { return len(writer.counting) == 1 }, 5*time.Second, time.Millisecond)

	ctx, cancel := context.WithTimeout(s.ctx, 300*time.Millisecond)
	defer cancel()
	writer.Close(ctx)
	release()

	s.Require().Eventually(func() bool { return len(writer.counting) == 0 }, 2*stalledWriteTimeout, 10*time.Millisecond)
	s.Never(func() bool { return testutil.ToFloat64(usageLiveSkipped) != skippedBefore },
		300*time.Millisecond, 10*time.Millisecond, "a row that was not kept is not skipped")
}

func (s *WriterSuite) TestALiveOnlyWriterSkipsNoRowOnAStalledRedis() {
	skippedBefore := testutil.ToFloat64(usageLiveSkipped)
	stalled, _ := s.stalledLive()
	writer := NewWriter(WriterOptions{Live: stalled, Logger: s.logger, QueueSize: 1, WriteTimeout: time.Minute})
	s.T().Cleanup(func() {
		ctx, cancel := context.WithTimeout(context.Background(), 100*time.Millisecond)
		defer cancel()
		writer.Close(ctx)
	})

	for range 5 {
		writer.enqueue(s.row(nil))
	}

	// Without Postgres the live counters are all a row has: one past the queue is lost loudly
	// as queue_full, never skipped quietly.
	s.Never(func() bool { return testutil.ToFloat64(usageLiveSkipped) > skippedBefore }, 500*time.Millisecond, 10*time.Millisecond)
}

func (s *WriterSuite) TestALiveOnlyWriterClosesByItsDeadlineOnAStalledRedis() {
	stalled, proxy := s.stalledLive()
	writer := NewWriter(WriterOptions{Live: stalled, Logger: s.logger, WriteTimeout: time.Minute})
	s.stuckOnRedis(writer, proxy)

	ctx, cancel := context.WithTimeout(s.ctx, 300*time.Millisecond)
	defer cancel()
	started := time.Now()
	writer.Close(ctx)

	s.Less(time.Since(started), time.Second, "Close stops at its deadline, not at Redis's")
}

func (s *WriterSuite) TestALiveOnlyWriterThatGivesUpOnAPipelinedRoundTripLogsNoError() {
	stalled, proxy := s.pipelinedLive()
	writer := NewWriter(WriterOptions{Live: stalled, Logger: s.logger, WriteTimeout: time.Minute})
	s.stuckOnRedis(writer, proxy)

	ctx, cancel := context.WithTimeout(s.ctx, 300*time.Millisecond)
	defer cancel()
	started := time.Now()
	writer.Close(ctx)

	s.Less(time.Since(started), time.Second, "Close stops at its deadline, not at Redis's")
	s.Require().Eventually(func() bool { return ended(writer.done) }, 5*time.Second, 10*time.Millisecond)
	s.NotContains(s.logs.String(), liveFailed, "the round trip Close ended is no Redis failure")
}

// ended reports whether ch is closed, without waiting.
func ended(ch <-chan struct{}) bool {
	select {
	case <-ch:
		return true
	default:
		return false
	}
}

// pipelinedLive is stalledLive with each connection running its background pipeline, as the router's
// shared client does. Only on such a connection does a cancel end a round trip that waits for Redis.
func (s *WriterSuite) pipelinedLive() (*live.Client, *testenv.RedisProxy) {
	client, proxy := s.stalledLive()
	proxy.Held.Store(false)
	// A call with a cancellable context and no deadline starts the pipeline of its connection. The client picks
	// one of at most four connections at random, so 64 calls leave one of them unused with a chance below 1 in 10 million.
	ctx, cancel := context.WithCancel(s.ctx)
	defer cancel()
	warm := s.row(func(request *store.Request) { request.CustomerID = "writer-warm-" + uuid.NewString() })
	for range 64 {
		s.Require().NoError(client.RecordRequests(ctx, warm.live()))
	}
	proxy.Held.Store(true)
	return client, proxy
}

func (s *WriterSuite) TestCloseLetsTheLiveRoundTripAlreadyRunningFinish() {
	skippedBefore := testutil.ToFloat64(usageLiveSkipped)
	stalled, proxy := s.pipelinedLive()
	writer := NewWriter(WriterOptions{Store: s.store, Live: stalled, Logger: s.logger, WriteTimeout: stalledWriteTimeout})
	s.stuckOnRedis(writer, proxy)
	s.Require().True(writer.enqueue(s.row(nil)))
	s.written(2)
	s.Require().Eventually(func() bool { return len(writer.counting) == 1 }, 5*time.Second, time.Millisecond)

	closed := make(chan struct{})
	go func() {
		defer close(closed)
		ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
		defer cancel()
		writer.Close(ctx)
	}()
	s.Never(func() bool { return ended(closed) }, 300*time.Millisecond, 10*time.Millisecond,
		"Close waits for the round trip already running")
	proxy.Held.Store(false)
	s.Require().Eventually(func() bool { return ended(closed) }, 5*time.Second, 10*time.Millisecond)

	// The warm-up in stalledLive counted one row, and the round trip Close waited for counted the second.
	s.counted(2)
	s.NotContains(s.logs.String(), liveFailed)
	// The row queued behind that round trip is skipped, not sent.
	s.Equal(1.0, testutil.ToFloat64(usageLiveSkipped)-skippedBefore)
}

func (s *WriterSuite) TestACloseThatGivesUpOnTheLiveRoundTripLogsNoError() {
	stalled, proxy := s.pipelinedLive()
	writer := NewWriter(WriterOptions{Store: s.store, Live: stalled, Logger: s.logger, WriteTimeout: stalledWriteTimeout})
	s.stuckOnRedis(writer, proxy)
	s.written(1)

	// The context has no deadline, so only its cancel tells the writer that Close gave up.
	ctx, cancel := context.WithCancel(s.ctx)
	defer cancel()
	time.AfterFunc(300*time.Millisecond, cancel)
	writer.Close(ctx)

	s.Require().Eventually(func() bool { return ended(writer.liveDone) }, 5*time.Second, 10*time.Millisecond,
		"Close ends the round trip it gave up on")
	s.NotContains(s.logs.String(), liveFailed, "the round trip Close ended is no Redis failure")
}

func (s *WriterSuite) TestALiveRoundTripEndedByClosesDeadlineLogsNoError() {
	stalled, _ := s.stalledLive()
	writer := s.newWriter(func(options *WriterOptions) {
		options.Live = stalled
		options.WriteTimeout = stalledWriteTimeout
	})
	// Close stores its deadline first, so a round trip that starts after it stops there.
	writer.closeBy.Store(time.Now().Add(200 * time.Millisecond).UnixNano())
	row := s.row(nil)

	started := time.Now()
	writer.countBatch([]*queued{&row})

	s.Less(time.Since(started), time.Second, "the round trip stops at Close's deadline")
	s.NotContains(s.logs.String(), liveFailed, "the round trip Close's deadline ended is no Redis failure")
}

func (s *WriterSuite) TestALiveRoundTripThatTimesOutWhileClosingIsStillLogged() {
	stalled, proxy := s.stalledLive()
	// The write timeout is long enough that Close has started when the round trip times out.
	writer := NewWriter(WriterOptions{Store: s.store, Live: stalled, Logger: s.logger, WriteTimeout: 2 * time.Second})
	s.stuckOnRedis(writer, proxy)
	s.written(1)

	ctx, cancel := context.WithTimeout(s.ctx, 30*time.Second)
	defer cancel()
	writer.Close(ctx)

	// The round trip stopped at the write timeout, well before Close's deadline, so Redis failed it.
	s.Contains(s.logs.String(), liveTimedOut)
}

func (s *WriterSuite) TestAWriterNotClosingLogsALiveRoundTripThatTimedOut() {
	stalled, proxy := s.stalledLive()
	writer := s.newWriter(func(options *WriterOptions) {
		options.Live = stalled
		options.WriteTimeout = 200 * time.Millisecond
	})
	s.stuckOnRedis(writer, proxy)

	s.Require().Eventually(func() bool {
		return strings.Contains(s.logs.String(), liveTimedOut)
	}, 5*time.Second, 10*time.Millisecond)
}

func (s *WriterSuite) TestWithPostgresDownAFatalStatStillTakesItsProviderOutAtOnce() {
	errorsBefore := testutil.ToFloat64(usageWriteErrors)
	writer := s.downWriter(nil)
	recorder := NewRecorderOn(LLM, writer, nil, s.logger)
	config := ProviderConfig{Provider: "fatal-" + uuid.NewString(), Model: "m"}
	recorder.Record(config, Stat{Owner: Owner{CustomerID: s.customer}, StartedAt: time.Now().UTC(), Success: true})
	s.risen(usageWriteErrors, errorsBefore, 1)

	recorder.Record(config, Stat{
		Owner: Owner{CustomerID: s.customer}, StartedAt: time.Now().UTC(), ErrorCode: "account_refused", Fatal: true,
	})

	s.Require().Eventually(func() bool {
		health, err := s.live.Health(s.ctx, string(LLM), config.Provider, "m")
		return err == nil && !health.Available
	}, 2*time.Second, 10*time.Millisecond, "the batch Postgres keeps refusing does not hold back provider health")
	used := s.counted(2)
	s.EqualValues(1, used.Errors)
}

func (s *WriterSuite) TestALostRowIsLoggedSoItCanBeReplayed() {
	writer := s.newWriter(func(options *WriterOptions) { options.QueueSize = 1 })
	s.lock()
	sent := []queued{s.row(nil), s.row(nil), s.row(func(request *store.Request) {
		request.APIKey = "key-a"
		request.Tags = Tags{"project": `a "quoted" one`}
		request.ErrorMessage = "the caller +15550001101 hung up"
	})}
	var lost queued
	for _, row := range sent {
		if !writer.enqueue(row) {
			lost = row
		}
	}
	s.Require().NotEqual(uuid.Nil, lost.request.UsageID)

	// The second and third rows are both lost, and their lines can be logged in either order,
	// so the test finds the third row's line by its id.
	var logged []string
	s.Require().Eventually(func() bool {
		for _, match := range lostRow.FindAllStringSubmatch(s.logs.String(), -1) {
			if strings.Contains(match[0], "usage_id="+lost.request.UsageID.String()) {
				logged = match
				return true
			}
		}
		return false
	}, 5*time.Second, 10*time.Millisecond, "the lost row was never logged")
	raw, err := hex.DecodeString(logged[1])
	s.Require().NoError(err)
	var replayed store.Request
	s.Require().NoError(json.Unmarshal(raw, &replayed))

	s.Equal(lost.request.UsageID, replayed.UsageID)
	s.Equal(lost.request.CostMicros, replayed.CostMicros)
	s.Equal(lost.request.Tags, replayed.Tags)
	s.Equal("key-a", replayed.APIKey)
	s.Contains(replayed.ErrorMessage, "the caller +1")
	s.NotContains(replayed.ErrorMessage, "5550001101", "the phone mask still runs over the error, which replay does not need whole")
}

func (s *WriterSuite) TestCloseWritesWhatIsQueued() {
	writer := NewWriter(WriterOptions{Store: s.store, Live: s.live, Logger: s.logger})
	for range 50 {
		s.Require().True(writer.enqueue(s.row(nil)))
	}

	ctx, cancel := context.WithTimeout(s.ctx, 10*time.Second)
	defer cancel()
	writer.Close(ctx)

	s.Len(s.rows(), 50, "every row queued before Close is written by the time it returns")
}

func (s *WriterSuite) TestCloseLosesWhatItCannotWrite() {
	before := testutil.ToFloat64(usageLost.WithLabelValues(lostShutdown))
	writer := NewWriter(WriterOptions{Store: s.store, Live: s.live, Logger: s.logger})
	release := s.lock()
	sent := []queued{s.row(nil), s.row(nil), s.row(nil)}
	for _, row := range sent {
		s.Require().True(writer.enqueue(row))
	}

	ctx, cancel := context.WithTimeout(s.ctx, 300*time.Millisecond)
	defer cancel()
	started := time.Now()
	writer.Close(ctx)

	s.Less(time.Since(started), time.Second, "Close stops at its deadline, not at the write timeout")
	s.Equal(3.0, testutil.ToFloat64(usageLost.WithLabelValues(lostShutdown))-before)
	for _, row := range sent {
		s.Contains(s.logs.String(), "usage_id="+row.request.UsageID.String())
	}
	s.False(writer.enqueue(s.row(nil)), "a closed writer takes nothing")
	release()
	s.Empty(s.rows())
}

func (s *WriterSuite) TestLiveCountersAreUpdatedOncePerRow() {
	errorsBefore := testutil.ToFloat64(usageWriteErrors)
	writer := s.newWriter(func(options *WriterOptions) { options.WriteTimeout = 100 * time.Millisecond })
	release := s.lock()

	writer.enqueue(s.row(nil))
	s.risen(usageWriteErrors, errorsBefore, 2)
	release()
	s.written(1)

	used, err := s.live.Usage(s.ctx, "llm", s.customer)
	s.Require().NoError(err)
	s.EqualValues(1, used.Requests, "a batch tried three times is one request")
	s.EqualValues(25, used.CostMicros)
}

func (s *WriterSuite) TestAFatalStatStillReachesProviderHealth() {
	writer := s.newWriter(nil)
	recorder := NewRecorderOn(STT, writer, nil, s.logger)
	provider := "fatal-" + uuid.NewString()

	recorder.Record(ProviderConfig{Provider: provider, Model: "m"}, Stat{
		Owner: Owner{CustomerID: s.customer}, StartedAt: time.Now().UTC(), ErrorCode: "account_refused", Fatal: true,
	})

	s.Require().Eventually(func() bool {
		health, err := s.live.Health(s.ctx, string(STT), provider, "m")
		return err == nil && !health.Available
	}, 10*time.Second, 20*time.Millisecond)
}

func (s *WriterSuite) TestTheOrganizationIsWrittenOnTheRow() {
	writer := s.newWriter(nil)
	row := s.row(nil)
	row.gate = admitting(Admission{OrganizationID: "o1", Tags: Tags{"team": "core"}})

	writer.enqueue(row)

	rows := s.written(1)
	s.Equal("o1", rows[0].OrganizationID)
	s.Equal(Tags{"team": "core"}, Tags(rows[0].Tags), "the gate's tags are still laid over the row")
}

func (s *WriterSuite) TestAGateThatKnowsNoOrganizationKeepsTheRowsOwn() {
	writer := s.newWriter(nil)
	row := s.row(func(request *store.Request) { request.OrganizationID = "from-the-owner" })
	row.gate = admitting(Admission{})

	writer.enqueue(row)

	s.Equal("from-the-owner", s.written(1)[0].OrganizationID)
}

func (s *WriterSuite) TestTheGatesTierReplacesTheOneTheRowWasOpenedWith() {
	writer := s.newWriter(nil)
	row := s.row(func(request *store.Request) { request.OrganizationTier = "tier-a" })
	row.gate = admitting(Admission{OrganizationID: "o1", OrganizationTier: "tier-b"})

	writer.enqueue(row)

	s.Equal("tier-b", s.written(1)[0].OrganizationTier, "the organization's tier now, not when the session opened")
}

func (s *WriterSuite) TestAGateThatKnowsNoTierKeepsTheRowsOwn() {
	writer := s.newWriter(nil)
	row := s.row(func(request *store.Request) { request.OrganizationTier = "tier-a" })
	row.gate = admitting(Admission{OrganizationID: "o1"})

	writer.enqueue(row)

	s.Equal("tier-a", s.written(1)[0].OrganizationTier)
}

func (s *WriterSuite) TestTheWritersGateAnswersForARecorderWithNone() {
	writer := s.newWriter(func(options *WriterOptions) {
		options.Gate = admitting(Admission{OrganizationID: "o1", OrganizationTier: "tier-b"})
	})

	writer.enqueue(s.row(nil))

	rows := s.written(1)
	s.Equal("o1", rows[0].OrganizationID)
	s.Equal("tier-b", rows[0].OrganizationTier)
}

func (s *WriterSuite) TestWithNoUsageServiceRowsAreNotQueued() {
	writer := s.newWriter(nil)

	writer.enqueue(s.row(func(request *store.Request) { request.ToShip = true }))

	rows := s.written(1)
	s.False(rows[0].ToShip, "nothing would ever ship it")
	s.Nil(rows[0].ShippedAt)
}

func (s *WriterSuite) TestTheWriterMarksAMissingKeyUnattributed() {
	before := testutil.ToFloat64(usageUnattributed)
	service := s.usageService()
	writer := s.shippingWriter(service, nil)
	keyless := s.owned(func(request *store.Request) { request.AgentID = "agent-without-a-key" })
	keyed := s.owned(func(request *store.Request) { request.APIKey = "key-1" })

	writer.enqueue(keyless)
	writer.enqueue(keyed)

	rows := s.shipped(2)
	s.Equal(Unattributed, rows[0].APIKey)
	s.Equal("key-1", rows[1].APIKey)
	s.Equal(1.0, testutil.ToFloat64(usageUnattributed)-before)
	s.Contains(s.logs.String(), "agent=agent-without-a-key", "the log names where the owner site that missed it is")
	s.Contains(s.logs.String(), `level=ERROR msg="usage row recorded with no api key or origin"`)
	s.Contains(s.logs.String(), "usage_id="+keyless.request.UsageID.String(), "the log names the row")
	keys := map[uuid.UUID]string{}
	for _, event := range s.events(service) {
		keys[event.UsageID] = event.APIKey
	}
	s.Equal(map[uuid.UUID]string{keyless.request.UsageID: Unattributed, keyed.request.UsageID: "key-1"}, keys,
		"the service accepts a row no key started")
}

func (s *WriterSuite) TestManyRequestIDsADataMoveTookDoNotHoldTheWriterUp() {
	var next int64
	s.Require().NoError(s.store.ShardDB().QueryRowContext(s.ctx,
		"SELECT nextval(pg_get_serial_sequence('requests', 'id'))").Scan(&next))
	moved := make([]store.Request, 500)
	for i := range moved {
		moved[i] = s.row(func(request *store.Request) {
			request.ID, request.CustomerID = next+1+int64(i), "moved-"+s.customer
		}).request
	}
	_, err := s.store.ShardDB().NewInsert().Model(&moved).Exec(s.ctx)
	s.Require().NoError(err)
	errorsBefore := testutil.ToFloat64(usageWriteErrors)
	writer := s.newWriter(nil)

	started := time.Now()
	for range 3 {
		s.Require().True(writer.enqueue(s.row(nil)))
	}
	s.written(3)

	s.Less(time.Since(started), 2*time.Second, "500 ids taken ahead of the sequence")
	s.Equal(0.0, testutil.ToFloat64(usageWriteErrors)-errorsBefore, "an id taken is tried again at once, not after a wait")
}

// attributing is a gate that says whose work is after the fact, failing while failing is set,
// and keeping count of what it was asked.
type attributing struct {
	failing  atomic.Bool
	asked    atomic.Int64
	admitted atomic.Int64
	// stuck lookups wait for their context to end, but for the cached customers', which are
	// answered at once whatever the context, as policy.Enforcer answers from its cache.
	stuck  bool
	cached map[string]bool
}

func (a *attributing) Admit(context.Context, Owner) (Admission, error) {
	a.admitted.Add(1)
	return Admission{}, nil
}

func (a *attributing) Attribute(ctx context.Context, customerID string) (Admission, error) {
	a.asked.Add(1)
	if a.stuck && !a.cached[customerID] {
		<-ctx.Done()
		return Admission{}, ctx.Err()
	}
	if a.failing.Load() {
		return Admission{}, errors.New("the policies could not be read")
	}
	return Admission{OrganizationID: "o1", Tags: Tags{"team": "core"}}, nil
}

func (s *WriterSuite) TestARowWhoseLookupFailedIsLookedUpAgainOnTheNextTry() {
	errorsBefore := testutil.ToFloat64(usageWriteErrors)
	writer := s.newWriter(func(options *WriterOptions) { options.WriteTimeout = 200 * time.Millisecond })
	gate := &attributing{}
	gate.failing.Store(true)
	release := s.lock()
	row := s.row(nil)
	row.gate = gate

	writer.enqueue(row)
	s.risen(usageWriteErrors, errorsBefore, 1)
	gate.failing.Store(false)
	release()

	written := s.written(1)[0]
	s.Equal("o1", written.OrganizationID, "the Postgres blip that failed the lookup failed the write too")
	s.Equal(Tags{"team": "core"}, Tags(written.Tags))
	s.GreaterOrEqual(gate.asked.Load(), int64(2))
	s.Zero(gate.admitted.Load(), "a gate that can attribute is not asked to admit, which keeps what a failure made of it")
}

func (s *WriterSuite) TestAHungLookupHoldsABatchUpForOneLookupTimeout() {
	unresolvedBefore := testutil.ToFloat64(usageUnresolved)
	writer := s.newWriter(nil)
	cached := s.customer + "-cached"
	gate := &attributing{stuck: true, cached: map[string]bool{cached: true}}
	release := s.hold(writer)
	customers := []string{s.customer, s.customer + "-b", cached, s.customer + "-c"}
	for _, customer := range customers {
		row := s.row(func(request *store.Request) { request.CustomerID = customer })
		row.gate = gate
		writer.enqueue(row)
	}
	s.Require().Eventually(func() bool { return len(writer.prepared) == len(customers) }, 5*time.Second, time.Millisecond,
		"the rows wait for the held one as one batch")

	started := time.Now()
	release()
	s.risen(usageUnresolved, unresolvedBefore, 3)

	s.Less(time.Since(started), lookupTimeout+time.Second, "each lookup is bounded, and the rest do not wait out their own")
	s.Equal(int64(len(customers)), gate.asked.Load(), "the rest are still asked, with the context ended")
	for _, row := range s.written(2) {
		s.Empty(row.OrganizationID, "the held row and the one written without it")
	}
	var organizations map[string]string
	s.Require().Eventually(func() bool {
		var rows []store.Request
		s.Require().NoError(s.store.ShardDB().NewSelect().Model(&rows).Where("customer_id IN (?)", bun.In(customers[1:])).Scan(s.ctx))
		organizations = map[string]string{}
		for _, row := range rows {
			organizations[row.CustomerID] = row.OrganizationID
		}
		return len(organizations) == 3
	}, 5*time.Second, 10*time.Millisecond)
	s.Equal(map[string]string{customers[1]: "", cached: "o1", customers[3]: ""}, organizations,
		"a cached answer still applies after another lookup ran out of time")
	s.Contains(s.logs.String(), "usage rows written without their organization")
}

func (s *WriterSuite) TestTheWriterDefaultsAMissingTier() {
	service := s.usageService()
	writer := s.shippingWriter(service, nil)
	untiered := s.owned(nil)
	tiered := s.owned(func(request *store.Request) { request.OrganizationTier = "tier-a" })

	writer.enqueue(untiered)
	writer.enqueue(tiered)

	rows := s.shipped(2)
	s.Equal(usage.DefaultTier, rows[0].OrganizationTier)
	s.Equal("tier-a", rows[1].OrganizationTier)
	tiers := map[uuid.UUID]string{}
	for _, event := range s.events(service) {
		tiers[event.UsageID] = event.OrganizationTier
	}
	s.Equal(map[uuid.UUID]string{untiered.request.UsageID: usage.DefaultTier, tiered.request.UsageID: "tier-a"}, tiers,
		"the service accepts both")
}

func (s *WriterSuite) TestTwoRecordersShareOneWriter() {
	writer := s.newWriter(nil)
	speech, chat := NewRecorderOn(STT, writer, nil, s.logger), NewRecorderOn(LLM, writer, nil, s.logger)
	release := s.hold(writer)
	stat := Stat{Owner: Owner{CustomerID: s.customer}, StartedAt: time.Now().UTC(), Success: true}

	speech.Record(ProviderConfig{Provider: "deepgram", Model: "flux"}, stat)
	chat.Record(ProviderConfig{Provider: "openai", Model: "gpt"}, stat)
	release()
	s.written(3)

	var transactions []string
	s.Require().NoError(s.store.ShardDB().NewRaw(
		"SELECT DISTINCT xmin::text FROM requests WHERE customer_id = ? AND provider <> ?", s.customer, heldProvider,
	).Scan(s.ctx, &transactions))
	s.Len(transactions, 1, "both recorders' rows are written in one batch")
}

func (s *WriterSuite) TestARecordedStatKeepsItsUsageIDAndSession() {
	writer := s.newWriter(nil)
	recorder := NewRecorderOn(LLM, writer, nil, s.logger)
	usageID := UsageID("call_leg", s.customer)
	stat := Stat{Owner: Owner{CustomerID: s.customer, Attribution: Attribution{SessionID: "session-1"}}, UsageID: usageID, StartedAt: time.Now().UTC(), Success: true}

	recorder.Record(ProviderConfig{Provider: "openai", Model: "gpt"}, stat)
	recorder.Record(ProviderConfig{Provider: "openai", Model: "gpt"}, stat)

	s.Require().Eventually(func() bool { return writer.pending() == 0 }, 10*time.Second, 10*time.Millisecond)
	rows := s.written(1)
	s.Equal(usageID, rows[0].UsageID, "recorded twice, written once")
	s.Equal("session-1", rows[0].SessionID)
}

func (s *WriterSuite) TestARecorderOfItsOwnWritesBeforeItCloses() {
	recorder := NewRecorder(LLM, s.store, s.live, nil, s.logger)

	recorder.Record(ProviderConfig{Provider: "openai", Model: "gpt"}, Stat{Owner: Owner{CustomerID: s.customer}, StartedAt: time.Now().UTC(), Success: true})
	recorder.Close()

	s.Len(s.rows(), 1)
	s.NotEqual(uuid.Nil, s.rows()[0].UsageID, "every row has a usage id, whoever made the recorder")
}

func (s *WriterSuite) TestARowPostgresRefusesIsLostAloneAndTheRestAreWritten() {
	before := testutil.ToFloat64(usageLost.WithLabelValues(lostInvalid))
	writer := s.newWriter(nil)
	release := s.hold(writer)
	refused := s.row(func(request *store.Request) { request.AgentID = tooBigToIndex() })

	writer.enqueue(s.row(nil))
	writer.enqueue(refused)
	writer.enqueue(s.row(nil))
	release()

	s.written(3)
	s.Equal(1.0, testutil.ToFloat64(usageLost.WithLabelValues(lostInvalid))-before)
	s.Contains(s.logs.String(), "usage_id="+refused.request.UsageID.String())
}

func (s *WriterSuite) TestALostRowRaisesTheLostAlert() {
	var reported recording
	limit, every := time.Second, 50*time.Millisecond
	loop := alerts.New(alerts.Options{
		Hub: reported.hub(s), Logger: s.logger, Source: Source("test", "pod"), Tags: map[string]string{"shard": "test"},
		Every: every, Limit: limit,
	}, condition("lost", limit))
	writer := s.newWriter(func(options *WriterOptions) { options.QueueSize = 1 })
	s.lock()
	s.Require().True(writer.enqueue(s.row(nil)), "the first row is kept, and stuck")
	ctx, cancel := context.WithTimeout(s.ctx, 2500*time.Millisecond)
	defer cancel()
	done := make(chan struct{})
	go func() {
		defer close(done)
		loop.Run(ctx)
	}()

	lost := 0
	for started := time.Now(); time.Since(started) < 2200*time.Millisecond; time.Sleep(10 * time.Millisecond) {
		if !writer.enqueue(s.row(nil)) {
			lost++
		}
	}
	<-done

	events := reported.alerted("lost")
	s.Greater(lost, 100)
	s.GreaterOrEqual(len(events), 2, "rows kept being lost past the limit")
	s.LessOrEqual(len(events), 3, "one event a second, however many rows are lost")
	for i := 1; i < len(events); i++ {
		s.GreaterOrEqual(events[i].Timestamp.Sub(events[i-1].Timestamp), limit-50*time.Millisecond)
	}
	s.Equal(sentry.LevelFatal, events[0].Level, "a lost row pages")
	s.Equal(map[string]string{"usage_alert": "lost", "source": "router/test/pod", "shard": "test"}, events[0].Tags)
}

func (s *WriterSuite) TestAWriteThatKeepsFailingRaisesWriteFailing() {
	errorsBefore := testutil.ToFloat64(usageWriteErrors)
	failing := condition("write_failing", time.Minute)
	writer := s.newWriter(func(options *WriterOptions) { options.WriteTimeout = 50 * time.Millisecond })
	release := s.lock()
	start := time.Now()
	holds, _ := failing.Check(start)
	s.Require().False(holds)

	writer.enqueue(s.row(nil))
	s.risen(usageWriteErrors, errorsBefore, 1)
	holds, _ = failing.Check(start.Add(time.Minute))
	s.False(holds, "failing for a minute is not yet failing")
	s.risen(usageWriteErrors, testutil.ToFloat64(usageWriteErrors), 1)
	holds, extra := failing.Check(start.Add(2 * time.Minute))
	s.True(holds, "failing for two minutes with nothing written")
	s.Equal(alerts.Page, failing.Level)
	s.Contains(extra, "written")

	release()
	s.written(1)
	holds, _ = failing.Check(start.Add(3 * time.Minute))
	s.False(holds, "a row written ends it")
}

func (s *WriterSuite) TestTheQueueGaugesCountWhatIsNotWritten() {
	writer := s.newWriter(nil)
	release := s.lock()
	for range 3 {
		writer.enqueue(s.row(nil))
	}

	s.Require().Eventually(func() bool { return writer.pending() == 3 }, 5*time.Second, time.Millisecond)
	time.Sleep(50 * time.Millisecond)
	s.GreaterOrEqual(writer.waited(), 50*time.Millisecond, "the oldest row has waited since it was queued")
	release()
	s.written(3)
	s.Require().Eventually(func() bool { return writer.pending() == 0 && writer.waited() == 0 }, 5*time.Second, time.Millisecond)
}

// tooBigToIndex is an id longer than a btree index row may be, even compressed.
func tooBigToIndex() string {
	raw := make([]byte, 10_000)
	_, _ = rand.Read(raw)
	return hex.EncodeToString(raw)
}

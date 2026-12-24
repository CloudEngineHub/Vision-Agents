package routing

import (
	"context"
	"encoding/hex"
	"encoding/json"
	"errors"
	"log/slog"
	"reflect"
	"slices"
	"strconv"
	"sync"
	"sync/atomic"
	"time"

	"github.com/google/uuid"

	"github.com/GetStream/Vision-Agents/acceleration/internal/live"
	"github.com/GetStream/Vision-Agents/acceleration/internal/store"
	"github.com/GetStream/Vision-Agents/acceleration/internal/usage"
)

const (
	// defaultQueueSize is about 20 MB of rows.
	defaultQueueSize    = 20_000
	defaultWriteTimeout = 5 * time.Second
	// batchSize is the most rows one transaction writes, and one round trip counts live.
	batchSize = 200
	// A failed batch is tried again after retryFirst, doubling up to retryMost.
	retryFirst = 100 * time.Millisecond
	retryMost  = 30 * time.Second
	// A batch that keeps failing is logged at most every errorLogEvery.
	errorLogEvery = 10 * time.Second
	// unattributedLogEvery spaces the error naming a row with no key.
	unattributedLogEvery = time.Minute
	// lookupTimeout bounds asking the gate whose one customer's rows are.
	lookupTimeout = time.Second
	// takenRetries is how many times in a row a batch is tried again at once after an id it
	// drew was taken, before it waits as after any other failure.
	takenRetries = 10
)

// errClosed is the cause of the writer's context once Close has cancelled it.
var errClosed = errors.New("routing: usage writer closed")

// Unattributed is the key a row is written under when neither a key nor an origin started it.
const Unattributed = "unattributed"

// Writer writes the recorders' rows off the request path, so a conversation never waits on
// Postgres or Redis. Rows go to Postgres in batches; a separate goroutine updates the live
// counters and skips a row when its queue is full.
//
// QueueSize bounds the rows kept in memory to be written. A row is lost in three cases: QueueSize
// rows are already waiting, the process stops before the row is written, or Postgres refuses it
// (invalid). Each loss is logged in full and counted. A lost row still reaches the live counters
// when their queue has room. A written row the live counters had no room for is counted in
// router_usage_live_skipped_total. A lost row never is.
//
// With a usage service, a row is written to be shipped, and the shard's requests table is the
// outbox: the shipper sends each written batch at once, and the sweeper whatever it could not.
type Writer struct {
	store   *store.Store
	live    *live.Client
	logger  *slog.Logger
	gate    Gate
	shipper *shipper
	written func([]Acked)
	counted func([]Acked)
	// grants counts what a sharded write wrote toward its grants, off the write goroutine.
	grants       *grantCounter
	writeTimeout time.Duration
	queueSize    int64

	// queue is what the first stage counts, and prepared what the second writes.
	// Pointer channels avoid pre-allocating ~25 MB of empty queued structs and scanning
	// their idle pointers on every GC cycle.
	queue    chan *queued
	prepared chan *queued
	// counting holds the rows the live counters have not counted yet. It is separate from
	// prepared, so a slow Redis delays only the counters.
	counting chan *queued
	// held is how many rows are kept to be written: queued, prepared or being written.
	held atomic.Int64
	// mu keeps an enqueue from sending on the queue once Close has closed it.
	mu     sync.RWMutex
	closed bool
	// ctx ends when Close has waited for the live goroutine, or sooner when Close's context ends.
	// Rows not written by then are lost.
	ctx    context.Context
	cancel context.CancelCauseFunc
	// closeBy is the deadline of Close's context in Unix nanoseconds, or zero before Close or when that context has none.
	closeBy   atomic.Int64
	done      chan struct{}
	liveDone  chan struct{}
	closeOnce sync.Once
	// Close sets skipLive when Postgres has written every row or Close's context has ended.
	// The live goroutine then skips the rows it has queued, but does not stop a round trip already running.
	skipLive atomic.Bool

	// inFlight is how many rows are being written, and oldest when the first of them was
	// queued, in Unix nanoseconds.
	inFlight atomic.Int64
	oldest   atomic.Int64

	// When each throttled log line was last made, in Unix nanoseconds.
	errorLogged        atomic.Int64
	liveErrorLogged    atomic.Int64
	unattributedLogged atomic.Int64
	unresolvedLogged   atomic.Int64
}

// WriterOptions configures a Writer. Store and Live are optional: without either a row is
// not recorded there.
type WriterOptions struct {
	Store  *store.Store
	Live   *live.Client
	Logger *slog.Logger
	// Gate says whose a row is, its organization and that organization's tier, for a row whose
	// recorder has no gate of its own. Optional.
	Gate Gate
	// Usage is the usage service the written rows are shipped to. Nil: rows are written with
	// to_ship false and never shipped.
	Usage *usage.Client
	// Source names this process in the events it ships (see Source).
	Source string
	// Shipped is told which rows the usage service has, a row possibly more than once (see
	// Acked). Optional.
	Shipped func(acked []Acked)
	// Written is told which rows the shard has as each batch commits, a row it already had
	// included: the ledger a deployment with no usage service reads its spend from. Optional.
	Written func(written []Acked)
	// Counted is told which rows naming a grant count toward it in the shared database: as
	// the batch commits with one database, and once the grant counter lands them with shards.
	// Optional.
	Counted func(counted []Acked)
	// Settle is how long a written batch may wait for the shipper before it is left to the
	// sweeper, which sends what started that long ago; defaults to 30 s, the sweeper's.
	Settle time.Duration
	// QueueSize defaults to 20,000 rows.
	QueueSize int
	// WriteTimeout bounds one batch; defaults to 5 s.
	WriteTimeout time.Duration
}

// NewWriter starts the goroutines that count and write what the recorders queue.
func NewWriter(options WriterOptions) *Writer {
	logger := options.Logger
	if logger == nil {
		logger = slog.Default()
	}
	// A writer with neither store nor live counters records nothing (records() is false):
	// skip allocating the queue buffers and starting idle goroutines.
	if options.Store == nil && options.Live == nil {
		return &Writer{
			logger: logger,
			gate:   options.Gate,
			closed: true,
		}
	}
	size := options.QueueSize
	if size <= 0 {
		size = defaultQueueSize
	}
	timeout := options.WriteTimeout
	if timeout <= 0 {
		timeout = defaultWriteTimeout
	}
	ctx, cancel := context.WithCancelCause(context.Background())
	preparedSize := 0
	if options.Store != nil {
		preparedSize = size
	}
	w := &Writer{
		store:        options.Store,
		live:         options.Live,
		logger:       logger,
		gate:         options.Gate,
		written:      options.Written,
		counted:      options.Counted,
		writeTimeout: timeout,
		queueSize:    int64(size),
		queue:        make(chan *queued, size),
		prepared:     make(chan *queued, preparedSize),
		counting:     make(chan *queued, size),
		ctx:          ctx,
		cancel:       cancel,
		done:         make(chan struct{}),
		liveDone:     make(chan struct{}),
	}
	if options.Usage != nil && options.Store != nil {
		settle := options.Settle
		if settle <= 0 {
			settle = defaultSettle
		}
		w.shipper = newShipper(&shipping{
			store: options.Store, usage: options.Usage, source: options.Source, shipped: options.Shipped, logger: logger,
		}, settle)
	}
	if options.Store != nil && options.Store.Sharded() {
		w.grants = newGrantCounter(options.Store, options.Counted, timeout, logger)
	}
	writers.Store(w, struct{}{})
	go w.count()
	go w.countLive()
	go w.write()
	return w
}

// Close stops taking rows and writes the queued rows until ctx is done; rows left then are lost.
// Live rows still queued are skipped, and a live round trip already running can finish.
// Rows written but not yet shipped wait in the shard for the sweeper.
func (w *Writer) Close(ctx context.Context) {
	w.closeOnce.Do(func() {
		if !w.records() {
			return
		}
		if deadline, ok := ctx.Deadline(); ok {
			w.closeBy.Store(deadline.UnixNano())
		}
		w.mu.Lock()
		w.closed = true
		close(w.queue)
		w.mu.Unlock()
		drained := true
		select {
		case <-w.done:
		case <-ctx.Done():
			drained = false
		}
		w.skipLive.Store(true)
		if !drained {
			w.cancel(errClosed)
			// A live-only writer may be inside a Redis call that ignores ctx, and it has no rows
			// to lose, so Close does not wait for it.
			drained = w.store != nil
			if drained {
				<-w.done
			}
		}
		// Wait for the live goroutine to stop. The goroutine skips its queued rows, so Close waits only for
		// a Redis call already running. That call ends at the write timeout or when ctx ends.
		select {
		case <-w.liveDone:
		case <-ctx.Done():
		}
		w.cancel(errClosed)
		if w.grants != nil {
			w.grants.close(ctx)
		}
		if w.shipper != nil {
			w.shipper.close(ctx)
		}
		writers.Delete(w)
		if drained {
			w.mu.Lock()
			w.queue = nil
			w.prepared = nil
			w.mu.Unlock()
		}
	})
}

// queued is a row, the gate its tags come from (looked up by the writer so the request path
// never does it), and what only provider health reads. keep is false for a row the stages
// have no room for, which is counted live and then lost. private is work on the customer's own
// key.
type queued struct {
	request    store.Request
	gate       Gate
	fatal      bool
	unmeasured bool
	private    bool
	at         time.Time
	keep       bool
	// skipped is set by the first stage when the live counters have no room for a kept row. The
	// row counts as skipped once it is written. lost is set by the write stage when it loses the
	// row, and a lost row never counts as skipped.
	skipped bool
	lost    bool
}

// live is what the row adds to the live counters. A row that measures nothing its provider did
// is spent as a cancelled request is, and kept out of health like one. A row of work on the
// customer's own key is counted for the customer alone.
func (row *queued) live() live.Usage {
	usage := liveUsage(row.request)
	usage.Fatal = row.fatal
	usage.Cancelled = usage.Cancelled || row.unmeasured
	usage.Private = row.private
	return usage
}

// records reports whether a row has anywhere to go.
func (w *Writer) records() bool {
	return w.store != nil || w.live != nil
}

// enqueue queues a row without waiting, and reports whether it will be written. A row past
// QueueSize is still queued to be counted live, then lost.
func (w *Writer) enqueue(row queued) bool {
	if !w.records() {
		return false
	}
	row.at = time.Now()
	w.mu.RLock()
	defer w.mu.RUnlock()
	if w.closed {
		w.lose([]store.Request{row.request}, lostShutdown, nil)
		return false
	}
	row.keep = w.held.Add(1) <= w.queueSize
	if !row.keep {
		w.held.Add(-1)
	}
	select {
	case w.queue <- &row:
		return row.keep
	default:
		// With Postgres the first stage never waits, so only a burst faster than it can pass rows on
		// fills the queue. Without Postgres the first stage waits on Redis, so a slow Redis fills the
		// queue.
		if row.keep {
			w.held.Add(-1)
		}
		w.lose([]store.Request{row.request}, lostQueueFull, nil)
		return false
	}
}

// pending is how many rows are in memory and not written.
func (w *Writer) pending() int64 {
	return w.held.Load()
}

// waited is how long the oldest row being written has been waiting. A row still queued is
// newer than every row being written, so it is never the oldest.
func (w *Writer) waited() time.Duration {
	oldest := w.oldest.Load()
	if oldest == 0 {
		return 0
	}
	return time.Since(time.Unix(0, oldest))
}

// takeBatch takes first and whatever else is waiting on rows, up to batchSize, without waiting.
func takeBatch(first *queued, rows <-chan *queued) []*queued {
	batch := []*queued{first}
	for len(batch) < batchSize {
		select {
		case row, ok := <-rows:
			if !ok {
				return batch
			}
			batch = append(batch, row)
		default:
			return batch
		}
	}
	return batch
}

// count is the first stage: it passes each kept row to the write stage and every row to the
// live counters.
func (w *Writer) count() {
	defer close(w.counting)
	defer close(w.prepared)
	queue := w.queue
	for first := range queue {
		batch := takeBatch(first, queue)
		if w.store == nil {
			// Without Postgres the live counters are all a row has, so it waits on them.
			w.countBatch(batch)
		}
		var lost []store.Request
		for _, row := range batch {
			if w.store != nil && w.live != nil {
				select {
				case w.counting <- row:
				default:
					row.skipped = row.keep
				}
			}
			switch {
			case !row.keep:
				lost = append(lost, row.request)
			case w.store == nil:
				w.held.Add(-1)
			default:
				// Never waits: prepared has room for every row held.
				w.prepared <- row
			}
		}
		if len(lost) > 0 {
			w.lose(lost, lostQueueFull, nil)
		}
	}
}

// countLive adds the rows to the live counters and provider health, one batch per round trip.
// After Close sets skipLive, it counts the written rows still queued as skipped instead.
func (w *Writer) countLive() {
	defer close(w.liveDone)
	for first := range w.counting {
		batch := takeBatch(first, w.counting)
		if w.skipLive.Load() {
			// Wait for the write stage to finish, so it has marked the rows it lost.
			<-w.done
			for _, row := range batch {
				if row.keep && !row.lost {
					usageLiveSkipped.Inc()
				}
			}
			continue
		}
		w.countBatch(batch)
	}
}

// countBatch adds a batch to the live counters and provider health in one round trip.
func (w *Writer) countBatch(batch []*queued) {
	usages := make([]live.Usage, len(batch))
	for i, row := range batch {
		usages[i] = row.live()
	}
	ctx, cancel := w.attempt()
	defer cancel()
	// A round trip that Close ended is part of the shutdown, so it is no Redis failure to log.
	if err := w.live.RecordRequests(ctx, usages...); err != nil && !w.endedByClose(ctx) &&
		w.throttled(&w.liveErrorLogged, errorLogEvery) {
		w.logger.Error("could not update live counters", "rows", len(batch), "error", err)
	}
}

// endedByClose reports whether Close ended ctx, by its cancel or by its deadline. The deadline is read
// from the clock, since a Redis call can stop at it a moment before ctx reports it.
func (w *Writer) endedByClose(ctx context.Context) bool {
	by := w.closeBy.Load()
	return errors.Is(context.Cause(ctx), errClosed) || by != 0 && time.Now().UnixNano() >= by
}

// write is the second stage: the rows to Postgres, a batch at a time.
func (w *Writer) write() {
	defer close(w.done)
	for first := range w.prepared {
		batch := takeBatch(first, w.prepared)
		w.oldest.Store(batch[0].at.UnixNano())
		w.inFlight.Store(int64(len(batch)))
		w.writeBatch(batch)
		w.inFlight.Store(0)
		w.oldest.Store(0)
		w.held.Add(-int64(len(batch)))
	}
}

// writeBatch writes the rows until they are written or Close gives up on them.
func (w *Writer) writeBatch(batch []*queued) {
	rows := make([]pending, len(batch))
	for i, next := range batch {
		rows[i] = pending{request: w.prepare(next.request), gate: next.gate, from: next}
		if next.gate == nil {
			rows[i].gate = w.gate
		}
	}
	if w.ctx.Err() != nil {
		markLost(rows)
		w.lose(requestsOf(rows), lostShutdown, nil)
		return
	}
	w.writeRows(rows)
}

// pending is a row being written, the gate that says whose it is, and whether it has.
type pending struct {
	request    store.Request
	gate       Gate
	attributed bool
	from       *queued
}

func markLost(rows []pending) {
	for _, row := range rows {
		row.from.lost = true
	}
}

func requestsOf(rows []pending) []store.Request {
	requests := make([]store.Request, len(rows))
	for i, row := range rows {
		requests[i] = row.request
	}
	return requests
}

// attempt bounds one try at a batch by WriteTimeout, and by Close's deadline once it has one.
// A Postgres query stops at its context's deadline, not when it is cancelled. A Redis call may
// stop at either.
func (w *Writer) attempt() (context.Context, context.CancelFunc) {
	deadline := time.Now().Add(w.writeTimeout)
	if by := w.closeBy.Load(); by != 0 && by < deadline.UnixNano() {
		deadline = time.Unix(0, by)
	}
	return context.WithDeadline(w.ctx, deadline)
}

// prepare fills what a row is written with when its recorder left it empty.
func (w *Writer) prepare(request store.Request) store.Request {
	// With no usage service, nothing would ever ship the row.
	request.ToShip = w.shipper != nil
	if request.APIKey == "" {
		request.APIKey = Unattributed
		usageUnattributed.Inc()
		// Every site that owns work names a key or an origin, so this is one that was missed;
		// the row is what tells which.
		if w.throttled(&w.unattributedLogged, unattributedLogEvery) {
			w.logger.Error("usage row recorded with no api key or origin",
				"usage_id", request.UsageID, "customer_id", request.CustomerID, "modality", request.Modality,
				"provider", request.Provider, "model", request.Model, "purpose", request.Purpose,
				"agent", request.AgentID, "session", request.SessionID)
		}
	}
	if request.OrganizationTier == "" {
		request.OrganizationTier = usage.DefaultTier
	}
	// A recorder's row has had RecordedUser applied; one that slipped past would be refused by
	// the usage service whole, so it is never written with the id.
	request.UserID = RecordedUser(request.UserID)
	return request
}

// Attributor is a Gate that can say whose work a row is after the work, without keeping a
// failed lookup as the answer the next request is admitted on. The writer asks one in place
// of Admit.
type Attributor interface {
	Attribute(ctx context.Context, customerID string) (Admission, error)
}

// attribute lays what the gate says over each row it has not answered for yet: the tags, and
// the organization when it knows one. It is asked here rather than with the live counters
// because it reads Postgres, which the counters must not wait on, and again before every try
// the batch gets. Each customer of a gate is asked once, each lookup bounded on its own. Once
// one has run out of time, an Attributor is still asked for the rest, with the context ended,
// so what it has cached still applies and only a customer it would have to read fails, rather
// than each lookup running out of time of its own; another gate is not asked. It returns how
// many rows a lookup failed for: when the write then succeeds they are written without their
// organization, and counted in router_usage_unresolved_total.
func (w *Writer) attribute(rows []pending) int {
	ctx, cancel := w.attempt()
	defer cancel()
	type asked struct {
		gate     Gate
		customer string
	}
	type answer struct {
		admission Admission
		err       error
	}
	answers := map[asked]answer{}
	failed := 0
	for i := range rows {
		row := &rows[i]
		if row.gate == nil || row.attributed {
			continue
		}
		if _, attributes := row.gate.(Attributor); !attributes && ctx.Err() != nil {
			failed++
			continue
		}
		// Only a pointer gate is a map key: another may hold what cannot be compared.
		key, shared := asked{gate: row.gate, customer: row.request.CustomerID}, reflect.ValueOf(row.gate).Kind() == reflect.Pointer
		got, known := answer{}, false
		if shared {
			got, known = answers[key]
		}
		if !known {
			got.admission, got.err = w.lookup(ctx, row.gate, row.request.CustomerID)
			if shared {
				answers[key] = got
			}
			if errors.Is(got.err, context.DeadlineExceeded) {
				cancel()
			}
		}
		if got.err != nil {
			failed++
			continue
		}
		row.attributed = true
		row.request.Tags = got.admission.Labelled(row.request.Tags)
		if got.admission.OrganizationID != "" {
			row.request.OrganizationID = got.admission.OrganizationID
		}
		if got.admission.OrganizationTier != "" {
			row.request.OrganizationTier = got.admission.OrganizationTier
		}
	}
	return failed
}

// lookup asks a gate whose a customer's work is, within lookupTimeout.
func (w *Writer) lookup(ctx context.Context, gate Gate, customerID string) (Admission, error) {
	ctx, cancel := context.WithTimeout(ctx, lookupTimeout)
	defer cancel()
	if attributor, ok := gate.(Attributor); ok {
		admission, err := attributor.Attribute(ctx, customerID)
		if err != nil && ctx.Err() != nil {
			// A driver need not say it was the deadline.
			err = errors.Join(err, ctx.Err())
		}
		return admission, err
	}
	// A refusal is the budget, which the work being recorded has already got past.
	admission, _ := gate.Admit(ctx, Owner{CustomerID: customerID})
	return admission, nil
}

// writeRows writes rows until they are written, trying again after a failure that may pass
// and one row at a time after one that cannot.
func (w *Writer) writeRows(rows []pending) {
	delay := retryFirst
	taken := 0
	for {
		unknown := w.attribute(rows)
		requests := requestsOf(rows)
		ctx, cancel := w.attempt()
		written, err := w.store.Requests.InsertMany(ctx, requests)
		cancel()
		if err == nil {
			w.countGrants(requests, written)
			if unknown > 0 {
				usageUnresolved.Add(float64(unknown))
				if w.throttled(&w.unresolvedLogged, errorLogEvery) {
					w.logger.Warn("usage rows written without their organization, which could not be looked up", "rows", unknown)
				}
			}
			for _, row := range rows {
				if row.from.skipped {
					usageLiveSkipped.Inc()
				}
			}
			usageWritten.Add(float64(len(written)))
			usageDuplicates.Add(float64(len(rows) - len(written)))
			if w.written != nil {
				w.written(ackedOf(requests))
			}
			if w.shipper != nil {
				w.shipper.offer(writtenRows(requests, written))
			}
			return
		}
		if store.Unwritable(err) {
			// One row Postgres refuses must not keep the rest of the batch out.
			if len(rows) > 1 {
				for i := range rows {
					w.writeRows(rows[i : i+1])
				}
				return
			}
			markLost(rows)
			w.lose(requests, lostInvalid, err)
			return
		}
		// Requests.InsertMany has moved the sequence past the id, so the next try draws a free one.
		if store.IDTaken(err) && taken < takenRetries && w.ctx.Err() == nil {
			taken++
			continue
		}

		usageWriteErrors.Inc()
		if w.throttled(&w.errorLogged, errorLogEvery) {
			w.logger.Error("could not write usage rows, trying again", "rows", len(rows), "retry_in", delay, "error", err)
		}
		select {
		case <-time.After(delay):
		case <-w.ctx.Done():
			markLost(rows)
			w.lose(requests, lostShutdown, err)
			return
		}
		delay = min(delay*2, retryMost)
		taken = 0
	}
}

// countGrants sees to the written rows naming a grant counting toward it. With one database
// Requests.InsertMany counted them in the transaction that wrote them, so Counted is told at once;
// with shards they are handed to the grant counter, which never holds up the next batch. A row
// with nothing to count (not billable, or free) is counted as it is. A row the shard already
// had is left to the reconcile, which counts it if its first write did not, and the policies
// let go of it once they find it counted.
func (w *Writer) countGrants(requests []store.Request, written []uuid.UUID) {
	if w.grants == nil && w.counted == nil {
		return
	}
	wrote := make(map[uuid.UUID]bool, len(written))
	for _, id := range written {
		wrote[id] = true
	}
	var counted, counting []Acked
	for _, request := range requests {
		if len(request.LimitGrants) == 0 {
			continue
		}
		row := Acked{UsageID: request.UsageID, OrganizationID: request.OrganizationID, CostMicros: request.CostMicros}
		switch {
		case w.grants == nil || !request.Billable || request.CostMicros <= 0:
			counted = append(counted, row)
		case wrote[request.UsageID]:
			counting = append(counting, row)
		}
	}
	if len(counted) > 0 && w.counted != nil {
		w.counted(counted)
	}
	if w.grants != nil {
		w.grants.offer(store.GrantUsesOf(requests, written), counting)
	}
}

// ackedOf is the rows as the shard has them.
func ackedOf(requests []store.Request) []Acked {
	acked := make([]Acked, len(requests))
	for i, request := range requests {
		acked[i] = Acked{UsageID: request.UsageID, OrganizationID: request.OrganizationID, CostMicros: request.CostMicros}
	}
	return acked
}

// writtenRows is the rows a batch wrote, each usage id once. A row whose id was already in the
// shard is left out: the row there is the one to ship, and the sweeper sends it if it has to.
func writtenRows(requests []store.Request, written []uuid.UUID) []store.Request {
	ids := make(map[uuid.UUID]bool, len(written))
	for _, id := range written {
		ids[id] = true
	}
	rows := make([]store.Request, 0, len(written))
	for _, request := range requests {
		if ids[request.UsageID] {
			delete(ids, request.UsageID)
			rows = append(rows, request)
		}
	}
	return rows
}

// lose logs every row in full, which is what replaying them reads, and counts them, which is
// what the lost alert reads. The row's JSON is logged hex-encoded as row_hex: the router's log
// redacts credential shapes and masks phone numbers in every value, which rewrites JSON (an
// "APIKey" member alone matches), and no rule can match a run of 0-9 and a-f. So the row is
// redacted first, field by field (loggable).
func (w *Writer) lose(rows []store.Request, reason string, cause error) {
	for _, request := range rows {
		cost := max(request.CostMicros, 0)
		usageLost.WithLabelValues(reason).Inc()
		usageLostMicros.Add(float64(cost))
		row, err := json.Marshal(loggable(request))
		if err != nil {
			w.logger.Error("usage row lost", "reason", reason, "usage_id", request.UsageID, "encode_error", err)
			continue
		}
		args := []any{"reason", reason, "usage_id", request.UsageID, "row_hex", hex.EncodeToString(row)}
		if cause != nil {
			args = append(args, "error", cause)
		}
		w.logger.Error("usage row lost", args...)
	}
}

// MaskedUser starts the user id of a lost row whose id the log masks, before the masked id.
const MaskedUser = "masked:"

// loggable is a row as the log may hold it. Its text can hold what a customer, a caller or a
// provider wrote: an email user id or a phone: one (an SMS or WhatsApp sender), a sip- session
// or call id, a number or a key in a tag, a category, an attribute or the error. Each is redacted and masked
// as the log does a value, under its own name. A user id that changes is logged masked after
// MaskedUser, which router usage replay reads to give the row back the user of its session
// when that user masks alike. What the row is billed by is kept as is: CustomerID,
// OrganizationID, APIKey (which names a key and never holds its secret), UsageID and the
// quantities.
func loggable(request store.Request) store.Request {
	if masked := redactLogged("user_id", request.UserID); masked != request.UserID {
		request.UserID = MaskedUser + masked
	}
	for name, text := range map[string]*string{
		"modality": &request.Modality, "organization_tier": &request.OrganizationTier,
		"agent_id": &request.AgentID, "session_id": &request.SessionID, "call_id": &request.CallID,
		"provider": &request.Provider, "model": &request.Model, "operation_id": &request.OperationID,
		"purpose": &request.Purpose, "turn_id": &request.TurnID, "price_version": &request.PriceVersion,
		"sku": &request.SKU, "region": &request.Region, "error_code": &request.ErrorCode,
		"error_message": &request.ErrorMessage, "ship_error": &request.ShipError,
	} {
		*text = redactLogged(name, *text)
	}
	if request.UsageCategories != nil {
		categories := make([]string, len(request.UsageCategories))
		for i, category := range request.UsageCategories {
			categories[i] = redactLogged("usage_categories", category)
		}
		request.UsageCategories = categories
	}
	request.Tags = redactLoggedValues("tags", request.Tags)
	request.Attributes = redactLoggedValues("attributes", request.Attributes)
	return request
}

// redactLoggedValues is a copy of values with each key and value as loggable leaves it. A key
// that masking changes and that would land on a key already taken, as two sip- ids masked
// alike would, gets the first free #2, #3 suffix, in key order, so replay keeps every value.
// A key masking leaves alone keeps its name.
func redactLoggedValues(name string, values map[string]string) map[string]string {
	if values == nil {
		return nil
	}
	redacted := make(map[string]string, len(values))
	var masked []string
	for key, value := range values {
		if redactLogged(name, key) != key {
			masked = append(masked, key)
			continue
		}
		redacted[key] = redactLogged(name, value)
	}
	slices.Sort(masked)
	for _, key := range masked {
		logged := redactLogged(name, key)
		for n := 2; ; n++ {
			if _, taken := redacted[logged]; !taken {
				break
			}
			logged = redactLogged(name, key) + "#" + strconv.Itoa(n)
		}
		redacted[logged] = redactLogged(name, values[key])
	}
	return redacted
}

// redactLogged is text as the router's log prints it under name.
func redactLogged(name, text string) string {
	return store.RedactLogAttr(nil, slog.String(name, text)).Value.String()
}

// throttled reports whether every has passed since last, and if so moves last to now.
func (w *Writer) throttled(last *atomic.Int64, every time.Duration) bool {
	now := time.Now().UnixNano()
	previous := last.Load()
	if previous != 0 && now-previous < every.Nanoseconds() {
		return false
	}
	return last.CompareAndSwap(previous, now)
}

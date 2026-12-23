package policy

import (
	"context"
	"errors"
	"log/slog"
	"sync"
	"time"

	"github.com/prometheus/client_golang/prometheus"
	"github.com/prometheus/client_golang/prometheus/promauto"
	"github.com/redis/rueidis"
)

const (
	// unfundedPrefix starts the shared Redis keys for the global unfunded-spend circuit breaker:
	// unfunded:hour:<YYYYMMDDHH> and unfunded:day:<YYYYMMDD>.
	unfundedPrefix  = "unfunded"
	unfundedHourTTL = 2 * time.Hour
	unfundedDayTTL  = 48 * time.Hour

	reasonUnfundedHourly = "unfunded_hourly_limit"
	reasonUnfundedDaily  = "unfunded_daily_limit"
)

var (
	errUnfundedHourlyLimit = refusedWith(ErrSystemLimit, "the deployment reached its hourly trial spend limit: add credit to continue")
	errUnfundedDailyLimit  = refusedWith(ErrSystemLimit, "the deployment reached its daily trial spend limit: add credit to continue")

	unfundedSpendMicros = promauto.NewGaugeVec(prometheus.GaugeOpts{
		Namespace: "router",
		Name:      "unfunded_spend_micros",
		Help:      "Aggregate billable spend across all unfunded organizations in the current UTC window, in micros",
	}, []string{"window"})
	unfundedCircuitBreakerRefusals = promauto.NewCounterVec(prometheus.CounterOpts{
		Namespace: "router",
		Name:      "unfunded_circuit_breaker_refusals_total",
		Help:      "Admissions and reservations refused by the global unfunded-spend circuit breaker, by window",
	}, []string{"window"})
)

// unfundedBreaker caps aggregate billable spend across all unfunded organizations
// (usage.Standing.Funded == false) per UTC hour and UTC day. Its check reads from memory and
// never blocks on Redis. A reservation of an organization with no paid credit still waits for its
// own check of the organization's holds (reserve.go). When shared Redis is configured, the
// background flush loop pipelines local increments with INCRBY/EXPIRE and refreshes cluster totals
// with GET.
type unfundedBreaker struct {
	hourlyLimit  int64
	dailyLimit   int64
	prefix       string
	redis        rueidis.Client
	now          func() time.Time
	refreshEvery time.Duration
	logger       *slog.Logger

	mu         sync.Mutex
	hourBucket string
	hourLocal  int64
	hourRemote int64
	dayBucket  string
	dayLocal   int64
	dayRemote  int64
	lastSync   time.Time

	errorLogged once
}

func (b *unfundedBreaker) init(settings Settings, logger *slog.Logger) {
	b.hourlyLimit = settings.UnfundedHourlyLimitMicros
	b.dailyLimit = settings.UnfundedDailyLimitMicros
	b.prefix = settings.UnfundedKeyPrefix
	if b.prefix == "" {
		b.prefix = unfundedPrefix
	}
	b.redis = settings.Holds
	b.now = settings.Now
	if b.now == nil {
		b.now = time.Now
	}
	b.refreshEvery = settings.HoldRefresh
	if b.refreshEvery <= 0 {
		b.refreshEvery = defaultHoldRefresh
	}
	b.logger = logger
	if b.logger == nil {
		b.logger = slog.Default()
	}
}

func (b *unfundedBreaker) enabled() bool {
	return b != nil && (b.hourlyLimit > 0 || b.dailyLimit > 0)
}

func (b *unfundedBreaker) hourKey(bucket string) string {
	return b.prefix + ":hour:" + bucket
}

func (b *unfundedBreaker) dayKey(bucket string) string {
	return b.prefix + ":day:" + bucket
}

func (b *unfundedBreaker) advanceLocked(at time.Time) {
	utc := at.UTC()
	hb := utc.Format("2006010215")
	if b.hourBucket != hb {
		b.hourBucket, b.hourLocal, b.hourRemote = hb, 0, 0
		b.lastSync = time.Time{}
	}
	db := utc.Format("20060102")
	if b.dayBucket != db {
		b.dayBucket, b.dayLocal, b.dayRemote = db, 0, 0
		b.lastSync = time.Time{}
	}
}

// add records settled billable spend for an unfunded organization in memory.
func (b *unfundedBreaker) add(at time.Time, micros int64) {
	if !b.enabled() || micros <= 0 {
		return
	}
	b.mu.Lock()
	b.advanceLocked(at)
	b.hourLocal += micros
	b.dayLocal += micros
	hourTotal := b.hourRemote + b.hourLocal
	dayTotal := b.dayRemote + b.dayLocal
	b.mu.Unlock()
	unfundedSpendMicros.WithLabelValues("hourly").Set(float64(hourTotal))
	unfundedSpendMicros.WithLabelValues("daily").Set(float64(dayTotal))
}

// check returns a refusal and reason when aggregate unfunded spend has reached the hourly or
// daily cap, or (nil, "") when within limits or disabled.
func (b *unfundedBreaker) check(at time.Time) (error, string) {
	if !b.enabled() {
		return nil, ""
	}
	b.mu.Lock()
	b.advanceLocked(at)
	hourTotal := b.hourRemote + b.hourLocal
	dayTotal := b.dayRemote + b.dayLocal
	b.mu.Unlock()
	if b.hourlyLimit > 0 && hourTotal >= b.hourlyLimit {
		return errUnfundedHourlyLimit, reasonUnfundedHourly
	}
	if b.dailyLimit > 0 && dayTotal >= b.dailyLimit {
		return errUnfundedDailyLimit, reasonUnfundedDaily
	}
	return nil, ""
}

// sync flushes buffered unfunded spend deltas to Redis and refreshes cluster totals in one
// pipelined round trip. Local deltas stay buffered until Redis acknowledges them, so concurrent
// admissions never see a temporary dip during the round trip and a transient Redis failure
// loses no spend.
func (b *unfundedBreaker) sync(ctx context.Context) {
	if !b.enabled() || b.redis == nil {
		return
	}
	b.mu.Lock()
	b.advanceLocked(b.now())
	hb, db := b.hourBucket, b.dayBucket
	hDelta, dDelta := b.hourLocal, b.dayLocal
	due := hDelta > 0 || dDelta > 0 || b.lastSync.IsZero() || time.Since(b.lastSync) >= b.refreshEvery
	b.mu.Unlock()
	if !due {
		return
	}

	hKey, dKey := b.hourKey(hb), b.dayKey(db)
	cmds := make([]rueidis.Completed, 0, 4)
	var hIdx, dIdx int
	if hDelta > 0 {
		hIdx = len(cmds)
		cmds = append(cmds,
			b.redis.B().Incrby().Key(hKey).Increment(hDelta).Build(),
			b.redis.B().Expire().Key(hKey).Seconds(int64(unfundedHourTTL.Seconds())).Build(),
		)
	} else {
		hIdx = len(cmds)
		cmds = append(cmds, b.redis.B().Get().Key(hKey).Build())
	}
	if dDelta > 0 {
		dIdx = len(cmds)
		cmds = append(cmds,
			b.redis.B().Incrby().Key(dKey).Increment(dDelta).Build(),
			b.redis.B().Expire().Key(dKey).Seconds(int64(unfundedDayTTL.Seconds())).Build(),
		)
	} else {
		dIdx = len(cmds)
		cmds = append(cmds, b.redis.B().Get().Key(dKey).Build())
	}

	call, cancel := context.WithTimeout(ctx, flushTimeout)
	results := b.redis.DoMulti(call, cmds...)
	cancel()

	hourTotal, hErr := parseUnfundedCounter(results, hIdx)
	dayTotal, dErr := parseUnfundedCounter(results, dIdx)

	b.mu.Lock()
	if hErr == nil && b.hourBucket == hb {
		b.hourLocal -= hDelta
		b.hourRemote = hourTotal
	}
	if dErr == nil && b.dayBucket == db {
		b.dayLocal -= dDelta
		b.dayRemote = dayTotal
	}
	if hErr == nil && dErr == nil {
		b.lastSync = time.Now()
	}
	curHour := b.hourRemote + b.hourLocal
	curDay := b.dayRemote + b.dayLocal
	b.mu.Unlock()

	unfundedSpendMicros.WithLabelValues("hourly").Set(float64(curHour))
	unfundedSpendMicros.WithLabelValues("daily").Set(float64(curDay))

	if err := errors.Join(hErr, dErr); err != nil && b.errorLogged.due(logEvery) {
		b.logger.Warn("could not sync unfunded spend counters with Redis, checking from memory", "error", err)
	}
}

func parseUnfundedCounter(results []rueidis.RedisResult, idx int) (int64, error) {
	if idx >= len(results) {
		return 0, errors.New("policy: unfunded counter sync gave no answer")
	}
	n, err := results[idx].AsInt64()
	if rueidis.IsRedisNil(err) {
		return 0, nil
	}
	return n, err
}

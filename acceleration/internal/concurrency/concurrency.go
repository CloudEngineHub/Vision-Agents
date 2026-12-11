// Package concurrency caps how many of one thing a customer may have running at once.
//
// The count lives in Redis, so every router sharing it holds the same count. Each thing
// running holds a lease that ends on its own, so a router that dies mid-run frees its slots
// when their leases run out rather than holding them forever.
package concurrency

import (
	"context"
	"strconv"
	"sync"
	"time"

	"github.com/google/uuid"
	"github.com/redis/rueidis"
)

// releaseTimeout bounds a release or renewal, which runs outside the request that took the slot.
const releaseTimeout = 2 * time.Second

// takeScript holds a slot of KEYS[1], a sorted set of leases scored by when each ends in
// Unix milliseconds. It drops the leases that ended before ARGV[1], and adds ARGV[3], ending
// at ARGV[2], unless ARGV[4] are still held. The set lives at least ARGV[5] milliseconds, as
// long as the longest lease in it. One script, so two routers cannot both take the last slot.
var takeScript = rueidis.NewLuaScript(`
redis.call('ZREMRANGEBYSCORE', KEYS[1], '-inf', ARGV[1])
if redis.call('ZCARD', KEYS[1]) >= tonumber(ARGV[4]) then
  return 0
end
redis.call('ZADD', KEYS[1], ARGV[2], ARGV[3])
if redis.call('PTTL', KEYS[1]) < tonumber(ARGV[5]) then
  redis.call('PEXPIRE', KEYS[1], ARGV[5])
end
return 1
`)

// renewScript extends an already-held slot's lease to ARGV[1] (Unix milliseconds) and keeps the
// set alive for at least ARGV[3] milliseconds. It updates only if the member is still present,
// so a paused pod whose lease already lapsed does not resurrect its slot over another caller's.
var renewScript = rueidis.NewLuaScript(`
if not redis.call('ZSCORE', KEYS[1], ARGV[2]) then
  return 0
end
redis.call('ZADD', KEYS[1], 'XX', ARGV[1], ARGV[2])
if redis.call('PTTL', KEYS[1]) < tonumber(ARGV[3]) then
  redis.call('PEXPIRE', KEYS[1], ARGV[3])
end
return 1
`)

// Slots counts what is running under each key against a limit.
//
// Every path fails open, as the daily quota does (internal/quota): a nil Slots, a limit of
// zero or an unreachable Redis refuses nothing. The cap protects the deployment from one
// customer, and refusing everyone because Redis blinked would be the larger outage.
type Slots struct {
	redis rueidis.Client
	now   func() time.Time
}

// New is Slots counted in client. now is the clock leases are measured with; nil is time.Now.
func New(client rueidis.Client, now func() time.Time) *Slots {
	if now == nil {
		now = time.Now
	}
	return &Slots{redis: client, now: now}
}

// Take holds one of limit slots under key for at most lease, and reports whether one was
// free. release gives it back, and is safe to call whatever Take answered.
func (s *Slots) Take(ctx context.Context, key string, limit int64, lease time.Duration) (release func(), taken bool) {
	member, ok := s.acquire(ctx, key, limit, lease)
	if !ok || member == "" {
		return func() {}, ok
	}
	baseCtx := context.WithoutCancel(ctx)
	return sync.OnceFunc(func() { s.remove(baseCtx, key, member) }), true
}

// Hold is Take for work that can outlive lease, such as a voice session: it renews the slot
// every third of lease until release is called. Calling release stops renewal, removes the slot
// and is safe to call more than once.
func (s *Slots) Hold(ctx context.Context, key string, limit int64, lease time.Duration) (release func(), taken bool) {
	member, ok := s.acquire(ctx, key, limit, lease)
	if !ok || member == "" {
		return func() {}, ok
	}
	interval := max(lease/3, 10*time.Millisecond)
	baseCtx := context.WithoutCancel(ctx)
	renewCtx, cancelRenew := context.WithCancel(baseCtx)
	done := make(chan struct{})
	go func() {
		defer close(done)
		ticker := time.NewTicker(interval)
		defer ticker.Stop()
		for {
			select {
			case <-renewCtx.Done():
				return
			case <-ticker.C:
				callCtx, cancel := context.WithTimeout(renewCtx, releaseTimeout)
				renewScript.Exec(callCtx, s.redis, []string{key}, []string{
					strconv.FormatInt(s.now().Add(lease).UnixMilli(), 10),
					member,
					strconv.FormatInt(lease.Milliseconds(), 10),
				})
				cancel()
			}
		}
	}()
	return sync.OnceFunc(func() {
		cancelRenew()
		<-done
		s.remove(baseCtx, key, member)
	}), true
}

// acquire claims one lease in Redis. ok is false when the limit is full; member is empty when
// the call failed open or had no limit, so nothing needs releasing.
func (s *Slots) acquire(ctx context.Context, key string, limit int64, lease time.Duration) (member string, ok bool) {
	if s == nil || s.redis == nil || limit <= 0 {
		return "", true
	}
	now := s.now()
	member = uuid.NewString()
	held, err := takeScript.Exec(ctx, s.redis, []string{key}, []string{
		strconv.FormatInt(now.UnixMilli(), 10),
		strconv.FormatInt(now.Add(lease).UnixMilli(), 10),
		member,
		strconv.FormatInt(limit, 10),
		strconv.FormatInt(lease.Milliseconds(), 10),
	}).AsInt64()
	if err != nil {
		return "", true
	}
	if held == 0 {
		return "", false
	}
	return member, true
}

func (s *Slots) remove(ctx context.Context, key, member string) {
	callCtx, cancel := context.WithTimeout(ctx, releaseTimeout)
	defer cancel()
	s.redis.Do(callCtx, s.redis.B().Zrem().Key(key).Member(member).Build())
}

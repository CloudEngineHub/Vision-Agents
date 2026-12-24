package policy

import (
	"container/heap"
	"math/bits"
	"slices"
	"strconv"
	"time"

	"github.com/google/uuid"
)

// maxTotalTTL is the longest life totals.lua takes for a total. Each refresh sends again the totals
// of the keys it reads, so only a stopped router's total under such a key ends at this bound.
const maxTotalTTL = 24 * time.Hour

// maxTotalMicros is the largest total totals.lua takes, fifteen digits. A larger total is sent as
// this one, since a refused total would fail the whole call, the hold fields too. The capped total
// is still far past any balance, so every reader refuses the same work.
const maxTotalMicros = 999_999_999_999_999

// share is what one hold shares under one key, and until when.
type share struct {
	micros int64
	until  time.Time
}

// totals keeps, by shared key, the sum of this router's holds' shares. It updates the sums as holds
// change, so sending a total never reads every hold. It is guarded by m.mu.
type totals struct {
	keys map[string]*keyTotal
	// of is the keys each hold has a share under. count is how many shares there are.
	of    map[uuid.UUID][]string
	count int
	// ends is when each share stops, earliest first, across every key.
	ends expiries
	// unsent is the keys whose total changed since it was last written to the shared Redis.
	unsent map[string]bool
}

// keyTotal is one key's shares and their sum. latest is a heap of their ends, latest first, so the
// total lives as long as its longest share. changed is the version of the key's last change.
type keyTotal struct {
	shares map[uuid.UUID]share
	// high and sum are the two words of the shares' sum, so no number of holds can wrap it.
	high, sum uint64
	latest    expiries
	changed   uint64
}

// add adds micros to the sum.
func (k *keyTotal) add(micros int64) {
	var carry uint64
	k.sum, carry = bits.Add64(k.sum, uint64(micros), 0)
	k.high += carry
}

// sub takes micros from the sum.
func (k *keyTotal) sub(micros int64) {
	var borrow uint64
	k.sum, borrow = bits.Sub64(k.sum, uint64(micros), 0)
	k.high -= borrow
}

// expiry is when the share of id under key stops. When a share changes, its old expiry stays in the
// heaps and is skipped when it comes up, since removing it from the middle of a heap needs a
// search.
type expiry struct {
	until time.Time
	key   string
	id    uuid.UUID
}

// expiries is a heap of expiries, earliest first, or latest first when latestFirst is set.
type expiries struct {
	items       []expiry
	latestFirst bool
}

func (h *expiries) Len() int { return len(h.items) }
func (h *expiries) Less(i, j int) bool {
	if h.latestFirst {
		return h.items[i].until.After(h.items[j].until)
	}
	return h.items[i].until.Before(h.items[j].until)
}
func (h *expiries) Swap(i, j int) { h.items[i], h.items[j] = h.items[j], h.items[i] }
func (h *expiries) Push(x any)    { h.items = append(h.items, x.(expiry)) }
func (h *expiries) Pop() any {
	last := h.items[len(h.items)-1]
	h.items = h.items[:len(h.items)-1]
	return last
}

// live reports whether e is still the share of its id under its key.
func (k *keyTotal) live(e expiry) bool {
	s, ok := k.shares[e.id]
	return ok && s.until.Equal(e.until)
}

// keep sets the shares of id to want, by key, and takes its shares under every other key away.
func (t *totals) keep(id uuid.UUID, want map[string]share, version uint64) {
	for _, key := range slices.Clone(t.of[id]) {
		if _, ok := want[key]; !ok {
			t.drop(key, id, version)
		}
	}
	for key, s := range want {
		t.put(key, id, s, version)
	}
}

// raise makes the share of id under key at least s. A hold renewed for less while the shared Redis
// checks it keeps counting at the larger amount until a flush writes the hold. A late reply must
// not leave Redis holding less than this router does.
func (t *totals) raise(key string, id uuid.UUID, s share, version uint64) {
	if k := t.keys[key]; k != nil {
		if old, ok := k.shares[id]; ok {
			s = share{micros: max(old.micros, s.micros), until: later(old.until, s.until)}
		}
	}
	t.put(key, id, s, version)
}

// put sets the share of id under key.
func (t *totals) put(key string, id uuid.UUID, s share, version uint64) {
	if t.keys == nil {
		t.keys, t.of, t.unsent = map[string]*keyTotal{}, map[uuid.UUID][]string{}, map[string]bool{}
	}
	k := t.keys[key]
	if k == nil {
		k = &keyTotal{shares: map[uuid.UUID]share{}, latest: expiries{latestFirst: true}}
		t.keys[key] = k
	}
	old, had := k.shares[id]
	if had && old.micros == s.micros && old.until.Equal(s.until) {
		return
	}
	if !had {
		t.of[id] = append(t.of[id], key)
		t.count++
	}
	k.sub(old.micros)
	k.add(s.micros)
	k.shares[id] = s
	k.changed = version
	t.unsent[key] = true
	heap.Push(&t.ends, expiry{until: s.until, key: key, id: id})
	heap.Push(&k.latest, expiry{until: s.until, key: key, id: id})
	t.compact(k)
}

// drop takes the share of id under key away.
func (t *totals) drop(key string, id uuid.UUID, version uint64) {
	k := t.keys[key]
	if k == nil {
		return
	}
	s, ok := k.shares[id]
	if !ok {
		return
	}
	k.sub(s.micros)
	delete(k.shares, id)
	k.changed = version
	t.unsent[key] = true
	t.count--
	if keys := slices.DeleteFunc(t.of[id], func(other string) bool { return other == key }); len(keys) > 0 {
		t.of[id] = keys
	} else {
		delete(t.of, id)
	}
}

// compact rebuilds a heap once it holds more stale expiries than live ones, so a hold renewed
// many times within its share never grows the heaps much past twice the shares.
func (t *totals) compact(k *keyTotal) {
	if len(k.latest.items) > 2*len(k.shares)+16 {
		k.latest.items = k.latest.items[:0]
		for id, s := range k.shares {
			k.latest.items = append(k.latest.items, expiry{until: s.until, id: id})
		}
		heap.Init(&k.latest)
	}
	if len(t.ends.items) > 2*t.count+1024 {
		t.ends.items = t.ends.items[:0]
		for key, other := range t.keys {
			for id, s := range other.shares {
				t.ends.items = append(t.ends.items, expiry{until: s.until, key: key, id: id})
			}
		}
		heap.Init(&t.ends)
	}
}

// expire takes away every share that has stopped by now, so the next total sent is lower.
func (t *totals) expire(now time.Time, version uint64) {
	for len(t.ends.items) > 0 && !t.ends.items[0].until.After(now) {
		e := heap.Pop(&t.ends).(expiry)
		if k := t.keys[e.key]; k != nil && k.live(e) {
			t.drop(e.key, e.id, version)
		}
	}
}

// value is this router's total under key in the form totals.lua takes, "<micros>:<ttl
// ms>:<version>". The total lives until the key's longest share stops, and at most maxTotalTTL. A
// total of 0 removes the router's field. A sum past maxTotalMicros is sent as maxTotalMicros.
func (t *totals) value(key string, now time.Time, version uint64) string {
	micros, ttl := int64(0), int64(1)
	if k := t.keys[key]; k != nil && (k.high > 0 || k.sum > 0) {
		for !k.live(k.latest.items[0]) {
			heap.Pop(&k.latest)
		}
		micros = maxTotalMicros
		if k.high == 0 {
			micros = int64(min(k.sum, maxTotalMicros))
		}
		ttl = max(min(k.latest.items[0].until.Sub(now), maxTotalTTL).Milliseconds(), 1)
	}
	return strconv.FormatInt(micros, 10) + ":" + strconv.FormatInt(ttl, 10) + ":" + strconv.FormatUint(version, 10)
}

// written notes that the total of version reached the shared Redis under key. If the key changed
// since, the key stays unsent. If the key has no share left, written drops it from the tracker.
func (t *totals) written(key string, version uint64) {
	k := t.keys[key]
	if k != nil && k.changed > version {
		return
	}
	delete(t.unsent, key)
	if k != nil && len(k.shares) == 0 {
		delete(t.keys, key)
	}
}

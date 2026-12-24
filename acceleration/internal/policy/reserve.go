package policy

import (
	"context"
	_ "embed"
	"errors"
	"strconv"
	"time"

	"github.com/google/uuid"

	"github.com/GetStream/Vision-Agents/acceleration/internal/config"
	"github.com/GetStream/Vision-Agents/acceleration/internal/redisscript"
	"github.com/GetStream/Vision-Agents/acceleration/internal/routing"
	"github.com/GetStream/Vision-Agents/acceleration/internal/usage"
)

//go:embed reserve.lua
var reserveSource string

// reserveLua is the script a reservation runs. totals.lua comes first, as in holdsLua.
var reserveLua = totalsSource + reserveSource

var reserveScript = redisscript.New(reserveLua)

// reserveTimeout bounds a reservation's round trip to the shared Redis. It is half of
// flushTimeout because a call waits on it before its work starts. A variable only so a timing test
// can lengthen it (export_test.go).
var reserveTimeout = flushTimeout / 2

// reasonHoldsUnchecked is the refusal of a reservation the shared Redis did not answer in time.
const reasonHoldsUnchecked = "holds_unchecked"

// errUnheld is the refusal of a reservation of an organization with no paid credit that the
// shared Redis could not check, or that came while holds went unshared. It reads as errUnshared,
// and Unheld tells it apart.
var errUnheld = &refused{kind: ErrSpendCheckUnavailable, message: errUnshared.Error(), unchecked: true, unheld: true}

// sharedCheck is one reservation of an organization with no paid credit, kept while the shared
// Redis checks it.
// It keeps the hold counted here (its amount and expiry at the start), the balance less this
// router's other holds, the hold it replaced and the flush pass in flight for the same usage id, if
// any.
// hash is the key of the organization's shared holds. total is this router's total under that key,
// the hold included.
type sharedCheck struct {
	key         string
	id          uuid.UUID
	held        *hold
	micros      int64
	expires     time.Time
	room        int64
	previous    *hold
	previousIn  *account
	previousKey string
	after       <-chan struct{}
	hash        string
	total       string
}

// checksShared reports whether a reservation of an organization with no paid credit is checked
// against every router's holds in the shared Redis. Its balance is a hard edge, so two routers
// must never both pass on the same money.
func (m *money) checksShared() bool {
	return m.settings.Holds != nil && m.settings.Mode != config.LimitsShadow
}

// turn lets one reservation of an organization at a time be checked in the shared Redis on this
// router. The script skips this router's own fields, so the room it is sent must count every hold
// this router admitted before it, and so must be read after the check before it answered.
type turn struct {
	token chan struct{}
	users int
}

// errTurnMoved is why a reservation is refused when its app joined another organization while it
// waited for its turn: the turn it holds is not that organization's.
var errTurnMoved = errors.New("policy: the app moved to another organization while its reservation waited for its turn")

// reserveInTurn waits for the organization's turn, then reserves again with what is held then.
// One reserveTimeout covers the wait and the check, so a queue of reservations never waits a
// bound each.
func (e *Enforcer) reserveInTurn(owner routing.Owner, usageID uuid.UUID, micros int64, ttl time.Duration, organization string, seen seen, now time.Time) error {
	m := &e.money
	ctx, cancel := context.WithTimeout(m.ctx, reserveTimeout)
	defer cancel()
	leave, err := m.takeTurn(ctx, organization)
	if err == nil {
		defer leave()
		err = e.reserve(owner, usageID, micros, ttl, ctx, organization)
		if !errors.Is(err, errTurnMoved) {
			return err
		}
	}
	return e.refuseChecked(organization, owner, reasonHoldsUnchecked, m.unchecked(organization, err), seen, now)
}

// takeTurn waits until no other reservation of the organization is checked in the shared Redis
// on this router, and answers the function that ends the turn.
func (m *money) takeTurn(ctx context.Context, key string) (func(), error) {
	m.mu.Lock()
	t := m.turns[key]
	if t == nil {
		if m.turns == nil {
			m.turns = map[string]*turn{}
		}
		t = &turn{token: make(chan struct{}, 1)}
		m.turns[key] = t
	}
	t.users++
	m.mu.Unlock()
	leave := func() {
		m.mu.Lock()
		defer m.mu.Unlock()
		if t.users--; t.users == 0 {
			delete(m.turns, key)
		}
	}
	select {
	case t.token <- struct{}{}:
		return func() {
			<-t.token
			leave()
		}, nil
	case <-ctx.Done():
		leave()
		return nil, ctx.Err()
	}
}

// refuseChecked answers a reservation that the shared Redis refused or could not check.
func (e *Enforcer) refuseChecked(organization string, owner routing.Owner, reason string, spend error, seen seen, now time.Time) error {
	holdsRefused.WithLabelValues(reason).Inc()
	_, spend = e.answer(organization, owner.CustomerID, nil, spend, reason, nil, seen, now)
	return spend
}

// unchecked logs, at most every logEvery per organization, why the shared Redis could not check
// a reservation, and answers the refusal.
func (m *money) unchecked(key string, err error) error {
	if m.refusals.Due(key+"\x00"+reasonHoldsUnchecked, logEvery) {
		m.enforcer.logger.Warn("could not check a reservation against the other routers' holds, so it was refused",
			append(who(key), "error", err)...)
	}
	return errUnheld
}

// startCheck notes, under m.mu, that the hold of c.id waits on the shared Redis, so no flush
// takes it meanwhile.
func (m *money) startCheck(c sharedCheck) *sharedCheck {
	if m.checking == nil {
		m.checking = map[uuid.UUID]int{}
	}
	m.checking[c.id]++
	// A Settle may change the hold while the check runs, so the script gets the amount and expiry
	// the hold has at this moment.
	c.micros, c.expires = c.held.micros, c.held.expires
	c.after = m.flushing[c.id]
	// Raise the hold in this router's total now, so a flush planned during the check never sends a
	// total without it.
	// Reserve touched the hold under the same lock just before, so m.version is higher than that of
	// any earlier pass.
	now := time.Now()
	c.hash = HoldKey(usage.SubjectRef{OrganizationID: limitsOrganization(c.key), Subject: usage.SubjectOrganization})
	m.totals.expire(now, m.version)
	// The share runs reserveTimeout past the hold, since an admitted reply can land that late and
	// ends its hold field that much later.
	// The script ignores the reply's total when a flush has already stored a newer one.
	m.totals.raise(c.hash, c.id, share{micros: c.micros, until: c.expires.Add(reserveTimeout)}, m.version)
	c.total = m.totals.value(c.hash, now, m.version)
	return &c
}

// checkShared asks the shared Redis to check the reservation. It first waits for a flush pass
// that carries the same usage id, so that pass cannot write an older amount over it. If Redis
// admits the reservation, the hold stays. If Redis refuses it or does not answer before ctx ends
// (reserveTimeout after the reservation started), the hold is given back and the reason and the
// refusal are returned.
func (m *money) checkShared(ctx context.Context, c *sharedCheck) (string, error) {
	var written bool
	var err error
	if c.after != nil {
		select {
		case <-c.after:
		case <-ctx.Done():
			err = ctx.Err()
		}
	}
	if err == nil {
		written, err = m.reserveShared(ctx, c)
	}

	m.mu.Lock()
	defer m.mu.Unlock()
	if m.checking[c.id]--; m.checking[c.id] <= 0 {
		delete(m.checking, c.id)
	}
	// The script may have written the field even when no answer came back, so the next flush
	// deletes it or writes what this router holds.
	m.mayHold(c.id, c.hash)
	if err == nil && written {
		return "", nil
	}
	m.giveBack(c)
	if err != nil {
		return reasonHoldsUnchecked, m.unchecked(c.key, err)
	}
	return reasonNoCredit, errNoBalance
}

// giveBack takes, under m.mu, a refused reservation's hold back and puts back the one it
// replaced, unless the hold was settled, released or replaced while the check ran.
func (m *money) giveBack(c *sharedCheck) {
	acct := m.accounts[c.key]
	if acct == nil || acct.holds[c.id] != c.held || c.held.settled {
		return
	}
	acct.count(c.held, -1)
	delete(acct.holds, c.id)
	if c.previous == nil {
		delete(m.holdOf, c.id)
		return
	}
	m.putBack(c.id, c.previous, c.previousIn, c.previousKey)
	m.touch(c.previousKey, c.id, time.Now())
}

// putBack counts again, under m.mu, the hold a refused reservation of id was to replace.
func (m *money) putBack(id uuid.UUID, previous *hold, in *account, key string) {
	in.holds[id] = previous
	in.count(previous, 1)
	m.holdOf[id] = key
}

// reserveShared runs reserve.lua for the hold and this router's total, and says whether the hold
// was written.
func (m *money) reserveShared(ctx context.Context, c *sharedCheck) (bool, error) {
	value := shareValue(c.micros, c.expires, time.Now())
	answered, err := reserveScript.Exec(ctx, m.settings.Holds, []string{c.hash, totalsKey(c.hash)},
		[]string{m.instance, c.id.String(), value, strconv.FormatInt(c.room, 10), c.total}).AsIntSlice()
	if err != nil {
		return false, err
	}
	if len(answered) != 2 {
		return false, errors.New("policy: the reserve script answered " + strconv.Itoa(len(answered)) + " values")
	}
	return answered[0] == 1, nil
}

package store

import (
	"context"
	"crypto/sha256"
	"database/sql/driver"
	"encoding/binary"
	"fmt"
	"sync"
	"time"

	"github.com/uptrace/bun"
)

// credentialLockNamespace separates connection credential locks from the other SHA-256 advisory
// lock families (846 for OAuth clients, 872 for provider apps, 3659 for use-case settles).
const credentialLockNamespace int32 = 839

// credentialDetachedTimeout bounds the statements that run on a context of their own because the
// caller's may already be done: a credentials write, so tokens a provider already rotated are not
// dropped by the caller's deadline, and the unlock. It is the prototype's unlock timeout
// (withConnectorConnectionLock in internal/store/connectors.go on codex/connector-support at
// cf62af0d); unverified, not measured. Each is one statement by primary key or lock key. An
// unlock that misses it closes the connection instead, and the session's end releases the
// lock.
const credentialDetachedTimeout = 2 * time.Second

// credentialRetryFirst and credentialRetryMost are the pause between two pg_try_advisory_lock attempts:
// the first pause, doubled after each miss up to the most. A miss means another router holds
// the lock, usually across a provider round trip, and the most bounds how long a waiter idles
// after the holder unlocks. Unverified, not measured.
const (
	credentialRetryFirst = 5 * time.Millisecond
	credentialRetryMost  = 100 * time.Millisecond
)

// lockConns is how many connections each lock pool (Store.locks and Store.clientLocks) keeps
// at most, so how many locks of that kind one router holds at once; one more waits for a
// connection until its context ends. A lock keeps its connection for as long as it is held, a
// refresh's provider round trip included (up to the resolver's retrieveTimeout, 30 s), and
// the statements its callback runs through the store borrow a connection of the serving pool
// (maxConns) for that one statement. On pools of their own, locks stalled at a provider can
// never take the serving pool, and a holder that asks for a serving connection never waits on
// one another holder keeps. 16 lets that many locks of each kind stall at once before another
// waits, and adds up to 32 (16 per pool) to the 40 serving connections on the shared database
// (72 total); idle ones close after 5 minutes (connect). A choice, not measured.
const lockConns = 16

// lockConnsPerCustomer is how many lock pool connections one customer's locks hold at once in
// each pool: Store.lockSlots caps credential and provider app locks together on Store.locks,
// and Store.clientLockSlots applies the same cap of 4 independently to OAuth client locks on
// Store.clientLocks. One more of that customer's waits, holding no connection, until one of
// them is given back or its own context ends. A customer decides
// how long its refreshes take: a custom connector names its own token endpoint
// (oauth2code/discovery.go), which may answer each token request just inside
// connectorHTTPTimeout (10 s, cmd/router/main.go) for as long as retrieveTimeout (30 s,
// resolver.go) lets a refresh run. Without a cap, one customer's 16 stalled refreshes would
// fill lockConns, and every other customer's locks would wait until their contexts ended. 4 of
// 16 leaves 12 to the others while one customer stalls, so it takes 4 customers to fill the
// pool, and still lets a customer refresh 4 connections at once. A choice, not measured. The
// count is kept per Store, so per router process, as the pool it divides is: another
// router's locks are on its own pool and count there.
const lockConnsPerCustomer = 4

// lockSlots counts the lock pool connections each customer's locks hold or wait for, so that
// none holds more than lockConnsPerCustomer. A customer's entry lives while one of its locks
// is held or wanted, so the map holds at most the customers locking at this moment.
type lockSlots struct {
	mu        sync.Mutex
	customers map[string]*customerLockSlots
}

type customerLockSlots struct {
	// held has one value per connection the customer's locks hold, up to its capacity,
	// lockConnsPerCustomer.
	held chan struct{}
	// callers is how many of the customer's locks hold a slot or wait for one.
	callers int
}

// take waits for one of the customer's slots until ctx ends, and returns what gives it back.
func (l *lockSlots) take(ctx context.Context, customerID string) (func(), error) {
	l.mu.Lock()
	if l.customers == nil {
		l.customers = map[string]*customerLockSlots{}
	}
	slots := l.customers[customerID]
	if slots == nil {
		slots = &customerLockSlots{held: make(chan struct{}, lockConnsPerCustomer)}
		l.customers[customerID] = slots
	}
	slots.callers++
	l.mu.Unlock()
	select {
	case slots.held <- struct{}{}:
		return func() {
			<-slots.held
			l.leave(customerID, slots)
		}, nil
	case <-ctx.Done():
		l.leave(customerID, slots)
		return nil, context.Cause(ctx)
	}
}

func (l *lockSlots) leave(customerID string, slots *customerLockSlots) {
	l.mu.Lock()
	defer l.mu.Unlock()
	slots.callers--
	if slots.callers == 0 {
		delete(l.customers, customerID)
	}
}

// withCredentialLock runs fn on one lock pool connection that holds the session-level advisory
// lock on the connection's credential state, and gives the lock and the connection back when
// fn returns.
//
// Session-level, not pg_advisory_xact_lock as connector_definition.go uses: checkpoint commits while
// the lock must stay held, and a transaction-level lock goes with the commit. "Once acquired
// at session level, an advisory lock is held until explicitly released or the session ends",
// and session-level requests "do not honor transaction semantics"
// (https://www.postgresql.org/docs/current/explicit-locking.html#ADVISORY-LOCKS). That is also
// why it lives on one dedicated connection: a lock taken on a pooled connection and not
// released would stay with whoever borrows it next. Statements fn runs on that connection
// (conn) take no second one; any other statement takes one of the serving pool.
func (s *Store) withCredentialLock(ctx context.Context, customerID, id string, fn func(bun.Conn) error) error {
	conn, unlock, err := s.acquireCredentialLock(ctx, customerID, credentialLockKey(credentialLockNamespace, customerID, id))
	if err != nil {
		return err
	}
	defer unlock()
	return fn(conn)
}

// advisoryLockKey identifies one two-integer Postgres advisory lock (objsubid = 2).
type advisoryLockKey struct {
	classID int32
	objID   int32
}

// CredentialLockKey returns the two-integer advisory lock key for a connection's credential state.
func CredentialLockKey(customerID, id string) (classID, objID int32) {
	key := credentialLockKey(credentialLockNamespace, customerID, id)
	return key.classID, key.objID
}

// OAuthClientLockKey returns the two-integer advisory lock key for a customer's OAuth client.
func OAuthClientLockKey(customerID, connectorID string) (classID, objID int32) {
	key := credentialLockKey(oauthClientLockNamespace, customerID, connectorID)
	return key.classID, key.objID
}

// acquireCredentialLock takes a customer slot before the 62-bit advisory lock so one customer
// cannot fill Store.locks. The call returns the locked connection and an unlock function.
func (s *Store) acquireCredentialLock(ctx context.Context, customerID string, key advisoryLockKey) (bun.Conn, func(), error) {
	return s.acquireAdvisoryLock(ctx, s.locks, &s.lockSlots, customerID, key, "credential lock", false)
}

func (s *Store) acquireAdvisoryLock(ctx context.Context, locks *bun.DB, slots *lockSlots, customerID string, key advisoryLockKey, label string, shared bool) (bun.Conn, func(), error) {
	leave, err := slots.take(ctx, customerID)
	if err != nil {
		return bun.Conn{}, nil, fmt.Errorf("store: wait for a customer's %s slot: %w", label, err)
	}
	locked := false
	defer func() {
		if !locked {
			leave()
		}
	}()
	conn, err := s.tryCredentialLock(ctx, locks, key, label, shared)
	if err != nil {
		return bun.Conn{}, nil, err
	}
	locked = true
	return conn, func() {
		defer leave()
		releaseCredentialLock(ctx, conn, key, shared)
	}, nil
}

// tryCredentialLock tries the lock with pg_try_advisory_lock (or pg_try_advisory_lock_shared when
// shared is true), which "will either obtain the lock immediately and return true, or return false
// without waiting"
// (https://www.postgresql.org/docs/current/functions-admin.html#FUNCTIONS-ADVISORY-LOCKS),
// and pauses between tries until it gets it or ctx is done. Nothing waits in Postgres, so a
// caller that gives up leaves no wait queued on the server, and a waiter holds no connection
// while it pauses. A blocking pg_advisory_lock could not promise that: the driver bounds
// every read by its ReadTimeout, 10s unless set (newDefaultConfig in
// github.com/uptrace/bun/driver/pgdriver v1.2.18, which store.Open does not change), or by
// ctx's deadline, and drops the socket when it passes, while the server "will detect the loss
// of the connection only at the next interaction with the socket"
// (https://www.postgresql.org/docs/current/runtime-config-connection.html#GUC-CLIENT-CONNECTION-CHECK-INTERVAL),
// so the wait would stay queued. The cost is that waiters are not served in order.
func (s *Store) tryCredentialLock(ctx context.Context, locks *bun.DB, key advisoryLockKey, label string, shared bool) (bun.Conn, error) {
	pause := credentialRetryFirst
	for {
		conn, err := locks.Conn(ctx)
		if err != nil {
			if cause := ended(ctx); cause != nil {
				return bun.Conn{}, lockWaitErr(label, cause)
			}
			return bun.Conn{}, fmt.Errorf("store: %s connection: %w", label, err)
		}
		locked, err := tryAdvisoryLock(ctx, conn, key, shared)
		if err != nil {
			if cause := ended(ctx); cause != nil {
				return bun.Conn{}, lockWaitErr(label, cause)
			}
			return bun.Conn{}, fmt.Errorf("store: acquire %s: %w", label, err)
		}
		if locked {
			return conn, nil
		}
		_ = conn.Close()
		timer := time.NewTimer(pause)
		select {
		case <-ctx.Done():
			timer.Stop()
			return bun.Conn{}, lockWaitErr(label, context.Cause(ctx))
		case <-timer.C:
		}
		pause = min(2*pause, credentialRetryMost)
	}
}

func lockWaitErr(label string, cause error) error {
	return fmt.Errorf("store: wait for %s: %w", label, cause)
}

// ended is why ctx is done, or context.DeadlineExceeded once its deadline has passed but
// before ctx says so. The driver sets a socket's deadline to ctx's (Conn.deadline in
// github.com/uptrace/bun/driver/pgdriver v1.2.18, driver.go), so a statement it cuts can fail
// before the timer that ends ctx has run, which a busy machine delays; that failure
// is ctx's deadline, not a broken connection.
func ended(ctx context.Context) error {
	if ctx.Err() != nil {
		return context.Cause(ctx)
	}
	if deadline, ok := ctx.Deadline(); ok && !time.Now().Before(deadline) {
		return context.DeadlineExceeded
	}
	return nil
}

// lockKeys wraps both parameters in parentheses because Postgres parses -2147483648::integer
// as -(2147483648::integer) and rejects that value as out of range.
const lockKeys = "(?)::integer, (?)::integer"

// tryAdvisoryLock runs pg_try_advisory_lock (or pg_try_advisory_lock_shared when shared is
// true) on conn. A statement that fails or panics may have been granted the lock with the answer
// lost, so it discards conn: closing it ends the session, which releases the lock.
func tryAdvisoryLock(ctx context.Context, conn bun.Conn, key advisoryLockKey, shared bool) (bool, error) {
	answered := false
	defer discardOnPanic(conn, &answered)
	fn := "pg_try_advisory_lock"
	if shared {
		fn = "pg_try_advisory_lock_shared"
	}
	var locked bool
	err := conn.QueryRowContext(ctx, "SELECT "+fn+"("+lockKeys+")", key.classID, key.objID).Scan(&locked)
	answered = true
	if err != nil {
		discard(conn)
	}
	return locked, err
}

// releaseCredentialLock unlocks (with pg_advisory_unlock, or pg_advisory_unlock_shared when
// shared is true) and hands the connection back to the lock pool.
// pg_advisory_unlock returns false when the lock was not held
// (https://www.postgresql.org/docs/current/functions-admin.html#FUNCTIONS-ADVISORY-LOCKS);
// that, or an unlock that fails or panics, closes the connection rather than return a session
// in a state nobody knows. Neither returns it to the pool still holding the lock, nor leaves it
// out of the pool holding it, which would keep the credential locked for every router until
// this process exits.
func releaseCredentialLock(ctx context.Context, conn bun.Conn, key advisoryLockKey, shared bool) {
	ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), credentialDetachedTimeout)
	defer cancel()
	answered := false
	defer discardOnPanic(conn, &answered)
	fn := "pg_advisory_unlock"
	if shared {
		fn = "pg_advisory_unlock_shared"
	}
	var released bool
	err := conn.QueryRowContext(ctx, "SELECT "+fn+"("+lockKeys+")", key.classID, key.objID).Scan(&released)
	answered = true
	if err != nil || !released {
		discard(conn)
		return
	}
	_ = conn.Close()
}

// discardOnPanic discards conn when the statement on it panicked, which it tells by *answered
// still being false; the panic goes on. A query hook can panic (bunotel's BeforeQuery reads the
// context), and so can the driver. It discards on a goroutine of its own: a panic inside
// database/sql's query leaves the Conn's close lock read-held (DB.queryDC in database/sql/sql.go gives it
// back on an error or when the rows close, not on a panic), and closing it then blocks for good. That goroutine is
// the only one left blocked then; any other panic closes the connection at once.
func discardOnPanic(conn bun.Conn, answered *bool) {
	if !*answered {
		go discard(conn)
	}
}

// discard closes the connection instead of returning it to the pool: database/sql drops a
// connection whose Raw callback returns driver.ErrBadConn, and Postgres ends the session.
func discard(conn bun.Conn) {
	_ = conn.Raw(func(any) error { return driver.ErrBadConn })
	_ = conn.Close()
}

// credentialLockDomain prefixes every SHA-256 lock key so these keys stay distinct from other
// hashes built over the same identifiers.
const credentialLockDomain = "accelerate:advisory-lock:v1\x00"

const (
	// advisoryLockClassBase reserves classid [0x40000000, 0x7fffffff] for SHA-256 locks so they
	// stay above record_data_change sequence locks in objsubid = 2.
	advisoryLockClassBase uint32 = 0x40000000
	advisoryLockClassMask uint32 = 0x3fffffff
)

// credentialLockKey hashes domain, namespace, and IDs locally so keys do not rely on Postgres hashes.
// Length-prefixing both IDs prevents collisions from NUL bytes or characters moving between IDs.
func credentialLockKey(namespace int32, customerID, id string) advisoryLockKey {
	buf := make([]byte, 0, len(credentialLockDomain)+4+8+len(customerID)+8+len(id))
	buf = append(buf, credentialLockDomain...)
	buf = binary.BigEndian.AppendUint32(buf, uint32(namespace))
	buf = binary.BigEndian.AppendUint64(buf, uint64(len(customerID)))
	buf = append(buf, customerID...)
	buf = binary.BigEndian.AppendUint64(buf, uint64(len(id)))
	buf = append(buf, id...)
	sum := sha256.Sum256(buf)
	return advisoryLockKey{
		classID: int32(advisoryLockClassBase | (binary.BigEndian.Uint32(sum[:4]) & advisoryLockClassMask)),
		objID:   int32(binary.BigEndian.Uint32(sum[4:8])),
	}
}

//go:build integration

package store

import (
	"context"
	"errors"
	"fmt"
	"math"
	"sync"
	"sync/atomic"
	"time"

	"github.com/uptrace/bun"

	"github.com/GetStream/Vision-Agents/acceleration/internal/connectors/core"
)

// router is another router's store: a pool of its own on the suite's database, connected
// before the test starts, so a concurrent caller contends in Postgres, not in one pool.
func (s *StoreSuite) router() *Store {
	router, err := s.openRouter()
	s.Require().NoError(err)
	s.T().Cleanup(func() { router.Close() })
	s.Require().NoError(router.Ping(s.ctx))
	return router
}

// credentialLocks counts granted or waited-for two-integer advisory locks in this database.
// The query checks pg_locks (objsubid = 2) and filters by keys when provided.
func (s *StoreSuite) credentialLocks(granted bool, keys ...advisoryLockKey) int {
	var count int
	query := `
SELECT count(*) FROM pg_locks
WHERE locktype = 'advisory' AND objsubid = 2 AND granted = ?
  AND database = (SELECT oid FROM pg_database WHERE datname = current_database())`
	args := []any{granted}
	if len(keys) > 0 {
		packed := make([]int64, len(keys))
		for i, key := range keys {
			packed[i] = int64(uint32(key.classID))<<32 | int64(uint32(key.objID))
		}
		query += ` AND ((classid::bigint << 32) | objid::bigint) IN (?)`
		args = append(args, bun.In(packed))
	}
	s.Require().NoError(s.store.GlobalDB().QueryRowContext(s.ctx, query, args...).Scan(&count))
	return count
}

// holding locks the connection's credential state from another router until the returned release is
// called, and returns once the lock is held.
func (s *StoreSuite) holding(connection ConnectorConnection) (release func()) {
	held, done, finished := make(chan struct{}), make(chan struct{}), make(chan error, 1)
	holder := s.router()
	go func() {
		finished <- holder.ConnectorConnections.WithLocked(s.ctx, connection.CustomerID, connection.ID,
			func(*ConnectorConnection, func() error) (bool, error) {
				close(held)
				<-done
				return false, nil
			})

	}()
	<-held
	return func() {
		close(done)
		s.Require().NoError(<-finished)
	}
}

func (s *StoreSuite) TestASaveAtTheStoredRevisionAdvancesIt() {
	connection := s.connection("acme-app", nil)
	expires := time.Now().UTC().Add(time.Hour).Truncate(time.Microsecond)

	connection.Revision = 2
	connection.Status = ConnectionConnected
	connection.CredentialsSealed = []byte("sealed for revision 2")
	connection.CredentialsKEKVersion = 1
	connection.ExpiresAt = &expires
	connection.AccountID = "acct-1"
	connection.GrantedScopes = []string{"read"}
	connection.Metadata = map[string]string{"instance": "https://eu.acme.example"}
	s.Require().NoError(s.store.ConnectorConnections.UpdateAtRevision(s.ctx, &connection, 1))

	stored, err := s.store.ConnectorConnections.Get(s.ctx, "acme-app", connection.ID)
	s.Require().NoError(err)
	s.Equal(2, stored.Revision)
	s.Equal(ConnectionConnected, stored.Status)
	s.Equal([]byte("sealed for revision 2"), stored.CredentialsSealed)
	s.Equal(1, stored.CredentialsKEKVersion)
	s.Require().NotNil(stored.ExpiresAt)
	s.True(expires.Equal(*stored.ExpiresAt))
	s.Equal("acct-1", stored.AccountID)
	s.Equal([]string{"read"}, stored.GrantedScopes)
	s.Equal(map[string]string{"instance": "https://eu.acme.example"}, stored.Metadata)
}

func (s *StoreSuite) TestASaveAtAStaleRevisionIsRefused() {
	connection := s.connection("acme-app", nil)
	stale := connection

	connection.Revision = 2
	connection.LastError = "the first writer"
	s.Require().NoError(s.store.ConnectorConnections.UpdateAtRevision(s.ctx, &connection, 1))

	stale.Revision = 2
	stale.LastError = "a writer that read revision 1 too"
	err := s.store.ConnectorConnections.UpdateAtRevision(s.ctx, &stale, 1)
	s.ErrorIs(err, ErrConnectorConnectionChanged)

	stored, err := s.store.ConnectorConnections.Get(s.ctx, "acme-app", connection.ID)
	s.Require().NoError(err)
	s.Equal("the first writer", stored.LastError)
}

func (s *StoreSuite) TestASaveIsNewCredentialsAtTheNextRevision() {
	connection := s.connection("acme-app", nil)

	connection.Revision = 1
	s.ErrorContains(s.store.ConnectorConnections.UpdateAtRevision(s.ctx, &connection, 1), "new credentials at revision 2")
	connection.Revision = 3
	s.ErrorContains(s.store.ConnectorConnections.UpdateAtRevision(s.ctx, &connection, 1), "new credentials at revision 2")
	s.Equal(1, s.storedConnection(connection.ID).Revision)
}

func (s *StoreSuite) TestASaveCannotPutBackCredentialsACheckpointRetired() {
	connection := s.connection("acme-app", nil)
	snapshot := connection

	// A refresh checkpoints needs_reauthorization at the same revision before it spends the
	// refresh token, and never learns what became of it.
	err := s.store.ConnectorConnections.WithLocked(s.ctx, "acme-app", connection.ID,
		func(locked *ConnectorConnection, checkpoint func() error) (bool, error) {
			locked.Status = ConnectionNeedsReauthorization
			locked.LastError = "refresh in flight"
			return false, checkpoint()
		})

	s.Require().NoError(err)

	// A save from a snapshot read before it, putting the old credentials back as connected.
	snapshot.Status = ConnectionConnected
	s.Error(s.store.ConnectorConnections.UpdateAtRevision(s.ctx, &snapshot, 1))

	stored := s.storedConnection(connection.ID)
	s.Equal(ConnectionNeedsReauthorization, stored.Status)
	s.Equal("refresh in flight", stored.LastError)
}

func (s *StoreSuite) TestALockedCallbackCannotMoveTheRevisionBack() {
	connection := s.connection("acme-app", nil)

	err := s.store.ConnectorConnections.WithLocked(s.ctx, "acme-app", connection.ID,
		func(locked *ConnectorConnection, _ func() error) (bool, error) {
			locked.Revision = 0
			return true, nil
		})

	s.ErrorContains(err, "behind")
	s.Equal(1, s.storedConnection(connection.ID).Revision)
}

func (s *StoreSuite) TestACommitAfterTheCallersDeadlineStillLands() {
	connection := s.connection("acme-app", nil)

	// The provider answers after the caller's deadline, with tokens it already rotated.
	ctx, cancel := context.WithTimeout(s.ctx, 100*time.Millisecond)
	defer cancel()
	err := s.store.ConnectorConnections.WithLocked(ctx, "acme-app", connection.ID,
		func(locked *ConnectorConnection, _ func() error) (bool, error) {
			<-ctx.Done()
			locked.Revision++
			locked.Status = ConnectionConnected
			locked.CredentialsSealed = []byte("rotated")
			locked.CredentialsKEKVersion = 1
			return true, nil
		})

	s.Require().NoError(err)

	stored := s.storedConnection(connection.ID)
	s.Equal(2, stored.Revision, "the rotation is kept")
	s.Equal(ConnectionConnected, stored.Status)
}

func (s *StoreSuite) TestAWaiterOutlastsTheDriversReadTimeout() {
	connection := s.connection("acme-app", nil)
	release := s.holding(connection)
	waiter := s.router()

	ctx, cancel := context.WithTimeout(s.ctx, 30*time.Second)
	defer cancel()
	var ran atomic.Bool
	waited := make(chan error, 1)
	go func() {
		waited <- waiter.ConnectorConnections.WithLocked(ctx, "acme-app", connection.ID,
			func(*ConnectorConnection, func() error) (bool, error) {
				ran.Store(true)
				return false, nil
			})

	}()
	// Past pgdriver's default ReadTimeout of 10s (newDefaultConfig in
	// github.com/uptrace/bun/driver/pgdriver v1.2.18), which bounds any one blocking read.
	time.Sleep(12 * time.Second)
	s.Len(waited, 0, "the waiter is still waiting, not failed")
	release()

	s.Require().NoError(<-waited, "a waiter waits as long as its own context allows")
	s.True(ran.Load())
	s.assertNothingIsHeld(waiter)
}

// storedConnection is the connection as stored now.
func (s *StoreSuite) storedConnection(id string) ConnectorConnection {
	stored, err := s.store.ConnectorConnections.Get(s.ctx, "acme-app", id)
	s.Require().NoError(err)
	return stored
}

func (s *StoreSuite) TestASaveOntoADeletedConnectionIsRefused() {
	connection := s.connection("acme-app", nil)
	s.Require().NoError(s.store.ConnectorConnections.Delete(s.ctx, "acme-app", connection.ID))

	connection.Revision = 2
	connection.CredentialsSealed = []byte("sealed after the delete")
	s.ErrorIs(s.store.ConnectorConnections.UpdateAtRevision(s.ctx, &connection, 1), ErrConnectorConnectionChanged)
}

func (s *StoreSuite) TestASaveIsOnlyItsOwnCustomers() {
	theirs := s.connection("other-app", nil)
	theirs.CustomerID = "acme-app"
	theirs.Revision = 2

	s.ErrorIs(s.store.ConnectorConnections.UpdateAtRevision(s.ctx, &theirs, 1), ErrConnectorConnectionChanged)
	_, err := s.store.ConnectorConnections.Get(s.ctx, "acme-app", theirs.ID)
	s.ErrorIs(err, ErrNoConnectorConnection)
}

func (s *StoreSuite) TestLockingAnotherCustomersConnectionFindsNone() {
	theirs := s.connection("other-app", nil)

	err := s.store.ConnectorConnections.WithLocked(s.ctx, "acme-app", theirs.ID,
		func(*ConnectorConnection, func() error) (bool, error) {
			s.Fail("the callback runs only for the customer's own connection")
			return false, nil
		})

	s.ErrorIs(err, ErrNoConnectorConnection)
}

func (s *StoreSuite) TestLockingADeletedConnectionFindsNone() {
	connection := s.connection("acme-app", nil)
	s.Require().NoError(s.store.ConnectorConnections.Delete(s.ctx, "acme-app", connection.ID))

	err := s.store.ConnectorConnections.WithLocked(s.ctx, "acme-app", connection.ID,
		func(*ConnectorConnection, func() error) (bool, error) { return true, nil })

	s.ErrorIs(err, ErrNoConnectorConnection)
}

func (s *StoreSuite) TestLockedCallbacksOnOneConnectionNeverOverlapAcrossRouters() {
	connection := s.connection("acme-app", nil)

	const routers = 8
	stores := make([]*Store, routers)
	for i := range stores {
		stores[i] = s.router()
	}
	errs := make([]error, routers)
	start := make(chan struct{})
	var active atomic.Int32
	var overlapped atomic.Bool
	var wg sync.WaitGroup
	for i, router := range stores {
		wg.Go(func() {
			<-start
			errs[i] = router.ConnectorConnections.WithLocked(s.ctx, "acme-app", connection.ID,
				func(locked *ConnectorConnection, _ func() error) (bool, error) {
					if active.Add(1) != 1 {
						overlapped.Store(true)
					}
					time.Sleep(10 * time.Millisecond)
					locked.Revision++
					locked.LastError = fmt.Sprintf("revision %d", locked.Revision)
					active.Add(-1)
					return true, nil
				})

		})
	}
	close(start)
	wg.Wait()

	for _, err := range errs {
		s.NoError(err)
	}
	s.False(overlapped.Load(), "two routers ran the callback for one connection at once")
	stored, err := s.store.ConnectorConnections.Get(s.ctx, "acme-app", connection.ID)
	s.Require().NoError(err)
	s.Equal(1+routers, stored.Revision, "every router saw the revision the one before it committed")
	s.Zero(s.credentialLocks(true, credentialLockKey(credentialLockNamespace, "acme-app", connection.ID)), "every lock is released")
}

func (s *StoreSuite) TestACheckpointIsCommittedWhileTheLockIsStillHeld() {
	connection := s.connection("acme-app", nil)
	other := s.router()

	err := s.store.ConnectorConnections.WithLocked(s.ctx, "acme-app", connection.ID,
		func(locked *ConnectorConnection, checkpoint func() error) (bool, error) {
			locked.Status = ConnectionNeedsReauthorization
			locked.LastError = "refresh in flight"
			s.Require().NoError(checkpoint())

			seen, err := other.ConnectorConnections.Get(s.ctx, "acme-app", connection.ID)
			s.Require().NoError(err)
			s.Equal(ConnectionNeedsReauthorization, seen.Status, "another router reads the checkpoint at once")
			s.Equal(1, s.credentialLocks(true, credentialLockKey(credentialLockNamespace, "acme-app", connection.ID)), "and the lock is still held")

			locked.Revision++
			locked.Status = ConnectionConnected
			locked.LastError = ""
			return true, nil
		})

	s.Require().NoError(err)

	stored, err := s.store.ConnectorConnections.Get(s.ctx, "acme-app", connection.ID)
	s.Require().NoError(err)
	s.Equal(2, stored.Revision, "the final commit follows the checkpoint's revision")
	s.Equal(ConnectionConnected, stored.Status)
}

func (s *StoreSuite) TestACallbackThatFailsCommitsNothingMore() {
	connection := s.connection("acme-app", nil)
	failed := errors.New("the callback failed")

	err := s.store.ConnectorConnections.WithLocked(s.ctx, "acme-app", connection.ID,
		func(locked *ConnectorConnection, _ func() error) (bool, error) {
			locked.Revision++
			return true, failed
		})

	s.ErrorIs(err, failed)

	stored, err := s.store.ConnectorConnections.Get(s.ctx, "acme-app", connection.ID)
	s.Require().NoError(err)
	s.Equal(1, stored.Revision)
}

func (s *StoreSuite) TestAWriteThatSkippedTheLockCannotBeOverwrittenByTheLockedCallback() {
	connection := s.connection("acme-app", nil)

	err := s.store.ConnectorConnections.WithLocked(s.ctx, "acme-app", connection.ID,
		func(locked *ConnectorConnection, _ func() error) (bool, error) {

			_, err := s.store.GlobalDB().ExecContext(s.ctx,
				"UPDATE connector_connections SET revision = 2 WHERE id = ?", connection.ID)
			s.Require().NoError(err)
			locked.Revision++
			return true, nil
		})

	s.ErrorIs(err, ErrConnectorConnectionChanged)
}

// math.MinInt32 keys need SQL parentheses on both halves because Postgres parses -2147483648::integer
// as -(2147483648::integer) and rejects that value as out of range.
func (s *StoreSuite) TestALockKeyWithMinInt32ObjIDIsLockedAndUnlocked() {
	router := s.router()
	keys := []advisoryLockKey{
		{classID: int32(advisoryLockClassBase), objID: math.MinInt32},
		{classID: math.MinInt32, objID: math.MinInt32},
	}
	for _, key := range keys {
		for _, shared := range []bool{false, true} {
			conn, err := router.locks.Conn(s.ctx)
			s.Require().NoError(err)
			locked, err := tryAdvisoryLock(s.ctx, conn, key, shared)
			s.Require().NoError(err)
			s.Require().True(locked)
			s.Equal(1, s.credentialLocks(true, key), "pg_locks shows MinInt32 key at objsubid 2")
			releaseCredentialLock(s.ctx, conn, key, shared)
			s.Zero(s.credentialLocks(true, key), "the MinInt32 lock is released")
			s.Equal(1, router.locks.Stats().OpenConnections, "the unlock returned the connection to the pool")
			s.Zero(router.locks.Stats().InUse)
		}
	}
}

func (s *StoreSuite) TestTwoTenantsThatCollidedIn32BitsLockIndependently() {
	first := s.connection("tenant-0", nil)
	second := s.connection("tenant-1", nil)
	const idA, idB = "conn-13586", "conn-18767"
	_, err := s.store.GlobalDB().ExecContext(s.ctx, "UPDATE connector_connections SET id = ? WHERE id = ?", idA, first.ID)
	s.Require().NoError(err)
	_, err = s.store.GlobalDB().ExecContext(s.ctx, "UPDATE connector_connections SET id = ? WHERE id = ?", idB, second.ID)
	s.Require().NoError(err)
	first.ID, second.ID = idA, idB
	release := s.holding(first)
	defer release()

	ctx, cancel := context.WithTimeout(s.ctx, time.Second)
	defer cancel()
	keyA := credentialLockKey(credentialLockNamespace, first.CustomerID, first.ID)
	keyB := credentialLockKey(credentialLockNamespace, second.CustomerID, second.ID)
	err = s.router().ConnectorConnections.WithLocked(ctx, second.CustomerID, second.ID,
		func(*ConnectorConnection, func() error) (bool, error) {
			s.Equal(2, s.credentialLocks(true, keyA, keyB), "both 62-bit locks are held at once")
			return false, nil
		})
	s.Require().NoError(err)
}

func (s *StoreSuite) TestTwoIntegerCredentialLocksStayApartFromChangeFeedAndSingleBigintLocks() {
	var seqLast int64
	var seqCalled bool
	s.Require().NoError(s.store.GlobalDB().QueryRowContext(s.ctx,
		"SELECT last_value, is_called FROM data_changes_seq_seq").Scan(&seqLast, &seqCalled))
	s.T().Cleanup(func() {
		_, err := s.store.GlobalDB().ExecContext(context.WithoutCancel(s.ctx),
			"SELECT setval('data_changes_seq_seq', ?, ?)", seqLast, seqCalled)
		s.Require().NoError(err)
	})
	setSeq := func(val int64) {
		_, err := s.store.GlobalDB().ExecContext(s.ctx, "SELECT setval('data_changes_seq_seq', ?, true)", val)
		s.Require().NoError(err)
	}
	setSeq(100)

	router := s.router()
	credKey := credentialLockKey(credentialLockNamespace, "acme-app", "conn-watermark")
	conn, err := router.locks.Conn(s.ctx)
	s.Require().NoError(err)
	locked, err := tryAdvisoryLock(s.ctx, conn, credKey, false)
	s.Require().NoError(err)
	s.Require().True(locked)
	defer releaseCredentialLock(s.ctx, conn, credKey, false)

	// Hold an objsubid = 2 lock with classid = -1 (0xffffffff >= advisoryLockClassBase) so
	// dropping the classid::bigint < advisoryLockClassBase filter returns -1.
	auxConn, err := router.GlobalDB().Conn(s.ctx)
	s.Require().NoError(err)
	defer func() { _ = auxConn.Close() }()
	holdAdvisory := func(classID, objID int32) func() {
		_, err := auxConn.ExecContext(s.ctx, "SELECT pg_advisory_lock((?)::integer, (?)::integer)", classID, objID)
		s.Require().NoError(err)
		return sync.OnceFunc(func() {
			_, _ = auxConn.ExecContext(context.WithoutCancel(s.ctx),
				"SELECT pg_advisory_unlock((?)::integer, (?)::integer)", classID, objID)
		})
	}
	defer holdAdvisory(-1, -1)()

	watermark, err := s.store.changeWatermark(s.ctx)
	s.Require().NoError(err)
	s.Equal(int64(100), watermark, "changeWatermark ignores credential locks and high-classid locks")

	// Check the exact classid::bigint < advisoryLockClassBase boundary with a matching sequence value.
	setSeq(4611686018427387914)
	releaseBase := holdAdvisory(int32(advisoryLockClassBase), 1)
	defer releaseBase()
	watermark, err = s.store.changeWatermark(s.ctx)
	s.Require().NoError(err)
	s.Equal(int64(4611686018427387914), watermark, "changeWatermark excludes classid equal to advisoryLockClassBase")

	releaseBelow := holdAdvisory(int32(advisoryLockClassBase-1), 5)
	defer releaseBelow()
	watermark, err = s.store.changeWatermark(s.ctx)
	s.Require().NoError(err)
	s.Equal(int64(4611686014132420613), watermark, "changeWatermark includes classid one below advisoryLockClassBase")

	releaseBelow()
	releaseBase()
	setSeq(100)

	// Hold a low-classid objsubid = 2 lock like record_data_change takes.
	defer holdAdvisory(0, 42)()
	watermark, err = s.store.changeWatermark(s.ctx)
	s.Require().NoError(err)
	s.Equal(int64(42), watermark, "changeWatermark still honors low-classid objsubid 2 locks")

	// Hold an objsubid = 1 lock with the exact (classid, objid) bit pattern of OAuthClientLockKey
	// and a single-bigint SHA-256 lock; neither blocks or appears under objsubid = 2.
	oauthKey := credentialLockKey(oauthClientLockNamespace, "acme-app", "slack")
	packedOAuth := int64(uint32(oauthKey.classID))<<32 | int64(uint32(oauthKey.objID))
	_, err = auxConn.ExecContext(s.ctx, "SELECT pg_advisory_lock((?)::bigint)", packedOAuth)
	s.Require().NoError(err)
	defer func() {
		_, _ = auxConn.ExecContext(s.ctx, "SELECT pg_advisory_unlock((?)::bigint)", packedOAuth)
	}()
	tx, err := auxConn.BeginTx(s.ctx, nil)
	s.Require().NoError(err)
	defer func() { _ = tx.Rollback() }()
	_, err = tx.ExecContext(s.ctx, "SELECT pg_advisory_xact_lock((?)::bigint)", AdvisoryLockKey(0, "acme-app", "slack"))
	s.Require().NoError(err)

	s.Zero(s.credentialLocks(true, oauthKey), "objsubid 1 locks do not appear under objsubid 2")
	shortCtx, cancel := context.WithTimeout(s.ctx, time.Second)
	defer cancel()
	s.Require().NoError(s.router().ConnectorOAuthClients.WithOAuthClientLock(shortCtx, "acme-app", "slack", func() error { return nil }),
		"objsubid 1 locks do not block WithOAuthClientLock")
	s.Require().NoError(s.router().withCredentialLock(shortCtx, "acme-app", "slack", func(bun.Conn) error { return nil }),
		"objsubid 1 locks do not block withCredentialLock")
}

func (s *StoreSuite) TestAnotherConnectionsLockDoesNotWait() {
	held := s.connection("acme-app", nil)
	free := s.connection("acme-app", nil)
	release := s.holding(held)
	defer release()

	ctx, cancel := context.WithTimeout(s.ctx, 2*time.Second)
	defer cancel()
	err := s.store.ConnectorConnections.WithLocked(ctx, "acme-app", free.ID,
		func(*ConnectorConnection, func() error) (bool, error) { return false, nil })

	s.NoError(err)
}

func (s *StoreSuite) TestAWaiterPastItsDeadlineReturnsAndLeavesNoLockOrConnection() {
	connection := s.connection("acme-app", nil)
	release := s.holding(connection)
	waiter := s.router()

	ctx, cancel := context.WithTimeout(s.ctx, 200*time.Millisecond)
	defer cancel()
	began := time.Now()
	err := waiter.ConnectorConnections.WithLocked(ctx, "acme-app", connection.ID,
		func(*ConnectorConnection, func() error) (bool, error) {
			s.Fail("a waiter that gave up never runs the callback")
			return false, nil
		})

	s.ErrorIs(err, context.DeadlineExceeded)
	s.ErrorContains(err, "wait for credential lock")
	s.Less(time.Since(began), time.Second, "the waiter returns at its deadline, not when the lock frees")
	s.assertTheWaitEnded(waiter)
	release()
	s.assertNothingIsHeld(waiter)
}

func (s *StoreSuite) TestAWaiterThatIsCanceledReturnsAndLeavesNoLockOrConnection() {
	connection := s.connection("acme-app", nil)
	release := s.holding(connection)
	waiter := s.router()

	// No deadline: a plain cancel, which the driver does not see while a query runs.
	ctx, cancel := context.WithCancel(s.ctx)
	time.AfterFunc(200*time.Millisecond, cancel)
	err := waiter.ConnectorConnections.WithLocked(ctx, "acme-app", connection.ID,
		func(*ConnectorConnection, func() error) (bool, error) {
			s.Fail("a waiter that gave up never runs the callback")
			return false, nil
		})

	s.ErrorIs(err, context.Canceled)
	s.assertTheWaitEnded(waiter)
	release()
	s.assertNothingIsHeld(waiter)

	err = waiter.ConnectorConnections.WithLocked(s.ctx, "acme-app", connection.ID,
		func(*ConnectorConnection, func() error) (bool, error) { return false, nil })

	s.NoError(err, "the waiter's router locks the connection again once it is free")
}

// assertTheWaitEnded checks that a waiter that gave up is no longer queued for the lock in
// Postgres and gave its connection up, while the holder still holds it.
func (s *StoreSuite) assertTheWaitEnded(waiter *Store) {
	s.Eventually(func() bool { return s.credentialLocks(false) == 0 }, 2*time.Second, 10*time.Millisecond,
		"the server stops waiting for the lock on behalf of a caller that gave up")
	s.Equal(1, s.credentialLocks(true), "the holder keeps the lock")
	s.Eventually(func() bool { return waiter.locks.Stats().InUse == 0 }, 2*time.Second, 10*time.Millisecond,
		"the waiter's connection goes back")
}

// assertNothingIsHeld checks that once the holder is done no credential lock is left, so an
// abandoned wait did not end up holding the lock it was canceled out of.
func (s *StoreSuite) assertNothingIsHeld(waiter *Store) {
	s.Eventually(func() bool { return s.credentialLocks(true) == 0 && s.credentialLocks(false) == 0 },
		2*time.Second, 10*time.Millisecond, "no credential lock is left behind")
	s.Zero(waiter.locks.Stats().InUse)
	s.Zero(waiter.lockSlots.callersOf("acme-app"), "the waiter gave its customer's lock slot back")
}

func (s *StoreSuite) TestCredentialLocksHeldAtOnceFillTheirOwnPoolAndLeaveTheServingOneFree() {
	router := s.router()
	release := make(chan struct{})
	unblock := sync.OnceFunc(func() { close(release) })
	defer unblock()
	var inside atomic.Int32
	finished := make(chan error, maxConns)
	// As many lockers as the serving pool has connections, each reading through the store
	// inside its lock, as the resolver does: holding their locks on the serving pool, they
	// would take all of it and wait for one more. Spread over 10 customers, 4 each, so no
	// customer's cap (lockConnsPerCustomer) holds one back.
	for i := range maxConns {
		customerID := fmt.Sprintf("acme-app-%d", i%10)
		connection := s.connection(customerID, nil)
		go func() {
			finished <- router.ConnectorConnections.WithLocked(s.ctx, customerID, connection.ID,
				func(locked *ConnectorConnection, _ func() error) (bool, error) {
					if _, err := router.ConnectorConnections.Get(s.ctx, customerID, locked.ID); err != nil {
						return false, err
					}
					inside.Add(1)
					<-release
					return false, nil
				})
		}()
	}
	// The lock pool's size, written out so a change to it is a change to this test too.
	const heldAtOnce = 16
	s.Require().Eventually(func() bool {
		return inside.Load() == heldAtOnce && router.locks.Stats().WaitCount == maxConns-heldAtOnce
	}, 5*time.Second, 10*time.Millisecond, "16 locks are held and the lockers past them wait for a lock connection")
	s.Equal(heldAtOnce, s.credentialLocks(true))

	ctx, cancel := context.WithTimeout(s.ctx, 2*time.Second)
	defer cancel()
	_, _, err := router.Server(ctx)
	s.Require().NoError(err, "a query outside the locks gets a serving connection while every lock connection is held")

	unblock()
	for range maxConns {
		s.Require().NoError(<-finished)
	}
	s.Equal(int32(maxConns), inside.Load(), "every locker past the pool waited its turn and ran")
	s.Zero(router.locks.Stats().InUse)
}

func (s *StoreSuite) TestClosingTheStoreClosesItsLockPool() {
	router, err := s.openRouter()
	s.Require().NoError(err)
	connection := s.connection("acme-app", nil)
	s.Require().NoError(router.ConnectorConnections.WithLocked(s.ctx, "acme-app", connection.ID,
		func(*ConnectorConnection, func() error) (bool, error) { return false, nil }))
	s.Require().Equal(1, router.locks.Stats().OpenConnections, "the lock's connection stays open in the lock pool")
	s.Require().NoError(router.ConnectorOAuthClients.WithOAuthClientLock(s.ctx, "acme-app", "github", func() error { return nil }))
	s.Require().Equal(1, router.clientLocks.Stats().OpenConnections, "the OAuth client lock's connection stays open in clientLocks")

	s.Require().NoError(router.Close())

	s.Zero(router.locks.Stats().OpenConnections)
	s.Zero(router.clientLocks.Stats().OpenConnections)
}

func (s *StoreSuite) TestAProviderAppLockIsHeldOnTheLockPool() {
	router := s.router()
	var locks, serving int
	s.Require().NoError(router.ConnectorConfigTokens.WithProviderAppLock(s.ctx, "acme-app", "slack", func() error {
		locks, serving = router.locks.Stats().InUse, router.GlobalDB().Stats().InUse
		return nil
	}))
	s.Equal(1, locks, "the provider app lock keeps a lock pool connection")
	s.Zero(serving, "and no serving one")
}

// callersOf is how many of the customer's locks hold a lock slot or wait for one.
func (l *lockSlots) callersOf(customerID string) int {
	l.mu.Lock()
	defer l.mu.Unlock()
	if slots := l.customers[customerID]; slots != nil {
		return slots.callers
	}
	return 0
}

// customersLocking is how many customers have an entry in the lock slot map.
func (l *lockSlots) customersLocking() int {
	l.mu.Lock()
	defer l.mu.Unlock()
	return len(l.customers)
}

// parked starts n locks of the customer's own connections on router, each stalled inside
// until release is called, as a refresh stalls at a token endpoint the customer runs. inside
// counts the ones that got in; release returns once every one has.
func (s *StoreSuite) parked(router *Store, customerID string, n int) (inside *atomic.Int32, release func()) {
	inside = new(atomic.Int32)
	stalled := make(chan struct{})
	finished := make(chan error, n)
	for range n {
		connection := s.connection(customerID, nil)
		go func() {
			finished <- router.ConnectorConnections.WithLocked(s.ctx, customerID, connection.ID,
				func(*ConnectorConnection, func() error) (bool, error) {
					inside.Add(1)
					<-stalled
					return false, nil
				})
		}()
	}
	return inside, sync.OnceFunc(func() {
		close(stalled)
		for range n {
			s.Require().NoError(<-finished)
		}
	})
}

func (s *StoreSuite) TestOneCustomersStalledLocksLeaveTheLockPoolToOtherCustomers() {
	router := s.router()
	// As many of one customer's locks as the lock pool has connections, all stalled.
	inside, release := s.parked(router, "evil-app", lockConns)
	defer release()
	// One customer's cap, written out so a change to it is a change to this test too.
	const perCustomer = 4
	s.Require().Eventually(func() bool {
		return inside.Load() == perCustomer && router.lockSlots.callersOf("evil-app") == lockConns
	}, 5*time.Second, 10*time.Millisecond, "4 of the customer's locks are held and the rest wait for a slot")
	s.Equal(perCustomer, router.locks.Stats().InUse, "a lock waiting for its customer's slot holds no connection")

	ctx, cancel := context.WithTimeout(s.ctx, 3*time.Second)
	defer cancel()
	other := s.connection("other-app", nil)
	ran := 0
	s.Require().NoError(router.ConnectorConnections.WithLocked(ctx, "other-app", other.ID,
		func(*ConnectorConnection, func() error) (bool, error) { ran++; return false, nil }))
	s.Require().NoError(router.ConnectorConfigTokens.WithProviderAppLock(ctx, "other-app", "slack",
		func() error { ran++; return nil }))
	s.Equal(2, ran, "another customer's credential and provider app locks run")

	short, stop := context.WithTimeout(s.ctx, 200*time.Millisecond)
	defer stop()
	err := router.ConnectorConfigTokens.WithProviderAppLock(short, "evil-app", "slack", func() error {
		s.Fail("a provider app lock past its customer's cap waits for a slot")
		return nil
	})
	s.ErrorIs(err, context.DeadlineExceeded, "a provider app lock counts against the same cap and gives up with its context")

	release()
	s.Equal(int32(lockConns), inside.Load(), "every one of the customer's locks ran in its turn")
	s.Zero(router.lockSlots.callersOf("evil-app"))
	s.Zero(router.locks.Stats().InUse)
}

func (s *StoreSuite) TestACustomersLockSlotIsGivenBackHoweverItsLockEnds() {
	router := s.router()
	connection := s.connection("acme-app", nil)

	s.Panics(func() {
		_ = router.ConnectorConnections.WithLocked(s.ctx, "acme-app", connection.ID,
			func(*ConnectorConnection, func() error) (bool, error) { panic("callback") })
	})
	s.Zero(router.lockSlots.callersOf("acme-app"), "a callback that panics gives its slot back")

	inside, release := s.parked(router, "acme-app", lockConnsPerCustomer)
	s.Require().Eventually(func() bool { return inside.Load() == lockConnsPerCustomer }, 5*time.Second, 10*time.Millisecond)
	ctx, cancel := context.WithTimeout(s.ctx, 100*time.Millisecond)
	defer cancel()
	err := router.ConnectorConnections.WithLocked(ctx, "acme-app", connection.ID,
		func(*ConnectorConnection, func() error) (bool, error) { return false, nil })
	s.ErrorIs(err, context.DeadlineExceeded)
	s.ErrorContains(err, "credential lock slot")
	release()
	s.Zero(router.lockSlots.callersOf("acme-app"), "a lock that gave up waiting for a slot leaves none counted")
	s.Zero(router.lockSlots.customersLocking(), "a customer whose locks all ended leaves no entry in the map")

	closed, err := s.openRouter()
	s.Require().NoError(err)
	s.Require().NoError(closed.Close())
	err = closed.ConnectorConnections.WithLocked(s.ctx, "acme-app", connection.ID,
		func(*ConnectorConnection, func() error) (bool, error) { return false, nil })
	s.ErrorContains(err, "credential lock connection")
	s.Zero(closed.lockSlots.callersOf("acme-app"), "a lock that got no connection gives its slot back")
}

// panicsOnValue is a context whose Value panics once armed, as a driver or query hook that
// reads a context value can: the seam for a panic inside the lock's own statements.
type panicsOnValue struct {
	context.Context
	armed *atomic.Bool
}

func (c panicsOnValue) Value(key any) any {
	if c.armed.Load() {
		panic("context value")
	}
	return c.Context.Value(key)
}

func (s *StoreSuite) TestACustomersLockSlotIsGivenBackWhenTheLockStatementPanics() {
	router := s.router()
	connection := s.connection("acme-app", nil)
	// One lock taken and given back first leaves an idle lock pool connection, so the panic
	// comes in the lock statement, not in opening a connection.
	s.Require().NoError(router.ConnectorConnections.WithLocked(s.ctx, "acme-app", connection.ID,
		func(*ConnectorConnection, func() error) (bool, error) { return false, nil }))
	armed := new(atomic.Bool)
	armed.Store(true)

	s.Panics(func() {
		_ = router.ConnectorConnections.WithLocked(panicsOnValue{s.ctx, armed}, "acme-app", connection.ID,
			func(*ConnectorConnection, func() error) (bool, error) {
				s.Fail("a lock that panicked never runs the callback")
				return false, nil
			})
	})
	s.Zero(router.lockSlots.callersOf("acme-app"), "a panic while taking the lock gives the slot back")
	s.Zero(router.lockSlots.customersLocking())
	s.assertThePanickedConnectionIsGone(router)
}

func (s *StoreSuite) TestACustomersLockSlotIsGivenBackWhenTheUnlockStatementPanics() {
	router := s.router()
	connection := s.connection("acme-app", nil)
	armed := new(atomic.Bool)

	s.Panics(func() {
		_ = router.ConnectorConnections.WithLocked(panicsOnValue{s.ctx, armed}, "acme-app", connection.ID,
			func(*ConnectorConnection, func() error) (bool, error) {
				armed.Store(true)
				return false, nil
			})
	})
	s.Zero(router.lockSlots.callersOf("acme-app"), "a panic while unlocking gives the slot back")
	s.Zero(router.lockSlots.customersLocking())
	s.assertThePanickedConnectionIsGone(router)
}

// panicsOnDeadline is a context whose Deadline panics once armed. pgdriver reads it
// (Conn.deadline) inside database/sql's query, after the Conn's close lock is taken, so the
// panic is the one discardOnPanic closes on a goroutine of its own.
type panicsOnDeadline struct {
	context.Context
	armed *atomic.Bool
}

func (c panicsOnDeadline) Deadline() (time.Time, bool) {
	if c.armed.Load() {
		panic("context deadline")
	}
	return c.Context.Deadline()
}

func (s *StoreSuite) TestADriverPanicInTheLockStatementReachesTheCallerWhoseSlotIsGivenBack() {
	router := s.router()
	connection := s.connection("acme-app", nil)
	// An idle lock pool connection first, so the panic comes in the lock statement.
	s.Require().NoError(router.ConnectorConnections.WithLocked(s.ctx, "acme-app", connection.ID,
		func(*ConnectorConnection, func() error) (bool, error) { return false, nil }))
	armed := new(atomic.Bool)
	armed.Store(true)
	panicked := make(chan any, 1)
	go func() {
		defer func() { panicked <- recover() }()
		_ = router.ConnectorConnections.WithLocked(panicsOnDeadline{s.ctx, armed}, "acme-app", connection.ID,
			func(*ConnectorConnection, func() error) (bool, error) { return false, nil })
	}()
	select {
	case p := <-panicked:
		s.Equal("context deadline", p, "the driver's panic reaches the caller")
	case <-time.After(5 * time.Second):
		s.FailNow("a panic inside database/sql's query leaves the caller blocked closing its connection")
	}
	s.Zero(router.lockSlots.callersOf("acme-app"), "a panic inside the driver gives the slot back")
}

// assertThePanickedConnectionIsGone checks that the lock pool connection a lock or unlock
// statement panicked on is closed, so no session is left holding the credential lock, which
// would keep the connection locked for every router, and the lock pool has its connection back.
func (s *StoreSuite) assertThePanickedConnectionIsGone(router *Store) {
	s.Eventually(func() bool { return s.credentialLocks(true) == 0 }, 2*time.Second, 10*time.Millisecond,
		"no session is left holding the credential lock")
	s.Eventually(func() bool { return router.locks.Stats().OpenConnections == 0 }, 2*time.Second, 10*time.Millisecond,
		"the connection is closed, not kept out of the pool or returned to it")
}

// deadlinePassedUnsaid is a context whose deadline has passed but which does not say so yet:
// a context.WithDeadline whose timer has not run, as on a busy machine.
type deadlinePassedUnsaid struct{ context.Context }

func (deadlinePassedUnsaid) Deadline() (time.Time, bool) {
	return time.Now().Add(-time.Millisecond), true
}

func (s *StoreSuite) TestALockCutByItsDeadlineBeforeTheContextSaysSoFailsWithTheDeadline() {
	connection := s.connection("acme-app", nil)
	locked := func(router *Store) error {
		return router.ConnectorConnections.WithLocked(deadlinePassedUnsaid{s.ctx}, "acme-app", connection.ID,
			func(*ConnectorConnection, func() error) (bool, error) {
				s.Fail("a lock past its deadline never runs the callback")
				return false, nil
			})
	}

	warm := s.router()
	s.Require().NoError(warm.ConnectorConnections.WithLocked(s.ctx, "acme-app", connection.ID,
		func(*ConnectorConnection, func() error) (bool, error) { return false, nil }))
	s.Require().Equal(1, warm.locks.Stats().Idle, "the next lock reuses this connection")
	s.ErrorIs(locked(warm), context.DeadlineExceeded, "a pg_try_advisory_lock cut by the deadline")
	s.assertNothingIsHeld(warm)
}

func (s *StoreSuite) TestFourOAuthClientLocksAcquiringCredentialLocksDoNotDeadlock() {
	router := s.router()
	ready := make(chan struct{}, lockConnsPerCustomer)
	release := make(chan struct{})
	done := make(chan error, lockConnsPerCustomer)
	for i := range lockConnsPerCustomer {
		conn := s.connection("acme-app", nil)
		connector := "conn-" + string(rune('a'+i))
		go func() {
			done <- router.ConnectorOAuthClients.WithOAuthClientLock(s.ctx, "acme-app", connector, func() error {
				ready <- struct{}{}
				<-release
				return router.ConnectorConnections.WithLocked(s.ctx, "acme-app", conn.ID,
					func(*ConnectorConnection, func() error) (bool, error) { return false, nil })
			})
		}()
	}
	for range lockConnsPerCustomer {
		select {
		case <-ready:
		case <-time.After(5 * time.Second):
			s.FailNow("four OAuth client locks did not enter concurrently")
		}
	}
	s.Equal(lockConnsPerCustomer, router.clientLocks.Stats().InUse)
	s.Zero(router.locks.Stats().InUse)
	close(release)
	for range lockConnsPerCustomer {
		select {
		case err := <-done:
			s.Require().NoError(err)
		case <-time.After(5 * time.Second):
			s.FailNow("OAuth client locks deadlocked acquiring credential locks")
		}
	}
	s.Zero(router.clientLockSlots.callersOf("acme-app"))
	s.Zero(router.lockSlots.callersOf("acme-app"))
	s.Zero(router.clientLocks.Stats().InUse)
	s.Zero(router.locks.Stats().InUse)
}

func (s *StoreSuite) TestOAuthClientLockRequiresCustomerAndConnector() {
	s.ErrorIs(s.store.ConnectorOAuthClients.WithOAuthClientLock(s.ctx, "", "github", func() error { return nil }), errNoOAuthClientKey)
	s.ErrorIs(s.store.ConnectorOAuthClients.WithOAuthClientLock(s.ctx, "acme-app", "", func() error { return nil }), errNoOAuthClientKey)
	s.ErrorIs(s.store.ConnectorOAuthClients.WithOAuthClientSharedLock(s.ctx, "", "github", func() error { return nil }), errNoOAuthClientKey)
	s.ErrorIs(s.store.ConnectorOAuthClients.WithOAuthClientSharedLock(s.ctx, "acme-app", "", func() error { return nil }), errNoOAuthClientKey)
	_, err := s.store.ConnectorOAuthClients.Get(s.ctx, "", "github")
	s.ErrorIs(err, errNoOAuthClientKey)
	s.ErrorIs(s.store.ConnectorOAuthClients.Delete(s.ctx, "acme-app", "", core.ClientCustomer), errNoOAuthClientKey)
}

func (s *StoreSuite) TestOpenShardsCapsBothLockPoolsToMaxLockConns() {
	router, err := OpenShards(Options{DSN: s.dsn, ShardDSN: s.shardDSN, MaxLockConns: 2})
	s.Require().NoError(err)
	defer func() { s.NoError(router.Close()) }()

	s.Equal(2, router.locks.Stats().MaxOpenConnections)
	s.Equal(2, router.clientLocks.Stats().MaxOpenConnections)
}

const (
	oauthClientLockWaitMsg = "wait for oauth client lock"
	oauthClientLockConnMsg = "oauth client lock connection"
)

func (s *StoreSuite) TestOAuthClientLockErrorsNameOAuthClientLock() {
	router := s.router()
	c1, err := router.clientLocks.DB.Conn(s.ctx)
	s.Require().NoError(err)
	c2, err := router.clientLocks.DB.Conn(s.ctx)
	s.Require().NoError(err)
	s.Require().NoError(c1.Close())
	s.Require().NoError(c2.Close())
	held, release := make(chan struct{}), make(chan struct{})
	var releaseOnce sync.Once
	unblock := func() { releaseOnce.Do(func() { close(release) }) }
	defer unblock()
	done := make(chan error, 1)
	go func() {
		done <- router.ConnectorOAuthClients.WithOAuthClientLock(s.ctx, "acme-app", "github", func() error {
			close(held)
			<-release
			return nil
		})
	}()
	select {
	case <-held:
	case <-time.After(5 * time.Second):
		s.FailNow("holder did not acquire OAuth client lock")
	}
	ctx, cancel := context.WithTimeout(s.ctx, 300*time.Millisecond)
	defer cancel()
	err = router.ConnectorOAuthClients.WithOAuthClientLock(ctx, "acme-app", "github", func() error { return nil })
	unblock()
	select {
	case holdErr := <-done:
		s.Require().NoError(holdErr)
	case <-time.After(5 * time.Second):
		s.FailNow("holder did not exit after release")
	}
	s.ErrorIs(err, context.DeadlineExceeded)
	s.ErrorContains(err, oauthClientLockWaitMsg)

	closed, err := s.openRouter()
	s.Require().NoError(err)
	s.Require().NoError(closed.Close())
	err = closed.ConnectorOAuthClients.WithOAuthClientLock(s.ctx, "acme-app", "github", func() error { return nil })
	s.ErrorContains(err, oauthClientLockConnMsg)
}

func (s *StoreSuite) TestOAuthClientLockEndedContextAtConnReturnsLockWaitError() {
	router, err := OpenShards(Options{DSN: s.dsn, ShardDSN: s.shardDSN, MaxLockConns: 1})
	s.Require().NoError(err)
	defer func() { s.NoError(router.Close()) }()

	// An un-warmed pool fails locks.Conn(ctx) before dialing when the deadline has already passed.
	err = router.ConnectorOAuthClients.WithOAuthClientLock(deadlinePassedUnsaid{s.ctx}, "acme-app", "github", func() error {
		s.Fail("an expired context never acquires the OAuth client lock")
		return nil
	})
	s.ErrorIs(err, context.DeadlineExceeded)
	s.ErrorContains(err, oauthClientLockWaitMsg)
	s.NotContains(err.Error(), oauthClientLockConnMsg)

	// Hold the pool's single connection so locks.Conn(ctx) blocks until canceled.
	held, err := router.clientLocks.DB.Conn(s.ctx)
	s.Require().NoError(err)
	defer func() { _ = held.Close() }()

	cause := errors.New("caller gone")
	ctx, cancel := context.WithCancelCause(s.ctx)
	defer cancel(nil)
	done := make(chan error, 1)
	go func() {
		done <- router.ConnectorOAuthClients.WithOAuthClientLock(ctx, "acme-app", "github", func() error {
			s.Fail("a canceled context never acquires the OAuth client lock")
			return nil
		})
	}()
	s.Require().Eventually(func() bool {
		return router.clientLocks.Stats().WaitCount == 1
	}, 5*time.Second, time.Millisecond)
	cancel(cause)

	select {
	case err = <-done:
	case <-time.After(5 * time.Second):
		s.FailNow("WithOAuthClientLock did not exit after cancel")
	}
	s.ErrorIs(err, cause)
	s.ErrorContains(err, oauthClientLockWaitMsg)
	s.NotContains(err.Error(), oauthClientLockConnMsg)
	s.Zero(router.clientLockSlots.callersOf("acme-app"))

	shortCtx, stop := context.WithTimeout(s.ctx, 20*time.Millisecond)
	defer stop()
	err = router.ConnectorOAuthClients.WithOAuthClientLock(shortCtx, "acme-app", "github", func() error {
		s.Fail("a timed-out context never acquires the OAuth client lock")
		return nil
	})
	s.ErrorIs(err, context.DeadlineExceeded)
	s.ErrorContains(err, oauthClientLockWaitMsg)
	s.NotContains(err.Error(), oauthClientLockConnMsg)
	s.Zero(router.clientLockSlots.callersOf("acme-app"))
}

func (s *StoreSuite) TestOAuthClientSharedLocksRunConcurrently() {
	router := s.router()
	entered := make(chan struct{}, 2)
	release := make(chan struct{})
	var releaseOnce sync.Once
	unblock := func() { releaseOnce.Do(func() { close(release) }) }
	defer unblock()

	ctx, cancel := context.WithTimeout(s.ctx, 10*time.Second)
	defer cancel()
	done := make(chan error, 2)
	for range 2 {
		go func() {
			done <- router.ConnectorOAuthClients.WithOAuthClientSharedLock(ctx, "acme-app", "github", func() error {
				entered <- struct{}{}
				<-release
				return nil
			})
		}()
	}
	for range 2 {
		select {
		case <-entered:
		case <-time.After(5 * time.Second):
			s.FailNow("concurrent shared OAuth client locks blocked each other")
		}
	}
	s.Equal(2, router.clientLocks.Stats().InUse)
	s.Equal(2, s.credentialLocks(true, credentialLockKey(oauthClientLockNamespace, "acme-app", "github")),
		"both shared OAuth client locks are held under oauthClientLockNamespace")
	credCtx, credCancel := context.WithTimeout(ctx, time.Second)
	defer credCancel()
	s.Require().NoError(s.router().withCredentialLock(credCtx, "acme-app", "github", func(bun.Conn) error { return nil }),
		"an OAuth client lock does not block the credential lock for the same ids")
	unblock()
	for range 2 {
		s.Require().NoError(<-done)
	}
	s.Equal(2, router.clientLocks.Stats().OpenConnections, "pg_advisory_unlock_shared returns connections to clientLocks")
	s.Zero(router.clientLocks.Stats().InUse)
	s.Zero(router.clientLockSlots.callersOf("acme-app"))
	s.Require().NoError(router.ConnectorOAuthClients.WithOAuthClientLock(ctx, "acme-app", "github", func() error { return nil }))
}

func (s *StoreSuite) holdOAuthClientLock(router *Store, shared bool, connector string) func() {
	held, release, done := make(chan struct{}), make(chan struct{}), make(chan error, 1)
	fn := router.ConnectorOAuthClients.WithOAuthClientLock
	if shared {
		fn = router.ConnectorOAuthClients.WithOAuthClientSharedLock
	}
	go func() {
		done <- fn(s.ctx, "acme-app", connector, func() error {
			close(held)
			<-release
			return nil
		})
	}()
	select {
	case <-held:
	case <-time.After(5 * time.Second):
		s.FailNow("holder did not acquire OAuth client lock")
	}
	var releaseOnce sync.Once
	return func() {
		releaseOnce.Do(func() {
			close(release)
			select {
			case err := <-done:
				s.Require().NoError(err)
			case <-time.After(5 * time.Second):
				s.FailNow("holder did not exit after release")
			}
		})
	}
}

func (s *StoreSuite) TestOAuthClientSharedAndExclusiveLocksBlockEachOther() {
	router := s.router()
	waiter := s.router()

	// Exclusive lock blocks while a shared lock is held, then succeeds after release.
	releaseShared := s.holdOAuthClientLock(router, true, "github")
	defer releaseShared()
	ctx1, cancel1 := context.WithTimeout(s.ctx, 200*time.Millisecond)
	defer cancel1()
	err := waiter.ConnectorOAuthClients.WithOAuthClientLock(ctx1, "acme-app", "github", func() error {
		s.Fail("exclusive lock ran while shared lock was held")
		return nil
	})
	s.ErrorIs(err, context.DeadlineExceeded)
	s.ErrorContains(err, oauthClientLockWaitMsg)
	releaseShared()
	s.Require().NoError(waiter.ConnectorOAuthClients.WithOAuthClientLock(s.ctx, "acme-app", "github", func() error { return nil }))

	// Shared lock blocks while an exclusive lock is held, then succeeds after release.
	releaseExclusive := s.holdOAuthClientLock(router, false, "github")
	defer releaseExclusive()
	s.Equal(1, s.credentialLocks(true, credentialLockKey(oauthClientLockNamespace, "acme-app", "github")),
		"exclusive OAuth client lock is held under oauthClientLockNamespace")
	ctx2, cancel2 := context.WithTimeout(s.ctx, 200*time.Millisecond)
	defer cancel2()
	err = waiter.ConnectorOAuthClients.WithOAuthClientSharedLock(ctx2, "acme-app", "github", func() error {
		s.Fail("shared lock ran while exclusive lock was held")
		return nil
	})
	s.ErrorIs(err, context.DeadlineExceeded)
	s.ErrorContains(err, oauthClientLockWaitMsg)
	releaseExclusive()
	s.Require().NoError(waiter.ConnectorOAuthClients.WithOAuthClientSharedLock(s.ctx, "acme-app", "github", func() error { return nil }))
}

func (s *StoreSuite) TestOAuthClientSharedLockErrorsNameOAuthClientLock() {
	router := s.router()
	release := s.holdOAuthClientLock(router, false, "github")
	defer release()
	waiter := s.router()

	ctx, cancel := context.WithTimeout(s.ctx, 200*time.Millisecond)
	defer cancel()
	err := waiter.ConnectorOAuthClients.WithOAuthClientSharedLock(ctx, "acme-app", "github", func() error { return nil })
	release()
	s.ErrorIs(err, context.DeadlineExceeded)
	s.ErrorContains(err, oauthClientLockWaitMsg)

	closed, err := s.openRouter()
	s.Require().NoError(err)
	s.Require().NoError(closed.Close())
	err = closed.ConnectorOAuthClients.WithOAuthClientSharedLock(s.ctx, "acme-app", "github", func() error { return nil })
	s.ErrorContains(err, oauthClientLockConnMsg)
}

// A locked write that names a new client stores it in the same statement as the credentials, with
// the time it was recorded.
func (s *StoreSuite) TestALockedWriteStoresTheClientItNames() {
	connection := s.connection("acme-app", nil)
	client := ConnectorConnectionClient{Registration: core.ClientCustomer, ClientID: "the-apps-client"}

	s.Require().NoError(s.store.ConnectorConnections.WithLocked(s.ctx, connection.CustomerID, connection.ID,
		func(locked *ConnectorConnection, _ func() error) (bool, error) {
			locked.Status = ConnectionConnected
			locked.Client.Registration, locked.Client.ClientID = client.Registration, client.ClientID
			return true, nil
		}))

	stored, err := s.store.ConnectorConnections.Get(s.ctx, connection.CustomerID, connection.ID)
	s.Require().NoError(err)
	s.Equal(ConnectionConnected, stored.Status)
	s.Equal(client.Registration, stored.Client.Registration)
	s.Equal(client.ClientID, stored.Client.ClientID)
	s.WithinDuration(time.Now(), stored.Client.UpdatedAt, time.Minute)
}

// A client committed at a checkpoint is not written again by the final commit, so it keeps the
// time of the write that recorded it.
func (s *StoreSuite) TestAClientCommittedAtACheckpointKeepsItsTime() {
	connection := s.connection("acme-app", nil)
	var recorded time.Time

	s.Require().NoError(s.store.ConnectorConnections.WithLocked(s.ctx, connection.CustomerID, connection.ID,
		func(locked *ConnectorConnection, checkpoint func() error) (bool, error) {
			locked.Client.Registration, locked.Client.ClientID = core.ClientCustomer, "the-apps-client"
			if err := checkpoint(); err != nil {
				return false, err
			}
			recorded = locked.Client.UpdatedAt
			locked.Status = ConnectionConnected
			return true, nil
		}))

	stored, err := s.store.ConnectorConnections.Get(s.ctx, connection.CustomerID, connection.ID)
	s.Require().NoError(err)
	s.Equal(ConnectionConnected, stored.Status)
	s.Require().False(recorded.IsZero())
	s.True(recorded.Equal(stored.Client.UpdatedAt), "recorded %s, stored %s", recorded, stored.Client.UpdatedAt)
}

// A locked write that leaves the client as it loaded it does not write the client columns, so a
// client another writer recorded meanwhile stays.
func (s *StoreSuite) TestALockedWriteThatKeepsTheClientLeavesTheOneWrittenMeanwhile() {
	connection := s.connection("acme-app", nil)
	meanwhile := ConnectorConnectionClient{Registration: core.ClientCustomer, ClientID: "recorded-meanwhile"}

	s.Require().NoError(s.store.ConnectorConnections.WithLocked(s.ctx, connection.CustomerID, connection.ID,
		func(locked *ConnectorConnection, _ func() error) (bool, error) {
			s.Require().NoError(s.router().ConnectorConnections.SetClient(s.ctx, connection.CustomerID, connection.ID, meanwhile))
			locked.Status = ConnectionConnected
			return true, nil
		}))

	stored, err := s.store.ConnectorConnections.Get(s.ctx, connection.CustomerID, connection.ID)
	s.Require().NoError(err)
	s.Equal(ConnectionConnected, stored.Status)
	s.Equal(meanwhile.Registration, stored.Client.Registration)
	s.Equal(meanwhile.ClientID, stored.Client.ClientID)
}

package store

import (
	"cmp"
	"context"
	"database/sql"
	"errors"
	"fmt"
	"slices"
	"strings"
	"time"

	"github.com/uptrace/bun"
	"github.com/uptrace/bun/dialect/pgdialect"

	"github.com/GetStream/Vision-Agents/acceleration/internal/stack"
)

// SessionHeartbeat is when the router running a session last said it still runs it.
type SessionHeartbeat struct {
	bun.BaseModel `bun:"table:session_heartbeats"`

	CustomerID string    `bun:"customer_id,pk"`
	SessionID  string    `bun:"session_id,pk"`
	HeldAt     time.Time `bun:"held_at,notnull"`
}

// SessionHeartbeats are the beats of the sessions routers run, kept apart from agent_sessions:
// every update of a session's row is shipped to the index and recorded for a data move, which a
// beat every few minutes for every running session is not worth.
type SessionHeartbeats struct {
	store *Store
}

// Beat says the sessions named still run as of at, in one statement. at is the router's clock,
// the one a session's row is written with and its age is read on.
func (r *SessionHeartbeats) Beat(ctx context.Context, sessions []SessionKey, at time.Time) error {
	if len(sessions) == 0 {
		return nil
	}
	// Why: two routers can hold the same sessions for a moment (a session handed over), and two
	// upserts locking the same rows in different orders deadlock; in one order they queue.
	sorted := slices.Clone(sessions)
	slices.SortFunc(sorted, func(a, b SessionKey) int {
		return cmp.Or(strings.Compare(a.CustomerID, b.CustomerID), strings.Compare(a.ID, b.ID))
	})
	customers, ids := make([]string, len(sorted)), make([]string, len(sorted))
	for i, session := range sorted {
		customers[i], ids[i] = session.CustomerID, session.ID
	}
	_, err := r.store.shard.NewRaw(`INSERT INTO session_heartbeats (customer_id, session_id, held_at)
		SELECT customer_id, session_id, ? FROM unnest(?::text[], ?::text[]) AS beat(customer_id, session_id)
		ON CONFLICT (customer_id, session_id) DO UPDATE SET held_at = EXCLUDED.held_at`,
		at.UTC(), pgdialect.Array(customers), pgdialect.Array(ids)).Exec(ctx)
	if err != nil {
		return stack.Wrap(fmt.Errorf("store: beat sessions: %w", err))
	}
	return nil
}

// HeldAt is when a session was last said to run, false when it never was or its beat was pruned.
func (r *SessionHeartbeats) HeldAt(ctx context.Context, customerID, id string) (time.Time, bool, error) {
	var beat SessionHeartbeat
	err := r.store.shard.NewSelect().Model(&beat).
		Where("customer_id = ?", customerID).
		Where("session_id = ?", id).
		Scan(ctx)
	if errors.Is(err, sql.ErrNoRows) {
		return time.Time{}, false, nil
	}
	if err != nil {
		return time.Time{}, false, stack.Wrap(fmt.Errorf("store: read a session's beat: %w", err))
	}
	return beat.HeldAt, true, nil
}

// Prune deletes the beats older than before, and says how many.
func (r *SessionHeartbeats) Prune(ctx context.Context, before time.Time) (int64, error) {
	// The rows are locked in byte order of their keys, the order Beat sorts them in, so a prune and a beat on the same
	// rows queue rather than deadlock.
	result, err := r.store.shard.NewRaw(`DELETE FROM session_heartbeats WHERE (customer_id, session_id) IN (
		SELECT customer_id, session_id FROM session_heartbeats WHERE held_at < ?
		ORDER BY customer_id COLLATE "C", session_id COLLATE "C" FOR UPDATE)`, before.UTC()).Exec(ctx)
	if err != nil {
		return 0, stack.Wrap(fmt.Errorf("store: prune session beats: %w", err))
	}
	pruned, err := result.RowsAffected()
	if err != nil {
		return 0, stack.Wrap(fmt.Errorf("store: prune session beats: %w", err))
	}
	return pruned, nil
}

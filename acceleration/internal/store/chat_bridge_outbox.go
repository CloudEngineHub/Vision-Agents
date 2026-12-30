package store

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"sync/atomic"
	"time"

	"github.com/uptrace/bun"

	"github.com/GetStream/Vision-Agents/acceleration/internal/stack"
)

// chatBridgeOutboxKeep is how long a done event's key is kept: as long as Chat's retries of it
// are answered DUPLICATE (chatBridgeDeliveryKeptFor), which outlasts any retry of its task.
const chatBridgeOutboxKeep = chatBridgeDeliveryKeptFor

// chatBridgeUnreadyFor is how long an event whose task has not run yet holds its channel back.
// The tasks behind it retry after 5 minutes (chatbridgetasks.DeliverHandler's floor), so a lost
// head is sent by the first of them that runs after this.
// Why: a task lost from the queue (a Redis failover, a publish that failed after the event was
// added and could not be removed) would otherwise stop its channel for good.
const chatBridgeUnreadyFor = time.Minute

// chatBridgeLease is how long a drain holds the event it sends (lease_until). Why: it is longer
// than a chatbridge:deliver task may run (5 minutes), so a live drain never loses it, and a router
// that died in the middle of a send holds its channel back for no longer than this.
const chatBridgeLease = 6 * time.Minute

// ChatBridgeGiveUpAfter is how long after an event arrived that any task's try of it is the last.
// The event is then dropped and announced to staff. Why: only an event's own task counts its tries,
// so an event behind a failing head could stay queued after Chat was told ACCEPTED. 50 minutes is
// longer than Chat's 30 minutes of retries and shorter than the 60 minutes a task retries (12
// retries, 5 minutes apart), so the task of a later event is still retrying when the events ahead
// of it are given up.
const ChatBridgeGiveUpAfter = 50 * time.Minute

// ChatBridgeBusyWait is how long a drain that found its channel's head leased by another drain
// waits before it tries again.
const ChatBridgeBusyWait = 5 * time.Second

// chatBridgeOutboxPrunedEvery is how often done events past chatBridgeOutboxKeep are deleted.
const chatBridgeOutboxPrunedEvery = time.Minute

// ChatBridgeEvent is one ChatBridge event of a thread channel, waiting for or done with its
// send (ChatBridgeOutbox).
type ChatBridgeEvent struct {
	bun.BaseModel `bun:"table:chat_bridge_outbox,alias:cbo"`

	// Key is the delivery's app and idempotency key, as DeliveriesSeen records it.
	Key       string `bun:"key,pk"`
	ChannelID string `bun:"channel_id,notnull"`
	// OccurredAt is when Chat wrote the event, which a channel's events are sent in the order of.
	OccurredAt time.Time `bun:"occurred_at,notnull"`
	// Seq is the order events arrived in, which orders the events Chat wrote in one millisecond.
	Seq         int64  `bun:"seq,autoincrement"`
	StreamAppPK int64  `bun:"stream_app_pk,notnull"`
	Request     []byte `bun:"request"`
	// Ready is set once the event's task ran, after the hold.
	Ready bool `bun:"ready,notnull"`
	// Attempts counts the tries of the event by its own task, or by any drain once its task is
	// taken as lost (not ready past chatBridgeUnreadyFor), so other tasks' drains do not use up
	// its tries.
	Attempts   int       `bun:"attempts,notnull"`
	LeaseUntil time.Time `bun:"lease_until,nullzero"`
	ReceivedAt time.Time `bun:"received_at,nullzero,notnull,default:current_timestamp"`
	DoneAt     time.Time `bun:"done_at,nullzero"`

	// due is set on the head Drain reads: ready, or unready past chatBridgeUnreadyFor.
	Due bool `bun:"due,scanonly"`
	// Expired is set on the head Drain reads when the event arrived more than ChatBridgeGiveUpAfter
	// ago, so this try is its last.
	Expired bool `bun:"expired,scanonly"`
	// Counted is set by Drain when this try counts in Attempts.
	Counted bool `bun:"-"`
}

// ChatBridgeOutbox orders each thread channel's ChatBridge events: Deliver adds an event as it
// accepts it, its task marks it ready after a hold, and Drain sends a channel's events in the
// order Chat wrote them, one router at a time.
type ChatBridgeOutbox struct {
	store  *Store
	pruned atomic.Int64
}

// Add records an event as it is accepted, not ready. An event already added is left as it is.
func (r *ChatBridgeOutbox) Add(ctx context.Context, event *ChatBridgeEvent) error {
	event.Ready = false
	if _, err := r.store.global.NewInsert().Model(event).On("CONFLICT (key) DO NOTHING").Exec(ctx); err != nil {
		return stack.Wrap(fmt.Errorf("store: add chat bridge event: %w", err))
	}
	return nil
}

// Remove drops an event not done, whose task could not be queued, so Chat's retry adds it again.
func (r *ChatBridgeOutbox) Remove(ctx context.Context, key string) error {
	_, err := r.store.global.NewDelete().Model((*ChatBridgeEvent)(nil)).Where("key = ? AND done_at IS NULL", key).Exec(ctx)
	if err != nil {
		return stack.Wrap(fmt.Errorf("store: remove chat bridge event: %w", err))
	}
	return nil
}

// Ready marks an event ready, adding it first if it is missing, as for a task queued before the
// outbox. A done event stays done.
func (r *ChatBridgeOutbox) Ready(ctx context.Context, event *ChatBridgeEvent) error {
	event.Ready = true
	_, err := r.store.global.NewInsert().Model(event).On("CONFLICT (key) DO UPDATE").Set("ready = true").Exec(ctx)
	if err != nil {
		return stack.Wrap(fmt.Errorf("store: ready chat bridge event: %w", err))
	}
	return nil
}

// Drain hands the channel's events not done to send, one at a time, in the order Chat wrote
// them, and marks each done once send returns nil. own is the key of the event whose task drains.
//
// Each event is leased (lease_until) in a short transaction that only takes the channel's
// advisory lock, checks no event of the channel is leased and leases the head. send runs with no
// transaction and no connection held, so a drain never needs two connections at once.
//
// Drain stops at the first send that fails and returns its error, with the lease ended. It also
// stops when another drain holds the channel, or when the head's task has not run yet. In those two
// cases again is how long to wait before draining the channel again (ChatBridgeBusyWait, or until
// the head is taken as lost, chatBridgeUnreadyFor). again is 0 when nothing is left to send now.
// A chatbridge:deliver task waits at least 5 minutes before its retry all the same
// (chatbridgetasks.DeliverHandler).
func (r *ChatBridgeOutbox) Drain(ctx context.Context, channelID, own string, send func(context.Context, ChatBridgeEvent) error) (again time.Duration, err error) {
	if err := r.prune(ctx); err != nil {
		return 0, err
	}
	for {
		head, again, err := r.lease(ctx, channelID, own)
		if err != nil || head == nil {
			return again, err
		}
		if sendErr := send(ctx, *head); sendErr != nil {
			_, err := r.store.global.NewUpdate().Model((*ChatBridgeEvent)(nil)).Set("lease_until = NULL").
				Where("key = ? AND lease_until = ?", head.Key, head.LeaseUntil).Exec(context.WithoutCancel(ctx))
			return 0, errors.Join(sendErr, err)
		}
		// Why: a send that outlived its lease (a stalled router) can find the event leased and sent by
		// another drain since. The update matches this drain's own lease only.
		_, err = r.store.global.NewUpdate().Model((*ChatBridgeEvent)(nil)).Set("done_at = now(), request = NULL, lease_until = NULL").
			Where("key = ? AND lease_until = ?", head.Key, head.LeaseUntil).Exec(context.WithoutCancel(ctx))
		if err != nil {
			return 0, stack.Wrap(fmt.Errorf("store: mark chat bridge event done: %w", err))
		}
	}
}

// lease leases the channel's head for one send and counts the try (ChatBridgeEvent.Attempts). It
// returns nil and how long to wait when another drain holds the channel or the head is not due,
// and nil and 0 when no event is left.
func (r *ChatBridgeOutbox) lease(ctx context.Context, channelID, own string) (*ChatBridgeEvent, time.Duration, error) {
	var head ChatBridgeEvent
	var again time.Duration
	leased := false
	err := r.store.global.RunInTx(ctx, nil, func(ctx context.Context, tx bun.Tx) error {
		// Why: two drains of one channel, on two routers, must not both find no lease and lease two
		// events. The lock lasts only this transaction, which runs no call to anyone but Postgres.
		if _, err := tx.ExecContext(ctx, "SELECT pg_advisory_xact_lock(hashtextextended(?, 0))", "chat_bridge_outbox:"+channelID); err != nil {
			return err
		}
		var busy bool
		if err := tx.QueryRowContext(ctx, "SELECT EXISTS (SELECT 1 FROM chat_bridge_outbox WHERE channel_id = ? AND done_at IS NULL AND lease_until > now())",
			channelID).Scan(&busy); err != nil {
			return err
		}
		if busy {
			again = ChatBridgeBusyWait
			return nil
		}
		err := tx.NewSelect().Model(&head).
			ColumnExpr("cbo.*").
			ColumnExpr("(cbo.ready OR cbo.received_at < now() - ?::interval) AS due", chatBridgeUnreadyFor.String()).
			ColumnExpr("(cbo.received_at < now() - ?::interval) AS expired", ChatBridgeGiveUpAfter.String()).
			Where("cbo.channel_id = ? AND cbo.done_at IS NULL", channelID).
			OrderExpr("cbo.occurred_at, cbo.seq").Limit(1).Scan(ctx)
		if errors.Is(err, sql.ErrNoRows) {
			return nil
		}
		if err != nil {
			return err
		}
		if !head.Due {
			again = chatBridgeUnreadyFor
			return nil
		}
		head.Counted = head.Key == own || !head.Ready
		counted := 0
		if head.Counted {
			counted = 1
		}
		leased = true
		return tx.NewUpdate().Model((*ChatBridgeEvent)(nil)).
			Set("lease_until = now() + ?::interval", chatBridgeLease.String()).Set("attempts = attempts + ?", counted).
			Where("key = ?", head.Key).Returning("attempts, lease_until").Scan(ctx, &head.Attempts, &head.LeaseUntil)
	})
	if err != nil {
		return nil, 0, stack.Wrap(fmt.Errorf("store: lease chat bridge event: %w", err))
	}
	if !leased {
		return nil, again, nil
	}
	return &head, 0, nil
}

// prune deletes the events past chatBridgeOutboxKeep, at most once every
// chatBridgeOutboxPrunedEvery: done ones by when they were done, and ones never done by when they
// were received, so the staff text of an event no drain ever sent is not kept for good.
func (r *ChatBridgeOutbox) prune(ctx context.Context) error {
	now := time.Now().UTC()
	if last := r.pruned.Load(); now.UnixNano()-last < int64(chatBridgeOutboxPrunedEvery) || !r.pruned.CompareAndSwap(last, now.UnixNano()) {
		return nil
	}
	if _, err := r.store.deleteInBatches(ctx, r.store.global, "chat_bridge_outbox",
		"done_at < ? OR (done_at IS NULL AND received_at < ?)", now.Add(-chatBridgeOutboxKeep), now.Add(-chatBridgeOutboxKeep)); err != nil {
		return stack.Wrap(fmt.Errorf("store: prune chat bridge events: %w", err))
	}
	return nil
}

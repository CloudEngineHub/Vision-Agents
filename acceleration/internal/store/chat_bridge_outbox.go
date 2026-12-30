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
// Why: a task lost from the queue (a Redis failover, a publish that failed after the event was
// added and could not be removed) would otherwise stop its channel for good.
const chatBridgeUnreadyFor = time.Minute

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
	Ready      bool      `bun:"ready,notnull"`
	Attempts   int       `bun:"attempts,notnull"`
	ReceivedAt time.Time `bun:"received_at,nullzero,notnull,default:current_timestamp"`
	DoneAt     time.Time `bun:"done_at,nullzero"`

	// due is set on the head Drain reads: ready, or unready past chatBridgeUnreadyFor.
	Due bool `bun:"due,scanonly"`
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

// Drain hands the channel's events not done to send, in the order Chat wrote them, and marks
// each done once send returns nil. It stops at an event whose task has not run yet, which drains
// the channel when it does, and at the first send that fails, whose attempt it counts and whose
// error it returns. locked is false, and nothing is sent, while another drain of the channel
// holds it.
func (r *ChatBridgeOutbox) Drain(ctx context.Context, channelID string, send func(context.Context, ChatBridgeEvent) error) (locked bool, err error) {
	if err := r.prune(ctx); err != nil {
		return false, err
	}
	tx, err := r.store.global.BeginTx(ctx, nil)
	if err != nil {
		return false, stack.Wrap(fmt.Errorf("store: drain chat bridge events: %w", err))
	}
	defer tx.Rollback() //nolint:errcheck // the transaction only holds the lock; ending it frees it
	if err := tx.QueryRowContext(ctx, "SELECT pg_try_advisory_xact_lock(hashtextextended(?, 0))", "chat_bridge_outbox:"+channelID).Scan(&locked); err != nil {
		return false, stack.Wrap(fmt.Errorf("store: lock chat bridge channel: %w", err))
	}
	if !locked {
		return false, nil
	}
	for {
		var head ChatBridgeEvent
		err := r.store.global.NewSelect().Model(&head).
			ColumnExpr("cbo.*").
			ColumnExpr("(cbo.ready OR cbo.received_at < now() - ?::interval) AS due", chatBridgeUnreadyFor.String()).
			Where("cbo.channel_id = ? AND cbo.done_at IS NULL", channelID).
			OrderExpr("cbo.occurred_at, cbo.seq").Limit(1).Scan(ctx)
		if errors.Is(err, sql.ErrNoRows) {
			return true, nil
		}
		if err != nil {
			return true, stack.Wrap(fmt.Errorf("store: read chat bridge event: %w", err))
		}
		if !head.Due {
			return true, nil
		}
		if sendErr := send(ctx, head); sendErr != nil {
			_, err := r.store.global.NewUpdate().Model((*ChatBridgeEvent)(nil)).Set("attempts = attempts + 1").
				Where("key = ?", head.Key).Exec(context.WithoutCancel(ctx))
			return true, errors.Join(sendErr, err)
		}
		_, err = r.store.global.NewUpdate().Model((*ChatBridgeEvent)(nil)).Set("done_at = now(), request = NULL").
			Where("key = ?", head.Key).Exec(context.WithoutCancel(ctx))
		if err != nil {
			return true, stack.Wrap(fmt.Errorf("store: mark chat bridge event done: %w", err))
		}
	}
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

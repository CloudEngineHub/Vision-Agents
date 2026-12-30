package store

import (
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"errors"
	"fmt"
	"time"

	"github.com/uptrace/bun"

	"github.com/GetStream/Vision-Agents/acceleration/internal/stack"
)

// ChannelThread links one external thread, such as a Slack thread, to the thread channel the
// channel bridge writes it into.
type ChannelThread struct {
	bun.BaseModel `bun:"table:channel_threads,alias:ct"`

	// ChannelID is the thread channel's id in the agent channel type.
	ChannelID      string `bun:"channel_id,pk"`
	CustomerID     string `bun:"customer_id,notnull"`
	ConnectorID    string `bun:"connector_id,notnull"`
	ProviderUnitID string `bun:"provider_unit_id,notnull"`
	ThreadKey      string `bun:"thread_key,notnull"`
	// ConnectionID is the app-owned connection replies are sent with.
	ConnectionID string `bun:"connection_id,notnull"`
	// ThreadParts are the thread key's named parts, which a reply names as {thread.<name>}.
	ThreadParts map[string]string `bun:"thread_parts,type:jsonb,notnull"`
	// StreamAppPK is the Stream app the thread channel is in; zero, stored as NULL, is the
	// deployment's own.
	StreamAppPK int64 `bun:"stream_app_pk,nullzero"`
	// ChatPerson is the author id of the one person a chat thread is with, while its latest
	// message says the chat is no group; empty for any other thread (SetChatPerson).
	ChatPerson string `bun:"chat_person,notnull"`
	// Starter is the person who started the thread's chat, by the contact map address the
	// episode their message opens has; empty until recorded (SetStarter).
	Starter       string    `bun:"starter,notnull"`
	LastInboundAt time.Time `bun:"last_inbound_at,notnull"`
	// ClosedAt is when Chat froze or deleted the thread channel, zero while it is open
	// (SetClosed).
	ClosedAt time.Time `bun:"closed_at,nullzero"`
	// BridgeSentAt is when, in Chat, the newest staff message sent to the external thread was
	// written, zero before the first (SetBridgeSent).
	BridgeSentAt time.Time `bun:"bridge_sent_at,nullzero"`
	CreatedAt    time.Time `bun:"created_at,notnull"`
	// Notices are the states the channel bridge last announced in the thread channel, one bit
	// each, and NoticeSeq how many announcements it made (SetNotices).
	Notices   int16 `bun:"notices,notnull"`
	NoticeSeq int64 `bun:"notice_seq,notnull"`
}

// Validate refuses a link a reply could not be sent back on.
func (t *ChannelThread) Validate() error {
	return validate("channel thread").
		required("channel_id", t.ChannelID).
		required("customer_id", t.CustomerID).
		required("connector_id", t.ConnectorID).
		required("thread_key", t.ThreadKey).
		required("connection_id", t.ConnectionID).
		done()
}

// ErrNoChannelThread says no external thread is linked to a thread channel: the channel is a
// plain Stream Chat conversation, which the channel bridge sends nothing from.
var ErrNoChannelThread = errors.New("store: no external thread is linked to this channel")

// ChannelThreads are the external threads linked to thread channels, in the shared database.
type ChannelThreads struct {
	store *Store
}

// Link returns the thread channel of the external thread thread names, linking it to
// thread.ChannelID when the thread has none yet. created is whether it did. An existing link
// keeps its channel, pin, chat person and starter, takes thread's connection, which the latest
// message names, and records the message as the last inbound one. Two first messages of one
// thread at once link one channel: the unique index on the thread decides which.
func (r *ChannelThreads) Link(ctx context.Context, thread *ChannelThread) (created bool, err error) {
	if err := thread.Validate(); err != nil {
		return false, stack.Wrap(err)
	}
	proposed := thread.ChannelID
	now := time.Now().UTC().Truncate(time.Microsecond)
	thread.LastInboundAt, thread.CreatedAt = now, now
	thread.ThreadParts = orEmptyMap(thread.ThreadParts)
	_, err = r.store.global.NewInsert().Model(thread).
		On("CONFLICT (customer_id, connector_id, provider_unit_id, thread_key) DO UPDATE").
		Set("connection_id = EXCLUDED.connection_id").
		Set("last_inbound_at = EXCLUDED.last_inbound_at").
		Returning("*").
		Exec(ctx)
	if err != nil {
		return false, stack.Wrap(fmt.Errorf("store: link channel thread: %w", err))
	}
	return thread.ChannelID == proposed, nil
}

// ChannelThreadKey names an external thread of a customer: the connector, the provider unit
// and the thread key.
type ChannelThreadKey struct {
	ConnectorID, ProviderUnitID, ThreadKey string
}

// MarkInbound records a message on each of a customer's external threads as the thread's last
// inbound one, as Link does, in one statement. It links nothing: a thread with no channel stays
// without one.
func (r *ChannelThreads) MarkInbound(ctx context.Context, customerID string, threads []ChannelThreadKey) error {
	tuples := make([][]string, len(threads))
	for i, thread := range threads {
		tuples[i] = []string{thread.ConnectorID, thread.ProviderUnitID, thread.ThreadKey}
	}
	_, err := r.store.global.NewUpdate().Model((*ChannelThread)(nil)).
		Set("last_inbound_at = ?", time.Now().UTC().Truncate(time.Microsecond)).
		Where("customer_id = ? AND (connector_id, provider_unit_id, thread_key) IN (?)", customerID, bun.In(tuples)).
		Exec(ctx)
	if err != nil {
		return stack.Wrap(fmt.Errorf("store: mark channel thread inbound: %w", err))
	}
	return nil
}

// Get returns the external thread linked to a thread channel, or ErrNoChannelThread.
func (r *ChannelThreads) Get(ctx context.Context, channelID string) (ChannelThread, error) {
	if channelID == "" {
		return ChannelThread{}, stack.Wrap(errors.New("store: a channel id is required"))
	}
	var thread ChannelThread
	err := r.store.global.NewSelect().Model(&thread).Where("ct.channel_id = ?", channelID).Scan(ctx)
	if errors.Is(err, sql.ErrNoRows) {
		return ChannelThread{}, stack.Wrap(fmt.Errorf("%w: %s", ErrNoChannelThread, channelID))
	}
	if err != nil {
		return ChannelThread{}, stack.Wrap(fmt.Errorf("store: channel thread: %w", err))
	}
	return thread, nil
}

// GetByKey returns a customer's external thread by its connector, provider unit and thread key,
// or ErrNoChannelThread.
func (r *ChannelThreads) GetByKey(ctx context.Context, customerID string, key ChannelThreadKey) (ChannelThread, error) {
	var thread ChannelThread
	err := r.store.global.NewSelect().Model(&thread).
		Where("ct.customer_id = ? AND ct.connector_id = ? AND ct.provider_unit_id = ? AND ct.thread_key = ?",
			customerID, key.ConnectorID, key.ProviderUnitID, key.ThreadKey).
		Scan(ctx)
	if errors.Is(err, sql.ErrNoRows) {
		return ChannelThread{}, stack.Wrap(fmt.Errorf("%w: %s %s", ErrNoChannelThread, key.ConnectorID, key.ProviderUnitID))
	}
	if err != nil {
		return ChannelThread{}, stack.Wrap(fmt.Errorf("store: channel thread: %w", err))
	}
	return thread, nil
}

// Linked is whether an external thread of a customer's provider unit is linked to a thread
// channel already.
func (r *ChannelThreads) Linked(ctx context.Context, customerID, connectorID, providerUnitID, threadKey string) (bool, error) {
	linked, err := r.store.global.NewSelect().Model((*ChannelThread)(nil)).
		Where("customer_id = ? AND connector_id = ? AND provider_unit_id = ? AND thread_key = ?",
			customerID, connectorID, providerUnitID, threadKey).
		Exists(ctx)
	if err != nil {
		return false, stack.Wrap(fmt.Errorf("store: channel thread linked: %w", err))
	}
	return linked, nil
}

// SetChatPerson records person as the one person a thread channel's chat is with, as the
// chat's latest message names them; empty forgets the one recorded, so the chat is no one
// person's.
func (r *ChannelThreads) SetChatPerson(ctx context.Context, channelID, person string) error {
	if channelID == "" {
		return stack.Wrap(errors.New("store: a channel id is required"))
	}
	_, err := r.store.global.NewUpdate().Model((*ChannelThread)(nil)).
		Set("chat_person = ?", person).
		Where("channel_id = ?", channelID).
		Exec(ctx)
	if err != nil {
		return stack.Wrap(fmt.Errorf("store: set channel thread chat person: %w", err))
	}
	return nil
}

// SetStarter records starter as the person who started a thread channel's chat, by the contact
// map address the episode their message opens has. One already recorded is left as it is, so
// the first admitted message's author stays the chat's starter.
func (r *ChannelThreads) SetStarter(ctx context.Context, channelID, starter string) error {
	if channelID == "" || starter == "" {
		return stack.Wrap(errors.New("store: a channel id and a starter are required"))
	}
	_, err := r.store.global.NewUpdate().Model((*ChannelThread)(nil)).
		Set("starter = ?", starter).
		Where("channel_id = ?", channelID).
		Where("starter = ''").
		Exec(ctx)
	if err != nil {
		return stack.Wrap(fmt.Errorf("store: set channel thread starter: %w", err))
	}
	return nil
}

// Starter is the person who started a thread channel's chat (SetStarter), read as it is now,
// or "" when none is recorded.
func (r *ChannelThreads) Starter(ctx context.Context, channelID string) (string, error) {
	var starter []string
	err := r.store.global.NewSelect().Model((*ChannelThread)(nil)).
		Column("starter").
		Where("channel_id = ?", channelID).
		Scan(ctx, &starter)
	if err != nil {
		return "", stack.Wrap(fmt.Errorf("store: channel thread starter: %w", err))
	}
	if len(starter) == 0 {
		return "", nil
	}
	return starter[0], nil
}

// SetClosed records that Chat froze or deleted a thread channel at, or, with a zero at, that it
// unfroze it.
func (r *ChannelThreads) SetClosed(ctx context.Context, channelID string, at time.Time) error {
	if channelID == "" {
		return stack.Wrap(errors.New("store: a channel id is required"))
	}
	closedAt := sql.NullTime{Time: at.UTC(), Valid: !at.IsZero()}
	_, err := r.store.global.NewUpdate().Model((*ChannelThread)(nil)).
		Set("closed_at = ?", closedAt).
		Where("channel_id = ?", channelID).
		Exec(ctx)
	if err != nil {
		return stack.Wrap(fmt.Errorf("store: set channel thread closed: %w", err))
	}
	return nil
}

// SetBridgeSent records at, when a staff message sent to the external thread was written in
// Chat, unless a later one is recorded already.
func (r *ChannelThreads) SetBridgeSent(ctx context.Context, channelID string, at time.Time) error {
	if channelID == "" {
		return stack.Wrap(errors.New("store: a channel id is required"))
	}
	_, err := r.store.global.NewUpdate().Model((*ChannelThread)(nil)).
		Set("bridge_sent_at = GREATEST(bridge_sent_at, ?)", at.UTC()).
		Where("channel_id = ?", channelID).
		Exec(ctx)
	if err != nil {
		return stack.Wrap(fmt.Errorf("store: set channel thread bridge sent: %w", err))
	}
	return nil
}

// ChannelAuthorUserID is the Stream Chat user an external author writes as in a thread channel: one
// for each customer, connector, provider unit and author id. It is a digest, so that any provider's
// ids fit the characters a Stream id allows ([A-Za-z0-9_-]), and so that one person in two
// customers' workspaces is two users, never one user that both customers write as. Who the person
// is across channels is the job of the contact map, not of this function.
func ChannelAuthorUserID(customerID, connectorID, providerUnitID, authorID string) string {
	sum := sha256.Sum256([]byte(customerID + "\x00" + connectorID + "\x00" + providerUnitID + "\x00" + authorID))
	return connectorID + "-" + hex.EncodeToString(sum[:16])
}

// channelThreadIdleKeep is how long a thread is kept after its last inbound message: far past
// the 24 hours WhatsApp takes free text in, and a message after it links the thread again, to a
// new thread channel. A choice, not a measurement.
const channelThreadIdleKeep = 90 * 24 * time.Hour

// Prune deletes the threads with no inbound message in the channelThreadIdleKeep before now,
// with their claimed messages and episodes, and their members and queued messages by cascade,
// a batch to a transaction, and returns how many threads it deleted.
func (r *ChannelThreads) Prune(ctx context.Context, now time.Time) (int64, error) {
	cutoff := now.Add(-channelThreadIdleKeep).UTC()
	var pruned int64
	for {
		limit := r.store.currentWriteBatch()
		var threads []ChannelThread
		err := r.store.global.RunInTx(ctx, nil, func(ctx context.Context, tx bun.Tx) error {
			// A message arriving for a thread as it is pruned (Link) waits for its lock and links
			// the thread afresh, rather than marking a thread this then deletes; one already
			// locked by a message is skipped, as it is no longer idle.
			if err := tx.NewSelect().Model(&threads).Column("channel_id", "customer_id").
				Where("last_inbound_at < ?", cutoff).Order("channel_id").Limit(limit).
				For("UPDATE SKIP LOCKED").Scan(ctx); err != nil {
				return err
			}
			if len(threads) == 0 {
				return nil
			}
			ids, customers := make([]string, len(threads)), make([]string, len(threads))
			for i, thread := range threads {
				ids[i], customers[i] = thread.ChannelID, thread.CustomerID
			}
			for _, set := range (userBridge{threads: ids}).threadRows(customers, &UserSettings{}) {
				if _, err := tx.NewDelete().Model(set.model).ApplyQueryBuilder(set.where).Exec(ctx); err != nil {
					return err
				}
			}
			return nil
		})
		if err != nil {
			return pruned, stack.Wrap(fmt.Errorf("store: prune channel threads: %w", err))
		}
		pruned += int64(len(threads))
		if len(threads) < limit {
			return pruned, nil
		}
	}
}

// SetNotices records notices as a thread channel's announced states and counts one more
// announcement, only while the thread's count is still seq. set is false when another writer
// announced something since seq was read.
func (r *ChannelThreads) SetNotices(ctx context.Context, channelID string, seq int64, notices int16) (set bool, err error) {
	result, err := r.store.global.NewUpdate().Model((*ChannelThread)(nil)).
		Set("notices = ?", notices).
		Set("notice_seq = ?", seq+1).
		Where("channel_id = ? AND notice_seq = ?", channelID, seq).
		Exec(ctx)
	if err != nil {
		return false, stack.Wrap(fmt.Errorf("store: set channel thread notices: %w", err))
	}
	updated, err := result.RowsAffected()
	if err != nil {
		return false, stack.Wrap(err)
	}
	return updated == 1, nil
}

// ByThreadKey returns a customer's threads on a connector with threadKey, on every provider
// unit: on WhatsApp and SMS a thread key is the person's number, so these are every line's
// threads with them.
func (r *ChannelThreads) ByThreadKey(ctx context.Context, customerID, connectorID, threadKey string) ([]ChannelThread, error) {
	var threads []ChannelThread
	err := r.store.global.NewSelect().Model(&threads).
		Where("ct.customer_id = ? AND ct.connector_id = ? AND ct.thread_key = ?", customerID, connectorID, threadKey).
		Scan(ctx)
	if err != nil {
		return nil, stack.Wrap(fmt.Errorf("store: channel threads by thread key: %w", err))
	}
	return threads, nil
}

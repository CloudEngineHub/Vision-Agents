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

	// ChannelID is the thread channel's id, in the channel type ChannelType names.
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
	// (SetState).
	ClosedAt time.Time `bun:"closed_at,nullzero"`
	// StateChangedAt is when, in Chat, the freeze, unfreeze or delete last recorded happened,
	// and Deleted whether that was a delete (SetState).
	StateChangedAt time.Time `bun:"state_changed_at,nullzero"`
	Deleted        bool      `bun:"deleted,notnull"`
	// FrozenAt and UnfrozenAt are the start and end of the channel's latest freeze window, in
	// Chat's time. Each is zero while it is not known, and both stay set once the channel is open
	// again (SetState, Ignores).
	FrozenAt   time.Time `bun:"frozen_at,nullzero"`
	UnfrozenAt time.Time `bun:"unfrozen_at,nullzero"`
	// PriorUnfrozenAt is the unfreeze before UnfrozenAt while UnfrozenAt's freeze has not arrived:
	// a late freeze must come after it to start the window (lateState).
	PriorUnfrozenAt time.Time `bun:"prior_unfrozen_at,nullzero"`
	// LastFrozenAt is the newest freeze recorded, in Chat's time. A late unfreeze inside the freeze
	// window restarts the window at this freeze when the freeze is newer than the unfreeze
	// (lateState).
	LastFrozenAt time.Time `bun:"last_frozen_at,nullzero"`
	// BridgeSentAt is when, in Chat, the newest staff message sent to the external thread was
	// written, zero before the first (SetBridgeSent).
	BridgeSentAt time.Time `bun:"bridge_sent_at,nullzero"`
	CreatedAt    time.Time `bun:"created_at,notnull"`
	// Notices are the states the channel bridge last announced in the thread channel, one bit
	// each, and NoticeSeq how many announcements it made (SetNotices).
	Notices   int16 `bun:"notices,notnull"`
	NoticeSeq int64 `bun:"notice_seq,notnull"`
	// PersonSalt makes the user the thread's person writes as a new one (AuthorUserID): set when
	// Chat refused the old user as deleted or deactivated (SetPersonSalt), and taken from a
	// WhatsApp person's latest earlier thread (Link), "" before either.
	PersonSalt string `bun:"person_salt,notnull"`
	// Type is the Stream Chat channel type of the thread channel (ChannelType): agent for a
	// thread linked before WhatsApp threads moved to bridge channels.
	Type string `bun:"channel_type,nullzero,notnull,default:'agent'"`
	// RetiredPersonSalts are the salts PersonSalt moved away from, in order, "" included, so an
	// erasure of a user the person no longer writes as still finds the thread (AuthorUserIDs).
	RetiredPersonSalts []string `bun:"retired_person_salts,array,nullzero,notnull,default:'{}'"`
}

// BridgeChannelType is the Stream Chat channel type of a WhatsApp thread's channel: the one
// type Chat forwards staff events of to the Router (ChatBridge), and which Chat's own bridge
// skips skip_bridge messages of.
const BridgeChannelType = "bridge"

// agentChannelType is streamapp.AgentChannelType, which imports this package.
const agentChannelType = "agent"

// ChannelType is the Stream Chat channel type of the thread's channel: the one it was linked
// with (Type), else bridge for a WhatsApp thread and agent for any other, as Link links a new one.
func (t ChannelThread) ChannelType() string {
	if t.Type != "" {
		return t.Type
	}
	if t.ConnectorID == WhatsAppConnector {
		return BridgeChannelType
	}
	return agentChannelType
}

// CID is the thread channel's cid, type:id.
func (t ChannelThread) CID() string {
	return t.ChannelType() + ":" + t.ChannelID
}

// PersonUserID is the Stream user the person of a one-person thread, such as a WhatsApp
// thread, whose key is their number, writes as.
func (t ChannelThread) PersonUserID() string {
	return t.AuthorUserID(t.ThreadKey)
}

// AuthorUserID is the Stream user an author of the thread writes as (ChannelAuthorUserID), a
// new one for the thread's person once PersonSalt is set: Chat never writes a deleted or
// deactivated user again, and the new user links nothing of the old one.
func (t ChannelThread) AuthorUserID(authorID string) string {
	if t.PersonSalt == "" || authorID != t.ThreadKey {
		return ChannelAuthorUserID(t.CustomerID, t.ConnectorID, t.ProviderUnitID, authorID)
	}
	return ChannelAuthorUserID(t.CustomerID, t.ConnectorID, t.ProviderUnitID, authorID+"\x00"+t.PersonSalt)
}

// AuthorUserIDs are every Stream user authorID has written in the thread as: AuthorUserID, and
// for the thread's person the users of its retired salts.
func (t ChannelThread) AuthorUserIDs(authorID string) []string {
	ids := []string{t.AuthorUserID(authorID)}
	if authorID != t.ThreadKey {
		return ids
	}
	for _, salt := range t.RetiredPersonSalts {
		retired := t
		retired.PersonSalt = salt
		ids = append(ids, retired.AuthorUserID(authorID))
	}
	return ids
}

// SetPersonSalt moves a thread's person to a new Stream user (AuthorUserID) when the thread's
// salt is still from: of two routers that found the old user refused, one sets it. set is
// whether this call did.
func (r *ChannelThreads) SetPersonSalt(ctx context.Context, channelID, from, to string) (set bool, err error) {
	result, err := r.store.global.NewUpdate().Model((*ChannelThread)(nil)).
		Set("retired_person_salts = array_append(retired_person_salts, person_salt)").
		Set("person_salt = ?", to).
		Where("channel_id = ? AND person_salt = ?", channelID, from).
		Exec(ctx)
	if err != nil {
		return false, stack.Wrap(fmt.Errorf("store: set channel thread person salt: %w", err))
	}
	affected, err := result.RowsAffected()
	if err != nil {
		return false, stack.Wrap(err)
	}
	return affected > 0, nil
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
	if thread.ConnectorID == WhatsAppConnector && thread.PersonSalt == "" {
		salt, err := r.personSaltOf(ctx, thread)
		if err != nil {
			return false, err
		}
		thread.PersonSalt = salt
	}
	// An existing link keeps its type: returned below, an agent channel of a thread from before
	// bridge channels stays its channel.
	thread.Type = thread.ChannelType()
	now := time.Now().UTC().Truncate(time.Microsecond)
	thread.LastInboundAt, thread.CreatedAt = now, now
	thread.ThreadParts = orEmptyMap(thread.ThreadParts)
	// The predicate makes both channel_threads_open_thread and the full channel_threads_thread
	// arbiters while both exist, so two first messages at once never fail on the other index.
	// shortcut: while channel_threads_thread exists, the key of a closed thread conflicts on it
	// and this updates and returns the closed row, so the person is written into the closed
	// channel as the release before does, until the contract migration drops
	// channel_threads_thread. Reopening the closed row on a new channel is not done instead,
	// since channel_id is the key its members, messages and inbound rows hang off, and erasure
	// and notices still need the closed channel's row.
	_, err = r.store.global.NewInsert().Model(thread).
		On("CONFLICT (customer_id, connector_id, provider_unit_id, thread_key) WHERE closed_at IS NULL DO UPDATE").
		Set("connection_id = EXCLUDED.connection_id").
		Set("last_inbound_at = EXCLUDED.last_inbound_at").
		Returning("*").
		Exec(ctx)
	if err != nil {
		return false, stack.Wrap(fmt.Errorf("store: link channel thread: %w", err))
	}
	return thread.ChannelID == proposed, nil
}

// personSaltOf is the salt a new thread of a WhatsApp person starts with: their latest earlier
// thread's, so a person writing after their channel closed stays the same Chat user, or "" for a
// person with none, the user a router of the release before writes them as.
//
// shortcut: a person whose threads an erasure deleted comes back as the erased user, as on the
// release before; the next release gives a person with no thread a random salt, once no router
// that writes the unsalted user, or erases only it, runs.
func (r *ChannelThreads) personSaltOf(ctx context.Context, thread *ChannelThread) (string, error) {
	var salt string
	err := r.store.global.NewSelect().Model((*ChannelThread)(nil)).Column("person_salt").
		Where("customer_id = ? AND connector_id = ? AND provider_unit_id = ? AND thread_key = ?",
			thread.CustomerID, thread.ConnectorID, thread.ProviderUnitID, thread.ThreadKey).
		OrderExpr("created_at DESC").Limit(1).Scan(ctx, &salt)
	if errors.Is(err, sql.ErrNoRows) {
		return "", nil
	}
	if err != nil {
		return "", stack.Wrap(fmt.Errorf("store: channel thread person salt: %w", err))
	}
	return salt, nil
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
		Where("customer_id = ? AND (connector_id, provider_unit_id, thread_key) IN (?) AND closed_at IS NULL", customerID, bun.In(tuples)).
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
		// The open thread, else the one closed last: a status or reaction of a message sent before
		// the channel closed still finds its thread.
		OrderExpr("ct.closed_at DESC NULLS FIRST").
		Limit(1).
		Scan(ctx)
	if errors.Is(err, sql.ErrNoRows) {
		return ChannelThread{}, stack.Wrap(fmt.Errorf("%w: %s %s", ErrNoChannelThread, key.ConnectorID, key.ProviderUnitID))
	}
	if err != nil {
		return ChannelThread{}, stack.Wrap(fmt.Errorf("store: channel thread: %w", err))
	}
	return thread, nil
}

// Linked is whether an external thread of a customer's provider unit is linked to an open thread
// channel already.
func (r *ChannelThreads) Linked(ctx context.Context, customerID, connectorID, providerUnitID, threadKey string) (bool, error) {
	linked, err := r.store.global.NewSelect().Model((*ChannelThread)(nil)).
		Where("customer_id = ? AND connector_id = ? AND provider_unit_id = ? AND thread_key = ? AND closed_at IS NULL",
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

// ChannelState is what Chat last said of a thread channel.
type ChannelState int

const (
	ChannelOpen ChannelState = iota
	ChannelFrozen
	ChannelDeleted
)

// SetState records that Chat froze, unfroze or deleted a thread channel at. A freeze or unfreeze
// older than the change recorded last is left out, since Chat retries an event late and the
// thread would otherwise take back a state staff already changed; a delete is final, so nothing
// after it reopens the thread. A closed thread channel lets go of its external thread (Link opens
// a new one, once channel_threads_thread is dropped).
// shortcut: a freeze or unfreeze arriving after the delete is left out, even one Chat wrote
// before it, so a message written between that late freeze and the delete is still sent; fix in
// lateState if Chat's retries ever reorder a freeze behind a delete in practice.
func (r *ChannelThreads) SetState(ctx context.Context, channelID string, state ChannelState, at time.Time) error {
	if channelID == "" {
		return stack.Wrap(errors.New("store: a channel id is required"))
	}
	at = at.UTC()
	query := r.store.global.NewUpdate().Model((*ChannelThread)(nil)).
		Set("state_changed_at = ?", at).
		Set("deleted = ?", state == ChannelDeleted).
		Where("ct.channel_id = ?", channelID).
		Where("NOT ct.deleted")
	if state != ChannelDeleted {
		query = query.Where("(ct.state_changed_at IS NULL OR ct.state_changed_at < ?)", at)
	}
	// A freeze or delete of a channel closed already keeps the earlier close, so a second freeze
	// does not move the window's start past an event written in it (LEAST skips a NULL).
	switch state {
	case ChannelFrozen:
		query = query.Set("closed_at = LEAST(ct.closed_at, ?)", at).
			Set("frozen_at = CASE WHEN ct.closed_at IS NULL THEN ? ELSE LEAST(ct.frozen_at, ?) END", at, at).
			Set("unfrozen_at = NULL").Set("last_frozen_at = GREATEST(ct.last_frozen_at, ?)", at)
	case ChannelDeleted:
		query = query.Set("closed_at = LEAST(ct.closed_at, ?)", at)
	case ChannelOpen:
		// An unfreeze of an open channel has its freeze still to come (late): the window starts
		// unknown until that freeze arrives (lateState).
		query = query.Set("frozen_at = CASE WHEN ct.closed_at IS NULL THEN NULL ELSE ct.frozen_at END").
			Set("prior_unfrozen_at = CASE WHEN ct.closed_at IS NULL THEN ct.unfrozen_at ELSE NULL END").
			Set("closed_at = NULL").Set("unfrozen_at = ?", at)
	}
	if state == ChannelOpen {
		// An unfreeze after the person's next message opened a new thread channel leaves the old
		// one closed: the external thread has one open channel at a time. An unfreeze of a channel
		// open already (its freeze comes later) still records the unfreeze, so that freeze is left out.
		query = query.Where(`NOT EXISTS (SELECT 1 FROM channel_threads open WHERE open.closed_at IS NULL
			AND open.customer_id = ct.customer_id AND open.connector_id = ct.connector_id
			AND open.provider_unit_id = ct.provider_unit_id AND open.thread_key = ct.thread_key
			AND open.channel_id <> ct.channel_id)`)
	}
	result, err := query.Exec(ctx)
	if err != nil {
		return stack.Wrap(fmt.Errorf("store: set channel thread state: %w", err))
	}
	if n, err := result.RowsAffected(); err != nil || n > 0 || state == ChannelDeleted {
		return stack.Wrap(err)
	}
	if state == ChannelOpen {
		elsewhere, err := r.store.global.NewSelect().TableExpr("channel_threads AS ct").
			Join(`JOIN channel_threads AS open ON open.closed_at IS NULL AND open.customer_id = ct.customer_id
				AND open.connector_id = ct.connector_id AND open.provider_unit_id = ct.provider_unit_id
				AND open.thread_key = ct.thread_key AND open.channel_id <> ct.channel_id`).
			Where("ct.channel_id = ? AND NOT ct.deleted AND ct.closed_at IS NOT NULL", channelID).
			Where("(ct.state_changed_at IS NULL OR ct.state_changed_at < ?)", at).
			Exists(ctx)
		if err != nil {
			return stack.Wrap(fmt.Errorf("store: set channel thread state: %w", err))
		}
		if elsewhere {
			return stack.Wrap(fmt.Errorf("%w: %s", ErrOpenElsewhere, channelID))
		}
	}
	return r.lateState(ctx, channelID, state, at)
}

// ErrOpenElsewhere is an unfreeze SetState left out because the person's next message opened a
// new thread channel while the channel was frozen: the channel stays closed, and staff writing in
// it reach nobody.
var ErrOpenElsewhere = errors.New("store: the external thread is open in another channel")

// lateState fixes the freeze window for a freeze or unfreeze older than the change recorded last
// (Chat sends each event on its own, and a retried one arrives late), never closing or opening
// the channel. The window only ever shrinks over a stretch the channel may have been open:
//   - a late freeze sets the start of the window when its unfreeze arrived first, no start is
//     known yet, and the freeze is newer than prior_unfrozen_at;
//   - a late unfreeze inside the window shows the channel was open then, so the window restarts
//     at the newest freeze after it (state_changed_at while still frozen, else last_frozen_at),
//     or is emptied when there is none;
//   - when no window is known, or the late unfreeze empties it, prior_unfrozen_at is raised to
//     that unfreeze, and a late freeze must be newer than it.
//
// shortcut: a message written while frozen in a window a late unfreeze cut is accepted, not
// ignored; upgrade to a list of windows if Chat ever refreezes within the 30-minute retry window.
func (r *ChannelThreads) lateState(ctx context.Context, channelID string, state ChannelState, at time.Time) error {
	query := r.store.global.NewUpdate().Model((*ChannelThread)(nil)).
		Where("ct.channel_id = ?", channelID).
		Where("NOT ct.deleted").
		Where("ct.state_changed_at > ?", at)
	switch state {
	case ChannelFrozen:
		query = query.Set("frozen_at = COALESCE(ct.frozen_at, ?)", at).Set("last_frozen_at = GREATEST(ct.last_frozen_at, ?)", at).
			Where("ct.unfrozen_at > ?", at).
			Where("ct.prior_unfrozen_at IS NULL OR ct.prior_unfrozen_at < ?", at)
	case ChannelOpen:
		// An open channel whose latest freeze has not arrived has no window yet: the late unfreeze
		// only raises the bound that freeze must come after (prior_unfrozen_at).
		query = query.
			Set("frozen_at = CASE WHEN ct.frozen_at IS NULL THEN NULL WHEN ct.closed_at IS NULL THEN CASE WHEN ct.last_frozen_at > ? THEN ct.last_frozen_at ELSE NULL END ELSE ct.state_changed_at END", at).
			Set("closed_at = CASE WHEN ct.closed_at IS NULL THEN NULL ELSE ct.state_changed_at END").
			Set("prior_unfrozen_at = CASE WHEN ct.frozen_at IS NULL OR (ct.closed_at IS NULL AND NOT COALESCE(ct.last_frozen_at > ?, false)) THEN GREATEST(ct.prior_unfrozen_at, ?) ELSE ct.prior_unfrozen_at END", at, at).
			Where("ct.frozen_at < ? AND (ct.closed_at IS NOT NULL OR ct.unfrozen_at > ?)"+
				" OR ct.frozen_at IS NULL AND ct.closed_at IS NULL AND ct.unfrozen_at > ?", at, at, at)
	default:
		return nil
	}
	if _, err := query.Exec(ctx); err != nil {
		return stack.Wrap(fmt.Errorf("store: set channel thread late state: %w", err))
	}
	return nil
}

// Ignores is whether the bridge ignores an event Chat wrote at in the thread channel: one written
// at or after the channel closed, or while it was frozen (at or after its latest freeze, before the
// unfreeze after it), also when it arrives after the unfreeze. One written before the close is
// still acted on, as Chat sends each event on its own and two can swap. Chat's times are whole
// milliseconds, so an event of the freeze's own millisecond counts as after it.
// shortcut: only the latest freeze window is kept, and a late unfreeze inside it cuts it (lateState); upgrade if Chat ever re-freezes within the 30-minute retry window
func (t ChannelThread) Ignores(at time.Time) bool {
	if !t.ClosedAt.IsZero() && !at.Before(t.ClosedAt.Truncate(time.Millisecond)) {
		return true
	}
	return !t.FrozenAt.IsZero() && !t.UnfrozenAt.IsZero() &&
		!at.Before(t.FrozenAt.Truncate(time.Millisecond)) && at.Before(t.UnfrozenAt.Truncate(time.Millisecond))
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

package store

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"time"

	"github.com/uptrace/bun"

	"github.com/GetStream/Vision-Agents/acceleration/internal/stack"
)

// bridgeMessageKeep is how long a sent message's row is kept: longer than Meta reports
// statuses for a message and than Chat retries an event, so a quoted reply, a reaction or a
// status of a month-old message still finds it.
const bridgeMessageKeep = 30 * 24 * time.Hour

// BridgeMessage is one WhatsApp message the router sent for a staff message in Chat.
type BridgeMessage struct {
	bun.BaseModel `bun:"table:bridge_messages,alias:bm"`

	// WAMID is the id Meta gave the WhatsApp message.
	WAMID      string `bun:"wamid,pk"`
	CustomerID string `bun:"customer_id,notnull"`
	// StreamAppPK is the Stream app of the Chat message; zero, stored as NULL, is the
	// deployment's own.
	StreamAppPK   int64  `bun:"stream_app_pk,nullzero"`
	ChatMessageID string `bun:"chat_message_id,notnull"`
	// PhoneNumberID is the business number it was sent from.
	PhoneNumberID string `bun:"phone_number_id,notnull"`
	// Recipient is the number it was sent to.
	Recipient string `bun:"recipient,notnull"`
	// Status is the furthest Meta reported for it (BridgeStatusRank), "" before the first.
	Status   string    `bun:"status,nullzero"`
	StatusAt time.Time `bun:"status_at,nullzero"`
	// ErrorCode and ErrorTitle are Meta's for a failed status, zero otherwise.
	ErrorCode  int       `bun:"error_code,nullzero"`
	ErrorTitle string    `bun:"error_title,nullzero"`
	CreatedAt  time.Time `bun:"created_at,notnull,default:current_timestamp"`
}

// BridgeStatusRank orders the statuses Meta reports for a sent message, so a status only moves
// forward: a late delivered after read changes nothing, and a delivered after failed proves the
// message arrived. A status not listed ranks 0 and never moves a message.
var BridgeStatusRank = map[string]int{"sent": 1, "failed": 2, "delivered": 3, "read": 4}

// bridgeStatusRankSQL is BridgeStatusRank of the status column.
const bridgeStatusRankSQL = "CASE bm.status WHEN 'sent' THEN 1 WHEN 'failed' THEN 2 WHEN 'delivered' THEN 3 WHEN 'read' THEN 4 ELSE 0 END"

// Validate refuses a row that does not tie a WhatsApp message to a Chat one.
func (m *BridgeMessage) Validate() error {
	return validate("bridge message").
		required("wamid", m.WAMID).
		required("customer_id", m.CustomerID).
		required("chat_message_id", m.ChatMessageID).
		required("phone_number_id", m.PhoneNumberID).
		required("recipient", m.Recipient).
		done()
}

// ErrNoBridgeMessage says the router sent no message under a wamid: an agent's reply, a
// template, another sender's message, or one whose row is not written yet.
var ErrNoBridgeMessage = errors.New("store: no bridge message has this wamid")

// BridgeMessages are the WhatsApp messages sent for staff messages in Chat, in the shared
// database.
type BridgeMessages struct {
	store *Store
}

// Insert records a sent message. A second insert of the same wamid changes nothing.
func (r *BridgeMessages) Insert(ctx context.Context, message *BridgeMessage) error {
	if err := message.Validate(); err != nil {
		return stack.Wrap(err)
	}
	_, err := r.store.global.NewInsert().Model(message).
		Column("wamid", "customer_id", "stream_app_pk", "chat_message_id", "phone_number_id", "recipient").
		On("CONFLICT (wamid) DO NOTHING").
		Exec(ctx)
	if err != nil {
		return stack.Wrap(fmt.Errorf("store: insert bridge message: %w", err))
	}
	return nil
}

// WAMID returns the id of the first WhatsApp message sent for a customer's Chat message that did
// not fail, else of the first one sent, or "" when none was. A resend after a failed status adds
// a row, so a quote, reaction or change notice goes to the send that did not fail.
func (r *BridgeMessages) WAMID(ctx context.Context, customerID, chatMessageID string) (string, error) {
	var ids []string
	err := r.store.global.NewSelect().Model((*BridgeMessage)(nil)).
		Column("wamid").
		Where("customer_id = ? AND chat_message_id = ?", customerID, chatMessageID).
		OrderExpr("status = 'failed' IS TRUE, created_at").
		Limit(1).
		Scan(ctx, &ids)
	if err != nil {
		return "", stack.Wrap(fmt.Errorf("store: bridge message: %w", err))
	}
	if len(ids) == 0 {
		return "", nil
	}
	return ids[0], nil
}

// Get returns a customer's sent message by its wamid, or ErrNoBridgeMessage.
func (r *BridgeMessages) Get(ctx context.Context, customerID, wamid string) (BridgeMessage, error) {
	var message BridgeMessage
	err := r.store.global.NewSelect().Model(&message).Where("bm.customer_id = ? AND bm.wamid = ?", customerID, wamid).Scan(ctx)
	if errors.Is(err, sql.ErrNoRows) {
		return BridgeMessage{}, stack.Wrap(ErrNoBridgeMessage)
	}
	if err != nil {
		return BridgeMessage{}, stack.Wrap(fmt.Errorf("store: bridge message: %w", err))
	}
	return message, nil
}

// SetStatus records a status Meta reported for a sent message when it ranks above the one
// recorded (BridgeStatusRank), in one conditional statement, so of two routers applying the same
// status, or an older one after a newer, one moves it. moved is whether it did.
func (r *BridgeMessages) SetStatus(ctx context.Context, customerID, wamid, status string, at time.Time, errorCode int, errorTitle string) (moved bool, err error) {
	rank := BridgeStatusRank[status]
	if rank == 0 {
		return false, stack.Wrap(fmt.Errorf("store: unknown bridge message status %q", status))
	}
	result, err := r.store.global.NewUpdate().Model((*BridgeMessage)(nil)).
		Set("status = ?", status).
		Set("status_at = ?", at.UTC()).
		Set("error_code = ?", sql.NullInt64{Int64: int64(errorCode), Valid: errorCode != 0}).
		Set("error_title = ?", sql.NullString{String: errorTitle, Valid: errorTitle != ""}).
		Where("bm.customer_id = ? AND bm.wamid = ?", customerID, wamid).
		Where(bridgeStatusRankSQL+" < ?", rank).
		Exec(ctx)
	if err != nil {
		return false, stack.Wrap(fmt.Errorf("store: set bridge message status: %w", err))
	}
	affected, err := result.RowsAffected()
	if err != nil {
		return false, stack.Wrap(err)
	}
	return affected > 0, nil
}

// Overtaken is whether a message sent after message to the same person from the same number
// already has status or a later one: the person's receipt of the channel is past message, so
// marking it again would move nothing.
func (r *BridgeMessages) Overtaken(ctx context.Context, message BridgeMessage, status string) (bool, error) {
	overtaken, err := r.store.global.NewSelect().Model((*BridgeMessage)(nil)).
		Where("bm.customer_id = ? AND bm.phone_number_id = ? AND bm.recipient = ?", message.CustomerID, message.PhoneNumberID, message.Recipient).
		Where("bm.created_at > ?", message.CreatedAt).
		Where(bridgeStatusRankSQL+" >= ?", BridgeStatusRank[status]).
		Exists(ctx)
	if err != nil {
		return false, stack.Wrap(fmt.Errorf("store: bridge message overtaken: %w", err))
	}
	return overtaken, nil
}

// Sends is how many WhatsApp messages were sent for a customer's Chat message: the first, and
// each send again after a temporary failure.
func (r *BridgeMessages) Sends(ctx context.Context, customerID, chatMessageID string) (int, error) {
	count, err := r.store.global.NewSelect().Model((*BridgeMessage)(nil)).
		Where("bm.customer_id = ? AND bm.chat_message_id = ?", customerID, chatMessageID).
		Count(ctx)
	if err != nil {
		return 0, stack.Wrap(fmt.Errorf("store: bridge message sends: %w", err))
	}
	return count, nil
}

// Prune deletes the rows older than bridgeMessageKeep at now. The channel bridge's worker calls
// it with its other prunes, so rows go even when no staff message is sent.
func (r *BridgeMessages) Prune(ctx context.Context, now time.Time) (int64, error) {
	pruned, err := r.store.deleteInBatches(ctx, r.store.global, "bridge_messages", "created_at < ?", now.Add(-bridgeMessageKeep).UTC())
	if err != nil {
		return pruned, stack.Wrap(fmt.Errorf("store: prune bridge messages: %w", err))
	}
	return pruned, nil
}

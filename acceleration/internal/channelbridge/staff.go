package channelbridge

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"strings"

	"github.com/GetStream/Vision-Agents/acceleration/internal/connectors/core"
	"github.com/GetStream/Vision-Agents/acceleration/internal/dlc"
	"github.com/GetStream/Vision-Agents/acceleration/internal/metagraph"
	"github.com/GetStream/Vision-Agents/acceleration/internal/sandbox"
	"github.com/GetStream/Vision-Agents/acceleration/internal/stack"
	"github.com/GetStream/Vision-Agents/acceleration/internal/store"
	"github.com/GetStream/Vision-Agents/acceleration/internal/tasks"
)

// ErrNotWhatsApp is a staff event for a thread of a connector other than WhatsApp, the only one
// Chat bridges staff messages to.
var ErrNotWhatsApp = errors.New("channelbridge: staff messages are sent to WhatsApp threads only")

// StaffMessage is a message a staff member wrote in a thread channel in Chat.
type StaffMessage struct {
	// ID is its Chat message id.
	ID   string
	Text string
	// Files are the URLs of its attachments, sent as links after the text as an agent's files
	// are (withFiles), since the WhatsApp send carries text alone.
	Files []string
	// ReplyTo is the Chat message id it quotes, or "".
	ReplyTo string
	// CallbackData is handed to Meta as biz_opaque_callback_data, which Meta's status webhooks
	// return.
	CallbackData string
	// StreamAppPK is the Stream app the thread channel is in, zero for the deployment's own.
	StreamAppPK int64
	// Send counts the sends of this message: 0 for the first, and one more for each resend after
	// Meta reported a temporary failure (Bridge.Resend). Each send is claimed on its own.
	Send int
}

// SendStaffMessage sends a staff member's message to a WhatsApp thread the way Reply sends an
// agent's (outbound), quoting the WhatsApp message of ReplyTo when one is known, and records the
// id Meta gave it (store.BridgeMessages). It returns what the task that carries the message
// returns: nil when it was sent or held back on purpose (a closed thread is held back), an error
// a retry can get past, or one marked to never retry.
func (b *Bridge) SendStaffMessage(ctx context.Context, thread store.ChannelThread, message StaffMessage) error {
	if thread.ConnectorID != store.WhatsAppConnector {
		return tasks.SkipRetry(stack.Wrap(ErrNotWhatsApp))
	}
	// Chat froze or deleted the channel since the message was queued or first sent (a resend).
	if !thread.ClosedAt.IsZero() {
		return nil
	}
	files := make([]sandbox.Attachment, len(message.Files))
	for i, url := range message.Files {
		files[i].URL = url
	}
	body := map[string]any{
		"messaging_product": "whatsapp",
		"recipient_type":    "individual",
		"type":              "text",
		"text":              map[string]any{"body": withFiles(message.Text, files)},
	}
	if message.ReplyTo != "" {
		quoted, err := b.wamidOf(ctx, thread, message.ReplyTo)
		if err != nil {
			return err
		}
		// A quote of a message the bridge has no WhatsApp id for, such as an agent's reply, is
		// sent as a plain message, which is still the staff member's text.
		if quoted != "" {
			body["context"] = map[string]any{"message_id": quoted}
		}
	}
	if message.CallbackData != "" {
		body["biz_opaque_callback_data"] = message.CallbackData
	}
	claim := message.ID
	if message.Send > 0 {
		claim = fmt.Sprintf("%s:send:%d", message.ID, message.Send)
	}
	err := b.outbound(ctx, thread, claim, func(ctx context.Context, out outlet) error {
		to, err := b.replyTo(ctx, thread)
		if err != nil {
			return err
		}
		body["to"] = to
		answer, err := b.postMeta(ctx, thread, out, body)
		if err != nil {
			return err
		}
		wamid, err := sentID(answer)
		if err != nil {
			return unreadAnswer{err}
		}
		row := &store.BridgeMessage{
			WAMID: wamid, CustomerID: thread.CustomerID, StreamAppPK: message.StreamAppPK, ChatMessageID: message.ID,
			PhoneNumberID: thread.ProviderUnitID, Recipient: to,
		}
		// The message is already on WhatsApp and claimed, so a failed write of its map row does not
		// send it again. Only a later quote, reaction or status of it finds no match.
		if err := b.store.BridgeMessages.Insert(ctx, row); err != nil {
			b.logger.Error("could not record the WhatsApp id of a staff message", "app_id", thread.CustomerID,
				"channel", thread.ChannelID, "message", message.ID, "error", err)
		}
		return nil
	})
	var kept claimKept
	if errors.As(err, &kept) && !kept.posted {
		// Why: nothing else tells staff; a retry finds the claim and counts the message sent.
		if err := b.NoticeNotSent(ctx, thread, message.ID); err != nil {
			b.logger.Error("could not tell staff a staff message was not sent", "channel", thread.ChannelID, "error", err)
		}
	}
	return taskOutcome(err)
}

// SendStaffReaction sends a staff member's reaction to a message of a WhatsApp thread, or takes
// it back with an empty emoji, once per ChatBridge event (key). A reaction to a message the
// bridge has no WhatsApp id for is dropped. It returns what SendStaffMessage does.
func (b *Bridge) SendStaffReaction(ctx context.Context, thread store.ChannelThread, key, messageID, emoji string) error {
	if thread.ConnectorID != store.WhatsAppConnector {
		return tasks.SkipRetry(stack.Wrap(ErrNotWhatsApp))
	}
	wamid, err := b.wamidOf(ctx, thread, messageID)
	if err != nil || wamid == "" {
		return err
	}
	err = b.outbound(ctx, thread, "reaction:"+key, func(ctx context.Context, out outlet) error {
		to, err := b.replyTo(ctx, thread)
		if err != nil {
			return err
		}
		_, err = b.postMeta(ctx, thread, out, map[string]any{
			"messaging_product": "whatsapp",
			"recipient_type":    "individual",
			"to":                to,
			"type":              "reaction",
			"reaction":          map[string]any{"message_id": wamid, "emoji": emoji},
		})
		return err
	})
	return taskOutcome(err)
}

// SendReadReceipt marks the person's messages of a WhatsApp thread read up to the one staff read
// (lastRead), which marks every earlier one read too. When lastRead is not one of the person's
// messages, such as a staff message after them, it marks the person's latest message read. It
// returns what SendStaffMessage does.
func (b *Bridge) SendReadReceipt(ctx context.Context, thread store.ChannelThread, lastRead string) error {
	return b.markRead(ctx, thread, lastRead, nil)
}

// SendTyping shows the person of a WhatsApp thread that staff is typing, which also marks their
// latest message read: WhatsApp shows the indicator only with a read receipt.
func (b *Bridge) SendTyping(ctx context.Context, thread store.ChannelThread) error {
	return b.markRead(ctx, thread, "", map[string]any{"type": "text"})
}

// markRead posts a read receipt, with a typing indicator when typing is set
// (https://developers.facebook.com/documentation/business-messaging/whatsapp/typing-indicators).
func (b *Bridge) markRead(ctx context.Context, thread store.ChannelThread, lastRead string, typing map[string]any) error {
	if thread.ConnectorID != store.WhatsAppConnector {
		return tasks.SkipRetry(stack.Wrap(ErrNotWhatsApp))
	}
	wamid, err := b.inboundWAMID(ctx, thread, lastRead)
	if err == nil && wamid == "" {
		wamid, err = b.store.ChannelThreadMessages.LatestInbound(ctx, thread.ChannelID)
	}
	if err != nil || wamid == "" {
		return err
	}
	out, err := b.connectionOf(ctx, thread)
	if err != nil {
		return err
	}
	body := map[string]any{"messaging_product": "whatsapp", "status": "read", "message_id": wamid}
	if typing != nil {
		body["typing_indicator"] = typing
	}
	_, err = b.postMeta(ctx, thread, out, body)
	return taskOutcome(err)
}

// wamidOf is the WhatsApp id of a Chat message in a thread channel: the person's message the
// bridge wrote (inboundWAMID), or a staff message it sent (store.BridgeMessages). It is "" for
// any other message.
func (b *Bridge) wamidOf(ctx context.Context, thread store.ChannelThread, chatMessageID string) (string, error) {
	wamid, err := b.inboundWAMID(ctx, thread, chatMessageID)
	if err != nil || wamid != "" {
		return wamid, err
	}
	return b.store.BridgeMessages.WAMID(ctx, thread.CustomerID, chatMessageID)
}

// inboundWAMID is the provider's id of a person's message the bridge wrote into thread, read
// back from its Stream id (inboundMessageID): written in the id, or, for one written as its
// digest, the inbound claim with that digest, which is kept for a day. It is "" for any other id.
func (b *Bridge) inboundWAMID(ctx context.Context, thread store.ChannelThread, chatMessageID string) (string, error) {
	if wamid, found := strings.CutPrefix(chatMessageID, thread.ChannelID+"-"); found {
		return wamid, nil
	}
	if digest, found := strings.CutPrefix(chatMessageID, thread.ChannelID+"="); found {
		return b.store.ChannelThreadMessages.InboundByDigest(ctx, thread.ChannelID, digest)
	}
	return "", nil
}

// postMeta posts body to the messages URL of the thread's business number (the manifest's reply
// URL) and returns Meta's answer when Meta took it. A failure a later post can get past is
// retryable; a refusal is a refusal.
func (b *Bridge) postMeta(ctx context.Context, thread store.ChannelThread, out outlet, body map[string]any) ([]byte, error) {
	target, _, err := out.resolved.Reply(core.ReplyValues{ProviderUnitID: thread.ProviderUnitID, ThreadParts: thread.ThreadParts})
	if err != nil {
		return nil, err
	}
	payload, err := json.Marshal(body)
	if err != nil {
		return nil, stack.Wrap(err)
	}
	line := b.graphOf(out.connection, out.scheme)
	answer, err := line.meta.Post(ctx, target, payload)
	if err != nil {
		return nil, retryable{err}
	}
	if answer.OK() {
		return answer.Body, nil
	}
	refused := metaFailure(answer)
	if answer.Response.StatusCode >= http.StatusInternalServerError || answer.Response.StatusCode == http.StatusTooManyRequests {
		return nil, retryable{refused}
	}
	switch b.refused(ctx, line.ref, line.scheme, answer.Response, answer.Body) {
	case core.OutcomeTransient, core.OutcomeRateLimited:
		return nil, retryable{refused}
	}
	b.logger.Warn("WhatsApp refused a staff event", "app_id", thread.CustomerID, "connection", thread.ConnectionID,
		"channel", thread.ChannelID, "status", answer.Response.StatusCode, "error", refused)
	return nil, refusal{refused}
}

// metaFailure names the status and Meta's error code of an answer Meta did not take, without
// Meta's message, which can hold the person's text.
func metaFailure(answer metagraph.Answer) error {
	if refused, found := metagraph.ReadRefusal(answer.Body); found {
		return stack.Wrap(fmt.Errorf("channelbridge: whatsapp answered %d, error code %d, subcode %d, fbtrace_id %s",
			answer.Response.StatusCode, refused.Code, refused.Subcode, refused.TraceID))
	}
	return stack.Wrap(fmt.Errorf("channelbridge: whatsapp answered %d", answer.Response.StatusCode))
}

// sentID is the id Meta gave a message it took, in messages[].id
// (https://developers.facebook.com/docs/whatsapp/cloud-api/guides/send-messages).
func sentID(answer []byte) (string, error) {
	var sent struct {
		Messages []struct {
			ID string `json:"id"`
		} `json:"messages"`
	}
	if err := json.Unmarshal(answer, &sent); err != nil || len(sent.Messages) == 0 || sent.Messages[0].ID == "" {
		return "", stack.Wrap(errors.New("channelbridge: whatsapp took a staff message with no message id"))
	}
	return sent.Messages[0].ID, nil
}

// taskOutcome turns err into what a reply or staff event task returns. A send held back on purpose
// returns nil. An error that no retry can fix is marked to never retry. Any other error is
// returned, so a store failure does not lose an accepted event.
func taskOutcome(err error) error {
	if err == nil || heldBack(err) {
		return nil
	}
	var refused refusal
	var kept claimKept
	if errors.As(err, &refused) || errors.As(err, &kept) || errors.Is(err, store.ErrNoConnectorConnection) ||
		errors.Is(err, store.ErrUnregisteredScheme) {
		return tasks.SkipRetry(err)
	}
	return err
}

// heldBack is whether a send was not made on purpose: the person opted out, the line may not
// send to them now, the window is closed, or the thread is gone.
func heldBack(err error) bool {
	return errors.Is(err, ErrOptedOut) || errors.Is(err, ErrHeldBack) || errors.Is(err, dlc.ErrUnpaid) ||
		errors.Is(err, store.ErrNoChannelThread) || errors.Is(err, ErrOutsideWindow)
}

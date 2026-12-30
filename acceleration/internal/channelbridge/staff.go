package channelbridge

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"net/http"
	"strconv"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"

	getstream "github.com/GetStream/getstream-go/v5"
	"github.com/prometheus/client_golang/prometheus"
	"github.com/prometheus/client_golang/prometheus/promauto"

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
	// WrittenAt is when Chat wrote the message. A message written before its thread closed is still
	// sent. A zero WrittenAt, as on a resend, holds the message back once the thread is closed.
	WrittenAt time.Time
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
	// Hold the message back if its channel is closed and it is a resend or has no written time.
	// Also hold it back if Chat wrote it after the close or during a freeze.
	if !thread.ClosedAt.IsZero() && (message.WrittenAt.IsZero() || message.Send > 0) ||
		!message.WrittenAt.IsZero() && thread.Ignores(message.WrittenAt) {
		b.MarkUndelivered(ctx, thread, message.ID, ReasonChannelClosed)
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
	// A text past WhatsApp's limit is sent as several messages, in order. Each is claimed on its
	// own, so a retry sends only the parts not sent yet. The first part carries the quote, and it
	// is the one stored for the message in store.BridgeMessages.
	var err error
	sentPart := false
	for i, part := range splitText(withFiles(whatsAppFormat(message.Text), files), whatsAppTextLimit) {
		sent := maps.Clone(body)
		sent["text"] = map[string]any{"body": part}
		partClaim := claim
		if i > 0 {
			// A resend follows a failed status, and only the first part's status is known
			// (store.BridgeMessages holds it alone), so later parts keep the first send's claims
			// and go out once. shortcut: a later part that fails is not tracked or resent; record
			// each part's wamid if long staff messages turn out to fail that way.
			partClaim = fmt.Sprintf("%s:part:%d", message.ID, i)
			delete(sent, "context")
		}
		err = b.outbound(ctx, thread, partClaim, func(ctx context.Context, out outlet) error {
			to, err := b.replyTo(ctx, thread)
			if err != nil {
				return err
			}
			sent["to"] = to
			answer, err := b.postMeta(ctx, thread, out, sent)
			if err != nil {
				return err
			}
			wamid, err := sentID(answer)
			if err != nil {
				return unreadAnswer{err}
			}
			if i > 0 {
				return nil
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
		if err != nil {
			break
		}
		sentPart = true
	}
	// The customer already has part of the message when a later part fails, or when this retry is
	// refused (opt-out or closed 24-hour window) after an earlier attempt sent the first part. The
	// message is then not marked not delivered.
	// shortcut: staff are not told a later part is missing; add a notice if this happens.
	if err != nil && !sentPart {
		var lookup error
		if sentPart, lookup = b.sentBefore(ctx, thread, message.ID); lookup != nil {
			return lookup
		}
	}
	if sentPart {
		if err != nil {
			b.logger.Warn("a staff message the customer already has part of was not sent again", "app_id", thread.CustomerID,
				"channel", thread.ChannelID, "message", message.ID, "error", err)
		}
		return taskOutcome(err)
	}
	var kept claimKept
	var refused metaRefused
	switch {
	case errors.As(err, &kept) && !kept.posted, errors.Is(err, store.ErrNoConnectorConnection):
		// Why: nothing else tells staff. A retry finds a kept claim and counts the message sent,
		// and a connection that is gone is not retried (taskOutcome).
		if err := b.NoticeNotSent(ctx, thread, message.ID); err != nil {
			b.logger.Error("could not tell staff a staff message was not sent", "channel", thread.ChannelID, "error", err)
		}
	case errors.Is(err, ErrOptedOut):
		b.MarkUndelivered(ctx, thread, message.ID, "opted_out")
	case errors.Is(err, ErrOutsideWindow):
		b.MarkUndelivered(ctx, thread, message.ID, "window_closed")
	case errors.Is(err, ErrHeldBack):
		b.MarkUndelivered(ctx, thread, message.ID, "held_back")
	case errors.Is(err, dlc.ErrUnpaid):
		b.MarkUndelivered(ctx, thread, message.ID, "unpaid")
	case errors.As(err, &refused):
		// Told as a failed status of the message is (failed), under an id of the message.
		sum := sha256.Sum256([]byte(message.ID))
		if err := b.post(ctx, thread, "whatsapp-refused-"+hex.EncodeToString(sum[:16]), failureText(refused.code), false, message.ID); err != nil {
			return chatOutcome(err)
		}
		b.MarkUndelivered(ctx, thread, message.ID, strconv.Itoa(refused.code))
	}
	return taskOutcome(err)
}

// sentBefore says whether the customer already got a send of this staff message: it has a stored
// WhatsApp row whose status is not failed (BridgeMessages.WAMID prefers such a row).
func (b *Bridge) sentBefore(ctx context.Context, thread store.ChannelThread, messageID string) (bool, error) {
	wamid, err := b.store.BridgeMessages.WAMID(ctx, thread.CustomerID, messageID)
	if err != nil || wamid == "" {
		return false, err
	}
	sent, err := b.store.BridgeMessages.Get(ctx, thread.CustomerID, wamid)
	if err != nil {
		return false, err
	}
	return sent.Status != "failed", nil
}

// DeliveryField is the custom field of a staff message the bridge did not deliver: {"status":
// "not_delivered", "reason": ...}. The reason is opted_out, window_closed, held_back (the gate
// refused it, as past a sandbox's daily limit), unpaid, not_sent (NoticeNotSent), channel_closed
// (ReasonChannelClosed) or Meta's error code. Chat later marks the channel read as the person, even
// past a message that never reached them, so the message carries this mark itself.
const DeliveryField = "bridge_delivery"

// ReasonChannelClosed is DeliveryField's reason for a staff message not sent because Chat froze
// or deleted its channel first, or wrote it while the channel was frozen.
const ReasonChannelClosed = "channel_closed"

// MarkUndelivered sets DeliveryField on a staff message, as its own author: Chat refuses a
// server-side partial update that names no user. A failure costs the mark, not the notice the
// refusal posts, so it is logged.
func (b *Bridge) MarkUndelivered(ctx context.Context, thread store.ChannelThread, chatMessageID, reason string) {
	bound, err := b.stream.ForApp(ctx, thread.CustomerID, thread.StreamAppPK)
	if err == nil {
		var got *getstream.StreamResponse[getstream.GetMessageResponse]
		got, err = bound.Client.Chat().GetMessage(ctx, chatMessageID, &getstream.GetMessageRequest{})
		if err == nil {
			author := got.Data.Message.User.ID
			_, err = bound.Client.Chat().UpdateMessagePartial(ctx, chatMessageID, &getstream.UpdateMessagePartialRequest{
				UserID: &author, Set: map[string]any{DeliveryField: map[string]any{"status": "not_delivered", "reason": reason}},
			})
		}
	}
	if err != nil {
		b.logger.Warn("could not mark a staff message not delivered", "app_id", thread.CustomerID, "channel", thread.ChannelID,
			"message", chatMessageID, "reason", reason, "error", err)
	}
}

// Staff change notices: the WhatsApp Cloud API can neither edit nor take back a business message.
const (
	editNotice   = "This edit was not delivered to WhatsApp. The customer still sees the original message."
	deleteNotice = "Deleting a message here does not remove it from WhatsApp. The customer still sees the message."
)

// NoticeStaffChange tells staff, once per message and change, that their edit or delete of a
// message already sent to WhatsApp did not reach it: a system message quoting the message. A
// message never sent, such as one deleted before its send, gets nothing: the ChatBridge worker
// sends a channel's events in the order Chat wrote them, so its send was tried first. It returns
// what SendStaffMessage does.
func (b *Bridge) NoticeStaffChange(ctx context.Context, thread store.ChannelThread, messageID string, deleted bool) error {
	if thread.ConnectorID != store.WhatsAppConnector {
		return tasks.SkipRetry(stack.Wrap(ErrNotWhatsApp))
	}
	wamid, err := b.store.BridgeMessages.WAMID(ctx, thread.CustomerID, messageID)
	if err != nil {
		return err
	}
	if wamid == "" {
		return nil
	}
	sent, err := b.store.BridgeMessages.Get(ctx, thread.CustomerID, wamid)
	if err != nil {
		return err
	}
	// The customer never got a failed message, so its edit or delete changes nothing they see.
	// (Chat hands over an edit only when the text changed, so MarkUndelivered's custom field
	// write never comes back here.)
	if sent.Status == "failed" {
		return nil
	}
	kind, text := "edited", editNotice
	if deleted {
		kind, text = "deleted", deleteNotice
	}
	sum := sha256.Sum256([]byte(messageID))
	id := "whatsapp-" + kind + "-" + hex.EncodeToString(sum[:16])
	err = b.post(ctx, thread, id, text, false, messageID)
	// Why: Chat may refuse to quote a hard-deleted message; the notice still has to reach staff.
	if deleted && refusedForGood(err) {
		err = b.post(ctx, thread, id, text, false, "")
	}
	return chatOutcome(err)
}

// SendStaffReaction sends a staff member's reaction to a message of a WhatsApp thread, or, for
// an empty emoji, a removal, once per ChatBridge event (key). WhatsApp shows one reaction of the
// business number per message, so a removal shows the latest staff reaction left on the message
// in Chat that WhatsApp has an emoji for, and takes the reaction back only when none is left. A
// reaction to a message the bridge has no WhatsApp id for is dropped. It returns what
// SendStaffMessage does.
// shortcut: an enforce_unique swap to a type with no emoji leaves the old emoji shown until a
// removal; re-read Chat on such an add too if staff report it.
func (b *Bridge) SendStaffReaction(ctx context.Context, thread store.ChannelThread, key, messageID, emoji string) error {
	if thread.ConnectorID != store.WhatsAppConnector {
		return tasks.SkipRetry(stack.Wrap(ErrNotWhatsApp))
	}
	if emoji == "" {
		left, err := b.staffReactionLeft(ctx, thread, messageID)
		if err != nil {
			return chatOutcome(err)
		}
		emoji = left
	} else {
		mapped, ok := whatsAppEmoji(emoji)
		if !ok {
			droppedReactions.Inc()
			b.logger.Info("dropped a staff reaction WhatsApp has no emoji for", "app_id", thread.CustomerID,
				"channel", thread.ChannelID, "type", emoji)
			return nil
		}
		emoji = mapped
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

// staffReactionLeft is the emoji of the latest reaction left on a Chat message that is not the
// person's own and that WhatsApp has an emoji for, or "" when none is.
// shortcut: reads only the latest 25 reactions. If all of those are from the person or have no
// WhatsApp emoji, the reaction on WhatsApp is taken back even if an older staff reaction is left;
// read the next page if staff report it.
func (b *Bridge) staffReactionLeft(ctx context.Context, thread store.ChannelThread, messageID string) (string, error) {
	bound, err := b.stream.ForApp(ctx, thread.CustomerID, thread.StreamAppPK)
	if err != nil {
		return "", err
	}
	held, err := bound.Client.Chat().QueryReactions(ctx, messageID, &getstream.QueryReactionsRequest{
		Filter: map[string]any{}, Limit: getstream.PtrTo(25),
		Sort: []getstream.SortParamRequest{{Field: getstream.PtrTo("created_at"), Direction: getstream.PtrTo(-1)}},
	})
	if err != nil {
		return "", err
	}
	person := thread.PersonUserID()
	for _, reaction := range held.Data.Reactions {
		if reaction.UserID == person {
			continue
		}
		if emoji, ok := whatsAppEmoji(reaction.Type); ok {
			return emoji, nil
		}
	}
	return "", nil
}

// reactionEmoji are Chat's default reaction types as the emoji WhatsApp takes for them.
var reactionEmoji = map[string]string{"like": "👍", "love": "❤️", "haha": "😂", "wow": "😮", "sad": "😢"}

// whatsAppEmoji is the emoji WhatsApp takes for a Chat reaction type: a default type's emoji,
// or the type itself when it is an emoji already. false is a type with none, such as a custom
// word, which Meta refuses.
func whatsAppEmoji(reactionType string) (string, bool) {
	if emoji, ok := reactionEmoji[reactionType]; ok {
		return emoji, true
	}
	// shortcut: any short run of non-ASCII runes counts as one emoji (ZWJ sequences and flags
	// are several runes); a real grapheme check if Meta refuses what passes.
	if reactionType == "" || utf8.RuneCountInString(reactionType) > 10 {
		return "", false
	}
	for _, r := range reactionType {
		if r < utf8.RuneSelf || unicode.IsLetter(r) || unicode.IsDigit(r) || unicode.IsSpace(r) {
			return "", false
		}
	}
	return reactionType, true
}

// droppedReactions counts staff reactions of a type WhatsApp has no emoji for (whatsAppEmoji).
var droppedReactions = promauto.NewCounter(prometheus.CounterOpts{
	Namespace: "router",
	Name:      "channelbridge_dropped_reactions_total",
	Help:      "Staff reactions not sent to WhatsApp because their Chat reaction type has no emoji",
})

// SendReadReceipt marks the person's messages of a WhatsApp thread read up to the one staff read
// (lastRead), which marks every earlier one read too. When lastRead is not one of the person's
// messages, such as a staff message after them, it marks the person's latest message read. It
// returns what SendStaffMessage does.
func (b *Bridge) SendReadReceipt(ctx context.Context, thread store.ChannelThread, lastRead string) error {
	return b.markRead(ctx, thread, lastRead, nil)
}

// SendTyping shows the person of a WhatsApp thread that staff is typing, which also marks their
// latest message read: WhatsApp shows the indicator only with a read receipt. A person who opted
// out is not shown it: no reply can follow. A read receipt alone still goes to them, as it
// promises nothing.
func (b *Bridge) SendTyping(ctx context.Context, thread store.ChannelThread) error {
	if thread.ConnectorID == store.WhatsAppConnector {
		_, optedOut, err := b.optedOut(ctx, thread)
		if err != nil || optedOut {
			return err
		}
	}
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
	code := answer.Response.StatusCode
	if read, found := metagraph.ReadRefusal(answer.Body); found {
		code = read.Code
	}
	return nil, refusal{metaRefused{code: code, err: refused}}
}

// metaRefused is a send Meta refused for good on its answer, with Meta's error code (the HTTP
// status when the answer names none).
type metaRefused struct {
	code int
	err  error
}

func (r metaRefused) Error() string { return r.err.Error() }
func (r metaRefused) Unwrap() error { return r.err }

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

// whatsAppTextLimit is the most characters a WhatsApp text body takes: «text.body ... Maximum
// 4096 characters» (https://developers.facebook.com/docs/whatsapp/cloud-api/reference/messages,
// text object). Meta refuses a longer one with code 100.
const whatsAppTextLimit = 4096

// splitText cuts text into parts of at most limit runes, in order, at the last line break, else
// the last space, of each part; a part with neither is cut at limit. Joined, the parts are text.
func splitText(text string, limit int) []string {
	var parts []string
	for utf8.RuneCountInString(text) > limit {
		runes := []rune(text)[:limit]
		cut := len(string(runes))
		head := text[:cut]
		if at := strings.LastIndexByte(head, '\n'); at > 0 {
			cut = at + 1
		} else if at := strings.LastIndexByte(head, ' '); at > 0 {
			cut = at + 1
		}
		parts = append(parts, text[:cut])
		text = text[cut:]
	}
	return append(parts, text)
}

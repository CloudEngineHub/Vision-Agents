package chatbridge

import (
	"context"
	"errors"
	"log/slog"
	"strconv"
	"strings"

	bridgev1 "github.com/GetStream/protocol/protobuf/bridge/v1"
	"google.golang.org/protobuf/proto"

	"github.com/GetStream/Vision-Agents/acceleration/internal/channelbridge"
	"github.com/GetStream/Vision-Agents/acceleration/internal/chatbridge/tasks"
	"github.com/GetStream/Vision-Agents/acceleration/internal/stack"
	"github.com/GetStream/Vision-Agents/acceleration/internal/store"
	"github.com/GetStream/Vision-Agents/acceleration/internal/tasks"
)

// errNotHandled is a delivery of an event nothing acts on.
var errNotHandled = errors.New("chatbridge: nothing acts on this ChatBridge event")

// Forgetter erases what the channel bridge keeps of an end user of one Stream app of a customer
// (store.ForgetUserBridge).
type Forgetter interface {
	ForgetUserBridge(ctx context.Context, appID string, streamApp int64, userID string) (store.UserSettings, error)
}

// sendAttempts is how often a channel's event is tried before it is dropped, as often as its
// task is tried (chatbridgetasks.DeliverAttempts): one that never goes would hold its channel back.
const sendAttempts = chatbridgetasks.DeliverAttempts

// errChannelBusy is returned when another task is draining the channel, or when the channel waits
// for an earlier event whose task has not run yet. The task is retried later.
var errChannelBusy = errors.New("chatbridge: the channel's events cannot be sent by this task now")

// Worker acts on the deliveries Deliver queued: it sends each staff event to the external
// thread of its channel, in the order Chat wrote a channel's events (Outbox), and erases a
// deleted user's bridge rows.
type Worker struct {
	Threads Threads
	Seen    Seen
	Sender  Sender
	Outbox  Outbox
	// Forgetter erases on UserDeleted; nil leaves the task archived.
	Forgetter Forgetter
	Logger    *slog.Logger
}

// HandleChatBridgeDelivery implements chatbridgetasks.Handler.
func (w Worker) HandleChatBridgeDelivery(ctx context.Context, task chatbridgetasks.Deliver) error {
	req := &bridgev1.DeliverRequest{}
	if err := proto.Unmarshal(task.Request, req); err != nil {
		return tasks.SkipRetry(stack.Wrap(err))
	}
	if deleted := req.GetUserDeleted(); deleted != nil {
		return w.userDeleted(ctx, task, deleted.GetUserId())
	}
	_, channelID, _ := strings.Cut(req.GetChannelCid(), ":")
	appID, _ := strconv.ParseInt(req.GetAppId(), 10, 64)
	// The task's event is ready now its hold is over; one queued before the outbox is added here.
	key := deliveryKey(appID, req)
	err := w.Outbox.Ready(ctx, &store.ChatBridgeEvent{
		Key: key, ChannelID: channelID, OccurredAt: occurredAt(req), StreamAppPK: task.StreamAppPK, Request: task.Request,
	})
	if err != nil {
		return err
	}
	again, err := w.Outbox.Drain(ctx, channelID, key, w.send)
	if err != nil {
		return err
	}
	if again > 0 {
		// Why: the drain holding the channel may have read it just before this event was ready,
		// and a head whose task was lost is sent only by a drain that runs once it is due. The
		// queue waits at least 5 minutes all the same (chatbridgetasks.DeliverHandler), so again
		// only matters when it is longer.
		return tasks.RetryAfter(errChannelBusy, again)
	}
	return nil
}

// send acts on one event of a channel as Drain hands it over. It drops the event, so the channel's
// next events still go, when the event failed for good, when it has used all sendAttempts tries
// (see Attempts), or when it arrived more than store.ChatBridgeGiveUpAfter ago.
func (w Worker) send(ctx context.Context, event store.ChatBridgeEvent) error {
	req := &bridgev1.DeliverRequest{}
	if err := proto.Unmarshal(event.Request, req); err != nil {
		w.Logger.ErrorContext(ctx, "dropped a ChatBridge event that does not parse", "key", event.Key, "error", err)
		return nil
	}
	last := (event.Counted && event.Attempts >= sendAttempts) || event.Expired
	err := w.channelEvent(ctx, event.StreamAppPK, req, last)
	if err != nil && (tasks.IsSkipRetry(err) || last) {
		w.Logger.ErrorContext(ctx, "dropped a ChatBridge event that could not be sent", "app_id", event.StreamAppPK,
			"channel", event.ChannelID, "key", event.Key, "attempts", event.Attempts+1, "error", err)
		return nil
	}
	return err
}

// channelEvent sends one staff event to the external thread of its channel. last is its last
// attempt, after which it is dropped.
func (w Worker) channelEvent(ctx context.Context, appID int64, req *bridgev1.DeliverRequest, last bool) error {
	_, channelID, _ := strings.Cut(req.GetChannelCid(), ":")
	thread, err := w.Threads.Get(ctx, channelID)
	if errors.Is(err, store.ErrNoChannelThread) {
		return nil
	}
	if err != nil {
		return err
	}
	// The channel is closed, and Chat wrote this event at or after the close, or while the channel
	// was frozen, so it is not sent. An event that Chat wrote before the close is still sent, even
	// when it was waiting in its hold when the close arrived (store.ChannelThread.Ignores).
	if thread.Ignores(occurredAt(req)) {
		if event, ok := req.GetEvent().(*bridgev1.DeliverRequest_MessageNew); ok {
			w.Sender.MarkUndelivered(ctx, thread, event.MessageNew.GetMessageId(), channelbridge.ReasonChannelClosed)
		}
		return nil
	}
	switch event := req.GetEvent().(type) {
	case *bridgev1.DeliverRequest_MessageNew:
		return w.messageNew(ctx, appID, req, thread, event.MessageNew, last)
	case *bridgev1.DeliverRequest_MessageRead:
		// The bridge marks the channel read as the person when WhatsApp says they read it
		// (channelbridge mark); Chat forwards that mark too, which is not staff reading.
		if event.MessageRead.GetUserId() == thread.PersonUserID() {
			return nil
		}
		return w.Sender.SendReadReceipt(ctx, thread, event.MessageRead.GetLastReadMessageId())
	case *bridgev1.DeliverRequest_MessageUpdated:
		return w.Sender.NoticeStaffChange(ctx, thread, event.MessageUpdated.GetMessageId(), false)
	case *bridgev1.DeliverRequest_MessageDeleted:
		return w.Sender.NoticeStaffChange(ctx, thread, event.MessageDeleted.GetMessageId(), true)
	case *bridgev1.DeliverRequest_MessageReaction:
		emoji := event.MessageReaction.GetEmoji()
		// WhatsApp takes a reaction back with an empty emoji.
		if event.MessageReaction.GetRemoved() {
			emoji = ""
		}
		return w.Sender.SendStaffReaction(ctx, thread, req.GetIdempotencyKey(), event.MessageReaction.GetMessageId(), emoji)
	}
	return nil
}

// messageNew sends a staff message unless Chat deleted it after it was queued, and counts one
// sent after a newer message of its channel. A message whose last attempt fails is told to staff.
func (w Worker) messageNew(ctx context.Context, appID int64, req *bridgev1.DeliverRequest, thread store.ChannelThread,
	message *bridgev1.MessageNew, last bool) error {
	deleted, err := w.Seen.Seen(ctx, store.DeliveryScopeChatBridgeDeleted, deletedKey(appID, message.GetMessageId()))
	if err != nil || deleted {
		return err
	}
	at := occurredAt(req)
	if at.Before(thread.BridgeSentAt) {
		outOfOrder.Inc()
		w.Logger.InfoContext(ctx, "sending a staff message after a newer one of its channel", "app_id", appID,
			"channel", thread.ChannelID, "message", message.GetMessageId())
	}
	files := make([]string, 0, len(message.GetAttachments()))
	for _, attachment := range message.GetAttachments() {
		files = append(files, attachment.GetUrl())
	}
	err = w.Sender.SendStaffMessage(ctx, thread, channelbridge.StaffMessage{
		ID: message.GetMessageId(), Text: message.GetText(), Files: files, ReplyTo: message.GetReplyToMessageId(),
		CallbackData: message.GetCallbackData(), StreamAppPK: appID, WrittenAt: at,
	})
	if err != nil {
		// Chat was answered ACCEPTED and does not retry, so staff are told when the message is
		// dropped. A failure for good is not: SendStaffMessage tells staff of a send Meta refuses.
		if last && !tasks.IsSkipRetry(err) {
			if err := w.Sender.NoticeNotSent(ctx, thread, message.GetMessageId()); err != nil {
				w.Logger.ErrorContext(ctx, "could not tell staff a staff message was not sent", "channel", thread.ChannelID, "error", err)
			}
		}
		return err
	}
	if err := w.Threads.SetBridgeSent(ctx, thread.ChannelID, at); err != nil {
		w.Logger.WarnContext(ctx, "could not record when a sent staff message was written", "channel", thread.ChannelID, "error", err)
	}
	return nil
}

// userDeleted erases the channel bridge's rows of a Chat user deleted in the task's app: the
// threads of a bridged person who writes as that user, and the rows of their numbers, in that
// Stream app alone. A user the bridge knows nothing of erases nothing. The deployment's own app
// has no customer to erase in: every user deleted there is one, so it is only logged.
func (w Worker) userDeleted(ctx context.Context, task chatbridgetasks.Deliver, userID string) error {
	if task.CustomerID == "" {
		w.Logger.InfoContext(ctx, "nothing to erase for a Chat user deleted in the deployment's own app", "app_id", task.StreamAppPK)
		return nil
	}
	if w.Forgetter == nil || userID == "" {
		return tasks.SkipRetry(errNotHandled)
	}
	counts, err := w.Forgetter.ForgetUserBridge(ctx, task.CustomerID, task.StreamAppPK, userID)
	if err != nil {
		return err
	}
	w.Logger.InfoContext(ctx, "erased the channel bridge rows of a deleted Chat user", "app_id", task.StreamAppPK,
		"threads", counts.Threads, "members", counts.ThreadMembers, "episodes", counts.Episodes,
		"deliveries", counts.Deliveries, "link_failures", counts.LinkFailures)
	return nil
}

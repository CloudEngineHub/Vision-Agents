package chatbridge

import (
	"context"
	"errors"
	"log/slog"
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

// Worker acts on the deliveries Deliver queued: it sends each staff event to the external
// thread of its channel, and erases a deleted user's bridge rows.
type Worker struct {
	Threads Threads
	Seen    Seen
	Sender  Sender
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
	thread, err := w.Threads.Get(ctx, channelID)
	if errors.Is(err, store.ErrNoChannelThread) {
		return nil
	}
	if err != nil {
		return err
	}
	// Chat froze or deleted the channel after the event was queued.
	if !thread.ClosedAt.IsZero() {
		return nil
	}
	switch event := req.GetEvent().(type) {
	case *bridgev1.DeliverRequest_MessageNew:
		return w.messageNew(ctx, task, req, thread, event.MessageNew)
	case *bridgev1.DeliverRequest_MessageRead:
		return w.Sender.SendReadReceipt(ctx, thread, event.MessageRead.GetLastReadMessageId())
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
// sent after a newer message of its channel.
func (w Worker) messageNew(ctx context.Context, task chatbridgetasks.Deliver, req *bridgev1.DeliverRequest, thread store.ChannelThread,
	message *bridgev1.MessageNew) error {
	deleted, err := w.Seen.Seen(ctx, store.DeliveryScopeChatBridgeDeleted, deletedKey(task.StreamAppPK, message.GetMessageId()))
	if err != nil || deleted {
		return err
	}
	at := occurredAt(req)
	if at.Before(thread.BridgeSentAt) {
		outOfOrder.Inc()
		w.Logger.InfoContext(ctx, "sending a staff message after a newer one of its channel", "app_id", task.StreamAppPK,
			"channel", thread.ChannelID, "message", message.GetMessageId())
	}
	files := make([]string, 0, len(message.GetAttachments()))
	for _, attachment := range message.GetAttachments() {
		files = append(files, attachment.GetUrl())
	}
	err = w.Sender.SendStaffMessage(ctx, thread, channelbridge.StaffMessage{
		ID: message.GetMessageId(), Text: message.GetText(), Files: files, ReplyTo: message.GetReplyToMessageId(),
		CallbackData: message.GetCallbackData(), StreamAppPK: task.StreamAppPK,
	})
	if err != nil {
		// Chat was answered ACCEPTED and does not retry, so on the last attempt staff are told.
		if retried, ok := tasks.RetryCount(ctx); ok && !tasks.IsSkipRetry(err) {
			if most, _ := tasks.MaxRetry(ctx); retried >= most {
				if err := w.Sender.NoticeNotSent(ctx, thread, message.GetMessageId()); err != nil {
					w.Logger.ErrorContext(ctx, "could not tell staff a staff message was not sent", "channel", thread.ChannelID, "error", err)
				}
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

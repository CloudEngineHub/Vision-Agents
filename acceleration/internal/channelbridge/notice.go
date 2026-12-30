package channelbridge

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"time"

	getstream "github.com/GetStream/getstream-go/v5"
	"github.com/prometheus/client_golang/prometheus"
	"github.com/prometheus/client_golang/prometheus/promauto"

	bridgetasks "github.com/GetStream/Vision-Agents/acceleration/internal/channelbridge/tasks"
	"github.com/GetStream/Vision-Agents/acceleration/internal/conversation"
	"github.com/GetStream/Vision-Agents/acceleration/internal/dlc"
	"github.com/GetStream/Vision-Agents/acceleration/internal/stack"
	"github.com/GetStream/Vision-Agents/acceleration/internal/store"
	"github.com/GetStream/Vision-Agents/acceleration/internal/tasks"
)

// A notice is a system message that the bridge writes into a thread channel when the external
// thread stops or starts being reachable, so staff know their messages are not delivered. Each
// state is one bit of store.ChannelThread.Notices, which holds the state last announced, so a
// change is announced once and not once per message.
type notice struct {
	bit int16
	// on and off name the announcement of the state starting and ending, for the message id
	// and the metric.
	on, off string
	// text is the message for the state starting or ending, given the channel's label.
	text func(label string, on bool) string
}

var (
	// noticeWindow is the provider's reply window closed: WhatsApp takes no free text 24 hours
	// after the person last wrote (windowClosed).
	noticeWindow = notice{bit: 1, on: "window_closed", off: "window_reopened", text: func(label string, on bool) string {
		if on {
			return label + " 24-hour window closed. Messages won't be delivered until the customer writes again."
		}
		return "The customer replied. " + label + " messages can be delivered again."
	}}
	// noticeOptOut is a person the thread reaches opted out of the channel (optedOut). It names
	// nobody: in a group anyone in it silences it (silenced).
	noticeOptOut = notice{bit: 2, on: "opted_out", off: "opted_in", text: func(label string, on bool) string {
		if on {
			return "A member of this chat opted out of " + label + " messages. Messages won't be delivered."
		}
		return label + " messages can be delivered again."
	}}
)

// noticeSource is the value a notice carries under conversation.SourceField. It marks the message
// as the router's own, so the message hook never answers it and the conversation's history leaves
// it out (conversation.SourceOf). It is not SourceAgent, so nobody reads a notice as something the
// agent said.
const noticeSource = "bridge_notice"

// noticeAttempts bounds how often announce reads the thread again after another writer
// announced something between its read and its write.
const noticeAttempts = 3

// state is a notice's name, low cardinality: the metric's state label.
var (
	notices = promauto.NewCounterVec(prometheus.CounterOpts{
		Namespace: "router",
		Name:      "channelbridge_state_notice_total",
		Help:      "System messages the channel bridge wrote into thread channels, by the state announced",
	}, []string{"state"})
	// reason is one of refusalReason's fixed values.
	refusedReplies = promauto.NewCounterVec(prometheus.CounterOpts{
		Namespace: "router",
		Name:      "channelbridge_refused_total",
		Help:      "Replies the channel bridge did not send to their external thread, by the reason",
	}, []string{"reason"})
)

// announce moves the announced state of n in a thread channel to on, and writes one system message
// into the channel when that changes it. The message is written before the state is recorded, under
// an id made of the announcement's count and name, so a write whose answer was lost is written once
// when tried again (conversation.AlreadyWritten).
//
// The state is recorded only if the count is still the one that was read
// (store.ChannelThreads.SetNotices). When two routers announce the same change, both write the same
// id and one records it. A different change is read again and written under the next count; the
// message the losing router wrote stays, so staff can see that notice twice. shortcut: rare and
// seen by staff only; lock the thread's notices if it shows up.
func (b *Bridge) announce(ctx context.Context, channelID string, n notice, on bool) error {
	for range noticeAttempts {
		thread, err := b.store.ChannelThreads.Get(ctx, channelID)
		if err != nil {
			return err
		}
		if (thread.Notices&n.bit != 0) == on {
			return nil
		}
		name := n.off
		if on {
			name = n.on
		}
		if err := b.post(ctx, thread, fmt.Sprintf("%s-notice-%d-%s", thread.ChannelID, thread.NoticeSeq+1, name),
			n.text(episodeSources[thread.ConnectorID].label, on), !on, ""); err != nil {
			return err
		}
		set, err := b.store.ChannelThreads.SetNotices(ctx, thread.ChannelID, thread.NoticeSeq, thread.Notices^n.bit)
		if err != nil {
			return err
		}
		if set {
			notices.WithLabelValues(name).Inc()
			b.logger.Info("announced a state of a thread channel", "connector", thread.ConnectorID,
				"app_id", thread.CustomerID, "channel", thread.ChannelID, "state", name)
			return nil
		}
	}
	return stack.Wrap(fmt.Errorf("channelbridge: the notices of %s kept changing", channelID))
}

// post writes a system message into a thread channel as its agent user (openThread), with the
// router's mark, quoting the Chat message quoted unless it is "". silent is a message that
// neither pushes nor counts as unread: one that says the thread is reachable again needs
// nobody's attention. A notice never reaches the external thread: Chat's bridge client skips
// type system, and the message hook skips the router's mark.
func (b *Bridge) post(ctx context.Context, thread store.ChannelThread, id, text string, silent bool, quoted string) error {
	bound, err := b.stream.ForApp(ctx, thread.CustomerID, thread.StreamAppPK)
	if err != nil {
		return err
	}
	request := &getstream.SendMessageRequest{
		Message: getstream.MessageRequest{ID: &id, Text: &text, UserID: &thread.ChannelID, Type: getstream.PtrTo("system"),
			Silent: &silent, Custom: skipBridge(thread, map[string]any{conversation.SourceField: noticeSource})},
	}
	if quoted != "" {
		request.Message.QuotedMessageID = &quoted
	}
	_, err = bound.Client.Chat().SendMessage(ctx, thread.ChannelType(), thread.ChannelID, request)
	if err != nil && !conversation.AlreadyWritten(err) {
		return stack.Wrap(err)
	}
	return nil
}

// reopenWindow runs after a person's message is written into a window connector's thread: the
// window announced closed is announced open, the window's end is scheduled from this message,
// and written on the person's member of the channel (bridge.window_expires_at) for staff to
// see. A failure costs the notice or the field, not the message, so it is logged.
func (b *Bridge) reopenWindow(ctx context.Context, target streamThread, thread store.ChannelThread, log *slog.Logger) {
	window := episodeSources[thread.ConnectorID].window
	if !b.staffed(thread) || window == 0 {
		return
	}
	end := thread.LastInboundAt.Add(window).UTC().Format(time.RFC3339Nano)
	if _, err := target.client.Chat().UpdateMemberPartial(ctx, thread.ChannelType(), thread.ChannelID, &getstream.UpdateMemberPartialRequest{
		UserID: &target.author, Set: map[string]any{"bridge": map[string]any{"window_expires_at": end}},
	}); err != nil {
		log.Warn("could not write the end of a thread's window on the person's member", "error", err)
	}
	if thread.Notices&noticeWindow.bit != 0 {
		if err := b.announce(ctx, thread.ChannelID, noticeWindow, false); err != nil {
			log.Warn("could not announce a thread's reopened window", "error", err)
		}
	}
	if err := b.scheduleWindowClose(ctx, thread); err != nil {
		log.Warn("could not schedule the end of a thread's window", "error", err)
	}
}

// scheduleWindowClose schedules CloseWindow at the end of a thread's window, from its last
// inbound message. The task id names the end, so the same end is scheduled once and a later
// message schedules one of its own.
func (b *Bridge) scheduleWindowClose(ctx context.Context, thread store.ChannelThread) error {
	// Why: a router built without the async runtime (Options.Tasks nil, as in older tests) has no
	// timers; its replies are refused past the window all the same.
	if b.tasks == nil {
		return nil
	}
	due := thread.LastInboundAt.Add(episodeSources[thread.ConnectorID].window)
	_, err := b.tasks.Publish(ctx, bridgetasks.WindowClose{ChannelID: thread.ChannelID}, tasks.WithProcessAt(due),
		tasks.WithTaskID(fmt.Sprintf("channelbridge:window_close:%s:%d", thread.ChannelID, due.Unix())))
	if errors.Is(err, tasks.ErrTaskIDConflict) {
		return nil
	}
	return err
}

// CloseWindow announces that a thread channel's reply window closed, if it did. It runs as the
// channelbridge:window_close task, at the end scheduleWindowClose set, and checks the window again
// at that time. If the person wrote since, the end moved, so it schedules the new end. A message
// the worker never writes, such as a voice note on a revision that reads none (markInbound), moves
// the end without a task of its own. A manifest with an after_window template sends that template
// past the window (windowClosed), so nothing is announced.
func (b *Bridge) CloseWindow(ctx context.Context, channelID string) error {
	// Why: a task queued while ChatBridge ran can run after chat.bridge_callers is unset (the
	// rollback step); it ends as a no-op instead of posting, writing or sending.
	if !b.chatBridge {
		return nil
	}
	thread, err := b.store.ChannelThreads.Get(ctx, channelID)
	// Why: the thread was erased (the person's data deleted) after the timer was set; there is no
	// channel to announce in.
	if errors.Is(err, store.ErrNoChannelThread) {
		return nil
	}
	// A thread channel Chat froze or deleted is one staff no longer write in, and an agent
	// channel one they never do (staffed).
	if err != nil || !thread.ClosedAt.IsZero() || !b.staffed(thread) {
		return err
	}
	if thread.LastInboundAt.Add(episodeSources[thread.ConnectorID].window).After(time.Now()) {
		return b.scheduleWindowClose(ctx, thread)
	}
	out, err := b.connectionOf(ctx, thread)
	// Why: the customer removed the line since; no retry finds it again.
	if errors.Is(err, store.ErrNoConnectorConnection) {
		return nil
	}
	if err != nil || !windowClosed(thread, out.resolved) {
		return err
	}
	return b.announce(ctx, thread.ChannelID, noticeWindow, true)
}

// announceOptOuts announces, after a person's STOP or START on thread, whether each of the
// customer's threads with the same thread key on the connector is opted out now: on WhatsApp
// and SMS those are every line's threads with the person; a chat's key is the chat. A failure
// costs the notice, not the keyword, so it is logged.
func (b *Bridge) announceOptOuts(ctx context.Context, thread store.ChannelThread) {
	if !b.chatBridge {
		return
	}
	log := b.logger.With("connector", thread.ConnectorID, "app_id", thread.CustomerID, "channel", thread.ChannelID)
	threads, err := b.store.ChannelThreads.ByThreadKey(ctx, thread.CustomerID, thread.ConnectorID, thread.ThreadKey)
	if err != nil {
		log.Warn("could not read the threads to announce an opt-out in", "error", err)
		return
	}
	for _, reached := range threads {
		if !b.staffed(reached) {
			continue
		}
		_, optedOut, err := b.optedOut(ctx, reached)
		if err == nil {
			err = b.announce(ctx, reached.ChannelID, noticeOptOut, optedOut)
		}
		if err != nil {
			log.Warn("could not announce an opt-out", "announced_in", reached.ChannelID, "error", err)
		}
	}
}

// staffed is whether staff write in thread's channel through ChatBridge: a bridge channel where
// ChatBridge runs. An agent channel, of an app without the bridge type or linked before ChatBridge
// ran, holds only the agent, so it gets no staff notice or window field, as before ChatBridge.
func (b *Bridge) staffed(thread store.ChannelThread) bool {
	return b.chatBridge && thread.ChannelType() == store.BridgeChannelType
}

// announceRefusal announces the state a send on the shared send path (outbound: an agent's
// reply or a staff message) was refused for, opted out or window closed, when the thread
// channel does not show it yet. A failure costs the notice, not the refusal, so it is logged.
func (b *Bridge) announceRefusal(ctx context.Context, thread store.ChannelThread, err error) {
	if !b.staffed(thread) {
		return
	}
	n := noticeWindow
	switch {
	case errors.Is(err, ErrOptedOut):
		n = noticeOptOut
	case errors.Is(err, ErrOutsideWindow):
	default:
		return
	}
	// Why: a thread linked before notices existed has no window_close timer and no announced
	// opt-out, so its staff would type into a closed channel with no notice.
	if thread.Notices&n.bit != 0 {
		return
	}
	if err := b.announce(ctx, thread.ChannelID, n, true); err != nil {
		b.logger.Warn("could not announce the state a send was refused for", "connector", thread.ConnectorID,
			"app_id", thread.CustomerID, "channel", thread.ChannelID, "error", err)
	}
}

// refusedReply counts a reply refusesReply or the window kept from its thread, by reason; any
// other error is no refusal and is not counted.
func refusedReply(err error) {
	if reason := refusalReason(err); reason != "" {
		refusedReplies.WithLabelValues(reason).Inc()
	}
}

// refusalReason is the metric's reason for a refused reply, or "" for an error that is no
// refusal.
func refusalReason(err error) string {
	switch {
	case errors.Is(err, ErrOptedOut):
		return "opted_out"
	case errors.Is(err, ErrHeldBack):
		return "held_back"
	case errors.Is(err, dlc.ErrUnpaid):
		return "unpaid"
	case errors.Is(err, ErrOutsideWindow):
		return "outside_window"
	}
	return ""
}

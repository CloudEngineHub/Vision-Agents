//go:build integration

package api

import (
	"context"
	"log/slog"
	"net/http"
	"strconv"
	"time"

	bridgev1 "github.com/GetStream/protocol/protobuf/bridge/v1"
	"google.golang.org/protobuf/proto"

	"github.com/GetStream/Vision-Agents/acceleration/internal/channelbridge"
	"github.com/GetStream/Vision-Agents/acceleration/internal/chatbridge"
	"github.com/GetStream/Vision-Agents/acceleration/internal/chatbridge/tasks"
	"github.com/GetStream/Vision-Agents/acceleration/internal/store"
	"github.com/GetStream/Vision-Agents/acceleration/internal/tasks"
)

// Staff write in a WhatsApp thread channel in Chat, and Chat hands each event to the router over
// ChatBridge, which queues it; the worker here is the one that acts on the queued events, on the
// suite's bridge and its Meta.

// staffThread has a person write on the test's number and waits for the agent's answer, so the
// thread is linked and its window open. It returns the thread and the person's message's id.
func (s *WhatsAppChannelSuite) staffThread() (store.ChannelThread, string) {
	person := s.digits()
	message := s.text(person, "Hi")
	s.Require().Equal(http.StatusOK, s.deliver(s.delivery(s.unit, message)))
	thread, err := s.store.ChannelThreads.Get(context.Background(), s.threadChannel(person))
	s.Require().NoError(err)
	s.took(1)
	return thread, message["id"].(string)
}

// handled has the worker act on one event of thread's channel, as the task Deliver queued.
func (s *WhatsAppChannelSuite) handled(thread store.ChannelThread, req *bridgev1.DeliverRequest) error {
	req.ChannelCid = "agent:" + thread.ChannelID
	return s.worked(thread, req)
}

// userDeleted has the worker act on Chat deleting userID in thread's app: an app-level event,
// with no channel.
func (s *WhatsAppChannelSuite) userDeleted(thread store.ChannelThread, userID string) error {
	return s.worked(thread, &bridgev1.DeliverRequest{
		IdempotencyKey: s.utils.uuid(), OccurredAtMs: time.Now().UnixMilli(),
		Event: &bridgev1.DeliverRequest_UserDeleted{UserDeleted: &bridgev1.UserDeleted{UserId: userID}},
	})
}

// worked has the worker act on req in thread's app, as the task Deliver queued.
func (s *WhatsAppChannelSuite) worked(thread store.ChannelThread, req *bridgev1.DeliverRequest) error {
	return s.workedIn(context.Background(), thread, req)
}

// workedIn is worked on ctx, which may carry the task's attempt (tasks.WithMeta).
func (s *WhatsAppChannelSuite) workedIn(ctx context.Context, thread store.ChannelThread, req *bridgev1.DeliverRequest) error {
	payload, err := proto.Marshal(req)
	s.Require().NoError(err)
	worker := chatbridge.Worker{
		Threads: s.store.ChannelThreads, Seen: s.store.DeliveriesSeen, Forgetter: s.store,
		Sender: s.bridge.(*channelbridge.Bridge), Logger: slog.New(slog.DiscardHandler),
	}
	return worker.HandleChatBridgeDelivery(ctx, chatbridgetasks.Deliver{
		StreamAppPK: thread.StreamAppPK, CustomerID: thread.CustomerID, Request: payload,
	})
}

func staffMessage(message *bridgev1.MessageNew) *bridgev1.DeliverRequest {
	return &bridgev1.DeliverRequest{
		IdempotencyKey: message.GetMessageId(), OccurredAtMs: time.Now().UnixMilli(),
		Event: &bridgev1.DeliverRequest_MessageNew{MessageNew: message},
	}
}

// sentBody is the JSON of the index-th message Meta took.
func (s *WhatsAppChannelSuite) sentBody(index int) string {
	return s.took(index + 1)[index].body
}

func (s *WhatsAppChannelSuite) TestAStaffMessageIsSentAsTextAndItsWAMIDIsKept() {
	one := s.utils.uuid()
	thread, _ := s.staffThread()

	s.Require().NoError(s.handled(thread, staffMessage(&bridgev1.MessageNew{MessageId: one, Text: "We ship it in blue."})))

	s.JSONEq(`{"messaging_product": "whatsapp", "recipient_type": "individual", "to": "+`+thread.ThreadKey+`",
		"type": "text", "text": {"body": "We ship it in blue."}}`, s.sentBody(1))
	wamid, err := s.store.BridgeMessages.WAMID(context.Background(), s.customerID(), one)
	s.Require().NoError(err)
	s.Equal(s.meta.sentID(2), wamid)
}

// Catches a staff send whose 2xx answer names no message releasing its claim: Meta may have
// posted the message, so the retry of its task must not send it a second time.
func (s *WhatsAppChannelSuite) TestAStaffMessageAnsweredWithABodyTheBridgeCannotReadKeepsItsClaim() {
	one := s.utils.uuid()
	thread, _ := s.staffThread()
	before := len(s.meta.sent())
	s.meta.mu.Lock()
	s.meta.textRefusal = &metaRefusal{status: http.StatusOK, body: `{"messaging_product": "whatsapp"}`}
	s.meta.mu.Unlock()
	_ = s.handled(thread, staffMessage(&bridgev1.MessageNew{MessageId: one, Text: "We ship it in blue."}))
	s.meta.mu.Lock()
	s.meta.textRefusal = nil
	s.meta.mu.Unlock()

	_ = s.handled(thread, staffMessage(&bridgev1.MessageNew{MessageId: one, Text: "We ship it in blue."}))

	s.Never(func() bool { return len(s.meta.sent()) > before }, dropped, 20*time.Millisecond, "the message went to Meta again")
}

// The WhatsApp send carries text alone, so an attachment is its link after the text.
func (s *WhatsAppChannelSuite) TestAStaffMessagesAttachmentsAreLinksAfterItsText() {
	one := s.utils.uuid()
	thread, _ := s.staffThread()

	s.Require().NoError(s.handled(thread, staffMessage(&bridgev1.MessageNew{MessageId: one, Text: "Here it is", Attachments: []*bridgev1.Attachment{
		{Type: "image", Url: "https://cdn.example/blue.jpg", MimeType: "image/jpeg"},
		{Type: "file", Url: "https://cdn.example/sizes.pdf", MimeType: "application/pdf"},
	}})))

	s.JSONEq(`{"messaging_product": "whatsapp", "recipient_type": "individual", "to": "+`+thread.ThreadKey+`",
		"type": "text", "text": {"body": "Here it is\n\nhttps://cdn.example/blue.jpg\nhttps://cdn.example/sizes.pdf"}}`, s.sentBody(1))
}

func (s *WhatsAppChannelSuite) TestAStaffReplyQuotesThePersonsWhatsAppMessageAndCarriesTheCallbackData() {
	one := s.utils.uuid()
	thread, person := s.staffThread()

	s.Require().NoError(s.handled(thread, staffMessage(&bridgev1.MessageNew{
		MessageId: one, Text: "Yes", ReplyToMessageId: thread.ChannelID + "-" + person, CallbackData: "ticket-7",
	})))

	s.JSONEq(`{"messaging_product": "whatsapp", "recipient_type": "individual", "to": "+`+thread.ThreadKey+`",
		"type": "text", "text": {"body": "Yes"}, "context": {"message_id": "`+person+`"},
		"biz_opaque_callback_data": "ticket-7"}`, s.sentBody(1))
}

func (s *WhatsAppChannelSuite) TestAStaffReplyToAStaffMessageQuotesItsWAMID() {
	one, two := s.utils.uuid(), s.utils.uuid()
	thread, _ := s.staffThread()
	s.Require().NoError(s.handled(thread, staffMessage(&bridgev1.MessageNew{MessageId: one, Text: "One"})))
	s.took(2)

	s.Require().NoError(s.handled(thread, staffMessage(&bridgev1.MessageNew{MessageId: two, Text: "Two", ReplyToMessageId: one})))

	s.JSONEq(`{"messaging_product": "whatsapp", "recipient_type": "individual", "to": "+`+thread.ThreadKey+`",
		"type": "text", "text": {"body": "Two"}, "context": {"message_id": "`+s.meta.sentID(2)+`"}}`, s.sentBody(2))
}

func (s *WhatsAppChannelSuite) TestAStaffReactionIsSentAndTakenBack() {
	thread, person := s.staffThread()
	reaction := func(key string, removed bool) *bridgev1.DeliverRequest {
		return &bridgev1.DeliverRequest{IdempotencyKey: key, Event: &bridgev1.DeliverRequest_MessageReaction{
			MessageReaction: &bridgev1.MessageReaction{MessageId: thread.ChannelID + "-" + person, Emoji: "👍", Removed: removed},
		}}
	}

	s.Require().NoError(s.handled(thread, reaction(s.utils.uuid(), false)))
	s.Require().NoError(s.handled(thread, reaction(s.utils.uuid(), true)))

	s.JSONEq(`{"messaging_product": "whatsapp", "recipient_type": "individual", "to": "+`+thread.ThreadKey+`",
		"type": "reaction", "reaction": {"message_id": "`+person+`", "emoji": "👍"}}`, s.sentBody(1))
	s.JSONEq(`{"messaging_product": "whatsapp", "recipient_type": "individual", "to": "+`+thread.ThreadKey+`",
		"type": "reaction", "reaction": {"message_id": "`+person+`", "emoji": ""}}`, s.sentBody(2))
}

func (s *WhatsAppChannelSuite) TestAStaffReadMarksThePersonsMessageRead() {
	thread, person := s.staffThread()

	s.Require().NoError(s.handled(thread, &bridgev1.DeliverRequest{IdempotencyKey: s.utils.uuid(), Event: &bridgev1.DeliverRequest_MessageRead{
		MessageRead: &bridgev1.MessageRead{UserId: "staff", LastReadMessageId: thread.ChannelID + "-" + person},
	}}))

	s.JSONEq(`{"messaging_product": "whatsapp", "status": "read", "message_id": "`+person+`"}`, s.sentBody(1))
}

func (s *WhatsAppChannelSuite) TestStaffTypingMarksThePersonsLatestMessageReadWithTheIndicator() {
	thread, person := s.staffThread()

	s.Require().NoError(s.bridge.(*channelbridge.Bridge).SendTyping(context.Background(), thread))

	s.JSONEq(`{"messaging_product": "whatsapp", "status": "read", "message_id": "`+person+`",
		"typing_indicator": {"type": "text"}}`, s.sentBody(1))
}

// Catches a MessageNew sent although its delete came first, while it waited in the queue.
func (s *WhatsAppChannelSuite) TestAStaffMessageDeletedBeforeItsSendIsNotSent() {
	one := s.utils.uuid()
	thread, _ := s.staffThread()
	_, err := s.store.DeliveriesSeen.First(context.Background(), store.DeliveryScopeChatBridgeDeleted,
		strconv.FormatInt(thread.StreamAppPK, 10)+":"+one)
	s.Require().NoError(err)

	s.Require().NoError(s.handled(thread, staffMessage(&bridgev1.MessageNew{MessageId: one, Text: "Oops"})))

	s.Never(func() bool { return len(s.meta.sent()) > 1 }, dropped, 20*time.Millisecond)
}

// Catches a send to a channel Chat froze after the event was queued.
func (s *WhatsAppChannelSuite) TestAStaffMessageInAFrozenChannelIsNotSent() {
	one := s.utils.uuid()
	thread, _ := s.staffThread()
	s.Require().NoError(s.store.ChannelThreads.SetClosed(context.Background(), thread.ChannelID, time.Now()))

	s.Require().NoError(s.handled(thread, staffMessage(&bridgev1.MessageNew{MessageId: one, Text: "Closed"})))

	s.Never(func() bool { return len(s.meta.sent()) > 1 }, dropped, 20*time.Millisecond)
}

// Meta refuses free text past the 24-hour window, so it is not sent, and the task ends.
func (s *WhatsAppChannelSuite) TestAStaffMessagePastTheWindowIsNotSent() {
	one := s.utils.uuid()
	thread, _ := s.staffThread()
	s.pastTheWindow(thread.ChannelID)

	s.Require().NoError(s.handled(thread, staffMessage(&bridgev1.MessageNew{MessageId: one, Text: "Late"})))
	s.Require().NoError(s.handled(thread, staffMessage(&bridgev1.MessageNew{MessageId: s.utils.uuid(), Text: "Later"})))

	s.Never(func() bool { return len(s.meta.sent()) > 1 }, dropped, 20*time.Millisecond)
	// A thread whose window timer never ran, as one linked before notices, still shows it once.
	s.Equal([]string{windowClosedNotice}, s.noticeTexts(thread.ChannelID))
}

func (s *WhatsAppChannelSuite) TestAStaffMessageToAPersonWhoOptedOutIsNotSentAndIsLogged() {
	one := s.utils.uuid()
	thread, _ := s.staffThread()
	s.Require().Equal(http.StatusOK, s.deliver(s.received(s.unit, thread.ThreadKey, "STOP")))
	s.took(2)

	s.Require().NoError(s.handled(thread, staffMessage(&bridgev1.MessageNew{MessageId: one, Text: "Still there?"})))

	s.Never(func() bool { return len(s.meta.sent()) > 2 }, dropped, 20*time.Millisecond)
	s.Contains(s.logged.String(), "dropped a reply to a thread whose person opted out")
}

// Catches a send counted as in order although Chat wrote a later message of the channel first.
func (s *WhatsAppChannelSuite) TestAStaffMessageOlderThanTheLastSentIsStillSent() {
	one, two := s.utils.uuid(), s.utils.uuid()
	thread, _ := s.staffThread()
	now := time.Now()
	newer := staffMessage(&bridgev1.MessageNew{MessageId: two, Text: "Second"})
	newer.OccurredAtMs = now.UnixMilli()
	older := staffMessage(&bridgev1.MessageNew{MessageId: one, Text: "First"})
	older.OccurredAtMs = now.Add(-time.Second).UnixMilli()

	s.Require().NoError(s.handled(thread, newer))
	s.Require().NoError(s.handled(thread, older))

	sent := s.took(3)
	s.Equal([]string{"Second", "First"}, []string{sent[1].text, sent[2].text})
	stored, err := s.store.ChannelThreads.Get(context.Background(), thread.ChannelID)
	s.Require().NoError(err)
	s.Equal(now.UnixMilli(), stored.BridgeSentAt.UnixMilli(), "the newest sent time stays")
}

// Chat deleting the user a WhatsApp person writes as erases their thread and the WhatsApp ids of
// the staff messages sent to them; deleting another user erases nothing. Defects caught: the
// delete left archived and unacted on, or it erasing a person it does not name.
func (s *WhatsAppChannelSuite) TestAChatUserDeleteErasesTheBridgedPersonsRows() {
	ctx, one := context.Background(), s.utils.uuid()
	thread, _ := s.staffThread()
	s.Require().NoError(s.handled(thread, staffMessage(&bridgev1.MessageNew{MessageId: one, Text: "Hello"})))
	s.took(2)

	s.Require().NoError(s.userDeleted(thread, s.utils.uuid()))
	_, err := s.store.ChannelThreads.Get(ctx, thread.ChannelID)
	s.Require().NoError(err, "another user's delete keeps the thread")

	s.Require().NoError(s.userDeleted(thread, person(thread)))

	_, err = s.store.ChannelThreads.Get(ctx, thread.ChannelID)
	s.ErrorIs(err, store.ErrNoChannelThread)
	wamid, err := s.store.BridgeMessages.WAMID(ctx, s.customerID(), one)
	s.Require().NoError(err)
	s.Empty(wamid, "the sent message's WhatsApp id is erased with the person's number")
}

// Catches a staff message lost in silence: Chat was answered ACCEPTED and does not retry, so when
// the last attempt of its task fails, staff are told; an earlier attempt that fails tells no one.
func (s *WhatsAppChannelSuite) TestAStaffMessageNotSentOnItsLastAttemptIsNoticed() {
	thread, _ := s.staffThread()
	id := s.utils.uuid()
	s.meta.textRefusal = &metaRefusal{status: http.StatusInternalServerError, body: `{"error": {"message": "synthetic failure", "code": 1}}`}
	req := staffMessage(&bridgev1.MessageNew{MessageId: id, Text: "We ship it in blue."})
	req.ChannelCid = "agent:" + thread.ChannelID

	early := s.workedIn(tasks.WithMeta(context.Background(), tasks.Meta{Retried: 3, MaxRetry: 12}), thread, req)
	noticedEarly := len(s.notices(thread.ChannelID))
	last := s.workedIn(tasks.WithMeta(context.Background(), tasks.Meta{Retried: 12, MaxRetry: 12}), thread, req)

	s.Error(early)
	s.Error(last)
	s.Zero(noticedEarly, "an attempt that will be retried tells no one")
	notices := s.notices(thread.ChannelID)
	s.Require().Len(notices, 1)
	s.Equal("Not delivered to WhatsApp: the message could not be sent. Send it again to retry.", notices[0]["text"])
	s.Equal(id, notices[0]["quoted_message_id"])
}

// Defect: a store that failed for a moment as a staff message was claimed dropped it for good:
// its task was marked never to retry, so a message Chat was answered ACCEPTED for never reached
// WhatsApp, and staff were not told.
func (s *WhatsAppChannelSuite) TestAStaffMessageWhoseClaimFailsIsSentOnARetry() {
	thread, _ := s.staffThread()
	req := staffMessage(&bridgev1.MessageNew{MessageId: s.utils.uuid(), Text: "We ship it in blue."})
	s.failFirstQueries(`INSERT INTO "channel_thread_messages"`, 1)

	first := s.handled(thread, req)
	s.Require().Error(first)
	s.False(tasks.IsSkipRetry(first), "a store failure is retried")
	s.Require().NoError(s.handled(thread, req))

	s.Contains(s.sentBody(1), "We ship it in blue.")
}

// Defect: a staff message whose send failed and whose claim could not then be released was
// retried, and the retry found the claim and counted it sent: it never reached WhatsApp, and
// staff were not told. It is told at once instead, as nothing would send it.
func (s *WhatsAppChannelSuite) TestAStaffMessageWhoseClaimIsNotReleasedIsNoticed() {
	thread, _ := s.staffThread()
	id := s.utils.uuid()
	s.meta.textRefusal = &metaRefusal{status: http.StatusInternalServerError, body: `{"error": {"message": "synthetic failure", "code": 1}}`}
	req := staffMessage(&bridgev1.MessageNew{MessageId: id, Text: "We ship it in blue."})
	s.failFirstQueries(`message_id = '`+id+`'`, 1)

	err := s.handled(thread, req)

	s.True(tasks.IsSkipRetry(err), "a retry would find the claim, so the message is dropped: %v", err)
	s.Equal([]string{"Not delivered to WhatsApp: the message could not be sent. Send it again to retry."}, s.noticeTexts(thread.ChannelID))
}

// A user deleted in the deployment's own app has nothing to erase: the task ends, with no
// failure for Sentry, and erases nothing.
func (s *WhatsAppChannelSuite) TestAChatUserDeleteInTheDeploymentsAppEndsQuietly() {
	thread, _ := s.staffThread()
	payload, err := proto.Marshal(&bridgev1.DeliverRequest{
		IdempotencyKey: s.utils.uuid(), OccurredAtMs: time.Now().UnixMilli(),
		Event: &bridgev1.DeliverRequest_UserDeleted{UserDeleted: &bridgev1.UserDeleted{UserId: person(thread)}},
	})
	s.Require().NoError(err)
	worker := chatbridge.Worker{
		Threads: s.store.ChannelThreads, Seen: s.store.DeliveriesSeen, Forgetter: s.store,
		Sender: s.bridge.(*channelbridge.Bridge), Logger: slog.New(slog.DiscardHandler),
	}

	err = worker.HandleChatBridgeDelivery(context.Background(), chatbridgetasks.Deliver{StreamAppPK: thread.StreamAppPK, Deployment: true, Request: payload})

	s.Require().NoError(err)
	_, err = s.store.ChannelThreads.Get(context.Background(), thread.ChannelID)
	s.Require().NoError(err, "nothing is erased")
}

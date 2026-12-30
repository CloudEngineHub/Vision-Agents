//go:build integration

package api

import (
	"context"
	"encoding/json"
	"fmt"
	"log/slog"
	"net/http"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"
	"unicode/utf8"

	getstream "github.com/GetStream/getstream-go/v5"
	bridgev1 "github.com/GetStream/protocol/protobuf/bridge/v1"
	"github.com/google/uuid"
	"google.golang.org/protobuf/proto"

	"github.com/GetStream/Vision-Agents/acceleration/internal/channelbridge"
	"github.com/GetStream/Vision-Agents/acceleration/internal/chatbridge"
	"github.com/GetStream/Vision-Agents/acceleration/internal/chatbridge/tasks"
	"github.com/GetStream/Vision-Agents/acceleration/internal/dlc"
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
	req.ChannelCid = thread.CID()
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
		Threads: s.store.ChannelThreads, Seen: s.store.DeliveriesSeen, Outbox: s.store.ChatBridgeOutbox, Forgetter: s.store,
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

// Defect: every removal took the business number's reaction back, though WhatsApp shows one per
// message and another staff reaction was still on it in Chat. A removal shows the latest staff
// reaction left, and takes it back only when none is: the person's own does not count.
func (s *WhatsAppChannelSuite) TestARemovedStaffReactionShowsTheOneLeft() {
	ctx := context.Background()
	thread, person := s.staffThread()
	messageID := thread.ChannelID + "-" + person
	bound, err := s.stream.ForApp(ctx, thread.CustomerID, thread.StreamAppPK)
	s.Require().NoError(err)
	react := func(user, reactionType string) {
		_, err := bound.Client.Chat().SendReaction(ctx, messageID, &getstream.SendReactionRequest{
			Reaction: getstream.ReactionRequest{Type: reactionType, UserID: &user},
		})
		s.Require().NoError(err)
	}
	unreact := func(user, reactionType string) {
		_, err := bound.Client.Chat().DeleteReaction(ctx, messageID, reactionType, &getstream.DeleteReactionRequest{UserID: &user})
		s.Require().NoError(err)
		s.Require().NoError(s.handled(thread, &bridgev1.DeliverRequest{IdempotencyKey: s.utils.uuid(), Event: &bridgev1.DeliverRequest_MessageReaction{
			MessageReaction: &bridgev1.MessageReaction{MessageId: messageID, Emoji: reactionType, Removed: true},
		}}))
	}
	react("staff-a", "love")
	react("staff-b", "like")
	react("staff-c", "wow")
	react(thread.PersonUserID(), "haha")

	unreact("staff-a", "love")
	unreact("staff-c", "wow")
	unreact("staff-b", "like")

	shown := func(index int, emoji string) {
		s.JSONEq(`{"messaging_product": "whatsapp", "recipient_type": "individual", "to": "+`+thread.ThreadKey+`",
			"type": "reaction", "reaction": {"message_id": "`+person+`", "emoji": "`+emoji+`"}}`, s.sentBody(index))
	}
	shown(1, "😮") // the latest of the two left
	shown(2, "👍")
	shown(3, "")
}

// Chat's reaction types are words; WhatsApp takes an emoji, and refuses a word.
func (s *WhatsAppChannelSuite) TestAStaffReactionOfAChatTypeIsSentAsItsEmojiAndAWordIsDropped() {
	thread, person := s.staffThread()
	reaction := func(reactionType string) *bridgev1.DeliverRequest {
		return &bridgev1.DeliverRequest{IdempotencyKey: s.utils.uuid(), Event: &bridgev1.DeliverRequest_MessageReaction{
			MessageReaction: &bridgev1.MessageReaction{MessageId: thread.ChannelID + "-" + person, Emoji: reactionType},
		}}
	}

	s.Require().NoError(s.handled(thread, reaction("love")))
	s.Require().NoError(s.handled(thread, reaction("thumbs-up-custom")))
	s.Require().NoError(s.handled(thread, reaction("🎉")))

	s.JSONEq(`{"messaging_product": "whatsapp", "recipient_type": "individual", "to": "+`+thread.ThreadKey+`",
		"type": "reaction", "reaction": {"message_id": "`+person+`", "emoji": "❤️"}}`, s.sentBody(1))
	s.JSONEq(`{"messaging_product": "whatsapp", "recipient_type": "individual", "to": "+`+thread.ThreadKey+`",
		"type": "reaction", "reaction": {"message_id": "`+person+`", "emoji": "🎉"}}`, s.sentBody(2))
	s.Never(func() bool { return len(s.meta.sent()) > 3 }, dropped, 20*time.Millisecond, "the word was sent")
}

// The bridge marks the channel read as the person when WhatsApp says they read a staff message;
// Chat forwards that mark like any other, and it is not staff reading the person's messages.
func (s *WhatsAppChannelSuite) TestTheWhatsAppPersonsOwnReadIsNotSentBack() {
	thread, person := s.staffThread()

	s.Require().NoError(s.handled(thread, &bridgev1.DeliverRequest{IdempotencyKey: s.utils.uuid(), Event: &bridgev1.DeliverRequest_MessageRead{
		MessageRead: &bridgev1.MessageRead{UserId: thread.PersonUserID(), LastReadMessageId: thread.ChannelID + "-" + person},
	}}))

	s.Never(func() bool { return len(s.meta.sent()) > 1 }, dropped, 20*time.Millisecond, "the person's own read went to Meta")
}

// A WhatsApp thread lives in a channel of Chat's bridge type, the one Chat forwards staff events
// of, with the person as a member, so receipts marked as them count. Every message the bridge
// writes there carries skip_bridge, so Chat does not send the person's own message back.
func (s *WhatsAppChannelSuite) TestAWhatsAppThreadIsABridgeChannelThePersonIsAMemberOf() {
	thread, _ := s.staffThread()

	s.Equal(store.BridgeChannelType+":"+thread.ChannelID, thread.CID())
	_, agentChannel := s.chat.Channel("agent:" + thread.ChannelID)
	s.False(agentChannel, "an agent channel was made for the thread")
	s.Contains(s.chat.Members(thread.CID()), thread.PersonUserID())
	delivered := s.chat.Delivered(thread.CID())
	s.Require().NotEmpty(delivered)
	s.Equal(true, delivered[0][channelbridge.SkipBridgeField], "the person's message")
}

// A thread made before the person was a member gets them on their next message.
func (s *WhatsAppChannelSuite) TestAPersonMissingFromTheirThreadIsAddedOnTheirNextMessage() {
	thread, _ := s.staffThread()
	_, err := s.chat.Client.Chat().UpdateChannel(context.Background(), thread.ChannelType(), thread.ChannelID,
		&getstream.UpdateChannelRequest{RemoveMembers: []string{thread.PersonUserID()}})
	s.Require().NoError(err)
	s.Require().NotContains(s.chat.Members(thread.CID()), thread.PersonUserID())

	s.Require().Equal(http.StatusOK, s.deliver(s.delivery(s.unit, s.text(thread.ThreadKey, "Still there?"))))

	s.Eventually(func() bool { return slices.Contains(s.chat.Members(thread.CID()), thread.PersonUserID()) },
		settleFor, 10*time.Millisecond)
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

// A person who opted out is not shown staff typing: no reply can follow it.
func (s *WhatsAppChannelSuite) TestStaffTypingIsNotShownToAPersonWhoOptedOut() {
	thread, _ := s.staffThread()
	s.Require().NoError(s.store.OptOuts.Insert(context.Background(), &store.OptOut{
		CustomerID: s.customerID(), Recipient: "+" + thread.ThreadKey, Channel: "whatsapp", Source: "api",
	}))

	s.Require().NoError(s.bridge.(*channelbridge.Bridge).SendTyping(context.Background(), thread))

	s.Never(func() bool { return len(s.meta.sent()) > 1 }, dropped, 20*time.Millisecond)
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
// A staff message Chat wrote before the freeze, which the worker takes after it, is still sent:
// the worker passes when Chat wrote it. Catches a worker that leaves WrittenAt out, which the
// fake sender of the chatbridge tests never reads.
func (s *WhatsAppChannelSuite) TestAStaffMessageWrittenBeforeTheFreezeIsSentAfterIt() {
	thread, _ := s.staffThread()
	frozenAt := time.Now()
	s.Require().NoError(s.store.ChannelThreads.SetState(context.Background(), thread.ChannelID, store.ChannelFrozen, frozenAt))
	one := s.utils.uuid()
	req := staffMessage(&bridgev1.MessageNew{MessageId: one, Text: "Goodbye"})
	req.OccurredAtMs = frozenAt.Add(-500 * time.Millisecond).UnixMilli()

	s.Require().NoError(s.handled(thread, req))

	s.JSONEq(`{"messaging_product": "whatsapp", "recipient_type": "individual", "to": "+`+thread.ThreadKey+`",
		"type": "text", "text": {"body": "Goodbye"}}`, s.sentBody(1))
}

// A staff message Chat wrote after the freeze (UseFrozenChannel) is not sent, and it says so on
// itself, as a refused one does.
func (s *WhatsAppChannelSuite) TestAStaffMessageInAFrozenChannelIsNotSent() {
	thread, _ := s.staffThread()
	s.Require().NoError(s.store.ChannelThreads.SetState(context.Background(), thread.ChannelID, store.ChannelFrozen, time.Now()))
	one := s.staffWritten(thread, "Closed")

	s.Require().NoError(s.handled(thread, staffMessage(&bridgev1.MessageNew{MessageId: one, Text: "Closed"})))

	s.Never(func() bool { return len(s.meta.sent()) > 1 }, dropped, 20*time.Millisecond)
	s.Equal(map[string]any{"status": "not_delivered", "reason": "channel_closed"}, s.bridgeDelivery(thread, one))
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
// the last attempt fails and the message is dropped, staff are told; an earlier attempt that
// fails tells no one.
func (s *WhatsAppChannelSuite) TestAStaffMessageNotSentOnItsLastAttemptIsNoticed() {
	thread, _ := s.staffThread()
	id := s.staffWritten(thread, "We ship it in blue.")
	s.meta.textRefusal = &metaRefusal{status: http.StatusInternalServerError, body: `{"error": {"message": "synthetic failure", "code": 1}}`}
	req := staffMessage(&bridgev1.MessageNew{MessageId: id, Text: "We ship it in blue."})
	req.ChannelCid = "agent:" + thread.ChannelID

	for range chatbridgetasks.DeliverAttempts - 1 {
		s.Require().Error(s.worked(thread, req))
	}
	noticedEarly := len(s.notices(thread.ChannelID))
	last := s.worked(thread, req)

	s.Zero(noticedEarly, "an attempt that will be retried tells no one")
	s.NoError(last, "the last attempt drops the message, so the channel's next ones still go")
	notices := s.notices(thread.ChannelID)
	s.Require().Len(notices, 1)
	s.Equal("Not delivered to WhatsApp: the message could not be sent. Send it again to retry.", notices[0]["text"])
	s.Equal(id, notices[0]["quoted_message_id"])
	s.Equal(map[string]any{"status": "not_delivered", "reason": "not_sent"}, s.bridgeDelivery(thread, id),
		"the message says it was not delivered, as a refused one does")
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
	id := s.staffWritten(thread, "We ship it in blue.")
	s.meta.textRefusal = &metaRefusal{status: http.StatusInternalServerError, body: `{"error": {"message": "synthetic failure", "code": 1}}`}
	req := staffMessage(&bridgev1.MessageNew{MessageId: id, Text: "We ship it in blue."})
	s.failFirstQueries(`kind = 'reply' AND message_id = '`+id+`'`, 1)

	err := s.handled(thread, req)

	s.NoError(err, "a retry would find the claim, so the message is dropped")
	s.Equal([]string{"Not delivered to WhatsApp: the message could not be sent. Send it again to retry."}, s.noticeTexts(thread.ChannelID))
}

// A long staff message whose later part keeps failing reached the person in part: the notice
// on its last attempt says so, not "send it again", which would repeat the part they have.
func (s *WhatsAppChannelSuite) TestALongMessageWhoseLaterPartKeepsFailingIsNoticedAsPartlySent() {
	thread, _ := s.staffThread()
	text := strings.Repeat("a", 4096) + " and the rest"
	id := s.staffWritten(thread, text)
	s.meta.mu.Lock()
	s.meta.textRefusal = &metaRefusal{status: http.StatusInternalServerError, body: `{"error": {"message": "synthetic failure", "code": 1}}`}
	s.meta.textRefusalOf = "and the rest"
	s.meta.mu.Unlock()
	req := staffMessage(&bridgev1.MessageNew{MessageId: id, Text: text})
	req.ChannelCid = "agent:" + thread.ChannelID

	for range chatbridgetasks.DeliverAttempts {
		_ = s.worked(thread, req)
	}

	s.Len(s.meta.sent(), 2, "the person's answer and the first part, once")
	s.Equal([]string{"Only the start of this message was delivered to WhatsApp: the rest could not be sent. Send the end of it again as a new message."},
		s.noticeTexts(thread.ChannelID))
	s.Nil(s.bridgeDelivery(thread, id), "the person has part of it, so it is not marked undelivered")
}

// Defect: a staff message the gate held back (a sandbox's recipients, or an organization that may
// not pay) was dropped with no mark, so staff saw it as sent and later read.
func (s *WhatsAppChannelSuite) TestAStaffMessageTheGateHoldsBackIsMarkedNotDelivered() {
	thread, _ := s.staffThread()
	s.holdSandbox(dlc.Sandbox{Enabled: true, Recipients: 2, MessagesPerDay: 30})
	id := s.staffWritten(thread, "Still there?")

	s.Require().NoError(s.handled(thread, staffMessage(&bridgev1.MessageNew{MessageId: id, Text: "Still there?"})))

	s.Equal(map[string]any{"status": "not_delivered", "reason": "held_back"}, s.bridgeDelivery(thread, id))
}

// Defect: a staff message whose connection was deleted was dropped as a failure for good, which
// tells staff nothing (the last-attempt notice skips one), so staff believed it was sent.
func (s *WhatsAppChannelSuite) TestAStaffMessageWhoseConnectionIsGoneIsNoticed() {
	thread, _ := s.staffThread()
	s.Require().NoError(s.store.ConnectorConnections.Delete(context.Background(), thread.CustomerID, thread.ConnectionID))
	id := s.staffWritten(thread, "Still there?")

	err := s.handled(thread, staffMessage(&bridgev1.MessageNew{MessageId: id, Text: "Still there?"}))

	s.NoError(err, "dropped: retrying finds no connection either")
	s.Equal([]string{"Not delivered to WhatsApp: the message could not be sent. Send it again to retry."}, s.noticeTexts(thread.ChannelID))
	s.Equal(map[string]any{"status": "not_delivered", "reason": "not_sent"}, s.bridgeDelivery(thread, id))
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

// Defect: a person who writes again after Chat deleted (or deactivated) the user they wrote as
// was written under the same id, which Chat refuses for good, so their message was lost. They
// are written as a new user, and the old id is never used again.
func (s *WhatsAppChannelSuite) TestAPersonWhoseChatUserWasRemovedIsWrittenAsANewUser() {
	for _, how := range []string{"deleted", "deactivated"} {
		ctx := context.Background()
		thread, _ := s.staffThread()
		old := person(thread)
		s.chat.RemoveUser(old, how)
		if how == "deleted" {
			s.Require().NoError(s.userDeleted(thread, old))
		}

		s.Require().Equal(http.StatusOK, s.deliver(s.delivery(s.unit, s.text(thread.ThreadKey, "I'm back"))), how)

		channel := s.threadChannel(thread.ThreadKey)
		var written map[string]any
		s.Require().Eventually(func() bool {
			for _, message := range s.chat.Stored(channel) {
				if message["text"] == "I'm back" {
					written = message
					return true
				}
			}
			return false
		}, settleFor, 10*time.Millisecond, "the returning person's message was never written (%s)", how)
		now, err := s.store.ChannelThreads.Get(ctx, channel)
		s.Require().NoError(err)
		s.NotEqual(old, written["user_id"], how)
		s.Equal(now.PersonUserID(), written["user_id"], how)
		// Chat deleting the new user erases the thread as it did the old one's.
		s.Require().NoError(s.userDeleted(now, now.PersonUserID()))
		_, err = s.store.ChannelThreads.Get(ctx, channel)
		s.ErrorIs(err, store.ErrNoChannelThread, how)
	}
}

// staffWritten writes a staff member's message into thread's channel in Chat, as staff do
// before Chat hands it to the router, and returns its id.
func (s *WhatsAppChannelSuite) staffWritten(thread store.ChannelThread, text string) string {
	id, staff := s.utils.uuid(), "staff-"+s.utils.uuid()
	_, err := s.chat.Client.Chat().SendMessage(context.Background(), thread.ChannelType(), thread.ChannelID,
		&getstream.SendMessageRequest{Message: getstream.MessageRequest{ID: &id, Text: &text, UserID: &staff}})
	s.Require().NoError(err)
	return id
}

// delivery is a staff message's bridge_delivery custom data in Chat, nil when it has none.
func (s *WhatsAppChannelSuite) bridgeDelivery(thread store.ChannelThread, id string) any {
	for _, message := range s.chat.Stored(thread.ChannelID) {
		if message["id"] == id {
			custom, _ := message["custom"].(map[string]any)
			return custom["bridge_delivery"]
		}
	}
	return nil
}

// Defect: a staff message the router refused because the person opted out, or the window had
// closed, later showed as read in Chat once the person read the channel; staff could not tell
// it never left. The message itself says it was not delivered, and why.
func (s *WhatsAppChannelSuite) TestARefusedStaffMessageIsMarkedNotDelivered() {
	optedOut, _ := s.staffThread()
	s.Require().Equal(http.StatusOK, s.deliver(s.received(s.unit, optedOut.ThreadKey, "STOP")))
	s.took(2)
	refused := s.staffWritten(optedOut, "Still there?")
	s.Require().NoError(s.handled(optedOut, staffMessage(&bridgev1.MessageNew{MessageId: refused, Text: "Still there?"})))

	late, _ := s.staffThread()
	s.pastTheWindow(late.ChannelID)
	tooLate := s.staffWritten(late, "Late")
	s.Require().NoError(s.handled(late, staffMessage(&bridgev1.MessageNew{MessageId: tooLate, Text: "Late"})))

	s.Equal(map[string]any{"status": "not_delivered", "reason": "opted_out"}, s.bridgeDelivery(optedOut, refused))
	s.Equal(map[string]any{"status": "not_delivered", "reason": "window_closed"}, s.bridgeDelivery(late, tooLate))
}

// A staff message Meta reports failed for good says so on itself too, with Meta's code.
func (s *WhatsAppChannelSuite) TestAStaffMessageMetaFailedIsMarkedNotDelivered() {
	thread, _ := s.staffThread()
	id := s.staffWritten(thread, "We ship it in blue.")
	s.Require().NoError(s.handled(thread, staffMessage(&bridgev1.MessageNew{MessageId: id, Text: "We ship it in blue."})))
	s.took(2)

	s.Equal(http.StatusOK, s.deliver(s.statusOf(s.meta.sentID(2), "failed", 131026)))

	s.Equal(map[string]any{"status": "not_delivered", "reason": "131026"}, s.bridgeDelivery(thread, id))
}

// changed is Chat handing over a staff edit (deleted false) or delete of messageID.
func changed(messageID string, deleted bool) *bridgev1.DeliverRequest {
	req := &bridgev1.DeliverRequest{IdempotencyKey: uuid.NewString(), OccurredAtMs: time.Now().UnixMilli()}
	if deleted {
		req.Event = &bridgev1.DeliverRequest_MessageDeleted{MessageDeleted: &bridgev1.MessageDeleted{MessageId: messageID}}
	} else {
		req.Event = &bridgev1.DeliverRequest_MessageUpdated{MessageUpdated: &bridgev1.MessageUpdated{MessageId: messageID, Text: "We ship it in red."}}
	}
	return req
}

// Defect: a staff edit or delete of a message already on WhatsApp changed nothing there and
// told nobody, so staff believed the customer saw the edit or lost the message. Each posts one
// notice quoting the message, however often Chat hands it over; nothing goes to WhatsApp.
func (s *WhatsAppChannelSuite) TestAStaffEditOrDeleteOfASentMessageIsNoticedOnce() {
	thread, id, _ := s.sentStaffMessage()

	for range 2 {
		s.Require().NoError(s.handled(thread, changed(id, false)))
		s.Require().NoError(s.handled(thread, changed(id, true)))
	}

	notices := s.notices(thread.ChannelID)
	s.Require().Len(notices, 2)
	s.Equal([]string{
		"This edit was not delivered to WhatsApp. The customer still sees the original message.",
		"Deleting a message here does not remove it from WhatsApp. The customer still sees the message.",
	}, s.noticeTexts(thread.ChannelID))
	s.Equal(id, notices[0]["quoted_message_id"])
	s.Equal(id, notices[1]["quoted_message_id"])
	s.Never(func() bool { return len(s.meta.sent()) > 2 }, dropped, 20*time.Millisecond)
}

// A change of a message never sent to WhatsApp, such as one the bridge refused, has nothing to
// warn about.
func (s *WhatsAppChannelSuite) TestAChangeOfAMessageNeverSentIsNotNoticed() {
	thread, _ := s.staffThread()

	s.Require().NoError(s.handled(thread, changed(s.utils.uuid(), false)))
	s.Require().NoError(s.handled(thread, changed(s.utils.uuid(), true)))

	s.Empty(s.notices(thread.ChannelID))
}

// reacted is the person's reaction to the WhatsApp message wamid, shaped as Meta's reaction
// webhook reference: an empty emoji takes it back.
func (s *WhatsAppChannelSuite) reacted(person, wamid, emoji string) []byte {
	message := s.message(person, "reaction")
	message["reaction"] = map[string]any{"message_id": wamid, "emoji": emoji}
	return s.delivery(s.unit, message)
}

// Defect: a person's WhatsApp reaction never reached Chat. It is written as the person on the
// Chat message of the WhatsApp message it names, a staff message or their own, as Chat's type
// where one has that emoji, marked skip_bridge so Chat does not send it back to WhatsApp; an
// empty emoji takes it back.
func (s *WhatsAppChannelSuite) TestAPersonsReactionIsWrittenIntoChatAndTakenBack() {
	thread, _ := s.staffThread()
	staff := s.staffWritten(thread, "We ship it in blue.")
	s.Require().NoError(s.handled(thread, staffMessage(&bridgev1.MessageNew{MessageId: staff, Text: "We ship it in blue."})))
	s.took(2)
	var own string
	for _, message := range s.chat.Stored(thread.ChannelID) {
		if message["text"] == "Hi" {
			own = message["id"].(string)
		}
	}
	s.Require().NotEmpty(own)
	ownWAMID := strings.TrimPrefix(own, thread.ChannelID+"-")

	s.Require().Equal(http.StatusOK, s.deliver(s.reacted(thread.ThreadKey, s.meta.sentID(2), "❤️")))
	s.Require().Equal(http.StatusOK, s.deliver(s.reacted(thread.ThreadKey, ownWAMID, "🙏")))

	mark := map[string]any{channelbridge.SkipBridgeField: true}
	s.Equal([]map[string]any{{"type": "love", "user_id": person(thread), "custom": mark}}, s.chat.Reactions(staff))
	s.Equal([]map[string]any{{"type": "🙏", "user_id": person(thread), "custom": mark}}, s.chat.Reactions(own))

	s.Require().Equal(http.StatusOK, s.deliver(s.reacted(thread.ThreadKey, s.meta.sentID(2), "")))

	s.Empty(s.chat.Reactions(staff))
	s.Len(s.chat.Reactions(own), 1)
}

// replying is the person's text that replies to the WhatsApp message wamid, with Meta's
// «"context": {"from", "id"}».
func (s *WhatsAppChannelSuite) replying(person, wamid, text string) []byte {
	message := s.text(person, text)
	message["context"] = map[string]any{"from": "15550783881", "id": wamid}
	return s.delivery(s.unit, message)
}

// writtenText is the Chat message of thread with text, once the worker wrote it.
func (s *WhatsAppChannelSuite) writtenText(thread store.ChannelThread, text string) map[string]any {
	var found map[string]any
	s.Require().Eventually(func() bool {
		for _, message := range s.chat.Stored(thread.ChannelID) {
			if message["text"] == text {
				found = message
				return true
			}
		}
		return false
	}, settleFor, 10*time.Millisecond, "%q was never written", text)
	return found
}

// Defect: a person's WhatsApp reply arrived in Chat as a plain message, its quote dropped. It
// quotes the Chat message of the WhatsApp message it replies to, a staff message or their own;
// one Chat has no message for, such as a template, is written without a quote.
func (s *WhatsAppChannelSuite) TestAPersonsReplyQuotesTheChatMessageItRepliesTo() {
	thread, _ := s.staffThread()
	staff := s.staffWritten(thread, "We ship it in blue.")
	s.Require().NoError(s.handled(thread, staffMessage(&bridgev1.MessageNew{MessageId: staff, Text: "We ship it in blue."})))
	s.took(2)
	own := s.writtenText(thread, "Hi")["id"].(string)

	s.Require().Equal(http.StatusOK, s.deliver(s.replying(thread.ThreadKey, s.meta.sentID(2), "And in red?")))
	s.Require().Equal(http.StatusOK, s.deliver(s.replying(thread.ThreadKey, strings.TrimPrefix(own, thread.ChannelID+"-"), "As I said")))
	s.Require().Equal(http.StatusOK, s.deliver(s.replying(thread.ThreadKey, "wamid."+s.utils.uuid(), "About that offer")))

	s.Equal(staff, s.writtenText(thread, "And in red?")["quoted_message_id"])
	s.Equal(own, s.writtenText(thread, "As I said")["quoted_message_id"])
	s.Nil(s.writtenText(thread, "About that offer")["quoted_message_id"])
}

// Defect: a staff message Meta refused on the send itself (a 400, such as 131030 or a text too
// long) left staff with nothing, while the same failure reported later by a status got a notice
// and a mark. Both now get them, once per message, and the send is not tried again.
func (s *WhatsAppChannelSuite) TestAStaffMessageMetaRefusesOnTheSendGetsANoticeAndAMark() {
	thread, _ := s.staffThread()
	named := s.staffWritten(thread, "Hello there")
	unnamed := s.staffWritten(thread, "And again")
	s.meta.mu.Lock()
	s.meta.textRefusal = &metaRefusal{status: http.StatusBadRequest, body: `{"error": {"message": "synthetic refusal", "code": 131047}}`}
	s.meta.mu.Unlock()
	_ = s.handled(thread, staffMessage(&bridgev1.MessageNew{MessageId: named, Text: "Hello there"}))
	_ = s.handled(thread, staffMessage(&bridgev1.MessageNew{MessageId: named, Text: "Hello there"}))
	s.meta.mu.Lock()
	s.meta.textRefusal = &metaRefusal{status: http.StatusBadRequest, body: `{"error": {"message": "synthetic refusal", "code": 131030}}`}
	s.meta.mu.Unlock()
	_ = s.handled(thread, staffMessage(&bridgev1.MessageNew{MessageId: unnamed, Text: "And again"}))

	notices := s.notices(thread.ChannelID)
	s.Require().Len(notices, 2)
	s.Equal("Not delivered to WhatsApp: the 24-hour reply window has closed.", notices[0]["text"])
	s.Equal(named, notices[0]["quoted_message_id"])
	s.Equal("Not delivered to WhatsApp: this number isn't one of the business's allowed test recipients.", notices[1]["text"])
	s.Equal(unnamed, notices[1]["quoted_message_id"])
	s.Equal(map[string]any{"status": "not_delivered", "reason": "131047"}, s.bridgeDelivery(thread, named))
	s.Equal(map[string]any{"status": "not_delivered", "reason": "131030"}, s.bridgeDelivery(thread, unnamed))
}

// Catches Meta's message or title in a staff notice: either can quote the person's number or
// text. A refusal on the send and a failed status of a code with no fixed text say the code alone.
func (s *WhatsAppChannelSuite) TestANoticeOfAnUnknownCodeLeavesMetasWordsOut() {
	thread, _ := s.staffThread()
	refused := s.staffWritten(thread, "Hello there")
	failed := s.staffWritten(thread, "And again")
	s.meta.mu.Lock()
	s.meta.textRefusal = &metaRefusal{status: http.StatusBadRequest,
		body: `{"error": {"message": "(#132999) Recipient +` + thread.ThreadKey + ` refused", "code": 132999}}`}
	s.meta.mu.Unlock()
	_ = s.handled(thread, staffMessage(&bridgev1.MessageNew{MessageId: refused, Text: "Hello there"}))
	s.meta.mu.Lock()
	s.meta.textRefusal = nil
	s.meta.mu.Unlock()
	s.Require().NoError(s.handled(thread, staffMessage(&bridgev1.MessageNew{MessageId: failed, Text: "And again"})))
	status := strings.Replace(string(s.statusOf(s.meta.sentID(len(s.meta.sent())), "failed", 132998)),
		`"title":"synthetic"`, `"title":"Recipient +`+thread.ThreadKey+` failed"`, 1)

	s.Equal(http.StatusOK, s.deliver([]byte(status)))

	s.Equal([]string{"Not delivered to WhatsApp (error 132999).", "Not delivered to WhatsApp (error 132998)."},
		s.noticeTexts(thread.ChannelID))
}

// Defect: a staff text over WhatsApp's 4096 characters (Chat takes 5000) went to Meta in one
// piece, which Meta refuses with code 100. It goes as several messages, in order, each within the
// limit, quoting only in the first; a repeat of the task sends nothing again.
func (s *WhatsAppChannelSuite) TestALongStaffMessageIsSentInPartsInOrder() {
	thread, _ := s.staffThread()
	text := strings.Repeat("Ninety nine bottles on the wall. ", 140) + "\n" + strings.Repeat("x", 4500)
	id := s.staffWritten(thread, text)
	quoted := s.writtenText(thread, "Hi")["id"].(string)

	s.Require().NoError(s.handled(thread, staffMessage(&bridgev1.MessageNew{MessageId: id, Text: text, ReplyToMessageId: quoted})))
	s.Require().NoError(s.handled(thread, staffMessage(&bridgev1.MessageNew{MessageId: id, Text: text, ReplyToMessageId: quoted})))

	took := s.took(4)
	var joined string
	for i, message := range took[1:] {
		var sent struct {
			Text struct {
				Body string `json:"body"`
			} `json:"text"`
			Context map[string]any `json:"context"`
		}
		s.Require().NoError(json.Unmarshal([]byte(message.body), &sent))
		s.LessOrEqual(utf8.RuneCountInString(sent.Text.Body), 4096)
		joined += sent.Text.Body
		s.Equal(i == 0, sent.Context != nil, "part %d", i)
	}
	s.Equal(text, joined)
}

// Defect: a person's STOP, and everything they wrote after it ("sorry, wrong button, I still need
// my refund"), never reached Chat, so staff never learnt the person was still there. An opt-out
// stops what is sent to them, not what they send: each is written into the channel, in order, and
// no agent answers any of them.
func (s *WhatsAppChannelSuite) TestAPersonsStopAndWhatTheyWriteAfterItReachStaff() {
	thread, _ := s.staffThread()

	s.Require().Equal(http.StatusOK, s.deliver(s.received(s.unit, thread.ThreadKey, "STOP")))
	s.Require().Equal(http.StatusOK, s.deliver(s.received(s.unit, thread.ThreadKey, "sorry, wrong button, I still need my refund")))
	s.writtenText(thread, "sorry, wrong button, I still need my refund")

	var texts []string
	for _, message := range s.chat.Stored(thread.ChannelID) {
		if message["type"] != "system" && message["user_id"] == person(thread) {
			texts = append(texts, message["text"].(string))
		}
	}
	s.Equal([]string{"Hi", "STOP", "sorry, wrong button, I still need my refund"}, texts)
	s.took(2)
	time.Sleep(300 * time.Millisecond)
	s.meta.mu.Lock()
	defer s.meta.mu.Unlock()
	s.Len(s.meta.messages, 2, "only the agent's first answer and the STOP confirmation are sent")
}

// Defect: a person writing while Chat erased their user moved the thread to a new user first
// (personGone), so the erasure that landed after it, by the old user's id, matched no thread and
// left the thread, the number and the old channel behind. The erasure wins: the old user's id
// still finds the thread, whichever came first.
func (s *WhatsAppChannelSuite) TestAnErasureThatLandsAfterThePersonWroteAgainStillErasesTheThread() {
	ctx := context.Background()
	thread, _ := s.staffThread()
	old := person(thread)
	s.chat.RemoveUser(old, "deleted")

	s.Require().Equal(http.StatusOK, s.deliver(s.delivery(s.unit, s.text(thread.ThreadKey, "Are you there?"))))
	s.Require().Eventually(func() bool {
		now, err := s.store.ChannelThreads.Get(ctx, thread.ChannelID)
		return err == nil && now.PersonUserID() != old
	}, settleFor, 10*time.Millisecond, "the person never moved to a new user")
	s.Require().NoError(s.userDeleted(thread, old))

	_, err := s.store.ChannelThreads.Get(ctx, thread.ChannelID)
	s.ErrorIs(err, store.ErrNoChannelThread)
}

// Defect: a STOP was recorded only when the inbound worker reached it, after Meta's webhook was
// answered, so a staff message sent in between still went out. The opt-out is recorded before
// the webhook is answered: right after the answer, a staff message is refused.
func (s *WhatsAppChannelSuite) TestAStopIsRecordedBeforeItsWebhookIsAnswered() {
	for range 10 {
		person := s.digits()
		s.Require().Equal(http.StatusOK, s.deliver(s.received(s.unit, person, "STOP")))
		s.Equal(1, s.liveOptOuts("+"+person), "recorded when the webhook was answered")
	}
}

// Defect: a voice note, a sticker, a location, a contact card, an unsupported message or a video
// without a caption showed nothing in Chat, so staff never knew the person wrote. Each is written
// as a placeholder text (whatsapp.yaml revision 12); its content is not carried.
func (s *WhatsAppChannelSuite) TestAMessageTheBridgeCannotCarryShowsAsAPlaceholder() {
	thread, _ := s.staffThread()
	for kind, body := range map[string]map[string]any{
		"audio":       {"mime_type": "audio/ogg; codecs=opus", "id": "400000000000001", "voice": true},
		"sticker":     {"mime_type": "image/webp", "id": "400000000000002", "animated": false},
		"location":    {"latitude": 52.37, "longitude": 4.89},
		"contacts":    nil,
		"unsupported": nil,
		"video":       {"mime_type": "video/mp4", "id": "400000000000003"},
	} {
		message := map[string]any{"from": thread.ThreadKey, "id": "wamid." + s.utils.uuid(), "timestamp": "1762250000", "type": kind}
		if body != nil {
			message[kind] = body
		}
		if kind == "contacts" {
			message["contacts"] = []any{map[string]any{"name": map[string]any{"formatted_name": "Ann"}}}
		}
		s.Require().Equal(http.StatusOK, s.deliver(s.delivery(s.unit, message)), kind)
	}

	for _, text := range []string{"[voice message]", "[sticker]", "[location]", "[contact card]", "[unsupported message]", "[video]"} {
		s.Equal(person(thread), s.writtenText(thread, text)["user_id"], text)
	}
}

// Defect: the person's Chat user was named by their phone number, so the number left the Router
// for Chat (the design keeps it in the Router; Chat gets an opaque id). The user is named by the
// WhatsApp profile name Meta sends, else «WhatsApp contact».
func (s *WhatsAppChannelSuite) TestThePersonsChatUserIsNotNamedByTheirNumber() {
	named, unnamed := s.digits(), s.digits()
	s.Require().Equal(http.StatusOK, s.deliver(s.received(s.unit, named, "Hi")))
	message := s.text(unnamed, "Hi")
	raw, err := json.Marshal(map[string]any{"object": "whatsapp_business_account", "entry": []map[string]any{{
		"id": "102290129340398", "changes": []map[string]any{{"field": "messages", "value": map[string]any{
			"messaging_product": "whatsapp",
			"metadata":          map[string]any{"display_phone_number": "15550783881", "phone_number_id": s.unit},
			"messages":          []map[string]any{message},
		}}},
	}}})
	s.Require().NoError(err)
	s.Require().Equal(http.StatusOK, s.deliver(raw))

	for number, want := range map[string]string{named: "Sheena Nelson", unnamed: "WhatsApp contact"} {
		thread, err := s.store.ChannelThreads.Get(context.Background(), s.threadChannel(number))
		s.Require().NoError(err)
		s.writtenText(thread, "Hi")
		user, ok := s.chat.User(person(thread))
		s.Require().True(ok)
		s.Equal(want, user["name"], number)
		s.NotContains(fmt.Sprint(user), number)
	}
}

// Defect: Chat never learned when the person's 24-hour window ends, so staff could not see it.
// Each message the person writes sets bridge.window_expires_at on their member of the thread
// channel to 24 hours after it, the end the Router sends by.
func (s *WhatsAppChannelSuite) TestEachMessageMovesTheWindowsEndOnThePersonsMember() {
	ctx := context.Background()
	number := s.digits()
	s.Require().Equal(http.StatusOK, s.deliver(s.received(s.unit, number, "Hi")))
	channel := s.threadChannel(number)
	thread, err := s.store.ChannelThreads.Get(ctx, channel)
	s.Require().NoError(err)
	ends := func() time.Time {
		member, _ := s.chat.Member(channel, person(thread))
		custom, _ := member["custom"].(map[string]any)
		bridge, _ := custom["bridge"].(map[string]any)
		end, _ := bridge["window_expires_at"].(string)
		at, _ := time.Parse(time.RFC3339Nano, end)
		return at
	}
	s.Require().Eventually(func() bool { return !ends().IsZero() }, settleFor, 10*time.Millisecond)
	first := ends()
	s.WithinDuration(thread.LastInboundAt.Add(24*time.Hour), first, time.Second)

	s.pastTheWindow(channel)
	s.Require().Equal(http.StatusOK, s.deliver(s.received(s.unit, number, "Again")))

	s.Require().Eventually(func() bool { return ends().After(first) }, settleFor, 10*time.Millisecond)
}

// Defect: a message racing the person's own STOP never reached Chat, so staff lost the person's
// last words. Whichever is taken first, both are written into the channel.
func (s *WhatsAppChannelSuite) TestAMessageRacingItsStopStillReachesStaff() {
	for i := range 60 {
		// As the harness does: the person's first message is still being answered when they
		// write again and STOP at once.
		number := s.digits()
		s.Require().Equal(http.StatusOK, s.deliver(s.received(s.unit, number, "hello")))
		thread, err := s.store.ChannelThreads.Get(context.Background(), s.threadChannel(number))
		s.Require().NoError(err)
		last := fmt.Sprintf("last words %d", i)
		var wg sync.WaitGroup
		for _, text := range []string{last, "STOP"} {
			wg.Go(func() { s.Equal(http.StatusOK, s.deliver(s.received(s.unit, number, text))) })
		}
		wg.Wait()
		s.writtenText(thread, last)
		s.writtenText(thread, "STOP")
	}
}


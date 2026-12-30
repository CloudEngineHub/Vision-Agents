//go:build integration

package api

import (
	"context"
	"encoding/json"
	"log/slog"
	"maps"
	"net/http"
	"strings"
	"time"

	getstream "github.com/GetStream/getstream-go/v5"
	bridgev1 "github.com/GetStream/protocol/protobuf/bridge/v1"

	"github.com/GetStream/Vision-Agents/acceleration/internal/channelbridge"
	bridgetasks "github.com/GetStream/Vision-Agents/acceleration/internal/channelbridge/tasks"
	"github.com/GetStream/Vision-Agents/acceleration/internal/chatlog"
	"github.com/GetStream/Vision-Agents/acceleration/internal/store"
	"github.com/GetStream/Vision-Agents/acceleration/internal/tasks"
	"github.com/GetStream/Vision-Agents/acceleration/internal/tasks/taskstest"
)

// Meta reports what happened to each WhatsApp message the bridge sent for a staff message, in
// value.statuses of a webhook; the bridge writes delivered and read as Chat's own receipts, as
// the person's Chat user, and a failure as a system message quoting the message.

// statusOf is a webhook delivery of one status of wamid on the test's number, shaped as Meta's
// reference (webhooks/reference/messages/status), with errors[] for a failed one.
func (s *WhatsAppChannelSuite) statusOf(wamid, status string, code int) []byte {
	entry := map[string]any{"id": wamid, "status": status, "timestamp": "1751142888", "recipient_id": "16505551234"}
	if code != 0 {
		entry["errors"] = []map[string]any{{"code": code, "title": "synthetic", "message": "synthetic",
			"error_data": map[string]any{"details": "synthetic"}, "href": "/documentation/business-messaging/whatsapp/support/error-codes"}}
	}
	raw, err := json.Marshal(map[string]any{"object": "whatsapp_business_account", "entry": []map[string]any{{
		"id": "1", "changes": []map[string]any{{"field": "messages", "value": map[string]any{
			"messaging_product": "whatsapp",
			"metadata":          map[string]any{"display_phone_number": "15550783881", "phone_number_id": s.unit},
			"statuses":          []map[string]any{entry},
		}}},
	}}})
	s.Require().NoError(err)
	return raw
}

// sentStaffMessage has staff write one message in a new WhatsApp thread, which the bridge sends,
// and returns the thread, the Chat message's id and its wamid.
func (s *WhatsAppChannelSuite) sentStaffMessage() (store.ChannelThread, string, string) {
	id := s.utils.uuid()
	thread, _ := s.staffThread()
	s.Require().NoError(s.handled(thread, staffMessage(&bridgev1.MessageNew{MessageId: id, Text: "We ship it in blue."})))
	s.took(2)
	return thread, id, s.meta.sentID(2)
}

// marks are the mark read and mark delivered requests made for a thread channel, as "read
// <user> <message>" and "delivered <user> <message>".
func (s *WhatsAppChannelSuite) marks(thread store.ChannelThread) []string {
	var marks []string
	for _, request := range s.chat.Requests(suiteStreamKey) {
		switch {
		case strings.HasSuffix(request.Path, "/channels/"+chatlog.ChannelType+"/"+thread.ChannelID+"/read"):
			marks = append(marks, "read "+request.Body["user_id"].(string)+" "+request.Body["message_id"].(string))
		case strings.HasSuffix(request.Path, "/chat/channels/delivered"):
			latest, _ := request.Body["latest_delivered_messages"].([]any)
			for _, raw := range latest {
				delivered := raw.(map[string]any)
				if delivered["cid"] == chatlog.ChannelType+":"+thread.ChannelID {
					marks = append(marks, "delivered "+request.Query.Get("user_id")+" "+delivered["id"].(string))
				}
			}
		}
	}
	return marks
}

// person is the Chat user the WhatsApp person of thread writes as.
func person(thread store.ChannelThread) string {
	return store.ChannelAuthorUserID(thread.CustomerID, thread.ConnectorID, thread.ProviderUnitID, thread.ThreadKey)
}

// queuedBridge is a bridge like the suite's whose statuses are queued on runner, which the test
// runs by hand, as the async worker runs them in production.
func (s *WhatsAppChannelSuite) queuedBridge() (*channelbridge.Bridge, *taskstest.Runner) {
	runner := taskstest.New(s.T(), taskstest.Manual())
	options := s.channelBridgeOptions(slog.New(slog.DiscardHandler))
	options.Tasks = tasks.NewManager(runner)
	bridge, err := channelbridge.New(options)
	s.Require().NoError(err)
	s.T().Cleanup(bridge.Close)
	bridgetasks.Register(runner.Registry(), bridgetasks.Deps{Statuses: bridge})
	return bridge, runner
}

func (s *WhatsAppChannelSuite) TestAReadStatusMarksTheChannelReadAsThePerson() {
	thread, id, wamid := s.sentStaffMessage()

	s.Equal(http.StatusOK, s.deliver(s.statusOf(wamid, "read", 0)))

	s.Equal([]string{"read " + person(thread) + " " + id}, s.marks(thread))
}

// Meta can send several statuses in one body: each is applied, not only the first.
func (s *WhatsAppChannelSuite) TestEachStatusOfOneBodyIsApplied() {
	one, oneID, oneWAMID := s.sentStaffMessage()
	other, otherID, _ := s.sentStaffMessage()
	otherWAMID, err := s.store.BridgeMessages.WAMID(context.Background(), other.CustomerID, otherID)
	s.Require().NoError(err)
	var body map[string]any
	s.Require().NoError(json.Unmarshal(s.statusOf(oneWAMID, "read", 0), &body))
	value := body["entry"].([]any)[0].(map[string]any)["changes"].([]any)[0].(map[string]any)["value"].(map[string]any)
	second := maps.Clone(value["statuses"].([]any)[0].(map[string]any))
	second["id"] = otherWAMID
	value["statuses"] = append(value["statuses"].([]any), second)
	raw, err := json.Marshal(body)
	s.Require().NoError(err)

	s.Equal(http.StatusOK, s.deliver(raw))

	s.Equal([]string{"read " + person(one) + " " + oneID}, s.marks(one))
	s.Equal([]string{"read " + person(other) + " " + otherID}, s.marks(other))
}

func (s *WhatsAppChannelSuite) TestADeliveredStatusMarksTheChannelDeliveredAsThePerson() {
	thread, id, wamid := s.sentStaffMessage()

	s.Equal(http.StatusOK, s.deliver(s.statusOf(wamid, "delivered", 0)))

	s.Equal([]string{"delivered " + person(thread) + " " + id}, s.marks(thread))
}

// A sent status marks nothing: Chat already shows a message it holds as sent.
func (s *WhatsAppChannelSuite) TestASentStatusMarksNothing() {
	thread, _, wamid := s.sentStaffMessage()

	s.Equal(http.StatusOK, s.deliver(s.statusOf(wamid, "sent", 0)))

	s.Empty(s.marks(thread))
}

func (s *WhatsAppChannelSuite) TestALateDeliveredAfterReadMarksNothing() {
	thread, id, wamid := s.sentStaffMessage()

	s.Equal(http.StatusOK, s.deliver(s.statusOf(wamid, "read", 0)))
	s.Equal(http.StatusOK, s.deliver(s.statusOf(wamid, "delivered", 0)))

	s.Equal([]string{"read " + person(thread) + " " + id}, s.marks(thread))
}

// The person's receipt is the channel's: a read of a later message already covers an older one.
func (s *WhatsAppChannelSuite) TestAReadOfAnOlderMessageAfterALaterOneMarksNothing() {
	thread, first, older := s.sentStaffMessage()
	second := s.utils.uuid()
	s.Require().NoError(s.handled(thread, staffMessage(&bridgev1.MessageNew{MessageId: second, Text: "And in red."})))
	s.took(3)
	_, err := s.store.GlobalDB().ExecContext(context.Background(),
		"UPDATE bridge_messages SET created_at = created_at - interval '1 minute' WHERE wamid = ?", older)
	s.Require().NoError(err)

	s.Equal(http.StatusOK, s.deliver(s.statusOf(s.meta.sentID(3), "read", 0)))
	s.Equal(http.StatusOK, s.deliver(s.statusOf(older, "read", 0)))

	s.Equal([]string{"read " + person(thread) + " " + second}, s.marks(thread))
	s.NotContains(s.marks(thread), "read "+person(thread)+" "+first)
}

// failedNotice has Meta report a staff message failed with code, twice as a webhook sent again
// would, and requires one notice quoting it, written as the channel's agent user. It returns
// the notice's text.
func (s *WhatsAppChannelSuite) failedNotice(code int) string {
	thread, id, wamid := s.sentStaffMessage()

	s.Equal(http.StatusOK, s.deliver(s.statusOf(wamid, "failed", code)))
	s.Equal(http.StatusOK, s.deliver(s.statusOf(wamid, "failed", code)), "Meta sending it again")

	notices := s.notices(thread.ChannelID)
	s.Require().Len(notices, 1)
	s.Equal(id, notices[0]["quoted_message_id"])
	s.Equal(thread.ChannelID, notices[0]["user_id"])
	return notices[0]["text"].(string)
}

func (s *WhatsAppChannelSuite) TestANumberNotOnWhatsAppPostsANotice() {
	s.Equal("Not delivered to WhatsApp: this number can't receive WhatsApp messages.", s.failedNotice(131026))
}

func (s *WhatsAppChannelSuite) TestAClosedWindowPostsANotice() {
	s.Equal("Not delivered to WhatsApp: the 24-hour window had closed.", s.failedNotice(131047))
}

func (s *WhatsAppChannelSuite) TestAnAttachmentWhatsAppCouldNotTakePostsANotice() {
	s.Equal("Attachment not delivered to WhatsApp: file couldn't be sent (too large or unsupported).", s.failedNotice(131053))
}

func (s *WhatsAppChannelSuite) TestAnyOtherFailurePostsANoticeWithItsCode() {
	s.Equal("Not delivered to WhatsApp (error 131049).", s.failedNotice(131049))
}

// A failure of the whole business account would fail every message: no channel gets a notice.
func (s *WhatsAppChannelSuite) TestAnAccountWideFailurePostsNoNotice() {
	thread, _, wamid := s.sentStaffMessage()

	s.Equal(http.StatusOK, s.deliver(s.statusOf(wamid, "failed", 131031)))

	s.Empty(s.notices(thread.ChannelID))
}

func (s *WhatsAppChannelSuite) TestAStatusOfAMessageTheBridgeDidNotSendWritesNothing() {
	thread, _, _ := s.sentStaffMessage()

	s.Equal(http.StatusOK, s.deliver(s.statusOf("wamid.someone-else", "read", 0)))

	s.Empty(s.marks(thread))
}

// Meta can report a status before the send that got its wamid recorded it: the status waits and
// is applied once the row is there.
func (s *WhatsAppChannelSuite) TestAStatusBeforeItsWAMIDIsRecordedIsAppliedOnARetry() {
	bridge, runner := s.queuedBridge()
	thread, _ := s.staffThread()
	id := s.utils.uuid()

	s.Require().NoError(bridge.Statuses(context.Background(), s.customerID(), s.statusOf("wamid.race", "read", 0)))
	first, ran := runner.RunNext(context.Background())
	s.Require().True(ran)
	s.Require().ErrorIs(first.Err, store.ErrNoBridgeMessage)
	s.Require().NoError(s.store.BridgeMessages.Insert(context.Background(), &store.BridgeMessage{
		WAMID: "wamid.race", CustomerID: thread.CustomerID, ChatMessageID: id, PhoneNumberID: thread.ProviderUnitID, Recipient: "+" + thread.ThreadKey,
	}))
	runner.Advance(bridgetasks.StatusPendingWait)
	second, ran := runner.RunNext(context.Background())

	s.Require().True(ran)
	s.NoError(second.Err)
	s.Equal([]string{"read " + person(thread) + " " + id}, s.marks(thread))
}

func (s *WhatsAppChannelSuite) TestAStatusOfAnUnknownWAMIDIsDroppedAfterItsRetries() {
	bridge, runner := s.queuedBridge()

	s.Require().NoError(bridge.Statuses(context.Background(), s.customerID(), s.statusOf("wamid.never", "delivered", 0)))
	for range 4 {
		runner.Advance(bridgetasks.StatusPendingWait)
		_, ran := runner.RunNext(context.Background())
		s.Require().True(ran)
	}

	s.Zero(runner.PendingCount())
	records := taskstest.Recorded[bridgetasks.Status](runner)
	s.Require().Len(records, 4)
	s.NoError(records[3].Err, "dropped, not failed")
}

// Meta retries a webhook it got no answer to: the Chat write is made once.
func (s *WhatsAppChannelSuite) TestTheSameStatusTwiceMarksOnce() {
	bridge, runner := s.queuedBridge()
	thread, id, wamid := s.sentStaffMessage()

	for range 2 {
		s.Require().NoError(bridge.Statuses(context.Background(), s.customerID(), s.statusOf(wamid, "read", 0)))
	}
	s.Require().NoError(runner.Drain(context.Background()))
	s.Require().NoError(bridge.Statuses(context.Background(), s.customerID(), s.statusOf(wamid, "read", 0)))
	s.Require().NoError(runner.Drain(context.Background()))

	s.Len(taskstest.Recorded[bridgetasks.Status](runner), 2, "the second was queued while the first was")
	s.Equal([]string{"read " + person(thread) + " " + id}, s.marks(thread))
}

// A message deleted in Chat since it was sent answers 404, which no retry gets past.
func (s *WhatsAppChannelSuite) TestAMarkChatAnswers404ToIsNotRetried() {
	bridge, runner := s.queuedBridge()
	_, _, wamid := s.sentStaffMessage()
	s.chat.FailWith(http.MethodPost, "/read", http.StatusNotFound)
	defer s.chat.Heal(http.MethodPost, "/read")

	s.Require().NoError(bridge.Statuses(context.Background(), s.customerID(), s.statusOf(wamid, "read", 0)))
	record, ran := runner.RunNext(context.Background())

	s.Require().True(ran)
	s.True(record.SkippedRetry)
	s.Zero(runner.PendingCount())
}

// A temporary failure sends the message again, quietly; once the sends run out, staff get a
// notice.
func (s *WhatsAppChannelSuite) TestATemporaryFailureSendsAgainThenPostsANotice() {
	bridge, runner := s.queuedBridge()
	thread, _ := s.staffThread()
	id := s.utils.uuid()
	bound, err := s.stream.ForApp(context.Background(), thread.CustomerID, thread.StreamAppPK)
	s.Require().NoError(err)
	_, err = bound.Client.Chat().SendMessage(context.Background(), chatlog.ChannelType, thread.ChannelID, &getstream.SendMessageRequest{
		Message: getstream.MessageRequest{ID: &id, Text: getstream.PtrTo("We ship it in blue."), UserID: getstream.PtrTo("staff")},
	})
	s.Require().NoError(err)
	s.Require().NoError(s.handled(thread, staffMessage(&bridgev1.MessageNew{MessageId: id, Text: "We ship it in blue."})))
	s.took(2)

	for send := 2; send <= 3; send++ {
		s.Require().NoError(bridge.Statuses(context.Background(), s.customerID(), s.statusOf(s.meta.sentID(send), "failed", 131056)))
		s.Require().NoError(runner.Drain(context.Background()))
		s.Empty(s.notices(thread.ChannelID), "no notice while it is sent again")
		runner.Advance(time.Duration(send) * time.Minute)
		s.Require().NoError(runner.Drain(context.Background()))
		s.JSONEq(`{"messaging_product": "whatsapp", "recipient_type": "individual", "to": "+`+thread.ThreadKey+`",
			"type": "text", "text": {"body": "We ship it in blue."}}`, s.sentBody(send))
	}
	s.Require().NoError(bridge.Statuses(context.Background(), s.customerID(), s.statusOf(s.meta.sentID(4), "failed", 131056)))
	s.Require().NoError(runner.Drain(context.Background()))

	notices := s.notices(thread.ChannelID)
	s.Require().Len(notices, 1)
	s.Equal("Not delivered to WhatsApp (error 131056).", notices[0]["text"])
	s.Len(s.meta.sent(), 4, "three sends of the message after the person's answer")
}

// resendOf sends the staff message `request` through the bridge, lets Meta fail its send with a
// code that is tried again, and runs the resend.
func (s *WhatsAppChannelSuite) resendOf(request getstream.MessageRequest) {
	bridge, runner := s.queuedBridge()
	thread, _ := s.staffThread()
	id := s.utils.uuid()
	request.ID, request.Text, request.UserID = &id, getstream.PtrTo("We ship it in blue."), getstream.PtrTo("staff")
	bound, err := s.stream.ForApp(context.Background(), thread.CustomerID, thread.StreamAppPK)
	s.Require().NoError(err)
	_, err = bound.Client.Chat().SendMessage(context.Background(), chatlog.ChannelType, thread.ChannelID, &getstream.SendMessageRequest{Message: request})
	s.Require().NoError(err)
	s.Require().NoError(s.handled(thread, staffMessage(&bridgev1.MessageNew{MessageId: id, Text: "We ship it in blue."})))
	s.took(2)
	s.Require().NoError(bridge.Statuses(context.Background(), s.customerID(), s.statusOf(s.meta.sentID(2), "failed", 131056)))
	s.Require().NoError(runner.Drain(context.Background()))
	runner.Advance(2 * time.Minute)
	s.Require().NoError(runner.Drain(context.Background()))
}

// A resend carries the biz_opaque_callback_data the first send did, which Meta echoes on the
// failed status. Catches a resend whose statuses come back without it, also to the customer's
// event destinations.
func (s *WhatsAppChannelSuite) TestAResendCarriesTheFirstSendsCallbackData() {
	bridge, runner := s.queuedBridge()
	thread, _ := s.staffThread()
	id := s.utils.uuid()
	bound, err := s.stream.ForApp(context.Background(), thread.CustomerID, thread.StreamAppPK)
	s.Require().NoError(err)
	_, err = bound.Client.Chat().SendMessage(context.Background(), chatlog.ChannelType, thread.ChannelID, &getstream.SendMessageRequest{
		Message: getstream.MessageRequest{ID: &id, Text: getstream.PtrTo("We ship it in blue."), UserID: getstream.PtrTo("staff")},
	})
	s.Require().NoError(err)
	s.Require().NoError(s.handled(thread, staffMessage(&bridgev1.MessageNew{MessageId: id, Text: "We ship it in blue.", CallbackData: "ticket-7"})))
	s.took(2)
	var failed map[string]any
	s.Require().NoError(json.Unmarshal(s.statusOf(s.meta.sentID(2), "failed", 131056), &failed))
	entry := failed["entry"].([]any)[0].(map[string]any)
	value := entry["changes"].([]any)[0].(map[string]any)["value"].(map[string]any)
	value["statuses"].([]any)[0].(map[string]any)["biz_opaque_callback_data"] = "ticket-7"
	raw, err := json.Marshal(failed)
	s.Require().NoError(err)

	s.Require().NoError(bridge.Statuses(context.Background(), s.customerID(), raw))
	s.Require().NoError(runner.Drain(context.Background()))
	runner.Advance(2 * time.Minute)
	s.Require().NoError(runner.Drain(context.Background()))

	var resent map[string]any
	s.Require().NoError(json.Unmarshal([]byte(s.sentBody(2)), &resent))
	s.Equal("ticket-7", resent["biz_opaque_callback_data"])
}

// A resend whose own sends keep failing tells staff once its last attempt fails, as the first
// send does. Catches a resend that gives up with no notice.
func (s *WhatsAppChannelSuite) TestAResendWhoseSendsKeepFailingIsNoticed() {
	bridge, runner := s.queuedBridge()
	thread, _ := s.staffThread()
	id := s.utils.uuid()
	bound, err := s.stream.ForApp(context.Background(), thread.CustomerID, thread.StreamAppPK)
	s.Require().NoError(err)
	_, err = bound.Client.Chat().SendMessage(context.Background(), chatlog.ChannelType, thread.ChannelID, &getstream.SendMessageRequest{
		Message: getstream.MessageRequest{ID: &id, Text: getstream.PtrTo("We ship it in blue."), UserID: getstream.PtrTo("staff")},
	})
	s.Require().NoError(err)
	s.Require().NoError(s.handled(thread, staffMessage(&bridgev1.MessageNew{MessageId: id, Text: "We ship it in blue."})))
	s.took(2)
	s.meta.mu.Lock()
	s.meta.textRefusal = &metaRefusal{status: http.StatusInternalServerError, body: `{"error": {"message": "synthetic failure", "code": 1}}`}
	s.meta.mu.Unlock()
	s.Require().NoError(bridge.Statuses(context.Background(), s.customerID(), s.statusOf(s.meta.sentID(2), "failed", 131056)))
	_ = runner.Drain(context.Background())
	runner.Advance(2 * time.Minute)
	_ = runner.Drain(context.Background()) // the resend's first attempt fails
	s.Empty(s.notices(thread.ChannelID), "an attempt that will be retried tells no one")

	for range 10 {
		runner.Advance(time.Hour)
		_ = runner.Drain(context.Background()) // each failed attempt answers its error
	}

	s.Equal([]string{"Not delivered to WhatsApp: the message could not be sent. Send it again to retry."}, s.noticeTexts(thread.ChannelID))
}

// Control for the rows below: an ordinary staff message whose send failed is sent again.
func (s *WhatsAppChannelSuite) TestAResendOfAnOrdinaryMessageSendsItAgain() {
	s.resendOf(getstream.MessageRequest{})

	s.Len(s.meta.sent(), 3, "the person's answer, the first send and the resend")
}

// Catches a resend of a message Chat would not bridge: an error message is not sent again.
func (s *WhatsAppChannelSuite) TestAResendOfAnErrorMessageSendsNothing() {
	s.resendOf(getstream.MessageRequest{Type: getstream.PtrTo("error")})

	s.Len(s.meta.sent(), 2, "only the person's answer and the first send")
}

// Catches a resend of a message Chat would not bridge: one with restricted visibility is not sent again.
func (s *WhatsAppChannelSuite) TestAResendOfARestrictedMessageSendsNothing() {
	s.resendOf(getstream.MessageRequest{RestrictedVisibility: []string{"someone"}})

	s.Len(s.meta.sent(), 2, "only the person's answer and the first send")
}

// Catches a resend that goes out after Chat froze or deleted the channel: the worker holds back
// the events of a closed thread, and a resend must too.
func (s *WhatsAppChannelSuite) TestAResendAfterTheChannelClosedSendsNothing() {
	bridge, runner := s.queuedBridge()
	thread, _ := s.staffThread()
	id := s.utils.uuid()
	bound, err := s.stream.ForApp(context.Background(), thread.CustomerID, thread.StreamAppPK)
	s.Require().NoError(err)
	_, err = bound.Client.Chat().SendMessage(context.Background(), chatlog.ChannelType, thread.ChannelID, &getstream.SendMessageRequest{
		Message: getstream.MessageRequest{ID: &id, Text: getstream.PtrTo("We ship it in blue."), UserID: getstream.PtrTo("staff")},
	})
	s.Require().NoError(err)
	s.Require().NoError(s.handled(thread, staffMessage(&bridgev1.MessageNew{MessageId: id, Text: "We ship it in blue."})))
	s.took(2)
	s.Require().NoError(bridge.Statuses(context.Background(), s.customerID(), s.statusOf(s.meta.sentID(2), "failed", 131056)))
	s.Require().NoError(runner.Drain(context.Background()))

	s.Require().NoError(s.store.ChannelThreads.SetClosed(context.Background(), thread.ChannelID, time.Now()))
	runner.Advance(2 * time.Minute)
	s.Require().NoError(runner.Drain(context.Background()))

	s.Len(s.meta.sent(), 2, "only the person's answer and the first send")
}

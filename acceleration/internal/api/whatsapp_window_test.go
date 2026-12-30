//go:build integration

package api

import (
	"context"
	"errors"
	"math"
	"net/http"
	"sync"
	"time"

	"github.com/GetStream/Vision-Agents/acceleration/internal/channelbridge"
	"github.com/GetStream/Vision-Agents/acceleration/internal/chatlog"
	"github.com/GetStream/Vision-Agents/acceleration/internal/conversation"
	"github.com/GetStream/Vision-Agents/acceleration/internal/llm"
	"github.com/GetStream/Vision-Agents/acceleration/internal/scheduling"
	"github.com/GetStream/Vision-Agents/acceleration/internal/store"
)

// A task that comes due more than a day after the person last wrote on WhatsApp runs when the
// line can send a template, and reaches the person as that template. The text the agent writes
// is not sent, since WhatsApp delivers none past its 24-hour window.

// orderVariables fill confirmationTemplate's three body variables.
var orderVariables = map[string]string{"1": "Kanat", "2": "1234", "3": "tomorrow"}

// templateTask connects a line with waba, when not empty, whose binding lists templates, has
// person write on it and schedule a task there, and returns the task and its thread channel.
func (s *WhatsAppChannelSuite) templateTask(waba, person string, templates ...store.WhatsAppTemplate) (store.ScheduledTask, string) {
	unit := s.templateLine(waba, templates...)
	if waba != "" {
		s.meta.templates[waba] = [][]map[string]any{s.testWABATemplates()}
	}
	s.schedulingOn(&s.config)
	s.planTool("schedule_task", stretchInTwoHours)
	channel := s.templateTurn(unit, person, 1)
	return s.customersTasks(1)[0], channel
}

// pastTheWindow has the person of channel last write 25 hours ago, a day and an hour, past
// WhatsApp's 24-hour window.
func (s *WhatsAppChannelSuite) pastTheWindow(channel string) {
	_, err := s.store.GlobalDB().ExecContext(context.Background(),
		"UPDATE channel_threads SET last_inbound_at = now() - interval '25 hours' WHERE channel_id = ?", channel)
	s.Require().NoError(err)
}

// The agent is told the window is closed, sends the template, and the run is delivered on
// WhatsApp. Its text is not sent. Defect caught: a line with templates refused before the turn as
// before this, or its text sent to Meta, which refuses it with 131047.
func (s *WhatsAppChannelSuite) TestATaskPastTheWindowReachesThePersonAsATemplate() {
	waba, person := s.digits(), "16505551234"
	task, channel := s.templateTask(waba, person, confirmationTemplate)
	s.pastTheWindow(channel)
	s.planTool("send_whatsapp_template", orderCall(orderVariables))

	_, deliveredTo, err := s.deliverTask(task)

	s.Require().NoError(err)
	s.Equal("whatsapp", deliveredTo)
	sent := s.templatesSent()
	s.Require().Len(sent, 1)
	s.Equal("+"+person, sent[0].to)
	s.toldTheModel("WhatsApp will not deliver the text you write now. Only a template you send with send_whatsapp_template reaches them.")
	s.Never(func() bool { return len(s.meta.sent()) > 2 }, dropped, 20*time.Millisecond,
		"the reply to the schedule and the template, and not the turn's text")
	s.NotContains(s.logged.String(), unsentAfterTemplate, "a text the window keeps back is no failure")
}

// An attempt tried again after one whose turn sent the template reads that back, and is delivered
// with no new turn and no second template. Defect caught: a retry that runs nothing and fails with
// outside_window, though the person got the template.
func (s *WhatsAppChannelSuite) TestARetriedTaskReadsBackTheTemplateItsTurnSent() {
	waba := s.digits()
	task, channel := s.templateTask(waba, "16505551234", confirmationTemplate)
	s.pastTheWindow(channel)
	s.planTool("send_whatsapp_template", orderCall(orderVariables))
	run, deliveredTo, err := s.deliverTask(task)
	s.Require().NoError(err)
	s.Require().Equal("whatsapp", deliveredTo)
	turns := s.scheduledTurns()

	deliveredTo, err = s.deliverRun(task, run)

	s.Require().NoError(err)
	s.Equal("whatsapp", deliveredTo)
	s.Equal(turns, s.scheduledTurns(), "no turn ran again")
	s.Len(s.templatesSent(), 1)
}

// A turn that sends the template and writes nothing else is delivered too. Defect caught: the run
// failing with no_reply because the agent wrote no text.
func (s *WhatsAppChannelSuite) TestATaskPastTheWindowWhoseTurnOnlySendsTheTemplateIsDelivered() {
	waba := s.digits()
	task, channel := s.templateTask(waba, "16505551234", confirmationTemplate)
	s.pastTheWindow(channel)
	s.planTool("send_whatsapp_template", orderCall(orderVariables))
	s.schedulingScript.saySilently()

	_, deliveredTo, err := s.deliverTask(task)

	s.Require().NoError(err)
	s.Equal("whatsapp", deliveredTo)
	s.Len(s.templatesSent(), 1)
}

// A scheduled turn past the window that asks for the template twice sends it once and is
// delivered. Defects caught: both templates sent, or the refused second call failing the run,
// though the person got the template.
func (s *WhatsAppChannelSuite) TestATaskWhoseTurnAsksForTwoTemplatesSendsOneAndIsDelivered() {
	waba := s.digits()
	task, channel := s.templateTask(waba, "16505551234", confirmationTemplate)
	s.pastTheWindow(channel)
	s.planTool("send_whatsapp_template", orderCall(orderVariables))
	s.schedulingScript.planRound(llm.ToolCall{ID: store.NewID(), Name: "send_whatsapp_template",
		Arguments: orderCall(map[string]string{"1": "Sam", "2": "5678", "3": "today"})})

	_, deliveredTo, err := s.deliverTask(task)

	s.Require().NoError(err)
	s.Equal("whatsapp", deliveredTo)
	s.Len(s.templatesSent(), 1)
	s.toldTheModel(anotherTemplate)
}

// A turn past the window that sends no template reaches nobody: its text is not sent, and the run
// fails with outside_window for good. Defect caught: the text sent to Meta, or the run recorded
// delivered.
func (s *WhatsAppChannelSuite) TestATaskPastTheWindowWhoseTurnSendsNoTemplateFails() {
	task, channel := s.templateTask(s.digits(), "16505551234", confirmationTemplate)
	s.pastTheWindow(channel)

	_, _, err := s.deliverTask(task)

	s.failedAs(err, scheduling.ReasonOutsideWindow, true)
	s.Equal(1, s.scheduledTurns(), "the turn ran")
	s.Never(func() bool { return len(s.meta.sent()) > 1 }, dropped, 20*time.Millisecond)
}

// A template the turn asked for that the bridge did not send, here for a variable left out, does
// not deliver the run. Defect caught: the conversation told of a template before it went out, so a
// refused one records the run delivered.
func (s *WhatsAppChannelSuite) TestARefusedTemplateDoesNotDeliverTheRun() {
	task, channel := s.templateTask(s.digits(), "16505551234", confirmationTemplate)
	s.pastTheWindow(channel)
	s.planTool("send_whatsapp_template", orderCall(map[string]string{"1": "Kanat", "2": "1234"}))

	_, _, err := s.deliverTask(task)

	s.failedAs(err, scheduling.ReasonOutsideWindow, true)
	s.Equal(1, s.scheduledTurns(), "the turn ran")
	s.Empty(s.templatesSent())
}

// A template whose answer from Meta was lost does not deliver the run, since the person may not
// have got it. Defect caught: the unknown outcome recorded as a template sent, so the run is
// delivered.
func (s *WhatsAppChannelSuite) TestATemplateWhoseAnswerWasLostDoesNotDeliverTheRun() {
	task, channel := s.templateTask(s.digits(), "16505551234", confirmationTemplate)
	s.pastTheWindow(channel)
	s.loseTheNextAnswer()
	s.planTool("send_whatsapp_template", orderCall(orderVariables))

	_, _, err := s.deliverTask(task)

	s.failedAs(err, scheduling.ReasonOutsideWindow, true)
	s.Len(s.templatesSent(), 1)
}

// The control: a line whose binding lists templates, but whose connection names no waba_id, is
// refused before the turn as on the base (258cf0799), as is a line whose binding lists none
// (TestAWhatsAppThreadTaskPastTheWindowIsNotSent).
func (s *WhatsAppChannelSuite) TestATaskPastTheWindowOnALineWithoutAWABAIsRefusedBeforeTheTurn() {
	task, channel := s.templateTask("", "16505551234", confirmationTemplate)
	s.pastTheWindow(channel)

	_, _, err := s.deliverTask(task)

	s.failedAs(err, scheduling.ReasonOutsideWindow, true)
	s.Zero(s.scheduledTurns())
}

// A session the backend keeps open on the thread is not offered send_whatsapp_template, so a
// task past the window would run there with no way to reach the person. It is refused before the
// turn, as a line without templates is. Defect caught: a paid turn that ends in outside_window.
func (s *WhatsAppChannelSuite) TestATaskPastTheWindowInASessionTheBackendKeepsIsRefusedBeforeTheTurn() {
	task, channel := s.templateTask(s.digits(), "16505551234", confirmationTemplate)
	s.pastTheWindow(channel)
	s.serverClient.createSession(CreateSessionRequest{Agent: &s.config.Name, AgentId: &channel})
	before := s.scheduledTurns()

	_, _, err := s.deliverTask(task)

	s.failedAs(err, scheduling.ReasonOutsideWindow, true)
	s.Equal(before, s.scheduledTurns(), "no turn ran")
	s.Never(func() bool { return len(s.meta.sent()) > 1 }, dropped, 20*time.Millisecond, "only the reply to the schedule went out")
}

// A session the backend keeps on the thread with a tool of its own called send_whatsapp_template
// is refused before the turn past the window too, since the router cannot see whether that tool
// reached the person. Defect caught: the check reading only the tool's name, so the turn is paid
// for and the run still ends outside_window.
func (s *WhatsAppChannelSuite) TestATaskPastTheWindowInASessionWithACallersTemplateToolRunsNoTurn() {
	task, channel := s.templateTask(s.digits(), "16505551234", confirmationTemplate)
	s.pastTheWindow(channel)
	s.config.ToolGroups = []store.ToolGroup{{Name: "templates", Tools: []string{"send_whatsapp_template"}}}
	s.Require().NoError(s.store.AgentConfigs.Update(context.Background(), &s.config))
	s.serverClient.createSession(CreateSessionRequest{Agent: &s.config.Name, AgentId: &channel,
		Tools: &[]SessionTool{{Name: "send_whatsapp_template", Description: "Sends the person a WhatsApp template."}}})
	before := s.scheduledTurns()

	_, _, err := s.deliverTask(task)

	s.failedAs(err, scheduling.ReasonOutsideWindow, true)
	s.Equal(before, s.scheduledTurns(), "no turn ran")
}

// deleteConfig deletes the test's agent config, as its customer can while a task made with it is
// still due.
func (s *WhatsAppChannelSuite) deleteConfig() {
	s.Require().NoError(s.store.AgentConfigs.Delete(context.Background(), s.customerID(), s.config.ID))
}

// A session the backend keeps on the thread carries a task whose config is gone, as it did before
// templates: the delivery reads the config only to open a session or, past the window, for the
// line's templates. Defect caught: the config read first, so the run fails and is tried again
// though the running session could carry it.
func (s *WhatsAppChannelSuite) TestATaskWhoseConfigIsGoneIsCarriedInTheSessionTheBackendKeeps() {
	task, channel := s.templateTask(s.digits(), "16505551234", confirmationTemplate)
	held := s.serverClient.createSession(CreateSessionRequest{Agent: &s.config.Name, AgentId: &channel})
	s.deleteConfig()

	deliveredTo, sessionID, err := s.router.DeliverScheduledTask(context.Background(),
		store.ClaimedScheduledTask{Task: task, Run: s.manualRun(task)})

	s.Require().NoError(err)
	s.Equal("whatsapp", deliveredTo)
	s.Equal(held.Id, sessionID)
}

// A person who opted out fails the run for good even when the task's config is gone. Defect
// caught: the missing config failing the run first, so it is tried again and again.
func (s *WhatsAppChannelSuite) TestAnOptedOutPersonWhoseTaskConfigIsGoneFailsAsOptedOut() {
	person := "16505551234"
	task, _ := s.templateTask(s.digits(), person, confirmationTemplate)
	s.Require().NoError(s.store.OptOuts.Insert(context.Background(), &store.OptOut{
		CustomerID: s.customerID(), Recipient: "+" + person, Channel: "whatsapp", Source: "api",
	}))
	s.deleteConfig()

	_, _, err := s.deliverTask(task)

	s.failedAs(err, scheduling.ReasonUnreachable, true)
}

// Past the window, a task whose config is gone has no template to send, so it fails with
// outside_window for good before the turn, as it did before templates. Defect caught: the missing
// config failing the run as a store error, so it is tried again until its attempts run out.
func (s *WhatsAppChannelSuite) TestATaskPastTheWindowWhoseConfigIsGoneFailsOutsideTheWindow() {
	task, channel := s.templateTask(s.digits(), "16505551234", confirmationTemplate)
	s.pastTheWindow(channel)
	s.deleteConfig()

	_, _, err := s.deliverTask(task)

	s.failedAs(err, scheduling.ReasonOutsideWindow, true)
	s.Zero(s.scheduledTurns())
}

// Past the window, a config the store fails to read is tried again, since the store may answer
// the next attempt. Defect caught: the failure read as a config that lists no template, so the
// run fails with outside_window for good.
func (s *WhatsAppChannelSuite) TestATaskPastTheWindowWhoseConfigCannotBeReadIsTriedAgain() {
	task, channel := s.templateTask(s.digits(), "16505551234", confirmationTemplate)
	s.pastTheWindow(channel)
	// The update drops the config from the cache, so the delivery reads it from Postgres.
	s.Require().NoError(s.store.AgentConfigs.Update(context.Background(), &s.config))
	s.failQueries(`FROM "agent_configs"`)

	_, _, err := s.deliverTask(task)

	s.Require().Error(err)
	var failure *scheduling.Failure
	s.False(errors.As(err, &failure) && failure.Final, "a final failure: %v", err)
	s.Equal(scheduling.ReasonFailed, scheduling.ReasonOf(err))
	s.Zero(s.scheduledTurns())
}

// Past the window, a line that cannot send a template is refused before the delivery waits for
// the thread's turn, as before templates. Defect caught: the refusal left to the session check
// after the lease, so the task waits for another turn and opens a session only to refuse it.
func (s *WhatsAppChannelSuite) TestATaskPastTheWindowOnALineWithoutAWABADoesNotWaitForTheThread() {
	task, channel := s.templateTask("", "16505551234", confirmationTemplate)
	s.pastTheWindow(channel)
	taken, err := s.takeThreadTurn(channel, "another-turn")
	s.Require().NoError(err)
	s.Require().True(taken)
	s.T().Cleanup(func() { s.releaseThreadTurn(channel, "another-turn") })
	answered := make(chan error, 1)
	go func() {
		_, _, err := s.deliverTask(task)
		answered <- err
	}()

	select {
	case err := <-answered:
		s.failedAs(err, scheduling.ReasonOutsideWindow, true)
	case <-time.After(deliveryWait):
		s.FailNow("the delivery waited for the thread's turn")
	}
}

// Inside the window, a task whose config is gone and that no session on the thread can carry fails
// and is tried again, as before templates. Defect caught: the session opened on an empty config.
func (s *WhatsAppChannelSuite) TestATaskWhoseConfigIsGoneWithNoSessionIsTriedAgain() {
	task, _ := s.templateTask(s.digits(), "16505551234", confirmationTemplate)
	s.deleteConfig()

	_, _, err := s.deliverTask(task)

	s.Require().Error(err)
	s.ErrorIs(err, store.ErrNoAgentConfig, "the run fails on the gone config, not on a session opened without one")
	var failure *scheduling.Failure
	s.False(errors.As(err, &failure) && failure.Final, "a final failure: %v", err)
	s.Zero(s.scheduledTurns())
}

// holdTemplates has the test's Meta keep its answer to every template send until the returned
// release is called, which the test's cleanup also does.
func (s *WhatsAppChannelSuite) holdTemplates() (release func()) {
	held := make(chan struct{})
	s.meta.mu.Lock()
	s.meta.held = held
	s.meta.mu.Unlock()
	release = sync.OnceFunc(func() { close(held) })
	s.T().Cleanup(release)
	return release
}

// A template that Meta is still taking when the delivery stops waiting for the reply counts once
// Meta has answered: the delivery waits for the send, and the run is delivered on WhatsApp. Defect
// caught: the mark read while the send is in flight, so the run fails though the person gets the
// template.
func (s *WhatsAppChannelSuite) TestATemplateStillBeingSentWhenTheDeliveryStopsWaitingDeliversTheRun() {
	task, channel := s.templateTask(s.digits(), "16505551234", confirmationTemplate)
	s.pastTheWindow(channel)
	s.planTool("send_whatsapp_template", orderCall(orderVariables))
	window := s.router.replyWindow
	s.router.replyWindow = time.Second
	s.T().Cleanup(func() { s.router.replyWindow = window })
	release := s.holdTemplates()
	type answer struct {
		deliveredTo string
		err         error
	}
	answered := make(chan answer, 1)
	go func() {
		_, deliveredTo, err := s.deliverTask(task)
		answered <- answer{deliveredTo, err}
	}()
	s.Require().Eventually(func() bool { return len(s.templatesSent()) == 1 }, deliveryWait, 10*time.Millisecond,
		"the template was never sent")
	s.Never(func() bool { return len(answered) > 0 }, 2*s.router.replyWindow, 20*time.Millisecond,
		"the delivery answered while the template was still being sent")

	release()

	select {
	case got := <-answered:
		s.Require().NoError(got.err)
		s.Equal("whatsapp", got.deliveredTo)
	case <-time.After(deliveryWait):
		s.FailNow("the delivery never answered")
	}
	s.Len(s.templatesSent(), 1)
}

// A person who opted out is refused before the turn past the window too, on a line that can send
// templates. Defect caught: the window checked before the opt-out, so a turn is paid for that may
// send nothing.
func (s *WhatsAppChannelSuite) TestAnOptedOutPersonPastTheWindowRunsNoTurn() {
	person := "16505551234"
	task, channel := s.templateTask(s.digits(), person, confirmationTemplate)
	s.pastTheWindow(channel)
	s.Require().NoError(s.store.OptOuts.Insert(context.Background(), &store.OptOut{
		CustomerID: s.customerID(), Recipient: "+" + person, Channel: "whatsapp", Source: "api",
	}))
	s.planTool("send_whatsapp_template", orderCall(orderVariables))

	_, _, err := s.deliverTask(task)

	s.failedAs(err, scheduling.ReasonUnreachable, true)
	s.Zero(s.scheduledTurns(), "no turn ran")
	s.Empty(s.templatesSent())
}

// The control inside the window: a task on a line with templates sends the agent's text, and the
// turn is not told the window is closed.
func (s *WhatsAppChannelSuite) TestATaskInsideTheWindowOnALineWithTemplatesSendsItsText() {
	task, _ := s.templateTask(s.digits(), "16505551234", confirmationTemplate)

	_, deliveredTo, err := s.deliverTask(task)

	s.Require().NoError(err)
	s.Equal("whatsapp", deliveredTo)
	s.Equal("Done.", s.took(2)[1].text)
	s.False(s.heardAny("WhatsApp will not deliver"))
}

// unsentAfterTemplate is the warning for a scheduled turn whose template went out and whose
// text the line refused.
const unsentAfterTemplate = "a scheduled task's template went out, but its reply could not be sent"

// Inside the window a turn may send a template and text. When Meta refuses the text, the run is
// still delivered, since the template reached the person, and the refusal is logged. Defect caught:
// the refusal dropped with no trace, or logged with the error's text, which for a refusal for money
// can name an API key.
func (s *WhatsAppChannelSuite) TestATemplateThatWentOutWithATextMetaRefusedIsDeliveredAndLogged() {
	task, _ := s.templateTask(s.digits(), "16505551234", confirmationTemplate)
	s.planTool("send_whatsapp_template", orderCall(orderVariables))
	s.meta.mu.Lock()
	s.meta.textRefusal = &metaRefusal{status: http.StatusBadRequest, body: `{"error": {"message": "synthetic refusal", "code": 100}}`}
	s.meta.mu.Unlock()

	_, deliveredTo, err := s.deliverTask(task)

	s.Require().NoError(err)
	s.Equal("whatsapp", deliveredTo)
	s.Len(s.templatesSent(), 1)
	s.Contains(s.logged.String(), unsentAfterTemplate)
	s.Regexp(`could not be sent" task=\S+ run=\S+ reason=delivery_failed(\s|$)`, s.logged.String())
}

// A reply past the window, such as one in a session a caller keeps open on the thread, is not sent
// and logs no failure, on the inline path and the task path. Defect caught: free text sent to Meta
// past the window, or a 131047 logged as an error on every such reply.
func (s *WhatsAppChannelSuite) TestAReplyPastTheWindowIsNotSent() {
	unit := s.templateLine(s.digits())
	channel := s.templateTurn(unit, "16505551234", 1)
	s.pastTheWindow(channel)
	bridge := s.bridge.(*channelbridge.Bridge)
	reply := func() conversation.FinishedReply {
		return conversation.FinishedReply{Customer: s.customerID(), CID: chatlog.ChannelType + ":" + channel,
			MessageID: store.NewID(), Text: "Are you still there?"}
	}

	logged := len(s.logged.String())
	bridge.Reply(reply())
	s.Require().Eventually(func() bool { return bridge.Replying() == 0 }, settleFor, 10*time.Millisecond)
	err := bridge.SendAsyncReply(context.Background(), reply())
	sendErr := bridge.Send(reply())

	s.NoError(err, "a task that only repeats it is not run again")
	s.True(errors.Is(sendErr, channelbridge.ErrOutsideWindow), "%v", sendErr)
	s.Len(s.meta.sent(), 1)
	s.NotContains(s.logged.String()[logged:], "could not send a reply to its external thread")
}

// Past the window, a session the delivery opens whose template lookup fails is tried again, since
// the store may answer the next attempt. Defect caught: the session opened without the tool after
// a passing store blip, so the run fails with outside_window for good.
func (s *WhatsAppChannelSuite) TestATaskPastTheWindowWhoseTemplateLookupFailsIsTriedAgain() {
	task, channel := s.templateTask(s.digits(), "16505551234", confirmationTemplate)
	s.pastTheWindow(channel)
	// Reachable reads the line's connection once, the session's connectors once, and the
	// template lookup (Bridge.Templates) next.
	s.failQueriesAfter("id = '"+s.config.Connectors[0].Connection.ConnectionID+"'", 2, 1)

	_, _, err := s.deliverTask(task)

	s.Require().Error(err)
	var failure *scheduling.Failure
	s.False(errors.As(err, &failure) && failure.Final, "a final failure: %v", err)
	s.Zero(s.scheduledTurns())
	s.Contains(s.logged.String(), "could not read the WhatsApp templates of a thread's line")
}

// awayOn has the person write on unit, waits for the agent's answer, and leaves their last message
// 25 hours old. It returns the thread channel.
func (s *WhatsAppChannelSuite) awayOn(unit, person string) string {
	s.Require().Equal(http.StatusOK, s.deliver(s.received(unit, person, "Hi")))
	channel := s.threadChannel(person)
	s.took(1)
	s.pastTheWindow(channel)
	return channel
}

// followUp sends a reply on channel, as a backend's follow-up is sent, and returns why it did not
// go out.
func (s *WhatsAppChannelSuite) followUp(channel string) error {
	return s.bridge.(*channelbridge.Bridge).Send(conversation.FinishedReply{Customer: s.customerID(),
		CID: chatlog.ChannelType + ":" + channel, MessageID: store.NewID(), Text: "Your appointment is confirmed"})
}

// A voice note is a message Meta's window opens on, though the manifest does not read it, so the
// next reply goes out. Defect caught: the router's window moved only by a message it reads, so
// the reply is dropped where Meta would have taken it.
func (s *WhatsAppChannelSuite) TestAVoiceNotePastTheWindowLetsTheNextReplyOut() {
	person := s.digits()
	channel := s.awayOn(s.unit, person)
	voice := s.message(person, "audio")
	voice["audio"] = map[string]any{"mime_type": "audio/ogg; codecs=opus", "sha256": "c3ludGhldGlj", "id": s.digits(), "voice": true}
	s.Require().Equal(http.StatusOK, s.deliver(s.delivery(s.unit, voice)))

	s.Require().NoError(s.followUp(channel))
	s.Equal("Your appointment is confirmed", s.took(2)[1].text)
}

// A sticker and a location open the window too, each on its own. Defect caught: only some of the
// kinds the manifest does not read moving the window.
func (s *WhatsAppChannelSuite) TestAStickerOrALocationPastTheWindowLetsTheNextReplyOut() {
	person := s.digits()
	channel := s.awayOn(s.unit, person)
	sticker := s.message(person, "sticker")
	sticker["sticker"] = map[string]any{"mime_type": "image/webp", "sha256": "c3ludGhldGlj", "id": s.digits(), "animated": false}
	s.Require().Equal(http.StatusOK, s.deliver(s.delivery(s.unit, sticker)))
	s.Require().NoError(s.followUp(channel))
	s.pastTheWindow(channel)
	location := s.message(person, "location")
	location["location"] = map[string]any{"latitude": 37.48, "longitude": -122.15, "name": "Dental Co"}
	s.Require().Equal(http.StatusOK, s.deliver(s.delivery(s.unit, location)))

	s.Require().NoError(s.followUp(channel))
	s.Len(s.took(3), 3)
}

// A video without a caption is a kind the manifest has, and it skips the message for its empty
// text. It still opens the window. Defect caught: a kind that the manifest knows but skips left out.
func (s *WhatsAppChannelSuite) TestAVideoWithoutACaptionPastTheWindowLetsTheNextReplyOut() {
	person := s.digits()
	channel := s.awayOn(s.unit, person)
	s.Require().Equal(http.StatusOK, s.deliver(s.delivery(s.unit, s.captioned(person, "video", ""))))

	s.Require().NoError(s.followUp(channel))
	s.Len(s.took(2), 2)
}

// A tap on a line still on revision 3, which reads no tap, opens the window, and its drop is
// logged at info, since every line made before revision 5 drops taps. Defects caught: the reply
// dropped, and a WARN for normal traffic.
func (s *WhatsAppChannelSuite) TestATapOnARevision3LinePastTheWindowLetsTheNextReplyOut() {
	s.pinTo(3)
	person := s.digits()
	channel := s.awayOn(s.unit, person)
	s.Require().Equal(http.StatusOK, s.deliver(s.delivery(s.unit, s.tap(person, "Yes", "Yes"))))

	s.Require().NoError(s.followUp(channel))
	s.Len(s.took(2), 2)
	s.Contains(s.logged.String(), `level=INFO msg="dropped an inbound message the revision of its connection does not read"`)
	s.NotContains(s.logged.String(), `level=WARN msg="dropped an inbound message the revision of its connection does not read"`)
}

// A tap on a line without a waba_id goes to the unhandled destinations, and still opens the
// window. Defect caught: the reply dropped after a tap the agent does not take.
func (s *WhatsAppChannelSuite) TestATapOnALineWithoutAWABAIDPastTheWindowLetsTheNextReplyOut() {
	person := s.digits()
	channel := s.awayOn(s.unit, person)
	s.Require().Equal(http.StatusOK, s.deliver(s.delivery(s.unit, s.tap(person, "APPT_CONFIRM_77", "Confirm"))))

	s.Require().NoError(s.followUp(channel))
	s.Len(s.took(2), 2)
}

// A message whose window the store cannot record is answered 500, so Meta delivers it again:
// an interactive reply the manifest does not read, a tap on a line without a waba_id, and a tap on a
// revision-3 line. Defect caught: the failure dropped, so the window stays closed and the next
// reply is lost.
func (s *WhatsAppChannelSuite) TestAMessageWhoseWindowCannotBeRecordedIsDeliveredAgain() {
	person := s.digits()
	s.awayOn(s.unit, person)
	voice := s.message(person, "interactive")
	voice["interactive"] = map[string]any{"type": "button_reply", "button_reply": map[string]any{"id": "yes", "title": "Yes"}}
	s.failQueries(`UPDATE "channel_threads"`)

	s.Equal(http.StatusInternalServerError, s.deliver(s.delivery(s.unit, voice)))
	s.Equal(http.StatusInternalServerError, s.deliver(s.delivery(s.unit, s.tap(person, "Yes", "Yes"))))
	s.pinTo(3)
	s.Equal(http.StatusInternalServerError, s.deliver(s.delivery(s.unit, s.tap(person, "Yes", "Yes"))))
}

// A window the store cannot record does not hold back another person's text in the same
// delivery: Meta batches several people into one, and the 500 asks it to deliver the voice note
// again. Defect caught: the mark before Deliver, which answers 500 before the other person's text
// is queued.
func (s *WhatsAppChannelSuite) TestAWindowThatCannotBeRecordedKeepsTheTextBesideIt() {
	person := s.digits()
	s.awayOn(s.unit, person)
	other := s.digits()
	voice := s.message(person, "interactive")
	voice["interactive"] = map[string]any{"type": "button_reply", "button_reply": map[string]any{"id": "yes", "title": "Yes"}}
	s.failQueries(`UPDATE "channel_threads"`)

	s.Equal(http.StatusInternalServerError, s.deliver(s.delivery(s.unit, s.text(other, "Hi"), voice)))
	s.threadChannel(other)
}

// A tap that take drops does not hold back the text after it, when the store cannot record the
// window. The answer is 500, which asks Meta to deliver again for the tap's window, and the other
// person's thread is linked and its text answered by then. Defect caught: the window written inside
// Deliver's loop, so the failure returned at the tap and left the text for Meta's retry.
func (s *WhatsAppChannelSuite) TestADroppedTapWhoseWindowCannotBeRecordedKeepsTheTextAfterIt() {
	s.tapBeforeAText()
}

// The same on a line still on revision 3, whose tap take drops for its revision, not for its inputs.
func (s *WhatsAppChannelSuite) TestARevision3TapWhoseWindowCannotBeRecordedKeepsTheTextAfterIt() {
	s.pinTo(3)
	s.tapBeforeAText()
}

// tapBeforeAText delivers a tap and then another person's text while no window can be recorded, and
// checks the text is taken.
func (s *WhatsAppChannelSuite) tapBeforeAText() {
	person := s.digits()
	s.awayOn(s.unit, person)
	answered := len(s.meta.sent())
	other := s.digits()
	s.failQueries(`UPDATE "channel_threads"`)

	s.Equal(http.StatusInternalServerError, s.deliver(s.delivery(s.unit, s.tap(person, "APPT_CONFIRM_77", "Confirm"), s.text(other, "Hi"))))

	s.threadChannel(other)
	s.took(answered + 1)
}

// A delivery whose store accepts one write to channel_threads records a dropped tap and a voice
// note in that one statement, since each message of the delivery used to be a statement of its own.
// Defects caught: the tap marked on its own before the voice note's mark, which the second write
// then fails, and either person left with a closed window.
func (s *WhatsAppChannelSuite) TestADroppedTapAndAVoiceNoteAreRecordedInOneStatement() {
	tapper, speaker := s.digits(), s.digits()
	tapped := s.awayOn(s.unit, tapper)
	spoke := s.awayOn(s.unit, speaker)
	voice := s.message(speaker, "audio")
	voice["audio"] = map[string]any{"mime_type": "audio/ogg", "id": s.digits(), "voice": true}
	s.failQueriesAfter(`UPDATE "channel_threads"`, 1, math.MaxInt64)

	s.Require().Equal(http.StatusOK, s.deliver(s.delivery(s.unit, s.tap(tapper, "APPT_CONFIRM_77", "Confirm"), voice)))

	s.True(s.wroteRecently(tapped), "the tap is dropped and its person wrote")
	s.True(s.wroteRecently(spoke), "the voice note is unread and its person wrote")
}

// wroteRecently is whether the person of channel last wrote within the hour, as stored.
func (s *WhatsAppChannelSuite) wroteRecently(channel string) bool {
	var recent bool
	s.Require().NoError(s.store.GlobalDB().QueryRowContext(context.Background(),
		"SELECT last_inbound_at > now() - interval '1 hour' FROM channel_threads WHERE channel_id = ?", channel).Scan(&recent))
	return recent
}

// A voice note in the same delivery as another person's text still opens its person's window.
// Defects caught: the mark done only for a delivery with no message the manifest reads, and the
// mark's failure ignored when the delivery has one.
func (s *WhatsAppChannelSuite) TestAVoiceNoteBesideAnotherPersonsTextLetsTheNextReplyOut() {
	person := s.digits()
	channel := s.awayOn(s.unit, person)
	voice := s.message(person, "audio")
	voice["audio"] = map[string]any{"mime_type": "audio/ogg", "id": s.digits(), "voice": true}

	s.Require().Equal(http.StatusOK, s.deliver(s.delivery(s.unit, s.text(s.digits(), "Hi"), voice)))
	s.Require().NoError(s.followUp(channel))
}

// The control: a delivery report is Meta's news about the agent's own message, not the person
// writing, so the window stays closed and the reply is dropped with an info line that names the
// thread. Defect caught: any webhook on the number moving the window, so Meta refuses the reply.
func (s *WhatsAppChannelSuite) TestADeliveryReportPastTheWindowKeepsItClosed() {
	person := s.digits()
	channel := s.awayOn(s.unit, person)
	statuses := []byte(`{"object":"whatsapp_business_account","entry":[{"id":"1","changes":[{"field":"messages","value":{` +
		`"messaging_product":"whatsapp","metadata":{"display_phone_number":"15550783881","phone_number_id":"` + s.unit + `"},` +
		`"statuses":[{"id":"wamid.out","status":"read","timestamp":"1749416383","recipient_id":"` + person + `"}]}}]}]}`)
	s.Require().Equal(http.StatusOK, s.deliver(statuses))

	s.ErrorIs(s.followUp(channel), channelbridge.ErrOutsideWindow)
	s.Never(func() bool { return len(s.meta.sent()) > 1 }, dropped, 20*time.Millisecond)
	s.Contains(s.logged.String(), `level=INFO msg="dropped a reply past the reply window of its thread" connector=whatsapp app_id=`+
		s.customerID()+` connection=`+s.connection.ID+` channel=`+channel)
}

// A config whose bindings list no template reads no store when a session opens on a WhatsApp
// thread. Defect caught: every session open reading the thread and the connection for nothing.
func (s *WhatsAppChannelSuite) TestALineWithoutTemplatesReadsNoStore() {
	s.failQueries("channel_threads")

	templates, err := s.bridge.(*channelbridge.Bridge).Templates(context.Background(), s.customerID(), "thread-"+s.utils.uuid(), s.config.Connectors)

	s.NoError(err)
	s.Empty(templates)
}

// Past the window, a line whose connection has no waba_id can send no template, so the run ends
// outside_window for good without reading the config, as before templates. Defect caught: the
// config read first, so a store that fails it has the run tried again.
func (s *WhatsAppChannelSuite) TestATaskPastTheWindowOnALineWithoutAWABAReadsNoConfig() {
	task, channel := s.templateTask("", "16505551234", confirmationTemplate)
	s.pastTheWindow(channel)
	// The update drops the config from the cache, so a read would reach Postgres.
	s.Require().NoError(s.store.AgentConfigs.Update(context.Background(), &s.config))
	s.failQueries(`FROM "agent_configs"`)

	_, _, err := s.deliverTask(task)

	s.failedAs(err, scheduling.ReasonOutsideWindow, true)
	s.Zero(s.scheduledTurns())
}

//go:build integration

package channelbridge

import (
	"fmt"
	"log/slog"
	"time"

	bridgetasks "github.com/GetStream/Vision-Agents/acceleration/internal/channelbridge/tasks"
	"github.com/GetStream/Vision-Agents/acceleration/internal/store"
	"github.com/GetStream/Vision-Agents/acceleration/internal/tasks"
	"github.com/GetStream/Vision-Agents/acceleration/internal/tasks/taskstest"
)

// windowTimer is a bridge whose window timers go to a manual task runner, whose worker is
// started, and the runner.
func (s *InboundSuite) windowTimer() (*Bridge, *taskstest.Runner) {
	runner := taskstest.New(s.T(), taskstest.Manual())
	bridge := s.newBridge(&Options{Tasks: tasks.NewManager(runner)})
	bridgetasks.Register(runner.Registry(), bridgetasks.Deps{Windows: bridge})
	bridge.Start(s.ctx, nil)
	return bridge, runner
}

// A person's WhatsApp message, once written, schedules the end of the thread's window at 24
// hours after it, under an id of the thread and that end. Defect caught: no timer, so no
// «window closed» notice ever.
func (s *InboundSuite) TestAWrittenWhatsAppMessageSchedulesTheEndOfItsWindow() {
	thread := s.thread("whatsapp")
	s.queue(thread, "m-1", "hello", nil)

	_, runner := s.windowTimer()

	s.Require().Eventually(func() bool { return s.row(thread, "m-1").State == store.ChannelInboundDone }, 5*time.Second, 10*time.Millisecond)
	s.Equal(1, runner.PendingCount())
	runner.Advance(whatsAppWindow - time.Minute)
	_, ran := runner.RunNext(s.ctx)
	s.False(ran, "not before the window's end")
	linked, err := s.store.ChannelThreads.Get(s.ctx, thread.ChannelID)
	s.Require().NoError(err)
	runner.Advance(2 * time.Minute)
	record, ran := runner.RunNext(s.ctx)
	s.Require().True(ran)
	s.Equal(fmt.Sprintf("channelbridge:window_close:%s:%d", thread.ChannelID, linked.LastInboundAt.Add(whatsAppWindow).Unix()), record.ID)
}

// Catches a router without ChatBridge (chat.bridge_callers) that still sets a window timer, writes a
// notice or queues a WhatsApp status: with no staff in Chat to read them, none of the three is
// needed.
func (s *InboundSuite) TestABridgeWithoutChatBridgeSetsNoTimerWritesNoNoticeAndQueuesNoStatus() {
	thread := s.thread("whatsapp")
	s.queue(thread, "m-1", "hello", nil)
	runner := taskstest.New(s.T(), taskstest.Manual())
	bridge, err := New(Options{
		Store: s.store, Stream: s.stream, Transports: s.transports, Resolver: s.resolver, Tasks: tasks.NewManager(runner),
		Logger: slog.New(slog.NewTextHandler(s.logs, nil)), InboundPoll: 10 * time.Millisecond,
	})
	s.Require().NoError(err)
	s.T().Cleanup(bridge.Close)
	// Register the window task, so a window timer set by the written message would count as pending.
	bridgetasks.Register(runner.Registry(), bridgetasks.Deps{Windows: bridge})
	bridge.Start(s.ctx, nil)
	s.Require().Eventually(func() bool { return s.row(thread, "m-1").State == store.ChannelInboundDone }, 5*time.Second, 10*time.Millisecond)
	linked, err := s.store.ChannelThreads.Get(s.ctx, thread.ChannelID)
	s.Require().NoError(err)
	// The thread's own person opted out, so an opt-out notice that ran would be written.
	source := episodeSources[linked.ConnectorID]
	s.Require().NoError(s.store.OptOuts.Insert(s.ctx, &store.OptOut{CustomerID: linked.CustomerID,
		Recipient: source.recipientOf(linked.ThreadKey), Channel: source.optOuts, Source: "keyword"}))
	// The thread has been idle for 100 days, more than the prune's 90, so a thread prune that ran
	// would delete it.
	_, err = s.store.GlobalDB().ExecContext(s.ctx, "UPDATE channel_threads SET last_inbound_at = now() - interval '100 days' WHERE channel_id = ?", linked.ChannelID)
	s.Require().NoError(err)
	bridge.Close() // stops the worker, the only other caller of prune, so prune cannot race it
	bridge.pruned = time.Time{}
	bridge.prune(s.ctx)
	_, err = s.store.ChannelThreads.Get(s.ctx, linked.ChannelID)
	s.Require().NoError(err, "the idle thread is not pruned")

	bridge.announceRefusal(s.ctx, linked, ErrOutsideWindow)
	bridge.announceOptOuts(s.ctx, linked)
	// Opted in again, so a Resend that ran would send rather than be held back by the opt-out.
	s.Require().NoError(s.store.OptOuts.RevokeAll(s.ctx, linked.CustomerID, source.recipientOf(linked.ThreadKey), source.optOuts))
	statusErr := bridge.Statuses(s.ctx, linked.CustomerID,
		[]byte(`{"entry":[{"changes":[{"value":{"statuses":[{"id":"wamid.1","status":"delivered","recipient_id":"1"}]}}]}]}`))

	s.Require().NoError(statusErr)
	// A task queued while ChatBridge ran can run after ChatBridge was turned off. Such a task must
	// do nothing.
	// A later message moved the window, so a CloseWindow that ran would set its timer again.
	_, err = s.store.GlobalDB().ExecContext(s.ctx, "UPDATE channel_threads SET last_inbound_at = now() + interval '1 hour' WHERE channel_id = ?", linked.ChannelID)
	s.Require().NoError(err)
	s.Require().NoError(bridge.CloseWindow(s.ctx, linked.ChannelID))
	sent := &store.BridgeMessage{WAMID: "wamid.1", CustomerID: linked.CustomerID, StreamAppPK: linked.StreamAppPK,
		ChatMessageID: linked.ChannelID + "-m-1", PhoneNumberID: linked.ProviderUnitID, Recipient: linked.ThreadKey}
	s.Require().NoError(s.store.BridgeMessages.Insert(s.ctx, sent))
	s.Require().NoError(bridge.ApplyStatus(s.ctx, bridgetasks.Status{CustomerID: linked.CustomerID, WAMID: "wamid.1", Status: "delivered"}))
	s.Require().NoError(bridge.Resend(s.ctx, bridgetasks.Resend{CustomerID: linked.CustomerID, ChannelID: linked.ChannelID, ChatMessageID: linked.ChannelID + "-m-1", Send: 1}))
	s.Zero(runner.PendingCount(), "no window timer and no status task")
	s.Empty(s.systemMessages(thread.ChannelID))
	kept, err := s.store.BridgeMessages.Get(s.ctx, linked.CustomerID, "wamid.1")
	s.Require().NoError(err)
	s.Empty(kept.Status, "no status written")
	sends, err := s.store.BridgeMessages.Sends(s.ctx, linked.CustomerID, linked.ChannelID+"-m-1")
	s.Require().NoError(err)
	s.Equal(1, sends, "nothing sent again")
}

// A Slack message has no window, so nothing is scheduled.
func (s *InboundSuite) TestAMessageOnALineWithNoWindowSchedulesNothing() {
	thread := s.thread("slack_bot")
	s.queue(thread, "1793125611.816139", "hello", nil)

	_, runner := s.windowTimer()

	s.Require().Eventually(func() bool { return s.row(thread, "1793125611.816139").State == store.ChannelInboundDone }, 5*time.Second, 10*time.Millisecond)
	s.Equal(0, runner.PendingCount())
}

// The person wrote again after the timer was set, as a voice note the worker never writes
// does (markInbound): the timer finds the window open, announces nothing, and is set again at
// the new end. Defect caught: «window closed» posted while the person can still be reached.
func (s *InboundSuite) TestATimerWhoseWindowALaterMessageMovedIsSetAgain() {
	thread := s.thread("whatsapp")
	s.queue(thread, "m-1", "hello", nil)
	bridge, runner := s.windowTimer()
	s.Require().Eventually(func() bool { return s.row(thread, "m-1").State == store.ChannelInboundDone }, 5*time.Second, 10*time.Millisecond)
	_, err := s.store.GlobalDB().ExecContext(s.ctx, "UPDATE channel_threads SET last_inbound_at = now() + interval '1 hour' WHERE channel_id = ?", thread.ChannelID)
	s.Require().NoError(err)

	runner.Advance(whatsAppWindow + time.Minute)
	record, ran := runner.RunNext(s.ctx)

	s.Require().True(ran)
	s.Require().NoError(record.Err)
	s.Equal(1, runner.PendingCount(), "the timer is set at the new end")
	s.Empty(s.systemMessages(thread.ChannelID))
	s.NoError(bridge.CloseWindow(s.ctx, "thread-gone"), "a thread erased since the timer was set is no failure")
}

// systemMessages are the notices stored in a channel.
func (s *InboundSuite) systemMessages(channelID string) []map[string]any {
	var found []map[string]any
	for _, message := range s.chat.Stored(channelID) {
		if message["type"] == "system" {
			found = append(found, message)
		}
	}
	return found
}

//go:build integration

package chatbridge_test

import (
	"context"
	"errors"
	"io"
	"log/slog"
	"math/rand/v2"
	"strconv"
	"strings"
	"sync"
	"time"

	bridgev1 "github.com/GetStream/protocol/protobuf/bridge/v1"

	"github.com/GetStream/Vision-Agents/acceleration/internal/channelbridge"
	"github.com/GetStream/Vision-Agents/acceleration/internal/chatbridge"
	"github.com/GetStream/Vision-Agents/acceleration/internal/chatbridge/tasks"
	"github.com/GetStream/Vision-Agents/acceleration/internal/store"
	"github.com/GetStream/Vision-Agents/acceleration/internal/tasks"
)

// sentEvents records what the worker sent, in the order it sent it, as "kind:message id". A
// channel in block waits in its first send until it is closed; fail answers each send of a
// message id with the error it returns, until it returns nil.
type sentEvents struct {
	mu    sync.Mutex
	sent  map[string][]string
	block map[string]chan struct{}
	fail  func(messageID string) error
	// inSend, when set, runs at the start of every send.
	inSend func(ctx context.Context)
}

func (e *sentEvents) record(ctx context.Context, thread store.ChannelThread, kind, messageID string) error {
	e.mu.Lock()
	gate := e.block[thread.ChannelID]
	fail, inSend := e.fail, e.inSend
	e.mu.Unlock()
	if inSend != nil {
		inSend(ctx)
	}
	if gate != nil {
		select {
		case <-gate:
		case <-ctx.Done():
			return ctx.Err()
		}
	}
	if fail != nil {
		if err := fail(messageID); err != nil {
			return err
		}
	}
	e.mu.Lock()
	defer e.mu.Unlock()
	e.sent[thread.ChannelID] = append(e.sent[thread.ChannelID], kind+":"+messageID)
	return nil
}

func (e *sentEvents) of(channelID string) []string {
	e.mu.Lock()
	defer e.mu.Unlock()
	return append([]string(nil), e.sent[channelID]...)
}

func (e *sentEvents) SendStaffMessage(ctx context.Context, thread store.ChannelThread, message channelbridge.StaffMessage) error {
	return e.record(ctx, thread, "message", message.ID)
}

func (e *sentEvents) SendStaffReaction(ctx context.Context, thread store.ChannelThread, _, messageID, _ string) error {
	return e.record(ctx, thread, "reaction", messageID)
}

func (e *sentEvents) SendReadReceipt(ctx context.Context, thread store.ChannelThread, lastRead string) error {
	return e.record(ctx, thread, "read", lastRead)
}

func (e *sentEvents) SendTyping(context.Context, store.ChannelThread) error { return nil }

func (e *sentEvents) NoticeNotSent(_ context.Context, thread store.ChannelThread, messageID string) error {
	e.mu.Lock()
	defer e.mu.Unlock()
	e.sent[thread.ChannelID] = append(e.sent[thread.ChannelID], "not sent:"+messageID)
	return nil
}

func (e *sentEvents) NoticeOpenElsewhere(_ context.Context, thread store.ChannelThread, _ time.Time) error {
	e.mu.Lock()
	defer e.mu.Unlock()
	e.sent[thread.ChannelID] = append(e.sent[thread.ChannelID], "open elsewhere")
	return nil
}

func (e *sentEvents) MarkUndelivered(_ context.Context, thread store.ChannelThread, messageID, reason string) {
	e.mu.Lock()
	defer e.mu.Unlock()
	e.sent[thread.ChannelID] = append(e.sent[thread.ChannelID], "undelivered "+reason+":"+messageID)
}

func (e *sentEvents) NoticeStaffChange(ctx context.Context, thread store.ChannelThread, messageID string, deleted bool) error {
	if deleted {
		return e.record(ctx, thread, "deleted", messageID)
	}
	return e.record(ctx, thread, "edited", messageID)
}

// The tests below deliver events over ChatBridge and run their tasks the way several workers
// do: at once, in any order, each retried until it ends.

// worker is a router's worker; each call is another one, on the same database.
func (s *DeliverSuite) worker() chatbridge.Worker {
	return chatbridge.Worker{
		Threads: s.Store.ChannelThreads, Seen: s.Store.DeliveriesSeen, Outbox: s.Store.ChatBridgeOutbox, Sender: s.events,
		Logger: slog.New(slog.NewTextHandler(io.Discard, nil)),
	}
}

// work runs every task queued, at once and shuffled, each retried until it ends.
func (s *DeliverSuite) work(ctx context.Context, worker chatbridge.Worker) {
	queued := s.queued()
	rand.Shuffle(len(queued), func(i, j int) { queued[i], queued[j] = queued[j], queued[i] })
	var wg sync.WaitGroup
	for _, task := range queued {
		wg.Go(func() { s.run(ctx, worker, task.Args) })
	}
	wg.Wait()
}

// run is one task, retried as the queue retries it.
func (s *DeliverSuite) run(ctx context.Context, worker chatbridge.Worker, task chatbridgetasks.Deliver) {
	var err error
	for range 1000 {
		err = worker.HandleChatBridgeDelivery(ctx, task)
		if err == nil || tasks.IsSkipRetry(err) || ctx.Err() != nil {
			return
		}
		time.Sleep(5 * time.Millisecond)
	}
	s.Fail("a task never ended", "%v", err)
}

// deliverAll delivers reqs at once, as Chat's queue hands them over.
func (s *DeliverSuite) deliverAll(reqs []*bridgev1.DeliverRequest) {
	var wg sync.WaitGroup
	for _, req := range reqs {
		wg.Go(func() {
			answer, err := s.deliver(req)
			s.NoError(err)
			s.Equal(bridgev1.DeliverResponse_STATUS_ACCEPTED, answer)
		})
	}
	wg.Wait()
}

// staffMessages are n messages of cid Chat wrote a millisecond apart, in the order it wrote them,
// and what sending them records. The i-th is m-i of the channel, as an id unique to the app.
func staffMessages(cid string, n int) ([]*bridgev1.DeliverRequest, []string) {
	at := time.Now().Add(-time.Minute)
	reqs, sent := make([]*bridgev1.DeliverRequest, n), make([]string, n)
	for i := range n {
		id := "m-" + strconv.Itoa(i) + "-" + channelOf(cid)
		reqs[i] = messageNew(cid, id)
		reqs[i].OccurredAtMs = at.Add(time.Duration(i) * time.Millisecond).UnixMilli()
		sent[i] = "message:" + id
	}
	return reqs, sent
}

func shuffled(reqs []*bridgev1.DeliverRequest) []*bridgev1.DeliverRequest {
	out := append([]*bridgev1.DeliverRequest(nil), reqs...)
	rand.Shuffle(len(out), func(i, j int) { out[i], out[j] = out[j], out[i] })
	return out
}

func channelOf(cid string) string {
	_, id, _ := strings.Cut(cid, ":")
	return id
}

// Defect: three agents' messages 1-2-3 reached WhatsApp as 3-2-1, each task sending on its own.
func (s *DeliverSuite) TestAChannelsMessagesAreSentInTheOrderChatWroteThem() {
	cid := s.linked(servedApp)
	reqs, want := staffMessages(cid, 20)

	s.deliverAll(shuffled(reqs))
	s.work(s.T().Context(), s.worker())

	s.Equal(want, s.events.of(channelOf(cid)))
	for _, task := range s.queued() {
		s.Equal(chatbridge.DefaultHold, task.Options.ProcessIn, "a channel's event waits out the hold")
	}
}

// A reaction, an edit and a read Chat wrote after their message go after it, whichever came first.
func (s *DeliverSuite) TestChangesOfAMessageAreSentAfterIt() {
	cid := s.linked(servedApp)
	at := time.Now().Add(-time.Minute)
	message := messageNew(cid, "m-1")
	message.OccurredAtMs = at.UnixMilli()
	reaction := channelEvent(cid, nil)
	reaction.Event = &bridgev1.DeliverRequest_MessageReaction{MessageReaction: &bridgev1.MessageReaction{MessageId: "m-1", Emoji: "like"}}
	reaction.OccurredAtMs = at.Add(time.Millisecond).UnixMilli()
	edit := channelEvent(cid, nil)
	edit.Event = &bridgev1.DeliverRequest_MessageUpdated{MessageUpdated: &bridgev1.MessageUpdated{MessageId: "m-1", Text: "edited"}}
	edit.OccurredAtMs = at.Add(2 * time.Millisecond).UnixMilli()
	read := channelEvent(cid, nil)
	read.Event = &bridgev1.DeliverRequest_MessageRead{MessageRead: &bridgev1.MessageRead{UserId: "staff", LastReadMessageId: "m-1"}}
	read.OccurredAtMs = at.Add(3 * time.Millisecond).UnixMilli()

	for _, req := range []*bridgev1.DeliverRequest{read, edit, reaction, message} {
		answer, err := s.deliver(req)
		s.Require().NoError(err)
		s.Require().Equal(bridgev1.DeliverResponse_STATUS_ACCEPTED, answer)
	}
	s.work(s.T().Context(), s.worker())

	s.Equal([]string{"message:m-1", "reaction:m-1", "edited:m-1", "read:m-1"}, s.events.of(channelOf(cid)))
}

// A channel whose send hangs holds back only its own events.
func (s *DeliverSuite) TestAStuckChannelDoesNotHoldBackAnother() {
	stuck, other := s.linked(servedApp), s.linked(servedApp)
	stuckReqs, stuckWant := staffMessages(stuck, 3)
	otherReqs, otherWant := staffMessages(other, 3)
	gate := make(chan struct{})
	s.events.block[channelOf(stuck)] = gate
	var interleaved []*bridgev1.DeliverRequest
	for i := range 3 {
		interleaved = append(interleaved, stuckReqs[i], otherReqs[i])
	}

	s.deliverAll(interleaved)
	done := make(chan struct{})
	go func() {
		s.work(s.T().Context(), s.worker())
		close(done)
	}()

	s.Eventually(func() bool { return len(s.events.of(channelOf(other))) == 3 }, 5*time.Second, 10*time.Millisecond,
		"the other channel's messages are sent while the stuck one waits")
	s.Empty(s.events.of(channelOf(stuck)))
	close(gate)
	<-done
	s.Equal(otherWant, s.events.of(channelOf(other)))
	s.Equal(stuckWant, s.events.of(channelOf(stuck)))
}

// A router that stops in the middle of a channel's sends leaves the rest to the next, which
// sends each once, in order.
func (s *DeliverSuite) TestARestartInTheMiddleOfAChannelLosesAndRepeatsNothing() {
	cid := s.linked(servedApp)
	reqs, want := staffMessages(cid, 10)
	s.deliverAll(shuffled(reqs))
	stopped, stop := context.WithCancel(s.T().Context())
	s.events.fail = func(messageID string) error {
		if strings.HasPrefix(messageID, "m-5-") {
			stop()
			return context.Canceled
		}
		return nil
	}

	s.work(stopped, s.worker())
	s.Equal(want[:5], s.events.of(channelOf(cid)), "the first router sent up to where it stopped")
	s.events.fail = nil
	s.work(s.T().Context(), s.worker())

	s.Equal(want, s.events.of(channelOf(cid)))
}

// Chat's retry of an event and a task run twice send it once.
func (s *DeliverSuite) TestARepeatedEventIsSentOnce() {
	cid := s.linked(servedApp)
	req := messageNew(cid, "m-1")

	first, err := s.deliver(req)
	s.Require().NoError(err)
	again, err := s.deliver(req)
	s.Require().NoError(err)
	s.work(s.T().Context(), s.worker())
	s.work(s.T().Context(), s.worker())

	s.Equal(bridgev1.DeliverResponse_STATUS_ACCEPTED, first)
	s.Equal(bridgev1.DeliverResponse_STATUS_DUPLICATE, again)
	s.Equal([]string{"message:m-1"}, s.events.of(channelOf(cid)))
}

// A message Chat deleted before it went is never sent, whichever arrived first, and the
// channel's next message still goes.
func (s *DeliverSuite) TestAMessageDeletedBeforeItsSendIsNotSentAndTheNextStillIs() {
	cid := s.linked(servedApp)
	reqs, want := staffMessages(cid, 2)
	first := reqs[0].GetMessageNew().GetMessageId()
	deleted := channelEvent(cid, &bridgev1.MessageDeleted{MessageId: first})
	deleted.OccurredAtMs = reqs[0].OccurredAtMs

	for _, req := range []*bridgev1.DeliverRequest{reqs[0], deleted, reqs[1]} {
		answer, err := s.deliver(req)
		s.Require().NoError(err)
		s.Require().Equal(bridgev1.DeliverResponse_STATUS_ACCEPTED, answer)
	}
	s.work(s.T().Context(), s.worker())

	s.Equal([]string{"deleted:" + first, want[1]}, s.events.of(channelOf(cid)))
}

// An event that never goes is dropped after as many tries as its task gets, staff are told
// once, and the channel's next one is sent. Catches a dropped message told to no one, as the
// notice waited for its own task's last retry, which another task's drain may make.
func (s *DeliverSuite) TestAnEventThatKeepsFailingIsDroppedAndTheNextSent() {
	cid := s.linked(servedApp)
	reqs, want := staffMessages(cid, 2)
	first := reqs[0].GetMessageNew().GetMessageId()
	s.deliverAll(reqs)
	s.events.fail = func(messageID string) error {
		if messageID == first {
			return errors.New("meta unreachable")
		}
		return nil
	}

	s.work(s.T().Context(), s.worker())

	s.Equal([]string{"not sent:" + first, want[1]}, s.events.of(channelOf(cid)))
}

// A message that fails for good is dropped at once with no not-sent notice: the send tells
// staff of a send Meta refuses (channelbridge.Bridge.SendStaffMessage), and one notice is enough.
func (s *DeliverSuite) TestAMessageThatFailsForGoodGetsNoSecondNotice() {
	cid := s.linked(servedApp)
	reqs, want := staffMessages(cid, 2)
	first := reqs[0].GetMessageNew().GetMessageId()
	s.deliverAll(reqs)
	s.events.fail = func(messageID string) error {
		if messageID == first {
			return tasks.SkipRetry(errors.New("meta refused"))
		}
		return nil
	}

	s.work(s.T().Context(), s.worker())

	s.Equal(want[1:], s.events.of(channelOf(cid)))
}

//go:build integration

package chatbridge_test

import (
	"context"
	"errors"
	"sync"
	"sync/atomic"
	"time"

	bridgev1 "github.com/GetStream/protocol/protobuf/bridge/v1"
	"google.golang.org/protobuf/proto"

	"github.com/GetStream/Vision-Agents/acceleration/internal/chatbridge/tasks"
	"github.com/GetStream/Vision-Agents/acceleration/internal/store"
	"github.com/GetStream/Vision-Agents/acceleration/internal/tasks"
)

// taskOf is the queued task that carries the event of req.
func (s *DeliverSuite) taskOf(req *bridgev1.DeliverRequest) chatbridgetasks.Deliver {
	for _, task := range s.queued() {
		got := &bridgev1.DeliverRequest{}
		s.Require().NoError(proto.Unmarshal(task.Args.Request, got))
		if got.GetIdempotencyKey() == req.GetIdempotencyKey() && got.GetChannelCid() == req.GetChannelCid() {
			return task.Args
		}
	}
	s.FailNow("no task carries the event", req.GetIdempotencyKey())
	return chatbridgetasks.Deliver{}
}

// Defect: a drain held one pool connection for its lock's transaction and took a second for
// its reads and every store call of the send, so as many drains at once as the pool has
// connections each waited forever for a second one. Every drain here is held inside its send
// until all of them are there, which only drains that hold no connection while they send reach.
func (s *DeliverSuite) TestAsManyChannelsDrainingAtOnceAsThePoolHasConnectionsAllSend() {
	n := s.Store.GlobalDB().Stats().MaxOpenConnections
	s.Require().Positive(n)
	cids := make([]string, n)
	var reqs []*bridgev1.DeliverRequest
	for i := range cids {
		cids[i] = s.linked(servedApp)
		reqs = append(reqs, messageNew(cids[i], "m-"+channelOf(cids[i])))
	}
	s.deliverAll(reqs)
	ctx, cancel := context.WithTimeout(s.T().Context(), 20*time.Second)
	defer cancel()
	var entered atomic.Int32
	all := make(chan struct{})
	var once sync.Once
	s.events.inSend = func(ctx context.Context) {
		if entered.Add(1) == int32(n) {
			once.Do(func() { close(all) })
		}
		select {
		case <-all:
		case <-ctx.Done():
		}
	}

	s.work(ctx, s.worker())

	s.Require().NoError(ctx.Err(), "the drains did not all reach their send")
	for _, cid := range cids {
		s.Equal([]string{"message:m-" + channelOf(cid)}, s.events.of(channelOf(cid)))
	}
}

// Defect: the lock's transaction sat idle while Meta was called, so Postgres ended it after
// idle_in_transaction_session_timeout (30 s) and a second drain sent the same events again. No
// transaction may be open while a send runs, however long it takes.
func (s *DeliverSuite) TestNoTransactionIsOpenWhileAnEventIsSent() {
	cid := s.linked(servedApp)
	reqs, want := staffMessages(cid, 3)
	s.deliverAll(reqs)
	var open []int
	s.events.inSend = func(ctx context.Context) {
		// A send that takes a while; only a transaction open since before it counts, not the
		// short lease transaction of a drain of another test sharing the database.
		time.Sleep(300 * time.Millisecond)
		var n int
		s.NoError(s.Store.GlobalDB().QueryRowContext(ctx,
			"SELECT count(*) FROM pg_stat_activity WHERE datname = current_database() AND state LIKE 'idle in transaction%' AND xact_start < clock_timestamp() - interval '250 milliseconds'").Scan(&n))
		open = append(open, n)
	}

	s.work(s.T().Context(), s.worker())

	s.Equal(want, s.events.of(channelOf(cid)))
	s.Equal([]int{0, 0, 0}, open)
}

// Defect: a drain that stopped at a head whose task never ran returned no error for its own task.
// When the head's task was lost (a Redis failover), its channel then stopped until the next event.
// Now the later event's task is retried, and once the head counts as lost, that task sends the head
// and the later event in order.
func (s *DeliverSuite) TestAnEventWaitingBehindAHeadWhoseTaskWasLostIsTriedAgainAndSendsBoth() {
	cid := s.linked(servedApp)
	reqs, want := staffMessages(cid, 2)
	s.deliverAll(reqs)
	later := s.taskOf(reqs[1])

	err := (&chatbridgetasks.DeliverHandler{Handler: s.worker()}).Handle(s.T().Context(), later)
	delay, retried := tasks.RetryDelayOf(err)
	s.Require().True(retried, "the task is tried again, not ended: %v", err)
	s.Equal(5*time.Minute, delay, "the queue waits the handler's floor, not the drain's minute")
	s.Empty(s.events.of(channelOf(cid)))
	_, err = s.Store.GlobalDB().ExecContext(s.T().Context(),
		"UPDATE chat_bridge_outbox SET received_at = now() - interval '2 minutes' WHERE channel_id = ?", channelOf(cid))
	s.Require().NoError(err)
	s.Require().NoError(s.worker().HandleChatBridgeDelivery(s.T().Context(), later))

	s.Equal(want, s.events.of(channelOf(cid)))
}

// Defect: every task of a channel drains from the channel's head, and each try counted against the
// head. One short outage used up the head's tries in one pass of the other tasks, and the head was
// dropped. Now only the head's own task counts its tries, so the head is still sent once the outage
// ends.
func (s *DeliverSuite) TestOtherTasksDrainingTheChannelDoNotUseUpTheHeadsTries() {
	cid := s.linked(servedApp)
	reqs, want := staffMessages(cid, chatbridgetasks.DeliverAttempts)
	s.deliverAll(reqs)
	head := reqs[0].GetMessageNew().GetMessageId()
	s.events.fail = func(messageID string) error {
		if messageID == head {
			return errors.New("meta unreachable")
		}
		return nil
	}
	ctx := s.T().Context()
	for _, req := range reqs {
		s.Require().Error(s.worker().HandleChatBridgeDelivery(ctx, s.taskOf(req)))
	}

	s.events.fail = nil
	s.Require().NoError(s.worker().HandleChatBridgeDelivery(ctx, s.taskOf(reqs[0])))

	s.Equal(want, s.events.of(channelOf(cid)))
}

// Defect: a freeze is recorded as it arrives while a message waits out its hold, so "send a
// goodbye, then close the conversation" lost the goodbye after Chat was told ACCEPTED. A message
// Chat wrote before the freeze is still sent; one written after it is not.
func (s *DeliverSuite) TestAMessageWrittenBeforeAFreezeIsSentAfterIt() {
	cid := s.linked(servedApp)
	at := time.Now()
	goodbye := messageNew(cid, "goodbye")
	goodbye.OccurredAtMs = at.Add(-500 * time.Millisecond).UnixMilli()
	freeze := channelEvent(cid, &bridgev1.ChannelFrozen{Frozen: true})
	freeze.OccurredAtMs = at.UnixMilli()

	for _, req := range []*bridgev1.DeliverRequest{goodbye, freeze} {
		answer, err := s.deliver(req)
		s.Require().NoError(err)
		s.Require().Equal(bridgev1.DeliverResponse_STATUS_ACCEPTED, answer)
	}
	s.work(s.T().Context(), s.worker())

	s.Equal([]string{"message:goodbye"}, s.events.of(channelOf(cid)))
}

// A message Chat wrote while the channel was frozen, accepted before the freeze reached the
// Router, is not sent once the freeze and the unfreeze after it are recorded. Catches a send that
// checks only whether the channel is closed now.
func (s *DeliverSuite) TestAMessageWrittenWhileFrozenIsNotSentAfterTheUnfreeze() {
	cid := s.linked(servedApp)
	at := time.Now()
	whileFrozen := messageNew(cid, "while-frozen")
	whileFrozen.OccurredAtMs = at.UnixMilli()
	freeze := channelEvent(cid, &bridgev1.ChannelFrozen{Frozen: true})
	freeze.OccurredAtMs = at.Add(-500 * time.Millisecond).UnixMilli()
	unfreeze := channelEvent(cid, &bridgev1.ChannelFrozen{Frozen: false})
	unfreeze.OccurredAtMs = at.Add(500 * time.Millisecond).UnixMilli()
	for _, req := range []*bridgev1.DeliverRequest{whileFrozen, freeze, unfreeze} {
		answer, err := s.deliver(req)
		s.Require().NoError(err)
		s.Require().Equal(bridgev1.DeliverResponse_STATUS_ACCEPTED, answer)
	}

	s.work(s.T().Context(), s.worker())

	s.Equal([]string{"undelivered channel_closed:while-frozen"}, s.events.of(channelOf(cid)), "marked, not sent")
}

// Defect: a task that found its channel held by another drain ended with nil, so its event went
// unsent when the other drain had already read past it. It is tried again, and the event is sent.
func (s *DeliverSuite) TestATaskWhoseChannelAnotherDrainHoldsIsTriedAgain() {
	cid := s.linked(servedApp)
	reqs, want := staffMessages(cid, 2)
	s.deliverAll(reqs)
	gate := make(chan struct{})
	s.events.block[channelOf(cid)] = gate
	inFirst := make(chan struct{})
	var once sync.Once
	s.events.inSend = func(context.Context) { once.Do(func() { close(inFirst) }) }
	first := make(chan error, 1)
	go func() { first <- s.worker().HandleChatBridgeDelivery(s.T().Context(), s.taskOf(reqs[0])) }()
	<-inFirst

	err := (&chatbridgetasks.DeliverHandler{Handler: s.worker()}).Handle(s.T().Context(), s.taskOf(reqs[1]))
	delay, retried := tasks.RetryDelayOf(err)
	close(gate)

	s.True(retried, "the busy task is tried again: %v", err)
	s.Equal(5*time.Minute, delay, "the queue waits the handler's floor, not the drain's 5 seconds")
	s.Require().NoError(<-first)
	s.Equal(want, s.events.of(channelOf(cid)))
}

// Defect: an event Chat wrote before a freeze, delivered after it, was IGNORED, so a goodbye that
// lost the race with its channel's freeze never reached WhatsApp. It is accepted and sent.
func (s *DeliverSuite) TestAMessageWrittenBeforeAFreezeThatArrivesAfterItIsSent() {
	cid := s.linked(servedApp)
	at := time.Now()
	freeze := channelEvent(cid, &bridgev1.ChannelFrozen{Frozen: true})
	freeze.OccurredAtMs = at.UnixMilli()
	goodbye := messageNew(cid, "goodbye")
	goodbye.OccurredAtMs = at.Add(-500 * time.Millisecond).UnixMilli()
	late := messageNew(cid, "late")
	late.OccurredAtMs = at.Add(time.Second).UnixMilli()

	for _, req := range []*bridgev1.DeliverRequest{freeze, goodbye} {
		answer, err := s.deliver(req)
		s.Require().NoError(err)
		s.Require().Equal(bridgev1.DeliverResponse_STATUS_ACCEPTED, answer)
	}
	answer, err := s.deliver(late)
	s.Require().NoError(err)
	s.Equal(bridgev1.DeliverResponse_STATUS_IGNORED, answer)
	s.work(s.T().Context(), s.worker())

	s.Equal([]string{"message:goodbye"}, s.events.of(channelOf(cid)), "the IGNORED one is Chat's to mark")
}

// The give-up is 50 minutes: a failing head received 49 minutes ago is tried again, with nothing
// dropped, and one received 51 minutes ago is dropped and announced. Catches a changed
// store.ChatBridgeGiveUpAfter, which the test below reads and so cannot.
func (s *DeliverSuite) TestAFailingHeadIsDroppedAfterFiftyMinutesNotBefore() {
	ctx := s.T().Context()
	for _, c := range []struct {
		age     time.Duration
		dropped bool
	}{{49 * time.Minute, false}, {51 * time.Minute, true}} {
		cid := s.linked(servedApp)
		reqs, _ := staffMessages(cid, 1)
		s.deliverAll(reqs)
		s.events.fail = func(string) error { return errors.New("meta unreachable") }
		_, err := s.Store.GlobalDB().ExecContext(ctx, "UPDATE chat_bridge_outbox SET received_at = now() - ?::interval WHERE channel_id = ?",
			c.age.String(), channelOf(cid))
		s.Require().NoError(err)

		err = s.worker().HandleChatBridgeDelivery(ctx, s.taskOf(reqs[0]))

		if c.dropped {
			s.NoError(err, "%v old", c.age)
			s.Equal([]string{"not sent:" + reqs[0].GetMessageNew().GetMessageId()}, s.events.of(channelOf(cid)), "%v old", c.age)
		} else {
			s.Error(err, "%v old: tried again", c.age)
			s.Empty(s.events.of(channelOf(cid)), "%v old", c.age)
		}
	}
}

// Defect: only an event's own task counted its tries, and the task of an event behind a failing
// head spent its tries on that head. After a Meta outage longer than a task's retries, the later
// events stayed queued and staff heard nothing. Now, past store.ChatBridgeGiveUpAfter, any task's
// try of an event is its last, so the later event's task alone drops and announces both events.
func (s *DeliverSuite) TestEventsOlderThanTheGiveUpAreDroppedAndAnnouncedByAnyTask() {
	cid := s.linked(servedApp)
	reqs, _ := staffMessages(cid, 2)
	s.deliverAll(reqs)
	s.events.fail = func(string) error { return errors.New("meta unreachable") }
	ctx := s.T().Context()
	s.Require().Error(s.worker().HandleChatBridgeDelivery(ctx, s.taskOf(reqs[1])))
	_, err := s.Store.GlobalDB().ExecContext(ctx, "UPDATE chat_bridge_outbox SET received_at = now() - ?::interval WHERE channel_id = ?",
		(store.ChatBridgeGiveUpAfter + time.Minute).String(), channelOf(cid))
	s.Require().NoError(err)

	s.Require().NoError(s.worker().HandleChatBridgeDelivery(ctx, s.taskOf(reqs[1])))

	s.Equal([]string{"not sent:" + reqs[0].GetMessageNew().GetMessageId(), "not sent:" + reqs[1].GetMessageNew().GetMessageId()},
		s.events.of(channelOf(cid)))
}

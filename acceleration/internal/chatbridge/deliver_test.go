//go:build integration

package chatbridge_test

import (
	"context"
	"errors"
	"strconv"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	bridgev1 "github.com/GetStream/protocol/protobuf/bridge/v1"
	"github.com/google/uuid"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
	"google.golang.org/protobuf/proto"

	"github.com/GetStream/Vision-Agents/acceleration/internal/chatbridge"
	"github.com/GetStream/Vision-Agents/acceleration/internal/chatbridge/tasks"
	"github.com/GetStream/Vision-Agents/acceleration/internal/store"
	"github.com/GetStream/Vision-Agents/acceleration/internal/store/storetest"
	"github.com/GetStream/Vision-Agents/acceleration/internal/tasks"
	"github.com/GetStream/Vision-Agents/acceleration/internal/tasks/taskstest"
)

// servedApp and otherServedApp are the customer apps the router serves in these tests; any
// other is not served.
const (
	servedApp      int64 = 4242
	otherServedApp int64 = 4243
)

type servedApps struct{}

func (servedApps) ChatBridgeApp(app int64) (chatbridge.App, error) {
	if app != servedApp && app != otherServedApp {
		return chatbridge.App{}, chatbridge.ErrAppNotServed
	}
	return chatbridge.App{ID: app, Customer: "customer-" + strconv.FormatInt(app, 10)}, nil
}

// failingQueue fails the publishes it is told to, as a queue that cannot be reached does.
type failingQueue struct {
	tasks.Manager
	failures atomic.Int32
}

func (q *failingQueue) Publish(ctx context.Context, t tasks.Task, opts ...tasks.Option) (string, error) {
	if q.failures.Add(-1) >= 0 {
		return "", errors.New("queue unreachable")
	}
	return q.Manager.Publish(ctx, t, opts...)
}

type DeliverSuite struct {
	storetest.Suite
	queue  *failingQueue
	runner *taskstest.Runner
	bridge bridgev1.ChatBridgeClient
	events *sentEvents
}

func TestDeliverSuite(t *testing.T) {
	storetest.RunParallel(t, "chatbridge", 2, func() *DeliverSuite { return new(DeliverSuite) })
}

func (s *DeliverSuite) SetupTest() {
	s.Suite.SetupTest()
	s.runner = taskstest.New(s.T(), taskstest.RecordOnly(chatbridgetasks.Deliver{}))
	s.queue = &failingQueue{Manager: tasks.NewManager(s.runner)}
	s.events = &sentEvents{sent: map[string][]string{}, block: map[string]chan struct{}{}}
	_, conn := served(s.T(), chatbridge.Options{
		Apps:    servedApps{},
		Threads: s.Store.ChannelThreads,
		Seen:    s.Store.DeliveriesSeen,
		Outbox:  s.Store.ChatBridgeOutbox,
		Hold:    chatbridge.DefaultHold,
		Tasks:   s.queue,
		Sender:  s.events,
	})
	s.bridge = bridgev1.NewChatBridgeClient(conn)
}

// linked links an external thread to a new thread channel of app and returns its cid.
func (s *DeliverSuite) linked(app int64) string {
	channel := uuid.NewString()
	_, err := s.Store.ChannelThreads.Link(s.Ctx, &store.ChannelThread{
		ChannelID: channel, CustomerID: "customer-4242", ConnectorID: "whatsapp", ProviderUnitID: "unit",
		ThreadKey: uuid.NewString(), ConnectionID: "connection", StreamAppPK: app,
	})
	s.Require().NoError(err)
	return store.BridgeChannelType + ":" + channel
}

func messageNew(cid, messageID string) *bridgev1.DeliverRequest {
	return &bridgev1.DeliverRequest{
		IdempotencyKey: messageID,
		AppId:          "4242",
		ChannelCid:     cid,
		OccurredAtMs:   time.Now().UnixMilli(),
		Event:          &bridgev1.DeliverRequest_MessageNew{MessageNew: &bridgev1.MessageNew{MessageId: messageID, Text: "hello"}},
	}
}

func (s *DeliverSuite) deliver(req *bridgev1.DeliverRequest) (bridgev1.DeliverResponse_Status, error) {
	response, err := s.bridge.Deliver(asChat(s.T().Context()), req)
	return response.GetStatus(), err
}

func (s *DeliverSuite) queued() []taskstest.Record[chatbridgetasks.Deliver] {
	return taskstest.Recorded[chatbridgetasks.Deliver](s.runner)
}

func (s *DeliverSuite) TestAnEventIsAcceptedAndQueuedOnceAndItsRetryIsADuplicate() {
	req := messageNew(s.linked(servedApp), "m-1")

	first, err := s.deliver(req)
	s.Require().NoError(err)
	again, err := s.deliver(req)
	s.Require().NoError(err)

	s.Equal(bridgev1.DeliverResponse_STATUS_ACCEPTED, first)
	s.Equal(bridgev1.DeliverResponse_STATUS_DUPLICATE, again)
	queued := s.queued()
	s.Require().Len(queued, 1)
	s.Equal(servedApp, queued[0].Args.StreamAppPK)
	s.Equal("customer-4242", queued[0].Args.CustomerID)
	s.Equal("spiffe://getstream.io/chat/us-east4/c1", queued[0].Args.Caller)
	var stored bridgev1.DeliverRequest
	s.Require().NoError(proto.Unmarshal(queued[0].Args.Request, &stored))
	s.True(proto.Equal(req, &stored), "the queued request is the one delivered")
}

// The same idempotency key in two apps is two events.
func (s *DeliverSuite) TestAKeyIsADuplicateOnlyWithinItsApp() {
	here := messageNew(s.linked(servedApp), "m-1")
	there := messageNew(s.linked(otherServedApp), "m-1")
	there.AppId = "4243"

	first, err := s.deliver(here)
	s.Require().NoError(err)
	other, err := s.deliver(there)
	s.Require().NoError(err)

	s.Equal(bridgev1.DeliverResponse_STATUS_ACCEPTED, first)
	s.Equal(bridgev1.DeliverResponse_STATUS_ACCEPTED, other)
	s.Len(s.queued(), 2)
}

func (s *DeliverSuite) TestAnEventThatCouldNotBeQueuedIsUnavailableAndItsRetryIsAccepted() {
	req := messageNew(s.linked(servedApp), "m-1")
	s.queue.failures.Store(1)

	_, err := s.deliver(req)
	retried, retryErr := s.deliver(req)

	s.Equal(codes.Unavailable, status.Code(err))
	s.Require().NoError(retryErr)
	s.Equal(bridgev1.DeliverResponse_STATUS_ACCEPTED, retried)
	s.Len(s.queued(), 1)
}

// probingQueue reads, as each task is published, whether its delivery key is recorded yet.
type probingQueue struct {
	tasks.Manager
	seen     *store.DeliveriesSeen
	key      string
	recorded []bool
}

func (q *probingQueue) Publish(ctx context.Context, t tasks.Task, opts ...tasks.Option) (string, error) {
	recorded, err := q.seen.Seen(ctx, store.DeliveryScopeChatBridge, q.key)
	if err != nil {
		return "", err
	}
	q.recorded = append(q.recorded, recorded)
	return q.Manager.Publish(ctx, t, opts...)
}

// Catches a key space shared by every event of an app: a reaction and a message of one channel
// that Chat sent with the same idempotency key are two events, and both are accepted.
func (s *DeliverSuite) TestAReactionAndAMessageWithOneKeyAreBothAccepted() {
	cid := s.linked(servedApp)
	reaction := messageNew(cid, "m-1")
	reaction.Event = &bridgev1.DeliverRequest_MessageReaction{MessageReaction: &bridgev1.MessageReaction{MessageId: "m-0", Emoji: "👍"}}

	status, err := s.deliver(reaction)
	s.Require().NoError(err)
	s.Equal(bridgev1.DeliverResponse_STATUS_ACCEPTED, status, "the reaction")
	status, err = s.deliver(messageNew(cid, "m-1"))
	s.Require().NoError(err)
	s.Equal(bridgev1.DeliverResponse_STATUS_ACCEPTED, status, "the message, with the reaction's key")
}

// Catches a key recorded before its task is queued: a router that stops between the two would
// answer Chat's retry DUPLICATE, and the event would never be sent.
func (s *DeliverSuite) TestAnEventsKeyIsRecordedOnlyAfterItsTaskIsQueued() {
	cid := s.linked(servedApp)
	key := "4242:" + cid + ":message_new:m-1"
	probe := &probingQueue{Manager: tasks.NewManager(s.runner), seen: s.Store.DeliveriesSeen, key: key}
	_, conn := served(s.T(), chatbridge.Options{
		Apps: servedApps{}, Threads: s.Store.ChannelThreads, Seen: s.Store.DeliveriesSeen, Outbox: s.Store.ChatBridgeOutbox, Tasks: probe,
	})
	bridge := bridgev1.NewChatBridgeClient(conn)

	response, err := bridge.Deliver(asChat(s.T().Context()), messageNew(cid, "m-1"))
	s.Require().NoError(err)

	s.Equal(bridgev1.DeliverResponse_STATUS_ACCEPTED, response.GetStatus())
	s.Equal([]bool{false}, probe.recorded, "the key is not recorded while its task is queued")
	recorded, err := s.Store.DeliveriesSeen.Seen(s.Ctx, store.DeliveryScopeChatBridge, key)
	s.Require().NoError(err)
	s.True(recorded, "the key is recorded once the task is queued")
}

// slowFailingQueue holds its first publish until released, then fails it.
type slowFailingQueue struct {
	tasks.Manager
	calls   atomic.Int32
	entered chan struct{}
	release chan struct{}
}

func (q *slowFailingQueue) Publish(ctx context.Context, t tasks.Task, opts ...tasks.Option) (string, error) {
	if q.calls.Add(1) == 1 {
		close(q.entered)
		<-q.release
		return "", errors.New("queue unreachable")
	}
	return q.Manager.Publish(ctx, t, opts...)
}

// Catches Chat's retry answered DUPLICATE while the first call is still queueing the event,
// which then fails: Chat stops retrying and the event is never sent.
func (s *DeliverSuite) TestARetryDuringAFailingPublishIsQueued() {
	queue := &slowFailingQueue{Manager: s.queue.Manager, entered: make(chan struct{}), release: make(chan struct{})}
	_, conn := served(s.T(), chatbridge.Options{
		Apps: servedApps{}, Threads: s.Store.ChannelThreads, Seen: s.Store.DeliveriesSeen, Outbox: s.Store.ChatBridgeOutbox, Tasks: queue,
	})
	client := bridgev1.NewChatBridgeClient(conn)
	req := messageNew(s.linked(servedApp), uuid.NewString())

	firstErr := make(chan error, 1)
	go func() {
		_, err := client.Deliver(asChat(s.T().Context()), req)
		firstErr <- err
	}()
	<-queue.entered
	retry, err := client.Deliver(asChat(s.T().Context()), req)
	s.Require().NoError(err)
	close(queue.release)

	s.Equal(codes.Unavailable, status.Code(<-firstErr))
	s.Equal(bridgev1.DeliverResponse_STATUS_ACCEPTED, retry.GetStatus())
	s.Len(s.queued(), 1, "the event Chat was told is handled is queued")
}

// Chat retries for up to 30 minutes, and the router acts on a retry however late it comes.
func (s *DeliverSuite) TestAnEventFromTwentyFiveMinutesAgoIsAccepted() {
	req := messageNew(s.linked(servedApp), "m-1")
	req.OccurredAtMs = time.Now().Add(-25 * time.Minute).UnixMilli()

	answer, err := s.deliver(req)

	s.Require().NoError(err)
	s.Equal(bridgev1.DeliverResponse_STATUS_ACCEPTED, answer)
	s.Len(s.queued(), 1)
}

func (s *DeliverSuite) TestAChannelNoThreadIsLinkedToIsIgnored() {
	answer, err := s.deliver(messageNew(store.BridgeChannelType+":"+uuid.NewString(), "m-1"))

	s.Require().NoError(err)
	s.Equal(bridgev1.DeliverResponse_STATUS_IGNORED, answer)
	s.Empty(s.queued())
}

func (s *DeliverSuite) TestAThreadOfAnotherAppIsIgnored() {
	answer, err := s.deliver(messageNew(s.linked(servedApp+100), "m-1"))

	s.Require().NoError(err)
	s.Equal(bridgev1.DeliverResponse_STATUS_IGNORED, answer)
	s.Empty(s.queued())
}

func (s *DeliverSuite) TestAChannelOfAnotherTypeIsIgnored() {
	_, id, _ := strings.Cut(s.linked(servedApp), ":")

	// agent is the type a thread channel had before WhatsApp threads moved to Chat's bridge type;
	// this thread was linked as bridge.
	answer, err := s.deliver(messageNew("agent:"+id, "m-1"))

	s.Require().NoError(err)
	s.Equal(bridgev1.DeliverResponse_STATUS_IGNORED, answer)
}

// Catches staff of a WhatsApp thread linked before bridge channels ignored: its channel is of the
// agent type, as stored on its row, and its events are accepted in that channel.
func (s *DeliverSuite) TestAnEventOfAThreadFromBeforeBridgeChannelsIsAccepted() {
	channel := uuid.NewString()
	_, err := s.Store.ChannelThreads.Link(s.Ctx, &store.ChannelThread{
		ChannelID: channel, CustomerID: "customer-4242", ConnectorID: "whatsapp", ProviderUnitID: "unit",
		ThreadKey: uuid.NewString(), ConnectionID: "connection", StreamAppPK: servedApp, Type: "agent",
	})
	s.Require().NoError(err)

	answer, err := s.deliver(messageNew("agent:"+channel, "m-1"))

	s.Require().NoError(err)
	s.Equal(bridgev1.DeliverResponse_STATUS_ACCEPTED, answer)
	s.Len(s.queued(), 1)
}

func (s *DeliverSuite) TestAnAppThisRouterDoesNotServeIsIgnored() {
	req := messageNew(s.linked(servedApp), "m-1")
	req.AppId = "999"

	answer, err := s.deliver(req)

	s.Require().NoError(err)
	s.Equal(bridgev1.DeliverResponse_STATUS_IGNORED, answer)
	s.Empty(s.queued())
}

// A user deleted is app-level: no channel is looked up for it.
func (s *DeliverSuite) TestAUserDeletedWithoutAChannelIsAccepted() {
	answer, err := s.deliver(&bridgev1.DeliverRequest{
		IdempotencyKey: "4242:bridge:user.deleted:u1",
		AppId:          "4242",
		Event:          &bridgev1.DeliverRequest_UserDeleted{UserDeleted: &bridgev1.UserDeleted{UserId: "u1"}},
	})

	s.Require().NoError(err)
	s.Equal(bridgev1.DeliverResponse_STATUS_ACCEPTED, answer)
	s.Len(s.queued(), 1)
}

func channelEvent(cid string, event any) *bridgev1.DeliverRequest {
	req := &bridgev1.DeliverRequest{IdempotencyKey: uuid.NewString(), AppId: "4242", ChannelCid: cid, OccurredAtMs: time.Now().UnixMilli()}
	switch event := event.(type) {
	case *bridgev1.ChannelFrozen:
		req.Event = &bridgev1.DeliverRequest_ChannelFrozen{ChannelFrozen: event}
	case *bridgev1.ChannelDeleted:
		req.Event = &bridgev1.DeliverRequest_ChannelDeleted{ChannelDeleted: event}
	case *bridgev1.MessageDeleted:
		req.Event = &bridgev1.DeliverRequest_MessageDeleted{MessageDeleted: event}
	case *bridgev1.MessageNew:
		req.Event = &bridgev1.DeliverRequest_MessageNew{MessageNew: event}
	}
	return req
}

func (s *DeliverSuite) TestAfterAFreezeAMessageIsIgnoredAndAfterTheUnfreezeAccepted() {
	cid := s.linked(servedApp)

	frozen, err := s.deliver(channelEvent(cid, &bridgev1.ChannelFrozen{Frozen: true}))
	s.Require().NoError(err)
	whileFrozen, err := s.deliver(messageNew(cid, uuid.NewString()))
	s.Require().NoError(err)
	unfreeze := channelEvent(cid, &bridgev1.ChannelFrozen{Frozen: false})
	unfreeze.OccurredAtMs++
	unfrozen, err := s.deliver(unfreeze)
	s.Require().NoError(err)
	afterUnfreeze := messageNew(cid, uuid.NewString())
	afterUnfreeze.OccurredAtMs = unfreeze.OccurredAtMs + 1
	after, err := s.deliver(afterUnfreeze)
	s.Require().NoError(err)

	s.Equal(bridgev1.DeliverResponse_STATUS_ACCEPTED, frozen)
	s.Equal(bridgev1.DeliverResponse_STATUS_IGNORED, whileFrozen)
	s.Equal(bridgev1.DeliverResponse_STATUS_ACCEPTED, unfrozen)
	s.Equal(bridgev1.DeliverResponse_STATUS_ACCEPTED, after)
	s.Len(s.queued(), 1, "only the message after the unfreeze is queued")
}

// Chat lets some users write in a frozen channel. An event written while the channel was frozen
// that arrives after the unfreeze is IGNORED; one written after the unfreeze is accepted. Catches
// an unfreeze that forgets the freeze it ends.
func (s *DeliverSuite) TestAMessageWrittenWhileFrozenThatArrivesAfterTheUnfreezeIsIgnored() {
	cid := s.linked(servedApp)
	freeze := channelEvent(cid, &bridgev1.ChannelFrozen{Frozen: true})
	whileFrozen := messageNew(cid, uuid.NewString())
	whileFrozen.OccurredAtMs = freeze.OccurredAtMs + 500
	unfreeze := channelEvent(cid, &bridgev1.ChannelFrozen{Frozen: false})
	unfreeze.OccurredAtMs = freeze.OccurredAtMs + 1000
	after := messageNew(cid, uuid.NewString())
	after.OccurredAtMs = freeze.OccurredAtMs + 1500
	for _, req := range []*bridgev1.DeliverRequest{freeze, unfreeze} {
		_, err := s.deliver(req)
		s.Require().NoError(err)
	}

	late, err := s.deliver(whileFrozen)
	s.Require().NoError(err)
	later, err := s.deliver(after)
	s.Require().NoError(err)

	s.Equal(bridgev1.DeliverResponse_STATUS_IGNORED, late)
	s.Equal(bridgev1.DeliverResponse_STATUS_ACCEPTED, later)
	s.Len(s.queued(), 1, "only the message after the unfreeze is queued")
}

// A second freeze while the channel is frozen keeps the first as the window's start, so a message
// written between the two that arrives after the unfreeze is still IGNORED. Catches a freeze that
// moves the window's start forward.
func (s *DeliverSuite) TestASecondFreezeKeepsTheWindowFromTheFirst() {
	cid := s.linked(servedApp)
	freeze := channelEvent(cid, &bridgev1.ChannelFrozen{Frozen: true})
	again := channelEvent(cid, &bridgev1.ChannelFrozen{Frozen: true})
	again.OccurredAtMs = freeze.OccurredAtMs + 1000
	unfreeze := channelEvent(cid, &bridgev1.ChannelFrozen{Frozen: false})
	unfreeze.OccurredAtMs = freeze.OccurredAtMs + 2000
	between := messageNew(cid, uuid.NewString())
	between.OccurredAtMs = freeze.OccurredAtMs + 500
	for _, req := range []*bridgev1.DeliverRequest{freeze, again, unfreeze} {
		_, err := s.deliver(req)
		s.Require().NoError(err)
	}

	answer, err := s.deliver(between)

	s.Require().NoError(err)
	s.Equal(bridgev1.DeliverResponse_STATUS_IGNORED, answer)
}

func (s *DeliverSuite) TestAfterTheChannelIsDeletedEveryEventIsIgnored() {
	cid := s.linked(servedApp)

	deleted, err := s.deliver(channelEvent(cid, &bridgev1.ChannelDeleted{}))
	s.Require().NoError(err)
	message, err := s.deliver(messageNew(cid, uuid.NewString()))
	s.Require().NoError(err)
	messageDeleted, err := s.deliver(channelEvent(cid, &bridgev1.MessageDeleted{MessageId: uuid.NewString()}))
	s.Require().NoError(err)

	s.Equal(bridgev1.DeliverResponse_STATUS_ACCEPTED, deleted)
	s.Equal(bridgev1.DeliverResponse_STATUS_IGNORED, message)
	s.Equal(bridgev1.DeliverResponse_STATUS_IGNORED, messageDeleted)
	s.Empty(s.queued())
}

// Catches a delete dropped while the channel is frozen: the message, queued before the freeze,
// would be sent after the unfreeze.
func (s *DeliverSuite) TestADeleteWhileFrozenIsStillRecorded() {
	cid, id := s.linked(servedApp), uuid.NewString()
	_, err := s.deliver(channelEvent(cid, &bridgev1.ChannelFrozen{Frozen: true}))
	s.Require().NoError(err)

	deleted, err := s.deliver(channelEvent(cid, &bridgev1.MessageDeleted{MessageId: id}))
	s.Require().NoError(err)

	s.Equal(bridgev1.DeliverResponse_STATUS_IGNORED, deleted)
	recorded, err := s.Store.DeliveriesSeen.Seen(s.Ctx, store.DeliveryScopeChatBridgeDeleted, "4242:"+id)
	s.Require().NoError(err)
	s.True(recorded)
}

// Defect: a freeze Chat retried after staff unfroze the channel closed the thread again, so
// every later staff message was IGNORED. A freeze older than the unfreeze changes nothing.
func (s *DeliverSuite) TestAFreezeRetriedAfterTheUnfreezeIsLeftOut() {
	cid := s.linked(servedApp)
	freeze := channelEvent(cid, &bridgev1.ChannelFrozen{Frozen: true})
	unfreeze := channelEvent(cid, &bridgev1.ChannelFrozen{Frozen: false})
	unfreeze.OccurredAtMs = freeze.OccurredAtMs + 1000
	_, err := s.deliver(freeze)
	s.Require().NoError(err)
	_, err = s.deliver(unfreeze)
	s.Require().NoError(err)

	retried := proto.Clone(freeze).(*bridgev1.DeliverRequest)
	retried.IdempotencyKey = uuid.NewString()
	_, err = s.deliver(retried)
	s.Require().NoError(err)
	afterUnfreeze := messageNew(cid, uuid.NewString())
	afterUnfreeze.OccurredAtMs = unfreeze.OccurredAtMs + 1
	after, err := s.deliver(afterUnfreeze)

	s.Require().NoError(err)
	s.Equal(bridgev1.DeliverResponse_STATUS_ACCEPTED, after)
}

// An unfreeze can arrive before its freeze when Chat retries the freeze. The unfreeze is still
// recorded, so the late freeze leaves the channel open. Catches a store that ignores an unfreeze of
// an open channel because it counts that same channel as the thread's open one.
func (s *DeliverSuite) TestAFreezeThatArrivesAfterItsUnfreezeIsLeftOut() {
	cid := s.linked(servedApp)
	freeze := channelEvent(cid, &bridgev1.ChannelFrozen{Frozen: true})
	unfreeze := channelEvent(cid, &bridgev1.ChannelFrozen{Frozen: false})
	unfreeze.OccurredAtMs = freeze.OccurredAtMs + 1000
	_, err := s.deliver(unfreeze)
	s.Require().NoError(err)
	_, err = s.deliver(freeze)
	s.Require().NoError(err)

	afterUnfreeze := messageNew(cid, uuid.NewString())
	afterUnfreeze.OccurredAtMs = unfreeze.OccurredAtMs + 1
	after, err := s.deliver(afterUnfreeze)

	s.Require().NoError(err)
	s.Equal(bridgev1.DeliverResponse_STATUS_ACCEPTED, after)
}

// A freeze that arrives after its unfreeze still marks the window: a message written between the
// two is IGNORED. Catches a late freeze refused outright because a newer change is recorded.
func (s *DeliverSuite) TestALateFreezeStillIgnoresAMessageWrittenWhileFrozen() {
	cid := s.linked(servedApp)
	freeze := channelEvent(cid, &bridgev1.ChannelFrozen{Frozen: true})
	unfreeze := channelEvent(cid, &bridgev1.ChannelFrozen{Frozen: false})
	unfreeze.OccurredAtMs = freeze.OccurredAtMs + 1000
	during := messageNew(cid, uuid.NewString())
	during.OccurredAtMs = freeze.OccurredAtMs + 500
	s.deliverInTurn(unfreeze, freeze)

	answer, err := s.deliver(during)

	s.Require().NoError(err)
	s.Equal(bridgev1.DeliverResponse_STATUS_IGNORED, answer)
}

// After a first window delivered in order, a second whose unfreeze arrives before its freeze: a
// message written between the windows is ACCEPTED and one in the second IGNORED. Catches the late
// pair's window starting at the first freeze.
func (s *DeliverSuite) TestALateFreezeAfterAnEarlierWindowMarksOnlyItsOwn() {
	cid := s.linked(servedApp)
	first := channelEvent(cid, &bridgev1.ChannelFrozen{Frozen: true})
	open := s.at(cid, &bridgev1.ChannelFrozen{Frozen: false}, first, 1000)
	second := s.at(cid, &bridgev1.ChannelFrozen{Frozen: true}, first, 2000)
	last := s.at(cid, &bridgev1.ChannelFrozen{Frozen: false}, first, 3000)
	whileOpen, whileFrozen := messageNew(cid, uuid.NewString()), messageNew(cid, uuid.NewString())
	whileOpen.OccurredAtMs, whileFrozen.OccurredAtMs = first.OccurredAtMs+1500, first.OccurredAtMs+2500
	s.deliverInTurn(first, open, last, second)

	openAnswer, err := s.deliver(whileOpen)
	s.Require().NoError(err)
	frozenAnswer, err := s.deliver(whileFrozen)
	s.Require().NoError(err)

	s.Equal(bridgev1.DeliverResponse_STATUS_ACCEPTED, openAnswer)
	s.Equal(bridgev1.DeliverResponse_STATUS_IGNORED, frozenAnswer)
}

// Two windows whose unfreezes both arrive before their freezes: a message written while open
// between them is ACCEPTED, before the second freeze arrives and after, and one in the second
// window IGNORED once it has. Catches the first freeze starting a window that ends at the second
// unfreeze.
func (s *DeliverSuite) TestTwoWindowsWhoseUnfreezesArriveFirstKeepTheOpenStretch() {
	cid := s.linked(servedApp)
	first := channelEvent(cid, &bridgev1.ChannelFrozen{Frozen: true})
	open := s.at(cid, &bridgev1.ChannelFrozen{Frozen: false}, first, 1000)
	second := s.at(cid, &bridgev1.ChannelFrozen{Frozen: true}, first, 2000)
	last := s.at(cid, &bridgev1.ChannelFrozen{Frozen: false}, first, 3000)
	s.deliverInTurn(open, last, first)

	s.Equal(bridgev1.DeliverResponse_STATUS_ACCEPTED, s.writtenAt(cid, first, 1500), "before the second freeze arrives")
	s.deliverInTurn(second)
	s.Equal(bridgev1.DeliverResponse_STATUS_ACCEPTED, s.writtenAt(cid, first, 1500), "after it")
	s.Equal(bridgev1.DeliverResponse_STATUS_IGNORED, s.writtenAt(cid, first, 2500))
}

// The same, but the second unfreeze arrives first. The router records it, so the first freeze
// cannot start a window that covers the time the channel was open between the two freezes. Catches
// an unfreeze that is recorded nowhere.
func (s *DeliverSuite) TestTwoWindowsWhoseLaterUnfreezeArrivesFirstKeepTheOpenStretch() {
	cid := s.linked(servedApp)
	first := channelEvent(cid, &bridgev1.ChannelFrozen{Frozen: true})
	open := s.at(cid, &bridgev1.ChannelFrozen{Frozen: false}, first, 1000)
	second := s.at(cid, &bridgev1.ChannelFrozen{Frozen: true}, first, 2000)
	last := s.at(cid, &bridgev1.ChannelFrozen{Frozen: false}, first, 3000)
	s.deliverInTurn(last, open, first, second)

	s.Equal(bridgev1.DeliverResponse_STATUS_ACCEPTED, s.writtenAt(cid, first, 1500))
	s.Equal(bridgev1.DeliverResponse_STATUS_IGNORED, s.writtenAt(cid, first, 2500))
}

// writtenAt delivers a message of cid written offset ms after from and returns its answer.
func (s *DeliverSuite) writtenAt(cid string, from *bridgev1.DeliverRequest, offset int64) bridgev1.DeliverResponse_Status {
	message := messageNew(cid, uuid.NewString())
	message.OccurredAtMs = from.OccurredAtMs + offset
	answer, err := s.deliver(message)
	s.Require().NoError(err)
	return answer
}

// Freeze, freeze, an unfreeze between them that arrives late, unfreeze: a message written while
// the channel was open between the two freezes is ACCEPTED. Catches a window kept from the first
// freeze over an open stretch.
func (s *DeliverSuite) TestALateUnfreezeBetweenTwoFreezesKeepsTheOpenStretch() {
	cid := s.linked(servedApp)
	first := channelEvent(cid, &bridgev1.ChannelFrozen{Frozen: true})
	open := s.at(cid, &bridgev1.ChannelFrozen{Frozen: false}, first, 1000)
	second := s.at(cid, &bridgev1.ChannelFrozen{Frozen: true}, first, 2000)
	last := s.at(cid, &bridgev1.ChannelFrozen{Frozen: false}, first, 3000)
	whileOpen := messageNew(cid, uuid.NewString())
	whileOpen.OccurredAtMs = first.OccurredAtMs + 1500
	s.deliverInTurn(first, second, open, last)

	answer, err := s.deliver(whileOpen)

	s.Require().NoError(err)
	s.Equal(bridgev1.DeliverResponse_STATUS_ACCEPTED, answer)
}

// The same, with the late unfreeze arriving after the last one.
func (s *DeliverSuite) TestAnUnfreezeArrivingAfterTheLastKeepsTheOpenStretch() {
	cid := s.linked(servedApp)
	first := channelEvent(cid, &bridgev1.ChannelFrozen{Frozen: true})
	open := s.at(cid, &bridgev1.ChannelFrozen{Frozen: false}, first, 1000)
	second := s.at(cid, &bridgev1.ChannelFrozen{Frozen: true}, first, 2000)
	last := s.at(cid, &bridgev1.ChannelFrozen{Frozen: false}, first, 3000)
	whileOpen := messageNew(cid, uuid.NewString())
	whileOpen.OccurredAtMs = first.OccurredAtMs + 1500
	whileFrozen := messageNew(cid, uuid.NewString())
	whileFrozen.OccurredAtMs = first.OccurredAtMs + 2500
	s.deliverInTurn(first, second, last, open)

	answer, err := s.deliver(whileOpen)
	frozenAnswer, frozenErr := s.deliver(whileFrozen)

	s.Require().NoError(err)
	s.Equal(bridgev1.DeliverResponse_STATUS_ACCEPTED, answer)
	s.Require().NoError(frozenErr)
	s.Equal(bridgev1.DeliverResponse_STATUS_IGNORED, frozenAnswer, "written in the latest freeze")
}

// Two freeze windows delivered in order, then the first freeze retried: a message written while
// open between them is ACCEPTED. Catches a retried freeze that widens the latest window back.
func (s *DeliverSuite) TestAFirstFreezeRetriedAfterTwoWindowsKeepsTheOpenStretch() {
	cid := s.linked(servedApp)
	first := channelEvent(cid, &bridgev1.ChannelFrozen{Frozen: true})
	open := s.at(cid, &bridgev1.ChannelFrozen{Frozen: false}, first, 1000)
	second := s.at(cid, &bridgev1.ChannelFrozen{Frozen: true}, first, 2000)
	last := s.at(cid, &bridgev1.ChannelFrozen{Frozen: false}, first, 3000)
	retried := proto.Clone(first).(*bridgev1.DeliverRequest)
	retried.IdempotencyKey = uuid.NewString()
	whileOpen := messageNew(cid, uuid.NewString())
	whileOpen.OccurredAtMs = first.OccurredAtMs + 1500
	s.deliverInTurn(first, open, second, last, retried)

	answer, err := s.deliver(whileOpen)

	s.Require().NoError(err)
	s.Equal(bridgev1.DeliverResponse_STATUS_ACCEPTED, answer)
}

// at is a channel event of cid with body, offset ms after from.
func (s *DeliverSuite) at(cid string, body proto.Message, from *bridgev1.DeliverRequest, offset int64) *bridgev1.DeliverRequest {
	req := channelEvent(cid, body)
	req.OccurredAtMs = from.OccurredAtMs + offset
	return req
}

// deliverInTurn delivers each request in turn.
func (s *DeliverSuite) deliverInTurn(reqs ...*bridgev1.DeliverRequest) {
	for _, req := range reqs {
		_, err := s.deliver(req)
		s.Require().NoError(err)
	}
}

// Defect: an unfreeze Chat retried after it deleted the channel reopened the deleted channel.
// Nothing reopens a deleted one, however late in Chat the unfreeze happened.
func (s *DeliverSuite) TestAnUnfreezeAfterTheDeleteIsLeftOut() {
	cid := s.linked(servedApp)
	deleted := channelEvent(cid, &bridgev1.ChannelDeleted{})
	unfreeze := channelEvent(cid, &bridgev1.ChannelFrozen{Frozen: false})
	unfreeze.OccurredAtMs = deleted.OccurredAtMs + 1000
	_, err := s.deliver(deleted)
	s.Require().NoError(err)
	_, err = s.deliver(unfreeze)
	s.Require().NoError(err)

	after, err := s.deliver(messageNew(cid, uuid.NewString()))

	s.Require().NoError(err)
	s.Equal(bridgev1.DeliverResponse_STATUS_IGNORED, after)
	s.Empty(s.queued())
}

// Catches a message sent although Chat deleted it first: WhatsApp cannot take it back.
func (s *DeliverSuite) TestAMessageWhoseDeleteCameFirstIsIgnored() {
	cid, id := s.linked(servedApp), uuid.NewString()

	deleted, err := s.deliver(channelEvent(cid, &bridgev1.MessageDeleted{MessageId: id}))
	s.Require().NoError(err)
	message, err := s.deliver(messageNew(cid, id))
	s.Require().NoError(err)

	s.Equal(bridgev1.DeliverResponse_STATUS_ACCEPTED, deleted)
	s.Equal(bridgev1.DeliverResponse_STATUS_IGNORED, message)
	s.Require().Len(s.queued(), 1, "only the delete is queued, for the worker to tell staff")
	queued := &bridgev1.DeliverRequest{}
	s.Require().NoError(proto.Unmarshal(s.queued()[0].Args.Request, queued))
	s.NotNil(queued.GetMessageDeleted(), "the message itself is never queued")
}

// WhatsApp cannot take back a message the router took before its delete, so the delete is only
// recorded, which keeps the message from being sent while it still waits in the queue.
func (s *DeliverSuite) TestADeleteAfterItsMessageIsRecorded() {
	cid, id := s.linked(servedApp), uuid.NewString()
	message, err := s.deliver(messageNew(cid, id))
	s.Require().NoError(err)

	deleted, err := s.deliver(channelEvent(cid, &bridgev1.MessageDeleted{MessageId: id}))
	s.Require().NoError(err)

	s.Equal(bridgev1.DeliverResponse_STATUS_ACCEPTED, message)
	s.Equal(bridgev1.DeliverResponse_STATUS_ACCEPTED, deleted)
	recorded, err := s.Store.DeliveriesSeen.Seen(s.Ctx, store.DeliveryScopeChatBridgeDeleted, "4242:"+id)
	s.Require().NoError(err)
	s.True(recorded)
	s.Len(s.queued(), 2, "the message and its delete")
}

// Defect: a staff message ACCEPTED, then dropped by the worker because its freeze arrived during
// the hold, got no bridge_delivery mark. It is marked. One answered IGNORED is not: Chat marks
// that one itself.
func (s *DeliverSuite) TestAStaffMessageWrittenWhileFrozenIsMarkedNotDelivered() {
	cid := s.linked(servedApp)
	_, channel, _ := strings.Cut(cid, ":")
	freeze := channelEvent(cid, &bridgev1.ChannelFrozen{Frozen: true})
	early, late := uuid.NewString(), uuid.NewString()
	held := s.at(cid, &bridgev1.MessageNew{MessageId: late}, freeze, 1000)
	answer, err := s.deliver(held)
	s.Require().NoError(err)
	s.Require().Equal(bridgev1.DeliverResponse_STATUS_ACCEPTED, answer, "queued before its freeze arrived")
	s.deliverInTurn(freeze)
	written := s.at(cid, &bridgev1.MessageNew{MessageId: early}, freeze, 500)

	answer, err = s.deliver(written)
	s.work(s.Ctx, s.worker())

	s.Require().NoError(err)
	s.Equal(bridgev1.DeliverResponse_STATUS_IGNORED, answer)
	s.Equal([]string{"undelivered channel_closed:" + late}, s.events.of(channel), "only the held one is marked, and not sent")
}


// A MessageNew Chat sends as the thread's own person is not sent back to them as the business:
// IGNORED, and nothing is queued.
func (s *DeliverSuite) TestAMessageFromTheThreadsPersonIsIgnored() {
	cid := s.linked(servedApp)
	_, channel, _ := strings.Cut(cid, ":")
	thread, err := s.Store.ChannelThreads.Get(s.Ctx, channel)
	s.Require().NoError(err)
	req := messageNew(cid, uuid.NewString())
	req.GetMessageNew().SenderUserId = thread.PersonUserID()

	answer, err := s.deliver(req)

	s.Require().NoError(err)
	s.Equal(bridgev1.DeliverResponse_STATUS_IGNORED, answer)
	s.Empty(s.queued())
}

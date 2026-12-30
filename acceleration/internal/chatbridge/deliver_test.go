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
}

func TestDeliverSuite(t *testing.T) {
	storetest.RunParallel(t, "chatbridge", 2, func() *DeliverSuite { return new(DeliverSuite) })
}

func (s *DeliverSuite) SetupTest() {
	s.Suite.SetupTest()
	s.runner = taskstest.New(s.T(), taskstest.RecordOnly(chatbridgetasks.Deliver{}))
	s.queue = &failingQueue{Manager: tasks.NewManager(s.runner)}
	_, conn := served(s.T(), chatbridge.Options{
		Apps:    servedApps{},
		Threads: s.Store.ChannelThreads,
		Seen:    s.Store.DeliveriesSeen,
		Tasks:   s.queue,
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
	return "agent:" + channel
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
		Apps: servedApps{}, Threads: s.Store.ChannelThreads, Seen: s.Store.DeliveriesSeen, Tasks: probe,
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
		Apps: servedApps{}, Threads: s.Store.ChannelThreads, Seen: s.Store.DeliveriesSeen, Tasks: queue,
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
	answer, err := s.deliver(messageNew("agent:"+uuid.NewString(), "m-1"))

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

	answer, err := s.deliver(messageNew("messaging:"+id, "m-1"))

	s.Require().NoError(err)
	s.Equal(bridgev1.DeliverResponse_STATUS_IGNORED, answer)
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
	}
	return req
}

func (s *DeliverSuite) TestAfterAFreezeAMessageIsIgnoredAndAfterTheUnfreezeAccepted() {
	cid := s.linked(servedApp)

	frozen, err := s.deliver(channelEvent(cid, &bridgev1.ChannelFrozen{Frozen: true}))
	s.Require().NoError(err)
	whileFrozen, err := s.deliver(messageNew(cid, uuid.NewString()))
	s.Require().NoError(err)
	unfrozen, err := s.deliver(channelEvent(cid, &bridgev1.ChannelFrozen{Frozen: false}))
	s.Require().NoError(err)
	after, err := s.deliver(messageNew(cid, uuid.NewString()))
	s.Require().NoError(err)

	s.Equal(bridgev1.DeliverResponse_STATUS_ACCEPTED, frozen)
	s.Equal(bridgev1.DeliverResponse_STATUS_IGNORED, whileFrozen)
	s.Equal(bridgev1.DeliverResponse_STATUS_ACCEPTED, unfrozen)
	s.Equal(bridgev1.DeliverResponse_STATUS_ACCEPTED, after)
	s.Len(s.queued(), 1, "only the message after the unfreeze is queued")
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

// Catches a message sent although Chat deleted it first: WhatsApp cannot take it back.
func (s *DeliverSuite) TestAMessageWhoseDeleteCameFirstIsIgnored() {
	cid, id := s.linked(servedApp), uuid.NewString()

	deleted, err := s.deliver(channelEvent(cid, &bridgev1.MessageDeleted{MessageId: id}))
	s.Require().NoError(err)
	message, err := s.deliver(messageNew(cid, id))
	s.Require().NoError(err)

	s.Equal(bridgev1.DeliverResponse_STATUS_ACCEPTED, deleted)
	s.Equal(bridgev1.DeliverResponse_STATUS_IGNORED, message)
	s.Empty(s.queued(), "a delete needs no worker")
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
	s.Len(s.queued(), 1)
}

// Package chatbridge serves ChatBridge (protocol's bridge/v1), the gRPC service Chat shards
// call to hand the router staff messages and channel events for bridged channels.
//
// Chat reaches it through a Google load balancer that checks Chat's client certificate and
// passes the call on as plain gRPC (h2c) on a port of its own, adding the caller's SPIFFE id
// as a header. A call is accepted once it is queued, and acted on by the queue's worker.
package chatbridge

import (
	"context"
	"errors"
	"log/slog"
	"net"
	"net/netip"
	"runtime/debug"
	"slices"
	"strconv"
	"strings"
	"time"

	bridgev1 "github.com/GetStream/protocol/protobuf/bridge/v1"
	"github.com/prometheus/client_golang/prometheus"
	"github.com/prometheus/client_golang/prometheus/promauto"
	"google.golang.org/grpc"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/health"
	healthv1 "google.golang.org/grpc/health/grpc_health_v1"
	"google.golang.org/grpc/keepalive"
	"google.golang.org/grpc/metadata"
	"google.golang.org/grpc/peer"
	"google.golang.org/grpc/status"
	"google.golang.org/protobuf/encoding/protowire"
	"google.golang.org/protobuf/proto"

	"github.com/GetStream/Vision-Agents/acceleration/internal/channelbridge"
	"github.com/GetStream/Vision-Agents/acceleration/internal/chatbridge/tasks"
	"github.com/GetStream/Vision-Agents/acceleration/internal/stack"
	"github.com/GetStream/Vision-Agents/acceleration/internal/store"
	"github.com/GetStream/Vision-Agents/acceleration/internal/tasks"
)

// spiffeHeader names the calling Chat shard. Only the load balancer sets it: it overwrites what the
// caller sends, and sends it empty for a certificate it cannot tie to an identity. A caller that
// reaches the port some other way can send any value, so the header is trusted only on a connection
// from Options.Peers (the load balancer's ranges). Options.Callers then says which ids may call.
// limits which of the identities behind it are served.
const spiffeHeader = "x-stream-client-spiffe-id"

// idleTimeout is how long a connection with no call stays open. The load balancer keeps one
// for 600 s, and Google asks backends to keep theirs longer, so it never reuses a connection
// the router has just closed.
const idleTimeout = 620 * time.Second

// minPing is the shortest ping interval a client may keep without being sent away: Chat pings
// every 5 minutes, also with no call open.
const minPing = time.Minute

// maxRequest bounds a DeliverRequest, which carries text and attachment URLs, never files.
const maxRequest = 1 << 20

// ErrAppNotServed is an app this router does not act in, which a call is IGNORED for.
var ErrAppNotServed = errors.New("chatbridge: the app is not served by this router")

// deliveries counts Deliver calls by the Chat shard that made them and how they ended. Only a
// caller of Options.Callers gets this far, so the series stay few.
var deliveries = promauto.NewCounterVec(prometheus.CounterOpts{
	Name: "chat_bridge_deliveries_total",
	Help: "ChatBridge Deliver calls, by the caller's SPIFFE id and outcome (accepted, duplicate, ignored, or the gRPC code).",
}, []string{"spiffe_id", "outcome"})

// outOfOrder counts staff messages sent after a newer one of their channel, by when Chat wrote
// them (occurred_at_ms): Chat delivers each event on its own, so two quick ones can swap.
var outOfOrder = promauto.NewCounter(prometheus.CounterOpts{
	Name: "chatbridge_out_of_order_total",
	Help: "ChatBridge staff messages sent after a newer message of the same channel (newer by when Chat wrote it).",
})

// typingFailures counts typing indicators the router could not send.
var typingFailures = promauto.NewCounter(prometheus.CounterOpts{
	Name: "chatbridge_typing_failures_total",
	Help: "ChatBridge typing indicators the router could not send.",
})

// App is the Stream app a call named, as the router serves it.
type App struct {
	ID int64
	// Customer is the app's customer, empty for the deployment's own app.
	Customer string
	// Deployment is the deployment's own app.
	Deployment bool
}

// Apps tells which app a call names. It answers ErrAppNotServed for an app the router does not
// act in, and any other error for one it cannot tell yet.
type Apps interface {
	ChatBridgeApp(app int64) (App, error)
}

// Threads finds the thread channel linked to an external thread and records what Chat says of
// the channel (store.ChannelThreads).
type Threads interface {
	Get(ctx context.Context, channelID string) (store.ChannelThread, error)
	SetState(ctx context.Context, channelID string, state store.ChannelState, at time.Time) error
	SetBridgeSent(ctx context.Context, channelID string, at time.Time) error
}

// Seen records the deliveries acted on and the messages deleted (store.DeliveriesSeen).
type Seen interface {
	First(ctx context.Context, scope, key string) (bool, error)
	Seen(ctx context.Context, scope, key string) (bool, error)
}

// Sender sends staff events to a thread's external thread (channelbridge.Bridge). Each returns
// what the task carrying the event returns.
type Sender interface {
	SendStaffMessage(ctx context.Context, thread store.ChannelThread, message channelbridge.StaffMessage) error
	SendStaffReaction(ctx context.Context, thread store.ChannelThread, key, messageID, emoji string) error
	SendReadReceipt(ctx context.Context, thread store.ChannelThread, lastRead string) error
	SendTyping(ctx context.Context, thread store.ChannelThread) error
	// NoticeNotSent tells staff in the thread channel that a staff message was not sent.
	NoticeNotSent(ctx context.Context, thread store.ChannelThread, messageID string) error
	NoticeStaffChange(ctx context.Context, thread store.ChannelThread, messageID string, deleted bool) error
	// NoticeOpenElsewhere tells staff a channel Chat unfroze stays closed (store.ErrOpenElsewhere).
	NoticeOpenElsewhere(ctx context.Context, thread store.ChannelThread, unfrozenAt time.Time) error
	// MarkUndelivered marks a staff message not delivered, for reason (channelbridge.DeliveryField).
	MarkUndelivered(ctx context.Context, thread store.ChannelThread, messageID, reason string)
}

// Outbox orders each channel's events by when Chat wrote them (store.ChatBridgeOutbox).
type Outbox interface {
	Add(ctx context.Context, event *store.ChatBridgeEvent) error
	Remove(ctx context.Context, key string) error
	Ready(ctx context.Context, event *store.ChatBridgeEvent) error
	Drain(ctx context.Context, channelID, own string, send func(context.Context, store.ChatBridgeEvent) error) (time.Duration, error)
}

// DefaultHold is how long a channel's event waits before it is sent, so one Chat wrote earlier
// that Chat's own queue handed over later still goes first.
const DefaultHold = 2 * time.Second

// Options are what a Server needs.
type Options struct {
	Apps    Apps
	Threads Threads
	Seen    Seen
	Outbox  Outbox
	// Hold is how long a channel's event waits in Outbox before its task runs; 0 sends at once.
	Hold time.Duration
	// Sender sends typing indicators and tells staff an unfrozen channel stays closed; nil does
	// neither.
	Sender Sender
	Tasks  tasks.Manager
	// Callers are the SPIFFE ids of the Chat shards that may call (chat.bridge_callers). A call
	// with any other id, or none, is refused, so an empty list refuses every call.
	Callers []string
	// Peers are the ranges of the load balancer (chat.bridge_peers). A call whose connection
	// comes from any other address is refused, so an empty list refuses every call.
	Peers  []netip.Prefix
	Logger *slog.Logger
}

// Server serves ChatBridge and the gRPC health service on one gRPC server.
type Server struct {
	bridgev1.UnimplementedChatBridgeServer
	options Options
	grpc    *grpc.Server
	health  *health.Server
}

// New builds the server. Serve starts it.
func New(options Options) *Server {
	s := &Server{options: options, health: health.NewServer()}
	s.grpc = grpc.NewServer(
		grpc.MaxRecvMsgSize(maxRequest),
		grpc.KeepaliveParams(keepalive.ServerParameters{MaxConnectionIdle: idleTimeout}),
		grpc.KeepaliveEnforcementPolicy(keepalive.EnforcementPolicy{MinTime: minPing, PermitWithoutStream: true}),
		grpc.ChainUnaryInterceptor(s.recoverUnary, s.authenticate),
		grpc.ChainStreamInterceptor(s.recoverStream, s.authenticateStream),
	)
	bridgev1.RegisterChatBridgeServer(s.grpc, s)
	healthv1.RegisterHealthServer(s.grpc, s.health)
	return s
}

// Serve serves calls on listener until Stop, and then returns nil. It also returns nil when Stop
// came first, as for a router that shut down while it waited to bind.
func (s *Server) Serve(listener net.Listener) error {
	if err := s.grpc.Serve(listener); !errors.Is(err, grpc.ErrServerStopped) {
		return err
	}
	return nil
}

// Drain reports the server NOT_SERVING, so the load balancer sends new calls to other routers
// while the ones open here finish.
func (s *Server) Drain() {
	s.health.Shutdown()
}

// Stop waits for the open calls until ctx ends, then closes every connection.
func (s *Server) Stop(ctx context.Context) {
	s.health.Shutdown()
	stopped := make(chan struct{})
	go func() {
		s.grpc.GracefulStop()
		close(stopped)
	}()
	select {
	case <-stopped:
	case <-ctx.Done():
		s.grpc.Stop()
		<-stopped
	}
}

type callerKey struct{}

// caller is the SPIFFE id of the Chat shard that made the call.
func caller(ctx context.Context) string {
	id, _ := ctx.Value(callerKey{}).(string)
	return id
}

// authenticate refuses a ChatBridge call whose SPIFFE id is not one of Options.Callers. The
// health service answers the load balancer's own checks, which carry none.
func (s *Server) authenticate(ctx context.Context, req any, info *grpc.UnaryServerInfo, handler grpc.UnaryHandler) (any, error) {
	ctx, err := s.allowed(ctx, info.FullMethod)
	if err != nil {
		return nil, err
	}
	return handler(ctx, req)
}

// authenticateStream refuses a streaming call as authenticate refuses a unary one, so a streaming
// method added later is checked too.
func (s *Server) authenticateStream(srv any, stream grpc.ServerStream, info *grpc.StreamServerInfo, handler grpc.StreamHandler) error {
	if _, err := s.allowed(stream.Context(), info.FullMethod); err != nil {
		return err
	}
	return handler(srv, stream)
}

// allowed returns ctx with the caller's SPIFFE id, or the error a call of method is refused with.
func (s *Server) allowed(ctx context.Context, method string) (context.Context, error) {
	if strings.HasPrefix(method, "/"+healthv1.Health_ServiceDesc.ServiceName+"/") {
		return ctx, nil
	}
	if !s.fromLoadBalancer(ctx) {
		s.options.Logger.WarnContext(ctx, "refused a ChatBridge call from an address not in chat.bridge_peers", "method", method)
		return nil, status.Error(codes.PermissionDenied, "the client may not call ChatBridge")
	}
	md, _ := metadata.FromIncomingContext(ctx)
	ids := md.Get(spiffeHeader)
	if len(ids) == 0 || ids[0] == "" {
		s.options.Logger.WarnContext(ctx, "refused a ChatBridge call without a SPIFFE id", "method", method)
		return nil, status.Error(codes.Unauthenticated, "the call has no client identity")
	}
	if !slices.Contains(s.options.Callers, ids[0]) {
		// The id is not logged: it is whatever the caller chose to send.
		s.options.Logger.WarnContext(ctx, "refused a ChatBridge call from a SPIFFE id not in chat.bridge_callers", "method", method)
		return nil, status.Error(codes.PermissionDenied, "the client identity may not call ChatBridge")
	}
	s.options.Logger.DebugContext(ctx, "ChatBridge call", "method", method, "spiffe_id", ids[0])
	return context.WithValue(ctx, callerKey{}, ids[0]), nil
}

// fromLoadBalancer is whether the call's connection comes from one of Options.Peers.
func (s *Server) fromLoadBalancer(ctx context.Context) bool {
	p, ok := peer.FromContext(ctx)
	if !ok || p.Addr == nil {
		return false
	}
	addr, err := netip.ParseAddrPort(p.Addr.String())
	if err != nil {
		return false
	}
	ip := addr.Addr().Unmap()
	// An IPv4 peer is also matched in its IPv4-mapped form, so a broad IPv6 range such as ::/0
	// holds it too.
	mapped := ip
	if ip.Is4() {
		mapped = netip.AddrFrom16(ip.As16())
	}
	return slices.ContainsFunc(s.options.Peers, func(prefix netip.Prefix) bool {
		return unmapped(prefix).Contains(ip) || prefix.Contains(mapped)
	})
}

// unmapped is prefix with an IPv4-mapped IPv6 range (::ffff:a.b.c.d/96 or longer) written as the
// IPv4 range it holds, since the peer address is compared unmapped.
func unmapped(prefix netip.Prefix) netip.Prefix {
	if prefix.Addr().Is4In6() && prefix.Bits() >= 96 {
		return netip.PrefixFrom(prefix.Addr().Unmap(), prefix.Bits()-96)
	}
	return prefix
}

// errUnavailable is the answer to a call the router could not act on now; Chat retries it.
var errUnavailable = status.Error(codes.Unavailable, "the router cannot take the event now: try again later")

// recoverUnary answers a handler that panics with INTERNAL, so one bad call does not end the
// router with every session on it.
func (s *Server) recoverUnary(ctx context.Context, req any, info *grpc.UnaryServerInfo, handler grpc.UnaryHandler) (resp any, err error) {
	defer s.recovered(ctx, info.FullMethod, &err)
	return handler(ctx, req)
}

// recoverStream is recoverUnary for a streaming call.
func (s *Server) recoverStream(srv any, stream grpc.ServerStream, info *grpc.StreamServerInfo, handler grpc.StreamHandler) (err error) {
	defer s.recovered(stream.Context(), info.FullMethod, &err)
	return handler(srv, stream)
}

// recovered turns a panic of the call into INTERNAL in *err and logs it with its stack.
func (s *Server) recovered(ctx context.Context, method string, err *error) {
	if p := recover(); p != nil {
		s.options.Logger.ErrorContext(ctx, "a ChatBridge call panicked", "method", method, "panic", p, "stack", string(debug.Stack()))
		*err = status.Error(codes.Internal, "the router failed on this call")
	}
}

// Deliver answers STATUS_ACCEPTED once the event is queued, STATUS_DUPLICATE for a key seen in
// the last 3 days and STATUS_IGNORED for an app or channel the router does not bridge. A call it
// could not act on now is UNAVAILABLE, which Chat retries.
func (s *Server) Deliver(ctx context.Context, req *bridgev1.DeliverRequest) (*bridgev1.DeliverResponse, error) {
	answer, err := s.deliver(ctx, req)
	outcome := status.Code(err).String()
	if err == nil {
		outcome = strings.ToLower(strings.TrimPrefix(answer.String(), "STATUS_"))
	}
	deliveries.WithLabelValues(caller(ctx), outcome).Inc()
	if err != nil {
		return nil, err
	}
	return &bridgev1.DeliverResponse{Status: answer}, nil
}

func (s *Server) deliver(ctx context.Context, req *bridgev1.DeliverRequest) (bridgev1.DeliverResponse_Status, error) {
	appID, err := validDelivery(req)
	if errors.Is(err, errUnknownEvent) {
		// Chat never retries an INVALID_ARGUMENT, so an event of a type added to the contract
		// after this router was built would fail for good; it is IGNORED, as a channel this
		// router does not bridge is.
		s.options.Logger.InfoContext(ctx, "ignored a ChatBridge delivery of an event type this router does not know",
			"app_id", req.GetAppId(), "fields", unknownFields(req))
		return bridgev1.DeliverResponse_STATUS_IGNORED, nil
	}
	if err != nil {
		return 0, err
	}
	app, err := s.options.Apps.ChatBridgeApp(appID)
	if errors.Is(err, ErrAppNotServed) {
		return bridgev1.DeliverResponse_STATUS_IGNORED, nil
	}
	if err != nil {
		s.options.Logger.WarnContext(ctx, "could not tell the app of a ChatBridge delivery", "app_id", appID, "error", err)
		return 0, errUnavailable
	}
	if req.GetUserDeleted() == nil {
		thread, bridged, err := s.bridged(ctx, app, req.GetChannelCid())
		if err != nil {
			s.options.Logger.ErrorContext(ctx, "could not find the thread of a ChatBridge delivery", "app_id", appID, "error", err)
			return 0, errUnavailable
		}
		if !bridged {
			return bridgev1.DeliverResponse_STATUS_IGNORED, nil
		}
		answer, done, err := s.onChannel(ctx, appID, thread, req)
		if err != nil {
			s.options.Logger.ErrorContext(ctx, "could not record a ChatBridge delivery", "app_id", appID, "error", err)
			return 0, errUnavailable
		}
		if done {
			return answer, nil
		}
	}

	// The event is not checked for staleness: the contract promises Chat that a retry inside
	// the 3-day dedupe window is still handled, however old its occurred_at_ms.
	key := deliveryKey(appID, req)
	seen, err := s.options.Seen.Seen(ctx, store.DeliveryScopeChatBridge, key)
	if err != nil {
		s.options.Logger.ErrorContext(ctx, "could not read a ChatBridge delivery", "app_id", appID, "error", err)
		return 0, errUnavailable
	}
	if seen {
		return bridgev1.DeliverResponse_STATUS_DUPLICATE, nil
	}
	if err := s.queue(ctx, app, key, req); err != nil {
		s.options.Logger.ErrorContext(ctx, "could not queue a ChatBridge delivery", "app_id", appID, "error", err)
		return 0, status.Error(codes.Unavailable, "the router cannot queue the event now: try again later")
	}
	// Why: a router that stops between the two steps must not leave a key with no task, which
	// would answer Chat's retry DUPLICATE and never send the event. So the key is recorded after
	// the task is queued. A retry that finds no key queues again: the queue refuses a task id
	// still queued, and a task already run sends nothing twice, since each send is claimed by its
	// message id or key for a day (channelbridge.Bridge.outbound), longer than Chat retries.
	first, err := s.options.Seen.First(ctx, store.DeliveryScopeChatBridge, key)
	if err != nil {
		s.options.Logger.ErrorContext(ctx, "could not record a ChatBridge delivery", "app_id", appID, "error", err)
		return 0, errUnavailable
	}
	if !first {
		return bridgev1.DeliverResponse_STATUS_DUPLICATE, nil
	}
	return bridgev1.DeliverResponse_STATUS_ACCEPTED, nil
}

// onChannel acts on what an event says about its channel before the event is queued, and answers
// the events that need no worker. A freeze, unfreeze or delete of the channel is recorded on its
// thread. After that, an event Chat wrote while the channel was frozen, or after it was deleted, is
// IGNORED, unless it is itself a freeze, unfreeze or delete. A deleted message is remembered for 3
// days, on a closed thread too, and a MessageNew for it is IGNORED. On an open thread the delete is
// queued too. done is false when the event is still to queue.
func (s *Server) onChannel(ctx context.Context, appID int64, thread store.ChannelThread, req *bridgev1.DeliverRequest) (answer bridgev1.DeliverResponse_Status, done bool, err error) {
	at := occurredAt(req)
	switch event := req.GetEvent().(type) {
	case *bridgev1.DeliverRequest_ChannelFrozen:
		state := store.ChannelFrozen
		if !event.ChannelFrozen.GetFrozen() {
			state = store.ChannelOpen
		}
		err := s.options.Threads.SetState(ctx, thread.ChannelID, state, at)
		if errors.Is(err, store.ErrOpenElsewhere) {
			s.noticeOpenElsewhere(ctx, thread, at)
			err = nil
		}
		return bridgev1.DeliverResponse_STATUS_ACCEPTED, true, err
	case *bridgev1.DeliverRequest_ChannelDeleted:
		return bridgev1.DeliverResponse_STATUS_ACCEPTED, true, s.options.Threads.SetState(ctx, thread.ChannelID, store.ChannelDeleted, at)
	}
	// Chat sends each event on its own, so two events can swap. An event that Chat wrote before the
	// freeze or delete is therefore handled as on an open thread, even when it arrives after. One
	// written while the channel was frozen is not, also after the unfreeze (store.ChannelThread.Ignores).
	if thread.Ignores(at) {
		// A message queued before the freeze stays queued, so its delete is still recorded: an
		// unfreeze must not let it be sent.
		if event, ok := req.GetEvent().(*bridgev1.DeliverRequest_MessageDeleted); ok {
			_, err := s.options.Seen.First(ctx, store.DeliveryScopeChatBridgeDeleted, deletedKey(appID, event.MessageDeleted.GetMessageId()))
			return bridgev1.DeliverResponse_STATUS_IGNORED, true, err
		}
		// Chat marks a staff message it is answered IGNORED for (bridge_delivery), so the router
		// marks only one it ACCEPTED and then dropped (Worker).
		return bridgev1.DeliverResponse_STATUS_IGNORED, true, nil
	}
	switch event := req.GetEvent().(type) {
	case *bridgev1.DeliverRequest_MessageDeleted:
		// WhatsApp cannot take a business message back, so a delete keeps one not sent yet from
		// being sent, and the worker tells staff of one already sent (Worker).
		_, err := s.options.Seen.First(ctx, store.DeliveryScopeChatBridgeDeleted, deletedKey(appID, event.MessageDeleted.GetMessageId()))
		return 0, false, err
	case *bridgev1.DeliverRequest_MessageNew:
		// Why: Chat sends only staff messages, but one written as the thread's own person (an
		// integration reusing that user) would be sent back to them as the business.
		if sender := event.MessageNew.GetSenderUserId(); sender != "" && sender == thread.PersonUserID() {
			return bridgev1.DeliverResponse_STATUS_IGNORED, true, nil
		}
		deleted, err := s.options.Seen.Seen(ctx, store.DeliveryScopeChatBridgeDeleted, deletedKey(appID, event.MessageNew.GetMessageId()))
		if err != nil || deleted {
			return bridgev1.DeliverResponse_STATUS_IGNORED, true, err
		}
	}
	return 0, false, nil
}

// deliveryKey is the key a delivery is deduplicated, queued and held in Outbox under: its app,
// channel, event type and idempotency key. The type is the one the router reads from the request,
// so no value that Chat or a Chat user picks can make an event of one type share a key with an
// event of another type.
func deliveryKey(appID int64, req *bridgev1.DeliverRequest) string {
	var eventType string
	message := req.ProtoReflect()
	if field := message.WhichOneof(message.Descriptor().Oneofs().ByName("event")); field != nil {
		eventType = string(field.Name())
	}
	return strconv.FormatInt(appID, 10) + ":" + req.GetChannelCid() + ":" + eventType + ":" + req.GetIdempotencyKey()
}

// deletedKey is what a deleted message is remembered under.
func deletedKey(appID int64, messageID string) string {
	return strconv.FormatInt(appID, 10) + ":" + messageID
}

// occurredAt is when Chat says the event happened, or now when it does not say.
func occurredAt(req *bridgev1.DeliverRequest) time.Time {
	if req.GetOccurredAtMs() <= 0 {
		return time.Now()
	}
	return time.UnixMilli(req.GetOccurredAtMs())
}

// queue publishes the delivery once per key: a task already queued under it is the same event.
// A channel's event is added to Outbox first and its task held back for Hold, so the events of
// a channel are sent in the order Chat wrote them, not the order they arrived in.
func (s *Server) queue(ctx context.Context, app App, key string, req *bridgev1.DeliverRequest) error {
	payload, err := proto.Marshal(req)
	if err != nil {
		return stack.Wrap(err)
	}
	options := []tasks.Option{tasks.WithTaskID("chatbridge:" + key)}
	channel := req.GetUserDeleted() == nil
	if channel {
		_, channelID, _ := strings.Cut(req.GetChannelCid(), ":")
		err := s.options.Outbox.Add(ctx, &store.ChatBridgeEvent{
			Key: key, ChannelID: channelID, OccurredAt: occurredAt(req), StreamAppPK: app.ID, Request: payload,
		})
		if err != nil {
			return err
		}
		options = append(options, tasks.WithProcessIn(s.options.Hold))
	}
	_, err = s.options.Tasks.Publish(ctx, chatbridgetasks.Deliver{
		StreamAppPK: app.ID,
		CustomerID:  app.Customer,
		Deployment:  app.Deployment,
		Caller:      caller(ctx),
		Request:     payload,
	}, options...)
	if err == nil || errors.Is(err, tasks.ErrTaskIDConflict) {
		return nil
	}
	// An event with no task would hold its channel back until it is taken as lost.
	if channel {
		if err := s.options.Outbox.Remove(context.WithoutCancel(ctx), key); err != nil {
			s.options.Logger.ErrorContext(ctx, "could not remove a ChatBridge event whose task was not queued", "error", err)
		}
	}
	return stack.Wrap(err)
}

// bridged returns the thread of a channel and whether the channel is a thread channel of app
// that an external thread is linked to. The channel's type must be the one the thread was linked
// with (ChannelThread.CID): bridge, or agent for a thread from before bridge channels.
func (s *Server) bridged(ctx context.Context, app App, cid string) (store.ChannelThread, bool, error) {
	_, channelID, _ := strings.Cut(cid, ":")
	if channelID == "" {
		return store.ChannelThread{}, false, nil
	}
	thread, err := s.options.Threads.Get(ctx, channelID)
	if errors.Is(err, store.ErrNoChannelThread) {
		return store.ChannelThread{}, false, nil
	}
	if err != nil {
		return store.ChannelThread{}, false, err
	}
	// A thread stored with no app is in the deployment's own.
	return thread, thread.CID() == cid && (thread.StreamAppPK == app.ID || (thread.StreamAppPK == 0 && app.Deployment)), nil
}

// noticeOpenElsewhere tells staff, off the call (Chat waits for the answer), that the channel Chat
// unfroze stays closed. A failure costs the notice; each message staff write there is still marked.
func (s *Server) noticeOpenElsewhere(ctx context.Context, thread store.ChannelThread, at time.Time) {
	if s.options.Sender == nil {
		return
	}
	go func() {
		ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), markTimeout)
		defer cancel()
		if err := s.options.Sender.NoticeOpenElsewhere(ctx, thread, at); err != nil {
			s.options.Logger.WarnContext(ctx, "could not tell staff an unfrozen channel stays closed", "channel", thread.ChannelID, "error", err)
		}
	}()
}

// markTimeout bounds noticeOpenElsewhere's Chat calls.
const markTimeout = 10 * time.Second

// errUnknownEvent is a DeliverRequest with no event this router's contract knows: one added
// after it was built arrives as an unknown field.
var errUnknownEvent = errors.New("chatbridge: the event is of a type this router does not know")

// unknownFields are the numbers of the fields of req this router's contract does not know, which
// name the type of an event added after it was built.
func unknownFields(req *bridgev1.DeliverRequest) []protowire.Number {
	var numbers []protowire.Number
	for raw := req.ProtoReflect().GetUnknown(); len(raw) > 0; {
		number, kind, n := protowire.ConsumeTag(raw)
		if n < 0 {
			return numbers
		}
		m := protowire.ConsumeFieldValue(number, kind, raw[n:])
		if m < 0 {
			return numbers
		}
		numbers, raw = append(numbers, number), raw[n+m:]
	}
	return numbers
}

// validDelivery returns the app a DeliverRequest names, INVALID_ARGUMENT for one the proto does
// not allow, or errUnknownEvent for one with no event it knows.
func validDelivery(req *bridgev1.DeliverRequest) (int64, error) {
	if req.GetIdempotencyKey() == "" {
		return 0, status.Error(codes.InvalidArgument, "idempotency_key is required")
	}
	appID, err := strconv.ParseInt(req.GetAppId(), 10, 64)
	if err != nil || appID <= 0 {
		return 0, status.Error(codes.InvalidArgument, "app_id must be a positive integer")
	}
	if req.GetEvent() == nil {
		// An event type added after this router was built arrives as an unknown field. A request
		// with no event and no unknown field is broken, not newer.
		if len(unknownFields(req)) == 0 {
			return 0, status.Error(codes.InvalidArgument, "the event is required")
		}
		return appID, errUnknownEvent
	}
	if req.GetUserDeleted() != nil {
		if req.GetChannelCid() != "" {
			return 0, status.Error(codes.InvalidArgument, "channel_cid must be empty for user_deleted")
		}
		return appID, nil
	}
	if req.GetChannelCid() == "" {
		return 0, status.Error(codes.InvalidArgument, "channel_cid is required")
	}
	return appID, nil
}

// SendTyping is best effort: nothing is stored or retried, and it answers OK whatever happens.
func (s *Server) SendTyping(ctx context.Context, req *bridgev1.SendTypingRequest) (*bridgev1.SendTypingResponse, error) {
	appID, err := strconv.ParseInt(req.GetAppId(), 10, 64)
	if err != nil || s.options.Sender == nil {
		return &bridgev1.SendTypingResponse{}, nil
	}
	app, err := s.options.Apps.ChatBridgeApp(appID)
	if err != nil {
		return &bridgev1.SendTypingResponse{}, nil
	}
	thread, bridged, err := s.bridged(ctx, app, req.GetChannelCid())
	if err == nil && bridged && thread.ClosedAt.IsZero() {
		err = s.options.Sender.SendTyping(ctx, thread)
	}
	if err != nil {
		typingFailures.Inc()
		s.options.Logger.DebugContext(ctx, "could not send a ChatBridge typing indicator", "app_id", appID, "error", err)
	}
	return &bridgev1.SendTypingResponse{}, nil
}

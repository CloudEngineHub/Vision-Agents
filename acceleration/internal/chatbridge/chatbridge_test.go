package chatbridge_test

import (
	"context"
	"io"
	"log/slog"
	"net"
	"net/netip"
	"sync/atomic"
	"testing"

	bridgev1 "github.com/GetStream/protocol/protobuf/bridge/v1"
	"github.com/stretchr/testify/suite"
	"google.golang.org/grpc"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/credentials/insecure"
	healthv1 "google.golang.org/grpc/health/grpc_health_v1"
	"google.golang.org/grpc/metadata"
	"google.golang.org/grpc/status"
	"google.golang.org/protobuf/encoding/protowire"

	"github.com/GetStream/Vision-Agents/acceleration/internal/chatbridge"
)

// served starts a Server on a loopback TCP listener and returns a connection to it. The peer
// check reads the connection's address, so the listener is a real one; unless options say
// otherwise, loopback is the load balancer.
func served(t *testing.T, options chatbridge.Options) (*chatbridge.Server, *grpc.ClientConn) {
	t.Helper()
	if options.Logger == nil {
		options.Logger = slog.New(slog.NewTextHandler(io.Discard, nil))
	}
	if options.Callers == nil {
		options.Callers = []string{chatShard}
	}
	if options.Peers == nil {
		options.Peers = []netip.Prefix{netip.MustParsePrefix("127.0.0.0/8")}
	}
	server := chatbridge.New(options)
	listener, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	go func() { _ = server.Serve(listener) }()
	t.Cleanup(func() { server.Stop(context.WithoutCancel(t.Context())) })
	conn, err := grpc.NewClient("passthrough:///"+listener.Addr().String(),
		grpc.WithTransportCredentials(insecure.NewCredentials()))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = conn.Close() })
	return server, conn
}

// chatShard is the SPIFFE id of the Chat shard the tests call as, the one caller served allows.
const chatShard = "spiffe://getstream.io/chat/us-east4/c1"

// asChat is a call as the load balancer passes it on for a Chat shard.
func asChat(ctx context.Context) context.Context {
	return metadata.AppendToOutgoingContext(ctx, "x-stream-client-spiffe-id", chatShard)
}

// askedApps counts the calls that got as far as asking which app they name. panics makes each
// ask panic, as a bug in a handler would.
type askedApps struct {
	asked  atomic.Int32
	panics bool
}

func (a *askedApps) ChatBridgeApp(int64) (chatbridge.App, error) {
	a.asked.Add(1)
	if a.panics {
		panic("a bug in a handler")
	}
	return chatbridge.App{}, chatbridge.ErrAppNotServed
}

// typingFor is a SendTyping that passes the identity check and asks for app 1.
var typingFor = &bridgev1.SendTypingRequest{AppId: "1", ChannelCid: "agent:c1", UserId: "u1"}

type ServerSuite struct {
	suite.Suite
	server *chatbridge.Server
	bridge bridgev1.ChatBridgeClient
	health healthv1.HealthClient
}

func TestServerSuite(t *testing.T) {
	suite.Run(t, new(ServerSuite))
}

// No store or queue: every call these tests make is answered before Deliver reaches one.
func (s *ServerSuite) SetupTest() {
	var conn *grpc.ClientConn
	s.server, conn = served(s.T(), chatbridge.Options{})
	s.bridge = bridgev1.NewChatBridgeClient(conn)
	s.health = healthv1.NewHealthClient(conn)
}

func (s *ServerSuite) TestACallWithoutASpiffeIDIsUnauthenticated() {
	_, err := s.bridge.Deliver(s.T().Context(), &bridgev1.DeliverRequest{})

	s.Equal(codes.Unauthenticated, status.Code(err))
}

// The load balancer sends the header empty for a certificate it could not tie to an identity.
func (s *ServerSuite) TestACallWithAnEmptySpiffeIDIsUnauthenticated() {
	ctx := metadata.AppendToOutgoingContext(s.T().Context(), "x-stream-client-spiffe-id", "")

	_, err := s.bridge.Deliver(ctx, &bridgev1.DeliverRequest{})
	_, typingErr := s.bridge.SendTyping(ctx, &bridgev1.SendTypingRequest{})

	s.Equal(codes.Unauthenticated, status.Code(err))
	s.Equal(codes.Unauthenticated, status.Code(typingErr))
}

// Catches a caller trusted for sending any identity: the header is plain text that anyone who
// reaches the port can set, and app_id is trusted, so the id must be one of the configured callers.
func (s *ServerSuite) TestACallFromASpiffeIDNotConfiguredIsRefusedBeforeItNamesAnApp() {
	apps := &askedApps{}
	_, conn := served(s.T(), chatbridge.Options{Apps: apps})
	bridge := bridgev1.NewChatBridgeClient(conn)
	ctx := metadata.AppendToOutgoingContext(s.T().Context(), "x-stream-client-spiffe-id", "spiffe://getstream.io/somebody-else")

	_, err := bridge.Deliver(ctx, &bridgev1.DeliverRequest{IdempotencyKey: "m1", AppId: "1", ChannelCid: "agent:c1",
		Event: &bridgev1.DeliverRequest_MessageNew{MessageNew: &bridgev1.MessageNew{MessageId: "m1"}}})
	_, typingErr := bridge.SendTyping(ctx, typingFor)

	s.Equal(codes.PermissionDenied, status.Code(err))
	s.Equal(codes.PermissionDenied, status.Code(typingErr))
	s.Zero(apps.asked.Load(), "a refused call never names an app")
}

// Catches a server that serves with no callers configured: it must refuse every call, so a
// missing setting fails closed.
func (s *ServerSuite) TestAServerWithNoCallersRefusesEveryCall() {
	apps := &askedApps{}
	_, conn := served(s.T(), chatbridge.Options{Apps: apps, Callers: []string{}})

	_, err := bridgev1.NewChatBridgeClient(conn).SendTyping(asChat(s.T().Context()), typingFor)

	s.Equal(codes.PermissionDenied, status.Code(err))
	s.Zero(apps.asked.Load())
}

// Catches a server that trusts the SPIFFE id header of a caller that reached the port without the
// load balancer. Such a caller can send a listed id, so a connection from outside
// chat.bridge_peers is refused before the call names an app.
func (s *ServerSuite) TestACallFromOutsideTheLoadBalancerIsRefusedEvenWithAListedID() {
	apps := &askedApps{}
	_, conn := served(s.T(), chatbridge.Options{Apps: apps, Peers: []netip.Prefix{netip.MustParsePrefix("10.0.0.0/8")}})

	_, err := bridgev1.NewChatBridgeClient(conn).SendTyping(asChat(s.T().Context()), typingFor)

	s.Equal(codes.PermissionDenied, status.Code(err))
	s.Zero(apps.asked.Load(), "a refused call never names an app")
}

// Catches a peer check that refuses the load balancer itself: a connection from a listed range
// with a listed id reaches the app lookup.
func (s *ServerSuite) TestACallFromTheLoadBalancerWithAListedIDNamesItsApp() {
	apps := &askedApps{}
	_, conn := served(s.T(), chatbridge.Options{Apps: apps, Peers: []netip.Prefix{netip.MustParsePrefix("127.0.0.0/8")}})

	answer, err := bridgev1.NewChatBridgeClient(conn).Deliver(asChat(s.T().Context()), &bridgev1.DeliverRequest{
		IdempotencyKey: "m1", AppId: "1", ChannelCid: "agent:c1",
		Event: &bridgev1.DeliverRequest_MessageNew{MessageNew: &bridgev1.MessageNew{MessageId: "m1"}},
	})

	s.Require().NoError(err)
	s.Equal(bridgev1.DeliverResponse_STATUS_IGNORED, answer.GetStatus(), "an app the router does not serve")
	s.Equal(int32(1), apps.asked.Load())
}

// Catches the peer check moved above the health exemption: the load balancer's health checkers
// may come from other ranges than its proxies.
func (s *ServerSuite) TestTheHealthCheckIsServedFromOutsideThePeers() {
	_, conn := served(s.T(), chatbridge.Options{Peers: []netip.Prefix{netip.MustParsePrefix("10.0.0.0/8")}})

	answer, err := healthv1.NewHealthClient(conn).Check(s.T().Context(), &healthv1.HealthCheckRequest{})

	s.Require().NoError(err)
	s.Equal(healthv1.HealthCheckResponse_SERVING, answer.GetStatus())
}

// Catches a load balancer range written IPv4-mapped never matching: the peer address is compared
// unmapped, so the range is too.
func (s *ServerSuite) TestALoadBalancerRangeWrittenIPv4MappedMatches() {
	apps := &askedApps{}
	_, conn := served(s.T(), chatbridge.Options{Apps: apps, Peers: []netip.Prefix{netip.MustParsePrefix("::ffff:127.0.0.0/104")}})

	_, err := bridgev1.NewChatBridgeClient(conn).Deliver(asChat(s.T().Context()), &bridgev1.DeliverRequest{
		IdempotencyKey: "m1", AppId: "1", ChannelCid: "agent:c1",
		Event: &bridgev1.DeliverRequest_MessageNew{MessageNew: &bridgev1.MessageNew{MessageId: "m1"}},
	})

	s.Require().NoError(err)
	s.Equal(int32(1), apps.asked.Load())
}

// A broad IPv6 range such as ::/0 contains the IPv4-mapped block, so it has to match IPv4 callers.
// Catches a check that refuses every IPv4 call under such a range.
func (s *ServerSuite) TestABroadIPv6RangeMatchesAnIPv4Peer() {
	apps := &askedApps{}
	_, conn := served(s.T(), chatbridge.Options{Apps: apps, Peers: []netip.Prefix{netip.MustParsePrefix("::/0")}})

	_, err := bridgev1.NewChatBridgeClient(conn).Deliver(asChat(s.T().Context()), &bridgev1.DeliverRequest{
		IdempotencyKey: "m1", AppId: "1", ChannelCid: "agent:c1",
		Event: &bridgev1.DeliverRequest_MessageNew{MessageNew: &bridgev1.MessageNew{MessageId: "m1"}},
	})

	s.Require().NoError(err)
	s.Equal(int32(1), apps.asked.Load())
}

// Catches a server that serves with no peers configured: it must refuse every call.
func (s *ServerSuite) TestAServerWithNoPeersRefusesEveryCall() {
	apps := &askedApps{}
	_, conn := served(s.T(), chatbridge.Options{Apps: apps, Peers: []netip.Prefix{}})

	_, err := bridgev1.NewChatBridgeClient(conn).SendTyping(asChat(s.T().Context()), typingFor)

	s.Equal(codes.PermissionDenied, status.Code(err))
	s.Zero(apps.asked.Load())
}

// Catches a panicking handler that ends the router: the call is answered INTERNAL and the
// server keeps serving.
func (s *ServerSuite) TestACallThatPanicsIsAnsweredInternalAndTheServerServesOn() {
	apps := &askedApps{panics: true}
	_, conn := served(s.T(), chatbridge.Options{Apps: apps})
	bridge := bridgev1.NewChatBridgeClient(conn)

	_, err := bridge.Deliver(asChat(s.T().Context()), &bridgev1.DeliverRequest{IdempotencyKey: "m1", AppId: "1", ChannelCid: "agent:c1",
		Event: &bridgev1.DeliverRequest_MessageNew{MessageNew: &bridgev1.MessageNew{MessageId: "m1"}}})
	_, again := bridge.Deliver(asChat(s.T().Context()), &bridgev1.DeliverRequest{IdempotencyKey: "m2", AppId: "1", ChannelCid: "agent:c1",
		Event: &bridgev1.DeliverRequest_MessageNew{MessageNew: &bridgev1.MessageNew{MessageId: "m2"}}})

	s.Equal(codes.Internal, status.Code(err))
	s.Equal(codes.Internal, status.Code(again), "the server still answers after a panic")
	s.Equal(int32(2), apps.asked.Load())
}

func (s *ServerSuite) TestAUserDeletedWithAChannelIsAnInvalidArgument() {
	_, err := s.bridge.Deliver(asChat(s.T().Context()), &bridgev1.DeliverRequest{
		IdempotencyKey: "1:bridge:user.deleted:u1",
		AppId:          "1",
		ChannelCid:     "agent:c1",
		Event:          &bridgev1.DeliverRequest_UserDeleted{UserDeleted: &bridgev1.UserDeleted{UserId: "u1"}},
	})

	s.Equal(codes.InvalidArgument, status.Code(err))
}

func (s *ServerSuite) TestAChannelEventWithoutAChannelIsAnInvalidArgument() {
	_, err := s.bridge.Deliver(asChat(s.T().Context()), &bridgev1.DeliverRequest{
		IdempotencyKey: "m1",
		AppId:          "1",
		Event:          &bridgev1.DeliverRequest_MessageNew{MessageNew: &bridgev1.MessageNew{MessageId: "m1"}},
	})

	s.Equal(codes.InvalidArgument, status.Code(err))
}

// Defect: an event of a type added to the contract after this router was built was answered
// INVALID_ARGUMENT, which Chat never retries, so it failed for good. It is IGNORED.
func (s *ServerSuite) TestAnEventOfATypeThisRouterDoesNotKnowIsIgnored() {
	req := &bridgev1.DeliverRequest{IdempotencyKey: "m1", AppId: "1", ChannelCid: "bridge:c1"}
	later := protowire.AppendTag(nil, 999, protowire.BytesType)
	req.ProtoReflect().SetUnknown(protowire.AppendBytes(later, []byte{}))

	answer, err := s.bridge.Deliver(asChat(s.T().Context()), req)

	s.Require().NoError(err)
	s.Equal(bridgev1.DeliverResponse_STATUS_IGNORED, answer.GetStatus())
}

// Catches a broken request taken for a newer one: with no event and no unknown field, nothing
// says the event is of a later type, so it is INVALID_ARGUMENT, not IGNORED.
func (s *ServerSuite) TestADeliveryWithoutAnyEventIsAnInvalidArgument() {
	_, err := s.bridge.Deliver(asChat(s.T().Context()), &bridgev1.DeliverRequest{IdempotencyKey: "m1", AppId: "1", ChannelCid: "bridge:c1"})

	s.Equal(codes.InvalidArgument, status.Code(err))
}

func (s *ServerSuite) TestTypingFromChatIsAnsweredOK() {
	_, err := s.bridge.SendTyping(asChat(s.T().Context()), &bridgev1.SendTypingRequest{AppId: "1", ChannelCid: "agent:c1", UserId: "u1"})

	s.NoError(err)
}

// The load balancer's health check carries no SPIFFE id, and must still see the router serving.
func (s *ServerSuite) TestTheHealthCheckIsServingWithoutASpiffeIDUntilTheDrain() {
	before, err := s.health.Check(s.T().Context(), &healthv1.HealthCheckRequest{})
	s.Require().NoError(err)

	s.server.Drain()

	after, err := s.health.Check(s.T().Context(), &healthv1.HealthCheckRequest{})
	s.Require().NoError(err)
	s.Equal(healthv1.HealthCheckResponse_SERVING, before.GetStatus())
	s.Equal(healthv1.HealthCheckResponse_NOT_SERVING, after.GetStatus())
}

// Catches a router that shut down while it waited to bind chat.bridge_addr ending as a failure:
// Serve on a server already stopped answers nil, as after a stop while serving.
func (s *ServerSuite) TestServeOnAStoppedServerIsNoFailure() {
	stopped := chatbridge.New(chatbridge.Options{Callers: []string{chatShard}})
	stopped.Stop(s.T().Context())
	listener, err := net.Listen("tcp", "127.0.0.1:0")
	s.Require().NoError(err)

	s.NoError(stopped.Serve(listener))
}

// Catches a caller check that reads only the first listed shard: every Chat shard has its own id.
func (s *ServerSuite) TestACallFromALaterListedShardNamesItsApp() {
	apps := &askedApps{}
	_, conn := served(s.T(), chatbridge.Options{Apps: apps, Callers: []string{"spiffe://getstream.io/chat/eu-west1/c2", chatShard}})

	_, err := bridgev1.NewChatBridgeClient(conn).Deliver(asChat(s.T().Context()), &bridgev1.DeliverRequest{
		IdempotencyKey: "m1", AppId: "1", ChannelCid: "agent:c1",
		Event: &bridgev1.DeliverRequest_MessageNew{MessageNew: &bridgev1.MessageNew{MessageId: "m1"}},
	})

	s.Require().NoError(err)
	s.Equal(int32(1), apps.asked.Load())
}

// Catches a peer check that reads only the first listed range: Google's load balancer has two.
func (s *ServerSuite) TestACallFromALaterListedRangeNamesItsApp() {
	apps := &askedApps{}
	_, conn := served(s.T(), chatbridge.Options{Apps: apps, Peers: []netip.Prefix{netip.MustParsePrefix("10.0.0.0/8"), netip.MustParsePrefix("127.0.0.0/8")}})

	_, err := bridgev1.NewChatBridgeClient(conn).Deliver(asChat(s.T().Context()), &bridgev1.DeliverRequest{
		IdempotencyKey: "m1", AppId: "1", ChannelCid: "agent:c1",
		Event: &bridgev1.DeliverRequest_MessageNew{MessageNew: &bridgev1.MessageNew{MessageId: "m1"}},
	})

	s.Require().NoError(err)
	s.Equal(int32(1), apps.asked.Load())
}

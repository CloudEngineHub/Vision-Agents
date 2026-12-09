//go:build integration

package session

import (
	"log/slog"
	"os"
	"strings"
	"testing"

	"github.com/google/uuid"
	"github.com/stretchr/testify/suite"

	"github.com/GetStream/Vision-Agents/acceleration/internal/auth"
	persistent "github.com/GetStream/Vision-Agents/acceleration/internal/conversation"
	"github.com/GetStream/Vision-Agents/acceleration/internal/routing"
	"github.com/GetStream/Vision-Agents/acceleration/internal/store"
	"github.com/GetStream/Vision-Agents/acceleration/internal/testenv"
)

// ThreadChannelIntegrationSuite covers which session is held on a thread channel.
type ThreadChannelIntegrationSuite struct {
	suite.Suite

	store      *store.Store
	manager    *Manager
	customerID string
	channel    string
	cid        string
}

func TestThreadChannelIntegrationSuite(t *testing.T) {
	suite.Run(t, new(ThreadChannelIntegrationSuite))
}

func (s *ThreadChannelIntegrationSuite) SetupSuite() {
	dsn := os.Getenv("ROUTER_POSTGRES_DSN")
	if dsn == "" {
		s.T().Skip("ROUTER_POSTGRES_DSN is not set")
	}
	db, err := store.Open(testenv.Database(dsn, "thread_channel"))
	s.Require().NoError(err)
	s.Require().NoError(db.Migrate(s.T().Context()))
	s.T().Cleanup(func() { _ = db.Close() })
	s.store = db
	s.manager = &Manager{
		options: ManagerOptions{Store: db},
		logger:  slog.New(slog.DiscardHandler),
	}
}

func (s *ThreadChannelIntegrationSuite) SetupTest() {
	s.customerID = "app-" + uuid.NewString()
	s.channel = persistent.ThreadChannelPrefix + uuid.NewString()
	s.cid = "agent:" + s.channel
	_, err := s.store.ChannelThreads.Link(s.T().Context(), &store.ChannelThread{
		ChannelID: s.channel, CustomerID: s.customerID, ConnectorID: "slack", ProviderUnitID: "T1",
		ThreadKey: "C1:" + uuid.NewString(), ConnectionID: "connection-" + uuid.NewString(), ThreadParts: map[string]string{},
	})
	s.Require().NoError(err)
}

// asked is a text session that keeps its conversation, under the thread channel's agent id.
func (s *ThreadChannelIntegrationSuite) asked(customerID string, kind auth.Kind) Spec {
	return Spec{Origin: OriginOf(false, kind), CustomerID: customerID, AgentID: s.channel, Text: true, PersistConversation: true, CallerKind: kind}
}

// leftAsItIs checks that spec is not held on a thread channel, not barred, and its ctx is unchanged.
func (s *ThreadChannelIntegrationSuite) leftAsItIs(spec Spec) {
	s.T().Helper()
	ctx := s.T().Context()
	left := spec
	gotCtx, barred := s.manager.resolveThreadChannel(ctx, &left)
	s.Equal(ctx, gotCtx)
	s.Empty(barred)
	s.Equal(spec, left)
}

// Without the id taken away, Spec.Normalize would refuse a resumed conversation that also names an agent.
func (s *ThreadChannelIntegrationSuite) TestABackendsTextSessionIsHeldOnItsThreadChannel() {
	ctx := s.T().Context()
	spec := s.asked(s.customerID, auth.KindServer)

	gotCtx, barred := s.manager.resolveThreadChannel(ctx, &spec)

	s.Equal(persistent.RouterOpensThread(ctx, s.cid), gotCtx)
	s.Empty(barred)
	s.Equal(Spec{Origin: OriginOf(false, auth.KindServer),

		CustomerID:          s.customerID,
		Text:                true,
		PersistConversation: true,
		ConversationID:      s.cid,
		Thread:              true,
		CallerKind:          auth.KindServer,
	}, spec)
}

// A customer who guessed the channel of another would read what is said there.
func (s *ThreadChannelIntegrationSuite) TestAnotherCustomersThreadChannelIsAnyOtherAgentID() {
	s.leftAsItIs(s.asked("another-customer", auth.KindServer))
	s.leftAsItIs(s.asked("another-customer", auth.KindAuthenticated))
}

// The people in the thread are not the device's to write as, whatever case it spells the channel in.
func (s *ThreadChannelIntegrationSuite) TestADeviceIsBarredFromTheThreadChannelItNames() {
	ctx := s.T().Context()
	for _, id := range []string{s.channel, strings.ToUpper(s.channel), " " + s.channel} {
		spec := s.asked(s.customerID, auth.KindAuthenticated)
		spec.AgentID = id
		asked := spec

		gotCtx, barred := s.manager.resolveThreadChannel(ctx, &spec)

		s.Equal(ctx, gotCtx, id)
		s.Equal("agent:"+id, barred, id)
		s.Equal(asked, spec, id)
	}
}

// What decides who may open a thread channel is the kind of the credential the session was made
// with. A scheduled delivery of a device's task says its caller is server-side, and that does not
// make the session a backend's.
func (s *ThreadChannelIntegrationSuite) TestADevicesSessionWhoseCallerSaysServerSideIsStillBarred() {
	spec := s.asked(s.customerID, auth.KindAuthenticated)
	spec.Caller = routing.Caller{UserID: "u1", ServerSide: true}

	_, barred := s.manager.resolveThreadChannel(s.T().Context(), &spec)

	s.Equal("agent:"+s.channel, barred)
	s.Empty(spec.ConversationID)
}

// A call or an incognito session would otherwise write in the thread, and a channel of another spelling would be
// opened in place of the thread's own.
func (s *ThreadChannelIntegrationSuite) TestABackendsOtherSessionsAreLeftAsTheyAre() {
	call := s.asked(s.customerID, auth.KindServer)
	call.Text = false
	unkept := s.asked(s.customerID, auth.KindServer)
	unkept.PersistConversation = false
	upper := s.asked(s.customerID, auth.KindServer)
	upper.AgentID = strings.ToUpper(s.channel)

	s.leftAsItIs(call)
	s.leftAsItIs(unkept)
	s.leftAsItIs(upper)
}

// An id no thread channel has is an ordinary agent id, for a device too.
func (s *ThreadChannelIntegrationSuite) TestAnIDNoThreadChannelHasIsLeftAsItIs() {
	id := persistent.ThreadChannelPrefix + uuid.NewString()
	backend := s.asked(s.customerID, auth.KindServer)
	backend.AgentID = id
	device := s.asked(s.customerID, auth.KindAuthenticated)
	device.AgentID = id

	s.leftAsItIs(backend)
	s.leftAsItIs(device)
}

// A thread id with no row reads back an empty customer. A call that names no app must not match it.
func (s *ThreadChannelIntegrationSuite) TestACallNamingNoAppDoesNotOwnAThreadWithNoRow() {
	id := persistent.ThreadChannelPrefix + uuid.NewString()
	device := s.asked("", auth.KindAuthenticated)
	device.AgentID = id
	backend := s.asked("", auth.KindServer)
	backend.AgentID = id

	s.leftAsItIs(device)
	s.leftAsItIs(backend)
}

// A session with no caller kind is kept out of the thread like a device, so a caller that forgets the kind fails closed.
func (s *ThreadChannelIntegrationSuite) TestASessionWithNoCallerKindIsBarredLikeADevice() {
	call := s.asked(s.customerID, "")
	call.Text = false
	text := s.asked(s.customerID, "")

	_, barredCall := s.manager.resolveThreadChannel(s.T().Context(), &call)
	_, barredText := s.manager.resolveThreadChannel(s.T().Context(), &text)

	s.Equal("agent:"+s.channel, barredCall)
	s.Equal("agent:"+s.channel, barredText)
	s.Empty(text.ConversationID)
}

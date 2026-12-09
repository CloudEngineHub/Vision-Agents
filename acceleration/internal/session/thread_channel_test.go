package session

import (
	"log/slog"
	"strings"
	"testing"

	"github.com/stretchr/testify/suite"

	"github.com/GetStream/Vision-Agents/acceleration/internal/auth"
	persistent "github.com/GetStream/Vision-Agents/acceleration/internal/conversation"
	"github.com/GetStream/Vision-Agents/acceleration/internal/store"
)

const testThreadAgent = persistent.ThreadChannelPrefix + "0c9a4ad2-7a0a-4d0e-9d6a-3f2f6a3c1b11"

type ResolveThreadChannelSuite struct {
	suite.Suite

	logged strings.Builder
	logger *slog.Logger
}

func TestResolveThreadChannelSuite(t *testing.T) {
	suite.Run(t, new(ResolveThreadChannelSuite))
}

func (s *ResolveThreadChannelSuite) SetupTest() {
	s.logged.Reset()
	s.logger = slog.New(slog.NewTextHandler(&s.logged, &slog.HandlerOptions{ReplaceAttr: func(_ []string, a slog.Attr) slog.Attr {
		if a.Key == slog.TimeKey {
			return slog.Attr{}
		}
		return a
	}}))
}

func (s *ResolveThreadChannelSuite) closedStore() *store.Store {
	closed, err := store.Open("postgres://nobody@127.0.0.1:1/none?sslmode=disable")
	s.Require().NoError(err)
	s.Require().NoError(closed.Close())
	return closed
}

func (s *ResolveThreadChannelSuite) manager(st *store.Store) *Manager {
	return &Manager{options: ManagerOptions{Store: st}, logger: s.logger}
}

// A device that could write in a channel nobody could check might write in somebody else's thread. A backend is left
// as it was, because it may name the channel.
func (s *ResolveThreadChannelSuite) TestADeviceIsBarredFromAChannelThatCannotBeChecked() {
	m := s.manager(s.closedStore())
	ctx := s.T().Context()
	for _, id := range []string{testThreadAgent, " " + testThreadAgent, "THREAD-0C9A4AD2"} {
		deviceSpec := Spec{Origin: OriginOf(false, auth.KindAuthenticated), CustomerID: "app-1", AgentID: id, CallerKind: auth.KindAuthenticated}
		serverSpec := Spec{Origin: OriginOf(false, auth.KindServer), CustomerID: "app-1", AgentID: id, CallerKind: auth.KindServer}

		deviceCtx, deviceBarred := m.resolveThreadChannel(ctx, &deviceSpec)
		serverCtx, serverBarred := m.resolveThreadChannel(ctx, &serverSpec)

		s.Equal("agent:"+id, deviceBarred, id)
		s.Equal(ctx, deviceCtx, id)
		s.Empty(serverBarred, id)
		s.Equal(ctx, serverCtx, id)
		s.Equal(Spec{Origin: OriginOf(false, auth.KindAuthenticated), CustomerID: "app-1", AgentID: id, CallerKind: auth.KindAuthenticated}, deviceSpec, "an id that could not be checked opens no thread")
		s.Equal(Spec{Origin: OriginOf(false, auth.KindServer), CustomerID: "app-1", AgentID: id, CallerKind: auth.KindServer}, serverSpec, "an id that could not be checked opens no thread")
	}
	s.Contains(s.logged.String(), `level=ERROR msg="could not tell whether an agent id names a thread channel" channel=`+testThreadAgent)
	s.Contains(s.logged.String(), "channel=THREAD-0C9A4AD2 ")
	s.Contains(s.logged.String(), `channel=" `+testThreadAgent+`"`)
}

// A voice session that names no agent id is keyed under its call id, so the call id is checked too.
func (s *ResolveThreadChannelSuite) TestADeviceIsBarredFromTheThreadChannelItsCallIDNames() {
	m := s.manager(s.closedStore())
	spec := Spec{Origin: OriginOf(false, auth.KindAuthenticated), CustomerID: "app-1", CallID: testThreadAgent, CallerKind: auth.KindAuthenticated}

	_, barred := m.resolveThreadChannel(s.T().Context(), &spec)

	s.Equal("agent:"+testThreadAgent, barred)
}

// Nothing is read for these, so they open when the database is down, and on a router without one.
func (s *ResolveThreadChannelSuite) TestASessionOnNoThreadChannelIsLeftAsItIs() {
	m := s.manager(s.closedStore())
	ctx := s.T().Context()
	for _, spec := range []Spec{
		{CustomerID: "app-1", CallerKind: auth.KindAuthenticated},
		{CustomerID: "app-1", AgentID: "support-1", CallerKind: auth.KindAuthenticated},
		{CustomerID: "app-1", AgentID: testThreadAgent, ConversationID: "agent:other", CallerKind: auth.KindAuthenticated},
		{CustomerID: "app-1", Text: true, CallID: testThreadAgent, CallerKind: auth.KindAuthenticated},
	} {
		left := spec
		gotCtx, barred := m.resolveThreadChannel(ctx, &left)
		s.Equal(ctx, gotCtx)
		s.Empty(barred)
		s.Equal(spec, left)
	}
	nilStoreManager := s.manager(nil)
	spec := Spec{Origin: OriginOf(false, auth.KindAuthenticated), CustomerID: "app-1", AgentID: testThreadAgent, CallerKind: auth.KindAuthenticated}
	gotCtx, barred := nilStoreManager.resolveThreadChannel(ctx, &spec)
	s.Equal(ctx, gotCtx)
	s.Empty(barred)

	s.Empty(s.logged.String())
}

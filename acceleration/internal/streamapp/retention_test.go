package streamapp

import (
	"context"
	"net/http"
	"testing"
	"time"

	"github.com/stretchr/testify/suite"

	"github.com/GetStream/Vision-Agents/acceleration/internal/conversation/chattest"
)

type RetentionSuite struct {
	suite.Suite
	chat    *chattest.Server
	clients *Clients
	bound   Bound
}

func TestRetentionSuite(t *testing.T) {
	t.Parallel()
	suite.Run(t, new(RetentionSuite))
}

func (s *RetentionSuite) SetupTest() {
	s.chat = chattest.NewServer(s.T())
	src := NewStatic(map[string]Identity{
		"cust-1": {
			CustomerID: "cust-1",
			StreamApp:  42,
			APIKey:     s.chat.Key,
			Secret:     NewSecret("test-secret"),
			BaseURL:    s.chat.URL,
		},
	}, nil)
	s.clients = NewClients(src, ClientsOptions{})
	var err error
	s.bound, err = s.clients.For(context.Background(), "cust-1")
	s.Require().NoError(err)
}

func (s *RetentionSuite) TestSyncProvisionsSilentlyUpdatesWithNoticeAndDeletesOnDisable() {
	ctx := context.Background()

	// Initial provision: skip_notification = true.
	changed, err := s.clients.SyncAgentRetention(ctx, s.bound, 90*24*time.Hour, true)
	s.Require().NoError(err)
	s.True(changed)
	hours, ok := s.chat.AgentRetentionRule(s.chat.Key)
	s.Require().True(ok)
	s.Equal(2160, hours)
	reqs := s.chat.RetentionRequests()
	s.Require().Len(reqs, 2) // GET + POST
	s.True(reqs[1].SkipNotification)

	// Re-sync with same window: no-op (only GET).
	changed, err = s.clients.SyncAgentRetention(ctx, s.bound, 90*24*time.Hour, true)
	s.Require().NoError(err)
	s.False(changed)
	s.Len(s.chat.RetentionRequests(), 3)

	// Update to 30d: skip_notification = false.
	changed, err = s.clients.SyncAgentRetention(ctx, s.bound, 30*24*time.Hour, true)
	s.Require().NoError(err)
	s.True(changed)
	hours, ok = s.chat.AgentRetentionRule(s.chat.Key)
	s.Require().True(ok)
	s.Equal(720, hours)
	reqs = s.chat.RetentionRequests()
	s.False(reqs[len(reqs)-1].SkipNotification)

	// Disable: deletes rule.
	changed, err = s.clients.SyncAgentRetention(ctx, s.bound, 0, false)
	s.Require().NoError(err)
	s.True(changed)
	_, ok = s.chat.AgentRetentionRule(s.chat.Key)
	s.False(ok)

	// Disable again when already absent: no-op.
	changed, err = s.clients.SyncAgentRetention(ctx, s.bound, 0, false)
	s.Require().NoError(err)
	s.False(changed)

	// Forwarded-token identity mode works too.
	tokenSrc := NewStatic(map[string]Identity{
		"cust-tok": {
			CustomerID: "cust-tok",
			StreamApp:  43,
			APIKey:     s.chat.Key,
			Token:      NewSecret("forwarded-jwt"),
			BaseURL:    s.chat.URL,
		},
	}, nil)
	tokClients := NewClients(tokenSrc, ClientsOptions{})
	tokBound, err := tokClients.For(ctx, "cust-tok")
	s.Require().NoError(err)
	changed, err = tokClients.SyncAgentRetention(ctx, tokBound, 14*24*time.Hour, true)
	s.Require().NoError(err)
	s.True(changed)
	hours, ok = s.chat.AgentRetentionRule(s.chat.Key)
	s.Require().True(ok)
	s.Equal(14*24, hours)

	// HTTP 400 from Chat surfaces an error.
	s.chat.FailWith(http.MethodPost, "/retention_policy", http.StatusBadRequest)
	_, err = s.clients.SyncAgentRetention(ctx, s.bound, 7*24*time.Hour, true)
	s.Error(err)
}

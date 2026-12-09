package session

import (
	"crypto/rand"

	"github.com/GetStream/Vision-Agents/acceleration/internal/routing"
)

// A retired session that ended before its retirement closed it may have had its conversation
// reopened under its id. Closing the retired one leaves the reopened one held and running.
func (s *SessionSuite) TestClosingARetiredSessionLeavesTheOneReopenedUnderItsIDAlone() {
	claims := s.holdsClaims()
	s.persists()
	retired := s.commands()
	s.Require().True(s.manager.Retire(retired))
	retired.end(TimeoutHangup)

	reopened, err := s.manager.Create(s.ctx, Spec{Origin: OriginBackend,

		ID:                  retired.ID(),
		CustomerID:          "acme",
		Text:                true,
		PersistConversation: true,
		ConversationID:      retired.Spec().ConversationID,
		Reopened:            retired.CreatedAt(),
		LLMTarget:           "en-low-latency",
		Caller:              routing.Caller{UserID: "employee-1"},
	})
	s.Require().NoError(err)
	s.T().Cleanup(func() { _ = reopened.Close() })

	closed, err := s.manager.CloseRetired(retired)
	s.Require().NoError(err)
	s.False(closed, "the retired session was still held")

	s.Equal(Live, reopened.State())
	s.True(s.manager.Running(reopened.Spec().CustomerID, reopened.ID()), "the reopened session was taken off")
	if claims {
		address, err := s.directory.Node(s.ctx, reopened.Spec().CustomerID, reopened.ID())
		s.Require().NoError(err)
		s.Equal("node-a:1", address, "the reopened session's claim was released")
	}
}

// A session closed by its id ends, and its conversation reopens under the same id: a Create
// holds the id only while it runs.
func (s *SessionSuite) TestASessionClosedByItsIDReopensUnderIt() {
	claims := s.holdsClaims()
	s.persists()
	first := s.commands()

	closed, err := s.manager.Close(first.ID(), OwnerOf(first.Spec()))

	s.Require().NoError(err)
	s.True(closed)
	s.Equal(Ended, first.State())
	s.False(s.manager.Running(first.Spec().CustomerID, first.ID()))
	if claims {
		address, err := s.directory.Node(s.ctx, first.Spec().CustomerID, first.ID())
		s.Require().NoError(err)
		s.Empty(address, "the closed session's claim was kept")
	}
	reopened, err := s.manager.Create(s.ctx, Spec{Origin: OriginBackend,

		ID:                  first.ID(),
		CustomerID:          "acme",
		Text:                true,
		PersistConversation: true,
		ConversationID:      first.Spec().ConversationID,
		Reopened:            first.CreatedAt(),
		LLMTarget:           "en-low-latency",
		Caller:              routing.Caller{UserID: "employee-1"},
	})
	s.Require().NoError(err)
	s.T().Cleanup(func() { _ = reopened.Close() })
	s.Equal(Live, reopened.State())
}

// A Create that failed leaves its id free for the next one.
func (s *SessionSuite) TestAnIDWhoseCreateFailedOpensOnTheNextTry() {
	s.manages()
	id := "retried-" + rand.Text()
	s.opens = refusedEdge{newQuietEdge()}
	_, err := s.manager.Create(s.ctx, Spec{Origin: OriginBackend, ID: id, CallID: "call-1", CustomerID: "acme",
		LLMTarget: "en-low-latency", STTTarget: "en-low-latency", TTSTarget: "en-low-latency"})
	s.Require().Error(err)

	created := s.joins(Spec{Origin: OriginBackend, ID: id})
	s.T().Cleanup(func() { _ = created.Close() })

	s.Equal(Live, created.State())
}

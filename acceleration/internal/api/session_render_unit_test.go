package api

import (
	"testing"
	"time"

	"github.com/stretchr/testify/suite"

	"github.com/GetStream/Vision-Agents/acceleration/internal/api/reqctx"
	"github.com/GetStream/Vision-Agents/acceleration/internal/store"
)

type StoredSessionRenderSuite struct {
	suite.Suite
}

func TestStoredSessionRenderSuite(t *testing.T) {
	suite.Run(t, new(StoredSessionRenderSuite))
}

func (s *StoredSessionRenderSuite) TestAnEndedSessionKeepsItsInstructionsForAServerCaller() {
	ctx := reqctx.WithServerSide(s.T().Context(), true)
	row := store.AgentSession{ID: "sess-1", AgentID: "agent-1", State: store.SessionClosed, CreatedAt: time.Now().UTC()}
	call := store.Call{Instructions: "Answer questions about shipping."}

	rendered := renderStoredSession(ctx, row, call)

	s.Equal(Ended, rendered.State)
	s.Equal("Answer questions about shipping.", value(rendered.Instructions))
}

func (s *StoredSessionRenderSuite) TestAnEndedSessionHidesItsInstructionsFromADevice() {
	row := store.AgentSession{ID: "sess-1", AgentID: "agent-1", State: store.SessionClosed, CreatedAt: time.Now().UTC()}
	call := store.Call{Instructions: "Answer questions about shipping."}

	rendered := renderStoredSession(s.T().Context(), row, call)

	s.Nil(rendered.Instructions)
}

func (s *StoredSessionRenderSuite) TestAnEndedSessionWithEmptyCallInstructionsLeavesInstructionsAbsent() {
	ctx := reqctx.WithServerSide(s.T().Context(), true)
	row := store.AgentSession{ID: "sess-1", AgentID: "agent-1", State: store.SessionClosed, CreatedAt: time.Now().UTC()}

	rendered := renderStoredSession(ctx, row, store.Call{})

	s.Nil(rendered.Instructions)
}

func (s *StoredSessionRenderSuite) TestAnEndedSessionUsesItsDescriptionUntilAReviewSummaryLands() {
	s.Equal("The user asked about shipping.", endedSessionSummary(Ended, "", "The user asked about shipping."))
}

func (s *StoredSessionRenderSuite) TestAReviewSummaryWinsOverTheDescription() {
	s.Equal("The caller asked about order 3825 and received tracking details.",
		endedSessionSummary(Ended, "The caller asked about order 3825 and received tracking details.", "The user asked about shipping."))
}

func (s *StoredSessionRenderSuite) TestALiveSessionDoesNotUseItsDescriptionAsASummary() {
	s.Empty(endedSessionSummary(Live, "", "The user asked about shipping."))
}

func (s *StoredSessionRenderSuite) TestAReopenedLiveSessionKeepsAnExistingReviewSummary() {
	s.Equal("The caller asked about order 3825.", endedSessionSummary(Live, "The caller asked about order 3825.", "The user asked about shipping."))
}

func (s *StoredSessionRenderSuite) TestAnEndedSessionWithNeitherSummaryNorDescriptionHasNoSummary() {
	s.Empty(endedSessionSummary(Ended, "", ""))
}

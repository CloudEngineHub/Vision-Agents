package api

import (
	"fmt"
	"testing"

	"github.com/stretchr/testify/suite"

	"github.com/GetStream/Vision-Agents/acceleration/internal/api/refusal"
	"github.com/GetStream/Vision-Agents/acceleration/internal/conversation"
	"github.com/GetStream/Vision-Agents/acceleration/internal/policy"
)

// RefusalTextSuite tests the text that socketFailure gives a refusal.
type RefusalTextSuite struct {
	suite.Suite
}

func TestRefusalTextSuite(t *testing.T) {
	suite.Run(t, new(RefusalTextSuite))
}

// A refusal with headers is a refusal.MoneyAnswer, which embeds the APIError rather than being one. A match
// that misses it tells the caller only that something went wrong.
func (s *RefusalTextSuite) TestRefusalTextReturnsTheMessageOfARefusalWithHeaders() {
	s.Require().IsType(refusal.MoneyAnswer{}, refusedRequest(policy.ErrSpendCheckUnavailable))

	s.Equal("the router cannot check the spend now: try again later", socketFailure(policy.ErrSpendCheckUnavailable).Message)
}

// A match that finds only a type embedding an APIError would tell the caller only that something went wrong.
func (s *RefusalTextSuite) TestRefusalTextReturnsTheMessageOfAPlainRefusal() {
	s.Require().IsType(APIError{}, refusedRequest(policy.ErrNoCredits))

	s.Equal("the organization has no credit left", socketFailure(policy.ErrNoCredits).Message)
}

// A command with different content already uses the request_id of a socket send. The socket
// send gets the same error as an HTTP send.
func (s *RefusalTextSuite) TestATakenRequestIDIsAConflictOnTheSocket() {
	s.Equal(errRequestIDTaken, socketFailure(fmt.Errorf("agent: %w", conversation.ErrCommandConflict)))
}

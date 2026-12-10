package api

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"testing"

	"github.com/stretchr/testify/suite"

	"github.com/GetStream/Vision-Agents/acceleration/internal/api/apierr"
	"github.com/GetStream/Vision-Agents/acceleration/internal/api/refusal"
	"github.com/GetStream/Vision-Agents/acceleration/internal/api/reqctx"
	"github.com/GetStream/Vision-Agents/acceleration/internal/policy"
	"github.com/GetStream/Vision-Agents/acceleration/internal/session"
)

type RefusalDelegatesSuite struct {
	suite.Suite
}

func TestRefusalDelegatesSuite(t *testing.T) {
	suite.Run(t, new(RefusalDelegatesSuite))
}

// A delegate that drops its argument or calls another function would answer a refusal about money as something else.
func (s *RefusalDelegatesSuite) TestARefusalAboutMoneyIsAnsweredThroughTheDelegates() {
	answer, refused := moneyError(policy.ErrNoCredits)
	s.True(refused)
	s.Equal("insufficient_credits", answer.Code)
	s.Equal("the organization has no credit left", answer.Message)
	_, refused = moneyError(session.ErrInvalid)
	s.False(refused)

	s.True(moneyCode("spend_limit_reached"))
	s.False(moneyCode("not_configured"))
	s.Equal(http.Header{"Retry-After": {"5"}}, moneyHeaders(policy.ErrSpendCheckUnavailable))
	s.Nil(moneyHeaders(policy.ErrNoCredits))
}

// A delegate to another function would answer a mistake as a 500, or a 500 in the words of a failure.
func (s *RefusalDelegatesSuite) TestACallersMistakeIsAnsweredThroughTheDelegates() {
	failed := errors.New("dial tcp 10.0.0.7")

	s.Equal(apierr.InvalidRequest("session: invalid request"), refusedRequest(session.ErrInvalid))
	s.Same(failed, refusedRequest(failed))
	s.True(session.CallerMistake(session.ErrInvalid))
	s.False(session.CallerMistake(failed))
}

// A delegate that swaps the two sides would tell a device the app's connector bindings. A request with no
// side on its context is a device's.
func (s *RefusalDelegatesSuite) TestOnlyAServerSideCallerReadsWhatAConnectorRefused() {
	named := fmt.Errorf("binding crm: %w", session.ErrConnectorSetup)
	hidden := apierr.InvalidRequest("the setup of the agent does not allow this session: " +
		"create the session from your backend to see the reason")

	s.Equal(hidden, refusalFor(context.Background(), named))
	s.Equal(hidden, refusalFor(reqctx.WithServerSide(context.Background(), false), named))
	s.Same(named, refusalFor(reqctx.WithServerSide(context.Background(), true), named))
}

// Pointed at another value, a call with no agent call type would tell the operator to correct something else.
func (s *RefusalDelegatesSuite) TestTheAnswerForNoAgentCallTypeIsRefusals() {
	s.Equal(refusal.ErrNoAgentCallType, errNoAgentCallType)
}

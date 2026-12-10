package agentconfig

import (
	"errors"
	"fmt"
	"testing"

	"github.com/stretchr/testify/suite"

	"github.com/GetStream/Vision-Agents/acceleration/internal/api/apierr"
	"github.com/GetStream/Vision-Agents/acceleration/internal/api/userteams"
	"github.com/GetStream/Vision-Agents/acceleration/internal/store"
)

type ResolveSuite struct {
	suite.Suite
}

func TestResolveSuite(t *testing.T) {
	suite.Run(t, new(ResolveSuite))
}

// A config picked over the other would leave the caller wondering why the second name had no effect.
func (s *ResolveSuite) TestBothConfigIDAndAgentIsRefused() {
	id, name := "cfg_1", "docs"

	found, err := Resolve(s.T().Context(), new(store.Store), nil, "app", &id, &name)

	s.Equal(apierr.InvalidRequest("config_id and agent are both set: set only one of them"), err)
	s.Nil(found)
}

// A deployment with no database would panic on the config a caller names by id.
func (s *ResolveSuite) TestAConfigIDWithoutStoreIsRefusedAsNotConfigured() {
	id := "cfg_1"

	found, err := Resolve(s.T().Context(), nil, nil, "app", &id, nil)

	s.Equal(apierr.ErrNoConfigs, err)
	s.Nil(found)
}

// A deployment with no database would panic on the config a caller names by name.
func (s *ResolveSuite) TestAnAgentNameWithoutStoreIsRefusedAsNotConfigured() {
	name := "docs"

	found, err := Resolve(s.T().Context(), nil, nil, "app", nil, &name)

	s.Equal(apierr.ErrNoConfigs, err)
	s.Nil(found)
}

// A request that names no agent would be refused on a deployment with no database, and would cost a read of the
// caller's teams on every other one. Neither of the two can be read here: both are nil.
func (s *ResolveSuite) TestNoConfigIDAndNoAgentAnswersNothingWithoutReadingStoreOrTeams() {
	found, err := Resolve(s.T().Context(), nil, nil, "app", nil, nil)

	s.NoError(err)
	s.Nil(found)
}

// A client that sends an empty string means no agent, as one that leaves the field out does.
func (s *ResolveSuite) TestAnEmptyConfigIDAndAgentAnswerNothingWithoutReadingStoreOrTeams() {
	empty := ""

	found, err := Resolve(s.T().Context(), nil, nil, "app", &empty, &empty)

	s.NoError(err)
	s.Nil(found)
}

// A resolver that reads no teams would open every team's agents to a user if it were passed over. The store holds no
// repositories, so reading a config first would panic here.
func (s *ResolveSuite) TestAUserWhoseTeamsCannotBeReadIsRefusedBeforeAnyConfigIsRead() {
	id, name := "cfg_1", "docs"

	found, err := Resolve(s.T().Context(), new(store.Store), nil, "app", &id, nil)
	s.Equal(apierr.ErrTeamsUnreadable, err)
	s.Nil(found)

	found, err = Resolve(s.T().Context(), new(store.Store), nil, "app", nil, &name)
	s.Equal(apierr.ErrTeamsUnreadable, err)
	s.Nil(found)
}

// Unreadable teams given back as they are would reach the caller as a 500.
func (s *ResolveSuite) TestTeamsThatCouldNotBeReadAreAnsweredAsUnreadable() {
	_, err := TeamsAnswer(userteams.Scope{}, fmt.Errorf("outer: %w", userteams.ErrUnreadable))

	s.Equal(apierr.ErrTeamsUnreadable, err)
}

// A failed query is a fault of the router. Answered as unreadable teams, it would be blamed on Stream.
func (s *ResolveSuite) TestAnyOtherFailureToReadTeamsGoesOnUnchanged() {
	failed := errors.New("dial tcp 10.0.0.7")

	_, err := TeamsAnswer(userteams.Scope{}, failed)

	s.Same(failed, err)
}

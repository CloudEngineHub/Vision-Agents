package validation_test

import (
	"testing"

	"github.com/stretchr/testify/suite"

	"github.com/GetStream/Vision-Agents/acceleration/internal/api/validation"
	"github.com/GetStream/Vision-Agents/acceleration/internal/api/validation/field"
)

type UserIDSuite struct {
	suite.Suite
}

func TestUserIDSuite(t *testing.T) {
	suite.Run(t, new(UserIDSuite))
}

func (s *UserIDSuite) TestAnIDStartingWithAnExclamationMarkIsReserved() {
	s.True(validation.ReservedUserID("!anon"))
	s.True(validation.ReservedUserID("!"))
}

// Spaces around an id do not make it another id, so " !anon" is still reserved.
func (s *UserIDSuite) TestAReservedIDIsFoundThroughTheSpacesAroundIt() {
	s.True(validation.ReservedUserID(" !anon"))
	s.True(validation.ReservedUserID("\t!anon \n"))
}

func (s *UserIDSuite) TestAnOrdinaryOrEmptyIDIsNotReserved() {
	for _, id := range []string{"", "   ", "alice", "anon!", "a!ice", "@alice"} {
		s.False(validation.ReservedUserID(id), id)
	}
}

func (s *UserIDSuite) TestAReservedIDIsRefusedInTheFieldThatNamesIt() {
	s.Equal(&field.Error{
		Field:   "memory.user_id",
		Message: `must not start with "!"`,
		Value:   " !anon",
	}, validation.UserID("memory.user_id", " !anon"))
}

func (s *UserIDSuite) TestAnOrdinaryIDIsNotRefused() {
	s.Nil(validation.UserID("user_id", "alice"))
	s.Nil(validation.UserID("user_id", ""))
}

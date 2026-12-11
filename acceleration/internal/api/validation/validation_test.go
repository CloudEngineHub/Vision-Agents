package validation_test

import (
	"strings"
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

type RequestIDSuite struct {
	suite.Suite
}

func TestRequestIDSuite(t *testing.T) {
	suite.Run(t, new(RequestIDSuite))
}

func (s *RequestIDSuite) TestAnEmptyOrWithinLimitIDIsAccepted() {
	s.Nil(validation.RequestID("agent_id", ""))
	s.Nil(validation.RequestID("agent_id", "support-1"))
	s.Nil(validation.RequestID("call.id", strings.Repeat("a", validation.MaxIDBytes)))
}

func (s *RequestIDSuite) TestAnOverlongIDIsRefusedInTheFieldThatNamesIt() {
	s.Equal(&field.Error{
		Field:   "agent_id",
		Message: "must have 255 bytes or fewer",
	}, validation.RequestID("agent_id", strings.Repeat("a", validation.MaxIDBytes+1)))
}

func (s *RequestIDSuite) TestAnIDWithANULCharacterIsRefusedInTheFieldThatNamesIt() {
	s.Equal(&field.Error{
		Field:   "call.id",
		Message: "cannot contain a NUL character",
	}, validation.RequestID("call.id", "call\x001"))
}

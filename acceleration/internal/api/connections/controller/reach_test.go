package controller

import (
	"testing"

	"github.com/stretchr/testify/suite"

	"github.com/GetStream/Vision-Agents/acceleration/internal/api/apierr"
	"github.com/GetStream/Vision-Agents/acceleration/internal/api/connections/payload"
	"github.com/GetStream/Vision-Agents/acceleration/internal/api/deps"
	"github.com/GetStream/Vision-Agents/acceleration/internal/api/reqctx"
	"github.com/GetStream/Vision-Agents/acceleration/internal/routing"
	"github.com/GetStream/Vision-Agents/acceleration/internal/store"
)

type ReachSuite struct {
	suite.Suite
}

func TestReachSuite(t *testing.T) {
	suite.Run(t, new(ReachSuite))
}

func backend(actingFor string) reqctx.Identity {
	return reqctx.Identity{AppID: "app", ServerSide: true, Caller: routing.Caller{UserID: actingFor}}
}

func device(userID string) reqctx.Identity {
	return reqctx.Identity{AppID: "app", Caller: routing.Caller{UserID: userID}}
}

func owned(ownerType, ownerID string) store.ConnectorConnection {
	return store.ConnectorConnection{OwnerType: ownerType, OwnerID: ownerID}
}

// It catches a device that reaches an app's connection when the route's own server-side gate is gone.
func (s *ReachSuite) TestAnAppConnectionIsReachedByTheBackendAndNotByADevice() {
	connection := owned(store.OwnerApp, "")

	s.True(mayReach(backend(""), connection))
	s.True(mayReach(backend("jane"), connection))
	s.False(mayReach(device(""), connection))
	s.False(mayReach(device("jane"), connection))
}

func (s *ReachSuite) TestAUsersConnectionIsReachedByTheBackendActingForTheOwner() {
	s.True(mayReach(backend("jane"), owned(store.OwnerUser, "jane")))
}

// It catches the owner's own device reaching the connection, which the server-side rule keeps out.
func (s *ReachSuite) TestAUsersConnectionIsNotReachedByTheOwnersDevice() {
	s.False(mayReach(device("jane"), owned(store.OwnerUser, "jane")))
}

func (s *ReachSuite) TestAUsersConnectionIsNotReachedByTheBackendActingForAnotherUser() {
	s.False(mayReach(backend("joe"), owned(store.OwnerUser, "jane")))
}

func (s *ReachSuite) TestAUsersConnectionIsNotReachedByTheBackendActingForNobody() {
	s.False(mayReach(backend(""), owned(store.OwnerUser, "jane")))
}

// It catches a connection with no owner id reached by a caller with no user, since "" equals "".
func (s *ReachSuite) TestAUsersConnectionWithNoOwnerIsNotReachedByTheBackendActingForNobody() {
	s.False(mayReach(backend(""), owned(store.OwnerUser, "")))
}

func (s *ReachSuite) TestAConnectionOfAnotherOwnerTypeIsNotReached() {
	s.False(mayReach(backend("jane"), owned("team", "jane")))
}

func (s *ReachSuite) TestADeploymentWithoutADatabaseHasNoConnections() {
	_, err := ReachableConnection(s.T().Context(), nil, backend(""), "any")

	s.Equal(apierr.ErrNoConnections, err)
}

// It catches a handler that goes on without a caller: the request has no customer to scope the read to.
func (s *ReachSuite) TestASetOfTakeToolEditsWithoutACustomerIsRefused() {
	_, err := SetConnectionTakeToolEdits{Deps: deps.Container{}}.Handle(s.T().Context(),
		&payload.SetConnectionTakeToolEditsInput{ID: "any"})

	s.Equal(apierr.ErrMissingCustomer, err)
}

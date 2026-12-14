//go:build integration

package api

import (
	"context"
	"encoding/json"
	"net/http"

	"github.com/GetStream/Vision-Agents/acceleration/internal/connectors/core"
	"github.com/GetStream/Vision-Agents/acceleration/internal/connectors/schemes/bearer"
	"github.com/GetStream/Vision-Agents/acceleration/internal/store"
)

// A direct call follows the connector's owners, as a token export and a consent do.

// An app connection made before its connector took only user connections sends no call.
func (s *ConnectionProxySuite) TestADirectCallOfAnAppConnectionTheConnectorNoLongerTakesIsRefusedAndNotSent() {
	connector := s.connector("")
	id := s.connected(connector, bearer.Name)
	s.reviseOwners(connector, store.OwnerUser)
	before := s.hits.Load()

	status, failure := s.refusedCall(s.serverClient, id)

	s.Equal(http.StatusConflict, status)
	s.Equal(ownerConflict(connector, store.OwnerUser), failure)
	s.Equal(before, s.hits.Load())
	s.Empty(s.proxyCalls(id))
}

// A user's connection to a connector that now takes only app connections sends no call either,
// even for a backend acting for that user.
func (s *ConnectionProxySuite) TestADirectCallOfAUserConnectionTheConnectorNoLongerTakesIsRefusedAndNotSent() {
	owner := s.data.createUser()
	connector := s.connector("")
	id := s.connectedFor(owner, connector)
	s.reviseOwners(connector, store.OwnerApp)
	before := s.hits.Load()

	status, failure := s.refusedCall(s.serverClient.actingFor(owner), id)

	s.Equal(http.StatusConflict, status)
	s.Equal(ownerConflict(connector, store.OwnerApp), failure)
	s.Equal(before, s.hits.Load())
}

// The control: a later revision that still takes the app leaves the call as it was.
func (s *ConnectionProxySuite) TestADirectCallOfAnAppConnectionTheConnectorStillTakesIsSent() {
	connector := s.connector("")
	id := s.connected(connector, bearer.Name)
	s.reviseOwners(connector, store.OwnerApp)
	before := s.hits.Load()

	s.Equal(http.StatusOK, s.serverClient.do(http.MethodGet, proxy(id, "ping"), nil, nil))
	s.Equal(before+1, s.hits.Load())
}

// A connection the connector no longer takes is refused for its owner first, even when its
// revision has no api_base for a direct call.
func (s *ConnectionProxySuite) TestADirectCallOfAConnectionTheConnectorNoLongerTakesIsRefusedForItsOwnerBeforeItsMissingEndpoint() {
	connector := s.connectorWithout()
	id := s.connected(connector, bearer.Name)
	s.reviseOwners(connector, store.OwnerUser)

	status, failure := s.refusedCall(s.serverClient, id)

	s.Equal(http.StatusConflict, status)
	s.Equal(ownerConflict(connector, store.OwnerUser), failure)
}

// A call whose connector cannot be read for the owner check sends nothing and says only that
// something went wrong.
func (s *ConnectionProxySuite) TestADirectCallWhoseOwnerCheckCannotReadTheConnectorIsNotSent() {
	id := s.connected(s.connector(""), bearer.Name)
	before := s.hits.Load()
	// The handler reads the connection's own revision first and the latest revision second.
	s.failQueriesAfter(definitionsTable, 1, 1)

	status, failure := s.refusedCall(s.serverClient, id)

	s.Equal(http.StatusInternalServerError, status)
	s.Equal(internalFailure, failure)
	s.Equal(before, s.hits.Load())
}

// reviseOwners stores revision 2 of connector, as connector made it, taking only owner.
func (s *ConnectionProxySuite) reviseOwners(connector, owner string) {
	manifest, err := core.ParseManifest([]byte("id: " + connector + "\nrevision: 2\nname: Proxy\nendpoints:\n  api_base: " +
		s.echo.URL + "/base\nschemes: [bearer, api_key]\nowners: [" + owner + "]\n"))
	s.Require().NoError(err)
	_, err = s.store.ConnectorDefinitions.Revise(context.Background(), s.customerID(), manifest)
	s.Require().NoError(err)
}

// refusedCall makes a direct call of the connection with ID id as the client as, and returns the
// status and the error.
func (s *ConnectionProxySuite) refusedCall(as *testClient, id string) (int, ErrorDetail) {
	status, payload := as.call(http.MethodGet, proxy(id, "ping"), nil)
	var answered ErrorResponse
	s.Require().NoError(json.Unmarshal(payload, &answered), string(payload))
	return status, answered.Error
}

// A call refused for its owner is not sent, so it spends none of the connector's cap.
func (s *ConnectionProxySuite) TestADirectCallOfAConnectionTheConnectorNoLongerTakesIsNotCounted() {
	owner := s.data.createUser()
	connector := s.connector("")
	refused := s.connected(connector, bearer.Name)
	allowed := s.connectedFor(owner, connector)
	s.reviseOwners(connector, store.OwnerUser)
	awayFromAMinuteBoundary()
	for range s.proxyCallsPerMinute {
		status, _ := s.refusedCall(s.serverClient, refused)
		s.Require().Equal(http.StatusConflict, status)
	}

	status, _ := s.send(s.serverClient.actingFor(owner), http.MethodGet, proxy(allowed, "ping"), "", nil)

	s.Equal(http.StatusOK, status)
}

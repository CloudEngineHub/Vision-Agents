//go:build integration

package api

import (
	"context"
	"encoding/json"
	"net/http"
	"strings"

	"github.com/GetStream/Vision-Agents/acceleration/internal/connectors/core"
	"github.com/GetStream/Vision-Agents/acceleration/internal/connectors/fakeprovider"
	"github.com/GetStream/Vision-Agents/acceleration/internal/connectors/schemes/bearer"
	"github.com/GetStream/Vision-Agents/acceleration/internal/connectors/schemes/oauth2code"
	"github.com/GetStream/Vision-Agents/acceleration/internal/store"
)

// latestDefinitionQuery matches only reads of a connector's latest definition. latestReadsBeforePut
// counts those reads that a token put's request makes before the put's own read.
const (
	latestDefinitionQuery = "ORDER BY \"revision\" DESC"
	latestReadsBeforePut  = 1
)

// A validate follows the connector's owners, as a token export and a consent do.

// An app connection made before its connector took only user connections is not validated, so
// the provider is not asked.
func (s *ConnectionToolsSuite) TestAValidateOfAnAppConnectionTheConnectorNoLongerTakesIsRefusedAndAsksNothing() {
	connector := s.connector(bearer.Name, "")
	id := s.connectionTo(connector)
	s.Require().Equal(http.StatusOK, s.serverClient.do(http.MethodPut, "/v1/agents/connections/"+id+"/credentials", s.bearerToken(1, s.token), nil))
	s.reviseOwners(connector, store.OwnerUser)
	hits := s.provider.Hits(fakeprovider.PathMCP)

	status, failure := s.refusedValidate(s.serverClient, id)

	s.Equal(http.StatusConflict, status)
	s.Equal(ownerConflict(connector, store.OwnerUser), failure)
	s.Equal(hits, s.provider.Hits(fakeprovider.PathMCP))
	s.Nil(s.get(id).LastValidation)
}

// A user's connection to a connector that now takes only app connections is not validated either,
// even for a backend acting for that user.
func (s *ConnectionToolsSuite) TestAValidateOfAUserConnectionTheConnectorNoLongerTakesIsRefusedAndAsksNothing() {
	alice := s.data.createUser()
	asAlice := s.serverClient.actingFor(alice)
	connector := s.connector(bearer.Name, "")
	var created Connection
	s.Require().Equal(http.StatusCreated, asAlice.do(http.MethodPost, "/v1/agents/connections", userOwned(connector, alice), &created))
	s.Require().Equal(http.StatusOK, asAlice.do(http.MethodPut, "/v1/agents/connections/"+created.ID+"/credentials", s.bearerToken(1, s.token), nil))
	s.reviseOwners(connector, store.OwnerApp)
	hits := s.provider.Hits(fakeprovider.PathMCP)

	status, failure := s.refusedValidate(asAlice, created.ID)

	s.Equal(http.StatusConflict, status)
	s.Equal(ownerConflict(connector, store.OwnerApp), failure)
	s.Equal(hits, s.provider.Hits(fakeprovider.PathMCP))
}

// The control: a later revision that still takes the app validates the connection as before.
func (s *ConnectionToolsSuite) TestAValidateOfAnAppConnectionTheConnectorStillTakesListsItsTools() {
	connector := s.connector(bearer.Name, "")
	id := s.connectionTo(connector)
	s.Require().Equal(http.StatusOK, s.serverClient.do(http.MethodPut, "/v1/agents/connections/"+id+"/credentials", s.bearerToken(1, s.token), nil))
	s.reviseOwners(connector, store.OwnerApp)

	s.Equal(validationConnected, string(s.validate(id).Status))
	s.Equal([]string{"echo", "fail"}, s.toolNames(id))
}

// A validate whose connector cannot be read for the owner check says only that something went
// wrong, and the provider is not asked.
func (s *ConnectionToolsSuite) TestAValidateWhoseOwnerCheckCannotReadTheConnectorAsksNothing() {
	id := s.connected(bearer.Name)
	hits := s.provider.Hits(fakeprovider.PathMCP)
	s.failFirstQueries(definitionsTable, 1)

	status, failure := s.refusedValidate(s.serverClient, id)

	s.Equal(http.StatusInternalServerError, status)
	s.Equal(internalFailure, failure)
	s.Equal(hits, s.provider.Hits(fakeprovider.PathMCP))
}

// A validate of a connection whose internal connector the app no longer sees answers as it did
// before the owner rule: the credential cannot be read, so the validate failed.
func (s *ConnectionToolsSuite) TestAValidateOfAConnectionToAConnectorTheAppNoLongerSeesFailsAsBefore() {
	s.useApp(s.data.createAppAdmitting(store.AppSettings{InternalConnectors: new(true)}))
	id := s.connectionTo(s.internalConnector())
	s.Require().Equal(http.StatusOK, s.serverClient.do(http.MethodPut, "/v1/agents/connections/"+id+"/credentials", s.bearerToken(1, s.token), nil))
	s.dropInternalConnectors()

	validation := s.validate(id)

	s.Equal(validationFailed, string(validation.Status))
	s.Equal("the router cannot validate the connection because of an internal error: try again later", validation.Error)
}

// A token saved for a connection whose internal connector the app no longer sees answers as it did
// before the owner rule: a 500, and the saved token stays as it was.
func (s *ConnectionToolsSuite) TestANewTokenForAConnectionToAConnectorTheAppNoLongerSeesAnswersAsBefore() {
	s.useApp(s.data.createAppAdmitting(store.AppSettings{InternalConnectors: new(true)}))
	id := s.connectionTo(s.internalConnector())
	s.Require().Equal(http.StatusOK, s.serverClient.do(http.MethodPut, "/v1/agents/connections/"+id+"/credentials", s.bearerToken(1, s.token), nil))
	s.dropInternalConnectors()

	stored := s.stored(id)

	status, payload := s.serverClient.call(http.MethodPut, "/v1/agents/connections/"+id+"/credentials", s.bearerToken(2, s.token))

	s.Equal(http.StatusInternalServerError, status, string(payload))
	var answered ErrorResponse
	s.Require().NoError(json.Unmarshal(payload, &answered), string(payload))
	s.Equal(internalFailure, answered.Error)
	after := s.stored(id)
	s.Equal(stored.Revision, after.Revision)
	s.Equal(stored.DefinitionRevision, after.DefinitionRevision)
	s.Equal(stored.Status, after.Status)
}

// A token saved again reads the connector's latest definition once, for the owner rule and for
// the revision it moves to, so a revision stored between two reads cannot split them.
func (s *ConnectionToolsSuite) TestANewTokenForAConnectionToAConnectorThatTakesItsOwnerReadsTheConnectorOnce() {
	connector := s.builtin(bearer.Name, 1, "")
	id := s.connectionTo(connector)
	s.Require().Equal(http.StatusOK, s.serverClient.do(http.MethodPut, "/v1/agents/connections/"+id+"/credentials", s.bearerToken(1, s.token), nil))
	s.builtin(bearer.Name, 2, "owners: [app]\n")
	revision := s.get(id).Revision
	s.failQueriesAfter(latestDefinitionQuery, latestReadsBeforePut, 1)

	status, payload := s.serverClient.call(http.MethodPut, "/v1/agents/connections/"+id+"/credentials", s.bearerToken(revision, s.token))

	s.Equal(http.StatusOK, status, string(payload))
	s.Equal(2, s.stored(id).DefinitionRevision)
}

// A token put whose stale revision and whose unreadable connector both apply answers the stale
// revision: it is checked before the store is read.
func (s *ConnectionToolsSuite) TestANewTokenForAConnectionToAConnectorThatCannotBeReadAnswersAStaleRevisionFirst() {
	connector := s.builtin(bearer.Name, 1, "")
	id := s.connectionTo(connector)
	revision := s.get(id).Revision
	s.failFirstQueries(latestDefinitionQuery, 1)

	status, message := s.serverClient.failure(http.MethodPut, "/v1/agents/connections/"+id+"/credentials", s.bearerToken(revision+1, s.token))

	s.Equal(http.StatusConflict, status)
	s.Equal("the revision of the connection is different from expected_revision: read the connection again", message)
}

// A token put for a scheme the deployment does not have is refused for the scheme, as on main,
// even when the connector no longer takes the connection's owner.
func (s *ConnectionToolsSuite) TestANewTokenForAConnectionWhoseSchemeIsNotAvailableIsRefusedForItsSchemeWhateverItsOwner() {
	connector := s.builtin(bearer.Name, 1, "")
	id := s.connectionTo(connector)
	s.builtin(bearer.Name, 2, "owners: [user]\n")
	s.withoutScheme(bearer.Name)

	status, failure := s.refusedPut(id)

	s.Equal(http.StatusBadRequest, status)
	s.Equal(schemeUnavailable(bearer.Name), failure)
}

// A token put for a scheme the deployment does not have is refused for the scheme, as on main,
// even when the app no longer sees the connector.
func (s *ConnectionToolsSuite) TestANewTokenForAConnectionWhoseSchemeIsNotAvailableIsRefusedForItsSchemeWhenTheAppNoLongerSeesTheConnector() {
	s.useApp(s.data.createAppAdmitting(store.AppSettings{InternalConnectors: new(true)}))
	id := s.connectionTo(s.internalConnector())
	s.dropInternalConnectors()
	s.withoutScheme(bearer.Name)

	status, failure := s.refusedPut(id)

	s.Equal(http.StatusBadRequest, status)
	s.Equal(schemeUnavailable(bearer.Name), failure)
}

// schemeUnavailable is the answer to a token put whose scheme the deployment does not have.
func schemeUnavailable(scheme string) ErrorDetail {
	return ErrorDetail{Type: ErrorTypeInvalidRequest, Code: "invalid_request", DocURL: "https://getstream.io/agents/docs/api/errors/#invalid_request",
		Message: `the auth_scheme "` + scheme + `" of the connection is not available on this deployment`}
}

// withoutScheme takes the scheme name off the deployment until the test ends.
func (s *ConnectionToolsSuite) withoutScheme(name string) {
	scheme := s.connectors.Schemes[name]
	delete(s.connectors.Schemes, name)
	s.T().Cleanup(func() { s.connectors.Schemes[name] = scheme })
}

// refusedPut puts a new token for the connection with ID id at its current revision, and returns
// the status and the error.
func (s *ConnectionToolsSuite) refusedPut(id string) (int, ErrorDetail) {
	status, payload := s.serverClient.call(http.MethodPut, "/v1/agents/connections/"+id+"/credentials",
		s.bearerToken(s.get(id).Revision, s.token))
	var answered ErrorResponse
	s.Require().NoError(json.Unmarshal(payload, &answered), string(payload))
	return status, answered.Error
}

// stored is the connection's row as the store holds it.
func (s *ConnectionToolsSuite) stored(id string) store.ConnectorConnection {
	connection, err := s.store.ConnectorConnections.Get(context.Background(), s.customerID(), id)
	s.Require().NoError(err)
	return connection
}

// A new token for a connection on a broken revision whose latest revision takes only another
// owner is refused for its owner, not for the broken revision.
func (s *ConnectionToolsSuite) TestANewTokenForAConnectionToAConnectorOnABrokenRevisionWhoseOwnerTheLatestDoesNotTakeIsRefusedForItsOwner() {
	connector := s.builtin(bearer.Name, 1, "")
	id := s.connectionTo(connector)
	s.Require().Equal(http.StatusOK, s.serverClient.do(http.MethodPut, "/v1/agents/connections/"+id+"/credentials", s.bearerToken(1, s.token), nil))
	s.builtin(oauth2code.Name, 2, brokenFirst+"owners: [user]\n")

	status, message := s.serverClient.failure(http.MethodPut, "/v1/agents/connections/"+id+"/credentials",
		s.bearerToken(s.get(id).Revision, s.token))

	s.Equal(http.StatusConflict, status)
	s.Equal(`the connector with ID "`+connector+`" takes only connections with owner.type "user": delete the connection and create one with owner.type "user"`, message)
}

// internalConnector stores a bearer connector of the app's own that only an internal app sees. It
// is the app's own, so no other test's app lists it.
func (s *ConnectionToolsSuite) internalConnector() string {
	id := "custom_tools" + strings.ReplaceAll(s.utils.uuid(), "-", "")
	manifest, err := core.ParseManifest([]byte(s.manifest(id, 1, bearer.Name, "") + "internal: true\n"))
	s.Require().NoError(err)
	_, err = s.store.ConnectorDefinitions.Revise(context.Background(), s.customerID(), manifest)
	s.Require().NoError(err)
	return id
}

// reviseOwners stores revision 2 of the app's own bearer connector, with no tool rules, and lets it
// take only owner.
func (s *ConnectionToolsSuite) reviseOwners(connector, owner string) {
	manifest, err := core.ParseManifest([]byte(s.manifest(connector, 2, bearer.Name, "") + "owners: [" + owner + "]\n"))
	s.Require().NoError(err)
	_, err = s.store.ConnectorDefinitions.Revise(context.Background(), s.customerID(), manifest)
	s.Require().NoError(err)
}

// refusedValidate validates the connection with ID id as the client as, and returns the status
// and the error.
func (s *ConnectionToolsSuite) refusedValidate(as *testClient, id string) (int, ErrorDetail) {
	status, payload := as.call(http.MethodPost, "/v1/agents/connections/"+id+"/validate", nil)
	var answered ErrorResponse
	s.Require().NoError(json.Unmarshal(payload, &answered), string(payload))
	return status, answered.Error
}

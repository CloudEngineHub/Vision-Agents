//go:build integration

package api

import (
	"context"
	"encoding/json"
	"errors"
	"io/fs"
	"net/http"
	"strings"

	"github.com/GetStream/Vision-Agents/acceleration/internal/connectors/fakeprovider"
	"github.com/GetStream/Vision-Agents/acceleration/internal/connectors/providers"
	"github.com/GetStream/Vision-Agents/acceleration/internal/connectors/schemes/bearer"
	"github.com/GetStream/Vision-Agents/acceleration/internal/connectors/schemes/oauth2code"
	"github.com/GetStream/Vision-Agents/acceleration/internal/errcode"
	"github.com/GetStream/Vision-Agents/acceleration/internal/session"
	"github.com/GetStream/Vision-Agents/acceleration/internal/store"
)

// A connector's manifest lists the owner types its connections may have. These tests read the
// answers of POST /connections, of the consents and of the catalog.

// definitionsTable is where connector definitions are stored, for a test that makes reading them fail.
const definitionsTable = "connector_definitions"

// internalLine marks a connector's manifest internal, so only an app with internal_connectors sees it.
const internalLine = "internal: true\n"

// ownerRefusal is the answer to a new connection whose owner type the connector does not take.
func ownerRefusal(connector, allowed string) ErrorDetail {
	return ErrorDetail{Type: ErrorTypeInvalidRequest, Code: codeValidationFailed, DocURL: "https://getstream.io/agents/docs/api/errors/#validation_failed",
		Message: `the connector with ID "` + connector + `" takes only connections with owner.type "` + allowed +
			`": set owner.type to "` + allowed + `"`,
		ExceptionFields: map[string]string{"owner.type": `the connector takes only connections with owner.type "` + allowed + `"`}}
}

// ownerConflict is the answer to a request for a stored connection whose owner type the connector
// no longer takes.
func ownerConflict(connector, allowed string) ErrorDetail {
	return ErrorDetail{Type: ErrorTypeConflict, Code: errcode.Conflict, DocURL: "https://getstream.io/agents/docs/api/errors/#conflict", Message: `the connector with ID "` + connector +
		`" takes only connections with owner.type "` + allowed + `": delete the connection and create one with owner.type "` + allowed + `"`}
}

// connectorNotFound is the answer to a request for a connector the app cannot see, as for one nobody defined.
func connectorNotFound(connector string) ErrorDetail {
	return ErrorDetail{Type: ErrorTypeNotFound, Code: errcode.NotFound, DocURL: "https://getstream.io/agents/docs/api/errors/#not_found",
		Message: `the connector with ID "` + connector + `" does not exist`}
}

// nobodysConnector is a new connector ID that nobody defined.
func (s *RouterSuite) nobodysConnector() string {
	return "custom_nobody_" + strings.ReplaceAll(s.utils.uuid(), "-", "")
}

// internalFailure is the answer to a request whose connector cannot be read.
var internalFailure = ErrorDetail{Type: ErrorTypeInternal, Code: "internal_error", DocURL: "https://getstream.io/agents/docs/api/errors/#internal_error",
	Message: "something went wrong"}

// dropInternalConnectors takes internal_connectors off the test's app, so it no longer sees an
// internal connector it has connections to.
func (s *RouterSuite) dropInternalConnectors() {
	_, err := s.store.GlobalDB().ExecContext(context.Background(),
		"UPDATE apps SET settings = settings - 'internal_connectors' WHERE id = ?", s.app.app.ID)
	s.Require().NoError(err)
}

// refused posts body to POST /v1/agents/connections as the client as, and returns the status and
// the error.
func (s *ConnectionsSuite) refused(as *testClient, body map[string]any) (int, ErrorDetail) {
	status, payload := as.call(http.MethodPost, "/v1/agents/connections", body)
	var answered ErrorResponse
	s.Require().NoError(json.Unmarshal(payload, &answered), string(payload))
	return status, answered.Error
}

// storedConnections counts the connections of the test's app, whatever their owner.
func (s *RouterSuite) storedConnections() int {
	var count int
	s.Require().NoError(s.store.GlobalDB().QueryRowContext(context.Background(),
		"SELECT count(*) FROM connector_connections WHERE customer_id = ?", s.customerID()).Scan(&count))
	return count
}

// A slack token is one person's, so an app connection would share it with every user of the app.
func (s *ConnectionsSuite) TestAnAppConnectionToSlackIsRefusedAndNothingIsStored() {
	status, failure := s.refused(s.serverClient, appOwned("slack"))

	s.Equal(http.StatusBadRequest, status)
	s.Equal(ownerRefusal("slack", "user"), failure)
	s.Zero(s.storedConnections())
}

// The control: a user connection to slack is made.
func (s *ConnectionsSuite) TestAUserConnectionToSlackIsMade() {
	as := s.serverClient.actingFor(s.client)

	created := s.create(as, userOwned("slack", s.client))

	s.Equal(ConnectionOwner{Type: store.OwnerUser, UserID: s.client.userID}, created.Owner)
	s.Equal("slack", created.ConnectorID)
	s.Equal(1, s.storedConnections())
}

// A channel delivers messages only to an app connection, so a user connection to telnyx would
// never get one.
func (s *ConnectionsSuite) TestAUserConnectionToTelnyxIsRefusedAndNothingIsStored() {
	body := userOwned("telnyx", s.client)
	body["inputs"] = map[string]string{"phone_number": "+12025550100"}

	status, failure := s.refused(s.serverClient.actingFor(s.client), body)

	s.Equal(http.StatusBadRequest, status)
	s.Equal(ownerRefusal("telnyx", "app"), failure)
	s.Zero(s.storedConnections())
}

// The control: an app connection to telnyx is made.
func (s *ConnectionsSuite) TestAnAppConnectionToTelnyxIsMade() {
	created := s.create(s.serverClient, appOwned("telnyx", "phone_number", "+12025550100"))

	s.Equal(ConnectionOwner{Type: store.OwnerApp}, created.Owner)
	s.Equal("telnyx", created.ConnectorID)
	s.Equal(1, s.storedConnections())
}

// A connector whose manifest leaves owners out takes both, as every connector did before.
func (s *ConnectionsSuite) TestAConnectorWithoutOwnersTakesBothOwners() {
	app := s.create(s.serverClient, appOwned("github"))
	user := s.create(s.serverClient.actingFor(s.client), userOwned("github", s.client))

	s.Equal(ConnectionOwner{Type: store.OwnerApp}, app.Owner)
	s.Equal(ConnectionOwner{Type: store.OwnerUser, UserID: s.client.userID}, user.Owner)
	s.Equal(2, s.storedConnections())
}

// A user telnyx connection made before telnyx took only app connections gets no new token, since
// it would connect a line that never gets a message.
func (s *ConnectionsSuite) TestATokenForAUserConnectionToTelnyxIsRefused() {
	old := s.connectionMadeBefore("telnyx", 2, store.OwnerUser, bearer.Name)

	status, failure := s.putCredentials(old, s.newToken())

	s.Equal(http.StatusConflict, status)
	s.Equal(ownerConflict("telnyx", "app"), failure)
	s.unchanged(old)
}

// A stale write on a refused connection answers the stale revision, since that check comes first.
func (s *ConnectionsSuite) TestATokenForAUserConnectionToTelnyxWithAStaleRevisionAnswersTheStaleOne() {
	old := s.connectionMadeBefore("telnyx", 2, store.OwnerUser, bearer.Name)

	status, payload := s.serverClient.actingFor(s.client).call(http.MethodPut, "/v1/agents/connections/"+old.ID+"/credentials",
		map[string]any{"expected_revision": old.Revision + 1, "values": s.newToken()})

	s.Equal(http.StatusConflict, status, string(payload))
	s.Contains(string(payload), "the revision of the connection is different from expected_revision")
	s.unchanged(old)
}

// A refused token put logs why in its access line, as a refused consent does.
func (s *ConnectionsSuite) TestATokenForAUserConnectionToTelnyxLogsWhyItIsRefused() {
	old := s.connectionMadeBefore("telnyx", 2, store.OwnerUser, bearer.Name)
	id := s.utils.uuid()

	status, payload := s.serverClient.actingFor(s.client).with(RequestIDHeader, id).call(http.MethodPut,
		"/v1/agents/connections/"+old.ID+"/credentials", map[string]any{"expected_revision": old.Revision, "values": s.newToken()})

	s.Require().Equal(http.StatusConflict, status, string(payload))
	s.Contains(s.logged.accessLine(s.T(), id), ` error="the connector no longer takes a connection of this owner type" `)
}

// An imported grant on an app slack connection is refused, as a consent on it is.
func (s *ConnectionsSuite) TestAGrantImportedForAnAppConnectionToSlackIsRefused() {
	old := s.connectionMadeBefore("slack", 10, store.OwnerApp, oauth2code.Name)

	status, failure := s.putCredentials(old, map[string]string{oauth2code.SuppliedAccessToken: "xoxp-" + s.utils.uuid()})

	s.Equal(http.StatusConflict, status)
	s.Equal(ownerConflict("slack", "user"), failure)
	s.unchanged(old)
}

// A token put whose connector cannot be read stores nothing and says only that something went wrong.
func (s *ConnectionsSuite) TestATokenPutWhoseConnectorCannotBeReadStoresNothing() {
	old := s.connectionMadeBefore("telnyx", 2, store.OwnerApp, bearer.Name)
	s.failFirstQueries(definitionsTable, 1)

	status, failure := s.putCredentials(old, s.newToken())

	s.Equal(http.StatusInternalServerError, status)
	s.Equal("internal_error", failure.Code)
	s.unchanged(old)
}

// newToken is a bearer token for a credentials put.
func (s *ConnectionsSuite) newToken() map[string]string {
	return map[string]string{bearer.SuppliedToken: "tok-" + s.utils.uuid()}
}

// connectionMadeBefore stores a connection pinned to revision, which is the shipped connector file
// without its owners line. That is how a connection made before the connector set owners looks.
func (s *ConnectionsSuite) connectionMadeBefore(connector string, revision int, owner, scheme string) store.ConnectorConnection {
	shipped, err := fs.ReadFile(providers.FS, connector+".yaml")
	s.Require().NoError(err)
	seedBuiltInAs(s.T(), s.store, withoutOwners(s.T(), string(shipped)), connector, revision, "")
	old := store.ConnectorConnection{CustomerID: s.customerID(), ConnectorID: connector, DefinitionRevision: revision,
		OwnerType: owner, AuthScheme: scheme}
	if owner == store.OwnerUser {
		old.OwnerID = s.client.userID
	}
	if connector == "telnyx" {
		old.Inputs = map[string]string{"phone_number": "+12025550100"}
	}
	s.Require().NoError(s.store.ConnectorConnections.Insert(context.Background(), s.connectors, &old))
	return old
}

// putCredentials puts values as the credentials of connection, as the backend acting for its owner.
func (s *ConnectionsSuite) putCredentials(connection store.ConnectorConnection, values map[string]string) (int, ErrorDetail) {
	as := s.serverClient
	if connection.OwnerType == store.OwnerUser {
		as = as.actingFor(s.client)
	}
	status, payload := as.call(http.MethodPut, "/v1/agents/connections/"+connection.ID+"/credentials",
		map[string]any{"expected_revision": connection.Revision, "values": values})
	var answered ErrorResponse
	s.Require().NoError(json.Unmarshal(payload, &answered), string(payload))
	return status, answered.Error
}

// unchanged checks that connection is still pending, with no credentials, on the revision it had.
func (s *ConnectionsSuite) unchanged(connection store.ConnectorConnection) {
	kept, err := s.store.ConnectorConnections.Get(context.Background(), s.customerID(), connection.ID)
	s.Require().NoError(err)
	s.Equal(store.ConnectionPending, kept.Status)
	s.Empty(kept.CredentialsSealed)
	s.Equal(connection.DefinitionRevision, kept.DefinitionRevision)
}

// A consent from the chat makes a user connection, which slack_bot does not take, so it is refused
// before any consent starts. Defect caught: an authorize URL for a bot that never answers.
func (s *AuthorizationsSuite) TestAChatConsentForAConnectorThatTakesOnlyAppConnectionsIsRefused() {
	s.Require().NoError(s.store.ConnectorDefinitions.Seed(context.Background(), providers.FS))
	s.putClient("slack_bot", s.provider.ClientSecret)
	request := session.ConsentRequest{CustomerID: s.customerID(), ConnectorID: "slack_bot", UserID: s.client.userID}

	_, err := ConnectorConsents(s.store, s.connectors, s.sealer, nil, s.publicURL)(context.Background(), request)

	refusal, ok := errors.AsType[APIError](err)
	s.Require().True(ok, "%v", err)
	s.Equal(ErrorDetail{Type: ErrorTypeInvalidRequest, Code: codeValidationFailed,
		Message:         `the connector with ID "slack_bot" takes only connections with owner.type "app"`,
		ExceptionFields: map[string]string{"owner.type": `the connector takes only connections with owner.type "app"`}},
		ErrorDetail{Type: refusal.Type, Code: refusal.Code, Message: refusal.Message, ExceptionFields: refusal.ExceptionFields()})
	s.Zero(s.storedConnections())
	s.Zero(s.attempts())
}

// A consent on a connection whose connector the app cannot see answers 404, as for an unknown
// connector. No attempt is stored.
func (s *AuthorizationsSuite) TestAConsentOnAConnectionToAConnectorTheAppNoLongerSeesIsNotFound() {
	s.useApp(s.data.createAppAdmitting(store.AppSettings{InternalConnectors: new(true)}))
	connector := s.withFakeClient(s.connectorRegistering("customer", internalLine))
	var created Connection
	s.Require().Equal(http.StatusCreated, s.serverClient.do(http.MethodPost, "/v1/agents/connections", appOwned(connector), &created))
	s.dropInternalConnectors()

	status, failure := s.serverClient.failureDetail(http.MethodPost, "/v1/agents/connections/"+created.ID+"/authorizations", nil)

	s.Equal(http.StatusNotFound, status)
	s.Equal(connectorNotFound(connector), failure)
	s.Zero(s.attempts())
}

// The control: when the store fails to read the connector, the consent still answers 500.
func (s *AuthorizationsSuite) TestAConsentWhoseConnectorCannotBeReadAnswersInternalError() {
	connector := s.withFakeClient(s.connectorRegistering("customer", ""))
	var created Connection
	s.Require().Equal(http.StatusCreated, s.serverClient.do(http.MethodPost, "/v1/agents/connections", appOwned(connector), &created))
	s.failFirstQueries(definitionsTable, 1)

	status, failure := s.serverClient.failureDetail(http.MethodPost, "/v1/agents/connections/"+created.ID+"/authorizations", nil)

	s.Equal(http.StatusInternalServerError, status)
	s.Equal(internalFailure, failure)
	s.Zero(s.attempts())
}

// A user slack_bot connection made before slack_bot took only app connections gets no consent
// and stays as it was, for its owner to delete. It is pinned to a revision without owners.
func (s *AuthorizationsSuite) TestAConsentOnAUserConnectionToAConnectorThatTakesOnlyAppConnectionsIsRefused() {
	s.Require().NoError(s.store.ConnectorDefinitions.Seed(context.Background(), providers.FS))
	shipped, err := fs.ReadFile(providers.FS, "slack_bot.yaml")
	s.Require().NoError(err)
	seedBuiltInAs(s.T(), s.store, withoutOwners(s.T(), string(shipped)), "slack_bot", 6, "")
	s.putClient("slack_bot", s.provider.ClientSecret)
	old := store.ConnectorConnection{CustomerID: s.customerID(), ConnectorID: "slack_bot", DefinitionRevision: 6,
		OwnerType: store.OwnerUser, OwnerID: s.client.userID, AuthScheme: oauth2code.Name}
	s.Require().NoError(s.store.ConnectorConnections.Insert(context.Background(), s.connectors, &old))

	status, payload := s.serverClient.actingFor(s.client).call(http.MethodPost, "/v1/agents/connections/"+old.ID+"/authorizations", nil)

	s.Equal(http.StatusConflict, status, string(payload))
	var answered ErrorResponse
	s.Require().NoError(json.Unmarshal(payload, &answered), string(payload))
	s.Equal(ownerConflict("slack_bot", "app"), answered.Error)
	s.Zero(s.attempts())
	kept, err := s.store.ConnectorConnections.Get(context.Background(), s.customerID(), old.ID)
	s.Require().NoError(err)
	s.Equal(store.ConnectionPending, kept.Status)
	s.Equal(6, kept.DefinitionRevision)
}

// An app slack connection made before slack took only user connections gets no consent, since
// a new grant would share one person's Slack token with every user of the app again.
func (s *AuthorizationsSuite) TestAConsentOnAnAppConnectionToSlackIsRefused() {
	s.Require().NoError(s.store.ConnectorDefinitions.Seed(context.Background(), providers.FS))
	shipped, err := fs.ReadFile(providers.FS, "slack.yaml")
	s.Require().NoError(err)
	seedBuiltInAs(s.T(), s.store, withoutOwners(s.T(), string(shipped)), "slack", 10, "")
	s.putClient("slack", s.provider.ClientSecret)
	old := store.ConnectorConnection{CustomerID: s.customerID(), ConnectorID: "slack", DefinitionRevision: 10,
		OwnerType: store.OwnerApp, AuthScheme: oauth2code.Name}
	s.Require().NoError(s.store.ConnectorConnections.Insert(context.Background(), s.connectors, &old))

	status, payload := s.serverClient.call(http.MethodPost, "/v1/agents/connections/"+old.ID+"/authorizations", nil)

	s.Equal(http.StatusConflict, status, string(payload))
	var answered ErrorResponse
	s.Require().NoError(json.Unmarshal(payload, &answered), string(payload))
	s.Equal(ownerConflict("slack", "user"), answered.Error)
	s.Zero(s.attempts())
	kept, err := s.store.ConnectorConnections.Get(context.Background(), s.customerID(), old.ID)
	s.Require().NoError(err)
	s.Equal(store.ConnectionPending, kept.Status)
}

// A consent begun before its connector stopped taking the connection's owner type stores no
// grant when the person comes back, and the code is never exchanged.
func (s *AuthorizationsSuite) TestAConsentBegunBeforeTheConnectorStoppedTakingItsOwnerTypeEndsFailed() {
	connector, id := s.appConnectionToABuiltInAtFake()
	alice := s.browser()
	authorize := alice.handOff(s.start(id))
	s.builtinAtFake(connector, 2, "owners: [user]\n")
	exchanged := s.provider.Hits(fakeprovider.PathToken)

	landed := alice.finish(s.consent(authorize)).Header.Get("Location")

	s.Equal(s.landing(id, consentFailed), landed)
	s.Equal(exchanged, s.provider.Hits(fakeprovider.PathToken))
	s.assertNothingStored(id)
}

// The same for a user connection: a user slack_bot connection made before slack_bot took only app
// connections stores no grant either.
func (s *AuthorizationsSuite) TestAConsentBegunByAUserBeforeTheConnectorStoppedTakingUsersEndsFailed() {
	connector := "fake" + strings.ReplaceAll(s.utils.uuid(), "-", "")
	s.builtinAtFake(connector, 1, "")
	as := s.serverClient.actingFor(s.client)
	var created Connection
	s.Require().Equal(http.StatusCreated, as.do(http.MethodPost, "/v1/agents/connections", userOwned(connector, s.client), &created))
	var started Authorization
	s.Require().Equal(http.StatusCreated, as.do(http.MethodPost, "/v1/agents/connections/"+created.ID+"/authorizations", nil, &started))
	alice := s.browser()
	authorize := alice.handOff(started)
	s.builtinAtFake(connector, 2, "owners: [app]\n")
	exchanged := s.provider.Hits(fakeprovider.PathToken)

	landed := alice.finish(s.consent(authorize)).Header.Get("Location")

	s.Equal(s.landing(created.ID, consentFailed), landed)
	s.Equal(exchanged, s.provider.Hits(fakeprovider.PathToken))
	s.assertNothingStored(created.ID)
}

// The control: the same consent with no change to the connector connects.
func (s *AuthorizationsSuite) TestAConsentOnABuiltInThatTakesBothOwnersConnectsAnAppConnection() {
	_, id := s.appConnectionToABuiltInAtFake()

	s.connect(id)

	s.Equal(ConnectionStatus(store.ConnectionConnected), s.get(id).Status)
}

// A consent whose connector cannot be read when the person comes back stores no grant.
func (s *AuthorizationsSuite) TestAConsentWhoseConnectorCannotBeReadAtTheCallbackEndsFailed() {
	_, id := s.appConnectionToABuiltInAtFake()
	alice := s.browser()
	authorize := alice.handOff(s.start(id))
	s.failFirstQueries(definitionsTable, 1)

	landed := alice.finish(s.consent(authorize)).Header.Get("Location")

	s.Equal(s.landing(id, consentFailed), landed)
	s.assertNothingStored(id)
}

// appConnectionToABuiltInAtFake seeds a built-in at the fake whose manifest leaves owners out, and
// makes an app connection to it.
func (s *AuthorizationsSuite) appConnectionToABuiltInAtFake() (connector, id string) {
	connector = "fake" + strings.ReplaceAll(s.utils.uuid(), "-", "")
	s.builtinAtFake(connector, 1, "")
	var created Connection
	s.Require().Equal(http.StatusCreated, s.serverClient.do(http.MethodPost, "/v1/agents/connections", appOwned(connector), &created))
	return connector, created.ID
}

// attempts counts the consents started for the test's app.
func (s *AuthorizationsSuite) attempts() int {
	var count int
	s.Require().NoError(s.store.GlobalDB().QueryRowContext(context.Background(),
		"SELECT count(*) FROM connector_authorization_attempts WHERE customer_id = ?", s.customerID()).Scan(&count))
	return count
}

// The catalog shows the owner types of each connector, so a dashboard offers only those.
func (s *ConnectorsSuite) TestTheCatalogShowsTheOwnersEachConnectorTakes() {
	custom := s.create(s.customConnector(s.customID()))

	s.Equal([]ConnectionOwnerType{"user"}, s.get("slack").Owners)
	s.Equal([]ConnectionOwnerType{"app"}, s.get("telnyx").Owners)
	s.Equal([]ConnectionOwnerType{"app", "user"}, s.get("github").Owners)
	s.Equal([]ConnectionOwnerType{"app", "user"}, custom.Owners)
	s.Equal([]ConnectionOwnerType{"app", "user"}, s.get(custom.ID).Owners)
	listed := map[string][]ConnectionOwnerType{}
	for _, connector := range s.list("").Items {
		listed[connector.ID] = connector.Owners
	}
	s.Equal([]ConnectionOwnerType{"user"}, listed["slack"])
	s.Equal([]ConnectionOwnerType{"app", "user"}, listed[custom.ID])
}

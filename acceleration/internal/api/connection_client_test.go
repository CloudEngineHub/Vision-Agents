//go:build integration

package api

import (
	"context"
	"encoding/json"
	"net/http"
	"strings"
	"time"

	"github.com/GetStream/Vision-Agents/acceleration/internal/connectors/core"
	"github.com/GetStream/Vision-Agents/acceleration/internal/connectors/credentialstores/pgsealed"
	"github.com/GetStream/Vision-Agents/acceleration/internal/connectors/fakeprovider"
	"github.com/GetStream/Vision-Agents/acceleration/internal/connectors/schemes/bearer"
	"github.com/GetStream/Vision-Agents/acceleration/internal/errcode"
	"github.com/GetStream/Vision-Agents/acceleration/internal/store"
)

// clientWrite matches the SQL of a credentials write that also sets the grant's client.
// separateClientWrite matches the SQL of a write that sets only the client, after the credentials.
const (
	clientWrite         = `"client_registration" = `
	separateClientWrite = `SET client_registration =`
)

// failQueries fails every upcoming query whose SQL contains marker, as a database that drops the
// statement would, until the test ends.
func (s *AuthorizationsSuite) failQueries(marker string) {
	s.onQueryRead(marker, func(context.Context) context.Context {
		// The driver treats an expired context deadline as an expired socket deadline, so the statement does not run.
		failed, cancel := context.WithDeadline(context.Background(), time.Now().Add(-time.Second))
		cancel()
		return failed
	})
}

// ownSlackAtFake creates a Slack built-in connector on the fake provider and registers the app's own
// Slack app with the fake's client. It returns the connector name, the last segment of the Slack app's events URL
// and its signing secret.
func (s *AuthorizationsSuite) ownSlackAtFake() (connector, appID, signingSecret string) {
	s.provider.Use(fakeprovider.CommaScopes, fakeprovider.SlackUserToken)
	connector = s.slackBuiltInAtFake()
	appID, signingSecret = s.ownSlackAppOf(connector, s.provider.ClientID, s.provider.ClientSecret)
	return connector, appID, signingSecret
}

// assertEndedOnlyByTheAppsOwnEvents sends Slack's tokens_revoked for user in the fake's team twice.
// On Stream's route it must leave connection id connected. On the app's own route it must end the grant.
func (s *AuthorizationsSuite) assertEndedOnlyByTheAppsOwnEvents(connector, appID, signingSecret, id, user string) {
	status, answer, _ := s.post(connectorEventsPath+connector, s.signedWith(revocation(s.provider.TeamID, user), time.Now(), eventsSecret))
	s.Require().Equal(http.StatusOK, status, answer)
	s.Equal(ConnectionStatus(store.ConnectionConnected), s.get(id).Status, "Stream's Slack app did not issue the grant")

	status, answer, _ = s.post(eventsPath(connector, appID),
		s.signedWith(revocation(s.provider.TeamID, user), time.Now(), signingSecret))
	s.Require().Equal(http.StatusOK, status, answer)
	s.Equal(ConnectionStatus(store.ConnectionNeedsReauthorization), s.get(id).Status, "the app's own Slack app issued the grant")
}

// A consent through the app's own Slack app stores its client with its credentials. The events
// routes then treat the grant as the app's, even if a separate write of the client would fail.
func (s *AuthorizationsSuite) TestAConsentedSlackGrantOfTheAppsOwnClientIsEndedOnlyByThatAppsEvents() {
	connector, appID, signingSecret := s.ownSlackAtFake()
	user := s.provider.SwitchAccount()
	id := s.appConnection(connector)
	s.failQueries(separateClientWrite)

	s.connect(id)

	s.Equal(&ConnectionClient{Registration: ConnectorClientRegistrationMethod(core.ClientCustomer), ClientID: s.provider.ClientID},
		s.get(id).Client)
	s.assertEndedOnlyByTheAppsOwnEvents(connector, appID, signingSecret, id, user)
}

// A grant put with PUT .../credentials keeps the client it names with its credentials, as a
// consent does.
func (s *AuthorizationsSuite) TestAnImportedSlackGrantOfTheAppsOwnClientIsEndedOnlyByThatAppsEvents() {
	connector, appID, signingSecret := s.ownSlackAtFake()
	user := "U" + strings.ToUpper(strings.ReplaceAll(s.utils.uuid(), "-", ""))
	id := s.appConnection(connector)
	s.accountOf(id, user)
	s.failQueries(separateClientWrite)

	put := s.servePutFreshOAuthCredentials(context.Background(), id, 1, "search:read.public")

	s.Require().Equal(http.StatusOK, put.Code, put.Body.String())
	s.Equal(&ConnectionClient{Registration: ConnectorClientRegistrationMethod(core.ClientCustomer), ClientID: s.provider.ClientID},
		s.get(id).Client)
	s.assertEndedOnlyByTheAppsOwnEvents(connector, appID, signingSecret, id, user)
}

// accountOf gives the pending connection id the Slack account of user in the fake's team, as an
// earlier consent would have, with no credentials and no client.
func (s *AuthorizationsSuite) accountOf(id, user string) {
	credentials, err := pgsealed.New(s.store, s.sealer)
	s.Require().NoError(err)
	s.Require().NoError(credentials.Update(context.Background(), core.ConnectionRef{CustomerID: s.customerID(), ConnectionID: id},
		func(state *core.CredentialState, _ func() error) (bool, error) {
			state.AccountID = s.provider.TeamID + ":" + user
			state.Metadata = map[string]string{"team_id": s.provider.TeamID, "user_id": user}
			return true, nil
		}))
}

// If the credentials write of a consent fails, neither the credentials nor the client are stored.
// The browser lands on the same failure as for any failed write.
func (s *AuthorizationsSuite) TestAConsentWhoseWriteFailsStoresNeitherItsCredentialsNorItsClient() {
	connector, _, _ := s.ownSlackAtFake()
	id := s.appConnection(connector)
	b := s.browser()
	callback := s.consent(b.handOff(s.start(id)))
	s.failQueries(clientWrite)

	landed := b.finish(callback).Header.Get("Location")

	s.Equal(s.landing(id, consentFailed), landed)
	s.assertNoGrantOrClient(id)
}

// If the credentials write of a PUT .../credentials fails, neither the credentials nor the client
// are stored. The answer is the same as for any failed write.
func (s *AuthorizationsSuite) TestAnImportWhoseWriteFailsStoresNeitherItsCredentialsNorItsClient() {
	connector, _, _ := s.ownSlackAtFake()
	id := s.appConnection(connector)
	s.failQueries(clientWrite)

	put := s.servePutFreshOAuthCredentials(context.Background(), id, 1, "search:read.public")

	s.Equal(http.StatusInternalServerError, put.Code, put.Body.String())
	var answered ErrorResponse
	s.Require().NoError(json.Unmarshal(put.Body.Bytes(), &answered), put.Body.String())
	s.Equal(ErrorDetail{Type: ErrorTypeInternal, Code: errcode.InternalError, Message: "something went wrong",
		DocURL: "https://getstream.io/agents/docs/api/errors/#internal_error"}, answered.Error)
	s.assertNoGrantOrClient(id)
}

// assertNoGrantOrClient checks that connection id is still the pending connection that POST created,
// with no credentials and no client.
func (s *AuthorizationsSuite) assertNoGrantOrClient(id string) {
	s.onQueryRead("", nil)
	s.assertNothingStored(id)
	connection, err := s.store.ConnectorConnections.Get(context.Background(), s.customerID(), id)
	s.Require().NoError(err)
	s.Equal(1, connection.Revision)
	s.Equal(store.ConnectorConnectionClient{}, connection.Client)
}

// A refresh stores new tokens of the same grant, so the client recorded at the consent stays as
// it was, its time included.
func (s *AuthorizationsSuite) TestARefreshKeepsTheRecordedClient() {
	// The margin is longer than the 12-hour access token of CommaScopes, so the resolve below refreshes.
	connector := s.withFakeClient(s.connectorRegistering("customer", "refresh:\n  margin: 24h\n"))
	id := s.appConnection(connector)
	s.connect(id)
	before, err := s.store.ConnectorConnections.Get(context.Background(), s.customerID(), id)
	s.Require().NoError(err)
	s.Require().NotEmpty(before.Client.ClientID)

	refreshes := s.provider.Hits(fakeprovider.PathToken)

	_, err = s.resolver.Resolve(s.T().Context(), core.ConnectionRef{CustomerID: s.customerID(), ConnectionID: id}, core.CredentialRequest{})

	s.Require().NoError(err)
	s.Require().Equal(refreshes+1, s.provider.Hits(fakeprovider.PathToken), "the resolve refreshed")
	after, err := s.store.ConnectorConnections.Get(context.Background(), s.customerID(), id)
	s.Require().NoError(err)
	s.Greater(after.Revision, before.Revision, "the refresh stored new tokens")
	s.Equal(before.Client, after.Client)
}

// A reconnect through another client id of the same registration method records the new id.
func (s *AuthorizationsSuite) TestAReconnectThroughAnotherClientIDRecordsTheNewID() {
	connector := s.withFakeClient(s.connectorRegistering("customer", ""))
	id := s.appConnection(connector)
	s.connect(id)
	s.Require().NoError(s.store.ConnectorConnections.SetClient(context.Background(), s.customerID(), id,
		store.ConnectorConnectionClient{Registration: core.ClientCustomer, ClientID: "an-older-client"}))

	s.connect(id)

	connection, err := s.store.ConnectorConnections.Get(context.Background(), s.customerID(), id)
	s.Require().NoError(err)
	s.Equal(core.ClientCustomer, connection.Client.Registration)
	s.Equal(s.provider.ClientID, connection.Client.ClientID)
}

// A bearer token names no OAuth client. Saving a bearer token leaves the client of an earlier grant
// as it was, with its time.
func (s *ConnectionToolsSuite) TestABearerTokenLeavesTheRecordedClient() {
	id := s.connected(bearer.Name)
	ctx := context.Background()
	s.Require().NoError(s.store.ConnectorConnections.SetClient(ctx, s.customerID(), id,
		store.ConnectorConnectionClient{Registration: core.ClientCustomer, ClientID: "the-earlier-client"}))
	before, err := s.store.ConnectorConnections.Get(ctx, s.customerID(), id)
	s.Require().NoError(err)

	s.Require().Equal(http.StatusOK, s.serverClient.do(http.MethodPut, "/v1/agents/connections/"+id+"/credentials",
		s.bearerToken(2, s.issue()), nil))

	after, err := s.store.ConnectorConnections.Get(ctx, s.customerID(), id)
	s.Require().NoError(err)
	s.Equal(3, after.Revision, "the token was stored")
	s.Equal(before.Client, after.Client)
	s.Equal(&ConnectionClient{Registration: ConnectorClientRegistrationMethod(core.ClientCustomer), ClientID: "the-earlier-client"},
		s.get(id).Client)
}

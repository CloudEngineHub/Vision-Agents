//go:build integration

package api

import (
	"context"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing/fstest"
	"time"

	"github.com/uptrace/bun"

	"github.com/GetStream/Vision-Agents/acceleration/internal/connectors/core"
	"github.com/GetStream/Vision-Agents/acceleration/internal/connectors/fakeprovider"
	"github.com/GetStream/Vision-Agents/acceleration/internal/connectors/schemes/apikey"
	"github.com/GetStream/Vision-Agents/acceleration/internal/connectors/schemes/bearer"
	"github.com/GetStream/Vision-Agents/acceleration/internal/connectors/schemes/oauth2code"
	"github.com/GetStream/Vision-Agents/acceleration/internal/store"
)

// markFailed is the line markRevoked logs when it could not mark a revoked connection.
const markFailed = "could not mark a revoked connection as needing a reconnect"

// customAtFake stores a custom connector of the test's app made by core.CustomManifest, the
// manifest createConnector stores, with its MCP endpoint at the fake and the fake's client as the
// app's own, changed by edit. The API refuses a loopback endpoint, so the test stores what the API
// would have. Its consent asks for openid, so the fake's id_token names who consented.
func (s *AuthorizationsSuite) customAtFake(edit func(*core.CustomConnector)) string {
	s.provider.Use(fakeprovider.OpenID)
	custom := core.CustomConnector{
		ID: "custom_fake" + strings.ReplaceAll(s.utils.uuid(), "-", ""), Name: "Fake",
		Endpoint: s.provider.URL + fakeprovider.PathMCP, Schemes: []string{oauth2code.Name}, Scopes: []string{"mcp", "openid"},
		Client: core.ClientPolicy{Registration: []core.ClientRegistrationMethod{core.ClientCustomer}, AuthMethod: core.AuthClientSecretPost},
	}
	edit(&custom)
	manifest, err := core.CustomManifest(custom)
	s.Require().NoError(err)
	_, err = s.store.ConnectorDefinitions.Revise(context.Background(), s.customerID(), manifest)
	s.Require().NoError(err)
	return s.withFakeClient(custom.ID)
}

// appConnection is a pending app-owned connection to connector.
func (s *AuthorizationsSuite) appConnection(connector string) string {
	var created Connection
	s.Require().Equal(http.StatusCreated, s.serverClient.do(http.MethodPost, "/v1/agents/connections", appOwned(connector), &created))
	return created.ID
}

// An owner's consent at a custom connector with owner_email connects when the account that signs in
// has the email the backend said, and another person's is refused with nothing stored.
func (s *AuthorizationsSuite) TestACustomConnectorWithOwnerEmailRefusesAnotherPersonsAccount() {
	connector := s.customAtFake(func(c *core.CustomConnector) { c.OwnerEmail = true })
	alice, bob := s.data.createUser(), s.data.createUser()
	refused, connected := s.ownersConnection(connector, alice), s.ownersConnection(connector, bob)

	s.Equal(s.landing(refused, consentAccountMismatch), s.finishAsWithEmail(alice, refused, "alice@fake.example"))
	s.Equal(s.landing(connected, consentConnected), s.finishAsWithEmail(bob, connected, s.provider.Email()))

	s.assertNothingStored(refused)
	stored, err := s.store.ConnectorConnections.Get(context.Background(), s.customerID(), connected)
	s.Require().NoError(err)
	s.Equal(s.provider.Email(), stored.Metadata["email"])
}

// A custom connector whose identity is the id_token's sub keeps the account it connected: a
// reconnect that signs in to another account is refused and the grant stays.
func (s *AuthorizationsSuite) TestACustomConnectorWithAnIdentityRefusesAReconnectToAnotherAccount() {
	id := s.appConnection(s.customAtFake(func(c *core.CustomConnector) { c.Identity = []string{"sub"} }))
	s.connect(id)
	connected := s.get(id)
	s.Require().NotEmpty(connected.AccountID)
	s.provider.SwitchAccount()

	b := s.browser()
	finished := b.finish(s.consent(b.handOff(s.start(id))))

	s.Equal(s.landing(id, consentAccountMismatch), finished.Header.Get("Location"))
	kept := s.get(id)
	s.Equal(connected.AccountID, kept.AccountID)
	s.Equal(connected.Revision, kept.Revision, "the credentials were not replaced")
}

// A provider that sends no id_token cannot prove the account an identity names, so the consent
// fails and the connection stays pending with no account id.
func (s *AuthorizationsSuite) TestACustomConnectorWithAnIdentityAtAProviderWithoutAnIDTokenConnectsNothing() {
	id := s.appConnection(s.customAtFake(func(c *core.CustomConnector) { c.Identity = []string{"sub"} }))
	s.provider.Use()

	b := s.browser()
	finished := b.finish(s.consent(b.handOff(s.start(id))))

	s.Equal(s.landing(id, consentFailed), finished.Header.Get("Location"))
	pending := s.get(id)
	s.Equal(ConnectionStatus(store.ConnectionPending), pending.Status)
	s.Empty(pending.AccountID)
}

// Nor can it prove the email owner_email compares, so the owner's consent stores nothing.
func (s *AuthorizationsSuite) TestACustomConnectorWithOwnerEmailAtAProviderWithoutAnIDTokenConnectsNothing() {
	connector := s.customAtFake(func(c *core.CustomConnector) { c.OwnerEmail = true })
	s.provider.Use()
	owner := s.data.createUser()
	id := s.ownersConnection(connector, owner)

	s.Equal(s.landing(id, consentFailed), s.finishAsWithEmail(owner, id, s.provider.Email()))

	s.assertNothingStored(id)
}

// The control: the same custom connector without an identity has no account to keep, so the
// reconnect connects whoever signs in.
func (s *AuthorizationsSuite) TestACustomConnectorWithoutAnIdentityReconnectsAnyAccount() {
	id := s.appConnection(s.customAtFake(func(*core.CustomConnector) {}))
	s.connect(id)
	s.provider.SwitchAccount()

	s.connect(id)

	s.Empty(s.get(id).AccountID)
}

// A custom connector sets no revoke endpoint, so a delete revokes at the revocation_endpoint of
// the authorization server's metadata, which the consent found, and the refresh token the router
// held is refused after it.
func (s *AuthorizationsSuite) TestDeletingAConnectionOfACustomConnectorWithRevokeOnDeleteEndsItsGrant() {
	id := s.appConnection(s.customAtFake(func(c *core.CustomConnector) { c.RevokeOnDelete = true }))
	s.connect(id)
	stored, manifest := s.held(id)
	s.Require().NotContains(manifest.Endpoints, "revoke")
	before := s.provider.Hits(fakeprovider.PathRevoke)

	s.Require().Equal(http.StatusNoContent, s.serverClient.do(http.MethodDelete, "/v1/agents/connections/"+id, nil, nil))

	s.Equal(before+1, s.provider.Hits(fakeprovider.PathRevoke))
	var refused *core.OutcomeError
	s.Require().ErrorAs(s.renew(stored, manifest), &refused)
	s.Equal(core.OutcomeInvalidGrant, refused.Outcome.Kind)
}

// The control: without revoke_on_delete the delete sends nothing, and the held token still renews.
func (s *AuthorizationsSuite) TestDeletingAConnectionOfACustomConnectorWithoutRevokeOnDeleteLeavesItsGrant() {
	id := s.appConnection(s.customAtFake(func(*core.CustomConnector) {}))
	s.connect(id)
	stored, manifest := s.held(id)
	before := s.provider.Hits(fakeprovider.PathRevoke)

	s.Require().Equal(http.StatusNoContent, s.serverClient.do(http.MethodDelete, "/v1/agents/connections/"+id, nil, nil))

	s.Equal(before, s.provider.Hits(fakeprovider.PathRevoke))
	s.NoError(s.renew(stored, manifest))
}

func (s *AuthorizationsSuite) mixedRevokingConnector(staticScheme core.Scheme) string {
	name := staticScheme.Name()
	s.connectors.Schemes[name] = staticScheme
	s.T().Cleanup(func() { delete(s.connectors.Schemes, name) })
	return s.customAtFake(func(c *core.CustomConnector) {
		c.Schemes = []string{oauth2code.Name, name}
		c.RevokeOnDelete = true
	})
}

func (s *AuthorizationsSuite) appConnectionWithScheme(connector, scheme string) string {
	body := appOwned(connector)
	body["auth_scheme"] = scheme
	var created Connection
	s.Require().Equal(http.StatusCreated, s.serverClient.do(http.MethodPost, "/v1/agents/connections", body, &created))
	return created.ID
}

func (s *AuthorizationsSuite) ownersConnectionWithScheme(connector string, owner *testClient, scheme string) string {
	body := userOwned(connector, owner)
	body["auth_scheme"] = scheme
	var created Connection
	s.Require().Equal(http.StatusCreated, s.serverClient.actingFor(owner).do(http.MethodPost, "/v1/agents/connections", body, &created))
	return created.ID
}

func (s *AuthorizationsSuite) putStaticCredentials(client *testClient, id string, expectedRevision int, values map[string]string) {
	status, body := client.call(http.MethodPut, "/v1/agents/connections/"+id+"/credentials", map[string]any{
		"expected_revision": expectedRevision,
		"values":            values,
	})
	s.Require().Equal(http.StatusOK, status, string(body))
}

func (s *AuthorizationsSuite) TestDeletingAStaticConnectionOnAMixedRevokingConnectorSendsNoRevokeAndLogsNoError() {
	connector := s.mixedRevokingConnector(bearer.New())
	id := s.appConnectionWithScheme(connector, bearer.Name)
	s.putStaticCredentials(s.serverClient, id, 1, map[string]string{bearer.SuppliedToken: "tok-" + s.utils.uuid()})
	before := s.provider.Hits(fakeprovider.PathRevoke)

	var status int
	reads := s.definitionReads.during(connector, func() {
		status = s.serverClient.do(http.MethodDelete, "/v1/agents/connections/"+id, nil, nil)
	})

	s.Require().Equal(http.StatusNoContent, status)
	s.Zero(reads)
	s.Equal(before, s.provider.Hits(fakeprovider.PathRevoke))
	s.Empty(s.logged.lines(revokeFailed, id))
	s.Equal(http.StatusNotFound, s.serverClient.do(http.MethodGet, "/v1/agents/connections/"+id, nil, nil))
}

func (s *AuthorizationsSuite) TestReplacingStaticCredentialsOnAMixedRevokingConnectorSendsNoRevokeAndLogsNoError() {
	connector := s.mixedRevokingConnector(apikey.New())
	id := s.appConnectionWithScheme(connector, apikey.Name)
	s.putStaticCredentials(s.serverClient, id, 1, map[string]string{apikey.SuppliedKey: "key-1-" + s.utils.uuid(), apikey.SuppliedHeader: "X-Api-Key"})
	before := s.provider.Hits(fakeprovider.PathRevoke)

	s.putStaticCredentials(s.serverClient, id, 2, map[string]string{apikey.SuppliedKey: "key-2-" + s.utils.uuid(), apikey.SuppliedHeader: "X-Api-Key"})

	s.Equal(3, s.get(id).Revision)
	s.Equal(before, s.provider.Hits(fakeprovider.PathRevoke))
	s.Empty(s.logged.lines(revokeFailed, id))
}

func (s *AuthorizationsSuite) TestDeletingAUserWithStaticAndOAuthConnectionsOnAMixedRevokingConnectorRevokesOnlyOAuth() {
	connector := s.mixedRevokingConnector(bearer.New())
	alice := s.data.createUser()
	staticID := s.ownersConnectionWithScheme(connector, alice, bearer.Name)
	s.putStaticCredentials(s.serverClient.actingFor(alice), staticID, 1, map[string]string{bearer.SuppliedToken: "tok-" + s.utils.uuid()})
	// Sealing under an unknown key fails the test if readRevocableGrants tries to unseal the static credential.
	s.sealUnderUnknownKey(staticID)
	oauthID := s.ownersConnectionWithScheme(connector, alice, oauth2code.Name)
	s.Require().Equal(s.landing(oauthID, consentConnected), s.finishAs(alice, oauthID))
	oauthStored, oauthManifest := s.held(oauthID)
	before := s.provider.Hits(fakeprovider.PathRevoke)

	s.Require().Equal(http.StatusNoContent, s.serverClient.do(http.MethodDelete, "/v1/agents/users/"+alice.userID+"/connections", nil, nil))

	s.Equal(before+1, s.provider.Hits(fakeprovider.PathRevoke))
	s.assertRefusedAtTheProvider(oauthStored, oauthManifest)
	s.Empty(s.logged.lines(revokeFailed, staticID))
	s.Empty(s.logged.lines(revokeFailed, oauthID))
	s.NotContains(s.logged.String(), "read the tokens of connection "+staticID)
	s.Equal(http.StatusNotFound, s.serverClient.actingFor(alice).do(http.MethodGet, "/v1/agents/connections/"+staticID, nil, nil))
	s.Equal(http.StatusNotFound, s.serverClient.actingFor(alice).do(http.MethodGet, "/v1/agents/connections/"+oauthID, nil, nil))
}

func (s *AuthorizationsSuite) TestAForcedDeleteOfAMixedRevokingConnectorSkipsStaticAndRevokesOAuth() {
	connector := s.mixedRevokingConnector(apikey.New())
	staticID := s.appConnectionWithScheme(connector, apikey.Name)
	s.putStaticCredentials(s.serverClient, staticID, 1, map[string]string{apikey.SuppliedKey: "key-" + s.utils.uuid(), apikey.SuppliedHeader: "X-Api-Key"})
	// Sealing under an unknown key turns an unnecessary unseal into a 500 on forced connector delete.
	s.sealUnderUnknownKey(staticID)
	oauthID := s.appConnectionWithScheme(connector, oauth2code.Name)
	s.connect(oauthID)
	oauthStored, oauthManifest := s.held(oauthID)
	before := s.provider.Hits(fakeprovider.PathRevoke)

	s.Require().Equal(http.StatusNoContent, s.serverClient.do(http.MethodDelete, s.forcedConnectorPath(connector), nil, nil))

	s.Equal(before+1, s.provider.Hits(fakeprovider.PathRevoke))
	s.assertRefusedAtTheProvider(oauthStored, oauthManifest)
	s.assertConnectorDeleted(connector, []string{staticID, oauthID})
	s.Empty(s.logged.lines(revokeFailed, staticID))
	s.Empty(s.logged.lines(revokeFailed, oauthID))
}

// A forced delete of a custom connector with revoke_on_delete revokes the grant of each connection
// it drops, before the connector's definitions and OAuth client go with it, and then deletes them.
func (s *AuthorizationsSuite) TestAForcedDeleteOfACustomConnectorWithRevokeOnDeleteEndsItsGrants() {
	connector := s.customAtFake(func(c *core.CustomConnector) { c.RevokeOnDelete = true })
	ids := s.connectedAppConnections(connector, 2)
	before, revoked := s.provider.Hits(fakeprovider.PathRevoke), len(s.provider.Revoked())

	s.Require().Equal(http.StatusNoContent, s.serverClient.do(http.MethodDelete, s.forcedConnectorPath(connector), nil, nil))

	s.Equal(before+2, s.provider.Hits(fakeprovider.PathRevoke))
	s.Equal([]string{"refresh_token", "refresh_token"}, s.provider.Revoked()[revoked:])
	s.assertConnectorDeleted(connector, ids)
	for _, id := range ids {
		s.Empty(s.logged.lines(revokeFailed, id))
		s.Empty(s.logged.lines(markFailed, id))
	}
}

// A caller who hangs up during the revokes of a forced delete does not stop it: every grant is
// revoked, and the connector and its connections are deleted after them.
func (s *AuthorizationsSuite) TestAForcedDeleteWhoseCallerHangsUpDuringTheRevokesStillDeletesTheConnector() {
	connector := s.customAtFake(func(c *core.CustomConnector) { c.RevokeOnDelete = true })
	ids := s.connectedAppConnections(connector, 6)
	before, revoked := s.provider.Hits(fakeprovider.PathRevoke), len(s.provider.Revoked())
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	gone := make(chan struct{})
	var first sync.Once
	s.provider.BeforeRevoke(func() {
		first.Do(func() {
			cancel()
			<-gone
		})
	})
	defer s.provider.BeforeRevoke(nil)

	_, err := s.deleteConnectorForced(ctx, connector)
	close(gone)

	s.Require().ErrorIs(err, context.Canceled)
	s.Require().Eventually(func() bool {
		return s.serverClient.do(http.MethodGet, "/v1/agents/connectors/"+connector, nil, nil) == http.StatusNotFound
	}, 10*time.Second, 20*time.Millisecond)
	s.Equal(before+6, s.provider.Hits(fakeprovider.PathRevoke))
	s.Equal(slices.Repeat([]string{"refresh_token"}, 6), s.provider.Revoked()[revoked:])
	s.assertConnectorDeleted(connector, ids)
}

// A forced delete that the store fails after the revokes leaves the connector and its connections,
// and each connection whose grant was revoked needs a reconnect instead of holding a revoked token.
// The test holds the lock the store's delete takes first, so the delete waits after the revokes,
// and cancels the delete's statement there.
func (s *AuthorizationsSuite) TestAForcedDeleteThatTheStoreFailsAfterTheRevokesMarksEachRevokedConnection() {
	connector := s.customAtFake(func(c *core.CustomConnector) { c.RevokeOnDelete = true })
	ids := s.connectedAppConnections(connector, 2)
	before := s.provider.Hits(fakeprovider.PathRevoke)
	ctx := context.Background()
	tx := s.lockDefinition(connector)
	defer func() { _ = tx.Rollback() }()
	answered := make(chan int, 1)
	go func() {
		status, _ := s.deleteConnectorForced(ctx, connector)
		answered <- status
	}()

	_, err := tx.ExecContext(ctx, "SELECT pg_cancel_backend(?)", s.deleteWaitingOn(tx))
	s.Require().NoError(err)

	s.Equal(http.StatusInternalServerError, <-answered)
	s.Equal(before+2, s.provider.Hits(fakeprovider.PathRevoke))
	s.Equal(http.StatusOK, s.serverClient.do(http.MethodGet, "/v1/agents/connectors/"+connector, nil, nil))
	for _, id := range ids {
		s.Equal(ConnectionStatus(store.ConnectionNeedsReauthorization), s.get(id).Status, id)
	}
}

// This test updates ConnectedAt directly because the OAuth client lock blocks a consent here.
// markRevoked leaves that newer grant connected because the forced delete did not revoke that grant.
func (s *AuthorizationsSuite) TestAForcedDeleteThatTheStoreFailsLeavesAConnectionReconnectedAfterItsRevokeConnected() {
	connector := s.customAtFake(func(c *core.CustomConnector) { c.RevokeOnDelete = true })
	ids := s.connectedAppConnections(connector, 2)
	ctx := context.Background()
	tx := s.lockDefinition(connector)
	defer func() { _ = tx.Rollback() }()
	answered := make(chan int, 1)
	go func() {
		status, _ := s.deleteConnectorForced(ctx, connector)
		answered <- status
	}()
	waiting := s.deleteWaitingOn(tx)

	ref := core.ConnectionRef{CustomerID: s.customerID(), ConnectionID: ids[1]}
	s.Require().NoError(s.router.credentials.Update(ctx, ref, func(state *core.CredentialState, _ func() error) (bool, error) {
		state.ConnectedAt = time.Now().UTC().Add(time.Minute)
		return true, nil
	}))
	_, err := tx.ExecContext(ctx, "SELECT pg_cancel_backend(?)", waiting)
	s.Require().NoError(err)

	s.Equal(http.StatusInternalServerError, <-answered)
	s.Equal(ConnectionStatus(store.ConnectionNeedsReauthorization), s.get(ids[0]).Status)
	s.Equal(ConnectionStatus(store.ConnectionConnected), s.get(ids[1]).Status)
}

// Deleting the app's client blocks a reconnect while revoking until the client row is gone.
// The reconnect fails without a token exchange, so every revoked connection needs a reconnect.
func (s *AuthorizationsSuite) TestRemovingTheAppsClientMarksAConnectionReconnectedDuringItsRevokes() {
	connector := s.customAtFake(func(c *core.CustomConnector) { c.RevokeOnDelete = true })
	ids := s.connectedAppConnections(connector, 2)
	b, callback := s.startedCallback(ids[0])
	beforeToken := s.provider.Hits(fakeprovider.PathToken)
	second, resume := make(chan struct{}), make(chan struct{})
	var resumeOnce sync.Once
	release := func() { resumeOnce.Do(func() { close(resume) }) }
	defer release()
	var revokes atomic.Int32
	s.provider.BeforeRevoke(func() {
		if revokes.Add(1) == 2 {
			close(second)
			<-resume
		}
	})
	defer s.provider.BeforeRevoke(nil)
	answered := make(chan int, 1)
	go func() {
		answered <- s.serverClient.do(http.MethodDelete, "/v1/agents/connectors/"+connector+"/oauth-client", nil, nil)
	}()

	<-second
	reconnected := make(chan string, 1)
	go func() { reconnected <- b.finish(callback).Header.Get("Location") }()
	s.awaitOAuthClientWaiter(connector)
	s.Equal(beforeToken, s.provider.Hits(fakeprovider.PathToken))
	release()

	s.Equal(http.StatusNoContent, <-answered)
	s.Equal(s.landing(ids[0], consentFailed), <-reconnected)
	s.Equal(beforeToken, s.provider.Hits(fakeprovider.PathToken))
	for _, id := range ids {
		s.Equal(ConnectionStatus(store.ConnectionNeedsReauthorization), s.get(id).Status, id)
	}
}

// A caller who hangs up while the app's client is removed does not stop the revoked connections
// from being marked: the provider ended their grants whatever the caller does.
func (s *AuthorizationsSuite) TestRemovingTheAppsClientMarksEachRevokedConnectionAfterTheCallerHangsUp() {
	connector := s.customAtFake(func(c *core.CustomConnector) { c.RevokeOnDelete = true })
	ids := s.connectedAppConnections(connector, 2)
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	s.provider.BeforeRevoke(cancel)
	defer s.provider.BeforeRevoke(nil)

	s.serveDelete(ctx, "/v1/agents/connectors/"+connector+"/oauth-client")

	for _, id := range ids {
		s.Equal(ConnectionStatus(store.ConnectionNeedsReauthorization), s.get(id).Status, id)
	}
}

// A caller who hangs up while a forced delete waits to read the first grant does not stop it:
// every grant is still revoked, and the connector and its connections are deleted.
func (s *AuthorizationsSuite) TestAForcedDeleteWhoseCallerHangsUpWhileTheFirstGrantIsReadRevokesEveryGrant() {
	s.assertAHangUpWhileAGrantIsReadRevokesEveryGrant(0)
}

// The same holds when the caller hangs up after the first grant was read, while the delete waits
// to read the second: the second grant is revoked too, not dropped with its tokens.
func (s *AuthorizationsSuite) TestAForcedDeleteWhoseCallerHangsUpWhileTheSecondGrantIsReadRevokesEveryGrant() {
	s.assertAHangUpWhileAGrantIsReadRevokesEveryGrant(1)
}

// assertAHangUpWhileAGrantIsReadRevokesEveryGrant sends a forced delete of a custom connector with
// revoke_on_delete and two connections. The test holds the credentials of the connection at index,
// as a refresh in flight would, hangs up once the delete waits for them, and then lets it go on.
func (s *AuthorizationsSuite) assertAHangUpWhileAGrantIsReadRevokesEveryGrant(index int) {
	connector := s.customAtFake(func(c *core.CustomConnector) { c.RevokeOnDelete = true })
	ids := s.connectedAppConnections(connector, 2)
	before, revoked := s.provider.Hits(fakeprovider.PathRevoke), len(s.provider.Revoked())
	release := s.holdCredentials(ids[index])
	defer release()
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	answered := make(chan int, 1)
	go func() { answered <- s.serveDelete(ctx, s.forcedConnectorPath(connector)) }()

	s.awaitCredentialWaiter(ids[index])
	cancel()
	release()
	<-answered

	s.Equal(before+2, s.provider.Hits(fakeprovider.PathRevoke))
	s.Equal([]string{"refresh_token", "refresh_token"}, s.provider.Revoked()[revoked:])
	s.assertConnectorDeleted(connector, ids)
}

// A caller who hangs up while the store's delete waits for its lock does not stop it either: the
// revokes are done, and the connector and its connections are deleted after them.
func (s *AuthorizationsSuite) TestAForcedDeleteWhoseCallerHangsUpDuringTheStoreDeleteStillDeletesTheConnector() {
	connector := s.customAtFake(func(c *core.CustomConnector) { c.RevokeOnDelete = true })
	ids := s.connectedAppConnections(connector, 2)
	before := s.provider.Hits(fakeprovider.PathRevoke)
	tx := s.lockDefinition(connector)
	defer func() { _ = tx.Rollback() }()
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	answered := make(chan int, 1)
	go func() { answered <- s.serveDelete(ctx, s.forcedConnectorPath(connector)) }()

	s.deleteWaitingOn(tx)
	cancel()
	s.Require().NoError(tx.Rollback())
	<-answered

	s.Equal(before+2, s.provider.Hits(fakeprovider.PathRevoke))
	s.assertConnectorDeleted(connector, ids)
}

// A forced delete that waits for a grant's credentials past its bound, as behind a refresh that is
// stuck, gives up before it revokes anything: the connector and both connections stay as they were,
// since a grant left unread would lose its tokens to the delete and stay live at the provider.
// The wait is temporary, so the caller gets a 503 "unavailable" that says to try again, and the
// log holds the cause once.
func (s *AuthorizationsSuite) TestAForcedDeleteThatWaitsForAGrantPastItsBoundChangesNothing() {
	connector := s.customAtFake(func(c *core.CustomConnector) { c.RevokeOnDelete = true })
	ids := s.connectedAppConnections(connector, 2)
	before := s.provider.Hits(fakeprovider.PathRevoke)
	s.boundForcedDelete(300 * time.Millisecond)
	release := s.holdCredentials(ids[1])
	defer release()

	answer := s.forcedDeleteWithin(connector, 10*time.Second)

	s.Equal(http.StatusServiceUnavailable, answer.Code)
	s.Contains(answer.Body.String(), `"code":"unavailable"`)
	s.Contains(answer.Body.String(), "in time: try again")
	s.NotContains(answer.Body.String(), "internal_error")
	causes := s.giveUpLines(connector)
	s.Require().Len(causes, 1)
	s.Contains(causes[0], "level=WARN")
	s.NotContains(causes[0], "stack")
	s.Equal(before, s.provider.Hits(fakeprovider.PathRevoke))
	s.Equal(http.StatusOK, s.serverClient.do(http.MethodGet, "/v1/agents/connectors/"+connector, nil, nil))
	for _, id := range ids {
		s.Equal(ConnectionStatus(store.ConnectionConnected), s.get(id).Status, id)
	}
}

// A forced delete whose read of the grants is held past the bound answers like a credential wait
// at the bound: a 503 "unavailable", with nothing revoked or deleted and the same log line.
func (s *AuthorizationsSuite) TestAForcedDeleteWhoseGrantReadIsHeldPastItsBoundIsUnavailable() {
	connector := s.customAtFake(func(c *core.CustomConnector) { c.RevokeOnDelete = true })
	ids := s.connectedAppConnections(connector, 2)
	before := s.provider.Hits(fakeprovider.PathRevoke)
	s.boundForcedDelete(300 * time.Millisecond)
	s.onGrantRead(func(ctx context.Context) context.Context {
		<-ctx.Done()
		return ctx
	})

	answer := s.forcedDeleteWithin(connector, 10*time.Second)

	s.Equal(http.StatusServiceUnavailable, answer.Code)
	s.Contains(answer.Body.String(), `"code":"unavailable"`)
	s.Contains(answer.Body.String(), "in time: try again")
	causes := s.giveUpLines(connector)
	s.Require().Len(causes, 1)
	s.Contains(causes[0], "level=WARN")
	s.Equal(before, s.provider.Hits(fakeprovider.PathRevoke))
	s.onGrantRead(nil)
	s.Equal(http.StatusOK, s.serverClient.do(http.MethodGet, "/v1/agents/connectors/"+connector, nil, nil))
	for _, id := range ids {
		s.Equal(ConnectionStatus(store.ConnectionConnected), s.get(id).Status, id)
	}
}

// A read of the grants that fails inside the bound is still a 500 with nothing of the cause in the
// answer: only a read that ran out of time is a wait to try again.
func (s *AuthorizationsSuite) TestAForcedDeleteWhoseGrantReadFailsInsideItsBoundIsInternal() {
	connector := s.customAtFake(func(c *core.CustomConnector) { c.RevokeOnDelete = true })
	s.connectedAppConnections(connector, 2)
	before := s.provider.Hits(fakeprovider.PathRevoke)
	s.onGrantRead(func(ctx context.Context) context.Context {
		failed, cancel := context.WithCancel(ctx)
		cancel()
		return failed
	})

	answer := s.forcedDeleteWithin(connector, 10*time.Second)

	s.Equal(http.StatusInternalServerError, answer.Code)
	s.Contains(answer.Body.String(), `"code":"internal_error"`)
	s.NotContains(answer.Body.String(), "unavailable")
	s.Empty(s.giveUpLines(connector))
	s.Equal(before, s.provider.Hits(fakeprovider.PathRevoke))
}

// A forced delete whose reads of the connections' definition fail inside the bound refuses before
// it revokes anything: a connection it could not read would lose its tokens to the delete and keep
// its grant at the provider. The answer is a 500 with nothing of the cause, which the log holds
// once, with its stack and every connection it could not read.
func (s *AuthorizationsSuite) TestAForcedDeleteWhoseDefinitionReadFailsChangesNothing() {
	connector := s.customAtFake(func(c *core.CustomConnector) { c.RevokeOnDelete = true })
	ids := s.connectedAppConnections(connector, 2)
	before := s.provider.Hits(fakeprovider.PathRevoke)
	s.failFirstQueries("(id = '"+connector+"') AND (revision = 1) LIMIT 1", 2)

	answer := s.forcedDeleteWithin(connector, 10*time.Second)

	s.assertForcedDeleteFailedInternally(answer, connector, "read whether the grant of connection "+ids[0]+" is revoked",
		"read whether the grant of connection "+ids[1]+" is revoked")
	s.assertForcedDeleteChangedNothing(connector, ids, before)
}

// A forced delete that cannot open the tokens of one of two connections, as when they are sealed
// under a key version the router does not hold, refuses before it revokes the grant it could read.
func (s *AuthorizationsSuite) TestAForcedDeleteWhoseTokensCannotBeOpenedChangesNothing() {
	connector := s.customAtFake(func(c *core.CustomConnector) { c.RevokeOnDelete = true })
	ids := s.connectedAppConnections(connector, 2)
	before := s.provider.Hits(fakeprovider.PathRevoke)
	s.sealUnderUnknownKey(ids[1])

	answer := s.forcedDeleteWithin(connector, 10*time.Second)

	s.assertForcedDeleteFailedInternally(answer, connector, "read the tokens of connection "+ids[1])
	s.assertForcedDeleteChangedNothing(connector, ids, before)
}

// The way out the operation's description gives for tokens that cannot be opened: delete that
// connection, then the connector. The second forced delete revokes the grant it can read.
func (s *AuthorizationsSuite) TestAForcedDeleteBlockedByTokensThatCannotBeOpenedGoesOnOnceThatConnectionIsDeleted() {
	connector := s.customAtFake(func(c *core.CustomConnector) { c.RevokeOnDelete = true })
	ids := s.connectedAppConnections(connector, 2)
	before, revoked := s.provider.Hits(fakeprovider.PathRevoke), len(s.provider.Revoked())
	s.sealUnderUnknownKey(ids[1])
	s.Require().Equal(http.StatusInternalServerError, s.forcedDeleteWithin(connector, 10*time.Second).Code)

	s.Require().Equal(http.StatusNoContent, s.serverClient.do(http.MethodDelete, "/v1/agents/connections/"+ids[1], nil, nil))
	answer := s.forcedDeleteWithin(connector, 10*time.Second)

	s.Equal(http.StatusNoContent, answer.Code, answer.Body.String())
	s.Equal(before+1, s.provider.Hits(fakeprovider.PathRevoke))
	s.Equal([]string{"refresh_token"}, s.provider.Revoked()[revoked:])
	s.assertConnectorDeleted(connector, ids)
}

// TestAForcedDeleteUsesDefaultForcedDeleteBudgetWhenZero verifies that a zero forcedDeleteWait
// falls back to the default budget rather than timing out grant reads immediately.
func (s *AuthorizationsSuite) TestAForcedDeleteUsesDefaultForcedDeleteBudgetWhenZero() {
	connector := s.customAtFake(func(c *core.CustomConnector) { c.RevokeOnDelete = true })
	ids := s.connectedAppConnections(connector, 1)
	before := s.provider.Hits(fakeprovider.PathRevoke)
	s.boundForcedDelete(0)

	answer := s.forcedDeleteWithin(connector, 5*time.Second)

	s.Equal(http.StatusNoContent, answer.Code, answer.Body.String())
	s.Equal(before+1, s.provider.Hits(fakeprovider.PathRevoke))
	s.assertConnectorDeleted(connector, ids)
}

// A forced delete whose credential store fails after it read the tokens of one of two
// connections refuses before it revokes anything, as for tokens it could not read at all.
func (s *AuthorizationsSuite) TestAForcedDeleteWhoseStoreFailsAfterATokenReadChangesNothing() {
	connector := s.customAtFake(func(c *core.CustomConnector) { c.RevokeOnDelete = true })
	ids := s.connectedAppConnections(connector, 2)
	before := s.provider.Hits(fakeprovider.PathRevoke)
	s.failAfterTheRead(ids[1])

	answer := s.forcedDeleteWithin(connector, 10*time.Second)

	s.assertForcedDeleteFailedInternally(answer, connector, "read the tokens of connection "+ids[1])
	s.assertForcedDeleteChangedNothing(connector, ids, before)
}

// A forced delete that waits for one of the app's credential lock slots, all held by reads of
// other connections, until its bound runs out is the wait a stuck refresh is: a 503 to try again,
// with nothing revoked or deleted.
func (s *AuthorizationsSuite) TestAForcedDeleteThatWaitsForALockSlotPastItsBoundIsUnavailable() {
	connector := s.customAtFake(func(c *core.CustomConnector) { c.RevokeOnDelete = true })
	ids := s.connectedAppConnections(connector, 2)
	other := s.customAtFake(func(*core.CustomConnector) {})
	before := s.provider.Hits(fakeprovider.PathRevoke)
	s.boundForcedDelete(300 * time.Millisecond)
	for range 4 {
		release := s.holdCredentials(s.appConnection(other))
		defer release()
	}

	answer := s.forcedDeleteWithin(connector, 10*time.Second)

	s.Equal(http.StatusServiceUnavailable, answer.Code)
	s.Contains(answer.Body.String(), `"code":"unavailable"`)
	s.Len(s.giveUpLines(connector), 1)
	s.assertForcedDeleteChangedNothing(connector, ids, before)
}

// A connection whose own delete runs while a forced delete reads the grants is not a read that
// failed: its delete revoked its grant, so the forced delete revokes the other one and deletes the
// connector.
func (s *AuthorizationsSuite) TestAForcedDeleteGoesOnWhenAConnectionIsDeletedWhileItReadsTheGrants() {
	connector := s.customAtFake(func(c *core.CustomConnector) { c.RevokeOnDelete = true })
	ids := s.connectedAppConnections(connector, 2)
	before, revoked := s.provider.Hits(fakeprovider.PathRevoke), len(s.provider.Revoked())
	s.beforeQueryOnce("(id = '"+connector+"') AND (revision = 1) LIMIT 1", func() {
		s.Equal(http.StatusNoContent, s.serverClient.do(http.MethodDelete, "/v1/agents/connections/"+ids[1], nil, nil))
	})

	answer := s.forcedDeleteWithin(connector, 10*time.Second)

	s.Require().Equal(http.StatusNoContent, answer.Code, answer.Body.String())
	s.Equal(before+2, s.provider.Hits(fakeprovider.PathRevoke))
	s.Equal([]string{"refresh_token", "refresh_token"}, s.provider.Revoked()[revoked:])
	s.assertConnectorDeleted(connector, ids)
}

// The second forced delete returns not found without revoking grants again because the OAuth client
// lock waits for the first delete to finish.
func (s *AuthorizationsSuite) TestAForcedDeleteThatLosesToAnotherForcedDeleteAnswersNotFound() {
	connector := s.customAtFake(func(c *core.CustomConnector) { c.RevokeOnDelete = true })
	ids := s.connectedAppConnections(connector, 2)
	before, revoked := s.provider.Hits(fakeprovider.PathRevoke), len(s.provider.Revoked())
	entered, release := make(chan struct{}), make(chan struct{})
	var releaseOnce sync.Once
	unblock := func() { releaseOnce.Do(func() { close(release) }) }
	defer unblock()
	s.beforeQueryOnce("(id = '"+connector+"') AND (revision = 1) LIMIT 1", func() {
		close(entered)
		<-release
	})
	first := make(chan *httptest.ResponseRecorder, 1)
	go func() {
		first <- s.serveDeleteAnswer(context.Background(), s.forcedConnectorPath(connector))
	}()
	awaitWithin(s, entered, "first forced delete did not reach grant read")
	second := make(chan *httptest.ResponseRecorder, 1)
	go func() {
		second <- s.serveDeleteAnswer(context.Background(), s.forcedConnectorPath(connector))
	}()
	s.awaitOAuthClientWaiter(connector)
	unblock()

	firstAnswer := awaitWithin(s, first, "first forced delete did not finish")
	secondAnswer := awaitWithin(s, second, "second forced delete did not finish")
	s.Require().Equal(http.StatusNoContent, firstAnswer.Code, firstAnswer.Body.String())
	s.Equal(http.StatusNotFound, secondAnswer.Code, secondAnswer.Body.String())
	s.Contains(secondAnswer.Body.String(), `"code":"not_found"`)
	s.Equal(before+2, s.provider.Hits(fakeprovider.PathRevoke))
	s.Equal([]string{"refresh_token", "refresh_token"}, s.provider.Revoked()[revoked:])
	s.assertConnectorDeleted(connector, ids)
}

// sealUnderUnknownKey says connection id's tokens are sealed under a key version the router does
// not hold, so they cannot be opened.
func (s *AuthorizationsSuite) sealUnderUnknownKey(id string) {
	_, err := s.store.GlobalDB().NewUpdate().Table("connector_connections").Set("credentials_kek_version = 9999").
		Where("customer_id = ?", s.customerID()).Where("id = ?", id).Exec(context.Background())
	s.Require().NoError(err)
}

// assertForcedDeleteFailedInternally is answer a 500 with nothing of the cause, and the log's one
// line with the cause, its stack and each of also.
func (s *AuthorizationsSuite) assertForcedDeleteFailedInternally(answer *httptest.ResponseRecorder, connector, cause string, also ...string) {
	s.Equal(http.StatusInternalServerError, answer.Code)
	s.Contains(answer.Body.String(), `"code":"internal_error"`)
	s.NotContains(answer.Body.String(), "connection")
	s.Empty(s.giveUpLines(connector))
	var lines []string
	for line := range strings.Lines(s.logged.String()) {
		if strings.Contains(line, cause) {
			lines = append(lines, line)
		}
	}
	s.Require().Len(lines, 1)
	s.Contains(lines[0], "stack=")
	for _, part := range also {
		s.Contains(lines[0], part)
	}
}

// assertForcedDeleteChangedNothing is no revoke since before, and connector and each of its
// connections ids still there and connected.
func (s *AuthorizationsSuite) assertForcedDeleteChangedNothing(connector string, ids []string, before int) {
	s.Equal(before, s.provider.Hits(fakeprovider.PathRevoke))
	s.Equal(http.StatusOK, s.serverClient.do(http.MethodGet, "/v1/agents/connectors/"+connector, nil, nil))
	for _, id := range ids {
		s.Equal(ConnectionStatus(store.ConnectionConnected), s.get(id).Status, id)
	}
}

// beforeQueryOnce runs run before the first query that contains value, until the test ends.
func (s *AuthorizationsSuite) beforeQueryOnce(value string, run func()) {
	s.beforeQuery.step.Store(&queryStep{marker: value, run: run})
	s.T().Cleanup(func() { s.beforeQuery.step.Store(nil) })
}

// grantReads runs the active hook's act on the context of any query containing marker, so a test
// can hold or fail that query.
type grantReadHook struct {
	marker string
	act    func(context.Context) context.Context
}

type grantReads struct {
	hook atomic.Pointer[grantReadHook]
}

func (g *grantReads) BeforeQuery(ctx context.Context, event *bun.QueryEvent) context.Context {
	h := g.hook.Load()
	if h == nil || !strings.Contains(event.Query, h.marker) {
		return ctx
	}
	return h.act(ctx)
}

func (*grantReads) AfterQuery(context.Context, *bun.QueryEvent) {}

// onGrantRead sets what happens to the next reads of the grants of a custom connector, until the
// test ends; nil lets them pass.
func (s *AuthorizationsSuite) onGrantRead(act func(context.Context) context.Context) {
	s.onQueryRead(`cd.manifest->'revoke_on_delete' = 'true'::jsonb`, act)
}

// onQueryRead runs act on upcoming queries containing marker until the test ends, or clears the
// hook when act is nil.
func (s *AuthorizationsSuite) onQueryRead(marker string, act func(context.Context) context.Context) {
	if act == nil {
		s.grantReads.hook.Store(nil)
		return
	}
	s.grantReads.hook.Store(&grantReadHook{marker: marker, act: act})
	s.T().Cleanup(func() { s.grantReads.hook.Store(nil) })
}

// giveUpLines are the log lines that say a forced delete of connector gave up reading its grants.
func (s *AuthorizationsSuite) giveUpLines(connector string) []string {
	var lines []string
	for line := range strings.Lines(s.logged.String()) {
		if strings.Contains(line, "a forced connector delete gave up reading the connector's grants") &&
			strings.Contains(line, "connector="+connector) {
			lines = append(lines, line)
		}
	}
	return lines
}

// forcedDeleteWithin is the answer to a forced delete of connector, which must come within
// limit. A delete still waiting then is left to the test's cleanup.
func (s *AuthorizationsSuite) forcedDeleteWithin(connector string, limit time.Duration) *httptest.ResponseRecorder {
	answered := make(chan *httptest.ResponseRecorder, 1)
	go func() {
		answered <- s.serveDeleteAnswer(context.Background(), s.forcedConnectorPath(connector))
	}()
	select {
	case status := <-answered:
		return status
	case <-time.After(limit):
		s.FailNow("the forced delete did not answer within " + limit.String())
		return nil
	}
}

// holdCredentials takes the credential lock of connection id, as a refresh in flight does, and is
// what gives it back. Calling that more than once gives it back once.
func (s *AuthorizationsSuite) holdCredentials(id string) func() {
	held, release, released := make(chan struct{}), make(chan struct{}), make(chan struct{})
	go func() {
		defer close(released)
		_ = s.store.ConnectorConnections.WithLocked(context.Background(), s.customerID(), id,
			func(*store.ConnectorConnection, func() error) (bool, error) {
				close(held)
				<-release
				return false, nil
			})
	}()
	select {
	case <-held:
	case <-released:
		s.FailNow("could not take the credential lock of " + id)
	}
	var once sync.Once
	return func() {
		once.Do(func() {
			close(release)
			<-released
		})
	}
}

// awaitCredentialWaiter waits until another session asked for the credential lock of
// connection id that holdCredentials holds and did not get it. The lock is tried, not queued
// for (store.tryCredentialLock), so the waiter shows as a session whose last statement tried
// that key.
func (s *AuthorizationsSuite) awaitCredentialWaiter(id string) {
	classID, objID := store.CredentialLockKey(s.customerID(), id)
	var queryErr error
	s.Require().Eventually(func() bool {
		var waiting bool
		err := s.store.GlobalDB().QueryRowContext(context.Background(), `SELECT EXISTS (
			SELECT 1 FROM pg_locks h JOIN pg_stat_activity a ON a.datname = current_database() AND a.pid <> h.pid
			WHERE h.locktype = 'advisory' AND h.granted AND h.objsubid = 2
				AND h.database = (SELECT oid FROM pg_database WHERE datname = current_database())
				AND h.classid = (?)::integer::oid AND h.objid = (?)::integer::oid
				AND NOT EXISTS (
					SELECT 1 FROM pg_locks g
					WHERE g.pid = a.pid AND g.locktype = 'advisory' AND g.granted AND g.objsubid = 2
						AND g.database = h.database AND g.classid = h.classid AND g.objid = h.objid
				)
				AND a.query = format('SELECT pg_try_advisory_lock((%s)::integer, (%s)::integer)', (?)::integer, (?)::integer))`,
			classID, objID, classID, objID).Scan(&waiting)
		if err != nil {
			queryErr = err
			return true
		}
		return waiting
	}, 10*time.Second, 10*time.Millisecond)
	s.Require().NoError(queryErr)
}

// lockDefinition takes the lock ConnectorDefinitions.Delete takes first on connector, in a
// transaction the test ends: lockUntilCommit with definitionLockSeed, 833.
func (s *AuthorizationsSuite) lockDefinition(connector string) bun.Tx {
	tx, err := s.store.GlobalDB().BeginTx(context.Background(), nil)
	s.Require().NoError(err)
	_, err = tx.ExecContext(context.Background(), "SELECT pg_advisory_xact_lock(hashtextextended(?, 833))", s.customerID()+"/"+connector)
	s.Require().NoError(err)
	return tx
}

// deleteWaitingOn waits until a session waits on the lock tx holds, and is its pid.
func (s *AuthorizationsSuite) deleteWaitingOn(tx bun.Tx) int {
	var waiting int
	s.Require().Eventually(func() bool {
		err := tx.QueryRowContext(context.Background(), `SELECT coalesce(min(w.pid), 0) FROM pg_locks w
			JOIN pg_locks h ON h.locktype = w.locktype AND h.database = w.database AND h.classid = w.classid
				AND h.objid = w.objid AND h.objsubid = w.objsubid
			WHERE w.locktype = 'advisory' AND NOT w.granted AND h.granted AND h.pid = pg_backend_pid()`).Scan(&waiting)
		return err == nil && waiting != 0
	}, 10*time.Second, 10*time.Millisecond)
	return waiting
}

// A forced delete of a built-in is refused before it revokes anything, even for a built-in whose
// manifest sets revoke_on_delete, and its connection keeps its grant. The connection's own delete
// then revokes it, so the built-in can revoke.
func (s *AuthorizationsSuite) TestAForcedDeleteOfABuiltinWithRevokeOnDeleteRevokesNothing() {
	connector := "fake" + strings.ReplaceAll(s.utils.uuid(), "-", "")
	manifest := strings.Replace(s.fakeManifest(connector, 1, "operator", optInRevoke),
		"endpoints:\n", "endpoints:\n  revoke: "+s.provider.URL+fakeprovider.PathRevoke+"\n", 1)
	s.Require().NoError(s.store.ConnectorDefinitions.Seed(context.Background(),
		fstest.MapFS{connector + ".yaml": {Data: []byte(manifest)}}))
	id := s.connectedAppConnections(connector, 1)[0]
	before := s.provider.Hits(fakeprovider.PathRevoke)

	s.Require().Equal(http.StatusNotFound, s.serverClient.do(http.MethodDelete, s.forcedConnectorPath(connector), nil, nil))

	s.Equal(before, s.provider.Hits(fakeprovider.PathRevoke))
	s.Equal(ConnectionStatus(store.ConnectionConnected), s.get(id).Status)
	s.Require().Equal(http.StatusNoContent, s.serverClient.do(http.MethodDelete, "/v1/agents/connections/"+id, nil, nil))
	s.Equal(before+1, s.provider.Hits(fakeprovider.PathRevoke))
}

// connectedAppConnections is n app-owned connections to connector, each connected by a consent.
func (s *AuthorizationsSuite) connectedAppConnections(connector string, n int) []string {
	ids := make([]string, 0, n)
	for range n {
		id := s.appConnection(connector)
		s.connect(id)
		ids = append(ids, id)
	}
	return ids
}

// assertConnectorDeleted is connector and each of its connections ids answered as not found.
func (s *AuthorizationsSuite) assertConnectorDeleted(connector string, ids []string) {
	s.Equal(http.StatusNotFound, s.serverClient.do(http.MethodGet, "/v1/agents/connectors/"+connector, nil, nil))
	for _, id := range ids {
		s.Equal(http.StatusNotFound, s.serverClient.do(http.MethodGet, "/v1/agents/connections/"+id, nil, nil), id)
	}
}

// deleteConnectorForced sends the app's forced delete of connector on ctx, with no assertion, so a
// test may cancel it or send it from another goroutine.
func (s *AuthorizationsSuite) deleteConnectorForced(ctx context.Context, connector string) (int, error) {
	client := s.serverClient
	request, err := http.NewRequestWithContext(ctx, http.MethodDelete,
		client.requestURL(client.base(), s.forcedConnectorPath(connector)), nil)
	if err != nil {
		return 0, err
	}
	request.Header = client.header.Clone()
	response, err := s.server.Client().Do(request)
	if err != nil {
		return 0, err
	}
	defer response.Body.Close()
	return response.StatusCode, nil
}

// serveDelete sends the app's DELETE of path to the router's handler itself, on ctx, and is the
// status it answered. The handler's context ends as soon as the test cancels ctx, which a request
// over the network only does once the server notices the hang-up.
func (s *AuthorizationsSuite) serveDelete(ctx context.Context, path string) int {
	return s.serveDeleteAnswer(ctx, path).Code
}

// serveDeleteAnswer is the whole answer to the DELETE of path.
func (s *AuthorizationsSuite) serveDeleteAnswer(ctx context.Context, path string) *httptest.ResponseRecorder {
	client := s.serverClient
	request := httptest.NewRequestWithContext(ctx, http.MethodDelete, client.requestURL(client.base(), path), nil)
	request.Header = client.header.Clone()
	recorder := httptest.NewRecorder()
	s.server.Config.Handler.ServeHTTP(recorder, request)
	return recorder
}

// The control: a forced delete of a custom connector without revoke_on_delete sends no revoke.
func (s *AuthorizationsSuite) TestAForcedDeleteOfACustomConnectorWithoutRevokeOnDeleteLeavesItsGrants() {
	connector := s.customAtFake(func(*core.CustomConnector) {})
	s.connect(s.appConnection(connector))
	before, revoked := s.provider.Hits(fakeprovider.PathRevoke), len(s.provider.Revoked())

	s.Require().Equal(http.StatusNoContent, s.serverClient.do(http.MethodDelete, s.forcedConnectorPath(connector), nil, nil))

	s.Equal(before, s.provider.Hits(fakeprovider.PathRevoke))
	s.Len(s.provider.Revoked(), revoked)
}

// The control: a forced delete of a custom connector without revoke_on_delete has no grant to
// revoke, so a caller who hangs up while the store's delete waits for its lock stops it, as before
// revoke_on_delete: a 500, and the connector and both connections stay.
func (s *AuthorizationsSuite) TestAForcedDeleteWithoutRevokeOnDeleteStopsWhenItsCallerHangsUp() {
	connector := s.customAtFake(func(*core.CustomConnector) {})
	ids := s.connectedAppConnections(connector, 2)
	before := s.provider.Hits(fakeprovider.PathRevoke)
	tx := s.lockDefinition(connector)
	defer func() { _ = tx.Rollback() }()
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	answered := make(chan *httptest.ResponseRecorder, 1)
	go func() { answered <- s.serveDeleteAnswer(ctx, s.forcedConnectorPath(connector)) }()

	s.deleteWaitingOn(tx)
	cancel()
	s.Require().NoError(tx.Rollback())
	answer := <-answered

	s.Equal(http.StatusInternalServerError, answer.Code, answer.Body.String())
	s.Contains(answer.Body.String(), `"code":"internal_error"`)
	s.assertForcedDeleteChangedNothing(connector, ids, before)
}

// The control: a forced delete of a custom connector without revoke_on_delete reads no revision of
// it, so a revision read that would fail changes nothing: the connector and its connections are
// deleted, as before revoke_on_delete.
func (s *AuthorizationsSuite) TestAForcedDeleteWithoutRevokeOnDeleteReadsNoRevision() {
	connector := s.customAtFake(func(*core.CustomConnector) {})
	ids := s.connectedAppConnections(connector, 2)
	before := s.provider.Hits(fakeprovider.PathRevoke)
	s.failFirstQueries("(id = '"+connector+"') AND (revision = 1) LIMIT 1", 2)

	answer := s.forcedDeleteWithin(connector, 10*time.Second)

	s.Equal(http.StatusNoContent, answer.Code, answer.Body.String())
	s.Equal(before, s.provider.Hits(fakeprovider.PathRevoke))
	s.assertConnectorDeleted(connector, ids)
}

// A forced delete reads which grants to revoke before it deletes anything, even for a connector
// without revoke_on_delete, so a failure of that read is a 500 that changes nothing. On the base,
// where nothing is read first, a failure of only that read does not stop the delete, which
// answers 204.
func (s *AuthorizationsSuite) TestAForcedDeleteWithoutRevokeOnDeleteWhoseGrantReadFailsChangesNothing() {
	connector := s.customAtFake(func(*core.CustomConnector) {})
	ids := s.connectedAppConnections(connector, 2)
	before := s.provider.Hits(fakeprovider.PathRevoke)
	s.onGrantRead(func(ctx context.Context) context.Context {
		failed, cancel := context.WithCancel(ctx)
		cancel()
		return failed
	})

	answer := s.forcedDeleteWithin(connector, 10*time.Second)

	s.Equal(http.StatusInternalServerError, answer.Code, answer.Body.String())
	s.Contains(answer.Body.String(), `"code":"internal_error"`)
	s.onGrantRead(nil)
	s.assertForcedDeleteChangedNothing(connector, ids, before)
}

// A forced delete reads and revokes only the grants of connections made from a revision that sets
// revoke_on_delete. A connection made from an earlier revision without it is not read, so a read
// of that revision that would fail does not stop the delete, and its grant is left at the provider.
func (s *AuthorizationsSuite) TestAForcedDeleteRevokesOnlyTheConnectionsWhoseRevisionOptsIn() {
	connector := s.customAtFake(func(*core.CustomConnector) {})
	earlier := s.connectedAppConnections(connector, 1)[0]
	s.customAtFake(func(c *core.CustomConnector) { c.ID, c.RevokeOnDelete = connector, true })
	opted := s.connectedAppConnections(connector, 1)[0]
	s.Require().Equal(1, s.get(earlier).DefinitionRevision)
	s.Require().Equal(2, s.get(opted).DefinitionRevision)
	before, revoked := s.provider.Hits(fakeprovider.PathRevoke), len(s.provider.Revoked())
	s.failFirstQueries("(id = '"+connector+"') AND (revision = 1) LIMIT 1", 2)

	answer := s.forcedDeleteWithin(connector, 10*time.Second)

	s.Require().Equal(http.StatusNoContent, answer.Code, answer.Body.String())
	s.Equal(before+1, s.provider.Hits(fakeprovider.PathRevoke))
	s.Equal([]string{"refresh_token"}, s.provider.Revoked()[revoked:])
	s.assertConnectorDeleted(connector, []string{earlier, opted})
}

// A delete that is not forced is refused while the connector has a connection, and revokes nothing.
func (s *AuthorizationsSuite) TestAnUnforcedDeleteOfACustomConnectorWithRevokeOnDeleteRevokesNothing() {
	connector := s.customAtFake(func(c *core.CustomConnector) { c.RevokeOnDelete = true })
	s.connect(s.appConnection(connector))
	before := s.provider.Hits(fakeprovider.PathRevoke)

	s.Require().Equal(http.StatusConflict, s.serverClient.do(http.MethodDelete, "/v1/agents/connectors/"+connector, nil, nil))

	s.Equal(before, s.provider.Hits(fakeprovider.PathRevoke))
}

// A consent at a custom connector with refresh_ttl_seconds records when its refresh token expires.
func (s *AuthorizationsSuite) TestAConsentAtACustomConnectorWithARefreshTTLKnowsWhenItsRefreshTokenExpires() {
	expiring := s.appConnection(s.customAtFake(func(c *core.CustomConnector) { c.RefreshTTL = core.Duration(720 * time.Hour) }))
	unknown := s.appConnection(s.customAtFake(func(*core.CustomConnector) {}))

	s.connect(expiring)
	s.connect(unknown)

	granted := s.connectorAudit(expiring)
	s.Require().Len(granted, 1)
	s.Require().NotNil(granted[0].Credential)
	s.Require().NotNil(granted[0].Credential.RefreshExpiresAt)
	s.WithinDuration(time.Now().Add(720*time.Hour), *granted[0].Credential.RefreshExpiresAt, time.Minute)
	without := s.connectorAudit(unknown)
	s.Require().Len(without, 1)
	s.Require().NotNil(without[0].Credential)
	s.Nil(without[0].Credential.RefreshExpiresAt, "a connector without refresh_ttl_seconds does not say")
}

// customConnectorTo stores a custom connector of the test's app made by core.CustomManifest, changed
// by edit. A config save reads only the manifest, so its endpoint is never reached.
func (s *ConfigsSuite) customConnectorTo(edit func(*core.CustomConnector)) string {
	custom := core.CustomConnector{ID: "custom_t" + strings.ReplaceAll(s.utils.uuid(), "-", ""), Name: "Records",
		Endpoint: "https://8.8.8.8/mcp", Schemes: []string{"oauth2_code"},
		Client: core.ClientPolicy{Registration: []core.ClientRegistrationMethod{core.ClientDCR}}, Sensitive: true}
	edit(&custom)
	manifest, err := core.CustomManifest(custom)
	s.Require().NoError(err)
	_, err = s.store.ConnectorDefinitions.Revise(context.Background(), s.customerID(), manifest)
	s.Require().NoError(err)
	return custom.ID
}

// A sensitive custom connector beside another connector's write tool is refused with a 400 naming
// both, as a sensitive built-in is.
func (s *ConfigsSuite) TestASensitiveCustomConnectorBesideAWriteToolIsRefused() {
	records := s.customConnectorTo(func(c *core.CustomConnector) { c.ReadOnly = true })

	status, failure := s.serverClient.failure(http.MethodPost, "/v1/agents/configs", map[string]any{
		"name": "athena", "connectors": []map[string]any{sessionGranting(records, "records", "lookup"),
			sessionGitHubGranting("code", "create_issue")},
	})

	s.Equal(http.StatusBadRequest, status)
	s.Contains(failure, `connector binding "records" binds "`+records+`", whose tools read private data, `+
		`and connector binding "code" can send data out with no person's approval`)
}

// A sensitive custom connector's own tools sit beside it once read_only or read_only_tools says
// they only read; without either, the tool may write and the config is refused.
func (s *ConfigsSuite) TestASensitiveCustomConnectorsOwnReadOnlyToolsAreAccepted() {
	readOnly := s.customConnectorTo(func(c *core.CustomConnector) { c.ReadOnly = true })
	named := s.customConnectorTo(func(c *core.CustomConnector) { c.ReadOnlyTools = []string{"lookup"} })
	writes := s.customConnectorTo(func(*core.CustomConnector) {})

	s.createConfig(map[string]any{"name": "read-only", "connectors": []map[string]any{sessionGranting(readOnly, "records", "lookup")}})
	s.createConfig(map[string]any{"name": "named", "connectors": []map[string]any{sessionGranting(named, "records", "lookup")}})
	status, failure := s.serverClient.failure(http.MethodPost, "/v1/agents/configs", map[string]any{
		"name": "writes", "connectors": []map[string]any{sessionGranting(writes, "records", "lookup")}})
	namedOther, otherFailure := s.serverClient.failure(http.MethodPost, "/v1/agents/configs", map[string]any{
		"name": "named-other", "connectors": []map[string]any{sessionGranting(named, "records", "update")}})

	s.Equal(http.StatusBadRequest, status)
	s.Contains(failure, `connector binding "records" can send data out`)
	s.Equal(http.StatusBadRequest, namedOther, "a tool read_only_tools does not name may write")
	s.Contains(otherFailure, `connector binding "records" can send data out`)
}

// A config saved before its custom connector turned sensitive is not changed, but it opens no
// session while it binds a tool that may send data out: a session runs the check again.
func (s *SessionConnectorsSuite) TestAConfigSavedBeforeItsCustomConnectorTurnedSensitiveOpensNoSession() {
	id := "custom_records" + strings.ReplaceAll(s.utils.uuid(), "-", "")
	connector := map[string]any{"id": id, "name": "Records", "endpoint": "https://8.8.8.8/mcp", "schemes": []string{bearer.Name}}
	s.Require().Equal(http.StatusOK, s.serverClient.do(http.MethodPost, "/v1/agents/connectors", connector, nil))
	config := s.config(sessionGranting(id, "records", "lookup"), sessionGitHubGranting("code", "create_issue"))
	opened := s.client.createSession(s.session(config, nil))
	s.client.stopSession(opened.Id)
	connector["sensitive"], connector["read_only"] = true, true

	s.Require().Equal(http.StatusOK, s.serverClient.do(http.MethodPost, "/v1/agents/connectors", connector, nil))

	var kept AgentConfig
	s.Require().Equal(http.StatusOK, s.serverClient.do(http.MethodGet, "/v1/agents/configs/"+config, nil, &kept))
	s.Require().NotNil(kept.Connectors)
	s.Len(*kept.Connectors, 2, "the config keeps both bindings")
	status, refused := s.refusedAs(s.serverClient.actingFor(s.client), http.MethodPost, "/v1/agents/sessions", s.session(config, nil))
	s.Equal(http.StatusBadRequest, status)
	s.Contains(refused.Message, `connector binding "records" binds "`+id+`", whose tools read private data`)
}

// read_only is read from the newest revision too, as sensitive is: a session opened while the
// sensitive connector said its tools only read, and refused once a later revision leaves that
// out, with no reconnect between them.
func (s *SessionConnectorsSuite) TestASensitiveCustomConnectorWhoseLaterRevisionDropsReadOnlyOpensNoSession() {
	id := "custom_records" + strings.ReplaceAll(s.utils.uuid(), "-", "")
	connector := map[string]any{"id": id, "name": "Records", "endpoint": "https://8.8.8.8/mcp", "schemes": []string{bearer.Name},
		"sensitive": true, "read_only": true}
	s.Require().Equal(http.StatusOK, s.serverClient.do(http.MethodPost, "/v1/agents/connectors", connector, nil))
	config := s.config(sessionGranting(id, "records", "lookup"))
	opened := s.client.createSession(s.session(config, nil))
	s.client.stopSession(opened.Id)
	delete(connector, "read_only")

	s.Require().Equal(http.StatusOK, s.serverClient.do(http.MethodPost, "/v1/agents/connectors", connector, nil))

	status, refused := s.refusedAs(s.serverClient.actingFor(s.client), http.MethodPost, "/v1/agents/sessions", s.session(config, nil))
	s.Equal(http.StatusBadRequest, status)
	s.Contains(refused.Message, `connector binding "records" can send data out with no person's approval`)
}

// read_only_tools is read from the newest revision too: a session opened while the sensitive
// connector listed the granted tool as one that only reads, and refused once a later revision
// leaves it out, with no reconnect between them.
func (s *SessionConnectorsSuite) TestASensitiveCustomConnectorWhoseLaterRevisionDropsAReadOnlyToolOpensNoSession() {
	id := "custom_records" + strings.ReplaceAll(s.utils.uuid(), "-", "")
	connector := map[string]any{"id": id, "name": "Records", "endpoint": "https://8.8.8.8/mcp", "schemes": []string{bearer.Name},
		"sensitive": true, "read_only_tools": []string{"lookup", "search"}}
	s.Require().Equal(http.StatusOK, s.serverClient.do(http.MethodPost, "/v1/agents/connectors", connector, nil))
	config := s.config(sessionGranting(id, "records", "lookup"))
	opened := s.client.createSession(s.session(config, nil))
	s.client.stopSession(opened.Id)
	connector["read_only_tools"] = []string{"search"}

	s.Require().Equal(http.StatusOK, s.serverClient.do(http.MethodPost, "/v1/agents/connectors", connector, nil))

	status, refused := s.refusedAs(s.serverClient.actingFor(s.client), http.MethodPost, "/v1/agents/sessions", s.session(config, nil))
	s.Equal(http.StatusBadRequest, status)
	s.Contains(refused.Message, `connector binding "records" can send data out with no person's approval`)
}

//go:build integration

package api

import (
	"context"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/GetStream/Vision-Agents/acceleration/internal/connectors/core"
	"github.com/GetStream/Vision-Agents/acceleration/internal/connectors/fakeprovider"
	"github.com/GetStream/Vision-Agents/acceleration/internal/connectors/schemes/oauth2code"
	"github.com/GetStream/Vision-Agents/acceleration/internal/store"
)

// invalidClient is the code a provider refuses a request with when it does not know the client the request names.
const invalidClient = "invalid_client"

// unknownClientSecret is a client secret the fake provider does not know, so it refuses a request sent with it.
const unknownClientSecret = "a-secret-the-provider-does-not-know"

// replacementClient is the client a test's PUT stores in place of the one its grants were issued to.
var replacementClient = ConnectorOAuthClientRequest{ClientID: putClientID, ClientSecret: putClientSecret}

// TestRemovingTheAppsClientDeletesTheClientAfterCallerCancelsMidRevoke verifies that a caller
// disconnect after revocation starts does not leave the OAuth client row behind.
func (s *AuthorizationsSuite) TestRemovingTheAppsClientDeletesTheClientAfterCallerCancelsMidRevoke() {
	connector := s.customAtFake(func(c *core.CustomConnector) { c.RevokeOnDelete = true })
	ids := s.connectedAppConnections(connector, 2)
	before := s.provider.Hits(fakeprovider.PathRevoke)
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	var once sync.Once
	s.provider.BeforeRevoke(func() { once.Do(cancel) })
	defer s.provider.BeforeRevoke(nil)
	var deleteRequestID atomic.Value
	s.onQueryRead(`DELETE FROM "connector_oauth_clients"`, func(qCtx context.Context) context.Context {
		deleteRequestID.Store(RequestIDFrom(qCtx))
		return qCtx
	})

	answer := s.serveDeleteAnswer(ctx, "/v1/agents/connectors/"+connector+"/oauth-client")

	s.Require().Equal(http.StatusNoContent, answer.Code, answer.Body.String())
	reqID := answer.Header().Get(RequestIDHeader)
	s.NotEmpty(reqID)
	s.Equal(reqID, deleteRequestID.Load())
	s.Equal(before+2, s.provider.Hits(fakeprovider.PathRevoke))
	s.Equal(http.StatusNotFound, s.serverClient.do(http.MethodGet, "/v1/agents/connectors/"+connector+"/oauth-client", nil, nil))
	for _, id := range ids {
		s.Equal(ConnectionStatus(store.ConnectionNeedsReauthorization), s.get(id).Status, id)
		s.Empty(s.logged.lines(revokeFailed, id), id)
		s.Empty(s.logged.lines(markFailed, id), id)
		var auditReqID string
		s.Require().NoError(s.store.GlobalDB().QueryRowContext(context.Background(),
			"SELECT request_id FROM connector_audit WHERE customer_id = ? AND connection_id = ? AND action = ?",
			s.customerID(), id, store.AuditGrantRevoked).Scan(&auditReqID))
		s.Equal(reqID, auditReqID, id)
	}
}

// TestRemovingTheAppsClientPreservesAReplacementClientInstalledAfterDisconnect verifies that a
// conditional post-revoke delete leaves a replacement OAuth client installed after disconnect intact.
func (s *AuthorizationsSuite) TestRemovingTheAppsClientPreservesAReplacementClientInstalledAfterDisconnect() {
	connector := s.customAtFake(func(c *core.CustomConnector) { c.RevokeOnDelete = true })
	ids := s.connectedAppConnections(connector, 2)
	before := s.provider.Hits(fakeprovider.PathRevoke)
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	var once sync.Once
	var putStatus atomic.Int32
	s.provider.BeforeRevoke(func() {
		once.Do(func() {
			cancel()
			putStatus.Store(s.replacementClientStatus(connector))
		})
	})
	defer s.provider.BeforeRevoke(nil)

	s.serveDelete(ctx, "/v1/agents/connectors/"+connector+"/oauth-client")

	s.Equal(http.StatusOK, int(putStatus.Load()))
	s.Equal(before+2, s.provider.Hits(fakeprovider.PathRevoke))
	var got StoredConnectorOAuthClient
	s.Require().Equal(http.StatusOK, s.serverClient.do(http.MethodGet, "/v1/agents/connectors/"+connector+"/oauth-client", nil, &got))
	s.Equal(putClientID, got.ClientID)
	for _, id := range ids {
		s.Equal(ConnectionStatus(store.ConnectionNeedsReauthorization), s.get(id).Status, id)
	}
}

// TestRemovingTheAppsClientRevokesAsTheClientItReadWhenAReplacementIsStoredBeforeTheRevokes verifies that a client
// delete revokes every grant as the client it read, even when a PUT stores another client_id before the revokes start.
func (s *AuthorizationsSuite) TestRemovingTheAppsClientRevokesAsTheClientItReadWhenAReplacementIsStoredBeforeTheRevokes() {
	connector := s.customAtFake(func(c *core.CustomConnector) { c.RevokeOnDelete = true })
	ids := s.connectedAppConnections(connector, 2)
	before := s.provider.Hits(fakeprovider.PathRevoke)

	answer := s.deleteWhilePutting(connector, ids[1], replacementClient)

	s.Equal(http.StatusNoContent, answer.Code, answer.Body.String())
	s.Equal(before+2, s.provider.Hits(fakeprovider.PathRevoke))
	var got StoredConnectorOAuthClient
	s.Require().Equal(http.StatusOK, s.serverClient.do(http.MethodGet, oauthClientPath(connector), nil, &got))
	s.Equal(putClientID, got.ClientID)
	for _, id := range ids {
		s.Equal(ConnectionStatus(store.ConnectionNeedsReauthorization), s.get(id).Status, id)
		s.Empty(s.logged.lines(revokeFailed, id), id)
	}
}

// TestRemovingTheAppsClientRevokesWithTheSecretSavedLastWhenAPutKeepsTheClientID verifies that a client delete revokes
// with the secret a PUT saved last when it keeps the client_id, because an app that rotated its secret expects the new
// one. The test saves a secret the provider refuses, so each revoke fails with 401.
func (s *AuthorizationsSuite) TestRemovingTheAppsClientRevokesWithTheSecretSavedLastWhenAPutKeepsTheClientID() {
	connector := s.customAtFake(func(c *core.CustomConnector) { c.RevokeOnDelete = true })
	ids := s.connectedAppConnections(connector, 2)
	before := s.provider.Hits(fakeprovider.PathRevoke)

	answer := s.deleteWhilePutting(connector, ids[1],
		ConnectorOAuthClientRequest{ClientID: s.provider.ClientID, ClientSecret: unknownClientSecret})

	s.Equal(http.StatusNoContent, answer.Code, answer.Body.String())
	s.Equal(before+2, s.provider.Hits(fakeprovider.PathRevoke))
	var got StoredConnectorOAuthClient
	s.Require().Equal(http.StatusOK, s.serverClient.do(http.MethodGet, oauthClientPath(connector), nil, &got))
	s.Equal(s.provider.ClientID, got.ClientID)
	for _, id := range ids {
		line := s.logged.line(s.T(), revokeFailed, id)
		s.assertRevokeHTTPStatus(line, http.StatusUnauthorized)
		s.Equal(ConnectionStatus(store.ConnectionConnected), s.get(id).Status, id)
	}
}

// deleteWhilePutting deletes connector's OAuth client and sends put while that delete waits on the credential lock of
// held. By then the delete has read the client and has not revoked yet.
func (s *AuthorizationsSuite) deleteWhilePutting(connector, held string, put ConnectorOAuthClientRequest) *httptest.ResponseRecorder {
	release := s.holdCredentials(held)
	defer release()
	answered := make(chan *httptest.ResponseRecorder, 1)
	go func() { answered <- s.serveDeleteAnswer(context.Background(), oauthClientPath(connector)) }()
	s.awaitCredentialWaiter(held)
	s.Require().Equal(http.StatusOK, s.serverClient.do(http.MethodPut, oauthClientPath(connector), put, nil))
	release()
	return awaitWithin(s, answered, "the DELETE did not answer after the PUT")
}

// finishWhile finishes the consent whose callback is callback in browser b. It pauses the consent once the provider
// has answered its token request, runs act, and returns where the callback sent the browser.
func (s *AuthorizationsSuite) finishWhile(b *browser, callback *url.URL, act func()) string {
	tokenEntered, unblockToken := s.pauseAfterFirstTokenExchange()
	defer unblockToken()
	done := make(chan string, 1)
	go func() { done <- b.finish(callback).Header.Get("Location") }()
	awaitWithin(s, tokenEntered, "the consent did not reach its token exchange")
	act()
	unblockToken()
	return awaitWithin(s, done, "the consent did not finish")
}

// putReplacementClient stores the client putClientID for connector, as an app's PUT does.
func (s *AuthorizationsSuite) putReplacementClient(connector string) {
	s.Require().Equal(int32(http.StatusOK), s.replacementClientStatus(connector))
}

// replacementClientStatus stores replacementClient for connector and returns the status of the answer. It never fails the
// test, so a hook that runs off the test goroutine may call it.
func (s *RouterSuite) replacementClientStatus(connector string) int32 {
	return int32(s.serverClient.do(http.MethodPut, oauthClientPath(connector), replacementClient, nil))
}

// A consent whose connection a delete removed during the token exchange revokes the tokens it got. A PUT that stores
// another client_id after the exchange read its client does not stop that revoke.
func (s *AuthorizationsSuite) TestADeletedConnectionsTokensAreRevokedAsTheClientTheExchangeUsedWhenAPutReplacesIt() {
	connector := s.customAtFake(func(c *core.CustomConnector) { c.RevokeOnDelete = true })
	id := s.appConnection(connector)
	b, callback := s.startedCallback(id)
	before, revoked := s.provider.Hits(fakeprovider.PathRevoke), len(s.provider.Revoked())

	landed := s.finishWhile(b, callback, func() {
		s.Require().Equal(http.StatusNoContent, s.serveDeleteAnswer(context.Background(), "/v1/agents/connections/"+id).Code)
		s.putReplacementClient(connector)
	})

	s.Equal(s.landing(id, consentFailed), landed)
	s.Equal(before+1, s.provider.Hits(fakeprovider.PathRevoke))
	s.Equal(heldGrantRevoked, s.provider.Revoked()[revoked:])
	s.Empty(s.logged.lines(revokeFailed, id))
}

// A consent for another account than its connection's owner revokes the tokens it got. A PUT that stores another
// client_id after the exchange read its client does not stop that revoke.
func (s *AuthorizationsSuite) TestARefusedConsentsTokensAreRevokedAsTheClientTheExchangeUsedWhenAPutReplacesIt() {
	connector, id, b, callback := s.refusedConsentStarted()
	before, revoked := s.provider.Hits(fakeprovider.PathRevoke), len(s.provider.Revoked())

	landed := s.finishWhile(b, callback, func() { s.putReplacementClient(connector) })

	s.Equal(s.landing(id, consentAccountMismatch), landed)
	s.Equal(before+1, s.provider.Hits(fakeprovider.PathRevoke))
	s.Equal(heldGrantRevoked, s.provider.Revoked()[revoked:])
	s.Empty(s.logged.lines(revokeFailed, id))
	s.assertNothingStored(id)
}

// A PUT before the exchange read the client makes the exchange fail with no tokens, as without a revoke: nothing is
// revoked and the consent ends as a failed one.
func (s *AuthorizationsSuite) TestAConsentWhoseClientAPutReplacedBeforeTheExchangeGetsNoTokens() {
	connector, id, b, callback := s.refusedConsentStarted()
	before := s.provider.Hits(fakeprovider.PathRevoke)
	s.putReplacementClient(connector)

	landed := b.finish(callback).Header.Get("Location")

	s.Equal(s.landing(id, consentFailed), landed)
	s.Equal(before, s.provider.Hits(fakeprovider.PathRevoke))
	s.assertNothingStored(id)
}

// A PUT that keeps the client_id and saves a new secret after the exchange read its client makes the revoke send that
// secret, as a refresh does. The provider does not know it, so it refuses the revoke and the consent logs that.
func (s *AuthorizationsSuite) TestARefusedConsentsRevokeUsesTheSecretSavedLastWhenAPutKeepsTheClientID() {
	connector, id, b, callback := s.refusedConsentStarted()
	before := s.provider.Hits(fakeprovider.PathRevoke)

	landed := s.finishWhile(b, callback, func() {
		s.Require().Equal(http.StatusOK, s.serverClient.do(http.MethodPut, oauthClientPath(connector),
			ConnectorOAuthClientRequest{ClientID: s.provider.ClientID, ClientSecret: unknownClientSecret}, nil))
	})

	s.Equal(s.landing(id, consentAccountMismatch), landed)
	s.Equal(before+1, s.provider.Hits(fakeprovider.PathRevoke))
	s.assertRevokeHTTPStatus(s.logged.line(s.T(), revokeFailed, id), http.StatusUnauthorized)
	s.assertNothingStored(id)
}

// A reconnect whose exchange used the app's client revokes the grant it replaces as that client. A PUT that stores
// another client_id after the exchange read its client does not stop that revoke.
func (s *AuthorizationsSuite) TestAReconnectRevokesTheReplacedGrantAsTheClientTheExchangeUsedWhenAPutReplacesIt() {
	connector := s.customAtFake(func(c *core.CustomConnector) { c.RevokeOnDelete = true })
	id := s.appConnection(connector)
	s.connect(id)
	b, callback := s.startedCallback(id)
	before, revoked := s.provider.Hits(fakeprovider.PathRevoke), len(s.provider.Revoked())

	landed := s.finishWhile(b, callback, func() { s.putReplacementClient(connector) })

	s.Equal(s.landing(id, consentConnected), landed)
	s.Equal(before+1, s.provider.Hits(fakeprovider.PathRevoke))
	s.Equal(heldGrantRevoked, s.provider.Revoked()[revoked:])
	s.Empty(s.logged.lines(revokeFailed, id))
}

// A reconnect revokes a replaced grant that was issued to another client than the one its exchange used as the stored
// client, as it does when no PUT runs: the exchange's client is for grants issued to it only.
func (s *AuthorizationsSuite) TestAReconnectRevokesAReplacedGrantOfAnotherClientAsTheStoredClient() {
	connector, id := s.connectionGrantedToTheReplacementClient()
	b, callback := s.startedCallback(id)
	before := s.provider.Hits(fakeprovider.PathRevoke)

	landed := s.finishWhile(b, callback, func() { s.putReplacementClient(connector) })

	s.Equal(s.landing(id, consentConnected), landed)
	s.Equal(before+1, s.provider.Hits(fakeprovider.PathRevoke))
	line := s.logged.line(s.T(), revokeFailed, id)
	s.assertRevokeHTTPStatus(line, http.StatusOK)
	s.Contains(line, invalidClient)
}

// Saving credentials that replace a grant revokes that grant as the client the import used. A PUT that stores another
// client_id after the import read its client does not stop that revoke.
func (s *AuthorizationsSuite) TestImportingCredentialsRevokesTheReplacedGrantAsTheClientTheImportUsedWhenAPutReplacesIt() {
	id := s.revokingConnection(s.provider.URL+fakeprovider.PathRevoke, optInRevoke)
	connector := s.get(id).ConnectorID
	s.connect(id)
	access, refresh := s.issueOAuthPair()
	before, revoked := s.provider.Hits(fakeprovider.PathRevoke), len(s.provider.Revoked())
	put := s.putReplacementClientAfterTheNextClientRead(connector)

	status, body := s.putOAuthCredentials(id, s.get(id).Revision, access, refresh)

	s.Require().Equal(http.StatusOK, status, string(body))
	s.Equal(int32(http.StatusOK), put.Load(), "the PUT of the client ran after the import read it")
	s.Equal(before+1, s.provider.Hits(fakeprovider.PathRevoke))
	s.Equal(heldGrantRevoked, s.provider.Revoked()[revoked:])
	s.Empty(s.logged.lines(revokeFailed, id))
}

// Saving credentials at a connector that lists no customer client revokes the replaced grant as the client the import
// used too. The managed client that the import read is replaced after it, so the revoke uses the one it read.
func (s *AuthorizationsSuite) TestImportingCredentialsAtAConnectorWithoutACustomerClientRevokesAsTheClientTheImportUsed() {
	ctx := context.Background()
	connector := s.revokingConnector("managed", s.provider.URL+fakeprovider.PathRevoke, optInRevoke)
	read := s.managedClient(connector, s.provider.ClientID, s.provider.ClientSecret)
	replacement := s.managedClient(connector, putClientID, putClientSecret)
	_, err := s.store.ConnectorOAuthClients.Upsert(ctx, &read)
	s.Require().NoError(err)
	var created Connection
	s.Require().Equal(http.StatusCreated, s.serverClient.do(http.MethodPost, "/v1/agents/connections", appOwned(connector), &created))
	id := created.ID
	access, refresh := s.issueOAuthPair()
	status, body := s.putOAuthCredentials(id, s.get(id).Revision, access, refresh)
	s.Require().Equal(http.StatusOK, status, string(body))
	access, refresh = s.issueOAuthPair()
	before, revoked := s.provider.Hits(fakeprovider.PathRevoke), len(s.provider.Revoked())
	var replaced atomic.Pointer[error]
	act := func() {
		_, err := s.store.ConnectorOAuthClients.Upsert(ctx, &replacement)
		replaced.Store(&err)
	}
	s.afterClientRead.Store(&act)
	s.T().Cleanup(func() { s.afterClientRead.Store(nil) })

	status, body = s.putOAuthCredentials(id, s.get(id).Revision, access, refresh)

	s.Require().Equal(http.StatusOK, status, string(body))
	s.Require().NotNil(replaced.Load(), "the managed client was replaced after the import read it")
	s.Require().NoError(*replaced.Load())
	s.Equal(before+1, s.provider.Hits(fakeprovider.PathRevoke))
	s.Equal(heldGrantRevoked, s.provider.Revoked()[revoked:])
	s.Empty(s.logged.lines(revokeFailed, id))
}

// managedClient is the record of a managed client of connector with clientID and secret, sealed as a PUT seals it.
func (s *AuthorizationsSuite) managedClient(connector, clientID, secret string) store.ConnectorOAuthClient {
	record := store.ConnectorOAuthClient{CustomerID: s.customerID(), ConnectorID: connector, Registration: core.ClientManaged,
		ClientID: clientID, ProviderAppID: "A" + strings.ToUpper(strings.ReplaceAll(s.utils.uuid(), "-", ""))}
	var err error
	record.SecretSealed, record.KEKVersion, record.SecretDataKeyVersion, err = sealOAuthSecret(context.Background(), s.sealer, nil,
		newClientSecretRecord(record), secret, oauthClientAAD(s.customerID(), connector))
	s.Require().NoError(err)
	return record
}

// Saving credentials revokes a replaced grant that was issued to another client than the one the import used as the
// stored client, as it does when no PUT runs: the import's client is for grants issued to it only.
func (s *AuthorizationsSuite) TestImportingCredentialsRevokesAReplacedGrantOfAnotherClientAsTheStoredClient() {
	connector, id := s.connectionGrantedToTheReplacementClient()
	access, refresh := s.issueOAuthPair()
	before := s.provider.Hits(fakeprovider.PathRevoke)
	put := s.putReplacementClientAfterTheNextClientRead(connector)

	status, body := s.putOAuthCredentials(id, s.get(id).Revision, access, refresh)

	s.Require().Equal(http.StatusOK, status, string(body))
	s.Equal(int32(http.StatusOK), put.Load(), "the PUT of the client ran after the import read it")
	s.Equal(before+1, s.provider.Hits(fakeprovider.PathRevoke))
	line := s.logged.line(s.T(), revokeFailed, id)
	s.assertRevokeHTTPStatus(line, http.StatusOK)
	s.Contains(line, invalidClient)
}

// connectionGrantedToTheReplacementClient is a connector that revokes on delete and a connection holding a grant that
// was issued to replacementClient, and the provider's own client stored for the connector again.
func (s *AuthorizationsSuite) connectionGrantedToTheReplacementClient() (connector, id string) {
	id = s.revokingConnection(s.provider.URL+fakeprovider.PathRevoke, optInRevoke)
	connector = s.get(id).ConnectorID
	s.putReplacementClient(connector)
	access, refresh := s.issueOAuthPair()
	status, body := s.putOAuthCredentials(id, s.get(id).Revision, access, refresh)
	s.Require().Equal(http.StatusOK, status, string(body))
	s.withFakeClient(connector)
	return connector, id
}

// afterReadingAClient wraps a suite's client lookup so that the next lookup runs afterClientRead once it has read the
// client.
func (s *RouterSuite) afterReadingAClient(lookup oauth2code.ClientLookup) oauth2code.ClientLookup {
	return func(ctx context.Context, ref core.ConnectionRef, m core.ResolvedManifest, registration core.ClientRegistrationMethod) (oauth2code.Client, bool, error) {
		client, ok, err := lookup(ctx, ref, m, registration)
		if act := s.afterClientRead.Swap(nil); act != nil {
			(*act)()
		}
		return client, ok, err
	}
}

// putReplacementClientAfterTheNextClientRead makes the next lookup of a client store replacementClient for connector
// once it has read the client. The status of that PUT is in the result.
func (s *RouterSuite) putReplacementClientAfterTheNextClientRead(connector string) *atomic.Int32 {
	var status atomic.Int32
	act := func() {
		status.Store(s.replacementClientStatus(connector))
	}
	s.afterClientRead.Store(&act)
	s.T().Cleanup(func() { s.afterClientRead.Store(nil) })
	return &status
}

// refusedConsentStarted is a connector that revokes on delete and checks the owner's email, a user-owned connection to
// it, and the callback of a consent that another account will finish: the browser holding it and where it goes.
func (s *AuthorizationsSuite) refusedConsentStarted() (string, string, *browser, *url.URL) {
	connector := s.customAtFake(func(c *core.CustomConnector) { c.OwnerEmail, c.RevokeOnDelete = true, true })
	alice := s.data.createUser()
	id := s.ownersConnection(connector, alice)
	b, callback := s.startedAsWithEmail(alice, id, "alice@fake.example")
	return connector, id, b, callback
}

// TestRemovingTheAppsClientStopsWhenCallerCancelsWhileReadingAGrant verifies that caller
// cancellation during grant reads stops before revoking or deleting the client row.
func (s *AuthorizationsSuite) TestRemovingTheAppsClientStopsWhenCallerCancelsWhileReadingAGrant() {
	connector := s.customAtFake(func(c *core.CustomConnector) { c.RevokeOnDelete = true })
	ids := s.connectedAppConnections(connector, 2)
	before := s.provider.Hits(fakeprovider.PathRevoke)
	release := s.holdCredentials(ids[1])
	defer release()
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	var deleteQueries atomic.Int32
	s.onQueryRead(`DELETE FROM "connector_oauth_clients"`, func(qCtx context.Context) context.Context {
		deleteQueries.Add(1)
		return qCtx
	})
	answered := make(chan *httptest.ResponseRecorder, 1)
	go func() { answered <- s.serveDeleteAnswer(ctx, "/v1/agents/connectors/"+connector+"/oauth-client") }()

	s.awaitCredentialWaiter(ids[1])
	cancel()
	var answer *httptest.ResponseRecorder
	select {
	case answer = <-answered:
	case <-time.After(5 * time.Second):
		s.FailNow("DELETE did not stop promptly after caller canceled during grant read")
	}
	release()

	s.Equal(http.StatusInternalServerError, answer.Code, answer.Body.String())
	s.Contains(answer.Body.String(), `"code":"internal_error"`)
	s.Zero(deleteQueries.Load())
	s.Equal(before, s.provider.Hits(fakeprovider.PathRevoke))
	s.Equal(http.StatusOK, s.serverClient.do(http.MethodGet, "/v1/agents/connectors/"+connector+"/oauth-client", nil, nil))
	s.Empty(s.giveUpLines(connector))
	for _, id := range ids {
		s.Equal(ConnectionStatus(store.ConnectionConnected), s.get(id).Status, id)
	}
}

// TestRemovingTheAppsClientStopsQuietlyWhenCallerDeadlineExpires verifies that an expired caller
// deadline stops grant reads without logging a forced-delete timeout.
func (s *AuthorizationsSuite) TestRemovingTheAppsClientStopsQuietlyWhenCallerDeadlineExpires() {
	connector := s.customAtFake(func(c *core.CustomConnector) { c.RevokeOnDelete = true })
	ids := s.connectedAppConnections(connector, 1)
	release := s.holdCredentials(ids[0])
	defer release()
	ctx, cancel := context.WithTimeout(context.Background(), 200*time.Millisecond)
	defer cancel()

	answer := s.deleteWithin(ctx, "/v1/agents/connectors/"+connector+"/oauth-client", 5*time.Second)

	s.Equal(http.StatusInternalServerError, answer.Code, answer.Body.String())
	s.Contains(answer.Body.String(), `"code":"internal_error"`)
	s.Equal(http.StatusOK, s.serverClient.do(http.MethodGet, "/v1/agents/connectors/"+connector+"/oauth-client", nil, nil))
	s.Empty(s.giveUpLines(connector))
}

type shiftingDeadlineNilErrContext struct {
	context.Context
	deadline atomic.Pointer[time.Time]
}

func (c *shiftingDeadlineNilErrContext) Deadline() (time.Time, bool) {
	if deadline := c.deadline.Load(); deadline != nil {
		return *deadline, true
	}
	return c.Context.Deadline()
}

// TestRemovingTheAppsClientStopsQuietlyWhenCallerDeadlinePassesBeforeCtxErr verifies that
// revokeClientGrants stops without logging a forced-delete timeout when the caller's deadline
// passes during a grant read before ctx.Err flips.
func (s *AuthorizationsSuite) TestRemovingTheAppsClientStopsQuietlyWhenCallerDeadlinePassesBeforeCtxErr() {
	connector := s.customAtFake(func(c *core.CustomConnector) { c.RevokeOnDelete = true })
	ids := s.connectedAppConnections(connector, 2)
	before := s.provider.Hits(fakeprovider.PathRevoke)
	s.boundForcedDelete(time.Minute)
	future := time.Now().Add(30 * time.Second)
	ctx := &shiftingDeadlineNilErrContext{Context: context.Background()}
	ctx.deadline.Store(&future)
	s.beforeQueryOnce(`FROM "connector_definitions"`, func() {
		past := time.Now().Add(-time.Millisecond)
		ctx.deadline.Store(&past)
	})

	answer := s.deleteWithin(ctx, "/v1/agents/connectors/"+connector+"/oauth-client", 5*time.Second)

	s.Equal(http.StatusInternalServerError, answer.Code, answer.Body.String())
	s.Contains(answer.Body.String(), `"code":"internal_error"`)
	s.Equal(before, s.provider.Hits(fakeprovider.PathRevoke))
	s.Equal(http.StatusOK, s.serverClient.do(http.MethodGet, "/v1/agents/connectors/"+connector+"/oauth-client", nil, nil))
	s.Empty(s.giveUpLines(connector))
	for _, id := range ids {
		s.Equal(ConnectionStatus(store.ConnectionConnected), s.get(id).Status, id)
	}
}

// TestRemovingTheAppsClientWithoutOptInStopsBeforeReadingSecondRevisionOnCancel verifies that
// caller cancellation while reading a non-opt-in connector's first revision skips later revisions.
func (s *AuthorizationsSuite) TestRemovingTheAppsClientWithoutOptInStopsBeforeReadingSecondRevisionOnCancel() {
	connector := s.customAtFake(func(*core.CustomConnector) {})
	s.connectedAppConnections(connector, 1)
	s.revise(connector, func(m *core.Manifest) { m.Name = "Fake v2" })
	s.connectedAppConnections(connector, 1)
	before := s.provider.Hits(fakeprovider.PathRevoke)
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	s.beforeQueryOnce(`FROM "connector_definitions"`, cancel)

	// We seed a stale count so this check fails if during stops resetting expired.
	s.definitionReads.expired.Store(1)
	var answer *httptest.ResponseRecorder
	reads := s.definitionReads.during(connector, func() {
		answer = s.serveDeleteAnswer(ctx, "/v1/agents/connectors/"+connector+"/oauth-client")
	})

	s.Equal(http.StatusInternalServerError, answer.Code, answer.Body.String())
	s.Contains(answer.Body.String(), `"code":"internal_error"`)
	s.Equal(int64(1), reads)
	s.Zero(s.definitionReads.expired.Load())
	s.Equal(before, s.provider.Hits(fakeprovider.PathRevoke))
	s.Equal(http.StatusOK, s.serverClient.do(http.MethodGet, "/v1/agents/connectors/"+connector+"/oauth-client", nil, nil))
	s.Empty(s.giveUpLines(connector))
}

// When revoke_on_delete is false, caller cancellation stops the client delete and keeps the row because no grant is revoked.
func (s *AuthorizationsSuite) TestRemovingTheAppsClientWithoutOptInStopsDeleteWhenCallerHangsUp() {
	connector := s.customAtFake(func(*core.CustomConnector) {})
	s.connectedAppConnections(connector, 1)
	before := s.provider.Hits(fakeprovider.PathRevoke)
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	s.beforeQueryOnce(`DELETE FROM "connector_oauth_clients"`, cancel)

	answer := s.serveDeleteAnswer(ctx, "/v1/agents/connectors/"+connector+"/oauth-client")

	s.Equal(http.StatusInternalServerError, answer.Code, answer.Body.String())
	s.Contains(answer.Body.String(), `"code":"internal_error"`)
	s.Equal(before, s.provider.Hits(fakeprovider.PathRevoke))
	s.Equal(http.StatusOK, s.serverClient.do(http.MethodGet, "/v1/agents/connectors/"+connector+"/oauth-client", nil, nil))
}

// TestRemovingTheAppsClientWithUnreadableGrantStopsDeleteWhenCallerHangsUp verifies that an
// unreadable grant with an empty Scheme does not detach the client delete.
func (s *AuthorizationsSuite) TestRemovingTheAppsClientWithUnreadableGrantStopsDeleteWhenCallerHangsUp() {
	connector := s.customAtFake(func(c *core.CustomConnector) { c.RevokeOnDelete = true })
	ids := s.connectedAppConnections(connector, 1)
	s.sealUnderUnknownKey(ids[0])
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	s.beforeQueryOnce(`DELETE FROM "connector_oauth_clients"`, cancel)

	answer := s.serveDeleteAnswer(ctx, "/v1/agents/connectors/"+connector+"/oauth-client")

	s.Equal(http.StatusInternalServerError, answer.Code, answer.Body.String())
	s.Contains(answer.Body.String(), `"code":"internal_error"`)
	s.Equal(http.StatusOK, s.serverClient.do(http.MethodGet, "/v1/agents/connectors/"+connector+"/oauth-client", nil, nil))
	warnLine := s.unreadGrantLine(ids[0])
	s.Contains(warnLine, "level=WARN")
	s.Contains(warnLine, "app_id="+s.customerID())
}

// TestRemovingTheAppsClientWithOneUnreadableGrantStillRevokesAndDeletesTheRest verifies that a
// permanent decrypt error logs a warning and still revokes and deletes the remaining grants.
func (s *AuthorizationsSuite) TestRemovingTheAppsClientWithOneUnreadableGrantStillRevokesAndDeletesTheRest() {
	connector := s.customAtFake(func(c *core.CustomConnector) { c.RevokeOnDelete = true })
	ids := s.connectedAppConnections(connector, 2)
	s.sealUnderUnknownKey(ids[0])
	before := s.provider.Hits(fakeprovider.PathRevoke)

	answer := s.serveDeleteAnswer(context.Background(), "/v1/agents/connectors/"+connector+"/oauth-client")

	s.Require().Equal(http.StatusNoContent, answer.Code, answer.Body.String())
	s.Equal(before+1, s.provider.Hits(fakeprovider.PathRevoke))
	s.Equal(ConnectionStatus(store.ConnectionConnected), s.get(ids[0]).Status)
	s.Equal(ConnectionStatus(store.ConnectionNeedsReauthorization), s.get(ids[1]).Status)
	s.Equal(http.StatusNotFound, s.serverClient.do(http.MethodGet, "/v1/agents/connectors/"+connector+"/oauth-client", nil, nil))
	warnLine := s.unreadGrantLine(ids[0])
	s.Contains(warnLine, "level=WARN")
	s.Contains(warnLine, "app_id="+s.customerID())
}

func (s *AuthorizationsSuite) unreadGrantLine(id string) string {
	var found []string
	for line := range strings.Lines(s.logged.String()) {
		if strings.Contains(line, `msg="could not read whether a connection's grant is revoked"`) &&
			strings.Contains(line, "read the tokens of connection "+id) {
			found = append(found, line)
		}
	}
	s.Require().Len(found, 1)
	return found[0]
}

// TestRemovingTheAppsClientStopsBeforeReadingDefinitionsWhenCallerCancelsBeforeListing verifies
// that listing the client's grants stays on caller ctx.
func (s *AuthorizationsSuite) TestRemovingTheAppsClientStopsBeforeReadingDefinitionsWhenCallerCancelsBeforeListing() {
	connector := s.customAtFake(func(c *core.CustomConnector) { c.RevokeOnDelete = true })
	s.connectedAppConnections(connector, 2)
	before := s.provider.Hits(fakeprovider.PathRevoke)
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	var listCanceled atomic.Bool
	s.onQueryRead("cc.client_registration =", func(qCtx context.Context) context.Context {
		cancel()
		select {
		case <-qCtx.Done():
			listCanceled.Store(true)
		case <-time.After(50 * time.Millisecond):
		}
		return qCtx
	})

	var answer *httptest.ResponseRecorder
	reads := s.definitionReads.during(connector, func() {
		answer = s.serveDeleteAnswer(ctx, "/v1/agents/connectors/"+connector+"/oauth-client")
	})

	s.Equal(http.StatusInternalServerError, answer.Code, answer.Body.String())
	s.Contains(answer.Body.String(), `"code":"internal_error"`)
	s.True(listCanceled.Load())
	s.Zero(reads)
	s.Equal(before, s.provider.Hits(fakeprovider.PathRevoke))
	s.Equal(http.StatusOK, s.serverClient.do(http.MethodGet, "/v1/agents/connectors/"+connector+"/oauth-client", nil, nil))
}

// A stuck credential lock stops grant reads at forcedDeleteWait before reading later manifest revisions.
// The delete returns 503 without revoking earlier grants or deleting the client.
func (s *AuthorizationsSuite) TestRemovingTheAppsClientTimesOutStuckGrantReadWithoutRevokingOrDeleting() {
	connector := s.customAtFake(func(c *core.CustomConnector) { c.RevokeOnDelete = true })
	ids := s.connectedAppConnections(connector, 2)
	s.revise(connector, func(m *core.Manifest) { m.Name, m.RevokeOnDelete = "Fake v2", true })
	ids = append(ids, s.connectedAppConnections(connector, 1)[0])
	before := s.provider.Hits(fakeprovider.PathRevoke)
	s.boundForcedDelete(800 * time.Millisecond)
	release := s.holdCredentials(ids[1])
	defer release()

	var answer *httptest.ResponseRecorder
	reads := s.definitionReads.during(connector, func() {
		answer = s.deleteWithin(context.Background(), "/v1/agents/connectors/"+connector+"/oauth-client", 5*time.Second)
	})

	s.Require().Equal(http.StatusServiceUnavailable, answer.Code, answer.Body.String())
	s.Contains(answer.Body.String(), `"code":"unavailable"`)
	s.Contains(answer.Body.String(), `"the router could not read all connections of the connector with ID \"`+connector+`\" in time: try again"`)
	s.Equal(int64(1), reads, "only revision 1 should query connector_definitions before the timeout stops the loop")
	s.Equal(before, s.provider.Hits(fakeprovider.PathRevoke))
	for _, id := range ids {
		s.Equal(ConnectionStatus(store.ConnectionConnected), s.get(id).Status, id)
	}
	s.Equal(http.StatusOK, s.serverClient.do(http.MethodGet, "/v1/agents/connectors/"+connector+"/oauth-client", nil, nil))
	giveUp := s.giveUpLines(connector)
	s.Require().Len(giveUp, 1)
	s.Contains(giveUp[0], "app_id="+s.customerID())
	warnLine := s.unreadGrantLine(ids[1])
	s.Contains(warnLine, "level=WARN")
	s.Contains(warnLine, "app_id="+s.customerID())
	s.Contains(s.logged.String(), "stop reading grants before connection "+ids[2]+" (1 remaining)")
}

// TestRemovingTheAppsClientSharesForcedDeleteDeadlineBetweenListingAndGrantReads verifies that
// lock wait, SelectGrantedOfClient, and readRevocableGrants share one forcedDeleteWait deadline.
func (s *AuthorizationsSuite) TestRemovingTheAppsClientSharesForcedDeleteDeadlineBetweenListingAndGrantReads() {
	connector := s.customAtFake(func(c *core.CustomConnector) { c.RevokeOnDelete = true })
	ids := s.connectedAppConnections(connector, 1)
	const budget = 1500 * time.Millisecond
	s.boundForcedDelete(budget)
	releaseLock := s.holdOAuthClientLock(connector)
	defer releaseLock()
	releaseCreds := s.holdCredentials(ids[0])
	defer releaseCreds()
	var listDeadline, readsDeadline time.Time
	var listOK, readsOK bool
	var mu sync.Mutex
	s.onQueryRead("cc.client_registration =", func(ctx context.Context) context.Context {
		dl, ok := ctx.Deadline()
		mu.Lock()
		listDeadline, listOK = dl, ok
		mu.Unlock()
		s.onQueryRead(`FROM "connector_definitions"`, func(ctx context.Context) context.Context {
			dl, ok := ctx.Deadline()
			mu.Lock()
			if !readsOK {
				readsDeadline, readsOK = dl, ok
			}
			mu.Unlock()
			return ctx
		})
		return ctx
	})

	answered := make(chan *httptest.ResponseRecorder, 1)
	go func() {
		answered <- s.deleteWithin(context.Background(), "/v1/agents/connectors/"+connector+"/oauth-client", 5*time.Second)
	}()
	s.awaitOAuthClientWaiter(connector)
	time.Sleep(50 * time.Millisecond)
	unlockedAt := time.Now()
	releaseLock()

	var answer *httptest.ResponseRecorder
	select {
	case answer = <-answered:
	case <-time.After(5 * time.Second):
		s.FailNow("DELETE did not return after lock release")
	}

	s.Equal(http.StatusServiceUnavailable, answer.Code, answer.Body.String())
	s.Contains(answer.Body.String(), `"code":"unavailable"`)
	s.Contains(answer.Body.String(), `"the router could not read all connections of the connector with ID \"`+connector+`\" in time: try again"`)
	mu.Lock()
	gotListOK, gotReadsOK := listOK, readsOK
	gotListDeadline, gotReadsDeadline := listDeadline, readsDeadline
	mu.Unlock()
	s.Require().True(gotListOK && gotReadsOK)
	s.True(gotListDeadline.Before(unlockedAt.Add(budget)), "lock wait (%v) and grant listing (%v) must share one deadline", unlockedAt.Add(budget), gotListDeadline)
	s.Equal(gotListDeadline, gotReadsDeadline)
	s.Equal(http.StatusOK, s.serverClient.do(http.MethodGet, "/v1/agents/connectors/"+connector+"/oauth-client", nil, nil))
	s.Len(s.giveUpLines(connector), 1)
}

// TestRemovingTheAppsClientTimesOutStuckPostRevokeDeleteWithinBound verifies that the detached
// client row delete is bounded by forcedDeleteWait.
func (s *AuthorizationsSuite) TestRemovingTheAppsClientTimesOutStuckPostRevokeDeleteWithinBound() {
	connector := s.customAtFake(func(c *core.CustomConnector) { c.RevokeOnDelete = true })
	ids := s.connectedAppConnections(connector, 1)
	before := s.provider.Hits(fakeprovider.PathRevoke)
	s.boundForcedDelete(1 * time.Second)
	s.onQueryRead(`DELETE FROM "connector_oauth_clients"`, func(ctx context.Context) context.Context {
		<-ctx.Done()
		return ctx
	})

	answer := s.deleteWithin(context.Background(), "/v1/agents/connectors/"+connector+"/oauth-client", 5*time.Second)

	s.Equal(http.StatusInternalServerError, answer.Code, answer.Body.String())
	s.Contains(answer.Body.String(), `"code":"internal_error"`)
	s.Equal(before+1, s.provider.Hits(fakeprovider.PathRevoke))
	s.Equal(ConnectionStatus(store.ConnectionNeedsReauthorization), s.get(ids[0]).Status)
	s.onQueryRead("", nil)
	s.Equal(http.StatusOK, s.serverClient.do(http.MethodGet, "/v1/agents/connectors/"+connector+"/oauth-client", nil, nil))
}

// TestRemovingTheAppsClientTimesOutStuckGrantListing verifies that SelectGrantedOfClient honors
// forcedDeleteWait.
func (s *AuthorizationsSuite) TestRemovingTheAppsClientTimesOutStuckGrantListing() {
	connector := s.customAtFake(func(c *core.CustomConnector) { c.RevokeOnDelete = true })
	s.connectedAppConnections(connector, 1)
	s.boundForcedDelete(300 * time.Millisecond)
	s.onQueryRead("cc.client_registration =", func(ctx context.Context) context.Context {
		<-ctx.Done()
		return ctx
	})

	answer := s.deleteWithin(context.Background(), "/v1/agents/connectors/"+connector+"/oauth-client", 5*time.Second)

	s.Equal(http.StatusServiceUnavailable, answer.Code, answer.Body.String())
	s.Contains(answer.Body.String(), `"code":"unavailable"`)
	s.Contains(answer.Body.String(), `"the router could not read all connections of the connector with ID \"`+connector+`\" in time: try again"`)
	s.onQueryRead("", nil)
	s.Equal(http.StatusOK, s.serverClient.do(http.MethodGet, "/v1/agents/connectors/"+connector+"/oauth-client", nil, nil))
	s.assertForcedDeleteWarnLine(oauthClientListTimeoutLog, connector)
}

// TestDeletingAUsersConnectionsTimesOutStuckGrantReadAndDeletesUser verifies that a grant-read
// timeout at forcedDeleteWait still deletes the user on the caller ctx and revokes read grants.
func (s *AuthorizationsSuite) TestDeletingAUsersConnectionsTimesOutStuckGrantReadAndDeletesUser() {
	alice := s.data.createUser()
	ids := []string{
		s.usersConnection(alice, s.provider.URL+fakeprovider.PathRevoke, optInRevoke),
		s.usersConnection(alice, s.provider.URL+fakeprovider.PathRevoke, optInRevoke),
		s.usersConnection(alice, s.provider.URL+fakeprovider.PathRevoke, optInRevoke),
	}
	before := s.provider.Hits(fakeprovider.PathRevoke)
	s.boundForcedDelete(800 * time.Millisecond)
	release := s.holdCredentials(ids[1])
	defer release()

	answer := s.deleteWithin(context.Background(), "/v1/agents/users/"+alice.userID+"/connections", 5*time.Second)

	s.Require().Equal(http.StatusNoContent, answer.Code, answer.Body.String())
	s.Equal(before+1, s.provider.Hits(fakeprovider.PathRevoke))
	for _, id := range ids {
		s.Equal(http.StatusNotFound, s.serverClient.actingFor(alice).do(http.MethodGet, "/v1/agents/connections/"+id, nil, nil), id)
	}
	logs := s.logged.String()
	s.Contains(logs, "read the tokens of connection "+ids[1])
	s.Contains(logs, "context deadline exceeded")
	s.Contains(logs, "stop reading grants before connection "+ids[2]+" (1 remaining)")
}

// TestDeletingAUsersConnectionsStopsWhenCallerCancelsWhileReadingAGrant verifies that caller
// cancellation stops grant reads and skips DeleteUser.
func (s *AuthorizationsSuite) TestDeletingAUsersConnectionsStopsWhenCallerCancelsWhileReadingAGrant() {
	alice := s.data.createUser()
	ids := []string{
		s.usersConnection(alice, s.provider.URL+fakeprovider.PathRevoke, optInRevoke),
		s.usersConnection(alice, s.provider.URL+fakeprovider.PathRevoke, optInRevoke),
	}
	before := s.provider.Hits(fakeprovider.PathRevoke)
	release := s.holdCredentials(ids[1])
	defer release()
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	answered := make(chan *httptest.ResponseRecorder, 1)
	go func() { answered <- s.serveDeleteAnswer(ctx, "/v1/agents/users/"+alice.userID+"/connections") }()

	s.awaitCredentialWaiter(ids[1])
	cancel()
	var answer *httptest.ResponseRecorder
	select {
	case answer = <-answered:
	case <-time.After(5 * time.Second):
		s.FailNow("DELETE did not stop promptly after caller canceled during grant read")
	}
	release()

	s.Equal(http.StatusInternalServerError, answer.Code, answer.Body.String())
	s.Contains(answer.Body.String(), `"code":"internal_error"`)
	s.Equal(before, s.provider.Hits(fakeprovider.PathRevoke))
	for _, id := range ids {
		s.Equal(http.StatusOK, s.serverClient.actingFor(alice).do(http.MethodGet, "/v1/agents/connections/"+id, nil, nil), id)
	}
}

// TestDeletingAUsersConnectionsTimesOutStuckGrantListing verifies that SelectGrantedOfUser honors
// forcedDeleteWait.
func (s *AuthorizationsSuite) TestDeletingAUsersConnectionsTimesOutStuckGrantListing() {
	alice := s.data.createUser()
	id := s.usersConnection(alice, s.provider.URL+fakeprovider.PathRevoke, optInRevoke)
	s.boundForcedDelete(300 * time.Millisecond)
	s.onQueryRead("cc.deleted_at IS NULL", func(ctx context.Context) context.Context {
		<-ctx.Done()
		return ctx
	})

	answer := s.deleteWithin(context.Background(), "/v1/agents/users/"+alice.userID+"/connections", 5*time.Second)

	s.Equal(http.StatusInternalServerError, answer.Code, answer.Body.String())
	s.Contains(answer.Body.String(), `"code":"internal_error"`)
	s.onQueryRead("", nil)
	s.Equal(http.StatusOK, s.serverClient.actingFor(alice).do(http.MethodGet, "/v1/agents/connections/"+id, nil, nil))
}

// TestMarkRevokedRunsConcurrentlyAndStopsAtRevokeBudgetAfterCallerCancels verifies that a locked
// connection does not hang markRevoked or block marking the remaining connections after hang-up.
func (s *AuthorizationsSuite) TestMarkRevokedRunsConcurrentlyAndStopsAtRevokeBudgetAfterCallerCancels() {
	connector := s.customAtFake(func(c *core.CustomConnector) { c.RevokeOnDelete = true })
	ids := s.connectedAppConnections(connector, 2)
	conns := []store.ConnectorConnection{
		{CustomerID: s.customerID(), ID: ids[0]},
		{CustomerID: s.customerID(), ID: ids[1]},
	}
	s.boundRevoke(800 * time.Millisecond)
	release := s.holdCredentials(ids[0])
	defer release()
	ctx, cancel := context.WithCancel(WithLoggedApp(context.Background(), s.customerID(), "test-key"))
	cancel()

	done := make(chan struct{})
	go func() {
		defer close(done)
		s.router.markRevoked(ctx, conns, nil)
	}()
	select {
	case <-done:
	case <-time.After(5 * time.Second):
		s.FailNow("markRevoked did not return within 5s")
	}

	s.Equal(ConnectionStatus(store.ConnectionConnected), s.get(ids[0]).Status)
	s.Equal(ConnectionStatus(store.ConnectionNeedsReauthorization), s.get(ids[1]).Status)
	line := s.logged.line(s.T(), markFailed, ids[0])
	s.Contains(line, "level=ERROR")
	s.Contains(line, "app_id="+s.customerID())
	s.Contains(line, "context deadline exceeded")
	s.Empty(s.logged.lines(markFailed, ids[1]))
}

func (s *AuthorizationsSuite) deleteWithin(ctx context.Context, path string, limit time.Duration) *httptest.ResponseRecorder {
	answered := make(chan *httptest.ResponseRecorder, 1)
	go func() { answered <- s.serveDeleteAnswer(ctx, path) }()
	select {
	case answer := <-answered:
		return answer
	case <-time.After(limit):
		s.FailNow("DELETE " + path + " did not answer within " + limit.String())
		return nil
	}
}

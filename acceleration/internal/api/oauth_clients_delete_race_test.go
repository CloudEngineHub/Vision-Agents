//go:build integration

package api

import (
	"bytes"
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"net/url"
	"runtime"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"testing/fstest"
	"time"

	"github.com/uptrace/bun"

	"github.com/GetStream/Vision-Agents/acceleration/internal/auth"
	"github.com/GetStream/Vision-Agents/acceleration/internal/connectors/core"
	"github.com/GetStream/Vision-Agents/acceleration/internal/connectors/credentialstores/pgsealed"
	"github.com/GetStream/Vision-Agents/acceleration/internal/connectors/fakeprovider"
	"github.com/GetStream/Vision-Agents/acceleration/internal/connectors/providers"
	"github.com/GetStream/Vision-Agents/acceleration/internal/connectors/schemes/bearer"
	"github.com/GetStream/Vision-Agents/acceleration/internal/connectors/schemes/oauth2code"
	"github.com/GetStream/Vision-Agents/acceleration/internal/quote"
	"github.com/GetStream/Vision-Agents/acceleration/internal/store"
)

func (s *AuthorizationsSuite) assertNonCustomerClientDeleteReturns404(registration core.ClientRegistrationMethod, providerAppID string) {
	connector := s.customAtFake(func(c *core.CustomConnector) { c.RevokeOnDelete = true })
	id := s.connectedAppConnections(connector, 1)[0]
	before := s.provider.Hits(fakeprovider.PathRevoke)
	_, err := s.store.GlobalDB().ExecContext(context.Background(),
		`UPDATE connector_oauth_clients SET registration = ?, provider_app_id = ? WHERE customer_id = ? AND connector_id = ?`,
		registration, providerAppID, s.customerID(), connector)
	s.Require().NoError(err)
	var beforeStored StoredConnectorOAuthClient
	s.Require().Equal(http.StatusOK, s.serverClient.do(http.MethodGet, oauthClientPath(connector), nil, &beforeStored))
	var listQueries, deleteQueries atomic.Int32
	s.onQueryRead("cc.client_registration =", func(ctx context.Context) context.Context {
		listQueries.Add(1)
		return ctx
	})
	s.beforeQueryOnce(`DELETE FROM "connector_oauth_clients"`, func() {
		deleteQueries.Add(1)
	})

	answer := s.serveDeleteAnswer(context.Background(), oauthClientPath(connector))

	s.assertOAuthClientNotFound(connector, answer)
	s.Zero(listQueries.Load())
	s.Zero(deleteQueries.Load())
	s.Equal(before, s.provider.Hits(fakeprovider.PathRevoke))
	s.Equal(ConnectionStatus(store.ConnectionConnected), s.get(id).Status)
	var got StoredConnectorOAuthClient
	s.Require().Equal(http.StatusOK, s.serverClient.do(http.MethodGet, oauthClientPath(connector), nil, &got))
	s.Equal(beforeStored, got)
}

func (s *AuthorizationsSuite) assertOAuthClientNotFound(connector string, answer *httptest.ResponseRecorder) {
	s.T().Helper()
	s.Equal(http.StatusNotFound, answer.Code, answer.Body.String())
	var resp ErrorResponse
	s.Require().NoError(json.Unmarshal(answer.Body.Bytes(), &resp), answer.Body.String())
	s.Equal(ErrorDetail{
		Message: `no OAuth client is set for the connector with ID "` + connector + `"`,
		Type:    "not_found",
		Code:    "not_found",
		DocURL:  "https://getstream.io/agents/docs/api/errors/#not_found",
	}, resp.Error)
}

type afterSelect struct{ step atomic.Pointer[queryStep] }

func (*afterSelect) BeforeQuery(ctx context.Context, _ *bun.QueryEvent) context.Context {
	return ctx
}

func (a *afterSelect) AfterQuery(_ context.Context, event *bun.QueryEvent) {
	if step := a.step.Load(); step != nil && strings.HasPrefix(event.Query, "SELECT ") &&
		strings.Contains(event.Query, step.marker) && a.step.CompareAndSwap(step, nil) {
		step.run()
	}
}

func (s *AuthorizationsSuite) afterSelectOnce(value string, run func()) {
	s.afterSelect.step.Store(&queryStep{marker: value, run: run})
	s.T().Cleanup(func() { s.afterSelect.step.Store(nil) })
}

func (s *AuthorizationsSuite) waitNextMicrosecond(after time.Time) {
	s.T().Helper()
	deadline := time.Now().Add(time.Second)
	for !time.Now().UTC().Truncate(time.Microsecond).After(after) {
		if time.Now().After(deadline) {
			s.FailNow("clock did not advance past previous updated_at")
		}
		runtime.Gosched()
	}
}

func (s *AuthorizationsSuite) assertNonRevokingDeletePreservesPut(connector string, replacement ConnectorOAuthClientRequest, verify func(StoredConnectorOAuthClient)) {
	s.T().Helper()
	var initial StoredConnectorOAuthClient
	s.Require().Equal(http.StatusOK, s.serverClient.do(http.MethodGet, oauthClientPath(connector), nil, &initial))
	var hookRan atomic.Bool
	var putStatus atomic.Int32
	var replaced ConnectorOAuthClient
	s.beforeQueryOnce(`DELETE FROM "connector_oauth_clients"`, func() {
		hookRan.Store(true)
		s.waitNextMicrosecond(initial.UpdatedAt)
		putStatus.Store(int32(s.serverClient.do(http.MethodPut, oauthClientPath(connector), replacement, &replaced)))
	})

	answer := s.serveDeleteAnswer(context.Background(), oauthClientPath(connector))

	s.Require().Equal(http.StatusNoContent, answer.Code, answer.Body.String())
	s.Require().True(hookRan.Load(), "DELETE query did not run")
	s.Require().Equal(http.StatusOK, int(putStatus.Load()))
	var got StoredConnectorOAuthClient
	s.Require().Equal(http.StatusOK, s.serverClient.do(http.MethodGet, oauthClientPath(connector), nil, &got))
	s.Equal(replaced.ClientID, got.ClientID)
	s.Equal(replaced.ProviderAppID, got.ProviderAppID)
	s.Equal(replaced.UpdatedAt, got.UpdatedAt)
	s.True(got.UpdatedAt.After(initial.UpdatedAt))
	if verify != nil {
		verify(got)
	}
}

func (s *AuthorizationsSuite) assertClientSecretStored(connector, clientID, secret string) {
	s.T().Helper()
	found, ok, err := ConnectorClients(s.store, s.sealer, nil, func(string) string { return "" })(
		context.Background(), core.ConnectionRef{CustomerID: s.customerID()}, core.ResolvedManifest{ConnectorID: connector}, core.ClientCustomer)
	s.Require().NoError(err)
	s.True(ok)
	s.Equal(oauth2code.Client{ID: clientID, Secret: secret}, found)
}

func (s *AuthorizationsSuite) TestRemovingTheAppsClientWithoutOptInPreservesReplacementClient() {
	connector, _ := s.clientConnection(s.provider.URL+fakeprovider.PathRevoke, "")
	replacement := ConnectorOAuthClientRequest{ClientID: "replacement-" + s.utils.uuid(), ClientSecret: "secret-" + s.utils.uuid()}

	s.assertNonRevokingDeletePreservesPut(connector, replacement, nil)
}

func (s *AuthorizationsSuite) TestRemovingTheAppsClientWithoutOptInPreservesRotatedClient() {
	connector, _ := s.clientConnection(s.provider.URL+fakeprovider.PathRevoke, "")
	secret := "rotated-" + s.utils.uuid()
	replacement := ConnectorOAuthClientRequest{ClientID: s.provider.ClientID, ClientSecret: secret}

	s.assertNonRevokingDeletePreservesPut(connector, replacement, func(StoredConnectorOAuthClient) {
		s.assertClientSecretStored(connector, s.provider.ClientID, secret)
	})
}

func (s *AuthorizationsSuite) TestRemovingTheAppsClientWithZeroGrantsPreservesReplacementClient() {
	connector := s.customAtFake(func(c *core.CustomConnector) { c.RevokeOnDelete = true })
	before := s.provider.Hits(fakeprovider.PathRevoke)
	replacement := ConnectorOAuthClientRequest{ClientID: "replacement-" + s.utils.uuid(), ClientSecret: "secret-" + s.utils.uuid()}

	s.assertNonRevokingDeletePreservesPut(connector, replacement, nil)
	s.Equal(before, s.provider.Hits(fakeprovider.PathRevoke))
}

func (s *AuthorizationsSuite) assertDeleteStopsWhenCallerHangsUp(connector string) {
	s.T().Helper()
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	s.beforeQueryOnce(`DELETE FROM "connector_oauth_clients"`, cancel)

	answer := s.serveDeleteAnswer(ctx, oauthClientPath(connector))

	s.Equal(http.StatusInternalServerError, answer.Code, answer.Body.String())
	s.Contains(answer.Body.String(), `"code":"internal_error"`)
}

func (s *AuthorizationsSuite) TestRemovingTheAppsClientWithZeroGrantsPreservesRotatedClient() {
	connector := s.customAtFake(func(c *core.CustomConnector) { c.RevokeOnDelete = true })
	before := s.provider.Hits(fakeprovider.PathRevoke)
	secret := "rotated-" + s.utils.uuid()
	replacement := ConnectorOAuthClientRequest{ClientID: s.provider.ClientID, ClientSecret: secret}

	s.assertNonRevokingDeletePreservesPut(connector, replacement, func(StoredConnectorOAuthClient) {
		s.assertClientSecretStored(connector, s.provider.ClientID, secret)
	})
	s.Equal(before, s.provider.Hits(fakeprovider.PathRevoke))
}

func (s *AuthorizationsSuite) TestRemovingTheAppsClientWithZeroGrantsStopsDeleteWhenCallerHangsUp() {
	connector := s.customAtFake(func(c *core.CustomConnector) { c.RevokeOnDelete = true })
	before := s.provider.Hits(fakeprovider.PathRevoke)

	s.assertDeleteStopsWhenCallerHangsUp(connector)

	s.Equal(before, s.provider.Hits(fakeprovider.PathRevoke))
	s.Equal(http.StatusOK, s.serverClient.do(http.MethodGet, oauthClientPath(connector), nil, nil))
}

func (s *AuthorizationsSuite) assertSwitchedAwayDeletePreservesPut(replacement ConnectorOAuthClientRequest, verify func(StoredConnectorOAuthClient)) {
	connector := s.operatorCustomerRevokingConnector()
	id := s.appConnection(connector)
	s.withFakeClient(connector)
	s.connect(id)
	hitsAfterReconnect := s.reconnectOperatorBetweenListAndRead([]string{id})

	s.assertNonRevokingDeletePreservesPut(connector, replacement, verify)
	s.Equal(hitsAfterReconnect(), s.provider.Hits(fakeprovider.PathRevoke))
	stored, err := s.store.ConnectorConnections.Get(context.Background(), s.customerID(), id)
	s.Require().NoError(err)
	s.Equal(core.ClientOperator, stored.Client.Registration)
	s.Equal(ConnectionStatus(store.ConnectionConnected), s.get(id).Status)
}

func (s *AuthorizationsSuite) TestRemovingTheAppsClientWhenAllConnectionsSwitchedAwayPreservesReplacementClient() {
	replacement := ConnectorOAuthClientRequest{ClientID: "replacement-" + s.utils.uuid(), ClientSecret: "secret-" + s.utils.uuid()}
	s.assertSwitchedAwayDeletePreservesPut(replacement, nil)
}

func (s *AuthorizationsSuite) TestRemovingTheAppsClientWhenAllConnectionsSwitchedAwayPreservesRotatedClient() {
	secret := "rotated-" + s.utils.uuid()
	replacement := ConnectorOAuthClientRequest{ClientID: s.provider.ClientID, ClientSecret: secret}
	s.assertSwitchedAwayDeletePreservesPut(replacement, func(got StoredConnectorOAuthClient) {
		s.assertClientSecretStored(got.ConnectorID, s.provider.ClientID, secret)
	})
}

func (s *AuthorizationsSuite) TestRemovingAProviderAppWithoutAClientPreservesReplacement() {
	s.Require().NoError(s.store.ConnectorDefinitions.Seed(context.Background(), providers.FS))
	s.Require().Equal(http.StatusCreated, s.serverClient.do(http.MethodPut, oauthClientPath("linq"),
		ConnectorOAuthClientRequest{ProviderAppID: "line-" + s.utils.uuid(), SigningSecret: "whsec_" + s.utils.uuid()}, nil))
	var listQueries atomic.Int32
	s.onQueryRead("cc.client_registration =", func(ctx context.Context) context.Context {
		listQueries.Add(1)
		return ctx
	})
	newApp, newSigning := "line-"+s.utils.uuid(), "whsec_"+s.utils.uuid()
	replacement := ConnectorOAuthClientRequest{ProviderAppID: newApp, SigningSecret: newSigning}

	s.assertNonRevokingDeletePreservesPut("linq", replacement, func(StoredConnectorOAuthClient) {
		_, secret, err := ProviderApp(context.Background(), s.store, s.sealer, nil, "linq", newApp)
		s.Require().NoError(err)
		s.Equal(newSigning, secret)
	})
	s.Zero(listQueries.Load())
}

func (s *AuthorizationsSuite) TestRemovingAProviderAppWithoutAClientPreservesRotatedSigningSecret() {
	s.Require().NoError(s.store.ConnectorDefinitions.Seed(context.Background(), providers.FS))
	app := "line-" + s.utils.uuid()
	s.Require().Equal(http.StatusCreated, s.serverClient.do(http.MethodPut, oauthClientPath("linq"),
		ConnectorOAuthClientRequest{ProviderAppID: app, SigningSecret: "whsec_" + s.utils.uuid()}, nil))
	var listQueries atomic.Int32
	s.onQueryRead("cc.client_registration =", func(ctx context.Context) context.Context {
		listQueries.Add(1)
		return ctx
	})
	rotatedSigning := "whsec_" + s.utils.uuid()
	replacement := ConnectorOAuthClientRequest{ProviderAppID: app, SigningSecret: rotatedSigning}

	s.assertNonRevokingDeletePreservesPut("linq", replacement, func(StoredConnectorOAuthClient) {
		_, secret, err := ProviderApp(context.Background(), s.store, s.sealer, nil, "linq", app)
		s.Require().NoError(err)
		s.Equal(rotatedSigning, secret)
	})
	s.Zero(listQueries.Load())
}

func (s *AuthorizationsSuite) TestRemovingAProviderAppWithoutAClientStopsDeleteWhenCallerHangsUp() {
	s.Require().NoError(s.store.ConnectorDefinitions.Seed(context.Background(), providers.FS))
	app := "line-" + s.utils.uuid()
	signing := "whsec_" + s.utils.uuid()
	s.Require().Equal(http.StatusCreated, s.serverClient.do(http.MethodPut, oauthClientPath("linq"),
		ConnectorOAuthClientRequest{ProviderAppID: app, SigningSecret: signing}, nil))
	var listQueries atomic.Int32
	s.onQueryRead("cc.client_registration =", func(ctx context.Context) context.Context {
		listQueries.Add(1)
		return ctx
	})

	s.assertDeleteStopsWhenCallerHangsUp("linq")

	s.Zero(listQueries.Load())
	var got StoredConnectorOAuthClient
	s.Require().Equal(http.StatusOK, s.serverClient.do(http.MethodGet, oauthClientPath("linq"), nil, &got))
	s.Equal(app, got.ProviderAppID)
	_, secret, err := ProviderApp(context.Background(), s.store, s.sealer, nil, "linq", app)
	s.Require().NoError(err)
	s.Equal(signing, secret)
}

func (s *AuthorizationsSuite) TestRemovingAMissingClientPreservesConcurrentInsertAndReturns404() {
	connector := s.customAtFake(func(c *core.CustomConnector) { c.RevokeOnDelete = true })
	s.Require().NoError(s.store.ConnectorOAuthClients.Delete(context.Background(), s.customerID(), connector, core.ClientCustomer))
	s.Require().Equal(http.StatusNotFound, s.serverClient.do(http.MethodGet, oauthClientPath(connector), nil, nil))
	var deleteQueries atomic.Int32
	var putStatus atomic.Int32
	var created ConnectorOAuthClient
	s.beforeQueryOnce(`DELETE FROM "connector_oauth_clients"`, func() {
		deleteQueries.Add(1)
	})
	s.afterSelectOnce(`FROM "connector_oauth_clients"`, func() {
		putStatus.Store(int32(s.serverClient.do(http.MethodPut, oauthClientPath(connector),
			ConnectorOAuthClientRequest{ClientID: "inserted-" + s.utils.uuid(), ClientSecret: "secret-" + s.utils.uuid()}, &created)))
	})

	answer := s.serveDeleteAnswer(context.Background(), oauthClientPath(connector))

	s.assertOAuthClientNotFound(connector, answer)
	s.Require().Equal(http.StatusCreated, int(putStatus.Load()))
	s.Zero(deleteQueries.Load())
	var got StoredConnectorOAuthClient
	s.Require().Equal(http.StatusOK, s.serverClient.do(http.MethodGet, oauthClientPath(connector), nil, &got))
	s.Equal(created.ClientID, got.ClientID)
	s.Equal(created.UpdatedAt, got.UpdatedAt)
}

func (s *AuthorizationsSuite) TestRemovingAManagedClientWithMatchingClientIDReturns404WithoutRevoking() {
	s.assertNonCustomerClientDeleteReturns404(core.ClientManaged, "app-"+s.utils.uuid())
}

func (s *AuthorizationsSuite) TestRemovingAnOperatorClientWithMatchingClientIDReturns404WithoutRevoking() {
	s.assertNonCustomerClientDeleteReturns404(core.ClientOperator, "")
}

// checkOAuthClientWaiter reports whether Postgres shows another session retrying the OAuth client
// lock (846) for connector, either exclusively or (while an exclusive lock is held) shared.
func (s *AuthorizationsSuite) checkOAuthClientWaiter(connector string) (bool, error) {
	classID, objID := store.OAuthClientLockKey(s.customerID(), connector)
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
			AND (a.query = format('SELECT pg_try_advisory_lock((%s)::integer, (%s)::integer)', (?)::integer, (?)::integer)
				OR (h.mode = 'ExclusiveLock' AND a.query = format('SELECT pg_try_advisory_lock_shared((%s)::integer, (%s)::integer)', (?)::integer, (?)::integer))))`,
		classID, objID, classID, objID, classID, objID).Scan(&waiting)
	return waiting, err
}

// hasOAuthClientWaiter reports whether Postgres shows another session retrying the OAuth client
// lock (846) for connector, failing the test if the lookup query errors.
func (s *AuthorizationsSuite) hasOAuthClientWaiter(connector string) bool {
	waiting, err := s.checkOAuthClientWaiter(connector)
	s.Require().NoError(err)
	return waiting
}

// awaitOAuthClientWaiter polls Postgres until another session retries the OAuth client lock (846)
// for connector, so race tests release or cancel only after contention starts.
func (s *AuthorizationsSuite) awaitOAuthClientWaiter(connector string) {
	var queryErr error
	s.Require().Eventually(func() bool {
		waiting, err := s.checkOAuthClientWaiter(connector)
		if err != nil {
			queryErr = err
			return true
		}
		return waiting
	}, 10*time.Second, 10*time.Millisecond)
	s.Require().NoError(queryErr)
}

func (s *AuthorizationsSuite) startedCallback(id string) (*browser, *url.URL) {
	b := s.browser()
	return b, s.consent(b.handOff(s.start(id)))
}

// pauseFirstGrantAudit pauses a consent or an import at the audit row of the new grant, after the
// credentials are committed and the credential lock is released.
func (s *AuthorizationsSuite) pauseFirstGrantAudit() (<-chan struct{}, func()) {
	return s.pauseFirstQuery(`INSERT INTO "connector_audit" `)
}

func (s *AuthorizationsSuite) pauseFirstQuery(marker string) (<-chan struct{}, func()) {
	entered, release := make(chan struct{}), make(chan struct{})
	var paused atomic.Bool
	var releaseOnce sync.Once
	unblock := func() { releaseOnce.Do(func() { close(release) }) }
	s.T().Cleanup(unblock)
	s.onQueryRead(marker, func(ctx context.Context) context.Context {
		if paused.CompareAndSwap(false, true) {
			close(entered)
			<-release
		}
		return ctx
	})
	return entered, unblock
}

func (s *AuthorizationsSuite) TestRemovingTheAppsClientWaitsForInFlightConsentWithZeroGrantsAndRevokesIt() {
	connector := s.customAtFake(func(c *core.CustomConnector) { c.RevokeOnDelete = true })
	id := s.appConnection(connector)
	b, callback := s.startedCallback(id)
	before := s.provider.Hits(fakeprovider.PathRevoke)
	entered, unblock := s.pauseFirstGrantAudit()
	defer unblock()
	consentDone := make(chan string, 1)
	go func() { consentDone <- b.finish(callback).Header.Get("Location") }()
	awaitWithin(s, entered, "consent with no grants did not reach the audit row of its grant")

	deleted := make(chan *httptest.ResponseRecorder, 1)
	go func() {
		deleted <- s.serveDeleteAnswer(context.Background(), "/v1/agents/connectors/"+connector+"/oauth-client")
	}()
	s.awaitOAuthClientWaiter(connector)
	s.Empty(deleted)
	s.Equal(http.StatusOK, s.serverClient.do(http.MethodGet, "/v1/agents/connectors/"+connector+"/oauth-client", nil, nil))
	unblock()

	s.Equal(s.landing(id, consentConnected), <-consentDone)
	answer := <-deleted
	s.Require().Equal(http.StatusNoContent, answer.Code, answer.Body.String())
	s.Equal(before+1, s.provider.Hits(fakeprovider.PathRevoke))
	s.Equal(ConnectionStatus(store.ConnectionNeedsReauthorization), s.get(id).Status)
	s.Equal(http.StatusNotFound, s.serverClient.do(http.MethodGet, "/v1/agents/connectors/"+connector+"/oauth-client", nil, nil))
}

func (s *AuthorizationsSuite) TestRemovingTheAppsClientBlocksConcurrentConsentMidRevoke() {
	connector := s.customAtFake(func(c *core.CustomConnector) { c.RevokeOnDelete = true })
	ids := s.connectedAppConnections(connector, 1)
	pending := s.appConnection(connector)
	b, callback := s.startedCallback(pending)
	beforeRevoke, beforeToken := s.provider.Hits(fakeprovider.PathRevoke), s.provider.Hits(fakeprovider.PathToken)
	revokeEntered, releaseRevoke := make(chan struct{}), make(chan struct{})
	var revokes atomic.Int32
	var releaseOnce sync.Once
	unblock := func() { releaseOnce.Do(func() { close(releaseRevoke) }) }
	defer unblock()
	s.provider.BeforeRevoke(func() {
		if revokes.Add(1) == 1 {
			close(revokeEntered)
			<-releaseRevoke
		}
	})
	defer s.provider.BeforeRevoke(nil)

	deleted := make(chan *httptest.ResponseRecorder, 1)
	go func() {
		deleted <- s.serveDeleteAnswer(context.Background(), "/v1/agents/connectors/"+connector+"/oauth-client")
	}()
	awaitWithin(s, revokeEntered, "delete did not enter revoke")
	consentDone := make(chan string, 1)
	go func() { consentDone <- b.finish(callback).Header.Get("Location") }()
	s.awaitOAuthClientWaiter(connector)
	s.Equal(beforeToken, s.provider.Hits(fakeprovider.PathToken))
	unblock()

	answer := <-deleted
	s.Require().Equal(http.StatusNoContent, answer.Code, answer.Body.String())
	s.Equal(s.landing(pending, consentFailed), <-consentDone)
	s.Equal(beforeRevoke+1, s.provider.Hits(fakeprovider.PathRevoke))
	s.Equal(beforeToken, s.provider.Hits(fakeprovider.PathToken))
	s.Equal(ConnectionStatus(store.ConnectionNeedsReauthorization), s.get(ids[0]).Status)
	s.Equal(ConnectionStatus(store.ConnectionPending), s.get(pending).Status)
	s.Equal(http.StatusNotFound, s.serverClient.do(http.MethodGet, "/v1/agents/connectors/"+connector+"/oauth-client", nil, nil))
}

func (s *RouterSuite) holdOAuthClientLock(connector string) func() {
	entered, release, done := make(chan struct{}), make(chan struct{}), make(chan struct{})
	go func() {
		defer close(done)
		err := s.store.ConnectorOAuthClients.WithOAuthClientLock(context.Background(), s.customerID(), connector, func() error {
			close(entered)
			<-release
			return nil
		})
		s.NoError(err)
	}()
	awaitWithin(s, entered, "could not acquire OAuth client lock")
	var once sync.Once
	return func() {
		once.Do(func() {
			close(release)
			<-done
		})
	}
}

func (s *AuthorizationsSuite) TestRemovingTheAppsClientReturns503WhenOAuthClientLockTimesOut() {
	connector := s.customAtFake(func(c *core.CustomConnector) { c.RevokeOnDelete = true })
	s.boundForcedDelete(300 * time.Millisecond)
	release := s.holdOAuthClientLock(connector)
	defer release()

	answer := s.deleteWithin(context.Background(), "/v1/agents/connectors/"+connector+"/oauth-client", 5*time.Second)

	s.Equal(http.StatusServiceUnavailable, answer.Code, answer.Body.String())
	s.Contains(answer.Body.String(), `"code":"unavailable"`)
	s.Contains(answer.Body.String(), `"the router could not read all connections of the connector with ID \"`+connector+`\" in time: try again"`)
	s.Len(s.giveUpLines(connector), 1)
	s.assertForcedDeleteWarnLine(oauthClientLockTimeoutLog, connector)
	s.Equal(http.StatusOK, s.serverClient.do(http.MethodGet, "/v1/agents/connectors/"+connector+"/oauth-client", nil, nil))
}

func (s *AuthorizationsSuite) TestRemovingTheAppsClientStopsWith500WhenCallerCancelsWaitingForOAuthClientLock() {
	connector := s.customAtFake(func(c *core.CustomConnector) { c.RevokeOnDelete = true })
	s.boundForcedDelete(time.Minute)
	release := s.holdOAuthClientLock(connector)
	defer release()
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	answered := make(chan *httptest.ResponseRecorder, 1)
	go func() { answered <- s.serveDeleteAnswer(ctx, "/v1/agents/connectors/"+connector+"/oauth-client") }()

	s.awaitOAuthClientWaiter(connector)
	s.False(s.hasOAuthClientWaiter(connector + "-other"))
	cancel()
	answer := awaitWithin(s, answered, "DELETE did not stop after caller canceled waiting for OAuth client lock")
	s.Equal(http.StatusInternalServerError, answer.Code, answer.Body.String())
	s.Contains(answer.Body.String(), `"code":"internal_error"`)
	s.Empty(s.giveUpLines(connector))
	s.Equal(http.StatusOK, s.serverClient.do(http.MethodGet, "/v1/agents/connectors/"+connector+"/oauth-client", nil, nil))
}

// TestOperatorConsentDoesNotTakeOAuthClientLock checks that operator consents skip the OAuth client
// lock (846) so holding that lock cannot stall them.
func (s *AuthorizationsSuite) TestOperatorConsentDoesNotTakeOAuthClientLock() {
	connector := "fakeop" + strings.ReplaceAll(s.utils.uuid(), "-", "")
	s.builtinAtFake(connector, 1, "")
	id := s.appConnection(connector)
	b, callback := s.startedCallback(id)
	release := s.holdOAuthClientLock(connector)
	defer release()

	done := make(chan string, 1)
	go func() { done <- b.finish(callback).Header.Get("Location") }()
	location := awaitWithin(s, done, "operator consent unexpectedly waited for OAuth client lock")
	s.Equal(s.landing(id, consentConnected), location)
}

func (s *AuthorizationsSuite) TestCustomerConsentFailsWithoutExchangingWhenCanceledWaitingForLock() {
	connector := s.customAtFake(func(c *core.CustomConnector) { c.RevokeOnDelete = true })
	id := s.appConnection(connector)
	b, callback := s.startedCallback(id)
	beforeToken := s.provider.Hits(fakeprovider.PathToken)
	release := s.holdOAuthClientLock(connector)
	defer release()
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	req := httptest.NewRequestWithContext(ctx, http.MethodGet, callback.String(), nil)
	for _, cookie := range b.jar.Cookies(callback) {
		req.AddCookie(cookie)
	}
	answered := make(chan *httptest.ResponseRecorder, 1)
	go func() {
		rec := httptest.NewRecorder()
		s.server.Config.Handler.ServeHTTP(rec, req)
		answered <- rec
	}()

	s.awaitOAuthClientWaiter(connector)
	cancel()
	rec := awaitWithin(s, answered, "consent did not fail after caller canceled waiting for OAuth client lock")
	s.Equal(http.StatusFound, rec.Code)
	s.Equal(s.landing(id, consentFailed), rec.Header().Get("Location"))
	s.Equal(beforeToken, s.provider.Hits(fakeprovider.PathToken))
	s.Equal(ConnectionStatus(store.ConnectionPending), s.get(id).Status)
	s.Empty(s.logged.lines(consentClientLockLog, id))
}

func (s *AuthorizationsSuite) TestRemovingTheAppsClientStopsWith500WhenCallerDeadlineExpiresWaitingForLock() {
	connector := s.customAtFake(func(c *core.CustomConnector) { c.RevokeOnDelete = true })
	s.boundForcedDelete(time.Minute)
	release := s.holdOAuthClientLock(connector)
	defer release()
	ctx, cancel := context.WithTimeout(context.Background(), 200*time.Millisecond)
	defer cancel()
	answer := s.deleteWithin(ctx, "/v1/agents/connectors/"+connector+"/oauth-client", 5*time.Second)
	s.Equal(http.StatusInternalServerError, answer.Code, answer.Body.String())
	s.Contains(answer.Body.String(), `"code":"internal_error"`)
	s.Empty(s.giveUpLines(connector))
	s.Equal(http.StatusOK, s.serverClient.do(http.MethodGet, "/v1/agents/connectors/"+connector+"/oauth-client", nil, nil))
}

func (s *AuthorizationsSuite) TestRemovingTheAppsClientStopsWith500WhenCallerDeadlineExpiresListingGrants() {
	connector := s.customAtFake(func(c *core.CustomConnector) { c.RevokeOnDelete = true })
	s.connectedAppConnections(connector, 1)
	s.boundForcedDelete(time.Minute)
	s.onQueryRead("cc.client_registration =", func(ctx context.Context) context.Context {
		<-ctx.Done()
		return ctx
	})
	ctx, cancel := context.WithTimeout(context.Background(), 200*time.Millisecond)
	defer cancel()
	answer := s.deleteWithin(ctx, "/v1/agents/connectors/"+connector+"/oauth-client", 5*time.Second)
	s.Equal(http.StatusInternalServerError, answer.Code, answer.Body.String())
	s.Contains(answer.Body.String(), `"code":"internal_error"`)
	s.Empty(s.giveUpLines(connector))
	s.onQueryRead("", nil)
	s.Equal(http.StatusOK, s.serverClient.do(http.MethodGet, "/v1/agents/connectors/"+connector+"/oauth-client", nil, nil))
}

func (s *AuthorizationsSuite) finishCallbackWithin(b *browser, callback *url.URL) string {
	done := make(chan string, 1)
	go func() { done <- b.finish(callback).Header.Get("Location") }()
	return awaitWithin(s, done, "consent callback did not finish within 5s")
}

func (s *AuthorizationsSuite) TestCustomerConsentErrorCallbackDoesNotTakeOAuthClientLock() {
	connector := s.customAtFake(func(c *core.CustomConnector) { c.RevokeOnDelete = true })
	id := s.appConnection(connector)
	release := s.holdOAuthClientLock(connector)
	defer release()

	b, callback := s.startedCallback(id)
	q := callback.Query()
	q.Del("code")
	q.Set("error", "access_denied")
	callback.RawQuery = q.Encode()
	s.Equal(s.landing(id, consentDenied), s.finishCallbackWithin(b, callback))

	// Also verify an error callback that still carries a code parameter skips lock 846.
	b2, callback2 := s.startedCallback(id)
	q2 := callback2.Query()
	q2.Set("error", "access_denied")
	callback2.RawQuery = q2.Encode()
	s.Equal(s.landing(id, consentDenied), s.finishCallbackWithin(b2, callback2))
}

func (s *AuthorizationsSuite) TestCustomerConsentMissingOrEmptyCodeDoesNotTakeOAuthClientLock() {
	connector := s.customAtFake(func(c *core.CustomConnector) { c.RevokeOnDelete = true })
	id := s.appConnection(connector)
	release := s.holdOAuthClientLock(connector)
	defer release()

	b1, missingCode := s.startedCallback(id)
	q1 := missingCode.Query()
	q1.Del("code")
	missingCode.RawQuery = q1.Encode()
	s.Equal(s.landing(id, consentFailed), s.finishCallbackWithin(b1, missingCode))

	b2, emptyCode := s.startedCallback(id)
	q2 := emptyCode.Query()
	q2.Set("code", "")
	emptyCode.RawQuery = q2.Encode()
	s.Equal(s.landing(id, consentFailed), s.finishCallbackWithin(b2, emptyCode))

	b3, dupCode := s.startedCallback(id)
	q3 := dupCode.Query()
	q3["code"] = []string{"first", "second"}
	dupCode.RawQuery = q3.Encode()
	s.Equal(s.landing(id, consentFailed), s.finishCallbackWithin(b3, dupCode))
}

func (s *AuthorizationsSuite) TestCustomerConsentTimesOutWaitingForOAuthClientLock() {
	connector := s.customAtFake(func(c *core.CustomConnector) { c.RevokeOnDelete = true })
	id := s.appConnection(connector)
	b, callback := s.startedCallback(id)
	beforeToken := s.provider.Hits(fakeprovider.PathToken)
	s.boundForcedDelete(150 * time.Millisecond)
	s.boundRevoke(150 * time.Millisecond)
	release := s.holdOAuthClientLock(connector)
	defer release()

	location := s.finishCallbackWithin(b, callback)

	s.Equal(s.landing(id, consentFailed), location)
	s.Equal(beforeToken, s.provider.Hits(fakeprovider.PathToken))
	s.Equal(ConnectionStatus(store.ConnectionPending), s.get(id).Status)
	lines := s.logged.lines(consentClientLockLog, id)
	s.Require().Len(lines, 1)
	s.Contains(lines[0], "level=ERROR")
	s.Contains(lines[0], "app_id="+s.customerID())
	s.Contains(lines[0], "connector="+connector)
}

func (s *AuthorizationsSuite) setupMCPEventSubscription(connector, id string) {
	s.Require().Equal(http.StatusCreated, s.serverClient.do(http.MethodPost, "/v1/agents/configs", map[string]any{
		"name": "watcher-" + s.utils.uuid(), "connectors": []map[string]any{{"name": "crm", "connector_id": connector,
			"connection": map[string]any{"type": "fixed", "connection_id": id}, "tools": []map[string]any{},
			"events": []map[string]any{{"event": "issue.created"}}}},
	}, nil))
	_, err := s.store.GlobalDB().ExecContext(context.Background(), "DELETE FROM connection_event_subscriptions WHERE connection_id = ?", id)
	s.Require().NoError(err)
}

func (s *AuthorizationsSuite) mcpEventSubscriptionCount(id string) int {
	var held int
	s.Require().NoError(s.store.GlobalDB().QueryRowContext(context.Background(),
		"SELECT count(*) FROM connection_event_subscriptions WHERE connection_id = ?", id).Scan(&held))
	return held
}

func (s *AuthorizationsSuite) TestFailedConsentSkipsMCPEventReconcile() {
	connector := s.customAtFake(func(c *core.CustomConnector) { c.RevokeOnDelete = true })
	id := s.appConnection(connector)
	s.connect(id)
	s.setupMCPEventSubscription(connector, id)

	b, callback := s.startedCallback(id)
	q := callback.Query()
	q.Del("code")
	callback.RawQuery = q.Encode()

	s.Equal(s.landing(id, consentFailed), s.finishCallbackWithin(b, callback))
	s.Zero(s.mcpEventSubscriptionCount(id))
}

func (s *AuthorizationsSuite) TestReconnectRevokesPreviousGrantBeforeRestoringMCPEventSubscriptions() {
	connector := s.customAtFake(func(c *core.CustomConnector) { c.RevokeOnDelete = true })
	id := s.appConnection(connector)
	s.connect(id)
	s.setupMCPEventSubscription(connector, id)

	entered, unblock := s.pauseFirstRevoke()
	b, callback := s.startedCallback(id)
	done := make(chan string, 1)
	go func() { done <- b.finish(callback).Header.Get("Location") }()
	awaitWithin(s, entered, "reconnect did not enter revokeAtProvider")

	s.Zero(s.mcpEventSubscriptionCount(id))

	unblock()
	location := awaitWithin(s, done, "reconnect did not finish after releasing revoke")
	s.Equal(s.landing(id, consentConnected), location)
	s.Equal(1, s.mcpEventSubscriptionCount(id))
}

func (s *AuthorizationsSuite) assertForcedDeleteWarnLine(message, connector string) {
	var found []string
	for line := range strings.Lines(s.logged.String()) {
		if strings.Contains(line, `msg="`+message+`"`) && strings.Contains(line, " connector="+connector+" ") {
			found = append(found, line)
		}
	}
	s.Require().Len(found, 1)
	s.Contains(found[0], "level=WARN")
	s.Contains(found[0], "app_id="+s.customerID())
	s.Contains(found[0], "error=")
}

func (s *AuthorizationsSuite) TestRemovingTheAppsClientPreservesANonCustomerReconnectAfterItsRevoke() {
	connector := s.operatorCustomerRevokingConnector()

	ids := []string{s.appConnection(connector), s.appConnection(connector)}
	s.withFakeClient(connector)
	s.connect(ids[0])
	s.connect(ids[1])

	revokeEntered, releaseRevoke := make(chan struct{}), make(chan struct{})
	var revokes atomic.Int32
	var releaseOnce sync.Once
	unblock := func() { releaseOnce.Do(func() { close(releaseRevoke) }) }
	defer unblock()
	s.provider.BeforeRevoke(func() {
		if revokes.Add(1) == 1 {
			close(revokeEntered)
			<-releaseRevoke
		}
	})
	defer s.provider.BeforeRevoke(nil)

	deleted := make(chan *httptest.ResponseRecorder, 1)
	go func() {
		deleted <- s.serveDeleteAnswer(context.Background(), "/v1/agents/connectors/"+connector+"/oauth-client")
	}()
	awaitWithin(s, revokeEntered, "delete did not enter revoke")

	// During a rolling deploy an older pod without lock 846 can switch a connection to the
	// operator client while delete is revoking, so markRevokedOfClient must preserve it.
	s.swapGrantToOperator(context.Background(), ids[0])
	unblock()

	answer := awaitWithin(s, deleted, "delete did not return after releasing revoke")
	s.Require().Equal(http.StatusNoContent, answer.Code, answer.Body.String())
	s.Equal(ConnectionStatus(store.ConnectionConnected), s.get(ids[0]).Status)
	s.Equal(ConnectionStatus(store.ConnectionNeedsReauthorization), s.get(ids[1]).Status)
}

func (s *AuthorizationsSuite) TestConcurrentCustomerConsentsDoNotBlockEachOther() {
	connector := s.customAtFake(func(c *core.CustomConnector) { c.RevokeOnDelete = true })
	first, second := s.appConnection(connector), s.appConnection(connector)
	b1, cb1 := s.startedCallback(first)
	b2, cb2 := s.startedCallback(second)
	entered, unblock := s.pauseFirstGrantAudit()
	defer unblock()

	firstDone := make(chan string, 1)
	go func() { firstDone <- b1.finish(cb1).Header.Get("Location") }()
	awaitWithin(s, entered, "first consent did not reach the audit row of its grant")

	s.Equal(s.landing(second, consentConnected), s.finishCallbackWithin(b2, cb2))
	s.False(s.hasOAuthClientWaiter(connector))
	unblock()

	location := awaitWithin(s, firstDone, "first consent did not finish after release")
	s.Equal(s.landing(first, consentConnected), location)
	s.Equal(ConnectionStatus(store.ConnectionConnected), s.get(first).Status)
	s.Equal(ConnectionStatus(store.ConnectionConnected), s.get(second).Status)
}

func (s *AuthorizationsSuite) pauseFirstRevoke() (<-chan struct{}, func()) {
	entered, release := make(chan struct{}), make(chan struct{})
	var revokes atomic.Int32
	var releaseOnce sync.Once
	unblock := func() { releaseOnce.Do(func() { close(release) }) }
	s.T().Cleanup(func() {
		s.provider.BeforeRevoke(nil)
		unblock()
	})
	s.provider.BeforeRevoke(func() {
		if revokes.Add(1) == 1 {
			close(entered)
			<-release
		}
	})
	return entered, unblock
}

func (s *AuthorizationsSuite) TestCustomerConsentHoldsOAuthClientLockDuringReconnectRevoke() {
	connector := s.customAtFake(func(c *core.CustomConnector) { c.RevokeOnDelete = true })
	id := s.appConnection(connector)
	s.connect(id)
	firstStored, firstManifest := s.held(id)
	before := s.provider.Hits(fakeprovider.PathRevoke)
	entered, unblock := s.pauseFirstRevoke()

	b, callback := s.startedCallback(id)
	done := make(chan string, 1)
	go func() { done <- b.finish(callback).Header.Get("Location") }()
	awaitWithin(s, entered, "reconnect did not enter revokeAtProvider")

	deleted := make(chan *httptest.ResponseRecorder, 1)
	go func() { deleted <- s.serveDeleteAnswer(context.Background(), s.forcedConnectorPath(connector)) }()
	s.awaitOAuthClientWaiter(connector)
	s.Empty(deleted)
	s.Equal(http.StatusOK, s.serverClient.do(http.MethodGet, "/v1/agents/connectors/"+connector, nil, nil))
	unblock()

	location := awaitWithin(s, done, "reconnect did not finish after releasing revoke")
	s.Equal(s.landing(id, consentConnected), location)
	delAnswer := awaitWithin(s, deleted, "forced delete did not finish after reconnect released lock 846")
	s.Require().Equal(http.StatusNoContent, delAnswer.Code, delAnswer.Body.String())
	s.Equal(before+2, s.provider.Hits(fakeprovider.PathRevoke))
	s.assertRefusedAtTheProvider(firstStored, firstManifest)
	s.assertConnectorDeleted(connector, []string{id})
}

func (s *AuthorizationsSuite) TestRemovingTheAppsClientReleasesOAuthClientLockBeforeMarkingRevoked() {
	connector := s.customAtFake(func(c *core.CustomConnector) { c.RevokeOnDelete = true })
	id := s.appConnection(connector)
	s.connect(id)
	before := s.provider.Hits(fakeprovider.PathRevoke)
	entered, unblock := s.pauseFirstRevoke()

	deleted := make(chan *httptest.ResponseRecorder, 1)
	go func() {
		deleted <- s.serveDeleteAnswer(context.Background(), "/v1/agents/connectors/"+connector+"/oauth-client")
	}()
	awaitWithin(s, entered, "delete did not enter revoke")
	// Hold credential lock 839 after readRevocableGrants finished so markRevokedOfClient blocks on 839.
	releaseCreds := s.holdCredentials(id)
	defer releaseCreds()
	unblock()
	s.awaitCredentialWaiter(id)

	s.assertOAuthClientLockReleased(connector, "lock 846 must already be released before markRevokedOfClient")
	s.Equal(http.StatusNotFound, s.serverClient.do(http.MethodGet, "/v1/agents/connectors/"+connector+"/oauth-client", nil, nil))
	releaseCreds()

	answer := awaitWithin(s, deleted, "delete did not finish after releasing credential lock")
	s.Require().Equal(http.StatusNoContent, answer.Code, answer.Body.String())
	s.Equal(before+1, s.provider.Hits(fakeprovider.PathRevoke))
	s.Equal(ConnectionStatus(store.ConnectionNeedsReauthorization), s.get(id).Status)
}

// During a rolling deploy an older pod without lock 846 can commit a newer grant for the
// deleted customer client while delete is revoking; markRevokedOfClient must still mark it.
func (s *AuthorizationsSuite) TestRemovingTheAppsClientMarksANewerCustomerGrantOfTheDeletedClient() {
	connector := s.customAtFake(func(c *core.CustomConnector) { c.RevokeOnDelete = true })
	ids := s.connectedAppConnections(connector, 2)
	before := s.provider.Hits(fakeprovider.PathRevoke)
	entered, unblock := s.pauseFirstRevoke()

	deleted := make(chan *httptest.ResponseRecorder, 1)
	go func() {
		deleted <- s.serveDeleteAnswer(context.Background(), "/v1/agents/connectors/"+connector+"/oauth-client")
	}()
	awaitWithin(s, entered, "delete did not enter revoke")

	ref := core.ConnectionRef{CustomerID: s.customerID(), ConnectionID: ids[0]}
	s.Require().NoError(s.router.credentials.Update(context.Background(), ref, func(state *core.CredentialState, _ func() error) (bool, error) {
		state.ConnectedAt = time.Now().UTC().Add(time.Minute)
		return true, nil
	}))
	unblock()

	answer := awaitWithin(s, deleted, "delete did not finish after releasing revoke")
	s.Require().Equal(http.StatusNoContent, answer.Code, answer.Body.String())
	s.Equal(before+2, s.provider.Hits(fakeprovider.PathRevoke))
	s.Equal(ConnectionStatus(store.ConnectionNeedsReauthorization), s.get(ids[0]).Status)
	s.Equal(ConnectionStatus(store.ConnectionNeedsReauthorization), s.get(ids[1]).Status)
}

func (s *AuthorizationsSuite) TestCustomerConsentWaitsPastForcedDeleteBudgetAndSucceedsWithinClientLockWait() {
	connector := s.customAtFake(func(c *core.CustomConnector) { c.RevokeOnDelete = true })
	id := s.appConnection(connector)
	b, callback := s.startedCallback(id)
	s.boundForcedDelete(600 * time.Millisecond)
	s.boundRevoke(600 * time.Millisecond)
	release := s.holdOAuthClientLock(connector)
	defer release()

	locationCh := make(chan string, 1)
	go func() { locationCh <- b.finish(callback).Header.Get("Location") }()
	s.awaitOAuthClientWaiter(connector)
	// Hold past 2*forcedDeleteBudget() and forcedDeleteBudget()+revokeBudget() (1200ms) while
	// staying inside oauthClientLockWait() (1800ms).
	time.Sleep(1300 * time.Millisecond)
	release()

	location := awaitWithin(s, locationCh, "consent did not finish after releasing OAuth client lock")
	s.Equal(s.landing(id, consentConnected), location)
	s.Equal(ConnectionStatus(store.ConnectionConnected), s.get(id).Status)
	s.Empty(s.logged.lines(consentClientLockLog, id))
}

func (s *AuthorizationsSuite) TestCustomerConsentWaitsForSlowDeletePastForcedDeleteBudgetAndFailsAfterClientDelete() {
	connector := s.customAtFake(func(c *core.CustomConnector) { c.RevokeOnDelete = true })
	_ = s.connectedAppConnections(connector, 1)
	pending := s.appConnection(connector)
	b, callback := s.startedCallback(pending)
	s.boundForcedDelete(300 * time.Millisecond)
	s.boundRevoke(600 * time.Millisecond)
	entered, unblock := s.pauseFirstRevoke()

	deleted := make(chan *httptest.ResponseRecorder, 1)
	go func() {
		deleted <- s.serveDeleteAnswer(context.Background(), "/v1/agents/connectors/"+connector+"/oauth-client")
	}()
	awaitWithin(s, entered, "delete did not enter revoke")

	locationCh := make(chan string, 1)
	go func() { locationCh <- b.finish(callback).Header.Get("Location") }()
	s.awaitOAuthClientWaiter(connector)
	time.Sleep(450 * time.Millisecond)
	unblock()

	answer := awaitWithin(s, deleted, "delete did not finish after releasing revoke")
	s.Require().Equal(http.StatusNoContent, answer.Code, answer.Body.String())

	location := awaitWithin(s, locationCh, "consent did not finish after delete released lock 846")
	s.Equal(s.landing(pending, consentFailed), location)
	s.Equal(ConnectionStatus(store.ConnectionPending), s.get(pending).Status)
	s.Empty(s.logged.lines(consentClientLockLog, pending),
		"consent waited for the slow delete to finish rather than timing out on lock 846")
}

const fakeCustomScope = "mcp"

func (s *AuthorizationsSuite) servePutFreshOAuthCredentials(ctx context.Context, id string, revision int, scope string) *httptest.ResponseRecorder {
	values := oauthCredentialValues("imported-access-"+s.utils.uuid(), "imported-refresh-"+s.utils.uuid())
	values[oauth2code.SuppliedScope] = scope
	body, err := json.Marshal(map[string]any{"expected_revision": revision, "values": values})
	s.Require().NoError(err)
	client := s.serverClient
	request := httptest.NewRequestWithContext(ctx, http.MethodPut, client.requestURL(client.base(), "/v1/agents/connections/"+id+"/credentials"), bytes.NewReader(body))
	request.Header = client.header.Clone()
	request.Header.Set("Content-Type", "application/json")
	recorder := httptest.NewRecorder()
	s.server.Config.Handler.ServeHTTP(recorder, request)
	return recorder
}

func (s *AuthorizationsSuite) TestImportedCustomerGrantRecordsClientAndIsRevokedByClientDelete() {
	connector := s.customAtFake(func(c *core.CustomConnector) { c.RevokeOnDelete = true })
	id := s.appConnection(connector)
	before := s.provider.Hits(fakeprovider.PathRevoke)

	put := s.servePutFreshOAuthCredentials(context.Background(), id, 1, fakeCustomScope)
	s.Require().Equal(http.StatusOK, put.Code, put.Body.String())

	stored, err := s.store.ConnectorConnections.Get(context.Background(), s.customerID(), id)
	s.Require().NoError(err)
	s.Equal(core.ClientCustomer, stored.Client.Registration)
	s.Equal(s.provider.ClientID, stored.Client.ClientID)

	del := s.serveDeleteAnswer(context.Background(), oauthClientPath(connector))
	s.Require().Equal(http.StatusNoContent, del.Code, del.Body.String())
	s.Equal(before+1, s.provider.Hits(fakeprovider.PathRevoke))
	s.Equal(ConnectionStatus(store.ConnectionNeedsReauthorization), s.get(id).Status)
	s.Equal(http.StatusNotFound, s.serverClient.do(http.MethodGet, oauthClientPath(connector), nil, nil))
}

func (s *AuthorizationsSuite) TestRemovingTheAppsClientWaitsForInFlightCredentialsImportAndRevokesIt() {
	connector := s.customAtFake(func(c *core.CustomConnector) { c.RevokeOnDelete = true })
	id := s.appConnection(connector)
	before := s.provider.Hits(fakeprovider.PathRevoke)
	entered, unblock := s.pauseFirstGrantAudit()
	defer unblock()

	putDone := make(chan *httptest.ResponseRecorder, 1)
	go func() {
		putDone <- s.servePutFreshOAuthCredentials(context.Background(), id, 1, fakeCustomScope)
	}()
	awaitWithin(s, entered, "PUT credentials before the client delete did not reach the audit row of its grant")

	deleted := make(chan *httptest.ResponseRecorder, 1)
	go func() {
		deleted <- s.serveDeleteAnswer(context.Background(), oauthClientPath(connector))
	}()
	s.awaitOAuthClientWaiter(connector)
	s.Empty(deleted)
	s.Equal(http.StatusOK, s.serverClient.do(http.MethodGet, oauthClientPath(connector), nil, nil))
	unblock()

	var putAnswer, delAnswer *httptest.ResponseRecorder
	putAnswer = awaitWithin(s, putDone, "PUT credentials did not finish after release")
	delAnswer = awaitWithin(s, deleted, "DELETE did not finish after release")
	s.Require().Equal(http.StatusOK, putAnswer.Code, putAnswer.Body.String())
	s.Require().Equal(http.StatusNoContent, delAnswer.Code, delAnswer.Body.String())
	s.Equal(before+1, s.provider.Hits(fakeprovider.PathRevoke))
	s.Equal(ConnectionStatus(store.ConnectionNeedsReauthorization), s.get(id).Status)
	s.Equal(http.StatusNotFound, s.serverClient.do(http.MethodGet, oauthClientPath(connector), nil, nil))
}

func (s *AuthorizationsSuite) TestRemovingTheAppsClientBlocksConcurrentCredentialsImportMidRevoke() {
	connector := s.customAtFake(func(c *core.CustomConnector) { c.RevokeOnDelete = true })
	ids := s.connectedAppConnections(connector, 1)
	pending := s.appConnection(connector)
	beforeRevoke := s.provider.Hits(fakeprovider.PathRevoke)
	entered, unblock := s.pauseFirstRevoke()

	deleted := make(chan *httptest.ResponseRecorder, 1)
	go func() {
		deleted <- s.serveDeleteAnswer(context.Background(), oauthClientPath(connector))
	}()
	awaitWithin(s, entered, "delete did not enter revoke")

	putDone := make(chan *httptest.ResponseRecorder, 1)
	go func() {
		putDone <- s.servePutFreshOAuthCredentials(context.Background(), pending, 1, fakeCustomScope)
	}()
	s.awaitOAuthClientWaiter(connector)
	unblock()

	var delAnswer, putAnswer *httptest.ResponseRecorder
	delAnswer = awaitWithin(s, deleted, "delete did not finish after releasing revoke")
	putAnswer = awaitWithin(s, putDone, "PUT credentials did not finish after delete released lock 846")
	s.Require().Equal(http.StatusNoContent, delAnswer.Code, delAnswer.Body.String())
	s.Equal(http.StatusBadRequest, putAnswer.Code, putAnswer.Body.String())
	s.Contains(putAnswer.Body.String(), oauth2code.ErrNoClient.Error())
	s.Equal(beforeRevoke+1, s.provider.Hits(fakeprovider.PathRevoke))
	s.Equal(ConnectionStatus(store.ConnectionNeedsReauthorization), s.get(ids[0]).Status)
	s.Equal(ConnectionStatus(store.ConnectionPending), s.get(pending).Status)
}

func (s *AuthorizationsSuite) TestCustomerCredentialsImportReleasesOAuthClientLockBeforeReconnectRevoke() {
	connector := s.customAtFake(func(c *core.CustomConnector) { c.RevokeOnDelete = true })
	id := s.appConnection(connector)
	s.connect(id)
	before := s.provider.Hits(fakeprovider.PathRevoke)
	entered, unblock := s.pauseFirstRevoke()

	putDone := make(chan *httptest.ResponseRecorder, 1)
	go func() {
		putDone <- s.servePutFreshOAuthCredentials(context.Background(), id, 2, fakeCustomScope)
	}()
	awaitWithin(s, entered, "PUT credentials did not enter revokeAtProvider")

	s.assertOAuthClientLockReleased(connector, "lock 846 must already be released before PUT credentials revokeAtProvider")
	unblock()

	putAnswer := awaitWithin(s, putDone, "PUT credentials did not finish after releasing revoke")
	s.Require().Equal(http.StatusOK, putAnswer.Code, putAnswer.Body.String())
	s.Equal(before+1, s.provider.Hits(fakeprovider.PathRevoke))
}

func (s *AuthorizationsSuite) TestCustomerCredentialsImportWaitsPastForcedDeleteBudgetAndSucceedsWithinClientLockWait() {
	connector := s.customAtFake(func(c *core.CustomConnector) { c.RevokeOnDelete = true })
	id := s.appConnection(connector)
	s.boundForcedDelete(600 * time.Millisecond)
	s.boundRevoke(600 * time.Millisecond)
	release := s.holdOAuthClientLock(connector)
	defer release()

	putDone := make(chan *httptest.ResponseRecorder, 1)
	go func() {
		putDone <- s.servePutFreshOAuthCredentials(context.Background(), id, 1, fakeCustomScope)
	}()
	s.awaitOAuthClientWaiter(connector)
	time.Sleep(1300 * time.Millisecond)
	release()

	putAnswer := awaitWithin(s, putDone, "PUT credentials did not finish after releasing OAuth client lock")
	s.Require().Equal(http.StatusOK, putAnswer.Code, putAnswer.Body.String())
	s.Equal(ConnectionStatus(store.ConnectionConnected), s.get(id).Status)
}

func (s *AuthorizationsSuite) TestCustomerCredentialsImportTimesOutWaitingForOAuthClientLockWith503() {
	connector := s.customAtFake(func(c *core.CustomConnector) { c.RevokeOnDelete = true })
	id := s.appConnection(connector)
	s.boundForcedDelete(150 * time.Millisecond)
	s.boundRevoke(150 * time.Millisecond)
	release := s.holdOAuthClientLock(connector)
	defer release()

	putDone := make(chan *httptest.ResponseRecorder, 1)
	go func() {
		putDone <- s.servePutFreshOAuthCredentials(context.Background(), id, 1, fakeCustomScope)
	}()

	putAnswer := awaitWithin(s, putDone, "PUT credentials did not time out waiting for OAuth client lock")
	s.Equal(http.StatusServiceUnavailable, putAnswer.Code, putAnswer.Body.String())
	s.Contains(putAnswer.Body.String(), `"code":"unavailable"`)
	s.Contains(putAnswer.Body.String(), `"the OAuth client of the connector with ID \"`+connector+`\" is busy: try again"`)
	s.Equal(ConnectionStatus(store.ConnectionPending), s.get(id).Status)
	s.assertForcedDeleteWarnLine(oauthClientLockTimeoutLog, connector)
}

func (s *AuthorizationsSuite) TestCustomerCredentialsImportStopsWith500WhenCanceledWaitingForLock() {
	connector := s.customAtFake(func(c *core.CustomConnector) { c.RevokeOnDelete = true })
	id := s.appConnection(connector)
	s.boundForcedDelete(time.Minute)
	release := s.holdOAuthClientLock(connector)
	defer release()

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	putDone := make(chan *httptest.ResponseRecorder, 1)
	go func() {
		putDone <- s.servePutFreshOAuthCredentials(ctx, id, 1, fakeCustomScope)
	}()
	s.awaitOAuthClientWaiter(connector)
	cancel()

	putAnswer := awaitWithin(s, putDone, "PUT credentials did not stop after caller canceled waiting for OAuth client lock")
	s.Equal(http.StatusInternalServerError, putAnswer.Code, putAnswer.Body.String())
	s.Contains(putAnswer.Body.String(), `"code":"internal_error"`)
	s.Equal(ConnectionStatus(store.ConnectionPending), s.get(id).Status)
	s.Empty(s.logged.lines(oauthClientLockTimeoutLog, id))
}

func (s *AuthorizationsSuite) TestOperatorCredentialsImportDoesNotTakeOAuthClientLock() {
	connector := "fakeop" + strings.ReplaceAll(s.utils.uuid(), "-", "")
	s.builtinAtFake(connector, 1, "")
	id := s.appConnection(connector)
	release := s.holdOAuthClientLock(connector)
	defer release()

	putDone := make(chan *httptest.ResponseRecorder, 1)
	go func() {
		putDone <- s.servePutFreshOAuthCredentials(context.Background(), id, 1, "chat:write")
	}()
	putAnswer := awaitWithin(s, putDone, "operator PUT credentials unexpectedly waited for OAuth client lock")
	s.Require().Equal(http.StatusOK, putAnswer.Code, putAnswer.Body.String())
	s.Equal(ConnectionStatus(store.ConnectionConnected), s.get(id).Status)
}

func (s *AuthorizationsSuite) TestBearerCredentialsImportOnCustomerClientConnectorDoesNotTakeOAuthClientLock() {
	s.connectors.Schemes[bearer.Name] = bearer.New()
	s.T().Cleanup(func() { delete(s.connectors.Schemes, bearer.Name) })

	connector := "fakebearer" + strings.ReplaceAll(s.utils.uuid(), "-", "")
	manifest := "id: " + connector + "\nrevision: 1\nname: Fake Bearer\n" +
		"endpoints:\n  authorize: " + s.provider.URL + fakeprovider.PathAuthorize + "\n" +
		"  token: " + s.provider.URL + fakeprovider.PathToken + "\n" +
		"  mcp: " + s.provider.URL + fakeprovider.PathMCP + "\n" +
		"schemes: [bearer, oauth2_code]\n" +
		"client:\n  registration: [customer]\n" +
		"tool_sources:\n  - kind: mcp\n    endpoint: mcp\n"
	s.Require().NoError(s.store.ConnectorDefinitions.Seed(context.Background(),
		fstest.MapFS{connector + ".yaml": {Data: []byte(manifest)}}))
	var created Connection
	sent := appOwned(connector)
	sent["auth_scheme"] = bearer.Name
	s.Require().Equal(http.StatusCreated, s.serverClient.do(http.MethodPost, "/v1/agents/connections", sent, &created))
	release := s.holdOAuthClientLock(connector)
	defer release()

	body, err := json.Marshal(map[string]any{
		"expected_revision": 1,
		"values":            map[string]string{bearer.SuppliedToken: "bearer-token-" + s.utils.uuid()},
	})
	s.Require().NoError(err)
	putDone := make(chan *httptest.ResponseRecorder, 1)
	go func() {
		req := httptest.NewRequestWithContext(context.Background(), http.MethodPut,
			s.serverClient.requestURL(s.serverClient.base(), "/v1/agents/connections/"+created.ID+"/credentials"),
			bytes.NewReader(body))
		req.Header = s.serverClient.header.Clone()
		req.Header.Set("Content-Type", "application/json")
		rec := httptest.NewRecorder()
		s.server.Config.Handler.ServeHTTP(rec, req)
		putDone <- rec
	}()
	putAnswer := awaitWithin(s, putDone, "bearer PUT credentials unexpectedly waited for OAuth client lock")
	s.Require().Equal(http.StatusOK, putAnswer.Code, putAnswer.Body.String())
	s.Equal(ConnectionStatus(store.ConnectionConnected), s.get(created.ID).Status)
}

func (s *AuthorizationsSuite) TestCustomerConsentReleasesOAuthClientLockBeforeMCPEventReconcile() {
	connector := s.customAtFake(func(c *core.CustomConnector) { c.RevokeOnDelete = true })
	id := s.appConnection(connector)
	s.connect(id)
	s.setupMCPEventSubscription(connector, id)

	entered, release := make(chan struct{}), make(chan struct{})
	var paused atomic.Bool
	var releaseOnce sync.Once
	unblock := func() { releaseOnce.Do(func() { close(release) }) }
	defer unblock()
	s.onQueryRead(`INSERT INTO "connection_event_subscriptions"`, func(ctx context.Context) context.Context {
		if paused.CompareAndSwap(false, true) {
			close(entered)
			<-release
		}
		return ctx
	})

	b, callback := s.startedCallback(id)
	done := make(chan string, 1)
	go func() { done <- b.finish(callback).Header.Get("Location") }()
	awaitWithin(s, entered, "consent did not enter reconcileMCPEvents")

	s.assertOAuthClientLockReleased(connector, "lock 846 must already be released before reconcileMCPEvents")
	unblock()

	location := awaitWithin(s, done, "consent did not finish after releasing reconcileMCPEvents")
	s.Equal(s.landing(id, consentConnected), location)
	s.Equal(1, s.mcpEventSubscriptionCount(id))
}

func (s *AuthorizationsSuite) TestRemovingTheAppsClientPreservesANewerGrantWhenSameIDClientWasRotated() {
	connector := s.customAtFake(func(c *core.CustomConnector) { c.RevokeOnDelete = true })
	ids := s.connectedAppConnections(connector, 2)
	before := s.provider.Hits(fakeprovider.PathRevoke)
	entered, unblock := s.pauseFirstRevoke()

	deleted := make(chan *httptest.ResponseRecorder, 1)
	go func() {
		deleted <- s.serveDeleteAnswer(context.Background(), oauthClientPath(connector))
	}()
	awaitWithin(s, entered, "delete did not enter revoke")

	s.Require().Equal(http.StatusOK, s.serverClient.do(http.MethodPut, oauthClientPath(connector),
		ConnectorOAuthClientRequest{ClientID: s.provider.ClientID, ClientSecret: "rotated-" + s.utils.uuid()}, nil))
	ref := core.ConnectionRef{CustomerID: s.customerID(), ConnectionID: ids[0]}
	s.Require().NoError(s.router.credentials.Update(context.Background(), ref, func(state *core.CredentialState, _ func() error) (bool, error) {
		state.ConnectedAt = time.Now().UTC().Add(time.Minute)
		return true, nil
	}))
	unblock()

	answer := awaitWithin(s, deleted, "delete did not finish after releasing revoke")
	s.Require().Equal(http.StatusNoContent, answer.Code, answer.Body.String())
	s.Equal(before+2, s.provider.Hits(fakeprovider.PathRevoke))
	s.Equal(http.StatusOK, s.serverClient.do(http.MethodGet, oauthClientPath(connector), nil, nil))
	s.Equal(ConnectionStatus(store.ConnectionConnected), s.get(ids[0]).Status)
	s.Equal(ConnectionStatus(store.ConnectionNeedsReauthorization), s.get(ids[1]).Status)
}

func awaitWithin[T any](s interface {
	T() *testing.T
	FailNow(string, ...any) bool
}, ch <-chan T, msg string) T {
	s.T().Helper()
	select {
	case v := <-ch:
		return v
	case <-time.After(5 * time.Second):
		s.FailNow(msg)
		var zero T
		return zero
	}
}

func (s *RouterSuite) forcedConnectorPath(connector string) string {
	return "/v1/agents/connectors/" + connector + "?force=true"
}

func (s *AuthorizationsSuite) operatorCustomerRevokingConnector() string {
	connector := "fakeop" + strings.ReplaceAll(s.utils.uuid(), "-", "")
	manifestYAML := strings.Replace(s.fakeManifest(connector, 1, "operator, customer", optInRevoke),
		"endpoints:\n", "endpoints:\n  revoke: "+s.provider.URL+fakeprovider.PathRevoke+"\n", 1)
	s.Require().NoError(s.store.ConnectorDefinitions.Seed(context.Background(),
		fstest.MapFS{connector + ".yaml": {Data: []byte(manifestYAML)}}))
	return connector
}

func (s *AuthorizationsSuite) assertOAuthClientLockReleased(connector, msg string) {
	ctx, cancel := context.WithTimeout(context.Background(), 500*time.Millisecond)
	defer cancel()
	s.Require().NoError(s.store.ConnectorOAuthClients.WithOAuthClientLock(ctx, s.customerID(), connector, func() error { return nil }), msg)
}

func (s *AuthorizationsSuite) TestUnforcedConnectorDeleteDoesNotWaitForOAuthClientLock() {
	connector := s.customAtFake(func(c *core.CustomConnector) { c.RevokeOnDelete = true })
	release := s.holdOAuthClientLock(connector)
	defer release()

	answer := s.deleteWithin(context.Background(), "/v1/agents/connectors/"+connector, 2*time.Second)

	s.Require().Equal(http.StatusNoContent, answer.Code, answer.Body.String())
	s.Equal(http.StatusNotFound, s.serverClient.do(http.MethodGet, "/v1/agents/connectors/"+connector, nil, nil))
}

func (s *AuthorizationsSuite) TestAForcedDeleteOfABuiltinReturns404WhileOAuthClientLockIsHeld() {
	const connector = "slack"
	s.boundForcedDelete(300 * time.Millisecond)
	release := s.holdOAuthClientLock(connector)
	defer release()

	answer := s.deleteWithin(context.Background(), s.forcedConnectorPath(connector), 2*time.Second)

	s.Equal(http.StatusNotFound, answer.Code, answer.Body.String())
	s.Contains(answer.Body.String(), `"code":"not_found"`)
	s.Contains(answer.Body.String(), `"the custom connector with ID \"slack\" does not exist"`)
}

func (s *AuthorizationsSuite) assertDeleteTimeoutTruncatesLongID(longID, path string) {
	truncated := quote.Value(longID)
	s.Require().Less(len(truncated), len(longID))
	s.boundForcedDelete(150 * time.Millisecond)
	release := s.holdOAuthClientLock(longID)
	defer release()

	answer := s.deleteWithin(context.Background(), path, 2*time.Second)

	s.Equal(http.StatusServiceUnavailable, answer.Code, answer.Body.String())
	s.Contains(answer.Body.String(), `"code":"unavailable"`)
	s.Contains(answer.Body.String(), `"the router could not read all connections of the connector with ID \"`+truncated+`\" in time: try again"`)
	s.NotContains(answer.Body.String(), longID)
	giveUp := s.giveUpLines(truncated)
	s.Require().Len(giveUp, 1)
	s.NotContains(giveUp[0], longID)
	s.assertForcedDeleteWarnLine(oauthClientLockTimeoutLog, truncated)
}

func (s *AuthorizationsSuite) TestForcedConnectorDeleteTruncatesLongIDInTimeoutResponseAndLogs() {
	longID := store.CustomPrefix + strings.Repeat("a", 250)
	s.assertDeleteTimeoutTruncatesLongID(longID, s.forcedConnectorPath(longID))
}

func (s *AuthorizationsSuite) TestRemovingTheAppsClientTruncatesLongIDInTimeoutResponseAndLogs() {
	longID := store.CustomPrefix + strings.Repeat("b", 250)
	s.assertDeleteTimeoutTruncatesLongID(longID, oauthClientPath(longID))
}

func (s *AuthorizationsSuite) TestForcedConnectorDeleteWaitsForInFlightConsentWithZeroGrantsAndRevokesIt() {
	connector := s.customAtFake(func(c *core.CustomConnector) { c.RevokeOnDelete = true })
	id := s.appConnection(connector)
	b, callback := s.startedCallback(id)
	before := s.provider.Hits(fakeprovider.PathRevoke)
	entered, unblock := s.pauseFirstGrantAudit()
	defer unblock()
	consentDone := make(chan string, 1)
	go func() { consentDone <- b.finish(callback).Header.Get("Location") }()
	awaitWithin(s, entered, "consent before the forced delete did not reach the audit row of its grant")

	deleted := make(chan *httptest.ResponseRecorder, 1)
	go func() { deleted <- s.serveDeleteAnswer(context.Background(), s.forcedConnectorPath(connector)) }()
	s.awaitOAuthClientWaiter(connector)
	s.Empty(deleted)
	s.Equal(http.StatusOK, s.serverClient.do(http.MethodGet, "/v1/agents/connectors/"+connector, nil, nil))
	unblock()

	s.Equal(s.landing(id, consentConnected), <-consentDone)
	answer := awaitWithin(s, deleted, "forced delete did not finish after releasing consent")
	s.Require().Equal(http.StatusNoContent, answer.Code, answer.Body.String())
	s.Equal(before+1, s.provider.Hits(fakeprovider.PathRevoke))
	s.assertConnectorDeleted(connector, []string{id})
}

func (s *AuthorizationsSuite) TestForcedConnectorDeleteBlocksConcurrentConsentMidRevoke() {
	connector := s.customAtFake(func(c *core.CustomConnector) { c.RevokeOnDelete = true })
	ids := s.connectedAppConnections(connector, 1)
	pending := s.appConnection(connector)
	b, callback := s.startedCallback(pending)
	beforeRevoke, beforeToken := s.provider.Hits(fakeprovider.PathRevoke), s.provider.Hits(fakeprovider.PathToken)
	entered, unblock := s.pauseFirstRevoke()

	deleted := make(chan *httptest.ResponseRecorder, 1)
	go func() { deleted <- s.serveDeleteAnswer(context.Background(), s.forcedConnectorPath(connector)) }()
	awaitWithin(s, entered, "forced delete did not enter revoke")
	consentDone := make(chan string, 1)
	go func() { consentDone <- b.finish(callback).Header.Get("Location") }()
	s.awaitOAuthClientWaiter(connector)
	s.Equal(beforeToken, s.provider.Hits(fakeprovider.PathToken))
	unblock()

	answer := awaitWithin(s, deleted, "forced delete did not finish after releasing revoke")
	s.Require().Equal(http.StatusNoContent, answer.Code, answer.Body.String())
	s.Equal(s.landing(pending, consentFailed), <-consentDone)
	s.Equal(beforeRevoke+1, s.provider.Hits(fakeprovider.PathRevoke))
	s.Equal(beforeToken, s.provider.Hits(fakeprovider.PathToken))
	s.assertConnectorDeleted(connector, append(ids, pending))
}

func (s *AuthorizationsSuite) TestForcedConnectorDeleteWithZeroGrantsBlocksConcurrentConsent() {
	connector := s.customAtFake(func(c *core.CustomConnector) { c.RevokeOnDelete = true })
	pending := s.appConnection(connector)
	b, callback := s.startedCallback(pending)
	beforeToken := s.provider.Hits(fakeprovider.PathToken)
	tx := s.lockDefinition(connector)
	defer func() { _ = tx.Rollback() }()

	deleted := make(chan *httptest.ResponseRecorder, 1)
	go func() { deleted <- s.serveDeleteAnswer(context.Background(), s.forcedConnectorPath(connector)) }()
	s.deleteWaitingOn(tx)

	consentDone := make(chan string, 1)
	go func() { consentDone <- b.finish(callback).Header.Get("Location") }()
	s.awaitOAuthClientWaiter(connector)
	s.Equal(beforeToken, s.provider.Hits(fakeprovider.PathToken))
	s.Require().NoError(tx.Rollback())

	answer := awaitWithin(s, deleted, "forced delete did not finish after releasing definition lock")
	s.Require().Equal(http.StatusNoContent, answer.Code, answer.Body.String())
	s.Equal(s.landing(pending, consentFailed), <-consentDone)
	s.Equal(beforeToken, s.provider.Hits(fakeprovider.PathToken))
	s.assertConnectorDeleted(connector, []string{pending})
}

func (s *AuthorizationsSuite) TestForcedConnectorDeleteWaitsForInFlightCredentialsImportAndRevokesIt() {
	connector := s.customAtFake(func(c *core.CustomConnector) { c.RevokeOnDelete = true })
	id := s.appConnection(connector)
	before := s.provider.Hits(fakeprovider.PathRevoke)
	entered, unblock := s.pauseFirstGrantAudit()
	defer unblock()

	putDone := make(chan *httptest.ResponseRecorder, 1)
	go func() { putDone <- s.servePutFreshOAuthCredentials(context.Background(), id, 1, fakeCustomScope) }()
	awaitWithin(s, entered, "PUT credentials before the forced delete did not reach the audit row of its grant")

	deleted := make(chan *httptest.ResponseRecorder, 1)
	go func() { deleted <- s.serveDeleteAnswer(context.Background(), s.forcedConnectorPath(connector)) }()
	s.awaitOAuthClientWaiter(connector)
	s.Empty(deleted)
	s.Equal(http.StatusOK, s.serverClient.do(http.MethodGet, "/v1/agents/connectors/"+connector, nil, nil))
	unblock()

	putAnswer := awaitWithin(s, putDone, "PUT credentials did not finish after release")
	delAnswer := awaitWithin(s, deleted, "forced delete did not finish after release")
	s.Require().Equal(http.StatusOK, putAnswer.Code, putAnswer.Body.String())
	s.Require().Equal(http.StatusNoContent, delAnswer.Code, delAnswer.Body.String())
	s.Equal(before+1, s.provider.Hits(fakeprovider.PathRevoke))
	s.assertConnectorDeleted(connector, []string{id})
}

func (s *AuthorizationsSuite) TestForcedConnectorDeleteBlocksConcurrentCredentialsImportMidRevoke() {
	connector := s.customAtFake(func(c *core.CustomConnector) { c.RevokeOnDelete = true })
	ids := s.connectedAppConnections(connector, 1)
	pending := s.appConnection(connector)
	beforeRevoke := s.provider.Hits(fakeprovider.PathRevoke)
	entered, unblock := s.pauseFirstRevoke()

	deleted := make(chan *httptest.ResponseRecorder, 1)
	go func() { deleted <- s.serveDeleteAnswer(context.Background(), s.forcedConnectorPath(connector)) }()
	awaitWithin(s, entered, "forced delete did not enter revoke")

	putDone := make(chan *httptest.ResponseRecorder, 1)
	go func() { putDone <- s.servePutFreshOAuthCredentials(context.Background(), pending, 1, fakeCustomScope) }()
	s.awaitOAuthClientWaiter(connector)
	unblock()

	delAnswer := awaitWithin(s, deleted, "forced delete did not finish after releasing revoke")
	putAnswer := awaitWithin(s, putDone, "PUT credentials did not finish after forced delete released lock 846")
	s.Require().Equal(http.StatusNoContent, delAnswer.Code, delAnswer.Body.String())
	s.Equal(http.StatusBadRequest, putAnswer.Code, putAnswer.Body.String())
	s.Contains(putAnswer.Body.String(), oauth2code.ErrNoClient.Error())
	s.Equal(beforeRevoke+1, s.provider.Hits(fakeprovider.PathRevoke))
	s.assertConnectorDeleted(connector, append(ids, pending))
}

func (s *AuthorizationsSuite) TestForcedConnectorDeleteReturns503WhenOAuthClientLockTimesOut() {
	connector := s.customAtFake(func(c *core.CustomConnector) { c.RevokeOnDelete = true })
	ids := s.connectedAppConnections(connector, 1)
	before := s.provider.Hits(fakeprovider.PathRevoke)
	s.boundForcedDelete(300 * time.Millisecond)
	release := s.holdOAuthClientLock(connector)
	defer release()

	answer := s.deleteWithin(context.Background(), s.forcedConnectorPath(connector), 2*time.Second)

	s.Equal(http.StatusServiceUnavailable, answer.Code, answer.Body.String())
	s.Contains(answer.Body.String(), `"code":"unavailable"`)
	s.Contains(answer.Body.String(), `"the router could not read all connections of the connector with ID \"`+connector+`\" in time: try again"`)
	s.Len(s.giveUpLines(connector), 1)
	s.assertForcedDeleteWarnLine(oauthClientLockTimeoutLog, connector)
	s.assertForcedDeleteChangedNothing(connector, ids, before)
}

func (s *AuthorizationsSuite) TestForcedConnectorDeleteStopsWith500WhenCallerCancelsWaitingForOAuthClientLock() {
	connector := s.customAtFake(func(c *core.CustomConnector) { c.RevokeOnDelete = true })
	ids := s.connectedAppConnections(connector, 1)
	before := s.provider.Hits(fakeprovider.PathRevoke)
	s.boundForcedDelete(time.Minute)
	release := s.holdOAuthClientLock(connector)
	defer release()
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	answered := make(chan *httptest.ResponseRecorder, 1)
	go func() { answered <- s.serveDeleteAnswer(ctx, s.forcedConnectorPath(connector)) }()

	s.awaitOAuthClientWaiter(connector)
	s.False(s.hasOAuthClientWaiter(connector + "-other"))
	cancel()
	answer := awaitWithin(s, answered, "forced DELETE did not stop after caller canceled waiting for OAuth client lock")
	s.Equal(http.StatusInternalServerError, answer.Code, answer.Body.String())
	s.Contains(answer.Body.String(), `"code":"internal_error"`)
	s.Empty(s.giveUpLines(connector))
	s.Empty(s.logged.lines(oauthClientLockTimeoutLog, connector))
	s.assertForcedDeleteChangedNothing(connector, ids, before)
}

func (s *AuthorizationsSuite) TestForcedConnectorDeleteStopsWith500WhenCallerDeadlineExpiresWaitingForLock() {
	connector := s.customAtFake(func(c *core.CustomConnector) { c.RevokeOnDelete = true })
	ids := s.connectedAppConnections(connector, 1)
	before := s.provider.Hits(fakeprovider.PathRevoke)
	s.boundForcedDelete(time.Minute)
	release := s.holdOAuthClientLock(connector)
	defer release()
	ctx, cancel := context.WithTimeout(context.Background(), 200*time.Millisecond)
	defer cancel()

	answer := s.deleteWithin(ctx, s.forcedConnectorPath(connector), 5*time.Second)

	s.Equal(http.StatusInternalServerError, answer.Code, answer.Body.String())
	s.Contains(answer.Body.String(), `"code":"internal_error"`)
	s.Empty(s.giveUpLines(connector))
	s.Empty(s.logged.lines(oauthClientLockTimeoutLog, connector))
	s.assertForcedDeleteChangedNothing(connector, ids, before)
}

func (s *AuthorizationsSuite) TestForcedConnectorDeleteSharesForcedDeleteDeadlineBetweenLockWaitAndGrantReads() {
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
	s.onGrantRead(func(ctx context.Context) context.Context {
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
		answered <- s.deleteWithin(context.Background(), s.forcedConnectorPath(connector), 5*time.Second)
	}()
	s.awaitOAuthClientWaiter(connector)
	time.Sleep(50 * time.Millisecond)
	unlockedAt := time.Now()
	releaseLock()

	answer := awaitWithin(s, answered, "forced DELETE did not return after lock release")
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
	s.Len(s.giveUpLines(connector), 1)
	s.Equal(http.StatusOK, s.serverClient.do(http.MethodGet, "/v1/agents/connectors/"+connector, nil, nil))
	s.Equal(ConnectionStatus(store.ConnectionConnected), s.get(ids[0]).Status)
}

func (s *AuthorizationsSuite) TestForcedConnectorDeleteTimesOutStuckPostRevokeDeleteWithinBound() {
	connector := s.customAtFake(func(c *core.CustomConnector) { c.RevokeOnDelete = true })
	ids := s.connectedAppConnections(connector, 1)
	before := s.provider.Hits(fakeprovider.PathRevoke)
	s.boundForcedDelete(400 * time.Millisecond)
	s.onQueryRead(`DELETE FROM "connector_definitions"`, func(ctx context.Context) context.Context {
		<-ctx.Done()
		return ctx
	})

	answer := s.deleteWithin(context.Background(), s.forcedConnectorPath(connector), 2*time.Second)

	s.Equal(http.StatusInternalServerError, answer.Code, answer.Body.String())
	s.Contains(answer.Body.String(), `"code":"internal_error"`)
	s.Equal(before+1, s.provider.Hits(fakeprovider.PathRevoke))
	s.Equal(ConnectionStatus(store.ConnectionNeedsReauthorization), s.get(ids[0]).Status)
	s.onQueryRead("", nil)
	s.assertOAuthClientLockReleased(connector, "lock 846 must be released after delete timeout")
	s.Equal(http.StatusOK, s.serverClient.do(http.MethodGet, "/v1/agents/connectors/"+connector, nil, nil))
}

func (s *AuthorizationsSuite) TestForcedConnectorDeleteReleasesOAuthClientLockBeforeMarkingRevoked() {
	connector := s.customAtFake(func(c *core.CustomConnector) { c.RevokeOnDelete = true })
	id := s.connectedAppConnections(connector, 1)[0]
	before := s.provider.Hits(fakeprovider.PathRevoke)
	tx := s.lockDefinition(connector)
	defer func() { _ = tx.Rollback() }()
	entered, unblock := s.pauseFirstRevoke()

	deleted := make(chan *httptest.ResponseRecorder, 1)
	go func() { deleted <- s.serveDeleteAnswer(context.Background(), s.forcedConnectorPath(connector)) }()
	awaitWithin(s, entered, "forced delete did not enter revoke")
	// We hold the credential lock after readRevocableGrants so markRevoked blocks while we verify
	// the OAuth client lock is released.
	releaseCreds := s.holdCredentials(id)
	defer releaseCreds()
	unblock()
	waiting := s.deleteWaitingOn(tx)
	_, err := tx.ExecContext(context.Background(), "SELECT pg_cancel_backend(?)", waiting)
	s.Require().NoError(err)
	s.awaitCredentialWaiter(id)

	s.assertOAuthClientLockReleased(connector, "lock 846 must already be released before markRevoked")
	releaseCreds()

	answer := awaitWithin(s, deleted, "forced delete did not finish after releasing credential lock")
	s.Equal(http.StatusInternalServerError, answer.Code, answer.Body.String())
	s.Equal(before+1, s.provider.Hits(fakeprovider.PathRevoke))
	s.Equal(ConnectionStatus(store.ConnectionNeedsReauthorization), s.get(id).Status)
}

func (s *AuthorizationsSuite) TestForcedConnectorDeleteReleasesOAuthClientLockBeforeConnectionDeleted() {
	connector := s.customAtFake(func(c *core.CustomConnector) { c.RevokeOnDelete = true })
	id := s.connectedAppConnections(connector, 1)[0]
	entered, release := make(chan struct{}), make(chan struct{})
	var paused atomic.Bool
	var releaseOnce sync.Once
	unblock := func() { releaseOnce.Do(func() { close(release) }) }
	defer unblock()
	s.onQueryRead(`INSERT INTO "connector_audit"`, func(ctx context.Context) context.Context {
		if paused.CompareAndSwap(false, true) {
			close(entered)
			<-release
		}
		return ctx
	})

	deleted := make(chan *httptest.ResponseRecorder, 1)
	go func() { deleted <- s.serveDeleteAnswer(context.Background(), s.forcedConnectorPath(connector)) }()
	awaitWithin(s, entered, "forced delete did not reach connectionDeleted audit insert")

	s.assertOAuthClientLockReleased(connector, "lock 846 must already be released before connectionDeleted")
	s.assertConnectorDeleted(connector, []string{id})
	unblock()

	answer := awaitWithin(s, deleted, "forced delete did not finish after releasing audit insert")
	s.Require().Equal(http.StatusNoContent, answer.Code, answer.Body.String())
}

func (s *AuthorizationsSuite) swapGrantToOperator(ctx context.Context, id string) {
	ref := core.ConnectionRef{CustomerID: s.customerID(), ConnectionID: id}
	s.Require().NoError(s.router.credentials.Update(ctx, ref, func(state *core.CredentialState, _ func() error) (bool, error) {
		var doc map[string]any
		s.Require().NoError(json.Unmarshal(state.Credentials.Payload, &doc))
		doc["client"].(map[string]any)["owner"] = string(core.ClientOperator)
		payload, err := json.Marshal(doc)
		s.Require().NoError(err)
		state.Credentials.Payload = payload
		return true, nil
	}))
	s.Require().NoError(s.store.ConnectorConnections.SetClient(ctx, s.customerID(), id,
		store.ConnectorConnectionClient{Registration: core.ClientOperator, ClientID: s.provider.ClientID}))
}

func (s *AuthorizationsSuite) reconnectOperatorBetweenListAndRead(ids []string) func() int {
	var swapped atomic.Bool
	var hitsAfter atomic.Int64
	s.onQueryRead(`FROM "connector_definitions"`, func(ctx context.Context) context.Context {
		if swapped.CompareAndSwap(false, true) {
			for _, id := range ids {
				s.swapGrantToOperator(ctx, id)
			}
			hitsAfter.Store(int64(s.provider.Hits(fakeprovider.PathRevoke)))
		}
		return ctx
	})
	return func() int {
		s.Require().True(swapped.Load(), "reconnect hook never fired")
		return int(hitsAfter.Load())
	}
}

func (s *AuthorizationsSuite) TestRemovingTheAppsClientSkipsAnOperatorReconnectBetweenListingAndRead() {
	connector := s.operatorCustomerRevokingConnector()
	operatorID, customerID := s.appConnection(connector), s.appConnection(connector)
	s.withFakeClient(connector)
	s.connect(operatorID)
	s.connect(customerID)
	hitsAfterReconnect := s.reconnectOperatorBetweenListAndRead([]string{operatorID})

	answer := s.serveDeleteAnswer(context.Background(), oauthClientPath(connector))

	s.Require().Equal(http.StatusNoContent, answer.Code, answer.Body.String())
	s.Equal(hitsAfterReconnect()+1, s.provider.Hits(fakeprovider.PathRevoke))
	stored, err := s.store.ConnectorConnections.Get(context.Background(), s.customerID(), operatorID)
	s.Require().NoError(err)
	s.Equal(core.ClientOperator, stored.Client.Registration)
	s.Equal(s.provider.ClientID, stored.Client.ClientID)
	s.Equal(ConnectionStatus(store.ConnectionConnected), s.get(operatorID).Status)
	s.Equal(ConnectionStatus(store.ConnectionNeedsReauthorization), s.get(customerID).Status)
	s.Equal(http.StatusNotFound, s.serverClient.do(http.MethodGet, oauthClientPath(connector), nil, nil))
}

func (s *AuthorizationsSuite) TestRemovingTheAppsClientDeletesClientWithoutRevokingWhenOnlyConnectionReconnectedToOperator() {
	s.assertOperatorReconnectsDeleteWithoutRevoke(1)
}

func (s *AuthorizationsSuite) TestRemovingTheAppsClientDeletesClientWithoutRevokingWhenTwoConnectionsReconnectedToOperator() {
	s.assertOperatorReconnectsDeleteWithoutRevoke(2)
}

func (s *AuthorizationsSuite) assertOperatorReconnectsDeleteWithoutRevoke(n int) {
	connector := s.operatorCustomerRevokingConnector()
	ids := make([]string, n)
	for i := range n {
		ids[i] = s.appConnection(connector)
	}
	s.withFakeClient(connector)
	for _, id := range ids {
		s.connect(id)
	}
	hitsAfterReconnect := s.reconnectOperatorBetweenListAndRead(ids)

	answer := s.serveDeleteAnswer(context.Background(), oauthClientPath(connector))

	s.Require().Equal(http.StatusNoContent, answer.Code, answer.Body.String())
	s.Equal(hitsAfterReconnect(), s.provider.Hits(fakeprovider.PathRevoke))
	for _, id := range ids {
		stored, err := s.store.ConnectorConnections.Get(context.Background(), s.customerID(), id)
		s.Require().NoError(err)
		s.Equal(core.ClientOperator, stored.Client.Registration)
		s.Equal(s.provider.ClientID, stored.Client.ClientID)
		s.Equal(ConnectionStatus(store.ConnectionConnected), s.get(id).Status, id)
	}
	s.Equal(http.StatusNotFound, s.serverClient.do(http.MethodGet, oauthClientPath(connector), nil, nil))
}

func (s *AuthorizationsSuite) assertAppsClientDeleteSkipsSwappedGrant(field, value string) {
	connector := s.customAtFake(func(c *core.CustomConnector) { c.RevokeOnDelete = true })
	ids := s.connectedAppConnections(connector, 2)
	before := s.provider.Hits(fakeprovider.PathRevoke)
	var swapped atomic.Bool
	s.onQueryRead(`FROM "connector_definitions"`, func(ctx context.Context) context.Context {
		if swapped.CompareAndSwap(false, true) {
			ref := core.ConnectionRef{CustomerID: s.customerID(), ConnectionID: ids[0]}
			s.Require().NoError(s.router.credentials.Update(ctx, ref, func(state *core.CredentialState, _ func() error) (bool, error) {
				var doc map[string]any
				s.Require().NoError(json.Unmarshal(state.Credentials.Payload, &doc))
				doc["client"].(map[string]any)[field] = value
				payload, err := json.Marshal(doc)
				s.Require().NoError(err)
				state.Credentials.Payload = payload
				return true, nil
			}))
		}
		return ctx
	})

	answer := s.serveDeleteAnswer(context.Background(), oauthClientPath(connector))

	s.Require().Equal(http.StatusNoContent, answer.Code, answer.Body.String())
	s.Require().True(swapped.Load())
	s.Equal(before+1, s.provider.Hits(fakeprovider.PathRevoke))
	s.Empty(s.logged.lines(revokeFailed, ids[0]))
	s.Equal(ConnectionStatus(store.ConnectionConnected), s.get(ids[0]).Status)
	s.Equal(ConnectionStatus(store.ConnectionNeedsReauthorization), s.get(ids[1]).Status)
	s.Equal(http.StatusNotFound, s.serverClient.do(http.MethodGet, oauthClientPath(connector), nil, nil))
}

func (s *AuthorizationsSuite) TestRemovingTheAppsClientSkipsACustomerGrantWithDifferentClientIDBetweenListingAndRead() {
	s.assertAppsClientDeleteSkipsSwappedGrant("id", "other-client-"+s.utils.uuid())
}

func (s *AuthorizationsSuite) TestRemovingTheAppsClientSkipsAManagedGrantBetweenListingAndRead() {
	s.assertAppsClientDeleteSkipsSwappedGrant("owner", string(core.ClientManaged))
}

func (s *AuthorizationsSuite) withCIMDScheme() *atomic.Int32 {
	s.provider.Use(fakeprovider.OpenID, fakeprovider.ClientMetadataDocuments)
	clientID, fetches := s.provider.ServeClientMetadata(func(clientID string) any {
		return oauth2code.ClientMetadataDocument(clientID, []string{consentPublicURL + ConnectorCallbackPath})
	})
	scheme, err := oauth2code.New(oauth2code.Config{
		HTTP:              s.provider.Client(),
		ClientMetadataURL: clientID,
		PublicEndpoint:    loopbackOrPublic,
	})
	s.Require().NoError(err)
	previous := s.connectors.Schemes[oauth2code.Name]
	s.connectors.Schemes[oauth2code.Name] = scheme
	s.T().Cleanup(func() { s.connectors.Schemes[oauth2code.Name] = previous })
	return fetches
}

func (s *AuthorizationsSuite) reviseCustomDiscoveringConnector(id string, registration core.ClientRegistrationMethod, revokeOnDelete bool) {
	custom := core.CustomConnector{
		ID:             id,
		Name:           "Fake",
		Endpoint:       s.provider.URL + fakeprovider.PathMCP,
		Schemes:        []string{oauth2code.Name},
		Scopes:         []string{"mcp", "openid"},
		Client:         core.ClientPolicy{Registration: []core.ClientRegistrationMethod{registration}},
		RevokeOnDelete: revokeOnDelete,
	}
	manifest, err := core.CustomManifest(custom)
	s.Require().NoError(err)
	_, err = s.store.ConnectorDefinitions.Revise(context.Background(), s.customerID(), manifest)
	s.Require().NoError(err)
}

func (s *AuthorizationsSuite) customDiscoveringConnector(registration core.ClientRegistrationMethod, revokeOnDelete bool) (string, *atomic.Int32) {
	var fetches *atomic.Int32
	if registration == core.ClientCIMD {
		fetches = s.withCIMDScheme()
	} else {
		s.provider.Use(fakeprovider.OpenID)
	}
	id := "custom_fake" + strings.ReplaceAll(s.utils.uuid(), "-", "")
	s.reviseCustomDiscoveringConnector(id, registration, revokeOnDelete)
	return id, fetches
}

func (s *AuthorizationsSuite) assertStoredClientRegistration(id string, want core.ClientRegistrationMethod) {
	stored, err := s.store.ConnectorConnections.Get(context.Background(), s.customerID(), id)
	s.Require().NoError(err)
	s.Equal(want, stored.Client.Registration)
}

func (s *AuthorizationsSuite) assertForcedDeleteWaitsForInFlightDiscoveringConsent(registration core.ClientRegistrationMethod) {
	connector, fetches := s.customDiscoveringConnector(registration, true)
	id := s.appConnection(connector)
	registerBefore := s.provider.Hits(fakeprovider.PathRegister)
	b, callback := s.startedCallback(id)
	if registration == core.ClientDCR {
		s.Equal(registerBefore+1, s.provider.Hits(fakeprovider.PathRegister))
	} else {
		s.Equal(registerBefore, s.provider.Hits(fakeprovider.PathRegister))
		s.GreaterOrEqual(fetches.Load(), int32(1))
	}
	beforeRevoke := s.provider.Hits(fakeprovider.PathRevoke)
	entered, unblock := s.pauseFirstGrantAudit()
	defer unblock()
	consentDone := make(chan string, 1)
	go func() { consentDone <- b.finish(callback).Header.Get("Location") }()
	awaitWithin(s, entered, "discovering consent did not reach the audit row of its grant")

	deleted := make(chan *httptest.ResponseRecorder, 1)
	go func() { deleted <- s.serveDeleteAnswer(context.Background(), s.forcedConnectorPath(connector)) }()
	s.awaitOAuthClientWaiter(connector)
	s.Empty(deleted)
	s.Equal(http.StatusOK, s.serverClient.do(http.MethodGet, "/v1/agents/connectors/"+connector, nil, nil))
	unblock()

	s.Equal(s.landing(id, consentConnected), awaitWithin(s, consentDone, "discovering consent did not finish after releasing the audit row of its grant"))
	answer := awaitWithin(s, deleted, "forced delete did not finish after releasing consent")
	s.Require().Equal(http.StatusNoContent, answer.Code, answer.Body.String())
	s.Equal(beforeRevoke+1, s.provider.Hits(fakeprovider.PathRevoke))
	s.assertConnectorDeleted(connector, []string{id})
}

func (s *AuthorizationsSuite) TestForcedConnectorDeleteWaitsForInFlightDCRConsentAndRevokesIt() {
	s.assertForcedDeleteWaitsForInFlightDiscoveringConsent(core.ClientDCR)
}

func (s *AuthorizationsSuite) TestForcedConnectorDeleteWaitsForInFlightCIMDConsentAndRevokesIt() {
	s.assertForcedDeleteWaitsForInFlightDiscoveringConsent(core.ClientCIMD)
}

func (s *AuthorizationsSuite) assertConsentConnectionReadLogged(id, connector, level string) {
	lines := s.logged.lines(consentConnectionReadLog, id)
	s.Require().Len(lines, 1)
	s.Contains(lines[0], "level="+level)
	s.Contains(lines[0], "app_id="+s.customerID())
	s.Contains(lines[0], "connector="+connector)
	s.Contains(lines[0], "error=")
	s.Empty(s.logged.lines(consentClientLockLog, id))
}

func (s *AuthorizationsSuite) assertForcedDeleteBlocksConcurrentDiscoveringConsentMidRevoke(registration core.ClientRegistrationMethod) {
	connector, _ := s.customDiscoveringConnector(registration, true)
	existing := s.appConnection(connector)
	s.connect(existing)
	s.assertStoredClientRegistration(existing, registration)
	pending := s.appConnection(connector)
	b, callback := s.startedCallback(pending)
	beforeRevoke, beforeToken := s.provider.Hits(fakeprovider.PathRevoke), s.provider.Hits(fakeprovider.PathToken)
	entered, unblock := s.pauseFirstRevoke()

	deleted := make(chan *httptest.ResponseRecorder, 1)
	go func() { deleted <- s.serveDeleteAnswer(context.Background(), s.forcedConnectorPath(connector)) }()
	awaitWithin(s, entered, "forced delete did not enter revoke")
	consentDone := make(chan string, 1)
	go func() { consentDone <- b.finish(callback).Header.Get("Location") }()
	s.awaitOAuthClientWaiter(connector)
	s.Equal(beforeToken, s.provider.Hits(fakeprovider.PathToken))
	unblock()

	answer := awaitWithin(s, deleted, "forced delete did not finish after releasing revoke")
	s.Require().Equal(http.StatusNoContent, answer.Code, answer.Body.String())
	s.Equal(s.landing(pending, consentFailed), awaitWithin(s, consentDone, "consent did not finish after releasing revoke"))
	s.Equal(beforeRevoke+1, s.provider.Hits(fakeprovider.PathRevoke))
	s.Equal(beforeToken, s.provider.Hits(fakeprovider.PathToken))
	s.assertConsentConnectionReadLogged(pending, connector, "INFO")
	s.assertConnectorDeleted(connector, []string{existing, pending})
}

func (s *AuthorizationsSuite) TestForcedConnectorDeleteBlocksConcurrentDCRConsentMidRevoke() {
	s.assertForcedDeleteBlocksConcurrentDiscoveringConsentMidRevoke(core.ClientDCR)
}

func (s *AuthorizationsSuite) TestForcedConnectorDeleteBlocksConcurrentCIMDConsentMidRevoke() {
	s.assertForcedDeleteBlocksConcurrentDiscoveringConsentMidRevoke(core.ClientCIMD)
}

func (s *AuthorizationsSuite) TestForcedConnectorDeleteWithZeroGrantsBlocksConcurrentDCRConsent() {
	connector, _ := s.customDiscoveringConnector(core.ClientDCR, true)
	pending := s.appConnection(connector)
	b, callback := s.startedCallback(pending)
	beforeToken := s.provider.Hits(fakeprovider.PathToken)
	tx := s.lockDefinition(connector)
	defer func() { _ = tx.Rollback() }()

	deleted := make(chan *httptest.ResponseRecorder, 1)
	go func() { deleted <- s.serveDeleteAnswer(context.Background(), s.forcedConnectorPath(connector)) }()
	s.deleteWaitingOn(tx)

	consentDone := make(chan string, 1)
	go func() { consentDone <- b.finish(callback).Header.Get("Location") }()
	s.awaitOAuthClientWaiter(connector)
	s.Equal(beforeToken, s.provider.Hits(fakeprovider.PathToken))
	s.Require().NoError(tx.Rollback())

	answer := awaitWithin(s, deleted, "forced delete did not finish after releasing definition lock")
	s.Require().Equal(http.StatusNoContent, answer.Code, answer.Body.String())
	s.Equal(s.landing(pending, consentFailed), awaitWithin(s, consentDone, "consent did not finish after releasing definition lock"))
	s.Equal(beforeToken, s.provider.Hits(fakeprovider.PathToken))
	s.assertConsentConnectionReadLogged(pending, connector, "INFO")
	s.assertConnectorDeleted(connector, []string{pending})
}

func (s *AuthorizationsSuite) TestDCRConsentLogsErrorWhenPostLockConnectionReadFails() {
	connector, _ := s.customDiscoveringConnector(core.ClientDCR, true)
	id := s.appConnection(connector)
	b, callback := s.startedCallback(id)
	beforeToken := s.provider.Hits(fakeprovider.PathToken)
	release := s.holdOAuthClientLock(connector)
	defer release()

	consentDone := make(chan string, 1)
	go func() { consentDone <- b.finish(callback).Header.Get("Location") }()
	s.awaitOAuthClientWaiter(connector)
	_, err := s.store.GlobalDB().NewRaw(`UPDATE connector_connections SET metadata = '"unreadable"'::jsonb WHERE id = ?`, id).Exec(s.T().Context())
	s.Require().NoError(err)
	release()

	location := awaitWithin(s, consentDone, "consent did not finish after releasing OAuth client lock")
	s.Equal(s.landing(id, consentFailed), location)
	s.Equal(beforeToken, s.provider.Hits(fakeprovider.PathToken))
	s.assertConsentConnectionReadLogged(id, connector, "ERROR")
}

func (s *AuthorizationsSuite) TestDCRConsentTimesOutWaitingForOAuthClientLock() {
	connector, _ := s.customDiscoveringConnector(core.ClientDCR, true)
	id := s.appConnection(connector)
	b, callback := s.startedCallback(id)
	beforeToken := s.provider.Hits(fakeprovider.PathToken)
	s.boundForcedDelete(150 * time.Millisecond)
	s.boundRevoke(150 * time.Millisecond)
	release := s.holdOAuthClientLock(connector)
	defer release()

	location := s.finishCallbackWithin(b, callback)

	s.Equal(s.landing(id, consentFailed), location)
	s.Equal(beforeToken, s.provider.Hits(fakeprovider.PathToken))
	s.Equal(ConnectionStatus(store.ConnectionPending), s.get(id).Status)
	lines := s.logged.lines(consentClientLockLog, id)
	s.Require().Len(lines, 1)
	s.Contains(lines[0], "level=ERROR")
	s.Contains(lines[0], "app_id="+s.customerID())
	s.Contains(lines[0], "connector="+connector)
}

func (s *AuthorizationsSuite) assertDiscoveringConsentWithoutRevokeSkipsOAuthClientLock(registration core.ClientRegistrationMethod) {
	connector, _ := s.customDiscoveringConnector(registration, false)
	id := s.appConnection(connector)
	b, callback := s.startedCallback(id)
	release := s.holdOAuthClientLock(connector)
	defer release()

	s.Equal(s.landing(id, consentConnected), s.finishCallbackWithin(b, callback))
	s.assertStoredClientRegistration(id, registration)
}

func (s *AuthorizationsSuite) TestDCRConsentWithoutRevokeOnDeleteDoesNotTakeOAuthClientLock() {
	s.assertDiscoveringConsentWithoutRevokeSkipsOAuthClientLock(core.ClientDCR)
}

func (s *AuthorizationsSuite) TestCustomerConsentWithoutRevokeOnDeleteStillTakesOAuthClientLock() {
	connector := s.customAtFake(func(c *core.CustomConnector) { c.RevokeOnDelete = false })
	id := s.appConnection(connector)
	b, callback := s.startedCallback(id)
	beforeToken := s.provider.Hits(fakeprovider.PathToken)
	s.boundForcedDelete(150 * time.Millisecond)
	s.boundRevoke(150 * time.Millisecond)
	release := s.holdOAuthClientLock(connector)
	defer release()

	location := s.finishCallbackWithin(b, callback)

	s.Equal(s.landing(id, consentFailed), location)
	s.Equal(beforeToken, s.provider.Hits(fakeprovider.PathToken))
	s.Len(s.logged.lines(consentClientLockLog, id), 1)
}

func (s *AuthorizationsSuite) TestCIMDConsentWithoutRevokeOnDeleteDoesNotTakeOAuthClientLock() {
	s.assertDiscoveringConsentWithoutRevokeSkipsOAuthClientLock(core.ClientCIMD)
}

func (s *AuthorizationsSuite) TestBuiltinOperatorConsentWithRevokeOnDeleteDoesNotTakeOAuthClientLock() {
	connector := "fakeop" + strings.ReplaceAll(s.utils.uuid(), "-", "")
	s.builtinAtFake(connector, 1, optInRevoke)
	id := s.appConnection(connector)
	b, callback := s.startedCallback(id)
	release := s.holdOAuthClientLock(connector)
	defer release()

	s.Equal(s.landing(id, consentConnected), s.finishCallbackWithin(b, callback))
	s.assertStoredClientRegistration(id, core.ClientOperator)
}

func (s *AuthorizationsSuite) TestDCRConsentErrorOrInvalidCodeDoesNotTakeOAuthClientLock() {
	connector, _ := s.customDiscoveringConnector(core.ClientDCR, true)
	id := s.appConnection(connector)
	release := s.holdOAuthClientLock(connector)
	defer release()

	bErr, errCB := s.startedCallback(id)
	qErr := errCB.Query()
	qErr.Del("code")
	qErr.Set("error", "access_denied")
	errCB.RawQuery = qErr.Encode()
	s.Equal(s.landing(id, consentDenied), s.finishCallbackWithin(bErr, errCB))

	bErrCode, errCodeCB := s.startedCallback(id)
	qErrCode := errCodeCB.Query()
	qErrCode.Set("error", "access_denied")
	errCodeCB.RawQuery = qErrCode.Encode()
	s.Equal(s.landing(id, consentDenied), s.finishCallbackWithin(bErrCode, errCodeCB))

	bMissing, missingCB := s.startedCallback(id)
	qMissing := missingCB.Query()
	qMissing.Del("code")
	missingCB.RawQuery = qMissing.Encode()
	s.Equal(s.landing(id, consentFailed), s.finishCallbackWithin(bMissing, missingCB))

	bEmpty, emptyCB := s.startedCallback(id)
	qEmpty := emptyCB.Query()
	qEmpty.Set("code", "")
	emptyCB.RawQuery = qEmpty.Encode()
	s.Equal(s.landing(id, consentFailed), s.finishCallbackWithin(bEmpty, emptyCB))

	bDup, dupCB := s.startedCallback(id)
	qDup := dupCB.Query()
	qDup["code"] = []string{"first", "second"}
	dupCB.RawQuery = qDup.Encode()
	s.Equal(s.landing(id, consentFailed), s.finishCallbackWithin(bDup, dupCB))
}

func (s *AuthorizationsSuite) TestForcedConnectorDeleteBlocksConcurrentRev1DCRConsentAfterRev2DisablesRevokeOnDelete() {
	connector, _ := s.customDiscoveringConnector(core.ClientDCR, true)
	existing := s.appConnection(connector)
	s.connect(existing)
	pending := s.appConnection(connector)
	b, callback := s.startedCallback(pending)
	s.reviseCustomDiscoveringConnector(connector, core.ClientDCR, false)
	beforeRevoke, beforeToken := s.provider.Hits(fakeprovider.PathRevoke), s.provider.Hits(fakeprovider.PathToken)
	entered, unblock := s.pauseFirstRevoke()

	deleted := make(chan *httptest.ResponseRecorder, 1)
	go func() { deleted <- s.serveDeleteAnswer(context.Background(), s.forcedConnectorPath(connector)) }()
	awaitWithin(s, entered, "forced delete did not enter revoke")
	consentDone := make(chan string, 1)
	go func() { consentDone <- b.finish(callback).Header.Get("Location") }()
	s.awaitOAuthClientWaiter(connector)
	s.Equal(beforeToken, s.provider.Hits(fakeprovider.PathToken))
	unblock()

	answer := awaitWithin(s, deleted, "forced delete did not finish after releasing revoke")
	s.Require().Equal(http.StatusNoContent, answer.Code, answer.Body.String())
	s.Equal(s.landing(pending, consentFailed), awaitWithin(s, consentDone, "consent did not finish after releasing revoke"))
	s.Equal(beforeRevoke+1, s.provider.Hits(fakeprovider.PathRevoke))
	s.Equal(beforeToken, s.provider.Hits(fakeprovider.PathToken))
	s.assertConsentConnectionReadLogged(pending, connector, "INFO")
	s.assertConnectorDeleted(connector, []string{existing, pending})
}

func (s *AuthorizationsSuite) TestRev1DCRConsentWithoutRevokeOnDeleteSkipsOAuthClientLockAfterRev2EnablesIt() {
	connector, _ := s.customDiscoveringConnector(core.ClientDCR, false)
	id := s.appConnection(connector)
	b, callback := s.startedCallback(id)
	s.reviseCustomDiscoveringConnector(connector, core.ClientDCR, true)
	release := s.holdOAuthClientLock(connector)
	defer release()

	s.Equal(s.landing(id, consentConnected), s.finishCallbackWithin(b, callback))
	stored, err := s.store.ConnectorConnections.Get(context.Background(), s.customerID(), id)
	s.Require().NoError(err)
	s.Equal(core.ClientDCR, stored.Client.Registration)
	s.Equal(1, stored.DefinitionRevision)
}

type pauseAfterTokenTransport struct {
	base    http.RoundTripper
	paused  atomic.Bool
	entered chan struct{}
	release chan struct{}
}

func (t *pauseAfterTokenTransport) RoundTrip(req *http.Request) (*http.Response, error) {
	resp, err := t.base.RoundTrip(req)
	if err == nil && req.URL.Path == fakeprovider.PathToken && t.paused.CompareAndSwap(false, true) {
		close(t.entered)
		<-t.release
	}
	return resp, err
}

func (s *AuthorizationsSuite) pauseAfterFirstTokenExchange() (<-chan struct{}, func()) {
	entered, release := make(chan struct{}), make(chan struct{})
	var releaseOnce sync.Once
	unblock := func() { releaseOnce.Do(func() { close(release) }) }
	transport := &pauseAfterTokenTransport{
		base:    s.provider.Client().Transport,
		entered: entered,
		release: release,
	}
	scheme, err := oauth2code.New(oauth2code.Config{
		HTTP: &http.Client{Transport: transport},
		Clients: func(ctx context.Context, ref core.ConnectionRef, m core.ResolvedManifest, registration core.ClientRegistrationMethod) (oauth2code.Client, bool, error) {
			return ConnectorClients(s.store, s.sealer, s.clientKeys.Load(), func(string) string { return "" })(ctx, ref, m, registration)
		},
		PublicEndpoint: loopbackOrPublic,
	})
	s.Require().NoError(err)
	previous := s.connectors.Schemes[oauth2code.Name]
	s.connectors.Schemes[oauth2code.Name] = scheme
	s.T().Cleanup(func() {
		unblock()
		s.connectors.Schemes[oauth2code.Name] = previous
	})
	return entered, unblock
}

func (s *AuthorizationsSuite) grantRevokedAuditCount(id string) int {
	events, err := s.store.ConnectorAuditEvents.Select(context.Background(), s.customerID(), store.AuditFilter{ConnectionID: id})
	s.Require().NoError(err)
	count := 0
	for _, event := range events {
		if event.Action == store.AuditGrantRevoked && event.Reason == store.AuditReasonDeleted {
			count++
		}
	}
	return count
}

func (s *AuthorizationsSuite) TestDeletingAPendingConnectionWaitsForCredentialLock() {
	connector := s.customAtFake(func(c *core.CustomConnector) { c.RevokeOnDelete = true })
	id := s.appConnection(connector)
	release := s.holdCredentials(id)
	defer release()

	deleted := make(chan *httptest.ResponseRecorder, 1)
	go func() { deleted <- s.serveDeleteAnswer(context.Background(), "/v1/agents/connections/"+id) }()
	s.awaitCredentialWaiter(id)
	s.Empty(deleted)
	release()

	answer := awaitWithin(s, deleted, "pending delete did not finish after releasing credential lock")
	s.Require().Equal(http.StatusNoContent, answer.Code, answer.Body.String())
	s.Equal(http.StatusNotFound, s.serverClient.do(http.MethodGet, "/v1/agents/connections/"+id, nil, nil))
}

func (s *AuthorizationsSuite) TestDeletingAPendingConnectionAfterConcurrentConsentCommitsRevokesAndAuditsFreshGrant() {
	connector := s.customAtFake(func(c *core.CustomConnector) { c.RevokeOnDelete = true })
	id := s.appConnection(connector)
	b, callback := s.startedCallback(id)
	beforeRevoke := s.provider.Hits(fakeprovider.PathRevoke)
	beforeRevoked := len(s.provider.Revoked())
	tokenEntered, unblockToken := s.pauseAfterFirstTokenExchange()
	recordEntered, unblockRecord := s.pauseFirstGrantAudit()
	defer unblockToken()
	defer unblockRecord()

	consentDone := make(chan string, 1)
	go func() { consentDone <- b.finish(callback).Header.Get("Location") }()
	awaitWithin(s, tokenEntered, "consent did not finish /token exchange")

	// We pause deleteConnection after reading the pending row until consent commits because we
	// want deleteConnection to enter lock 839 with empty pre-lock CredentialsSealed.
	s.afterSelectOnce(`FROM "connector_connections"`, func() {
		unblockToken()
		awaitWithin(s, recordEntered, "consent did not commit credentials before delete acquired lock 839")
	})

	deleted := s.serveDeleteAnswer(context.Background(), "/v1/agents/connections/"+id)
	s.Require().Equal(http.StatusNoContent, deleted.Code, deleted.Body.String())
	unblockRecord()

	s.Equal(s.landing(id, consentConnected), awaitWithin(s, consentDone, "consent did not finish after delete"))
	s.Equal(beforeRevoke+1, s.provider.Hits(fakeprovider.PathRevoke))
	s.Equal([]string{"refresh_token"}, s.provider.Revoked()[beforeRevoked:])
	s.Equal(1, s.grantRevokedAuditCount(id))
	s.Empty(s.logged.lines(revokeFailed, id))
	s.Empty(s.logged.lines(deleteTokenReadWarnLog, id))
	s.Equal(http.StatusNotFound, s.serverClient.do(http.MethodGet, "/v1/agents/connections/"+id, nil, nil))
}

func (s *AuthorizationsSuite) TestConsentRevokesNewlyMintedGrantWhenConnectionIsDeletedDuringTokenExchange() {
	connector := s.customAtFake(func(c *core.CustomConnector) { c.RevokeOnDelete = true })
	id := s.appConnection(connector)
	b, callback := s.startedCallback(id)
	beforeRevoke := s.provider.Hits(fakeprovider.PathRevoke)
	beforeRevoked := len(s.provider.Revoked())
	tokenEntered, unblockToken := s.pauseAfterFirstTokenExchange()
	revokeEntered, unblockRevoke := s.pauseFirstRevoke()
	defer unblockToken()
	defer unblockRevoke()

	consentDone := make(chan string, 1)
	go func() { consentDone <- b.finish(callback).Header.Get("Location") }()
	awaitWithin(s, tokenEntered, "consent did not reach post-token pause")

	delAnswer := s.serveDeleteAnswer(context.Background(), "/v1/agents/connections/"+id)
	s.Require().Equal(http.StatusNoContent, delAnswer.Code, delAnswer.Body.String())
	s.Equal(beforeRevoke, s.provider.Hits(fakeprovider.PathRevoke))
	s.Zero(s.grantRevokedAuditCount(id))

	unblockToken()
	awaitWithin(s, revokeEntered, "consent did not revoke newly minted grant after delete")

	// Forced connector delete must block on lock 846 until the deleted_connection revocation
	// finishes because deleting early drops the connector definitions.
	forcedDeleted := make(chan *httptest.ResponseRecorder, 1)
	go func() { forcedDeleted <- s.serveDeleteAnswer(context.Background(), s.forcedConnectorPath(connector)) }()
	s.awaitOAuthClientWaiter(connector)
	s.Empty(forcedDeleted)
	s.Equal(http.StatusOK, s.serverClient.do(http.MethodGet, "/v1/agents/connectors/"+connector, nil, nil))
	unblockRevoke()

	s.Equal(s.landing(id, consentFailed), awaitWithin(s, consentDone, "consent did not finish after revoke"))
	forcedAnswer := awaitWithin(s, forcedDeleted, "forced delete did not finish after deleted_connection revoke")
	s.Require().Equal(http.StatusNoContent, forcedAnswer.Code, forcedAnswer.Body.String())
	s.Equal(beforeRevoke+1, s.provider.Hits(fakeprovider.PathRevoke))
	s.Equal([]string{"refresh_token"}, s.provider.Revoked()[beforeRevoked:])
	s.Zero(s.grantRevokedAuditCount(id))
	lines := s.logged.lines(consentDeletedGrantLog, id)
	s.Require().Len(lines, 1)
	s.Contains(lines[0], "level=INFO")
	s.Contains(lines[0], "app_id="+s.customerID())
	s.Contains(lines[0], "connector="+connector)
	s.Contains(lines[0], "error=")
	s.assertConnectorDeleted(connector, []string{id})
}

func (s *AuthorizationsSuite) TestDeletedConnectionRevokesNewlyMintedRev2GrantWhenUpgradingFromNonRevokingRev1() {
	connector, _ := s.customDiscoveringConnector(core.ClientDCR, false)
	id := s.appConnection(connector)
	s.reviseCustomDiscoveringConnector(connector, core.ClientDCR, true)
	b, callback := s.startedCallback(id)
	beforeRevoke := s.provider.Hits(fakeprovider.PathRevoke)
	beforeRevoked := len(s.provider.Revoked())
	tokenEntered, unblockToken := s.pauseAfterFirstTokenExchange()
	defer unblockToken()

	consentDone := make(chan string, 1)
	go func() { consentDone <- b.finish(callback).Header.Get("Location") }()
	awaitWithin(s, tokenEntered, "consent did not reach post-token pause")

	delAnswer := s.serveDeleteAnswer(context.Background(), "/v1/agents/connections/"+id)
	s.Require().Equal(http.StatusNoContent, delAnswer.Code, delAnswer.Body.String())
	unblockToken()

	s.Equal(s.landing(id, consentFailed), awaitWithin(s, consentDone, "consent did not finish after delete"))
	s.Equal(beforeRevoke+1, s.provider.Hits(fakeprovider.PathRevoke))
	s.Equal([]string{"refresh_token"}, s.provider.Revoked()[beforeRevoked:])
	s.Zero(s.grantRevokedAuditCount(id))
	lines := s.logged.lines(consentDeletedGrantLog, id)
	s.Require().Len(lines, 1)
	s.Contains(lines[0], "level=INFO")
	s.Contains(lines[0], "app_id="+s.customerID())
	s.Contains(lines[0], "connector="+connector)
	s.Contains(lines[0], "error=")
}

func (s *AuthorizationsSuite) TestConsentRevokesNewlyMintedGrantWhenConnectionIsSoftDeletedBeforeSave() {
	connector := s.customAtFake(func(c *core.CustomConnector) { c.RevokeOnDelete = true })
	id := s.appConnection(connector)
	b, callback := s.startedCallback(id)
	beforeRevoke := s.provider.Hits(fakeprovider.PathRevoke)
	beforeRevoked := len(s.provider.Revoked())
	s.beforeQueryOnce("AND (revision = 1) AND (deleted_at IS NULL)", func() {
		s.Require().NoError(s.store.ConnectorConnections.Delete(context.Background(), s.customerID(), id))
	})

	location := s.finishCallbackWithin(b, callback)

	s.Equal(s.landing(id, consentFailed), location)
	s.Equal(beforeRevoke+1, s.provider.Hits(fakeprovider.PathRevoke))
	s.Equal([]string{"refresh_token"}, s.provider.Revoked()[beforeRevoked:])
	s.Zero(s.grantRevokedAuditCount(id))
	lines := s.logged.lines(consentDeletedGrantLog, id)
	s.Require().Len(lines, 1)
	s.Contains(lines[0], "level=INFO")
	s.Contains(lines[0], "app_id="+s.customerID())
	s.Contains(lines[0], "connector="+connector)
	s.Contains(lines[0], "error=")
}

func (s *AuthorizationsSuite) TestDeletingABoundConnectionRevokesNothingAndLogsNoReadWarning() {
	connector := s.customAtFake(func(c *core.CustomConnector) { c.RevokeOnDelete = true })
	id := s.appConnection(connector)
	s.connect(id)
	s.Require().Equal(http.StatusCreated, s.serverClient.do(http.MethodPost, "/v1/agents/configs", map[string]any{
		"name": "binder-" + s.utils.uuid(), "connectors": []map[string]any{{"name": "crm", "connector_id": connector,
			"connection": map[string]any{"type": "fixed", "connection_id": id}, "tools": []map[string]any{}, "tool_patterns": []string{"*"}}},
	}, nil))
	beforeRevoke := s.provider.Hits(fakeprovider.PathRevoke)

	answer := s.serveDeleteAnswer(context.Background(), "/v1/agents/connections/"+id)

	s.Equal(http.StatusConflict, answer.Code, answer.Body.String())
	s.Contains(answer.Body.String(), `"code":"conflict"`)
	s.Equal(beforeRevoke, s.provider.Hits(fakeprovider.PathRevoke))
	s.Zero(s.grantRevokedAuditCount(id))
	s.Empty(s.logged.lines(deleteTokenReadWarnLog, id))
	s.NoError(s.refresh(id))
}

func (s *AuthorizationsSuite) TestDeletingAConnectionRemovedBeforeCredentialLockReturns404WithoutWarningOrRevoke() {
	connector := s.customAtFake(func(c *core.CustomConnector) { c.RevokeOnDelete = true })
	id := s.appConnection(connector)
	s.connect(id)
	beforeRevoke := s.provider.Hits(fakeprovider.PathRevoke)
	release := s.holdCredentials(id)
	defer release()

	deleted := make(chan *httptest.ResponseRecorder, 1)
	go func() { deleted <- s.serveDeleteAnswer(context.Background(), "/v1/agents/connections/"+id) }()
	s.awaitCredentialWaiter(id)
	s.Require().NoError(s.store.ConnectorConnections.Delete(context.Background(), s.customerID(), id))
	release()

	answer := awaitWithin(s, deleted, "delete did not finish after releasing credential lock")
	s.Equal(http.StatusNotFound, answer.Code, answer.Body.String())
	var resp ErrorResponse
	s.Require().NoError(json.Unmarshal(answer.Body.Bytes(), &resp), answer.Body.String())
	s.Equal(ErrorDetail{
		Message: `the connection with ID "` + id + `" does not exist`,
		Type:    "not_found",
		Code:    "not_found",
		DocURL:  "https://getstream.io/agents/docs/api/errors/#not_found",
	}, resp.Error)
	s.Equal(beforeRevoke, s.provider.Hits(fakeprovider.PathRevoke))
	s.Zero(s.grantRevokedAuditCount(id))
	s.Empty(s.logged.lines(deleteTokenReadWarnLog, id))
}

func (s *AuthorizationsSuite) TestDeletingAConnectionWithUnreadableKeyStillDeletesWithWarning() {
	connector := s.customAtFake(func(c *core.CustomConnector) { c.RevokeOnDelete = true })
	id := s.appConnection(connector)
	s.connect(id)
	s.sealUnderUnknownKey(id)
	beforeRevoke := s.provider.Hits(fakeprovider.PathRevoke)

	answer := s.serveDeleteAnswer(context.Background(), "/v1/agents/connections/"+id)

	s.Require().Equal(http.StatusNoContent, answer.Code, answer.Body.String())
	s.Equal(beforeRevoke, s.provider.Hits(fakeprovider.PathRevoke))
	s.Equal(1, s.grantRevokedAuditCount(id))
	lines := s.logged.lines(deleteTokenReadWarnLog, id)
	s.Require().Len(lines, 1)
	s.Contains(lines[0], "level=WARN")
	s.Contains(lines[0], "app_id="+s.customerID())
	s.Contains(lines[0], "error=")
	s.Equal(http.StatusNotFound, s.serverClient.do(http.MethodGet, "/v1/agents/connections/"+id, nil, nil))
}

func (s *AuthorizationsSuite) TestDeletingAConnectionWithPreCallbackStoreErrorReturns500WithoutDeletingOrWarning() {
	connector := s.customAtFake(func(c *core.CustomConnector) { c.RevokeOnDelete = true })
	id := s.appConnection(connector)
	s.connect(id)
	beforeRevoke := s.provider.Hits(fakeprovider.PathRevoke)
	var seen atomic.Int32
	s.onQueryRead(`FROM "connector_connections"`, func(ctx context.Context) context.Context {
		if seen.Add(1) == 2 {
			expired, cancel := context.WithDeadline(ctx, time.Now().Add(-time.Second))
			cancel()
			return expired
		}
		return ctx
	})

	answer := s.serveDeleteAnswer(context.Background(), "/v1/agents/connections/"+id)

	s.Equal(http.StatusInternalServerError, answer.Code, answer.Body.String())
	s.Contains(answer.Body.String(), `"code":"internal_error"`)
	s.Equal(beforeRevoke, s.provider.Hits(fakeprovider.PathRevoke))
	s.Zero(s.grantRevokedAuditCount(id))
	s.Empty(s.logged.lines(deleteTokenReadWarnLog, id))
	s.Equal(ConnectionStatus(store.ConnectionConnected), s.get(id).Status)
}

func (s *AuthorizationsSuite) TestDeletingABoundConnectionWithUnreadableKeyReturns409() {
	connector := s.customAtFake(func(c *core.CustomConnector) { c.RevokeOnDelete = true })
	id := s.appConnection(connector)
	s.connect(id)
	s.Require().Equal(http.StatusCreated, s.serverClient.do(http.MethodPost, "/v1/agents/configs", map[string]any{
		"name": "binder-" + s.utils.uuid(), "connectors": []map[string]any{{"name": "crm", "connector_id": connector,
			"connection": map[string]any{"type": "fixed", "connection_id": id}, "tools": []map[string]any{}, "tool_patterns": []string{"*"}}},
	}, nil))
	s.sealUnderUnknownKey(id)
	beforeRevoke := s.provider.Hits(fakeprovider.PathRevoke)

	answer := s.serveDeleteAnswer(context.Background(), "/v1/agents/connections/"+id)

	s.Equal(http.StatusConflict, answer.Code, answer.Body.String())
	s.Contains(answer.Body.String(), `"code":"conflict"`)
	s.Equal(beforeRevoke, s.provider.Hits(fakeprovider.PathRevoke))
	s.Zero(s.grantRevokedAuditCount(id))
	lines := s.logged.lines(deleteTokenReadWarnLog, id)
	s.Require().Len(lines, 1)
	s.Contains(lines[0], "level=WARN")
	s.Contains(lines[0], "app_id="+s.customerID())
	s.Equal(ConnectionStatus(store.ConnectionConnected), s.get(id).Status)
}

func (s *AuthorizationsSuite) TestDeletingAConnectionWithUnreadableKeyCanceledBeforeFallbackDoesNotWarnOrDelete() {
	connector := s.customAtFake(func(c *core.CustomConnector) { c.RevokeOnDelete = true })
	id := s.appConnection(connector)
	s.connect(id)
	s.sealUnderUnknownKey(id)
	beforeRevoke := s.provider.Hits(fakeprovider.PathRevoke)
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	s.afterSelectOnce(`FROM "connector_connections"`, func() {
		s.afterSelectOnce(`FROM "connector_connections"`, cancel)
	})

	answer := s.serveDeleteAnswer(ctx, "/v1/agents/connections/"+id)

	s.Equal(http.StatusInternalServerError, answer.Code, answer.Body.String())
	s.Contains(answer.Body.String(), `"code":"internal_error"`)
	s.Equal(beforeRevoke, s.provider.Hits(fakeprovider.PathRevoke))
	s.Zero(s.grantRevokedAuditCount(id))
	s.Empty(s.logged.lines(deleteTokenReadWarnLog, id))
	s.Equal(ConnectionStatus(store.ConnectionConnected), s.get(id).Status)
}

func (s *AuthorizationsSuite) TestDeletingAConnectionCanceledWaitingForCredentialLockDoesNotDelete() {
	connector := s.customAtFake(func(c *core.CustomConnector) { c.RevokeOnDelete = true })
	id := s.appConnection(connector)
	s.connect(id)
	beforeRevoke := s.provider.Hits(fakeprovider.PathRevoke)
	release := s.holdCredentials(id)
	defer release()

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	deleted := make(chan *httptest.ResponseRecorder, 1)
	go func() { deleted <- s.serveDeleteAnswer(ctx, "/v1/agents/connections/"+id) }()
	s.awaitCredentialWaiter(id)
	cancel()

	answer := awaitWithin(s, deleted, "delete did not stop after caller canceled waiting for credential lock")
	release()
	s.Equal(http.StatusInternalServerError, answer.Code, answer.Body.String())
	s.Contains(answer.Body.String(), `"code":"internal_error"`)
	s.Equal(beforeRevoke, s.provider.Hits(fakeprovider.PathRevoke))
	s.Zero(s.grantRevokedAuditCount(id))
	s.Empty(s.logged.lines(deleteTokenReadWarnLog, id))
	s.Equal(ConnectionStatus(store.ConnectionConnected), s.get(id).Status)
}

func (s *AuthorizationsSuite) TestDeletingAConnectionWithoutCredentialStoreStillDeletes() {
	connector := s.customAtFake(func(c *core.CustomConnector) { c.RevokeOnDelete = true })
	id := s.appConnection(connector)
	s.connect(id)
	beforeRevoke := s.provider.Hits(fakeprovider.PathRevoke)
	previous := s.router.credentials
	s.router.credentials = nil
	s.T().Cleanup(func() { s.router.credentials = previous })

	answer := s.serveDeleteAnswer(context.Background(), "/v1/agents/connections/"+id)

	s.Require().Equal(http.StatusNoContent, answer.Code, answer.Body.String())
	s.Equal(beforeRevoke, s.provider.Hits(fakeprovider.PathRevoke))
	s.Equal(1, s.grantRevokedAuditCount(id))
	s.Empty(s.logged.lines(deleteTokenReadWarnLog, id))
	s.Equal(http.StatusNotFound, s.serverClient.do(http.MethodGet, "/v1/agents/connections/"+id, nil, nil))
}

func (s *AuthorizationsSuite) TestDeletingAConnectionSealedUnderAnOldKeyVersionSucceedsWithoutRewrap() {
	connector := s.customAtFake(func(c *core.CustomConnector) { c.RevokeOnDelete = true })
	id := s.appConnection(connector)
	s.connect(id)
	stored, manifest := s.held(id)
	beforeRevoke := s.provider.Hits(fakeprovider.PathRevoke)
	rotated, err := auth.NewSealerWithKeyring(2, map[int]string{1: suiteKEK, 2: suiteKEK + " v2"})
	s.Require().NoError(err)
	rotatedCreds, err := pgsealed.New(s.store, rotated)
	s.Require().NoError(err)
	previous := s.router.credentials
	s.router.credentials = rotatedCreds
	s.T().Cleanup(func() { s.router.credentials = previous })

	answer := s.serveDeleteAnswer(context.Background(), "/v1/agents/connections/"+id)

	s.Require().Equal(http.StatusNoContent, answer.Code, answer.Body.String())
	s.Equal(beforeRevoke+1, s.provider.Hits(fakeprovider.PathRevoke))
	s.assertRefusedAtTheProvider(stored, manifest)
	s.Equal(1, s.grantRevokedAuditCount(id))
	s.Empty(s.logged.lines(deleteTokenReadWarnLog, id))
}

func (s *AuthorizationsSuite) TestForcedConnectorDeleteWaitsForRev1ToRev2DCRReconnectRevoke() {
	connector, _ := s.customDiscoveringConnector(core.ClientDCR, true)
	id := s.appConnection(connector)
	s.connect(id)
	firstStored, firstManifest := s.held(id)
	s.reviseCustomDiscoveringConnector(connector, core.ClientDCR, false)
	beforeRevoke := s.provider.Hits(fakeprovider.PathRevoke)
	beforeRevoked := len(s.provider.Revoked())
	entered, unblock := s.pauseFirstRevoke()

	b, callback := s.startedCallback(id)
	done := make(chan string, 1)
	go func() { done <- b.finish(callback).Header.Get("Location") }()
	awaitWithin(s, entered, "rev1-to-rev2 reconnect did not enter revokeAtProvider")

	deleted := make(chan *httptest.ResponseRecorder, 1)
	go func() { deleted <- s.serveDeleteAnswer(context.Background(), s.forcedConnectorPath(connector)) }()
	s.awaitOAuthClientWaiter(connector)
	s.Empty(deleted)
	s.Equal(http.StatusOK, s.serverClient.do(http.MethodGet, "/v1/agents/connectors/"+connector, nil, nil))
	unblock()

	s.Equal(s.landing(id, consentConnected), awaitWithin(s, done, "reconnect did not finish after releasing revoke"))
	delAnswer := awaitWithin(s, deleted, "forced delete did not finish after rev1-to-rev2 reconnect released lock 846")
	s.Require().Equal(http.StatusNoContent, delAnswer.Code, delAnswer.Body.String())
	s.Equal(beforeRevoke+1, s.provider.Hits(fakeprovider.PathRevoke))
	s.Equal([]string{"refresh_token"}, s.provider.Revoked()[beforeRevoked:])
	s.assertRefusedAtTheProvider(firstStored, firstManifest)
	s.assertConnectorDeleted(connector, []string{id})
}

func (s *AuthorizationsSuite) TestRev1FalseToRev2TrueDCRReconnectHoldsOAuthClientLock() {
	connector, _ := s.customDiscoveringConnector(core.ClientDCR, false)
	id := s.appConnection(connector)
	s.connect(id)
	s.reviseCustomDiscoveringConnector(connector, core.ClientDCR, true)
	beforeRevoke := s.provider.Hits(fakeprovider.PathRevoke)
	entered, unblock := s.pauseFirstGrantAudit()
	defer unblock()

	b, callback := s.startedCallback(id)
	done := make(chan string, 1)
	go func() { done <- b.finish(callback).Header.Get("Location") }()
	awaitWithin(s, entered, "rev1-false to rev2-true reconnect did not reach the audit row of its grant")

	deleted := make(chan *httptest.ResponseRecorder, 1)
	go func() { deleted <- s.serveDeleteAnswer(context.Background(), s.forcedConnectorPath(connector)) }()
	s.awaitOAuthClientWaiter(connector)
	s.Empty(deleted)
	s.Equal(http.StatusOK, s.serverClient.do(http.MethodGet, "/v1/agents/connectors/"+connector, nil, nil))
	unblock()

	s.Equal(s.landing(id, consentConnected), awaitWithin(s, done, "reconnect did not finish after releasing the audit row of its grant"))
	delAnswer := awaitWithin(s, deleted, "forced delete did not finish after rev1-false to rev2-true reconnect released lock 846")
	s.Require().Equal(http.StatusNoContent, delAnswer.Code, delAnswer.Body.String())
	s.Equal(beforeRevoke+1, s.provider.Hits(fakeprovider.PathRevoke))
	s.assertConnectorDeleted(connector, []string{id})
}

func (s *AuthorizationsSuite) TestPendingRev1DCRConsentUpgradingToRev2WithoutRevokeSkipsOAuthClientLock() {
	connector, _ := s.customDiscoveringConnector(core.ClientDCR, true)
	id := s.appConnection(connector)
	s.reviseCustomDiscoveringConnector(connector, core.ClientDCR, false)
	b, callback := s.startedCallback(id)
	release := s.holdOAuthClientLock(connector)
	defer release()

	s.Equal(s.landing(id, consentConnected), s.finishCallbackWithin(b, callback))
	stored, err := s.store.ConnectorConnections.Get(context.Background(), s.customerID(), id)
	s.Require().NoError(err)
	s.Equal(core.ClientDCR, stored.Client.Registration)
	s.Equal(2, stored.DefinitionRevision)
}

func (s *AuthorizationsSuite) TestRev1ToRev2DCRReconnectWithoutRevokeOnDeleteSkipsOAuthClientLock() {
	connector, _ := s.customDiscoveringConnector(core.ClientDCR, false)
	id := s.appConnection(connector)
	s.connect(id)
	manifest, err := core.CustomManifest(core.CustomConnector{
		ID: connector, Name: "Fake v2", Endpoint: s.provider.URL + fakeprovider.PathMCP,
		Schemes: []string{oauth2code.Name}, Scopes: []string{"mcp", "openid"},
		Client: core.ClientPolicy{Registration: []core.ClientRegistrationMethod{core.ClientDCR}},
	})
	s.Require().NoError(err)
	rev2, err := s.store.ConnectorDefinitions.Revise(context.Background(), s.customerID(), manifest)
	s.Require().NoError(err)
	s.Require().Equal(2, rev2.Revision)
	b, callback := s.startedCallback(id)
	release := s.holdOAuthClientLock(connector)
	defer release()

	s.Equal(s.landing(id, consentConnected), s.finishCallbackWithin(b, callback))
	stored, err := s.store.ConnectorConnections.Get(context.Background(), s.customerID(), id)
	s.Require().NoError(err)
	s.Equal(2, stored.DefinitionRevision)
}

func (s *AuthorizationsSuite) TestSameRevisionDCRReconnectWithoutRevokeOnDeleteSkipsPreviousDefinitionRead() {
	connector, _ := s.customDiscoveringConnector(core.ClientDCR, false)
	id := s.appConnection(connector)
	s.connect(id)

	reads := s.definitionReads.during(connector, func() {
		s.connect(id)
	})
	// We expect 4 definition reads because begin and completeConsent each read latest and rev 1
	// without an extra previous-revision lookup.
	s.Equal(int64(4), reads)
}

func (s *AuthorizationsSuite) TestDCRReconnectFailsClosedWhenPreviousDefinitionReadFails() {
	connector, _ := s.customDiscoveringConnector(core.ClientDCR, true)
	id := s.appConnection(connector)
	s.connect(id)
	s.reviseCustomDiscoveringConnector(connector, core.ClientDCR, false)
	b, callback := s.startedCallback(id)
	beforeToken := s.provider.Hits(fakeprovider.PathToken)
	s.failFirstQueries("(id = '"+connector+"') AND (revision = 1) LIMIT 1", 1)

	location := s.finishCallbackWithin(b, callback)

	s.Equal(s.landing(id, consentFailed), location)
	s.Equal(beforeToken, s.provider.Hits(fakeprovider.PathToken))
	stored, err := s.store.ConnectorConnections.Get(context.Background(), s.customerID(), id)
	s.Require().NoError(err)
	s.Equal(1, stored.DefinitionRevision)
	lines := s.logged.lines(consentPrevDefinitionReadLog, id)
	s.Require().Len(lines, 1)
	s.Contains(lines[0], "level=ERROR")
	s.Contains(lines[0], "app_id="+s.customerID())
	s.Contains(lines[0], "connector="+connector)
	s.Contains(lines[0], "revision=1")
	s.Contains(lines[0], "error=")
}

func (s *AuthorizationsSuite) TestDCRReconnectLogsInfoWhenPreviousDefinitionWasDeleted() {
	connector, _ := s.customDiscoveringConnector(core.ClientDCR, true)
	id := s.appConnection(connector)
	s.connect(id)
	s.reviseCustomDiscoveringConnector(connector, core.ClientDCR, false)
	b, callback := s.startedCallback(id)
	beforeToken := s.provider.Hits(fakeprovider.PathToken)
	s.beforeQueryOnce("(id = '"+connector+"') AND (revision = 1) LIMIT 1", func() {
		_, err := s.store.ConnectorDefinitions.Delete(context.Background(), s.customerID(), connector, true)
		s.Require().NoError(err)
	})

	location := s.finishCallbackWithin(b, callback)

	s.Equal(s.landing(id, consentFailed), location)
	s.Equal(beforeToken, s.provider.Hits(fakeprovider.PathToken))
	lines := s.logged.lines(consentPrevDefinitionReadLog, id)
	s.Require().Len(lines, 1)
	s.Contains(lines[0], "level=INFO")
	s.Contains(lines[0], "app_id="+s.customerID())
	s.Contains(lines[0], "connector="+connector)
	s.Contains(lines[0], "revision=1")
	s.Contains(lines[0], "error=")
}

func (s *AuthorizationsSuite) TestDCRReconnectSkipsErrorLogWhenCanceledReadingPreviousDefinition() {
	connector, _ := s.customDiscoveringConnector(core.ClientDCR, true)
	id := s.appConnection(connector)
	s.connect(id)
	s.reviseCustomDiscoveringConnector(connector, core.ClientDCR, false)
	b, callback := s.startedCallback(id)
	beforeToken := s.provider.Hits(fakeprovider.PathToken)
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	s.hangUpOnQuery("(id = '"+connector+"') AND (revision = 1) LIMIT 1", cancel)

	request := httptest.NewRequestWithContext(ctx, http.MethodGet, callback.String(), nil)
	for _, cookie := range b.client.Jar.Cookies(callback) {
		request.AddCookie(cookie)
	}
	recorder := httptest.NewRecorder()
	s.server.Config.Handler.ServeHTTP(recorder, request)

	s.Equal(http.StatusFound, recorder.Code)
	s.Equal(s.landing(id, consentFailed), recorder.Header().Get("Location"))
	s.Equal(beforeToken, s.provider.Hits(fakeprovider.PathToken))
	s.Empty(s.logged.lines(consentPrevDefinitionReadLog, id))
	stored, err := s.store.ConnectorConnections.Get(context.Background(), s.customerID(), id)
	s.Require().NoError(err)
	s.Equal(1, stored.DefinitionRevision)
}

func (s *AuthorizationsSuite) TestBuiltinOperatorReconnectFromRevokingRevisionSkipsOAuthClientLock() {
	connector := "fakeop" + strings.ReplaceAll(s.utils.uuid(), "-", "")
	s.builtinAtFake(connector, 1, optInRevoke)
	id := s.appConnection(connector)
	s.connect(id)
	s.builtinAtFake(connector, 2, "")
	b, callback := s.startedCallback(id)
	release := s.holdOAuthClientLock(connector)
	defer release()

	s.Equal(s.landing(id, consentConnected), s.finishCallbackWithin(b, callback))
	stored, err := s.store.ConnectorConnections.Get(context.Background(), s.customerID(), id)
	s.Require().NoError(err)
	s.Equal(core.ClientOperator, stored.Client.Registration)
	s.Equal(2, stored.DefinitionRevision)
}

func (s *AuthorizationsSuite) TestRev1ToRev2DCRReconnectErrorOrInvalidCodeSkipsPreviousDefinitionRead() {
	connector, _ := s.customDiscoveringConnector(core.ClientDCR, true)
	id := s.appConnection(connector)
	s.connect(id)
	s.reviseCustomDiscoveringConnector(connector, core.ClientDCR, false)
	release := s.holdOAuthClientLock(connector)
	defer release()

	reads := s.definitionReads.during(connector, func() {
		bErr, errCB := s.startedCallback(id)
		qErr := errCB.Query()
		qErr.Del("code")
		qErr.Set("error", "access_denied")
		errCB.RawQuery = qErr.Encode()
		s.Equal(s.landing(id, consentDenied), s.finishCallbackWithin(bErr, errCB))

		bDup, dupCB := s.startedCallback(id)
		qDup := dupCB.Query()
		qDup["code"] = []string{"first", "second"}
		dupCB.RawQuery = qDup.Encode()
		s.Equal(s.landing(id, consentFailed), s.finishCallbackWithin(bDup, dupCB))
	})
	// We expect 8 reads because both callbacks read latest and rev 2 in begin and completeConsent
	// and skip rev 1 on error or duplicate code.
	s.Equal(int64(8), reads)
}

func (s *AuthorizationsSuite) TestOperatorReconnectReplacingCustomerGrantHoldsOAuthClientLockUntilRevoke() {
	connector := s.operatorCustomerRevokingConnector()
	id := s.appConnection(connector)
	b, callback := s.startedCallback(id)
	s.withFakeClient(connector)
	s.connect(id)
	firstStored, firstManifest := s.held(id)
	beforeRevoke := s.provider.Hits(fakeprovider.PathRevoke)
	beforeRevoked := len(s.provider.Revoked())
	entered, unblock := s.pauseFirstRevoke()
	defer unblock()

	consentDone := make(chan string, 1)
	go func() { consentDone <- b.finish(callback).Header.Get("Location") }()
	awaitWithin(s, entered, "operator reconnect did not enter revokeAtProvider")

	deleted := make(chan *httptest.ResponseRecorder, 1)
	go func() { deleted <- s.serveDeleteAnswer(context.Background(), oauthClientPath(connector)) }()
	s.awaitOAuthClientWaiter(connector)
	s.Empty(deleted)
	s.Equal(http.StatusOK, s.serverClient.do(http.MethodGet, oauthClientPath(connector), nil, nil))
	unblock()

	s.Equal(s.landing(id, consentConnected), awaitWithin(s, consentDone, "operator reconnect did not finish after releasing revoke"))
	delAnswer := awaitWithin(s, deleted, "client delete did not finish after operator reconnect released lock 846")
	s.Require().Equal(http.StatusNoContent, delAnswer.Code, delAnswer.Body.String())
	s.Equal(beforeRevoke+1, s.provider.Hits(fakeprovider.PathRevoke))
	s.Equal([]string{"refresh_token"}, s.provider.Revoked()[beforeRevoked:])
	s.assertRefusedAtTheProvider(firstStored, firstManifest)
	s.assertStoredClientRegistration(id, core.ClientOperator)
	s.Equal(http.StatusNotFound, s.serverClient.do(http.MethodGet, oauthClientPath(connector), nil, nil))
}

func (s *AuthorizationsSuite) TestBuiltinOperatorReconnectFromOperatorGrantSkipsOAuthClientLock() {
	connector := s.operatorCustomerRevokingConnector()
	id := s.appConnection(connector)
	s.connect(id)
	b, callback := s.startedCallback(id)
	s.boundForcedDelete(150 * time.Millisecond)
	s.boundRevoke(150 * time.Millisecond)
	release := s.holdOAuthClientLock(connector)
	defer release()

	s.Equal(s.landing(id, consentConnected), s.finishCallbackWithin(b, callback))
	s.assertStoredClientRegistration(id, core.ClientOperator)
}

func (s *AuthorizationsSuite) TestBuiltinOperatorConsentOnPendingRowWithCustomerClientRecordSkipsOAuthClientLock() {
	connector := s.operatorCustomerRevokingConnector()
	id := s.appConnection(connector)
	b, callback := s.startedCallback(id)
	s.Require().NoError(s.store.ConnectorConnections.SetClient(context.Background(), s.customerID(), id,
		store.ConnectorConnectionClient{Registration: core.ClientCustomer, ClientID: s.provider.ClientID}))
	s.boundForcedDelete(150 * time.Millisecond)
	s.boundRevoke(150 * time.Millisecond)
	release := s.holdOAuthClientLock(connector)
	defer release()

	s.Equal(s.landing(id, consentConnected), s.finishCallbackWithin(b, callback))
	s.assertStoredClientRegistration(id, core.ClientOperator)
}

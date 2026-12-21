//go:build integration

package api

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/GetStream/Vision-Agents/acceleration/internal/connectors/core"
	"github.com/GetStream/Vision-Agents/acceleration/internal/connectors/fakeprovider"
	"github.com/GetStream/Vision-Agents/acceleration/internal/store"
)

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
	const replacementClientID = "replacement-client-id"
	var once sync.Once
	var putStatus atomic.Int32
	s.provider.BeforeRevoke(func() {
		once.Do(func() {
			cancel()
			putStatus.Store(int32(s.serverClient.do(http.MethodPut, "/v1/agents/connectors/"+connector+"/oauth-client",
				ConnectorOAuthClientRequest{ClientID: replacementClientID, ClientSecret: "replacement-secret"}, nil)))
		})
	})
	defer s.provider.BeforeRevoke(nil)

	s.serveDelete(ctx, "/v1/agents/connectors/"+connector+"/oauth-client")

	s.Equal(http.StatusOK, int(putStatus.Load()))
	s.Equal(before+2, s.provider.Hits(fakeprovider.PathRevoke))
	var got StoredConnectorOAuthClient
	s.Require().Equal(http.StatusOK, s.serverClient.do(http.MethodGet, "/v1/agents/connectors/"+connector+"/oauth-client", nil, &got))
	s.Equal(replacementClientID, got.ClientID)
	for _, id := range ids {
		s.Equal(ConnectionStatus(store.ConnectionNeedsReauthorization), s.get(id).Status, id)
	}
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

//go:build integration

package api

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/binary"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"sync"
	"sync/atomic"
	"testing/fstest"
	"time"

	"github.com/GetStream/Vision-Agents/acceleration/internal/connectors/core"
	"github.com/GetStream/Vision-Agents/acceleration/internal/connectors/fakeprovider"
	"github.com/GetStream/Vision-Agents/acceleration/internal/connectors/schemes/bearer"
	"github.com/GetStream/Vision-Agents/acceleration/internal/connectors/schemes/oauth2code"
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
	var listQueries atomic.Int32
	s.onQueryRead("cc.client_registration =", func(ctx context.Context) context.Context {
		listQueries.Add(1)
		return ctx
	})

	answer := s.serveDeleteAnswer(context.Background(), "/v1/agents/connectors/"+connector+"/oauth-client")

	s.Equal(http.StatusNotFound, answer.Code, answer.Body.String())
	s.Contains(answer.Body.String(), `"code":"not_found"`)
	s.Contains(answer.Body.String(), `"no OAuth client is set for the connector with ID \"`+connector+`\""`)
	s.Zero(listQueries.Load())
	s.Equal(before, s.provider.Hits(fakeprovider.PathRevoke))
	s.Equal(ConnectionStatus(store.ConnectionConnected), s.get(id).Status)
	var got StoredConnectorOAuthClient
	s.Require().Equal(http.StatusOK, s.serverClient.do(http.MethodGet, "/v1/agents/connectors/"+connector+"/oauth-client", nil, &got))
	s.Equal(ConnectorClientRegistrationMethod(registration), got.Registration)
}

func (s *AuthorizationsSuite) TestRemovingAManagedClientWithMatchingClientIDReturns404WithoutRevoking() {
	s.assertNonCustomerClientDeleteReturns404(core.ClientManaged, "app-"+s.utils.uuid())
}

func (s *AuthorizationsSuite) TestRemovingAnOperatorClientWithMatchingClientIDReturns404WithoutRevoking() {
	s.assertNonCustomerClientDeleteReturns404(core.ClientOperator, "")
}

// hasOAuthClientWaiter reports whether Postgres shows another session retrying the OAuth client
// lock (846) for connector, either exclusively or (while an exclusive lock is held) shared.
func (s *AuthorizationsSuite) hasOAuthClientWaiter(connector string) bool {
	sum := sha256.Sum256([]byte(s.customerID() + "\x00" + connector))
	raw := binary.BigEndian.Uint32(sum[:4])
	key := int32(raw)
	var waiting bool
	err := s.store.GlobalDB().QueryRowContext(context.Background(), `SELECT EXISTS (
		SELECT 1 FROM pg_locks h JOIN pg_stat_activity a ON a.datname = current_database() AND a.pid <> h.pid
		WHERE h.locktype = 'advisory' AND h.granted AND h.classid = 846 AND h.objsubid = 2
			AND h.database = (SELECT oid FROM pg_database WHERE datname = current_database())
			AND h.objid = ?::oid
			AND NOT EXISTS (
				SELECT 1 FROM pg_locks g
				WHERE g.pid = a.pid AND g.locktype = 'advisory' AND g.granted AND g.classid = 846 AND g.objsubid = 2
					AND g.database = h.database AND g.objid = h.objid
			)
			AND (a.query = format('SELECT pg_try_advisory_lock((846)::integer, (%s)::integer)', ?::integer)
				OR (h.mode = 'ExclusiveLock' AND a.query = format('SELECT pg_try_advisory_lock_shared((846)::integer, (%s)::integer)', ?::integer))))`,
		int64(raw), key, key).Scan(&waiting)
	return err == nil && waiting
}

// awaitOAuthClientWaiter polls Postgres until another session retries the OAuth client lock (846)
// for connector, so race tests release or cancel only after contention starts.
func (s *AuthorizationsSuite) awaitOAuthClientWaiter(connector string) {
	s.Require().Eventually(func() bool {
		return s.hasOAuthClientWaiter(connector)
	}, 10*time.Second, 10*time.Millisecond)
}

func (s *AuthorizationsSuite) startedCallback(id string) (*browser, *url.URL) {
	b := s.browser()
	return b, s.consent(b.handOff(s.start(id)))
}

func (s *AuthorizationsSuite) pauseFirstClientRecord() (<-chan struct{}, func()) {
	entered, release := make(chan struct{}), make(chan struct{})
	var paused atomic.Bool
	var releaseOnce sync.Once
	unblock := func() { releaseOnce.Do(func() { close(release) }) }
	s.T().Cleanup(unblock)
	s.onQueryRead(`SET client_registration =`, func(ctx context.Context) context.Context {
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
	entered, unblock := s.pauseFirstClientRecord()
	defer unblock()
	consentDone := make(chan string, 1)
	go func() { consentDone <- b.finish(callback).Header.Get("Location") }()
	select {
	case <-entered:
	case <-time.After(5 * time.Second):
		s.FailNow("consent did not reach recordClient")
	}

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
	select {
	case <-revokeEntered:
	case <-time.After(5 * time.Second):
		s.FailNow("delete did not enter revoke")
	}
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

func (s *AuthorizationsSuite) holdOAuthClientLock(connector string) func() {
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
	select {
	case <-entered:
	case <-time.After(5 * time.Second):
		s.FailNow("could not acquire OAuth client lock")
	}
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
	select {
	case answer := <-answered:
		s.Equal(http.StatusInternalServerError, answer.Code, answer.Body.String())
		s.Contains(answer.Body.String(), `"code":"internal_error"`)
	case <-time.After(5 * time.Second):
		s.FailNow("DELETE did not stop after caller canceled waiting for OAuth client lock")
	}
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
	select {
	case location := <-done:
		s.Equal(s.landing(id, consentConnected), location)
	case <-time.After(5 * time.Second):
		s.FailNow("operator consent unexpectedly waited for OAuth client lock")
	}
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
	select {
	case rec := <-answered:
		s.Equal(http.StatusFound, rec.Code)
		s.Equal(s.landing(id, consentFailed), rec.Header().Get("Location"))
	case <-time.After(5 * time.Second):
		s.FailNow("consent did not fail after caller canceled waiting for OAuth client lock")
	}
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
	select {
	case location := <-done:
		return location
	case <-time.After(5 * time.Second):
		s.FailNow("consent callback did not finish within 5s")
		return ""
	}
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

func (s *AuthorizationsSuite) TestReconnectRestoresMCPEventSubscriptionsBeforeProviderRevoke() {
	connector := s.customAtFake(func(c *core.CustomConnector) { c.RevokeOnDelete = true })
	id := s.appConnection(connector)
	s.connect(id)
	s.setupMCPEventSubscription(connector, id)

	entered, release := make(chan struct{}), make(chan struct{})
	var revokes atomic.Int32
	var releaseOnce sync.Once
	unblock := func() { releaseOnce.Do(func() { close(release) }) }
	defer unblock()
	s.provider.BeforeRevoke(func() {
		if revokes.Add(1) == 1 {
			close(entered)
			<-release
		}
	})
	defer s.provider.BeforeRevoke(nil)

	b, callback := s.startedCallback(id)
	done := make(chan string, 1)
	go func() { done <- b.finish(callback).Header.Get("Location") }()
	select {
	case <-entered:
	case <-time.After(5 * time.Second):
		s.FailNow("reconnect did not enter revokeAtProvider")
	}

	s.Equal(1, s.mcpEventSubscriptionCount(id))

	unblock()
	select {
	case location := <-done:
		s.Equal(s.landing(id, consentConnected), location)
	case <-time.After(5 * time.Second):
		s.FailNow("reconnect did not finish after releasing revoke")
	}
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
	connector := "fakeop" + strings.ReplaceAll(s.utils.uuid(), "-", "")
	manifestYAML := strings.Replace(s.fakeManifest(connector, 1, "operator, customer", "revoke_on_delete: true\n"),
		"endpoints:\n", "endpoints:\n  revoke: "+s.provider.URL+fakeprovider.PathRevoke+"\n", 1)
	s.Require().NoError(s.store.ConnectorDefinitions.Seed(context.Background(),
		fstest.MapFS{connector + ".yaml": {Data: []byte(manifestYAML)}}))

	ids := []string{s.appConnection(connector), s.appConnection(connector)}
	// Start an operator consent before installing the customer client so this attempt skips lock 846.
	staleBrowser, staleCallback := s.startedCallback(ids[0])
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
	select {
	case <-revokeEntered:
	case <-time.After(5 * time.Second):
		s.FailNow("delete did not enter revoke")
	}

	s.Equal(s.landing(ids[0], consentConnected), s.finishCallbackWithin(staleBrowser, staleCallback))
	unblock()

	var answer *httptest.ResponseRecorder
	select {
	case answer = <-deleted:
	case <-time.After(5 * time.Second):
		s.FailNow("delete did not return after releasing revoke")
	}
	s.Require().Equal(http.StatusNoContent, answer.Code, answer.Body.String())
	s.Equal(ConnectionStatus(store.ConnectionConnected), s.get(ids[0]).Status)
	s.Equal(ConnectionStatus(store.ConnectionNeedsReauthorization), s.get(ids[1]).Status)
}

func (s *AuthorizationsSuite) TestConcurrentCustomerConsentsDoNotBlockEachOther() {
	connector := s.customAtFake(func(c *core.CustomConnector) { c.RevokeOnDelete = true })
	first, second := s.appConnection(connector), s.appConnection(connector)
	b1, cb1 := s.startedCallback(first)
	b2, cb2 := s.startedCallback(second)
	entered, unblock := s.pauseFirstClientRecord()
	defer unblock()

	firstDone := make(chan string, 1)
	go func() { firstDone <- b1.finish(cb1).Header.Get("Location") }()
	select {
	case <-entered:
	case <-time.After(5 * time.Second):
		s.FailNow("first consent did not reach recordClient")
	}

	s.Equal(s.landing(second, consentConnected), s.finishCallbackWithin(b2, cb2))
	s.False(s.hasOAuthClientWaiter(connector))
	unblock()

	select {
	case location := <-firstDone:
		s.Equal(s.landing(first, consentConnected), location)
	case <-time.After(5 * time.Second):
		s.FailNow("first consent did not finish after release")
	}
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

func (s *AuthorizationsSuite) TestCustomerConsentReleasesOAuthClientLockBeforeReconnectRevoke() {
	connector := s.customAtFake(func(c *core.CustomConnector) { c.RevokeOnDelete = true })
	id := s.appConnection(connector)
	s.connect(id)
	before := s.provider.Hits(fakeprovider.PathRevoke)
	entered, unblock := s.pauseFirstRevoke()

	b, callback := s.startedCallback(id)
	done := make(chan string, 1)
	go func() { done <- b.finish(callback).Header.Get("Location") }()
	select {
	case <-entered:
	case <-time.After(5 * time.Second):
		s.FailNow("reconnect did not enter revokeAtProvider")
	}

	ctx, cancel := context.WithTimeout(context.Background(), 500*time.Millisecond)
	defer cancel()
	s.Require().NoError(s.store.ConnectorOAuthClients.WithOAuthClientLock(ctx, s.customerID(), connector, func() error { return nil }),
		"lock 846 must already be released before reconnect revokeAtProvider")
	unblock()

	select {
	case location := <-done:
		s.Equal(s.landing(id, consentConnected), location)
	case <-time.After(5 * time.Second):
		s.FailNow("reconnect did not finish after releasing revoke")
	}
	s.Equal(before+1, s.provider.Hits(fakeprovider.PathRevoke))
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
	select {
	case <-entered:
	case <-time.After(5 * time.Second):
		s.FailNow("delete did not enter revoke")
	}
	// Hold credential lock 839 after readRevocableGrants finished so markRevokedOfClient blocks on 839.
	releaseCreds := s.holdCredentials(id)
	defer releaseCreds()
	unblock()
	s.awaitCredentialWaiter()

	ctx, cancel := context.WithTimeout(context.Background(), 500*time.Millisecond)
	defer cancel()
	s.Require().NoError(s.store.ConnectorOAuthClients.WithOAuthClientLock(ctx, s.customerID(), connector, func() error { return nil }),
		"lock 846 must already be released before markRevokedOfClient")
	s.Equal(http.StatusNotFound, s.serverClient.do(http.MethodGet, "/v1/agents/connectors/"+connector+"/oauth-client", nil, nil))
	releaseCreds()

	var answer *httptest.ResponseRecorder
	select {
	case answer = <-deleted:
	case <-time.After(5 * time.Second):
		s.FailNow("delete did not finish after releasing credential lock")
	}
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
	select {
	case <-entered:
	case <-time.After(5 * time.Second):
		s.FailNow("delete did not enter revoke")
	}

	ref := core.ConnectionRef{CustomerID: s.customerID(), ConnectionID: ids[0]}
	s.Require().NoError(s.router.credentials.Update(context.Background(), ref, func(state *core.CredentialState, _ func() error) (bool, error) {
		state.ConnectedAt = time.Now().UTC().Add(time.Minute)
		return true, nil
	}))
	unblock()

	var answer *httptest.ResponseRecorder
	select {
	case answer = <-deleted:
	case <-time.After(5 * time.Second):
		s.FailNow("delete did not finish after releasing revoke")
	}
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

	var location string
	select {
	case location = <-locationCh:
	case <-time.After(5 * time.Second):
		s.FailNow("consent did not finish after releasing OAuth client lock")
	}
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
	select {
	case <-entered:
	case <-time.After(5 * time.Second):
		s.FailNow("delete did not enter revoke")
	}

	locationCh := make(chan string, 1)
	go func() { locationCh <- b.finish(callback).Header.Get("Location") }()
	s.awaitOAuthClientWaiter(connector)
	time.Sleep(450 * time.Millisecond)
	unblock()

	var answer *httptest.ResponseRecorder
	select {
	case answer = <-deleted:
	case <-time.After(5 * time.Second):
		s.FailNow("delete did not finish after releasing revoke")
	}
	s.Require().Equal(http.StatusNoContent, answer.Code, answer.Body.String())

	var location string
	select {
	case location = <-locationCh:
	case <-time.After(5 * time.Second):
		s.FailNow("consent did not finish after delete released lock 846")
	}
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
	entered, unblock := s.pauseFirstClientRecord()
	defer unblock()

	putDone := make(chan *httptest.ResponseRecorder, 1)
	go func() {
		putDone <- s.servePutFreshOAuthCredentials(context.Background(), id, 1, fakeCustomScope)
	}()
	select {
	case <-entered:
	case <-time.After(5 * time.Second):
		s.FailNow("PUT credentials did not reach recordClient")
	}

	deleted := make(chan *httptest.ResponseRecorder, 1)
	go func() {
		deleted <- s.serveDeleteAnswer(context.Background(), oauthClientPath(connector))
	}()
	s.awaitOAuthClientWaiter(connector)
	s.Empty(deleted)
	s.Equal(http.StatusOK, s.serverClient.do(http.MethodGet, oauthClientPath(connector), nil, nil))
	unblock()

	var putAnswer, delAnswer *httptest.ResponseRecorder
	select {
	case putAnswer = <-putDone:
	case <-time.After(5 * time.Second):
		s.FailNow("PUT credentials did not finish after release")
	}
	select {
	case delAnswer = <-deleted:
	case <-time.After(5 * time.Second):
		s.FailNow("DELETE did not finish after release")
	}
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
	select {
	case <-entered:
	case <-time.After(5 * time.Second):
		s.FailNow("delete did not enter revoke")
	}

	putDone := make(chan *httptest.ResponseRecorder, 1)
	go func() {
		putDone <- s.servePutFreshOAuthCredentials(context.Background(), pending, 1, fakeCustomScope)
	}()
	s.awaitOAuthClientWaiter(connector)
	unblock()

	var delAnswer, putAnswer *httptest.ResponseRecorder
	select {
	case delAnswer = <-deleted:
	case <-time.After(5 * time.Second):
		s.FailNow("delete did not finish after releasing revoke")
	}
	select {
	case putAnswer = <-putDone:
	case <-time.After(5 * time.Second):
		s.FailNow("PUT credentials did not finish after delete released lock 846")
	}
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
	select {
	case <-entered:
	case <-time.After(5 * time.Second):
		s.FailNow("PUT credentials did not enter revokeAtProvider")
	}

	ctx, cancel := context.WithTimeout(context.Background(), 500*time.Millisecond)
	defer cancel()
	s.Require().NoError(s.store.ConnectorOAuthClients.WithOAuthClientLock(ctx, s.customerID(), connector, func() error { return nil }),
		"lock 846 must already be released before PUT credentials revokeAtProvider")
	unblock()

	var putAnswer *httptest.ResponseRecorder
	select {
	case putAnswer = <-putDone:
	case <-time.After(5 * time.Second):
		s.FailNow("PUT credentials did not finish after releasing revoke")
	}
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

	var putAnswer *httptest.ResponseRecorder
	select {
	case putAnswer = <-putDone:
	case <-time.After(5 * time.Second):
		s.FailNow("PUT credentials did not finish after releasing OAuth client lock")
	}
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

	var putAnswer *httptest.ResponseRecorder
	select {
	case putAnswer = <-putDone:
	case <-time.After(5 * time.Second):
		s.FailNow("PUT credentials did not time out waiting for OAuth client lock")
	}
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

	var putAnswer *httptest.ResponseRecorder
	select {
	case putAnswer = <-putDone:
	case <-time.After(5 * time.Second):
		s.FailNow("PUT credentials did not stop after caller canceled waiting for OAuth client lock")
	}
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
	var putAnswer *httptest.ResponseRecorder
	select {
	case putAnswer = <-putDone:
	case <-time.After(5 * time.Second):
		s.FailNow("operator PUT credentials unexpectedly waited for OAuth client lock")
	}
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
	var putAnswer *httptest.ResponseRecorder
	select {
	case putAnswer = <-putDone:
	case <-time.After(5 * time.Second):
		s.FailNow("bearer PUT credentials unexpectedly waited for OAuth client lock")
	}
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
	select {
	case <-entered:
	case <-time.After(5 * time.Second):
		s.FailNow("consent did not enter reconcileMCPEvents")
	}

	ctx, cancel := context.WithTimeout(context.Background(), 500*time.Millisecond)
	defer cancel()
	s.Require().NoError(s.store.ConnectorOAuthClients.WithOAuthClientLock(ctx, s.customerID(), connector, func() error { return nil }),
		"lock 846 must already be released before reconcileMCPEvents")
	unblock()

	select {
	case location := <-done:
		s.Equal(s.landing(id, consentConnected), location)
	case <-time.After(5 * time.Second):
		s.FailNow("consent did not finish after releasing reconcileMCPEvents")
	}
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
	select {
	case <-entered:
	case <-time.After(5 * time.Second):
		s.FailNow("delete did not enter revoke")
	}

	s.Require().Equal(http.StatusOK, s.serverClient.do(http.MethodPut, oauthClientPath(connector),
		ConnectorOAuthClientRequest{ClientID: s.provider.ClientID, ClientSecret: "rotated-" + s.utils.uuid()}, nil))
	ref := core.ConnectionRef{CustomerID: s.customerID(), ConnectionID: ids[0]}
	s.Require().NoError(s.router.credentials.Update(context.Background(), ref, func(state *core.CredentialState, _ func() error) (bool, error) {
		state.ConnectedAt = time.Now().UTC().Add(time.Minute)
		return true, nil
	}))
	unblock()

	var answer *httptest.ResponseRecorder
	select {
	case answer = <-deleted:
	case <-time.After(5 * time.Second):
		s.FailNow("delete did not finish after releasing revoke")
	}
	s.Require().Equal(http.StatusNoContent, answer.Code, answer.Body.String())
	s.Equal(before+2, s.provider.Hits(fakeprovider.PathRevoke))
	s.Equal(http.StatusOK, s.serverClient.do(http.MethodGet, oauthClientPath(connector), nil, nil))
	s.Equal(ConnectionStatus(store.ConnectionConnected), s.get(ids[0]).Status)
	s.Equal(ConnectionStatus(store.ConnectionNeedsReauthorization), s.get(ids[1]).Status)
}

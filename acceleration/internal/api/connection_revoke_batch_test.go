//go:build integration

package api

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"net/http/httputil"
	"net/url"
	"sync"
	"sync/atomic"
	"time"

	"github.com/getsentry/sentry-go"

	"github.com/GetStream/Vision-Agents/acceleration/internal/connectors/core"
	"github.com/GetStream/Vision-Agents/acceleration/internal/connectors/fakeprovider"
	"github.com/GetStream/Vision-Agents/acceleration/internal/connectors/schemes/oauth2code"
	"github.com/GetStream/Vision-Agents/acceleration/internal/store"
)

// boundRevoke sets the router's revoke timeout to the given duration for the current test.
// newRevokingClient creates a custom connector opting into revoke_on_delete at revokeURL, puts its
// OAuth client, and connects n app-owned connections.
func (s *AuthorizationsSuite) newRevokingClient(revokeURL string, n int) (string, []string) {
	connector := s.revokingConnector("customer", revokeURL, optInRevoke)
	s.putClient(connector, s.provider.ClientSecret)
	return connector, s.connectedAppConnections(connector, n)
}

type stallingRevokeServer struct {
	*httptest.Server
	hits atomic.Int32
}

// newStallingRevokeServer returns a TLS server that counts arrivals and holds every revoke
// request until canceled.
func (s *AuthorizationsSuite) newStallingRevokeServer() *stallingRevokeServer {
	stalling := &stallingRevokeServer{}
	srv := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		stalling.hits.Add(1)
		if _, err := io.ReadAll(r.Body); err != nil {
			return
		}
		select {
		case <-r.Context().Done():
		case <-time.After(5 * time.Second):
		}
	}))
	s.T().Cleanup(srv.Close)
	stalling.Server = srv
	return stalling
}

// newProxyingRevokeServer returns a TLS server that calls onToken (returning HTTP status if non-zero)
// before forwarding valid revoke requests to the suite's fake provider.
func (s *AuthorizationsSuite) newProxyingRevokeServer(onToken func(token string, r *http.Request) (status int, ok bool)) *httptest.Server {
	provider, err := url.Parse(s.provider.URL)
	s.Require().NoError(err)
	proxy := httputil.NewSingleHostReverseProxy(provider)
	proxy.Transport = s.provider.Client().Transport

	srv := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, err := io.ReadAll(r.Body)
		if err != nil {
			return
		}
		form, _ := url.ParseQuery(string(body))
		if onToken != nil {
			if status, ok := onToken(form.Get("token"), r); !ok {
				if status != 0 {
					w.WriteHeader(status)
				}
				return
			}
		}
		r.Body = io.NopCloser(bytes.NewReader(body))
		r.URL.Path = fakeprovider.PathRevoke
		proxy.ServeHTTP(w, r)
	}))
	s.T().Cleanup(srv.Close)
	return srv
}

// newConcurrentRevokeServer returns a proxying revoke server that blocks the first worker until
// a second revoke request arrives concurrently, so sequential callers time out.
func (s *AuthorizationsSuite) newConcurrentRevokeServer() *httptest.Server {
	var arrivals atomic.Int32
	concurrent := make(chan struct{})
	var closeOnce sync.Once
	return s.newProxyingRevokeServer(func(_ string, r *http.Request) (int, bool) {
		if arrivals.Add(1) >= 2 {
			closeOnce.Do(func() { close(concurrent) })
		}
		select {
		case <-concurrent:
			return 0, true
		case <-r.Context().Done():
			return 0, false
		}
	})
}

type deadlineRecordingScheme struct {
	*oauth2code.Scheme
	mu        sync.Mutex
	deadlines []time.Time
	missing   bool
	delay     time.Duration
}

func (d *deadlineRecordingScheme) Revoke(ctx context.Context, stored core.StoredCredentials, m core.ResolvedManifest) error {
	dl, ok := ctx.Deadline()
	d.mu.Lock()
	if !ok {
		d.missing = true
	} else {
		d.deadlines = append(d.deadlines, dl)
	}
	d.mu.Unlock()
	if d.delay > 0 {
		select {
		case <-time.After(d.delay):
		case <-ctx.Done():
			return ctx.Err()
		}
	}
	return d.Scheme.Revoke(ctx, stored, m)
}

func (s *AuthorizationsSuite) recordRevokeDeadlines(delay time.Duration) *deadlineRecordingScheme {
	orig := s.connectors.Schemes[oauth2code.Name]
	rec := &deadlineRecordingScheme{Scheme: s.scheme, delay: delay}
	s.connectors.Schemes[oauth2code.Name] = rec
	s.T().Cleanup(func() { s.connectors.Schemes[oauth2code.Name] = orig })
	return rec
}

func (s *AuthorizationsSuite) assertSharedDeadline(rec *deadlineRecordingScheme, expectedCount int, start time.Time, maxOffset time.Duration) {
	rec.mu.Lock()
	missing := rec.missing
	deadlines := append([]time.Time(nil), rec.deadlines...)
	rec.mu.Unlock()

	s.Require().False(missing, "every worker revoke must have a batch deadline")
	s.Require().Len(deadlines, expectedCount)
	for i, dl := range deadlines[1:] {
		s.True(dl.Equal(deadlines[0]), "worker %d received deadline %v instead of shared %v", i+1, dl, deadlines[0])
	}
	s.Less(deadlines[0].Sub(start), maxOffset, "batch deadline must use the configured revokeTimeout")
}

// refreshTokenOf reads the refresh token stored for connection id.
func (s *AuthorizationsSuite) refreshTokenOf(id string) string {
	stored, _ := s.held(id)
	var payload struct {
		RefreshToken string `json:"refresh_token"`
	}
	s.Require().NoError(json.Unmarshal(stored.Payload, &payload))
	s.Require().NotEmpty(payload.RefreshToken)
	return payload.RefreshToken
}

const revokePanicMessage = "boom in revoke"

type panicOnTokenScheme struct {
	core.Scheme
	panicToken string
}

func (p panicOnTokenScheme) Revoke(ctx context.Context, stored core.StoredCredentials, m core.ResolvedManifest) error {
	var payload struct {
		RefreshToken string `json:"refresh_token"`
	}
	if err := json.Unmarshal(stored.Payload, &payload); err == nil && payload.RefreshToken == p.panicToken {
		panic(revokePanicMessage)
	}
	return p.Scheme.Revoke(ctx, stored, m)
}

func (p panicOnTokenScheme) Client(stored core.StoredCredentials) (core.OAuthClient, error) {
	if namer, ok := p.Scheme.(core.ClientNamer); ok {
		return namer.Client(stored)
	}
	return core.OAuthClient{}, nil
}

// Removing an OAuth client with 20 stalling revokes stops at one wave after the batch timeout.
// Each timeout is logged while all 20 connections stay connected.
func (s *AuthorizationsSuite) TestRemovingTheAppsClientWith20StallingRevokesPastTimeoutFinishesInOneBudget() {
	s.Require().Equal(30*time.Second, s.router.revokeTimeout)
	s.boundRevoke(2 * time.Second)
	slow := s.newStallingRevokeServer()
	connector, ids := s.newRevokingClient(slow.URL+"/revoke", 20)

	status := s.serverClient.do(http.MethodDelete, "/v1/agents/connectors/"+connector+"/oauth-client", nil, nil)

	s.Require().Equal(http.StatusNoContent, status)
	hits := slow.hits.Load()
	s.Positive(hits, "the first wave must dial the provider before the batch timeout expires")
	s.LessOrEqual(hits, int32(8), "20 stalling revokes must stop after one batch timeout without dispatching later waves")
	s.Equal(http.StatusNotFound, s.serverClient.do(http.MethodGet, "/v1/agents/connectors/"+connector+"/oauth-client", nil, nil))
	for _, id := range ids {
		s.Equal(ConnectionStatus(store.ConnectionConnected), s.get(id).Status, id)
		s.Len(s.logged.lines(revokeFailed, id), 1, id)
	}
}

// Removing an OAuth client with 10 revokes runs concurrently across workers under one shared
// batch deadline, marking all 10 for reauthorization.
func (s *AuthorizationsSuite) TestRemovingTheAppsClientWith10SlowRevokesWithinBudgetRevokesAllConcurrently() {
	s.boundRevoke(3 * time.Second)
	rec := s.recordRevokeDeadlines(5 * time.Millisecond)
	slow := s.newConcurrentRevokeServer()
	connector, ids := s.newRevokingClient(slow.URL+"/revoke", 10)
	before := s.provider.Hits(fakeprovider.PathRevoke)
	start := time.Now()

	status := s.serverClient.do(http.MethodDelete, "/v1/agents/connectors/"+connector+"/oauth-client", nil, nil)

	s.Require().Equal(http.StatusNoContent, status)
	s.assertSharedDeadline(rec, 10, start, 10*time.Second)
	s.Equal(before+10, s.provider.Hits(fakeprovider.PathRevoke))
	for _, id := range ids {
		s.Equal(ConnectionStatus(store.ConnectionNeedsReauthorization), s.get(id).Status, id)
		s.Empty(s.logged.lines(revokeFailed, id), id)
	}
}

// A forced connector delete with 10 revokes runs concurrently across workers under one shared
// batch deadline before deleting the connector with all 10 connections.
func (s *AuthorizationsSuite) TestAForcedDeleteWith10RevokesSharesOneBatchDeadline() {
	s.boundRevoke(3 * time.Second)
	rec := s.recordRevokeDeadlines(5 * time.Millisecond)
	slow := s.newConcurrentRevokeServer()
	connector, ids := s.newRevokingClient(slow.URL+"/revoke", 10)
	before := s.provider.Hits(fakeprovider.PathRevoke)
	start := time.Now()

	status := s.serverClient.do(http.MethodDelete, "/v1/agents/connectors/"+connector+"?force=true", nil, nil)

	s.Require().Equal(http.StatusNoContent, status)
	s.assertSharedDeadline(rec, 10, start, 10*time.Second)
	s.Equal(before+10, s.provider.Hits(fakeprovider.PathRevoke))
	s.assertConnectorDeleted(connector, ids)
	for _, id := range ids {
		s.Empty(s.logged.lines(revokeFailed, id), id)
	}
}

// Deleting a user with 10 revokes runs concurrently across workers under one shared batch
// deadline before deleting all 10 connections.
func (s *AuthorizationsSuite) TestDeletingAUsersConnectionsWith10RevokesSharesOneBatchDeadline() {
	s.boundRevoke(3 * time.Second)
	rec := s.recordRevokeDeadlines(5 * time.Millisecond)
	slow := s.newConcurrentRevokeServer()
	alice := s.data.createUser()
	ids := make([]string, 0, 10)
	for range 10 {
		ids = append(ids, s.usersConnection(alice, slow.URL+"/revoke", optInRevoke))
	}
	before := s.provider.Hits(fakeprovider.PathRevoke)
	start := time.Now()

	status := s.serverClient.do(http.MethodDelete, "/v1/agents/users/"+alice.userID+"/connections", nil, nil)

	s.Require().Equal(http.StatusNoContent, status)
	s.assertSharedDeadline(rec, 10, start, 10*time.Second)
	s.Equal(before+10, s.provider.Hits(fakeprovider.PathRevoke))
	for _, id := range ids {
		s.Equal(http.StatusNotFound, s.serverClient.do(http.MethodGet, "/v1/agents/connections/"+id, nil, nil), id)
		s.Empty(s.logged.lines(revokeFailed, id), id)
	}
}

// revokeGrants runs concurrently up to revokeConcurrency without spawning unbounded goroutines
// for more than revokeConcurrency connections.
func (s *AuthorizationsSuite) TestRevokeGrantsEnforcesBoundedConcurrencyCap() {
	const expectedConcurrency = 8
	const total = 12
	s.boundRevoke(3 * time.Second)
	var inFlight, maxInFlight, arrivals atomic.Int32
	firstWaveReady := make(chan struct{})
	var closeOnce sync.Once
	gate := s.newProxyingRevokeServer(func(_ string, r *http.Request) (int, bool) {
		cur := inFlight.Add(1)
		defer inFlight.Add(-1)
		for {
			prev := maxInFlight.Load()
			if cur <= prev || maxInFlight.CompareAndSwap(prev, cur) {
				break
			}
		}
		if arrivals.Add(1) >= expectedConcurrency {
			closeOnce.Do(func() { close(firstWaveReady) })
		}
		select {
		case <-firstWaveReady:
			select {
			case <-time.After(40 * time.Millisecond):
			case <-r.Context().Done():
				return 0, false
			}
		case <-r.Context().Done():
			return 0, false
		}
		return 0, true
	})

	connector, ids := s.newRevokingClient(gate.URL+"/revoke", total)
	before := s.provider.Hits(fakeprovider.PathRevoke)

	status := s.serverClient.do(http.MethodDelete, "/v1/agents/connectors/"+connector+"/oauth-client", nil, nil)

	s.Require().Equal(http.StatusNoContent, status)
	s.Equal(int32(expectedConcurrency), maxInFlight.Load(), "active revokes must peak at 8 without exceeding it")
	s.Equal(before+total, s.provider.Hits(fakeprovider.PathRevoke))
	for _, id := range ids {
		s.Equal(ConnectionStatus(store.ConnectionNeedsReauthorization), s.get(id).Status, id)
	}
}

// Removing an OAuth client marks only connections whose revokes succeeded for reauthorization.
// Failed revokes log errors while staying connected alongside revisions without revoke_on_delete.
func (s *AuthorizationsSuite) TestRemovingTheAppsClientWithMixedRevokeOutcomesMarksOnlyRevokedConnections() {
	var failMu sync.RWMutex
	failTokens := map[string]bool{}
	var withoutOptInHits atomic.Int32
	var withoutOptInToken string
	mixed := s.newProxyingRevokeServer(func(token string, _ *http.Request) (int, bool) {
		failMu.RLock()
		isWithoutOptIn := token == withoutOptInToken && withoutOptInToken != ""
		shouldFail := failTokens[token]
		failMu.RUnlock()
		if isWithoutOptIn {
			withoutOptInHits.Add(1)
		}
		if shouldFail {
			return http.StatusInternalServerError, false
		}
		return 0, true
	})

	connector := s.revokingConnector("customer", mixed.URL+"/revoke", "")
	s.putClient(connector, s.provider.ClientSecret)
	withoutOptInID := s.connectedAppConnections(connector, 1)[0]
	withoutOptInStored, withoutOptInManifest := s.held(withoutOptInID)

	s.revise(connector, func(m *core.Manifest) { m.RevokeOnDelete = true })
	ids := s.connectedAppConnections(connector, 6)
	failIdx := map[int]bool{1: true, 4: true}
	storedByID := make(map[string]core.StoredCredentials, len(ids))
	manifestByID := make(map[string]core.ResolvedManifest, len(ids))

	failMu.Lock()
	withoutOptInToken = s.refreshTokenOf(withoutOptInID)
	for i, id := range ids {
		stored, manifest := s.held(id)
		storedByID[id] = stored
		manifestByID[id] = manifest
		if failIdx[i] {
			failTokens[s.refreshTokenOf(id)] = true
		}
	}
	failMu.Unlock()

	status := s.serverClient.do(http.MethodDelete, "/v1/agents/connectors/"+connector+"/oauth-client", nil, nil)

	s.Require().Equal(http.StatusNoContent, status)
	s.Zero(withoutOptInHits.Load(), "a connection without revoke_on_delete must not be sent to revoke")
	s.Equal(ConnectionStatus(store.ConnectionConnected), s.get(withoutOptInID).Status)
	s.Empty(s.logged.lines(revokeFailed, withoutOptInID))

	s.putClient(connector, s.provider.ClientSecret)
	s.NoError(s.renew(withoutOptInStored, withoutOptInManifest))
	for i, id := range ids {
		if failIdx[i] {
			s.Equal(ConnectionStatus(store.ConnectionConnected), s.get(id).Status, id)
			s.NoError(s.renew(storedByID[id], manifestByID[id]), id)
			s.Len(s.logged.lines(revokeFailed, id), 1, id)
		} else {
			s.Equal(ConnectionStatus(store.ConnectionNeedsReauthorization), s.get(id).Status, id)
			s.assertRefusedAtTheProvider(storedByID[id], manifestByID[id])
			s.Empty(s.logged.lines(revokeFailed, id), id)
		}
	}
}

// If a forced connector delete fails at the store, only succeeded revokes change status.
// Connections whose revokes failed stay connected with logged errors.
func (s *AuthorizationsSuite) TestAForcedDeleteThatFailsWithMixedRevokeOutcomesMarksOnlyRevokedConnections() {
	var failMu sync.RWMutex
	failTokens := map[string]bool{}
	mixed := s.newProxyingRevokeServer(func(token string, _ *http.Request) (int, bool) {
		failMu.RLock()
		shouldFail := failTokens[token]
		failMu.RUnlock()
		if shouldFail {
			return http.StatusBadGateway, false
		}
		return 0, true
	})

	connector, ids := s.newRevokingClient(mixed.URL+"/revoke", 4)
	failMu.Lock()
	failTokens[s.refreshTokenOf(ids[1])] = true
	failTokens[s.refreshTokenOf(ids[3])] = true
	failMu.Unlock()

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
	s.Equal(ConnectionStatus(store.ConnectionNeedsReauthorization), s.get(ids[0]).Status)
	s.Equal(ConnectionStatus(store.ConnectionConnected), s.get(ids[1]).Status)
	s.Equal(ConnectionStatus(store.ConnectionNeedsReauthorization), s.get(ids[2]).Status)
	s.Equal(ConnectionStatus(store.ConnectionConnected), s.get(ids[3]).Status)
	s.Len(s.logged.lines(revokeFailed, ids[1]), 1)
	s.Len(s.logged.lines(revokeFailed, ids[3]), 1)
}

// A worker panic inside revokeGrants is recovered, logged, and reported to Sentry without crashing
// the router. Remaining connections still revoke at the provider, changing status to needs_reauthorization.
func (s *AuthorizationsSuite) TestRevokeGrantsRecoversFromPanickingWorkerAndCompletesBatch() {
	transport := &sentry.MockTransport{}
	client, err := sentry.NewClient(sentry.ClientOptions{
		Transport:  transport,
		BeforeSend: store.RedactSentryEvent,
	})
	s.Require().NoError(err)
	hub := sentry.NewHub(client, sentry.NewScope())

	connector, ids := s.newRevokingClient(s.provider.URL+fakeprovider.PathRevoke, 3)
	panicToken := s.refreshTokenOf(ids[1])
	before := s.provider.Hits(fakeprovider.PathRevoke)

	orig := s.connectors.Schemes[oauth2code.Name]
	s.connectors.Schemes[oauth2code.Name] = panicOnTokenScheme{Scheme: orig, panicToken: panicToken}
	s.T().Cleanup(func() { s.connectors.Schemes[oauth2code.Name] = orig })

	ctx := sentry.SetHubOnContext(context.Background(), hub)
	status := s.serveDelete(ctx, "/v1/agents/connectors/"+connector+"/oauth-client")

	s.Require().Equal(http.StatusNoContent, status)
	s.Equal(before+2, s.provider.Hits(fakeprovider.PathRevoke))
	s.Equal(ConnectionStatus(store.ConnectionNeedsReauthorization), s.get(ids[0]).Status)
	s.Equal(ConnectionStatus(store.ConnectionConnected), s.get(ids[1]).Status)
	s.Equal(ConnectionStatus(store.ConnectionNeedsReauthorization), s.get(ids[2]).Status)
	panicLines := s.logged.lines("a grant revoke panicked", ids[1])
	s.Require().Len(panicLines, 1)
	s.Contains(panicLines[0], "stack=")
	s.Contains(panicLines[0], "app_id="+s.customerID())

	s.Require().True(hub.Flush(5 * time.Second))
	events := transport.Events()
	s.Require().Len(events, 1)
	s.Equal(sentry.LevelFatal, events[0].Level)
	s.Equal(revokePanicMessage, events[0].Message)
	s.Require().NotNil(events[0].Request)
	s.Equal(http.MethodDelete, events[0].Request.Method)
}

// Canceling the HTTP request mid-flight does not stop a revoke batch.
// All 10 connections still revoke at the provider, updating status to needs_reauthorization.
func (s *AuthorizationsSuite) TestRevokeGrantsCompletesBatchWhenCallerCancelsMidFlight() {
	connector, ids := s.newRevokingClient(s.provider.URL+fakeprovider.PathRevoke, 10)
	before := s.provider.Hits(fakeprovider.PathRevoke)

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	firstEntered := make(chan struct{})
	release := make(chan struct{})
	var once sync.Once
	s.provider.BeforeRevoke(func() {
		once.Do(func() {
			close(firstEntered)
			<-release
		})
	})
	defer s.provider.BeforeRevoke(nil)

	answered := make(chan int, 1)
	go func() {
		answered <- s.serveDelete(ctx, "/v1/agents/connectors/"+connector+"/oauth-client")
	}()

	<-firstEntered
	cancel()
	close(release)
	<-answered

	s.Equal(before+10, s.provider.Hits(fakeprovider.PathRevoke))
	for _, id := range ids {
		s.Equal(ConnectionStatus(store.ConnectionNeedsReauthorization), s.get(id).Status, id)
		s.Empty(s.logged.lines(revokeFailed, id), id)
		s.Empty(s.logged.lines(markFailed, id), id)
	}
}

// Queued connections skip definition queries after the shared batch deadline expires.
// Every connection still logs one revoke failure while staying connected.
func (s *AuthorizationsSuite) TestRevokeGrantsSkipsDefinitionQueriesAfterBatchBudgetExpires() {
	s.boundRevoke(1 * time.Second)
	slow := s.newStallingRevokeServer()
	connector, ids := s.newRevokingClient(slow.URL+"/revoke", 20)

	var status int
	expiredQueries := s.definitionReads.expiredDuring(connector, func() {
		status = s.serverClient.do(http.MethodDelete, "/v1/agents/connectors/"+connector+"/oauth-client", nil, nil)
	})

	s.Require().Equal(http.StatusNoContent, status)
	s.Zero(expiredQueries, "queued workers must not query connector_definitions after batchCtx expires")
	for _, id := range ids {
		s.Equal(ConnectionStatus(store.ConnectionConnected), s.get(id).Status, id)
		s.Len(s.logged.lines(revokeFailed, id), 1, id)
	}
}

// Connections without revoke_on_delete skip worker dispatch and definition queries.
// All 8 opted-in connections still reach the provider concurrently without waiting on them.
func (s *AuthorizationsSuite) TestRevokeGrantsSkipsConnectionsWithoutOptInWithoutUsingWorkerSlotsOrReadingDefinitions() {
	s.boundRevoke(2 * time.Second)
	var inFlight, maxInFlight, arrivals atomic.Int32
	firstWaveReady := make(chan struct{})
	var closeOnce sync.Once
	gate := s.newProxyingRevokeServer(func(_ string, r *http.Request) (int, bool) {
		cur := inFlight.Add(1)
		defer inFlight.Add(-1)
		for {
			prev := maxInFlight.Load()
			if cur <= prev || maxInFlight.CompareAndSwap(prev, cur) {
				break
			}
		}
		if arrivals.Add(1) >= 8 {
			closeOnce.Do(func() { close(firstWaveReady) })
		}
		select {
		case <-firstWaveReady:
			return 0, true
		case <-r.Context().Done():
			return 0, false
		}
	})

	connector := s.revokingConnector("customer", gate.URL+"/revoke", "")
	s.putClient(connector, s.provider.ClientSecret)
	withoutOptInIDs := s.connectedAppConnections(connector, 10)
	s.revise(connector, func(m *core.Manifest) { m.RevokeOnDelete = true })
	withOptInIDs := s.connectedAppConnections(connector, 8)
	before := s.provider.Hits(fakeprovider.PathRevoke)

	var status int
	reads := s.definitionReads.during(connector, func() {
		status = s.serverClient.do(http.MethodDelete, "/v1/agents/connectors/"+connector+"/oauth-client", nil, nil)
	})

	s.Require().Equal(http.StatusNoContent, status)
	s.Equal(int64(10), reads, "only the 2 revisions in readRevocableGrants and 8 opted-in connections should query connector_definitions")
	s.Equal(int32(8), maxInFlight.Load(), "all 8 opted-in connections must run concurrently")
	s.Equal(before+8, s.provider.Hits(fakeprovider.PathRevoke))
	for _, id := range withoutOptInIDs {
		s.Equal(ConnectionStatus(store.ConnectionConnected), s.get(id).Status, id)
		s.Empty(s.logged.lines(revokeFailed, id), id)
	}
	for _, id := range withOptInIDs {
		s.Equal(ConnectionStatus(store.ConnectionNeedsReauthorization), s.get(id).Status, id)
		s.Empty(s.logged.lines(revokeFailed, id), id)
	}
}

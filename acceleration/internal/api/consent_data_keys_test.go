//go:build integration

package api

import (
	"bytes"
	"context"
	"crypto/rand"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/stretchr/testify/suite"

	"github.com/GetStream/Vision-Agents/acceleration/internal/api/apierr"
	"github.com/GetStream/Vision-Agents/acceleration/internal/api/reqctx"
	"github.com/GetStream/Vision-Agents/acceleration/internal/appkeys"
	"github.com/GetStream/Vision-Agents/acceleration/internal/appkeys/appkeystest"
	"github.com/GetStream/Vision-Agents/acceleration/internal/auth"
	"github.com/GetStream/Vision-Agents/acceleration/internal/connectors/core"
	"github.com/GetStream/Vision-Agents/acceleration/internal/connectors/fakeprovider"
	"github.com/GetStream/Vision-Agents/acceleration/internal/connectors/schemes/oauth2code"
	"github.com/GetStream/Vision-Agents/acceleration/internal/connectors/slackapps"
	"github.com/GetStream/Vision-Agents/acceleration/internal/routing"
	"github.com/GetStream/Vision-Agents/acceleration/internal/session"
	"github.com/GetStream/Vision-Agents/acceleration/internal/store"
	"github.com/GetStream/Vision-Agents/acceleration/internal/testenv"
)

// The two record labels, written out so a test fails when a rename would leave dashboards
// without their series.
const (
	attemptKind     = "connector_authorization_attempts"
	configTokenKind = "connector_config_tokens"
)

// ConsentDataKeysSuite is an authorization attempt and a configuration token under the app's
// data key: a consent started, handed off and called back, and a configuration token rotated
// and used. Each server of a test is one router, and a router built with new data keys holds
// none of them yet, as another pod would. It does not run in parallel, so the counters it
// reads move only with its own tests.
type ConsentDataKeysSuite struct {
	suite.Suite
	db        *store.Store
	sealer    *auth.Sealer
	provider  *fakeprovider.Server
	registry  core.Registry
	slackApps *slackapps.Client
	kms       *appkeystest.KMS
	app       string
	// connection is the test's app-owned connection to a custom connector at the fake provider.
	connection store.ConnectorConnection
	// servedAtStart is whether both counters were served before any test of the suite counted.
	servedAtStart bool
	// logged is what the test's routers logged.
	logged *lockedLog
}

func TestConsentDataKeysSuite(t *testing.T) {
	suite.Run(t, new(ConsentDataKeysSuite))
}

func (s *ConsentDataKeysSuite) SetupSuite() {
	dsn := os.Getenv("ROUTER_POSTGRES_DSN")
	if dsn == "" {
		s.T().Skip("ROUTER_POSTGRES_DSN not set")
	}
	s.servedAtStart = appkeystest.Served(s.T(), attemptKind) && appkeystest.Served(s.T(), configTokenKind)
	db, err := store.Open(testenv.Database(dsn, "api_consentkeys"))
	s.Require().NoError(err)
	s.T().Cleanup(func() { _ = db.Close() })
	s.Require().NoError(db.Migrate(s.T().Context()))
	s.db = db
	s.sealer, err = auth.NewSealerWithKeyring(1, map[int]string{1: "consent data keys test key"})
	s.Require().NoError(err)
	s.provider = fakeprovider.New(s.T(), fakeprovider.CommaScopes)
	s.provider.AllowRedirect(consentPublicURL + ConnectorCallbackPath)
	scheme, err := oauth2code.New(oauth2code.Config{HTTP: s.provider.Client(),
		Clients: func(context.Context, core.ConnectionRef, core.ResolvedManifest, core.ClientRegistrationMethod) (oauth2code.Client, bool, error) {
			return oauth2code.Client{ID: s.provider.ClientID, Secret: s.provider.ClientSecret}, true, nil
		},
		PublicEndpoint: loopbackOrPublic})
	s.Require().NoError(err)
	s.registry = core.Registry{Schemes: map[string]core.Scheme{oauth2code.Name: scheme}}
	s.slackApps, err = slackapps.New(slackapps.Config{HTTP: s.provider.Client(), BaseURL: s.provider.URL + fakeprovider.PathSlackAPI})
	s.Require().NoError(err)
}

func (s *ConsentDataKeysSuite) SetupTest() {
	s.kms = appkeystest.NewKMS()
	s.logged = &lockedLog{}
	s.app = "app-" + rand.Text()
	connector := store.CustomPrefix + "consentkeys" + strings.ToLower(rand.Text())
	manifest, err := core.ParseManifest([]byte(`
id: ` + connector + `
revision: 1
name: Fake
endpoints:
  authorize: ` + s.provider.URL + fakeprovider.PathAuthorize + `
  token: ` + s.provider.URL + fakeprovider.PathToken + `
  mcp: ` + s.provider.URL + fakeprovider.PathMCP + `
schemes: [oauth2_code]
client:
  registration: [customer]
  auth_method: client_secret_post
scopes:
  list: [read]
tool_sources:
  - kind: mcp
    endpoint: mcp
`))
	s.Require().NoError(err)
	_, err = s.db.ConnectorDefinitions.Revise(s.T().Context(), s.app, manifest)
	s.Require().NoError(err)
	s.connection = store.ConnectorConnection{CustomerID: s.app, ConnectorID: connector, DefinitionRevision: 1,
		OwnerType: store.OwnerApp, AuthScheme: oauth2code.Name}
	s.Require().NoError(s.db.ConnectorConnections.Insert(s.T().Context(), s.registry, &s.connection))
}

func (s *ConsentDataKeysSuite) TestBothRecordsAreCountedFromTheStart() {
	s.True(s.servedAtStart)
}

// AC-6: a consent sealed under the app's data key at its start and at its handoff reaches the
// provider at its callback, which refuses the made-up code, so the browser gets the failed
// redirect. A data-key attempt that did not open would be answered 400 instead.
func (s *ConsentDataKeysSuite) TestAConsentUnderTheDataKeyEndsInTheFailedRedirectForAMadeUpCode() {
	router := s.server(s.keys(true))
	opens := appkeystest.KEKOpens(s.T(), attemptKind)

	started := s.start(router)
	row := s.attempt(started.ID)
	s.Equal(new(1), row.AttemptDataKeyVersion)
	s.Equal(1, row.KEKVersion, "the table's CHECK needs a key version beside a sealed attempt")
	s.Error(s.openUnderRoutersKey(row), "the router's key does not open it")
	state, cookies := s.handOff(router, started)
	row = s.attempt(started.ID)
	s.Equal(new(1), row.AttemptDataKeyVersion)
	s.Error(s.openUnderRoutersKey(row))
	answer := s.callback(router, state, cookies)

	s.Equal(http.StatusFound, answer.Code, answer.Body.String())
	s.Equal(s.failedLanding(), answer.Header().Get("Location"))
	s.Equal(opens, appkeystest.KEKOpens(s.T(), attemptKind), "every open was under the data key")
}

// A router that holds none of the app's data keys while KMS is down cannot open the attempt.
// The browser gets the failed redirect, not the 400 of an unknown consent, and the attempt is
// left open: the router that holds the key still finishes it. The redirect does not name the
// connection, since without the opened attempt the browser's cookie is not checked.
func (s *ConsentDataKeysSuite) TestAKeyFaultAtTheCallbackEndsInTheFailedRedirectAndConsumesNothing() {
	warm := s.server(s.keys(true))
	started := s.start(warm)
	state, cookies := s.handOff(warm, started)
	outage := "kms: the test's outage " + rand.Text()
	s.kms.Fail(errors.New(outage))

	for name, router := range map[string]*Server{"KMS down": s.server(s.keys(true)), "no data keys": s.server(nil)} {
		answer := s.callback(router, state, cookies)
		s.Equal(http.StatusFound, answer.Code, "%s: %s", name, answer.Body.String())
		s.Equal(consentDashboard+"?status="+consentFailed, answer.Header().Get("Location"),
			"%s: the redirect names no connection before the cookie is checked", name)
		s.NotContains(answer.Body.String(), outage, name)
	}
	s.Contains(s.logged.String(), "the key that protects", "the request log has the cause")

	_, err := s.db.ConnectorAuthorizationAttempts.GetByState(s.T().Context(), state)
	s.Require().NoError(err, "the attempt is still open")
	answer := s.callback(warm, state, cookies)
	s.Equal(http.StatusFound, answer.Code)
	_, err = s.db.ConnectorAuthorizationAttempts.GetByState(s.T().Context(), state)
	s.ErrorIs(err, store.ErrNoAuthorizationAttempt, "the router that holds the key consumed it")
}

// A router that cannot open a consent's held grant while KMS is down answers a confirmation with
// the retryable 503 and keeps the grant, so the same confirmation succeeds on the router that holds the key.
func (s *ConsentDataKeysSuite) TestAKeyFaultAtAConfirmationIsA503AndKeepsTheGrant() {
	warm := s.server(s.keys(true))
	held := s.held(warm)
	s.kms.Fail(errors.New("kms: the test's outage " + rand.Text()))

	_, _, err := s.server(s.keys(true)).confirmConsent(s.T().Context(), held.session, held.user, held.ID, held.code)

	s.Equal(errAttemptKeyUnavailable, err)
	connection, status, err := warm.confirmConsent(s.T().Context(), held.session, held.user, held.ID, held.code)
	s.Require().NoError(err)
	s.Equal(s.connection.ID, connection)
	s.Equal(consentConnected, status)
}

// The connection's stored grant is under the app's data key, which a router cannot open while KMS is down, so the
// credential store fails a confirmation before its write runs. The held grant is stored nowhere, and the router
// revokes it.
func (s *ConsentDataKeysSuite) TestAHeldGrantWhoseWriteNeverRanIsRevoked() {
	s.connectedAtARevokingRevision()
	held := s.held(s.server(nil))
	before := len(s.provider.Revoked())
	s.kms.Fail(errors.New("kms: the test's outage " + rand.Text()))

	_, status, err := s.server(s.keys(true)).confirmConsent(s.T().Context(), held.session, held.user, held.ID, held.code)

	s.Require().NoError(err)
	s.Equal(consentFailed, status)
	s.Equal(heldGrantRevoked, s.provider.Revoked()[before:])
}

// writeLost runs the credential store's write and then says its reply was lost, as a connection that drops after a
// commit does.
type writeLost struct{ core.CredentialStore }

func (w writeLost) Update(ctx context.Context, ref core.ConnectionRef,
	fn func(state *core.CredentialState, checkpoint func() error) (bool, error)) error {
	if err := w.CredentialStore.Update(ctx, ref, fn); err != nil {
		return err
	}
	return errors.New("the reply of the write was lost")
}

// A write that failed after it ran may have landed, so the router does not revoke the grant it may have stored.
func (s *ConsentDataKeysSuite) TestAHeldGrantWhoseWriteFailedAfterItRanIsNotRevoked() {
	s.connectedAtARevokingRevision()
	held := s.held(s.server(nil))
	before := len(s.provider.Revoked())
	router := s.server(s.keys(true))
	router.credentials = writeLost{router.credentials}

	_, status, err := router.confirmConsent(s.T().Context(), held.session, held.user, held.ID, held.code)

	s.Require().NoError(err)
	s.Equal(consentFailed, status)
	s.Empty(s.provider.Revoked()[before:], "the write ran, so it may have landed")
}

// The caller of a user delete hangs up once the delete committed, while another open of the same data key is still
// unwrapping it. The delete waits for that unwrap and still revokes the grant that a consent of the user held.
func (s *ConsentDataKeysSuite) TestAUserDeleteWhoseCallerHangsUpAfterItCommittedRevokesTheGrantAConsentHeld() {
	s.reviseToRevokeOnDelete()
	owner := "owner-" + rand.Text()
	s.connection = store.ConnectorConnection{CustomerID: s.app, ConnectorID: s.connection.ConnectorID, DefinitionRevision: 2,
		OwnerType: store.OwnerUser, OwnerID: owner, AuthScheme: oauth2code.Name}
	s.Require().NoError(s.db.ConnectorConnections.Insert(s.T().Context(), s.registry, &s.connection))
	held := s.held(s.server(s.keys(true)))
	used, err := s.db.ConnectorAuthorizationAttempts.ConsumedOfConnector(s.T().Context(), s.app, s.connection.ConnectorID)
	s.Require().NoError(err)
	s.Require().Len(used, 1)
	s.Require().Equal(held.ID, used[0].ID)
	row := used[0]
	before := len(s.provider.Revoked())
	router := s.server(s.keys(true))
	s.kms.Hold()
	s.T().Cleanup(s.kms.Release)
	opened := s.kms.Unwraps()
	unwrapping := make(chan struct{})
	go func() {
		defer close(unwrapping)
		router.unconfirmedGrant(s.T().Context(), row)
	}()
	s.Require().Eventually(func() bool { return s.kms.Unwraps() > opened }, 5*time.Second, time.Millisecond,
		"another open began to unwrap the app's data key")
	gone, hangUp := context.WithCancel(reqctx.WithCustomer(s.T().Context(), s.app))
	defer hangUp()
	answered := make(chan error, 1)
	go func() {
		_, err := router.deleteUserConnections(gone, &deleteUserConnectionsRequest{UserID: owner})
		answered <- err
	}()
	s.Require().Eventually(func() bool {
		var left int
		err := s.db.GlobalDB().QueryRowContext(s.T().Context(),
			"SELECT count(*) FROM connector_connections WHERE customer_id = ? AND owner_id = ?", s.app, owner).Scan(&left)
		return err == nil && left == 0
	}, 5*time.Second, time.Millisecond, "the delete committed")

	hangUp()

	select {
	case <-answered:
		s.Fail("the delete answered before the unwrap it waits for ended")
	case <-time.After(250 * time.Millisecond):
	}
	s.kms.Release()
	select {
	case err := <-answered:
		s.NoError(err)
	case <-time.After(5 * time.Second):
		s.FailNow("the delete did not answer")
	}
	<-unwrapping
	s.Equal(heldGrantRevoked, s.provider.Revoked()[before:])
}

// reviseToRevokeOnDelete makes the test's connector revoke the grants it leaves unstored, as revision 2.
func (s *ConsentDataKeysSuite) reviseToRevokeOnDelete() {
	latest, err := s.db.ConnectorDefinitions.Latest(s.T().Context(), s.app, s.connection.ConnectorID)
	s.Require().NoError(err)
	revoking := latest.Manifest
	revoking.Revision++
	revoking.RevokeOnDelete = true
	revoking.Endpoints["revoke"] = s.provider.URL + fakeprovider.PathRevoke
	_, err = s.db.ConnectorDefinitions.Revise(s.T().Context(), s.app, revoking)
	s.Require().NoError(err)
}

// connectedAtARevokingRevision revises the connector as reviseToRevokeOnDelete does, and connects the test's connection
// with a consent that stores its grant under the app's data key.
func (s *ConsentDataKeysSuite) connectedAtARevokingRevision() {
	s.reviseToRevokeOnDelete()
	warm := s.server(s.keys(true))
	s.Require().Contains(s.finished(warm, s.start(warm)).Header().Get("Location"), "status="+consentConnected)
}

func (s *ConsentDataKeysSuite) TestABackendActingForNobodyCannotConfirmAConsent() {
	s.assertRefusedThenConfirmed(func(held heldConsent) (string, session.Owner, string) {
		return held.session, session.Owner{CustomerID: s.app, Kind: auth.KindServer}, held.code
	})
}

func (s *ConsentDataKeysSuite) TestAnotherUserCannotConfirmAConsent() {
	s.assertRefusedThenConfirmed(func(held heldConsent) (string, session.Owner, string) {
		return held.session, session.Owner{CustomerID: s.app, UserID: "user-" + rand.Text(), Kind: auth.KindAuthenticated}, held.code
	})
}

func (s *ConsentDataKeysSuite) TestTheUserInAnotherAppCannotConfirmAConsent() {
	s.assertRefusedThenConfirmed(func(held heldConsent) (string, session.Owner, string) {
		return held.session, session.Owner{CustomerID: "app-" + rand.Text(), UserID: held.user.UserID, Kind: auth.KindAuthenticated},
			held.code
	})
}

func (s *ConsentDataKeysSuite) TestAnAnonymousCallerWithTheUsersIDCannotConfirmAConsent() {
	s.assertRefusedThenConfirmed(func(held heldConsent) (string, session.Owner, string) {
		return held.session, session.Owner{CustomerID: s.app, UserID: held.user.UserID, Kind: auth.KindAnonymous}, held.code
	})
}

// A guest named as the session's user is another person than that user.
func (s *ConsentDataKeysSuite) TestAGuestWithTheUsersIDCannotConfirmAConsent() {
	s.assertRefusedThenConfirmed(func(held heldConsent) (string, session.Owner, string) {
		return held.session, session.Owner{CustomerID: s.app, UserID: held.user.UserID, Kind: auth.KindGuest}, held.code
	})
}

// The user's other session watches another conversation, so the consent of this one is not its to confirm.
func (s *ConsentDataKeysSuite) TestAnotherSessionOfTheUserCannotConfirmAConsent() {
	s.assertRefusedThenConfirmed(func(held heldConsent) (string, session.Owner, string) {
		return "session-" + rand.Text(), held.user, held.code
	})
}

func (s *ConsentDataKeysSuite) TestAnEmptyCodeDoesNotConfirmAConsent() {
	s.assertRefusedThenConfirmed(func(held heldConsent) (string, session.Owner, string) {
		return held.session, held.user, ""
	})
}

// A caller whose user id nobody checked never confirms a consent, even one sealed for an anonymous session's user.
func (s *ConsentDataKeysSuite) TestAnAnonymousCallerNeverConfirmsAConsent() {
	router := s.server(s.keys(true))
	held := s.heldFor(router, auth.KindAnonymous)

	_, _, err := router.confirmConsent(s.T().Context(), held.session, held.user, held.ID, held.code)

	s.Equal(errNoConsentToConfirm, err)
}

// A backend that watches the session acting for its user confirms as that user does.
func (s *ConsentDataKeysSuite) TestABackendOnTheSessionActingForItsUserConfirmsAConsent() {
	router := s.server(s.keys(true))
	held := s.held(router)

	connection, status, err := router.confirmConsent(s.T().Context(), held.session,
		session.Owner{CustomerID: s.app, UserID: held.user.UserID, Kind: auth.KindServer}, held.ID, held.code)

	s.Require().NoError(err)
	s.Equal(s.connection.ID, connection)
	s.Equal(consentConnected, status)
}

// A consent that a session begins with a native app return_url, with the setting on, is held for the session's
// user, so the session waits for the confirmation; with an https return_url it is not.
func (s *ConsentDataKeysSuite) TestOnlyAConsentThatWaitsForItsUserIsHeldForTheSession() {
	s.Require().NoError(s.db.Policies.Upsert(s.T().Context(), &store.Policy{Scope: store.ScopeApp, ScopeID: s.app,
		Document: store.PolicyDocument{RequireConsentConfirmation: new(true)}}))
	consents := ConnectorConsents(s.db, s.registry, s.sealer, s.keys(true), consentPublicURL)
	request := session.ConsentRequest{CustomerID: s.app, ConnectorID: s.connection.ConnectorID, UserID: "user-" + rand.Text(),
		ReturnURL: "io.example.app:/done", SessionID: "session-" + rand.Text(), UserKind: auth.KindAuthenticated}

	native, err := consents(s.T().Context(), request)
	s.Require().NoError(err)
	request.ReturnURL = "https://app.example/done"
	https, err := consents(s.T().Context(), request)
	s.Require().NoError(err)

	s.True(native.Held)
	s.False(https.Held)
}

// A session cannot begin a consent while the app policy, which says whether the consent waits for a confirmation,
// cannot be read. The refusal is the retryable 503, since the same consent can begin once the policy reads again.
func (s *ConsentDataKeysSuite) TestAnAppPolicyThatCannotBeReadIsARetryableRefusal() {
	unread, cancel := context.WithCancel(s.T().Context())
	cancel()

	_, err := s.server(s.keys(true)).consents().confirmer(unread,
		session.ConsentRequest{CustomerID: s.app, UserID: "user-" + rand.Text(), ReturnURL: "io.example.app:/done"})

	refusal, refused := apierr.Of(err)
	s.Require().True(refused, "%v", err)
	s.Equal(http.StatusServiceUnavailable, refusal.Status())
	s.Equal("unavailable", refusal.Code)
	s.Equal("the router cannot read the app policy now: try again in a few minutes", refusal.Message)
}

// Confirmations that read the held grant at the same time store it once: one connects, and each
// other gets the answer of a used code. Three rounds of eight make reads that overlap likely.
func (s *ConsentDataKeysSuite) TestConfirmationsAtOnceStoreTheGrantOnce() {
	router := s.server(s.keys(true))
	for range 3 {
		held := s.held(router)
		statuses, errs := make([]string, 8), make([]error, 8)
		start := make(chan struct{})
		var wg sync.WaitGroup
		for i := range statuses {
			wg.Go(func() {
				<-start
				_, statuses[i], errs[i] = router.confirmConsent(s.T().Context(), held.session, held.user, held.ID, held.code)
			})
		}
		close(start)
		wg.Wait()

		s.ElementsMatch([]string{consentConnected, "", "", "", "", "", "", ""}, statuses)
		s.ElementsMatch([]error{nil, errNoConsentToConfirm, errNoConsentToConfirm, errNoConsentToConfirm,
			errNoConsentToConfirm, errNoConsentToConfirm, errNoConsentToConfirm, errNoConsentToConfirm}, errs)
	}
}

// A consent that the backend began holds no grant, so its callback leaves nothing to confirm, even
// for a backend acting for nobody with an empty code.
func (s *ConsentDataKeysSuite) TestAConsentWithoutConfirmationHasNothingToConfirm() {
	router := s.server(s.keys(true))
	started := s.start(router)
	s.Require().Contains(s.finished(router, started).Header().Get("Location"), "status="+consentConnected)

	_, _, err := router.confirmConsent(s.T().Context(), "", session.Owner{CustomerID: s.app, Kind: auth.KindServer}, started.ID, "")

	s.Equal(errNoConsentToConfirm, err)
}

// heldConsent is a consent whose grant waits, with the confirmation code its callback sent back, the session that
// began it and that session's user.
type heldConsent struct {
	Authorization
	code    string
	session string
	user    session.Owner
}

// held begins a consent that returns to a native app for a new session user, and finishes it at the provider.
// It returns the authorization, the confirmation code that the callback sent back, that session and that user.
func (s *ConsentDataKeysSuite) held(router *Server) heldConsent {
	return s.heldFor(router, auth.KindAuthenticated)
}

// heldFor is held for a session user of kind.
func (s *ConsentDataKeysSuite) heldFor(router *Server, kind auth.Kind) heldConsent {
	user := session.Owner{CustomerID: s.app, UserID: "user-" + rand.Text(), Kind: kind}
	waiting := confirmation{session: "session-" + rand.Text(), kind: user.Kind, user: user.UserID}
	started, err := router.consents().begin(s.T().Context(), s.connection, nil, "io.example.app:/done", "", waiting)
	s.Require().NoError(err)
	finished := s.finished(router, started)
	back, err := url.Parse(finished.Header().Get("Location"))
	s.Require().NoError(err)
	s.Require().Equal(consentAwaitingConfirmation, back.Query().Get("status"), finished.Body.String())
	return heldConsent{Authorization: started, code: back.Query().Get("confirmation_code"), session: waiting.session, user: user}
}

// finished is the answer to the callback of a consent that router began, once the browser that handed it off
// finished it at the provider.
func (s *ConsentDataKeysSuite) finished(router *Server, started Authorization) *httptest.ResponseRecorder {
	answer := s.handOffAnswer(router, started)
	var handed struct {
		AuthorizationURL string `json:"authorization_url"`
	}
	s.Require().NoError(json.Unmarshal(answer.Body.Bytes(), &handed))
	callback, err := s.provider.Consent(handed.AuthorizationURL)
	s.Require().NoError(err)
	return s.callback(router, callback.Query().Get("state"), answer.Result().Cookies(), callback.Query().Get("code"))
}

// assertRefusedThenConfirmed checks that the confirmation that refused makes of a held consent gets the answer of a
// wrong code, and that the consent's user on its session still confirms it after that.
func (s *ConsentDataKeysSuite) assertRefusedThenConfirmed(refused func(heldConsent) (string, session.Owner, string)) {
	router := s.server(s.keys(true))
	held := s.held(router)
	sessionID, by, code := refused(held)

	_, _, err := router.confirmConsent(s.T().Context(), sessionID, by, held.ID, code)

	s.Equal(errNoConsentToConfirm, err)
	_, status, err := router.confirmConsent(s.T().Context(), held.session, held.user, held.ID, held.code)
	s.Require().NoError(err)
	s.Equal(consentConnected, status)
}

// The launch page and the handoff answer a key fault with fixed text, so neither the KMS error
// nor a setting name reaches the browser, and the handoff writes nothing.
func (s *ConsentDataKeysSuite) TestAKeyFaultAtTheLaunchPageOrTheHandoffIsA503InFixedWords() {
	started := s.start(s.server(s.keys(true)))
	before := s.attempt(started.ID)
	outage := "kms: the test's outage " + rand.Text()
	s.kms.Fail(errors.New(outage))

	for name, router := range map[string]*Server{"KMS down": s.server(s.keys(true)), "no data keys": s.server(nil)} {
		page := httptest.NewRecorder()
		router.Handler().ServeHTTP(page, httptest.NewRequest(http.MethodGet, started.LaunchURL, nil))
		handoff := s.handOffAnswer(router, started)
		for _, answer := range []*httptest.ResponseRecorder{page, handoff} {
			s.Equal(http.StatusServiceUnavailable, answer.Code, "%s: %s", name, answer.Body.String())
			s.Contains(answer.Body.String(), errAttemptKeyUnavailable.Message, name)
			s.NotContains(answer.Body.String(), outage, name)
			s.NotContains(answer.Body.String(), "app_keys", name)
		}
	}
	s.Equal(before.AttemptSealed, s.attempt(started.ID).AttemptSealed)
	s.Contains(s.logged.String(), "the key that protects", "the request log has the cause")
}

// A failed read of the app's data key, here a deadline that has passed before the database
// answers, says nothing about the attempt. The callback, the launch page and the handoff
// answer 500 and log the cause, instead of calling a live consent unknown.
func (s *ConsentDataKeysSuite) TestAFailedReadOfTheDataKeyIsA500AndNotAnUnknownConsent() {
	warm := s.server(s.keys(true))
	state, cookies := s.handOff(warm, s.start(warm))
	fresh := s.start(warm)
	options := appkeystest.Options()
	options.Seal = true
	options.KMSTimeout = time.Nanosecond
	keys, err := appkeys.New(s.db, s.kms, options)
	s.Require().NoError(err)
	cold := s.server(keys)

	page := httptest.NewRecorder()
	cold.Handler().ServeHTTP(page, httptest.NewRequest(http.MethodGet, fresh.LaunchURL, nil))
	answers := map[string]*httptest.ResponseRecorder{"callback": s.callback(cold, state, cookies),
		"launch page": page, "handoff": s.handOffAnswer(cold, fresh)}

	for name, answer := range answers {
		s.Equal(http.StatusInternalServerError, answer.Code, "%s: %s", name, answer.Body.String())
		s.NotContains(answer.Body.String(), "deadline", name)
	}
	s.Contains(s.logged.String(), context.DeadlineExceeded.Error(), "the request log has the cause")
	_, err = s.db.ConnectorAuthorizationAttempts.GetByState(s.T().Context(), state)
	s.NoError(err, "the attempt is still open")
}

// An attempt's blob copied onto another attempt of the same app opens under neither row: the
// AAD binds it to its own row, so the callback answers as for an unknown consent. That holds
// under the app's data key and under the router's key alike.
func (s *ConsentDataKeysSuite) TestAnAttemptCopiedOntoAnotherIsAnUnknownConsent() {
	for name, dataKeys := range map[string]*appkeys.Keys{"data key": s.keys(true), "router's key": nil} {
		router := s.server(dataKeys)
		source := s.attempt(s.start(router).ID)
		target := s.start(router)
		state, cookies := s.handOff(router, target)
		_, err := s.db.GlobalDB().ExecContext(s.T().Context(),
			"UPDATE connector_authorization_attempts SET attempt_sealed = ? WHERE id = ?", source.AttemptSealed, target.ID)
		s.Require().NoError(err)

		answer := s.callback(router, state, cookies)

		s.Equal(http.StatusBadRequest, answer.Code, "%s: %s", name, answer.Body.String())
		s.Contains(answer.Body.String(), errNoAttempt.Message, name)
	}
}

// An attempt started before sealing was on opens under the router's key, which counts. Its
// handoff writes a new blob, which goes under the data key, and its callback does not seal it
// again.
func (s *ConsentDataKeysSuite) TestARouterKeyAttemptMovesAtItsHandoffAndCountsEachOpen() {
	started := s.start(s.server(nil))
	s.Nil(s.attempt(started.ID).AttemptDataKeyVersion)
	router := s.server(s.keys(true))
	opens := appkeystest.KEKOpens(s.T(), attemptKind)

	state, cookies := s.handOff(router, started)

	s.Equal(opens+1, appkeystest.KEKOpens(s.T(), attemptKind))
	s.Equal(new(1), s.attempt(started.ID).AttemptDataKeyVersion)

	routerKey := s.server(nil)
	again := s.start(routerKey)
	state, cookies = s.handOff(routerKey, again)
	handedOff := s.attempt(again.ID)
	opens = appkeystest.KEKOpens(s.T(), attemptKind)
	answer := s.callback(router, state, cookies)
	s.Equal(http.StatusFound, answer.Code, answer.Body.String())
	s.Equal(opens+1, appkeystest.KEKOpens(s.T(), attemptKind), "the callback counts its open")
	var sealed []byte
	var dataKeyVersion *int
	s.Require().NoError(s.db.GlobalDB().QueryRowContext(s.T().Context(),
		"SELECT attempt_sealed, attempt_data_key_version FROM connector_authorization_attempts WHERE id = ?", again.ID).
		Scan(&sealed, &dataKeyVersion))
	s.Equal(handedOff.AttemptSealed, sealed, "the callback consumes the attempt and does not seal it again")
	s.Nil(dataKeyVersion)
}

func (s *ConsentDataKeysSuite) TestAConsentWhileKMSIsDownIsSealedUnderTheRoutersKey() {
	s.kms.Fail(errors.New("kms: the test's outage"))
	router := s.server(s.keys(true))
	fallbacks := appkeystest.SealFallbacks(s.T(), attemptKind)

	started := s.start(router)
	s.Nil(s.attempt(started.ID).AttemptDataKeyVersion)
	state, cookies := s.handOff(router, started)
	row := s.attempt(started.ID)
	answer := s.callback(router, state, cookies)

	s.Nil(row.AttemptDataKeyVersion)
	s.NoError(s.openUnderRoutersKey(row))
	s.Equal(fallbacks+2, appkeystest.SealFallbacks(s.T(), attemptKind), "the start and the handoff fell back")
	s.Equal(http.StatusFound, answer.Code, answer.Body.String())
	s.Equal(s.failedLanding(), answer.Header().Get("Location"))
}

// Rollback: with sealing turned off, an attempt sealed under the data key still finishes, and a
// new one goes under the router's key.
func (s *ConsentDataKeysSuite) TestWithSealingTurnedOffADataKeyAttemptStillFinishes() {
	sealing := s.server(s.keys(true))
	started := s.start(sealing)
	state, cookies := s.handOff(sealing, started)
	off := s.server(s.keys(false))

	answer := s.callback(off, state, cookies)

	s.Equal(http.StatusFound, answer.Code, answer.Body.String())
	s.Equal(s.failedLanding(), answer.Header().Get("Location"))
	next := s.start(off)
	s.Nil(s.attempt(next.ID).AttemptDataKeyVersion)
	s.handOff(off, next)
	s.Nil(s.attempt(next.ID).AttemptDataKeyVersion)
}

// A consent a session starts for its caller is sealed under the data key too, and so is its
// handoff.
func (s *ConsentDataKeysSuite) TestASessionsConsentIsSealedUnderTheAppsDataKey() {
	keys := s.keys(true)
	consent, err := ConnectorConsents(s.db, s.registry, s.sealer, keys, consentPublicURL)(s.T().Context(),
		session.ConsentRequest{CustomerID: s.app, ConnectorID: s.connection.ConnectorID, UserID: "user-" + rand.Text()})
	s.Require().NoError(err)

	s.Equal(new(1), s.attempt(consent.AuthorizationID).AttemptDataKeyVersion)
	s.handOff(s.server(keys), Authorization{LaunchURL: consent.LaunchURL, HandoffToken: consent.HandoffToken})
	s.Equal(new(1), s.attempt(consent.AuthorizationID).AttemptDataKeyVersion)
}

// The values come from a probe of the same consent on the base, before data keys: key version
// 1 at the start and at the handoff, the attempt opens under the router's key with this AAD,
// the made-up code ends in this redirect, and a second callback is an unknown consent.
func (s *ConsentDataKeysSuite) TestWithoutDataKeysAConsentIsSealedAndAnsweredAsBefore() {
	router := s.server(nil)

	started := s.start(router)
	s.Equal(1, s.attempt(started.ID).KEKVersion)
	s.NoError(s.openUnderRoutersKey(s.attempt(started.ID)))
	state, cookies := s.handOff(router, started)
	s.Len(cookies, 1)
	row := s.attempt(started.ID)
	s.Equal(1, row.KEKVersion)
	s.NoError(s.openUnderRoutersKey(row))
	answer := s.callback(router, state, cookies)
	again := s.callback(router, state, cookies)

	s.Equal(http.StatusFound, answer.Code)
	s.Equal("https://dashboard.example/connections?connection_id="+s.connection.ID+"&status=failed", answer.Header().Get("Location"))
	s.Equal(http.StatusBadRequest, again.Code)
	s.Contains(again.Body.String(), errNoAttempt.Message)
}

func (s *ConsentDataKeysSuite) TestARotatedConfigTokenIsSealedUnderTheAppsDataKey() {
	router := s.server(s.keys(true))
	token := s.rotate(router)
	opens := appkeystest.KEKOpens(s.T(), configTokenKind)

	row := s.configToken()
	s.Equal(new(1), row.TokensDataKeyVersion)
	s.Equal(1, row.KEKVersion, "the table's CHECK needs a key version beside sealed tokens")
	_, err := s.openTokenUnderRoutersKey(row)
	s.Error(err, "the router's key does not open it")
	s.Equal(token, s.use(router))
	s.Equal(opens, appkeystest.KEKOpens(s.T(), configTokenKind))
	s.Equal(row, s.configToken(), "a token already under the data key is not written again")
}

func (s *ConsentDataKeysSuite) TestARouterKeyConfigTokenMovesUnderTheDataKeyOnItsFirstUseAndCountsOnce() {
	token := s.rotate(s.server(nil))
	router := s.server(s.keys(true))
	opens := appkeystest.KEKOpens(s.T(), configTokenKind)

	s.Equal(token, s.use(router))

	row := s.configToken()
	s.Equal(new(1), row.TokensDataKeyVersion)
	s.Equal(1, row.KEKVersion)
	s.Equal(opens+1, appkeystest.KEKOpens(s.T(), configTokenKind))
	s.Equal(token, s.use(router))
	s.Equal(token, s.use(s.server(s.keys(false))), "sealing off still opens it")
	s.Equal(opens+1, appkeystest.KEKOpens(s.T(), configTokenKind), "later uses open under the data key")
}

// A token moved under the data key gets the router's current key version beside it, as every
// new data-key seal does (sealOAuthSecret), and not the older version that sealed it before.
func (s *ConsentDataKeysSuite) TestAConfigTokenMovedOnUseKeepsTheRoutersCurrentKeyVersion() {
	rotated, err := auth.NewSealerWithKeyring(2, map[int]string{1: "consent data keys test key", 2: "consent data keys test key 2"})
	s.Require().NoError(err)
	token := s.rotate(s.server(nil))
	s.Equal(1, s.configToken().KEKVersion)

	s.Equal(token, s.use(s.serverWith(rotated, s.keys(true))))

	row := s.configToken()
	s.Equal(new(1), row.TokensDataKeyVersion)
	s.Equal(2, row.KEKVersion)
}

func (s *ConsentDataKeysSuite) TestWithSealingOffAConfigTokenUseMovesNothing() {
	token := s.rotate(s.server(nil))
	before := s.configToken()

	s.Equal(token, s.use(s.server(s.keys(false))))

	s.Equal(before, s.configToken())
	s.NotContains(s.logged.String(), "level=WARN")
}

// A rotation while KMS is down keeps the new tokens under the router's key, and a use then
// keeps the row as it is, since the reseal cannot reach KMS either.
func (s *ConsentDataKeysSuite) TestAConfigTokenWhileKMSIsDownStaysUnderTheRoutersKey() {
	s.kms.Fail(errors.New("kms: the test's outage"))
	router := s.server(s.keys(true))
	fallbacks := appkeystest.SealFallbacks(s.T(), configTokenKind)

	token := s.rotate(router)
	row := s.configToken()
	s.Nil(row.TokensDataKeyVersion)
	s.Equal(fallbacks+1, appkeystest.SealFallbacks(s.T(), configTokenKind))
	s.Equal(token, s.use(router))
	s.Equal(row, s.configToken())
	s.Contains(s.logged.String(), "could not move an app configuration token under the app's data key")
	s.Contains(s.logged.String(), "record="+configTokenKind)
}

// A kept token that KMS cannot open, or one a router without data keys finds, is answered 503
// with fixed text, and the token is kept.
func (s *ConsentDataKeysSuite) TestAConfigTokenTheDataKeyCannotOpenIsA503InFixedWords() {
	s.rotate(s.server(s.keys(true)))
	before := s.configToken()
	outage := "kms: the test's outage " + rand.Text()
	s.kms.Fail(errors.New(outage))

	for name, router := range map[string]*Server{"KMS down": s.server(s.keys(true)), "no data keys": s.server(nil)} {
		_, err := router.configToken(s.T().Context(), s.app, "slack_bot", "")
		s.Equal(errConfigTokenKeyUnavailable, err, name)
		s.Equal(http.StatusServiceUnavailable, errConfigTokenKeyUnavailable.Status())
	}
	s.Equal(before, s.configToken())
}

// A 503 for a token the data key cannot open leaves its cause in the request log, since the
// answer itself names none.
func (s *ConsentDataKeysSuite) TestAConfigTokenKeyFaultLeavesItsCauseInTheRequestLog() {
	s.rotate(s.server(s.keys(true)))
	s.kms.Fail(context.DeadlineExceeded)
	failure := &requestFailure{}
	ctx := context.WithValue(s.T().Context(), requestFailureContextKey{}, failure)

	_, err := s.server(s.keys(true)).configToken(ctx, s.app, "slack_bot", "")

	s.Equal(errConfigTokenKeyUnavailable, err)
	s.ErrorIs(failure.err, core.ErrKeyUnavailable)
}

// A row that names a data key version the app does not have fails, and never falls back to the
// router's key, even though the blob is one the router's key opens. It is not a key fault: the
// row is wrong.
func (s *ConsentDataKeysSuite) TestAConfigTokenUnderAMissingDataKeyVersionFailsClosed() {
	s.rotate(s.server(nil))
	_, err := s.db.GlobalDB().ExecContext(s.T().Context(),
		"UPDATE connector_config_tokens SET tokens_data_key_version = 7 WHERE customer_id = ?", s.app)
	s.Require().NoError(err)

	token, err := s.server(s.keys(true)).configToken(s.T().Context(), s.app, "slack_bot", "")

	s.ErrorIs(err, appkeys.ErrDoesNotOpen)
	s.NotEqual(errConfigTokenKeyUnavailable, err)
	s.Empty(token)
}

// Rollback: with sealing turned off, a token under the data key still opens, and the next
// rotation goes under the router's key.
func (s *ConsentDataKeysSuite) TestWithSealingTurnedOffADataKeyConfigTokenStillOpens() {
	token := s.rotate(s.server(s.keys(true)))
	before := s.configToken()
	off := s.server(s.keys(false))

	s.Equal(token, s.use(off))
	s.Equal(before, s.configToken())

	s.rotate(off)
	s.Nil(s.configToken().TokensDataKeyVersion)
}

// The values come from a probe of the same rotation and use on the base, before data keys: key
// version 1, the blob opens under the router's key with this AAD as JSON with the token and its
// refresh token, and a use while the token is good rewrites nothing.
func (s *ConsentDataKeysSuite) TestWithoutDataKeysAConfigTokenIsSealedAndUsedAsBefore() {
	router := s.server(nil)

	token := s.rotate(router)
	row := s.configToken()
	opened, err := s.openTokenUnderRoutersKey(row)
	again := s.use(router)

	s.Equal(1, row.KEKVersion)
	s.Require().NoError(err)
	s.Len(opened, 2)
	s.Equal(token, opened["token"])
	s.NotEmpty(opened["refresh_token"])
	s.Equal(token, again)
	s.Equal(row, s.configToken())
}

// server is one router with dataKeys, nil when no KMS key wraps data keys.
func (s *ConsentDataKeysSuite) server(dataKeys *appkeys.Keys) *Server {
	return s.serverWith(s.sealer, dataKeys)
}

// serverWith is server with sealer as the router's key.
func (s *ConsentDataKeysSuite) serverWith(sealer *auth.Sealer, dataKeys *appkeys.Keys) *Server {
	server, err := NewServer(Options{Permissions: testPermissions, Routers: map[routing.Modality]routing.Inspector{routing.LLM: idleInspector{}},
		Store: s.db, ConnectorSecrets: sealer, ConnectorDataKeys: dataKeys, Connectors: s.registry,
		PublicURL: consentPublicURL, DashboardURL: consentDashboard, SlackApps: s.slackApps,
		Logger: slog.New(slog.NewTextHandler(s.logged, nil))})
	s.Require().NoError(err)
	return server
}

// keys are data keys wrapped by the test's KMS, holding none of them yet.
func (s *ConsentDataKeysSuite) keys(seal bool) *appkeys.Keys {
	options := appkeystest.Options()
	options.Seal = seal
	keys, err := appkeys.New(s.db, s.kms, options)
	s.Require().NoError(err)
	return keys
}

// start is the app's backend starting a consent for the test's connection.
func (s *ConsentDataKeysSuite) start(router *Server) Authorization {
	started, err := router.consents().begin(s.T().Context(), s.connection, nil, "", "", confirmation{})
	s.Require().NoError(err)
	return started
}

// handOff is the launch page's handoff, and returns the state the provider sends back and the
// cookie that binds the attempt to the browser.
func (s *ConsentDataKeysSuite) handOff(router *Server, started Authorization) (string, []*http.Cookie) {
	answer := s.handOffAnswer(router, started)
	s.Require().Equal(http.StatusOK, answer.Code, answer.Body.String())
	var handed struct {
		AuthorizationURL string `json:"authorization_url"`
	}
	s.Require().NoError(json.Unmarshal(answer.Body.Bytes(), &handed))
	authorize, err := url.Parse(handed.AuthorizationURL)
	s.Require().NoError(err)
	return authorize.Query().Get("state"), answer.Result().Cookies()
}

func (s *ConsentDataKeysSuite) handOffAnswer(router *Server, started Authorization) *httptest.ResponseRecorder {
	body, err := json.Marshal(map[string]string{"handoff_token": started.HandoffToken})
	s.Require().NoError(err)
	request := httptest.NewRequest(http.MethodPost, started.LaunchURL, bytes.NewReader(body))
	request.Header.Set("Origin", consentPublicURL)
	answer := httptest.NewRecorder()
	router.Handler().ServeHTTP(answer, request)
	return answer
}

// callback sends the provider's redirect with state and cookies, as the browser does.
// The code is one the provider never issued, unless the caller passes one.
func (s *ConsentDataKeysSuite) callback(router *Server, state string, cookies []*http.Cookie, code ...string) *httptest.ResponseRecorder {
	issued := "made-up-" + rand.Text()
	if len(code) > 0 {
		issued = code[0]
	}
	request := httptest.NewRequest(http.MethodGet, consentPublicURL+ConnectorCallbackPath+"?"+
		url.Values{"state": {state}, "code": {issued}}.Encode(), nil)
	for _, cookie := range cookies {
		request.AddCookie(cookie)
	}
	answer := httptest.NewRecorder()
	router.Handler().ServeHTTP(answer, request)
	return answer
}

// failedLanding is the dashboard page a failed consent of the test's connection ends on.
func (s *ConsentDataKeysSuite) failedLanding() string {
	return consentDashboard + "?" + url.Values{"connection_id": {s.connection.ID}, "status": {consentFailed}}.Encode()
}

func (s *ConsentDataKeysSuite) attempt(id string) store.ConnectorAuthorizationAttempt {
	row, err := s.db.ConnectorAuthorizationAttempts.Get(s.T().Context(), id)
	s.Require().NoError(err)
	return row
}

// openUnderRoutersKey opens an attempt with the router's key and the AAD the base sealed with.
func (s *ConsentDataKeysSuite) openUnderRoutersKey(row store.ConnectorAuthorizationAttempt) error {
	_, err := s.sealer.OpenWithAADVersion(row.AttemptSealed, fmt.Appendf(nil, "accelerate:connector-attempt:v1:%d:%s:%d:%s:%d:%s",
		len(s.app), s.app, len(row.ConnectionID), row.ConnectionID, len(row.ID), row.ID), 1)
	return err
}

// rotate is a PUT provider-app with a refresh token the fake Slack's admin just generated, and
// returns the configuration token it rotated to.
func (s *ConsentDataKeysSuite) rotate(router *Server) string {
	token, err := router.configToken(s.T().Context(), s.app, "slack_bot", s.provider.NewConfigToken())
	s.Require().NoError(err)
	return token
}

// use is a PUT provider-app without a refresh token, which uses the kept configuration token.
func (s *ConsentDataKeysSuite) use(router *Server) string {
	token, err := router.configToken(s.T().Context(), s.app, "slack_bot", "")
	s.Require().NoError(err)
	return token
}

func (s *ConsentDataKeysSuite) configToken() store.ConnectorConfigToken {
	row, err := s.db.ConnectorConfigTokens.Get(s.T().Context(), s.app, "slack_bot")
	s.Require().NoError(err)
	return row
}

// openTokenUnderRoutersKey opens a configuration token with the router's key and the AAD the
// base sealed with.
func (s *ConsentDataKeysSuite) openTokenUnderRoutersKey(row store.ConnectorConfigToken) (map[string]string, error) {
	raw, err := s.sealer.OpenWithAADVersion(row.TokensSealed,
		fmt.Appendf(nil, "accelerate:connector-config-token:v1:%d:%s:9:slack_bot", len(s.app), s.app), 1)
	if err != nil {
		return nil, err
	}
	var opened map[string]string
	return opened, json.Unmarshal([]byte(raw), &opened)
}

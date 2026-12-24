//go:build integration

package api

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"net/http"
	"net/http/cookiejar"
	"net/http/httptest"
	"net/netip"
	"net/url"
	"os"
	"regexp"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"testing/fstest"
	"time"

	"github.com/stretchr/testify/require"

	"github.com/GetStream/Vision-Agents/acceleration/internal/appkeys"
	"github.com/GetStream/Vision-Agents/acceleration/internal/appkeys/appkeystest"
	"github.com/GetStream/Vision-Agents/acceleration/internal/auth"
	"github.com/GetStream/Vision-Agents/acceleration/internal/connectors/core"
	"github.com/GetStream/Vision-Agents/acceleration/internal/connectors/credentialstores/pgsealed"
	"github.com/GetStream/Vision-Agents/acceleration/internal/connectors/fakeprovider"
	"github.com/GetStream/Vision-Agents/acceleration/internal/connectors/providers"
	"github.com/GetStream/Vision-Agents/acceleration/internal/connectors/resolver"
	"github.com/GetStream/Vision-Agents/acceleration/internal/connectors/schemes/bearer"
	"github.com/GetStream/Vision-Agents/acceleration/internal/connectors/schemes/oauth2cc"
	"github.com/GetStream/Vision-Agents/acceleration/internal/connectors/schemes/oauth2code"
	"github.com/GetStream/Vision-Agents/acceleration/internal/connectors/slackapps"
	"github.com/GetStream/Vision-Agents/acceleration/internal/connectors/verifiers/hmacheader"
	"github.com/GetStream/Vision-Agents/acceleration/internal/egress"
	"github.com/GetStream/Vision-Agents/acceleration/internal/session"
	"github.com/GetStream/Vision-Agents/acceleration/internal/store"
)

// The router's public URL and dashboard in AuthorizationsSuite. Neither host is dialed: the
// suite's browsers send router.example to the suite's own listener, so the router sees an
// https public URL (and sets Secure cookies) while serving plain http locally.
const (
	consentPublicURL = "https://router.example"
	consentDashboard = "https://dashboard.example/connections"
)

// refusingHook is the before_complete hook a manifest of the suite names to refuse every
// callback.
const refusingHook = "test.refuse_callback"

// AuthorizationsSuite is a connector consent from end to end: the backend starts it, a
// browser opens the launch page, hands off, consents at the fake provider and comes back to
// the callback. One fake provider serves the whole suite, since the scheme the router is
// built with is fixed when the suite starts; each test makes its own app and connection.
type AuthorizationsSuite struct {
	RouterSuite
	provider *fakeprovider.Server
	scheme   *oauth2code.Scheme
	// grantReads holds or fails the read of a custom connector's grants, as onGrantRead says.
	grantReads *grantReads
	// beforeQuery runs a test's act before one query.
	beforeQuery *beforeQuery
	// afterSelect runs a test callback once after a matching SELECT query to inject a concurrent step.
	afterSelect *afterSelect
	// logged is what the router logged, for the lines a consent that ends otherwise leaves.
	logged *lockedLog
	// endpointRefused, when set, is why the scheme refuses every endpoint.
	endpointRefused atomic.Pointer[error]
	// clientKeys, when set, are the data keys the scheme's client lookup opens secrets with.
	clientKeys atomic.Pointer[appkeys.Keys]
	// definitionReads counts the reads of one connector's definitions.
	definitionReads *definitionReads
}

func TestAuthorizationsSuite(t *testing.T) {
	runSuite(t, new(AuthorizationsSuite))
}

// SetupSuite builds oauth2_code against the fake with the router's own client lookup
// (ConnectorClients): the fake's preregistered client is the operator's, in the environment as
// FAKE_MCP_CLIENT_ID and _SECRET, which only a built-in takes (builtinAtFake), and an app's own
// client is the record it put. A hook refuses every callback.
func (s *AuthorizationsSuite) SetupSuite() {
	s.provider = fakeprovider.New(s.T(), fakeprovider.CommaScopes)
	s.provider.AllowRedirect(consentPublicURL + ConnectorCallbackPath)
	// GOOGLE_MCP_* is the operator's Google client, which a connection made on a Google
	// revision that listed operator still refreshes with (AI-4913).
	environment := map[string]string{
		"FAKE_MCP_CLIENT_ID": s.provider.ClientID, "FAKE_MCP_CLIENT_SECRET": s.provider.ClientSecret,
		"GOOGLE_MCP_CLIENT_ID": s.provider.ClientID, "GOOGLE_MCP_CLIENT_SECRET": s.provider.ClientSecret,
		"FAKE_MCP_SIGNING_SECRET": eventsSecret,
	}
	scheme, err := oauth2code.New(oauth2code.Config{
		HTTP: s.provider.Client(),
		// Built at each call, since the store and the sealer exist only once the router suite
		// has started.
		Clients: s.afterReadingAClient(func(ctx context.Context, ref core.ConnectionRef, m core.ResolvedManifest, registration core.ClientRegistrationMethod) (oauth2code.Client, bool, error) {
			return ConnectorClients(s.store, s.sealer, s.clientKeys.Load(), func(name string) string { return environment[name] })(ctx, ref, m, registration)
		}),
		PublicEndpoint: func(ctx context.Context, raw string) error {
			if refused := s.endpointRefused.Load(); refused != nil {
				return *refused
			}
			return loopbackOrPublic(ctx, raw)
		},
	})
	s.Require().NoError(err)
	s.scheme = scheme
	// The deployment serves PUT provider-app, which a missing client's answer names only then. No
	// request reaches Slack: a consent that cannot start never creates an app.
	s.slackApps, err = slackapps.New(slackapps.Config{HTTP: s.provider.Client()})
	s.Require().NoError(err)
	// hmac_header verifies Slack connector events at the fake provider, on Stream's route and on the app's own route.
	verifier := hmacheader.New()
	s.connectors = core.Registry{
		Schemes: map[string]core.Scheme{oauth2code.Name: scheme},
		Hooks: map[string]core.Hook{refusingHook: func(context.Context, *core.HookContext) error {
			return errors.New("the test hook refuses every callback")
		}},
		Verifiers: map[string]core.Verifier{verifier.Name(): verifier},
	}
	s.eventSecrets = ConnectorEventSecrets(func(name string) string { return environment[name] })
	s.publicURL, s.dashboardURL = consentPublicURL, consentDashboard
	// So a reconnect's MCP events can be seen restored (TestAReconnectRestoresTheEventSubscriptionsItsBindingsDeclare).
	s.mcpEventsOn = true
	s.logged = &lockedLog{}
	s.logs = s.logged
	s.definitionReads = &definitionReads{}
	s.grantReads = &grantReads{}
	s.beforeQuery = &beforeQuery{}
	s.afterSelect = &afterSelect{}
	s.queryHooks = append(s.queryHooks, s.definitionReads, s.grantReads, s.beforeQuery, s.afterSelect)
	s.RouterSuite.SetupSuite()
}

func (s *AuthorizationsSuite) SetupTest() {
	s.useApp(s.data.createApp())
	s.provider.Use(fakeprovider.CommaScopes)
}

func (s *AuthorizationsSuite) TestOnlyTheAppsBackendMayStartAConsent() {
	s.assertPosture(serverOnly, func(as *testClient) int {
		id := s.connection("")
		return as.do(http.MethodPost, "/v1/agents/connections/"+id+"/authorizations", nil, nil)
	})
}

// refuseEndpoints has the scheme refuse every endpoint, for the reason it returns, until the
// test ends.
func (s *AuthorizationsSuite) refuseEndpoints() string {
	reason := errors.New("the test's reason " + s.utils.uuid())
	s.endpointRefused.Store(&reason)
	s.T().Cleanup(func() { s.endpointRefused.Store(nil) })
	return reason.Error()
}

func (s *AuthorizationsSuite) TestAConsentWhoseEndpointIsRefusedLogsWhy() {
	id := s.connection("")
	reason := s.refuseEndpoints()

	status, body := s.serverClient.call(http.MethodPost, "/v1/agents/connections/"+id+"/authorizations", nil)

	s.Equal(http.StatusInternalServerError, status)
	s.NotContains(string(body), reason)
	s.Contains(s.logged.String(), "must be an https URL of a public host that has a DNS record: "+reason)
}

func (s *AuthorizationsSuite) TestARevokeWhoseEndpointIsRefusedLogsWhy() {
	id := s.revokingConnection(s.provider.URL+fakeprovider.PathRevoke, optInRevoke)
	s.connect(id)
	reason := s.refuseEndpoints()

	s.Equal(http.StatusNoContent, s.serverClient.do(http.MethodDelete, "/v1/agents/connections/"+id, nil, nil))

	s.Contains(s.logged.line(s.T(), revokeFailed, id), "must be an https URL of a public host that has a DNS record: "+reason)
}

func (s *AuthorizationsSuite) TestAliceCannotStartAConsentForBobsConnection() {
	alice, bob := s.data.createUser(), s.data.createUser()
	var bobs Connection
	s.Require().Equal(http.StatusCreated, s.serverClient.actingFor(bob).do(http.MethodPost,
		"/v1/agents/connections", userOwned(s.connector(""), bob), &bobs))

	status, answered := s.serverClient.actingFor(alice).call(http.MethodPost, "/v1/agents/connections/"+bobs.ID+"/authorizations", nil)
	unknown := s.utils.uuid()
	_, missing := s.serverClient.actingFor(alice).call(http.MethodPost, "/v1/agents/connections/"+unknown+"/authorizations", nil)

	s.Equal(http.StatusNotFound, status)
	s.Equal(strings.ReplaceAll(withoutDuration(missing), unknown, bobs.ID), withoutDuration(answered),
		"the same answer as a connection that does not exist")
	s.Equal(http.StatusCreated, s.serverClient.actingFor(bob).do(http.MethodPost,
		"/v1/agents/connections/"+bobs.ID+"/authorizations", nil, nil), "Bob's backend still may")
}

func (s *AuthorizationsSuite) TestAnotherAppCannotStartAConsentForTheAppsConnection() {
	id := s.connection("")

	s.assertHiddenFromOtherApps(func(as *testClient) int {
		return as.do(http.MethodPost, "/v1/agents/connections/"+id+"/authorizations", nil, nil)
	})
}

func (s *AuthorizationsSuite) TestAConsentConnectsTheAccountItWasStartedFor() {
	id := s.connection("")
	started := s.start(id)
	s.Equal(AuthorizationKind(store.AttemptConsent), started.Kind)
	s.Equal(consentPublicURL+connectorLaunchPath+started.ID, started.LaunchURL)
	s.WithinDuration(time.Now().Add(10*time.Minute), started.ExpiresAt, time.Minute)

	alice := s.browser()
	finished := alice.finish(s.consent(alice.handOff(started)))

	s.Equal(s.landing(id, consentConnected), finished.Header.Get("Location"))
	connection := s.get(id)
	s.Equal(ConnectionStatus(store.ConnectionConnected), connection.Status)
	s.Equal(2, connection.Revision, "the first credentials")
	s.Equal(s.provider.TeamID, connection.Metadata["team_id"])
	s.Equal(s.provider.UserID, connection.Metadata["user_id"])
	s.NotEmpty(connection.AccountID)
	s.Equal([]string{"channels:history", "chat:write"}, connection.GrantedScopes)
}

// TestTheSlackManifestConnectsTheUserOfTheLiveUserTokenResponse runs the built-in Slack
// manifest's consent through the callback, with the fake answering oauth.v2.user.access as it
// answered live on 2026-10-08 (SlackUserToken): user_id at the top, enterprise null, no
// authed_user. Revision 4 read $.authed_user.id, so this consent failed.
func (s *AuthorizationsSuite) TestTheSlackManifestConnectsTheUserOfTheLiveUserTokenResponse() {
	s.provider.Use(fakeprovider.CommaScopes, fakeprovider.SlackUserToken)
	// The suite shares one fake, and another test may have switched its user.
	user := s.provider.SwitchAccount()
	var created Connection
	s.Require().Equal(http.StatusCreated, s.serverClient.do(http.MethodPost, "/v1/agents/connections", appOwned(s.slackAtFake()), &created))

	s.connect(created.ID)

	connection := s.get(created.ID)
	s.Equal(ConnectionStatus(store.ConnectionConnected), connection.Status)
	s.Equal(map[string]string{"team_id": s.provider.TeamID, "user_id": user}, connection.Metadata,
		"no enterprise_id: a null enterprise is absent")
	s.Equal(s.provider.TeamID+":"+user, connection.AccountID)
}

func (s *AuthorizationsSuite) TestTheHandoffBindsTheConsentWithAnHttpOnlySecureLaxCookieOnTheCallbackAlone() {
	started := s.start(s.connection(""))

	response := s.browser().post(started.LaunchURL, consentPublicURL, map[string]string{"handoff_token": started.HandoffToken})

	s.Require().Equal(http.StatusOK, response.StatusCode)
	cookies := response.Cookies()
	s.Require().Len(cookies, 1)
	s.Equal(attemptCookiePrefix+started.ID, cookies[0].Name)
	s.Equal(ConnectorCallbackPath, cookies[0].Path)
	s.True(cookies[0].HttpOnly)
	s.True(cookies[0].Secure, "the public URL is https")
	s.Equal(http.SameSiteLaxMode, cookies[0].SameSite)
	s.InDelta(attemptLifetime.Seconds(), float64(cookies[0].MaxAge), 60)
	s.NotEqual(started.HandoffToken, cookies[0].Value, "not the token the backend and the dashboard's script hold")
}

func (s *AuthorizationsSuite) TestAHandoffTokenIsTradedOnce() {
	id := s.connection("")
	started := s.start(id)
	alice, mallory := s.browser(), s.browser()
	authorize := alice.handOff(started)

	// Mallory learned the token and is no browser, so she sends the router's own Origin.
	again := mallory.post(started.LaunchURL, consentPublicURL, map[string]string{"handoff_token": started.HandoffToken})

	s.Equal(http.StatusBadRequest, again.StatusCode)
	s.Empty(again.Cookies())
	finished := alice.finish(s.consent(authorize))
	s.Equal(s.landing(id, consentConnected), finished.Header.Get("Location"), "the browser that handed off first still finishes")
}

func (s *AuthorizationsSuite) TestACallbackForAConsentNoBrowserHandedOffIsRefusedWithAnEmptyCookie() {
	id := s.connection("")
	started := s.start(id)
	// Only a handoff answers the authorize URL, so the test opens the attempt itself.
	row, err := s.store.ConnectorAuthorizationAttempts.Get(context.Background(), started.ID)
	s.Require().NoError(err)
	plain, err := s.sealer.OpenWithAADVersion(row.AttemptSealed, attemptAAD(row.CustomerID, row.ConnectionID, row.ID), row.KEKVersion)
	s.Require().NoError(err)
	var sealed attempt
	s.Require().NoError(json.Unmarshal([]byte(plain), &sealed))
	callback := s.consent(sealed.AuthorizeURL)
	request, err := http.NewRequest(http.MethodGet, callback.String(), nil)
	s.Require().NoError(err)
	request.Header.Set("Cookie", attemptCookiePrefix+started.ID+"=")

	response, err := s.browser().client.Do(request)
	s.Require().NoError(err)
	response.Body.Close()

	s.Equal(http.StatusForbidden, response.StatusCode)
	s.Equal(ConnectionStatus(store.ConnectionPending), s.get(id).Status)
}

func (s *AuthorizationsSuite) TestTheCallbackClearsTheCookie() {
	alice := s.browser()
	callback := s.consent(alice.handOff(s.start(s.connection(""))))

	finished := alice.finish(callback)

	s.Require().Equal(http.StatusFound, finished.StatusCode)
	s.Empty(alice.jar.Cookies(callback), "the browser holds no consent cookie any more")
}

func (s *AuthorizationsSuite) TestADeniedConsentLeavesTheConnectionPending() {
	id := s.connection("")
	alice := s.browser()
	authorize := alice.handOff(s.start(id))
	s.provider.Use(fakeprovider.CommaScopes, fakeprovider.ConsentDenied)
	exchanges := s.provider.Hits(fakeprovider.PathToken)

	finished := alice.finish(s.consent(authorize))

	s.Equal(s.landing(id, consentDenied), finished.Header.Get("Location"))
	s.Equal(ConnectionStatus(store.ConnectionPending), s.get(id).Status)
	s.Equal(1, s.get(id).Revision)
	s.Equal(exchanges, s.provider.Hits(fakeprovider.PathToken), "nothing was exchanged")
	s.Nil(s.get(id).LastValidation, "as on base ab4884e0 (probe-base.txt): a denial leaves no reason")
}

// TestADeniedConsentIsLoggedWithTheProvidersDescription: one line names the connection, the
// connector, the provider's code and its description (AI-1245), without the callback's state
// and code, which the description echoes (a callback is the browser's to forge, so a denial may
// carry a code too), its URL kept to the host and at most 256 bytes. The browser's
// answer is base 8666b26d's (probe-base.txt): a 302 to the dashboard saying denied, the one
// Set-Cookie that clears the attempt's cookie, and net/http's link to the same place.
func (s *AuthorizationsSuite) TestADeniedConsentIsLoggedWithTheProvidersDescription() {
	id := s.connection("")
	alice := s.browser()
	authorize := alice.handOff(s.start(id))
	s.provider.Use(fakeprovider.CommaScopes, fakeprovider.ConsentDenied)
	callback := s.consent(authorize)
	query := callback.Query()
	state, code := query.Get("state"), "code-"+s.utils.uuid()
	query.Set("code", code)
	query.Set("error_description", "the user said no to "+state+" for "+code+" at https://idp.example/consent?state="+state+" "+strings.Repeat("é", 200))
	callback.RawQuery = query.Encode()

	response := alice.get(callback.String())

	s.Equal(http.StatusFound, response.StatusCode)
	s.Equal(s.landing(id, consentDenied), response.Header.Get("Location"))
	s.Len(response.Header.Values("Set-Cookie"), 1)
	s.Equal(`<a href="`+consentDashboard+"?connection_id="+id+`&amp;status=denied">Found</a>.`+"\n\n", s.body(response))
	line := s.logged.line(s.T(), "a consent was denied at the provider", id)
	s.Contains(line, " connector="+s.get(id).ConnectorID+" ")
	s.Contains(line, " provider_code=access_denied ")
	_, description, _ := strings.Cut(line, ` error_description="`)
	s.True(strings.HasPrefix(description, "the user said no to [redacted] for [redacted] at https://idp.example éé"), line)
	s.LessOrEqual(len(strings.TrimSuffix(description, "\"\n")), core.DescriptionBytes)
	s.False(strings.Contains(s.logged.String(), state), "the state is not logged")
	s.False(strings.Contains(s.logged.String(), code), "the code is not logged")
}

// TestAConsentTheProviderRefusedOtherwiseIsLoggedWithItsDescriptionCut: an error other than
// access_denied fails the consent as base 8666b26d does (a 302 to the dashboard saying failed,
// the one Set-Cookie that clears the attempt's cookie), and its line keeps the provider's code
// and its description as the denied line does: without the callback's state and code, which it
// echoes, its URL kept to the host, at most 256 bytes (R1.O4).
func (s *AuthorizationsSuite) TestAConsentTheProviderRefusedOtherwiseIsLoggedWithItsDescriptionCut() {
	id := s.connection("")
	alice := s.browser()
	authorize := alice.handOff(s.start(id))
	s.provider.Use(fakeprovider.CommaScopes, fakeprovider.ConsentDenied)
	callback := s.consent(authorize)
	query := callback.Query()
	state, code := query.Get("state"), "code-"+s.utils.uuid()
	query.Set("error", "invalid_scope")
	query.Set("code", code)
	query.Set("error_description", "scope refused for "+state+" and "+code+" at https://idp.example/scopes?code="+code+" "+strings.Repeat("é", 200))
	callback.RawQuery = query.Encode()

	response := alice.get(callback.String())

	s.Equal(http.StatusFound, response.StatusCode)
	s.Equal(s.landing(id, consentFailed), response.Header.Get("Location"))
	s.Len(response.Header.Values("Set-Cookie"), 1)
	s.Equal(ConnectionStatus(store.ConnectionPending), s.get(id).Status)
	line := s.logged.line(s.T(), "a consent did not complete", id)
	s.Contains(line, " provider_code=invalid_scope ")
	s.NotContains(line, " error=")
	_, description, _ := strings.Cut(line, ` error_description="`)
	s.True(strings.HasPrefix(description, "scope refused for [redacted] and [redacted] at https://idp.example éé"), line)
	s.LessOrEqual(len(strings.TrimSuffix(description, "\"\n")), core.DescriptionBytes)
	s.False(strings.Contains(s.logged.String(), state), "the state is not logged")
	s.False(strings.Contains(s.logged.String(), code), "the code is not logged")
}

// TestAProviderErrorCodeThatEchoesTheCallbackIsKeptCutInTheReason (R1.2): the provider's
// error code is cut as its description is, so a code that echoes the state, or one past 256
// bytes, does not reach the connection's last validation whole, nor the log line.
func (s *AuthorizationsSuite) TestAProviderErrorCodeThatEchoesTheCallbackIsKeptCutInTheReason() {
	id := s.connection("")
	alice := s.browser()
	callback := s.consent(alice.handOff(s.start(id)))
	query := callback.Query()
	state := query.Get("state")
	query.Set("error", "bad_"+state+"_"+strings.Repeat("x", 400))
	query.Set("error_description", "no")
	callback.RawQuery = query.Encode()
	s.Require().Equal(http.StatusFound, alice.get(callback.String()).StatusCode)

	reason := s.get(id).LastValidation.Error

	s.NotContains(reason, state)
	s.True(strings.HasPrefix(reason, `the provider refused the consent with the error "bad_[redacted]_xxx`), reason)
	s.Less(len(reason), len(`the provider refused the consent with the error "": no`)+core.DescriptionBytes+8)
	s.Contains(s.logged.line(s.T(), "a consent did not complete", id), " provider_code=bad_[redacted]_xxx")
	s.False(strings.Contains(s.logged.String(), state), "the state is not logged")
}

// TestARefusedReconnectOfAConnectionThatNeedsReauthorizationStoresTheReason (R1.3): only a
// connected connection keeps its last validation; one that needs reauthorization gets the
// refusal as its last validation and keeps its status.
func (s *AuthorizationsSuite) TestARefusedReconnectOfAConnectionThatNeedsReauthorizationStoresTheReason() {
	id := s.connection("")
	s.connect(id)
	_, err := s.store.GlobalDB().ExecContext(s.T().Context(),
		"UPDATE connector_connections SET status = ? WHERE id = ?", store.ConnectionNeedsReauthorization, id)
	s.Require().NoError(err)

	s.refuse(id, "invalid_scope", func(url.Values) string { return "scope refused" })

	got := s.get(id)
	s.Equal(ConnectionStatus(store.ConnectionNeedsReauthorization), got.Status)
	s.Require().NotNil(got.LastValidation)
	s.Equal("connector_consent_refused", got.LastValidation.Code)
}

// TestAConsentTheProviderRefusedLeavesItsReasonAsTheLastValidation: an error other than
// access_denied still lands on the dashboard saying failed and leaves the connection pending, as
// on base ab4884e0, and now leaves the provider's code and description as the connection's last
// validation, which the dashboard shows on it: without the callback's state and code, its URL
// kept to the host (AI-1379).
func (s *AuthorizationsSuite) TestAConsentTheProviderRefusedLeavesItsReasonAsTheLastValidation() {
	id := s.connection("")
	state, code := "", "code-"+s.utils.uuid()

	response := s.refuse(id, "invalid_scope", func(sent url.Values) string {
		state = sent.Get("state")
		sent.Set("code", code)
		return "scope refused for " + state + " and " + code + " at https://idp.example/scopes?code=" + code
	})

	s.Equal(s.landing(id, consentFailed), response.Header.Get("Location"))
	got := s.get(id)
	s.Equal(ConnectionStatus(store.ConnectionPending), got.Status)
	s.Require().NotNil(got.LastValidation)
	s.Equal(ConnectionValidationStatus(validationFailed), got.LastValidation.Status)
	s.Equal("connector_consent_refused", got.LastValidation.Code)
	s.Equal(`the provider refused the consent with the error "invalid_scope": scope refused for [redacted] and [redacted] at https://idp.example`,
		got.LastValidation.Error)
	s.WithinDuration(time.Now(), got.LastValidation.CheckedAt, time.Minute)
}

// TestAConsentRefusedAsAnUnauthorizedClientNamesTheAdminStep: Gong's answer on staging
// (2026-10-16T15:11:14Z) before its admin added the router as an MCP integration. The reason
// says an admin at the provider may need to allow this client, with the router's redirect URI.
func (s *AuthorizationsSuite) TestAConsentRefusedAsAnUnauthorizedClientNamesTheAdminStep() {
	id := s.connection("")

	s.refuse(id, "unauthorized_client", func(url.Values) string {
		return "This MCP client is not authorized for your company. Please ask your Gong technical admin to authorize it."
	})

	got := s.get(id).LastValidation
	s.Require().NotNil(got)
	s.Equal(`the provider refused the consent with the error "unauthorized_client": This MCP client is not authorized for your company. `+
		`Please ask your Gong technical admin to authorize it: ask an admin at the provider to allow this client `+
		`with the redirect URI "https://router.example/v1/agents/connectors/oauth/callback"`, got.Error)
}

// TestARefusedReconnectKeepsTheConnectedGrantsLastValidation: a connected connection keeps its
// status and what its last validate found when a reconnect is refused, as on base ab4884e0
// (probe-base.txt): its grant still works, so a refusal is not what its last check found.
func (s *AuthorizationsSuite) TestARefusedReconnectKeepsTheConnectedGrantsLastValidation() {
	id := s.connection("")
	s.connect(id)
	s.Require().Equal(http.StatusOK, s.serverClient.do(http.MethodPost, "/v1/agents/connections/"+id+"/validate", nil, nil))
	before := s.get(id)
	s.Require().NotNil(before.LastValidation)

	response := s.refuse(id, "unauthorized_client", func(url.Values) string { return "not for your company" })

	s.Equal(s.landing(id, consentFailed), response.Header.Get("Location"))
	got := s.get(id)
	s.Equal(ConnectionStatus(store.ConnectionConnected), got.Status)
	s.Equal(before.Revision, got.Revision)
	s.Equal(before.LastValidation, got.LastValidation)
}

// TestAConsentWhoseConnectionCannotBeReadIsLogged: a connection row the store cannot read
// (metadata that is not an object) fails the consent as on base 8666b26d (probe-base.txt: a 302
// to the dashboard saying failed), and now leaves a line naming the connection, the connector
// and the store's error, and neither the state nor the code.
func (s *AuthorizationsSuite) TestAConsentWhoseConnectionCannotBeReadIsLogged() {
	id := s.connection("")
	connector := s.get(id).ConnectorID
	alice := s.browser()
	callback := s.consent(alice.handOff(s.start(id)))
	_, err := s.store.GlobalDB().NewRaw(`UPDATE connector_connections SET metadata = '"unreadable"'::jsonb WHERE id = ?`, id).Exec(s.T().Context())
	s.Require().NoError(err)

	finished := alice.finish(callback)

	s.Equal(http.StatusFound, finished.StatusCode)
	s.Equal(s.landing(id, consentFailed), finished.Header.Get("Location"))
	line := s.logged.line(s.T(), "could not read the connection a consent finished for", id)
	s.Contains(line, "level=ERROR")
	s.Contains(line, "app_id="+s.customerID())
	s.Contains(line, " connector="+connector+" ")
	s.Contains(line, " error=")
	for _, sent := range []string{callback.Query().Get("state"), callback.Query().Get("code")} {
		s.False(strings.Contains(s.logged.String(), sent), "neither the state nor the code is logged")
	}
}

// TestAConsentThatConnectsLogsNeitherLine: only a consent that ends otherwise leaves one.
func (s *AuthorizationsSuite) TestAConsentThatConnectsLogsNeitherLine() {
	id := s.connection("")

	s.connect(id)

	s.Empty(s.logged.lines("a consent was denied at the provider", id))
	s.Empty(s.logged.lines("could not read the connection a consent finished for", id))
}

func (s *AuthorizationsSuite) TestAConsentFinishedInAnotherBrowserIsRefused() {
	id := s.connection("")
	alice, mallory := s.browser(), s.browser()
	callback := s.consent(alice.handOff(s.start(id)))
	exchanges := s.provider.Hits(fakeprovider.PathToken)

	refused := mallory.finish(callback)

	s.Equal(http.StatusForbidden, refused.StatusCode)
	s.Equal(ConnectionStatus(store.ConnectionPending), s.get(id).Status)
	s.Equal(exchanges, s.provider.Hits(fakeprovider.PathToken), "the code never left for the provider")
	finished := alice.finish(callback)
	s.Equal(s.landing(id, consentConnected), finished.Header.Get("Location"), "the browser that began it still can")
}

func (s *AuthorizationsSuite) TestAReplayedCallbackIsRefused() {
	id := s.connection("")
	alice := s.browser()
	callback := s.consent(alice.handOff(s.start(id)))
	cookie := alice.jar.Cookies(callback)
	s.Require().Equal(s.landing(id, consentConnected), alice.finish(callback).Header.Get("Location"))
	connected := s.get(id)
	exchanges := s.provider.Hits(fakeprovider.PathToken)
	// The cookie is put back, as a browser that kept a copy of it would send it.
	alice.jar.SetCookies(callback, cookie)

	replayed := alice.finish(callback)

	s.Equal(http.StatusBadRequest, replayed.StatusCode)
	s.Equal(connected, s.get(id), "the grant the first callback stored is untouched")
	s.Equal(exchanges, s.provider.Hits(fakeprovider.PathToken), "the code was not sent again")
}

func (s *AuthorizationsSuite) TestAnExpiredConsentIsRefused() {
	id := s.connection("")
	alice := s.browser()
	started := s.start(id)
	callback := s.consent(alice.handOff(started))
	s.expireConsent(started.ID)

	expired := alice.finish(callback)

	s.Equal(http.StatusBadRequest, expired.StatusCode)
	s.Equal(ConnectionStatus(store.ConnectionPending), s.get(id).Status)
}

func (s *AuthorizationsSuite) TestACallbackNamingAnotherIssuerIsRefused() {
	id := s.connection("")
	alice := s.browser()
	authorize := alice.handOff(s.start(id))
	s.provider.Use(fakeprovider.CommaScopes, fakeprovider.ForeignIssuer)
	exchanges := s.provider.Hits(fakeprovider.PathToken)

	finished := alice.finish(s.consent(authorize))

	s.Equal(s.landing(id, consentFailed), finished.Header.Get("Location"))
	s.Equal(ConnectionStatus(store.ConnectionPending), s.get(id).Status)
	s.Equal(exchanges, s.provider.Hits(fakeprovider.PathToken), "a mix-up never reaches the token endpoint")
}

func (s *AuthorizationsSuite) TestAReconnectForTheSameAccountReplacesTheGrant() {
	id := s.connection("")
	s.connect(id)

	reconnect := s.start(id)
	alice := s.browser()
	finished := alice.finish(s.consent(alice.handOff(reconnect)))

	s.Equal(AuthorizationKind(store.AttemptReconnect), reconnect.Kind)
	s.Equal(s.landing(id, consentConnected), finished.Header.Get("Location"))
	s.Equal(3, s.get(id).Revision, "new credentials")
	s.Equal(1, s.get(id).DefinitionRevision, "a connector with one revision is read as on base 89966e26")
}

// TestAReconnectHidesTheLastValidationOfTheOldGrant (R1.1 of PR #874): what a validate found of
// one grant says nothing of the grant a reconnect stores, so GET shows no last validation
// until the next validate.
func (s *AuthorizationsSuite) TestAReconnectHidesTheLastValidationOfTheOldGrant() {
	id := s.connection("")
	s.connect(id)
	s.Require().Equal(http.StatusOK, s.serverClient.do(http.MethodPost, "/v1/agents/connections/"+id+"/validate", nil, nil))
	s.Require().NotNil(s.get(id).LastValidation)

	s.connect(id)

	got := s.get(id)
	s.Equal(3, got.Revision, "new credentials")
	s.Nil(got.LastValidation)
}

// TestAReconnectRestoresTheEventSubscriptionsItsBindingsDeclare: a connection whose
// subscription went (dropped while it was disconnected) gets it back when a consent connects it
// again, with no validate. The connector offers no events source here, so the subscription
// fails at the server, which is not this test's concern: that the row is made again is.
func (s *AuthorizationsSuite) TestAReconnectRestoresTheEventSubscriptionsItsBindingsDeclare() {
	id := s.connection("")
	s.connect(id)
	s.Require().Equal(http.StatusCreated, s.serverClient.do(http.MethodPost, "/v1/agents/configs", map[string]any{
		"name": "watcher-" + s.utils.uuid(), "connectors": []map[string]any{{"name": "crm", "connector_id": s.get(id).ConnectorID,
			"connection": map[string]any{"type": "fixed", "connection_id": id}, "tools": []map[string]any{},
			"events": []map[string]any{{"event": "issue.created"}}}},
	}, nil))
	_, err := s.store.GlobalDB().ExecContext(context.Background(), "DELETE FROM connection_event_subscriptions WHERE connection_id = ?", id)
	s.Require().NoError(err)

	reconnect := s.start(id)
	alice := s.browser()
	finished := alice.finish(s.consent(alice.handOff(reconnect)))

	s.Require().Equal(s.landing(id, consentConnected), finished.Header.Get("Location"))
	var held int
	s.Require().NoError(s.store.GlobalDB().QueryRowContext(context.Background(),
		"SELECT count(*) FROM connection_event_subscriptions WHERE connection_id = ?", id).Scan(&held))
	s.Equal(1, held)
}

// TestAConsentRacingTheConnectionsDeleteStillConnectsAndLogsNoError: the connection is deleted
// after the consent stored its credentials and before the MCP events are subscribed. The
// consent still answers connected; the missing connection is an expected outcome, logged at
// Info, and the error line stays for any other failure.
func (s *AuthorizationsSuite) TestAConsentRacingTheConnectionsDeleteStillConnectsAndLogsNoError() {
	id := s.connection("")
	alice := s.browser()
	callback := s.consent(alice.handOff(s.start(id)))
	var once sync.Once
	// The router's logger holds its lock while it writes a line, so the delete is made here, in
	// the store, not through a request that would log.
	s.logged.whenWritten(func(line string) {
		if strings.Contains(line, "connector credential event") && strings.Contains(line, id) {
			once.Do(func() {
				_, err := s.store.GlobalDB().ExecContext(context.Background(),
					"UPDATE connector_connections SET deleted_at = now() WHERE id = ?", id)
				s.NoError(err)
			})
		}
	})
	s.T().Cleanup(func() { s.logged.whenWritten(nil) })

	response := alice.finish(callback)

	s.Equal(s.landing(id, consentConnected), response.Header.Get("Location"))
	s.Empty(s.logged.lines("could not subscribe a reconnected connection's MCP events", id))
	s.NotEmpty(s.logged.lines("a connection was deleted while its consent finished, so its MCP events were not subscribed", id))
}

// TestAConsentLeavesOneGrantCreatedRowNamingItsAttempt: T47's audit of a grant created at the
// callback.
func (s *AuthorizationsSuite) TestAConsentLeavesOneGrantCreatedRowNamingItsAttempt() {
	id := s.connection("")
	started := s.start(id)

	alice := s.browser()
	alice.finish(s.consent(alice.handOff(started)))

	rows := s.connectorAudit(id)
	s.Require().Len(rows, 1)
	s.Equal(ConnectorAuditAction(store.AuditGrantCreated), rows[0].Action)
	s.Equal(store.AuditReasonConsent, rows[0].Reason)
	s.Equal(started.ID, rows[0].AttemptID)
	s.Equal(2, rows[0].Revision)
	s.NotEmpty(rows[0].RequestID, "the callback's own request")
}

// TestAReconnectsGrantNamesTheTokensItReplacedByFingerprint: each consent's row names the
// tokens it got by fingerprint, and a reconnect's also those it replaced (AI-990).
func (s *AuthorizationsSuite) TestAReconnectsGrantNamesTheTokensItReplacedByFingerprint() {
	id := s.connection("")
	s.connect(id)
	s.connect(id)

	rows := s.connectorAudit(id)
	s.Require().Len(rows, 2)
	first, second := rows[1].Credential, rows[0].Credential
	s.Require().NotNil(first)
	s.Require().NotNil(second)
	s.Regexp(`^[0-9a-f]{8}$`, first.AccessFingerprint)
	s.Regexp(`^[0-9a-f]{8}$`, first.RefreshFingerprint)
	s.Empty(first.PreviousAccessFingerprint, "a first grant replaced nothing")
	s.False(first.Rotated)
	s.Equal(first.AccessFingerprint, second.PreviousAccessFingerprint)
	s.Equal(first.RefreshFingerprint, second.PreviousRefreshFingerprint)
	s.NotEqual(first.AccessFingerprint, second.AccessFingerprint)
	s.True(second.Rotated, "the reconnect got a new refresh token")
	s.NotNil(second.AccessExpiresAt)
}

func (s *AuthorizationsSuite) TestAConsentForAnotherAccountLeavesNoNewRow() {
	id := s.connection("")
	s.connect(id)
	s.provider.SwitchAccount()

	alice := s.browser()
	alice.finish(s.consent(alice.handOff(s.start(id))))

	s.Len(s.connectorAudit(id), 1, "only the first consent's grant")
}

func (s *AuthorizationsSuite) TestAReconnectForAnotherAccountKeepsTheOldGrantAndSaysSo() {
	id := s.connection("")
	s.connect(id)
	connected := s.get(id)
	s.provider.SwitchAccount()

	alice := s.browser()
	finished := alice.finish(s.consent(alice.handOff(s.start(id))))

	s.Equal(s.landing(id, consentAccountMismatch), finished.Header.Get("Location"))
	kept := s.get(id)
	s.Equal(connected.AccountID, kept.AccountID)
	s.Equal(connected.Metadata, kept.Metadata)
	s.Equal(connected.Revision, kept.Revision, "the credentials were not replaced")
	s.Equal(ConnectionStatus(store.ConnectionConnected), kept.Status)
	stored, err := s.store.ConnectorConnections.Get(context.Background(), s.customerID(), id)
	s.Require().NoError(err)
	s.Equal(accountSwitchError, stored.LastError)
}

// TestAnOwnersOwnConsentConnectsWhereTheManifestChecksTheEmail is AI-1543's Done when, first
// half: the owner's backend said their email in the authorization request, and the account that
// consents has it.
func (s *AuthorizationsSuite) TestAnOwnersOwnConsentConnectsWhereTheManifestChecksTheEmail() {
	alice := s.data.createUser()
	id := s.ownersConnection(s.ownerChecked("owner_email: true\n"), alice)

	s.Equal(s.landing(id, consentConnected), s.finishAsWithEmail(alice, id, strings.ToUpper(s.provider.Email())))
	stored, err := s.store.ConnectorConnections.Get(context.Background(), s.customerID(), id)
	s.Require().NoError(err)
	s.Equal(store.ConnectionConnected, stored.Status)
	s.NotEmpty(stored.CredentialsSealed)
	s.Equal(s.provider.Email(), stored.Metadata["email"])
}

// TestAnotherPersonFinishingAnOwnersConsentIsRefusedAndStoresNothing is AI-1543's Done when,
// second half: Alice's link works in any browser, and Bob, the fake's user, signs in at the
// provider there. The fake's account stays put (no SwitchAccount), since it outlives the test.
func (s *AuthorizationsSuite) TestAnotherPersonFinishingAnOwnersConsentIsRefusedAndStoresNothing() {
	alice := s.data.createUser()
	id := s.ownersConnection(s.ownerChecked("owner_email: true\n"), alice)

	s.Equal(s.landing(id, consentAccountMismatch), s.finishAsWithEmail(alice, id, "alice@fake.example"))
	s.assertNothingStored(id)
	s.Contains(s.logged.String(), "the account that consented is not the one the app's user signs in with")
}

func (s *AuthorizationsSuite) TestAConsentIsRefusedWhenTheAppSaidNoEmailForTheOwner() {
	alice := s.data.createUser()
	id := s.ownersConnection(s.ownerChecked("owner_email: true\n"), alice)

	s.Equal(s.landing(id, consentAccountMismatch), s.finishAs(alice, id))
	s.assertNothingStored(id)
	s.Contains(s.logged.String(), "the app has not said which email its user signs in with (email)")
}

// TestAChatConsentIsCheckedAgainstTheEmailTheBackendsTokenNamed: a consent a session's tool call
// begins for its caller (ConnectorConsents) finishes at the same callback, against the email the
// app's backend said in the token of any request it made for that user. The test makes no
// authorization request, and writes nothing to the store.
func (s *AuthorizationsSuite) TestAChatConsentIsCheckedAgainstTheEmailTheBackendsTokenNamed() {
	alice := s.data.createUser()
	connector := s.ownerChecked("owner_email: true\n")
	s.backendActsFor(alice, s.provider.Email())

	finished := s.finishChatConsent(alice, connector)

	s.Equal(consentConnected, finished.status)
}

// TestAChatConsentIsRefusedWhenTheBackendNamedAnotherEmail: the token's email is what the consent
// is checked against, so an account with another one does not connect.
func (s *AuthorizationsSuite) TestAChatConsentIsRefusedWhenTheBackendNamedAnotherEmail() {
	alice := s.data.createUser()
	connector := s.ownerChecked("owner_email: true\n")
	s.backendActsFor(alice, "alice@fake.example")

	finished := s.finishChatConsent(alice, connector)

	s.Equal(consentAccountMismatch, finished.status)
	s.assertNothingStored(finished.connection)
}

// TestAnEmailInAnEndUsersOwnTokenIsNotKept: a device can write what it likes into its token's
// claims, so only a server token's email is believed.
func (s *AuthorizationsSuite) TestAnEmailInAnEndUsersOwnTokenIsNotKept() {
	alice := s.data.createUser()
	connector := s.ownerChecked("owner_email: true\n")
	device := s.signedInClaims(auth.TokenClaims{Kind: auth.KindAuthenticated, UserID: alice.userID, Email: s.provider.Email()}, user)
	device.querySessions(SessionQuery{})

	finished := s.finishChatConsent(alice, connector)

	s.Equal(consentAccountMismatch, finished.status)
	s.assertNothingStored(finished.connection)
}

// backendActsFor is the app's backend making a request for user, its token saying the email
// the user signs in with.
func (s *AuthorizationsSuite) backendActsFor(user *testClient, email string) {
	backend := s.signedInClaims(auth.TokenClaims{Kind: auth.KindServer, UserID: user.userID, Email: email}, server)
	s.Require().Equal(http.StatusOK, backend.do(http.MethodGet, "/v1/agents/connections", nil, nil))
}

type chatConsent struct {
	connection string
	status     string
}

// finishChatConsent is a session's tool call beginning a consent for owner, and whoever is signed
// in at the provider finishing it: the connection and the status the callback landed on.
func (s *AuthorizationsSuite) finishChatConsent(owner *testClient, connector string) chatConsent {
	consent, err := ConnectorConsents(s.store, s.connectors, s.sealer, nil, s.publicURL)(context.Background(),
		session.ConsentRequest{CustomerID: s.customerID(), ConnectorID: connector, UserID: owner.userID})
	s.Require().NoError(err)
	b := s.browser()
	finished := b.finish(s.consent(b.handOff(Authorization{ID: consent.AuthorizationID, LaunchURL: consent.LaunchURL, HandoffToken: consent.HandoffToken})))
	location := finished.Header.Get("Location")
	for _, status := range []string{consentConnected, consentAccountMismatch} {
		if location == s.landing(consent.ConnectionID, status) {
			return chatConsent{connection: consent.ConnectionID, status: status}
		}
	}
	s.FailNow("the callback landed somewhere else", location)
	return chatConsent{}
}

// TestTheEmailAnAuthorizationRequestNamedIsTheOneTheConsentIsCheckedAgainst: the consent keeps the
// email its request named, so an address recorded for the user while the consent is open does not
// replace it.
func (s *AuthorizationsSuite) TestTheEmailAnAuthorizationRequestNamedIsTheOneTheConsentIsCheckedAgainst() {
	alice := s.data.createUser()
	id := s.ownersConnection(s.ownerChecked("owner_email: true\n"), alice)
	var started Authorization
	s.Require().Equal(http.StatusCreated, s.serverClient.actingFor(alice).do(http.MethodPost,
		"/v1/agents/connections/"+id+"/authorizations", AuthorizationRequest{Email: s.provider.Email()}, &started))
	s.backendActsFor(alice, "changed-meanwhile@fake.example")

	b := s.browser()
	finished := b.finish(s.consent(b.handOff(started)))

	s.Equal(s.landing(id, consentConnected), finished.Header.Get("Location"))
}

// TestAReconnectIsCheckedByItsAccountNotTheEmail: the email is checked on the first consent
// only. Once the connection has an account, a reconnect must come back with that account
// (TestAReconnectForAnotherAccountKeepsTheOldGrantAndSaysSo), whatever email is said since.
func (s *AuthorizationsSuite) TestAReconnectIsCheckedByItsAccountNotTheEmail() {
	alice := s.data.createUser()
	id := s.ownersConnection(s.ownerChecked("owner_email: true\n"), alice)
	s.Require().Equal(s.landing(id, consentConnected), s.finishAsWithEmail(alice, id, s.provider.Email()))

	s.Equal(s.landing(id, consentConnected), s.finishAsWithEmail(alice, id, "alice.new@fake.example"))
}

// TestAnAppOwnedConnectionIsNotCheckedAgainstAnyonesEmail: an app's own connection has no
// owner to compare with, so owner_email leaves its consent as it was.
func (s *AuthorizationsSuite) TestAnAppOwnedConnectionIsNotCheckedAgainstAnyonesEmail() {
	s.provider.Use(fakeprovider.OpenID)
	var created Connection
	s.Require().Equal(http.StatusCreated, s.serverClient.do(http.MethodPost, "/v1/agents/connections",
		appOwned(s.ownerChecked("owner_email: true\n")), &created))

	s.connect(created.ID)
}

// TestAConnectorThatDoesNotCheckTheEmailConnectsAnyAccount is the control: without
// owner_email, a user-owned connection's first consent connects whoever signs in, with no
// email said. Its expected answer is base's (a103c19ab), probed on the base build.
func (s *AuthorizationsSuite) TestAConnectorThatDoesNotCheckTheEmailConnectsAnyAccount() {
	alice := s.data.createUser()
	id := s.ownersConnection(s.connector(""), alice)

	s.Equal(s.landing(id, consentConnected), s.finishAs(alice, id))
}

// TestAPendingConnectionMadeBeforeAFixConnectsOnTheFixedRevision is Slack's revisions 4 and 5
// (AI-816): a connection made on a revision whose capture rule reads a path the provider does
// not send stays pending; its next consent runs on the revision that reads the right one, and
// connecting moves it there. On base the consent read revision 1 and ended failed.
func (s *AuthorizationsSuite) TestAPendingConnectionMadeBeforeAFixConnectsOnTheFixedRevision() {
	s.provider.Use(fakeprovider.CommaScopes, fakeprovider.SlackUserToken)
	user := s.provider.SwitchAccount()
	id := s.connection("")
	s.revise(s.get(id).ConnectorID, func(manifest *core.Manifest) { manifest.Capture[1].Path = "$.user_id" })
	s.Equal(ConnectionDefinitionStatus(store.DefinitionOutdated), s.get(id).DefinitionStatus)

	alice := s.browser()
	finished := alice.finish(s.consent(alice.handOff(s.start(id))))

	s.Equal(s.landing(id, consentConnected), finished.Header.Get("Location"))
	connection := s.get(id)
	s.Equal(2, connection.DefinitionRevision)
	s.Equal(ConnectionDefinitionStatus(store.DefinitionCurrent), connection.DefinitionStatus)
	s.Equal(user, connection.Metadata["user_id"])
}

// TestAReconnectMovesTheConnectionToTheLatestRevision: the reconnect asks for what the latest
// revision asks for, and connecting moves the connection there.
func (s *AuthorizationsSuite) TestAReconnectMovesTheConnectionToTheLatestRevision() {
	id := s.connection("")
	s.connect(id)
	s.revise(s.get(id).ConnectorID, func(manifest *core.Manifest) {
		manifest.Scopes.List = append(manifest.Scopes.List, "users:read")
	})
	s.Require().Equal(1, s.get(id).DefinitionRevision, "a new revision alone moves no connection")

	s.connect(id)

	connection := s.get(id)
	s.Equal(2, connection.DefinitionRevision)
	s.Equal(ConnectionDefinitionStatus(store.DefinitionCurrent), connection.DefinitionStatus)
	s.Equal(3, connection.Revision, "new credentials")
	s.Equal([]string{"channels:history", "chat:write", "users:read"}, connection.GrantedScopes, "the latest revision's scopes")
}

// TestAReconnectOnARevisionThatDroppedACaptureConnects: the latest revision no longer captures
// a value the connection holds. Its consent resolves the manifest without that value, which no
// template of the revision can name, rather than refuse to start.
func (s *AuthorizationsSuite) TestAReconnectOnARevisionThatDroppedACaptureConnects() {
	id := s.connection("")
	connector := s.get(id).ConnectorID
	s.revise(connector, func(manifest *core.Manifest) {
		manifest.Capture = append(manifest.Capture, core.CaptureRule{Name: "app_id", From: "token_response", Path: "$.app_id"})
	})
	s.connect(id)
	s.Require().Equal("A0000APP", s.get(id).Metadata["app_id"])
	s.revise(connector, func(manifest *core.Manifest) { manifest.Capture = manifest.Capture[:2] })

	s.connect(id)

	connection := s.get(id)
	s.Equal(3, connection.DefinitionRevision)
	s.NotContains(connection.Metadata, "app_id")
}

// storedOrg is the org input a sign-in beside client credentials stored.
const storedOrg = "acme.example.com"

// signInBesideCredentials is a connection by sign-in to a connector that also takes client
// credentials on the host of its org input, as salesforce.yaml revision 4 did. The connection
// stored org, and is connected on revision 2.
func (s *AuthorizationsSuite) signInBesideCredentials() (connector, id string) {
	connector = s.connector("inputs:\n  - name: org\n    pattern: '[a-z]+\\.example\\.com'\n    optional: true\n")
	s.revise(connector, func(manifest *core.Manifest) {
		manifest.Schemes = append(manifest.Schemes, oauth2cc.Name)
		manifest.SchemeEndpoints = map[string]map[string]string{oauth2cc.Name: {
			"token": "https://{org}/token", "mcp": manifest.Endpoints["mcp"]}}
	})
	sent := appOwned(connector, "org", storedOrg)
	sent["auth_scheme"] = oauth2code.Name
	var created Connection
	s.Require().Equal(http.StatusCreated, s.serverClient.do(http.MethodPost, "/v1/agents/connections", sent, &created))
	s.connect(created.ID)
	return connector, created.ID
}

// A sign-in that stored org stays current when the latest revision drops client credentials and
// org, as salesforce.yaml revision 5 dropped my_domain. Its consent moves it to that revision,
// stores its inputs without org, and it still gets a credential. A build from before this change
// reads the moved connection too. On base the list showed outdated and the consent answered 500.
func (s *AuthorizationsSuite) TestAConsentOnARevisionThatDroppedAnInputTheConnectionStoredConnects() {
	connector, id := s.signInBesideCredentials()
	s.revise(connector, func(manifest *core.Manifest) {
		manifest.Schemes, manifest.SchemeEndpoints, manifest.Inputs = []string{oauth2code.Name}, nil, nil
	})
	var listed ConnectionPage
	s.Require().Equal(http.StatusOK, s.serverClient.do(http.MethodGet, "/v1/agents/connections?owner_type=app&connector_id="+connector, nil, &listed))
	s.Require().Len(listed.Items, 1)
	s.Require().Equal(ConnectionDefinitionStatus(store.DefinitionCurrent), listed.Items[0].DefinitionStatus)

	s.connect(id)

	connection := s.get(id)
	s.Equal(3, connection.DefinitionRevision)
	s.Equal(ConnectionDefinitionStatus(store.DefinitionCurrent), connection.DefinitionStatus)
	s.Empty(connection.Inputs, "the move keeps only the inputs revision 3 declares")
	s.NoError(s.resolvesOnAnOlderBuild(id))
	_, err := s.resolver.Resolve(context.Background(), core.ConnectionRef{CustomerID: s.customerID(), ConnectionID: id}, core.CredentialRequest{})
	s.NoError(err)
}

// A consent that moves a connection to a revision that still declares its inputs keeps them all,
// as on base.
func (s *AuthorizationsSuite) TestAConsentOnARevisionThatKeepsTheConnectionsInputsKeepsThem() {
	connector, id := s.signInBesideCredentials()
	s.revise(connector, func(manifest *core.Manifest) {
		manifest.Schemes, manifest.SchemeEndpoints = []string{oauth2code.Name}, nil
	})

	s.connect(id)

	connection := s.get(id)
	s.Equal(3, connection.DefinitionRevision)
	s.Equal(map[string]string{"org": storedOrg}, connection.Inputs)
}

// resolvesOnAnOlderBuild resolves the stored connection id as a build from before ResolveStored
// does, with Manifest.Resolve, which refuses an input the revision does not declare.
func (s *RouterSuite) resolvesOnAnOlderBuild(id string) error {
	connection, err := s.store.ConnectorConnections.Get(context.Background(), s.customerID(), id)
	s.Require().NoError(err)
	definition, err := s.store.ConnectorDefinitions.Get(context.Background(), s.customerID(), connection.ConnectorID, connection.DefinitionRevision)
	s.Require().NoError(err)
	_, err = definition.Manifest.Resolve(connection.AuthScheme, connection.Inputs, connection.Metadata)
	return err
}

// schemeRemovedRefusal is the answer to a consent for connection id of connector, by sign-in,
// once the latest revision takes only client credentials.
func schemeRemovedRefusal(connector, id string) string {
	return fmt.Sprintf(`the connector with ID %q no longer takes the auth_scheme "oauth2_code" of the connection with ID %q: `+
		`create a new connection with auth_scheme "oauth2_client_credentials"`, connector, id)
}

// A consent for a sign-in on a connector whose latest revision takes only client credentials
// answers 409 and says which scheme a new connection takes. That create works on a deployment
// with the scheme, and the old connection stays on its revision. Defect caught: the consent
// answered 500.
func (s *AuthorizationsSuite) TestAConsentOnARevisionThatDroppedTheConnectionsSchemeSaysToCreateANewConnection() {
	connector, id := s.signInBesideCredentials()
	s.revise(connector, func(manifest *core.Manifest) { manifest.Schemes = []string{oauth2cc.Name} })

	status, body := s.serverClient.call(http.MethodPost, "/v1/agents/connections/"+id+"/authorizations", nil)

	s.Require().Equal(http.StatusConflict, status, string(body))
	var answered ErrorResponse
	s.Require().NoError(json.Unmarshal(body, &answered))
	s.Equal(codeAuthSchemeRemoved, answered.Error.Code)
	s.Equal(schemeRemovedRefusal(connector, id), answered.Error.Message)
	s.Equal(2, s.get(id).DefinitionRevision)
	clientCredentials, err := oauth2cc.New(oauth2cc.Config{HTTP: s.provider.Client()})
	s.Require().NoError(err)
	s.connectors.Schemes[oauth2cc.Name] = clientCredentials
	s.T().Cleanup(func() { delete(s.connectors.Schemes, oauth2cc.Name) })
	sent := appOwned(connector, "org", storedOrg)
	sent["auth_scheme"] = oauth2cc.Name
	status, body = s.serverClient.call(http.MethodPost, "/v1/agents/connections", sent)
	s.Require().Equal(http.StatusCreated, status, string(body))
	var created Connection
	s.Require().NoError(json.Unmarshal(body, &created))
	s.Equal(3, created.DefinitionRevision)
}

// A consent from the chat for the user's own sign-in gets the same refusal as the API.
func (s *AuthorizationsSuite) TestAChatConsentOnARevisionThatDroppedTheConnectionsSchemeSaysToCreateANewConnection() {
	connector, _ := s.signInBesideCredentials()
	alice := s.data.createUser()
	sent := userOwned(connector, alice)
	sent["auth_scheme"] = oauth2code.Name
	var created Connection
	s.Require().Equal(http.StatusCreated, s.serverClient.actingFor(alice).do(http.MethodPost, "/v1/agents/connections", sent, &created))
	s.revise(connector, func(manifest *core.Manifest) { manifest.Schemes = []string{oauth2cc.Name} })

	_, err := ConnectorConsents(s.store, s.connectors, s.sealer, nil, s.publicURL)(context.Background(), session.ConsentRequest{
		CustomerID: s.customerID(), ConnectorID: connector, UserID: alice.userID, ConnectionID: created.ID})

	refusal, refused := errors.AsType[APIError](err)
	s.Require().True(refused, "%v", err)
	s.ErrorIs(err, session.ErrAuthSchemeRemoved)
	s.NotErrorIs(err, store.ErrNoConnectorDefinition)
	s.Equal(codeAuthSchemeRemoved, refusal.Code)
	s.Equal(schemeRemovedRefusal(connector, created.ID), refusal.Message)
}

// TestAChatConsentWithoutAConnectionAnswersNotFoundWhenTheConnectorIsMissing checks that a missing
// connector returns a 404 APIError instead of store.ErrNoConnectorDefinition.
func (s *AuthorizationsSuite) TestAChatConsentWithoutAConnectionAnswersNotFoundWhenTheConnectorIsMissing() {
	_, err := ConnectorConsents(s.store, s.connectors, s.sealer, nil, s.publicURL)(context.Background(), session.ConsentRequest{
		CustomerID: s.customerID(), ConnectorID: "missing_" + s.utils.uuid(), UserID: s.data.createUser().userID})

	refusal, refused := errors.AsType[APIError](err)
	s.Require().True(refused, "%v", err)
	s.Equal(ErrorTypeNotFound, refusal.Type)
	s.Equal("not_found", refusal.Code)
}

// TestAChatConsentReturnsDatabaseFailureWhenReadingConnectorDefinitionFails checks that a database
// error from reading the latest connector definition is returned unchanged rather than mapped to 404.
func (s *AuthorizationsSuite) TestAChatConsentReturnsDatabaseFailureWhenReadingConnectorDefinitionFails() {
	connector := s.connector("")
	alice := s.data.createUser()
	s.failFirstQueries(definitionsTable, 1)

	_, err := ConnectorConsents(s.store, s.connectors, s.sealer, nil, s.publicURL)(context.Background(), session.ConsentRequest{
		CustomerID: s.customerID(), ConnectorID: connector, UserID: alice.userID})

	s.Require().Error(err)
	_, refused := errors.AsType[APIError](err)
	s.False(refused, "%v", err)
	s.ErrorIs(err, context.DeadlineExceeded)
}

// TestAChatConsentKeepsExistingOwnerConflictWhenSchemeIsStillAllowed checks that an existing
// connection with a valid scheme still gets a 409 conflict when the connector drops user owners.
func (s *AuthorizationsSuite) TestAChatConsentKeepsExistingOwnerConflictWhenSchemeIsStillAllowed() {
	connector := s.connector("")
	alice := s.data.createUser()
	s.ownersConnection(connector, alice)
	s.revise(connector, func(manifest *core.Manifest) { manifest.Owners = []string{store.OwnerApp} })

	_, err := ConnectorConsents(s.store, s.connectors, s.sealer, nil, s.publicURL)(context.Background(), session.ConsentRequest{
		CustomerID: s.customerID(), ConnectorID: connector, UserID: alice.userID})

	refusal, refused := errors.AsType[APIError](err)
	s.Require().True(refused, "%v", err)
	s.NotErrorIs(err, session.ErrAuthSchemeRemoved)
	s.Equal(ErrorTypeConflict, refusal.Type)
	s.Equal("conflict", refusal.Code)
}

// TestAReconnectThatDoesNotConnectKeepsTheRevision: the old grant, kept after a consent for
// another account or a denied one, is still read with the revision it was made on.
func (s *AuthorizationsSuite) TestAReconnectThatDoesNotConnectKeepsTheRevision() {
	id := s.connection("")
	s.connect(id)
	s.revise(s.get(id).ConnectorID, func(manifest *core.Manifest) { manifest.Name = "Revised" })
	s.provider.SwitchAccount()

	alice := s.browser()
	finished := alice.finish(s.consent(alice.handOff(s.start(id))))

	s.Require().Equal(s.landing(id, consentAccountMismatch), finished.Header.Get("Location"))
	kept := s.get(id)
	s.Equal(1, kept.DefinitionRevision)
	s.Equal(ConnectionDefinitionStatus(store.DefinitionOutdated), kept.DefinitionStatus)
}

// TestAConnectionOnABrokenRevisionGetsNoCredentialUntilALoginMovesIt: a later revision of a
// built-in marks the one a connected connection reads broken. The connection is shown broken
// with the reason and keeps its status; the resolver gives it no credential; a reconnect for
// the same account moves it to the latest revision, and it resolves again.
func (s *AuthorizationsSuite) TestAConnectionOnABrokenRevisionGetsNoCredentialUntilALoginMovesIt() {
	connector := "fake" + strings.ReplaceAll(s.utils.uuid(), "-", "")
	s.builtinAtFake(connector, 1, "")
	var created Connection
	s.Require().Equal(http.StatusCreated, s.serverClient.do(http.MethodPost, "/v1/agents/connections", appOwned(connector), &created))
	s.connect(created.ID)
	s.builtinAtFake(connector, 2, "broken_revisions:\n  - revisions: [1]\n    reason: reads the wrong path\n")
	ref := core.ConnectionRef{CustomerID: s.customerID(), ConnectionID: created.ID}

	broken := s.get(created.ID)
	_, refused := s.resolver.Resolve(context.Background(), ref, core.CredentialRequest{})
	var listed ConnectionPage
	s.Require().Equal(http.StatusOK, s.serverClient.do(http.MethodGet, "/v1/agents/connections?owner_type=app&connector_id="+connector, nil, &listed))

	s.Equal(ConnectionDefinitionStatus(store.DefinitionBroken), broken.DefinitionStatus)
	s.Equal("reads the wrong path", broken.DefinitionBrokenReason)
	s.Equal(ConnectionStatus(store.ConnectionConnected), broken.Status, "nothing the provider said moved it")
	s.ErrorIs(refused, resolver.ErrNotConnected)
	s.Require().Len(listed.Items, 1)
	s.Equal(ConnectionDefinitionStatus(store.DefinitionBroken), listed.Items[0].DefinitionStatus)

	s.connect(created.ID)

	fixed := s.get(created.ID)
	s.Equal(2, fixed.DefinitionRevision)
	s.Equal(ConnectionDefinitionStatus(store.DefinitionCurrent), fixed.DefinitionStatus)
	s.Empty(fixed.DefinitionBrokenReason)
	_, err := s.resolver.Resolve(context.Background(), ref, core.CredentialRequest{})
	s.NoError(err)
}

// TestAConnectionOnAGoogleRevisionThatListedTheOperatorStillRefreshes: BigQuery's revision 4
// listed the operator's client (env GOOGLE) and revision 5 lists only the app's own (AI-4913).
// A connection consented on 4 keeps refreshing with the operator's client once 5 is the latest,
// since the resolver reads the revision the connection pins; a reconnect runs on 5 and has no
// client, since the app has none of its own.
func (s *AuthorizationsSuite) TestAConnectionOnAGoogleRevisionThatListedTheOperatorStillRefreshes() {
	connector := "bigquery" + strings.ReplaceAll(s.utils.uuid(), "-", "")
	revision4, err := os.ReadFile("../store/testdata/bigquery-revision-4.yaml")
	s.Require().NoError(err)
	s.builtinGoogleAtFake(connector, string(revision4))
	var created Connection
	s.Require().Equal(http.StatusCreated, s.serverClient.do(http.MethodPost, "/v1/agents/connections", appOwned(connector), &created))
	s.connect(created.ID)
	s.Equal(&ConnectionClient{Registration: ConnectorClientRegistrationMethod(core.ClientOperator), ClientID: s.provider.ClientID},
		s.get(created.ID).Client)
	revision5, err := fs.ReadFile(providers.FS, "bigquery.yaml")
	s.Require().NoError(err)
	s.builtinGoogleAtFake(connector, string(revision5))
	ref := core.ConnectionRef{CustomerID: s.customerID(), ConnectionID: created.ID}
	refreshes := s.provider.Hits(fakeprovider.PathToken)

	_, err = s.resolver.Resolve(context.Background(), ref, core.CredentialRequest{})

	// A refresh that read revision 5's client has none, and leaves the connection needing a
	// new consent without asking the provider.
	s.Require().NoError(err)
	s.Equal(refreshes+1, s.provider.Hits(fakeprovider.PathToken), "the refresh asked the provider")
	kept := s.get(created.ID)
	s.Equal(ConnectionStatus(store.ConnectionConnected), kept.Status, "the refresh read the client of the latest revision")
	s.Equal(4, kept.DefinitionRevision)
	s.Equal(ConnectionDefinitionStatus(store.DefinitionOutdated), kept.DefinitionStatus)

	status, payload := s.serverClient.call(http.MethodPost, "/v1/agents/connections/"+created.ID+"/authorizations", nil)
	var answered ErrorResponse
	s.Require().NoError(json.Unmarshal(payload, &answered), string(payload))
	s.Equal(http.StatusBadRequest, status)
	s.Equal(codeNoOAuthClient, answered.Error.Code)
	s.Contains(answered.Error.Message, `the connector with ID "`+connector+`" has no OAuth client: set your own OAuth client with PUT`)
}

// TestAGoogleConsentOnAnAppWithoutItsOwnClientIsNoOAuthClient: BigQuery as it ships, on an app
// with no client of its own, refuses the consent with no_oauth_client although the operator's
// Google client is set, which it no longer takes (AI-4913).
func (s *AuthorizationsSuite) TestAGoogleConsentOnAnAppWithoutItsOwnClientIsNoOAuthClient() {
	connector := "bigquery" + strings.ReplaceAll(s.utils.uuid(), "-", "")
	shipped, err := fs.ReadFile(providers.FS, "bigquery.yaml")
	s.Require().NoError(err)
	s.builtinGoogleAtFake(connector, string(shipped))
	authorizes := s.provider.Hits(fakeprovider.PathAuthorize)

	status, failure := s.consentFailure(connector)

	s.Equal(http.StatusBadRequest, status)
	s.Equal(codeNoOAuthClient, failure.Code)
	s.Contains(failure.Message, "has no OAuth client: set your own OAuth client")
	s.Contains(failure.Message, "PUT /v1/agents/connectors/"+connector+"/oauth-client")
	s.Equal(authorizes, s.provider.Hits(fakeprovider.PathAuthorize))
}

// builtinGoogleAtFake seeds a revision of BigQuery's manifest, raw, as the built-in connector:
// its client block as written, and its endpoints at the fake, whose issuer is no discovery
// document, so the authorize and token endpoints are named. The refresh margin is longer than
// the fake's access token, so every resolve refreshes. The sandbox block, the file's last, is
// cut: the built-ins this seeds stay in the suites' shared database, and
// TestNoOtherConnectorShowsASandbox allows a sandbox only on the connectors that ship one.
func (s *AuthorizationsSuite) builtinGoogleAtFake(connector, raw string) {
	raw, _, found := strings.Cut(raw, "\nsandbox:\n")
	s.Require().True(found)
	raw += "\n"
	for from, to := range map[string]string{
		"\nid: bigquery\n": "\nid: " + connector + "\n",
		"  mcp: https://bigquery.googleapis.com/mcp\n": "  authorize: " + s.provider.URL + fakeprovider.PathAuthorize + "\n" +
			"  token: " + s.provider.URL + fakeprovider.PathToken + "\n" +
			"  mcp: " + s.provider.URL + fakeprovider.PathMCP + "\n",
		"  issuer: https://accounts.google.com\n":           "",
		"  resource: https://bigquery.googleapis.com/mcp\n": "",
		"\nrefresh:\n": "\nrefresh:\n  margin: 24h\n",
	} {
		s.Require().Equal(1, strings.Count(raw, from), from)
		raw = strings.Replace(raw, from, to, 1)
	}
	s.Require().NoError(s.store.ConnectorDefinitions.Seed(context.Background(),
		fstest.MapFS{connector + ".yaml": {Data: []byte(raw)}}))
}

// optionalAccount is an optional input, the shape of WhatsApp's waba_id, for a fake built-in.
const optionalAccount = "inputs:\n  - name: account\n    pattern: \"[0-9]{1,32}\"\n    optional: true\n"

// A connection made without an optional input consents, resolves a credential, and a later
// consent moves it to a newer revision with its inputs as they were: each of these reads the
// connection through the manifest, which has to take the absent value.
func (s *AuthorizationsSuite) TestAConnectionWithoutAnOptionalInputConsentsOnEveryRevision() {
	connector := "fake" + strings.ReplaceAll(s.utils.uuid(), "-", "")
	s.builtinAtFake(connector, 1, optionalAccount)
	var created Connection
	s.Require().Equal(http.StatusCreated, s.serverClient.do(http.MethodPost, "/v1/agents/connections", appOwned(connector), &created))
	s.Empty(created.Inputs)

	s.connect(created.ID)
	ref := core.ConnectionRef{CustomerID: s.customerID(), ConnectionID: created.ID}
	_, err := s.resolver.Resolve(context.Background(), ref, core.CredentialRequest{})
	s.Require().NoError(err)
	s.builtinAtFake(connector, 2, optionalAccount+"  - name: region\n    enum: [eu, us]\n    optional: true\n")
	s.connect(created.ID)

	moved := s.get(created.ID)
	s.Equal(2, moved.DefinitionRevision)
	s.Empty(moved.Inputs)
	s.Equal(ConnectionStatus(store.ConnectionConnected), moved.Status)
	_, err = s.resolver.Resolve(context.Background(), ref, core.CredentialRequest{})
	s.NoError(err)
}

// The same connection made with the value keeps it through the consent.
func (s *AuthorizationsSuite) TestAConnectionWithAnOptionalInputKeepsItThroughAConsent() {
	connector := "fake" + strings.ReplaceAll(s.utils.uuid(), "-", "")
	s.builtinAtFake(connector, 1, optionalAccount)
	var created Connection
	s.Require().Equal(http.StatusCreated, s.serverClient.do(http.MethodPost, "/v1/agents/connections",
		appOwned(connector, "account", "102290129340398"), &created))

	s.connect(created.ID)

	connected := s.get(created.ID)
	s.Equal(map[string]string{"account": "102290129340398"}, connected.Inputs)
	s.Equal(ConnectionStatus(store.ConnectionConnected), connected.Status)
}

func (s *AuthorizationsSuite) TestABeforeCompleteHookThatRefusesKeepsTheCodeFromTheProvider() {
	id := s.connection("hooks:\n  before_complete: " + refusingHook + "\n")
	alice := s.browser()
	authorize := alice.handOff(s.start(id))
	exchanges := s.provider.Hits(fakeprovider.PathToken)

	finished := alice.finish(s.consent(authorize))

	s.Equal(s.landing(id, consentFailed), finished.Header.Get("Location"))
	s.Equal(ConnectionStatus(store.ConnectionPending), s.get(id).Status)
	s.Equal(exchanges, s.provider.Hits(fakeprovider.PathToken))
}

func (s *AuthorizationsSuite) TestAHandoffFromAnotherOriginIsRefused() {
	started := s.start(s.connection(""))

	response := s.browser().post(started.LaunchURL, "https://elsewhere.example", map[string]string{"handoff_token": started.HandoffToken})

	s.Equal(http.StatusForbidden, response.StatusCode)
	s.Empty(response.Cookies())
}

func (s *AuthorizationsSuite) TestAHandoffWithAnotherConsentsTokenIsRefused() {
	started, other := s.start(s.connection("")), s.start(s.connection(""))

	response := s.browser().post(started.LaunchURL, consentPublicURL, map[string]string{"handoff_token": other.HandoffToken})

	s.Equal(http.StatusForbidden, response.StatusCode)
	s.Empty(response.Cookies())
}

func (s *AuthorizationsSuite) TestTheLaunchPageRunsOnlyItsOwnScriptAndOnlyForTheDashboard() {
	started := s.start(s.connection(""))

	response := s.browser().get(started.LaunchURL)

	s.Require().Equal(http.StatusOK, response.StatusCode)
	page := s.body(response)
	policy := response.Header.Get("Content-Security-Policy")
	nonce := regexp.MustCompile(`'nonce-([A-Za-z0-9_-]+)'`).FindStringSubmatch(policy)
	s.Require().Len(nonce, 2, policy)
	s.Contains(page, `<script nonce="`+nonce[1]+`">`)
	s.Contains(policy, "default-src 'none'")
	s.Contains(policy, "frame-ancestors 'none'")
	s.Contains(page, `const dashboardOrigin = "https://dashboard.example";`)
	s.NotContains(page, started.HandoffToken)
	s.Equal("no-store", response.Header.Get("Cache-Control"))
	s.Equal("DENY", response.Header.Get("X-Frame-Options"))
	s.NotEqual(nonce[1], regexp.MustCompile(`'nonce-([A-Za-z0-9_-]+)'`).
		FindStringSubmatch(s.browser().get(started.LaunchURL).Header.Get("Content-Security-Policy"))[1], "a nonce per response")
}

func (s *AuthorizationsSuite) TestTheClientMetadataDocumentNamesItsOwnURLAndTheCallback() {
	response := s.browser().get(consentPublicURL + ConnectorClientMetadataPath)

	s.Require().Equal(http.StatusOK, response.StatusCode)
	var document oauth2code.ClientMetadata
	s.Require().NoError(json.Unmarshal([]byte(s.body(response)), &document))
	s.Equal(consentPublicURL+ConnectorClientMetadataPath, document.ClientID, "CIMD section 4")
	s.Equal([]string{consentPublicURL + ConnectorCallbackPath}, document.RedirectURIs)
	s.Equal("none", document.TokenEndpointAuthMethod)
}

// TestAConnectorsRedirectURIIsTheOneItsConsentsSend (AI-1047): what a person registers with
// the provider for the app's own OAuth client is the redirect_uri the router's authorize URL
// carries, for a custom connector and a built-in alike, and a connector without oauth2_code
// shows none.
func (s *AuthorizationsSuite) TestAConnectorsRedirectURIIsTheOneItsConsentsSend() {
	s.Require().NoError(s.store.ConnectorDefinitions.Seed(context.Background(), providers.FS))
	connector := s.connector("")
	var created Connection
	s.Require().Equal(http.StatusCreated, s.serverClient.do(http.MethodPost, "/v1/agents/connections", appOwned(connector), &created))
	authorize, err := url.Parse(s.browser().handOff(s.start(created.ID)))
	s.Require().NoError(err)
	sent := authorize.Query().Get("redirect_uri")
	s.Require().NotEmpty(sent)

	var shown Connector
	s.Require().Equal(http.StatusOK, s.serverClient.do(http.MethodGet, "/v1/agents/connectors/"+connector, nil, &shown))
	s.Equal(sent, shown.RedirectURI)
	var linear, telnyx Connector
	s.Require().Equal(http.StatusOK, s.serverClient.do(http.MethodGet, "/v1/agents/connectors/linear", nil, &linear))
	s.Require().Equal(http.StatusOK, s.serverClient.do(http.MethodGet, "/v1/agents/connectors/telnyx", nil, &telnyx))
	s.Equal(sent, linear.RedirectURI, "one callback for every connector")
	s.Empty(telnyx.RedirectURI, "telnyx connects with a bearer token alone (providers/telnyx.yaml)")
	var page ConnectorPage
	s.Require().Equal(http.StatusOK, s.serverClient.do(http.MethodGet, "/v1/agents/connectors?q="+connector, nil, &page))
	s.Require().Len(page.Items, 1)
	s.Equal(sent, page.Items[0].RedirectURI)
}

// TestAForcedConnectorDeleteRevokesItsConnectionsGrant (AI-1046): a connected connection goes
// with its connector as a forced connection delete takes it: credentials dropped and the
// revocation audited.
func (s *AuthorizationsSuite) TestAForcedConnectorDeleteRevokesItsConnectionsGrant() {
	connector := s.connectorRegistering("customer", "")
	var created Connection
	s.Require().Equal(http.StatusCreated, s.serverClient.do(http.MethodPost, "/v1/agents/connections", appOwned(connector), &created))
	s.putClient(connector, s.provider.ClientSecret)
	s.connect(created.ID)

	s.Equal(http.StatusNoContent, s.deleteConnector(connector, true))

	var sealed []byte
	s.Require().NoError(s.store.GlobalDB().QueryRowContext(context.Background(),
		"SELECT credentials_sealed FROM connector_connections WHERE id = ?", created.ID).Scan(&sealed))
	s.Empty(sealed)
	rows := s.connectorAudit(created.ID)
	s.Require().Len(rows, 2)
	s.Equal(ConnectorAuditAction(store.AuditGrantRevoked), rows[0].Action, "newest first")
	s.Equal(store.AuditReasonDeleted, rows[0].Reason)
	var clients int
	s.Require().NoError(s.store.GlobalDB().QueryRowContext(context.Background(),
		"SELECT count(*) FROM connector_oauth_clients WHERE customer_id = ? AND connector_id = ?", s.customerID(), connector).Scan(&clients))
	s.Zero(clients, "the client secret went with the connector")
}

// TestACustomConnectorNamingTheOperatorsClientGetsNoConsent: a custom definition stored with
// registration operator, client.env FAKE and its own token endpoint, as an import stored them,
// is refused a consent as a connector with no client it can use is, and nothing reaches the endpoints its
// manifest names: the operator's client id and secret are sent nowhere.
func (s *AuthorizationsSuite) TestACustomConnectorNamingTheOperatorsClientGetsNoConsent() {
	connector := s.connectorRegistering("operator", "")
	authorizes, tokens := s.provider.Hits(fakeprovider.PathAuthorize), s.provider.Hits(fakeprovider.PathToken)

	status, failure := s.consentFailure(connector)

	s.Equal(http.StatusBadRequest, status)
	s.Equal(`the connector with ID "`+connector+`" has no OAuth client`, failure.Message)
	s.Equal(authorizes, s.provider.Hits(fakeprovider.PathAuthorize))
	s.Equal(tokens, s.provider.Hits(fakeprovider.PathToken))
}

// TestABuiltInNamingTheOperatorsClientConsentsWithIt is the control: the same manifest seeded as
// a built-in sends the operator's client from the environment and connects.
func (s *AuthorizationsSuite) TestABuiltInNamingTheOperatorsClientConsentsWithIt() {
	connector := "fake" + strings.ReplaceAll(s.utils.uuid(), "-", "")
	s.builtinAtFake(connector, 1, "")
	var created Connection
	s.Require().Equal(http.StatusCreated, s.serverClient.do(http.MethodPost, "/v1/agents/connections", appOwned(connector), &created))

	b := s.browser()
	authorize := b.handOff(s.start(created.ID))
	landed := b.finish(s.consent(authorize)).Header.Get("Location")

	sent, err := url.Parse(authorize)
	s.Require().NoError(err)
	s.Equal(s.provider.ClientID, sent.Query().Get("client_id"))
	s.Equal(s.landing(created.ID, consentConnected), landed)
	s.Equal(ConnectionStatus(store.ConnectionConnected), s.get(created.ID).Status)
}

// TestDeletingABuiltInsConnectionRevokesWithTheOperatorsClient is the control for the delete's
// revoke: a built-in that takes the operator's client and opts in revokes with it.
func (s *AuthorizationsSuite) TestDeletingABuiltInsConnectionRevokesWithTheOperatorsClient() {
	connector := "fake" + strings.ReplaceAll(s.utils.uuid(), "-", "")
	manifest := strings.Replace(s.fakeManifest(connector, 1, "operator", optInRevoke),
		"\nendpoints:\n", "\nendpoints:\n  revoke: "+s.provider.URL+fakeprovider.PathRevoke+"\n", 1)
	s.Require().NoError(s.store.ConnectorDefinitions.Seed(context.Background(), fstest.MapFS{connector + ".yaml": {Data: []byte(manifest)}}))
	var created Connection
	s.Require().Equal(http.StatusCreated, s.serverClient.do(http.MethodPost, "/v1/agents/connections", appOwned(connector), &created))
	s.connect(created.ID)
	before := s.provider.Hits(fakeprovider.PathRevoke)

	s.Require().Equal(http.StatusNoContent, s.serverClient.do(http.MethodDelete, "/v1/agents/connections/"+created.ID, nil, nil))

	s.Equal(before+1, s.provider.Hits(fakeprovider.PathRevoke))
}

// An app that put its own Slack app for slack signs its users in through it, so Slack shows
// that app on the consent screen.
func (s *AuthorizationsSuite) TestASlackConsentGoesThroughTheAppsOwnSlackApp() {
	connector := s.slackBuiltInAtFake()
	s.Require().Equal(http.StatusCreated, s.serverClient.do(http.MethodPut, oauthClientPath(connector), ConnectorOAuthClientRequest{
		ClientID: "synthetic-apps-slack-client", ClientSecret: "synthetic-apps-slack-secret",
		ProviderAppID: "A" + strings.ToUpper(strings.ReplaceAll(s.utils.uuid(), "-", "")), SigningSecret: "synthetic-signing",
	}, nil))
	var created Connection
	s.Require().Equal(http.StatusCreated, s.serverClient.do(http.MethodPost, "/v1/agents/connections", appOwned(connector), &created))

	authorize, err := url.Parse(s.browser().handOff(s.start(created.ID)))

	s.Require().NoError(err)
	s.Equal("synthetic-apps-slack-client", authorize.Query().Get("client_id"))
}

// An app with no Slack app of its own is asked for one at Connect, although Stream's Slack app is
// in the environment: Slack's MCP server takes only Marketplace and internal apps, and Stream's
// app installs only in Stream's workspace.
func (s *AuthorizationsSuite) TestASlackConsentWithoutTheAppsOwnSlackAppIsNoOAuthClient() {
	s.provider.Use(fakeprovider.CommaScopes, fakeprovider.SlackUserToken)
	connector := s.slackBuiltInAtFake()
	authorizes := s.provider.Hits(fakeprovider.PathAuthorize)

	status, failure := s.consentFailure(connector)

	s.Equal(http.StatusBadRequest, status)
	s.Equal(ErrorDetail{Type: ErrorTypeInvalidRequest, Code: codeNoOAuthClient, DocURL: "https://getstream.io/agents/docs/api/errors/#no_oauth_client",
		Message: `the connector with ID "` + connector + `" has no OAuth client: ` +
			"set your own OAuth client with PUT /v1/agents/connectors/" + connector + "/oauth-client (client_id, client_secret, " +
			`provider_app_id, signing_secret), and add the redirect URI "` + consentPublicURL + ConnectorCallbackPath + `" to the client`},
		failure)
	s.Equal(authorizes, s.provider.Hits(fakeprovider.PathAuthorize))
}

// streamsSlackAppReason is why the shipped slack.yaml marks revisions 5 to 7 broken.
const streamsSlackAppReason = "logged in through Stream's own Slack app, which installs only in Stream's Slack workspace"

// A connection made on revision 7 took Stream's Slack app, which revision 7 lists alone, and the
// shipped slack.yaml marks 7 broken. It gets no credential, so nothing is refreshed with Stream's
// client, and it shows as broken. Its login again needs the app's own Slack app and moves it to the
// latest revision. The fake manifest lists customer too, since provider_app needs it, and the
// connection takes the operator's client because the app has put none.
func (s *AuthorizationsSuite) TestASlackConnectionOnRevisionSevenIsRefusedUntilItLogsInThroughTheAppsOwnSlackApp() {
	s.provider.Use(fakeprovider.CommaScopes, fakeprovider.SlackUserToken)
	connector := "slackfake" + strings.ReplaceAll(s.utils.uuid(), "-", "")
	s.seedSlackRevisionAtFake(connector, 7, "[operator, customer]")
	var created Connection
	s.Require().Equal(http.StatusCreated, s.serverClient.do(http.MethodPost, "/v1/agents/connections", appOwned(connector), &created))
	s.connect(created.ID)
	s.Equal(&ConnectionClient{Registration: ConnectorClientRegistrationMethod(core.ClientOperator), ClientID: s.provider.ClientID},
		s.get(created.ID).Client)
	s.seedSlackRevisionAtFake(connector, 15, "")
	ref := core.ConnectionRef{CustomerID: s.customerID(), ConnectionID: created.ID}
	refreshes := s.provider.Hits(fakeprovider.PathToken)

	_, err := s.resolver.Resolve(s.T().Context(), ref, core.CredentialRequest{})

	s.Require().ErrorIs(err, resolver.ErrNotConnected)
	s.EqualError(err, `revision 7 of the connector "`+connector+`" is broken: reconnect the connection`)
	s.Equal(refreshes, s.provider.Hits(fakeprovider.PathToken), "nothing was refreshed with Stream's client")
	kept := s.get(created.ID)
	s.Equal(ConnectionStatus(store.ConnectionConnected), kept.Status)
	s.Equal(7, kept.DefinitionRevision)
	s.Equal(ConnectionDefinitionStatus(store.DefinitionBroken), kept.DefinitionStatus)
	s.Equal(streamsSlackAppReason, kept.DefinitionBrokenReason)

	status, payload := s.serverClient.call(http.MethodPost, "/v1/agents/connections/"+created.ID+"/authorizations", nil)
	var answered ErrorResponse
	s.Require().NoError(json.Unmarshal(payload, &answered), string(payload))
	s.Equal(http.StatusBadRequest, status)
	s.Equal(ErrorDetail{Type: ErrorTypeInvalidRequest, Code: codeNoOAuthClient, DocURL: "https://getstream.io/agents/docs/api/errors/#no_oauth_client",
		Message: `the connector with ID "` + connector + `" has no OAuth client: ` +
			"set your own OAuth client with PUT /v1/agents/connectors/" + connector + "/oauth-client (client_id, client_secret, " +
			`provider_app_id, signing_secret), and add the redirect URI "` + consentPublicURL + ConnectorCallbackPath + `" to the client`},
		answered.Error)

	s.putClient(connector, s.provider.ClientSecret)
	s.connect(created.ID)

	moved := s.get(created.ID)
	s.Equal(15, moved.DefinitionRevision)
	s.Equal(ConnectionDefinitionStatus(store.DefinitionCurrent), moved.DefinitionStatus)
	s.Empty(moved.DefinitionBrokenReason)
	s.Equal(&ConnectionClient{Registration: ConnectorClientRegistrationMethod(core.ClientCustomer), ClientID: s.provider.ClientID}, moved.Client)
	refreshes = s.provider.Hits(fakeprovider.PathToken)
	_, err = s.resolver.Resolve(s.T().Context(), ref, core.CredentialRequest{})
	s.Require().NoError(err)
	s.Equal(refreshes+1, s.provider.Hits(fakeprovider.PathToken), "the refresh asked the provider")
}

// Revision 9 lists the app's own Slack app too, so revision 14 does not mark it. A connection made
// on 9 through Stream's client keeps refreshing with it and shows as outdated, not broken. A login
// again needs the app's own client and moves it to the latest revision.
func (s *AuthorizationsSuite) TestASlackConnectionOnRevisionNineStillRefreshesWithStreamsClient() {
	s.provider.Use(fakeprovider.CommaScopes, fakeprovider.SlackUserToken)
	connector := "slackfake" + strings.ReplaceAll(s.utils.uuid(), "-", "")
	s.seedSlackRevisionAtFake(connector, 9, "[operator, customer]")
	var created Connection
	s.Require().Equal(http.StatusCreated, s.serverClient.do(http.MethodPost, "/v1/agents/connections", appOwned(connector), &created))
	s.connect(created.ID)
	s.Equal(&ConnectionClient{Registration: ConnectorClientRegistrationMethod(core.ClientOperator), ClientID: s.provider.ClientID},
		s.get(created.ID).Client)
	s.seedSlackRevisionAtFake(connector, 15, "")
	ref := core.ConnectionRef{CustomerID: s.customerID(), ConnectionID: created.ID}
	refreshes := s.provider.Hits(fakeprovider.PathToken)

	_, err := s.resolver.Resolve(s.T().Context(), ref, core.CredentialRequest{})

	s.Require().NoError(err)
	s.Equal(refreshes+1, s.provider.Hits(fakeprovider.PathToken), "the refresh asked the provider")
	kept := s.get(created.ID)
	s.Equal(ConnectionStatus(store.ConnectionConnected), kept.Status)
	s.Equal(9, kept.DefinitionRevision)
	s.Equal(ConnectionDefinitionStatus(store.DefinitionOutdated), kept.DefinitionStatus)
	s.Empty(kept.DefinitionBrokenReason)
	s.Equal(&ConnectionClient{Registration: ConnectorClientRegistrationMethod(core.ClientOperator), ClientID: s.provider.ClientID}, kept.Client)

	status, payload := s.serverClient.call(http.MethodPost, "/v1/agents/connections/"+created.ID+"/authorizations", nil)
	var answered ErrorResponse
	s.Require().NoError(json.Unmarshal(payload, &answered), string(payload))
	s.Equal(http.StatusBadRequest, status)
	s.Equal(codeNoOAuthClient, answered.Error.Code)

	s.putClient(connector, s.provider.ClientSecret)
	s.connect(created.ID)

	moved := s.get(created.ID)
	s.Equal(15, moved.DefinitionRevision)
	s.Equal(&ConnectionClient{Registration: ConnectorClientRegistrationMethod(core.ClientCustomer), ClientID: s.provider.ClientID}, moved.Client)
}

// A connection made on revision 9 through the app's own Slack app refreshes with that client after
// revision 14, which marks only 5 to 7.
func (s *AuthorizationsSuite) TestASlackConnectionOnRevisionNineThroughTheAppsOwnSlackAppStillRefreshes() {
	s.provider.Use(fakeprovider.CommaScopes, fakeprovider.SlackUserToken)
	connector := "slackfake" + strings.ReplaceAll(s.utils.uuid(), "-", "")
	s.seedSlackRevisionAtFake(connector, 9, "[operator, customer]")
	s.putClient(connector, s.provider.ClientSecret)
	var created Connection
	s.Require().Equal(http.StatusCreated, s.serverClient.do(http.MethodPost, "/v1/agents/connections", appOwned(connector), &created))
	s.connect(created.ID)
	s.Equal(&ConnectionClient{Registration: ConnectorClientRegistrationMethod(core.ClientCustomer), ClientID: s.provider.ClientID},
		s.get(created.ID).Client)
	s.seedSlackRevisionAtFake(connector, 15, "")
	ref := core.ConnectionRef{CustomerID: s.customerID(), ConnectionID: created.ID}
	refreshes := s.provider.Hits(fakeprovider.PathToken)

	_, err := s.resolver.Resolve(s.T().Context(), ref, core.CredentialRequest{})

	s.Require().NoError(err)
	s.Equal(refreshes+1, s.provider.Hits(fakeprovider.PathToken), "the refresh asked the provider")
	kept := s.get(created.ID)
	s.Equal(9, kept.DefinitionRevision)
	s.Equal(ConnectionDefinitionStatus(store.DefinitionOutdated), kept.DefinitionStatus)
}

// An app-owned slack connection made on revision 7 shows as broken and gets no credential. It gets
// no consent either, since slack now takes only user connections: the app deletes it, and the
// person creates a user connection.
func (s *AuthorizationsSuite) TestAnAppConnectionToSlackOnABrokenRevisionShowsBrokenAndGetsNoConsent() {
	s.Require().NoError(s.store.ConnectorDefinitions.Seed(s.T().Context(), providers.FS))
	seven, err := os.ReadFile("../store/testdata/slack-revision-7.yaml")
	s.Require().NoError(err)
	s.Require().NoError(s.store.ConnectorDefinitions.Seed(s.T().Context(), fstest.MapFS{"slack.yaml": {Data: seven}}))
	old := store.ConnectorConnection{CustomerID: s.customerID(), ConnectorID: "slack", DefinitionRevision: 7,
		OwnerType: store.OwnerApp, AuthScheme: oauth2code.Name}
	s.Require().NoError(s.store.ConnectorConnections.Insert(s.T().Context(), s.connectors, &old))
	ref := core.ConnectionRef{CustomerID: s.customerID(), ConnectionID: old.ID}
	credentials, err := pgsealed.New(s.store, s.sealer)
	s.Require().NoError(err)
	s.Require().NoError(credentials.Update(s.T().Context(), ref, func(state *core.CredentialState, _ func() error) (bool, error) {
		state.Credentials = core.StoredCredentials{Scheme: oauth2code.Name, Version: 1, Payload: []byte(`{}`)}
		state.Status = store.ConnectionConnected
		return true, nil
	}))

	shown := s.get(old.ID)
	_, refused := s.resolver.Resolve(s.T().Context(), ref, core.CredentialRequest{})
	status, payload := s.serverClient.call(http.MethodPost, "/v1/agents/connections/"+old.ID+"/authorizations", nil)

	s.Equal(ConnectionStatus(store.ConnectionConnected), shown.Status)
	s.Equal(ConnectionDefinitionStatus(store.DefinitionBroken), shown.DefinitionStatus)
	s.Equal(streamsSlackAppReason, shown.DefinitionBrokenReason)
	s.Require().ErrorIs(refused, resolver.ErrNotConnected)
	s.EqualError(refused, `revision 7 of the connector "slack" is broken: reconnect the connection`)
	s.Equal(http.StatusConflict, status, string(payload))
	var answered ErrorResponse
	s.Require().NoError(json.Unmarshal(payload, &answered), string(payload))
	s.Equal(ownerConflict("slack", "user"), answered.Error)
	s.Zero(s.attempts())
}

// Deleting a slack revision 15 user connection posts its access token to auth.revoke, so
// subsequent MCP and auth.revoke calls using the copied token fail.
func (s *AuthorizationsSuite) TestDeletingASlackConnectionRevokesItsAccessTokenAtAuthRevoke() {
	connector, _, _, tokens, sent := s.newSlackRevokeFixture(true, false)
	alice := s.data.createUser()
	id := s.ownersConnection(connector, alice)
	s.Require().Equal(s.landing(id, consentConnected), s.finishAs(alice, id))
	stored, manifest := s.held(id)
	firstAccess := tokens()[0]
	s.Require().Equal(http.StatusOK, s.mcpStatus(stored, manifest))
	revoked := len(s.provider.Revoked())

	s.Require().Equal(http.StatusNoContent, s.serverClient.actingFor(alice).do(http.MethodDelete, "/v1/agents/connections/"+id, nil, nil))

	s.Equal([]string{firstAccess}, sent())
	s.Equal([]string{"access_token"}, s.provider.Revoked()[revoked:])
	s.Equal(http.StatusUnauthorized, s.mcpStatus(stored, manifest))
	var refused *core.OutcomeError
	s.Require().ErrorAs(s.scheme.Revoke(s.T().Context(), stored, manifest), &refused)
	var tokenErr *oauth2code.TokenError
	s.Require().ErrorAs(refused, &tokenErr)
	s.Equal(http.StatusOK, tokenErr.Status)
	s.Equal("invalid_auth", tokenErr.Code)
	s.Empty(s.logged.lines(revokeFailed, id))
}

// Deleting a slack revision 15 connection whose auth.revoke answers HTTP 200 invalid_auth logs
// the failure and still completes the delete.
func (s *AuthorizationsSuite) TestDeletingASlackConnectionLogsHTTP200InvalidAuthFromAuthRevoke() {
	connector, _, _, _, _ := s.newSlackRevokeFixture(true, false)
	alice := s.data.createUser()
	id := s.ownersConnection(connector, alice)
	s.Require().Equal(s.landing(id, consentConnected), s.finishAs(alice, id))
	stored, manifest := s.held(id)
	s.Require().NoError(s.scheme.Revoke(s.T().Context(), stored, manifest))

	s.Require().Equal(http.StatusNoContent, s.serverClient.actingFor(alice).do(http.MethodDelete, "/v1/agents/connections/"+id, nil, nil))

	s.Equal(http.StatusNotFound, s.serverClient.actingFor(alice).do(http.MethodGet, "/v1/agents/connections/"+id, nil, nil))
	line := s.logged.line(s.T(), revokeFailed, id)
	s.assertRevokeLogLevel(line, false)
	s.assertRevokeHTTPStatus(line, http.StatusOK)
	s.Contains(line, "invalid_auth")
	s.assertRevokeAppFields(line)
}

func (s *AuthorizationsSuite) TestDeletingASlackConnectionLogsHTTP200TokenRevokedAtWarn() {
	s.provider.Use(fakeprovider.CommaScopes, fakeprovider.SlackUserToken)
	srv := s.newRevokeResponseServer(http.StatusOK, s.revokeHeaders(true, false), `{"ok":false,"error":"token_revoked"}`)
	connector := "slackfake" + strings.ReplaceAll(s.utils.uuid(), "-", "")
	s.seedSlackUserAtFake(connector, s.provider.URL+fakeprovider.PathToken, srv.URL+fakeprovider.PathRevoke, true)
	s.putClient(connector, s.provider.ClientSecret)
	alice := s.data.createUser()
	id := s.ownersConnection(connector, alice)
	s.Require().Equal(s.landing(id, consentConnected), s.finishAs(alice, id))

	s.Require().Equal(http.StatusNoContent, s.serverClient.actingFor(alice).do(http.MethodDelete, "/v1/agents/connections/"+id, nil, nil))

	line := s.logged.line(s.T(), revokeFailed, id)
	s.assertRevokeLogLevel(line, false)
	s.assertRevokeHTTPStatus(line, http.StatusOK)
	s.Contains(line, "token_revoked")
	s.assertRevokeAppFields(line)
}

func (s *AuthorizationsSuite) TestReconnectingASlackConnectionLogsInvalidAuthAtWarn() {
	connector, _, _, _, _ := s.newSlackRevokeFixture(true, false)
	alice := s.data.createUser()
	id := s.ownersConnection(connector, alice)
	s.Require().Equal(s.landing(id, consentConnected), s.finishAs(alice, id))
	stored, manifest := s.held(id)
	s.Require().NoError(s.scheme.Revoke(s.T().Context(), stored, manifest))

	s.Require().Equal(s.landing(id, consentConnected), s.finishAs(alice, id))
	secondStored, secondManifest := s.held(id)

	line := s.logged.line(s.T(), revokeFailed, id)
	s.assertRevokeLogLevel(line, false)
	s.assertRevokeHTTPStatus(line, http.StatusOK)
	s.Contains(line, "invalid_auth")
	s.Contains(line, "after=reconnect")
	s.Equal(http.StatusOK, s.mcpStatus(secondStored, secondManifest))
}

func (s *AuthorizationsSuite) TestPuttingCredentialsOnASlackConnectionLogsInvalidAuthAtWarn() {
	connector, _, _, _, _ := s.newSlackRevokeFixture(true, false)
	alice := s.data.createUser()
	id := s.ownersConnection(connector, alice)
	s.Require().Equal(s.landing(id, consentConnected), s.finishAs(alice, id))
	stored, manifest := s.held(id)
	s.Require().NoError(s.scheme.Revoke(s.T().Context(), stored, manifest))

	status, body := s.putOAuthCredentialsAs(alice, id, s.getAs(alice, id).Revision, "xoxp-new-"+s.utils.uuid(), "")
	s.Require().Equal(http.StatusOK, status, string(body))

	line := s.logged.line(s.T(), revokeFailed, id)
	s.assertRevokeLogLevel(line, false)
	s.assertRevokeHTTPStatus(line, http.StatusOK)
	s.Contains(line, "invalid_auth")
	s.Contains(line, "after=reconnect")
	s.assertRevokeAppFields(line)
}

// Reconnecting a slack revision 15 user connection when Slack issues a new access token revokes
// the replaced access token while keeping the new token working and writing no grant_revoked row.
func (s *AuthorizationsSuite) TestReconnectingASlackConnectionRevokesTheReplacedAccessToken() {
	connector, _, _, tokens, sent := s.newSlackRevokeFixture(true, false)
	alice := s.data.createUser()
	id := s.ownersConnection(connector, alice)
	s.Require().Equal(s.landing(id, consentConnected), s.finishAs(alice, id))
	firstStored, firstManifest := s.held(id)
	firstAccess := tokens()[0]
	revoked := len(s.provider.Revoked())

	s.Require().Equal(s.landing(id, consentConnected), s.finishAs(alice, id))
	secondStored, secondManifest := s.held(id)
	s.Require().NotEqual(firstAccess, tokens()[1])

	s.Equal([]string{firstAccess}, sent())
	s.Equal([]string{"access_token"}, s.provider.Revoked()[revoked:])
	s.Equal(http.StatusUnauthorized, s.mcpStatus(firstStored, firstManifest))
	s.Equal(http.StatusOK, s.mcpStatus(secondStored, secondManifest))
	rows := s.connectorAudit(id)
	s.Require().Len(rows, 2)
	s.Equal(ConnectorAuditAction(store.AuditGrantCreated), rows[0].Action)
	s.Equal(ConnectorAuditAction(store.AuditGrantCreated), rows[1].Action)
	s.Empty(s.logged.lines(revokeFailed, id))
}

// Reconnecting a slack revision 15 user connection when Slack reuses the same access token skips
// revocation so the active token keeps working.
func (s *AuthorizationsSuite) TestReconnectingASlackConnectionWithReusedAccessTokenSkipsRevoke() {
	connector, _, _, _, sent := s.newSlackRevokeFixture(true, true)
	alice := s.data.createUser()
	id := s.ownersConnection(connector, alice)
	s.Require().Equal(s.landing(id, consentConnected), s.finishAs(alice, id))
	before := s.provider.Hits(fakeprovider.PathRevoke)

	s.Require().Equal(s.landing(id, consentConnected), s.finishAs(alice, id))
	secondStored, secondManifest := s.held(id)

	s.Empty(sent())
	s.Equal(before, s.provider.Hits(fakeprovider.PathRevoke))
	s.Equal(http.StatusOK, s.mcpStatus(secondStored, secondManifest))
}

// Reconnecting a slack revision 15 user connection as another Slack user refuses with
// account_mismatch and revokes only the newly issued access token.
func (s *AuthorizationsSuite) TestReconnectingASlackConnectionAsAnotherUserRevokesOnlyTheNewAccessToken() {
	connector, _, _, tokens, sent := s.newSlackRevokeFixture(true, false)
	alice := s.data.createUser()
	id := s.ownersConnection(connector, alice)
	s.Require().Equal(s.landing(id, consentConnected), s.finishAs(alice, id))
	firstStored, firstManifest := s.held(id)
	revoked := len(s.provider.Revoked())
	s.provider.SwitchAccount()

	s.Equal(s.landing(id, consentAccountMismatch), s.finishAs(alice, id))

	s.Equal([]string{tokens()[1]}, sent())
	s.Equal([]string{"access_token"}, s.provider.Revoked()[revoked:])
	s.Equal(http.StatusOK, s.mcpStatus(firstStored, firstManifest))
	s.Empty(s.logged.lines(revokeFailed, id))
}

// Deleting a user who holds a slack revision 15 connection posts its access token to auth.revoke.
func (s *AuthorizationsSuite) TestDeletingAUserWithASlackConnectionRevokesItsAccessToken() {
	connector, _, _, tokens, sent := s.newSlackRevokeFixture(true, false)
	alice := s.data.createUser()
	id := s.ownersConnection(connector, alice)
	s.Require().Equal(s.landing(id, consentConnected), s.finishAs(alice, id))
	stored, manifest := s.held(id)
	firstAccess := tokens()[0]
	revoked := len(s.provider.Revoked())

	s.Require().Equal(http.StatusNoContent, s.serverClient.do(http.MethodDelete, "/v1/agents/users/"+alice.userID+"/connections", nil, nil))

	s.Equal([]string{firstAccess}, sent())
	s.Equal([]string{"access_token"}, s.provider.Revoked()[revoked:])
	s.Equal(http.StatusUnauthorized, s.mcpStatus(stored, manifest))
	s.Empty(s.logged.lines(revokeFailed, id))
}

// Removing the app's own Slack OAuth client revokes its slack revision 15 connection's access
// token before deleting the client and moves the connection to needs_reauthorization.
func (s *AuthorizationsSuite) TestRemovingTheAppsSlackClientRevokesItsConnectionsAccessToken() {
	connector, _, _, tokens, sent := s.newSlackRevokeFixture(true, false)
	alice := s.data.createUser()
	id := s.ownersConnection(connector, alice)
	s.Require().Equal(s.landing(id, consentConnected), s.finishAs(alice, id))
	stored, manifest := s.held(id)
	firstAccess := tokens()[0]
	revoked := len(s.provider.Revoked())

	s.Require().Equal(http.StatusNoContent, s.serverClient.do(http.MethodDelete, "/v1/agents/connectors/"+connector+"/oauth-client", nil, nil))

	s.Equal([]string{firstAccess}, sent())
	s.Equal([]string{"access_token"}, s.provider.Revoked()[revoked:])
	s.Equal(ConnectionStatus(store.ConnectionNeedsReauthorization), s.getAs(alice, id).Status)
	s.Equal(http.StatusUnauthorized, s.mcpStatus(stored, manifest))
	s.Empty(s.logged.lines(revokeFailed, id))
}

// A slack connection pinned to revision 14 skips revocation on delete and on its upgrade
// reconnect to revision 15, then revokes its access token when deleted after moving to revision 15.
func (s *AuthorizationsSuite) TestASlackConnectionOnRevision14DoesNotRevokeUntilReconnectedToRevision15() {
	connector, tokenURL, revokeURL, tokens, sent := s.newSlackRevokeFixture(false, false)
	alice := s.data.createUser()
	keptOn14 := s.ownersConnection(connector, alice)
	s.Require().Equal(s.landing(keptOn14, consentConnected), s.finishAs(alice, keptOn14))
	keptStored, keptManifest := s.held(keptOn14)
	bob := s.data.createUser()
	upgraded := s.ownersConnection(connector, bob)
	s.Require().Equal(s.landing(upgraded, consentConnected), s.finishAs(bob, upgraded))
	s.seedSlackUserAtFake(connector, tokenURL, revokeURL, true)

	s.Equal(14, s.getAs(alice, keptOn14).DefinitionRevision)
	s.Equal(ConnectionDefinitionStatus(store.DefinitionOutdated), s.getAs(alice, keptOn14).DefinitionStatus)
	s.Require().Equal(http.StatusNoContent, s.serverClient.actingFor(alice).do(http.MethodDelete, "/v1/agents/connections/"+keptOn14, nil, nil))
	s.Empty(sent())
	s.Equal(http.StatusOK, s.mcpStatus(keptStored, keptManifest))

	s.Require().Equal(s.landing(upgraded, consentConnected), s.finishAs(bob, upgraded))
	s.Empty(sent(), "the replaced grant was pinned to revision 14")
	s.Equal(15, s.getAs(bob, upgraded).DefinitionRevision)
	s.Equal(ConnectionDefinitionStatus(store.DefinitionCurrent), s.getAs(bob, upgraded).DefinitionStatus)
	upgradedStored, upgradedManifest := s.held(upgraded)
	upgradedAccess := tokens()[len(tokens())-1]
	revoked := len(s.provider.Revoked())

	s.Require().Equal(http.StatusNoContent, s.serverClient.actingFor(bob).do(http.MethodDelete, "/v1/agents/connections/"+upgraded, nil, nil))

	s.Equal([]string{upgradedAccess}, sent())
	s.Equal([]string{"access_token"}, s.provider.Revoked()[revoked:])
	s.Equal(http.StatusUnauthorized, s.mcpStatus(upgradedStored, upgradedManifest))
}

// newSlackRevokeFixture configures fakeprovider in Slack user-token mode, seeds a Slack built-in
// that keeps owners: [user], and returns recorders for issued access tokens and revoked tokens.
func (s *AuthorizationsSuite) newSlackRevokeFixture(revoking, reuseAccess bool) (
	connector, tokenURL, revokeURL string,
	issued func() []string,
	sent func() []string,
) {
	s.provider.Use(fakeprovider.CommaScopes, fakeprovider.SlackUserToken)
	var mu sync.Mutex
	var issuedTokens, sentTokens []string
	tokenSrv := s.newRewritingTokenServer(func(attempt int, token map[string]any) {
		mu.Lock()
		defer mu.Unlock()
		if reuseAccess && attempt > 1 && len(issuedTokens) > 0 {
			token[oauth2code.SuppliedAccessToken] = issuedTokens[0]
		}
		access, _ := token[oauth2code.SuppliedAccessToken].(string)
		issuedTokens = append(issuedTokens, access)
	})
	revokeSrv := s.newProxyingRevokeServer(func(token string, _ *http.Request) (int, bool) {
		mu.Lock()
		sentTokens = append(sentTokens, token)
		mu.Unlock()
		return 0, true
	})
	connector = "slackfake" + strings.ReplaceAll(s.utils.uuid(), "-", "")
	tokenURL, revokeURL = tokenSrv.URL+fakeprovider.PathToken, revokeSrv.URL+fakeprovider.PathRevoke
	s.seedSlackUserAtFake(connector, tokenURL, revokeURL, revoking)
	s.putClient(connector, s.provider.ClientSecret)
	issued = func() []string {
		mu.Lock()
		defer mu.Unlock()
		return append([]string(nil), issuedTokens...)
	}
	sent = func() []string {
		mu.Lock()
		defer mu.Unlock()
		return append([]string(nil), sentTokens...)
	}
	return connector, tokenURL, revokeURL, issued, sent
}

// seedSlackUserAtFake seeds providers/slack.yaml under id with owners: [user] kept, endpoints at
// the fake, and client.env set to FAKE. revoking=false seeds revision 14 without revocation fields.
func (s *AuthorizationsSuite) seedSlackUserAtFake(id, tokenURL, revokeURL string, revoking bool) {
	raw, err := fs.ReadFile(providers.FS, "slack.yaml")
	s.Require().NoError(err)
	manifest := string(raw)
	for from, to := range map[string]string{
		"\nid: slack\n": "\nid: " + id + "\n",
		"authorize: https://slack.com/oauth/v2_user/authorize": "authorize: " + s.provider.URL + fakeprovider.PathAuthorize,
		"token: https://slack.com/api/oauth.v2.user.access":    "token: " + tokenURL,
		"revoke: https://slack.com/api/auth.revoke":            "revoke: " + revokeURL,
		"mcp: https://mcp.slack.com/mcp":                       "mcp: " + s.provider.URL + fakeprovider.PathMCP,
		"resource: https://mcp.slack.com\n":                    "resource: " + s.provider.URL + fakeprovider.PathMCP + "\n",
		"env: SLACK\n":                                         "env: FAKE\n",
	} {
		s.Require().Equal(1, strings.Count(manifest, from), from)
		manifest = strings.Replace(manifest, from, to, 1)
	}
	revision := 15
	if !revoking {
		revision = 14
		for _, line := range []string{"revoke_on_delete: true\n", "revoke_token: access\n"} {
			s.Require().Equal(1, strings.Count(manifest, line), line)
			manifest = strings.Replace(manifest, line, "", 1)
		}
	}
	seedBuiltInAs(s.T(), s.store, manifest, id, revision, "")
}

// seedSlackRevisionAtFake seeds providers/slack.yaml as the given revision of the built-in id,
// with its endpoints at the fake and a refresh margin that makes every resolve refresh.
func (s *AuthorizationsSuite) seedSlackRevisionAtFake(id string, revision int, registration string) {
	file := s.slackFileAtFake(id)
	s.Require().Equal(1, strings.Count(file, "\nrefresh:\n"))
	file = strings.Replace(file, "\nrefresh:\n", "\nrefresh:\n  margin: 24h\n", 1)
	seedBuiltInAs(s.T(), s.store, file, id, revision, registration)
}

// An app with no HubSpot client of its own is asked for one at Connect, although Stream's client
// is in the environment: HubSpot's own page has each customer create the connector in its own account.
func (s *AuthorizationsSuite) TestAHubSpotConsentWithoutTheAppsOwnHubSpotClientIsNoOAuthClient() {
	connector := s.hubspotBuiltInAtFake()
	authorizes := s.provider.Hits(fakeprovider.PathAuthorize)

	status, failure := s.consentFailure(connector)

	s.Equal(http.StatusBadRequest, status)
	s.Equal(ErrorDetail{Type: ErrorTypeInvalidRequest, Code: codeNoOAuthClient, DocURL: "https://getstream.io/agents/docs/api/errors/#no_oauth_client",
		Message: `the connector with ID "` + connector + `" has no OAuth client: ` +
			"set your own OAuth client with PUT /v1/agents/connectors/" + connector + "/oauth-client (client_id, client_secret), " +
			`and add the redirect URI "` + consentPublicURL + ConnectorCallbackPath + `" to the client`},
		failure)
	s.Equal(authorizes, s.provider.Hits(fakeprovider.PathAuthorize))
}

// The control: an app that put its own HubSpot client consents with it, as before.
func (s *AuthorizationsSuite) TestAHubSpotConsentGoesThroughTheAppsOwnHubSpotClient() {
	connector := s.hubspotBuiltInAtFake()
	s.putClient(connector, s.provider.ClientSecret)
	var created Connection
	s.Require().Equal(http.StatusCreated, s.serverClient.do(http.MethodPost, "/v1/agents/connections", appOwned(connector), &created))

	s.connect(created.ID)

	connected := s.get(created.ID)
	s.Equal(ConnectionStatus(store.ConnectionConnected), connected.Status)
	s.Equal(&ConnectionClient{Registration: ConnectorClientRegistrationMethod(core.ClientCustomer), ClientID: s.provider.ClientID}, connected.Client)
}

// A connection made on revision 3 keeps refreshing with Stream's client, because it pins that revision.
// A reconnect runs on revision 4, needs the app's own client, and moves the connection to revision 4.
func (s *AuthorizationsSuite) TestAHubSpotConnectionOnRevisionThreeStillRefreshesWithStreamsClient() {
	connector := s.hubspotFakeID()
	s.seedHubSpotRevisionAtFake(connector, 3)
	var created Connection
	s.Require().Equal(http.StatusCreated, s.serverClient.do(http.MethodPost, "/v1/agents/connections", appOwned(connector), &created))
	s.connect(created.ID)
	s.Equal(&ConnectionClient{Registration: ConnectorClientRegistrationMethod(core.ClientOperator), ClientID: s.provider.ClientID},
		s.get(created.ID).Client)
	s.seedHubSpotAtFake(connector, s.hubspotFileAtFake(connector))
	ref := core.ConnectionRef{CustomerID: s.customerID(), ConnectionID: created.ID}
	refreshes := s.provider.Hits(fakeprovider.PathToken)

	_, err := s.resolver.Resolve(context.Background(), ref, core.CredentialRequest{})

	s.Require().NoError(err)
	s.Equal(refreshes+1, s.provider.Hits(fakeprovider.PathToken), "the refresh asked the provider")
	kept := s.get(created.ID)
	s.Equal(ConnectionStatus(store.ConnectionConnected), kept.Status)
	s.Equal(3, kept.DefinitionRevision)
	s.Equal(ConnectionDefinitionStatus(store.DefinitionOutdated), kept.DefinitionStatus)
	s.Equal(&ConnectionClient{Registration: ConnectorClientRegistrationMethod(core.ClientOperator), ClientID: s.provider.ClientID}, kept.Client)

	status, payload := s.serverClient.call(http.MethodPost, "/v1/agents/connections/"+created.ID+"/authorizations", nil)
	var answered ErrorResponse
	s.Require().NoError(json.Unmarshal(payload, &answered), string(payload))
	s.Equal(http.StatusBadRequest, status)
	s.Equal(codeNoOAuthClient, answered.Error.Code)
	s.Contains(answered.Error.Message, `the connector with ID "`+connector+`" has no OAuth client: set your own OAuth client with PUT`)

	s.putClient(connector, s.provider.ClientSecret)
	s.connect(created.ID)

	moved := s.get(created.ID)
	s.Equal(4, moved.DefinitionRevision)
	s.Equal(&ConnectionClient{Registration: ConnectorClientRegistrationMethod(core.ClientCustomer), ClientID: s.provider.ClientID}, moved.Client)
}

// Connections made on revisions 1 and 2 keep refreshing with Stream's client too: the latest
// revision must not list them as broken.
func (s *AuthorizationsSuite) TestAHubSpotConnectionOnRevisionOneOrTwoStillRefreshesWithStreamsClient() {
	for _, revision := range []int{1, 2} {
		name := fmt.Sprintf("revision %d", revision)
		connector := s.hubspotFakeID()
		s.seedHubSpotRevisionAtFake(connector, revision)
		var created Connection
		s.Require().Equal(http.StatusCreated, s.serverClient.do(http.MethodPost, "/v1/agents/connections", appOwned(connector), &created), name)
		s.connect(created.ID)
		s.seedHubSpotAtFake(connector, s.hubspotFileAtFake(connector))
		refreshes := s.provider.Hits(fakeprovider.PathToken)

		_, err := s.resolver.Resolve(context.Background(), core.ConnectionRef{CustomerID: s.customerID(), ConnectionID: created.ID}, core.CredentialRequest{})

		s.Require().NoError(err, name)
		s.Equal(refreshes+1, s.provider.Hits(fakeprovider.PathToken), name)
		kept := s.get(created.ID)
		s.Equal(ConnectionStatus(store.ConnectionConnected), kept.Status, name)
		s.Equal(revision, kept.DefinitionRevision, name)
	}
}

func (s *AuthorizationsSuite) TestAConsentForAConnectorTakingTheAppsOwnClientUsesTheOneItPut() {
	connector := s.connectorRegistering("customer", "")
	var created Connection
	s.Require().Equal(http.StatusCreated, s.serverClient.do(http.MethodPost, "/v1/agents/connections", appOwned(connector), &created))

	status, failure := s.serverClient.failure(http.MethodPost, "/v1/agents/connections/"+created.ID+"/authorizations", nil)
	s.Equal(http.StatusBadRequest, status, "the operator's client is in the environment, and this connector does not take it")
	s.Contains(failure, "PUT /v1/agents/connectors/"+connector+"/oauth-client")

	s.putClient(connector, s.provider.ClientSecret)
	s.connect(created.ID)

	s.Equal(ConnectionStatus(store.ConnectionConnected), s.get(created.ID).Status)
}

// TestAConsentWithoutAClientNamesEveryWayToGiveSlackBotOne (AI-1357, WWSD platform feedback
// #4): slack_bot lists the operator's app, the app's own and the one the router creates
// (providers/slack_bot.yaml), and the suite has no operator's app for it, so its consent cannot
// start. The answer names both PUTs the app can make, what each takes, and a code of its own.
func (s *AuthorizationsSuite) TestAConsentWithoutAClientNamesEveryWayToGiveSlackBotOne() {
	s.Require().NoError(s.store.ConnectorDefinitions.Seed(context.Background(), providers.FS))

	status, failure := s.consentFailure("slack_bot")

	s.Equal(http.StatusBadRequest, status)
	s.Equal(`the connector with ID "slack_bot" has no OAuth client: `+
		"set your own OAuth client with PUT /v1/agents/connectors/slack_bot/oauth-client (client_id, client_secret, "+
		`provider_app_id, signing_secret), and add the redirect URI "`+consentPublicURL+ConnectorCallbackPath+`" to the client; `+
		"or let the router create the app with PUT /v1/agents/connectors/slack_bot/provider-app (name, config_refresh_token)",
		failure.Message)
	s.Equal(codeNoOAuthClient, failure.Code)
	s.Equal(ErrorType(ErrorTypeInvalidRequest), failure.Type)
}

// Defect: a consent refused for want of an OAuth client logged as a bare no_oauth_client, so the
// log says neither which connector it was nor why.
func (s *AuthorizationsSuite) TestAConsentWithoutAClientLogsItsConnectorAndWhy() {
	s.Require().NoError(s.store.ConnectorDefinitions.Seed(context.Background(), providers.FS))
	id := s.utils.uuid()

	status, answer := s.refusedConsent("slack_bot", id)

	s.Equal(http.StatusBadRequest, status)
	line := s.logged.accessLine(s.T(), id)
	s.Contains(line, " error_code=no_oauth_client ")
	s.Contains(line, " connector=slack_bot ")
	s.Contains(line, ` error="no OAuth client is set for the connector" `)
	s.NotContains(answer, "no OAuth client is set for the connector", "the caller's answer is as it was")
}

// Defect: the answer's message logged, which quotes what the provider said.
func (s *AuthorizationsSuite) TestAConsentWhoseRegistrationIsRefusedLogsNothingOfTheProvidersAnswer() {
	s.provider.Use(fakeprovider.CommaScopes, fakeprovider.RefusedRegistration)
	for _, registration := range []string{"customer, dcr", "dcr"} {
		connector := s.connectorRegistering(registration, "")
		id := s.utils.uuid()

		_, answer := s.refusedConsent(connector, id)

		s.Require().Contains(answer, "scope is required", registration)
		line := s.logged.accessLine(s.T(), id)
		s.Contains(line, " connector="+connector+" ")
		s.Contains(line, ` error="the provider did not register an OAuth client" `)
		s.NotContains(line, "scope is required")
	}
}

// Defect: an id, a scheme or an input as the caller sent it on the access line, where a token
// pasted in the wrong field would be kept.
func (s *AuthorizationsSuite) TestARefusedConnectionLogsNothingTheCallerSent() {
	connector := s.connectorRegistering("customer", "")
	sent := strings.ReplaceAll(s.utils.uuid(), "-", "")
	owner := map[string]any{"type": "app"}
	for name, refused := range map[string]struct {
		body      map[string]any
		connector string
		reason    string
	}{
		"connector": {map[string]any{"connector_id": sent, "owner": owner}, "", "no such connector"},
		"scheme": {map[string]any{"connector_id": connector, "owner": owner, "auth_scheme": sent}, connector,
			"the connector's manifest refused the auth_scheme or an input"},
		"input": {map[string]any{"connector_id": connector, "owner": owner, "inputs": map[string]string{sent: sent}}, connector,
			"the connector's manifest refused the auth_scheme or an input"},
		"owner": {map[string]any{"connector_id": connector, "owner": map[string]any{"type": "app", "user_id": sent}}, "",
			"the owner is not one a connection can have"},
	} {
		id := s.utils.uuid()

		status, payload := s.serverClient.with(RequestIDHeader, id).call(http.MethodPost, "/v1/agents/connections", refused.body)

		s.Require().Equal(http.StatusBadRequest, status, name+": "+string(payload))
		line := s.logged.accessLine(s.T(), id)
		s.Contains(line, `error="`+refused.reason+`"`, name)
		s.NotContains(line, sent, name)
		if refused.connector == "" {
			s.NotContains(line, " connector=", name)
		} else {
			s.Contains(line, " connector="+refused.connector+" ", name)
		}
	}
}

// Defect: a connection refused for a scheme it cannot be made with logged no reason, so the log
// does not say whether the caller left the scheme out or named one the deployment lacks.
func (s *AuthorizationsSuite) TestAConnectionRefusedForItsSchemeLogsWhy() {
	connector := s.connectorAllowingTwoSchemes()
	for scheme, reason := range map[string]string{
		"":       "auth_scheme is required",
		"bearer": "this deployment does not have the auth_scheme",
	} {
		id := s.utils.uuid()
		body := map[string]any{"connector_id": connector, "owner": map[string]any{"type": "app"}}
		if scheme != "" {
			body["auth_scheme"] = scheme
		}

		status, payload := s.serverClient.with(RequestIDHeader, id).call(http.MethodPost, "/v1/agents/connections", body)

		s.Require().Equal(http.StatusBadRequest, status, string(payload))
		line := s.logged.accessLine(s.T(), id)
		s.Contains(line, ` error="`+reason+`" `, scheme)
		s.Contains(line, " connector="+connector+" ", scheme)
	}
}

// Defect: a consent the connection's own scheme cannot start (a return_url the router refuses, a
// scheme the deployment no longer registers, a scheme that needs no consent) logged no reason.
func (s *AuthorizationsSuite) TestAConsentRefusedBeforeTheProviderLogsWhy() {
	s.connectors.Schemes["bearer"] = bearer.New()
	s.T().Cleanup(func() { delete(s.connectors.Schemes, "bearer") })
	connector := s.connectorAllowingTwoSchemes()
	var made Connection
	s.Require().Equal(http.StatusCreated, s.serverClient.do(http.MethodPost, "/v1/agents/connections",
		map[string]any{"connector_id": connector, "owner": map[string]any{"type": "app"}, "auth_scheme": "bearer"}, &made))
	consent := "/v1/agents/connections/" + made.ID + "/authorizations"
	refuse := func(body any) string {
		id := s.utils.uuid()
		status, payload := s.serverClient.with(RequestIDHeader, id).call(http.MethodPost, consent, body)
		s.Require().Equal(http.StatusBadRequest, status, string(payload))
		line := s.logged.accessLine(s.T(), id)
		s.Contains(line, " connector="+connector+" ")
		return line
	}

	s.Contains(refuse(map[string]any{"return_url": "ftp://x"}), ` error="the return_url is not a URL that a consent can return to" `)
	s.Contains(refuse(nil), ` error="the auth_scheme needs no consent" `)
	delete(s.connectors.Schemes, "bearer")
	s.Contains(refuse(nil), ` error="this deployment does not have the auth_scheme" `)
}

// Defect: the connector of a connection the caller may not reach, named on the access line, tells
// another user or another app which connector a connection it was not given is to.
func (s *AuthorizationsSuite) TestAConnectionTheCallerMayNotReachNamesNoConnector() {
	alice, bob := s.data.createUser(), s.data.createUser()
	connector := s.connector("")
	var bobs Connection
	s.Require().Equal(http.StatusCreated, s.serverClient.actingFor(bob).do(http.MethodPost,
		"/v1/agents/connections", userOwned(connector, bob), &bobs))
	for _, route := range []struct{ method, path string }{
		{http.MethodPost, "/authorizations"}, {http.MethodGet, ""}, {http.MethodDelete, ""}, {http.MethodGet, "/proxy/x"},
		{http.MethodPost, "/validate"}, {http.MethodGet, "/tools"}, {http.MethodGet, "/invocations"},
	} {
		for name, caller := range map[string]*testClient{
			"another user": s.serverClient.actingFor(alice), "another app": s.data.backendOfAnotherApp(),
			"a device": alice, "no user": s.serverClient,
		} {
			id := s.utils.uuid()

			status, _ := caller.with(RequestIDHeader, id).call(route.method, "/v1/agents/connections/"+bobs.ID+route.path, nil)

			s.GreaterOrEqual(status, http.StatusBadRequest, name+route.path)
			line := s.logged.accessLine(s.T(), id)
			s.NotContains(line, connector, name+" "+route.method+route.path)
			s.NotContains(line, " connector=", name+" "+route.method+route.path)
		}
	}
}

// Defect: the reason of a manifest's own refusal logged, which quotes the authorization server's
// metadata the manifest was built from.
func (s *AuthorizationsSuite) TestAConsentTheAuthorizationServerCannotStartLogsNothingItSaid() {
	said := strings.ReplaceAll(s.utils.uuid(), "-", "")
	var issuer *httptest.Server
	issuer = httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(map[string]any{
			"issuer": issuer.URL, "authorization_endpoint": issuer.URL + "/authorize", "token_endpoint": issuer.URL + "/token",
			"response_types_supported": []string{"code"}, "code_challenge_methods_supported": []string{"S256"},
			"token_endpoint_auth_methods_supported": []string{said},
		})
	}))
	s.T().Cleanup(issuer.Close)
	connector := "custom_fake" + strings.ReplaceAll(s.utils.uuid(), "-", "")
	manifest, err := core.ParseManifest([]byte(strings.Replace(s.fakeManifest(connector, 1, "customer", ""),
		"endpoints:\n", "endpoints:\n  issuer: "+issuer.URL+"\n", 1)))
	s.Require().NoError(err)
	_, err = s.store.ConnectorDefinitions.Revise(context.Background(), s.customerID(), manifest)
	s.Require().NoError(err)
	s.putClient(connector, s.provider.ClientSecret)
	id := s.utils.uuid()

	_, answer := s.refusedConsent(connector, id)

	s.Require().Contains(answer, said, "the answer quotes the server")
	line := s.logged.accessLine(s.T(), id)
	s.NotContains(line, said)
	s.Contains(line, ` error="the connector's endpoints or its authorization server cannot start a consent" `)
}

// Defect: the message of a refusal the proxy answers by hand, which can quote the provider, logged
// as the access line's error.
func (s *AuthorizationsSuite) TestAProxyRefusalLogsItsConnectorAndNoMessage() {
	connection := s.connection("")
	id := s.utils.uuid()

	status, answer := s.serverClient.with(RequestIDHeader, id).call(http.MethodGet, "/v1/agents/connections/"+connection+"/proxy/x", nil)

	s.Equal(http.StatusConflict, status)
	s.Require().Contains(string(answer), "connect it first")
	line := s.logged.accessLine(s.T(), id)
	s.Contains(line, " connector=custom_fake")
	s.NotContains(line, "connect it first")
}

// TestAConsentWithoutAClientNamesOnlyTheWaysItsConnectorLists (AI-1357): a connector that
// takes the app's own client alone, with no channel, is not offered an app the router creates,
// and is asked for no signing secret.
func (s *AuthorizationsSuite) TestAConsentWithoutAClientNamesOnlyTheWaysItsConnectorLists() {
	connector := s.connectorRegistering("customer", "")

	status, failure := s.consentFailure(connector)

	s.Equal(http.StatusBadRequest, status)
	s.Equal(`the connector with ID "`+connector+`" has no OAuth client: set your own OAuth client with PUT /v1/agents/connectors/`+
		connector+`/oauth-client (client_id, client_secret), and add the redirect URI "`+
		consentPublicURL+ConnectorCallbackPath+`" to the client`, failure.Message)
	s.Equal(codeNoOAuthClient, failure.Code)
}

// TestAConsentWhoseRegistrationIsRefusedNamesTheAppsOwnClient (AI-1363, WWSD feedback #31):
// Gong takes the app's own client or a registration (providers/gong.yaml), and refused the
// registration. The answer quotes the provider's reason and names the client the app can put
// instead, with the redirect URI it must list.
func (s *AuthorizationsSuite) TestAConsentWhoseRegistrationIsRefusedNamesTheAppsOwnClient() {
	s.provider.Use(fakeprovider.CommaScopes, fakeprovider.RefusedRegistration)
	connector := s.connectorRegistering("customer, dcr", "")

	status, failure := s.consentFailure(connector)

	s.Equal(http.StatusBadRequest, status)
	s.Equal("the provider did not register an OAuth client: invalid_client_metadata: "+
		"scope is required: set your own OAuth client with PUT /v1/agents/connectors/"+connector+
		`/oauth-client (client_id, client_secret), and add the redirect URI "`+
		consentPublicURL+ConnectorCallbackPath+`" to the client`, failure.Message)
	s.Equal(codeNoOAuthClient, failure.Code)
}

// TestAConsentWhoseRegistrationIsRefusedSaysWhyWhereNoClientCanBeGiven (AI-1363): a connector
// that only registers has no client to ask the app for, so the answer is the provider's reason.
func (s *AuthorizationsSuite) TestAConsentWhoseRegistrationIsRefusedSaysWhyWhereNoClientCanBeGiven() {
	s.provider.Use(fakeprovider.CommaScopes, fakeprovider.RefusedRegistration)
	connector := s.connectorRegistering("dcr", "")

	status, failure := s.consentFailure(connector)

	s.Equal(http.StatusBadRequest, status)
	s.Equal("the provider did not register an OAuth client: invalid_client_metadata: "+
		"scope is required", failure.Message)
	s.Equal(string(ErrorTypeInvalidRequest), failure.Code)
}

// TestAConsentWithoutAClientNamesNoAppTheRouterCannotCreate (AI-1357): a connector may list
// managed without authorizing at Slack, and PUT provider-app refuses it (managedConnector), so
// the answer names the oauth-client PUT alone.
func (s *AuthorizationsSuite) TestAConsentWithoutAClientNamesNoAppTheRouterCannotCreate() {
	connector := s.connectorRegistering("customer, managed", "")

	status, failure := s.consentFailure(connector)

	s.Equal(http.StatusBadRequest, status)
	s.Contains(failure.Message, "PUT /v1/agents/connectors/"+connector+"/oauth-client")
	s.NotContains(failure.Message, "provider-app")
	s.Equal(codeNoOAuthClient, failure.Code)
}

// TestAConsentWithoutAClientNamesNoProviderAppWhereTheDeploymentCannotServeIt (AI-1357): PUT
// provider-app answers not_configured without a Slack apps client or an https
// ROUTER_PUBLIC_URL (setConnectorProviderApp), so neither is told to use it.
func (s *AuthorizationsSuite) TestAConsentWithoutAClientNamesNoProviderAppWhereTheDeploymentCannotServeIt() {
	s.Require().NoError(s.store.ConnectorDefinitions.Seed(context.Background(), providers.FS))
	apps, public := s.router.slackApps, s.router.publicURL
	s.T().Cleanup(func() { s.router.slackApps, s.router.publicURL = apps, public })

	s.router.slackApps = nil
	_, failure := s.consentFailure("slack_bot")
	s.NotContains(failure.Message, "provider-app", "no Slack apps client")
	s.Contains(failure.Message, "oauth-client")

	s.router.slackApps, s.router.publicURL = apps, "http://router.example"
	_, failure = s.consentFailure("slack_bot")
	s.NotContains(failure.Message, "provider-app", "a public URL that is not https")
	s.Contains(failure.Message, "oauth-client")
}

// A chat consent without a client names PUT provider-app only on an https ROUTER_PUBLIC_URL. The test
// drops owners from slack_bot, since a chat consent makes a user connection.
func (s *AuthorizationsSuite) TestAChatConsentWithoutAClientNamesProviderAppOnlyOnHTTPS() {
	raw, err := fs.ReadFile(providers.FS, "slack_bot.yaml")
	s.Require().NoError(err)
	id := "custom_slackbot" + strings.ReplaceAll(s.utils.uuid(), "-", "")
	file := strings.Replace(withoutOwners(s.T(), string(raw)), "\nid: slack_bot\n", "\nid: "+id+"\n", 1)
	copied, err := core.ParseManifest([]byte(file))
	s.Require().NoError(err)
	s.Require().Equal(id, copied.ID)
	_, err = s.store.ConnectorDefinitions.Revise(context.Background(), s.customerID(), copied)
	s.Require().NoError(err)
	request := session.ConsentRequest{CustomerID: s.customerID(), ConnectorID: id, UserID: "chat-user"}

	_, err = ConnectorConsents(s.store, s.connectors, s.sealer, nil, "https://router.example")(context.Background(), request)
	s.Require().Error(err)
	s.Contains(err.Error(), "provider-app", "an https public URL")

	_, err = ConnectorConsents(s.store, s.connectors, s.sealer, nil, "http://router.example")(context.Background(), request)
	s.Require().Error(err)
	s.NotContains(err.Error(), "provider-app", "a public URL that is not https")
	s.Contains(err.Error(), "oauth-client")
}

// Defect: the Warn line of a consent begun from the chat logged the answer's message, which
// quotes what the provider refused a registration with.
func (s *AuthorizationsSuite) TestAChatConsentIsLoggedByItsReasonNotWhatTheProviderSaid() {
	s.provider.Use(fakeprovider.CommaScopes, fakeprovider.RefusedRegistration)
	connector := s.connectorRegistering("dcr", "")
	request := session.ConsentRequest{CustomerID: s.customerID(), ConnectorID: connector, UserID: "chat-user"}

	_, err := ConnectorConsents(s.store, s.connectors, s.sealer, nil, s.publicURL)(context.Background(), request)

	s.Require().Error(err)
	s.Contains(err.Error(), "scope is required", "the session is still given the provider's words")
	s.Equal("the provider did not register an OAuth client", core.LoggedError(err))
}

// TestAChatConsentAtAServerThatIsNoMCPServerLogsTheHostAndTheCause (AI-4852): a consent begun
// from the chat has no access line, so the session's Warn line (core.LoggedError) logs the
// endpoint that did not answer and why, while the session is given only the answer an API caller
// gets.
func (s *AuthorizationsSuite) TestAChatConsentAtAServerThatIsNoMCPServerLogsTheHostAndTheCause() {
	server := s.notAnMCPServer()
	connector := "custom_fake" + strings.ReplaceAll(s.utils.uuid(), "-", "")
	manifest, err := core.ParseManifest([]byte(discoveringManifest(connector, "", server.URL+"/mcp")))
	s.Require().NoError(err)
	_, err = s.store.ConnectorDefinitions.Revise(context.Background(), s.customerID(), manifest)
	s.Require().NoError(err)
	request := session.ConsentRequest{CustomerID: s.customerID(), ConnectorID: connector, UserID: "chat-user"}

	_, err = ConnectorConsents(s.store, s.connectors, s.sealer, nil, s.publicURL)(context.Background(), request)

	s.Require().Error(err)
	host := strings.TrimPrefix(server.URL, "https://")
	s.Equal(fmt.Sprintf("the host %q did not send the OAuth metadata "+
		"of an MCP server: check the host and make sure that its MCP server runs", host), err.Error())
	s.Equal("the server the app named answered with no usable OAuth metadata: "+
		"oauth2code: no usable protected resource metadata for "+server.URL, core.LoggedError(err),
		"the endpoint is logged as its host (AI-4862)")
}

// TestAConsentAtACustomConnectorWithATokenInItsPathLogsOnlyItsHost (AI-4862): a custom MCP
// connector's URL can carry a token in its path. A discovery failure there is logged with the
// endpoint's host, on the access line and on the Warn line of a consent begun from the chat,
// and the answers are as they were.
func (s *AuthorizationsSuite) TestAConsentAtACustomConnectorWithATokenInItsPathLogsOnlyItsHost() {
	server := s.notAnMCPServer()
	token := "tok" + strings.ReplaceAll(s.utils.uuid(), "-", "")
	connector := "custom_fake" + strings.ReplaceAll(s.utils.uuid(), "-", "")
	manifest, err := core.ParseManifest([]byte(discoveringManifest(connector, "", server.URL+"/mcp/s/"+token+"/mcp")))
	s.Require().NoError(err)
	_, err = s.store.ConnectorDefinitions.Revise(context.Background(), s.customerID(), manifest)
	s.Require().NoError(err)
	answer := fmt.Sprintf("the host %q did not send the OAuth metadata "+
		"of an MCP server: check the host and make sure that its MCP server runs", strings.TrimPrefix(server.URL, "https://"))
	id := s.utils.uuid()

	status, payload := s.refusedConsent(connector, id)

	s.Equal(http.StatusBadRequest, status)
	var answered ErrorResponse
	s.Require().NoError(json.Unmarshal([]byte(payload), &answered), payload)
	s.Equal(answer, answered.Error.Message)
	line := s.logged.accessLine(s.T(), id)
	s.Contains(line, ` error="oauth2code: no usable protected resource metadata for `+server.URL+`" `)
	s.NotContains(line, token)

	request := session.ConsentRequest{CustomerID: s.customerID(), ConnectorID: connector, UserID: "chat-user"}
	_, err = ConnectorConsents(s.store, s.connectors, s.sealer, nil, s.publicURL)(context.Background(), request)

	s.Require().Error(err)
	s.Equal(answer, err.Error())
	s.Equal("the server the app named answered with no usable OAuth metadata: "+
		"oauth2code: no usable protected resource metadata for "+server.URL, core.LoggedError(err))
}

func (s *AuthorizationsSuite) TestAConsentWhoseCodeExchangeFailsLogsOnlyItsHost() {
	server := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		conn, _, err := http.NewResponseController(w).Hijack()
		if err == nil {
			_ = conn.Close()
		}
	}))
	s.T().Cleanup(server.Close)
	token := "tok" + strings.ReplaceAll(s.utils.uuid(), "-", "")
	connector := "custom_fake" + strings.ReplaceAll(s.utils.uuid(), "-", "")
	raw := strings.Replace(
		s.fakeManifest(connector, 1, "customer", ""),
		"token: "+s.provider.URL+fakeprovider.PathToken,
		"token: "+server.URL+"/token/s/"+token+"/exchange",
		1,
	)
	manifest, err := core.ParseManifest([]byte(raw))
	s.Require().NoError(err)
	_, err = s.store.ConnectorDefinitions.Revise(context.Background(), s.customerID(), manifest)
	s.Require().NoError(err)
	s.putClient(connector, s.provider.ClientSecret)
	var created Connection
	s.Require().Equal(http.StatusCreated, s.serverClient.do(http.MethodPost, "/v1/agents/connections", appOwned(connector), &created))

	alice := s.browser()
	callback := s.consent(alice.handOff(s.start(created.ID)))
	response := alice.get(callback.String())

	s.Equal(http.StatusFound, response.StatusCode)
	s.Equal(s.landing(created.ID, consentFailed), response.Header.Get("Location"))
	s.Len(response.Header.Values("Set-Cookie"), 1)
	s.Equal(ConnectionStatus(store.ConnectionPending), s.get(created.ID).Status)
	line := s.logged.line(s.T(), "a consent did not complete", created.ID)
	s.Contains(line, ` error="oauth2code: token: Post \"`+server.URL+`\": EOF"`)
	s.NotContains(line, token)
	s.NotContains(s.logged.String(), token)
}

// TestAConsentWithoutAClientForAPublicClientAsksForNoSecret (AI-1357): PUT oauth-client
// refuses a client_secret for auth_method none, so the answer asks for the client_id alone.
func (s *AuthorizationsSuite) TestAConsentWithoutAClientForAPublicClientAsksForNoSecret() {
	connector := s.connectorWith("customer", "none", "")

	_, failure := s.consentFailure(connector)

	s.Contains(failure.Message, "/oauth-client (client_id), and add the redirect URI")
	s.NotContains(failure.Message, "client_secret")
}

// TestAConsentThatFailsForAnotherReasonSaysNothingOfIt (AI-1357, AI-3575): only a missing
// client is answered with the ways to give one; a provider the router cannot reach is a 500
// that names none of its endpoints.
func (s *AuthorizationsSuite) TestAConsentThatFailsForAnotherReasonSaysNothingOfIt() {
	id := "custom_fake" + strings.ReplaceAll(s.utils.uuid(), "-", "")
	// 10.0.0.1 is a private address, which the scheme's public-endpoint check refuses
	// (loopbackOrPublic); the client is there, so what fails is not a missing one.
	yaml := strings.Replace(s.fakeManifest(id, 1, "customer", ""), s.provider.URL+fakeprovider.PathAuthorize, "https://10.0.0.1/authorize", 1)
	manifest, err := core.ParseManifest([]byte(yaml))
	s.Require().NoError(err)
	_, err = s.store.ConnectorDefinitions.Revise(context.Background(), s.customerID(), manifest)
	s.Require().NoError(err)
	s.putClient(id, s.provider.ClientSecret)

	status, failure := s.consentFailure(id)

	s.Equal(http.StatusInternalServerError, status)
	s.Equal(somethingWentWrong, failure.Message)
	s.Equal("internal_error", failure.Code)
}

// TestAConsentItsOwnManifestCannotStartIsRefused: a custom connector naming an issuer whose
// metadata offers no PKCE S256 is the app's to correct, so it is a 400 in our words, naming no
// URL, where an endpoint egress refuses is a 500
// (TestAConsentThatFailsForAnotherReasonSaysNothingOfIt).
func (s *AuthorizationsSuite) TestAConsentItsOwnManifestCannotStartIsRefused() {
	var issuer *httptest.Server
	// httptest servers share one certificate, so the scheme's client trusts this one too.
	issuer = httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(map[string]any{
			"issuer": issuer.URL, "authorization_endpoint": issuer.URL + "/authorize", "token_endpoint": issuer.URL + "/token",
			"response_types_supported": []string{"code"}, "code_challenge_methods_supported": []string{"plain"},
		})
	}))
	s.T().Cleanup(issuer.Close)
	id := "custom_fake" + strings.ReplaceAll(s.utils.uuid(), "-", "")
	yaml := strings.Replace(s.fakeManifest(id, 1, "customer", ""), "endpoints:\n", "endpoints:\n  issuer: "+issuer.URL+"\n", 1)
	manifest, err := core.ParseManifest([]byte(yaml))
	s.Require().NoError(err)
	_, err = s.store.ConnectorDefinitions.Revise(context.Background(), s.customerID(), manifest)
	s.Require().NoError(err)
	s.putClient(id, s.provider.ClientSecret)

	status, failure := s.consentFailure(id)

	s.Equal(http.StatusBadRequest, status)
	s.Equal("invalid_request", failure.Code)
	s.Equal("the router cannot start the consent: the authorization server does not support PKCE S256", failure.Message)
}

// notAnMCPServer is a web server that is no MCP server: a page at its root, and 404 at every
// well-known URL. httptest servers share one certificate, so the scheme's client trusts it.
func (s *AuthorizationsSuite) notAnMCPServer() *httptest.Server {
	server := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/" {
			_, _ = w.Write([]byte("<html>Welcome</html>"))
			return
		}
		http.NotFound(w, r)
	}))
	s.T().Cleanup(server.Close)
	return server
}

// discoveringManifest is a connector in Metabase's shape (providers/metabase.yaml): no pinned
// OAuth endpoint, a client registered per consent, and the MCP endpoint mcp, from which the
// rest is discovered.
func discoveringManifest(id, inputs, mcp string) string {
	return "id: " + id + "\nrevision: 1\nname: Fake\n" + inputs + "endpoints:\n  mcp: " + mcp +
		"\nschemes: [oauth2_code]\nclient:\n  registration: [dcr]\ntool_sources:\n  - kind: mcp\n    endpoint: mcp\n"
}

// tenantInput is an input the MCP endpoint of a fake built-in names, as Metabase's names host.
// An input takes no ':', so the fake's host and port stay fixed and the input is a path segment.
const tenantInput = "inputs:\n  - name: tenant\n    pattern: \"[a-z]+\"\n"

// TestAConsentAtAServerTheAppNamedThatIsNoMCPServerIsRefusedNamingIt: Metabase's host is the
// app's input, so a host that answers with no MCP metadata is the app's to correct (a wrong
// host, or an MCP server that is off): a 400 naming the host and none of what failed, where it
// was a 500 internal_error.
func (s *AuthorizationsSuite) TestAConsentAtAServerTheAppNamedThatIsNoMCPServerIsRefusedNamingIt() {
	server := s.notAnMCPServer()
	connector := "fake" + strings.ReplaceAll(s.utils.uuid(), "-", "")
	s.Require().NoError(s.store.ConnectorDefinitions.Seed(context.Background(), fstest.MapFS{connector + ".yaml": {
		Data: []byte(discoveringManifest(connector, tenantInput, server.URL+"/{tenant}/mcp"))}}))
	var created Connection
	s.Require().Equal(http.StatusCreated, s.serverClient.do(http.MethodPost, "/v1/agents/connections",
		appOwned(connector, "tenant", "acme"), &created))

	status, payload := s.serverClient.call(http.MethodPost, "/v1/agents/connections/"+created.ID+"/authorizations", nil)

	var answered ErrorResponse
	s.Require().NoError(json.Unmarshal(payload, &answered), string(payload))
	s.Equal(http.StatusBadRequest, status)
	s.Equal("invalid_request", answered.Error.Code)
	s.Equal(fmt.Sprintf("the host %q did not send the OAuth metadata "+
		"of an MCP server: check the host and make sure that its MCP server runs", strings.TrimPrefix(server.URL, "https://")), answered.Error.Message)
	s.NotContains(string(payload), "well-known")
}

// TestAConsentWhoseTypedHostNamesAnIssuerThatDoesNotAnswerStaysAnInternalError: the host the
// app typed answers, and names an authorization server that does not. The app typed no issuer,
// so the failure is not its to fix, and stays a 500 that says nothing of it.
func (s *AuthorizationsSuite) TestAConsentWhoseTypedHostNamesAnIssuerThatDoesNotAnswerStaysAnInternalError() {
	var server *httptest.Server
	server = httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/.well-known/oauth-protected-resource/acme/mcp" {
			w.Header().Set("Content-Type", "application/json")
			_ = json.NewEncoder(w).Encode(map[string]any{"resource": server.URL + "/acme/mcp",
				"authorization_servers": []string{server.URL + "/issuer"}})
			return
		}
		http.NotFound(w, r)
	}))
	s.T().Cleanup(server.Close)
	connector := "fake" + strings.ReplaceAll(s.utils.uuid(), "-", "")
	s.Require().NoError(s.store.ConnectorDefinitions.Seed(context.Background(), fstest.MapFS{connector + ".yaml": {
		Data: []byte(discoveringManifest(connector, tenantInput, server.URL+"/{tenant}/mcp"))}}))
	var created Connection
	s.Require().Equal(http.StatusCreated, s.serverClient.do(http.MethodPost, "/v1/agents/connections",
		appOwned(connector, "tenant", "acme"), &created))

	status, payload := s.serverClient.call(http.MethodPost, "/v1/agents/connections/"+created.ID+"/authorizations", nil)

	s.Equal(http.StatusInternalServerError, status, string(payload))
	s.Contains(string(payload), `"code":"internal_error"`)
	s.NotContains(string(payload), "issuer")
}

// TestAConsentAtACustomConnectorThatIsNoMCPServerIsRefusedNamingIt: a custom connector's
// endpoint is the app's own, so it is refused as an input's is.
func (s *AuthorizationsSuite) TestAConsentAtACustomConnectorThatIsNoMCPServerIsRefusedNamingIt() {
	server := s.notAnMCPServer()
	connector := "custom_fake" + strings.ReplaceAll(s.utils.uuid(), "-", "")
	manifest, err := core.ParseManifest([]byte(discoveringManifest(connector, "", server.URL+"/mcp")))
	s.Require().NoError(err)
	_, err = s.store.ConnectorDefinitions.Revise(context.Background(), s.customerID(), manifest)
	s.Require().NoError(err)

	status, failure := s.consentFailure(connector)

	s.Equal(http.StatusBadRequest, status)
	s.Equal("invalid_request", failure.Code)
	s.Contains(failure.Message, strconv.Quote(strings.TrimPrefix(server.URL, "https://"))+" did not send "+
		"the OAuth metadata of an MCP server: check the host and make sure that its MCP server runs")
}

// TestAConsentAtACustomConnectorWhoseIssuerDoesNotAnswerNamesItAsAnIssuer: a custom connector's
// MCP server answers its metadata and names an authorization server that does not. The
// connector is the app's, so it is refused, and the answer calls the failing host what it is.
func (s *AuthorizationsSuite) TestAConsentAtACustomConnectorWhoseIssuerDoesNotAnswerNamesItAsAnIssuer() {
	var server *httptest.Server
	server = httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/.well-known/oauth-protected-resource/mcp" {
			w.Header().Set("Content-Type", "application/json")
			_ = json.NewEncoder(w).Encode(map[string]any{"resource": server.URL + "/mcp",
				"authorization_servers": []string{server.URL + "/issuer"}})
			return
		}
		http.NotFound(w, r)
	}))
	s.T().Cleanup(server.Close)
	connector := "custom_fake" + strings.ReplaceAll(s.utils.uuid(), "-", "")
	manifest, err := core.ParseManifest([]byte(discoveringManifest(connector, "", server.URL+"/mcp")))
	s.Require().NoError(err)
	_, err = s.store.ConnectorDefinitions.Revise(context.Background(), s.customerID(), manifest)
	s.Require().NoError(err)

	status, failure := s.consentFailure(connector)

	s.Equal(http.StatusBadRequest, status)
	s.Equal("invalid_request", failure.Code)
	s.Contains(failure.Message, strconv.Quote(strings.TrimPrefix(server.URL, "https://"))+" did not send "+
		"the OAuth metadata of an OAuth authorization server: check the host")
	s.NotContains(failure.Message, "MCP server")
}

// TestAConsentAtABuiltInsOwnServerThatDoesNotAnswerStaysAnInternalError, the control: a
// built-in whose MCP endpoint names no input is Stream's to fix, not the app's, so the same
// failure is still a 500 that says nothing of it.
func (s *AuthorizationsSuite) TestAConsentAtABuiltInsOwnServerThatDoesNotAnswerStaysAnInternalError() {
	server := s.notAnMCPServer()
	connector := "fake" + strings.ReplaceAll(s.utils.uuid(), "-", "")
	s.Require().NoError(s.store.ConnectorDefinitions.Seed(context.Background(), fstest.MapFS{connector + ".yaml": {
		Data: []byte(discoveringManifest(connector, "", server.URL+"/mcp"))}}))

	status, failure := s.consentFailure(connector)

	s.Equal(http.StatusInternalServerError, status)
	s.Equal("internal_error", failure.Code)
	s.Equal(somethingWentWrong, failure.Message)
}

// TestAConsentWhoseOAuthClientReadFailsSaysNothingOfTheDatabase (AI-3575): the app's client
// is read from the database as the consent begins, and a read that fails is a 500, not a 400
// quoting the query.
func (s *AuthorizationsSuite) TestAConsentWhoseOAuthClientReadFailsSaysNothingOfTheDatabase() {
	connector := s.connectorRegistering("customer", "")
	s.putClient(connector, s.provider.ClientSecret)
	var created Connection
	s.Require().Equal(http.StatusCreated, s.serverClient.do(http.MethodPost, "/v1/agents/connections", appOwned(connector), &created))
	s.failQueries("connector_oauth_clients")

	status, payload := s.serverClient.call(http.MethodPost, "/v1/agents/connections/"+created.ID+"/authorizations", nil)

	s.Equal(http.StatusInternalServerError, status, string(payload))
	s.Contains(string(payload), `"code":"internal_error"`)
	s.NotContains(string(payload), "connector_oauth_clients")
	s.NotContains(string(payload), "deadline")
}

// TestAConsentWithoutAClientTheAppCannotGiveAnswersAsBefore (AI-1357), the control: a
// connector that registers its client per consent (cimd) has no client for the app to put, so
// its answer is the one base d3df090e gave (probed with this connector and the suite's own
// discovery-less fake provider).
func (s *AuthorizationsSuite) TestAConsentWithoutAClientTheAppCannotGiveAnswersAsBefore() {
	connector := s.connectorRegistering("cimd", "")

	status, failure := s.consentFailure(connector)

	s.Equal(http.StatusBadRequest, status)
	s.Equal(`the connector with ID "`+connector+`" has no OAuth client`, failure.Message)
	s.Equal("invalid_request", failure.Code)
}

// TestAConsentRecordsTheClientItsGrantWasIssuedTo (AI-990 F16): a connection's reads name the
// OAuth client its consent used, by registration and client_id, from the consent on; before
// it there is none.
func (s *AuthorizationsSuite) TestAConsentRecordsTheClientItsGrantWasIssuedTo() {
	connector := s.connectorRegistering("customer", "")
	var created Connection
	s.Require().Equal(http.StatusCreated, s.serverClient.do(http.MethodPost, "/v1/agents/connections", appOwned(connector), &created))
	s.Nil(created.Client)
	s.Nil(s.get(created.ID).Client, "no consent yet")

	s.putClient(connector, s.provider.ClientSecret)
	s.connect(created.ID)

	want := &ConnectionClient{Registration: ConnectorClientRegistrationMethod(core.ClientCustomer), ClientID: s.provider.ClientID}
	s.Equal(want, s.get(created.ID).Client)
	var page ConnectionPage
	s.Require().Equal(http.StatusOK, s.serverClient.do(http.MethodGet, "/v1/agents/connections?owner_type=app&connector_id="+connector, nil, &page))
	s.Require().Len(page.Items, 1)
	s.Equal(want, page.Items[0].Client)
}

func (s *AuthorizationsSuite) TestARotatedSecretIsWhatTheNextRefreshOfEveryConnectionSends() {
	// A margin longer than CommaScopes' 12-hour access token, so every Retrieve refreshes.
	connector := s.connectorRegistering("customer", "refresh:\n  margin: 24h\n")
	s.putClient(connector, s.provider.ClientSecret)
	connections := make([]string, 2)
	for i := range connections {
		var created Connection
		s.Require().Equal(http.StatusCreated, s.serverClient.do(http.MethodPost, "/v1/agents/connections", appOwned(connector), &created))
		s.connect(created.ID)
		connections[i] = created.ID
	}

	// A secret the provider does not hold, as after a rotation at the provider the app has
	// not put yet: one row changes, and the provider refuses what each refresh then sends.
	s.putClient(connector, "rotated-"+s.utils.uuid())
	var rows int
	s.Require().NoError(s.store.GlobalDB().QueryRowContext(context.Background(),
		"SELECT count(*) FROM connector_oauth_clients WHERE customer_id = ?", s.customerID()).Scan(&rows))
	s.Equal(1, rows)
	for _, id := range connections {
		var refused *core.OutcomeError
		s.Require().ErrorAs(s.refresh(id), &refused, "the refresh sent the record's secret, not the one the consent used")
	}

	s.putClient(connector, s.provider.ClientSecret)
	for _, id := range connections {
		s.NoError(s.refresh(id))
	}
}

// The app's own client secret under its data key is what the consent's token request and the
// next refresh send, so the fake provider grants both.
func (s *AuthorizationsSuite) TestAConsentAndARefreshSendTheAppsClientSecretSealedUnderItsDataKey() {
	ctx := context.Background()
	options := appkeystest.Options()
	options.Seal = true
	keys, err := appkeys.New(s.store, appkeystest.NewKMS(), options)
	s.Require().NoError(err)
	s.clientKeys.Store(keys)
	s.T().Cleanup(func() { s.clientKeys.Store(nil) })
	// A margin longer than CommaScopes' 12-hour access token, so the refresh below happens.
	connector := s.connectorRegistering("customer", "refresh:\n  margin: 24h\n")
	record := &store.ConnectorOAuthClient{CustomerID: s.customerID(), ConnectorID: connector, Registration: core.ClientCustomer,
		ClientID: s.provider.ClientID}
	record.SecretSealed, record.KEKVersion, record.SecretDataKeyVersion, err = sealOAuthSecret(ctx, s.sealer, keys,
		newClientSecretRecord(*record), s.provider.ClientSecret, oauthClientAAD(s.customerID(), connector))
	s.Require().NoError(err)
	s.Require().NotNil(record.SecretDataKeyVersion, "the secret went under the router's key")
	_, err = s.store.ConnectorOAuthClients.Upsert(ctx, record)
	s.Require().NoError(err)
	var created Connection
	s.Require().Equal(http.StatusCreated, s.serverClient.do(http.MethodPost, "/v1/agents/connections", appOwned(connector), &created))

	s.connect(created.ID)

	s.Equal(ConnectionStatus(store.ConnectionConnected), s.get(created.ID).Status)
	s.NoError(s.refresh(created.ID))
}

// consentFailure is the status and the failure an app-owned connection to connector answers
// its first consent with.
func (s *AuthorizationsSuite) consentFailure(connector string) (int, ErrorDetail) {
	var created Connection
	s.Require().Equal(http.StatusCreated, s.serverClient.do(http.MethodPost, "/v1/agents/connections", appOwned(connector), &created))
	status, payload := s.serverClient.call(http.MethodPost, "/v1/agents/connections/"+created.ID+"/authorizations", nil)
	var answered ErrorResponse
	s.Require().NoError(json.Unmarshal(payload, &answered), string(payload))
	return status, answered.Error
}

// refusedConsent is consentFailure with the consent's request under requestID, and its answer whole.
func (s *AuthorizationsSuite) refusedConsent(connector, requestID string) (int, string) {
	var created Connection
	s.Require().Equal(http.StatusCreated, s.serverClient.do(http.MethodPost, "/v1/agents/connections", appOwned(connector), &created))
	status, payload := s.serverClient.with(RequestIDHeader, requestID).
		call(http.MethodPost, "/v1/agents/connections/"+created.ID+"/authorizations", nil)
	return status, string(payload)
}

// connectorAllowingTwoSchemes is a connector of the app's own that allows oauth2_code and bearer,
// so a connection to it must say which.
func (s *AuthorizationsSuite) connectorAllowingTwoSchemes() string {
	id := "custom_fake" + strings.ReplaceAll(s.utils.uuid(), "-", "")
	manifest, err := core.ParseManifest([]byte(strings.Replace(s.fakeManifest(id, 1, "customer", ""),
		"schemes: [oauth2_code]", "schemes: [oauth2_code, bearer]", 1)))
	s.Require().NoError(err)
	_, err = s.store.ConnectorDefinitions.Revise(context.Background(), s.customerID(), manifest)
	s.Require().NoError(err)
	return id
}

// putClient is the app's backend putting the fake's preregistered client as its own for
// connector, with secret.
func (s *AuthorizationsSuite) putClient(connector, secret string) {
	status, payload := s.serverClient.call(http.MethodPut, "/v1/agents/connectors/"+connector+"/oauth-client",
		ConnectorOAuthClientRequest{ClientID: s.provider.ClientID, ClientSecret: secret})
	s.Require().Contains([]int{http.StatusCreated, http.StatusOK}, status, string(payload))
}

// refresh is the next refresh of a connection as the resolver (T12) runs one: under the
// connection's lock, through the scheme, saving the stored credentials it gets back. It is
// what the scheme answered.
func (s *AuthorizationsSuite) refresh(id string) error {
	ctx := context.Background()
	connection, err := s.store.ConnectorConnections.Get(ctx, s.customerID(), id)
	s.Require().NoError(err)
	definition, err := s.store.ConnectorDefinitions.Get(ctx, s.customerID(), connection.ConnectorID, connection.DefinitionRevision)
	s.Require().NoError(err)
	manifest, err := definition.Resolve(connection.AuthScheme, connection.Inputs, connection.Metadata)
	s.Require().NoError(err)
	credentials, err := pgsealed.New(s.store, s.sealer)
	s.Require().NoError(err)
	var answered error
	err = credentials.Update(ctx, core.ConnectionRef{CustomerID: s.customerID(), ConnectionID: id},
		func(state *core.CredentialState, checkpoint func() error) (bool, error) {
			_, next, err := s.scheme.Retrieve(ctx, state.Credentials, manifest, core.RetrieveOptions{Checkpoint: checkpoint})
			if err != nil {
				answered = err
				return false, nil
			}
			state.Credentials = next
			return true, nil
		})
	s.Require().NoError(err)
	return answered
}

// connection is a pending app-owned connection to a connector of the test's app at the
// fake provider; extra is more manifest YAML, such as hooks.
func (s *AuthorizationsSuite) connection(extra string) string {
	var created Connection
	s.Require().Equal(http.StatusCreated, s.serverClient.do(http.MethodPost, "/v1/agents/connections", appOwned(s.connector(extra)), &created))
	return created.ID
}

// connector stores a connector of the test's app whose endpoints are the fake provider's,
// in the shape of core's Slack fixture (testdata/manifests/slack.yaml): comma scopes, and
// the account as team and user from the token response, which CommaScopes answers. Its
// client is the fake's, put as the app's own: a custom connector never takes the operator's.
func (s *AuthorizationsSuite) connector(extra string) string {
	return s.withFakeClient(s.connectorRegistering("customer", extra))
}

// withFakeClient puts the fake's preregistered client as the app's own client of connector.
func (s *AuthorizationsSuite) withFakeClient(connector string) string {
	s.putClient(connector, s.provider.ClientSecret)
	return connector
}

// connectorRegistering is connector with client.registration [registration].
func (s *AuthorizationsSuite) connectorRegistering(registration, extra string) string {
	return s.connectorWith(registration, "client_secret_post", extra)
}

// connectorWith is connectorRegistering with client.auth_method authMethod.
func (s *AuthorizationsSuite) connectorWith(registration, authMethod, extra string) string {
	id := "custom_fake" + strings.ReplaceAll(s.utils.uuid(), "-", "")
	manifest, err := core.ParseManifest([]byte(s.fakeManifestWith(id, 1, registration, authMethod, extra)))
	s.Require().NoError(err)
	_, err = s.store.ConnectorDefinitions.Revise(context.Background(), s.customerID(), manifest)
	s.Require().NoError(err)
	return id
}

// fakeManifest is the YAML of connector's manifest at revision.
func (s *AuthorizationsSuite) fakeManifest(id string, revision int, registration, extra string) string {
	return s.fakeManifestWith(id, revision, registration, "client_secret_post", extra)
}

func (s *AuthorizationsSuite) fakeManifestWith(id string, revision int, registration, authMethod, extra string) string {
	return `
id: ` + id + `
revision: ` + strconv.Itoa(revision) + `
name: Fake
endpoints:
  authorize: ` + s.provider.URL + fakeprovider.PathAuthorize + `
  token: ` + s.provider.URL + fakeprovider.PathToken + `
  mcp: ` + s.provider.URL + fakeprovider.PathMCP + `
schemes: [oauth2_code]
client:
  registration: [` + registration + `]
  auth_method: ` + authMethod + `
  env: FAKE
scopes:
  list: [channels:history, chat:write]
  separator: ","
capture:
  - name: team_id
    from: token_response
    path: $.team.id
  - name: user_id
    from: token_response
    path: $.authed_user.id
identity: [team_id, user_id]
tool_sources:
  - kind: mcp
    endpoint: mcp
` + extra
}

// builtinAtFake seeds connector's manifest at revision as a built-in, as a router start with
// that file does. A built-in's id is the file name and never starts with custom_.
func (s *AuthorizationsSuite) builtinAtFake(id string, revision int, extra string) {
	s.Require().NoError(s.store.ConnectorDefinitions.Seed(context.Background(),
		fstest.MapFS{id + ".yaml": {Data: []byte(s.fakeManifest(id, revision, "operator", extra))}}))
}

// slackAtFake stores the built-in Slack manifest as a custom connector of the test's app, with its endpoints at the fake and the fake's client as the app's own.
// It drops the provider_app text and the channel block after it, which the consent never reads, and the broken revisions, which name revisions the custom connector does not have.
func (s *AuthorizationsSuite) slackAtFake() string {
	id := "custom_slack" + strings.ReplaceAll(s.utils.uuid(), "-", "")
	manifest, _, found := strings.Cut(s.slackFileAtFake(id), "\nprovider_app:\n")
	s.Require().True(found)
	manifest = brokenRevisionsBlock.ReplaceAllString(manifest, "")
	parsed, err := core.ParseManifest([]byte(manifest))
	s.Require().NoError(err)
	_, err = s.store.ConnectorDefinitions.Revise(context.Background(), s.customerID(), parsed)
	s.Require().NoError(err)
	return s.withFakeClient(id)
}

// slackBuiltInAtFake seeds the built-in slack manifest as a built-in of another id, with its
// endpoints at the fake. Stream's client is the fake's own, read from the FAKE variables.
func (s *AuthorizationsSuite) slackBuiltInAtFake() string {
	id := "slackfake" + strings.ReplaceAll(s.utils.uuid(), "-", "")
	s.Require().NoError(s.store.ConnectorDefinitions.Seed(context.Background(),
		fstest.MapFS{id + ".yaml": {Data: []byte(s.slackFileAtFake(id))}}))
	return id
}

// brokenRevisionsBlock is the broken_revisions list of a manifest file, with its entries.
var brokenRevisionsBlock = regexp.MustCompile(`(?m)^broken_revisions:\n(?:  .*\n)+`)

// seedBuiltInAs seeds a built-in manifest file (slack.yaml, hubspot.yaml) as the built-in id at the
// given revision. A registration that is not "" replaces client.registration, so a test can seed a
// revision that listed the operator. A revision may mark only earlier ones broken, so when the file
// marks this revision or a later one, the copy is seeded without its broken_revisions.
func seedBuiltInAs(t testing.TB, st *store.Store, file, id string, revision int, registration string) {
	manifest, err := core.ParseManifest([]byte(file))
	require.NoError(t, err)
	for marked := range manifest.Broken() {
		if marked >= revision {
			require.Len(t, brokenRevisionsBlock.FindAllString(file, -1), 1)
			file = brokenRevisionsBlock.ReplaceAllLiteralString(file, "")
			break
		}
	}
	for _, rewrite := range []struct{ pattern, with string }{
		{`(?m)^id: .*$`, "id: " + id},
		{`(?m)^revision: \d+$`, fmt.Sprintf("revision: %d", revision)},
	} {
		pattern := regexp.MustCompile(rewrite.pattern)
		require.Len(t, pattern.FindAllString(file, -1), 1, rewrite.pattern)
		file = pattern.ReplaceAllLiteralString(file, rewrite.with)
	}
	if registration != "" {
		file = regexp.MustCompile(`registration: \[[^\]]*\]`).ReplaceAllLiteralString(file, "registration: "+registration)
	}
	require.NoError(t, st.ConnectorDefinitions.Seed(t.Context(), fstest.MapFS{id + ".yaml": {Data: []byte(file)}}))
}

// slackFileAtFake is providers/slack.yaml under the given id, with its endpoints at the fake and
// client.env set to FAKE. It has no owners line, so these tests can make app connections to it.
func (s *AuthorizationsSuite) slackFileAtFake(id string) string {
	raw, err := fs.ReadFile(providers.FS, "slack.yaml")
	s.Require().NoError(err)
	manifest := withoutOwners(s.T(), string(raw))
	for from, to := range map[string]string{
		"\nid: slack\n": "\nid: " + id + "\n",
		"authorize: https://slack.com/oauth/v2_user/authorize": "authorize: " + s.provider.URL + fakeprovider.PathAuthorize,
		"token: https://slack.com/api/oauth.v2.user.access":    "token: " + s.provider.URL + fakeprovider.PathToken,
		"revoke: https://slack.com/api/auth.revoke":            "revoke: " + s.provider.URL + fakeprovider.PathRevoke,
		"mcp: https://mcp.slack.com/mcp":                       "mcp: " + s.provider.URL + fakeprovider.PathMCP,
		"resource: https://mcp.slack.com\n":                    "resource: " + s.provider.URL + fakeprovider.PathMCP + "\n",
		"env: SLACK\n":                                         "env: FAKE\n",
	} {
		s.Require().Equal(1, strings.Count(manifest, from), from)
		manifest = strings.Replace(manifest, from, to, 1)
	}
	return manifest
}

// hubspotFileAtFake is providers/hubspot.yaml under the given id, with its endpoints at the fake, a
// refresh margin that makes every resolve refresh and, when the file has one, client.env set to FAKE.
func (s *AuthorizationsSuite) hubspotFileAtFake(id string) string {
	raw, err := fs.ReadFile(providers.FS, "hubspot.yaml")
	s.Require().NoError(err)
	manifest := string(raw)
	for from, to := range map[string]string{
		"\nid: hubspot\n": "\nid: " + id + "\n",
		"  mcp: https://mcp.hubspot.com\n": "  mcp: " + s.provider.URL + fakeprovider.PathMCP + "\n  authorize: " +
			s.provider.URL + fakeprovider.PathAuthorize + "\n  token: " + s.provider.URL + fakeprovider.PathToken + "\n  resource: " +
			s.provider.URL + fakeprovider.PathMCP + "\n",
		"\ntool_sources:\n": "\nrefresh:\n  margin: 24h\ntool_sources:\n",
	} {
		s.Require().Equal(1, strings.Count(manifest, from), from)
		manifest = strings.Replace(manifest, from, to, 1)
	}
	// A manifest that names client.env must name the fake's, so the fake's client stands for Stream's.
	return strings.Replace(manifest, "  env: HUBSPOT\n", "  env: FAKE\n", 1)
}

// seedHubSpotAtFake seeds a hubspotFileAtFake file as a built-in.
func (s *AuthorizationsSuite) seedHubSpotAtFake(id, file string) {
	s.Require().NoError(s.store.ConnectorDefinitions.Seed(context.Background(), fstest.MapFS{id + ".yaml": {Data: []byte(file)}}))
}

// hubspotBuiltInAtFake seeds the built-in hubspot manifest as a built-in of another id, at the
// fake. Stream's client is the fake's own, read from the FAKE variables, which the manifest at
// the latest revision does not name.
func (s *AuthorizationsSuite) hubspotBuiltInAtFake() string {
	id := s.hubspotFakeID()
	s.seedHubSpotAtFake(id, s.hubspotFileAtFake(id))
	return id
}

// hubspotFakeID is a new id for a built-in at the fake that takes hubspot's manifest.
func (s *AuthorizationsSuite) hubspotFakeID() string {
	return "hubspotfake" + strings.ReplaceAll(s.utils.uuid(), "-", "")
}

// seedHubSpotRevisionAtFake seeds an earlier revision (1 to 3) of hubspot as the built-in id: the
// latest file with the operator back in client.registration and client.env named, which is what
// those revisions said.
func (s *AuthorizationsSuite) seedHubSpotRevisionAtFake(id string, revision int) {
	file := s.hubspotFileAtFake(id)
	const authMethod = "auth_method: client_secret_post\n"
	s.Require().Equal(1, strings.Count(file, authMethod))
	file = strings.Replace(file, authMethod, authMethod+"  env: FAKE\n", 1)
	seedBuiltInAs(s.T(), s.store, file, id, revision, "[operator, customer]")
}

// ownerChecked stores a connector of the test's app at the fake that reads who consented from
// the id_token (fakeprovider.OpenID), as an internal connector does, with extra appended, and turns the
// fake's id_token on.
func (s *AuthorizationsSuite) ownerChecked(extra string) string {
	s.provider.Use(fakeprovider.OpenID)
	id := "custom_fake" + strings.ReplaceAll(s.utils.uuid(), "-", "")
	manifest, err := core.ParseManifest([]byte(`
id: ` + id + `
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
  list: [mcp, openid]
capture:
  - name: sub
    from: id_token
    path: $.sub
  - name: email
    from: id_token
    path: $.email
  - name: email_verified
    from: id_token
    path: $.email_verified
    optional: true
identity: [sub]
tool_sources:
  - kind: mcp
    endpoint: mcp
` + extra))
	s.Require().NoError(err)
	// Where a refused consent's tokens are revoked, for a manifest that opts in.
	manifest.Endpoints["revoke"] = s.provider.URL + fakeprovider.PathRevoke
	_, err = s.store.ConnectorDefinitions.Revise(context.Background(), s.customerID(), manifest)
	s.Require().NoError(err)
	return s.withFakeClient(id)
}

// ownersConnection is owner's connection to connector, made by the app's backend acting for them.
func (s *AuthorizationsSuite) ownersConnection(connector string, owner *testClient) string {
	backend := s.serverClient.actingFor(owner)
	var created Connection
	s.Require().Equal(http.StatusCreated, backend.do(http.MethodPost, "/v1/agents/connections", userOwned(connector, owner), &created))
	return created.ID
}

// finishAs is owner's backend starting a consent for their connection, and whoever is signed
// in at the provider finishing it in a browser: where the callback sent the browser.
func (s *AuthorizationsSuite) finishAs(owner *testClient, id string) string {
	return s.finishAsWithEmail(owner, id, "")
}

// finishAsWithEmail is finishAs passing email in the AuthorizationRequest body when non-empty.
func (s *AuthorizationsSuite) finishAsWithEmail(owner *testClient, id, email string) string {
	b, callback := s.startedAsWithEmail(owner, id, email)
	return b.finish(callback).Header.Get("Location")
}

// startedAsWithEmail is owner's backend starting a consent for their connection, passing email in the
// AuthorizationRequest body when non-empty, and the browser and callback of whoever is signed in at the provider
// approving it.
func (s *AuthorizationsSuite) startedAsWithEmail(owner *testClient, id, email string) (*browser, *url.URL) {
	var body any
	if email != "" {
		body = AuthorizationRequest{Email: email}
	}
	var started Authorization
	s.Require().Equal(http.StatusCreated, s.serverClient.actingFor(owner).do(http.MethodPost,
		"/v1/agents/connections/"+id+"/authorizations", body, &started))
	b := s.browser()
	return b, s.consent(b.handOff(started))
}

// assertNothingStored is a connection a consent left as it was made: pending, with no
// credentials, no account and no grant.
func (s *AuthorizationsSuite) assertNothingStored(id string) {
	stored, err := s.store.ConnectorConnections.Get(context.Background(), s.customerID(), id)
	s.Require().NoError(err)
	s.Equal(store.ConnectionPending, stored.Status)
	s.Empty(stored.CredentialsSealed)
	s.Empty(stored.AccountID)
	s.Empty(stored.Metadata)
	s.Empty(s.connectorAudit(id))
}

// start is the app's backend starting a consent.
func (s *AuthorizationsSuite) start(id string) Authorization {
	var started Authorization
	s.Require().Equal(http.StatusCreated, s.serverClient.do(http.MethodPost, "/v1/agents/connections/"+id+"/authorizations", nil, &started))
	return started
}

// refuse is a consent the provider sends back with error code, and the error_description
// describe returns for the callback's query, which it may also change.
func (s *AuthorizationsSuite) refuse(id, code string, describe func(url.Values) string) *http.Response {
	alice := s.browser()
	authorize := alice.handOff(s.start(id))
	s.provider.Use(fakeprovider.CommaScopes, fakeprovider.ConsentDenied)
	callback := s.consent(authorize)
	query := callback.Query()
	query.Set("error", code)
	query.Set("error_description", describe(query))
	callback.RawQuery = query.Encode()
	response := alice.get(callback.String())
	s.Require().Equal(http.StatusFound, response.StatusCode)
	return response
}

// connect is a whole consent that ends connected.
func (s *AuthorizationsSuite) connect(id string) {
	b := s.browser()
	s.Require().Equal(s.landing(id, consentConnected), b.finish(s.consent(b.handOff(s.start(id)))).Header.Get("Location"))
}

// consent is the person at the provider approving: the callback the provider sends the
// browser back to.
func (s *AuthorizationsSuite) consent(authorize string) *url.URL {
	callback, err := s.provider.Consent(authorize)
	s.Require().NoError(err)
	s.Require().True(strings.HasPrefix(callback.String(), consentPublicURL+ConnectorCallbackPath+"?"), callback.String())
	return callback
}

func (s *AuthorizationsSuite) get(id string) Connection {
	var connection Connection
	s.Require().Equal(http.StatusOK, s.serverClient.do(http.MethodGet, "/v1/agents/connections/"+id, nil, &connection))
	return connection
}

func (s *AuthorizationsSuite) getAs(owner *testClient, id string) Connection {
	var connection Connection
	s.Require().Equal(http.StatusOK, s.serverClient.actingFor(owner).do(http.MethodGet, "/v1/agents/connections/"+id, nil, &connection))
	return connection
}

// landing is where the callback sends the browser for a consent that ended as status.
func (s *AuthorizationsSuite) landing(id, status string) string {
	return consentDashboard + "?" + url.Values{"connection_id": {id}, "status": {status}}.Encode()
}

func (s *AuthorizationsSuite) body(response *http.Response) string {
	defer response.Body.Close()
	read, err := readAll(response)
	s.Require().NoError(err)
	return string(read)
}

// browser is one person's browser: a cookie jar of its own, redirects not followed, and
// router.example reached at the suite's listener.
type browser struct {
	suite    *RouterSuite
	provider *fakeprovider.Server
	jar      *cookiejar.Jar
	client   *http.Client
}

func (s *AuthorizationsSuite) browser() *browser {
	return newBrowser(&s.RouterSuite, s.provider)
}

// newBrowser is a browser for a suite whose consents go to provider.
func newBrowser(s *RouterSuite, provider *fakeprovider.Server) *browser {
	jar, err := cookiejar.New(nil)
	s.Require().NoError(err)
	listener := s.server.Listener.Addr().String()
	return &browser{suite: s, provider: provider, jar: jar, client: &http.Client{
		Jar: jar,
		Transport: roundTripper(func(r *http.Request) (*http.Response, error) {
			sent := r.Clone(r.Context())
			sent.URL.Scheme, sent.URL.Host, sent.Host = "http", listener, ""
			return http.DefaultTransport.RoundTrip(sent)
		}),
		CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse },
	}}
}

// handOff is the launch page in this browser: it posts the handoff token from the router's
// own origin, as its fetch does, and returns the provider's authorize URL.
func (b *browser) handOff(started Authorization) string {
	response := b.post(started.LaunchURL, consentPublicURL, map[string]string{"handoff_token": started.HandoffToken})
	b.suite.Require().Equal(http.StatusOK, response.StatusCode)
	var answered struct {
		AuthorizationURL string `json:"authorization_url"`
	}
	defer response.Body.Close()
	b.suite.Require().NoError(json.NewDecoder(response.Body).Decode(&answered))
	b.suite.Require().True(strings.HasPrefix(answered.AuthorizationURL, b.provider.URL+fakeprovider.PathAuthorize+"?"))
	return answered.AuthorizationURL
}

// finish is the provider's redirect arriving in this browser.
func (b *browser) finish(callback *url.URL) *http.Response {
	response := b.get(callback.String())
	response.Body.Close()
	return response
}

func (b *browser) get(address string) *http.Response {
	response, err := b.client.Get(address)
	b.suite.Require().NoError(err)
	return response
}

func (b *browser) post(address, origin string, body any) *http.Response {
	encoded, err := json.Marshal(body)
	b.suite.Require().NoError(err)
	request, err := http.NewRequest(http.MethodPost, address, bytes.NewReader(encoded))
	b.suite.Require().NoError(err)
	request.Header.Set("Content-Type", "application/json")
	request.Header.Set("Origin", origin)
	response, err := b.client.Do(request)
	b.suite.Require().NoError(err)
	return response
}

// lines are the lines of l with message that name connection.
func (l *lockedLog) lines(message, connection string) []string {
	var found []string
	for line := range strings.Lines(l.String()) {
		if strings.Contains(line, `msg="`+message+`"`) && strings.Contains(line, " connection="+connection+" ") {
			found = append(found, line)
		}
	}
	return found
}

// linesOfConnector are the lines of l with message that name connector.
func (l *lockedLog) linesOfConnector(message, connector string) []string {
	var found []string
	for line := range strings.Lines(l.String()) {
		if strings.Contains(line, `msg="`+message+`"`) && strings.Contains(line, " connector="+connector+" ") {
			found = append(found, line)
		}
	}
	return found
}

// gaveUpReading are the lines of l that say a delete of connector gave up reading its grants.
func (l *lockedLog) gaveUpReading(connector string) []string {
	return l.linesOfConnector("a connector delete gave up reading the connector's grants", connector)
}

// accessLine is the access line of the request sent under requestID. It is logged once the answer
// is written, so it is waited for.
func (l *lockedLog) accessLine(t *testing.T, requestID string) string {
	var found string
	require.Eventually(t, func() bool {
		for line := range strings.Lines(l.String()) {
			if strings.Contains(line, "served a request") && strings.Contains(line, "request_id="+requestID) {
				found = line
			}
		}
		return found != ""
	}, 5*time.Second, 5*time.Millisecond, "no access line for "+requestID)
	return found
}

// line is the one line of l with message that names connection.
func (l *lockedLog) line(t *testing.T, message, connection string) string {
	found := l.lines(message, connection)
	require.Len(t, found, 1, "one line %q for %s", message, connection)
	return found[0]
}

type roundTripper func(*http.Request) (*http.Response, error)

func (f roundTripper) RoundTrip(r *http.Request) (*http.Response, error) { return f(r) }

// loopbackOrPublic lets the fake provider's loopback address through and nothing else that
// egress would refuse, as oauth2code's own suite does.
func loopbackOrPublic(ctx context.Context, raw string) error {
	if u, err := url.Parse(raw); err == nil {
		if ip, err := netip.ParseAddr(u.Hostname()); err == nil && ip.IsLoopback() && u.User == nil {
			return nil
		}
	}
	return egress.ValidatePublicHTTPSURL(ctx, raw)
}

// AuthorizationsWithoutAPublicURLSuite is a router that was never told where it is
// reachable, as ROUTER_PUBLIC_URL unset leaves it.
type AuthorizationsWithoutAPublicURLSuite struct {
	RouterSuite
	logged *lockedLog
}

func TestAuthorizationsWithoutAPublicURLSuite(t *testing.T) {
	runSuite(t, new(AuthorizationsWithoutAPublicURLSuite))
}

func (s *AuthorizationsWithoutAPublicURLSuite) SetupSuite() {
	s.logged = &lockedLog{}
	s.logs = s.logged
	s.connectors = core.Registry{Schemes: map[string]core.Scheme{oauth2code.Name: namedScheme(oauth2code.Name)}}
	s.RouterSuite.SetupSuite()
	s.Require().NoError(s.store.ConnectorDefinitions.Seed(context.Background(), providers.FS))
}

func (s *AuthorizationsWithoutAPublicURLSuite) SetupTest() {
	s.useApp(s.data.createApp())
}

func (s *AuthorizationsWithoutAPublicURLSuite) TestAConsentIsRefusedWhenItStartsNotWhenItComesBack() {
	var created Connection
	s.Require().Equal(http.StatusCreated, s.serverClient.do(http.MethodPost, "/v1/agents/connections", appOwned("linear"), &created))

	status, failure := s.serverClient.failure(http.MethodPost, "/v1/agents/connections/"+created.ID+"/authorizations", nil)

	s.Equal(http.StatusBadRequest, status)
	s.Equal("this deployment cannot start consents", failure,
		"nothing of the public URL, which only the operator sets")
	var attempts int
	s.Require().NoError(s.store.GlobalDB().QueryRowContext(context.Background(),
		"SELECT count(*) FROM connector_authorization_attempts WHERE connection_id = ?", created.ID).Scan(&attempts))
	s.Zero(attempts, "no attempt waits for a callback that could never arrive")
}

// Defect: a consent refused because the router does not know where it is reachable logged as a
// bare not_configured, with no connector and no reason.
func (s *AuthorizationsWithoutAPublicURLSuite) TestARefusedConsentLogsItsConnectorAndWhy() {
	var created Connection
	s.Require().Equal(http.StatusCreated, s.serverClient.do(http.MethodPost, "/v1/agents/connections", appOwned("linear"), &created))
	id := s.utils.uuid()

	status, _ := s.serverClient.with(RequestIDHeader, id).call(http.MethodPost, "/v1/agents/connections/"+created.ID+"/authorizations", nil)

	s.Equal(http.StatusBadRequest, status)
	line := s.logged.accessLine(s.T(), id)
	s.Contains(line, " connector=linear ")
	s.Contains(line, ` error="the deployment has no public URL for consents" `)
}

func (s *AuthorizationsWithoutAPublicURLSuite) TestAConnectorShowsNoRedirectURI() {
	var linear Connector
	s.Require().Equal(http.StatusOK, s.serverClient.do(http.MethodGet, "/v1/agents/connectors/linear", nil, &linear))

	s.Empty(linear.RedirectURI, "no consent can start, so there is nothing to register")
}

func (s *AuthorizationsWithoutAPublicURLSuite) TestThereIsNoClientMetadataDocument() {
	status, failure := s.unauthenticatedClient.failure(http.MethodGet, ConnectorClientMetadataPath, nil)

	s.Equal(http.StatusNotFound, status)
	s.Equal("this deployment has no client metadata document", failure, "anyone may ask, and only the operator sets the public URL")
}

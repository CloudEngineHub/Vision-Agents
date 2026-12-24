//go:build integration

package api

import (
	"bytes"
	"context"
	"crypto/rand"
	"encoding/json"
	"fmt"
	"io"
	"io/fs"
	"maps"
	"net/http"
	"net/http/httptest"
	"net/url"
	"regexp"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/uptrace/bun"

	"github.com/GetStream/Vision-Agents/acceleration/internal/appkeys"
	"github.com/GetStream/Vision-Agents/acceleration/internal/appkeys/appkeystest"
	"github.com/GetStream/Vision-Agents/acceleration/internal/connectors/core"
	"github.com/GetStream/Vision-Agents/acceleration/internal/connectors/fakeprovider"
	"github.com/GetStream/Vision-Agents/acceleration/internal/connectors/providers"
	"github.com/GetStream/Vision-Agents/acceleration/internal/connectors/schemes/oauth2code"
	"github.com/GetStream/Vision-Agents/acceleration/internal/connectors/slackapps"
	"github.com/GetStream/Vision-Agents/acceleration/internal/connectors/verifiers/hmacheader"
	"github.com/GetStream/Vision-Agents/acceleration/internal/errcode"
	"github.com/GetStream/Vision-Agents/acceleration/internal/quote"
	"github.com/GetStream/Vision-Agents/acceleration/internal/session"
	"github.com/GetStream/Vision-Agents/acceleration/internal/store"
)

// providerAppPublicURL is the router's public URL in ConnectorProviderAppsSuite: https, as
// Slack's request and redirect URLs must be. Nothing dials it.
const providerAppPublicURL = "https://router.example"

// ConnectorProviderAppsSuite is the customer's Slack app the router creates, keeps and
// deletes, against one fake Slack for the whole suite, and Stream's own app set for a
// customer by staff. The built-in slack connector (client.registration [managed, operator])
// is seeded; each test has an app of its own. The operator's Slack app is in the router's
// environment, as SLACK_BOT_MCP_*.
type ConnectorProviderAppsSuite struct {
	RouterSuite
	slack *fakeprovider.Server
	// environment is the router's environment: the operator's own Slack app.
	environment map[string]string
	staff       *testClient
	// logged is what the router logged, for the line a configuration token that was lost leaves.
	logged    *lockedLog
	queryHook *providerQueryHook
}

func TestConnectorProviderAppsSuite(t *testing.T) {
	runSuite(t, &ConnectorProviderAppsSuite{RouterSuite: RouterSuite{database: "connector_provider_apps"}})
}

// SetupSuite builds oauth2_code with the router's own client lookup (ConnectorClients), so a
// consent finds the managed record this suite's PUT writes, and the operator's client in the
// environment otherwise. Its endpoints are slack.com's, which a consent's start never dials,
// so PublicEndpoint lets them through without resolving them.
func (s *ConnectorProviderAppsSuite) SetupSuite() {
	s.slack = fakeprovider.New(s.T())
	s.environment = map[string]string{
		"SLACK_BOT_MCP_APP_ID":         "A" + strings.ToUpper(strings.ReplaceAll(s.utils.uuid(), "-", ""))[20:],
		"SLACK_BOT_MCP_CLIENT_ID":      "operator-client-" + s.utils.uuid(),
		"SLACK_BOT_MCP_CLIENT_SECRET":  "operator-secret-" + s.utils.uuid(),
		"SLACK_BOT_MCP_SIGNING_SECRET": "operator-signing-" + s.utils.uuid(),
	}
	getenv := func(name string) string { return s.environment[name] }
	scheme, err := oauth2code.New(oauth2code.Config{
		HTTP: s.slack.Client(),
		Clients: func(ctx context.Context, ref core.ConnectionRef, m core.ResolvedManifest, registration core.ClientRegistrationMethod) (oauth2code.Client, bool, error) {
			return ConnectorClients(s.store, s.sealer, nil, getenv)(ctx, ref, m, registration)
		},
		PublicEndpoint: func(context.Context, string) error { return nil },
	})
	s.Require().NoError(err)
	// hmac_header verifies the app's events on the provider app route, as the router registers it.
	verifier := hmacheader.New()
	s.connectors = core.Registry{
		Schemes:   map[string]core.Scheme{oauth2code.Name: scheme},
		Verifiers: map[string]core.Verifier{verifier.Name(): verifier},
	}
	s.logged = &lockedLog{}
	s.logs = s.logged
	s.queryHook = &providerQueryHook{}
	s.queryHooks = append(s.queryHooks, s.queryHook)
	s.slackApps, err = slackapps.New(slackapps.Config{HTTP: s.slack.Client(), BaseURL: s.slack.URL + fakeprovider.PathSlackAPI})
	s.Require().NoError(err)
	s.operatorApps = ConnectorOperatorApps(getenv)
	s.publicURL = providerAppPublicURL
	s.RouterSuite.SetupSuite()
	s.Require().NoError(s.store.ConnectorDefinitions.Seed(context.Background(), providers.FS))
	s.staff = s.staffClient()
}

func (s *ConnectorProviderAppsSuite) SetupTest() {
	s.useApp(s.data.createApp())
	s.slack.Use()
}

func (s *ConnectorProviderAppsSuite) TestOnlyTheAppsBackendMayCreateTheProviderApp() {
	s.assertPosture(serverOnly, func(as *testClient) int {
		return as.do(http.MethodPut, providerAppPath("slack_bot"), s.withToken("Acme"), nil)
	})
}

func (s *ConnectorProviderAppsSuite) TestAnUnknownConnectorIsNotFound() {
	status, failure := s.serverClient.failure(http.MethodPut, providerAppPath("custom_nobody"), s.withToken("Acme"))

	s.Equal(http.StatusNotFound, status)
	s.Equal(`the connector with ID "custom_nobody" does not exist`, failure)
}

// The control: when the store fails to read the connector, the PUT answers 500 and Slack is not
// asked.
func (s *ConnectorProviderAppsSuite) TestAConnectorThatCannotBeReadAnswersInternalErrorAndCreatesNothing() {
	before := len(s.slack.SlackApps())
	s.failFirstQueries(definitionsTable, 1)

	status, failure := s.serverClient.failureDetail(http.MethodPut, providerAppPath("slack_bot"), s.withToken("Acme"))

	s.Equal(http.StatusInternalServerError, status)
	s.Equal(internalFailure, failure)
	s.Equal(before, len(s.slack.SlackApps()), "nothing created at Slack")
}

// providerAppSave is what the store's save of a provider app record says in a query, for
// failFirstQueries.
const providerAppSave = `INSERT INTO "connector_oauth_clients"`

// The control: a store failure when the record is saved is a 500, not the 404 of a connector the
// app cannot see, and the app Slack made is deleted.
func (s *ConnectorProviderAppsSuite) TestAProviderAppRecordThatCannotBeSavedAnswersInternalErrorAndDeletesTheApp() {
	before := len(s.slack.SlackApps())
	s.failFirstQueries(providerAppSave, 1)

	status, failure := s.serverClient.failureDetail(http.MethodPut, providerAppPath("slack_bot"), s.withToken("Acme"))

	s.Equal(http.StatusInternalServerError, status)
	s.Equal(internalFailure, failure)
	all := s.slack.SlackApps()
	s.Require().Len(all, before+1)
	s.True(all[before].Deleted, "the app Slack made is deleted")
	s.Zero(all[before].Updates, "the app never had a request URL that no record serves")
}

// The control for the staff PUT: the same store failure is a 500, not a 404.
func (s *ConnectorProviderAppsSuite) TestStaffSettingStreamsAppWhoseRecordCannotBeSavedAnswersInternalError() {
	s.failFirstQueries(providerAppSave, 1)

	status, failure := s.staff.failureDetail(http.MethodPut, operatorAppPath(s.customerID()), nil)

	s.Equal(http.StatusInternalServerError, status)
	s.Equal(internalFailure, failure)
	_, err := s.store.ConnectorOAuthClients.Get(context.Background(), s.customerID(), "slack_bot")
	s.ErrorIs(err, store.ErrNoConnectorOAuthClient)
}

// A PUT whose app loses internal_connectors while Slack creates the app answers 404, as for an
// unknown connector. The app Slack made is deleted.
func (s *ConnectorProviderAppsSuite) TestAPutWhoseAppLosesTheConnectorDuringTheCreateIsNotFoundAndDeletesTheApp() {
	s.useInternalApp()
	connector := s.internalBuiltin()
	s.onSlackRoundTrip(func(base http.RoundTripper, r *http.Request) (*http.Response, error) {
		resp, err := base.RoundTrip(r)
		if strings.HasSuffix(r.URL.Path, "apps.manifest.create") {
			s.dropInternalConnectors()
		}
		return resp, err
	})
	before := len(s.slack.SlackApps())

	status, failure := s.serverClient.failureDetail(http.MethodPut, providerAppPath(connector), s.withToken("Acme"))

	s.Equal(http.StatusNotFound, status)
	s.Equal(connectorNotFound(connector), failure)
	all := s.slack.SlackApps()
	s.Require().Len(all, before+1)
	s.True(all[before].Deleted, "the app Slack made is deleted")
}

func (s *ConnectorProviderAppsSuite) TestAPublicURLThatIsNotHTTPSIsRefusedInFixedWords() {
	public := s.router.publicURL
	s.T().Cleanup(func() { s.router.publicURL = public })
	s.router.publicURL = "http://router.example"

	status, failure := s.serverClient.failure(http.MethodPut, providerAppPath("slack_bot"), s.withToken("Acme"))

	s.Equal(http.StatusBadRequest, status)
	s.Equal("this deployment cannot create provider apps", failure,
		"nothing of the public URL, which only the operator sets")
}

func (s *ConnectorProviderAppsSuite) TestMalformedAppIDOnUpdateDoesNotLeakDeploymentURL() {
	s.create("Acme")
	badAppID := "A%zz-" + rand.Text()[:6]
	_, err := s.store.GlobalDB().ExecContext(s.T().Context(),
		"UPDATE connector_oauth_clients SET provider_app_id = ?, events_id = NULL WHERE customer_id = ? AND connector_id = 'slack_bot'",
		badAppID, s.customerID())
	s.Require().NoError(err)

	public := s.router.publicURL
	s.T().Cleanup(func() { s.router.publicURL = public })
	// We use a valid public HTTPS URL so badAppID reaches applyProviderAppManifest and parseBaseURL rejects "%".
	// The record has no events id, so its URL ends with badAppID.
	s.router.publicURL = "https://internal.corp:8443/prefix"

	status, body := s.serverClient.call(http.MethodPut, providerAppPath("slack_bot"), ConnectorProviderAppRequest{Name: "Acme"})

	s.assertInvalidManifestURLResponse(body, status,
		"internal.corp", "8443", "prefix", badAppID, "slackapps")
}

func (s *ConnectorProviderAppsSuite) TestQueryAppIDOnUpdateDoesNotLeakDeploymentURL() {
	s.create("Acme")
	badAppID := "A123-" + rand.Text()[:6] + "?secret=1"
	_, err := s.store.GlobalDB().ExecContext(s.T().Context(),
		"UPDATE connector_oauth_clients SET provider_app_id = ?, events_id = NULL WHERE customer_id = ? AND connector_id = 'slack_bot'",
		badAppID, s.customerID())
	s.Require().NoError(err)

	public := s.router.publicURL
	s.T().Cleanup(func() { s.router.publicURL = public })
	s.router.publicURL = "https://internal.corp:8443/prefix"

	status, body := s.serverClient.call(http.MethodPut, providerAppPath("slack_bot"), ConnectorProviderAppRequest{Name: "Acme"})

	s.assertInvalidManifestURLResponse(body, status, "internal.corp", "8443", "prefix", badAppID, "secret", "slackapps")
}

func (s *ConnectorProviderAppsSuite) TestInvalidIPRangeAnswersExactInvalidRequest() {
	sent := s.withToken("Acme")
	sent.AllowedIPAddressRanges = []string{"router.example"}

	status, body := s.serverClient.call(http.MethodPut, providerAppPath("slack_bot"), sent)

	s.assertInvalidRequestDetail(body, status, `the value "router.example" in allowed_ip_address_ranges is not an IP address or a CIDR range`)
}

func (s *ConnectorProviderAppsSuite) TestConnectorWithMoreThanHundredEventsAnswersInvalidRequestWithoutPackagePrefix() {
	id := s.slackConnectorWithSubscriptions(101)
	appsBefore := len(s.slack.SlackApps())
	rotationsBefore := s.slack.ConfigTokenRotations()

	status, body := s.serverClient.call(http.MethodPut, providerAppPath(id), s.withToken("Acme"))

	s.assertInvalidRequestDetail(body, status, fmt.Sprintf("the connector with ID %q subscribes to 101 events, more than Slack's limit of 100: set 100 or fewer in channel.subscriptions", id))
	s.NotContains(string(body), "slackapps:")
	s.Equal(appsBefore, len(s.slack.SlackApps()), "no Slack app is created")
	s.Equal(rotationsBefore, s.slack.ConfigTokenRotations(), "no config token is rotated")
	_, err := s.store.ConnectorOAuthClients.Get(s.T().Context(), s.customerID(), id)
	s.ErrorIs(err, store.ErrNoConnectorOAuthClient, "no OAuth client row is stored")
	_, err = s.store.ConnectorConfigTokens.Get(s.T().Context(), s.customerID(), id)
	s.ErrorIs(err, store.ErrNoConnectorConfigToken, "no config token row is stored")
}

func (s *ConnectorProviderAppsSuite) TestDeletedSlackAppWithLongIDBoundsIDInConflictError() {
	s.create("Acme")
	longAppID := "A" + strings.Repeat("x", quote.Limit+50)
	_, err := s.store.GlobalDB().ExecContext(s.T().Context(),
		"UPDATE connector_oauth_clients SET provider_app_id = ? WHERE customer_id = ? AND connector_id = 'slack_bot'",
		longAppID, s.customerID())
	s.Require().NoError(err)

	status, body := s.serverClient.call(http.MethodPut, providerAppPath("slack_bot"), ConnectorProviderAppRequest{Name: "Acme"})

	s.Equal(http.StatusConflict, status, string(body))
	var answered ErrorResponse
	s.Require().NoError(json.Unmarshal(body, &answered))
	s.Equal(ErrorDetail{
		Type:    ErrorTypeConflict,
		Code:    errcode.Conflict,
		Message: fmt.Sprintf("Slack has no app with ID %q: delete the provider app, then create it again", quote.Value(longAppID)),
		DocURL:  "https://getstream.io/agents/docs/api/errors/#conflict",
	}, answered.Error)
	s.NotContains(string(body), longAppID)
}

func (s *ConnectorProviderAppsSuite) TestProviderAppConflictWithLongConnectorIDBoundsIDInError() {
	id := "custom_slack_" + strings.ReplaceAll(s.utils.uuid(), "-", "") + "_" + strings.Repeat("x", quote.Limit)
	s.reviseSlackConnector(id)
	s.Require().NoError(s.insertCustomerOAuthClientFor(s.T().Context(), id))

	status, body := s.serverClient.call(http.MethodPut, providerAppPath(id), s.withToken("Acme"))

	s.Equal(http.StatusConflict, status, string(body))
	var answered ErrorResponse
	s.Require().NoError(json.Unmarshal(body, &answered))
	s.Equal(ErrorTypeConflict, answered.Error.Type)
	s.Equal(errcode.Conflict, answered.Error.Code)
	s.Equal(fmt.Sprintf("the OAuth client of the connector with ID %q has the registration %q: delete the OAuth client first",
		quote.Value(id), core.ClientCustomer), answered.Error.Message)
	s.NotContains(string(body), id)
}

func (s *ConnectorProviderAppsSuite) TestOnlyTheAppsBackendMayDeleteTheProviderApp() {
	s.assertPosture(serverOnly, func(as *testClient) int {
		// Created by the first call, kept by the ones a caller was refused.
		s.Require().Contains([]int{http.StatusCreated, http.StatusOK},
			s.serverClient.do(http.MethodPut, providerAppPath("slack_bot"), s.withToken("Acme"), nil))
		return as.do(http.MethodDelete, providerAppPath("slack_bot"), nil, nil)
	})
}

func (s *ConnectorProviderAppsSuite) TestConnectingSlackCreatesOneAppNamedForTheCustomer() {
	name := "Acme " + s.utils.uuid()[:8]

	created := s.create(name)

	app := s.slackApp(created.ProviderAppID)
	s.Equal(ConnectorProviderApp{
		ConnectorID: "slack_bot", Registration: ConnectorClientRegistrationMethod(core.ClientManaged),
		ProviderAppID: app.AppID, ClientID: app.ClientID, CreatedAt: created.CreatedAt, UpdatedAt: created.UpdatedAt,
	}, created)
	var manifest slackapps.Manifest
	s.Require().NoError(json.Unmarshal(app.Manifest, &manifest))
	s.Equal(name, manifest.DisplayInformation.Name)
	s.True(manifest.Settings.TokenRotationEnabled)
	s.Equal([]string{providerAppPublicURL + ConnectorCallbackPath}, manifest.OAuthConfig.RedirectURLs)
	s.Require().NotNil(manifest.Settings.EventSubscriptions, "the events URL is set once the record is saved")
	events := s.eventsIDOf("slack_bot")
	s.Equal(providerAppPublicURL+eventsPath("slack_bot", events), manifest.Settings.EventSubscriptions.RequestURL)
	s.Equal([]string{"message.channels", "message.im", "tokens_revoked"}, manifest.Settings.EventSubscriptions.BotEvents,
		"slack_bot.yaml's channel.subscriptions")
	s.Equal(1, app.Updates, "created without the URL, then updated with it")

	record, signing, err := ProviderApp(context.Background(), s.store, s.sealer, nil, "slack_bot", events)
	s.Require().NoError(err)
	s.Equal(s.customerID(), record.CustomerID, "the app's events reach this customer")
	s.Equal(app.SigningSecret, signing)
	_, _, err = ProviderApp(context.Background(), s.store, s.sealer, nil, "slack_bot", app.AppID)
	s.ErrorIs(err, store.ErrNoConnectorOAuthClient, "the URL that ends with the app id serves no new record")
	client, found, err := s.lookup(core.ClientManaged)
	s.Require().NoError(err)
	s.True(found)
	s.Equal(oauth2code.Client{ID: app.ClientID, Secret: app.ClientSecret}, client)
}

func (s *ConnectorProviderAppsSuite) TestASecondPutReturnsTheSameAppAndCreatesNoOther() {
	created := s.create("Acme")
	before := len(s.slack.SlackApps())

	var again ConnectorProviderApp
	status := s.serverClient.do(http.MethodPut, providerAppPath("slack_bot"), ConnectorProviderAppRequest{Name: "Acme renamed"}, &again)

	s.Require().Equal(http.StatusOK, status)
	s.Equal(created.ProviderAppID, again.ProviderAppID)
	s.Equal(before, len(s.slack.SlackApps()), "no second app at Slack")
	app := s.slackApp(created.ProviderAppID)
	s.Equal(2, app.Updates, "the manifest is applied again")
	s.Contains(string(app.Manifest), "Acme renamed")
}

// A record saved before events ids has no events id. A PUT that updates its app keeps the
// request URL that ends with the app id, so the events Slack already sends still arrive.
// Defect caught: the update giving the app a URL that no record serves.
func (s *ConnectorProviderAppsSuite) TestAnUpdateOfAnAppSavedBeforeEventsIDsKeepsTheRequestURLThatEndsWithItsID() {
	created := s.create("Acme")
	_, err := s.store.GlobalDB().ExecContext(context.Background(),
		"UPDATE connector_oauth_clients SET events_id = NULL WHERE customer_id = ? AND connector_id = 'slack_bot'", s.customerID())
	s.Require().NoError(err)

	s.Require().Equal(http.StatusOK, s.serverClient.do(http.MethodPut, providerAppPath("slack_bot"), ConnectorProviderAppRequest{Name: "Acme"}, nil))

	app := s.slackApp(created.ProviderAppID)
	s.Equal(2, app.Updates)
	var manifest slackapps.Manifest
	s.Require().NoError(json.Unmarshal(app.Manifest, &manifest))
	s.Equal(providerAppPublicURL+eventsPath("slack_bot", app.AppID), manifest.Settings.EventSubscriptions.RequestURL)
	record, err := s.store.ConnectorOAuthClients.Get(context.Background(), s.customerID(), "slack_bot")
	s.Require().NoError(err)
	s.Empty(record.EventsID, "the update moves the record to no other URL")
	challenge := "challenge-" + s.utils.uuid()
	status, answer := s.slack.Deliver(s.eventsURL("slack_bot", app.AppID), app.SigningSecret,
		[]byte(`{"type":"url_verification","challenge":"`+challenge+`"}`), 0)
	s.Equal(http.StatusOK, status, answer)
	s.Equal(challenge, answer)
}

// Slack creates the app with no request URL, and the router sets it only after the record is
// saved. When that update fails, the app points nowhere, and the next PUT points it at the URL
// of the record already saved. Defect caught: a URL set before the record exists, or a second
// events id made by the retry.
func (s *ConnectorProviderAppsSuite) TestAFailedRequestURLUpdateLeavesTheAppWithoutOneUntilTheNextPut() {
	before := len(s.slack.SlackApps())
	failing := true
	s.onSlackRoundTrip(func(base http.RoundTripper, r *http.Request) (*http.Response, error) {
		if failing && strings.HasSuffix(r.URL.Path, "apps.manifest.update") {
			return slackInternalErrorResponse(r), nil
		}
		return base.RoundTrip(r)
	})

	status, failure := s.serverClient.failure(http.MethodPut, providerAppPath("slack_bot"), s.withToken("Acme"))

	s.Equal(http.StatusServiceUnavailable, status)
	s.Equal(`Slack refused the call apps.manifest.update with the error "internal_error"`, failure)
	all := s.slack.SlackApps()
	s.Require().Len(all, before+1)
	s.False(all[before].Deleted, "the recorded app stays")
	s.Zero(all[before].Updates, "the app has no request URL")
	events := s.eventsIDOf("slack_bot")

	failing = false
	s.Require().Equal(http.StatusOK, s.serverClient.do(http.MethodPut, providerAppPath("slack_bot"), ConnectorProviderAppRequest{Name: "Acme"}, nil))

	app := s.slackApp(all[before].AppID)
	var manifest slackapps.Manifest
	s.Require().NoError(json.Unmarshal(app.Manifest, &manifest))
	s.Equal(providerAppPublicURL+eventsPath("slack_bot", events), manifest.Settings.EventSubscriptions.RequestURL)
	s.Equal(events, s.eventsIDOf("slack_bot"), "the retry keeps the events id")
}

// A connector without a channel reads no events, so the app the router creates for it gets no
// request URL. Defect caught: a request URL set for a connector whose events no route reads.
func (s *ConnectorProviderAppsSuite) TestAnAppForAConnectorWithoutAChannelGetsNoRequestURL() {
	id := s.customSlackConnector(func(manifest *core.Manifest) { manifest.Channel = nil })

	var created ConnectorProviderApp
	s.Require().Equal(http.StatusCreated, s.serverClient.do(http.MethodPut, providerAppPath(id), s.withToken("Acme"), &created))

	var applied slackapps.Manifest
	s.Require().NoError(json.Unmarshal(s.slackApp(created.ProviderAppID).Manifest, &applied))
	s.Nil(applied.Settings.EventSubscriptions)
}

func (s *ConnectorProviderAppsSuite) TestTwoFirstPutsAtOnceCreateOneApp() {
	// Each PUT rotates the token it sent first, slowly, so without the lock both would find
	// no app and create one.
	s.slack.Use(fakeprovider.SlowConfigRotation)
	before := len(s.slack.SlackApps())

	statuses := s.concurrently(s.withToken("Acme"), s.withToken("Acme"))

	s.ElementsMatch([]int{http.StatusCreated, http.StatusOK}, statuses)
	s.Equal(before+1, len(s.slack.SlackApps()), "one app for one customer")
}

func (s *ConnectorProviderAppsSuite) TestAnExpiredConfigTokenIsRotatedOnceUnderTwoConcurrentCalls() {
	s.create("Acme")
	s.expireConfigToken()
	s.slack.Use(fakeprovider.SlowConfigRotation)
	rotations := s.slack.ConfigTokenRotations()

	statuses := s.concurrently(ConnectorProviderAppRequest{Name: "Acme"}, ConnectorProviderAppRequest{Name: "Acme"})

	s.Equal([]int{http.StatusOK, http.StatusOK}, statuses, "the second call used the token the first rotated")
	s.Equal(rotations+1, s.slack.ConfigTokenRotations())
}

// configTokenSave is what the store's save of a configuration token says in a query, for
// failFirstQueries.
const configTokenSave = `INSERT INTO "connector_config_tokens"`

// configTokenLost is the message of the error a rotated configuration token that could not be
// saved leaves in the log.
const configTokenLost = "could not save a rotated app configuration token"

func (s *ConnectorProviderAppsSuite) TestARotatedConfigTokenWhoseFirstSaveFailsIsSavedByTheNextAndUsedWithoutAnotherRotation() {
	s.create("Acme")
	s.expireConfigToken()
	rotations := s.slack.ConfigTokenRotations()
	logged := len(linesWith(s.logged, configTokenLost))
	s.failFirstQueries(configTokenSave, 1)

	status, answer := s.serverClient.call(http.MethodPut, providerAppPath("slack_bot"), ConnectorProviderAppRequest{Name: "Acme"})

	s.Require().Equal(http.StatusOK, status, string(answer))
	s.Equal(rotations+1, s.slack.ConfigTokenRotations())
	s.Equal(int64(-1), s.failing.left.Load(), "the seam failed the first save and let the second through: two saves ran")
	status, answer = s.serverClient.call(http.MethodPut, providerAppPath("slack_bot"), ConnectorProviderAppRequest{Name: "Acme"})
	s.Require().Equal(http.StatusOK, status, "the pair the retry saved is the one kept: "+string(answer))
	s.Equal(rotations+1, s.slack.ConfigTokenRotations(), "kept and still good, so not rotated again")
	s.Len(linesWith(s.logged, configTokenLost), logged, "a save that landed on its second try is no failure")
}

func (s *ConnectorProviderAppsSuite) TestARotatedConfigTokenWhoseEverySaveFailsIsLoggedOnceWithoutItsWordsAndAnsweredAsAnyFailure() {
	given := s.slack.NewConfigToken()
	s.Require().Equal(http.StatusCreated, s.serverClient.do(http.MethodPut, providerAppPath("slack_bot"),
		ConnectorProviderAppRequest{Name: "Acme", ConfigRefreshToken: given}, nil))
	s.expireConfigToken()
	s.failQueries(configTokenSave)
	logged := len(linesWith(s.logged, configTokenLost))

	started := time.Now()
	status, failure := s.serverClient.failure(http.MethodPut, providerAppPath("slack_bot"), ConnectorProviderAppRequest{Name: "Acme"})

	took := time.Since(started)
	s.GreaterOrEqual(took, 3*configTokenSaveFirstPause, "the saves wait 100 ms and then 200 ms between them")
	// The seam fails each save at once, so the call takes the two pauses (300 ms) and a little
	// more. 2 s is more than six times that, for a CI runner under load, and still under what an added
	// 1 s wait after each of the three saves would take (3.3 s), or after the two retries (2.3 s).
	s.Less(took, 2*time.Second, "the saves wait for nothing beside the two pauses")
	s.Equal(http.StatusInternalServerError, status)
	s.Equal("something went wrong", failure)
	s.assertLostConfigTokenLogged(logged, 3)
	s.False(strings.Contains(s.logged.String(), given), "nor the refresh token the call sent")
}

func (s *ConnectorProviderAppsSuite) assertLostConfigTokenLogged(loggedBefore, attempts int) {
	s.T().Helper()
	lost := linesWith(s.logged, configTokenLost)
	s.Require().Len(lost, loggedBefore+1, "one error for the pair, not one for each save")
	line := lost[len(lost)-1]
	s.Contains(line, "level=ERROR")
	s.Contains(line, s.customerID())
	s.Contains(line, "slack_bot")
	s.Contains(line, fmt.Sprintf("attempts=%d", attempts))
	s.Equal([]string{"time", "level", "msg", "app_id", "connector", "attempts", "error"}, logAttributes(line),
		"no field beside these, so none can hold the sealed pair or a token")
	// The router's logger masks a Slack token as [redacted], so a token the line held would show as that.
	s.NotContains(line, "[redacted]", "neither the configuration token nor its refresh token is logged")
	s.False(strings.Contains(s.logged.String(), "xoxe"), "nor in the clear")
}

func (s *ConnectorProviderAppsSuite) TestARotatedConfigTokenThatPostgresRefusesIsNotSavedAgain() {
	// A customer id too long for the primary key's index is refused by Postgres (SQLSTATE
	// 54000): the same row fails the same way. Random, so the index cannot compress it.
	var customer strings.Builder
	for range 500 {
		customer.WriteString(rand.Text())
	}
	logged := len(linesWith(s.logged, configTokenLost))
	sent := s.slack.NewConfigToken()

	_, err := s.router.configToken(context.Background(), customer.String(), "slack_bot", sent)

	s.Require().Error(err)
	s.True(store.Unwritable(err), "the failure is one a retry cannot fix: %v", err)
	lost := linesWith(s.logged, configTokenLost)
	s.Require().Len(lost, logged+1)
	s.Contains(lost[len(lost)-1], "attempts=1")
	s.NotContains(lost[len(lost)-1], "[redacted]", "the refresh token the call sent is not logged")
	s.NotContains(lost[len(lost)-1], sent)
}

// A save whose connection Postgres ends (a failover, a dropped connection) is a failure a
// retry fixes: Postgres reports it as an error of its own, which is not a row it refuses.
func (s *ConnectorProviderAppsSuite) TestARotatedConfigTokenWhoseSaveLosesItsConnectionIsSavedByTheNextAndUsedWithoutAnotherRotation() {
	s.create("Acme")
	s.expireConfigToken()
	rotations := s.slack.ConfigTokenRotations()
	logged := len(linesWith(s.logged, configTokenLost))
	ctx := context.Background()
	db := s.store.GlobalDB()
	// Hold the customer's row, so the save waits on it while its backend is ended.
	tx, err := db.BeginTx(ctx, nil)
	s.Require().NoError(err)
	defer func() { _ = tx.Rollback() }()
	_, err = tx.ExecContext(ctx, "SELECT 1 FROM connector_config_tokens WHERE customer_id = ? FOR UPDATE", s.customerID())
	s.Require().NoError(err)

	statuses := make(chan int, 1)
	go func() {
		status, _ := s.put(ConnectorProviderAppRequest{Name: "Acme"})
		statuses <- status
	}()
	var pid int
	s.Require().Eventually(func() bool {
		return db.QueryRowContext(ctx, `SELECT pid FROM pg_stat_activity
			WHERE datname = current_database() AND wait_event_type = 'Lock' AND query LIKE 'INSERT INTO "connector_config_tokens"%'`).Scan(&pid) == nil
	}, 30*time.Second, 5*time.Millisecond, "the save waits for the row")
	_, err = db.ExecContext(ctx, "SELECT pg_terminate_backend(?)", pid)
	s.Require().NoError(err)
	s.Require().NoError(tx.Rollback())

	s.Equal(http.StatusOK, <-statuses)
	s.Equal(rotations+1, s.slack.ConfigTokenRotations())
	s.Equal(http.StatusOK, s.serverClient.do(http.MethodPut, providerAppPath("slack_bot"), ConnectorProviderAppRequest{Name: "Acme"}, nil))
	s.Equal(rotations+1, s.slack.ConfigTokenRotations(), "the pair saved after the dropped connection is the one kept")
	s.Len(linesWith(s.logged, configTokenLost), logged, "a save that landed on its second try is no failure")
}

func (s *ConnectorProviderAppsSuite) TestAConfigTokenStillGoodIsNotRotated() {
	s.create("Acme")
	rotations := s.slack.ConfigTokenRotations()

	s.Require().Equal(http.StatusOK, s.serverClient.do(http.MethodPut, providerAppPath("slack_bot"), ConnectorProviderAppRequest{Name: "Acme"}, nil))

	s.Equal(rotations, s.slack.ConfigTokenRotations())
}

func (s *ConnectorProviderAppsSuite) TestTheConfigTokenIsSealedAtRestAndNeverInAnAnswer() {
	given := s.slack.NewConfigToken()

	status, created := s.serverClient.call(http.MethodPut, providerAppPath("slack_bot"), ConnectorProviderAppRequest{Name: "Acme", ConfigRefreshToken: given})
	_, again := s.serverClient.call(http.MethodPut, providerAppPath("slack_bot"), ConnectorProviderAppRequest{Name: "Acme"})

	s.Require().Equal(http.StatusCreated, status, string(created))
	for _, body := range [][]byte{created, again} {
		s.NotContains(string(body), given)
		s.NotContains(string(body), "xoxe", "no configuration or refresh token")
		s.NotContains(string(body), "secret")
	}
	var sealed []byte
	s.Require().NoError(s.store.GlobalDB().QueryRowContext(context.Background(),
		"SELECT tokens_sealed FROM connector_config_tokens WHERE customer_id = ? AND connector_id = 'slack_bot'", s.customerID()).Scan(&sealed))
	s.False(bytes.Contains(sealed, []byte("xoxe")), "the tokens are sealed")
}

// Stream's bot from the environment gets its events only on the route of the app staff gave
// it, so an app without a Slack app of its own is told how to give the connector one.
func (s *ConnectorProviderAppsSuite) TestTheConsentUsesTheAppsOwnClient() {
	status, failure := s.serverClient.failureDetail(http.MethodPost, "/v1/agents/connections/"+s.connection()+"/authorizations", nil)
	s.Equal(http.StatusBadRequest, status)
	s.Equal(ErrorDetail{Type: ErrorTypeInvalidRequest, Code: "no_oauth_client", Message: `the connector with ID "slack_bot" ` +
		"has no OAuth client: set your own OAuth client with PUT /v1/agents/connectors/slack_bot/oauth-client " +
		`(client_id, client_secret, provider_app_id, signing_secret), and add the redirect URI "` + providerAppPublicURL +
		`/v1/agents/connectors/oauth/callback" to the client; or let the router create the app with ` +
		"PUT /v1/agents/connectors/slack_bot/provider-app (name, config_refresh_token)",
		DocURL: "https://getstream.io/agents/docs/api/errors/#no_oauth_client"}, failure)

	created := s.create("Acme")
	own := s.authorizeURL(s.connection())

	s.Equal(created.ClientID, own.Query().Get("client_id"))
	s.Equal("https://slack.com/oauth/v2/authorize", own.Scheme+"://"+own.Host+own.Path)
}

func (s *ConnectorProviderAppsSuite) TestDeletingTheAppDeletesItAtSlackAndRemovesTheRecord() {
	created := s.create("Acme")

	s.Require().Equal(http.StatusNoContent, s.serverClient.do(http.MethodDelete, providerAppPath("slack_bot"), nil, nil))

	s.True(s.slackApp(created.ProviderAppID).Deleted)
	_, err := s.store.ConnectorOAuthClients.Get(context.Background(), s.customerID(), "slack_bot")
	s.ErrorIs(err, store.ErrNoConnectorOAuthClient)
	_, err = s.store.ConnectorConfigTokens.Get(context.Background(), s.customerID(), "slack_bot")
	s.ErrorIs(err, store.ErrNoConnectorConfigToken)
	status, failure := s.serverClient.failureDetail(http.MethodDelete, providerAppPath("slack_bot"), nil)
	s.Equal(http.StatusNotFound, status)
	s.Equal(managedAppNotFoundDetail("slack_bot"), failure)
}

func (s *ConnectorProviderAppsSuite) TestRetryingDeleteRemovesStrandedConfigTokenAndAnswersNotFound() {
	other := s.data.createApp()
	s.seedConfigTokenFor(other.app.ID)

	s.create("Acme")
	s.failFirstQueries(providerAppDeleteToken, 1)

	status, failure := s.serverClient.failureDetail(http.MethodDelete, providerAppPath("slack_bot"), nil)
	s.Equal(http.StatusInternalServerError, status)
	s.Equal(internalFailure, failure)
	_, err := s.store.ConnectorOAuthClients.Get(s.T().Context(), s.customerID(), "slack_bot")
	s.ErrorIs(err, store.ErrNoConnectorOAuthClient)
	_, err = s.store.ConnectorConfigTokens.Get(s.T().Context(), s.customerID(), "slack_bot")
	s.Require().NoError(err, "the first delete stranded the config token")

	status, failure = s.serverClient.failureDetail(http.MethodDelete, providerAppPath("slack_bot"), nil)
	s.Equal(http.StatusNotFound, status)
	s.Equal(managedAppNotFoundDetail("slack_bot"), failure)
	_, err = s.store.ConnectorConfigTokens.Get(s.T().Context(), s.customerID(), "slack_bot")
	s.ErrorIs(err, store.ErrNoConnectorConfigToken)
	_, err = s.store.ConnectorConfigTokens.Get(s.T().Context(), other.app.ID, "slack_bot")
	s.NoError(err, "another tenant's stranded config token stays intact")
}

func (s *ConnectorProviderAppsSuite) TestRetryingDeleteWhoseTokenCleanupFailsReturnsInternalError() {
	s.create("Acme")
	s.failFirstQueries(providerAppDeleteToken, 2)

	status, failure := s.serverClient.failureDetail(http.MethodDelete, providerAppPath("slack_bot"), nil)
	s.Equal(http.StatusInternalServerError, status)
	s.Equal(internalFailure, failure)
	status, failure = s.serverClient.failureDetail(http.MethodDelete, providerAppPath("slack_bot"), nil)
	s.Equal(http.StatusInternalServerError, status)
	s.Equal(internalFailure, failure)
	_, err := s.store.ConnectorConfigTokens.Get(s.T().Context(), s.customerID(), "slack_bot")
	s.NoError(err, "the token stays when cleanup fails")
}

func (s *ConnectorProviderAppsSuite) TestDeletingWithACustomerOAuthClientAnswersNotFoundAndKeepsConfigToken() {
	s.Require().NoError(s.insertCustomerOAuthClient(s.T().Context()))
	s.seedConfigToken()

	status, failure := s.serverClient.failureDetail(http.MethodDelete, providerAppPath("slack_bot"), nil)

	s.Equal(http.StatusNotFound, status)
	s.Equal(managedAppNotFoundDetail("slack_bot"), failure)
	_, err := s.store.ConnectorConfigTokens.Get(s.T().Context(), s.customerID(), "slack_bot")
	s.NoError(err)
	record, err := s.store.ConnectorOAuthClients.Get(s.T().Context(), s.customerID(), "slack_bot")
	s.Require().NoError(err)
	s.Equal(core.ClientCustomer, record.Registration)
}

func (s *ConnectorProviderAppsSuite) TestDeletingWithAnOperatorOAuthClientAnswersNotFoundAndKeepsConfigToken() {
	s.Require().Equal(http.StatusCreated, s.staff.do(http.MethodPut, operatorAppPath(s.customerID()), nil, nil))
	s.T().Cleanup(func() {
		s.staff.do(http.MethodDelete, operatorAppPath(s.customerID()), nil, nil)
	})
	s.seedConfigToken()

	status, failure := s.serverClient.failureDetail(http.MethodDelete, providerAppPath("slack_bot"), nil)

	s.Equal(http.StatusNotFound, status)
	s.Equal(managedAppNotFoundDetail("slack_bot"), failure)
	_, err := s.store.ConnectorConfigTokens.Get(s.T().Context(), s.customerID(), "slack_bot")
	s.NoError(err)
	record, err := s.store.ConnectorOAuthClients.Get(s.T().Context(), s.customerID(), "slack_bot")
	s.Require().NoError(err)
	s.Equal(core.ClientOperator, record.Registration)
}

func (s *ConnectorProviderAppsSuite) TestDeletingWithoutClientOrConfigTokenIsNotFound() {
	status, failure := s.serverClient.failureDetail(http.MethodDelete, providerAppPath("slack_bot"), nil)

	s.Equal(http.StatusNotFound, status)
	s.Equal(managedAppNotFoundDetail("slack_bot"), failure)
}

func (s *ConnectorProviderAppsSuite) TestDeletingWhenOAuthClientLookupFailsReturnsInternalErrorAndKeepsConfigToken() {
	s.seedConfigToken()
	s.failFirstQueries(providerAppGetClient, 1)

	status, failure := s.serverClient.failureDetail(http.MethodDelete, providerAppPath("slack_bot"), nil)

	s.Equal(http.StatusInternalServerError, status)
	s.Equal(internalFailure, failure)
	_, err := s.store.ConnectorConfigTokens.Get(s.T().Context(), s.customerID(), "slack_bot")
	s.NoError(err)
}

func (s *ConnectorProviderAppsSuite) TestFailedOrphanDeleteOnConflictReturnsConflictAndLogsError() {
	before := len(s.slack.SlackApps())
	given := s.slack.NewConfigToken()
	logged := len(linesWith(s.logged, orphanDeleteFailed))
	s.onSlackRoundTrip(func(base http.RoundTripper, r *http.Request) (*http.Response, error) {
		if strings.HasSuffix(r.URL.Path, "apps.manifest.delete") {
			return slackInternalErrorResponse(r), nil
		}
		resp, err := base.RoundTrip(r)
		if strings.HasSuffix(r.URL.Path, "apps.manifest.create") {
			if insertErr := s.insertCustomerOAuthClient(r.Context()); insertErr != nil {
				return nil, insertErr
			}
		}
		return resp, err
	})

	response := s.serverClient.raw(http.MethodPut, providerAppPath("slack_bot"),
		ConnectorProviderAppRequest{Name: "Acme", ConfigRefreshToken: given})
	var answered ErrorResponse
	s.Require().NoError(json.NewDecoder(response.Body).Decode(&answered))

	s.Equal(http.StatusConflict, response.StatusCode)
	s.Equal(ErrorDetail{
		Type:    ErrorTypeConflict,
		Code:    errcode.Conflict,
		Message: "the OAuth client of the connector has another registration: delete the OAuth client first",
		DocURL:  "https://getstream.io/agents/docs/api/errors/#conflict",
	}, answered.Error)
	all := s.slack.SlackApps()
	s.Require().Len(all, before+1)
	s.assertOrphanDeleteLogged(logged, all[before].AppID, response.Header.Get(RequestIDHeader),
		"slackapps: apps.manifest.delete answered internal_error", given)
}

func (s *ConnectorProviderAppsSuite) TestFailedOrphanDeleteOnInternalErrorReturnsInternalErrorAndLogsError() {
	before := len(s.slack.SlackApps())
	given := s.slack.NewConfigToken()
	logged := len(linesWith(s.logged, orphanDeleteFailed))
	s.failFirstQueries(providerAppSave, 1)
	s.onSlackRoundTrip(func(base http.RoundTripper, r *http.Request) (*http.Response, error) {
		if strings.HasSuffix(r.URL.Path, "apps.manifest.delete") {
			return slackInternalErrorResponse(r), nil
		}
		return base.RoundTrip(r)
	})

	response := s.serverClient.raw(http.MethodPut, providerAppPath("slack_bot"),
		ConnectorProviderAppRequest{Name: "Acme", ConfigRefreshToken: given})
	var answered ErrorResponse
	s.Require().NoError(json.NewDecoder(response.Body).Decode(&answered))

	s.Equal(http.StatusInternalServerError, response.StatusCode)
	s.Equal(internalFailure, answered.Error)
	all := s.slack.SlackApps()
	s.Require().Len(all, before+1)
	s.assertOrphanDeleteLogged(logged, all[before].AppID, response.Header.Get(RequestIDHeader),
		"slackapps: apps.manifest.delete answered internal_error", given)
}

func (s *ConnectorProviderAppsSuite) TestPathOnlyPublicURLIsRefusedForProviderApps() {
	s.assertInvalidBaseURLRefused("https:///foo")
}

func (s *ConnectorProviderAppsSuite) TestPortOnlyPublicURLIsRefusedForProviderApps() {
	s.assertInvalidBaseURLRefused("https://:8080")
}

func (s *ConnectorProviderAppsSuite) TestSchemeOnlyPublicURLIsRefusedForProviderApps() {
	s.assertInvalidBaseURLRefused("https://")
}

func (s *ConnectorProviderAppsSuite) TestHTTPPublicURLIsRefusedForProviderApps() {
	s.assertPublicURLRefusedForProviderApps("http://example.com")
}

func (s *ConnectorProviderAppsSuite) TestMalformedPublicURLIsRefusedForProviderApps() {
	s.assertInvalidBaseURLRefused("https://bad host")
}

func (s *ConnectorProviderAppsSuite) TestUppercaseSchemeHTTPSURLIsRefusedForProviderApps() {
	before := len(s.slack.SlackApps())
	s.assertInvalidBaseURLRefused(uppercaseHTTPSPublicURL)
	s.Len(s.slack.SlackApps(), before)
}

func (s *ConnectorProviderAppsSuite) TestUnsafePublicURLsAreRefusedForProviderApps() {
	for _, bad := range []string{
		"https://user:secret@internal.corp:8443/prefix",
		"https://router.example?a=1",
		"https://router.example#frag",
		"https://router.example:0",
		"https://router.example:65536",
		`https://evil.com\@router.example`,
		"https://router.example/\x80",
	} {
		s.assertInvalidBaseURLRefused(bad)
	}
	for _, bad := range []string{
		"https://[::1]:8443",
		"https://127.0.0.1:8080",
		"https://169.254.169.254",
		"https://localhost:8443",
		"https://2130706433",
	} {
		s.assertPublicURLRefusedForProviderApps(bad)
	}
}

func (s *ConnectorProviderAppsSuite) TestValidPublicURLsAreAcceptedByProviderAppsConsents() {
	userConnector := s.userSlackConnector()
	request := session.ConsentRequest{CustomerID: s.customerID(), ConnectorID: userConnector, UserID: "chat-user"}

	for _, valid := range []string{"https://example.com", "https://example.com:8443", "https://example.com/prefix", "https://[2606:4700:4700::1111]:8443"} {
		_, err := ConnectorConsents(s.store, s.connectors, s.sealer, nil, valid)(s.T().Context(), request)
		s.Require().Error(err)
		s.Contains(err.Error(), "provider-app", valid)
	}
}

func (s *ConnectorProviderAppsSuite) TestAnAppAlreadyDeletedInSlackIsRemovedHereToo() {
	created := s.create("Acme")
	s.Require().NoError(s.slackApps.Delete(context.Background(), s.freshToken(), created.ProviderAppID))

	s.Require().Equal(http.StatusNoContent, s.serverClient.do(http.MethodDelete, providerAppPath("slack_bot"), nil, nil))

	_, err := s.store.ConnectorOAuthClients.Get(context.Background(), s.customerID(), "slack_bot")
	s.ErrorIs(err, store.ErrNoConnectorOAuthClient)
}

func (s *ConnectorProviderAppsSuite) TestTheSlackToolConnectorRefusesAnAppTheRouterWouldCreate() {
	before := len(s.slack.SlackApps())

	status, failure := s.serverClient.failure(http.MethodPut, providerAppPath("slack"), s.withToken("Acme"))

	s.Equal(http.StatusBadRequest, status)
	s.Equal(`the client.registration of the connector with ID "slack" does not contain "managed"`, failure)
	s.Equal(before, len(s.slack.SlackApps()), "nothing created at Slack")
	_, err := s.store.ConnectorOAuthClients.Get(context.Background(), s.customerID(), "slack")
	s.ErrorIs(err, store.ErrNoConnectorOAuthClient)
}

func (s *ConnectorProviderAppsSuite) TestAConnectorWhoseEventsTheAppsOwnRouteCannotVerifyGetsNoApp() {
	id := s.slackConnectorVerifiedWith("operator")
	before := len(s.slack.SlackApps())

	status, failure := s.serverClient.failure(http.MethodPut, providerAppPath(id), s.withToken("Acme"))

	s.Equal(http.StatusBadRequest, status)
	s.Equal(`the channel.verifier.secret of the connector with ID "`+id+`" is "operator": it must be "provider_app"`, failure)
	s.Equal(before, len(s.slack.SlackApps()), "nothing created at Slack")
}

func (s *ConnectorProviderAppsSuite) TestTheRequestURLIsTheRouteThatVerifiesTheAppsEvents() {
	created := s.create("Acme")
	app := s.slackApp(created.ProviderAppID)
	var manifest slackapps.Manifest
	s.Require().NoError(json.Unmarshal(app.Manifest, &manifest))
	requestURL, found := strings.CutPrefix(manifest.Settings.EventSubscriptions.RequestURL, providerAppPublicURL)
	s.Require().True(found)
	challenge := "challenge-" + s.utils.uuid()

	status, answer := s.slack.Deliver(s.server.URL+requestURL, app.SigningSecret,
		[]byte(`{"type":"url_verification","challenge":"`+challenge+`"}`), 0)

	s.Equal(http.StatusOK, status, answer)
	s.Equal(challenge, answer, "Slack's handshake on the URL it was given is answered")
	status, _ = s.slack.Deliver(s.server.URL+requestURL, "another-apps-secret",
		[]byte(`{"type":"url_verification","challenge":"x"}`), 0)
	s.Equal(http.StatusUnauthorized, status, "verified with this app's own signing secret")
}

func (s *ConnectorProviderAppsSuite) TestAConnectorThatDoesNotAuthorizeAtSlackGetsNoApp() {
	status, failure := s.serverClient.failure(http.MethodPut, providerAppPath("github"), s.withToken("Acme"))

	s.Equal(http.StatusBadRequest, status)
	s.Equal(`the connector with ID "github" does not authorize at Slack`, failure)
}

func (s *ConnectorProviderAppsSuite) TestTheFirstPutNeedsAConfigToken() {
	status, failure := s.serverClient.failure(http.MethodPut, providerAppPath("slack_bot"), ConnectorProviderAppRequest{Name: "Acme"})

	s.Equal(http.StatusBadRequest, status)
	s.Contains(failure, "set config_refresh_token")
}

func (s *ConnectorProviderAppsSuite) TestARefreshTokenSlackRefusesCreatesNothing() {
	before := len(s.slack.SlackApps())

	status, failure := s.serverClient.failure(http.MethodPut, providerAppPath("slack_bot"), ConnectorProviderAppRequest{Name: "Acme", ConfigRefreshToken: "xoxe-not-one-slack-issued"})

	s.Equal(http.StatusBadRequest, status)
	s.Contains(failure, "Slack refused config_refresh_token")
	s.Equal(before, len(s.slack.SlackApps()))
}

func (s *ConnectorProviderAppsSuite) TestConfigRefreshTokenOf4096BytesIsAcceptedByValidation() {
	s.assertConfigRefreshTokenAcceptedByValidation("tok-" + strings.Repeat("a", maxConfigRefreshTokenBytes-4))
}

func (s *ConnectorProviderAppsSuite) TestConfigRefreshTokenOf4096UTF8BytesIsAcceptedByValidation() {
	s.assertConfigRefreshTokenAcceptedByValidation(strings.Repeat("é", maxConfigRefreshTokenBytes/2))
}

func (s *ConnectorProviderAppsSuite) TestConfigRefreshTokenOver4096BytesIsRejectedWithoutEchoingIt() {
	s.assertConfigRefreshTokenRejectedWithoutEchoing("tok-" + strings.Repeat("a", maxConfigRefreshTokenBytes-3))
}

func (s *ConnectorProviderAppsSuite) TestConfigRefreshTokenOver4096UTF8BytesIsRejectedWithoutEchoingIt() {
	s.assertConfigRefreshTokenRejectedWithoutEchoing("a" + strings.Repeat("é", maxConfigRefreshTokenBytes/2))
}

func (s *ConnectorProviderAppsSuite) assertConfigRefreshTokenAcceptedByValidation(token string) {
	rotations := s.slack.ConfigTokenRotations()
	sawRotate := false
	s.onSlackRoundTrip(func(base http.RoundTripper, r *http.Request) (*http.Response, error) {
		if strings.HasSuffix(r.URL.Path, "tooling.tokens.rotate") {
			sawRotate = true
		}
		return base.RoundTrip(r)
	})

	status, body := s.serverClient.call(http.MethodPut, providerAppPath("slack_bot"),
		ConnectorProviderAppRequest{Name: "Acme", ConfigRefreshToken: token})

	s.assertInvalidRequestDetail(body, status,
		"Slack refused config_refresh_token: set the refresh token of an app configuration token from the app settings of Slack")
	s.True(sawRotate, "a 4096-byte token passes validation and reaches Slack")
	s.Equal(rotations, s.slack.ConfigTokenRotations())
}

func (s *ConnectorProviderAppsSuite) assertConfigRefreshTokenRejectedWithoutEchoing(token string) {
	beforeApps := len(s.slack.SlackApps())
	rotations := s.slack.ConfigTokenRotations()

	status, rawBody := s.serverClient.call(http.MethodPut, providerAppPath("slack_bot"),
		ConnectorProviderAppRequest{Name: "Acme", ConfigRefreshToken: token})

	s.Equal(http.StatusBadRequest, status, string(rawBody))
	var envelope map[string]any
	s.Require().NoError(json.Unmarshal(rawBody, &envelope))
	s.Equal([]string{"duration", "error"}, slices.Sorted(maps.Keys(envelope)))
	detail, ok := envelope["error"].(map[string]any)
	s.Require().True(ok)
	s.Equal([]string{"code", "doc_url", "exception_fields", "message", "type"}, slices.Sorted(maps.Keys(detail)))

	var answered ErrorResponse
	s.Require().NoError(json.Unmarshal(rawBody, &answered))
	s.Equal(ErrorDetail{
		Type:            ErrorTypeInvalidRequest,
		Code:            errcode.ValidationFailed,
		Message:         "validation failed: must have 4096 bytes or fewer (body.config_refresh_token)",
		DocURL:          "https://getstream.io/agents/docs/api/errors/#validation_failed",
		ExceptionFields: map[string]string{"config_refresh_token": "must have 4096 bytes or fewer"},
	}, answered.Error)
	s.NotContains(string(rawBody), token)
	s.NotContains(s.logged.String(), token)
	s.Equal(rotations, s.slack.ConfigTokenRotations())
	s.Equal(beforeApps, len(s.slack.SlackApps()))
}

func (s *ConnectorProviderAppsSuite) TestMoreThanTenIPRangesAreRefused() {
	sent := s.withToken("Acme")
	for i := range 11 {
		sent.AllowedIPAddressRanges = append(sent.AllowedIPAddressRanges, fmt.Sprintf("203.0.113.%d", i))
	}

	s.Equal(http.StatusBadRequest, s.serverClient.do(http.MethodPut, providerAppPath("slack_bot"), sent, nil))
}

func (s *ConnectorProviderAppsSuite) TestStaffMakeStreamsOwnAppOneCustomersProviderApp() {
	var set ConnectorProviderApp
	s.Require().Equal(http.StatusCreated, s.staff.do(http.MethodPut, operatorAppPath(s.customerID()), nil, &set))
	defer func() {
		s.Equal(http.StatusNoContent, s.staff.do(http.MethodDelete, operatorAppPath(s.customerID()), nil, nil))
	}()

	s.Equal(ConnectorClientRegistrationMethod(core.ClientOperator), set.Registration)
	s.Equal(s.environment["SLACK_BOT_MCP_APP_ID"], set.ProviderAppID)
	record, signing, err := ProviderApp(context.Background(), s.store, s.sealer, nil, "slack_bot", set.ProviderAppID)
	s.Require().NoError(err)
	s.Equal(s.customerID(), record.CustomerID)
	s.Equal(s.environment["SLACK_BOT_MCP_SIGNING_SECRET"], signing)
	client, found, err := s.lookup(core.ClientOperator)
	s.Require().NoError(err)
	s.True(found)
	s.Equal(s.environment["SLACK_BOT_MCP_CLIENT_SECRET"], client.Secret)

	consent := s.authorizeURL(s.connection())
	s.Equal(s.environment["SLACK_BOT_MCP_CLIENT_ID"], consent.Query().Get("client_id"), "the app staff gave Stream's bot")

	other := s.data.createApp()
	s.Equal(http.StatusConflict, s.staff.do(http.MethodPut, operatorAppPath(other.app.ID), nil, nil), "one customer per app")
}

// A staff PUT for an internal connector on an app without internal_connectors answers 404, as for
// an unknown id. No record is stored.
func (s *ConnectorProviderAppsSuite) TestStaffSettingStreamsAppForAnInternalConnectorTheAppDoesNotSeeIsNotFound() {
	connector := s.internalBuiltin()

	status, failure := s.staff.failureDetail(http.MethodPut, operatorAppPathFor(s.customerID(), connector), nil)

	s.Equal(http.StatusNotFound, status)
	s.Equal(builtinNotFound(connector), failure)
	_, err := s.store.ConnectorOAuthClients.Get(context.Background(), s.customerID(), connector)
	s.ErrorIs(err, store.ErrNoConnectorOAuthClient)
}

// The control: an unknown id gets the same 404. An app that sees the internal connector gets its
// provider app.
func (s *ConnectorProviderAppsSuite) TestStaffSettingStreamsAppForAnInternalConnectorTheAppSeesStoresIt() {
	connector := s.internalBuiltin()
	nobody := s.nobodysConnector()
	status, failure := s.staff.failureDetail(http.MethodPut, operatorAppPathFor(s.customerID(), nobody), nil)
	s.Equal(http.StatusNotFound, status)
	s.Equal(builtinNotFound(nobody), failure)
	s.useInternalApp()

	var set ConnectorProviderApp
	s.Equal(http.StatusCreated, s.staff.do(http.MethodPut, operatorAppPathFor(s.customerID(), connector), nil, &set))
	s.T().Cleanup(func() {
		s.staff.do(http.MethodDelete, operatorAppPathFor(s.customerID(), connector), nil, nil)
	})

	s.Equal(connector, set.ConnectorID)
}

func (s *ConnectorProviderAppsSuite) TestOnlyStaffMaySetStreamsOwnApp() {
	s.Equal(http.StatusUnauthorized, s.serverClient.do(http.MethodPut, operatorAppPath(s.customerID()), nil, nil))
	_, err := s.store.ConnectorOAuthClients.Get(context.Background(), s.customerID(), "slack_bot")
	s.ErrorIs(err, store.ErrNoConnectorOAuthClient)
}

func (s *ConnectorProviderAppsSuite) TestStaffPuttingOperatorAppWithoutOperatorRegistrationBoundsIDInError() {
	id := "builtin_no_op_" + strings.ReplaceAll(s.utils.uuid(), "-", "") + "_" + strings.Repeat("x", quote.Limit)
	seedBuiltInAs(s.T(), s.store, s.slackBotYAML(), id, 1, "[customer, managed]")

	status, body := s.staff.call(http.MethodPut, operatorAppPathFor(s.customerID(), id), nil)

	s.assertInvalidRequestDetail(body, status,
		fmt.Sprintf("the client.registration of the connector with ID %q does not contain %q", quote.Value(id), core.ClientOperator))
	s.NotContains(string(body), id)
}

func (s *ConnectorProviderAppsSuite) TestStaffPuttingOperatorAppWithoutConfiguredAppBoundsIDInError() {
	id := "builtin_no_env_" + strings.ReplaceAll(s.utils.uuid(), "-", "") + "_" + strings.Repeat("x", quote.Limit)
	file := strings.Replace(s.slackBotYAML(), "\n  env: SLACK_BOT\n", "\n  env: UNCONFIGURED_BOT\n", 1)
	seedBuiltInAs(s.T(), s.store, file, id, 1, "")

	status, body := s.staff.call(http.MethodPut, operatorAppPathFor(s.customerID(), id), nil)

	s.Equal(http.StatusBadRequest, status, string(body))
	var answered ErrorResponse
	s.Require().NoError(json.Unmarshal(body, &answered))
	s.Equal(ErrorTypeInvalidRequest, answered.Error.Type)
	s.Equal(errcode.NotConfigured, answered.Error.Code)
	s.Equal(&ErrorContext{Feature: "provider_apps"}, answered.Error.Context)
	s.Equal(fmt.Sprintf("this deployment has no app for the connector with ID %q: set UNCONFIGURED_BOT_MCP_APP_ID, UNCONFIGURED_BOT_MCP_CLIENT_ID, UNCONFIGURED_BOT_MCP_CLIENT_SECRET and UNCONFIGURED_BOT_MCP_SIGNING_SECRET",
		quote.Value(id)), answered.Error.Message)
	s.NotContains(string(body), id)
}

const (
	// providerAppTestWait is short so each timeout test finishes fast.
	// A 10x longer deadline still exceeds providerAppWaitCap.
	providerAppTestWait = time.Second
	// providerAppBudgetTestWait gives each step over a second of headroom against real KMS,
	// database, and scheduler jitter while still letting a shared budget fail deterministically.
	providerAppBudgetTestWait = 2 * time.Second
	providerAppSlowStep       = 800 * time.Millisecond
	providerAppMinFreshBudget = providerAppBudgetTestWait - 600*time.Millisecond
	providerAppRotateBudget   = 2500 * time.Millisecond
	providerAppRotateStep     = 1400 * time.Millisecond
	providerAppSealStep       = 1300 * time.Millisecond
	providerAppWaitCap        = 6 * time.Second
)

func (s *ConnectorProviderAppsSuite) TestCreatingTheAppFinishesSealingWhenCallerCancels() {
	before := len(s.slack.SlackApps())
	keys, entered, release := s.holdUnwrap(s.customerID())
	ctx, cancel := context.WithCancel(s.T().Context())
	defer cancel()
	s.restoreConnectorDataKeys()
	s.onSlackRoundTrip(func(base http.RoundTripper, r *http.Request) (*http.Response, error) {
		resp, err := base.RoundTrip(r)
		if strings.HasSuffix(r.URL.Path, "apps.manifest.create") {
			s.router.connectorDataKeys = keys
			cancel()
		}
		return resp, err
	})

	answer := s.serveWhileHeld(ctx, http.MethodPut, providerAppPath("slack_bot"), s.withToken("Acme"), entered, release)

	s.Equal(http.StatusInternalServerError, answer.Code, answer.Body.String())
	_, err := s.store.ConnectorOAuthClients.Get(s.T().Context(), s.customerID(), "slack_bot")
	s.NoError(err)
	all := s.slack.SlackApps()
	s.Require().Len(all, before+1)
	s.False(all[before].Deleted)
}

func (s *ConnectorProviderAppsSuite) TestCreatingTheAppTimesOutSealingAtForcedDeleteWait() {
	before := len(s.slack.SlackApps())
	timedOutBefore := len(linesWith(s.logged, "context deadline exceeded"))
	keys, _, _ := s.holdUnwrap(s.customerID())
	s.boundForcedDelete(providerAppBudgetTestWait)
	s.restoreConnectorDataKeys()
	var createDone, orphanStart atomic.Pointer[time.Time]
	s.onSlackRoundTrip(func(base http.RoundTripper, r *http.Request) (*http.Response, error) {
		if strings.HasSuffix(r.URL.Path, "apps.manifest.delete") {
			now := time.Now()
			orphanStart.CompareAndSwap(nil, &now)
		}
		resp, err := base.RoundTrip(r)
		if strings.HasSuffix(r.URL.Path, "apps.manifest.create") {
			s.router.connectorDataKeys = keys
			now := time.Now()
			createDone.CompareAndSwap(nil, &now)
		}
		return resp, err
	})

	answer, _ := s.serveProviderAppWithin(s.T().Context(), http.MethodPut, providerAppPath("slack_bot"), s.withToken("Acme"), providerAppWaitCap)

	s.Equal(http.StatusInternalServerError, answer.Code, answer.Body.String())
	start, end := createDone.Load(), orphanStart.Load()
	s.Require().NotNil(start)
	s.Require().NotNil(end)
	sealTook := end.Sub(*start)
	s.GreaterOrEqual(sealTook, providerAppBudgetTestWait)
	s.Less(sealTook, 2*providerAppBudgetTestWait)
	s.Len(linesWith(s.logged, "context deadline exceeded"), timedOutBefore+1)
	_, err := s.store.ConnectorOAuthClients.Get(s.T().Context(), s.customerID(), "slack_bot")
	s.ErrorIs(err, store.ErrNoConnectorOAuthClient)
	all := s.slack.SlackApps()
	s.Require().Len(all, before+1)
	s.True(all[before].Deleted, "deleteOrphan gets its own budget after sealing times out")
}

func (s *ConnectorProviderAppsSuite) TestCreatingTheAppFinishesSavingRecordWhenCallerCancels() {
	before := len(s.slack.SlackApps())
	ctx, cancel := context.WithCancel(s.T().Context())
	defer cancel()
	var probe deadlineProbe
	s.onProviderQuery(func(query string, qCtx context.Context) context.Context {
		if strings.Contains(query, providerAppSave) {
			probe.check(qCtx, cancel, false)
		}
		return qCtx
	})

	answer := s.serveProviderApp(ctx, http.MethodPut, providerAppPath("slack_bot"), s.withToken("Acme"))

	s.Equal(http.StatusInternalServerError, answer.Code, answer.Body.String())
	s.requireDetached(&probe)
	_, err := s.store.ConnectorOAuthClients.Get(s.T().Context(), s.customerID(), "slack_bot")
	s.NoError(err)
	all := s.slack.SlackApps()
	s.Require().Len(all, before+1)
	s.False(all[before].Deleted)
}

func (s *ConnectorProviderAppsSuite) TestCreatingTheAppTimesOutSavingRecordAtForcedDeleteWait() {
	before := len(s.slack.SlackApps())
	s.boundForcedDelete(providerAppTestWait)
	probe := s.holdProviderQuery(providerAppSave)

	answer, _ := s.serveProviderAppWithin(s.T().Context(), http.MethodPut, providerAppPath("slack_bot"), s.withToken("Acme"), providerAppWaitCap)

	s.Equal(http.StatusInternalServerError, answer.Code, answer.Body.String())
	s.requireTimedOut(probe)
	_, err := s.store.ConnectorOAuthClients.Get(s.T().Context(), s.customerID(), "slack_bot")
	s.ErrorIs(err, store.ErrNoConnectorOAuthClient)
	all := s.slack.SlackApps()
	s.Require().Len(all, before+1)
	s.True(all[before].Deleted, "deleteOrphan gets its own budget after saving times out")
}

func (s *ConnectorProviderAppsSuite) TestCreatingTheAppGivesSavingRecordItsOwnBudgetAfterSlowSealing() {
	before := len(s.slack.SlackApps())
	s.boundForcedDelete(providerAppBudgetTestWait)
	keys, _, release := s.holdUnwrap(s.customerID())
	s.restoreConnectorDataKeys()
	var releaseOnce sync.Once
	released := make(chan struct{})
	s.onSlackRoundTrip(func(base http.RoundTripper, r *http.Request) (*http.Response, error) {
		resp, err := base.RoundTrip(r)
		if strings.HasSuffix(r.URL.Path, "apps.manifest.create") {
			s.router.connectorDataKeys = keys
			releaseOnce.Do(func() {
				go func() {
					defer close(released)
					time.Sleep(providerAppSlowStep)
					release()
				}()
			})
		}
		return resp, err
	})
	var probe deadlineProbe
	s.onProviderQuery(func(query string, qCtx context.Context) context.Context {
		if strings.Contains(query, providerAppSave) {
			probe.check(qCtx, nil, false)
		}
		return qCtx
	})

	answer, _ := s.serveProviderAppWithin(s.T().Context(), http.MethodPut, providerAppPath("slack_bot"), s.withToken("Acme"), providerAppWaitCap)
	s.awaitRelease(released)

	s.Equal(http.StatusCreated, answer.Code, answer.Body.String())
	s.requireDetached(&probe)
	s.Greater(time.Duration(probe.waitLeft.Load()), providerAppMinFreshBudget)
	all := s.slack.SlackApps()
	s.Require().Len(all, before+1)
	s.False(all[before].Deleted)
}

const (
	providerAppGetClient    = `SELECT "coc"."customer_id"`
	providerAppDeleteClient = `DELETE FROM "connector_oauth_clients"`
	providerAppDeleteToken  = `DELETE FROM "connector_config_tokens"`
)

func (s *ConnectorProviderAppsSuite) TestDeletingTheAppFinishesRemovingRowsWhenCallerCancels() {
	created := s.create("Acme")
	ctx, cancel := context.WithCancel(s.T().Context())
	defer cancel()
	var clients, tokens deadlineProbe
	s.onProviderQuery(func(query string, qCtx context.Context) context.Context {
		switch {
		case strings.Contains(query, providerAppDeleteClient):
			clients.check(qCtx, cancel, false)
		case strings.Contains(query, providerAppDeleteToken):
			tokens.check(qCtx, nil, false)
		}
		return qCtx
	})

	answer := s.serveProviderApp(ctx, http.MethodDelete, providerAppPath("slack_bot"), nil)

	s.Equal(http.StatusNoContent, answer.Code, answer.Body.String())
	s.True(s.slackApp(created.ProviderAppID).Deleted)
	s.requireDetached(&clients)
	s.requireDetached(&tokens)
	_, err := s.store.ConnectorOAuthClients.Get(s.T().Context(), s.customerID(), "slack_bot")
	s.ErrorIs(err, store.ErrNoConnectorOAuthClient)
	_, err = s.store.ConnectorConfigTokens.Get(s.T().Context(), s.customerID(), "slack_bot")
	s.ErrorIs(err, store.ErrNoConnectorConfigToken)
}

func (s *ConnectorProviderAppsSuite) TestDeletingTheAppTimesOutRemovingRowsAtForcedDeleteWait() {
	s.create("Acme")
	s.boundForcedDelete(providerAppTestWait)
	probe := s.holdProviderQuery(providerAppDeleteClient)

	answer, _ := s.serveProviderAppWithin(s.T().Context(), http.MethodDelete, providerAppPath("slack_bot"), nil, providerAppWaitCap)

	s.Equal(http.StatusInternalServerError, answer.Code, answer.Body.String())
	s.requireTimedOut(probe)
	_, err := s.store.ConnectorOAuthClients.Get(s.T().Context(), s.customerID(), "slack_bot")
	s.NoError(err)
	_, err = s.store.ConnectorConfigTokens.Get(s.T().Context(), s.customerID(), "slack_bot")
	s.NoError(err)
}

func (s *ConnectorProviderAppsSuite) TestDeletingTheAppGivesRemovingConfigTokenItsOwnBudgetAfterSlowClientDelete() {
	s.create("Acme")
	s.boundForcedDelete(providerAppBudgetTestWait)
	var probe deadlineProbe
	s.onProviderQuery(func(query string, qCtx context.Context) context.Context {
		switch {
		case strings.Contains(query, providerAppDeleteClient):
			time.Sleep(providerAppSlowStep)
		case strings.Contains(query, providerAppDeleteToken):
			probe.check(qCtx, nil, false)
		}
		return qCtx
	})

	answer, _ := s.serveProviderAppWithin(s.T().Context(), http.MethodDelete, providerAppPath("slack_bot"), nil, providerAppWaitCap)

	s.Equal(http.StatusNoContent, answer.Code, answer.Body.String())
	s.requireDetached(&probe)
	s.Greater(time.Duration(probe.waitLeft.Load()), providerAppMinFreshBudget)
	_, err := s.store.ConnectorOAuthClients.Get(s.T().Context(), s.customerID(), "slack_bot")
	s.ErrorIs(err, store.ErrNoConnectorOAuthClient)
	_, err = s.store.ConnectorConfigTokens.Get(s.T().Context(), s.customerID(), "slack_bot")
	s.ErrorIs(err, store.ErrNoConnectorConfigToken)
}

func (s *ConnectorProviderAppsSuite) TestDeletingTheAppTimesOutRemovingConfigTokenAtForcedDeleteWait() {
	s.create("Acme")
	s.boundForcedDelete(providerAppTestWait)
	probe := s.holdProviderQuery(providerAppDeleteToken)

	answer, _ := s.serveProviderAppWithin(s.T().Context(), http.MethodDelete, providerAppPath("slack_bot"), nil, providerAppWaitCap)

	s.Equal(http.StatusInternalServerError, answer.Code, answer.Body.String())
	s.requireTimedOut(probe)
	_, err := s.store.ConnectorOAuthClients.Get(s.T().Context(), s.customerID(), "slack_bot")
	s.ErrorIs(err, store.ErrNoConnectorOAuthClient)
	_, err = s.store.ConnectorConfigTokens.Get(s.T().Context(), s.customerID(), "slack_bot")
	s.NoError(err)
}

func (s *ConnectorProviderAppsSuite) TestDeletingAnOrphanAppFinishesWhenCallerCancels() {
	before := len(s.slack.SlackApps())
	s.failFirstQueries(providerAppSave, 1)
	ctx, cancel := context.WithCancel(s.T().Context())
	defer cancel()
	var probe deadlineProbe
	s.onSlackRoundTrip(func(base http.RoundTripper, r *http.Request) (*http.Response, error) {
		if strings.HasSuffix(r.URL.Path, "apps.manifest.delete") {
			probe.check(r.Context(), cancel, false)
		}
		return base.RoundTrip(r)
	})

	answer := s.serveProviderApp(ctx, http.MethodPut, providerAppPath("slack_bot"), s.withToken("Acme"))

	s.Equal(http.StatusInternalServerError, answer.Code, answer.Body.String())
	s.requireDetached(&probe)
	all := s.slack.SlackApps()
	s.Require().Len(all, before+1)
	s.True(all[before].Deleted)
}

func (s *ConnectorProviderAppsSuite) TestDeletingAnOrphanAppTimesOutAtForcedDeleteWait() {
	before := len(s.slack.SlackApps())
	logged := len(linesWith(s.logged, orphanDeleteFailed))
	s.failFirstQueries(providerAppSave, 1)
	s.boundForcedDelete(providerAppTestWait)
	probe := s.holdSlackCall("apps.manifest.delete")

	answer, _ := s.serveProviderAppWithin(s.T().Context(), http.MethodPut, providerAppPath("slack_bot"), s.withToken("Acme"), providerAppWaitCap)

	s.Equal(http.StatusInternalServerError, answer.Code, answer.Body.String())
	s.requireTimedOut(probe)
	all := s.slack.SlackApps()
	s.Require().Len(all, before+1)
	s.False(all[before].Deleted)
	s.assertOrphanDeleteLogged(logged, all[before].AppID, answer.Header().Get(RequestIDHeader), "context deadline exceeded", "")
}

func (s *ConnectorProviderAppsSuite) TestRotatingTheConfigTokenFinishesWhenCallerCancels() {
	s.create("Acme")
	s.expireConfigToken()
	keys, entered, release := s.holdUnwrap(s.customerID())
	s.useConnectorDataKeys(keys)
	rotations := s.slack.ConfigTokenRotations()
	ctx, cancel := context.WithCancel(s.T().Context())
	defer cancel()
	var rotate deadlineProbe
	s.onSlackRoundTrip(func(base http.RoundTripper, r *http.Request) (*http.Response, error) {
		if strings.HasSuffix(r.URL.Path, "tooling.tokens.rotate") {
			rotate.check(r.Context(), cancel, false)
		}
		return base.RoundTrip(r)
	})

	answer := s.serveWhileHeld(ctx, http.MethodPut, providerAppPath("slack_bot"), ConnectorProviderAppRequest{Name: "Acme"}, entered, release)

	s.Equal(http.StatusInternalServerError, answer.Code, answer.Body.String())
	s.requireDetached(&rotate)
	s.Equal(http.StatusOK, s.serverClient.do(http.MethodPut, providerAppPath("slack_bot"), ConnectorProviderAppRequest{Name: "Acme"}, nil))
	s.Equal(rotations+1, s.slack.ConfigTokenRotations(), "the rotated token was saved after caller disconnect")
}

func (s *ConnectorProviderAppsSuite) TestRotatingTheConfigTokenTimesOutAtForcedDeleteWait() {
	before := len(s.slack.SlackApps())
	s.boundForcedDelete(providerAppTestWait)
	probe := s.holdSlackCall("tooling.tokens.rotate")

	answer, _ := s.serveProviderAppWithin(s.T().Context(), http.MethodPut, providerAppPath("slack_bot"), s.withToken("Acme"), providerAppWaitCap)

	s.Equal(http.StatusInternalServerError, answer.Code, answer.Body.String())
	s.requireTimedOut(probe)
	s.Equal(before, len(s.slack.SlackApps()))
	_, err := s.store.ConnectorConfigTokens.Get(s.T().Context(), s.customerID(), "slack_bot")
	s.ErrorIs(err, store.ErrNoConnectorConfigToken)
}

func (s *ConnectorProviderAppsSuite) TestSealingARotatedConfigTokenGivesSealingItsOwnBudgetAfterSlowRotation() {
	s.create("Acme")
	s.expireConfigToken()
	rotations := s.slack.ConfigTokenRotations()
	keys, _, release := s.holdUnwrap(s.customerID())
	s.useConnectorDataKeys(keys)
	s.boundForcedDelete(providerAppRotateBudget)
	var rotate deadlineProbe
	var releaseOnce sync.Once
	released := make(chan struct{})
	s.onSlackRoundTrip(func(base http.RoundTripper, r *http.Request) (*http.Response, error) {
		if strings.HasSuffix(r.URL.Path, "tooling.tokens.rotate") {
			rotate.check(r.Context(), nil, false)
			time.Sleep(providerAppRotateStep)
			resp, err := base.RoundTrip(r)
			releaseOnce.Do(func() {
				go func() {
					defer close(released)
					time.Sleep(providerAppSealStep)
					release()
				}()
			})
			return resp, err
		}
		return base.RoundTrip(r)
	})

	answer, _ := s.serveProviderAppWithin(s.T().Context(), http.MethodPut, providerAppPath("slack_bot"), ConnectorProviderAppRequest{Name: "Acme"}, providerAppWaitCap)
	s.awaitRelease(released)

	s.Equal(http.StatusOK, answer.Code, answer.Body.String())
	s.requireDetached(&rotate)
	s.Equal(http.StatusOK, s.serverClient.do(http.MethodPut, providerAppPath("slack_bot"), ConnectorProviderAppRequest{Name: "Acme"}, nil))
	s.Equal(rotations+1, s.slack.ConfigTokenRotations(), "the rotated token was saved after a slow rotation")
}

func (s *ConnectorProviderAppsSuite) TestSealingARotatedConfigTokenTimesOutAtForcedDeleteWaitAndLogsLostToken() {
	s.create("Acme")
	s.expireConfigToken()
	keys, _, _ := s.holdUnwrap(s.customerID())
	s.useConnectorDataKeys(keys)
	s.boundForcedDelete(providerAppBudgetTestWait)
	logged := len(linesWith(s.logged, configTokenLost))
	var rotateDone, sealDone atomic.Pointer[time.Time]
	s.logged.whenWritten(func(line string) {
		if strings.Contains(line, configTokenLost) {
			now := time.Now()
			sealDone.CompareAndSwap(nil, &now)
		}
	})
	s.T().Cleanup(func() { s.logged.whenWritten(nil) })
	s.onSlackRoundTrip(func(base http.RoundTripper, r *http.Request) (*http.Response, error) {
		if strings.HasSuffix(r.URL.Path, "tooling.tokens.rotate") {
			resp, err := base.RoundTrip(r)
			done := time.Now()
			rotateDone.Store(&done)
			return resp, err
		}
		return base.RoundTrip(r)
	})

	answer, _ := s.serveProviderAppWithin(s.T().Context(), http.MethodPut, providerAppPath("slack_bot"), ConnectorProviderAppRequest{Name: "Acme"}, providerAppWaitCap)

	s.Equal(http.StatusInternalServerError, answer.Code, answer.Body.String())
	start, end := rotateDone.Load(), sealDone.Load()
	s.Require().NotNil(start)
	s.Require().NotNil(end)
	sealTook := end.Sub(*start)
	s.GreaterOrEqual(sealTook, providerAppBudgetTestWait)
	s.Less(sealTook, 2*providerAppBudgetTestWait)
	s.assertLostConfigTokenLogged(logged, 0)
}

type deadlineProbe struct {
	ran      atomic.Bool
	hasDL    atomic.Bool
	deadline atomic.Int64
	waitLeft atomic.Int64
	err      atomic.Pointer[error]
}

func (p *deadlineProbe) check(ctx context.Context, cancel context.CancelFunc, wait bool) {
	if !p.ran.CompareAndSwap(false, true) {
		return
	}
	if cancel != nil {
		cancel()
	}
	dl, ok := ctx.Deadline()
	p.hasDL.Store(ok)
	if ok {
		p.deadline.Store(dl.UnixNano())
		p.waitLeft.Store(int64(time.Until(dl)))
	}
	err := ctx.Err()
	if wait {
		err = waitContextDone(ctx, providerAppWaitCap)
	}
	p.err.Store(&err)
}

func (s *ConnectorProviderAppsSuite) requireDetached(p *deadlineProbe) {
	s.T().Helper()
	s.Require().True(p.ran.Load())
	s.NoError(*p.err.Load())
	s.True(p.hasDL.Load())
}

func (s *ConnectorProviderAppsSuite) requireTimedOut(p *deadlineProbe) {
	s.T().Helper()
	s.Require().True(p.ran.Load())
	s.Require().True(p.hasDL.Load())
	s.LessOrEqual(time.Duration(p.waitLeft.Load()), providerAppTestWait)
	s.ErrorIs(*p.err.Load(), context.DeadlineExceeded)
}

func (s *ConnectorProviderAppsSuite) holdProviderQuery(marker string) *deadlineProbe {
	var probe deadlineProbe
	s.onProviderQuery(func(query string, qCtx context.Context) context.Context {
		if strings.Contains(query, marker) {
			probe.check(qCtx, nil, true)
		}
		return qCtx
	})
	return &probe
}

func (s *ConnectorProviderAppsSuite) holdSlackCall(method string) *deadlineProbe {
	var probe deadlineProbe
	s.onSlackRoundTrip(func(base http.RoundTripper, r *http.Request) (*http.Response, error) {
		if strings.HasSuffix(r.URL.Path, method) {
			probe.check(r.Context(), nil, true)
			return nil, *probe.err.Load()
		}
		return base.RoundTrip(r)
	})
	return &probe
}

func (s *ConnectorProviderAppsSuite) holdUnwrap(customerID string) (*appkeys.Keys, <-chan struct{}, func()) {
	kms := appkeystest.NewKMS()
	appkeystest.AddKey(s.T(), s.store, kms, customerID, 1)
	options := appkeystest.Options()
	options.Seal = true
	options.KMSTimeout = 5 * time.Second
	options.Logger = s.router.logger
	var armed atomic.Bool
	var nowCalls atomic.Int32
	entered := make(chan struct{})
	var enteredOnce sync.Once
	options.Now = func() time.Time {
		// Once the leader holds the unwrap, the follower's Seal runs failedLately then Keys.key;
		// the second Now call runs inside Keys.key right before it waits on the unwrap.
		if armed.Load() && nowCalls.Add(1) == 2 {
			enteredOnce.Do(func() { close(entered) })
		}
		return time.Now()
	}
	keys, err := appkeys.New(s.store, kms, options)
	s.Require().NoError(err)
	kms.Hold()
	leaderDone := make(chan struct{})
	go func() {
		defer close(leaderDone)
		_, _ = keys.Open(s.T().Context(), customerID, 1, nil, nil)
	}()
	s.Require().Eventually(func() bool { return kms.Unwraps() == 1 }, 5*time.Second, time.Millisecond)
	armed.Store(true)
	var once sync.Once
	release := func() {
		once.Do(func() {
			kms.Release()
			<-leaderDone
		})
	}
	s.T().Cleanup(release)
	return keys, entered, release
}

func (s *ConnectorProviderAppsSuite) awaitRelease(released <-chan struct{}) {
	s.T().Helper()
	select {
	case <-released:
	case <-time.After(providerAppWaitCap):
		s.FailNow("sealing release did not finish")
	}
}

func (s *ConnectorProviderAppsSuite) restoreConnectorDataKeys() {
	was := s.router.connectorDataKeys
	s.T().Cleanup(func() { s.router.connectorDataKeys = was })
}

func (s *ConnectorProviderAppsSuite) useConnectorDataKeys(keys *appkeys.Keys) {
	s.restoreConnectorDataKeys()
	s.router.connectorDataKeys = keys
}

func (s *ConnectorProviderAppsSuite) serveWhileHeld(ctx context.Context, method, path string, body any, entered <-chan struct{}, release func()) *httptest.ResponseRecorder {
	request := s.newProviderAppRequest(ctx, method, path, body)
	answered := make(chan *httptest.ResponseRecorder, 1)
	go func() {
		recorder := httptest.NewRecorder()
		s.server.Config.Handler.ServeHTTP(recorder, request)
		answered <- recorder
	}()
	select {
	case answer := <-answered:
		s.FailNow(method+" "+path+" ended before KMS was released", answer.Body.String())
		return nil
	case <-entered:
	case <-time.After(providerAppWaitCap):
		s.FailNow(method + " " + path + " did not reach KMS hold within " + providerAppWaitCap.String())
		return nil
	}
	release()
	select {
	case answer := <-answered:
		return answer
	case <-time.After(providerAppWaitCap):
		s.FailNow(method + " " + path + " did not answer after KMS release within " + providerAppWaitCap.String())
		return nil
	}
}

func (s *ConnectorProviderAppsSuite) serveProviderAppWithin(ctx context.Context, method, path string, body any, limit time.Duration) (*httptest.ResponseRecorder, time.Duration) {
	request := s.newProviderAppRequest(ctx, method, path, body)
	started := time.Now()
	answered := make(chan *httptest.ResponseRecorder, 1)
	go func() {
		recorder := httptest.NewRecorder()
		s.server.Config.Handler.ServeHTTP(recorder, request)
		answered <- recorder
	}()
	select {
	case answer := <-answered:
		return answer, time.Since(started)
	case <-time.After(limit):
		s.FailNow(method + " " + path + " did not answer within " + limit.String())
		return nil, 0
	}
}

func (s *ConnectorProviderAppsSuite) newProviderAppRequest(ctx context.Context, method, path string, body any) *http.Request {
	var reader io.Reader
	if body != nil {
		encoded, err := json.Marshal(body)
		s.Require().NoError(err)
		reader = bytes.NewReader(encoded)
	}
	request := httptest.NewRequestWithContext(ctx, method, s.serverClient.requestURL(s.serverClient.base(), path), reader)
	request.Header = s.serverClient.header.Clone()
	if body != nil {
		request.Header.Set("Content-Type", "application/json")
	}
	return request
}

type providerQueryHook struct {
	act atomic.Pointer[func(string, context.Context) context.Context]
}

func (h *providerQueryHook) BeforeQuery(ctx context.Context, event *bun.QueryEvent) context.Context {
	fn := h.act.Load()
	if fn == nil {
		return ctx
	}
	return (*fn)(event.Query, ctx)
}

func (*providerQueryHook) AfterQuery(context.Context, *bun.QueryEvent) {}

func (s *ConnectorProviderAppsSuite) onProviderQuery(fn func(string, context.Context) context.Context) {
	s.queryHook.act.Store(&fn)
	s.T().Cleanup(func() { s.queryHook.act.Store(nil) })
}

type slackRoundTrip struct {
	base http.RoundTripper
	fn   func(http.RoundTripper, *http.Request) (*http.Response, error)
}

func (t slackRoundTrip) RoundTrip(r *http.Request) (*http.Response, error) {
	return t.fn(t.base, r)
}

func (s *ConnectorProviderAppsSuite) onSlackRoundTrip(fn func(http.RoundTripper, *http.Request) (*http.Response, error)) {
	client := *s.slack.Client()
	client.Transport = slackRoundTrip{base: client.Transport, fn: fn}
	apps, err := slackapps.New(slackapps.Config{HTTP: &client, BaseURL: s.slack.URL + fakeprovider.PathSlackAPI})
	s.Require().NoError(err)
	was := s.router.slackApps
	s.router.slackApps = apps
	s.T().Cleanup(func() { s.router.slackApps = was })
}

func (s *ConnectorProviderAppsSuite) serveProviderApp(ctx context.Context, method, path string, body any) *httptest.ResponseRecorder {
	recorder := httptest.NewRecorder()
	s.server.Config.Handler.ServeHTTP(recorder, s.newProviderAppRequest(ctx, method, path, body))
	return recorder
}

func waitContextDone(ctx context.Context, limit time.Duration) error {
	select {
	case <-ctx.Done():
		return ctx.Err()
	case <-time.After(limit):
		return nil
	}
}

// create is the app's backend creating its Slack app with a fresh configuration token.
func (s *ConnectorProviderAppsSuite) create(name string) ConnectorProviderApp {
	var created ConnectorProviderApp
	status, payload := s.serverClient.call(http.MethodPut, providerAppPath("slack_bot"), s.withToken(name))
	s.Require().Equal(http.StatusCreated, status, string(payload))
	s.Require().NoError(json.Unmarshal(payload, &created))
	return created
}

// logAttributes is the keys of a text log line, in order; a quoted value is skipped whole, so
// a key= inside a message is not one.
func logAttributes(line string) []string {
	var keys []string
	for _, found := range logAttribute.FindAllStringSubmatch(line, -1) {
		keys = append(keys, found[1])
	}
	return keys
}

var logAttribute = regexp.MustCompile(`(?:^| )([A-Za-z_][\w.]*)=("(?:[^"\\]|\\.)*"|\S*)`)

// withToken is a request naming the app name with the refresh token of a configuration token
// the fake Slack's admin just generated.
func (s *ConnectorProviderAppsSuite) withToken(name string) ConnectorProviderAppRequest {
	return ConnectorProviderAppRequest{Name: name, ConfigRefreshToken: s.slack.NewConfigToken()}
}

// freshToken is a configuration token of the test's own, for acting at the fake Slack as
// somebody else in the workspace would.
func (s *ConnectorProviderAppsSuite) freshToken() string {
	rotated, err := s.slackApps.Rotate(context.Background(), s.slack.NewConfigToken())
	s.Require().NoError(err)
	return rotated.Token
}

// slackApp is the fake Slack's app with id.
func (s *ConnectorProviderAppsSuite) slackApp(id string) fakeprovider.SlackApp {
	for _, app := range s.slack.SlackApps() {
		if app.AppID == id {
			return app
		}
	}
	s.FailNow("the fake Slack has no app " + id)
	return fakeprovider.SlackApp{}
}

// expireConfigToken makes the configuration token the router keeps for the test's app one
// that has expired, here and at the fake Slack.
func (s *ConnectorProviderAppsSuite) expireConfigToken() {
	_, err := s.store.GlobalDB().ExecContext(context.Background(),
		"UPDATE connector_config_tokens SET expires_at = now() - interval '1 minute' WHERE customer_id = ?", s.customerID())
	s.Require().NoError(err)
	s.slack.Advance(fakeprovider.ConfigTokenTTL)
}

// concurrently sends the two PUTs at once, each on a connection of its own, and returns their
// statuses in the order they were given.
func (s *ConnectorProviderAppsSuite) concurrently(first, second ConnectorProviderAppRequest) []int {
	statuses := make([]int, 2)
	errs := make([]error, 2)
	start := make(chan struct{})
	var wg sync.WaitGroup
	for i, sent := range []ConnectorProviderAppRequest{first, second} {
		wg.Go(func() {
			<-start
			statuses[i], errs[i] = s.put(sent)
		})
	}
	close(start)
	wg.Wait()
	for _, err := range errs {
		s.Require().NoError(err)
	}
	return statuses
}

// put is the backend's PUT without the suite's assertions, which may not run off the test
// goroutine.
func (s *ConnectorProviderAppsSuite) put(sent ConnectorProviderAppRequest) (int, error) {
	encoded, err := json.Marshal(sent)
	if err != nil {
		return 0, err
	}
	request, err := http.NewRequest(http.MethodPut, s.serverClient.requestURL(s.server.URL, providerAppPath("slack_bot")), bytes.NewReader(encoded))
	if err != nil {
		return 0, err
	}
	request.Header = s.serverClient.header.Clone()
	request.Header.Set("Content-Type", "application/json")
	response, err := s.server.Client().Do(request)
	if err != nil {
		return 0, err
	}
	defer response.Body.Close()
	_, err = io.Copy(io.Discard, response.Body)
	return response.StatusCode, err
}

// connection is a new app-owned connection of the test's app to the built-in slack.
func (s *ConnectorProviderAppsSuite) connection() string {
	var created Connection
	s.Require().Equal(http.StatusCreated, s.serverClient.do(http.MethodPost, "/v1/agents/connections", appOwned("slack_bot"), &created))
	return created.ID
}

// authorizeURL starts a consent for the connection and hands it off as the launch page does,
// and returns the Slack authorize URL the browser would be sent to.
func (s *ConnectorProviderAppsSuite) authorizeURL(connection string) *url.URL {
	var started Authorization
	status, payload := s.serverClient.call(http.MethodPost, "/v1/agents/connections/"+connection+"/authorizations", nil)
	s.Require().Equal(http.StatusCreated, status, string(payload))
	s.Require().NoError(json.Unmarshal(payload, &started))
	encoded, err := json.Marshal(map[string]string{"handoff_token": started.HandoffToken})
	s.Require().NoError(err)
	request, err := http.NewRequest(http.MethodPost, s.server.URL+connectorLaunchPath+started.ID, bytes.NewReader(encoded))
	s.Require().NoError(err)
	request.Header.Set("Content-Type", "application/json")
	request.Header.Set("Origin", providerAppPublicURL)
	response, err := s.server.Client().Do(request)
	s.Require().NoError(err)
	defer response.Body.Close()
	s.Require().Equal(http.StatusOK, response.StatusCode)
	var answered struct {
		AuthorizationURL string `json:"authorization_url"`
	}
	s.Require().NoError(json.NewDecoder(response.Body).Decode(&answered))
	parsed, err := url.Parse(answered.AuthorizationURL)
	s.Require().NoError(err)
	return parsed
}

// lookup is the client oauth2_code finds for the test's app's slack connection.
func (s *ConnectorProviderAppsSuite) lookup(registration core.ClientRegistrationMethod) (oauth2code.Client, bool, error) {
	return ConnectorClients(s.store, s.sealer, nil, func(string) string { return "" })(context.Background(),
		core.ConnectionRef{CustomerID: s.customerID(), ConnectionID: s.utils.uuid()},
		core.ResolvedManifest{ConnectorID: "slack_bot", Builtin: true}, registration)
}

// slackConnectorVerifiedWith stores a custom bot connector of the test's app that lists
// managed and verifies its events with secret, in the shape of providers/slack_bot.yaml.
func (s *ConnectorProviderAppsSuite) slackConnectorVerifiedWith(secret string) string {
	id := "custom_slack" + strings.ReplaceAll(s.utils.uuid(), "-", "")
	manifest, err := core.ParseManifest([]byte(`
id: ` + id + `
revision: 1
name: Slack, verified with another secret
endpoints:
  authorize: https://slack.com/oauth/v2/authorize
  token: https://slack.com/api/oauth.v2.access
schemes: [oauth2_code]
client:
  registration: [managed, operator]
  env: SLACK_BOT
scopes:
  list: [chat:write]
capture:
  - name: team_id
    from: token_response
    path: $.team.id
identity: [team_id]
channel:
  verifier:
    kind: secret_header
    secret: ` + secret + `
    header: X-Secret
  format: json
  signals:
    - kind: uninstalled
      match:
        $.event.type: app_uninstalled
      identity:
        team_id: $.team_id
`))
	s.Require().NoError(err)
	_, err = s.store.ConnectorDefinitions.Revise(context.Background(), s.customerID(), manifest)
	s.Require().NoError(err)
	return id
}

func providerAppPath(connector string) string {
	return "/v1/agents/connectors/" + connector + "/provider-app"
}

func operatorAppPath(customer string) string {
	return operatorAppPathFor(customer, "slack_bot")
}

func operatorAppPathFor(customer, connector string) string {
	return "/v1/manage/apps/" + customer + "/connectors/" + connector + "/provider-app"
}

// builtinNotFound is the answer of the staff route to a built-in connector that is not there for the app.
func builtinNotFound(connector string) ErrorDetail {
	return ErrorDetail{Type: ErrorTypeNotFound, Code: errcode.NotFound, DocURL: "https://getstream.io/agents/docs/api/errors/#not_found",
		Message: `the built-in connector with ID "` + connector + `" does not exist`}
}

// internalBuiltin seeds slack_bot under a new id as an internal built-in, which only an app with
// internal_connectors sees. The suite has a database of its own, so no other suite lists it.
func (s *ConnectorProviderAppsSuite) internalBuiltin() string {
	id := "internal_" + strings.ReplaceAll(s.utils.uuid(), "-", "")
	seedBuiltInAs(s.T(), s.store, s.slackBotYAML()+internalLine, id, 1, "")
	return id
}

func (s *ConnectorProviderAppsSuite) slackBotYAML() string {
	s.T().Helper()
	raw, err := fs.ReadFile(providers.FS, "slack_bot.yaml")
	s.Require().NoError(err)
	return string(raw)
}

const orphanDeleteFailed = "could not delete an unrecorded Slack app"

func managedAppNotFoundDetail(connectorID string) ErrorDetail {
	return ErrorDetail{
		Type:    ErrorTypeNotFound,
		Code:    errcode.NotFound,
		DocURL:  "https://getstream.io/agents/docs/api/errors/#not_found",
		Message: `the connector with ID "` + connectorID + `" has no provider app that the router created`,
	}
}

func (s *ConnectorProviderAppsSuite) seedConfigToken() {
	s.T().Helper()
	s.seedConfigTokenFor(s.customerID())
}

func (s *ConnectorProviderAppsSuite) seedConfigTokenFor(customerID string) {
	s.T().Helper()
	err := s.store.ConnectorConfigTokens.Upsert(s.T().Context(), &store.ConnectorConfigToken{
		CustomerID:   customerID,
		ConnectorID:  "slack_bot",
		TokensSealed: []byte("sealed-config-token"),
		KEKVersion:   1,
		ExpiresAt:    time.Now().Add(time.Hour).UTC(),
	})
	s.Require().NoError(err)
}

func (s *ConnectorProviderAppsSuite) insertCustomerOAuthClient(ctx context.Context) error {
	return s.insertCustomerOAuthClientFor(ctx, "slack_bot")
}

func (s *ConnectorProviderAppsSuite) insertCustomerOAuthClientFor(ctx context.Context, connectorID string) error {
	_, err := s.store.ConnectorOAuthClients.Upsert(ctx, &store.ConnectorOAuthClient{
		CustomerID:          s.customerID(),
		ConnectorID:         connectorID,
		Registration:        core.ClientCustomer,
		ClientID:            "customer-client-" + rand.Text(),
		AuthMethod:          core.AuthClientSecretPost,
		SecretSealed:        []byte("sealed-secret"),
		KEKVersion:          1,
		ProviderAppID:       "A" + rand.Text()[:12],
		SigningSecretSealed: []byte("sealed-signing"),
		SigningKEKVersion:   1,
	})
	return err
}

func slackInternalErrorResponse(r *http.Request) *http.Response {
	return &http.Response{
		StatusCode: http.StatusOK,
		Header:     http.Header{"Content-Type": []string{"application/json"}},
		Body:       io.NopCloser(strings.NewReader(`{"ok":false,"error":"internal_error"}`)),
		Request:    r,
	}
}

func (s *ConnectorProviderAppsSuite) assertOrphanDeleteLogged(loggedBefore int, appID, requestID, causeContains, secret string) {
	s.T().Helper()
	s.NotEmpty(requestID)
	lines := linesWith(s.logged, orphanDeleteFailed)
	s.Require().Len(lines, loggedBefore+1)
	line := lines[len(lines)-1]
	s.Contains(line, "level=ERROR")
	s.Contains(line, "provider_app="+appID)
	s.Contains(line, "request_id="+requestID)
	s.Contains(line, "app_id="+s.customerID())
	s.Contains(line, causeContains)
	s.Equal([]string{"time", "level", "msg", "provider_app", "request_id", "error", "app_id", "api_key"}, logAttributes(line))
	s.NotContains(line, "[redacted]")
	s.NotContains(line, "xoxe")
	if secret != "" {
		s.NotContains(line, secret)
	}
}

func (s *ConnectorProviderAppsSuite) assertProviderAppsNotConfigured(publicURL string) {
	s.T().Helper()
	public := s.router.publicURL
	s.T().Cleanup(func() { s.router.publicURL = public })
	s.router.publicURL = publicURL

	status, failure := s.serverClient.failureDetail(http.MethodPut, providerAppPath("slack_bot"), s.withToken("Acme"))
	s.Equal(http.StatusBadRequest, status)
	s.Equal(ErrorDetail{
		Type:    ErrorTypeInvalidRequest,
		Code:    errcode.NotConfigured,
		Message: "this deployment cannot create provider apps",
		DocURL:  "https://getstream.io/agents/docs/api/errors/#not_configured",
		Context: &ErrorContext{Feature: "provider_apps"},
	}, failure)
}

func (s *ConnectorProviderAppsSuite) assertInvalidBaseURLRefused(publicURL string) {
	s.T().Helper()
	s.assertProviderAppsNotConfigured(publicURL)

	status, failure := s.serverClient.failureDetail(http.MethodPost, "/v1/agents/connections/"+s.connection()+"/authorizations", nil)
	s.Equal(http.StatusBadRequest, status)
	s.Equal(ErrorDetail{
		Type:    ErrorTypeInvalidRequest,
		Code:    errcode.NotConfigured,
		Message: "this deployment cannot start consents",
		DocURL:  "https://getstream.io/agents/docs/api/errors/#not_configured",
		Context: &ErrorContext{Feature: "consents"},
	}, failure)
	s.Nil(ConnectorConsents(s.store, s.connectors, s.sealer, nil, publicURL))
}

func (s *ConnectorProviderAppsSuite) assertPublicURLRefusedForProviderApps(publicURL string) {
	s.T().Helper()
	s.assertProviderAppsNotConfigured(publicURL)

	status, failure := s.serverClient.failureDetail(http.MethodPost, "/v1/agents/connections/"+s.connection()+"/authorizations", nil)
	s.Equal(http.StatusBadRequest, status)
	s.Equal(codeNoOAuthClient, failure.Code)
	s.NotContains(failure.Message, "provider-app")
	s.Contains(failure.Message, "oauth-client")

	request := session.ConsentRequest{CustomerID: s.customerID(), ConnectorID: s.userSlackConnector(), UserID: "chat-user"}
	_, err := ConnectorConsents(s.store, s.connectors, s.sealer, nil, publicURL)(s.T().Context(), request)
	s.Require().Error(err)
	s.NotContains(err.Error(), "provider-app")
	s.Contains(err.Error(), "oauth-client")
}

func (s *ConnectorProviderAppsSuite) assertInvalidRequestDetail(rawBody []byte, status int, wantMessage string) {
	s.T().Helper()
	s.Equal(http.StatusBadRequest, status, string(rawBody))
	var envelope map[string]any
	s.Require().NoError(json.Unmarshal(rawBody, &envelope))
	s.Equal([]string{"duration", "error"}, slices.Sorted(maps.Keys(envelope)))
	detail, ok := envelope["error"].(map[string]any)
	s.Require().True(ok)
	s.Equal([]string{"code", "doc_url", "message", "type"}, slices.Sorted(maps.Keys(detail)))

	var answered ErrorResponse
	s.Require().NoError(json.Unmarshal(rawBody, &answered))
	s.Equal(ErrorDetail{
		Type:    ErrorTypeInvalidRequest,
		Code:    errcode.InvalidRequest,
		Message: wantMessage,
		DocURL:  "https://getstream.io/agents/docs/api/errors/#invalid_request",
	}, answered.Error)
}

func (s *ConnectorProviderAppsSuite) assertInvalidManifestURLResponse(rawBody []byte, status int, forbidden ...string) {
	s.T().Helper()
	s.assertInvalidRequestDetail(rawBody, status, providerAppsUnavailableMessage)
	for _, secret := range forbidden {
		s.NotContains(string(rawBody), secret)
	}
}

func (s *ConnectorProviderAppsSuite) slackConnectorWithSubscriptions(count int) string {
	s.T().Helper()
	return s.customSlackConnector(func(manifest *core.Manifest) {
		manifest.Channel.Subscriptions = make([]string, count)
		for i := range count {
			manifest.Channel.Subscriptions[i] = fmt.Sprintf("event_%d", i)
		}
	})
}

// customSlackConnector saves slack_bot.yaml as a custom connector, after edit has changed its manifest.
func (s *ConnectorProviderAppsSuite) customSlackConnector(edit func(*core.Manifest)) string {
	s.T().Helper()
	id := "custom_slack" + strings.ReplaceAll(s.utils.uuid(), "-", "")
	file := strings.Replace(withoutOwners(s.T(), s.slackBotYAML()), "\nid: slack_bot\n", "\nid: "+id+"\n", 1)
	manifest, err := core.ParseManifest([]byte(file))
	s.Require().NoError(err)
	edit(&manifest)
	_, err = s.store.ConnectorDefinitions.Revise(s.T().Context(), s.customerID(), manifest)
	s.Require().NoError(err)
	return id
}

func (s *ConnectorProviderAppsSuite) userSlackConnector() string {
	s.T().Helper()
	id := "custom_slackbot" + strings.ReplaceAll(s.utils.uuid(), "-", "")
	s.reviseSlackConnector(id)
	return id
}

func (s *ConnectorProviderAppsSuite) reviseSlackConnector(id string) {
	s.T().Helper()
	file := strings.Replace(withoutOwners(s.T(), s.slackBotYAML()), "\nid: slack_bot\n", "\nid: "+id+"\n", 1)
	copied, err := core.ParseManifest([]byte(file))
	s.Require().NoError(err)
	_, err = s.store.ConnectorDefinitions.Revise(s.T().Context(), s.customerID(), copied)
	s.Require().NoError(err)
}

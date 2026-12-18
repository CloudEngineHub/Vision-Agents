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
	"net/http"
	"net/url"
	"regexp"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/GetStream/Vision-Agents/acceleration/internal/connectors/core"
	"github.com/GetStream/Vision-Agents/acceleration/internal/connectors/fakeprovider"
	"github.com/GetStream/Vision-Agents/acceleration/internal/connectors/providers"
	"github.com/GetStream/Vision-Agents/acceleration/internal/connectors/schemes/oauth2code"
	"github.com/GetStream/Vision-Agents/acceleration/internal/connectors/slackapps"
	"github.com/GetStream/Vision-Agents/acceleration/internal/connectors/verifiers/hmacheader"
	"github.com/GetStream/Vision-Agents/acceleration/internal/errcode"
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
	logged *lockedLog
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

// dropOnCreate passes each request on to base, and calls drop once Slack has answered the request
// that creates an app.
type dropOnCreate struct {
	base http.RoundTripper
	drop func()
}

func (d dropOnCreate) RoundTrip(r *http.Request) (*http.Response, error) {
	resp, err := d.base.RoundTrip(r)
	if strings.HasSuffix(r.URL.Path, "apps.manifest.create") {
		d.drop()
	}
	return resp, err
}

// A PUT whose app loses internal_connectors while Slack creates the app answers 404, as for an
// unknown connector. The app Slack made is deleted.
func (s *ConnectorProviderAppsSuite) TestAPutWhoseAppLosesTheConnectorDuringTheCreateIsNotFoundAndDeletesTheApp() {
	s.useInternalApp()
	connector := s.internalBuiltin()
	client := *s.slack.Client()
	client.Transport = dropOnCreate{base: client.Transport, drop: s.dropInternalConnectors}
	apps, err := slackapps.New(slackapps.Config{HTTP: &client, BaseURL: s.slack.URL + fakeprovider.PathSlackAPI})
	s.Require().NoError(err)
	was := s.router.slackApps
	s.router.slackApps = apps
	s.T().Cleanup(func() { s.router.slackApps = was })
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
	s.Require().NotNil(manifest.Settings.EventSubscriptions, "the events URL is set once the app id is known")
	s.Equal(providerAppPublicURL+providerAppEventsPath+"slack_bot/"+app.AppID, manifest.Settings.EventSubscriptions.RequestURL)
	s.Equal([]string{"message.channels", "message.im", "tokens_revoked"}, manifest.Settings.EventSubscriptions.BotEvents,
		"slack_bot.yaml's channel.subscriptions")
	s.Equal(1, app.Updates, "created without the URL, then updated with it")

	record, signing, err := ProviderApp(context.Background(), s.store, s.sealer, nil, "slack_bot", app.AppID)
	s.Require().NoError(err)
	s.Equal(s.customerID(), record.CustomerID, "the app's events reach this customer")
	s.Equal(app.SigningSecret, signing)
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
	lost := linesWith(s.logged, configTokenLost)
	s.Require().Len(lost, logged+1, "one error for the pair, not one for each save")
	line := lost[len(lost)-1]
	s.Contains(line, "level=ERROR")
	s.Contains(line, s.customerID())
	s.Contains(line, "slack_bot")
	s.Contains(line, "attempts=3")
	s.Equal([]string{"time", "level", "msg", "app_id", "connector", "attempts", "error"}, logAttributes(line),
		"no field beside these, so none can hold the sealed pair or a token")
	// The router's logger masks a Slack token as [redacted], so a token the line held would show as that.
	s.NotContains(line, "[redacted]", "neither the configuration token nor its refresh token is logged")
	s.False(strings.Contains(s.logged.String(), "xoxe"), "nor in the clear")
	s.False(strings.Contains(s.logged.String(), given), "nor the refresh token the call sent")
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
	status, failure := s.serverClient.failure(http.MethodDelete, providerAppPath("slack_bot"), nil)
	s.Equal(http.StatusNotFound, status)
	s.Equal(`the connector with ID "slack_bot" has no provider app that the router created`, failure)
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
	shipped, err := fs.ReadFile(providers.FS, "slack_bot.yaml")
	s.Require().NoError(err)
	seedBuiltInAs(s.T(), s.store, string(shipped)+internalLine, id, 1, "")
	return id
}

//go:build integration

package api

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strconv"
	"strings"
	"testing"
	"testing/fstest"
	"time"

	"github.com/GetStream/Vision-Agents/acceleration/internal/appkeys/appkeystest"
	"github.com/GetStream/Vision-Agents/acceleration/internal/connectors/core"
	"github.com/GetStream/Vision-Agents/acceleration/internal/connectors/fakeprovider"
	"github.com/GetStream/Vision-Agents/acceleration/internal/connectors/schemes/apikey"
	"github.com/GetStream/Vision-Agents/acceleration/internal/connectors/schemes/bearer"
	"github.com/GetStream/Vision-Agents/acceleration/internal/connectors/schemes/none"
	"github.com/GetStream/Vision-Agents/acceleration/internal/connectors/schemes/oauth2cc"
	"github.com/GetStream/Vision-Agents/acceleration/internal/connectors/schemes/oauth2code"
	httpsource "github.com/GetStream/Vision-Agents/acceleration/internal/connectors/sources/http"
	"github.com/GetStream/Vision-Agents/acceleration/internal/connectors/sources/mcp"
	"github.com/GetStream/Vision-Agents/acceleration/internal/connectors/toolchanges/toolchangestest"
	"github.com/GetStream/Vision-Agents/acceleration/internal/egress"
	"github.com/GetStream/Vision-Agents/acceleration/internal/store"
)

// suiteConnectorTimeout bounds one request a connection's client sends in the router suites:
// the router's connectorHTTPTimeout (cmd/router), 10 s.
const suiteConnectorTimeout = 10 * time.Second

// ConnectionToolsSuite sets a connection's credentials, validates it and reads its tools, end
// to end: the router's resolver and core.Transports over the suite's database, the mcp source,
// and T5's fake provider as the token endpoint and the MCP server. One fake serves the whole
// suite, since the schemes the router is built with are fixed when it starts; each test makes
// its own connector and connection in the suite's app.
type ConnectionToolsSuite struct {
	RouterSuite
	// logged is what the router logged, for a test of the credential event lines.
	logged   *lockedLog
	provider *fakeprovider.Server
	// token is an access token the fake issued, which its MCP endpoint takes: the value a
	// bearer connection is given. Synthetic, fresh per suite.
	token string
	// builtinID is the built-in connector the test's builtin made last.
	builtinID string
	// kms wraps the apps' data keys, so a test can seal a connection's credentials under one
	// or make KMS refuse to unwrap it.
	kms *appkeystest.KMS
	// afterList, when set, runs after the mcp source listed a connection's tools, before the
	// validate goes on: where a consent can finish while a validate is listing.
	afterList func()
}

// afterListSource is the mcp source that calls the suite's afterList once Discover returns.
type afterListSource struct {
	core.ToolSource
	suite *ConnectionToolsSuite
}

func (a *afterListSource) Discover(ctx context.Context, b core.ResolvedBinding) ([]core.ToolSpec, error) {
	specs, err := a.ToolSource.Discover(ctx, b)
	if hook := a.suite.afterList; hook != nil {
		hook()
	}
	return specs, err
}

// DiscoverInstructions is Discover's, for a validate of a custom connector, which also reads
// what the server says about its tools.
func (a *afterListSource) DiscoverInstructions(ctx context.Context, b core.ResolvedBinding) ([]core.ToolSpec, string, error) {
	specs, text, err := a.ToolSource.(core.InstructedSource).DiscoverInstructions(ctx, b)
	if hook := a.suite.afterList; hook != nil {
		hook()
	}
	return specs, text, err
}

func TestConnectionToolsSuite(t *testing.T) {
	runSuite(t, new(ConnectionToolsSuite))
}

// SetupSuite builds the schemes against the fake: oauth2_code with the operator's client in
// the environment as FAKE_MCP_CLIENT_ID and _SECRET for a built-in and the app's own for a
// custom connector (withFakeClient), oauth2_client_credentials, bearer and
// none, and the mcp source. Every connection's client reaches the fake on loopback.
func (s *ConnectionToolsSuite) SetupSuite() {
	s.provider = fakeprovider.New(s.T(), fakeprovider.ClientCredentials)
	environment := map[string]string{"FAKE_MCP_CLIENT_ID": s.provider.ClientID, "FAKE_MCP_CLIENT_SECRET": s.provider.ClientSecret}
	code, err := oauth2code.New(oauth2code.Config{
		HTTP: s.provider.Client(),
		Clients: func(ctx context.Context, ref core.ConnectionRef, m core.ResolvedManifest, registration core.ClientRegistrationMethod) (oauth2code.Client, bool, error) {
			return ConnectorClients(s.store, s.sealer, nil, func(name string) string { return environment[name] })(ctx, ref, m, registration)
		},
		PublicEndpoint: loopbackOrPublic,
	})
	s.Require().NoError(err)
	clientCredentials, err := oauth2cc.New(oauth2cc.Config{HTTP: s.provider.Client(), PublicEndpoint: loopbackOrPublic})
	s.Require().NoError(err)
	s.connectors = core.Registry{
		Schemes: map[string]core.Scheme{oauth2code.Name: code, oauth2cc.Name: clientCredentials,
			bearer.Name: bearer.New(), none.Name: none.New(), apikey.Name: apikey.New()},
		ToolSources: map[string]core.ToolSource{mcp.Kind: &afterListSource{ToolSource: mcp.New(), suite: s}},
	}
	s.connectorHTTP = s.provider.Client()
	s.token = s.issue()
	s.logged = &lockedLog{}
	s.logs = s.logged
	s.kms = appkeystest.NewKMS()
	s.dataKeys = s.kms
	s.RouterSuite.SetupSuite()
}

func (s *ConnectionToolsSuite) SetupTest() {
	s.useFixture("standard")
}

func (s *ConnectionToolsSuite) TestOnlyTheAppsBackendMaySetCredentials() {
	s.assertPosture(serverOnly, func(as *testClient) int {
		id := s.connection(bearer.Name)
		return as.do(http.MethodPut, "/v1/agents/connections/"+id+"/credentials", s.bearerToken(1, s.token), nil)
	})
}

func (s *ConnectionToolsSuite) TestOnlyTheAppsBackendMayValidateAndReadTools() {
	id := s.connected(bearer.Name)

	s.assertPosture(serverOnly, func(as *testClient) int {
		return as.do(http.MethodPost, "/v1/agents/connections/"+id+"/validate", nil, nil)
	})
	s.assertPosture(serverOnly, func(as *testClient) int {
		return as.do(http.MethodGet, "/v1/agents/connections/"+id+"/tools", nil, nil)
	})
}

func (s *ConnectionToolsSuite) TestAnotherAppIsToldTheConnectionDoesNotExist() {
	id := s.connected(bearer.Name)

	s.assertHiddenFromOtherApps(func(as *testClient) int {
		return as.do(http.MethodPut, "/v1/agents/connections/"+id+"/credentials", s.bearerToken(2, s.token), nil)
	})
	s.assertHiddenFromOtherApps(func(as *testClient) int {
		return as.do(http.MethodPost, "/v1/agents/connections/"+id+"/validate", nil, nil)
	})
	s.assertHiddenFromOtherApps(func(as *testClient) int {
		return as.do(http.MethodGet, "/v1/agents/connections/"+id+"/tools", nil, nil)
	})
}

// TestATokenIsStoredAndNeverShownAgain: no answer of any connection operation carries it.
func (s *ConnectionToolsSuite) TestATokenIsStoredAndNeverShownAgain() {
	id := s.connection(bearer.Name)

	status, body := s.serverClient.call(http.MethodPut, "/v1/agents/connections/"+id+"/credentials", s.bearerToken(1, s.token))

	s.Require().Equal(http.StatusOK, status, string(body))
	var connection Connection
	s.Require().NoError(json.Unmarshal(body, &connection))
	s.Equal(ConnectionStatus(store.ConnectionConnected), connection.Status)
	s.Equal(2, connection.Revision)
	for _, path := range []string{"", "/tools"} {
		_, read := s.serverClient.call(http.MethodGet, "/v1/agents/connections/"+id+path, nil)
		s.NotContains(string(read), s.token, path)
	}
	_, validated := s.serverClient.call(http.MethodPost, "/v1/agents/connections/"+id+"/validate", nil)
	s.NotContains(string(body)+string(validated), s.token)
}

func (s *ConnectionToolsSuite) TestAStaleExpectedRevisionIsAConflict() {
	id := s.connected(bearer.Name)

	status := s.serverClient.do(http.MethodPut, "/v1/agents/connections/"+id+"/credentials", s.bearerToken(1, "another-token"), nil)

	s.Equal(http.StatusConflict, status)
	s.Equal(2, s.get(id).Revision, "the credentials stayed as they were")
}

func (s *ConnectionToolsSuite) TestAValueTheSchemeDoesNotTakeIsRefusedWithoutBeingQuoted() {
	id := s.connection(bearer.Name)

	status, body := s.serverClient.call(http.MethodPut, "/v1/agents/connections/"+id+"/credentials",
		map[string]any{"expected_revision": 1, "values": map[string]string{"password": "do-not-echo-me"}})

	s.Equal(http.StatusBadRequest, status)
	s.Contains(string(body), `"message":"values must not contain the key \"password\": use \"token\""`)
	s.NotContains(string(body), "do-not-echo-me")
	s.Equal(ConnectionStatus(store.ConnectionPending), s.get(id).Status)
}

func (s *ConnectionToolsSuite) TestAConnectorThatNeedsNoCredentialIsActivatedWithNothing() {
	id := s.connection(none.Name)

	var connection Connection
	s.Require().Equal(http.StatusOK, s.serverClient.do(http.MethodPut, "/v1/agents/connections/"+id+"/credentials",
		map[string]any{"expected_revision": 1}, &connection))

	s.Equal(ConnectionStatus(store.ConnectionConnected), connection.Status)
}

// TestAClientCredentialsConnectionIsSetUpWithItsClient: what no endpoint took before this
// one, so an app-owned oauth2_client_credentials connection (a Salesforce integration user)
// could not be set up. The client is tried at the token endpoint at once, and the token it
// gets lists the tools.
func (s *ConnectionToolsSuite) TestAClientCredentialsConnectionIsSetUpWithItsClient() {
	id := s.connection(oauth2cc.Name)

	var connection Connection
	s.Require().Equal(http.StatusOK, s.serverClient.do(http.MethodPut, "/v1/agents/connections/"+id+"/credentials",
		map[string]any{"expected_revision": 1, "values": map[string]string{
			oauth2cc.SuppliedClientID: s.provider.ClientID, oauth2cc.SuppliedClientSecret: s.provider.ClientSecret,
		}}, &connection))

	s.Equal(ConnectionStatus(store.ConnectionConnected), connection.Status)
	s.Equal(validationConnected, string(s.validate(id).Status))
}

// TestAWrongClientSecretIsRefusedWithTheErrorCodeOfTheProvider: the caller is told the error
// code that the token endpoint answered, and which values to check.
func (s *ConnectionToolsSuite) TestAWrongClientSecretIsRefusedWithTheErrorCodeOfTheProvider() {
	id := s.connection(oauth2cc.Name)

	status, body := s.serverClient.call(http.MethodPut, "/v1/agents/connections/"+id+"/credentials",
		map[string]any{"expected_revision": 1, "values": map[string]string{
			oauth2cc.SuppliedClientID: s.provider.ClientID, oauth2cc.SuppliedClientSecret: "not-the-secret",
		}})

	s.Equal(http.StatusBadRequest, status)
	var failure struct{ Error APIError }
	s.Require().NoError(json.Unmarshal(body, &failure))
	s.Equal(`the provider refused the client with the error "invalid_client": check client_id, client_secret `+
		"and the settings of the client at the provider", failure.Error.Message)
	s.Equal(ConnectionStatus(store.ConnectionPending), s.get(id).Status)
}

// This connector's client credentials take tokens on a host each connection gives, as
// Salesforce's did on the org's My Domain at revision 4. The token request must go to the host the connection
// gave, not to the manifest's endpoints.token, which cannot be reached here.
func (s *ConnectionToolsSuite) TestAClientCredentialsConnectionGetsItsTokenAtTheHostItWasCreatedWith() {
	port := strings.TrimPrefix(s.provider.URL, "https://127.0.0.1:")
	id := "custom_tools" + strings.ReplaceAll(s.utils.uuid(), "-", "")
	manifest, err := core.ParseManifest([]byte(s.manifest(id, 1, oauth2cc.Name, "") +
		"inputs:\n  - name: host\n    pattern: '127\\.0\\.0\\.1'\n    optional: true\n" +
		"scheme_endpoints:\n  oauth2_client_credentials:\n    token: https://{host}:" + port + fakeprovider.PathToken + "\n" +
		"    mcp: " + s.provider.URL + fakeprovider.PathMCP + "\n"))
	s.Require().NoError(err)
	manifest.Endpoints["token"] = "https://tokens.invalid/token"
	_, err = s.store.ConnectorDefinitions.Revise(context.Background(), s.customerID(), manifest)
	s.Require().NoError(err)

	var created, connection Connection
	s.Require().Equal(http.StatusCreated, s.serverClient.do(http.MethodPost, "/v1/agents/connections", appOwned(id, "host", "127.0.0.1"), &created))
	s.Require().Equal(http.StatusOK, s.serverClient.do(http.MethodPut, "/v1/agents/connections/"+created.ID+"/credentials",
		map[string]any{"expected_revision": 1, "values": map[string]string{
			oauth2cc.SuppliedClientID: s.provider.ClientID, oauth2cc.SuppliedClientSecret: s.provider.ClientSecret,
		}}, &connection))

	s.Equal(ConnectionStatus(store.ConnectionConnected), connection.Status)
	s.Equal(map[string]string{"host": "127.0.0.1"}, connection.Inputs)
	status, failure := s.serverClient.failureDetail(http.MethodPost, "/v1/agents/connections", appOwned(id))
	s.Equal(http.StatusBadRequest, status)
	s.Equal(ErrorDetail{Message: `inputs.host is required when auth_scheme is "oauth2_client_credentials"`, Type: failure.Type,
		Code: "invalid_request", DocURL: failure.DocURL}, failure)
}

// Salesforce's MCP server refuses a client credentials token, so the connector takes only a
// sign-in. A client credentials connection is refused as for any scheme a connector does not
// offer, and so is My Domain, the input only that scheme used.
func (s *ConnectionToolsSuite) TestASalesforceConnectionTakesOnlyASignIn() {
	s.seedConnectors()
	refused := map[string]map[string]any{
		`the connector with ID "salesforce" has no auth scheme "oauth2_client_credentials"`: withScheme(appOwned("salesforce"), oauth2cc.Name),
		`the connector with ID "salesforce" has no input "my_domain"`:                       withScheme(appOwned("salesforce", "my_domain", "acme.my.salesforce.com"), oauth2code.Name),
	}
	for message, body := range refused {
		status, failure := s.serverClient.failureDetail(http.MethodPost, "/v1/agents/connections", body)
		s.Equal(http.StatusBadRequest, status, message)
		s.Equal(ErrorDetail{Message: message, Type: ErrorTypeInvalidRequest, Code: "invalid_request", DocURL: failure.DocURL}, failure)
	}

	var created Connection
	s.Require().Equal(http.StatusCreated, s.serverClient.do(http.MethodPost, "/v1/agents/connections", appOwned("salesforce"), &created))
	s.Equal(oauth2code.Name, created.AuthScheme)
	s.Equal(map[string]string{"environment": "production", "server": "sobject-reads"}, created.Inputs)
}

// orgInput declares an optional input org.
const orgInput = "inputs:\n  - name: org\n    pattern: '[a-z]+'\n    optional: true\n"

// savedAgainOn is a bearer connection that stored org on revision 1 of a connector, after its
// token is saved again once revision 2, which has extra, is the latest.
func (s *ConnectionToolsSuite) savedAgainOn(extra string) (id string, saved Connection) {
	connector := s.builtin(bearer.Name, 1, orgInput)
	var created Connection
	s.Require().Equal(http.StatusCreated, s.serverClient.do(http.MethodPost, "/v1/agents/connections", appOwned(connector, "org", "acme"), &created))
	s.Require().Equal(http.StatusOK, s.serverClient.do(http.MethodPut, "/v1/agents/connections/"+created.ID+"/credentials", s.bearerToken(1, s.token), nil))
	s.builtin(bearer.Name, 2, extra)
	s.Require().Equal(http.StatusOK, s.serverClient.do(http.MethodPut, "/v1/agents/connections/"+created.ID+"/credentials",
		s.bearerToken(s.get(created.ID).Revision, s.token), &saved))
	return created.ID, saved
}

// A token saved again moves a bearer connection to a latest revision that dropped an input it
// stored, and the move stores its inputs without that one. The connection is current, works,
// and a build from before this change reads it too. On base it stayed on revision 1, outdated.
func (s *ConnectionToolsSuite) TestATokenSavedAgainOnARevisionThatDroppedAStoredInputMovesTheConnectionWithoutIt() {
	id, saved := s.savedAgainOn("")

	s.Equal(2, saved.DefinitionRevision)
	s.Equal(ConnectionDefinitionStatus(store.DefinitionCurrent), saved.DefinitionStatus)
	s.Empty(saved.Inputs)
	s.NoError(s.resolvesOnAnOlderBuild(id))
	s.Equal(validationConnected, string(s.validate(id).Status))
}

// A token saved again on a revision that still declares the stored input keeps it, as on base.
func (s *ConnectionToolsSuite) TestATokenSavedAgainOnARevisionThatKeepsTheStoredInputsKeepsThem() {
	_, saved := s.savedAgainOn(orgInput)

	s.Equal(2, saved.DefinitionRevision)
	s.Equal(map[string]string{"org": "acme"}, saved.Inputs)
}

// A new Salesforce connection reaches the read-only server unless it picks sobject-all, and a
// server the connector does not offer is refused when the connection is made.
func (s *ConnectionToolsSuite) TestASalesforceConnectionPicksSObjectAllOnlyWhenAsked() {
	s.seedConnectors()
	var full Connection
	s.Require().Equal(http.StatusCreated, s.serverClient.do(http.MethodPost, "/v1/agents/connections",
		appOwned("salesforce", "environment", "sandbox", "server", "sobject-all"), &full))
	s.Equal(map[string]string{"environment": "sandbox", "server": "sobject-all"}, full.Inputs)

	status, failure := s.serverClient.failureDetail(http.MethodPost, "/v1/agents/connections",
		appOwned("salesforce", "server", "sobject-mutations"))

	s.Equal(http.StatusBadRequest, status)
	s.Equal(ErrorDetail{Message: `inputs.server must be "sobject-reads" or "sobject-all"`, Type: ErrorTypeInvalidRequest,
		Code: "invalid_request", DocURL: failure.DocURL}, failure)
}

func (s *ConnectionToolsSuite) TestCredentialsWhoseEndpointIsRefusedAreToldTheSameAndTheLogSaysWhy() {
	for endpoint, cause := range map[string]string{
		"https://tokens.invalid/token": "egress: endpoint host could not be resolved",
		"https://localhost/token":      "egress: endpoint host resolved to a non-public address",
		"https://10.0.0.1/token":       "egress: endpoint host is not publicly routable",
	} {
		id := "custom_tools" + strings.ReplaceAll(s.utils.uuid(), "-", "")
		manifest, err := core.ParseManifest([]byte(s.manifest(id, 1, oauth2cc.Name, "")))
		s.Require().NoError(err)
		manifest.Endpoints["token"] = endpoint
		_, err = s.store.ConnectorDefinitions.Revise(context.Background(), s.customerID(), manifest)
		s.Require().NoError(err)

		status, body := s.serverClient.call(http.MethodPut, "/v1/agents/connections/"+s.connectionTo(id)+"/credentials",
			map[string]any{"expected_revision": 1, "values": map[string]string{
				oauth2cc.SuppliedClientID: s.provider.ClientID, oauth2cc.SuppliedClientSecret: s.provider.ClientSecret,
			}})

		s.Equal(http.StatusBadRequest, status)
		var failure struct{ Error APIError }
		s.Require().NoError(json.Unmarshal(body, &failure))
		s.Equal(`the endpoint "`+endpoint+`" must be an https URL of a public host that has a DNS record`, failure.Error.Message)
		s.Contains(s.logged.String(), "must be an https URL of a public host that has a DNS record: "+cause)
	}
}

// TestAnImportedGrantConnectsWithTheConnectorsEndpoints: the grant names no endpoint and no
// client; the scheme takes both from the manifest and the operator's environment.
func (s *ConnectionToolsSuite) TestAnImportedGrantConnectsWithTheConnectorsEndpoints() {
	id := s.connection(oauth2code.Name)

	var connection Connection
	s.Require().Equal(http.StatusOK, s.serverClient.do(http.MethodPut, "/v1/agents/connections/"+id+"/credentials",
		s.importedGrant(s.token, "chat:write"), &connection))

	s.Equal(ConnectionStatus(store.ConnectionConnected), connection.Status)
	s.Equal([]string{"chat:write"}, connection.GrantedScopes)
	s.Equal(validationConnected, string(s.validate(id).Status))
}

func (s *ConnectionToolsSuite) TestAStoredClientThatTheRouterCannotOpenGetsA500() {
	connector := s.connector(oauth2code.Name, "")
	id := s.connectionTo(connector)
	_, err := s.store.ConnectorOAuthClients.Upsert(s.T().Context(), &store.ConnectorOAuthClient{
		CustomerID: s.customerID(), ConnectorID: connector, Registration: core.ClientCustomer,
		ClientID: s.provider.ClientID, SecretSealed: []byte("not sealed"), KEKVersion: 1})
	s.Require().NoError(err)

	status, body := s.serverClient.call(http.MethodPut, "/v1/agents/connections/"+id+"/credentials",
		s.importedGrant(s.token, "chat:write"))

	s.Equal(http.StatusInternalServerError, status)
	var answered ErrorResponse
	s.Require().NoError(json.Unmarshal(body, &answered))
	s.Equal("internal_error", answered.Error.Code)
	for _, hidden := range []string{"auth:", "does not open", "customer client"} {
		s.NotContains(string(body), hidden)
	}
}

// TestAnImportedGrantIsAuditedAndLoggedByTheTokensItReplaced: the credentials write names the
// tokens it stored by fingerprint on its audit row and its log line, a second one those it
// replaced, and the connector's refresh_ttl shows as when the refresh token expires (AI-990).
// No token is logged.
func (s *ConnectionToolsSuite) TestAnImportedGrantIsAuditedAndLoggedByTheTokensItReplaced() {
	connector := s.connector(oauth2code.Name, "refresh:\n  refresh_ttl: 720h\n")
	var created Connection
	s.Require().Equal(http.StatusCreated, s.serverClient.do(http.MethodPost, "/v1/agents/connections", appOwned(connector), &created))
	firstAccess, firstRefresh := "first-access-"+s.utils.uuid(), "first-refresh-"+s.utils.uuid()
	secondAccess, secondRefresh := "second-access-"+s.utils.uuid(), "second-refresh-"+s.utils.uuid()
	for revision, tokens := range [][2]string{{firstAccess, firstRefresh}, {secondAccess, secondRefresh}} {
		grant := s.importedGrant(tokens[0], "chat:write")
		grant["expected_revision"] = revision + 1
		grant["values"].(map[string]string)[oauth2code.SuppliedRefreshToken] = tokens[1]
		s.Require().Equal(http.StatusOK, s.serverClient.do(http.MethodPut, "/v1/agents/connections/"+created.ID+"/credentials", grant, nil))
	}

	var page ConnectorAuditPage
	s.Require().Equal(http.StatusOK, s.serverClient.do(http.MethodGet, "/v1/agents/connector-audit?connection_id="+created.ID, nil, &page))
	s.Require().Len(page.Items, 2)
	first, second := page.Items[1].Credential, page.Items[0].Credential
	s.Require().NotNil(first)
	s.Require().NotNil(second)
	s.Equal(core.Fingerprint(firstAccess), first.AccessFingerprint)
	s.Equal(core.Fingerprint(firstRefresh), first.RefreshFingerprint)
	s.Empty(first.PreviousAccessFingerprint)
	s.Equal(core.Fingerprint(secondAccess), second.AccessFingerprint)
	s.Equal(core.Fingerprint(firstAccess), second.PreviousAccessFingerprint)
	s.Equal(core.Fingerprint(firstRefresh), second.PreviousRefreshFingerprint)
	s.True(second.Rotated)
	s.Require().NotNil(second.AccessExpiresAt)
	s.Require().NotNil(second.RefreshExpiresAt, "the connector's refresh_ttl")
	s.WithinDuration(time.Now().Add(720*time.Hour), *second.RefreshExpiresAt, time.Minute)

	var line string
	for l := range strings.Lines(s.logged.String()) {
		if strings.Contains(l, "event=grant_created") && strings.Contains(l, " connection="+created.ID+" ") &&
			strings.Contains(l, " access_fingerprint="+core.Fingerprint(secondAccess)) {
			line = l
		}
	}
	s.Require().NotEmpty(line, "one INFO line for the second credentials write")
	s.Contains(line, "level=INFO")
	s.Contains(line, " previous_access_fingerprint="+core.Fingerprint(firstAccess))
	s.Contains(line, " refresh_fingerprint="+core.Fingerprint(secondRefresh))
	s.Contains(line, " rotated=true")
	for _, token := range []string{firstAccess, firstRefresh, secondAccess, secondRefresh} {
		s.NotContains(s.logged.String(), token)
	}
}

func (s *ConnectionToolsSuite) TestValidateListsTheToolsAndToolsReadsThemBack() {
	id := s.connected(bearer.Name)

	validation := s.validate(id)
	var tools ConnectionTools
	s.Require().Equal(http.StatusOK, s.serverClient.do(http.MethodGet, "/v1/agents/connections/"+id+"/tools", nil, &tools))

	s.Equal(validationConnected, string(validation.Status))
	s.Require().NotNil(validation.CheckedAt)
	s.Equal(validation.ToolsDigest, tools.Digest)
	s.Equal(validation.CheckedAt.UTC(), tools.CheckedAt.UTC())
	var names []string
	for _, tool := range tools.Tools {
		names = append(names, tool.Name)
		s.Len(tool.SchemaDigest, 64, tool.Name)
	}
	s.Equal([]string{"echo", "fail"}, names, "both of the fake's tools/list pages")
}

// TestValidateShowsWhatACustomServerSaysBesideItsTools: the text is trimmed as a session
// trims it, so an unchanged text compares equal to the pin. It is no tool, so the tools and
// their digest are what they are when the server says nothing.
func (s *ConnectionToolsSuite) TestValidateShowsWhatACustomServerSaysBesideItsTools() {
	id := s.connected(bearer.Name)
	silent := s.validate(id).ToolsDigest
	s.provider.InstructMCP("\n  " + instructionsToQuoteIDs + " \t\n")
	s.T().Cleanup(func() { s.provider.InstructMCP("") })

	validation := s.validate(id)
	var tools ConnectionTools
	s.Require().Equal(http.StatusOK, s.serverClient.do(http.MethodGet, "/v1/agents/connections/"+id+"/tools", nil, &tools))

	s.Equal(validationConnected, string(validation.Status), "nothing is pinned yet")
	s.Require().NotNil(tools.Instructions)
	s.Equal(instructionsToQuoteIDs, tools.Instructions.Text)
	s.Len(tools.Instructions.Digest, 64)
	var names []string
	for _, tool := range tools.Tools {
		names = append(names, tool.Name)
	}
	s.Equal([]string{"echo", "fail"}, names)
	s.Equal(silent, validation.ToolsDigest)
	s.Equal(validation.ToolsDigest, tools.Digest)
}

// TestInstructionsPinnedAsTheServerSaysThemNowAreNoChange: a pin equal to what the server
// says now is not reported, and one that differs is.
func (s *ConnectionToolsSuite) TestInstructionsPinnedAsTheServerSaysThemNowAreNoChange() {
	id := s.connected(bearer.Name)
	s.provider.InstructMCP(instructionsToQuoteIDs)
	s.T().Cleanup(func() { s.provider.InstructMCP("") })
	s.validate(id)
	var tools ConnectionTools
	s.Require().Equal(http.StatusOK, s.serverClient.do(http.MethodGet, "/v1/agents/connections/"+id+"/tools", nil, &tools))
	s.Require().NotNil(tools.Instructions)
	s.pin(id, map[string]string{core.InstructionsPin: tools.Instructions.Digest})

	s.Equal(validationConnected, string(s.validate(id).Status))
	s.provider.InstructMCP("Dates are UTC.")
	changed := s.validate(id)
	s.Equal(validationNeedsReapproval, string(changed.Status))
	s.Equal([]string{core.InstructionsPin}, changed.ChangedTools)
}

// TestABuiltInConnectionShowsNoInstructions is a control: a built-in's server instructions
// never reach a session, so a validate does not read them (on base GET .../tools had no
// instructions field at all).
func (s *ConnectionToolsSuite) TestABuiltInConnectionShowsNoInstructions() {
	id := s.connectionTo(s.builtin(bearer.Name, 1, ""))
	s.Require().Equal(http.StatusOK, s.serverClient.do(http.MethodPut, "/v1/agents/connections/"+id+"/credentials", s.bearerToken(1, s.token), nil))
	s.provider.InstructMCP(instructionsToQuoteIDs)
	s.T().Cleanup(func() { s.provider.InstructMCP("") })
	s.pin(id, map[string]string{core.InstructionsPin: pinnedBefore})

	validation := s.validate(id)
	var tools ConnectionTools
	s.Require().Equal(http.StatusOK, s.serverClient.do(http.MethodGet, "/v1/agents/connections/"+id+"/tools", nil, &tools))

	s.Equal(validationConnected, string(validation.Status))
	s.Nil(tools.Instructions)
	s.Len(tools.Tools, 2)
}

func (s *ConnectionToolsSuite) TestToolsIsEmptyUntilAValidate() {
	id := s.connected(bearer.Name)

	var tools ConnectionTools
	s.Require().Equal(http.StatusOK, s.serverClient.do(http.MethodGet, "/v1/agents/connections/"+id+"/tools", nil, &tools))

	s.Empty(tools.Tools)
	s.Nil(tools.CheckedAt)
}

func (s *ConnectionToolsSuite) TestAPendingConnectionValidatesAsPendingWithoutAskingTheProvider() {
	id := s.connection(bearer.Name)
	before := s.provider.Hits(fakeprovider.PathMCP)

	validation := s.validate(id)

	s.Equal(validationPending, string(validation.Status))
	s.Equal(before, s.provider.Hits(fakeprovider.PathMCP))
}

// TestAConnectionThatNeedsAReconnectSaysSoWithoutAskingTheProvider: the provider revoked the
// grant (as a verified tokens_revoked does), and validate opens no MCP session.
func (s *ConnectionToolsSuite) TestAConnectionThatNeedsAReconnectSaysSoWithoutAskingTheProvider() {
	id := s.connected(bearer.Name)
	s.Require().NoError(s.resolver.Revoke(context.Background(), core.ConnectionRef{CustomerID: s.customerID(), ConnectionID: id}, core.SignalRevoked, time.Time{}))
	before := s.provider.Hits(fakeprovider.PathMCP)

	validation := s.validate(id)

	s.Equal(validationNeedsReauthorization, string(validation.Status))
	s.NotEmpty(validation.Error)
	s.Equal(before, s.provider.Hits(fakeprovider.PathMCP))
}

// TestAStaticTokenThatLacksScopeSaysToReplaceItNotToReconnect: a channel bridge invalidates a
// connection with OutcomeScopeRequired when the provider refuses it for want of access; for a
// token or key a reconnect cannot help, so the validate says to replace it (AI-990).
func (s *ConnectionToolsSuite) TestAStaticTokenThatLacksScopeSaysToReplaceItNotToReconnect() {
	id := s.connected(bearer.Name)
	ref := core.ConnectionRef{CustomerID: s.customerID(), ConnectionID: id}
	sent, err := s.resolver.Resolve(context.Background(), ref, core.CredentialRequest{})
	s.Require().NoError(err)
	s.Require().NoError(s.resolver.Invalidate(context.Background(), ref, sent, core.Outcome{Kind: core.OutcomeScopeRequired, Scopes: []string{"repo"}}))

	validation := s.validate(id)

	s.Equal(validationNeedsReauthorization, string(validation.Status))
	s.Equal(codeCredentialRejected, validation.Code)
	s.Equal("the provider rejected the stored token or key: replace it with PUT /v1/agents/connections/{id}/credentials", validation.Error)
}

// TestATokenTheProviderRefusesMovesTheConnectionToNeedsReauthorization: the MCP server answers
// 401 invalid_token, nothing renews a static token, so core.Transports invalidates it and the
// validate reports what the connection now needs: new credentials, not a reconnect (AI-990),
// with a code a program branches on.
func (s *ConnectionToolsSuite) TestATokenTheProviderRefusesMovesTheConnectionToNeedsReauthorization() {
	id := s.connection(bearer.Name)
	s.Require().Equal(http.StatusOK, s.serverClient.do(http.MethodPut, "/v1/agents/connections/"+id+"/credentials", s.bearerToken(1, "not-a-token-the-fake-issued"), nil))

	validation := s.validate(id)

	s.Equal(validationNeedsReauthorization, string(validation.Status))
	s.Equal(codeCredentialRejected, validation.Code)
	s.Equal("the provider rejected the stored token or key: replace it with PUT /v1/agents/connections/{id}/credentials", validation.Error)
	s.Equal(ConnectionStatus(store.ConnectionNeedsReauthorization), s.get(id).Status)

	s.Require().Equal(http.StatusOK, s.serverClient.do(http.MethodPut, "/v1/agents/connections/"+id+"/credentials", s.bearerToken(s.get(id).Revision, s.token), nil))
	s.Equal(validationConnected, string(s.validate(id).Status), "a new token is what fixes it")
}

// TestANewTokenForARefusedOneBeginsANewGrant: a credentials write that connects a connection
// a refusal moved to needs_reauthorization begins a grant, as a consent does: connected_at
// moves, and the tools pinned for the old grant no longer hold. The credential store stamps
// nothing itself (AI-3504).
func (s *ConnectionToolsSuite) TestANewTokenForARefusedOneBeginsANewGrant() {
	id := s.connection(bearer.Name)
	s.Require().Equal(http.StatusOK, s.serverClient.do(http.MethodPut, "/v1/agents/connections/"+id+"/credentials", s.bearerToken(1, "not-a-token-the-fake-issued"), nil))
	before := s.connectedAt(id)
	s.Require().NotNil(before, "the first write began a grant")
	_, err := s.store.ConnectorToolPins.Pin(context.Background(), id, before, atDigests(map[string]string{"echo": "pinned"}))
	s.Require().NoError(err)
	s.Require().Equal(validationNeedsReauthorization, string(s.validate(id).Status))

	s.Require().Equal(http.StatusOK, s.serverClient.do(http.MethodPut, "/v1/agents/connections/"+id+"/credentials", s.bearerToken(s.get(id).Revision, s.token), nil))

	after := s.connectedAt(id)
	s.Require().NotNil(after)
	s.True(after.After(*before), "a new grant began")
	pins, err := s.store.ConnectorToolPins.Select(context.Background(), id, after)
	s.Require().NoError(err)
	s.Empty(pins, "the pin taken for the refused token is not one for the new grant")
}

// TestANewTokenForAConnectionWhoseBlobNoLongerOpensBeginsANewGrant: the stored credentials of a
// connected row do not open, so the store moves it to needs_reauthorization before the write
// runs, and the new token begins a grant as one for a refused row does.
func (s *ConnectionToolsSuite) TestANewTokenForAConnectionWhoseBlobNoLongerOpensBeginsANewGrant() {
	id := s.connected(bearer.Name)
	before := s.connectedAt(id)
	s.Require().NotNil(before)
	_, err := s.store.GlobalDB().ExecContext(context.Background(), "UPDATE connector_connections SET credentials_sealed = ? WHERE id = ?", []byte("not a sealed blob"), id)
	s.Require().NoError(err)

	s.Require().Equal(http.StatusOK, s.serverClient.do(http.MethodPut, "/v1/agents/connections/"+id+"/credentials", s.bearerToken(s.get(id).Revision, s.token), nil))

	after := s.connectedAt(id)
	s.Require().NotNil(after)
	s.True(after.After(*before), "a new grant began")
}

// TestAValidateTheProviderRefusesLogsItsStatusAndMessageNotTheToken: the provider answers a 4xx
// whose JSON-RPC error repeats the bearer token, padded past the 1 KiB a line keeps. The validate
// logs one WARN line with the connection, the connector, the provider's status and its words, cut
// out of the token and to 1 KiB, and answers as it always has (the fixed sentence and the stored
// row, as on b3b76357c), with none of the provider's text.
func (s *ConnectionToolsSuite) TestAValidateTheProviderRefusesLogsItsStatusAndMessageNotTheToken() {
	for _, status := range []int{http.StatusUnauthorized, http.StatusBadRequest} {
		s.Run(strconv.Itoa(status), func() {
			token := "tok-" + s.utils.uuid()

			validation, connection, _ := s.echoCredential(bearer.Name, status, token)

			s.Equal(validationNeedsReauthorization, string(validation.Status))
			s.Equal(codeCredentialRejected, validation.Code)
			s.Equal("the provider rejected the stored token or key: replace it with PUT /v1/agents/connections/{id}/credentials", validation.Error)
			s.Require().NotNil(connection.LastValidation)
			s.Equal(validationNeedsReauthorization, string(connection.LastValidation.Status))
			s.Equal(codeCredentialRejected, connection.LastValidation.Code)
			s.Equal(validation.Error, connection.LastValidation.Error)

			var lines []string
			for line := range strings.Lines(s.logged.String()) {
				if strings.Contains(line, " connection="+connection.ID+" ") && strings.Contains(line, "refused by the provider") {
					lines = append(lines, line)
				}
			}
			s.Require().Len(lines, 1, "one line for the refused validate")
			s.Contains(lines[0], "level=WARN")
			s.Contains(lines[0], " connector="+connection.ConnectorID+" ")
			s.Contains(lines[0], " provider_status="+strconv.Itoa(status)+" ")
			s.Contains(lines[0], `echoed [redacted] `, "the provider's own words")
			s.NotContains(lines[0], strings.Repeat("x", maxStoredErrorBytes), "cut to 1 KiB")
			s.False(strings.Contains(s.logged.String(), token), "no line holds the token")
		})
	}
}

// TestAValidateLogsNoTokenTheProviderEchoedJSONEscaped: a JSON body may echo the token escaped,
// its / as \/ as PHP's json_encode writes it, which is not the token as it was sent. The line
// holds neither, and the validate answers as it always has.
func (s *ConnectionToolsSuite) TestAValidateLogsNoTokenTheProviderEchoedJSONEscaped() {
	for _, status := range []int{http.StatusUnauthorized, http.StatusBadRequest} {
		s.Run(strconv.Itoa(status), func() {
			start := "tok-" + s.utils.uuid()
			token := start + "/ab+cd=="
			id := s.refusedBy(status, token, func(authorization string) string {
				escaped := strings.ReplaceAll(authorization, "/", `\/`)
				return `{"jsonrpc":"2.0","id":1,"error":{"code":-32600,"message":"echoed ` + escaped + `"}}`
			})

			validation := s.validate(id)

			s.Equal(validationNeedsReauthorization, string(validation.Status))
			s.Equal(codeCredentialRejected, validation.Code)
			s.Contains(s.refusedLine(id), "echoed [redacted]", "the provider's own words")
			// s.False on strings.Contains, not s.NotContains, so a failure never prints the token.
			s.False(strings.Contains(s.logged.String(), start), "no line holds the token, escaped or not")
		})
	}
}

// TestARefusedValidatesBodyKeepsItsURLsToTheirHost: provider_body is the start of the body as a
// log line has it (core.LoggedBody), so a URL in it, whose path or query may carry a token,
// keeps only its scheme and host.
func (s *ConnectionToolsSuite) TestARefusedValidatesBodyKeepsItsURLsToTheirHost() {
	id := s.refusedBy(http.StatusUnauthorized, "tok-"+s.utils.uuid(), func(string) string {
		return "Bad credentials, see https://docs.example/errors/e1?sig=docsig"
	})

	s.Equal(validationNeedsReauthorization, string(s.validate(id).Status))

	line := s.refusedLine(id)
	s.Contains(line, "see https://docs.example")
	s.NotContains(line, "/errors/e1")
	s.NotContains(line, "docsig")
}

// TestAnOAuthConnectionTheProviderRefusesLogsNoRefusal: only a static credential is refused on a
// validate (refusedStatic); an OAuth grant the provider answers with a 4xx is not, so no line
// says it was.
func (s *ConnectionToolsSuite) TestAnOAuthConnectionTheProviderRefusesLogsNoRefusal() {
	for _, status := range []int{http.StatusUnauthorized, http.StatusBadRequest} {
		s.Run(strconv.Itoa(status), func() {
			refusing := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				_, _ = io.ReadAll(r.Body)
				w.Header().Set("Content-Type", "application/json")
				w.WriteHeader(status)
				_, _ = io.WriteString(w, `{"jsonrpc":"2.0","id":1,"error":{"code":-32600,"message":"Bad credentials"}}`)
			}))
			s.T().Cleanup(refusing.Close)
			id := s.connectionTo(s.connectorWith(oauth2code.Name, refusing.URL+"/mcp"))
			s.Require().Equal(http.StatusOK, s.serverClient.do(http.MethodPut, "/v1/agents/connections/"+id+"/credentials", s.importedGrant(s.token, "chat:write"), nil))

			s.validate(id)

			for line := range strings.Lines(s.logged.String()) {
				s.False(strings.Contains(line, " connection="+id+" ") && strings.Contains(line, "refused by the provider"), line)
			}
		})
	}
}

// TestAValidateTheProviderAnswersWithA429Or5xxLogsNoRefusal: a 429 says to wait and a 5xx says
// nothing about the credential (refusedStatic), so the token is not refused and no line says it was.
func (s *ConnectionToolsSuite) TestAValidateTheProviderAnswersWithA429Or5xxLogsNoRefusal() {
	for _, status := range []int{http.StatusTooManyRequests, http.StatusServiceUnavailable} {
		s.Run(strconv.Itoa(status), func() {
			id := s.connected(bearer.Name)
			s.answerMCP(status)

			s.Equal(validationFailed, string(s.validate(id).Status))

			for line := range strings.Lines(s.logged.String()) {
				s.False(strings.Contains(line, " connection="+id+" ") && strings.Contains(line, "refused by the provider"), line)
			}
		})
	}
}

// TestAStaticTokenOnABrokenRevisionSaysToSaveItAgain: a later revision of a built-in marks the
// one a bearer connection reads broken (AI-1002). No consent can move a token's connection, so
// the validate says what does: saving the token again, with the code a rejected token has.
func (s *ConnectionToolsSuite) TestAStaticTokenOnABrokenRevisionSaysToSaveItAgain() {
	connector := s.builtin(bearer.Name, 1, "")
	id := s.connectionTo(connector)
	s.Require().Equal(http.StatusOK, s.serverClient.do(http.MethodPut, "/v1/agents/connections/"+id+"/credentials", s.bearerToken(1, s.token), nil))
	s.builtin(bearer.Name, 2, brokenFirst)

	validation := s.validate(id)

	s.Equal(validationNeedsReauthorization, string(validation.Status))
	s.Equal(codeCredentialRejected, validation.Code)
	s.Equal(`the connection with ID "`+id+`" uses a broken revision of the connector "`+connector+`": save the credentials again `+
		"with PUT /v1/agents/connections/{id}/credentials", validation.Error)
}

// TestSavingAStaticTokenAgainMovesItOffABrokenRevision: the same connection, given its token
// again, reads the connector's latest revision and lists its tools (AI-1002). The write is a
// new trust event, as a reconnect is, so the tools pinned for the old grant no longer hold.
func (s *ConnectionToolsSuite) TestSavingAStaticTokenAgainMovesItOffABrokenRevision() {
	connector := s.builtin(bearer.Name, 1, "")
	id := s.connectionTo(connector)
	s.Require().Equal(http.StatusOK, s.serverClient.do(http.MethodPut, "/v1/agents/connections/"+id+"/credentials", s.bearerToken(1, s.token), nil))
	before := s.connectedAt(id)
	_, err := s.store.ConnectorToolPins.Pin(context.Background(), id, before, atDigests(map[string]string{"echo": "pinned-on-revision-1"}))
	s.Require().NoError(err)
	s.builtin(bearer.Name, 2, brokenFirst)

	var saved Connection
	s.Require().Equal(http.StatusOK, s.serverClient.do(http.MethodPut, "/v1/agents/connections/"+id+"/credentials",
		s.bearerToken(s.get(id).Revision, s.token), &saved))
	validation := s.validate(id)
	var tools ConnectionTools
	s.Require().Equal(http.StatusOK, s.serverClient.do(http.MethodGet, "/v1/agents/connections/"+id+"/tools", nil, &tools))

	s.Equal(2, saved.DefinitionRevision)
	s.Equal(ConnectionDefinitionStatus(store.DefinitionCurrent), saved.DefinitionStatus)
	s.Equal(ConnectionStatus(store.ConnectionConnected), saved.Status)
	s.Equal(validationConnected, string(validation.Status))
	s.Len(tools.Tools, 2, "both of the fake's tools")
	after := s.connectedAt(id)
	s.Require().NotNil(before)
	s.Require().NotNil(after)
	s.True(after.After(*before), "a new grant began")
	pins, err := s.store.ConnectorToolPins.Select(context.Background(), id, after)
	s.Require().NoError(err)
	s.Empty(pins, "the pin taken on revision 1 is not one for the new grant")
}

// TestRotatingAStaticTokenOnTheLatestRevisionKeepsItsGrant is the control for AI-1002: a
// token saved again while the connection already reads the latest revision keeps the
// connection's connected_at, and with it the tools pinned for it, as on base c000cedc.
func (s *ConnectionToolsSuite) TestRotatingAStaticTokenOnTheLatestRevisionKeepsItsGrant() {
	id := s.connected(bearer.Name)
	before := s.connectedAt(id)
	_, err := s.store.ConnectorToolPins.Pin(context.Background(), id, before, atDigests(map[string]string{"echo": "pinned"}))
	s.Require().NoError(err)

	s.Require().Equal(http.StatusOK, s.serverClient.do(http.MethodPut, "/v1/agents/connections/"+id+"/credentials",
		s.bearerToken(s.get(id).Revision, s.token), nil))

	s.Equal(before, s.connectedAt(id))
	pins, err := s.store.ConnectorToolPins.Select(context.Background(), id, s.connectedAt(id))
	s.Require().NoError(err)
	s.Equal(map[string]string{"echo": "pinned"}, pins)
	s.Equal(1, s.get(id).DefinitionRevision)
}

// TestAnImportedGrantOnABrokenRevisionKeepsItsRevision is the OAuth control for AI-1002: an
// oauth2_code connection whose grant the backend imports again stays on the revision it read,
// as on base c000cedc. Only a consent moves an OAuth connection.
func (s *ConnectionToolsSuite) TestAnImportedGrantOnABrokenRevisionKeepsItsRevision() {
	connector := s.builtin(oauth2code.Name, 1, "")
	id := s.connectionTo(connector)
	s.Require().Equal(http.StatusOK, s.serverClient.do(http.MethodPut, "/v1/agents/connections/"+id+"/credentials", s.importedGrant(s.token, "chat:write"), nil))
	before := s.connectedAt(id)
	s.builtin(oauth2code.Name, 2, brokenFirst)

	grant := s.importedGrant(s.token, "chat:write")
	grant["expected_revision"] = s.get(id).Revision
	var saved Connection
	s.Require().Equal(http.StatusOK, s.serverClient.do(http.MethodPut, "/v1/agents/connections/"+id+"/credentials", grant, &saved))
	validation := s.validate(id)

	s.Equal(1, saved.DefinitionRevision)
	s.Equal(ConnectionDefinitionStatus(store.DefinitionBroken), saved.DefinitionStatus)
	s.Equal(before, s.connectedAt(id))
	s.Equal(validationFailed, string(validation.Status))
	s.Empty(validation.Code)
}

// TestSavingAStaticTokenAgainMovesAnOutdatedConnection: a bearer connection on a revision a
// later one replaced, broken or not, reads the latest one once its token is saved again
// (AI-1002), and the token is completed against that revision's manifest: its identity, which
// revision 1 lacked, is the connection's account now.
func (s *ConnectionToolsSuite) TestSavingAStaticTokenAgainMovesAnOutdatedConnection() {
	const line = "inputs:\n  - name: line\n    pattern: \"[+][0-9]+\"\n    default: \"+12025551234\"\n"
	connector := s.builtin(bearer.Name, 1, line)
	id := s.connectionTo(connector)
	s.Require().Equal(http.StatusOK, s.serverClient.do(http.MethodPut, "/v1/agents/connections/"+id+"/credentials", s.bearerToken(1, s.token), nil))
	s.Require().Empty(s.get(id).AccountID)
	s.builtin(bearer.Name, 2, line+"identity: [line]\n")
	s.Require().Equal(ConnectionDefinitionStatus(store.DefinitionOutdated), s.get(id).DefinitionStatus)

	var saved Connection
	s.Require().Equal(http.StatusOK, s.serverClient.do(http.MethodPut, "/v1/agents/connections/"+id+"/credentials",
		s.bearerToken(s.get(id).Revision, s.token), &saved))

	s.Equal(2, saved.DefinitionRevision)
	s.Equal(ConnectionDefinitionStatus(store.DefinitionCurrent), saved.DefinitionStatus)
	s.Equal("+12025551234", saved.AccountID, "the account revision 2's identity makes")
}

// TestSavingANoneConnectionAgainMovesAnOutdatedConnection: a none connection, which no consent
// can move, reads the connector's latest revision once its empty credentials are saved again,
// as a bearer one does, and stays connected.
func (s *ConnectionToolsSuite) TestSavingANoneConnectionAgainMovesAnOutdatedConnection() {
	connector := s.builtin(none.Name, 1, "")
	id := s.connectionTo(connector)
	s.Require().Equal(http.StatusOK, s.serverClient.do(http.MethodPut, "/v1/agents/connections/"+id+"/credentials", map[string]any{"expected_revision": 1}, nil))
	s.builtin(none.Name, 2, revisedAuthorizeParams)
	s.Require().Equal(ConnectionDefinitionStatus(store.DefinitionOutdated), s.get(id).DefinitionStatus)

	var saved Connection
	s.Require().Equal(http.StatusOK, s.serverClient.do(http.MethodPut, "/v1/agents/connections/"+id+"/credentials",
		map[string]any{"expected_revision": s.get(id).Revision}, &saved))

	s.Equal(2, saved.DefinitionRevision)
	s.Equal(ConnectionDefinitionStatus(store.DefinitionCurrent), saved.DefinitionStatus)
	s.Equal(ConnectionStatus(store.ConnectionConnected), saved.Status)
}

// TestSavingANoneConnectionAgainMovesItOffABrokenRevision: the same for a none connection whose
// revision a later one marked broken. The move begins a new grant, as a bearer one's does.
func (s *ConnectionToolsSuite) TestSavingANoneConnectionAgainMovesItOffABrokenRevision() {
	connector := s.builtin(none.Name, 1, "")
	id := s.connectionTo(connector)
	s.Require().Equal(http.StatusOK, s.serverClient.do(http.MethodPut, "/v1/agents/connections/"+id+"/credentials", map[string]any{"expected_revision": 1}, nil))
	before := s.connectedAt(id)
	s.builtin(none.Name, 2, brokenFirst)
	s.Require().Equal(ConnectionDefinitionStatus(store.DefinitionBroken), s.get(id).DefinitionStatus)

	var saved Connection
	s.Require().Equal(http.StatusOK, s.serverClient.do(http.MethodPut, "/v1/agents/connections/"+id+"/credentials",
		map[string]any{"expected_revision": s.get(id).Revision}, &saved))

	s.Equal(2, saved.DefinitionRevision)
	s.Equal(ConnectionDefinitionStatus(store.DefinitionCurrent), saved.DefinitionStatus)
	s.Equal(ConnectionStatus(store.ConnectionConnected), saved.Status)
	after := s.connectedAt(id)
	s.Require().NotNil(before)
	s.Require().NotNil(after)
	s.True(after.After(*before), "a new grant began")
}

// TestANoneConnectionOnABrokenRevisionSaysToSaveItAgain: a none connection takes no consent
// either (begin refuses it), so the validate of one on a broken revision says to save its
// credentials again, with the code a rejected token has, not failed with "reconnect it".
func (s *ConnectionToolsSuite) TestANoneConnectionOnABrokenRevisionSaysToSaveItAgain() {
	connector := s.builtin(none.Name, 1, "")
	id := s.connectionTo(connector)
	s.Require().Equal(http.StatusOK, s.serverClient.do(http.MethodPut, "/v1/agents/connections/"+id+"/credentials", map[string]any{"expected_revision": 1}, nil))
	s.builtin(none.Name, 2, brokenFirst)

	validation := s.validate(id)

	s.Equal(validationNeedsReauthorization, string(validation.Status))
	s.Equal(codeCredentialRejected, validation.Code)
	s.Equal(`the connection with ID "`+id+`" uses a broken revision of the connector "`+connector+`": save the credentials again `+
		"with PUT /v1/agents/connections/{id}/credentials", validation.Error)
}

// TestANoneConnectionThatNeedsAReconnectIsToldItsCredentialsWereRejected: a none connection the
// resolver invalidated has no consent to run, so the validate gives the code a rejected token
// has, as a bearer one does.
func (s *ConnectionToolsSuite) TestANoneConnectionThatNeedsAReconnectIsToldItsCredentialsWereRejected() {
	id := s.connection(none.Name)
	s.Require().Equal(http.StatusOK, s.serverClient.do(http.MethodPut, "/v1/agents/connections/"+id+"/credentials", map[string]any{"expected_revision": 1}, nil))
	ref := core.ConnectionRef{CustomerID: s.customerID(), ConnectionID: id}
	sent, err := s.resolver.Resolve(context.Background(), ref, core.CredentialRequest{})
	s.Require().NoError(err)
	s.Require().NoError(s.resolver.Invalidate(context.Background(), ref, sent, core.Outcome{Kind: core.OutcomeScopeRequired}))

	validation := s.validate(id)

	s.Equal(validationNeedsReauthorization, string(validation.Status))
	s.Equal(codeCredentialRejected, validation.Code)
}

// TestAClientCredentialsConnectionKeepsItsRevisionWhenSavedAgain is the control for the move:
// only a token, a key or a none connection moves to the latest revision on a credentials save.
// An oauth2_client_credentials connection saved again keeps the revision it reads.
func (s *ConnectionToolsSuite) TestAClientCredentialsConnectionKeepsItsRevisionWhenSavedAgain() {
	connector := s.builtin(oauth2cc.Name, 1, "")
	id := s.connectionTo(connector)
	body := func() map[string]any {
		return map[string]any{"expected_revision": s.get(id).Revision, "values": map[string]string{
			oauth2cc.SuppliedClientID: s.provider.ClientID, oauth2cc.SuppliedClientSecret: s.provider.ClientSecret}}
	}
	s.Require().Equal(http.StatusOK, s.serverClient.do(http.MethodPut, "/v1/agents/connections/"+id+"/credentials", body(), nil))
	s.builtin(oauth2cc.Name, 2, revisedAuthorizeParams)
	s.Require().Equal(ConnectionDefinitionStatus(store.DefinitionOutdated), s.get(id).DefinitionStatus)

	var saved Connection
	s.Require().Equal(http.StatusOK, s.serverClient.do(http.MethodPut, "/v1/agents/connections/"+id+"/credentials", body(), &saved))

	s.Equal(1, saved.DefinitionRevision)
	s.Equal(ConnectionDefinitionStatus(store.DefinitionOutdated), saved.DefinitionStatus)
}

// TestAStaticTokenKeepsItsRevisionWhenTheLatestDoesNotTakeIt: a later revision that drops the
// connection's scheme, or declares a required input it was not created with, cannot be read
// by it, and its inputs cannot change. Its token saved again keeps the revision it reads, as
// on base c000cedc, rather than failing.
func (s *ConnectionToolsSuite) TestAStaticTokenKeepsItsRevisionWhenTheLatestDoesNotTakeIt() {
	for name, latest := range map[string]struct{ scheme, extra string }{
		"another scheme":   {oauth2code.Name, ""},
		"a required input": {bearer.Name, "inputs:\n  - name: region\n    enum: [us, eu]\n"},
	} {
		s.Run(name, func() {
			connector := s.builtin(bearer.Name, 1, "")
			id := s.connectionTo(connector)
			s.Require().Equal(http.StatusOK, s.serverClient.do(http.MethodPut, "/v1/agents/connections/"+id+"/credentials", s.bearerToken(1, s.token), nil))
			s.builtin(latest.scheme, 2, latest.extra)

			var saved Connection
			s.Require().Equal(http.StatusOK, s.serverClient.do(http.MethodPut, "/v1/agents/connections/"+id+"/credentials",
				s.bearerToken(s.get(id).Revision, s.token), &saved))

			s.Equal(1, saved.DefinitionRevision)
			s.Equal(ConnectionDefinitionStatus(store.DefinitionOutdated), saved.DefinitionStatus)
			s.Equal(ConnectionStatus(store.ConnectionConnected), saved.Status)
		})
	}
}

// TestAStaticTokenOnABrokenRevisionTheLatestDoesNotTakeIsRefused: the connection's own
// revision is marked broken and the latest one dropped its scheme, so no revision is left for
// it. Saving its token again says so, as a 400, and leaves it where it was.
func (s *ConnectionToolsSuite) TestAStaticTokenOnABrokenRevisionTheLatestDoesNotTakeIsRefused() {
	connector := s.builtin(bearer.Name, 1, "")
	id := s.connectionTo(connector)
	s.Require().Equal(http.StatusOK, s.serverClient.do(http.MethodPut, "/v1/agents/connections/"+id+"/credentials", s.bearerToken(1, s.token), nil))
	s.builtin(oauth2code.Name, 2, brokenFirst)

	status, message := s.serverClient.failure(http.MethodPut, "/v1/agents/connections/"+id+"/credentials",
		s.bearerToken(s.get(id).Revision, s.token))

	s.Equal(http.StatusBadRequest, status)
	s.Equal(`the connection with ID "`+id+`" uses a broken revision of the connector "`+connector+`": create a new connection`, message)
	s.Equal(1, s.get(id).DefinitionRevision)
}

// TestAPendingStaticConnectionOnABrokenRevisionValidatesAsPending: a bearer connection with no
// token yet, on a revision marked broken since, still says it needs one. The broken-revision
// answer is for a connected one (AI-1002); saving the first token moves this one anyway.
func (s *ConnectionToolsSuite) TestAPendingStaticConnectionOnABrokenRevisionValidatesAsPending() {
	connector := s.builtin(bearer.Name, 1, "")
	id := s.connectionTo(connector)
	s.builtin(bearer.Name, 2, brokenFirst)

	validation := s.validate(id)

	s.Equal(validationPending, string(validation.Status))
	s.Empty(validation.Code)
}

// TestABare401WhoseRefreshIsRefusedValidatesAsNeedsReauthorization: the MCP server refuses an
// oauth2_code token with a bare 401 (resource_metadata, no error), as MCP servers do. The
// transport refreshes, the refresh is refused with invalid_grant, and the validate reports
// what the connection now needs instead of failed.
func (s *ConnectionToolsSuite) TestABare401WhoseRefreshIsRefusedValidatesAsNeedsReauthorization() {
	s.provider.Use(fakeprovider.ClientCredentials, fakeprovider.BareChallenge, fakeprovider.InvalidGrant)
	s.T().Cleanup(func() { s.provider.Use(fakeprovider.ClientCredentials) })
	id := s.connection(oauth2code.Name)
	grant := s.importedGrant("not-a-token-the-fake-issued", "chat:write")
	grant["values"].(map[string]string)[oauth2code.SuppliedRefreshToken] = "nor-a-refresh-token-it-issued"
	s.Require().Equal(http.StatusOK, s.serverClient.do(http.MethodPut, "/v1/agents/connections/"+id+"/credentials", grant, nil))
	refreshes := s.provider.Refreshes()

	validation := s.validate(id)

	s.Equal(validationNeedsReauthorization, string(validation.Status))
	s.Empty(validation.Code, "an OAuth grant keeps the answer it had before AI-990")
	s.Equal("the provider rejected the grant: reconnect the account", validation.Error)
	s.Equal(ConnectionStatus(store.ConnectionNeedsReauthorization), s.get(id).Status)
	s.Equal(refreshes+1, s.provider.Refreshes(), "the bare 401 was renewed first")
}

// TestAGrantLackingAScopeAToolNeedsValidatesAsNeedsScopesAndNamesIt is T31's acceptance: a
// Slack-shaped connection granted chat:write only, with a tool that needs channels:read.
func (s *ConnectionToolsSuite) TestAGrantLackingAScopeAToolNeedsValidatesAsNeedsScopesAndNamesIt() {
	id := s.scoped("chat:write")

	validation := s.validate(id)
	var tools ConnectionTools
	s.Require().Equal(http.StatusOK, s.serverClient.do(http.MethodGet, "/v1/agents/connections/"+id+"/tools", nil, &tools))

	s.Equal(validationNeedsScopes, string(validation.Status))
	s.Equal(codeScopeRequired, validation.Code)
	s.Equal([]string{"channels:read"}, validation.MissingScopes)
	s.Contains(validation.Error, "channels:read")
	s.Require().Len(tools.Tools, 2, "the tools are listed all the same")
	s.Equal([]string{"chat:write"}, tools.Tools[0].NeedsScopes)
	s.Equal([]string{"channels:read"}, tools.Tools[1].NeedsScopes)
}

// The control: an app that asks for no subset validates as it did before subsets, whatever
// its grant. The values are TestAGrantLackingAScopeAToolNeedsValidatesAsNeedsScopesAndNamesIt's
// on a connector that is not narrowable, as the base build answered them.
func (s *ConnectionToolsSuite) TestANarrowableConnectorWithNoSubsetValidatesAsBefore() {
	id, _ := s.narrowable("chat:write", "channels:read")

	validation := s.validate(id)
	tools := s.tools(id)

	s.Equal(validationNeedsScopes, string(validation.Status))
	s.Equal(codeScopeRequired, validation.Code)
	s.Equal([]string{"channels:read"}, validation.MissingScopes)
	s.Require().Len(tools.Tools, 2, "the tools are listed all the same")
	s.Equal([]string{"chat:write"}, tools.Tools[0].NeedsScopes)
	s.Equal([]string{"channels:read"}, tools.Tools[1].NeedsScopes)
}

// fail needs channels:read, which the app asks for and the grant lacks. A consent can ask for
// it, so the answer is needs_scopes, as on a connector that is not narrowable.
func (s *ConnectionToolsSuite) TestAToolTheAppAsksForButTheGrantLacksValidatesAsNeedsScopes() {
	id, connector := s.narrowable("chat:write", "channels:read")
	s.Require().Equal(http.StatusOK, s.serverClient.do(http.MethodPut, scopesPath(connector),
		map[string]any{"scopes": []string{"chat:write", "channels:read"}}, nil))

	var validation ConnectionValidation
	s.Require().Equal(http.StatusOK, s.serverClient.do(http.MethodPost, "/v1/agents/connections/"+id+"/validate",
		map[string]any{"tools": []string{"fail"}}, &validation))

	s.Equal(validationNeedsScopes, string(validation.Status))
	s.Equal(codeScopeRequired, validation.Code)
	s.Equal([]string{"channels:read"}, validation.MissingScopes)
	s.Len(s.tools(id).Tools, 2)
}

// A connection on a shared app can hold every scope while its app asks for chat:write alone.
// fail, which needs channels:read and groups:read, is then not offered, and naming it is
// refused with the scopes to add. Adding them as the refusal says lets the validate pass.
func (s *ConnectionToolsSuite) TestAToolOutsideTheSubsetIsRefusedWithTheScopesToAdd() {
	id, connector := s.narrowable("chat:write,channels:read,groups:read", "channels:read, groups:read")
	path := scopesPath(connector)
	s.Require().Equal(http.StatusOK, s.serverClient.do(http.MethodPut, path, map[string]any{"scopes": []string{"chat:write"}}, nil))
	connected := s.validate(id)
	offered := s.tools(id)

	status, body := s.serverClient.call(http.MethodPost, "/v1/agents/connections/"+id+"/validate", map[string]any{"tools": []string{"fail"}})

	s.Equal(validationConnected, string(connected.Status))
	s.Require().Len(offered.Tools, 1)
	s.Equal("echo", offered.Tools[0].Name)
	s.Equal(http.StatusConflict, status, string(body))
	var answered ErrorResponse
	s.Require().NoError(json.Unmarshal(body, &answered))
	s.Equal(codeScopeSubsetOutdated, answered.Error.Code)
	s.Equal(`the tool "fail" needs scopes that the app does not ask for ("channels:read", "groups:read"): `+
		"add them with PUT "+path, answered.Error.Message)
	s.Require().Equal(http.StatusOK, s.serverClient.do(http.MethodPut, path,
		map[string]any{"scopes": []string{"chat:write", "channels:read", "groups:read"}}, nil))
	var validation ConnectionValidation
	s.Require().Equal(http.StatusOK, s.serverClient.do(http.MethodPost, "/v1/agents/connections/"+id+"/validate",
		map[string]any{"tools": []string{"fail"}}, &validation))
	s.Equal(validationConnected, string(validation.Status))
	s.Len(s.tools(id).Tools, 2)
}

// fail needs channels:history, which the connector never lists, so no change to the app's
// scopes can bring it. Naming it is refused as on the base, like any tool not offered.
func (s *ConnectionToolsSuite) TestAToolNeedingAScopeTheConnectorNeverListsIsNotOfferedWithASubset() {
	id, connector := s.narrowable("chat:write", "channels:history")
	s.Require().Equal(http.StatusOK, s.serverClient.do(http.MethodPut, scopesPath(connector),
		map[string]any{"scopes": []string{"chat:write"}}, nil))

	status, body := s.serverClient.call(http.MethodPost, "/v1/agents/connections/"+id+"/validate", map[string]any{"tools": []string{"fail"}})

	s.Equal(http.StatusBadRequest, status, string(body))
	s.Contains(string(body), `the connection has no tool with the name \"fail\"`)
}

// The provider lists fail only to a token with groups:read, as Slack does. Validating the name fail
// answers needs_scopes, and after a grant with groups:read it passes.
func (s *ConnectionToolsSuite) TestAToolTheProviderHidesUntilTheGrantHasItsScopesValidatesAsNeedsScopes() {
	id, connector := s.hiding("chat:write")
	s.Require().Equal(http.StatusOK, s.serverClient.do(http.MethodPut, scopesPath(connector),
		map[string]any{"scopes": []string{"chat:write", "groups:read"}}, nil))

	status, validation := s.validateTools(id, "fail")

	s.Equal(http.StatusOK, status)
	s.Equal(validationNeedsScopes, string(validation.Status))
	s.Equal(codeScopeRequired, validation.Code)
	s.Equal([]string{"groups:read"}, validation.MissingScopes)
	s.Equal(`the grant of the connection does not have the scopes "groups:read": start a consent that asks for them`,
		validation.Error)
	last := s.get(id).LastValidation
	s.Require().NotNil(last)
	s.Equal(validationNeedsScopes, string(last.Status))
	s.Equal(codeScopeRequired, last.Code)
	s.Equal(validation.Error, last.Error)
	s.Equal([]string{"echo"}, s.toolNames(id), "a tool the provider hides is not stored")

	grant := s.importedGrant(issuedToken(&s.RouterSuite, s.provider, "chat:write", "groups:read"), "chat:write,groups:read")
	grant["expected_revision"] = s.get(id).Revision
	s.Require().Equal(http.StatusOK, s.serverClient.do(http.MethodPut, "/v1/agents/connections/"+id+"/credentials", grant, nil))
	status, validation = s.validateTools(id, "fail")
	s.Equal(http.StatusOK, status)
	s.Equal(validationConnected, string(validation.Status))
	s.Empty(validation.Code)
	s.Empty(validation.MissingScopes)
	s.Equal([]string{"echo", "fail"}, s.toolNames(id))
}

// A connector that is not narrowable asks for its whole scopes.list, so a tool the provider hides
// whose scopes the grant lacks also answers needs_scopes.
func (s *ConnectionToolsSuite) TestAToolTheProviderHidesFromAConnectorWithNoSubsetValidatesAsNeedsScopes() {
	s.hideFailWithout("channels:read")
	id := s.scoped("chat:write")

	status, validation := s.validateTools(id, "fail")

	s.Equal(http.StatusOK, status)
	s.Equal(validationNeedsScopes, string(validation.Status))
	s.Equal(codeScopeRequired, validation.Code)
	s.Equal([]string{"channels:read"}, validation.MissingScopes)
}

// The grant has groups:read, so a consent cannot help: the tool is refused as any tool that the
// connection does not offer.
func (s *ConnectionToolsSuite) TestAToolTheProviderHidesWhoseScopesTheGrantHasIsNotATool() {
	id, connector := s.hiding("chat:write,groups:read")
	s.Require().Equal(http.StatusOK, s.serverClient.do(http.MethodPut, scopesPath(connector),
		map[string]any{"scopes": []string{"chat:write", "groups:read"}}, nil))

	s.refusedAsNoTool(id, "fail")
}

// A name that the connector does not declare can need any scope, so it stays no tool.
func (s *ConnectionToolsSuite) TestANameTheConnectorDoesNotDeclareIsNotAToolWithASubset() {
	id, connector := s.hiding("chat:write")
	s.Require().Equal(http.StatusOK, s.serverClient.do(http.MethodPut, scopesPath(connector),
		map[string]any{"scopes": []string{"chat:write", "groups:read"}}, nil))

	s.refusedAsNoTool(id, "delete_workspace")
}

// fail needs groups:read, which the app does not ask for: the answer is the 409 that says to add it,
// as for a tool the router leaves out.
func (s *ConnectionToolsSuite) TestAToolTheProviderHidesOutsideTheSubsetIsRefusedWithTheScopesToAdd() {
	id, connector := s.hiding("chat:write")
	path := scopesPath(connector)
	s.Require().Equal(http.StatusOK, s.serverClient.do(http.MethodPut, path, map[string]any{"scopes": []string{"chat:write"}}, nil))

	status, body := s.serverClient.call(http.MethodPost, "/v1/agents/connections/"+id+"/validate", map[string]any{"tools": []string{"fail"}})

	s.Equal(http.StatusConflict, status, string(body))
	var answered ErrorResponse
	s.Require().NoError(json.Unmarshal(body, &answered))
	s.Equal(codeScopeSubsetOutdated, answered.Error.Code)
	s.Equal(`the tool "fail" needs scopes that the app does not ask for ("groups:read"): add them with PUT `+path,
		answered.Error.Message)
}

// Validating every tool with a subset also checks the tools the provider hides: the grant has
// neither chat:write, which echo needs, nor groups:read, which the hidden fail needs.
func (s *ConnectionToolsSuite) TestAValidateOfEveryToolWithASubsetNamesTheScopesOfHiddenTools() {
	id, connector := s.hiding("channels:read")
	s.Require().Equal(http.StatusOK, s.serverClient.do(http.MethodPut, scopesPath(connector),
		map[string]any{"scopes": []string{"chat:write", "groups:read"}}, nil))

	validation := s.validate(id)

	s.Equal(validationNeedsScopes, string(validation.Status))
	s.Equal(codeScopeRequired, validation.Code)
	s.Equal([]string{"chat:write", "groups:read"}, validation.MissingScopes)
	s.Equal(`the grant of the connection does not have the scopes "chat:write", "groups:read": start a consent that asks for them`,
		validation.Error)
	s.Equal([]string{"echo"}, s.toolNames(id))
}

// fail needs groups:read, which the app does not ask for, so validating every tool leaves it out
// and answers connected.
func (s *ConnectionToolsSuite) TestAValidateOfEveryToolLeavesOutHiddenToolsOutsideTheSubset() {
	id, connector := s.hiding("chat:write")
	s.Require().Equal(http.StatusOK, s.serverClient.do(http.MethodPut, scopesPath(connector),
		map[string]any{"scopes": []string{"chat:write"}}, nil))

	validation := s.validate(id)

	s.Equal(validationConnected, string(validation.Status))
	s.Empty(validation.Code)
	s.Empty(validation.MissingScopes)
	s.Equal([]string{"echo"}, s.toolNames(id))
}

// The control: with no subset, validating every tool answers connected on both connectors, although
// the provider hides fail.
func (s *ConnectionToolsSuite) TestAValidateOfEveryToolWithNoSubsetIgnoresHiddenToolsAsBefore() {
	narrowable, _ := s.hiding("chat:write")
	s.hideFailWithout("channels:read")
	fixed := s.scoped("chat:write")

	for _, id := range []string{narrowable, fixed} {
		validation := s.validate(id)

		s.Equal(validationConnected, string(validation.Status))
		s.Empty(validation.Code)
		s.Empty(validation.MissingScopes)
		s.Empty(validation.Error)
		s.Equal([]string{"echo"}, s.toolNames(id))
	}
}

// A hidden tool that needs two scopes, of which the grant has one, names only the missing one.
func (s *ConnectionToolsSuite) TestAHiddenToolMissingOneOfTwoScopesNamesOnlyTheMissingOne() {
	s.hideFailWithout("groups:read")
	id, connector := s.narrowable("chat:write,channels:read", "channels:read, groups:read")
	s.Require().Equal(http.StatusOK, s.serverClient.do(http.MethodPut, scopesPath(connector),
		map[string]any{"scopes": []string{"chat:write", "channels:read", "groups:read"}}, nil))

	status, validation := s.validateTools(id, "fail")

	s.Equal(http.StatusOK, status)
	s.Equal(validationNeedsScopes, string(validation.Status))
	s.Equal(codeScopeRequired, validation.Code)
	s.Equal([]string{"groups:read"}, validation.MissingScopes)
	all := s.validate(id)
	s.Equal(validationNeedsScopes, string(all.Status))
	s.Equal([]string{"groups:read"}, all.MissingScopes, "validate of every tool")
}

// A hidden tool with one scope inside the subset and one outside it is left out of a validate of
// every tool, since a consent cannot ask for the outside scope.
func (s *ConnectionToolsSuite) TestAValidateOfEveryToolLeavesOutAHiddenToolHalfOutsideTheSubset() {
	s.hideFailWithout("groups:read")
	id, connector := s.narrowable("chat:write", "channels:read, groups:read")
	s.Require().Equal(http.StatusOK, s.serverClient.do(http.MethodPut, scopesPath(connector),
		map[string]any{"scopes": []string{"chat:write", "groups:read"}}, nil))

	validation := s.validate(id)

	s.Equal(validationConnected, string(validation.Status))
	s.Empty(validation.MissingScopes)
}

// An empty tools list checks no tool, while a body that leaves tools out checks every tool.
func (s *ConnectionToolsSuite) TestAnEmptyToolsListChecksNoTool() {
	id, connector := s.hiding("channels:read")
	s.Require().Equal(http.StatusOK, s.serverClient.do(http.MethodPut, scopesPath(connector),
		map[string]any{"scopes": []string{"chat:write", "groups:read"}}, nil))

	var validation ConnectionValidation
	status := s.serverClient.do(http.MethodPost, "/v1/agents/connections/"+id+"/validate", map[string]any{"tools": []string{}}, &validation)

	s.Equal(http.StatusOK, status)
	s.Equal(validationConnected, string(validation.Status))
	s.Empty(validation.MissingScopes)
	s.Equal(validationNeedsScopes, string(s.validate(id).Status), "a body without tools")
}

// A failed read of the app's scopes fails the validate. It never lists every tool instead.
func (s *ConnectionToolsSuite) TestAValidateWhoseSubsetReadFailsFails() {
	id, _ := s.narrowable("chat:write", "channels:read")
	s.failQueries(subsetTable)

	status, body := s.serverClient.call(http.MethodPost, "/v1/agents/connections/"+id+"/validate", nil)

	s.Equal(http.StatusInternalServerError, status, string(body))
	s.Contains(string(body), `"code":"internal_error"`)
}

// A caller that hangs up while the app's scopes are read gets the 500 of any read that fails
// there, and no tool list is stored.
func (s *ConnectionToolsSuite) TestAValidateWhoseCallerHangsUpOnTheSubsetReadStops() {
	id, _ := s.narrowable("chat:write", "channels:read")
	ctx, hangUp := context.WithCancel(s.T().Context())
	s.hangUpOnQuery(subsetTable, hangUp)
	request := httptest.NewRequestWithContext(ctx, http.MethodPost, s.serverClient.requestURL("", "/v1/agents/connections/"+id+"/validate"), nil)
	request.Header = s.serverClient.header
	answer := httptest.NewRecorder()

	s.server.Config.Handler.ServeHTTP(answer, request)

	s.Equal(http.StatusInternalServerError, answer.Code)
	s.Empty(s.tools(id).Tools)
}

// A connector that is not narrowable takes no subset, so its validate reads none: a read that
// would fail changes nothing.
func (s *ConnectionToolsSuite) TestAValidateAtAConnectorThatTakesNoSubsetReadsNone() {
	id := s.scoped("chat:write")
	s.failQueries(subsetTable)

	validation := s.validate(id)

	s.Equal(validationNeedsScopes, string(validation.Status))
	s.Equal([]string{"channels:read"}, validation.MissingScopes)
}

// TestAToolNeedingAScopeTheConnectorNeverAsksForIsLeftOut (AI-1394): fail needs
// channels:history, which scopes.list does not hold, so no consent grants it. It is not listed,
// not checked against the grant, and naming it is refused like any tool not offered.
func (s *ConnectionToolsSuite) TestAToolNeedingAScopeTheConnectorNeverAsksForIsLeftOut() {
	id := s.scopedTo(`    tools:
      - name: echo
        needs_scopes: [chat:write]
      - name: fail
        needs_scopes: [channels:history]
`, "chat:write")

	validation := s.validate(id)
	var tools ConnectionTools
	s.Require().Equal(http.StatusOK, s.serverClient.do(http.MethodGet, "/v1/agents/connections/"+id+"/tools", nil, &tools))
	status, body := s.serverClient.call(http.MethodPost, "/v1/agents/connections/"+id+"/validate",
		map[string]any{"tools": []string{"fail"}})

	s.Equal(validationConnected, string(validation.Status))
	s.Empty(validation.MissingScopes)
	s.Require().Len(tools.Tools, 1)
	s.Equal("echo", tools.Tools[0].Name)
	s.Equal(http.StatusBadRequest, status)
	s.Contains(string(body), `the connection has no tool with the name \"fail\"`)
}

// TestAGrantOfAScopeThatCoversTheOneAToolNeedsValidatesAsConnected: Drive's create_file takes
// drive in place of drive.file (google_drive.yaml), so a grant moved from a plugin that asked
// for drive needs no consent.
func (s *ConnectionToolsSuite) TestAGrantOfAScopeThatCoversTheOneAToolNeedsValidatesAsConnected() {
	id := s.driveShaped(driveFileCoveredByDrive, googleDrive)

	validation := s.validate(id)

	s.Equal(validationConnected, string(validation.Status))
	s.Empty(validation.Code)
	s.Empty(validation.MissingScopes)
}

// TestAGrantOfANarrowerScopeStillLacksTheOneAToolNeeds: drive.readonly covers nothing
// drive.file gives. The answer is base's (8e132bd3).
func (s *ConnectionToolsSuite) TestAGrantOfANarrowerScopeStillLacksTheOneAToolNeeds() {
	id := s.driveShaped(driveFileCoveredByDrive, googleDriveReadonly)

	validation := s.validate(id)

	s.Equal(validationNeedsScopes, string(validation.Status))
	s.Equal(codeScopeRequired, validation.Code)
	s.Equal([]string{googleDriveFile}, validation.MissingScopes)
}

// TestABroaderGrantLacksTheScopeAToolNeedsWhenNothingCoversIt is the control: with no
// covered_by, a grant of drive lacks drive.file, as on base (8e132bd3).
func (s *ConnectionToolsSuite) TestABroaderGrantLacksTheScopeAToolNeedsWhenNothingCoversIt() {
	id := s.driveShaped("", googleDrive)

	validation := s.validate(id)

	s.Equal(validationNeedsScopes, string(validation.Status))
	s.Equal(codeScopeRequired, validation.Code)
	s.Equal([]string{googleDriveFile}, validation.MissingScopes)
}

func (s *ConnectionToolsSuite) TestAGrantWithEveryScopeItsToolsNeedValidatesAsConnected() {
	id := s.scoped("chat:write,channels:read")

	validation := s.validate(id)

	s.Equal(validationConnected, string(validation.Status))
	s.Empty(validation.MissingScopes)
}

func (s *ConnectionToolsSuite) TestOnlyTheToolsTheBodyNamesAreChecked() {
	id := s.scoped("chat:write")

	var validation ConnectionValidation
	s.Require().Equal(http.StatusOK, s.serverClient.do(http.MethodPost, "/v1/agents/connections/"+id+"/validate",
		map[string]any{"tools": []string{"echo"}}, &validation))

	s.Equal(validationConnected, string(validation.Status))
}

func (s *ConnectionToolsSuite) TestCheckingAToolTheConnectionDoesNotOfferIsRefused() {
	id := s.scoped("chat:write")

	status, body := s.serverClient.call(http.MethodPost, "/v1/agents/connections/"+id+"/validate",
		map[string]any{"tools": []string{"delete_workspace"}})

	s.Equal(http.StatusBadRequest, status)
	s.Contains(string(body), `the connection has no tool with the name \"delete_workspace\"`)
}

// TestAConnectionWithNoChangedToolValidatesAsOnBase is the control for AI-1304: a connection
// with no pins, and one whose pins match what the provider lists, answer and record what base
// cefe01e0 does. The expected body is that base's (probe: validate of a bearer connection to
// the fake, 2026-10-15), with its connection id and time taken out.
func (s *ConnectionToolsSuite) TestAConnectionWithNoChangedToolValidatesAsOnBase() {
	unpinned := s.connected(bearer.Name)
	pinned := s.connected(bearer.Name)
	s.validate(pinned)
	s.pin(pinned, s.listedDigests(pinned))

	for _, id := range []string{unpinned, pinned} {
		status, body := s.serverClient.call(http.MethodPost, "/v1/agents/connections/"+id+"/validate", nil)
		s.Require().Equal(http.StatusOK, status)
		var answer map[string]any
		s.Require().NoError(json.Unmarshal(body, &answer))
		s.Equal(id, answer["connection_id"])
		s.NotEmpty(answer["checked_at"])
		delete(answer, "connection_id")
		delete(answer, "checked_at")
		delete(answer, "duration")

		s.Equal(map[string]any{"status": "connected",
			"tools_digest": baseToolsDigest}, answer, id)
		s.Equal(&ConnectionLastValidation{Status: validationConnected, CheckedAt: s.get(id).LastValidation.CheckedAt},
			s.get(id).LastValidation, id)
	}
}

func (s *ConnectionToolsSuite) TestAToolListedAtAnotherSchemaThanItsPinValidatesAsNeedsReapproval() {
	id := s.connected(bearer.Name)
	s.pin(id, map[string]string{"fail": pinnedBefore, "echo": pinnedBefore})

	validation := s.validate(id)

	s.Equal(validationNeedsReapproval, string(validation.Status))
	s.Equal(codeToolSchemaChanged, validation.Code)
	s.Equal([]string{"echo", "fail"}, validation.ChangedTools)
	s.Contains(validation.Error, `"echo", "fail"`)
	s.NotEmpty(validation.ToolsDigest, "the tools are listed all the same")
	recorded := s.get(id).LastValidation
	s.Require().NotNil(recorded)
	s.Equal(validationNeedsReapproval, string(recorded.Status))
	s.Equal(codeToolSchemaChanged, recorded.Code)
	s.Equal(validation.Error, recorded.Error)
}

func (s *ConnectionToolsSuite) TestAValidateNeverPinsAChangedToolAgain() {
	id := s.connected(bearer.Name)
	s.pin(id, map[string]string{"echo": pinnedBefore})

	s.validate(id)
	again := s.validate(id)

	pins, err := s.store.ConnectorToolPins.Select(context.Background(), id, s.connectedAt(id))
	s.Require().NoError(err)
	s.Equal(map[string]string{"echo": pinnedBefore}, pins)
	s.Equal(validationNeedsReapproval, string(again.Status))
	s.Equal([]string{"echo"}, again.ChangedTools)
}

// TestAPinnedToolTheProviderNoLongerListsIsNotAChange: approving it again cannot bring it back,
// so it is not reported, and the session leaves it out as on base.
func (s *ConnectionToolsSuite) TestAPinnedToolTheProviderNoLongerListsIsNotAChange() {
	id := s.connected(bearer.Name)
	s.pin(id, map[string]string{"removed_by_the_provider": "pinned-when-it-was-listed"})

	validation := s.validate(id)

	s.Equal(validationConnected, string(validation.Status))
	s.Empty(validation.Code)
	s.Empty(validation.ChangedTools)
}

// TestAConsentThatFinishesWhileTheToolsAreListedIsReadForTheNewGrant: the pin of the old grant
// is at another digest, but a validate that reads the connection again after the list sees the
// new grant, which has no pins, and answers connected.
func (s *ConnectionToolsSuite) TestAConsentThatFinishesWhileTheToolsAreListedIsReadForTheNewGrant() {
	id := s.connected(bearer.Name)
	s.pin(id, map[string]string{"echo": "pinned-for-the-old-grant"})
	before := s.connectedAt(id)
	listed := 0
	s.afterList = func() {
		listed++
		_, err := s.store.GlobalDB().ExecContext(context.Background(),
			"UPDATE connector_connections SET connected_at = ? WHERE id = ?", before.Add(time.Hour), id)
		s.Require().NoError(err)
	}
	defer func() { s.afterList = nil }()

	validation := s.validate(id)

	s.Equal(1, listed)
	s.Equal(before.Add(time.Hour).UTC(), s.connectedAt(id).UTC(), "the grant moved during the list")
	s.Equal(validationConnected, string(validation.Status))
	s.Empty(validation.ChangedTools)
}

// TestEveryPinIsCheckedNotOnlyTheToolsTheBodyNames: the body narrows the scope check, not the
// drift report, since a session offers every tool of the connection.
func (s *ConnectionToolsSuite) TestEveryPinIsCheckedNotOnlyTheToolsTheBodyNames() {
	id := s.connected(bearer.Name)
	s.pin(id, map[string]string{"fail": pinnedBefore})

	var validation ConnectionValidation
	s.Require().Equal(http.StatusOK, s.serverClient.do(http.MethodPost, "/v1/agents/connections/"+id+"/validate",
		map[string]any{"tools": []string{"echo"}}, &validation))

	s.Equal(validationNeedsReapproval, string(validation.Status))
	s.Equal([]string{"fail"}, validation.ChangedTools)
}

func (s *ConnectionToolsSuite) TestAPinOfAnEarlierGrantIsNotAChange() {
	id := s.connected(bearer.Name)
	earlier := s.connectedAt(id).Add(-time.Hour)
	_, err := s.store.ConnectorToolPins.Pin(context.Background(), id, &earlier, atDigests(map[string]string{"echo": "pinned-for-the-old-grant"}))
	s.Require().NoError(err)

	validation := s.validate(id)

	s.Equal(validationConnected, string(validation.Status))
	s.Empty(validation.ChangedTools)
}

// TestAGrantLackingAScopeIsReportedBeforeAChangedTool: the consent needs_scopes asks for begins
// a new grant, which approves the changed tool too.
func (s *ConnectionToolsSuite) TestAGrantLackingAScopeIsReportedBeforeAChangedTool() {
	id := s.scoped("chat:write")
	s.pin(id, map[string]string{"echo": pinnedBefore})

	validation := s.validate(id)

	s.Equal(validationNeedsScopes, string(validation.Status))
	s.Equal(codeScopeRequired, validation.Code)
	s.Empty(validation.ChangedTools)
}

// TestAValidateCountsEachChangedToolOfABuiltIn: the provider lists echo and fail at another
// digest than their pins, so the alert holds both. The validate answers as it does for a custom
// connector.
func (s *ConnectionToolsSuite) TestAValidateCountsEachChangedToolOfABuiltIn() {
	id := s.builtInConnected()
	s.pin(id, map[string]string{"fail": pinnedBefore, "echo": pinnedBefore})

	validation := s.validate(id)

	s.Equal(validationNeedsReapproval, string(validation.Status))
	s.Equal(codeToolSchemaChanged, validation.Code)
	s.Equal([]string{"echo", "fail"}, validation.ChangedTools)
	s.Equal(map[string]map[string]any{
		s.builtinID + "/echo": {"value": 1.0, "increase": 1.0},
		s.builtinID + "/fail": {"value": 1.0, "increase": 1.0},
	}, toolchangestest.Held(s.builtinID))
}

// TestAValidateCountsNoToolThatDidNotChange: echo is pinned at the digest the provider lists,
// and the provider does not list gone, so neither is a change to review.
func (s *ConnectionToolsSuite) TestAValidateCountsNoToolThatDidNotChange() {
	id := s.builtInConnected()
	s.validate(id)
	s.pin(id, map[string]string{"echo": s.listedDigests(id)["echo"], "gone": "pinned-when-it-was-listed"})

	validation := s.validate(id)

	s.Equal(validationConnected, string(validation.Status))
	s.Empty(validation.ChangedTools)
	s.Empty(toolchangestest.Held(s.builtinID))
}

func (s *ConnectionToolsSuite) TestAValidateCountsNoChangedToolOfACustomConnector() {
	id := s.connected(bearer.Name)
	s.pin(id, map[string]string{"echo": pinnedBefore})

	validation := s.validate(id)

	s.Equal([]string{"echo"}, validation.ChangedTools)
	s.Empty(toolchangestest.Held(s.get(id).ConnectorID))
}

// TestAValidateCountsNoChangedToolOfABuiltInWhoseServerTheConnectionPicks: the connection's
// input names the MCP server's path, so the app could make it list any tools it likes.
func (s *ConnectionToolsSuite) TestAValidateCountsNoChangedToolOfABuiltInWhoseServerTheConnectionPicks() {
	s.builtinID = toolchangestest.NewConnectorID()
	manifest := strings.Replace(s.manifest(s.builtinID, 1, bearer.Name, ""), "mcp: "+s.provider.URL+fakeprovider.PathMCP,
		"mcp: "+s.provider.URL+"/{path}", 1) + "inputs:\n  - name: path\n    pattern: ^[a-z]+$\n"
	s.Require().NoError(s.store.ConnectorDefinitions.Seed(context.Background(), fstest.MapFS{s.builtinID + ".yaml": {Data: []byte(manifest)}}))
	var created Connection
	s.Require().Equal(http.StatusCreated, s.serverClient.do(http.MethodPost, "/v1/agents/connections",
		appOwned(s.builtinID, "path", strings.TrimPrefix(fakeprovider.PathMCP, "/")), &created))
	s.Require().Equal(http.StatusOK, s.serverClient.do(http.MethodPut, "/v1/agents/connections/"+created.ID+"/credentials", s.bearerToken(1, s.token), nil))
	s.pin(created.ID, map[string]string{"echo": pinnedBefore})

	validation := s.validate(created.ID)

	s.Equal([]string{"echo"}, validation.ChangedTools)
	s.Empty(toolchangestest.Held(s.builtinID))
}

// TestAValidateCountsNoChangedHTTPToolOfABuiltIn: the manifest writes read_thing, a tool of an
// http source, so a pin at another digest is no change by the provider. The MCP tool beside it is
// counted, and the validate answers as it does without the count.
func (s *ConnectionToolsSuite) TestAValidateCountsNoChangedHTTPToolOfABuiltIn() {
	s.connectors.ToolSources[httpsource.Kind] = httpsource.New()
	s.T().Cleanup(func() { delete(s.connectors.ToolSources, httpsource.Kind) })
	s.builtinID = toolchangestest.NewConnectorID()
	manifest := s.manifest(s.builtinID, 1, bearer.Name, "")
	manifest = strings.Replace(manifest, "tool_sources:\n  - kind: mcp\n    endpoint: mcp\n",
		"tool_sources:\n  - kind: mcp\n    endpoint: mcp\n  - kind: http\n    endpoint: api_base\n    http_tools:\n"+
			"      - name: read_thing\n        description: Read a thing.\n        method: GET\n        path: /thing\n        read_only: true\n", 1)
	manifest = strings.Replace(manifest, "endpoints:\n", "endpoints:\n  api_base: "+s.provider.URL+"\n", 1)
	s.Require().NoError(s.store.ConnectorDefinitions.Seed(context.Background(), fstest.MapFS{s.builtinID + ".yaml": {Data: []byte(manifest)}}))
	id := s.connectionTo(s.builtinID)
	s.Require().Equal(http.StatusOK, s.serverClient.do(http.MethodPut, "/v1/agents/connections/"+id+"/credentials", s.bearerToken(1, s.token), nil))
	s.pin(id, map[string]string{"echo": pinnedBefore, "read_thing": "pinned-by-an-older-router"})

	validation := s.validate(id)

	s.Equal(validationNeedsReapproval, string(validation.Status))
	s.Equal([]string{"echo", "read_thing"}, validation.ChangedTools)
	s.Equal(map[string]map[string]any{s.builtinID + "/echo": {"value": 1.0, "increase": 1.0}}, toolchangestest.Held(s.builtinID))
}

// builtInConnected connects the app to a new built-in connector with a bearer token, served by
// the fake provider.
func (s *ConnectionToolsSuite) builtInConnected() string {
	id := s.connectionTo(s.builtin(bearer.Name, 1, ""))
	s.Require().Equal(http.StatusOK, s.serverClient.do(http.MethodPut, "/v1/agents/connections/"+id+"/credentials", s.bearerToken(1, s.token), nil))
	return id
}

// pin pins the connection's tools at digests for its current grant, as a session does.
func (s *ConnectionToolsSuite) pin(id string, digests map[string]string) {
	_, err := s.store.ConnectorToolPins.Pin(context.Background(), id, s.connectedAt(id), atDigests(digests))
	s.Require().NoError(err)
}

// atDigests is a pin of each tool at its digest, with no description or input schema.
func atDigests(digests map[string]string) map[string]store.PinnedDefinition {
	tools := make(map[string]store.PinnedDefinition, len(digests))
	for name, digest := range digests {
		tools[name] = store.PinnedDefinition{SchemaDigest: digest}
	}
	return tools
}

// listedDigests is the schema digest of each tool the connection's last validate listed.
func (s *ConnectionToolsSuite) listedDigests(id string) map[string]string {
	var tools ConnectionTools
	s.Require().Equal(http.StatusOK, s.serverClient.do(http.MethodGet, "/v1/agents/connections/"+id+"/tools", nil, &tools))
	digests := map[string]string{}
	for _, tool := range tools.Tools {
		digests[tool.Name] = tool.SchemaDigest
	}
	s.Require().Len(digests, 2)
	return digests
}

// scoped is an oauth2_code connection whose grant was imported with scope, to a connector
// whose echo needs chat:write and fail channels:read.
func (s *ConnectionToolsSuite) scoped(scope string) string {
	return s.scopedTo(`    tools:
      - name: echo
        needs_scopes: [chat:write]
      - name: fail
        needs_scopes: [channels:read]
`, scope)
}

// narrowable is a connection whose grant was imported with granted, to a new connector with
// scopes.narrowable. `echo` and `fail` are the fake provider's two tools: echo needs chat:write
// and fail needs failNeeds. It returns the connection's id and the connector's.
func (s *ConnectionToolsSuite) narrowable(granted, failNeeds string) (string, string) {
	id := "custom_tools" + strings.ReplaceAll(s.utils.uuid(), "-", "")
	yaml := strings.Replace(s.manifest(id, 1, oauth2code.Name, "    tools:\n      - name: echo\n        needs_scopes: [chat:write]\n"+
		"      - name: fail\n        needs_scopes: ["+failNeeds+"]\n"),
		"  list: [chat:write, channels:read]\n", "  list: [chat:write, channels:read, groups:read]\n  narrowable: true\n", 1)
	manifest, err := core.ParseManifest([]byte(yaml))
	s.Require().NoError(err)
	s.Require().True(manifest.Scopes.Narrowable)
	_, err = s.store.ConnectorDefinitions.Revise(context.Background(), s.customerID(), manifest)
	s.Require().NoError(err)
	s.withFakeClient(id)
	var created Connection
	s.Require().Equal(http.StatusCreated, s.serverClient.do(http.MethodPost, "/v1/agents/connections", appOwned(id), &created))
	s.Require().Equal(http.StatusOK, s.serverClient.do(http.MethodPut, "/v1/agents/connections/"+created.ID+"/credentials",
		s.importedGrant(s.token, granted), nil))
	return created.ID, id
}

// hiding is the narrowable connection whose grant has the scopes in granted. Its fail needs
// groups:read, and the fake lists fail only to a token with that scope, so the provider hides fail.
func (s *ConnectionToolsSuite) hiding(granted string) (string, string) {
	s.hideFailWithout("groups:read")
	return s.narrowable(granted, "groups:read")
}

// hideFailWithout has the fake list fail only to a token with scope, until the test ends.
func (s *ConnectionToolsSuite) hideFailWithout(scope string) {
	s.provider.ListOnlyWithScope("fail", scope)
	s.T().Cleanup(func() { s.provider.ListOnlyWithScope("", "") })
}

// validateTools validates the connection for the tools named.
func (s *ConnectionToolsSuite) validateTools(id string, names ...string) (int, ConnectionValidation) {
	var validation ConnectionValidation
	status := s.serverClient.do(http.MethodPost, "/v1/agents/connections/"+id+"/validate", map[string]any{"tools": names}, &validation)
	return status, validation
}

// refusedAsNoTool checks that a validate naming name gets the 400 for a tool the connection does
// not offer.
func (s *ConnectionToolsSuite) refusedAsNoTool(id, name string) {
	status, body := s.serverClient.call(http.MethodPost, "/v1/agents/connections/"+id+"/validate", map[string]any{"tools": []string{name}})

	s.Equal(http.StatusBadRequest, status, string(body))
	var answered ErrorResponse
	s.Require().NoError(json.Unmarshal(body, &answered))
	s.Equal("invalid_request", answered.Error.Code)
	s.Equal(`the connection has no tool with the name "`+name+`"`, answered.Error.Message)
}

// toolNames is the names of the tools GET .../tools lists.
func (s *ConnectionToolsSuite) toolNames(id string) []string {
	var names []string
	for _, tool := range s.tools(id).Tools {
		names = append(names, tool.Name)
	}
	return names
}

func (s *ConnectionToolsSuite) tools(id string) ConnectionTools {
	var tools ConnectionTools
	s.Require().Equal(http.StatusOK, s.serverClient.do(http.MethodGet, "/v1/agents/connections/"+id+"/tools", nil, &tools))
	return tools
}

// Google Drive's scopes, as google_drive.yaml names them.
const (
	googleDrive         = "https://www.googleapis.com/auth/drive"
	googleDriveFile     = "https://www.googleapis.com/auth/drive.file"
	googleDriveReadonly = "https://www.googleapis.com/auth/drive.readonly"
	// driveFileCoveredByDrive is google_drive.yaml's scopes.covered_by.
	driveFileCoveredByDrive = "  covered_by:\n    " + googleDriveFile + ": [" + googleDrive + "]\n"
)

// driveShaped is an oauth2_code connection to a connector shaped as google_drive.yaml is, with
// coveredBy under its scopes, whose echo needs drive.file, holding granted. An imported grant
// may hold only what scopes.list asks for, so granted is written to the row.
func (s *ConnectionToolsSuite) driveShaped(coveredBy, granted string) string {
	id := "custom_tools" + strings.ReplaceAll(s.utils.uuid(), "-", "")
	yaml := strings.Replace(s.manifest(id, 1, oauth2code.Name, "    tools:\n      - name: echo\n        needs_scopes: ["+googleDriveFile+"]\n"),
		"  list: [chat:write, channels:read]\n", "  list: ["+googleDriveReadonly+", "+googleDriveFile+"]\n"+coveredBy, 1)
	manifest, err := core.ParseManifest([]byte(yaml))
	s.Require().NoError(err)
	_, err = s.store.ConnectorDefinitions.Revise(context.Background(), s.customerID(), manifest)
	s.Require().NoError(err)
	s.withFakeClient(id)
	var created Connection
	s.Require().Equal(http.StatusCreated, s.serverClient.do(http.MethodPost, "/v1/agents/connections", appOwned(id), &created))
	s.Require().Equal(http.StatusOK, s.serverClient.do(http.MethodPut, "/v1/agents/connections/"+created.ID+"/credentials",
		s.importedGrant(s.token, googleDriveReadonly), nil))
	scopes, err := json.Marshal([]string{granted})
	s.Require().NoError(err)
	_, err = s.store.GlobalDB().ExecContext(context.Background(), "UPDATE connector_connections SET granted_scopes = ?::jsonb WHERE id = ?",
		string(scopes), created.ID)
	s.Require().NoError(err)
	return created.ID
}

// scopedTo is an oauth2_code connection whose grant was imported with scope, to a connector
// whose mcp source says tools.
func (s *ConnectionToolsSuite) scopedTo(tools, scope string) string {
	connector := s.connector(oauth2code.Name, tools)
	var created Connection
	s.Require().Equal(http.StatusCreated, s.serverClient.do(http.MethodPost, "/v1/agents/connections", appOwned(connector), &created))
	s.Require().Equal(http.StatusOK, s.serverClient.do(http.MethodPut, "/v1/agents/connections/"+created.ID+"/credentials",
		s.importedGrant(s.token, scope), nil))
	return created.ID
}

// connection is a pending app-owned connection to a new connector of the suite's app at the
// fake, authenticating with scheme.
func (s *ConnectionToolsSuite) connection(scheme string) string {
	var created Connection
	s.Require().Equal(http.StatusCreated, s.serverClient.do(http.MethodPost, "/v1/agents/connections", appOwned(s.connector(scheme, "")), &created))
	return created.ID
}

// connected is a bearer connection given the fake's token, at revision 2.
func (s *ConnectionToolsSuite) connected(scheme string) string {
	id := s.connection(scheme)
	s.Require().Equal(http.StatusOK, s.serverClient.do(http.MethodPut, "/v1/agents/connections/"+id+"/credentials", s.bearerToken(1, s.token), nil))
	return id
}

// connector stores a connector of the suite's app whose endpoints are the fake's, taking
// scheme; tools is more YAML under its mcp source.
func (s *ConnectionToolsSuite) connector(scheme, tools string) string {
	id := "custom_tools" + strings.ReplaceAll(s.utils.uuid(), "-", "")
	manifest, err := core.ParseManifest([]byte(s.manifest(id, 1, scheme, tools)))
	s.Require().NoError(err)
	_, err = s.store.ConnectorDefinitions.Revise(context.Background(), s.customerID(), manifest)
	s.Require().NoError(err)
	if scheme == oauth2code.Name {
		s.withFakeClient(id)
	}
	return id
}

// withFakeClient puts the fake's preregistered client as the app's own client of connector.
func (s *ConnectionToolsSuite) withFakeClient(connector string) {
	s.Require().Equal(http.StatusCreated, s.serverClient.do(http.MethodPut, oauthClientPath(connector),
		ConnectorOAuthClientRequest{ClientID: s.provider.ClientID, ClientSecret: s.provider.ClientSecret}, nil))
}

// manifest is a connector at the fake taking scheme, at revision; tools is more YAML under its
// mcp source. A built-in's client is the operator's, a custom one's the app's own
// (withFakeClient): a custom connector never takes the operator's.
func (s *ConnectionToolsSuite) manifest(id string, revision int, scheme, tools string) string {
	client := "  registration: [operator]\n  env: FAKE\n"
	if strings.HasPrefix(id, store.CustomPrefix) {
		client = "  registration: [customer]\n"
	}
	return `
id: ` + id + `
revision: ` + strconv.Itoa(revision) + `
name: Fake
endpoints:
  authorize: ` + s.provider.URL + fakeprovider.PathAuthorize + `
  token: ` + s.provider.URL + fakeprovider.PathToken + `
  mcp: ` + s.provider.URL + fakeprovider.PathMCP + `
schemes: [` + scheme + `]
client:
` + client + `scopes:
  list: [chat:write, channels:read]
  separator: ","
tool_sources:
  - kind: mcp
    endpoint: mcp
` + tools
}

// revisedAuthorizeParams is the manifest YAML of a revision that changes what a connection reads
// as little as a field can (the authorize URL its consent is sent to), so a connection before it
// is outdated. Not description: only the catalog shows that.
const revisedAuthorizeParams = "authorize_params:\n  prompt: consent\n"

// brokenFirst is the manifest YAML a revision marks revision 1 broken with.
const brokenFirst = "broken_revisions:\n  - revisions: [1]\n    reason: reads the wrong path\n"

// builtin seeds a built-in connector at the fake taking scheme, at revision, with more manifest
// YAML in extra, as a router start with that file does: only a built-in's later revision marks
// an earlier one broken. Revision 1 names a new connector, a later one the last one made.
func (s *ConnectionToolsSuite) builtin(scheme string, revision int, extra string) string {
	if revision == 1 {
		s.builtinID = "fake" + strings.ReplaceAll(s.utils.uuid(), "-", "")
	}
	s.Require().NoError(s.store.ConnectorDefinitions.Seed(context.Background(), fstest.MapFS{s.builtinID + ".yaml": {
		Data: []byte(s.manifest(s.builtinID, revision, scheme, "") + extra)}}))
	return s.builtinID
}

// connectionTo is a pending app-owned connection to connector.
func (s *ConnectionToolsSuite) connectionTo(connector string) string {
	var created Connection
	s.Require().Equal(http.StatusCreated, s.serverClient.do(http.MethodPost, "/v1/agents/connections", appOwned(connector), &created))
	return created.ID
}

// connectedAt is when the connection's grant began, as stored.
func (s *ConnectionToolsSuite) connectedAt(id string) *time.Time {
	connection, err := s.store.ConnectorConnections.Get(context.Background(), s.customerID(), id)
	s.Require().NoError(err)
	return connection.ConnectedAt
}

// refusedBy is a bearer connection holding token whose provider answers every request with
// status and the body body makes of the Authorization header it was sent.
func (s *ConnectionToolsSuite) refusedBy(status int, token string, body func(authorization string) string) string {
	refusing := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = io.ReadAll(r.Body)
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(status)
		_, _ = io.WriteString(w, body(r.Header.Get("Authorization")))
	}))
	s.T().Cleanup(refusing.Close)
	id := s.connectionTo(s.connectorWith(bearer.Name, refusing.URL+"/mcp"))
	s.Require().Equal(http.StatusOK, s.serverClient.do(http.MethodPut, "/v1/agents/connections/"+id+"/credentials", s.bearerToken(1, token), nil))
	return id
}

// refusedLine is the one "refused by the provider" line logged for connection id.
func (s *ConnectionToolsSuite) refusedLine(id string) string {
	var lines []string
	for line := range strings.Lines(s.logged.String()) {
		if strings.Contains(line, " connection="+id+" ") && strings.Contains(line, "refused by the provider") {
			lines = append(lines, line)
		}
	}
	s.Require().Len(lines, 1, "one line for the refused validate")
	return lines[0]
}

func (s *ConnectionToolsSuite) bearerToken(revision int, token string) map[string]any {
	return map[string]any{"expected_revision": revision, "values": map[string]string{bearer.SuppliedToken: token}}
}

func (s *ConnectionToolsSuite) importedGrant(token, scope string) map[string]any {
	return map[string]any{"expected_revision": 1, "values": map[string]string{
		oauth2code.SuppliedAccessToken: token,
		oauth2code.SuppliedExpiresAt:   time.Now().Add(time.Hour).UTC().Format(time.RFC3339),
		oauth2code.SuppliedScope:       scope,
	}}
}

func (s *ConnectionToolsSuite) validate(id string) ConnectionValidation {
	var validation ConnectionValidation
	s.Require().Equal(http.StatusOK, s.serverClient.do(http.MethodPost, "/v1/agents/connections/"+id+"/validate", nil, &validation))
	return validation
}

func (s *ConnectionToolsSuite) get(id string) Connection {
	var connection Connection
	s.Require().Equal(http.StatusOK, s.serverClient.do(http.MethodGet, "/v1/agents/connections/"+id, nil, &connection))
	return connection
}

// issue is an access token from the fake's client credentials grant.
func (s *ConnectionToolsSuite) issue() string {
	return issuedToken(&s.RouterSuite, s.provider)
}

// issuedToken is an access token from provider's client credentials grant (RFC 6749 section
// 4.4), which its MCP endpoint takes, holding scopes at the provider.
func issuedToken(s *RouterSuite, provider *fakeprovider.Server, scopes ...string) string {
	form := url.Values{"grant_type": {"client_credentials"}}
	if len(scopes) > 0 {
		form.Set("scope", strings.Join(scopes, " "))
	}
	request, err := http.NewRequest(http.MethodPost, provider.URL+fakeprovider.PathToken, strings.NewReader(form.Encode()))
	s.Require().NoError(err)
	request.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	request.SetBasicAuth(provider.ClientID, provider.ClientSecret)
	response, err := provider.Client().Do(request)
	s.Require().NoError(err)
	defer response.Body.Close()
	var token struct {
		AccessToken string `json:"access_token"`
	}
	s.Require().NoError(json.NewDecoder(response.Body).Decode(&token))
	s.Require().NotEmpty(token.AccessToken)
	return token.AccessToken
}

// loopbackClients is egress.NewClient for a suite whose providers listen on loopback: the same
// redirect policy, over server's transport. Nil server is egress.NewClient itself.
func loopbackClients(server *http.Client) core.NewClientFunc {
	if server == nil {
		return nil
	}
	policy := egress.NewClient(0, nil).CheckRedirect
	return func(timeout time.Duration, wrap func(http.RoundTripper) http.RoundTripper) *http.Client {
		return &http.Client{Transport: wrap(server.Transport), Timeout: timeout, CheckRedirect: policy}
	}
}

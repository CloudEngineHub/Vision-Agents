//go:build integration

package api

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"net/http"
	"net/url"
	"regexp"
	"slices"
	"strings"
	"testing"
	"testing/fstest"

	"github.com/GetStream/Vision-Agents/acceleration/internal/connectors/core"
	"github.com/GetStream/Vision-Agents/acceleration/internal/connectors/fakeprovider"
	"github.com/GetStream/Vision-Agents/acceleration/internal/connectors/providers"
	"github.com/GetStream/Vision-Agents/acceleration/internal/connectors/schemes/oauth2code"
	"github.com/GetStream/Vision-Agents/acceleration/internal/store"
)

// ConnectorScopeSubsetSuite tests PUT and DELETE /v1/agents/connectors/{id}/scopes and the
// consents they change. It uses the built-in slack connector. A consent only builds its
// authorize URL, so no request reaches Slack.
type ConnectorScopeSubsetSuite struct {
	RouterSuite
}

func TestConnectorScopeSubsetSuite(t *testing.T) {
	runSuite(t, new(ConnectorScopeSubsetSuite))
}

// baseAuthorizeURL is the authorize URL of a slack consent with no subset set, with state and
// code_challenge removed. The build before subsets printed the same URL for this consent.
const baseAuthorizeURL = "https://slack.com/oauth/v2_user/authorize?client_id=streams-slack-client&code_challenge=CHALLENGE&code_challenge_method=S256&redirect_uri=https%3A%2F%2Frouter.example%2Fv1%2Fagents%2Fconnectors%2Foauth%2Fcallback&resource=https%3A%2F%2Fmcp.slack.com&response_type=code&scope=search%3Aread.public%2Csearch%3Aread.private%2Csearch%3Aread.mpim%2Csearch%3Aread.im%2Csearch%3Aread.files%2Csearch%3Aread.users%2Cfiles%3Aread%2Cfiles%3Awrite%2Cemoji%3Aread%2Cchat%3Awrite%2Cchannels%3Ahistory%2Cgroups%3Ahistory%2Cmpim%3Ahistory%2Cim%3Ahistory%2Cchannels%3Awrite%2Cgroups%3Awrite%2Cim%3Awrite%2Cmpim%3Awrite%2Creactions%3Awrite%2Ccanvases%3Aread%2Ccanvases%3Awrite%2Cusers%3Aread%2Cusers%3Aread.email%2Cchannels%3Aread%2Cgroups%3Aread%2Cmpim%3Aread%2Cim%3Aread%2Clists%3Aread%2Clists%3Awrite&state=STATE"

func (s *ConnectorScopeSubsetSuite) SetupSuite() {
	provider := fakeprovider.New(s.T())
	environment := map[string]string{"SLACK_MCP_CLIENT_ID": streamsSlackClient, "SLACK_MCP_CLIENT_SECRET": "streams-slack-secret"}
	scheme, err := oauth2code.New(oauth2code.Config{
		HTTP: provider.Client(),
		Clients: func(ctx context.Context, ref core.ConnectionRef, m core.ResolvedManifest, registration core.ClientRegistrationMethod) (oauth2code.Client, bool, error) {
			return ConnectorClients(s.store, s.sealer, nil, func(name string) string { return environment[name] })(ctx, ref, m, registration)
		},
		// Only Slack's two hosts pass, without a DNS lookup, so the test needs no network.
		PublicEndpoint: func(_ context.Context, raw string) error {
			parsed, err := url.Parse(raw)
			if err != nil || parsed.Scheme != "https" || !slices.Contains([]string{"slack.com", "mcp.slack.com"}, parsed.Host) {
				return errors.New("only slack.com and mcp.slack.com are reached in this test")
			}
			return nil
		},
	})
	s.Require().NoError(err)
	s.connectors = core.Registry{Schemes: map[string]core.Scheme{oauth2code.Name: scheme}}
	s.publicURL, s.dashboardURL = consentPublicURL, consentDashboard
	s.RouterSuite.SetupSuite()
	s.seedConnectors()
}

func (s *ConnectorScopeSubsetSuite) SetupTest() {
	s.useApp(s.data.createApp())
}

func (s *ConnectorScopeSubsetSuite) TestOnlyTheAppsBackendMaySetOrRemoveTheSubset() {
	s.assertPosture(serverOnly, func(as *testClient) int {
		return as.do(http.MethodPut, scopesPath("slack"), map[string]any{"scopes": []string{"chat:write"}}, nil)
	})
	s.assertPosture(serverOnly, func(as *testClient) int {
		return as.do(http.MethodDelete, scopesPath("slack"), nil, nil)
	})
}

// Control: an app with no subset asks for every scope.
func (s *ConnectorScopeSubsetSuite) TestAnAppThatSetsNoSubsetAsksForEveryScopeAsOnMain() {
	s.Equal(baseAuthorizeURL, s.consentURL())
	connector := s.connector("slack")
	s.True(connector.ScopesNarrowable)
	s.Nil(connector.ScopeSubset)
}

func (s *ConnectorScopeSubsetSuite) TestAConsentOnStreamsSlackAppAsksForTheSubset() {
	var set map[string]any
	s.Require().Equal(http.StatusOK, s.serverClient.do(http.MethodPut, scopesPath("slack"),
		map[string]any{"scopes": []string{"chat:write"}}, &set))

	consent := s.consentURL()

	delete(set, "duration")
	s.Equal(map[string]any{"scopes": []any{"chat:write"}}, set)
	s.Equal(authorizeURLAsking("chat%3Awrite"), consent)
}

// The subset is stored and sent in the order slack.yaml lists the scopes, whatever order it
// was sent in.
func (s *ConnectorScopeSubsetSuite) TestAConsentOnTheAppsOwnSlackAppAsksForTheSubset() {
	s.Require().Equal(http.StatusCreated, s.serverClient.do(http.MethodPut, oauthClientPath("slack"), confidentialClient("the-apps-secret"), nil))
	var set map[string]any
	s.Require().Equal(http.StatusOK, s.serverClient.do(http.MethodPut, scopesPath("slack"),
		map[string]any{"scopes": []string{"channels:history", "chat:write"}}, &set))

	consent := s.consentURL()

	delete(set, "duration")
	s.Equal(map[string]any{"scopes": []any{"chat:write", "channels:history"}}, set)
	s.Equal(strings.Replace(authorizeURLAsking("chat%3Awrite%2Cchannels%3Ahistory"), "client_id="+streamsSlackClient,
		"client_id=the-apps-client", 1), consent)
}

func (s *ConnectorScopeSubsetSuite) TestTheConnectorReadShowsTheSubset() {
	s.Require().Equal(http.StatusOK, s.serverClient.do(http.MethodPut, scopesPath("slack"),
		map[string]any{"scopes": []string{"chat:write", "files:read"}}, nil))

	connector := s.connector("slack")

	s.Equal([]string{"files:read", "chat:write"}, connector.ScopeSubset)
	s.Len(connector.Scopes, 29, "scopes stays the full list")
}

// A failed read of the app's scopes fails the connector read. It never shows no subset instead.
func (s *ConnectorScopeSubsetSuite) TestAConnectorReadWhoseSubsetReadFailsFails() {
	s.failQueries(subsetTable)

	status, body := s.serverClient.call(http.MethodGet, "/v1/agents/connectors/slack", nil)

	s.Equal(http.StatusInternalServerError, status, string(body))
}

// A second put replaces the subset, and a delete asks for every scope again.
func (s *ConnectorScopeSubsetSuite) TestADeleteAsksForEveryScopeAgain() {
	s.Require().Equal(http.StatusOK, s.serverClient.do(http.MethodPut, scopesPath("slack"), map[string]any{"scopes": []string{"chat:write"}}, nil))
	s.Require().Equal(http.StatusOK, s.serverClient.do(http.MethodPut, scopesPath("slack"), map[string]any{"scopes": []string{"files:read"}}, nil))
	replaced := s.consentURL()

	s.Equal(http.StatusNoContent, s.serverClient.do(http.MethodDelete, scopesPath("slack"), nil, nil))

	s.Equal(authorizeURLAsking("files%3Aread"), replaced)
	s.Equal(baseAuthorizeURL, s.consentURL())
	s.Nil(s.connector("slack").ScopeSubset)
	s.Equal(http.StatusNoContent, s.serverClient.do(http.MethodDelete, scopesPath("slack"), nil, nil), "nothing left to delete is no error")
}

// One app's subset is its own: another app's consent asks for every scope.
func (s *ConnectorScopeSubsetSuite) TestAnotherAppsConsentAsksForEveryScope() {
	s.Require().Equal(http.StatusOK, s.serverClient.do(http.MethodPut, scopesPath("slack"), map[string]any{"scopes": []string{"chat:write"}}, nil))

	s.useApp(s.data.createApp())

	s.Equal(baseAuthorizeURL, s.consentURL())
	s.Nil(s.connector("slack").ScopeSubset)
}

// A later revision of the connector can drop every scope the app chose. Its consent is
// refused instead of asking for every scope, and setting the scopes again lets it start.
func (s *ConnectorScopeSubsetSuite) TestASubsetThatNamesNoScopeOfTheConnectorRefusesTheConsent() {
	s.Require().NoError(s.store.ConnectorScopeSubsets.Upsert(s.T().Context(), &store.ConnectorScopeSubset{
		CustomerID: s.customerID(), ConnectorID: "slack", Scopes: []string{"chat:write.dropped"}}))
	var created Connection
	s.Require().Equal(http.StatusCreated, s.serverClient.do(http.MethodPost, "/v1/agents/connections", appOwned("slack"), &created))

	status, body := s.serverClient.call(http.MethodPost, "/v1/agents/connections/"+created.ID+"/authorizations", nil)

	s.Equal(http.StatusConflict, status, string(body))
	var answered ErrorResponse
	s.Require().NoError(json.Unmarshal(body, &answered))
	s.Equal(codeScopeSubsetOutdated, answered.Error.Code)
	s.Equal(`the connector with ID "slack" lists none of the scopes that the app asks for: `+
		`set them again with PUT /v1/agents/connectors/slack/scopes`, answered.Error.Message)
	s.Require().Equal(http.StatusOK, s.serverClient.do(http.MethodPut, scopesPath("slack"), map[string]any{"scopes": []string{"chat:write"}}, nil))
	s.Equal(authorizeURLAsking("chat%3Awrite"), s.consentURL())
}

// A failed read of the app's scopes refuses the consent: it never falls back to every scope.
func (s *ConnectorScopeSubsetSuite) TestAConsentWhoseSubsetReadFailsIsRefused() {
	var created Connection
	s.Require().Equal(http.StatusCreated, s.serverClient.do(http.MethodPost, "/v1/agents/connections", appOwned("slack"), &created))
	s.failQueries(subsetTable)

	status, body := s.serverClient.call(http.MethodPost, "/v1/agents/connections/"+created.ID+"/authorizations", nil)

	s.Equal(http.StatusInternalServerError, status, string(body))
	s.Contains(string(body), `"code":"internal_error"`)
}

// A later revision that drops scopes.narrowable asks for every scope again, though the app's
// subset is still stored, and its consent reads no subset: a read that would fail changes
// nothing.
func (s *ConnectorScopeSubsetSuite) TestARevisionThatTakesNoSubsetAsksForEveryScopeAndReadsNone() {
	id := "slackcopy" + strings.ReplaceAll(s.utils.uuid(), "-", "")
	s.seedSlackCopy(id, 1, true)
	s.Require().Equal(http.StatusOK, s.serverClient.do(http.MethodPut, scopesPath(id), map[string]any{"scopes": []string{"chat:write"}}, nil))
	narrowed := s.consentURLAt(id)
	s.seedSlackCopy(id, 2, false)

	whole := s.consentURLAt(id)
	s.failQueries(subsetTable)

	s.Equal(authorizeURLAsking("chat%3Awrite"), narrowed)
	s.Equal(baseAuthorizeURL, whole)
	s.Equal(baseAuthorizeURL, s.consentURLAt(id))
}

// The control: with no subset, a step-up asks for what the provider asked for, as before.
func (s *ConnectorScopeSubsetSuite) TestAStepUpWithNoSubsetAsksForWhatTheProviderAskedFor() {
	stepped, err := s.stepUpURL("files:read", "channels:history")

	s.Require().NoError(err)
	s.Equal(authorizeURLAsking("files%3Aread%2Cchannels%3Ahistory"), stepped)
}

// The provider asked for channels:history too, which the app does not ask for, so the step-up
// asks only for files:read.
func (s *ConnectorScopeSubsetSuite) TestAStepUpPartlyOutsideTheSubsetAsksOnlyForThePartInsideIt() {
	s.Require().Equal(http.StatusOK, s.serverClient.do(http.MethodPut, scopesPath("slack"),
		map[string]any{"scopes": []string{"chat:write", "files:read"}}, nil))

	stepped, err := s.stepUpURL("files:read", "channels:history")

	s.Require().NoError(err)
	s.Equal(authorizeURLAsking("files%3Aread"), stepped)
}

// A step-up for scopes the app does not ask for starts no consent. The session then gives the
// model the provider's refusal, as when no step-up can be begun.
func (s *ConnectorScopeSubsetSuite) TestAStepUpWhollyOutsideTheSubsetStartsNoConsent() {
	s.Require().Equal(http.StatusOK, s.serverClient.do(http.MethodPut, scopesPath("slack"),
		map[string]any{"scopes": []string{"chat:write"}}, nil))

	_, err := s.stepUpURL("files:read", "channels:history")

	refusal, ok := errors.AsType[APIError](err)
	s.Require().True(ok, "%v", err)
	s.Equal(codeScopeSubsetOutdated, refusal.Code)
	s.Contains(refusal.Message, `("files:read", "channels:history")`)
	var attempts int
	s.Require().NoError(s.store.GlobalDB().QueryRowContext(s.T().Context(),
		"SELECT count(*) FROM connector_authorization_attempts WHERE customer_id = ?", s.customerID()).Scan(&attempts))
	s.Zero(attempts)
}

// The connection holds files:read already, so a step-up for it and channels:history has
// nothing inside the subset to ask for and is refused. A new connection holds nothing, which
// is why the tests above cannot tell the grant is read.
func (s *ConnectorScopeSubsetSuite) TestAStepUpWhoseInsidePartIsGrantedOnTheConnectionStartsNoConsent() {
	s.Require().Equal(http.StatusOK, s.serverClient.do(http.MethodPut, scopesPath("slack"),
		map[string]any{"scopes": []string{"chat:write", "files:read"}}, nil))
	var created Connection
	s.Require().Equal(http.StatusCreated, s.serverClient.do(http.MethodPost, "/v1/agents/connections", appOwned("slack"), &created))
	_, err := s.store.GlobalDB().ExecContext(s.T().Context(),
		`UPDATE connector_connections SET granted_scopes = '["files:read"]'::jsonb WHERE id = ?`, created.ID)
	s.Require().NoError(err)
	connection, err := s.store.ConnectorConnections.Get(s.T().Context(), s.customerID(), created.ID)
	s.Require().NoError(err)
	c := consents{store: s.store, registry: s.connectors, secrets: s.sealer, publicURL: s.publicURL}

	_, err = c.begin(s.T().Context(), connection,
		&core.Outcome{Kind: core.OutcomeScopeRequired, Scopes: []string{"files:read", "channels:history"}}, "", "")

	refusal, ok := errors.AsType[APIError](err)
	s.Require().True(ok, "%v", err)
	s.Equal(codeScopeSubsetOutdated, refusal.Code)
}

func (s *ConnectorScopeSubsetSuite) TestAnEmptyListIsRefused() {
	s.refused(map[string]any{"scopes": []string{}}, "validation failed: expected array length >= 1 (body.scopes)",
		map[string]string{"scopes": "expected array length >= 1"})
}

func (s *ConnectorScopeSubsetSuite) TestNoListIsRefused() {
	s.refused(map[string]any{}, "validation failed: expected required property scopes to be present (body)",
		map[string]string{"scopes": "Enter a value."})
	s.refused(map[string]any{"scopes": nil}, "validation failed: expected array (body.scopes)",
		map[string]string{"scopes": "expected array"})
}

func (s *ConnectorScopeSubsetSuite) TestAScopeTheConnectorDoesNotListIsRefused() {
	s.refused(map[string]any{"scopes": []string{"chat:write", "admin"}},
		"validation failed: must be a scope that the connector lists (body.scopes[1]: admin)",
		map[string]string{"scopes.1": "must be a scope that the connector lists"})
}

func (s *ConnectorScopeSubsetSuite) TestAScopeListedTwiceIsRefused() {
	s.refused(map[string]any{"scopes": []string{"chat:write", "chat:write"}},
		"validation failed: expected array items to be unique (body.scopes)",
		map[string]string{"scopes": "expected array items to be unique"})
}

// github's manifest does not say scopes.narrowable, so it takes no subset and its consents
// keep asking for its full list.
func (s *ConnectorScopeSubsetSuite) TestAConnectorThatTakesNoSubsetRefusesOne() {
	s.refusedAt("github", map[string]any{"scopes": []string{"repo"}},
		`validation failed: the connector with ID "github" does not take a subset of its scopes (body.scopes)`,
		map[string]string{"scopes": `the connector with ID "github" does not take a subset of its scopes`})
	s.False(s.connector("github").ScopesNarrowable)
}

func (s *ConnectorScopeSubsetSuite) TestAnUnknownConnectorIsNotFound() {
	id := "custom_nothing_" + strings.ReplaceAll(s.utils.uuid(), "-", "")
	for _, method := range []string{http.MethodPut, http.MethodDelete} {
		status, body := s.serverClient.call(method, scopesPath(id), map[string]any{"scopes": []string{"chat:write"}})

		s.Equal(http.StatusNotFound, status, method)
		var answered ErrorResponse
		s.Require().NoError(json.Unmarshal(body, &answered))
		s.Equal("not_found", answered.Error.Code, method)
		s.Equal(`the connector with ID "`+id+`" does not exist`, answered.Error.Message, method)
		s.Nil(answered.Error.ExceptionFields, method)
	}
}

// refused sends a PUT body for slack and checks that it gets a 400 validation_failed with the
// message and fields.
func (s *ConnectorScopeSubsetSuite) refused(sent map[string]any, message string, fields map[string]string) {
	s.refusedAt("slack", sent, message, fields)
}

func (s *ConnectorScopeSubsetSuite) refusedAt(connector string, sent map[string]any, message string, fields map[string]string) {
	status, body := s.serverClient.call(http.MethodPut, scopesPath(connector), sent)

	s.Equal(http.StatusBadRequest, status, string(body))
	var answered ErrorResponse
	s.Require().NoError(json.Unmarshal(body, &answered))
	s.Equal("validation_failed", answered.Error.Code)
	s.Equal(message, answered.Error.Message)
	s.Equal(fields, answered.Error.ExceptionFields)
	s.Nil(s.connector(connector).ScopeSubset, "nothing is stored")
}

// consentURL starts a consent of a new app-owned slack connection and returns the Slack
// authorize URL it leads to, with state and code_challenge removed.
func (s *ConnectorScopeSubsetSuite) consentURL() string {
	return s.consentURLAt("slack")
}

func (s *ConnectorScopeSubsetSuite) consentURLAt(connector string) string {
	var created Connection
	s.Require().Equal(http.StatusCreated, s.serverClient.do(http.MethodPost, "/v1/agents/connections", appOwned(connector), &created))
	var started Authorization
	s.Require().Equal(http.StatusCreated, s.serverClient.do(http.MethodPost, "/v1/agents/connections/"+created.ID+"/authorizations", nil, &started))
	response := newBrowser(&s.RouterSuite, nil).post(started.LaunchURL, consentPublicURL, map[string]string{"handoff_token": started.HandoffToken})
	defer response.Body.Close()
	s.Require().Equal(http.StatusOK, response.StatusCode)
	var answered struct {
		AuthorizationURL string `json:"authorization_url"`
	}
	s.Require().NoError(json.NewDecoder(response.Body).Decode(&answered))
	return withoutNonces(answered.AuthorizationURL)
}

// seedSlackCopy seeds slack.yaml as the built-in id, at revision. It marks no revision broken,
// since revision 1 has none before it. A built-in outlives the test unless it is deleted, so
// each test takes an id of its own and the test deletes the definition when it ends.
func (s *ConnectorScopeSubsetSuite) seedSlackCopy(id string, revision int, narrowable bool) {
	raw, err := fs.ReadFile(providers.FS, "slack.yaml")
	s.Require().NoError(err)
	file := string(raw)
	head, rest, found := strings.Cut(file, "\nbroken_revisions:\n")
	s.Require().True(found)
	_, tail, found := strings.Cut(rest, "\n# [proto]:3-5\n")
	s.Require().True(found)
	file = head + "\n# [proto]:3-5\n" + tail
	file = strings.Replace(file, "\nid: slack\n", "\nid: "+id+"\n", 1)
	file = regexp.MustCompile(`\nrevision: \d+\n`).ReplaceAllString(file, fmt.Sprintf("\nrevision: %d\n", revision))
	if !narrowable {
		file = strings.Replace(file, "  narrowable: true\n", "", 1)
	}
	s.Require().NoError(s.store.ConnectorDefinitions.Seed(s.T().Context(), fstest.MapFS{id + ".yaml": {Data: []byte(file)}}))
	s.T().Cleanup(func() {
		_, err := s.store.GlobalDB().ExecContext(context.Background(), "DELETE FROM connector_definitions WHERE customer_id = ? AND id = ?", store.BuiltinCustomer, id)
		s.NoError(err)
	})
}

// stepUpURL begins a step-up on a new app-owned slack connection for the scopes the provider
// asked for, and returns the Slack authorize URL it leads to, with state and code_challenge
// removed.
func (s *ConnectorScopeSubsetSuite) stepUpURL(asked ...string) (string, error) {
	var created Connection
	s.Require().Equal(http.StatusCreated, s.serverClient.do(http.MethodPost, "/v1/agents/connections", appOwned("slack"), &created))
	connection, err := s.store.ConnectorConnections.Get(s.T().Context(), s.customerID(), created.ID)
	s.Require().NoError(err)
	c := consents{store: s.store, registry: s.connectors, secrets: s.sealer, publicURL: s.publicURL}
	begun, err := c.begin(s.T().Context(), connection, &core.Outcome{Kind: core.OutcomeScopeRequired, Scopes: asked}, "", "")
	if err != nil {
		return "", err
	}
	response := newBrowser(&s.RouterSuite, nil).post(begun.LaunchURL, consentPublicURL, map[string]string{"handoff_token": begun.HandoffToken})
	defer response.Body.Close()
	s.Require().Equal(http.StatusOK, response.StatusCode)
	var answered struct {
		AuthorizationURL string `json:"authorization_url"`
	}
	s.Require().NoError(json.NewDecoder(response.Body).Decode(&answered))
	return withoutNonces(answered.AuthorizationURL), nil
}

func (s *ConnectorScopeSubsetSuite) connector(id string) Connector {
	var connector Connector
	s.Require().Equal(http.StatusOK, s.serverClient.do(http.MethodGet, "/v1/agents/connectors/"+id, nil, &connector))
	return connector
}

func scopesPath(connector string) string {
	return "/v1/agents/connectors/" + connector + "/scopes"
}

// subsetTable is the table of the app's scope subsets, whose reads a test makes fail.
const subsetTable = "connector_scope_subsets"

// authorizeURLAsking is baseAuthorizeURL with its scope replaced by scope, which must be
// URL-escaped.
func authorizeURLAsking(scope string) string {
	return regexp.MustCompile(`scope=[^&]+`).ReplaceAllString(baseAuthorizeURL, "scope="+scope)
}

var nonces = regexp.MustCompile(`(code_challenge|state)=[^&]+`)

// withoutNonces replaces the state and code_challenge values, which change on every consent,
// with fixed words.
func withoutNonces(address string) string {
	return nonces.ReplaceAllStringFunc(address, func(pair string) string {
		name, _, _ := strings.Cut(pair, "=")
		if name == "state" {
			return "state=STATE"
		}
		return "code_challenge=CHALLENGE"
	})
}

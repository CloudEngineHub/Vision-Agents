package providers_test

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"io/fs"
	"net"
	"net/http"
	"net/netip"
	"net/url"
	"os"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/stretchr/testify/suite"

	"github.com/GetStream/Vision-Agents/acceleration/internal/connectors/core"
	"github.com/GetStream/Vision-Agents/acceleration/internal/connectors/fakeprovider"
	"github.com/GetStream/Vision-Agents/acceleration/internal/connectors/internaltest"
	"github.com/GetStream/Vision-Agents/acceleration/internal/connectors/providers"
	"github.com/GetStream/Vision-Agents/acceleration/internal/connectors/schemes/none"
	"github.com/GetStream/Vision-Agents/acceleration/internal/connectors/schemes/oauth2code"
	"github.com/GetStream/Vision-Agents/acceleration/internal/egress"
)

// ConsentSuite runs each built-in manifest's oauth2_code consent, Begin, the browser and
// Complete, against the fake provider. Every endpoint role a manifest writes is pointed at
// the fake and no other is added, so each consent takes the discovery path its manifest
// chose, with its own client.registration, scopes and capture rules.
type ConsentSuite struct {
	suite.Suite
	ctx context.Context
	ref core.ConnectionRef
}

func TestConsentSuite(t *testing.T) {
	suite.Run(t, new(ConsentSuite))
}

func (s *ConsentSuite) SetupTest() {
	s.ctx = context.Background()
	s.ref = core.ConnectionRef{CustomerID: "acme", ConnectionID: "conn-1"}
}

func (s *ConsentSuite) TestCalendlyRegistersAPublicClientAtItsPinnedIssuer() {
	srv := fakeprovider.New(s.T())
	resolved := s.atFake(srv, s.resolve("calendly", nil))
	scheme := s.scheme(srv, nil)

	out := s.begin(scheme, resolved)
	s.Equal(0, srv.Hits(fakeprovider.PathProtectedResource), "the issuer is pinned, so the MCP endpoint's metadata is not read")
	s.Equal(1, srv.Hits(fakeprovider.PathRegister))
	query := s.query(out.AuthorizeURL)
	s.True(strings.HasPrefix(out.AuthorizeURL, srv.URL+fakeprovider.PathAuthorize+"?"), "the authorize endpoint from the issuer's metadata")
	s.Equal("mcp:scheduling:read mcp:scheduling:write", query.Get("scope"))
	s.Equal(srv.URL+fakeprovider.PathMCP, query.Get("resource"), "the pinned resource")

	stored, account, err := s.complete(srv, scheme, resolved, out)
	s.Require().NoError(err)
	s.Equal(http.StatusOK, s.call(srv, s.accessToken(stored)))
	s.Empty(account.AccountID, "no identity")
	s.Empty(account.Metadata, "owner and organization are optional, and the fake sends neither")
}

func (s *ConsentSuite) TestCalcomDiscoversItsServerFromTheMCPEndpointAndAsksForNoScope() {
	srv := fakeprovider.New(s.T())
	resolved := s.atFake(srv, s.resolve("calcom", nil))
	scheme := s.scheme(srv, nil)

	out := s.begin(scheme, resolved)
	s.Equal(1, srv.Hits(fakeprovider.PathProtectedResource))
	s.Equal(1, srv.Hits(fakeprovider.PathRegister))
	query := s.query(out.AuthorizeURL)
	s.True(strings.HasPrefix(out.AuthorizeURL, srv.URL+fakeprovider.PathAuthorize+"?"))
	s.NotContains(query, "scope", "the server names no scopes, so none are asked for")
	s.Equal(srv.URL+fakeprovider.PathMCP, query.Get("resource"), "the resource from the protected resource metadata")

	stored, account, err := s.complete(srv, scheme, resolved, out)
	s.Require().NoError(err)
	s.Equal(http.StatusOK, s.call(srv, s.accessToken(stored)))
	s.Empty(account.AccountID)
}

func (s *ConsentSuite) TestCalcomSignsInWithTheRoutersClientMetadataDocumentAndRegistersNothing() {
	srv := fakeprovider.New(s.T(), fakeprovider.ClientMetadataDocuments)
	clientID, _ := srv.ServeClientMetadata(func(clientID string) any {
		return oauth2code.ClientMetadataDocument(clientID, []string{fakeprovider.RedirectURI})
	})
	resolved := s.atFake(srv, s.resolve("calcom", nil))
	scheme := s.schemeWithMetadataURL(srv, clientID)

	out := s.begin(scheme, resolved)
	s.Equal(clientID, s.query(out.AuthorizeURL).Get("client_id"))
	s.Equal(0, srv.Hits(fakeprovider.PathRegister), "the server takes a client metadata document, so nothing is registered")

	stored, _, err := s.complete(srv, scheme, resolved, out)
	s.Require().NoError(err)
	s.Equal(http.StatusOK, s.call(srv, s.accessToken(stored)))
	s.Equal(0, srv.Hits(fakeprovider.PathRegister))
}

// Where there is no CIMD client_id to send, calcom registers a client as it did before it listed cimd.
func (s *ConsentSuite) TestCalcomRegistersWhereTheServerTakesNoClientMetadataDocument() {
	srv := fakeprovider.New(s.T())
	s.registersAClient(srv, "https://router.example/oauth/client-metadata.json")
}

func (s *ConsentSuite) TestCalcomRegistersWhereTheRouterHasNoHTTPSURLForItsClientMetadataDocument() {
	srv := fakeprovider.New(s.T(), fakeprovider.ClientMetadataDocuments)
	s.registersAClient(srv, "")
}

func (s *ConsentSuite) registersAClient(srv *fakeprovider.Server, metadataURL string) {
	resolved := s.atFake(srv, s.resolve("calcom", nil))
	scheme := s.schemeWithMetadataURL(srv, metadataURL)

	out := s.begin(scheme, resolved)
	s.Equal(1, srv.Hits(fakeprovider.PathRegister))
	clientID := s.query(out.AuthorizeURL).Get("client_id")
	s.NotEmpty(clientID)
	s.False(strings.HasPrefix(clientID, "https://"), "the registered client's id, not a URL")

	stored, _, err := s.complete(srv, scheme, resolved, out)
	s.Require().NoError(err)
	s.Equal(http.StatusOK, s.call(srv, s.accessToken(stored)))
}

func (s *ConsentSuite) TestGitHubConnectsWithThePreregisteredClientAndRegistersNone() {
	srv := fakeprovider.New(s.T())
	resolved := s.atFake(srv, s.resolve("github", nil))
	scheme := s.scheme(srv, s.preregistered(srv, core.ClientOperator))

	out := s.begin(scheme, resolved)
	s.Equal(0, srv.Hits(fakeprovider.PathRegister))
	query := s.query(out.AuthorizeURL)
	s.True(strings.HasPrefix(out.AuthorizeURL, srv.URL+fakeprovider.PathAuthorize+"?"), "the authorize endpoint from the issuer's metadata")
	s.Equal(srv.ClientID, query.Get("client_id"))
	// GitHub asks only for the scopes its default and actions toolsets use, so no write:packages,
	// project, gist or notifications. read:project stays with the other read scopes.
	s.Equal("repo read:org read:user user:email read:packages read:project offline_access", query.Get("scope"))
	s.Equal(srv.URL+fakeprovider.PathMCP, query.Get("resource"))

	stored, account, err := s.complete(srv, scheme, resolved, out)
	s.Require().NoError(err)
	s.Equal(http.StatusOK, s.call(srv, s.accessToken(stored)))
	s.Equal(resolved.Scopes.List, account.Scopes)
	s.Empty(account.AccountID)
}

// The fake's preregistered client accepts both secret methods, so only the request on the
// wire shows which one the scheme sends.
// The user is the top-level user_id, and a null enterprise leaves enterprise_id out; the capture must not fail on it.
func (s *ConsentSuite) TestSlackConnectsTheUserFromTheLiveUserTokenResponse() {
	srv := fakeprovider.New(s.T(), fakeprovider.CommaScopes, fakeprovider.SlackUserToken)
	resolved := s.atFake(srv, s.resolve("slack", nil))
	scheme := s.scheme(srv, s.preregistered(srv, core.ClientCustomer))

	stored, account, err := s.complete(srv, scheme, resolved, s.begin(scheme, resolved))
	s.Require().NoError(err)
	s.Equal(http.StatusOK, s.call(srv, s.accessToken(stored)))
	s.Equal(map[string]string{"team_id": srv.TeamID, "user_id": srv.UserID}, account.Metadata)
	s.Equal(srv.TeamID+":"+srv.UserID, account.AccountID)
}

// The bot install of a customer's Slack app: oauth.v2.access names the workspace as team.id
// (https://docs.slack.dev/authentication/installing-with-oauth), which is the connection's
// whole identity, so the bridge finds it by an event's team_id, and the bot's user as
// bot_user_id, which a mention of the bot names (AI-989).
func (s *ConsentSuite) TestSlackBotInstallsWithTheCustomersClientAndIsTheWorkspace() {
	srv := fakeprovider.New(s.T(), fakeprovider.CommaScopes)
	resolved := s.atFake(srv, s.resolve("slack_bot", nil))
	scheme := s.scheme(srv, s.preregistered(srv, core.ClientCustomer))

	out := s.begin(scheme, resolved)
	s.Equal(0, srv.Hits(fakeprovider.PathRegister))
	query := s.query(out.AuthorizeURL)
	s.Equal(srv.ClientID, query.Get("client_id"))
	s.Equal("chat:write,channels:history,im:history", query.Get("scope"))

	stored, account, err := s.complete(srv, scheme, resolved, out)
	s.Require().NoError(err)
	s.NotEmpty(s.accessToken(stored))
	s.Equal(srv.TeamID, account.AccountID)
	s.Equal(map[string]string{"team_id": srv.TeamID, "bot_user_id": "U0000BOT"}, account.Metadata)
}

func (s *ConsentSuite) TestGitHubSendsTheClientSecretInTheTokenRequestBody() {
	srv := fakeprovider.New(s.T())
	resolved := s.atFake(srv, s.resolve("github", nil))
	wire := &tokenWire{next: srv.Client().Transport}
	scheme := s.schemeOver(&http.Client{Transport: wire}, s.preregistered(srv, core.ClientOperator))

	_, _, err := s.complete(srv, scheme, resolved, s.begin(scheme, resolved))
	s.Require().NoError(err)
	s.Require().Len(wire.sent, 1, "one code exchange")
	s.Empty(wire.sent[0].authorization, "no HTTP Basic credentials")
	s.Equal(srv.ClientID, wire.sent[0].form.Get("client_id"))
	s.Equal(srv.ClientSecret, wire.sent[0].form.Get("client_secret"))
}

func (s *ConsentSuite) TestGitHubTakesACustomersClientBeforeTheOperators() {
	srv := fakeprovider.New(s.T())
	resolved := s.atFake(srv, s.resolve("github", nil))
	scheme := s.scheme(srv, func(_ context.Context, _ core.ConnectionRef, _ core.ResolvedManifest, source core.ClientRegistrationMethod) (oauth2code.Client, bool, error) {
		if source == core.ClientCustomer {
			return oauth2code.Client{ID: srv.ClientID, Secret: srv.ClientSecret}, true, nil
		}
		return oauth2code.Client{ID: "operator-client", Secret: "operator-secret"}, true, nil
	})

	out := s.begin(scheme, resolved)
	s.Equal(srv.ClientID, s.query(out.AuthorizeURL).Get("client_id"), "the customer's client, though client.registration lists the operator first")
	_, _, err := s.complete(srv, scheme, resolved, out)
	s.Require().NoError(err)
}

// A customer's own Slack app signs its users in before Stream's app does. The fake knows only
// the customer's client, so the code exchange shows which client the consent used.
func (s *ConsentSuite) TestSlackTakesACustomersOwnAppBeforeStreams() {
	srv := fakeprovider.New(s.T(), fakeprovider.CommaScopes, fakeprovider.SlackUserToken)
	resolved := s.atFake(srv, s.resolve("slack", nil))
	scheme := s.scheme(srv, func(_ context.Context, _ core.ConnectionRef, _ core.ResolvedManifest, source core.ClientRegistrationMethod) (oauth2code.Client, bool, error) {
		if source == core.ClientCustomer {
			return oauth2code.Client{ID: srv.ClientID, Secret: srv.ClientSecret}, true, nil
		}
		return oauth2code.Client{ID: "streams-slack-app", Secret: "streams-secret"}, true, nil
	})

	out := s.begin(scheme, resolved)
	s.Equal(srv.ClientID, s.query(out.AuthorizeURL).Get("client_id"))
	stored, account, err := s.complete(srv, scheme, resolved, out)
	s.Require().NoError(err)
	s.Equal(http.StatusOK, s.call(srv, s.accessToken(stored)))
	s.Equal(srv.TeamID+":"+srv.UserID, account.AccountID)
}

// expires_in decides a GitHub token's expiry. GitHub leaves it out only for a token that does
// not expire, so the manifest names no fallback lifetime, which oauth2_code would otherwise
// store on such a token. The fake always sends expires_in, so this is read from the resolved manifest.
func (s *ConsentSuite) TestGitHubNamesNoAccessLifetimeForATokenThatDoesNotExpire() {
	refresh := s.resolve("github", nil).Refresh
	s.Zero(refresh.AccessTTL)
	s.Require().NotNil(refresh.Rotating)
	s.True(*refresh.Rotating)
}

func (s *ConsentSuite) TestGitHubWithoutAPreregisteredClientIsRefusedRatherThanRegistered() {
	srv := fakeprovider.New(s.T())
	resolved := s.atFake(srv, s.resolve("github", nil))
	scheme := s.scheme(srv, nil)

	_, err := scheme.Begin(s.ctx, core.BeginInput{Ref: s.ref, Manifest: resolved, RedirectURI: fakeprovider.RedirectURI})
	s.ErrorIs(err, oauth2code.ErrNoClient)
	s.Equal(0, srv.Hits(fakeprovider.PathRegister), "the fake offers registration; the manifest does not take it")
}

func (s *ConsentSuite) TestGongUsesTheCustomersClientBeforeRegisteringOne() {
	srv := fakeprovider.New(s.T())
	resolved := s.atFake(srv, s.resolve("gong", nil))
	scheme := s.scheme(srv, s.preregistered(srv, core.ClientCustomer))

	out := s.begin(scheme, resolved)
	s.Equal(1, srv.Hits(fakeprovider.PathProtectedResource))
	s.Equal(0, srv.Hits(fakeprovider.PathRegister))
	query := s.query(out.AuthorizeURL)
	s.Equal(srv.ClientID, query.Get("client_id"))
	s.Equal("mcp:read mcp:write", query.Get("scope"))
	s.Equal(srv.URL+fakeprovider.PathMCP, query.Get("resource"))

	stored, _, err := s.complete(srv, scheme, resolved, out)
	s.Require().NoError(err)
	s.Equal(http.StatusOK, s.call(srv, s.accessToken(stored)))
}

// Gong's token endpoint takes a client secret, so a customer's client without one never gets
// a token: the consent ends in a refusal, and the router registers no other client in its place.
func (s *ConsentSuite) TestGongRefusesACustomersClientWithoutASecret() {
	srv := fakeprovider.New(s.T())
	resolved := s.atFake(srv, s.resolve("gong", nil))
	scheme := s.scheme(srv, s.answering(core.ClientCustomer, oauth2code.Client{ID: srv.ClientID}))
	out := s.begin(scheme, resolved)

	_, _, err := s.complete(srv, scheme, resolved, out)

	var refused *oauth2code.ClientError
	s.Require().ErrorAs(err, &refused)
	s.Contains(refused.Reason, `no client_secret for the client authentication "client_secret_basic"`)
	s.Equal(0, srv.Hits(fakeprovider.PathRegister))
}

func (s *ConsentSuite) TestGongRegistersAClientWhenTheCustomerHasNone() {
	srv := fakeprovider.New(s.T())
	resolved := s.atFake(srv, s.resolve("gong", nil))
	scheme := s.scheme(srv, nil)

	out := s.begin(scheme, resolved)
	s.Equal(1, srv.Hits(fakeprovider.PathRegister))
	s.NotEqual(srv.ClientID, s.query(out.AuthorizeURL).Get("client_id"))

	stored, _, err := s.complete(srv, scheme, resolved, out)
	s.Require().NoError(err)
	s.Equal(http.StatusOK, s.call(srv, s.accessToken(stored)))
}

func (s *ConsentSuite) TestSalesforceDefaultsToProductionAndTheReadOnlyServer() {
	endpoints := s.resolve("salesforce", nil).Endpoints
	s.Equal(map[string]string{
		"authorize": "https://login.salesforce.com/services/oauth2/authorize",
		"token":     "https://login.salesforce.com/services/oauth2/token",
		"revoke":    "https://login.salesforce.com/services/oauth2/revoke",
		"mcp":       "https://api.salesforce.com/platform/mcp/v1/platform/sobject-reads",
		"resource":  "https://api.salesforce.com/platform/mcp/v1/platform/sobject-reads",
	}, endpoints)
}

func (s *ConsentSuite) TestSalesforceSandboxUsesTheSandboxLoginHostAndMCPPath() {
	endpoints := s.resolve("salesforce", map[string]string{"environment": "sandbox"}).Endpoints
	s.Equal(map[string]string{
		"authorize": "https://test.salesforce.com/services/oauth2/authorize",
		"token":     "https://test.salesforce.com/services/oauth2/token",
		"revoke":    "https://test.salesforce.com/services/oauth2/revoke",
		"mcp":       "https://api.salesforce.com/platform/mcp/v1/sandbox/platform/sobject-reads",
		"resource":  "https://api.salesforce.com/platform/mcp/v1/sandbox/platform/sobject-reads",
	}, endpoints)
}

// A connection that picks sobject-all reaches the full server, and asks for it as the resource,
// in each environment.
func (s *ConsentSuite) TestSalesforceSObjectAllIsTheFullServerInEachEnvironment() {
	production := s.resolve("salesforce", map[string]string{"server": "sobject-all"}).Endpoints
	sandbox := s.resolve("salesforce", map[string]string{"environment": "sandbox", "server": "sobject-all"}).Endpoints

	s.Equal("https://api.salesforce.com/platform/mcp/v1/platform/sobject-all", production["mcp"])
	s.Equal("https://api.salesforce.com/platform/mcp/v1/platform/sobject-all", production["resource"])
	s.Equal("https://api.salesforce.com/platform/mcp/v1/sandbox/platform/sobject-all", sandbox["mcp"])
	s.Equal("https://api.salesforce.com/platform/mcp/v1/sandbox/platform/sobject-all", sandbox["resource"])
}

// The server is one of the two the manifest names: another Salesforce server, a different case,
// a path or an empty value is refused when the connection is made.
func (s *ConsentSuite) TestSalesforceRefusesAServerOutsideTheEnum() {
	manifest := builtInManifest(s.T(), "salesforce")
	for server, want := range map[string]string{
		"sobject-mutations":            `inputs.server must be "sobject-reads" or "sobject-all"`,
		"SObject-All":                  `inputs.server must be "sobject-reads" or "sobject-all"`,
		"sobject-all/../sobject-reads": `inputs.server must be "sobject-reads" or "sobject-all"`,
		"":                             "inputs.server must not be empty",
	} {
		_, err := manifest.Resolve(oauth2code.Name, map[string]string{"server": server}, nil)
		s.EqualError(err, want, server)
	}
}

// Control: a sign-in that picks sobject-all resolves as it did on revision 4: the same endpoints,
// scopes, captures and refresh. The expected JSON is what revision 4 printed.
// Five fields differ on revision 6. The test sets aside revision, read_only_tools and the server
// input, asserts client.registration (customer only since revision 5), and leaves out client.env
// (dropped in revision 5).
func (s *ConsentSuite) TestASalesforceSignInOnSObjectAllResolvesAsOnRevision4() {
	revision4 := map[string]string{
		"production": `{"ConnectorID":"salesforce","Builtin":false,"Revision":0,"Scheme":"oauth2_code","Endpoints":{"authorize":"https://login.salesforce.com/services/oauth2/authorize","mcp":"https://api.salesforce.com/platform/mcp/v1/platform/sobject-all","resource":"https://api.salesforce.com/platform/mcp/v1/platform/sobject-all","revoke":"https://login.salesforce.com/services/oauth2/revoke","token":"https://login.salesforce.com/services/oauth2/token"},"Inputs":{"environment":"production"},"Metadata":null,"Hooks":{},"Client":{"registration":["operator","customer"]},"AuthorizeParams":null,"TokenParams":null,"Scopes":{"list":["mcp_api","refresh_token"]},"Identity":["identity_url"],"Capture":[{"name":"identity_url","from":"token_response","path":"$.id","host_suffixes":[".salesforce.com"],"keep_path":true}],"Refresh":{"margin":"1m0s","access_ttl":"15m0s"},"RateLimit":{"per":"tenant"},"OwnerEmail":false,"ToolSources":[{"kind":"mcp","endpoint":"mcp"}],"Channel":null,"Sandbox":null}`,
		"sandbox":    `{"ConnectorID":"salesforce","Builtin":false,"Revision":0,"Scheme":"oauth2_code","Endpoints":{"authorize":"https://test.salesforce.com/services/oauth2/authorize","mcp":"https://api.salesforce.com/platform/mcp/v1/sandbox/platform/sobject-all","resource":"https://api.salesforce.com/platform/mcp/v1/sandbox/platform/sobject-all","revoke":"https://test.salesforce.com/services/oauth2/revoke","token":"https://test.salesforce.com/services/oauth2/token"},"Inputs":{"environment":"sandbox"},"Metadata":null,"Hooks":{},"Client":{"registration":["operator","customer"]},"AuthorizeParams":null,"TokenParams":null,"Scopes":{"list":["mcp_api","refresh_token"]},"Identity":["identity_url"],"Capture":[{"name":"identity_url","from":"token_response","path":"$.id","host_suffixes":[".salesforce.com"],"keep_path":true}],"Refresh":{"margin":"1m0s","access_ttl":"15m0s"},"RateLimit":{"per":"tenant"},"OwnerEmail":false,"ToolSources":[{"kind":"mcp","endpoint":"mcp"}],"Channel":null,"Sandbox":null}`,
	}
	for environment, want := range revision4 {
		resolved := s.resolve("salesforce", map[string]string{"environment": environment, "server": "sobject-all"})
		s.Equal(6, resolved.Revision)
		resolved.Revision = 0
		for i := range resolved.ToolSources {
			resolved.ToolSources[i].ReadOnlyTools = nil
		}
		s.Equal([]core.ClientRegistrationMethod{core.ClientCustomer}, resolved.Client.Registration, environment)
		resolved.Client.Registration = []core.ClientRegistrationMethod{core.ClientOperator, core.ClientCustomer}
		s.Equal("sobject-all", resolved.Inputs["server"], environment)
		delete(resolved.Inputs, "server")
		got, err := json.Marshal(resolved)
		s.Require().NoError(err)
		s.JSONEq(want, string(got), environment)
	}
}

// Control: a connection keeps the revision it connected on until its next consent, so one made on
// revision 5 still reaches sobject-all. The expected JSON is what revision 5 resolved to.
// The API shows such a connection as outdated, since revision 6 changes what it reads.
func (s *ConsentSuite) TestASalesforceConnectionOnRevision5StillReachesSObjectAll() {
	revision5 := map[string]string{
		"production": `{"ConnectorID":"salesforce","Builtin":false,"Revision":5,"Scheme":"oauth2_code","Endpoints":{"authorize":"https://login.salesforce.com/services/oauth2/authorize","mcp":"https://api.salesforce.com/platform/mcp/v1/platform/sobject-all","resource":"https://api.salesforce.com/platform/mcp/v1/platform/sobject-all","revoke":"https://login.salesforce.com/services/oauth2/revoke","token":"https://login.salesforce.com/services/oauth2/token"},"Inputs":{"environment":"production"},"Metadata":null,"Hooks":{},"Client":{"registration":["customer"]},"AuthorizeParams":null,"TokenParams":null,"Scopes":{"list":["mcp_api","refresh_token"]},"Identity":["identity_url"],"Capture":[{"name":"identity_url","from":"token_response","path":"$.id","host_suffixes":[".salesforce.com"],"keep_path":true}],"Refresh":{"margin":"1m0s","access_ttl":"15m0s"},"RateLimit":{"per":"tenant"},"OwnerEmail":false,"ToolSources":[{"kind":"mcp","endpoint":"mcp","read_only_tools":["find","getObjectSchema","getRelatedRecords","getUserInfo","listRecentSobjectRecords","soqlQuery"]}],"Channel":null,"Sandbox":null}`,
		"sandbox":    `{"ConnectorID":"salesforce","Builtin":false,"Revision":5,"Scheme":"oauth2_code","Endpoints":{"authorize":"https://test.salesforce.com/services/oauth2/authorize","mcp":"https://api.salesforce.com/platform/mcp/v1/sandbox/platform/sobject-all","resource":"https://api.salesforce.com/platform/mcp/v1/sandbox/platform/sobject-all","revoke":"https://test.salesforce.com/services/oauth2/revoke","token":"https://test.salesforce.com/services/oauth2/token"},"Inputs":{"environment":"sandbox"},"Metadata":null,"Hooks":{},"Client":{"registration":["customer"]},"AuthorizeParams":null,"TokenParams":null,"Scopes":{"list":["mcp_api","refresh_token"]},"Identity":["identity_url"],"Capture":[{"name":"identity_url","from":"token_response","path":"$.id","host_suffixes":[".salesforce.com"],"keep_path":true}],"Refresh":{"margin":"1m0s","access_ttl":"15m0s"},"RateLimit":{"per":"tenant"},"OwnerEmail":false,"ToolSources":[{"kind":"mcp","endpoint":"mcp","read_only_tools":["find","getObjectSchema","getRelatedRecords","getUserInfo","listRecentSobjectRecords","soqlQuery"]}],"Channel":null,"Sandbox":null}`,
	}
	raw, err := os.ReadFile("testdata/salesforce_revision5.yaml")
	s.Require().NoError(err)
	revision5Manifest, err := core.ParseManifest(raw)
	s.Require().NoError(err)
	for environment, want := range revision5 {
		resolved, err := revision5Manifest.Resolve(oauth2code.Name, map[string]string{"environment": environment}, nil)
		s.Require().NoError(err)
		got, err := json.Marshal(resolved)
		s.Require().NoError(err)
		s.JSONEq(want, string(got), environment)
	}
	s.False(revision5Manifest.ReadsAsConnection(builtInManifest(s.T(), "salesforce")))
}

// A revision 4 sign-in stored my_domain, which Volt showed on the sign-in form. Its next consent
// runs on the latest revision, which has no my_domain, so the value is left out. The connection
// then gets sobject-reads, the default of the server input that revision 6 adds. That default
// changes its MCP endpoint, so the connection is outdated.
func (s *ConsentSuite) TestARevision4SignInThatStoredMyDomainResolvesOnTheLatestRevision() {
	raw, err := os.ReadFile("testdata/salesforce_revision4.yaml")
	s.Require().NoError(err)
	revision4, err := core.ParseManifest(raw)
	s.Require().NoError(err)
	latest := builtInManifest(s.T(), "salesforce")
	stored := map[string]string{"environment": "production", "my_domain": "acme.my.salesforce.com"}
	_, err = revision4.Resolve(oauth2code.Name, stored, nil)
	s.Require().NoError(err, "revision 4 took the value")

	resolved, err := latest.ResolveStored(oauth2code.Name, stored, nil)

	s.Require().NoError(err)
	s.Equal(map[string]string{"environment": "production", "server": "sobject-reads"}, resolved.Inputs)
	s.Equal("https://api.salesforce.com/platform/mcp/v1/platform/sobject-reads", resolved.Endpoints["mcp"])
	s.False(revision4.ReadsAsSchemeConnection(oauth2code.Name, latest))
}

// The fake's token response is RFC 6749's and carries no identity URL, and no personality
// adds one, so this consent ends where the manifest says it must: no account, no connection.
func (s *ConsentSuite) TestSalesforceRefusesATokenResponseWithoutAnIdentityURL() {
	srv := fakeprovider.New(s.T())
	resolved := s.atFake(srv, s.resolve("salesforce", nil))
	scheme := s.scheme(srv, s.preregistered(srv, core.ClientCustomer))

	out := s.begin(scheme, resolved)
	s.Equal(0, srv.Hits(fakeprovider.PathProtectedResource), "the endpoints are pinned, so nothing is discovered")
	query := s.query(out.AuthorizeURL)
	s.True(strings.HasPrefix(out.AuthorizeURL, srv.URL+fakeprovider.PathAuthorize+"?"))
	s.Equal(srv.ClientID, query.Get("client_id"))
	s.Equal("mcp_api refresh_token", query.Get("scope"))
	s.Equal(srv.URL+fakeprovider.PathMCP, query.Get("resource"))

	_, _, err := s.complete(srv, scheme, resolved, out)
	s.ErrorContains(err, "capture identity_url: token_response has no $.id")
	s.Equal(1, srv.Hits(fakeprovider.PathToken), "the code was exchanged; the response was refused")
}

// The five Google servers take one web client from the customer's Cloud project, at the
// issuer each pins, and ask for offline access so a refresh token comes back.
func (s *ConsentSuite) TestEachGoogleServerConnectsWithTheSharedClientAtThePinnedIssuer() {
	scopes := map[string]string{
		"bigquery":        "https://www.googleapis.com/auth/bigquery",
		"google_calendar": "https://www.googleapis.com/auth/calendar.readonly",
		"google_drive":    "https://www.googleapis.com/auth/drive.readonly https://www.googleapis.com/auth/drive.file",
		"google_docs":     "https://www.googleapis.com/auth/documents",
		"gmail":           "https://www.googleapis.com/auth/gmail.readonly https://www.googleapis.com/auth/gmail.compose",
	}
	servers := map[string]string{
		"bigquery":        "https://bigquery.googleapis.com/mcp",
		"google_calendar": "https://calendarmcp.googleapis.com/mcp/v1",
		"google_drive":    "https://drivemcp.googleapis.com/mcp/v1",
		"google_docs":     "https://docsmcp.googleapis.com/mcp/v1",
		"gmail":           "https://gmailmcp.googleapis.com/mcp/v1",
	}
	for id, scope := range scopes {
		s.Run(id, func() {
			manifest := s.resolve(id, nil)
			s.Equal(servers[id], manifest.Endpoints["mcp"])
			s.Equal(manifest.Endpoints["mcp"], manifest.Endpoints["resource"], "the resource is the MCP URL")
			srv := fakeprovider.New(s.T())
			resolved := s.atFake(srv, manifest)
			wire := &tokenWire{next: srv.Client().Transport}
			scheme := s.schemeOver(&http.Client{Transport: wire}, s.preregistered(srv, core.ClientCustomer))

			out := s.begin(scheme, resolved)
			s.Equal(0, srv.Hits(fakeprovider.PathProtectedResource), "the issuer is pinned, so the MCP endpoint's metadata is not read")
			s.Equal(0, srv.Hits(fakeprovider.PathRegister))
			query := s.query(out.AuthorizeURL)
			s.True(strings.HasPrefix(out.AuthorizeURL, srv.URL+fakeprovider.PathAuthorize+"?"), "the authorize endpoint from the issuer's metadata")
			s.Equal(srv.ClientID, query.Get("client_id"))
			s.Equal(scope, query.Get("scope"))
			s.Equal("offline", query.Get("access_type"))
			s.Equal("consent", query.Get("prompt"))
			s.Equal(srv.URL+fakeprovider.PathMCP, query.Get("resource"), "the pinned resource")
			s.Equal([]core.ClientRegistrationMethod{core.ClientCustomer}, resolved.Client.Registration, "the customer's own client only")

			stored, account, err := s.complete(srv, scheme, resolved, out)
			s.Require().NoError(err)
			s.Equal(http.StatusOK, s.call(srv, s.accessToken(stored)))
			s.Empty(account.AccountID, "no identity")
			s.Require().Len(wire.sent, 1, "one code exchange")
			s.Empty(wire.sent[0].authorization, "client_secret_post, as the plugin sent it")
			s.Equal(srv.ClientSecret, wire.sent[0].form.Get("client_secret"))
		})
	}
}

// The operator's Google client is an Internal app, which takes only Stream's own accounts, so
// a consent on a Google server without the app's own client is refused rather than sent there.
func (s *ConsentSuite) TestNoGoogleServerTakesTheOperatorsClient() {
	for _, id := range []string{"bigquery", "google_calendar", "google_drive", "google_docs", "gmail"} {
		s.Run(id, func() {
			srv := fakeprovider.New(s.T())
			resolved := s.atFake(srv, s.resolve(id, nil))

			_, err := s.scheme(srv, s.preregistered(srv, core.ClientOperator)).Begin(s.ctx,
				core.BeginInput{Ref: s.ref, Manifest: resolved, RedirectURI: fakeprovider.RedirectURI})

			s.ErrorIs(err, oauth2code.ErrNoClient)
			s.Zero(srv.Hits(fakeprovider.PathAuthorize))
		})
	}
}

func (s *ConsentSuite) TestSentryRegistersAClientThroughTheMCPEndpointsMetadata() {
	srv := fakeprovider.New(s.T())
	resolved := s.atFake(srv, s.resolve("sentry", nil))
	scheme := s.scheme(srv, s.preregistered(srv, core.ClientCustomer))

	out := s.begin(scheme, resolved)
	s.Equal(1, srv.Hits(fakeprovider.PathProtectedResource))
	s.Equal(1, srv.Hits(fakeprovider.PathRegister), "registered, though a customer client exists: the manifest takes dcr only")
	query := s.query(out.AuthorizeURL)
	s.NotEqual(srv.ClientID, query.Get("client_id"))
	s.NotContains(query, "scope", "the plugin asked for none")
	s.Equal(srv.URL+fakeprovider.PathMCP, query.Get("resource"))

	stored, _, err := s.complete(srv, scheme, resolved, out)
	s.Require().NoError(err)
	s.Equal(http.StatusOK, s.call(srv, s.accessToken(stored)))
}

// Notion's server challenges with scope="default" (notion.yaml, [401]), so the consent asks
// for it, and registers a client of its own through the MCP endpoint's metadata.
func (s *ConsentSuite) TestNotionRegistersAClientThroughTheMCPEndpointsMetadataAndAsksForDefault() {
	srv := fakeprovider.New(s.T())
	resolved := s.atFake(srv, s.resolve("notion", nil))
	scheme := s.scheme(srv, s.preregistered(srv, core.ClientCustomer))

	out := s.begin(scheme, resolved)
	s.Equal(1, srv.Hits(fakeprovider.PathProtectedResource))
	s.Equal(1, srv.Hits(fakeprovider.PathRegister), "registered, though a customer client exists: the manifest takes dcr only")
	query := s.query(out.AuthorizeURL)
	s.NotEqual(srv.ClientID, query.Get("client_id"))
	s.Equal("default", query.Get("scope"))
	s.Equal(srv.URL+fakeprovider.PathMCP, query.Get("resource"))

	stored, account, err := s.complete(srv, scheme, resolved, out)
	s.Require().NoError(err)
	s.Equal(http.StatusOK, s.call(srv, s.accessToken(stored)))
	s.Equal([]string{"default"}, account.Scopes)
	s.Empty(account.AccountID, "no identity")
}

// Notion rotates the refresh token on every refresh, an access token lasts about eight hours
// when the response has no expires_in, and a refresh token dies after 30 days of inactivity
// (notion.yaml, [client]). The API reads the last two as the fallback expiry and refresh_expires_at.
func (s *ConsentSuite) TestNotionRefreshPolicyRotatesWithEightHourAccessAndThirtyDayRefreshLifetimes() {
	refresh := s.resolve("notion", nil).Refresh
	s.Require().NotNil(refresh.Rotating)
	s.True(*refresh.Rotating)
	s.Equal(core.Duration(8*time.Hour), refresh.AccessTTL)
	s.Equal(core.Duration(720*time.Hour), refresh.RefreshTTL)
}

// Metabase's server is the instance the connection names, so its endpoints are discovered
// from that host's metadata and a client is registered there (metabase.yaml, [mcp]), asking
// for the read and query scopes only.
func (s *ConsentSuite) TestMetabaseRegistersAClientAtTheInstanceAndAsksToReadAndRunQueries() {
	instance := s.resolve("metabase", map[string]string{"host": "metabase.example.com"})
	s.Equal(map[string]string{"mcp": "https://metabase.example.com/api/metabase-mcp"}, instance.Endpoints, "no pinned issuer or resource: both come from the instance")
	srv := fakeprovider.New(s.T())
	resolved := s.atFake(srv, instance)
	scheme := s.scheme(srv, s.preregistered(srv, core.ClientCustomer))

	out := s.begin(scheme, resolved)
	s.Equal(1, srv.Hits(fakeprovider.PathProtectedResource))
	s.Equal(1, srv.Hits(fakeprovider.PathRegister), "registered, though a customer client exists: the manifest takes dcr only")
	query := s.query(out.AuthorizeURL)
	s.True(strings.HasPrefix(out.AuthorizeURL, srv.URL+fakeprovider.PathAuthorize+"?"), "the authorize endpoint from the instance's metadata")
	s.NotEqual(srv.ClientID, query.Get("client_id"))
	s.Equal("agent:content:read agent:query:run", query.Get("scope"))
	s.Equal(srv.URL+fakeprovider.PathMCP, query.Get("resource"), "the resource from the protected resource metadata")

	stored, account, err := s.complete(srv, scheme, resolved, out)
	s.Require().NoError(err)
	s.Equal(http.StatusOK, s.call(srv, s.accessToken(stored)))
	s.Equal([]string{"agent:content:read", "agent:query:run"}, account.Scopes)
	s.Empty(account.AccountID, "no identity")
}

// The host goes into every Metabase endpoint, so only a host name is taken: no IP address,
// port, path or userinfo.
func (s *ConsentSuite) TestMetabaseTakesAHostNameOnly() {
	raw, err := fs.ReadFile(providers.FS, "metabase.yaml")
	s.Require().NoError(err)
	manifest, err := core.ParseManifest(raw)
	s.Require().NoError(err)
	for _, host := range []string{"metabase.example.com", "stats.metabase.com", "bi.acme-corp.co.uk"} {
		_, err := manifest.Resolve(oauth2code.Name, map[string]string{"host": host}, nil)
		s.NoError(err, host)
	}
	for _, host := range []string{"127.0.0.1", "10.0.0.1", "169.254.169.254", "[::1]", "::1", "localhost", "metabase.example.com:3000", "metabase.example.com/x", "user@metabase.example.com", "metabase.example.com.", "Metabase.Example.com", "-metabase.example.com", ""} {
		_, err := manifest.Resolve(oauth2code.Name, map[string]string{"host": host}, nil)
		s.Error(err, host)
	}
}

// A host name can still resolve to a private address (metadata.google.internal, an intranet
// name), which no pattern can see. The router's own client, egress.NewClient, is the guard:
// the consent's first request, the protected resource metadata, is refused before it dials,
// as for mcp_servers (AI-1307). Only the "non-public address" error proves the guard: with it
// off, the dial still fails (the fake's certificate is unknown), so no hit count tells them apart.
func (s *ConsentSuite) TestMetabaseAtANonPublicAddressIsRefusedBeforeAnyRequest() {
	srv := fakeprovider.New(s.T())
	listening, err := url.Parse(srv.URL)
	s.Require().NoError(err)
	scheme, err := oauth2code.New(oauth2code.Config{HTTP: egress.NewClient(5*time.Second, nil)})
	s.Require().NoError(err)
	for _, host := range []string{"127.0.0.1", "10.0.0.1", "localhost"} {
		s.Run(host, func() {
			resolved := s.resolve("metabase", map[string]string{"host": "metabase.example.com"})
			resolved.Endpoints["mcp"] = "https://" + net.JoinHostPort(host, listening.Port()) + fakeprovider.PathMCP

			_, err := scheme.Begin(s.ctx, core.BeginInput{Ref: s.ref, Manifest: resolved, RedirectURI: fakeprovider.RedirectURI})
			s.Require().Error(err)
			s.Contains(err.Error(), "non-public address")
		})
	}
}

func (s *ConsentSuite) TestHubSpotConnectsWithTheCustomersClientAndRegistersNone() {
	srv := fakeprovider.New(s.T())
	resolved := s.atFake(srv, s.resolve("hubspot", nil))
	scheme := s.scheme(srv, s.preregistered(srv, core.ClientCustomer))

	out := s.begin(scheme, resolved)
	s.Equal(1, srv.Hits(fakeprovider.PathProtectedResource))
	s.Equal(0, srv.Hits(fakeprovider.PathRegister))
	query := s.query(out.AuthorizeURL)
	s.Equal(srv.ClientID, query.Get("client_id"))
	s.NotContains(query, "scope")
	s.Equal(srv.URL+fakeprovider.PathMCP, query.Get("resource"))

	stored, _, err := s.complete(srv, scheme, resolved, out)
	s.Require().NoError(err)
	s.Equal(http.StatusOK, s.call(srv, s.accessToken(stored)))
}

func (s *ConsentSuite) TestHubSpotWithoutAPreregisteredClientIsRefusedRatherThanRegistered() {
	srv := fakeprovider.New(s.T())
	resolved := s.atFake(srv, s.resolve("hubspot", nil))

	_, err := s.scheme(srv, nil).Begin(s.ctx, core.BeginInput{Ref: s.ref, Manifest: resolved, RedirectURI: fakeprovider.RedirectURI})
	s.ErrorIs(err, oauth2code.ErrNoClient)
	s.Equal(0, srv.Hits(fakeprovider.PathRegister))
}

// linear_app is Linear's own OAuth with the customer's app (AI-1351): its endpoints are
// pinned, so nothing is discovered or registered, its scopes are comma-separated, and its
// secret goes in the token request body (linear_app.yaml, [oauth]).
func (s *ConsentSuite) TestLinearAppConnectsWithTheCustomersClientAtItsPinnedEndpoints() {
	srv := fakeprovider.New(s.T())
	manifest := s.resolve("linear_app", nil)
	s.Equal("https://linear.app/oauth/authorize", manifest.Endpoints["authorize"])
	s.Equal("https://api.linear.app/oauth/token", manifest.Endpoints["token"])
	s.Equal("https://api.linear.app", manifest.Endpoints["api_base"])
	s.Equal("https://mcp.linear.app/mcp", manifest.Endpoints["mcp"])
	s.Equal("https://api.linear.app/oauth/revoke", manifest.Endpoints["revoke"], "a disconnect revokes the token at Linear")
	s.Require().Len(manifest.ToolSources, 1, "the MCP tools")
	// Its read_only_tools are linear.yaml's (TestToolsetSuite/TestLinearAppListsTheReadOnlyToolsLinearDoes).
	source := manifest.ToolSources[0]
	source.ReadOnlyTools = nil
	s.Equal(core.SourceRule{Kind: "mcp", Endpoint: "mcp"}, source, "the MCP tools")
	s.Equal(core.RateLimitPerUser, manifest.RateLimit.Per)
	raw, err := fs.ReadFile(providers.FS, "linear_app.yaml")
	s.Require().NoError(err)
	parsed, err := core.ParseManifest(raw)
	s.Require().NoError(err)
	s.Equal([]string{oauth2code.Name}, parsed.Schemes, "no bearer: a pasted key cannot serve both endpoints")
	resolved := s.atFake(srv, manifest)
	wire := &tokenWire{next: srv.Client().Transport}
	scheme := s.schemeOver(&http.Client{Transport: wire}, s.preregistered(srv, core.ClientCustomer))

	out := s.begin(scheme, resolved)
	s.Equal(0, srv.Hits(fakeprovider.PathProtectedResource), "the endpoints are pinned")
	s.Equal(0, srv.Hits(fakeprovider.PathRegister))
	query := s.query(out.AuthorizeURL)
	s.True(strings.HasPrefix(out.AuthorizeURL, srv.URL+fakeprovider.PathAuthorize+"?"))
	s.Equal(srv.ClientID, query.Get("client_id"))
	s.Equal("read,write", query.Get("scope"))
	s.Equal("S256", query.Get("code_challenge_method"))
	s.NotContains(query, "resource")

	stored, account, err := s.complete(srv, scheme, resolved, out)
	s.Require().NoError(err)
	s.Equal(http.StatusOK, s.call(srv, s.accessToken(stored)))
	s.Empty(account.AccountID, "no identity")
	s.Require().Len(wire.sent, 1, "one code exchange")
	s.Empty(wire.sent[0].authorization, "no HTTP Basic credentials")
	s.Equal(srv.ClientSecret, wire.sent[0].form.Get("client_secret"))

	s.Require().NoError(scheme.Revoke(s.ctx, stored, resolved))
	s.Equal(1, srv.Hits(fakeprovider.PathRevoke), "the stored grant is revoked at the pinned revoke endpoint")
}

func (s *ConsentSuite) TestLinearAppWithoutTheCustomersClientIsRefusedRatherThanRegistered() {
	srv := fakeprovider.New(s.T())
	resolved := s.atFake(srv, s.resolve("linear_app", nil))

	_, err := s.scheme(srv, nil).Begin(s.ctx, core.BeginInput{Ref: s.ref, Manifest: resolved, RedirectURI: fakeprovider.RedirectURI})
	s.ErrorIs(err, oauth2code.ErrNoClient)
	s.Equal(0, srv.Hits(fakeprovider.PathRegister))
}

// Linear's access token lasts 24 hours, each refresh rotates the refresh token, and a consumed
// one still works for 30 minutes (linear_app.yaml, [oauth]).
func (s *ConsentSuite) TestLinearAppRefreshPolicyRotatesWithAThirtyMinuteGraceAndADayLongAccessToken() {
	refresh := s.resolve("linear_app", nil).Refresh
	s.Require().NotNil(refresh.Rotating)
	s.True(*refresh.Rotating)
	s.Equal(core.Duration(30*time.Minute), refresh.Grace)
	s.Equal(core.Duration(24*time.Hour), refresh.AccessTTL)
}

// The internal connector uses the client that a staff member registered for the app. Its issuer is
// pinned, so no metadata is read and no client is registered. The secret goes as HTTP Basic, and
// openid asks for an id_token, whose sub is the account.
func (s *ConsentSuite) TestAnInternalConnectorConnectsWithTheAppsClientAtItsPinnedIssuer() {
	srv := fakeprovider.New(s.T(), fakeprovider.OpenID)
	resolved := s.atFake(srv, s.resolveIn(internaltest.FS, internaltest.ID, nil))
	wire := &tokenWire{next: srv.Client().Transport}
	scheme := s.schemeOver(&http.Client{Transport: wire}, s.preregistered(srv, core.ClientCustomer))

	out := s.begin(scheme, resolved)
	s.Equal(0, srv.Hits(fakeprovider.PathProtectedResource), "the issuer is pinned")
	s.Equal(0, srv.Hits(fakeprovider.PathRegister))
	query := s.query(out.AuthorizeURL)
	s.True(strings.HasPrefix(out.AuthorizeURL, srv.URL+fakeprovider.PathAuthorize+"?"))
	s.Equal(srv.ClientID, query.Get("client_id"))
	s.Equal("mcp openid", query.Get("scope"))
	s.Equal("S256", query.Get("code_challenge_method"))
	s.Equal(srv.URL+fakeprovider.PathMCP, query.Get("resource"), "the pinned resource")

	stored, account, err := s.complete(srv, scheme, resolved, out)
	s.Require().NoError(err)
	s.Equal(http.StatusOK, s.call(srv, s.accessToken(stored)))
	s.Equal(srv.UserID, account.AccountID, "the id_token's sub")
	s.Equal(map[string]string{"sub": srv.UserID, "email": srv.Email()}, account.Metadata)
	s.Require().Len(wire.sent, 1, "one code exchange")
	basic := http.Request{Header: http.Header{"Authorization": {wire.sent[0].authorization}}}
	id, secret, ok := basic.BasicAuth()
	s.Require().True(ok, "HTTP Basic credentials")
	s.Equal(url.QueryEscape(srv.ClientID), id)
	s.Equal(url.QueryEscape(srv.ClientSecret), secret)
	s.Empty(wire.sent[0].form.Get("client_secret"), "no secret in the body")

	s.Require().NoError(scheme.Revoke(s.ctx, stored, resolved))
	s.Equal(1, srv.Hits(fakeprovider.PathRevoke), "the stored grant is revoked at the pinned revoke endpoint")
}

// Only the app's own client: the operator's is never taken, and none is registered.
func (s *ConsentSuite) TestAnInternalConnectorWithoutTheAppsClientIsRefusedRatherThanRegistered() {
	srv := fakeprovider.New(s.T())
	resolved := s.atFake(srv, s.resolveIn(internaltest.FS, internaltest.ID, nil))

	_, err := s.scheme(srv, s.preregistered(srv, core.ClientOperator)).Begin(s.ctx,
		core.BeginInput{Ref: s.ref, Manifest: resolved, RedirectURI: fakeprovider.RedirectURI})
	s.ErrorIs(err, oauth2code.ErrNoClient)
	s.Equal(0, srv.Hits(fakeprovider.PathRegister))
}

// Only slack revokes its grant when a connection is deleted. Other manifests must opt in with revoke_on_delete.
func (s *ConsentSuite) TestOnlySlackRevokesItsGrantWhenAConnectionIsDeleted() {
	files, err := fs.Glob(providers.FS, "*.yaml")
	s.Require().NoError(err)
	var revoking []string
	for _, file := range files {
		raw, err := fs.ReadFile(providers.FS, file)
		s.Require().NoError(err)
		manifest, err := core.ParseManifest(raw)
		s.Require().NoError(err)
		if manifest.RevokeOnDelete {
			revoking = append(revoking, manifest.ID)
		}
	}
	s.Equal([]string{"slack"}, revoking)
}

// The storefront answers without a credential (shopify.dev Policy and FAQs, opened
// 2026-10-13), so connecting stores nothing and sends the browser nowhere.
func (s *ConsentSuite) TestShopifyNeedsNoLogin() {
	raw, err := fs.ReadFile(providers.FS, "shopify.yaml")
	s.Require().NoError(err)
	manifest, err := core.ParseManifest(raw)
	s.Require().NoError(err)
	s.Equal([]string{none.Name}, manifest.Schemes)
	s.Empty(manifest.Client.Registration)
	s.Equal("A shop's policies and FAQs.", manifest.Description)
	s.Equal("asked for an OAuth login; the storefront MCP at /api/mcp needs none", manifest.Broken()[1])
	resolved, err := manifest.Resolve(none.Name, map[string]string{"shop": "mystore.myshopify.com"}, nil)
	s.Require().NoError(err)
	s.Equal("https://mystore.myshopify.com/api/mcp", resolved.Endpoints["mcp"])

	out, err := none.New().Begin(s.ctx, core.BeginInput{Ref: s.ref, Manifest: resolved})
	s.Require().NoError(err)
	s.True(out.Done)
	s.Empty(out.AuthorizeURL)
}

// The shop is put into the MCP endpoint's host, so only a myshopify.com host is taken.
func (s *ConsentSuite) TestShopifyRefusesAShopOutsideMyshopify() {
	raw, err := fs.ReadFile(providers.FS, "shopify.yaml")
	s.Require().NoError(err)
	manifest, err := core.ParseManifest(raw)
	s.Require().NoError(err)
	for _, shop := range []string{"evil.example", "mystore.myshopify.com.evil.example", "127.0.0.1", "mystore.myshopify.com/x"} {
		_, err := manifest.Resolve(none.Name, map[string]string{"shop": shop}, nil)
		s.Error(err, shop)
	}
}

// resolve is the built-in manifest id resolved for oauth2_code with inputs.
func (s *ConsentSuite) resolve(id string, inputs map[string]string) core.ResolvedManifest {
	return s.resolveIn(providers.FS, id, inputs)
}

// resolveIn is the manifest id in fsys resolved for oauth2_code with inputs.
func (s *ConsentSuite) resolveIn(fsys fs.FS, id string, inputs map[string]string) core.ResolvedManifest {
	raw, err := fs.ReadFile(fsys, id+".yaml")
	s.Require().NoError(err)
	manifest, err := core.ParseManifest(raw)
	s.Require().NoError(err)
	resolved, err := manifest.Resolve(oauth2code.Name, inputs, nil)
	s.Require().NoError(err)
	return resolved
}

// atFake points every endpoint role the resolved manifest has at the fake's endpoint for that role,
// and adds none, so what is pinned and what is discovered stays as the manifest wrote it.
func (s *ConsentSuite) atFake(srv *fakeprovider.Server, m core.ResolvedManifest) core.ResolvedManifest {
	fake := map[string]string{
		"issuer":    srv.URL,
		"authorize": srv.URL + fakeprovider.PathAuthorize,
		"token":     srv.URL + fakeprovider.PathToken,
		"revoke":    srv.URL + fakeprovider.PathRevoke,
		"mcp":       srv.URL + fakeprovider.PathMCP,
		"resource":  srv.URL + fakeprovider.PathMCP,
		// No consent calls api_base: only the connection proxy's direct calls go there.
		"api_base": srv.URL,
	}
	endpoints := map[string]string{}
	for role := range m.Endpoints {
		endpoint, ok := fake[role]
		s.Require().True(ok, "the fake has no %s endpoint", role)
		endpoints[role] = endpoint
	}
	m.Endpoints = endpoints
	return m
}

// preregistered answers the fake's preregistered client for source, and no client for any
// other source.
func (s *ConsentSuite) preregistered(srv *fakeprovider.Server, source core.ClientRegistrationMethod) oauth2code.ClientLookup {
	return s.answering(source, oauth2code.Client{ID: srv.ClientID, Secret: srv.ClientSecret})
}

// answering answers client for source, and no client for any other source.
func (s *ConsentSuite) answering(source core.ClientRegistrationMethod, client oauth2code.Client) oauth2code.ClientLookup {
	return func(_ context.Context, _ core.ConnectionRef, _ core.ResolvedManifest, asked core.ClientRegistrationMethod) (oauth2code.Client, bool, error) {
		if asked != source {
			return oauth2code.Client{}, false, nil
		}
		return client, true, nil
	}
}

// schemeWithMetadataURL is the scheme of a router whose client metadata document is at metadataURL.
func (s *ConsentSuite) schemeWithMetadataURL(srv *fakeprovider.Server, metadataURL string) *oauth2code.Scheme {
	scheme, err := oauth2code.New(oauth2code.Config{HTTP: srv.Client(), PublicEndpoint: loopbackOrPublic, ClientMetadataURL: metadataURL})
	s.Require().NoError(err)
	return scheme
}

func (s *ConsentSuite) scheme(srv *fakeprovider.Server, clients oauth2code.ClientLookup) *oauth2code.Scheme {
	return s.schemeOver(srv.Client(), clients)
}

// schemeOver is the scheme sending every request through client.
func (s *ConsentSuite) schemeOver(client *http.Client, clients oauth2code.ClientLookup) *oauth2code.Scheme {
	scheme, err := oauth2code.New(oauth2code.Config{HTTP: client, Clients: clients, PublicEndpoint: loopbackOrPublic})
	s.Require().NoError(err)
	return scheme
}

func (s *ConsentSuite) begin(scheme *oauth2code.Scheme, m core.ResolvedManifest) core.BeginOutput {
	out, err := scheme.Begin(s.ctx, core.BeginInput{Ref: s.ref, Manifest: m, RedirectURI: fakeprovider.RedirectURI})
	s.Require().NoError(err)
	return out
}

// complete plays the browser through the fake's consent and hands the callback to Complete.
func (s *ConsentSuite) complete(srv *fakeprovider.Server, scheme *oauth2code.Scheme, m core.ResolvedManifest, out core.BeginOutput) (core.StoredCredentials, core.AccountInfo, error) {
	callback, err := srv.Consent(out.AuthorizeURL)
	s.Require().NoError(err)
	s.Require().Empty(callback.Query().Get("error"), "the fake refused the authorize request")
	return scheme.Complete(s.ctx, core.CompleteInput{Ref: s.ref, Manifest: m, State: out.State, Query: callback.Query()})
}

// accessToken reads the access token out of the stored credentials, the only way to show it works
// until oauth2_code's Wrap (AI-836) carries it.
func (s *ConsentSuite) accessToken(m core.StoredCredentials) string {
	var payload struct {
		AccessToken string `json:"access_token"`
	}
	s.Require().NoError(json.Unmarshal(m.Payload, &payload))
	s.Require().NotEmpty(payload.AccessToken)
	return payload.AccessToken
}

// call is a tools/call to the fake's MCP endpoint with token; its status says whether the
// token is good.
func (s *ConsentSuite) call(srv *fakeprovider.Server, token string) int {
	request, err := http.NewRequest(http.MethodPost, srv.URL+fakeprovider.PathMCP,
		strings.NewReader(`{"jsonrpc":"2.0","id":1,"method":"tools/call","params":{"name":"echo","arguments":{"text":"hi"}}}`))
	s.Require().NoError(err)
	request.Header.Set("Authorization", "Bearer "+token)
	response, err := srv.Client().Do(request)
	s.Require().NoError(err)
	_, _ = io.Copy(io.Discard, response.Body)
	s.Require().NoError(response.Body.Close())
	return response.StatusCode
}

func (s *ConsentSuite) query(raw string) url.Values {
	u, err := url.Parse(raw)
	s.Require().NoError(err)
	return u.Query()
}

// loopbackOrPublic is egress's endpoint check with one hole: a loopback IP literal, where
// the fake listens. Everything else is refused as in the router.
func loopbackOrPublic(ctx context.Context, raw string) error {
	if u, err := url.Parse(raw); err == nil {
		if ip, err := netip.ParseAddr(u.Hostname()); err == nil && ip.IsLoopback() && u.User == nil {
			return nil
		}
	}
	return egress.ValidatePublicHTTPSURL(ctx, raw)
}

// tokenWire passes every request on to next and keeps what each one to the fake's token
// endpoint carried: its Authorization header and its form body.
type tokenWire struct {
	next http.RoundTripper
	mu   sync.Mutex
	sent []tokenRequest
}

type tokenRequest struct {
	authorization string
	form          url.Values
}

func (w *tokenWire) RoundTrip(r *http.Request) (*http.Response, error) {
	if r.URL.Path != fakeprovider.PathToken || r.Body == nil {
		return w.next.RoundTrip(r)
	}
	raw, err := io.ReadAll(r.Body)
	if err != nil {
		return nil, err
	}
	if err := r.Body.Close(); err != nil {
		return nil, err
	}
	form, err := url.ParseQuery(string(raw))
	if err != nil {
		return nil, err
	}
	w.mu.Lock()
	w.sent = append(w.sent, tokenRequest{authorization: r.Header.Get("Authorization"), form: form})
	w.mu.Unlock()
	forwarded := r.Clone(r.Context())
	forwarded.Body = io.NopCloser(bytes.NewReader(raw))
	return w.next.RoundTrip(forwarded)
}

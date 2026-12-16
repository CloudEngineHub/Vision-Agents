package core

import (
	"encoding/base64"
	"encoding/json"
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/GetStream/Vision-Agents/acceleration/internal/quote"
	"github.com/stretchr/testify/suite"
)

// CustomSuite runs CustomManifest and AsCustom, the two ways a custom connector's manifest is made.
type CustomSuite struct {
	suite.Suite
}

func TestCustomSuite(t *testing.T) {
	suite.Run(t, new(CustomSuite))
}

// mcpCustom is a custom MCP connector with every field a custom one may set, the client's env
// among what it may not.
func mcpCustom() CustomConnector {
	return CustomConnector{ID: "custom_acme", Name: " Acme ", Category: " crm ", Description: " Acme CRM ",
		Endpoint: "https://mcp.acme.example/mcp", Schemes: []string{"oauth2_code", "bearer"}, Scopes: []string{"read", "write"},
		Client: ClientPolicy{Registration: []ClientRegistrationMethod{ClientCustomer}, AuthMethod: AuthClientSecretPost, Env: "IGNORED"}}
}

// httpCustom is a custom http connector with a tool that reads and one that writes.
func httpCustom() CustomConnector {
	writes := forecast()
	writes.Name, writes.Method, writes.Path, writes.ReadOnly = "create_alert", "POST", "/alerts", false
	writes.Parameters = map[string]HTTPParameter{"city": {Type: "string", Required: true}}
	return CustomConnector{ID: "custom_weather", Name: "Weather", BaseURL: "https://api.weather.example/v1",
		Tools: []HTTPTool{forecast(), writes}, Schemes: []string{"api_key"}}
}

func (s *CustomSuite) json(m Manifest) string {
	raw, err := json.Marshal(m)
	s.Require().NoError(err)
	return string(raw)
}

// The JSON an MCP connector is stored as, and what AsCustom gives back for it, are what the base
// (8af123d92) gave: each expected string below is the output of a probe run there.
func (s *CustomSuite) TestAnMCPConnectorIsStoredAsBeforeHTTPConnectors() {
	for name, test := range map[string]struct {
		custom CustomConnector
		stored string
	}{
		"every field": {mcpCustom(), `{"id":"custom_acme","revision":1,"name":"Acme","category":"crm","description":"Acme CRM",` +
			`"endpoints":{"mcp":"https://mcp.acme.example/mcp"},"schemes":["oauth2_code","bearer"],` +
			`"client":{"registration":["customer"],"auth_method":"client_secret_post"},"scopes":{"list":["read","write"]},` +
			`"sources":[{"kind":"mcp","endpoint":"mcp"}]}`},
		"a bearer server": {CustomConnector{ID: "custom_acme", Name: "Acme", Endpoint: "https://mcp.acme.example/mcp", Schemes: []string{"bearer"}},
			`{"id":"custom_acme","revision":1,"name":"Acme","endpoints":{"mcp":"https://mcp.acme.example/mcp"},"schemes":["bearer"],` +
				`"sources":[{"kind":"mcp","endpoint":"mcp"}]}`},
	} {
		m, err := CustomManifest(test.custom)
		s.Require().NoError(err, name)
		s.Equal(test.stored, s.json(m), name)

		m.Revision = 3
		back, err := m.AsCustom("custom_acme")
		s.Require().NoError(err, name)
		s.Equal(m, back, name)
	}
}

// The refusals of an MCP connector are the base's (8af123d92), each from the same probe.
func (s *CustomSuite) TestAnMCPConnectorIsRefusedAsBeforeHTTPConnectors() {
	for name, test := range map[string]struct {
		change  func(c *CustomConnector)
		refusal string
	}{
		"client credentials": {func(c *CustomConnector) { c.Schemes = []string{"oauth2_client_credentials"} },
			`schemes must not contain "oauth2_client_credentials" for a custom connector`},
		"an operator client": {func(c *CustomConnector) { c.Client.Registration = []ClientRegistrationMethod{ClientOperator} },
			`client.registration must not contain "operator" for a custom connector`},
		"oauth2_code without a registration": {func(c *CustomConnector) { c.Client = ClientPolicy{} },
			`client.registration must not be empty if schemes contains "oauth2_code": set "customer", "cimd" or "dcr"`},
		"a plain http server": {func(c *CustomConnector) { c.Endpoint = "http://mcp.acme.example/mcp" },
			"endpoint must start with https:// or a {name} placeholder"},
		"no endpoint": {func(c *CustomConnector) { c.Endpoint = "" },
			"endpoint must start with https:// or a {name} placeholder"},
	} {
		custom := mcpCustom()
		test.change(&custom)
		_, err := CustomManifest(custom)
		s.EqualError(err, test.refusal, name)
	}
}

func (s *CustomSuite) TestAnHTTPConnectorIsStoredAsOneHTTPSourceAtItsBaseURL() {
	m, err := CustomManifest(httpCustom())

	s.Require().NoError(err)
	s.JSONEq(`{"id":"custom_weather","revision":1,"name":"Weather","endpoints":{"http":"https://api.weather.example/v1"},
		"schemes":["api_key"],"sources":[{"kind":"http","endpoint":"http","http_tools":[
		  {"name":"get_forecast","description":"The forecast for a city.","method":"GET","path":"/forecast/{city}","read_only":true,
		   "parameters":{"city":{"type":"string","description":"The city.","required":true},"days":{"type":"integer"}}},
		  {"name":"create_alert","description":"The forecast for a city.","method":"POST","path":"/alerts",
		   "parameters":{"city":{"type":"string","required":true}}}]}]}`, s.json(m))
	s.False(m.SendsOutTool("get_forecast"))
	s.True(m.SendsOutTool("create_alert"))
}

func (s *CustomSuite) TestAnHTTPConnectorReadsBackAsItself() {
	m, err := CustomManifest(httpCustom())
	s.Require().NoError(err)
	m.Revision = 2

	back, err := m.AsCustom("custom_weather")

	s.Require().NoError(err)
	s.Equal(m, back)
}

// A tool with no parameters reads back with none, not with an empty list of them.
func (s *CustomSuite) TestAnHTTPToolWithoutParametersReadsBackAsItself() {
	custom := httpCustom()
	custom.Tools[1].Parameters = nil
	m, err := CustomManifest(custom)
	s.Require().NoError(err)

	back, err := m.AsCustom("custom_weather")

	s.Require().NoError(err)
	s.Equal(m, back)
}

// An imported http tool keeps only the fields the API takes. accepted and flags, which only a
// built-in may have, are dropped from every tool, and the manifest given is left as it was.
func (s *CustomSuite) TestAnImportedHTTPToolKeepsOnlyTheFieldsTheAPITakes() {
	want, err := CustomManifest(httpCustom())
	s.Require().NoError(err)
	for name, change := range map[string]func(tool *HTTPTool){
		"accepted": func(tool *HTTPTool) { tool.Accepted = map[string]string{"$.ok": "true"} },
		"flags":    func(tool *HTTPTool) { tool.Flags = noPreview() },
	} {
		imported, err := CustomManifest(httpCustom())
		s.Require().NoError(err)
		for i := range imported.ToolSources[0].HTTPTools {
			change(&imported.ToolSources[0].HTTPTools[i])
		}
		given := s.json(imported)

		back, err := imported.AsCustom("custom_weather")

		s.Require().NoError(err, name)
		s.Equal(want, back, name)
		s.Equal(given, s.json(imported), name)
	}
}

// An http connector takes the schemes an MCP one does: oauth2_client_credentials still needs a
// token endpoint it cannot set, and an operator client is still the deployment's own.
func (s *CustomSuite) TestAnHTTPConnectorTakesTheSchemesAnMCPOneTakes() {
	for name, test := range map[string]struct {
		change  func(c *CustomConnector)
		refusal string
	}{
		"api_key": {func(c *CustomConnector) {}, ""},
		"bearer":  {func(c *CustomConnector) { c.Schemes = []string{"bearer"} }, ""},
		"none":    {func(c *CustomConnector) { c.Schemes = []string{"none"} }, ""},
		"oauth2_code": {func(c *CustomConnector) {
			c.Schemes, c.Client.Registration = []string{"oauth2_code"}, []ClientRegistrationMethod{ClientDCR}
		}, `schemes must not contain "oauth2_code" for an http custom connector`},
		"client credentials": {func(c *CustomConnector) { c.Schemes = []string{"oauth2_client_credentials"} },
			`schemes must not contain "oauth2_client_credentials" for a custom connector`},
		"an operator client": {func(c *CustomConnector) { c.Client.Registration = []ClientRegistrationMethod{ClientOperator} },
			`client.registration must not contain "operator"`},
		"oauth2_code without a registration": {func(c *CustomConnector) { c.Schemes = []string{"oauth2_code"} },
			`client.registration must not be empty if schemes contains "oauth2_code"`},
	} {
		custom := httpCustom()
		test.change(&custom)
		_, err := CustomManifest(custom)
		if test.refusal == "" {
			s.NoError(err, name)
		} else {
			s.ErrorContains(err, test.refusal, name)
		}
	}
}

func (s *CustomSuite) TestAnHTTPConnectorOfAnotherShapeIsRefused() {
	for name, test := range map[string]struct {
		change  func(c *CustomConnector)
		refusal string
	}{
		"an MCP endpoint too": {func(c *CustomConnector) { c.Endpoint = "https://mcp.weather.example/mcp" },
			"a custom connector cannot have both an MCP endpoint and an http base_url or tools"},
		"no tool":          {func(c *CustomConnector) { c.Tools = nil }, "an http custom connector must have 1 tool or more"},
		"no base URL":      {func(c *CustomConnector) { c.BaseURL = "" }, "http.base_url must start with https://"},
		"a plain http URL": {func(c *CustomConnector) { c.BaseURL = "http://api.weather.example/v1" }, "http.base_url must start with https://"},
		"a tool that breaks a rule": {func(c *CustomConnector) { c.Tools[1].ReadOnly = true },
			`http.tools[1].read_only must be false if method is "POST"`},
	} {
		custom := httpCustom()
		test.change(&custom)
		_, err := CustomManifest(custom)
		s.ErrorContains(err, test.refusal, name)
	}
}

// Every problem is told, not only the first, each with its field as the request names it.
func (s *CustomSuite) TestEveryProblemOfACustomConnectorIsTold() {
	custom := httpCustom()
	custom.BaseURL = "http://api.weather.example/v1"
	custom.Tools[1].ReadOnly = true

	_, err := CustomManifest(custom)

	s.Require().Error(err)
	s.Contains(err.Error(), "http.base_url must start with https://")
	s.Contains(err.Error(), `http.tools[1].read_only must be false if method is "POST"`)
}

// AsCustom keeps an http manifest only when CustomManifest would have made it: anything else a
// manifest says is refused, as for an MCP one.
func (s *CustomSuite) TestAnHTTPManifestWithMoreThanACustomConnectorSetsIsRefused() {
	for name, change := range map[string]func(m *Manifest){
		"a source header": func(m *Manifest) { m.ToolSources[0].Headers = map[string]string{"X-Api-Version": "2"} },
		"needs_scopes": func(m *Manifest) {
			m.ToolSources[0].Tools = []ToolRule{{Name: "get_forecast", NeedsScopes: []string{"read"}}}
		},
		"an mcp source too": func(m *Manifest) {
			m.ToolSources = append(m.ToolSources, SourceRule{Kind: SourceKindMCP, Endpoint: SourceKindHTTP})
		},
		"another endpoint": func(m *Manifest) { m.Endpoints["api_base"] = "https://api.weather.example" },
		"a hook":           func(m *Manifest) { m.Hooks = map[string]HookName{HookAfterToken: "weather.check"} },
		"internal":         func(m *Manifest) { m.Internal = true },
		"a capture": func(m *Manifest) {
			m.Capture = []CaptureRule{{Name: "team", From: FromTokenResponse, Path: "$.team.id"}}
		},
	} {
		m, err := CustomManifest(httpCustom())
		s.Require().NoError(err)
		change(&m)

		_, err = m.AsCustom("custom_weather")

		s.ErrorContains(err, "it is not a manifest a custom connector can have", name)
	}
}

// A manifest with both an MCP and an http endpoint is neither connector, whichever source it has.
func (s *CustomSuite) TestAManifestWithBothEndpointsIsRefused() {
	m, err := CustomManifest(httpCustom())
	s.Require().NoError(err)
	m.Endpoints[SourceKindMCP] = "https://mcp.weather.example/mcp"

	_, err = m.AsCustom("custom_weather")

	s.ErrorContains(err, "cannot have both")
}

// CustomConnectorSuite holds CustomManifest to the limits the API's request schema documents,
// each at the limit and one past it. A length is counted in characters, so a name of é, two
// bytes each, is at the limit with as many é as the limit.
type CustomConnectorSuite struct {
	suite.Suite
}

func TestCustomConnectorSuite(t *testing.T) {
	suite.Run(t, new(CustomConnectorSuite))
}

// manifest is CustomManifest's error for a bearer connector custom_acme changed by edit.
func (s *CustomConnectorSuite) manifest(edit func(*CustomConnector)) error {
	connector := CustomConnector{ID: "custom_acme", Name: "Acme", Endpoint: "https://mcp.acme.example/mcp", Schemes: []string{"bearer"}}
	edit(&connector)
	_, err := CustomManifest(connector)
	return err
}

func (s *CustomConnectorSuite) TestAnIDIsCustomThenALetterThenUpTo56More() {
	s.NoError(s.manifest(func(c *CustomConnector) { c.ID = "custom_a" + strings.Repeat("b", 56) }), "64 in all")
	s.NoError(s.manifest(func(c *CustomConnector) { c.ID = "custom_a_9" }))
	for _, id := range []string{"custom_a" + strings.Repeat("b", 57), "custom_9abc", "custom_", "custom_Abc", "custom_a-b", "acme", "xcustom_acme"} {
		s.ErrorContains(s.manifest(func(c *CustomConnector) { c.ID = id }), "is not custom_ then a lowercase letter", id)
	}
}

func (s *CustomConnectorSuite) TestANameIsAtMost120Characters() {
	s.NoError(s.manifest(func(c *CustomConnector) { c.Name = strings.Repeat("é", 120) }))
	s.ErrorContains(s.manifest(func(c *CustomConnector) { c.Name = strings.Repeat("é", 121) }), "name is longer than 120 characters")
}

func (s *CustomConnectorSuite) TestACategoryIsAtMost80Characters() {
	s.NoError(s.manifest(func(c *CustomConnector) { c.Category = strings.Repeat("é", 80) }))
	s.ErrorContains(s.manifest(func(c *CustomConnector) { c.Category = strings.Repeat("é", 81) }), "category is longer than 80 characters")
}

func (s *CustomConnectorSuite) TestADescriptionIsAtMost1000Characters() {
	s.NoError(s.manifest(func(c *CustomConnector) { c.Description = strings.Repeat("é", 1000) }))
	s.ErrorContains(s.manifest(func(c *CustomConnector) { c.Description = strings.Repeat("é", 1001) }),
		"description is longer than 1000 characters")
}

func (s *CustomConnectorSuite) TestAnEndpointIsAtMost2048Characters() {
	base := "https://mcp.acme.example/"
	s.NoError(s.manifest(func(c *CustomConnector) { c.Endpoint = base + strings.Repeat("a", 2048-len(base)) }))
	s.ErrorContains(s.manifest(func(c *CustomConnector) { c.Endpoint = base + strings.Repeat("a", 2049-len(base)) }),
		"endpoint is longer than 2048 characters")
}

func (s *CustomConnectorSuite) TestAConnectorAsksForAtMost100Scopes() {
	scopes := func(n int) []string {
		list := make([]string, n)
		for i := range list {
			list[i] = fmt.Sprintf("scope%d", i)
		}
		return list
	}
	s.NoError(s.manifest(func(c *CustomConnector) { c.Scopes = scopes(100) }))
}

// RFC 6749 section 3.3: scope-token = 1*( %x21 / %x23-5B / %x5D-7E ).
func (s *CustomConnectorSuite) TestAScopeIsAnRFC6749ScopeToken() {
	s.NoError(s.manifest(func(c *CustomConnector) {
		c.Scopes = []string{"!", "#", "[", "]", "~", "repo:read", "https://acme.example/read"}
	}))
	for _, scope := range []string{"", "a b", `a"b`, `a\b`, "é", "a\x00", "a\tb"} {
		s.ErrorContains(s.manifest(func(c *CustomConnector) { c.Scopes = []string{"read", scope} }), "scopes[1] is not an RFC 6749 scope token",
			"%q", scope)
	}
}

func (s *CustomConnectorSuite) TestAScopeListedTwiceIsRefused() {
	s.ErrorContains(s.manifest(func(c *CustomConnector) { c.Scopes = []string{"read", "write", "read"} }), `scopes[2] "read" is listed twice`)
}

// An http connector meets the same limits as an MCP one: CustomManifest checks them before it tells the two apart.
func (s *CustomConnectorSuite) TestAnHTTPConnectorMeetsTheLimitsOfAnMCPOne() {
	for name, test := range map[string]struct {
		edit func(*CustomConnector)
		err  string
	}{
		"an id":                {func(c *CustomConnector) { c.ID = "custom_9weather" }, "is not custom_ then a lowercase letter"},
		"a name":               {func(c *CustomConnector) { c.Name = strings.Repeat("é", 121) }, "name is longer than 120 characters"},
		"a category":           {func(c *CustomConnector) { c.Category = strings.Repeat("é", 81) }, "category is longer than 80 characters"},
		"a description":        {func(c *CustomConnector) { c.Description = strings.Repeat("é", 1001) }, "description is longer than 1000 characters"},
		"a scope with a space": {func(c *CustomConnector) { c.Scopes = []string{"a b"} }, "scopes[0] is not an RFC 6749 scope token"},
		"a scope listed twice": {func(c *CustomConnector) { c.Scopes = []string{"a", "a"} }, "is listed twice"},
	} {
		connector := httpCustom()
		test.edit(&connector)

		_, err := CustomManifest(connector)

		s.ErrorContains(err, test.err, name)
	}

	connector := httpCustom()
	connector.Name, connector.Description = strings.Repeat("é", 120), strings.Repeat("é", 1000)
	_, err := CustomManifest(connector)
	s.NoError(err, "at the limits")
}

// An imported manifest reaches the limits through AsCustom.
func (s *CustomConnectorSuite) TestAManifestPastALimitIsNoCustomOne() {
	manifest, err := CustomManifest(CustomConnector{ID: "custom_acme", Name: "Acme", Endpoint: "https://mcp.acme.example/mcp", Schemes: []string{"bearer"}})
	s.Require().NoError(err)
	_, err = manifest.AsCustom("custom_acme")
	s.Require().NoError(err)

	manifest.Name = strings.Repeat("a", 121)
	_, err = manifest.AsCustom("custom_acme")

	s.ErrorContains(err, "name is longer than 120 characters")
}

func (s *CustomConnectorSuite) TestCheckPublicURLDistinguishesLiteralPrivateIPsFromHostNames() {
	const endpointField, baseURLField = "endpoint", "base_url"
	s.EqualError(CheckPublicURL(s.T().Context(), endpointField, "https://10.0.0.5/mcp"),
		`the host "10.0.0.5" of endpoint is not a public address`)
	s.EqualError(CheckPublicURL(s.T().Context(), baseURLField, "https://[::1]/api"),
		`the host "::1" of base_url is not a public address`)
	s.EqualError(CheckPublicURL(s.T().Context(), endpointField, "https://localhost/mcp"),
		`the host "localhost" of endpoint does not resolve to a public address: check the host name`)
	s.EqualError(CheckPublicURL(s.T().Context(), endpointField, "https://router-probe.invalid/mcp"),
		`the host "router-probe.invalid" of endpoint does not resolve to a public address: check the host name`)
	longSuffix := strings.Repeat("x", quote.Limit+10)
	longHost := longSuffix + ".invalid"
	s.EqualError(CheckPublicURL(s.T().Context(), endpointField, "https://"+longHost+"/mcp"),
		fmt.Sprintf(`the host %q of endpoint does not resolve to a public address: check the host name`, longHost[:quote.Limit]))
	longIP := "fe80::1%" + longSuffix
	s.EqualError(CheckPublicURL(s.T().Context(), baseURLField, "https://[fe80::1%25"+longSuffix+"]/api"),
		fmt.Sprintf(`the host %q of base_url is not a public address`, longIP[:quote.Limit]))
}

// ProtectionsSuite runs the protections a custom connector may set as a built-in manifest does.
type ProtectionsSuite struct {
	suite.Suite
}

func TestProtectionsSuite(t *testing.T) {
	suite.Run(t, new(ProtectionsSuite))
}

// protected is an MCP server over private data, as a team would add its own: it reads who
// consented from the id_token, offers only tools that read, and turns on every protection.
func protected() CustomConnector {
	return CustomConnector{ID: "custom_records", Name: "Records", Endpoint: "https://mcp.records.example/mcp",
		Schemes: []string{"oauth2_code"}, Scopes: []string{"mcp", "openid"},
		Client:    ClientPolicy{Registration: []ClientRegistrationMethod{ClientCustomer}, AuthMethod: AuthClientSecretBasic},
		Sensitive: true, OwnerEmail: true, Identity: []string{"sub"}, ReadOnly: true, RevokeOnDelete: true,
		RefreshTTL: Duration(24 * time.Hour), RateLimitPer: RateLimitPerUser}
}

// Every protection lands where a built-in manifest writes it, with the capture rules the
// identity and owner_email read, and AsCustom reads the manifest back as itself.
func (s *ProtectionsSuite) TestEveryProtectionIsStoredAsABuiltInWritesIt() {
	m, err := CustomManifest(protected())

	s.Require().NoError(err)
	raw, err := json.Marshal(m)
	s.Require().NoError(err)
	s.JSONEq(`{"id":"custom_records","revision":1,"name":"Records","sensitive":true,
		"endpoints":{"mcp":"https://mcp.records.example/mcp"},"schemes":["oauth2_code"],
		"client":{"registration":["customer"],"auth_method":"client_secret_basic"},"scopes":{"list":["mcp","openid"]},
		"identity":["sub"],"capture":[{"name":"sub","from":"id_token","path":"$.sub"},
		  {"name":"email","from":"id_token","path":"$.email"},
		  {"name":"email_verified","from":"id_token","path":"$.email_verified","optional":true}],
		"refresh":{"refresh_ttl":"24h0m0s"},"rate_limit":{"per":"user"},
		"sources":[{"kind":"mcp","endpoint":"mcp","outbound":false}],"owner_email":true,"revoke_on_delete":true}`, string(raw))
	s.False(m.SendsOutTool("lookup"))

	m.Revision = 4
	back, err := m.AsCustom("custom_records")
	s.Require().NoError(err)
	s.Equal(m, back)
}

func (s *ProtectionsSuite) TestReadOnlyToolsAreTheSourcesAndTheOthersMayWrite() {
	custom := protected()
	custom.ReadOnly, custom.ReadOnlyTools = false, []string{"lookup", "search"}

	m, err := CustomManifest(custom)

	s.Require().NoError(err)
	s.Equal([]string{"lookup", "search"}, m.ToolSources[0].ReadOnlyTools)
	s.Nil(m.ToolSources[0].Outbound)
	s.False(m.SendsOutTool("search"))
	s.True(m.SendsOutTool("update"))
	back, err := m.AsCustom("custom_records")
	s.Require().NoError(err)
	s.Equal(m, back)
}

// An identity claim that is also the owner's email is captured once, as the identity needs it.
func (s *ProtectionsSuite) TestAnIdentityClaimTheOwnersEmailReadsIsCapturedOnce() {
	custom := protected()
	custom.Identity = []string{"email", "email_verified"}

	m, err := CustomManifest(custom)

	s.Require().NoError(err)
	s.Equal([]CaptureRule{{Name: "email", From: FromIDToken, Path: "$.email"},
		{Name: "email_verified", From: FromIDToken, Path: "$.email_verified"}}, m.Capture)
}

// The id_token comes only from an oauth2_code consent that asks for openid, so owner_email and
// identity need both. Another scheme beside oauth2_code takes nothing away.
func (s *ProtectionsSuite) TestOwnerEmailAndIdentityNeedOAuth2CodeAndOpenID() {
	for name, test := range map[string]struct {
		change  func(c *CustomConnector)
		refusal string
	}{
		"owner_email without openid": {func(c *CustomConnector) { c.Identity, c.Scopes = nil, []string{"mcp"} },
			"owner_email needs oauth2_code in schemes and openid in scopes, since it reads the email from the id_token"},
		"owner_email without oauth2_code": {func(c *CustomConnector) {
			c.Identity, c.RevokeOnDelete, c.RefreshTTL, c.Schemes = nil, false, 0, []string{"bearer"}
		}, "owner_email needs oauth2_code in schemes and openid in scopes, since it reads the email from the id_token"},
		"identity without openid": {func(c *CustomConnector) { c.OwnerEmail, c.Scopes = false, []string{"mcp"} },
			"identity needs oauth2_code in schemes and openid in scopes, since it reads the claims of the id_token"},
		"identity without oauth2_code": {func(c *CustomConnector) {
			c.OwnerEmail, c.RevokeOnDelete, c.RefreshTTL, c.Schemes = false, false, 0, []string{"bearer"}
		}, "identity needs oauth2_code in schemes and openid in scopes, since it reads the claims of the id_token"},
	} {
		custom := protected()
		test.change(&custom)

		_, err := CustomManifest(custom)

		s.EqualError(err, test.refusal, name)
	}
	custom := protected()
	custom.Schemes = []string{"bearer", "oauth2_code"}
	_, err := CustomManifest(custom)
	s.NoError(err)
}

// An http connector says read_only on each tool, so neither connector-wide flag is for it.
func (s *ProtectionsSuite) TestReadOnlyAndReadOnlyToolsAreOnlyForAnMCPEndpoint() {
	for name, change := range map[string]func(c *CustomConnector){
		CustomFieldReadOnly:      func(c *CustomConnector) { c.ReadOnly = true },
		CustomFieldReadOnlyTools: func(c *CustomConnector) { c.ReadOnlyTools = []string{"get_forecast"} },
	} {
		custom := httpCustom()
		change(&custom)

		_, err := CustomManifest(custom)

		s.EqualError(err, name+" can be sent only with endpoint: for http, set read_only on each tool instead", name)
	}
}

func (s *ProtectionsSuite) TestReadOnlyAndReadOnlyToolsAreNotBothSent() {
	custom := protected()
	custom.ReadOnlyTools = []string{"lookup"}

	_, err := CustomManifest(custom)

	s.EqualError(err, "read_only_tools cannot be sent with read_only, since read_only already says every tool only reads: send one of them")
}

// A bearer token or an API key has no grant to revoke and no refresh token to expire.
func (s *ProtectionsSuite) TestRevokeOnDeleteAndRefreshTTLNeedOAuth2Code() {
	bearer := CustomConnector{ID: "custom_records", Name: "Records", Endpoint: "https://mcp.records.example/mcp", Schemes: []string{"bearer"}}
	revoking, expiring := bearer, bearer
	revoking.RevokeOnDelete = true
	expiring.RefreshTTL = Duration(time.Hour)

	_, revokeErr := CustomManifest(revoking)
	_, expiryErr := CustomManifest(expiring)

	s.EqualError(revokeErr, "revoke_on_delete needs oauth2_code in schemes, since only an OAuth grant can be revoked")
	s.EqualError(expiryErr, "refresh_ttl_seconds needs oauth2_code in schemes, since only an OAuth grant has a refresh token")
}

// ProtectionErrors names every refused field, for the API to answer them all at once.
func (s *ProtectionsSuite) TestEveryRefusedProtectionIsNamed() {
	custom := CustomConnector{BaseURL: "https://api.weather.example", Tools: []HTTPTool{forecast()}, Schemes: []string{"api_key"},
		OwnerEmail: true, Identity: []string{"sub"}, ReadOnly: true, ReadOnlyTools: []string{"get_forecast"},
		RevokeOnDelete: true, RefreshTTL: Duration(time.Hour)}

	var fields []string
	for _, refused := range custom.ProtectionErrors() {
		fields = append(fields, refused.Field)
	}

	s.Equal([]string{CustomFieldOwnerEmail, CustomFieldIdentity, CustomFieldReadOnly, CustomFieldReadOnlyTools,
		CustomFieldReadOnlyTools, CustomFieldRevokeOnDelete, CustomFieldRefreshTTL}, fields)
	s.Empty(protected().ProtectionErrors())
}

// Each list a custom connector takes is refused one item past its limit, naming the list.
func (s *ProtectionsSuite) TestAListOneItemPastItsLimitIsRefused() {
	names := func(prefix string, n int) []string {
		list := make([]string, n)
		for i := range list {
			list[i] = fmt.Sprintf("%s%d", prefix, i)
		}
		return list
	}
	for _, c := range []struct {
		field string
		max   int
		set   func(*CustomConnector, []string)
	}{
		{"scopes", 100, func(c *CustomConnector, items []string) { c.Scopes = append([]string{"openid"}, items[1:]...) }},
		{"identity", 8, func(c *CustomConnector, items []string) { c.Identity = items }},
		{"read_only_tools", 128, func(c *CustomConnector, items []string) { c.ReadOnly, c.ReadOnlyTools = false, items }},
	} {
		custom := protected()
		c.set(&custom, names("a", c.max+1))
		_, err := CustomManifest(custom)
		s.EqualError(err, fmt.Sprintf("%s holds more than %d", c.field, c.max))
	}
}

func (s *ProtectionsSuite) TestAnIdentityHasAtMost8ClaimsEachALowercaseName() {
	at := func(claims ...string) error {
		custom := protected()
		custom.Identity = claims
		_, err := CustomManifest(custom)
		return err
	}
	eight := []string{"a1", "a2", "a3", "a4", "a5", "a6", "a7", "a8"}
	s.NoError(at(eight...))
	s.NoError(at("a" + strings.Repeat("b", 63)))
	for _, claim := range []string{"a" + strings.Repeat("b", 64), "Sub", "9sub", "", "user.id", "user-id"} {
		s.EqualError(at("sub", claim), "identity[1] is not a lowercase letter, then up to 63 lowercase letters, digits or underscores", claim)
	}
}

func (s *ProtectionsSuite) TestReadOnlyToolsAreAtMost128NamesOfAtMost128Characters() {
	at := func(tools []string) error {
		custom := protected()
		custom.ReadOnly, custom.ReadOnlyTools = false, tools
		_, err := CustomManifest(custom)
		return err
	}
	many := make([]string, 128)
	for i := range many {
		many[i] = fmt.Sprintf("tool_%d", i)
	}
	s.NoError(at(many))
	s.NoError(at([]string{strings.Repeat("é", 128)}))
	s.EqualError(at([]string{"lookup", strings.Repeat("é", 129)}), "read_only_tools[1] is longer than 128 characters")
}

// The API takes whole seconds up to ten years, so an imported manifest is held to the same.
func (s *ProtectionsSuite) TestARefreshTTLIsWholeSecondsUpToTenYears() {
	at := func(ttl time.Duration) error {
		custom := protected()
		custom.RefreshTTL = Duration(ttl)
		_, err := CustomManifest(custom)
		return err
	}
	s.NoError(at(time.Second))
	s.NoError(at(10 * 365 * 24 * time.Hour))
	for _, ttl := range []time.Duration{10*365*24*time.Hour + time.Second, 1500 * time.Millisecond} {
		s.EqualError(at(ttl), "refresh_ttl_seconds is not a whole number of seconds up to 315360000", ttl.String())
	}
}

// A manifest whose identity or owner_email reads anything but the claim of the id_token under its
// own name is not one CustomManifest makes, so an import refuses it.
func (s *ProtectionsSuite) TestAManifestCapturingOtherwiseIsNoCustomOne() {
	for name, change := range map[string]func(m *Manifest){
		"the account from the token response": func(m *Manifest) { m.Capture[0].From = FromTokenResponse },
		"the account at another path":         func(m *Manifest) { m.Capture[0].Path = "$.user.id" },
		"one more capture": func(m *Manifest) {
			m.Capture = append(m.Capture, CaptureRule{Name: "team", From: FromIDToken, Path: "$.team"})
		},
		"outbound true said": func(m *Manifest) { m.ToolSources[0].Outbound = new(true) },
		"rotating":           func(m *Manifest) { m.Refresh.Rotating = new(true) },
	} {
		m, err := CustomManifest(protected())
		s.Require().NoError(err)
		change(&m)

		_, err = m.AsCustom("custom_records")

		s.ErrorContains(err, "it is not a manifest a custom connector can have", name)
	}
}

// A connector limited per user holds the calls of one account across its connections, and
// not another account's.
func (s *ProtectionsSuite) TestAPerUserLimitIsKeyedByTheAccountTheIdentityNames() {
	m, err := CustomManifest(protected())
	s.Require().NoError(err)
	resolved, err := m.Resolve("oauth2_code", nil, map[string]string{"sub": "u1"})
	s.Require().NoError(err)

	first := resolved.RateLimitKey("customer-1", Connection{ID: "c1", AccountID: "u1"})

	s.NotEmpty(first)
	s.Equal(first, resolved.RateLimitKey("customer-1", Connection{ID: "c2", AccountID: "u1"}))
	s.NotEqual(first, resolved.RateLimitKey("customer-1", Connection{ID: "c3", AccountID: "u2"}))
}

// What rate_limit_per holds on a custom connector, from the account a consent finds: alice
// consents twice and bob once, each with an id_token naming them. app holds all three. With
// identity, tenant and user hold alice's two connections and not bob's. Without identity a
// consent finds no account, so tenant and user hold only the connection that got the 429.
func (s *ProtectionsSuite) TestRateLimitPerHoldsTheConnectionsTheConsentsFound() {
	for _, c := range []struct {
		per      RateLimitScope
		identity []string
		// alice is whether alice's two connections share a hold, and bob whether bob's shares it with them.
		alice, bob bool
	}{
		{RateLimitPerApp, nil, true, true},
		{RateLimitPerApp, []string{"sub"}, true, true},
		{RateLimitPerTenant, []string{"sub"}, true, false},
		{RateLimitPerUser, []string{"sub"}, true, false},
		{RateLimitPerTenant, nil, false, false},
		{RateLimitPerUser, nil, false, false},
	} {
		custom := protected()
		custom.OwnerEmail, custom.Identity, custom.RateLimitPer = false, c.identity, c.per
		m, err := CustomManifest(custom)
		s.Require().NoError(err)
		consented := func(id, sub string) (Connection, string) {
			resolved, err := m.Resolve("oauth2_code", nil, nil)
			s.Require().NoError(err)
			found, err := resolved.Apply(nil, s.tokenResponseFor(sub))
			s.Require().NoError(err)
			connection := Connection{ID: id, AccountID: found.AccountID, Metadata: found.Metadata}
			return connection, resolved.RateLimitKey("customer-1", connection)
		}
		_, first := consented("c1", "alice")
		_, again := consented("c2", "alice")
		_, bob := consented("c3", "bob")

		s.NotEmpty(first)
		s.Equal(c.alice, first == again, "%s %v alice", c.per, c.identity)
		s.Equal(c.bob, first == bob, "%s %v bob", c.per, c.identity)
	}
}

// tokenResponseFor is an oauth2_code token response whose synthetic, unsigned id_token names sub.
func (s *ProtectionsSuite) tokenResponseFor(sub string) json.RawMessage {
	claims, err := json.Marshal(map[string]any{"sub": sub, "email": sub + "@records.example"})
	s.Require().NoError(err)
	header := base64.RawURLEncoding.EncodeToString([]byte(`{"alg":"none","typ":"JWT"}`))
	body, err := json.Marshal(map[string]any{"access_token": "at", "token_type": "Bearer",
		"id_token": header + "." + base64.RawURLEncoding.EncodeToString(claims) + "."})
	s.Require().NoError(err)
	return body
}

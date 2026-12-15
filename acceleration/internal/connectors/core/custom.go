package core

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/url"
	"regexp"
	"slices"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/GetStream/Vision-Agents/acceleration/internal/egress"
	"github.com/GetStream/Vision-Agents/acceleration/internal/quote"
	"github.com/GetStream/Vision-Agents/acceleration/internal/stack"
)

// CustomConnector is what a custom connector is made of: the fields an app sends to create one,
// with an MCP endpoint or an http base URL and tools. The rest of its manifest is fixed
// (CustomManifest).
type CustomConnector struct {
	ID          string
	Name        string
	Category    string
	Description string
	// Endpoint is the MCP server.
	Endpoint string
	// BaseURL is the API an http connector's tools call, each at its path under it, and Tools
	// are those tools. Set, Endpoint is not.
	BaseURL string
	Tools   []HTTPTool
	Schemes []string
	Scopes  []string
	Client  ClientPolicy

	// The protections a built-in manifest can turn on, under the names of the API's request.
	// Identity names claims of the id_token, each captured under its own name.
	Sensitive      bool
	OwnerEmail     bool
	Identity       []string
	ReadOnly       bool
	ReadOnlyTools  []string
	RevokeOnDelete bool
	RefreshTTL     Duration
	RateLimitPer   RateLimitScope
}

// CheckBaseURL is nil for a base URL an http custom connector may have, and otherwise one of two
// answers (CheckPublicURL): a caller who creates or imports one (customManifest in
// internal/api/connectors.go, importableDefinition in internal/store/datamove.go) checks it
// before CustomManifest, whose rules would answer some of them in their own words (AC-7 of
// AI-3669). It resolves the host, last, after the checks that cost nothing.
func CheckBaseURL(ctx context.Context, baseURL string) error {
	// The endpoint rules Manifest.Validate holds an http custom connector's base URL to: its
	// cap, and checkTemplate's for a manifest that declares no input, capture or var, where a
	// URL starts with https:// and a {name} names nothing.
	if len(baseURL) > maxHTTPPath || !strings.HasPrefix(baseURL, "https://") || strings.ContainsAny(baseURL, "{}") {
		return stack.Wrap(errors.New("base_url must be a public https URL without userinfo, query or fragment"))
	}
	return CheckPublicURL(ctx, "base_url", baseURL)
}

// CheckPublicURL is nil for a URL egress lets a custom connector reach, and otherwise one of two
// answers, which name field: one for a URL whose shape is refused, and one naming the host for a
// URL whose host has no public address. The second never says which of egress's reasons it was
// (egress.ErrNoPublicAddress): a name that does not resolve and a name that resolves to a private
// address get the same answer, so a caller cannot probe the names the router's resolver knows.
func CheckPublicURL(ctx context.Context, field, raw string) error {
	err := egress.ValidatePublicHTTPSURL(ctx, raw)
	if err == nil {
		return nil
	}
	if errors.Is(err, egress.ErrNoPublicAddress) {
		// egress parsed it before it looked at the host.
		parsed, _ := url.Parse(raw)
		return stack.Wrap(fmt.Errorf("the host %q of %s does not resolve to a public address: check the host name",
			quote.Value(parsed.Hostname()), field))
	}
	return stack.Wrap(fmt.Errorf("%s must be a public https URL without userinfo, query or fragment", field))
}

// The limits on a custom connector, which the API's request schema documents
// (api.CustomConnectorRequest) and CustomManifest enforces, so a definition an import carries is
// held to them too. A length is in characters, as JSON Schema's maxLength counts them.
//
// The limits on name, category and description are the prototype's
// (CreateConnectorDefinitionRequest in api/openapi.yaml on codex/connector-support at
// cf62af0d). The id is its pattern without the hyphen, which Manifest.Validate refuses in an
// id: custom_ and up to 57 more characters, 64 in all. The prototype set no length on the
// endpoint; 2048 is a guess at a URL nobody needs to exceed, not a measured one. 100 scopes is
// well over the longest list shipped, Slack's 29 (providers/slack.yaml), and is not measured
// either. A scope is RFC 6749 section 3.3's scope-token, %x21 / %x23-5B / %x5D-7E, so it can
// hold neither a space nor a quote.
const (
	CustomIDPattern            = `^custom_[a-z][a-z0-9_]{0,56}$`
	CustomIDPatternDescription = "custom_ then a lowercase letter, then up to 56 lowercase letters, digits or underscores"
	CustomNameMaxLength        = 120
	CustomCategoryMaxLength    = 80
	CustomDescriptionMaxLength = 1000
	CustomEndpointMaxLength    = 2048
	CustomScopesMaxItems       = 100
	ScopeTokenPattern          = `^[!#-\[\]-~]+$`
	ScopeTokenDescription      = "an RFC 6749 scope token"

	// A claim is captured under its own name, which Manifest.Validate holds to a lowercase
	// identifier; 64 characters, as an id has.
	CustomClaimPattern            = `^[a-z][a-z0-9_]{0,63}$`
	CustomClaimPatternDescription = "a lowercase letter, then up to 63 lowercase letters, digits or underscores"
	CustomIdentityMaxItems        = 8                                   // well over the 2 parts of the longest built-in identity
	CustomToolNameMaxLength       = 128                                 // the MCP Go SDK refuses a longer tool name
	CustomReadOnlyToolsMaxItems   = maxHTTPTools                        // as many tools as an http connector may list
	CustomRefreshTTLMax           = Duration(10 * 365 * 24 * time.Hour) // ten years: far above any refresh lifetime, far below what a time.Duration holds
)

// The names the API's request gives the protections of a custom connector, for the errors that
// refuse one and the request's schema.
const (
	CustomFieldOwnerEmail     = "owner_email"
	CustomFieldIdentity       = "identity"
	CustomFieldReadOnly       = "read_only"
	CustomFieldReadOnlyTools  = "read_only_tools"
	CustomFieldRevokeOnDelete = "revoke_on_delete"
	CustomFieldRefreshTTL     = "refresh_ttl_seconds"
)

// owner_email and identity need an id_token, and only an oauth2_code consent that asks for openid
// gets one.
const (
	customOAuthScheme = "oauth2_code"
	customOpenIDScope = "openid"
)

var (
	customID    = regexp.MustCompile(CustomIDPattern)
	scopeToken  = regexp.MustCompile(ScopeTokenPattern)
	customClaim = regexp.MustCompile(CustomClaimPattern)
)

// checkLimits refuses a custom connector past one of the limits above.
func (c CustomConnector) checkLimits() error {
	if !customID.MatchString(c.ID) {
		return stack.Wrap(fmt.Errorf("id is not %s", CustomIDPatternDescription))
	}
	for _, limit := range []struct {
		field, value string
		max          int
	}{
		{"name", c.Name, CustomNameMaxLength},
		{"category", c.Category, CustomCategoryMaxLength},
		{"description", c.Description, CustomDescriptionMaxLength},
		{"endpoint", c.Endpoint, CustomEndpointMaxLength},
	} {
		if utf8.RuneCountInString(limit.value) > limit.max {
			return stack.Wrap(fmt.Errorf("%s is longer than %d characters", limit.field, limit.max))
		}
	}
	for _, limit := range []struct {
		field      string
		items, max int
	}{
		{"scopes", len(c.Scopes), CustomScopesMaxItems},
		{CustomFieldIdentity, len(c.Identity), CustomIdentityMaxItems},
		{CustomFieldReadOnlyTools, len(c.ReadOnlyTools), CustomReadOnlyToolsMaxItems},
	} {
		if limit.items > limit.max {
			return stack.Wrap(fmt.Errorf("%s holds more than %d", limit.field, limit.max))
		}
	}
	for i, scope := range c.Scopes {
		if !scopeToken.MatchString(scope) {
			return stack.Wrap(fmt.Errorf("scopes[%d] is not %s", i, ScopeTokenDescription))
		}
		if slices.Index(c.Scopes, scope) != i {
			return stack.Wrap(fmt.Errorf("scopes[%d] %q is listed twice", i, scope))
		}
	}
	for i, claim := range c.Identity {
		if !customClaim.MatchString(claim) {
			return stack.Wrap(fmt.Errorf("%s[%d] is not %s", CustomFieldIdentity, i, CustomClaimPatternDescription))
		}
	}
	for i, tool := range c.ReadOnlyTools {
		if utf8.RuneCountInString(tool) > CustomToolNameMaxLength {
			return stack.Wrap(fmt.Errorf("%s[%d] is longer than %d characters", CustomFieldReadOnlyTools, i, CustomToolNameMaxLength))
		}
	}
	// The API takes it in whole seconds, so a manifest with a fraction could not be read back as sent.
	if c.RefreshTTL > CustomRefreshTTLMax || c.RefreshTTL%Duration(time.Second) != 0 {
		return stack.Wrap(fmt.Errorf("%s is not a whole number of seconds up to %d", CustomFieldRefreshTTL, CustomRefreshTTLMax/Duration(time.Second)))
	}
	return nil
}

// CustomFieldError is a field of a custom connector that cannot be set as sent, named as the API's
// request names it.
type CustomFieldError struct {
	Field   string
	Message string
}

func (e CustomFieldError) Error() string { return e.Field + " " + e.Message }

// ProtectionErrors lists each protection that needs a field c does not set. The API answers each
// as a refused field; an import gets the first.
func (c CustomConnector) ProtectionErrors() []CustomFieldError {
	var errs []CustomFieldError
	idToken := slices.Contains(c.Schemes, customOAuthScheme) && slices.Contains(c.Scopes, customOpenIDScope)
	if c.OwnerEmail && !idToken {
		errs = append(errs, CustomFieldError{CustomFieldOwnerEmail, "needs oauth2_code in schemes and openid in scopes, since it reads the email from the id_token"})
	}
	if len(c.Identity) > 0 && !idToken {
		errs = append(errs, CustomFieldError{CustomFieldIdentity, "needs oauth2_code in schemes and openid in scopes, since it reads the claims of the id_token"})
	}
	mcp := c.BaseURL == "" && len(c.Tools) == 0
	const onlyMCP = "can be sent only with endpoint: for http, set read_only on each tool instead"
	if c.ReadOnly && !mcp {
		errs = append(errs, CustomFieldError{CustomFieldReadOnly, onlyMCP})
	}
	if len(c.ReadOnlyTools) > 0 && !mcp {
		errs = append(errs, CustomFieldError{CustomFieldReadOnlyTools, onlyMCP})
	}
	if c.ReadOnly && len(c.ReadOnlyTools) > 0 {
		errs = append(errs, CustomFieldError{CustomFieldReadOnlyTools, "cannot be sent with read_only, since read_only already says every tool only reads: send one of them"})
	}
	if c.RevokeOnDelete && !slices.Contains(c.Schemes, customOAuthScheme) {
		errs = append(errs, CustomFieldError{CustomFieldRevokeOnDelete, "needs oauth2_code in schemes, since only an OAuth grant can be revoked"})
	}
	if c.RefreshTTL != 0 && !slices.Contains(c.Schemes, customOAuthScheme) {
		errs = append(errs, CustomFieldError{CustomFieldRefreshTTL, "needs oauth2_code in schemes, since only an OAuth grant has a refresh token"})
	}
	return errs
}

// captures returns the id_token capture rules for c's identity claims and, with owner_email, for
// email and the optional email_verified.
func (c CustomConnector) captures() []CaptureRule {
	var rules []CaptureRule
	claim := func(name string, optional bool) {
		if !slices.ContainsFunc(rules, func(rule CaptureRule) bool { return rule.Name == name }) {
			rules = append(rules, CaptureRule{Name: name, From: FromIDToken, Path: "$." + name, Optional: optional})
		}
	}
	for _, name := range c.Identity {
		claim(name, false)
	}
	if c.OwnerEmail {
		claim(OwnerEmailCapture, false)
		claim(OwnerEmailVerified, true)
	}
	return rules
}

// CustomManifest is the manifest a custom connector is stored as, or why it cannot be: one MCP
// source at Endpoint, or one http source at BaseURL with Tools, and of the client only its
// registration, auth_method and alg. Which schemes the deployment has and whether Endpoint or
// BaseURL is public are the caller's to check.
//
// SourceKindMCP is both the tool source and the endpoint role it runs against, as the built-in
// manifests write them (internal/connectors/providers/linear.yaml: tool_sources: [{kind: mcp,
// endpoint: mcp}]), and SourceKindHTTP is both for an http connector. Its role is not
// api_base, which a connection's direct call goes to (proxyBase, internal/api/connection_proxy.go),
// so an http connector takes no direct call, as an MCP one takes none.
func CustomManifest(c CustomConnector) (Manifest, error) {
	if err := c.checkLimits(); err != nil {
		return Manifest{}, err
	}
	// An operator client is the deployment's own, read from the variables a built-in's
	// client.env names, and the deployment has none registered with an app's own server.
	if slices.Contains(c.Client.Registration, ClientOperator) {
		return Manifest{}, stack.Wrap(errors.New(`client.registration must not contain "operator" for a custom connector`))
	}
	// oauth2_code tries only the mechanisms client.registration names and fails with ErrNoClient when it
	// names none (pickClient in internal/connectors/schemes/oauth2code/client.go), so such a
	// definition could be stored and never connected.
	if slices.Contains(c.Schemes, customOAuthScheme) && len(c.Client.Registration) == 0 {
		return Manifest{}, stack.Wrap(errors.New(`client.registration must not be empty if schemes contains "oauth2_code": set "customer", "cimd" or "dcr"`))
	}
	// oauth2_client_credentials gets its token URL from endpoints.token (tokenEndpoint in
	// internal/connectors/schemes/oauth2cc/scheme.go), and a custom connector sets only the MCP endpoint or
	// the http base URL, so such a definition could be stored and never connected.
	if slices.Contains(c.Schemes, "oauth2_client_credentials") {
		return Manifest{}, stack.Wrap(errors.New(`schemes must not contain "oauth2_client_credentials" for a custom connector`))
	}
	if errs := c.ProtectionErrors(); len(errs) > 0 {
		return Manifest{}, stack.Wrap(errs[0])
	}
	manifest := Manifest{
		ID: c.ID,
		// Validated at the first revision; the store numbers the one it is stored as.
		Revision:    1,
		Name:        strings.TrimSpace(c.Name),
		Category:    strings.TrimSpace(c.Category),
		Description: strings.TrimSpace(c.Description),
		Endpoints:   map[string]string{SourceKindMCP: c.Endpoint},
		Schemes:     c.Schemes,
		Client:      ClientPolicy{Registration: c.Client.Registration, AuthMethod: c.Client.AuthMethod, Alg: c.Client.Alg},
		Scopes:      ScopePolicy{List: c.Scopes},
		ToolSources: []SourceRule{{Kind: SourceKindMCP, Endpoint: SourceKindMCP, ReadOnlyTools: c.ReadOnlyTools}},

		Sensitive:      c.Sensitive,
		OwnerEmail:     c.OwnerEmail,
		Identity:       c.Identity,
		Capture:        c.captures(),
		RevokeOnDelete: c.RevokeOnDelete,
		Refresh:        RefreshPolicy{RefreshTTL: c.RefreshTTL},
		RateLimit:      RateLimitRule{Per: c.RateLimitPer},
	}
	if c.ReadOnly {
		manifest.ToolSources[0].Outbound = new(false)
	}
	if c.BaseURL != "" || len(c.Tools) > 0 {
		if c.Endpoint != "" {
			return Manifest{}, stack.Wrap(errors.New("a custom connector cannot have both an MCP endpoint and an http base_url or tools"))
		}
		// An http source offers only the tools it lists, so one with none could be stored and
		// never offer a tool.
		if len(c.Tools) == 0 {
			return Manifest{}, stack.Wrap(errors.New("an http custom connector must have 1 tool or more"))
		}
		// oauth2_code finds the authorization server from the manifest's issuer, authorize and token
		// endpoints, which a custom connector cannot set, or from its MCP endpoint, which an http
		// one has none of (discover in internal/connectors/schemes/oauth2code/discovery.go).
		if slices.Contains(c.Schemes, customOAuthScheme) {
			return Manifest{}, stack.Wrap(errors.New(`schemes must not contain "oauth2_code" for an http custom connector, because it cannot set the endpoints of an authorization server`))
		}
		manifest.Endpoints = map[string]string{SourceKindHTTP: c.BaseURL}
		manifest.ToolSources = []SourceRule{{Kind: SourceKindHTTP, Endpoint: SourceKindHTTP, HTTPTools: c.Tools}}
	}
	// The caller sent the id. Validate adds the id as a prefix to each problem. These problems
	// have no prefix. Each problem has the field name that the request uses.
	if err := manifest.problems(); err != nil {
		var told []string
		for _, each := range err.(interface{ Unwrap() []error }).Unwrap() {
			found, _ := errors.AsType[problem](each)
			field := found.field
			for _, renamed := range customFields {
				if rest, ok := strings.CutPrefix(field, renamed.manifest); ok {
					field = renamed.request + rest
					break
				}
			}
			told = append(told, field+" "+found.text)
		}
		return Manifest{}, stack.Wrap(errors.New(strings.Join(told, "; ")))
	}
	return manifest, nil
}

// customTools are tools with only the fields a custom connector's request sets (httpTools,
// internal/api/connectors.go): not accepted or flags, which only a built-in may have.
func customTools(tools []HTTPTool) []HTTPTool {
	kept := make([]HTTPTool, 0, len(tools))
	for _, tool := range tools {
		var parameters map[string]HTTPParameter
		if tool.Parameters != nil {
			parameters = make(map[string]HTTPParameter, len(tool.Parameters))
		}
		for name, parameter := range tool.Parameters {
			parameters[name] = HTTPParameter{Type: parameter.Type, Description: parameter.Description, Required: parameter.Required}
		}
		kept = append(kept, HTTPTool{Name: tool.Name, Description: tool.Description, Method: tool.Method, Path: tool.Path,
			Parameters: parameters, ReadOnly: tool.ReadOnly})
	}
	return kept
}

// customFields are the manifest fields whose name in a custom connector's request is not the same.
var customFields = []struct{ manifest, request string }{
	{"tool_sources[0].http_tools", "http.tools"},
	{"endpoints." + SourceKindMCP, "endpoint"},
	{"endpoints." + SourceKindHTTP, "http.base_url"},
}

// AsCustom is m as a custom connector's manifest under id, or why it cannot be one: m rebuilt by
// CustomManifest from its own custom fields must be m, so a manifest with anything a custom
// connector cannot set (an operator client, client.env, its own token endpoint, a hook) is
// refused. An http tool keeps only the fields the API takes (customTools), and any other field
// of it is dropped, as decoding drops a field this release does not know. For a manifest that
// did not come through CustomManifest, such as an imported one.
func (m Manifest) AsCustom(id string) (Manifest, error) {
	var tools []HTTPTool
	if source := HTTPSource(m.ToolSources); source != nil {
		tools = customTools(source.HTTPTools)
		m.ToolSources = slices.Clone(m.ToolSources)
		HTTPSource(m.ToolSources).HTTPTools = tools
	}
	var readOnly bool
	var readOnlyTools []string
	if len(m.ToolSources) > 0 {
		readOnly, readOnlyTools = !m.ToolSources[0].SendsOut(), m.ToolSources[0].ReadOnlyTools
	}
	// A custom connector captures identity values from the id_token under the claim's own name. A
	// manifest that captures them another way cannot be rebuilt as the same one.
	rebuilt, err := CustomManifest(CustomConnector{
		ID: id, Name: m.Name, Category: m.Category, Description: m.Description,
		Endpoint: m.Endpoints[SourceKindMCP], BaseURL: m.Endpoints[SourceKindHTTP], Tools: tools,
		Schemes: m.Schemes, Scopes: m.Scopes.List, Client: m.Client,
		Sensitive: m.Sensitive, OwnerEmail: m.OwnerEmail, Identity: m.Identity, ReadOnly: readOnly, ReadOnlyTools: readOnlyTools,
		RevokeOnDelete: m.RevokeOnDelete, RefreshTTL: m.Refresh.RefreshTTL, RateLimitPer: m.RateLimit.Per,
	})
	if err != nil {
		return Manifest{}, err
	}
	rebuilt.Revision = m.Revision
	// Compared as JSON, the form a manifest is stored in, so an empty list and a missing one,
	// which read back the same, are the same.
	want, err := json.Marshal(rebuilt)
	if err != nil {
		return Manifest{}, stack.Wrap(err)
	}
	got, err := json.Marshal(m)
	if err != nil {
		return Manifest{}, stack.Wrap(err)
	}
	if string(want) != string(got) {
		return Manifest{}, stack.Wrap(errors.New("it is not a manifest a custom connector can have: a custom connector has an id, a name, " +
			"a category, a description, an MCP endpoint or an http base_url and tools, schemes, scopes, a client's registration, " +
			"auth_method and alg, and the protections the API takes, and nothing else"))
	}
	return rebuilt, nil
}

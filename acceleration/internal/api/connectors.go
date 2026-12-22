package api

import (
	"context"
	"errors"
	"fmt"
	"io"
	"maps"
	"mime"
	"net"
	"net/http"
	"slices"
	"strings"
	"sync"
	"syscall"
	"time"

	"github.com/danielgtaylor/huma/v2"

	"github.com/GetStream/Vision-Agents/acceleration/internal/api/apierr"
	apirouting "github.com/GetStream/Vision-Agents/acceleration/internal/api/routing"
	"github.com/GetStream/Vision-Agents/acceleration/internal/api/validation/field"
	"github.com/GetStream/Vision-Agents/acceleration/internal/connectors/core"
	"github.com/GetStream/Vision-Agents/acceleration/internal/connectors/schemes/oauth2code"
	"github.com/GetStream/Vision-Agents/acceleration/internal/quote"
	"github.com/GetStream/Vision-Agents/acceleration/internal/stack"
	"github.com/GetStream/Vision-Agents/acceleration/internal/store"
)

var errNoConnectors = apierr.ErrNoConnectors

// customConnectorNotFound answers a delete of an id the app has no custom connector under. A
// built-in is answered the same, since an app cannot delete one.
func customConnectorNotFound(id string) APIError {
	return notFound(fmt.Sprintf("the custom connector with ID %q does not exist", quote.Value(id)))
}

// usesNamed is how many connections and how many bindings a refused delete names, the rest
// counted. Ten keeps the message a line a person reads; it is not measured.
const usesNamed = 10

// Connector is one connector as the catalog shows it: only what a caller chooses between, never
// what the router reads to connect. A custom connector's endpoint stays out too, since an MCP URL
// or an http API's base URL can carry a secret in its path. A custom connector also shows the
// protections the app set, so a client can send them back: read_only and read_only_tools come
// back on its tool source, the others at the top level.
type Connector struct {
	ID          string                      `json:"id" doc:"The ID of the connector. The ID of a custom connector starts with custom_. The ID of a built-in connector does not."`
	Revision    int                         `json:"revision" readOnly:"true" doc:"The revision of the connector. A new connection uses the latest revision."`
	Name        string                      `json:"name"`
	Category    string                      `json:"category,omitempty"`
	Description string                      `json:"description,omitempty"`
	Custom      bool                        `json:"custom" readOnly:"true" doc:"If true, the connector is one of your custom connectors."`
	Schemes     []string                    `json:"schemes" doc:"The auth schemes that a connection can use, for example oauth2_code."`
	Owners      []ConnectionOwnerType       `json:"owners" readOnly:"true" nullable:"false" doc:"The owner types that a connection to the connector can have. When you create a connection, set owner.type to one of them."`
	Inputs      []ConnectorInput            `json:"inputs" doc:"The inputs that you set when you create a connection, for example a region or a shop."`
	Scopes      []string                    `json:"scopes" doc:"The scopes that a consent requests."`
	ToolSources []ConnectorSource           `json:"tool_sources" required:"false" nullable:"false" doc:"The sources of the tools of the connector. Each item shows only the kind of the source. A custom connector with endpoint has a source of the kind mcp. A custom connector with http has a source of the kind http."`
	Sources     []ConnectorSource           `json:"sources" nullable:"false" deprecated:"true" doc:"Deprecated: use tool_sources."`
	Client      ConnectorClient             `json:"client"`
	Setup       *ConnectorSetup             `json:"setup,omitempty" doc:"The setup at the provider before the first consent, for example the registration of an OAuth client."`
	RedirectURI string                      `json:"redirect_uri,omitempty" readOnly:"true" format:"uri" doc:"The redirect URI to register in the OAuth client at the provider. After a consent, the provider sends the browser to this URI. Only a connector with the scheme oauth2_code has it. It is absent if this deployment has no public URL."`
	Channel     bool                        `json:"channel" readOnly:"true" doc:"If true, the connector is an inbound channel. The provider sends messages to the router, and agents answer them."`
	Sandbox     *ConnectorSandbox           `json:"sandbox,omitempty" readOnly:"true" doc:"Access to the API of the provider from the sandbox of an agent. The code in the sandbox does not get the credential of the connection. It is absent if the connector gives no access from a sandbox."`
	ProviderApp *ConnectorProviderAppFields `json:"provider_app,omitempty" readOnly:"true" doc:"Your own app at the provider. It sends its events to the router. Set its ID and secret as provider_app_id and signing_secret in the OAuth client of the connector. At the provider, set the events URL to events_url_prefix followed by the ID. It is absent if the connector reads no events from your own app."`
	SyncHash    string                      `json:"sync_hash,omitempty" readOnly:"true" doc:"The fingerprint of the file of the last CLI sync of the connector. It is absent for a built-in connector, and if the last write of the connector was not a sync."`
	CreatedAt   time.Time                   `json:"created_at" readOnly:"true" doc:"The time when the router stored this revision."`
	BoundBy     *[]ConnectorBindingUse      `json:"bound_by,omitempty" readOnly:"true" maxItems:"100" doc:"The bindings of the agent configs of the app that name this connector, sorted by config name and then alias. A forced delete does not change them, so read them before a forced delete. Only a get of one connector returns it, not the list. It is absent if no agent config binds the connector."`

	Sensitive         bool                    `json:"sensitive,omitempty" doc:"If true, the tools of the connector read private data. It is present only for a custom connector."`
	OwnerEmail        bool                    `json:"owner_email,omitempty" doc:"If true, the first consent of a user must sign in with the email that you gave for that user. It is present only for a custom connector."`
	Identity          []string                `json:"identity,omitempty" nullable:"false" doc:"The claims of the id_token that make the account ID, in order. It is present only for a custom connector."`
	RevokeOnDelete    bool                    `json:"revoke_on_delete,omitempty" doc:"If true, the router revokes an OAuth grant at the provider when you delete a connection, user, or your OAuth client, or run a forced connector delete. It also revokes the grant when a consent ends with account_mismatch. After an OAuth reconnect or PUT /v1/agents/connections/{id}/credentials, the router revokes the old grant if neither the access nor refresh token is reused. It is present only for a custom connector."`
	RefreshTTLSeconds int                     `json:"refresh_ttl_seconds,omitempty" doc:"The lifetime of a refresh token, in seconds. It is present only for a custom connector."`
	RateLimitPer      ConnectorRateLimitScope `json:"rate_limit_per,omitempty" doc:"The connections that pause together after the provider answers 429. It is present only for a custom connector."`

	ScopesNarrowable bool     `json:"scopes_narrowable,omitempty" readOnly:"true" doc:"If true, the app can set the scopes that a consent asks for, with PUT /v1/agents/connectors/{id}/scopes."`
	ScopeSubset      []string `json:"scope_subset,omitempty" readOnly:"true" nullable:"false" doc:"The scopes that a consent asks for. Only a get of one connector returns it. It is absent if a consent asks for all the scopes of the connector."`
}

// ConnectorBindingUse is one binding of an agent config that names a connector.
type ConnectorBindingUse struct {
	ConfigId   string `json:"config_id" doc:"The ID of the agent config."`
	ConfigName string `json:"config_name" doc:"The name of the agent config."`
	Name       string `json:"name" doc:"The alias of the connector binding in the agent config."`
}

func (*ConnectorBindingUse) TransformSchema(_ huma.Registry, schema *huma.Schema) *huma.Schema {
	schema.Description = "A connector binding of an agent config that uses the connector."
	return schema
}

// boundByLimit is the most bindings a connector's get shows (Connector.BoundBy).
const boundByLimit = 100

// ConnectorSource is one source of a connector's tools, as the catalog shows it.
type ConnectorSource struct {
	Kind          ConnectorSourceKind `json:"kind"`
	ReadOnly      bool                `json:"read_only,omitempty" doc:"If true, the router treats each tool that the source lists, now and later, as a tool that only reads. It is present only for a custom connector."`
	ReadOnlyTools []string            `json:"read_only_tools,omitempty" nullable:"false" doc:"The names of the tools of the source that only read. It is present only for a custom connector."`
}

func (*ConnectorSource) TransformSchema(_ huma.Registry, schema *huma.Schema) *huma.Schema {
	schema.Description = "A source of the tools of a connector: its kind and, for a custom connector, the tools that only read. " +
		"It has no URL, path or credential."
	schema.AdditionalProperties = false
	return schema
}

// ConnectorSourceKind is how a source reaches a connector's tools (core.SourceKindMCP and
// core.SourceKindHTTP).
type ConnectorSourceKind string

func (ConnectorSourceKind) Schema(registry huma.Registry) *huma.Schema {
	ref := namedEnum(registry, "ConnectorSourceKind",
		"The kind of a tool source. With mcp, an MCP server lists the tools. With http, the connector lists the tools of an HTTP API.",
		core.SourceKindMCP, core.SourceKindHTTP)
	// Named, so a later enum with mcp or http in it renames nothing in the Go SDK, as
	// ConnectionOwnerType's constants are.
	registry.Map()["ConnectorSourceKind"].Extensions = map[string]any{
		"x-enum-varnames": []string{"ConnectorSourceKindMCP", "ConnectorSourceKindHTTP"},
	}
	return ref
}

// ConnectorRateLimitScope is what a provider's rate limit is counted per (core.RateLimitScope).
type ConnectorRateLimitScope string

func (ConnectorRateLimitScope) Schema(registry huma.Registry) *huma.Schema {
	const name = "ConnectorRateLimitScope"
	ref := namedEnum(registry, name,
		"The connections that pause together after the provider answers 429. With app, all connections of the app pause. "+
			"With tenant, all connections with the same first identity claim pause. With user, all connections to the same "+
			"account pause. Without identity, tenant and user pause only the connection that got the 429.",
		string(core.RateLimitPerApp), string(core.RateLimitPerTenant), string(core.RateLimitPerUser))
	// Named so the Go SDK does not rename the constants of this enum and of ConnectionOwnerType,
	// which both have app and user.
	registry.Map()[name].Extensions = map[string]any{
		"x-enum-varnames": []string{"ConnectorRateLimitScopeApp", "ConnectorRateLimitScopeTenant", "ConnectorRateLimitScopeUser"},
	}
	return ref
}

// ConnectorSandbox is the manifest's sandbox block as the catalog shows it.
type ConnectorSandbox struct {
	Env   string   `json:"env" doc:"The environment variable for the code in the sandbox, for example GITHUB_TOKEN. Its value is a placeholder. The egress of the sandbox replaces the placeholder with the credential of the connection. It does this only in a request header and only in a request to one of the hosts."`
	Hosts []string `json:"hosts" nullable:"false" doc:"The hosts that can get the credential. Each item is a host, or *. followed by a domain. The second form matches the domain and all names under it."`
}

func (*ConnectorSandbox) TransformSchema(_ huma.Registry, schema *huma.Schema) *huma.Schema {
	schema.Description = "Access to the API of the provider from the sandbox of an agent, with the credential of a connection."
	schema.AdditionalProperties = false
	return schema
}

// ConnectorProviderAppFields is what a dashboard shows beside the provider app's id and secret
// fields: the events URL and the names of the fields.
//
// The events URL is a prefix and not a template with a {provider_app_id} placeholder, so a
// client appends the id the person typed. The id needs no escaping, since it is one path
// segment of RFC 3986 unreserved characters (the pattern of ConnectorOAuthClientRequest).
type ConnectorProviderAppFields struct {
	EventsURLPrefix   string `json:"events_url_prefix,omitempty" format:"uri" doc:"The URL where your provider app sends events, without the ID of the app: ROUTER_PUBLIC_URL followed by /v1/connectors/events/{id}/, where {id} is the ID of the connector. Add your provider_app_id at the end. For a Meta app, it is the Callback URL of the webhook. For a Slack app, it is the Request URL under Event Subscriptions. It is absent if ROUTER_PUBLIC_URL is not set."`
	VerifyToken       bool   `json:"verify_token" doc:"If true, the provider checks the events URL with a verify token before it sends events, as Meta does for a webhook. Use your provider_app_id as the token."`
	IDLabel           string `json:"id_label,omitempty" doc:"The name of the app ID at the provider, for example Meta App ID. It is absent if the manifest does not give it."`
	IDDescription     string `json:"id_description,omitempty" doc:"Where a person finds the app ID at the provider. It is absent if the manifest does not give it."`
	SecretLabel       string `json:"secret_label,omitempty" doc:"The name at the provider of the secret that signs the events of the app, for example Meta App Secret. It is absent if the manifest does not give it."`
	SecretDescription string `json:"secret_description,omitempty" doc:"Where a person finds that secret at the provider. It is absent if the manifest does not give it."`
}

func (*ConnectorProviderAppFields) TransformSchema(_ huma.Registry, schema *huma.Schema) *huma.Schema {
	schema.Description = "Your own app at the provider. The router checks the events of this app with its signing secret."
	schema.AdditionalProperties = false
	return schema
}

// ConnectorSetup is a provider's setup page and the steps a person takes there, as a dashboard
// shows them beside the form a client is pasted into.
type ConnectorSetup struct {
	URL   string               `json:"url,omitempty" format:"uri" doc:"The page of the provider where the steps start."`
	Steps []ConnectorSetupStep `json:"steps" nullable:"false" doc:"The steps, in order."`
}

func (*ConnectorSetup) TransformSchema(_ huma.Registry, schema *huma.Schema) *huma.Schema {
	schema.Description = "The setup at the provider before the first consent."
	schema.AdditionalProperties = false
	return schema
}

// ConnectorSetupStep is one step of a provider's setup.
type ConnectorSetupStep struct {
	Title       string `json:"title"`
	Description string `json:"description"`
}

func (*ConnectorSetupStep) TransformSchema(_ huma.Registry, schema *huma.Schema) *huma.Schema {
	schema.Description = "A step of the setup at the provider."
	schema.AdditionalProperties = false
	return schema
}

func (*Connector) TransformSchema(_ huma.Registry, schema *huma.Schema) *huma.Schema {
	schema.Description = "A provider that agents can reach through a connection. " +
		"It is a built-in connector or one of your custom connectors."
	return schema
}

// ConnectorInput is one value a connection is created with.
type ConnectorInput struct {
	Name        string   `json:"name"`
	Label       string   `json:"label,omitempty" doc:"The name of the input to show in a form, for example Phone number ID. It is absent if the manifest does not give it. If it is absent, show name."`
	Description string   `json:"description,omitempty" doc:"Where a person finds the value at the provider. It is absent if the manifest does not give it."`
	Enum        []string `json:"enum,omitempty" doc:"The allowed values."`
	Pattern     string   `json:"pattern,omitempty" doc:"A regular expression. The full value must match it."`
	Default     string   `json:"default,omitempty" doc:"The value for a connection that does not set the input. If an input has no default and optional is false, you must set it."`
	Optional    bool     `json:"optional,omitempty" doc:"If true, you can create a connection without this input. Then the connection has no value for the input."`
}

// ConnectorClient is how the OAuth client a connection uses is registered, and how that client
// authenticates.
type ConnectorClient struct {
	Registration []ConnectorClientRegistrationMethod `json:"registration,omitempty" uniqueItems:"true" doc:"The ways to register the OAuth client that the connector allows. The router tries them in a fixed order."`
	AuthMethod   ConnectorClientAuthMethod           `json:"auth_method,omitempty"`
	// The algorithms core.Manifest.Validate accepts (assertionAlgs in
	// internal/connectors/core/manifest.go).
	Alg string `json:"alg,omitempty" enum:"RS256,PS256" doc:"The signing algorithm of a private_key_jwt assertion. If auth_method is private_key_jwt, you must set it. Otherwise, it must be empty."`
}

func (*ConnectorClient) TransformSchema(_ huma.Registry, schema *huma.Schema) *huma.Schema {
	schema.Description = "How the OAuth client of a connection is registered, and how the client " +
		"authenticates at the token endpoint."
	schema.AdditionalProperties = false
	return schema
}

// ConnectorClientRegistrationMethod is one way an OAuth client is registered.
type ConnectorClientRegistrationMethod string

func (ConnectorClientRegistrationMethod) Schema(registry huma.Registry) *huma.Schema {
	return namedEnum(registry, "ConnectorClientRegistrationMethod",
		"How an OAuth client is registered. With operator, the client is the client of this deployment. "+
			"With customer, you registered the client. With managed, the router created the client for you "+
			"(PUT /v1/agents/connectors/{id}/provider-app). With dcr, the router registers a client at the "+
			"consent (RFC 7591). With cimd, a client ID metadata document identifies the client.",
		string(core.ClientOperator), string(core.ClientCustomer), string(core.ClientManaged), string(core.ClientDCR), string(core.ClientCIMD))
}

// ConnectorClientAuthMethod is how an OAuth client authenticates at the token endpoint.
type ConnectorClientAuthMethod string

func (ConnectorClientAuthMethod) Schema(registry huma.Registry) *huma.Schema {
	return namedEnum(registry, "ConnectorClientAuthMethod",
		"How the OAuth client authenticates at the token endpoint. The values are the names in the "+
			"IANA registry of OAuth token endpoint authentication methods.",
		string(core.AuthNone), string(core.AuthClientSecretPost), string(core.AuthClientSecretBasic),
		string(core.AuthPrivateKeyJWT), string(core.AuthTLSClientAuth))
}

// ConnectorPage is a page of connectors.
type ConnectorPage struct {
	Items      []Connector `json:"items"`
	HasMore    bool        `json:"has_more"`
	NextCursor *string     `json:"next_cursor,omitempty" doc:"The cursor of the next page. Set it as cursor with the same q. It is absent on the last page."`
}

// CustomConnectorRequest is a custom MCP server or HTTP API for the app's agents to connect to.
//
// Its limits are core's (core.CustomIDPattern and the rest) and the store's for the sync hash,
// which TransformSchema writes into the schema, so an imported definition is held to the same
// ones. The schemes have no count: each must be a registered one and none may repeat, which
// bounds them.
type CustomConnectorRequest struct {
	ID          string           `json:"id" doc:"The ID of the connector. If a connector with this ID exists, the router stores a new revision of it, unless the latest revision has the same definition."`
	Name        string           `json:"name" minLength:"1"`
	Category    string           `json:"category,omitempty"`
	Description string           `json:"description,omitempty"`
	Endpoint    string           `json:"endpoint,omitempty" doc:"The URL of the MCP server, over Streamable HTTP. It must be a public https URL with no userinfo, query or fragment. You must set it for a new MCP connector. If you set neither endpoint nor http in an update of an MCP connector, the stored URL does not change. The router does not show it after it stores it. You cannot set both endpoint and http."`
	HTTP        *CustomHTTPAPI   `json:"http,omitempty" doc:"An HTTP API and its tools, in place of an MCP server. You cannot set both endpoint and http."`
	Schemes     []string         `json:"schemes" minItems:"1" doc:"The auth schemes that a connection can use. Each scheme must be available on this deployment. The schemes must be unique. A custom connector cannot use oauth2_client_credentials. An http custom connector cannot use oauth2_code. If you set oauth2_code, client.registration must not be empty."`
	Scopes      []string         `json:"scopes,omitempty" uniqueItems:"true" doc:"The scopes that a consent requests."`
	Client      *ConnectorClient `json:"client,omitempty"`
	SyncHash    string           `json:"sync_hash,omitempty" doc:"The fingerprint of the file that the CLI syncs the connector from. The router stores it on the revision. By default, the revision has no sync hash."`

	CheckChanges bool `json:"check_changes,omitempty" doc:"If true, the router refuses a changed definition if the latest revision has no sync_hash. A revision has no sync_hash if a write that is not a sync stored it, for example in the dashboard. By default, the router stores the next revision."`

	Sensitive         bool                    `json:"sensitive,omitempty" doc:"If true, the tools of the connector read private data. An agent config that binds the connector cannot also grant a tool that can send data out, unless a person approves each call of that tool. By default, the connector is not sensitive."`
	OwnerEmail        bool                    `json:"owner_email,omitempty" doc:"If true, the first consent of a user must sign in with the email that your backend gave for that user. The router refuses any other account and stores nothing. The router trusts the provider to verify emails, so it accepts an id_token without email_verified. It needs oauth2_code in schemes and openid in scopes."`
	Identity          []string                `json:"identity,omitempty" uniqueItems:"true" doc:"The claims of the id_token that make the account ID, in order, for example sub. The router refuses a reconnect that signs in to another account. It needs oauth2_code in schemes and openid in scopes."`
	ReadOnly          bool                    `json:"read_only,omitempty" doc:"If true, each tool of the MCP server only reads. Set it for a sensitive connector whose tools never write, so that an agent config can grant them. The router trusts each tool that the server lists, now and later. Set it only for a server that you control. You can set read_only only for an MCP connector. Set it with endpoint, or without endpoint in an update that keeps the stored endpoint. For an http connector, set read_only on each tool in http.tools that only reads. You cannot set both read_only and read_only_tools. By default, the tools of the connector can write."`
	ReadOnlyTools     []string                `json:"read_only_tools,omitempty" uniqueItems:"true" doc:"The names of the tools of the MCP server that only read, for a server that also has tools that write. You can set read_only_tools only for an MCP connector. Set it with endpoint, or without endpoint in an update that keeps the stored endpoint. For an http connector, set read_only on each tool in http.tools that only reads. You cannot set both read_only and read_only_tools."`
	RevokeOnDelete    bool                    `json:"revoke_on_delete,omitempty" doc:"If true, the router revokes an OAuth grant at the provider's revocation_endpoint (RFC 8414). Revocation runs when you delete a connection, user, or your OAuth client, or run a forced connector delete. It also runs when a consent ends with account_mismatch. After an OAuth reconnect or PUT /v1/agents/connections/{id}/credentials, the router revokes the old grant if neither the access nor refresh token is reused. If you set revoke_on_delete to true, schemes must include oauth2_code. By default, the router does not revoke grants."`
	RefreshTTLSeconds int                     `json:"refresh_ttl_seconds,omitempty" minimum:"1" doc:"The lifetime of a refresh token, in seconds, from each time the provider issues one. It needs oauth2_code in schemes. By default, a connection does not know when its refresh token expires."`
	RateLimitPer      ConnectorRateLimitScope `json:"rate_limit_per,omitempty" doc:"The connections that pause together after the provider answers 429. The router pauses the calls until the Retry-After time passes. By default, a 429 pauses no call."`
}

func (*CustomConnectorRequest) TransformSchema(_ huma.Registry, schema *huma.Schema) *huma.Schema {
	schema.Description = "A custom connector: an MCP server or an HTTP API for your agents."
	schema.AdditionalProperties = false
	properties := schema.Properties
	properties["id"].Pattern, properties["id"].PatternDescription = core.CustomIDPattern, core.CustomIDPatternDescription
	properties["name"].MaxLength = new(core.CustomNameMaxLength)
	properties["category"].MaxLength = new(core.CustomCategoryMaxLength)
	properties["description"].MaxLength = new(core.CustomDescriptionMaxLength)
	properties[endpointField].MaxLength = new(core.CustomEndpointMaxLength)
	properties["scopes"].MaxItems = new(core.CustomScopesMaxItems)
	properties["scopes"].Items.Pattern, properties["scopes"].Items.PatternDescription = core.ScopeTokenPattern, core.ScopeTokenDescription
	properties["sync_hash"].MaxLength = new(store.SyncHashMaxLength)
	properties["sync_hash"].Pattern, properties["sync_hash"].PatternDescription = store.SyncHashPattern, store.SyncHashDescription
	identity, readOnlyTools := properties[core.CustomFieldIdentity], properties[core.CustomFieldReadOnlyTools]
	identity.MaxItems = new(core.CustomIdentityMaxItems)
	identity.Items.Pattern, identity.Items.PatternDescription = core.CustomClaimPattern, core.CustomClaimPatternDescription
	readOnlyTools.MaxItems = new(core.CustomReadOnlyToolsMaxItems)
	readOnlyTools.Items.MinLength, readOnlyTools.Items.MaxLength = new(1), new(core.CustomToolNameMaxLength)
	properties[core.CustomFieldRefreshTTL].Maximum = new(float64(core.CustomRefreshTTLMax / core.Duration(time.Second)))
	return schema
}

// Validate refuses a protection that depends on another field the request does not set, naming
// it, before the manifest is built.
func (r *CustomConnectorRequest) Validate(context.Context) error {
	var errs []*field.Error
	for _, refused := range r.custom().ProtectionErrors() {
		errs = append(errs, field.Invalid(refused.Field, refused.Message, nil))
	}
	return field.List(errs...).Err()
}

// custom returns the request as a core.CustomConnector, without checking it.
func (r *CustomConnectorRequest) custom() core.CustomConnector {
	var client core.ClientPolicy
	if r.Client != nil {
		for _, registration := range r.Client.Registration {
			client.Registration = append(client.Registration, core.ClientRegistrationMethod(registration))
		}
		client.AuthMethod = core.ClientAuthMethod(r.Client.AuthMethod)
		client.Alg = r.Client.Alg
	}
	custom := core.CustomConnector{
		ID: r.ID, Name: r.Name, Category: r.Category, Description: r.Description,
		Endpoint: r.Endpoint, Schemes: r.Schemes, Scopes: r.Scopes, Client: client,
		Sensitive: r.Sensitive, OwnerEmail: r.OwnerEmail, Identity: r.Identity, ReadOnly: r.ReadOnly,
		ReadOnlyTools: r.ReadOnlyTools, RevokeOnDelete: r.RevokeOnDelete,
		RefreshTTL: core.Duration(time.Duration(r.RefreshTTLSeconds) * time.Second), RateLimitPer: core.RateLimitScope(r.RateLimitPer),
	}
	if r.HTTP != nil {
		custom.BaseURL, custom.Tools = r.HTTP.BaseURL, httpTools(r.HTTP.Tools)
	}
	return custom
}

// CustomHTTPAPI is an http connector's API and its tools (core.CustomConnector's BaseURL and
// Tools). The schema carries the caps and the tool name pattern of core.Manifest.Validate
// (maxHTTPTools, maxHTTPToolDescription, maxHTTPPath, maxHTTPParameters and httpToolName in
// internal/connectors/core/http_tools.go), so a request breaking one fails validation. Huma
// counts a length in characters and core in bytes, so core still refuses a description whose
// characters fit and bytes do not. The other rules are core's alone (checkHTTPSource), which
// answer naming the tool.
type CustomHTTPAPI struct {
	BaseURL string           `json:"base_url" maxLength:"2048" doc:"The base URL of the API. Each tool calls its path under this URL. It must be a public https URL with no userinfo, query or fragment. The router does not show it after it stores it."`
	Tools   []CustomHTTPTool `json:"tools" nullable:"false" minItems:"1" maxItems:"128" doc:"The tools of the API. The tool names must be unique."`
}

func (*CustomHTTPAPI) TransformSchema(_ huma.Registry, schema *huma.Schema) *huma.Schema {
	schema.Description = "An HTTP API that a custom connector calls, and its tools for agents."
	schema.AdditionalProperties = false
	return schema
}

// CustomHTTPTool is one tool of an http connector (core.HTTPTool). Its methods and parameter
// types are core's (httpMethods and httpParameterTypes in internal/connectors/core/http_tools.go).
type CustomHTTPTool struct {
	Name        string                         `json:"name" pattern:"^[A-Za-z0-9_-]{1,63}$" doc:"The name of the tool. The model gets the name of the binding, then __, then this name."`
	Description string                         `json:"description" maxLength:"1000" doc:"The description of the tool for the model. It must not be empty. It must have 1000 bytes or fewer."`
	Method      string                         `json:"method" enum:"GET,HEAD,POST,PUT,PATCH,DELETE"`
	Path        string                         `json:"path" maxLength:"2048" doc:"The path under base_url. It must start with / and have no query or fragment. Each {name} in the path must be a required parameter."`
	Parameters  map[string]CustomHTTPParameter `json:"parameters,omitempty" maxProperties:"64" doc:"The parameters that the model sets, by name. A parameter that is not in the path goes into the query of a GET, HEAD or DELETE request. For other methods, it goes into a JSON body. A parameter name must not be a method override, for example _method or X-HTTP-Method-Override."`
	ReadOnly    bool                           `json:"read_only,omitempty" doc:"If true, the tool only reads data. Only a GET or HEAD tool can be read-only."`
}

func (*CustomHTTPTool) TransformSchema(_ huma.Registry, schema *huma.Schema) *huma.Schema {
	schema.Description = "A tool of an http custom connector. Each call sends one request with a fixed method and path."
	schema.AdditionalProperties = false
	// Named, so the next enum with one of these values does not rename the Go SDK's constants,
	// as ConnectionOwnerType's are (connections.go).
	schema.Properties["method"].Extensions = map[string]any{"x-enum-varnames": []string{"CustomHTTPToolMethodGET",
		"CustomHTTPToolMethodHEAD", "CustomHTTPToolMethodPOST", "CustomHTTPToolMethodPUT", "CustomHTTPToolMethodPATCH",
		"CustomHTTPToolMethodDELETE"}}
	return schema
}

// CustomHTTPParameter is one value the model gives an http tool (core.HTTPParameter).
type CustomHTTPParameter struct {
	Type        string `json:"type" enum:"string,number,integer,boolean"`
	Description string `json:"description,omitempty" maxLength:"1000"`
	Required    bool   `json:"required,omitempty" doc:"If true, the model must set the parameter. A parameter in the path must be required."`
}

func (*CustomHTTPParameter) TransformSchema(_ huma.Registry, schema *huma.Schema) *huma.Schema {
	schema.Description = "A parameter of an http tool that the model sets."
	schema.AdditionalProperties = false
	// InvocationArgumentType has string, number and boolean too: unnamed, oapi-codegen would
	// prefix both enums' constants (enumsConflict), renaming the Go SDK's String, Number and the rest.
	schema.Properties["type"].Extensions = map[string]any{"x-enum-varnames": []string{"CustomHTTPParameterTypeString",
		"CustomHTTPParameterTypeNumber", "CustomHTTPParameterTypeInteger", "CustomHTTPParameterTypeBoolean"}}
	return schema
}

type listConnectorsRequest struct {
	// 120 is the longest name a custom definition may have, which is what a picker's
	// search box looks for.
	Q string `query:"q" maxLength:"120" doc:"Text to find in the ID, the name, the category or the description of a connector. The search ignores case."`
	// 200 and 25 are store.ConnectorDefinitionLimit's.
	Limit  int    `query:"limit" minimum:"1" maximum:"200" doc:"The maximum number of connectors on the page. Defaults to 25."`
	Cursor string `query:"cursor" doc:"The next_cursor of the previous page. By default, the response is the first page."`
}

type listConnectorsResponse struct {
	Body ConnectorPage
}

type getConnectorRequest struct {
	ID string `path:"id" doc:"The ID of the connector, for example slack or custom_crm."`
}

type deleteConnectorRequest struct {
	ID    string `path:"id" doc:"The ID of the custom connector, for example custom_crm."`
	Force bool   `query:"force" doc:"If true, the router deletes the connector even if connections or agent config bindings use it. The router also deletes its connections. The bindings do not change. They refer to a connector that does not exist."`
}

type createConnectorRequest struct {
	Body CustomConnectorRequest
}

type connectorResponse struct {
	Body Connector
}

// registerConnectors declares the connector definition operations. All four are
// server-side only: the catalog is what an app's backend and dashboard choose from when
// they set connectors up, and an end user is sent to a consent by that backend rather
// than picking a connector themselves.
func (s *Server) registerConnectors(route *apirouting.Router) {
	route.Get("/agents/connectors", apirouting.LegacyHumaController(huma.Operation{
		OperationID: "listConnectors",
		Summary:     "List connectors",
		Description: "Lists the built-in connectors, then your custom connectors, in the order of their IDs. " +
			"Each connector is at its latest revision. Use q to search. A client device cannot call it.",
		Responses: map[string]*huma.Response{"200": {Description: "A page of connectors"}},
		Errors:    []int{http.StatusBadRequest, http.StatusUnauthorized, http.StatusForbidden},
	}, s.listConnectors))
	route.Get("/agents/connectors/{id}", apirouting.LegacyHumaController(huma.Operation{
		OperationID: "getConnector",
		Summary:     "Get a connector",
		Description: "Returns a built-in connector or one of your custom connectors, at its latest revision. " +
			"A client device cannot call it.",
		Responses: map[string]*huma.Response{"200": {Description: "The connector"}},
		Errors:    []int{http.StatusBadRequest, http.StatusUnauthorized, http.StatusForbidden, http.StatusNotFound},
	}, s.getConnector))
	route.Post("/agents/connectors", apirouting.LegacyHumaController(huma.Operation{
		OperationID: "createConnector",
		Summary:     "Create a custom connector",
		Description: "Stores a custom MCP server, or an HTTP API and its tools, as one of the connectors of the app. " +
			"If the app has a connector with the ID, the router stores its next revision. If the definition is the " +
			"same as the latest revision, nothing changes. New sessions use sensitive, read_only and read_only_tools " +
			"of the new revision at once. The catalog uses category and description of the new revision at once. " +
			"A connection uses the other fields when it connects again. You cannot change a built-in connector " +
			"with this operation.\n\n" +
			"If the latest revision has the same definition and another sync_hash, the router sets the new sync_hash on it. " +
			"If the definition changed and sync_hash is the same as the sync_hash of the latest revision, the new " +
			"revision has no sync hash. " +
			"If check_changes is true, the latest revision has no sync_hash, and the definition changed, the response " +
			"is a 409 unsynced_changes. The router does not refuse the same definition. " +
			"A sync that must overwrite a change made outside a sync must not set check_changes.\n\n" +
			"If you set sensitive on a connector, the router does not change the agent configs that you saved before. " +
			"An agent config that breaks the rule of sensitive opens no session.\n\n" +
			"If the MCP endpoint is new, in a first revision or a changed one, the router tries it first. The router " +
			"opens an MCP session with it, with no credential. If the server does not answer as an MCP server, the " +
			"response is a 400, and the router stores nothing. The router accepts a server that answers 401 or 403. " +
			"If the server does not answer in time, refuses or closes the connection, or answers 429, 500, 502, 503 " +
			"or 504, the response is a 503 unavailable. The same request can succeed later.\n\n" +
			"An update of an MCP connector that sets neither endpoint nor http keeps the stored endpoint, and the router does not try it again. If " +
			"another request changes the connector to another definition, or deletes it, after the router reads the " +
			"stored endpoint, the response is a 409 conflict, and the router stores nothing. Get the connector and send the update again.\n\n" +
			"A client device cannot call it.",
		Responses: map[string]*huma.Response{"200": {Description: "The stored connector"}},
		Errors: []int{http.StatusBadRequest, http.StatusUnauthorized, http.StatusForbidden, http.StatusConflict,
			http.StatusServiceUnavailable},
	}, s.createConnector))
	route.Delete("/agents/connectors/{id}", apirouting.LegacyHumaController(huma.Operation{
		OperationID:   "deleteConnector",
		Summary:       "Delete a custom connector",
		DefaultStatus: http.StatusNoContent,
		Description: "Deletes a custom connector of the app, with all its revisions and the OAuth client of the app " +
			"for it. You cannot delete a built-in connector: the response is a 404. If a connection exists for the " +
			"connector, or an agent config binds it, the response is a 409 that lists them, unless force is true.\n\n" +
			"With force, the router deletes the connections of the connector as a forced delete of a connection does, " +
			"and drops their credentials at once. The bindings do not change. Before the delete, bound_by in a get " +
			"of the connector lists them. With revoke_on_delete, a forced delete " +
			"first revokes the grant of each connection at the provider. Each forced delete first reads the grants " +
			"to revoke. If that read fails, nothing changes and the response is a 500, also when no revision sets " +
			"revoke_on_delete. If the router cannot read all grants in time, nothing changes and the response is a " +
			"503. Then send the request again. If the router cannot read the tokens of a connection, the response " +
			"is a 500. Then delete that connection first, and then the connector. That delete revokes nothing, so " +
			"the grant at the provider does not end. If an agent config binds the connection, delete the connection " +
			"with force=true.\n\n" +
			"Without force, a consent can still hold a grant for its user to confirm after its connection is " +
			"deleted. If no connection or agent config still uses the connector, the delete revokes that grant " +
			"first, as a forced delete does, and ends the consent. If the router cannot lock the connector's " +
			"OAuth client in time, nothing changes and the response is a 503. Then send the request again.\n\n" +
			"You can create a connector with the same ID again, from revision 1. A client device cannot call it.",
		Responses: map[string]*huma.Response{"204": {Description: "The router deleted the connector"}},
		Errors: []int{http.StatusBadRequest, http.StatusUnauthorized, http.StatusForbidden,
			http.StatusNotFound, http.StatusConflict, http.StatusServiceUnavailable},
	}, s.deleteConnector))
}

// listConnectors lists the built-ins and the caller's own, a page at a time.
func (s *Server) listConnectors(ctx context.Context, request *listConnectorsRequest) (*listConnectorsResponse, error) {
	customerID, ok := CustomerFrom(ctx)
	if !ok {
		return nil, errMissingCustomer
	}
	if s.store == nil {
		return nil, errNoConnectors
	}
	cursor, err := decodeCursor[store.ConnectorDefinitionPosition](&request.Cursor)
	if err != nil {
		return nil, invalidRequest(err.Error())
	}
	found, err := s.store.ConnectorDefinitions.Select(ctx, customerID, store.ConnectorDefinitionFilter{
		Text:   strings.TrimSpace(request.Q),
		Cursor: cursor,
		Limit:  request.Limit,
	})

	if err != nil {
		return nil, err
	}

	kept, more := page(found, store.ConnectorDefinitionLimit(request.Limit))
	listed := ConnectorPage{Items: make([]Connector, 0, len(kept)), HasMore: more}
	for _, definition := range kept {
		listed.Items = append(listed.Items, toConnector(definition, s.publicURL, s.operatorClients))
	}
	if more {
		last := kept[len(kept)-1]
		listed.NextCursor = encodeCursor(store.ConnectorDefinitionPosition{
			Custom: last.CustomerID != store.BuiltinCustomer,
			ID:     last.ID,
		})
	}
	return &listConnectorsResponse{Body: listed}, nil
}

// getConnector reads a built-in or one of the caller's own.
func (s *Server) getConnector(ctx context.Context, request *getConnectorRequest) (*connectorResponse, error) {
	customerID, ok := CustomerFrom(ctx)
	if !ok {
		return nil, errMissingCustomer
	}
	if s.store == nil {
		return nil, errNoConnectors
	}
	definition, err := s.store.ConnectorDefinitions.Latest(ctx, customerID, request.ID)
	if errors.Is(err, store.ErrNoConnectorDefinition) {
		return nil, apierr.ConnectorNotFound(quote.Value(request.ID))
	}
	if err != nil {
		return nil, err
	}
	uses, err := s.store.ConnectorDefinitions.BindingUses(ctx, customerID, request.ID, boundByLimit)
	if err != nil {
		return nil, err
	}
	shown := toConnector(definition, s.publicURL, s.operatorClients)
	if shown.ScopeSubset, err = s.store.ConnectorScopeSubsets.Asked(ctx, customerID, definition.ID, definition.Manifest.Scopes); err != nil {
		return nil, err
	}
	if len(uses) > 0 {
		boundBy := make([]ConnectorBindingUse, 0, len(uses))
		for _, use := range uses {
			boundBy = append(boundBy, ConnectorBindingUse{ConfigId: use.ConfigID, ConfigName: use.ConfigName, Name: use.Binding})
		}
		shown.BoundBy = &boundBy
	}
	return &connectorResponse{Body: shown}, nil
}

// createConnector stores a custom MCP or http definition as the caller's own.
func (s *Server) createConnector(ctx context.Context, request *createConnectorRequest) (*connectorResponse, error) {
	customerID, ok := CustomerFrom(ctx)
	if !ok {
		return nil, errMissingCustomer
	}
	if s.store == nil {
		return nil, errNoConnectors
	}
	sent := request.Body
	// kept is the row whose endpoint the update keeps, the zero value when the caller sent one.
	var kept store.KeptRevision
	if sent.Endpoint == "" && sent.HTTP == nil {
		// The router never shows the endpoint, so an update that leaves it out keeps the stored one.
		latest, err := s.store.ConnectorDefinitions.Latest(ctx, customerID, sent.ID)
		if err != nil && !errors.Is(err, store.ErrNoConnectorDefinition) {
			return nil, err
		}
		sent.Endpoint = latest.Manifest.Endpoints[core.SourceKindMCP]
		kept = store.KeptRevision{Revision: latest.Revision, CreatedAt: latest.CreatedAt}
	}
	manifest, err := s.customManifest(ctx, sent, kept.Revision > 0)
	var storedRefused storedEndpointRefused
	if errors.As(err, &storedRefused) {
		return nil, invalidRequest(err.Error()).WithExceptionFields(map[string]string{endpointField: err.Error()})
	}
	if err != nil {
		return nil, invalidRequest(err.Error())
	}
	if manifest.ID == store.StreamSource {
		return nil, invalidRequest(fmt.Sprintf("the ID %q is reserved", store.StreamSource))
	}
	// A kept endpoint is the stored one, so there is no new endpoint to try.
	if kept.Revision == 0 {
		if err := s.tryNewEndpoint(ctx, customerID, manifest); err != nil {
			return nil, err
		}
	}
	// Every refusal a caller can cause is above, so what the store refuses here is a bug.
	definition, err := s.store.ConnectorDefinitions.ReviseSynced(ctx, customerID, manifest, request.Body.SyncHash,
		request.Body.CheckChanges, kept)
	if errors.Is(err, store.ErrChangedOutsideSync) {
		return nil, errChangedOutsideSync
	}
	if errors.Is(err, store.ErrKeptRevisionMoved) {
		return nil, conflict(fmt.Sprintf("the connector with ID %q changed during this update: "+
			"get the connector and send the update again", quote.Value(manifest.ID)))
	}
	if err != nil {
		return nil, err
	}
	return &connectorResponse{Body: toConnector(definition, s.publicURL, s.operatorClients)}, nil
}

// tryNewEndpoint opens an MCP session with a custom connector's endpoint when a revision brings
// a new one, the first revision included, and refuses the revision when the server does not
// answer as one. A connection moves to the latest revision when its credentials are saved
// again, so a URL that is no MCP server would drop the connector's tools from every session
// that moves, and a first revision at one is a connector no connection can use. No credential
// is sent: a server that answers 401 or 403 asks for one, which is an MCP server's answer to a
// request without it (MCP 2025-11-25 «Authorization»), so it is taken, and so is one whose
// answer to initialize is an MCP server's whatever came after (mcpAnswer). A revision that keeps
// the endpoint is not tried, so a sync that changes nothing reaches no server.
func (s *Server) tryNewEndpoint(ctx context.Context, customerID string, manifest core.Manifest) error {
	endpoint := manifest.Endpoints[core.SourceKindMCP]
	// Without transports no connection reaches any server, so there is nothing to protect.
	if endpoint == "" || s.connectorTransports == nil {
		return nil
	}
	outcome := "changed"
	latest, err := s.store.ConnectorDefinitions.Latest(ctx, customerID, manifest.ID)
	switch {
	case errors.Is(err, store.ErrNoConnectorDefinition):
		outcome = "created"
	case err != nil:
		return err
	case latest.Manifest.Endpoints[core.SourceKindMCP] == endpoint:
		return nil
	}
	source, found := s.connectors.ToolSources[core.SourceKindMCP]
	if !found {
		return nil
	}
	resolved, err := manifest.Resolve(manifest.Schemes[0], nil, nil)
	if err != nil {
		return err
	}
	client := s.connectorTransports.Anonymous()
	// Each try builds its own client, whose pool nothing else uses. The client below gets
	// wrapping transports without CloseIdleConnections, so a copy keeps the pool's own.
	pool := *client
	defer pool.CloseIdleConnections()
	mcpAnswered := &mcpAnswer{base: client.Transport}
	answered := &lastAnswer{base: mcpAnswered}
	client.Transport = answered
	_, err = source.Discover(ctx, core.ResolvedBinding{Manifest: resolved, HTTP: client})
	if err == nil || mcpAnswered.answered() || answered.status() == http.StatusUnauthorized || answered.status() == http.StatusForbidden {
		return nil
	}
	// The caller went away: nothing was learnt about the server.
	if ctx.Err() != nil {
		return stack.Wrap(ctx.Err())
	}
	// The cause names hosts and addresses, and goes only to the log: one answer for every
	// failure of a kind, as customManifest gives for an endpoint egress refuses.
	recordFailure(ctx, err, "")
	if why, transient := transientFailure(err, mcpAnswered.failure(), answered.status()); transient {
		return unavailable(fmt.Sprintf("the endpoint %q %s, so the connector %q was not %s: try again",
			quote.Value(endpoint), why, quote.Value(manifest.ID), outcome)).
			Because("a custom connector's new endpoint failed for a time")
	}
	return invalidRequest(fmt.Sprintf("the endpoint %q did not answer as an MCP server, so the connector %q was not %s: "+
		"check the URL", quote.Value(endpoint), quote.Value(manifest.ID), outcome)).
		Because("a custom connector's new endpoint did not answer as an MCP server")
}

// transientFailure says how a try failed when the same request may pass later: no answer in
// time (the source's startup timeout or the client's), a connection refused or broken off
// before an answer, or an answer that asks for a retry, 429 (RFC 6585 section 4) or a 500, 502,
// 503 or 504 (RFC 9110 section 15.6). 501 and 505 say the server does not do what was asked, so
// they are not. failed is the error of the last request when it got no answer, nil when the
// last request was answered, and status the last answer. The last of the two decides, so a 404
// before a hang-up is a hang-up, and a 503 before a failure no case names is that failure, not
// transient. Only a canceled request leaves the answer before it to decide. Anything else, such
// as a last answer of 404 or 405, is a URL that is no MCP server.
func transientFailure(err, failed error, status int) (string, bool) {
	switch {
	case errors.Is(failed, context.DeadlineExceeded) || networkTimeout(failed) ||
		(failed == nil && status == 0 && errors.Is(err, context.DeadlineExceeded)):
		return "did not answer in time", true
	case errors.Is(failed, syscall.ECONNREFUSED):
		return "refused the connection", true
	case errors.Is(failed, syscall.ECONNRESET) || errors.Is(failed, syscall.EPIPE) ||
		errors.Is(failed, io.EOF) || errors.Is(failed, io.ErrUnexpectedEOF):
		return "closed the connection before it answered", true
	case failed != nil && !errors.Is(failed, context.Canceled):
		return "", false
	}
	switch status {
	case http.StatusTooManyRequests, http.StatusInternalServerError, http.StatusBadGateway,
		http.StatusServiceUnavailable, http.StatusGatewayTimeout:
		return fmt.Sprintf("answered %d", status), true
	}
	if status == 0 && errors.Is(err, context.DeadlineExceeded) {
		return "did not answer in time", true
	}
	return "", false
}

// networkTimeout is a network error that says it timed out, such as http.Client's Timeout.
func networkTimeout(err error) bool {
	var network net.Error
	return errors.As(err, &network) && network.Timeout()
}

// mcpAnswer notes whether any answer is one an MCP server gives: a 2xx whose Content-Type is
// application/json or text/event-stream, which a Streamable HTTP server must use (MCP
// 2025-11-25, Transports, «Sending Messages to the Server»). A server that answers initialize
// and then fails tools/list without a credential, or with a tool schema the source refuses, is
// still an MCP server, so the move is taken. The client's first request may be one an older
// server refuses (go-sdk sends server/discover before initialize), so any answer counts, not
// the first. A web page answers text/html, and a POST to one is mostly refused.
// It also keeps the error of the last request when that request got no answer, which
// transientFailure reads; a later answer clears it. The DELETE that ends a session is left out,
// as lastAnswer leaves it out.
type mcpAnswer struct {
	base   http.RoundTripper
	mu     sync.Mutex
	mcp    bool
	failed error
}

func (a *mcpAnswer) RoundTrip(request *http.Request) (*http.Response, error) {
	response, err := a.base.RoundTrip(request)
	if request.Method == http.MethodDelete {
		return response, err
	}
	if err != nil {
		a.mu.Lock()
		a.failed = core.CutByDeadline(request, err)
		a.mu.Unlock()
		return response, err
	}
	// An answer after a failure is the later word, as lastAnswer keeps it.
	a.mu.Lock()
	a.failed = nil
	a.mu.Unlock()
	media, _, _ := mime.ParseMediaType(response.Header.Get("Content-Type"))
	if response.StatusCode >= http.StatusOK && response.StatusCode < http.StatusMultipleChoices &&
		(media == "application/json" || media == "text/event-stream") {
		a.mu.Lock()
		a.mcp = true
		a.mu.Unlock()
	}
	return response, err
}

func (a *mcpAnswer) failure() error {
	a.mu.Lock()
	defer a.mu.Unlock()
	return a.failed
}

func (a *mcpAnswer) answered() bool {
	a.mu.Lock()
	defer a.mu.Unlock()
	return a.mcp
}

// forcedDeleteWait bounds a forced delete's reads of its grants, which go on after the caller
// hangs up and wait for each grant's credential lock without a limit of their own. It holds one
// wait behind a refresh that keeps the lock for its whole bound (the resolver's retrieveTimeout,
// 30 s), with room for the reads around it. A revoke batch shares one bound (revokeTimeout), and
// the store's delete gives up on a lock after the connection's lock_timeout.
const forcedDeleteWait = time.Minute

// forcedDeleteBudget returns the configured forcedDeleteWait, or the default when a Server literal
// left it zero.
func (s *Server) forcedDeleteBudget() time.Duration {
	if s.forcedDeleteWait > 0 {
		return s.forcedDeleteWait
	}
	return forcedDeleteWait
}

// forcedDeleteRanOut notes whether the bound of a delete's reads has passed, and logs it. A forced delete and an
// unforced one that waits for the lock share the bound.
func (s *Server) forcedDeleteRanOut(ctx, reads context.Context, connector string) bool {
	deadline, _ := reads.Deadline()
	if time.Now().Before(deadline) {
		return false
	}
	s.logger.WarnContext(ctx, "a connector delete gave up reading the connector's grants",
		"connector", quote.Value(connector), "wait", s.forcedDeleteBudget())
	return true
}

// errForcedDeleteWait is the answer to a forced delete whose reads ran out of time, before it
// changed anything.
func errForcedDeleteWait(connector string) APIError {
	return unavailable(fmt.Sprintf("the router could not read all connections of the connector with ID %q in time: try again", quote.Value(connector)))
}

// deleteEndedConsents deletes the consents of a connector that is deleted, whose grants were revoked, since no revoke
// could read the definitions after the delete. A delete that fails is logged and the connector's delete goes on.
func (s *Server) deleteEndedConsents(ctx context.Context, customerID, connectorID string, consents []store.ConnectorAuthorizationAttempt) {
	for _, consent := range consents {
		if err := s.store.ConnectorAuthorizationAttempts.Delete(ctx, customerID, consent.ID); err != nil &&
			!errors.Is(err, store.ErrNoAuthorizationAttempt) {
			s.logger.WarnContext(ctx, "could not delete a consent of a deleted connector", "connector", connectorID,
				"attempt", consent.ID, "error", err)
		}
	}
}

// deleteConnector deletes one of the caller's own definitions, refused while something uses
// it unless forced (store.ConnectorDefinitions.Delete).
func (s *Server) deleteConnector(ctx context.Context, request *deleteConnectorRequest) (*struct{}, error) {
	customerID, ok := CustomerFrom(ctx)
	if !ok {
		return nil, errMissingCustomer
	}
	if s.store == nil {
		return nil, errNoConnectors
	}
	// A forced delete also removes the definitions and the OAuth client that a revoke reads,
	// so the grants it drops are revoked before it.
	var deleted store.DeletedConnector
	var revoked []store.ConnectorConnection
	var held map[string]core.CredentialState
	var err error
	// The lock wait and grant reads share one deadline so all pre-revoke work stays within
	// forcedDeleteBudget. It is set when the delete waits for the lock.
	var deadline time.Time
	var innerErr error
	// locked is the part of the delete that runs under the exclusive OAuth client lock.
	var locked func() error
	if request.Force && strings.HasPrefix(request.ID, store.CustomPrefix) {
		locked = func() error {
			detached := context.WithoutCancel(ctx)
			reads, cancelReads := context.WithDeadline(detached, deadline)
			defer cancelReads()
			granted, listErr := s.store.ConnectorConnections.SelectGrantedOfCustomConnector(reads, customerID, request.ID)
			if listErr != nil {
				// A read that fails once the bound ran out is the same wait as one that ends late.
				if s.forcedDeleteRanOut(detached, reads, request.ID) {
					innerErr = errForcedDeleteWait(request.ID)
					return nil
				}
				innerErr = listErr
				return nil
			}
			// The delete removes the definitions a revoke reads, so a grant that one of the connector's consents holds
			// for its user to confirm is revoked with the stored ones, before it.
			unstored, consents := s.unconfirmedGrantsOf(reads, customerID, request.ID)
			deleteCtx := ctx
			// With no grant to revoke, the delete stays on the caller's context, so a caller who
			// hangs up still stops it.
			if len(granted) > 0 || len(unstored) > 0 {
				// We detach from request cancellation once grants are found so a caller disconnect cannot
				// leave grants live or the definition undeleted.
				ctx = detached
				var unread error
				held, unread = s.readRevocableGrants(reads, granted)
				// A grant left unread would lose its tokens to the delete and stay live at the
				// provider, so the delete is refused before it revokes anything.
				// The driver can fail a read at the deadline before reads says it is done.
				if s.forcedDeleteRanOut(ctx, reads, request.ID) {
					innerErr = errForcedDeleteWait(request.ID)
					return nil
				}
				if unread != nil {
					innerErr = unread
					return nil
				}
				revoked = s.revokeGrants(ctx, granted, held, afterConnectorDelete, unstored...)
				s.deleteEndedConsents(ctx, customerID, request.ID, consents)
				var cancelDelete context.CancelFunc
				deleteCtx, cancelDelete = context.WithTimeout(ctx, s.forcedDeleteBudget())
				defer cancelDelete()
			}
			deleted, innerErr = s.store.ConnectorDefinitions.Delete(deleteCtx, customerID, request.ID, true)
			return nil
		}
	} else if strings.HasPrefix(request.ID, store.CustomPrefix) {
		// The delete removes the definitions that a revoke reads, and the prune could not revoke the grants that the
		// consents of the connector's deleted connections hold without them, so the delete revokes them first. With no
		// such grant it takes no lock, as before.
		if unstored, _ := s.unconfirmedGrantsOf(ctx, customerID, request.ID); len(unstored) > 0 {
			locked = func() error {
				// A consent that held its grant while the delete waited for the lock is read again here, and so is a
				// use that appeared meanwhile.
				unstored, consents := s.unconfirmedGrantsOf(ctx, customerID, request.ID)
				inUse, useErr := s.store.ConnectorDefinitions.InUse(ctx, customerID, request.ID)
				if useErr != nil {
					innerErr = useErr
					return nil
				}
				deleteCtx := ctx
				// A delete that its uses refuse revokes nothing.
				if !inUse && len(unstored) > 0 {
					ctx = context.WithoutCancel(ctx)
					s.revokeGrants(ctx, nil, nil, afterConnectorDelete, unstored...)
					s.deleteEndedConsents(ctx, customerID, request.ID, consents)
					var cancelDelete context.CancelFunc
					deleteCtx, cancelDelete = context.WithTimeout(ctx, s.forcedDeleteBudget())
					defer cancelDelete()
				}
				deleted, innerErr = s.store.ConnectorDefinitions.Delete(deleteCtx, customerID, request.ID, false)
				return nil
			}
		}
	}
	if locked != nil {
		deadline = time.Now().Add(s.forcedDeleteBudget())
		lockCtx, cancelLock := context.WithDeadline(ctx, deadline)
		defer cancelLock()
		// We hold the exclusive OAuth client lock so active customer-client imports and consents
		// on customer clients or revoke_on_delete custom connectors finish before we list grants.
		// New matching imports and consents wait until the delete ends.
		err = s.store.ConnectorOAuthClients.WithOAuthClientLock(lockCtx, customerID, request.ID, locked)
		if err != nil {
			if endErr := contextEnded(ctx); endErr != nil {
				return nil, endErr
			}
			if s.forcedDeleteRanOut(ctx, lockCtx, request.ID) {
				s.logger.WarnContext(ctx, oauthClientLockTimeoutLog, "connector", quote.Value(request.ID), "error", err)
				return nil, errForcedDeleteWait(request.ID)
			}
			return nil, err
		}
		err = innerErr
	} else {
		deleted, err = s.store.ConnectorDefinitions.Delete(ctx, customerID, request.ID, false)
	}
	if err != nil {
		// The connections stay, so each one whose grant was just revoked must say so.
		s.markRevoked(ctx, revoked, held)
	}
	if errors.Is(err, store.ErrNoConnectorDefinition) {
		return nil, customConnectorNotFound(request.ID)
	}
	// 409: the request conflicts with the state of the resource, which the caller can change
	// and retry (RFC 9110 section 15.5.10), as a bound connection's delete is answered.
	if errors.Is(err, store.ErrConnectorDefinitionInUse) {
		return nil, connectorInUse(request.ID, deleted.Uses)
	}
	if err != nil {
		return nil, err
	}
	for _, connection := range deleted.Connections {
		s.connectionDeleted(ctx, customerID, connection, core.CredentialChange{})
	}
	return nil, nil
}

// connectorInUse is the refusal of an unforced delete of a connector uses still name: the
// connections by id and the bindings by config name and alias, usesNamed of each in the message
// and every one in Uses.
func connectorInUse(id string, uses store.ConnectorUses) APIError {
	var users []string
	listed := &apierr.ConnectorUses{}
	if len(uses.Connections) > 0 {
		connections := make([]string, 0, len(uses.Connections))
		for _, connection := range uses.Connections {
			connections = append(connections, fmt.Sprintf("%q", connection))
		}
		users = append(users, "the connections "+namedFew(connections))
	}
	for _, connection := range uses.Connections {
		listed.Connections = append(listed.Connections, apierr.ConnectorUseConnection{ID: connection})
	}
	if len(uses.Bindings) > 0 {
		bindings := make([]string, 0, len(uses.Bindings))
		for _, binding := range uses.Bindings {
			bindings = append(bindings, fmt.Sprintf("%q of the agent config %q", binding.Binding, binding.ConfigName))
			listed.Bindings = append(listed.Bindings, apierr.ConnectorUseBinding{ConfigName: binding.ConfigName, Binding: binding.Binding})
		}
		users = append(users, "the bindings "+namedFew(bindings))
	}
	failure := conflict(fmt.Sprintf("the connector with ID %q is in use by %s: remove them first or set force to true",
		quote.Value(id), strings.Join(users, " and by ")))
	failure.Uses = listed
	return failure
}

// namedFew is the first usesNamed of names, and how many more there are.
func namedFew(names []string) string {
	if len(names) <= usesNamed {
		return strings.Join(names, ", ")
	}
	return fmt.Sprintf("%s and %d more", strings.Join(names[:usesNamed], ", "), len(names)-usesNamed)
}

// customManifest is the manifest a custom MCP or http definition is stored as, or why it cannot be.
// kept says the endpoint is the stored one. The caller did not send it and cannot read it, so its
// refusal names no host.
func (s *Server) customManifest(ctx context.Context, sent CustomConnectorRequest, kept bool) (core.Manifest, error) {
	if (sent.Endpoint == "") == (sent.HTTP == nil) {
		return core.Manifest{}, stack.Wrap(errors.New("you must set exactly one of endpoint and http"))
	}
	known := slices.Sorted(maps.Keys(s.connectors.Schemes))
	for _, scheme := range sent.Schemes {
		if !slices.Contains(known, scheme) {
			if len(known) == 0 {
				return core.Manifest{}, stack.Wrap(errors.New("this deployment has no auth schemes"))
			}
			return core.Manifest{}, stack.Wrap(fmt.Errorf("the auth scheme %q is not available on this deployment: use one of \"%s\"",
				quote.Value(scheme), strings.Join(known, `", "`)))
		}
	}
	if sent.HTTP != nil {
		// Before the manifest's rules, so every base_url refused gets one answer.
		if err := core.CheckBaseURL(ctx, sent.HTTP.BaseURL); err != nil {
			return core.Manifest{}, err
		}
	}
	manifest, err := core.CustomManifest(sent.custom())
	if err != nil {
		return core.Manifest{}, err
	}
	if sent.HTTP != nil {
		return manifest, nil
	}
	// Last, since it resolves the host: the checks above cost nothing.
	if err := core.CheckPublicURL(ctx, endpointField, sent.Endpoint); err != nil {
		if kept {
			return core.Manifest{}, stack.Wrap(storedEndpointRefused{fmt.Sprintf("the stored endpoint of the connector with ID %q has no "+
				"public address now: send a new endpoint", quote.Value(sent.ID))})
		}
		return core.Manifest{}, err
	}
	return manifest, nil
}

// endpointField is the name of the endpoint in a request body.
const endpointField = "endpoint"

// storedEndpointRefused is the refusal of an endpoint the update kept, not one the caller sent.
type storedEndpointRefused struct{ message string }

func (e storedEndpointRefused) Error() string { return e.message }

// httpTools is sent as core's tools, field by field.
func httpTools(sent []CustomHTTPTool) []core.HTTPTool {
	tools := make([]core.HTTPTool, 0, len(sent))
	for _, tool := range sent {
		parameters := make(map[string]core.HTTPParameter, len(tool.Parameters))
		for name, parameter := range tool.Parameters {
			parameters[name] = core.HTTPParameter{Type: parameter.Type, Description: parameter.Description, Required: parameter.Required}
		}
		tools = append(tools, core.HTTPTool{Name: tool.Name, Description: tool.Description, Method: tool.Method,
			Path: tool.Path, Parameters: parameters, ReadOnly: tool.ReadOnly})
	}
	return tools
}

// toConnector is the part of a stored definition a caller is shown. Each field is
// copied by name, so a field added to the manifest stays hidden until it is added here.
// publicURL is the router's, which an oauth2_code connector's redirect URI is built from as a
// consent builds it (connectorCallbackURL).
func toConnector(definition store.ConnectorDefinition, publicURL string, operatorClientOffered OperatorClientOffered) Connector {
	manifest := definition.Manifest
	inputs := make([]ConnectorInput, 0, len(manifest.Inputs))
	for _, in := range manifest.Inputs {
		inputs = append(inputs, ConnectorInput{Name: in.Name, Label: in.Label, Description: in.Description,
			Enum: in.Enum, Pattern: in.Pattern, Default: in.Default, Optional: in.Optional})
	}
	custom := definition.CustomerID != store.BuiltinCustomer
	registrations := make([]ConnectorClientRegistrationMethod, 0, len(manifest.Client.Registration))
	for _, registration := range manifest.Client.Registration {
		if registration == core.ClientOperator && (custom || operatorClientOffered == nil || !operatorClientOffered(manifest)) {
			continue
		}
		registrations = append(registrations, ConnectorClientRegistrationMethod(registration))
	}
	var setup *ConnectorSetup
	if manifest.Setup.URL != "" || len(manifest.Setup.Steps) > 0 {
		setup = &ConnectorSetup{URL: manifest.Setup.URL, Steps: make([]ConnectorSetupStep, 0, len(manifest.Setup.Steps))}
		for _, step := range manifest.Setup.Steps {
			setup.Steps = append(setup.Steps, ConnectorSetupStep{Title: step.Title, Description: step.Description})
		}
	}
	var redirectURI string
	if slices.Contains(manifest.Schemes, oauth2code.Name) {
		redirectURI = connectorCallbackURL(publicURL)
	}
	sources := make([]ConnectorSource, 0, len(manifest.ToolSources))
	for _, source := range manifest.ToolSources {
		shown := ConnectorSource{Kind: ConnectorSourceKind(source.Kind)}
		if custom {
			shown.ReadOnly, shown.ReadOnlyTools = !source.SendsOut(), slices.Clone(source.ReadOnlyTools)
		}
		sources = append(sources, shown)
	}
	var sandbox *ConnectorSandbox
	if manifest.Sandbox != nil {
		sandbox = &ConnectorSandbox{Env: manifest.Sandbox.Env, Hosts: slices.Clone(manifest.Sandbox.Hosts)}
	}
	var providerApp *ConnectorProviderAppFields
	if manifest.ReadsProviderAppEvents() {
		text := manifest.ProviderApp
		providerApp = &ConnectorProviderAppFields{
			VerifyToken: manifest.Channel.Handshake == core.HandshakeHubChallenge,
			IDLabel:     text.IDLabel, IDDescription: text.IDDescription,
			SecretLabel: text.SecretLabel, SecretDescription: text.SecretDescription,
		}
		providerApp.EventsURLPrefix = providerAppEventsURLPrefix(publicURL, definition.ID)
	}
	shown := Connector{
		Sandbox:     sandbox,
		ProviderApp: providerApp,
		Setup:       setup,
		RedirectURI: redirectURI,
		ID:          definition.ID,
		Revision:    definition.Revision,
		Name:        definition.Name,
		Category:    definition.Category,
		Description: definition.Description,
		Custom:      custom,
		Channel:     manifest.IsChannel(),
		Schemes:     append([]string{}, manifest.Schemes...),
		Inputs:      inputs,
		Scopes:      append([]string{}, manifest.Scopes.List...),
		ToolSources: sources,
		Sources:     sources,
		Client: ConnectorClient{
			Registration: registrations,
			AuthMethod:   ConnectorClientAuthMethod(manifest.Client.AuthMethod),
			Alg:          manifest.Client.Alg,
		},
		SyncHash:  definition.SyncHash,
		CreatedAt: definition.CreatedAt,
	}
	shown.ScopesNarrowable = manifest.Scopes.Narrowable
	for _, owner := range manifest.AllowedOwners() {
		shown.Owners = append(shown.Owners, ConnectionOwnerType(owner))
	}
	// A built-in's protections stay with the router, as its capture rules and limits do.
	if custom {
		shown.Sensitive, shown.OwnerEmail, shown.Identity = manifest.Sensitive, manifest.OwnerEmail, slices.Clone(manifest.Identity)
		shown.RevokeOnDelete, shown.RateLimitPer = manifest.RevokeOnDelete, ConnectorRateLimitScope(manifest.RateLimit.Per)
		shown.RefreshTTLSeconds = int(time.Duration(manifest.Refresh.RefreshTTL) / time.Second)
	}
	return shown
}

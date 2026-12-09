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

var errNoConnectors = notConfigured("connectors", "connector definitions are not available: no database configured")

// errNoCustomConnector answers a delete of an id the app has no custom connector under. A
// built-in is answered the same, since an app cannot delete one.
var errNoCustomConnector = notFound("the app has no custom connector with this id; a built-in cannot be deleted")

// usesNamed is how many connections and how many bindings a refused delete names, the rest
// counted. Ten keeps the message a line a person reads; it is not measured.
const usesNamed = 10

// Connector is one connector as the catalog shows it: only what a caller chooses between, never
// what the router reads to connect. A custom connector's endpoint stays out too, since an MCP URL
// or an http API's base URL can carry a secret in its path. A custom connector also shows the
// protections the app set, so a client can send them back: read_only and read_only_tools come
// back on its tool source, the others at the top level.
type Connector struct {
	ID          string                      `json:"id" doc:"Unique among the built-ins and the app's own. A custom definition's starts with custom_, and a built-in's never does."`
	Revision    int                         `json:"revision" readOnly:"true" doc:"The manifest's revision. A connection is created from the newest one and keeps reading it until it is reconnected."`
	Name        string                      `json:"name"`
	Category    string                      `json:"category,omitempty"`
	Description string                      `json:"description,omitempty"`
	Custom      bool                        `json:"custom" readOnly:"true" doc:"The app's own definition rather than a built-in."`
	Schemes     []string                    `json:"schemes" doc:"How a connection may authenticate, such as oauth2_code."`
	Inputs      []ConnectorInput            `json:"inputs" doc:"What a connection is created with, such as a region or a shop."`
	Scopes      []string                    `json:"scopes" doc:"The scopes a consent asks for."`
	ToolSources []ConnectorSource           `json:"tool_sources" required:"false" nullable:"false" doc:"How the connector's tools are reached, one entry per source, by kind only: never a URL, a path or a credential. A custom connector made from an endpoint is mcp, one made from http is http."`
	Sources     []ConnectorSource           `json:"sources" nullable:"false" deprecated:"true" doc:"Deprecated: use tool_sources, which has the same value. This old name will be removed."`
	Client      ConnectorClient             `json:"client"`
	Setup       *ConnectorSetup             `json:"setup,omitempty" doc:"What a person does at the provider before the first consent, such as registering an OAuth client. Absent when the manifest says nothing."`
	RedirectURI string                      `json:"redirect_uri,omitempty" readOnly:"true" format:"uri" doc:"The redirect URI an OAuth client registered for this connector has to list: where every consent of this deployment sends the browser back to, ROUTER_PUBLIC_URL followed by /v1/agents/connectors/oauth/callback. Only on a connector that connects with oauth2_code, and absent when ROUTER_PUBLIC_URL is not set, since no consent can start then."`
	Channel     bool                        `json:"channel" readOnly:"true" doc:"The connector is an inbound channel: its manifest reads messages a provider delivers to the router, which agents answer. A block that reads only signals, such as Slack with a user token, is not one. A dashboard warns on it before a delete that would end those replies."`
	Sandbox     *ConnectorSandbox           `json:"sandbox,omitempty" readOnly:"true" doc:"How code in an agent's sandbox calls the provider's API with a connection's credential without holding it. Absent when the connector offers no such access."`
	ProviderApp *ConnectorProviderAppFields `json:"provider_app,omitempty" readOnly:"true" doc:"The customer's own provider app, which signs this channel's events. Put its id and signing secret on the connector's OAuth client as provider_app_id and signing_secret, then point the provider at events_url_prefix followed by the id. Absent when the connector is not a channel, or when its events are signed with the operator's secret, as Slack's are."`
	SyncHash    string                      `json:"sync_hash,omitempty" readOnly:"true" doc:"The fingerprint of the file the CLI last synced onto this connector. Absent on a built-in, and on a connector that was never synced or was written since by anything that is not a sync."`
	CreatedAt   time.Time                   `json:"created_at" readOnly:"true" doc:"When this revision was stored."`
	BoundBy     *[]ConnectorBindingUse      `json:"bound_by,omitempty" readOnly:"true" maxItems:"100" doc:"The bindings of the app's agent configs that name this connector, by config name and then alias, at most 100. A forced delete leaves them in place, naming a connector that no longer exists, so read them before one. Only on a get of one connector, never in the list. Absent when no config binds it."`

	Sensitive         bool                    `json:"sensitive,omitempty" doc:"If true, the connector's tools read private data. Shown only on a custom connector."`
	OwnerEmail        bool                    `json:"owner_email,omitempty" doc:"If true, a user's first consent must sign in with the email you gave for that user. Shown only on a custom connector."`
	Identity          []string                `json:"identity,omitempty" nullable:"false" doc:"The claims of the id_token that make the account id, in order. Shown only on a custom connector."`
	RevokeOnDelete    bool                    `json:"revoke_on_delete,omitempty" doc:"If true, deleting a connection revokes its grant at the provider. Shown only on a custom connector."`
	RefreshTTLSeconds int                     `json:"refresh_ttl_seconds,omitempty" doc:"How long a refresh token lives, in seconds. Shown only on a custom connector."`
	RateLimitPer      ConnectorRateLimitScope `json:"rate_limit_per,omitempty" doc:"The calls that pause after the provider answers 429. app pauses every connection of the app, tenant every connection with the same first identity claim, and user every connection to the same account. Without identity, tenant and user pause only the connection that got the 429. Shown only on a custom connector."`
}

// ConnectorBindingUse is one binding of an agent config that names a connector.
type ConnectorBindingUse struct {
	ConfigId   string `json:"config_id" doc:"The agent config's id."`
	ConfigName string `json:"config_name" doc:"The agent config's name."`
	Name       string `json:"name" doc:"The alias the config binds the connector under."`
}

func (*ConnectorBindingUse) TransformSchema(_ huma.Registry, schema *huma.Schema) *huma.Schema {
	schema.Description = "A binding of an agent config that names a connector."
	return schema
}

// boundByLimit is the most bindings a connector's get shows (Connector.BoundBy).
const boundByLimit = 100

// ConnectorSource is one source of a connector's tools, as the catalog shows it.
type ConnectorSource struct {
	Kind          ConnectorSourceKind `json:"kind"`
	ReadOnly      bool                `json:"read_only,omitempty" doc:"If true, the router treats every tool the source lists, now and later, as one that only reads. Shown only on a custom connector."`
	ReadOnlyTools []string            `json:"read_only_tools,omitempty" nullable:"false" doc:"The tools of the source that only read, by name. Shown only on a custom connector."`
}

func (*ConnectorSource) TransformSchema(_ huma.Registry, schema *huma.Schema) *huma.Schema {
	schema.Description = "One way a connector's tools are reached: its kind, and on a custom connector which tools only read. " +
		"Never a URL, a path or a credential."
	schema.AdditionalProperties = false
	return schema
}

// ConnectorSourceKind is how a source reaches a connector's tools (core.SourceKindMCP and
// core.SourceKindHTTP).
type ConnectorSourceKind string

func (ConnectorSourceKind) Schema(registry huma.Registry) *huma.Schema {
	ref := namedEnum(registry, "ConnectorSourceKind",
		"mcp is an MCP server that lists the tools, http an HTTP API whose tools the manifest lists.",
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
		"Which connections pause together after the provider answers 429. app is every connection of the app, "+
			"tenant every connection with the same first identity claim, and user every connection to the same account. "+
			"Without identity, tenant and user pause only the connection that got the 429.",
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
	Env   string   `json:"env" doc:"The env var code in the sandbox reads, such as GITHUB_TOKEN. Its value is a placeholder: the sandbox's egress puts the connection's credential in its place, only in a request header and only to one of hosts."`
	Hosts []string `json:"hosts" nullable:"false" doc:"The hosts a request may carry the credential to: an exact host, or *. and a domain for the domain and every name under it."`
}

func (*ConnectorSandbox) TransformSchema(_ huma.Registry, schema *huma.Schema) *huma.Schema {
	schema.Description = "How code in an agent's sandbox reaches the provider's API with a connection's credential."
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
	EventsURLPrefix   string `json:"events_url_prefix,omitempty" format:"uri" doc:"The URL your provider app delivers events to, without the app's id: ROUTER_PUBLIC_URL followed by /v1/connectors/events/{id}/, where {id} is the connector id. Add your provider_app_id at the end. For a Meta app this is the webhook Callback URL. Absent when ROUTER_PUBLIC_URL is not set."`
	VerifyToken       bool   `json:"verify_token" doc:"True when the provider checks the events URL with a verify token before it delivers events, as Meta does for a webhook. Enter your provider_app_id as the token."`
	IDLabel           string `json:"id_label,omitempty" doc:"How the provider names the app's id, such as Meta App ID. Absent when the manifest says nothing."`
	IDDescription     string `json:"id_description,omitempty" doc:"Where a person finds the app's id at the provider. Absent when the manifest says nothing."`
	SecretLabel       string `json:"secret_label,omitempty" doc:"How the provider names the secret it signs the app's events with, such as Meta App Secret. Absent when the manifest says nothing."`
	SecretDescription string `json:"secret_description,omitempty" doc:"Where a person finds that secret at the provider. Absent when the manifest says nothing."`
}

func (*ConnectorProviderAppFields) TransformSchema(_ huma.Registry, schema *huma.Schema) *huma.Schema {
	schema.Description = "The customer's own provider app a channel's events are verified with."
	schema.AdditionalProperties = false
	return schema
}

// ConnectorSetup is a provider's setup page and the steps a person takes there, as a dashboard
// shows them beside the form a client is pasted into.
type ConnectorSetup struct {
	URL   string               `json:"url,omitempty" format:"uri" doc:"Where the steps start, a page of the provider's."`
	Steps []ConnectorSetupStep `json:"steps" nullable:"false" doc:"In order."`
}

func (*ConnectorSetup) TransformSchema(_ huma.Registry, schema *huma.Schema) *huma.Schema {
	schema.Description = "What a person does at the provider before the first consent."
	schema.AdditionalProperties = false
	return schema
}

// ConnectorSetupStep is one step of a provider's setup.
type ConnectorSetupStep struct {
	Title       string `json:"title"`
	Description string `json:"description"`
}

func (*ConnectorSetupStep) TransformSchema(_ huma.Registry, schema *huma.Schema) *huma.Schema {
	schema.Description = "One step of a provider's setup."
	schema.AdditionalProperties = false
	return schema
}

func (*Connector) TransformSchema(_ huma.Registry, schema *huma.Schema) *huma.Schema {
	schema.Description = "A connector: an account elsewhere an agent may reach, built in or the " +
		"app's own. Only what a caller chooses between is shown. Endpoints, how an account is " +
		"recognised, refresh and rate limits stay with the router."
	return schema
}

// ConnectorInput is one value a connection is created with.
type ConnectorInput struct {
	Name        string   `json:"name"`
	Label       string   `json:"label,omitempty" doc:"How a form names the input, such as Phone number ID. Absent when the manifest says nothing: then name is shown."`
	Description string   `json:"description,omitempty" doc:"Where a person finds the value at the provider. Absent when the manifest says nothing."`
	Enum        []string `json:"enum,omitempty" doc:"The values it may take. Absent when a pattern decides."`
	Pattern     string   `json:"pattern,omitempty" doc:"A regular expression the whole value must match."`
	Default     string   `json:"default,omitempty" doc:"Used when the connection gives no value. An input without a default is required, unless optional is true."`
	Optional    bool     `json:"optional,omitempty" doc:"If true, a connection can be created without this input. Such a connection has no value for it."`
}

// ConnectorClient is how the OAuth client a connection uses is registered, and how that client
// authenticates.
type ConnectorClient struct {
	Registration []ConnectorClientRegistrationMethod `json:"registration,omitempty" uniqueItems:"true" doc:"The client registration mechanisms the connector allows, tried as the scheme orders them. Empty when the connector needs no OAuth client."`
	AuthMethod   ConnectorClientAuthMethod           `json:"auth_method,omitempty"`
	// The algorithms core.Manifest.Validate accepts (assertionAlgs in
	// internal/connectors/core/manifest.go).
	Alg string `json:"alg,omitempty" enum:"RS256,PS256" doc:"How a private_key_jwt assertion is signed, and set only for it."`
}

func (*ConnectorClient) TransformSchema(_ huma.Registry, schema *huma.Schema) *huma.Schema {
	schema.Description = "How the OAuth client a connection uses is registered, and how the client " +
		"authenticates at the token endpoint."
	schema.AdditionalProperties = false
	return schema
}

// ConnectorClientRegistrationMethod is one way an OAuth client is registered.
type ConnectorClientRegistrationMethod string

func (ConnectorClientRegistrationMethod) Schema(registry huma.Registry) *huma.Schema {
	return namedEnum(registry, "ConnectorClientRegistrationMethod",
		"operator is this deployment's own client, customer one the app registered, managed "+
			"one the router created for the app (PUT /v1/agents/connectors/{id}/provider-app), "+
			"dcr one registered on the fly (RFC 7591) and cimd one named by a metadata document.",
		string(core.ClientOperator), string(core.ClientCustomer), string(core.ClientManaged), string(core.ClientDCR), string(core.ClientCIMD))
}

// ConnectorClientAuthMethod is how an OAuth client authenticates at the token endpoint.
type ConnectorClientAuthMethod string

func (ConnectorClientAuthMethod) Schema(registry huma.Registry) *huma.Schema {
	return namedEnum(registry, "ConnectorClientAuthMethod",
		"How the OAuth client authenticates at the token endpoint, as the IANA OAuth token "+
			"endpoint authentication methods registry spells it.",
		string(core.AuthNone), string(core.AuthClientSecretPost), string(core.AuthClientSecretBasic),
		string(core.AuthPrivateKeyJWT), string(core.AuthTLSClientAuth))
}

// ConnectorPage is a page of connectors.
type ConnectorPage struct {
	Items      []Connector `json:"items"`
	HasMore    bool        `json:"has_more"`
	NextCursor *string     `json:"next_cursor,omitempty" doc:"Pass as cursor for the next page, with the same q. Absent on the last one."`
}

// CustomConnectorRequest is a custom MCP server or HTTP API for the app's agents to connect to.
//
// Its limits are core's (core.CustomIDPattern and the rest) and the store's for the sync hash,
// which TransformSchema writes into the schema, so an imported definition is held to the same
// ones. The schemes have no count: each must be a registered one and none may repeat, which
// bounds them.
type CustomConnectorRequest struct {
	ID          string           `json:"id" doc:"Starts with custom_, which no built-in does, so a custom definition never stands in for one. Creating an id that exists stores the next revision, unless the newest already says the same."`
	Name        string           `json:"name" minLength:"1"`
	Category    string           `json:"category,omitempty"`
	Description string           `json:"description,omitempty"`
	Endpoint    string           `json:"endpoint,omitempty" doc:"The MCP server, over Streamable HTTP: a public https URL without userinfo, query or fragment. An address on a private network, loopback or link-local is refused. Set this or http, not both."`
	HTTP        *CustomHTTPAPI   `json:"http,omitempty" doc:"An HTTP API whose tools the connector lists itself, in place of an MCP server. Set this or endpoint, not both."`
	Schemes     []string         `json:"schemes" minItems:"1" doc:"How a connection may authenticate. Each must be a scheme this deployment has, except oauth2_client_credentials, which a custom connector cannot use: it needs a token endpoint a custom connector cannot set."`
	Scopes      []string         `json:"scopes,omitempty" uniqueItems:"true" doc:"The scopes a consent asks for, each an RFC 6749 scope token."`
	Client      *ConnectorClient `json:"client,omitempty"`
	SyncHash    string           `json:"sync_hash,omitempty" doc:"The fingerprint of the file this definition was synced from, which the connector then carries. Absent for a write that is no sync: the connector then carries none. Sending a definition the newest revision already says with another hash stores no new revision and records the hash on that one."`

	CheckChanges bool `json:"check_changes,omitempty" doc:"Refuse the create, with unsynced_changes (409), when the newest revision of the id carries no sync_hash, because no sync wrote it, and says something else than this definition: a sync would write over an edit made outside it, in the dashboard, say. The same definition is not refused. Omitted, the create stores the next revision, as a sync that means to write over the edit wants."`

	Sensitive         bool                    `json:"sensitive,omitempty" doc:"If true, the connector's tools read private data. An agent config that binds it cannot also grant a tool that may send data out, unless a person approves each call of that tool. A config saved before you turn it on is kept, but opens no session while it breaks this rule. If you do not send it, the connector is not sensitive."`
	OwnerEmail        bool                    `json:"owner_email,omitempty" doc:"If true, a user's first consent must sign in with the email your backend gave for that user. Any other account is refused and nothing is stored. The check trusts the provider to verify emails: an id_token without email_verified is accepted. Needs oauth2_code in schemes and openid in scopes."`
	Identity          []string                `json:"identity,omitempty" uniqueItems:"true" doc:"The claims of the id_token that make the account id, in order, such as sub. A reconnect that signs in to another account is refused. Needs oauth2_code in schemes and openid in scopes."`
	ReadOnly          bool                    `json:"read_only,omitempty" doc:"If true, every tool of the MCP server only reads. Set it for a sensitive connector whose tools never write, so an agent config can grant them. The router trusts every tool the server lists, now and later, so set it only for a server you control. Only with endpoint. If you do not send it, the connector's tools may write."`
	ReadOnlyTools     []string                `json:"read_only_tools,omitempty" uniqueItems:"true" doc:"The tools of the MCP server that only read, by name, for a server that also has tools that write. Only with endpoint, and not with read_only."`
	RevokeOnDelete    bool                    `json:"revoke_on_delete,omitempty" doc:"If true, deleting a connection, its user, the app's OAuth client or the connector revokes the grant at the provider's revocation_endpoint (RFC 8414). Needs oauth2_code in schemes."`
	RefreshTTLSeconds int                     `json:"refresh_ttl_seconds,omitempty" minimum:"1" doc:"How long a refresh token lives, in seconds, counted from each time the provider issues one. Needs oauth2_code in schemes. If you do not send it, a connection does not know when its refresh token expires."`
	RateLimitPer      ConnectorRateLimitScope `json:"rate_limit_per,omitempty" doc:"The calls that pause after the provider answers 429. app pauses every connection of the app, tenant every connection with the same first identity claim, and user every connection to the same account. Without identity, tenant and user pause only the connection that got the 429. Calls stay paused until the Retry-After time passes. If you do not send it, a 429 pauses no call."`
}

func (*CustomConnectorRequest) TransformSchema(_ huma.Registry, schema *huma.Schema) *huma.Schema {
	schema.Description = "A custom MCP server or HTTP API for the app's agents to connect to. An unknown " +
		"field is refused rather than ignored."
	schema.AdditionalProperties = false
	properties := schema.Properties
	properties["id"].Pattern, properties["id"].PatternDescription = core.CustomIDPattern, core.CustomIDPatternDescription
	properties["name"].MaxLength = new(core.CustomNameMaxLength)
	properties["category"].MaxLength = new(core.CustomCategoryMaxLength)
	properties["description"].MaxLength = new(core.CustomDescriptionMaxLength)
	properties["endpoint"].MaxLength = new(core.CustomEndpointMaxLength)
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
	BaseURL string           `json:"base_url" maxLength:"2048" doc:"The API the tools call, each at its path under it: a public https URL without userinfo, query or fragment. An address on a private network, loopback or link-local is refused. Never shown once stored."`
	Tools   []CustomHTTPTool `json:"tools" nullable:"false" minItems:"1" maxItems:"128" doc:"At least one and at most 128, each name once."`
}

func (*CustomHTTPAPI) TransformSchema(_ huma.Registry, schema *huma.Schema) *huma.Schema {
	schema.Description = "An HTTP API a custom connector calls, and the tools it offers an agent."
	schema.AdditionalProperties = false
	return schema
}

// CustomHTTPTool is one tool of an http connector (core.HTTPTool). Its methods and parameter
// types are core's (httpMethods and httpParameterTypes in internal/connectors/core/http_tools.go).
type CustomHTTPTool struct {
	Name        string                         `json:"name" pattern:"^[A-Za-z0-9_-]{1,63}$" doc:"1 to 63 letters, digits, _ or -. The model is offered it after the binding's name and __."`
	Description string                         `json:"description" maxLength:"1000" doc:"What the tool does, which the model reads to know when to use it. Up to 1000 bytes."`
	Method      string                         `json:"method" enum:"GET,HEAD,POST,PUT,PATCH,DELETE"`
	Path        string                         `json:"path" maxLength:"2048" doc:"Under base_url, starting with /, without a query or fragment. Each {name} in it is the parameter of that name, which must be required."`
	Parameters  map[string]CustomHTTPParameter `json:"parameters,omitempty" maxProperties:"64" doc:"The values the model gives, by name, up to 64. A parameter not in the path goes into the query of a GET, HEAD or DELETE and into a JSON body otherwise. A name a client reads as a method override, such as _method or X-HTTP-Method-Override, is refused."`
	ReadOnly    bool                           `json:"read_only,omitempty" doc:"The tool only reads. Only a GET or HEAD tool may say so."`
}

func (*CustomHTTPTool) TransformSchema(_ huma.Registry, schema *huma.Schema) *huma.Schema {
	schema.Description = "One tool of an http connector: one request, whose method and path are fixed."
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
	Required    bool   `json:"required,omitempty" doc:"The model must give it. A parameter in the path must be required."`
}

func (*CustomHTTPParameter) TransformSchema(_ huma.Registry, schema *huma.Schema) *huma.Schema {
	schema.Description = "One value the model gives an http tool."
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
	Q string `query:"q" maxLength:"120" doc:"Keeps the connectors whose id, name, category or description holds this, ignoring case."`
	// 200 and 25 are store.ConnectorDefinitionLimit's.
	Limit  int    `query:"limit" minimum:"1" maximum:"200" doc:"Up to 200. Omitted is 25."`
	Cursor string `query:"cursor" doc:"The next_cursor of the previous page. Omitted is the first page."`
}

type listConnectorsResponse struct {
	Body ConnectorPage
}

type getConnectorRequest struct {
	ID string `path:"id" doc:"The connector, such as slack or custom_crm."`
}

type deleteConnectorRequest struct {
	ID    string `path:"id" doc:"The app's custom connector, such as custom_crm."`
	Force bool   `query:"force" doc:"Delete it even while connections or agent config bindings use it. Its connections are deleted with it, and the bindings are left in place, naming a connector that no longer exists."`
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
		Summary:     "List or search connectors",
		Description: "The built-ins first, then the app's own, each by id and at its newest " +
			"revision. `q` keeps the ones whose id, name, category or description holds it.\n\n" +
			"Server-side only: it needs a server-side token, so it cannot be reached from an " +
			"end user's device.",
		Responses: map[string]*huma.Response{"200": {Description: "A page of connectors"}},
		Errors:    []int{http.StatusBadRequest, http.StatusUnauthorized, http.StatusForbidden},
	}, s.listConnectors))
	route.Get("/agents/connectors/{id}", apirouting.LegacyHumaController(huma.Operation{
		OperationID: "getConnector",
		Summary:     "Read a connector",
		Description: "A built-in or one of the app's own, at its newest revision. Another " +
			"app's custom connector is not found.\n\n" +
			"Server-side only: it needs a server-side token, so it cannot be reached from an " +
			"end user's device.",
		Responses: map[string]*huma.Response{"200": {Description: "The connector"}},
		Errors:    []int{http.StatusBadRequest, http.StatusUnauthorized, http.StatusForbidden, http.StatusNotFound},
	}, s.getConnector))
	route.Post("/agents/connectors", apirouting.LegacyHumaController(huma.Operation{
		OperationID: "createConnector",
		Summary:     "Add a custom connector",
		Description: "Stores a custom MCP server, or an HTTP API and its tools, as one of the app's connectors. Sending an " +
			"id the app already has stores its next revision; sending the same definition again " +
			"changes nothing. New sessions read sensitive, read_only and read_only_tools from the " +
			"new revision at once, and so does the catalog for category and description. A connection " +
			"reads the other fields when it reconnects. A built-in cannot be changed this way.\n\n" +
			"An MCP endpoint that is new, on a first revision or a changed one, is tried first: " +
			"the router opens an MCP session with it, with no credential. A server that does not " +
			"answer as an MCP server is refused with a 400 and nothing is stored; one that answers " +
			"401 or 403 is taken. A server that does not answer in time, refuses or closes the " +
			"connection, or answers 429, 500, 502, 503 or 504 is refused with a 503 unavailable, and the same request can " +
			"pass later.\n\n" +
			"Server-side only: it needs a server-side token, so it cannot be reached from an " +
			"end user's device.",
		Responses: map[string]*huma.Response{"200": {Description: "The connector as stored"}},
		Errors:    []int{http.StatusBadRequest, http.StatusUnauthorized, http.StatusForbidden, http.StatusServiceUnavailable},
	}, s.createConnector))
	route.Delete("/agents/connectors/{id}", apirouting.LegacyHumaController(huma.Operation{
		OperationID:   "deleteConnector",
		Summary:       "Delete a custom connector",
		DefaultStatus: http.StatusNoContent,
		Description: "Deletes one of the app's own connectors, every revision of it, with the " +
			"app's OAuth client for it. A built-in cannot be deleted and is not found. A " +
			"connector a live connection was made from, or an agent config binds, is refused " +
			"with a 409 naming them, unless force is set: then its connections are deleted as a " +
			"forced connection delete deletes one, credentials dropped at once, and the " +
			"bindings are left in place: a get of the connector names them in bound_by. With revoke_on_delete, a forced delete first revokes " +
			"each connection's grant at the provider. Every forced delete first reads which " +
			"grants to revoke. If that read fails, it changes nothing and answers 500, even when " +
			"no revision sets revoke_on_delete. If it cannot read every grant in time, it " +
			"changes nothing and answers 503: try again. A connection whose tokens cannot be read " +
			"blocks it with a 500: delete that connection first, then the connector. That delete " +
			"revokes nothing, so the provider keeps the grant. If an agent config binds the " +
			"connection, delete it with force=true. The same id may be created again, from " +
			"revision 1.\n\n" +
			"Server-side only: it needs a server-side token, so it cannot be reached from an " +
			"end user's device.",
		Responses: map[string]*huma.Response{"204": {Description: "The connector is deleted"}},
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
		listed.Items = append(listed.Items, toConnector(definition, s.publicURL))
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
		return nil, notFound("no such connector")
	}
	if err != nil {
		return nil, err
	}
	uses, err := s.store.ConnectorDefinitions.BindingUses(ctx, customerID, request.ID, boundByLimit)
	if err != nil {
		return nil, err
	}
	shown := toConnector(definition, s.publicURL)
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
	manifest, err := s.customManifest(ctx, request.Body)
	if err != nil {
		return nil, invalidRequest(err.Error())
	}
	if manifest.ID == store.StreamSource {
		return nil, invalidRequest(store.StreamSource + " is the source of the router's own events, which no connector may be named")
	}
	if err := s.tryNewEndpoint(ctx, customerID, manifest); err != nil {
		return nil, err
	}
	// Every refusal a caller can cause is above, so what the store refuses here is a bug.
	definition, err := s.store.ConnectorDefinitions.ReviseSynced(ctx, customerID, manifest, request.Body.SyncHash,
		request.Body.CheckChanges)
	if errors.Is(err, store.ErrChangedOutsideSync) {
		return nil, errChangedOutsideSync
	}
	if err != nil {
		return nil, err
	}
	return &connectorResponse{Body: toConnector(definition, s.publicURL)}, nil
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
		return unavailable(fmt.Sprintf("endpoint %q %s, so %s was not %s: try again",
			quote.Value(endpoint), why, manifest.ID, outcome)).
			Because("a custom connector's new endpoint failed for a time")
	}
	return invalidRequest(fmt.Sprintf("endpoint %q did not answer as an MCP server, so %s was not %s: "+
		"check the URL", quote.Value(endpoint), manifest.ID, outcome)).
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
		a.failed = err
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
// 30 s), with room for the reads around it. Each revoke has its own bound (revokeTimeout), and
// the store's delete gives up on a lock after the connection's lock_timeout.
const forcedDeleteWait = time.Minute

// forcedDeleteRanOut notes whether the bound of a forced delete's reads has passed, and logs it.
func (s *Server) forcedDeleteRanOut(ctx, reads context.Context, connector string) bool {
	deadline, _ := reads.Deadline()
	if time.Now().Before(deadline) {
		return false
	}
	s.logger.WarnContext(ctx, "a forced connector delete gave up reading the connector's grants",
		"connector", connector, "wait", s.forcedDeleteWait)
	return true
}

// errForcedDeleteWait is the answer to a forced delete whose reads ran out of time, before it
// changed anything.
func errForcedDeleteWait(connector string) APIError {
	return unavailable(fmt.Sprintf("the connections of the connector with ID %q could not all be read just now: try again", connector))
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
	var revoked []store.ConnectorConnection
	var held map[string]core.CredentialState
	if request.Force {
		detached := context.WithoutCancel(ctx)
		reads, cancel := context.WithTimeout(detached, s.forcedDeleteWait)
		defer cancel()
		granted, err := s.store.ConnectorConnections.SelectGrantedOfCustomConnector(reads, customerID, request.ID)
		if err != nil {
			// A read that fails once the bound ran out is the same wait as one that ends late.
			if s.forcedDeleteRanOut(detached, reads, request.ID) {
				return nil, errForcedDeleteWait(request.ID)
			}
			return nil, err
		}
		// With no grant to revoke, the delete stays on the caller's context, so a caller who
		// hangs up still stops it.
		if len(granted) > 0 {
			// A forced delete that revokes runs to the end once it starts, even when the caller
			// hangs up. If it stopped part way, some grants would stay live at the provider after
			// the delete dropped their tokens.
			ctx = detached
			var unread error
			held, unread = s.readRevocableGrants(reads, granted)
			// A grant left unread would lose its tokens to the delete and stay live at the
			// provider, so the delete is refused before it revokes anything.
			// The driver can fail a read at the deadline before reads says it is done.
			if s.forcedDeleteRanOut(ctx, reads, request.ID) {
				return nil, errForcedDeleteWait(request.ID)
			}
			if unread != nil {
				return nil, unread
			}
			revoked = s.revokeGrants(ctx, granted, held, "connector_delete")
		}
	}
	deleted, err := s.store.ConnectorDefinitions.Delete(ctx, customerID, request.ID, request.Force)
	if err != nil {
		// The connections stay, so each one whose grant was just revoked must say so.
		s.markRevoked(ctx, revoked, held)
	}
	if errors.Is(err, store.ErrNoConnectorDefinition) {
		return nil, errNoCustomConnector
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
		users = append(users, "connections "+namedFew(uses.Connections))
	}
	for _, connection := range uses.Connections {
		listed.Connections = append(listed.Connections, apierr.ConnectorUseConnection{ID: connection})
	}
	if len(uses.Bindings) > 0 {
		bindings := make([]string, 0, len(uses.Bindings))
		for _, binding := range uses.Bindings {
			bindings = append(bindings, fmt.Sprintf("%q as %s", binding.ConfigName, binding.Binding))
			listed.Bindings = append(listed.Bindings, apierr.ConnectorUseBinding{ConfigName: binding.ConfigName, Binding: binding.Binding})
		}
		users = append(users, "agent config bindings "+namedFew(bindings))
	}
	failure := conflict(fmt.Sprintf("%s is used by %s: delete or unbind them first, or delete with force=true",
		id, strings.Join(users, " and by ")))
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
func (s *Server) customManifest(ctx context.Context, sent CustomConnectorRequest) (core.Manifest, error) {
	if (sent.Endpoint == "") == (sent.HTTP == nil) {
		return core.Manifest{}, stack.Wrap(errors.New("a custom connector has an MCP endpoint or an http API, and exactly one of them"))
	}
	known := slices.Sorted(maps.Keys(s.connectors.Schemes))
	for _, scheme := range sent.Schemes {
		if !slices.Contains(known, scheme) {
			if len(known) == 0 {
				return core.Manifest{}, stack.Wrap(fmt.Errorf("scheme %q is not one this deployment has: it has none yet", scheme))
			}
			return core.Manifest{}, stack.Wrap(fmt.Errorf("scheme %q is not one this deployment has (%s)",
				scheme, strings.Join(known, ", ")))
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
	if err := core.CheckPublicURL(ctx, "endpoint", sent.Endpoint); err != nil {
		return core.Manifest{}, err
	}
	return manifest, nil
}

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
func toConnector(definition store.ConnectorDefinition, publicURL string) Connector {
	manifest := definition.Manifest
	inputs := make([]ConnectorInput, 0, len(manifest.Inputs))
	for _, in := range manifest.Inputs {
		inputs = append(inputs, ConnectorInput{Name: in.Name, Label: in.Label, Description: in.Description,
			Enum: in.Enum, Pattern: in.Pattern, Default: in.Default, Optional: in.Optional})
	}
	registrations := make([]ConnectorClientRegistrationMethod, 0, len(manifest.Client.Registration))
	for _, registration := range manifest.Client.Registration {
		registrations = append(registrations, ConnectorClientRegistrationMethod(registration))
	}
	var setup *ConnectorSetup
	if manifest.Setup.URL != "" || len(manifest.Setup.Steps) > 0 {
		setup = &ConnectorSetup{URL: manifest.Setup.URL, Steps: make([]ConnectorSetupStep, 0, len(manifest.Setup.Steps))}
		for _, step := range manifest.Setup.Steps {
			setup.Steps = append(setup.Steps, ConnectorSetupStep{Title: step.Title, Description: step.Description})
		}
	}
	custom := definition.CustomerID != store.BuiltinCustomer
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
	if manifest.Channel != nil && manifest.Channel.Verifier.Secret == core.SecretProviderApp {
		text := manifest.ProviderApp
		providerApp = &ConnectorProviderAppFields{
			VerifyToken: manifest.Channel.Handshake == core.HandshakeHubChallenge,
			IDLabel:     text.IDLabel, IDDescription: text.IDDescription,
			SecretLabel: text.SecretLabel, SecretDescription: text.SecretDescription,
		}
		if strings.TrimRight(publicURL, "/") != "" {
			providerApp.EventsURLPrefix = providerAppEventsURLPrefix(publicURL, definition.ID)
		}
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
		Channel:     manifest.Channel != nil && !manifest.Channel.Messages.IsZero(),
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
	// A built-in's protections stay with the router, as its capture rules and limits do.
	if custom {
		shown.Sensitive, shown.OwnerEmail, shown.Identity = manifest.Sensitive, manifest.OwnerEmail, slices.Clone(manifest.Identity)
		shown.RevokeOnDelete, shown.RateLimitPer = manifest.RevokeOnDelete, ConnectorRateLimitScope(manifest.RateLimit.Per)
		shown.RefreshTTLSeconds = int(time.Duration(manifest.Refresh.RefreshTTL) / time.Second)
	}
	return shown
}

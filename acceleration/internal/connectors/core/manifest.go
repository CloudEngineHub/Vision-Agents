package core

import (
	"bytes"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"net/netip"
	"net/url"
	"reflect"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"

	"gopkg.in/yaml.v3"

	"github.com/GetStream/Vision-Agents/acceleration/internal/quote"
	"github.com/GetStream/Vision-Agents/acceleration/internal/stack"
)

// CustomPrefix starts the id of every custom definition and of no built-in (store.CustomPrefix
// is this constant, where the rule is enforced). The oauth2_code scheme reads it to tell a
// custom definition from a built-in.
const CustomPrefix = "custom_"

// Manifest is one connector's definition as data: what a scheme, a tool source and the resolver
// read instead of switching on a connector id. ParseManifest is how one is read, and
// Resolve turns it into the ResolvedManifest of one connection.
//
// The model is substitution and lookup only, on purpose (architecture doc, «Risks» items 1
// and 3): endpoints are {var} templates, captured values are read by a JSON path or a query
// key, and anything a provider needs beyond that is a named hook.
type Manifest struct {
	ID string `yaml:"id" json:"id"`
	// Revision is what a connection pins, so a changed manifest reaches it only through a
	// reconnect.
	Revision int    `yaml:"revision" json:"revision"`
	Name     string `yaml:"name" json:"name"`
	// Category and Description are what a catalog shows beside the name, as the prototype's
	// catalog carried them (internal/mcp/connectors.yaml:4-5 on codex/connector-support at
	// cf62af0d). Nothing that connects reads them.
	Category    string `yaml:"category,omitempty" json:"category,omitempty"`
	Description string `yaml:"description,omitempty" json:"description,omitempty"`
	// Internal is a connector only Stream's own apps see: those whose settings say
	// internal_connectors (store.AppSettings). Left out of the JSON when false, so the JSON of
	// every manifest stored before it stays as it was.
	Internal bool `yaml:"internal,omitempty" json:"internal,omitempty"`
	// Sensitive is a connector whose tools read private data. An agent config that binds one
	// binds no tool that sends data out with no person's approval (sensitive.ConfigComplaint in
	// internal/connectors/sensitive), since a model that reads untrusted text could be steered into
	// sending out what it read (AI-1545). Left out of the JSON when false, so the JSON of every
	// manifest stored before it stays as it was.
	Sensitive bool `yaml:"sensitive,omitempty" json:"sensitive,omitempty"`
	// Owners are the owners a connection to the connector may have (OwnerApp, OwnerUser). When the
	// manifest leaves it out, a connection may have either, and the stored JSON stays as it was.
	Owners []string `yaml:"owners,omitempty" json:"owners,omitempty"`
	// Setup is what a person does at the provider before the first consent, as the removed plugin
	// catalog's setup_url and setup_steps said it, so a
	// dashboard's setup page can show it over a connector (architecture doc on
	// connectors/planning, «Plugins move onto connectors», the Volt setup page row). Nothing
	// that connects reads it.
	Setup Setup `yaml:"setup,omitempty" json:"setup,omitzero"`
	// Inputs are what a connection is created with: a shop, a region, a tenant.
	Inputs []Input `yaml:"inputs,omitempty" json:"inputs,omitempty"`
	// Vars are fixed strings picked by an enum input's value, such as a login host per
	// environment.
	Vars map[string]Var `yaml:"vars,omitempty" json:"vars,omitempty"`
	// Endpoints are URL templates by role (authorize, token, revoke, issuer, api_base, mcp,
	// resource, credential_check). A placeholder is an input, a vars entry, or metadata.<name>
	// for a captured value. resource is the RFC 8707 resource indicator an OAuth scheme sends
	// when the manifest pins its endpoints and so discovers no RFC 9728 resource.
	// credential_check (CredentialCheck) is a read a validate sends with the credential.
	Endpoints map[string]string `yaml:"endpoints,omitempty" json:"endpoints,omitempty"`
	// SchemeEndpoints replaces Endpoints for a connection of that scheme. Each set is complete, and
	// may name an optional input that such a connection must give.
	SchemeEndpoints map[string]map[string]string `yaml:"scheme_endpoints,omitempty" json:"scheme_endpoints,omitempty"`
	// Schemes are the registered scheme names a connection may use.
	Schemes []string     `yaml:"schemes" json:"schemes"`
	Client  ClientPolicy `yaml:"client,omitempty" json:"client,omitzero"`
	// ProviderApp holds the names and hints a dashboard shows for the customer's own provider app
	// id and secret. Nothing that connects reads it. It is left out of the JSON when empty, so
	// manifests stored before it marshal as they did.
	ProviderApp ProviderAppText `yaml:"provider_app,omitempty" json:"provider_app,omitzero"`
	// AuthorizeParams are added to the authorize URL as they are, such as access_type.
	AuthorizeParams map[string]string `yaml:"authorize_params,omitempty" json:"authorize_params,omitempty"`
	// TokenParams are added to the code exchange body as they are, such as expiring.
	TokenParams map[string]string `yaml:"token_params,omitempty" json:"token_params,omitempty"`
	Scopes      ScopePolicy       `yaml:"scopes,omitempty" json:"scopes,omitzero"`
	// Identity names the inputs and captured values that make the account id, in order,
	// joined by ":". Empty means the provider gives no id and the account stays unverified.
	Identity  []string      `yaml:"identity,omitempty" json:"identity,omitempty"`
	Capture   []CaptureRule `yaml:"capture,omitempty" json:"capture,omitempty"`
	Refresh   RefreshPolicy `yaml:"refresh,omitempty" json:"refresh,omitzero"`
	RateLimit RateLimitRule `yaml:"rate_limit,omitempty" json:"rate_limit,omitzero"`
	// ToolSources are where the connector's tools come from. A manifest file names them
	// tool_sources, and a stored definition keeps the JSON key sources, its old name, so a build
	// from before the rename, an older pod in a rolling deploy or a rollback, still reads every
	// row. Each decoder also takes the other name (UnmarshalYAML, UnmarshalJSON).
	ToolSources []SourceRule        `yaml:"tool_sources,omitempty" json:"sources,omitempty"`
	Hooks       map[string]HookName `yaml:"hooks,omitempty" json:"hooks,omitempty"`
	// OwnerEmail makes the first consent of a user-owned connection sign in as its owner: the
	// email captured from the id_token must be the one the app's backend last said that user
	// signs in with, or the grant is refused and nothing is stored. It needs a capture rule
	// named email from the id_token (OpenID Connect Core 1.0 section 5.1's claim), so the
	// scheme checks the token's iss, aud and exp. An email_verified capture, if any, must come
	// from the id_token too. Left out of the JSON when false, so the JSON of every manifest
	// stored before it stays as it was.
	OwnerEmail bool `yaml:"owner_email,omitempty" json:"owner_email,omitempty"`
	// RevokeOnDelete revokes OAuth grants via Scheme.Revoke without failing the change on errors.
	// On reconnect or PUT .../credentials, it revokes the old grant only when neither token is reused.
	// False stays out of JSON because stored manifests must keep their previous JSON.
	RevokeOnDelete bool `yaml:"revoke_on_delete,omitempty" json:"revoke_on_delete,omitempty"`
	// RevokeToken sets the token Revoke sends ("access", or "" for the RFC 7009 refresh-token
	// default). Empty values stay out of JSON so stored manifests marshal as before.
	RevokeToken string `yaml:"revoke_token,omitempty" json:"revoke_token,omitempty"`
	// Channel is how the connector is an inbound channel (channel.go). A connector has
	// sources, a channel, or both.
	Channel *ChannelRule `yaml:"channel,omitempty" json:"channel,omitempty"`
	// Sandbox is how code in a session's sandbox reaches the provider's API with a
	// connection's credential (sandbox.go), or nil when it does not. Left out of the JSON when
	// nil, so the JSON of every manifest without one stays as it was stored.
	Sandbox *SandboxRule `yaml:"sandbox,omitempty" json:"sandbox,omitempty"`
	// BrokenRevisions are this connector's earlier revisions that do not work, each with why.
	// A connection still pinned to one is refused a credential until a consent connects it
	// again on the latest revision. Last, and left out of the JSON when empty, so the JSON of
	// every manifest that declares none stays as it was stored.
	BrokenRevisions []BrokenRevisions `yaml:"broken_revisions,omitempty" json:"broken_revisions,omitempty"`
}

// ReadsAsConnection reports whether a connection pinned to m reads the same as one pinned to
// other: whether they differ only in fields that no connection reads from its pinned revision.
// These fields do not count, each with what reads it instead:
//   - the revision's own number, and broken_revisions: only the seeder reads them;
//   - category, description, setup, provider_app, and each input's label and description: only
//     the catalog shows them, from the connector's latest revision (toConnector,
//     internal/api/connectors.go);
//   - sensitive, each source's outbound and read_only_tools, and each http tool's read_only: the
//     sensitive-connector check reads them from the latest revision (ConfigComplaint,
//     internal/connectors/sensitive), while a connection's tools list checks both the latest
//     revision and, for an http pinned revision's tool digest, the connection's pinned
//     revision (listConnectionTools, internal/api/connection_tools.go);
//   - owners: the owner checks read it from the latest revision (ownerTakenBy,
//     internal/api/connections.go; the session open, internal/session/connector_tools.go), so a
//     connection stays current when only owners changes and is refused when the latest drops its owner;
//   - sandbox.reads: a session reads it from the latest revision (sandboxGrant,
//     internal/session/sandbox_grants.go);
//   - channel.reply.flags: a reply reads it from the latest revision (Bridge.send,
//     internal/channelbridge);
//   - each source's masked_captures and each tool's approved_digests: a session and a validate
//     read them from the latest revision (Manifest.Approval).
//
// A client.registration in other that only adds methods to m's reads the same too, since the
// client a connection's grant came from is still one other takes. One that drops or replaces
// a method does not.
//
// Any other field counts, the name among them, since a consent shows the pinned name
// (ConnectorConsents, internal/api/authorizations.go). ReadsAsSchemeConnection also leaves out
// what a connection of one scheme does not read.
func (m Manifest) ReadsAsConnection(other Manifest) bool {
	pinned, later := m.connectionReads(), other.connectionReads()
	if !slices.ContainsFunc(pinned.Client.Registration, func(method ClientRegistrationMethod) bool {
		return !slices.Contains(later.Client.Registration, method)
	}) {
		later.Client.Registration = pinned.Client.Registration
	}
	return reflect.DeepEqual(pinned, later)
}

// connectionReads is m without the fields ReadsAsConnection leaves out.
func (m Manifest) connectionReads() Manifest {
	m.Revision, m.BrokenRevisions, m.Sensitive, m.Owners = 0, nil, false, nil
	m.Category, m.Description, m.Setup, m.ProviderApp = "", "", Setup{}, ProviderAppText{}
	m.Inputs = slices.Clone(m.Inputs)
	for i := range m.Inputs {
		m.Inputs[i].Label, m.Inputs[i].Description = "", ""
	}
	m.ToolSources = slices.Clone(m.ToolSources)
	for i := range m.ToolSources {
		m.ToolSources[i].Outbound, m.ToolSources[i].ReadOnlyTools, m.ToolSources[i].MaskedCaptures = nil, nil, nil
		m.ToolSources[i].Tools = connectionToolRules(m.ToolSources[i].Tools)
		m.ToolSources[i].HTTPTools = slices.Clone(m.ToolSources[i].HTTPTools)
		for j := range m.ToolSources[i].HTTPTools {
			m.ToolSources[i].HTTPTools[j].ReadOnly = false
		}
	}
	if m.Sandbox != nil {
		sandbox := *m.Sandbox
		sandbox.Reads = nil
		m.Sandbox = &sandbox
	}
	if m.Channel != nil {
		channel := *m.Channel
		channel.Reply.Flags = nil
		m.Channel = &channel
	}
	return m
}

// connectionToolRules returns rules without approved_digests. It drops a rule that has
// approved_digests and no needs_scopes, so a source that only approves a tool compares equal to
// one that never names it.
func connectionToolRules(rules []ToolRule) []ToolRule {
	var kept []ToolRule
	for _, rule := range rules {
		if len(rule.NeedsScopes) > 0 {
			rule.ApprovedDigests = nil
			kept = append(kept, rule)
		}
	}
	return kept
}

// ReadsAsSchemeConnection is ReadsAsConnection for a connection of scheme pinned to m. Such a
// connection reads no other scheme and no endpoints of another scheme. It reads no input that
// other drops, since other cannot use that input in a template, identity or vars entry, so
// anything that read it already differs. An input that other adds still counts.
func (m Manifest) ReadsAsSchemeConnection(scheme string, other Manifest) bool {
	pinned, later := m.schemeReads(scheme), other.schemeReads(scheme)
	// A manifest stored without inputs reads back with nil Inputs, so kept stays nil when none is left.
	var kept []Input
	for _, in := range pinned.Inputs {
		if later.declaresInput(in.Name) {
			kept = append(kept, in)
		}
	}
	pinned.Inputs = kept
	return pinned.ReadsAsConnection(later)
}

// schemeReads is m as a connection of scheme reads it: scheme alone, if m takes it, and the
// endpoints Resolve gives that scheme.
func (m Manifest) schemeReads(scheme string) Manifest {
	m.Schemes = slices.DeleteFunc(slices.Clone(m.Schemes), func(name string) bool { return name != scheme })
	if own, ok := m.SchemeEndpoints[scheme]; ok {
		m.Endpoints = own
	}
	m.SchemeEndpoints = nil
	return m
}

func (m Manifest) declaresInput(name string) bool {
	return slices.ContainsFunc(m.Inputs, func(in Input) bool { return in.Name == name })
}

func (m Manifest) captures(name string) bool {
	return slices.ContainsFunc(m.Capture, func(rule CaptureRule) bool { return rule.Name == name })
}

// BrokenRevisions are earlier revisions of a connector that share one reason for not
// working, such as a capture rule that reads where the provider sends nothing.
type BrokenRevisions struct {
	Revisions []int  `yaml:"revisions" json:"revisions"`
	Reason    string `yaml:"reason" json:"reason"`
}

// Broken is the reason each revision BrokenRevisions names is broken, by revision.
func (m Manifest) Broken() map[int]string {
	broken := map[int]string{}
	for _, entry := range m.BrokenRevisions {
		for _, revision := range entry.Revisions {
			broken[revision] = entry.Reason
		}
	}
	return broken
}

// The two owners a connection can have: the app, or one user of the app.
const (
	OwnerApp  = "app"
	OwnerUser = "user"
)

// ConnectionOwners is every owner a connection can have, in the order a catalog shows them.
func ConnectionOwners() []string {
	return []string{OwnerApp, OwnerUser}
}

// AllowedOwners are the owners a connection to the connector may have: Owners, or both when the
// manifest leaves it out.
func (m Manifest) AllowedOwners() []string {
	if len(m.Owners) == 0 {
		return ConnectionOwners()
	}
	return slices.Clone(m.Owners)
}

// AllowsOwner reports whether a connection to the connector may have owner.
func (m Manifest) AllowsOwner(owner string) bool {
	return slices.Contains(m.AllowedOwners(), owner)
}

// OwnerRule is the start of every owner refusal, so all callers use the same words. It names the
// one owner the connector takes: there are two owners, and the caller's was refused.
func (m Manifest) OwnerRule(connectorID string) string {
	return fmt.Sprintf("the connector with ID %q takes only connections with owner.type %q",
		quote.Value(connectorID), m.AllowedOwners()[0])
}

// OwnerComplaint says why the binding is refused when the manifest leaves out the owner its
// selection needs: app for fixed, user for session.
func (m Manifest) OwnerComplaint(connectorID, binding, selection string) (string, bool) {
	owner, fix := OwnerUser, "set connection.type of the connector binding %q to fixed and connection.connection_id to an app connection"
	if selection == "fixed" {
		owner, fix = OwnerApp, "set connection.type of the connector binding %q to session"
	}
	if m.AllowsOwner(owner) {
		return "", true
	}
	return m.OwnerRule(connectorID) + ": " + fmt.Sprintf(fix, quote.Value(binding)), false
}

// Setup is a provider's setup page and the steps a person takes there.
type Setup struct {
	// URL is where the steps start, an https page of the provider's.
	URL   string      `yaml:"url,omitempty" json:"url,omitempty"`
	Steps []SetupStep `yaml:"steps,omitempty" json:"steps,omitempty"`
}

// SetupStep is one step of a provider's setup.
type SetupStep struct {
	Title       string `yaml:"title" json:"title"`
	Description string `yaml:"description" json:"description"`
}

// Input is one value a connection is created with. It has an enum or a pattern, so what a
// developer types can only land in an endpoint in a shape the manifest allowed.
type Input struct {
	Name string `yaml:"name" json:"name"`
	// Label and Description are how a dashboard names the input and says where a person finds
	// its value. Nothing that connects reads them. Left out of the JSON when empty, so the JSON
	// of every manifest stored before them stays as it was.
	Label       string   `yaml:"label,omitempty" json:"label,omitempty"`
	Description string   `yaml:"description,omitempty" json:"description,omitempty"`
	Enum        []string `yaml:"enum,omitempty" json:"enum,omitempty"`
	// Pattern is a Go regexp the whole value must match.
	Pattern string `yaml:"pattern,omitempty" json:"pattern,omitempty"`
	// Default is used when the connection gives no value. An input without one is
	// required, unless it is optional.
	Default string `yaml:"default,omitempty" json:"default,omitempty"`
	// Optional lets a connection be created without the value, such as an id that only some
	// features need. A connection without it has no such input, so no template, identity or
	// vars entry may name one: each of them needs a value on every connection.
	Optional bool `yaml:"optional,omitempty" json:"optional,omitempty"`
}

// ProviderAppText is how a dashboard names the provider app's id (provider_app_id on the OAuth
// client record) and its secret (signing_secret), and says where a person finds each.
type ProviderAppText struct {
	IDLabel           string `yaml:"id_label,omitempty" json:"id_label,omitempty"`
	IDDescription     string `yaml:"id_description,omitempty" json:"id_description,omitempty"`
	SecretLabel       string `yaml:"secret_label,omitempty" json:"secret_label,omitempty"`
	SecretDescription string `yaml:"secret_description,omitempty" json:"secret_description,omitempty"`
}

// Var is a fixed string per value of one enum input. Its values are written by the
// manifest's author, so they go into a template as they are, slashes included.
type Var struct {
	From   string            `yaml:"from" json:"from"`
	Values map[string]string `yaml:"values" json:"values"`
}

// ClientPolicy says how the OAuth client is registered and how it authenticates at the token
// endpoint.
type ClientPolicy struct {
	// Registration lists the client registration mechanisms the connector allows: the three
	// kinds of pre-registration (operator, customer, managed) and the two on-the-fly ones
	// (dcr, cimd). MCP's authorization spec, «Client Registration Approaches», names the same
	// mechanisms but managed, which it has no word for: an app registered in advance, by the
	// router.
	Registration []ClientRegistrationMethod `yaml:"registration,omitempty" json:"registration,omitempty"`
	AuthMethod   ClientAuthMethod           `yaml:"auth_method,omitempty" json:"auth_method,omitempty"`
	// Alg is the signing algorithm of a private_key_jwt assertion, and set only for it.
	Alg string `yaml:"alg,omitempty" json:"alg,omitempty"`
	// Env is the prefix of the operator's client id and secret variables.
	Env string `yaml:"env,omitempty" json:"env,omitempty"`
}

// ScopePolicy is how scopes are asked for.
type ScopePolicy struct {
	List []string `yaml:"list,omitempty" json:"list,omitempty"`
	// Separator joins List on the wire; empty means a space.
	Separator string `yaml:"separator,omitempty" json:"separator,omitempty"`
	// SendOnRefresh sends scope with every refresh grant.
	SendOnRefresh bool `yaml:"send_on_refresh,omitempty" json:"send_on_refresh,omitempty"`
	// StepUpUnion asks, on a step-up, for the granted scopes plus the missing ones.
	StepUpUnion bool `yaml:"step_up_union,omitempty" json:"step_up_union,omitempty"`
	// CoveredBy are, for a scope a tool needs, the broader scopes the provider documents as
	// giving all it gives, so holding one meets that need (Meets). Left out of the JSON when
	// empty, so the JSON of every manifest stored before it stays as it was.
	CoveredBy map[string][]string `yaml:"covered_by,omitempty" json:"covered_by,omitempty"`
	// Narrowable lets an app ask its users for a subset of List (Asked), and offers a
	// connection of such an app only the tools that subset and its grant cover (Offered).
	Narrowable bool `yaml:"narrowable,omitempty" json:"narrowable,omitempty"`
}

// Narrowed returns p with List cut to the scopes that subset names, in List's order.
func (p ScopePolicy) Narrowed(subset []string) ScopePolicy {
	p.List = slices.DeleteFunc(slices.Clone(p.List), func(scope string) bool { return !slices.Contains(subset, scope) })
	return p
}

// Asked returns the policy a consent asks with when the app asks for subset. A nil subset
// means every scope, and a policy that is not narrowable takes no subset.
func (p ScopePolicy) Asked(subset []string) ScopePolicy {
	if !p.Narrowable || subset == nil {
		return p
	}
	return p.Narrowed(subset)
}

// Offered returns the policy a connection's tools are offered by: Asked, also cut to the
// scopes the connection was granted when the app asks for a subset. A grant can hold more than
// the subset, since a provider may add the scopes of each consent to one token. An empty grant
// is unknown and cuts nothing.
func (p ScopePolicy) Offered(subset, granted []string) ScopePolicy {
	asked := p.Asked(subset)
	if !p.Narrowable || subset == nil || len(granted) == 0 {
		return asked
	}
	return asked.Narrowed(granted)
}

// Meets reports whether scopes hold scope or a scope that covers it (CoveredBy).
func (p ScopePolicy) Meets(scopes []string, scope string) bool {
	return slices.Contains(scopes, scope) || slices.ContainsFunc(p.CoveredBy[scope], func(broader string) bool {
		return slices.Contains(scopes, broader)
	})
}

// RefreshPolicy is what the OAuth scheme reads to decide when and how to refresh.
type RefreshPolicy struct {
	// Rotating means each refresh returns a new refresh token and retires the old one. Nil
	// is a manifest that does not say, which a reader that depends on it treats as unknown.
	// A pointer, so an explicit false is kept: a nil and a true marshal as a bool did, so a
	// stored manifest reads back unchanged.
	Rotating *bool `yaml:"rotating,omitempty" json:"rotating,omitempty"`
	// Margin is how long before expiry a token is refreshed.
	Margin Duration `yaml:"margin,omitempty" json:"margin,omitzero"`
	// Grace is how long a retired refresh token still works after a rotation.
	Grace Duration `yaml:"grace,omitempty" json:"grace,omitzero"`
	// AccessTTL is the access token's lifetime when the token response does not say.
	AccessTTL Duration `yaml:"access_ttl,omitempty" json:"access_ttl,omitzero"`
	// RefreshTTL is the refresh token's lifetime, so a connection can warn before it dies.
	RefreshTTL Duration `yaml:"refresh_ttl,omitempty" json:"refresh_ttl,omitzero"`
}

// RateLimitRule is how the provider counts calls.
type RateLimitRule struct {
	Per RateLimitScope `yaml:"per,omitempty" json:"per,omitempty"`
	// Bucket and LeakPerSecond describe a leaky bucket: its size in requests, and how many
	// leave per second.
	Bucket        int `yaml:"bucket,omitempty" json:"bucket,omitempty"`
	LeakPerSecond int `yaml:"leak_per_second,omitempty" json:"leak_per_second,omitempty"`
	// MaxConcurrentCalls is how many of a connection's tool calls one router sends at once; a
	// call over it waits for one to end. 0 is no cap, and is left out of the JSON, so a
	// manifest without one marshals as it was stored.
	MaxConcurrentCalls int `yaml:"max_concurrent_calls,omitempty" json:"max_concurrent_calls,omitempty"`
}

// SourceRule is one tool source the connector offers and the endpoint it runs against.
type SourceRule struct {
	Kind     string `yaml:"kind" json:"kind"`
	Endpoint string `yaml:"endpoint" json:"endpoint"`
	// Headers are request headers the source sends, as written, on every request to the
	// endpoint, such as the toolsets GitHub's MCP server is to offer. None is a header the
	// credential, the HTTP connection or the MCP transport writes (sourceHeaderOwned).
	Headers map[string]string `yaml:"headers,omitempty" json:"headers,omitempty"`
	// Tools is what the manifest says about some of the source's tools, by the name the
	// source lists each under. A tool it does not name is offered all the same.
	Tools []ToolRule `yaml:"tools,omitempty" json:"tools,omitempty"`
	// Outbound false says none of the source's tools sends data out of the conversation: the
	// server offers only tools that read. Left out, a tool may write, and a tool that writes
	// is taken to send data out, so it is true (SendsOut). Left out of the JSON when nil, so
	// the JSON of every manifest stored before it stays as it was.
	Outbound *bool `yaml:"outbound,omitempty" json:"outbound,omitempty"`
	// ReadOnlyTools are the source's tools that only read, by the name the source lists each
	// under, for a server that offers tools that write beside them. Each has a vendor source
	// beside it in the manifest. A tool left out may write. Left out of the JSON when empty,
	// so the JSON of every manifest stored before it stays as it was.
	ReadOnlyTools []string `yaml:"read_only_tools,omitempty" json:"read_only_tools,omitempty"`
	// HTTPTools are the tools an http source (SourceKindHTTP) offers: it has no server that lists
	// them, so the manifest does. No other kind sets them. Left out of the JSON when empty, so
	// the JSON of every manifest stored before it stays as it was.
	HTTPTools []HTTPTool `yaml:"http_tools,omitempty" json:"http_tools,omitempty"`
	// MaskedCaptures names captured values that the provider writes into tool descriptions, such
	// as the signed-in user's id. Each is replaced by {metadata.<name>} before the digest is
	// compared with approved_digests.
	MaskedCaptures []string `yaml:"masked_captures,omitempty" json:"masked_captures,omitempty"`
}

// SendsOut reports whether a tool of the source may send data out of the conversation.
func (r SourceRule) SendsOut() bool {
	return r.Outbound == nil || *r.Outbound
}

// SendsOutTool reports whether the source's tool called name may send data out of the
// conversation: unless the source says outbound: false, lists it in read_only_tools or has it
// as an http tool that says read_only.
func (r SourceRule) SendsOutTool(name string) bool {
	return r.SendsOut() && !slices.Contains(r.ReadOnlyTools, name) &&
		!slices.ContainsFunc(r.HTTPTools, func(tool HTTPTool) bool { return tool.Name == name && tool.ReadOnly })
}

// EndpointTakesInput reports whether the endpoint of role names an input, so the value a
// connection was created with, such as a host a person typed, decides where it points.
func (m Manifest) EndpointTakesInput(role string) bool {
	names, err := placeholderNames(m.Endpoints[role])
	if err != nil {
		return false
	}
	return slices.ContainsFunc(m.Inputs, func(in Input) bool { return slices.Contains(names, in.Name) })
}

// SendsOutTool reports whether a tool granted by the name name may send data out of the
// conversation: whether any of m's sources may send it (SourceRule.SendsOutTool), as a grant
// by name does not say which source the tool comes from. A manifest with no source sends none.
func (m Manifest) SendsOutTool(name string) bool {
	return slices.ContainsFunc(m.ToolSources, func(source SourceRule) bool { return source.SendsOutTool(name) })
}

// ToolRule is what a manifest says about one tool of a source.
type ToolRule struct {
	Name string `yaml:"name" json:"name"`
	// NeedsScopes are the scopes a call of the tool needs. A validate compares the
	// connection's granted scopes with what its tools need (architecture doc on
	// connectors/planning, «Add» item 11, and the stress test's row 12: «a per-tool
	// needs_scopes on the ToolSpec so the check is possible»). A tool that needs a scope
	// scopes.list does not hold is never asked for at consent, so the source leaves it out
	// (AI-1394).
	NeedsScopes []string `yaml:"needs_scopes" json:"needs_scopes"`
	// ApprovedDigests are the schema digests of the tool that Stream reviewed after the provider
	// changed it. A connection whose pin is older is offered the tool at any of them, and its pin
	// stays.
	ApprovedDigests []string `yaml:"approved_digests,omitempty" json:"approved_digests,omitempty"`
}

// Approval is what m approves for the tool called name of its mcp source, for a connection whose
// captured values are metadata. The masks come with the source, so they are there for a tool
// that has no approved digest yet. A captured value that is empty is not masked, since replacing
// "" would write the placeholder between every two characters.
func (m Manifest) Approval(name string, metadata map[string]string) ToolApproval {
	source := MCPSource(m.ToolSources)
	if source == nil {
		return ToolApproval{}
	}
	var approval ToolApproval
	if index := slices.IndexFunc(source.Tools, func(rule ToolRule) bool { return rule.Name == name }); index >= 0 {
		approval.Digests = slices.Clone(source.Tools[index].ApprovedDigests)
	}
	for _, capture := range source.MaskedCaptures {
		if value := metadata[capture]; value != "" {
			approval.Masks = append(approval.Masks, value, "{metadata."+capture+"}")
		}
	}
	return approval
}

// MCPListed are the tools that the mcp source of a connection lists, by name. Stream can approve
// only these, whichever source of the manifest lists a tool of the same name.
type MCPListed map[string]ToolSpec

// Add records specs, which the source of kind listed. The specs of another kind are left out.
func (l MCPListed) Add(kind string, specs []ToolSpec) {
	if kind != SourceKindMCP {
		return
	}
	for _, spec := range specs {
		l[spec.Name] = spec
	}
}

// ListedDigests are the schema digests that the sources of a connection list for each tool name,
// whichever kind of source lists it.
type ListedDigests map[string][]string

// Add records specs, which one source listed.
func (l ListedDigests) Add(specs []ToolSpec) {
	for _, spec := range specs {
		l[spec.Name] = append(l[spec.Name], spec.SchemaDigest)
	}
}

// Lists reports whether a source lists the tool called name at digest.
func (l ListedDigests) Lists(name, digest string) bool {
	return slices.Contains(l[name], digest)
}

// ApprovedSpec returns the spec of the tool called name as listed says the mcp source lists it,
// and true, when m approves it for a connection whose captured values are metadata. m is the
// connector's latest manifest.
func (m Manifest) ApprovedSpec(listed MCPListed, name string, metadata map[string]string) (ToolSpec, bool) {
	spec, found := listed[name]
	return spec, found && m.Approval(name, metadata).Approves(spec)
}

// MaskedDigest is the digest to approve for the tool called name as listed says the mcp source
// lists it, with the connection's captured values replaced. It is false when the source masks no
// value, since GET .../tools shows the tool's own digest then, and when the mcp source lists no
// such tool.
func (m Manifest) MaskedDigest(listed MCPListed, name string, metadata map[string]string) (string, bool) {
	spec, found := listed[name]
	approval := m.Approval(name, metadata)
	if !found || len(approval.Masks) == 0 {
		return "", false
	}
	digest, err := approval.MaskedDigest(spec)
	return digest, err == nil
}

// Approves reports whether spec, as the provider lists it now, is one that a approves: its digest,
// with a's masks applied to its description, is one of a's digests.
func (a ToolApproval) Approves(spec ToolSpec) bool {
	digest, err := a.MaskedDigest(spec)
	return err == nil && slices.Contains(a.Digests, digest)
}

// MaskedDigest is the digest of spec with a's masks applied to its description: what an approved
// digest is compared with, and so what Stream approves.
func (a ToolApproval) MaskedDigest(spec ToolSpec) (string, error) {
	return MCPToolDigest(spec.Name, strings.NewReplacer(a.Masks...).Replace(spec.Description), spec.InputSchema)
}

// MCPToolDigest is the SHA-256, in hex, of the JSON of an MCP tool's name, description and input
// schema: everything the model is shown. encoding/json writes map keys sorted, so the same
// schema has the same digest whatever order the server sent it in. The prototype's
// (internal/mcp/mcp.go:166-178 at cf62af0d).
func MCPToolDigest(name, description string, inputSchema any) (string, error) {
	data, err := json.Marshal(struct {
		Name        string `json:"name"`
		Description string `json:"description"`
		InputSchema any    `json:"input_schema"`
	}{Name: name, Description: description, InputSchema: inputSchema})
	if err != nil {
		return "", stack.Wrap(fmt.Errorf("the input schema of the MCP tool %q is not valid JSON", name))
	}
	digest := sha256.Sum256(data)
	return hex.EncodeToString(digest[:]), nil
}

// SourceKindMCP is the tool_sources[].kind of the mcp source.
const SourceKindMCP = "mcp"

// CredentialCheck is the endpoint role of a GET that a validate sends with the connection's
// credential, for a connector whose sources send nothing with it (a channel) or list tools
// without checking it. The provider answers it 2xx only for a credential it takes; a 401, or
// an answer the scheme classifies as a refused grant, refuses a token or key as a tool source's
// refusal does, and any other answer fails the validate. It must only read: it is sent on every
// validate. Unlike other endpoints, it may carry a fixed query string with no placeholders.
const CredentialCheck = "credential_check"

// MCPSource is the first mcp source of sources, or nil. The mcp source and a config save pick
// the source whose tool rules leave a tool out through it, so they never pick different ones.
func MCPSource(sources []SourceRule) *SourceRule {
	index := slices.IndexFunc(sources, func(rule SourceRule) bool { return rule.Kind == SourceKindMCP })
	if index < 0 {
		return nil
	}
	return &sources[index]
}

// UnaskedScopes are the scopes a call of tool needs that the manifest's scopes.list does not
// meet (ScopePolicy.Meets). No consent grants them, so a tool needing any is left out: the mcp
// source drops it from what it lists (asked in sources/mcp/source.go), and a config save
// refuses a binding that grants it (leftOutGrant in internal/api/configs.go).
func (r SourceRule) UnaskedScopes(scopes ScopePolicy, tool string) []string {
	index := slices.IndexFunc(r.Tools, func(rule ToolRule) bool { return rule.Name == tool })
	if index < 0 {
		return nil
	}
	return slices.DeleteFunc(slices.Clone(r.Tools[index].NeedsScopes), func(scope string) bool {
		return scopes.Meets(scopes.List, scope)
	})
}

// checkCoveredBy refuses a scopes.covered_by entry that could never meet a need: one for a
// scope no tool needs, an empty list, or a broader scope that is empty, the scope itself or
// listed twice.
func (m Manifest) checkCoveredBy(fail func(field, format string, args ...any)) {
	for _, scope := range slices.Sorted(maps.Keys(m.Scopes.CoveredBy)) {
		field := "scopes.covered_by." + scope
		if !slices.ContainsFunc(m.ToolSources, func(source SourceRule) bool {
			return slices.ContainsFunc(source.Tools, func(tool ToolRule) bool { return slices.Contains(tool.NeedsScopes, scope) })
		}) {
			fail(field, "%q is a scope no tool needs", scope)
		}
		broader := m.Scopes.CoveredBy[scope]
		if len(broader) == 0 {
			fail(field, "is empty")
		}
		for i, cover := range broader {
			field := fmt.Sprintf("%s[%d]", field, i)
			switch {
			case cover == "":
				fail(field, "is empty")
			case cover == scope:
				fail(field, "is the scope it covers")
			case slices.Index(broader, cover) != i:
				fail(field, "%q is listed twice", cover)
			}
		}
	}
}

// CaptureRule reads one public value at connect time into the connection's metadata.
type CaptureRule struct {
	Name string      `yaml:"name" json:"name"`
	From ValueSource `yaml:"from" json:"from"`
	// Path is a JSON path into the token response or the id_token's claims.
	Path string `yaml:"path,omitempty" json:"path,omitempty"`
	// Key is a callback query parameter.
	Key string `yaml:"key,omitempty" json:"key,omitempty"`
	// Optional lets the value be absent, such as a claim only some accounts carry.
	Optional bool `yaml:"optional,omitempty" json:"optional,omitempty"`
	// Verify marks a callback value as untrusted until a request with the access token
	// confirms it (architecture doc, «What the stress test adds to the core», item 13).
	Verify bool `yaml:"verify,omitempty" json:"verify,omitempty"`
	// HostSuffixes makes the value an https origin whose host ends in one of these, such as
	// .my.salesforce.com, stored as scheme://host. Only such a value can be the whole origin
	// a template starts with; DNS is egress's to check, at dial.
	HostSuffixes []string `yaml:"host_suffixes,omitempty" json:"host_suffixes,omitempty"`
	// KeepPath makes a host_suffixes value a whole https URL instead of an origin: the
	// path is kept and the host lowercased, such as Salesforce's identity URL. Such a value
	// is never written into a template, so it can be an account id, or a URL a later request
	// fetches, but never an endpoint's origin.
	KeepPath bool `yaml:"keep_path,omitempty" json:"keep_path,omitempty"`
}

// The captured names an owner_email consent reads: OpenID Connect Core 1.0 section 5.1's
// email and email_verified claims, under their own names.
const (
	OwnerEmailCapture  = "email"
	OwnerEmailVerified = "email_verified"
)

// ValueSource is where a captured value is read from.
type ValueSource string

// The three sources, from the architecture doc's «What the stress test adds to the core»,
// items 2 and 3.
const (
	FromTokenResponse ValueSource = "token_response"
	FromIDToken       ValueSource = "id_token"
	FromCallbackQuery ValueSource = "callback_query"
)

// ClientRegistrationMethod is how the OAuth client a connection uses is registered: in advance by the
// operator, the customer or the router, or on the fly. «Client registration» is the OAuth and MCP term
// (RFC 7591; MCP spec 2025-11-25, «Client Registration Approaches»).
type ClientRegistrationMethod string

// The mechanisms from the architecture doc's «Axes where providers differ», row 10. A broker's
// client is not here: a broker sits behind the CredentialStore, not in a manifest. managed is
// the provider app the router created for one customer (T40, T54 in subtasks.md on
// connectors/planning): a Slack app made with apps.manifest.create
// (https://docs.slack.dev/reference/methods/apps.manifest.create). Each value also says whose
// app it is and who registered it: operator is Stream's app, registered by the operator;
// customer is the customer's, registered by the customer; managed is the customer's,
// registered by the router.
const (
	ClientOperator ClientRegistrationMethod = "operator"
	ClientCustomer ClientRegistrationMethod = "customer"
	ClientManaged  ClientRegistrationMethod = "managed"
	ClientDCR      ClientRegistrationMethod = "dcr"
	ClientCIMD     ClientRegistrationMethod = "cimd"
)

// ClientAuthMethod is how the client authenticates at the token endpoint.
type ClientAuthMethod string

// The methods from the architecture doc's «Axes where providers differ», row 13, spelled as
// the IANA OAuth token endpoint authentication methods registry spells them (RFC 7591
// section 2; tls_client_auth from RFC 8705 section 2.1.1).
const (
	AuthNone              ClientAuthMethod = "none"
	AuthClientSecretPost  ClientAuthMethod = "client_secret_post"
	AuthClientSecretBasic ClientAuthMethod = "client_secret_basic"
	AuthPrivateKeyJWT     ClientAuthMethod = "private_key_jwt"
	AuthTLSClientAuth     ClientAuthMethod = "tls_client_auth"
)

// RateLimitScope is what the provider's limit is counted per.
type RateLimitScope string

// The scopes from the architecture doc's «Axes where providers differ», row 16 (per app,
// per workspace, per org, per user). Workspace and org are one value here, the
// provider-side tenant a connection is to: a Slack workspace, a Salesforce org, a Shopify
// store.
const (
	RateLimitPerApp    RateLimitScope = "app"
	RateLimitPerTenant RateLimitScope = "tenant"
	RateLimitPerUser   RateLimitScope = "user"
)

// RevokeTokenAccess asks Revoke to send the access token instead of the refresh token that
// RFC 7009 section 2 prefers.
const RevokeTokenAccess = "access"

// sourceHeaderMCPPrefix starts every header the MCP transport defines: Mcp-Session-Id,
// Mcp-Protocol-Version, Mcp-Method, Mcp-Name and Mcp-Param-* (go-sdk v1.8.0
// mcp/streamable_headers.go:24-29), lowercase.
const sourceHeaderMCPPrefix = "mcp-"

var (
	valueSources        = []ValueSource{FromTokenResponse, FromIDToken, FromCallbackQuery}
	clientRegistrations = []ClientRegistrationMethod{ClientOperator, ClientCustomer, ClientManaged, ClientDCR, ClientCIMD}
	clientAuthMethods   = []ClientAuthMethod{AuthNone, AuthClientSecretPost, AuthClientSecretBasic, AuthPrivateKeyJWT, AuthTLSClientAuth}
	rateLimitScopes     = []RateLimitScope{RateLimitPerApp, RateLimitPerTenant, RateLimitPerUser}
	hookPoints          = []string{HookBeforeAuthorize, HookBeforeComplete, HookAfterToken}
	// assertionAlgs are JWS algorithms (RFC 7518 section 3.1) a private_key_jwt assertion
	// may use: PS256 is what Microsoft requires for certificate credentials (architecture
	// doc, stress-test row 8), RS256 the common default for the rest.
	assertionAlgs = []string{"RS256", "PS256"}
	// sourceHeaderOwned are the request headers, lowercase, that tool_sources[].headers may not
	// set, because something else writes them: the credential (Authorization and
	// Proxy-Authorization, RFC 9110 sections 11.6.2 and 11.7.2; Cookie, RFC 6265 section
	// 5.4), the HTTP connection (Host, Content-Length, and the hop-by-hop headers of RFC 9110
	// section 7.6.1: Connection, Proxy-Connection, Keep-Alive, TE, Trailer,
	// Transfer-Encoding, Upgrade) and the MCP transport (Accept, Content-Type and Last-Event-ID,
	// go-sdk v1.8.0 mcp/streamable.go:2297-2298,2754). Every Mcp- header is the transport's
	// too (sourceHeaderMCPPrefix).
	sourceHeaderOwned = []string{"authorization", "proxy-authorization", "cookie", "host", "content-length",
		"connection", "proxy-connection", "keep-alive", "te", "trailer", "transfer-encoding", "upgrade",
		"accept", "content-type", "last-event-id"}
	// sourceHeaderValue is a field value of visible ASCII words separated by single spaces:
	// RFC 9110 section 5.5's field-vchar and SP, without obs-text, tabs or the leading and
	// trailing whitespace it forbids, so a value cannot hold a line break.
	sourceHeaderValue = regexp.MustCompile(`^[!-~]+( [!-~]+)*$`)
	// scopeSeparators: a space is RFC 6749 section 3.3; a comma is what Slack and Shopify
	// take (architecture doc, stress-test rows 4 and 5).
	scopeSeparators = []string{" ", ","}
	// revokeTokens lists the non-empty values revoke_token accepts. An empty string keeps the
	// RFC 7009 default.
	revokeTokens = []string{RevokeTokenAccess}
)

// firstMCPOnly is what Validate says about approved_digests or masked_captures on a source that
// Manifest.Approval does not read, which is every source but the first one of kind mcp.
const firstMCPOnly = "must be empty on a source of kind %q: only the first mcp source takes it"

// namedTwice is what Validate says about a name that a list holds twice.
const namedTwice = "%q is named twice"

var (
	identifier  = regexp.MustCompile(`^[a-z][a-z0-9_]*$`)
	hookName    = regexp.MustCompile(`^[a-z][a-z0-9_]*(\.[a-z][a-z0-9_]*)*$`)
	envPrefix   = regexp.MustCompile(`^[A-Z][A-Z0-9_]*$`)
	jsonPath    = regexp.MustCompile(`^\$(\.[A-Za-z0-9_-]+)+$`)
	placeholder = regexp.MustCompile(`\{([^{}]*)\}`)
	// schemaDigest is what a source's ToolSchemaDigest returns: SHA-256 in lowercase hex.
	schemaDigest = regexp.MustCompile(`^[0-9a-f]{64}$`)
	// unreserved is RFC 3986 section 2.3: a value of only these characters cannot add a
	// path segment, a query, a port or userinfo to the URL it is put in. It can still be a
	// dot segment, which render refuses on its own.
	unreserved = regexp.MustCompile(`^[A-Za-z0-9._~-]+$`)
	// hostSuffix is a dot and at least two DNS labels (RFC 1123 section 2.1), lowercase so
	// it compares with a lowercased host.
	hostSuffix = regexp.MustCompile(`^(\.[a-z0-9]([a-z0-9-]*[a-z0-9])?){2,}$`)
)

// metadataPrefix marks a placeholder that names a captured value, as the architecture doc's
// Salesforce manifest writes {metadata.instance_url}.
const metadataPrefix = "metadata."

// HookName is a hook name that must be written as a string. YAML would otherwise turn
// `before_complete: 5` into the hook name "5".
type HookName string

// UnmarshalYAML refuses anything but a string scalar.
func (n *HookName) UnmarshalYAML(node *yaml.Node) error {
	if node.Kind != yaml.ScalarNode || node.ShortTag() != "!!str" {
		return fmt.Errorf("line %d: a hook name must be a string, not %s", node.Line, node.ShortTag())
	}
	*n = HookName(node.Value)
	return nil
}

// Duration is a time.Duration written as Go writes one: 60s, 24h. It stays a string in
// JSON so a manifest stored as JSON reads back the same.
type Duration time.Duration

// MarshalText writes the duration as time.Duration.String does.
func (d Duration) MarshalText() ([]byte, error) {
	return []byte(time.Duration(d).String()), nil
}

// UnmarshalText reads what time.ParseDuration reads.
func (d *Duration) UnmarshalText(text []byte) error {
	parsed, err := time.ParseDuration(string(text))
	if err != nil {
		return err
	}
	*d = Duration(parsed)
	return nil
}

// ParseManifest reads a manifest from YAML or JSON (JSON is read as YAML, which it is a
// subset of) and validates it. A field the schema does not know is an error, so a typo is
// not silently a missing policy.
//
// Anchors and aliases are refused: a manifest a customer uploads (T6) must not expand one
// node into many, and nothing in a manifest needs to repeat itself.
func ParseManifest(raw []byte) (Manifest, error) {
	var tree yaml.Node
	if err := yaml.Unmarshal(raw, &tree); err != nil {
		return Manifest{}, fmt.Errorf("manifest: %w", err)
	}
	if line := aliasLine(&tree); line > 0 {
		return Manifest{}, fmt.Errorf("manifest: line %d: anchors and aliases are not allowed", line)
	}
	var m Manifest
	decoder := yaml.NewDecoder(bytes.NewReader(raw))
	decoder.KnownFields(true)
	if err := decoder.Decode(&m); err != nil {
		return Manifest{}, fmt.Errorf("manifest: %w", err)
	}
	if err := m.Validate(); err != nil {
		return Manifest{}, err
	}
	return m, nil
}

// manifestFields is Manifest without its decoders, so they can decode into it.
type manifestFields Manifest

// manifestWithOtherName is a manifest as it may be written: with its tool sources under
// tool_sources or under sources. A manifest file says tool_sources, and one written before the
// rename says sources. Stored JSON says sources, the key a build from before the rename reads,
// and the decoder takes tool_sources too.
type manifestWithOtherName struct {
	manifestFields `yaml:",inline"`
	// OtherName holds the same list under the other name: `sources` in a manifest file, `tool_sources` in stored JSON.
	OtherName []SourceRule `yaml:"sources" json:"tool_sources"`
}

// manifest is the decoded manifest, its tool sources taken from whichever name holds them. A
// field given under both names is refused, since nothing says which of the two lists is meant.
func (m manifestWithOtherName) manifest() (Manifest, error) {
	decoded := Manifest(m.manifestFields)
	if m.OtherName == nil {
		return decoded, nil
	}
	if decoded.ToolSources != nil {
		return Manifest{}, errors.New("sources and tool_sources are both set: sources is the old name, so keep only tool_sources")
	}
	decoded.ToolSources = m.OtherName
	return decoded, nil
}

// UnmarshalYAML reads a manifest with its tool sources under either name. It takes the
// decode function rather than the node, since that function keeps ParseManifest's refusal of
// a field the schema does not know, which a node's own Decode drops.
func (m *Manifest) UnmarshalYAML(decode func(any) error) error {
	var written manifestWithOtherName
	if err := decode(&written); err != nil {
		return err
	}
	decoded, err := written.manifest()
	if err != nil {
		return err
	}
	*m = decoded
	return nil
}

// UnmarshalJSON reads a stored manifest with its tool sources under either name. Marshal
// writes sources.
func (m *Manifest) UnmarshalJSON(raw []byte) error {
	var written manifestWithOtherName
	if err := json.Unmarshal(raw, &written); err != nil {
		return err
	}
	decoded, err := written.manifest()
	if err != nil {
		return err
	}
	*m = decoded
	return nil
}

// Validate reports every problem at once, each naming the field and, for a template, the
// variable.
func (m Manifest) Validate() error {
	if err := m.problems(); err != nil {
		return stack.Wrap(fmt.Errorf("manifest %q: %w", m.ID, err))
	}
	return nil
}

// problem is one rule that a manifest breaks. It has the field and the reason.
type problem struct {
	field, text string
}

func (p problem) Error() string { return p.field + ": " + p.text }

// problems is every problem that Validate reports, without the id of the manifest, for a
// caller that sent the id (CustomManifest). Each one is a problem. It is nil when there is no
// problem.
func (m Manifest) problems() error {
	var errs []error
	fail := func(field, format string, args ...any) {
		errs = append(errs, problem{field: field, text: fmt.Sprintf(format, args...)})
	}
	if !identifier.MatchString(m.ID) {
		fail("id", "%q is not a lowercase identifier", m.ID)
	}
	if m.Revision < 1 {
		fail("revision", "must be at least 1")
	}
	if m.Name == "" {
		fail("name", "must not be empty")
	}
	if m.Owners != nil && len(m.Owners) == 0 {
		fail("owners", "must list %s, %s or both: leave it out to allow both", OwnerApp, OwnerUser)
	}
	for i, owner := range m.Owners {
		field := fmt.Sprintf("owners[%d]", i)
		if !slices.Contains(ConnectionOwners(), owner) {
			fail(field, "%q is not one of %v", owner, ConnectionOwners())
		} else if slices.Index(m.Owners, owner) < i {
			fail(field, "%q is listed twice", owner)
		}
	}

	if m.Setup.URL != "" {
		if u, err := url.Parse(m.Setup.URL); err != nil || u.Scheme != "https" || u.Host == "" {
			fail("setup.url", "%q is not an https URL", m.Setup.URL)
		}
	}
	for i, step := range m.Setup.Steps {
		if step.Title == "" || step.Description == "" {
			fail(fmt.Sprintf("setup.steps[%d]", i), "a step needs a title and a description")
		}
	}

	if m.ProviderApp != (ProviderAppText{}) && !m.ReadsProviderAppEvents() {
		fail("provider_app", "is only for a channel that reads events from the customer's own app: "+
			"set channel.verifier.secret to provider_app, or add customer to client.registration")
	}

	inputs := map[string]Input{}
	for i, in := range m.Inputs {
		field := fmt.Sprintf("inputs[%d]", i)
		if !identifier.MatchString(in.Name) {
			fail(field+".name", "%q is not a lowercase identifier", in.Name)
			continue
		}
		if _, seen := inputs[in.Name]; seen {
			fail(field+".name", "%q is declared twice", in.Name)
		}
		inputs[in.Name] = in
		if len(in.Enum) == 0 && in.Pattern == "" {
			fail(field, "input %q needs an enum or a pattern", in.Name)
		}
		if in.Pattern != "" {
			if _, err := regexp.Compile(in.Pattern); err != nil {
				fail(field+".pattern", "%v", err)
				continue
			}
		}
		if in.Default != "" {
			if err := in.check(in.Default); err != nil {
				fail(field+".default", "%v", err)
			}
			if in.Optional {
				fail(field+".optional", "input %q has a default, so it is never absent: remove optional or the default", in.Name)
			}
		}
	}

	for _, name := range slices.Sorted(maps.Keys(m.Vars)) {
		field := "vars." + name
		v := m.Vars[name]
		if !identifier.MatchString(name) {
			fail(field, "%q is not a lowercase identifier", name)
		}
		if _, clash := inputs[name]; clash {
			fail(field, "%q is also an input", name)
		}
		from, ok := inputs[v.From]
		if !ok || len(from.Enum) == 0 {
			fail(field+".from", "%q is not a declared enum input", v.From)
			continue
		}
		if from.Optional {
			fail(field+".from", "%q is optional, and a connection made without it has no value for this entry: remove optional or the entry", v.From)
		}
		for _, value := range from.Enum {
			if _, ok := v.Values[value]; !ok {
				fail(field+".values", "no value for %s %q", v.From, value)
			}
		}
		for value := range v.Values {
			if !slices.Contains(from.Enum, value) {
				fail(field+".values", "%q is not in the enum of %s", value, v.From)
			}
		}
	}

	captures := map[string]CaptureRule{}
	for i, rule := range m.Capture {
		field := fmt.Sprintf("capture[%d]", i)
		if !identifier.MatchString(rule.Name) {
			fail(field+".name", "%q is not a lowercase identifier", rule.Name)
		}
		if _, seen := captures[rule.Name]; seen {
			fail(field+".name", "%q is captured twice", rule.Name)
		}
		captures[rule.Name] = rule
		if _, clash := inputs[rule.Name]; clash {
			fail(field+".name", "%q is also an input", rule.Name)
		}
		for j, suffix := range rule.HostSuffixes {
			if !hostSuffix.MatchString(suffix) {
				fail(fmt.Sprintf("%s.host_suffixes[%d]", field, j), "%q is not a lowercase .domain suffix of two labels or more", suffix)
			}
		}
		if rule.KeepPath && len(rule.HostSuffixes) == 0 {
			fail(field+".keep_path", "keep_path needs host_suffixes: a URL that may be fetched stays under known hosts")
		}
		switch rule.From {
		case FromCallbackQuery:
			if rule.Key == "" || rule.Path != "" {
				fail(field, "a callback_query rule reads a key, not a path")
			}
			if len(rule.HostSuffixes) > 0 {
				fail(field+".host_suffixes", "a callback_query value is never an origin: the browser controls it")
			}
		case FromTokenResponse, FromIDToken:
			if !jsonPath.MatchString(rule.Path) || rule.Key != "" {
				fail(field+".path", "%q is not a JSON path of member names, such as $.team.id", rule.Path)
			}
			if rule.Verify {
				fail(field+".verify", "only a callback_query value is unverified; %s comes from the provider", rule.From)
			}
		default:
			fail(field+".from", "%q is not one of %v", rule.From, valueSources)
		}
	}

	if email := captures[OwnerEmailCapture]; m.OwnerEmail && (email.From != FromIDToken || email.Optional) {
		fail("owner_email", "needs a capture rule named %s, from the id_token and not optional", OwnerEmailCapture)
	}
	// An email_verified the consent reads is the same id_token's word on that email, never the
	// callback's (browser-controlled) or another source's. It may be optional: a provider that
	// sends none leaves only the email to compare.
	if verified, ok := captures[OwnerEmailVerified]; m.OwnerEmail && ok && verified.From != FromIDToken {
		fail("owner_email", "a capture rule named %s must come from the id_token", OwnerEmailVerified)
	}

	for i, name := range m.Identity {
		field := fmt.Sprintf("identity[%d]", i)
		rule, ok := captures[name]
		in, input := inputs[name]
		if !ok && !input {
			fail(field, "%q is not an input or a captured name", name)
		} else if rule.Optional || in.Optional {
			fail(field, "%q is optional, and an account id cannot be", name)
		}
		if slices.Index(m.Identity, name) != i {
			fail(field, "%q is listed twice", name)
		}
	}

	m.checkEndpointSet(fail, "endpoints", m.Endpoints, inputs, captures)
	// Resolve refuses a connection of the scheme without an optional input its endpoints name, so
	// here every input counts as given.
	given := maps.Clone(inputs)
	for name, in := range given {
		in.Optional = false
		given[name] = in
	}
	for _, scheme := range slices.Sorted(maps.Keys(m.SchemeEndpoints)) {
		field := "scheme_endpoints." + scheme
		if !slices.Contains(m.Schemes, scheme) {
			fail(field, "%q is not in schemes", scheme)
		}
		m.checkEndpointSet(fail, field, m.SchemeEndpoints[scheme], given, captures)
	}

	if len(m.Schemes) == 0 {
		fail("schemes", "is empty")
	}
	for i, scheme := range m.Schemes {
		if !identifier.MatchString(scheme) {
			fail(fmt.Sprintf("schemes[%d]", i), "%q is not a lowercase identifier", scheme)
		} else if slices.Index(m.Schemes, scheme) != i {
			fail(fmt.Sprintf("schemes[%d]", i), "must be unique")
		}
	}

	for i, registration := range m.Client.Registration {
		if !slices.Contains(clientRegistrations, registration) {
			fail(fmt.Sprintf("client.registration[%d]", i), "%q is not one of %v", registration, clientRegistrations)
		}
	}
	if m.Client.AuthMethod != "" && !slices.Contains(clientAuthMethods, m.Client.AuthMethod) {
		fail("client.auth_method", "%q is not one of %v", m.Client.AuthMethod, clientAuthMethods)
	}
	if m.Client.AuthMethod == AuthPrivateKeyJWT && !slices.Contains(assertionAlgs, m.Client.Alg) {
		fail("client.alg", "must be %s if auth_method is %q", quote.OneOf(assertionAlgs), AuthPrivateKeyJWT)
	}
	if m.Client.AuthMethod != AuthPrivateKeyJWT && m.Client.Alg != "" {
		fail("client.alg", "must be empty if auth_method is not %q", AuthPrivateKeyJWT)
	}
	if m.Client.Env != "" && !envPrefix.MatchString(m.Client.Env) {
		fail("client.env", "%q is not an uppercase variable prefix", m.Client.Env)
	}

	if m.Scopes.Separator != "" && !slices.Contains(scopeSeparators, m.Scopes.Separator) {
		fail("scopes.separator", "%q is not one of %q", m.Scopes.Separator, scopeSeparators)
	}
	if m.Scopes.Narrowable && len(m.Scopes.List) == 0 {
		fail("scopes.narrowable", "must be false if scopes.list is empty")
	}
	m.checkCoveredBy(fail)

	if m.Refresh.Margin < 0 || m.Refresh.Grace < 0 || m.Refresh.AccessTTL < 0 || m.Refresh.RefreshTTL < 0 {
		fail("refresh", "durations cannot be negative")
	}

	if m.RateLimit.Per != "" && !slices.Contains(rateLimitScopes, m.RateLimit.Per) {
		fail("rate_limit.per", "%q is not one of %v", m.RateLimit.Per, rateLimitScopes)
	}
	if m.RateLimit.Bucket < 0 || m.RateLimit.LeakPerSecond < 0 {
		fail("rate_limit", "bucket and leak_per_second cannot be negative")
	}
	if m.RateLimit.MaxConcurrentCalls < 0 {
		fail("rate_limit.max_concurrent_calls", "cannot be negative")
	}

	if m.RevokeToken != "" && !slices.Contains(revokeTokens, m.RevokeToken) {
		fail("revoke_token", "%q is not one of %v", m.RevokeToken, revokeTokens)
	}

	httpTools := map[string]int{}
	for i, source := range m.ToolSources {
		for _, tool := range source.HTTPTools {
			httpTools[tool.Name] = i
		}
	}
	for i, source := range m.ToolSources {
		field := fmt.Sprintf("tool_sources[%d]", i)
		if !identifier.MatchString(source.Kind) {
			fail(field+".kind", "%q is not a lowercase identifier", source.Kind)
		}
		if source.Endpoint == CredentialCheck {
			fail(field+".endpoint", "%q is only for credential checks, not a tool source", source.Endpoint)
		} else {
			if _, ok := m.Endpoints[source.Endpoint]; !ok {
				fail(field+".endpoint", "%q is not a declared endpoint", source.Endpoint)
			}
			for _, scheme := range slices.Sorted(maps.Keys(m.SchemeEndpoints)) {
				if _, ok := m.SchemeEndpoints[scheme][source.Endpoint]; !ok {
					fail(field+".endpoint", "%q is not declared in scheme_endpoints.%s", source.Endpoint, scheme)
				}
			}
		}
		headers := map[string]bool{}
		for _, name := range slices.Sorted(maps.Keys(source.Headers)) {
			field := field + ".headers." + name
			lower := strings.ToLower(name)
			switch {
			case !headerName.MatchString(name):
				fail(field, "%q is not a header name", name)
			case slices.Contains(sourceHeaderOwned, lower) || strings.HasPrefix(lower, sourceHeaderMCPPrefix):
				fail(field, "is written by the credential, the HTTP connection or the MCP transport")
			case headers[lower]:
				fail(field, "is named twice, in another case")
			case !sourceHeaderValue.MatchString(source.Headers[name]):
				fail(field, "is not visible ASCII words separated by single spaces")
			}
			headers[lower] = true
		}
		named := map[string]bool{}
		for j, tool := range source.Tools {
			field := fmt.Sprintf("%s.tools[%d]", field, j)
			if tool.Name == "" {
				fail(field+".name", "is required")
			}
			if named[tool.Name] {
				fail(field+".name", namedTwice, tool.Name)
			}
			named[tool.Name] = true
			if len(tool.NeedsScopes) == 0 && len(tool.ApprovedDigests) == 0 {
				fail(field+".needs_scopes", "is required when approved_digests is empty: a tool that needs no scope is left out")
			}
			if httpSource, found := httpTools[tool.Name]; found && len(tool.ApprovedDigests) > 0 {
				fail(field+".approved_digests", "must be empty: %q is a tool of tool_sources[%d], an http source, and only a tool of an mcp source can be approved", tool.Name, httpSource)
			}
			approved := map[string]bool{}
			for k, digest := range tool.ApprovedDigests {
				field := fmt.Sprintf("%s.approved_digests[%d]", field, k)
				if !schemaDigest.MatchString(digest) {
					fail(field, "%q is not a SHA-256 in lowercase hex", digest)
				}
				if approved[digest] {
					fail(field, namedTwice, digest)
				}
				approved[digest] = true
			}
		}
		if source.Kind == SourceKindHTTP {
			// The http source reads only the first one (HTTPSource), as the mcp source does.
			if HTTPSource(m.ToolSources) != &m.ToolSources[i] {
				fail(field+".kind", "is http a second time: a manifest has at most one http source")
			}
			checkHTTPSource(fail, field, source)
			// An import has no request schema to cap it (maxLength on CustomHTTPAPI.base_url).
			if endpoint := m.Endpoints[source.Endpoint]; len(endpoint) > maxHTTPPath {
				fail("endpoints."+source.Endpoint, "is over %d bytes", maxHTTPPath)
			}
		} else if len(source.HTTPTools) > 0 {
			fail(field+".http_tools", "is set only on a source of kind %s", SourceKindHTTP)
		}
		if source.Kind != SourceKindHTTP && MCPSource(m.ToolSources) != &m.ToolSources[i] {
			if len(source.MaskedCaptures) > 0 {
				fail(field+".masked_captures", firstMCPOnly, source.Kind)
			}
			for j, tool := range source.Tools {
				if len(tool.ApprovedDigests) > 0 {
					fail(fmt.Sprintf("%s.tools[%d].approved_digests", field, j), firstMCPOnly, source.Kind)
				}
			}
		}
		masked := map[string]bool{}
		for j, capture := range source.MaskedCaptures {
			field := fmt.Sprintf("%s.masked_captures[%d]", field, j)
			if _, found := captures[capture]; !found {
				fail(field, "%q is not a capture of the manifest", capture)
			}
			if masked[capture] {
				fail(field, namedTwice, capture)
			}
			masked[capture] = true
		}
		readOnly := map[string]bool{}
		for j, tool := range source.ReadOnlyTools {
			field := fmt.Sprintf("%s.read_only_tools[%d]", field, j)
			if tool == "" {
				fail(field, "is empty")
			}
			if readOnly[tool] {
				fail(field, namedTwice, tool)
			}
			readOnly[tool] = true
		}
	}

	if m.Channel != nil {
		m.checkChannel(fail, inputs, captures)
	}
	if m.Sandbox != nil {
		m.checkSandbox(fail)
	}

	for _, point := range slices.Sorted(maps.Keys(m.Hooks)) {
		field := "hooks." + point
		if !slices.Contains(hookPoints, point) {
			fail(field, "%q is not one of %v", point, hookPoints)
		}
		if !hookName.MatchString(string(m.Hooks[point])) {
			fail(field, "%q is not a dotted lowercase hook name", m.Hooks[point])
		}
	}

	marked := map[int]bool{}
	for i, entry := range m.BrokenRevisions {
		field := fmt.Sprintf("broken_revisions[%d]", i)
		if strings.TrimSpace(entry.Reason) == "" {
			fail(field+".reason", "is required: it is what a person reconnecting is told")
		}
		if len(entry.Revisions) == 0 {
			fail(field+".revisions", "is empty")
		}
		for _, revision := range entry.Revisions {
			switch {
			case revision < 1 || revision >= m.Revision:
				fail(field+".revisions", "%d is not an earlier revision: it must be from 1 to %d", revision, m.Revision-1)
			case marked[revision]:
				fail(field+".revisions", "%d is listed twice", revision)
			}
			marked[revision] = true
		}
	}

	return errors.Join(errs...)
}

// checkEndpointSet is the rules for a set of endpoints: each role is a lowercase identifier and
// each template follows checkTemplate. field is the set's name in a problem.
func (m Manifest) checkEndpointSet(fail func(field, format string, args ...any), field string, templates map[string]string, inputs map[string]Input, captures map[string]CaptureRule) {
	for _, role := range slices.Sorted(maps.Keys(templates)) {
		field := field + "." + role
		if !identifier.MatchString(role) {
			fail(field, "%q is not a lowercase identifier", role)
		}
		if err := m.checkTemplate(templates[role], inputs, captures, nil, role == CredentialCheck); err != nil {
			fail(field, "%v", err)
		}
	}
}

// Resolve returns the manifest for one connection, with its inputs' defaults applied and its
// scheme's own endpoints if it has any. It leaves out an optional input the connection did not
// give, and an endpoint that needs a value not captured yet.
func (m Manifest) Resolve(scheme string, inputs, metadata map[string]string) (ResolvedManifest, error) {
	if !slices.Contains(m.Schemes, scheme) {
		return ResolvedManifest{}, stack.Wrap(fmt.Errorf("the connector with ID %q has no auth scheme %q", m.ID, quote.Value(scheme)))
	}
	resolved := map[string]string{}
	for _, name := range slices.Sorted(maps.Keys(inputs)) {
		if !m.declaresInput(name) {
			return ResolvedManifest{}, stack.Wrap(fmt.Errorf("the connector with ID %q has no input %q", m.ID, quote.Value(name)))
		}
	}
	for _, in := range m.Inputs {
		value, ok := inputs[in.Name]
		if !ok && in.Optional {
			continue
		}
		if !ok {
			value = in.Default
		}
		// An optional input sent empty is still a value, so it is checked against its pattern or enum.
		if value == "" && !in.Optional {
			return ResolvedManifest{}, stack.Wrap(fmt.Errorf("inputs.%s must not be empty", in.Name))
		}
		if err := in.check(value); err != nil {
			return ResolvedManifest{}, stack.Wrap(fmt.Errorf("inputs.%s %w", in.Name, err))
		}
		resolved[in.Name] = value
	}
	for _, name := range slices.Sorted(maps.Keys(metadata)) {
		if !m.captures(name) {
			return ResolvedManifest{}, stack.Wrap(fmt.Errorf("manifest %q: metadata %q is not captured by this manifest", m.ID, name))
		}
	}

	templates := m.Endpoints
	if own, ok := m.SchemeEndpoints[scheme]; ok {
		templates = own
	}
	endpoints := map[string]string{}
	for _, role := range slices.Sorted(maps.Keys(templates)) {
		// Validate has already checked the braces. Only a scheme's own endpoints may name an optional input.
		names, _ := placeholderNames(templates[role])
		for _, name := range names {
			if _, given := resolved[name]; !given && m.declaresInput(name) {
				return ResolvedManifest{}, stack.Wrap(fmt.Errorf("inputs.%s is required when auth_scheme is %q", name, scheme))
			}
		}
		endpoint, complete, err := m.render(templates[role], resolved, metadata, nil, role == CredentialCheck)
		if err != nil {
			return ResolvedManifest{}, stack.Wrap(fmt.Errorf("manifest %q: endpoints.%s: %w", m.ID, role, err))
		}
		if complete {
			endpoints[role] = endpoint
		}
	}
	hooks := map[string]string{}
	for point, name := range m.Hooks {
		hooks[point] = string(name)
	}
	return ResolvedManifest{
		Channel:         m.Channel,
		Sandbox:         m.Sandbox,
		vars:            maps.Clone(m.Vars),
		ConnectorID:     m.ID,
		Revision:        m.Revision,
		Scheme:          scheme,
		Endpoints:       endpoints,
		Inputs:          resolved,
		Metadata:        maps.Clone(metadata),
		Hooks:           hooks,
		Client:          m.Client,
		AuthorizeParams: maps.Clone(m.AuthorizeParams),
		TokenParams:     maps.Clone(m.TokenParams),
		Scopes:          m.Scopes,
		Identity:        slices.Clone(m.Identity),
		Capture:         slices.Clone(m.Capture),
		OwnerEmail:      m.OwnerEmail,
		RevokeToken:     m.RevokeToken,
		Refresh:         m.Refresh,
		RateLimit:       m.RateLimit,
		ToolSources:     slices.Clone(m.ToolSources),
	}, nil
}

// ResolveStored is Resolve for the inputs and captured values a connection stored. They may be
// from an earlier revision, since a consent reads them on the latest revision before it moves the
// connection there, and a token saved again keeps the captured values when it moves one. m cannot
// name an input or a captured value it does not declare, so those are left out.
func (m Manifest) ResolveStored(scheme string, inputs, metadata map[string]string) (ResolvedManifest, error) {
	inputs, metadata = maps.Clone(inputs), maps.Clone(metadata)
	maps.DeleteFunc(inputs, func(name, _ string) bool { return !m.declaresInput(name) })
	maps.DeleteFunc(metadata, func(name, _ string) bool { return !m.captures(name) })
	return m.Resolve(scheme, inputs, metadata)
}

// Apply applies the resolved manifest's capture and identity rules to what a consent returned:
// the callback query and the token endpoint's response body. An id_token is read only from
// that body, never from a callback, so its claims arrived over the back channel and its
// signature is not checked here (OpenID Connect Core 1.0, section 3.1.3.7, item 6).
//
// AccountInfo.Unverified lists the values a rule marked verify; when an identity part is among
// them, so is the account id.
func (m ResolvedManifest) Apply(query url.Values, tokenResponse json.RawMessage) (AccountInfo, error) {
	var token, claims map[string]any
	var tokenErr, claimsErr error
	if slices.ContainsFunc(m.Capture, func(rule CaptureRule) bool { return rule.From != FromCallbackQuery }) {
		token, tokenErr = decodeObject(tokenResponse)
	}
	if slices.ContainsFunc(m.Capture, func(rule CaptureRule) bool { return rule.From == FromIDToken }) {
		if claimsErr = tokenErr; claimsErr == nil {
			claims, claimsErr = idTokenClaims(token)
		}
	}

	account := AccountInfo{Metadata: map[string]string{}}
	for _, rule := range m.Capture {
		var value string
		var found bool
		var err error
		switch rule.From {
		case FromCallbackQuery:
			if len(query[rule.Key]) > 1 {
				err = fmt.Errorf("callback query has %d values for %s", len(query[rule.Key]), rule.Key)
			}
			value = query.Get(rule.Key)
			found = value != ""
		case FromTokenResponse:
			if err = tokenErr; err == nil {
				value, found, err = lookup(token, rule.Path)
			}
		case FromIDToken:
			if err = claimsErr; err == nil {
				value, found, err = lookup(claims, rule.Path)
			}
		}
		if err != nil {
			return AccountInfo{}, fmt.Errorf("capture %s: %w", rule.Name, err)
		}
		if !found {
			if rule.Optional {
				continue
			}
			return AccountInfo{}, fmt.Errorf("capture %s: %s has no %s", rule.Name, rule.From, rule.Key+rule.Path)
		}
		if len(rule.HostSuffixes) > 0 {
			if value, err = httpsUnder(value, rule.HostSuffixes, rule.KeepPath); err != nil {
				return AccountInfo{}, fmt.Errorf("capture %s: %w", rule.Name, err)
			}
		}
		// Refused here as well as in render, so a caller that stores AccountInfo before the
		// next Resolve never keeps a dot segment as metadata or as the account id.
		if isDotSegment(value) {
			return AccountInfo{}, fmt.Errorf("capture %s: %q is a dot segment (RFC 3986 section 3.3)", rule.Name, value)
		}
		account.Metadata[rule.Name] = value
		if rule.Verify {
			account.Unverified = append(account.Unverified, rule.Name)
		}
	}

	parts := make([]string, 0, len(m.Identity))
	for _, name := range m.Identity {
		part, ok := m.Inputs[name]
		if !ok {
			part = account.Metadata[name]
		}
		if isDotSegment(part) {
			return AccountInfo{}, fmt.Errorf("identity %s: %q is a dot segment (RFC 3986 section 3.3)", name, part)
		}
		parts = append(parts, part)
	}
	account.AccountID = strings.Join(parts, ":")
	return account, nil
}

// check is whether a value is allowed for this input.
func (in Input) check(value string) error {
	if len(in.Enum) > 0 && !slices.Contains(in.Enum, value) {
		return stack.Wrap(fmt.Errorf("must be %s", quote.OneOf(in.Enum)))
	}
	if in.Pattern != "" && !regexp.MustCompile(`^(?:`+in.Pattern+`)$`).MatchString(value) {
		return stack.Wrap(fmt.Errorf("must match the pattern %q", in.Pattern))
	}
	return nil
}

// checkTemplate is whether every placeholder in a template names something the manifest
// declares, and whether the template can only become an https URL. extra is the names a
// channel reply adds, values from a message, which may sit anywhere outside the host.
// allowQuery allows a fixed query string (with no placeholders) for credential_check alone.
func (m Manifest) checkTemplate(template string, inputs map[string]Input, captures map[string]CaptureRule, extra map[string]bool, allowQuery bool) error {
	if strings.ContainsAny(placeholder.ReplaceAllString(template, ""), "{}") {
		return stack.Wrap(errors.New("must not have a { or } outside a {name} placeholder"))
	}
	queryStart := -1
	if allowQuery {
		if strings.Contains(template, "#") {
			return stack.Wrap(errors.New("must not have a fragment"))
		}
		queryStart = strings.Index(template, "?")
		if queryStart >= 0 && queryStart == len(template)-1 {
			return stack.Wrap(errors.New("must not end with an empty query"))
		}
	}
	matches := placeholder.FindAllStringSubmatchIndex(template, -1)
	// authorityEnd is where the host and port end: the first slash after https://, or the
	// end of a placeholder that is the whole origin.
	var authorityEnd int
	switch {
	case strings.HasPrefix(template, "https://"):
		authorityEnd = len(template)
		if slash := strings.Index(template[len("https://"):], "/"); slash >= 0 {
			authorityEnd = len("https://") + slash
		}
	case len(matches) > 0 && matches[0][0] == 0:
		authorityEnd = matches[0][1]
		if authorityEnd < len(template) && template[authorityEnd] != '/' {
			return stack.Wrap(errors.New("must have / or nothing after a {name} placeholder at the start"))
		}
	default:
		return stack.Wrap(errors.New("must start with https:// or a {name} placeholder"))
	}
	for _, match := range matches {
		name := template[match[2]:match[3]]
		if queryStart >= 0 && match[0] > queryStart {
			return stack.Wrap(fmt.Errorf("{%s} is in the query string: a query string must be fixed", name))
		}
		captured, isCaptured := strings.CutPrefix(name, metadataPrefix)
		if isCaptured {
			rule, declared := captures[captured]
			if !declared {
				return stack.Wrap(fmt.Errorf("{%s}: %q is not a captured name", name, captured))
			}
			if rule.KeepPath {
				return stack.Wrap(fmt.Errorf("{%s}: capture %q keeps its path, so it is a whole URL and never part of a template", name, captured))
			}
			if match[0] < authorityEnd {
				if rule.From == FromCallbackQuery {
					return stack.Wrap(fmt.Errorf("{%s} would pick the host from the callback query, which the browser controls", name))
				}
				if match[0] != 0 {
					return stack.Wrap(fmt.Errorf("{%s} is in the host: a captured value is either the whole origin or outside the host", name))
				}
				if len(rule.HostSuffixes) == 0 {
					return stack.Wrap(fmt.Errorf("{%s} is the whole origin, so capture %q needs host_suffixes", name, captured))
				}
			}
			continue
		}
		if extra[name] {
			if match[0] < authorityEnd {
				return stack.Wrap(fmt.Errorf("{%s} is in the host: a value from a message never picks where a request goes", name))
			}
			continue
		}
		if extra != nil && (strings.HasPrefix(name, threadPrefix) || name == replyProviderUnitID) {
			return stack.Wrap(fmt.Errorf("{%s} is not a declared thread key part or provider_unit_id", name))
		}
		in, input := inputs[name]
		_, isVar := m.Vars[name]
		if !input && !isVar {
			return stack.Wrap(fmt.Errorf("must not have the placeholder %q: it is not an input, a vars entry or a captured name", "{"+quote.Value(name)+"}"))
		}
		if in.Optional {
			return stack.Wrap(fmt.Errorf("{%s} is an optional input, and a connection made without it has no value here: remove optional or the placeholder", name))
		}
		if match[0] == 0 {
			return stack.Wrap(fmt.Errorf("{%s}: only a captured value with host_suffixes can be the whole origin; write https://{%s}", name, name))
		}
	}
	return nil
}

// render fills a template. complete is false when it names a captured value the connection
// does not have yet. A var goes in as written; an input or a captured value goes in only as
// unreserved characters that are not a dot segment, or, for a captured value with
// host_suffixes, as the whole origin a template starts with. So neither can move the
// request to another host, nor remove a path segment the template wrote. extra is a channel
// reply's values from a message, which go in as an input does.
func (m Manifest) render(template string, inputs, metadata, extra map[string]string, allowQuery bool) (rendered string, complete bool, err error) {
	var b strings.Builder
	last := 0
	for _, match := range placeholder.FindAllStringSubmatchIndex(template, -1) {
		b.WriteString(template[last:match[0]])
		last = match[1]
		name := template[match[2]:match[3]]
		if v, ok := m.Vars[name]; ok {
			b.WriteString(v.Values[inputs[v.From]])
			continue
		}
		value, ok := inputs[name]
		if fromMessage, isExtra := extra[name]; isExtra {
			value = fromMessage
		}
		if captured, isCaptured := strings.CutPrefix(name, metadataPrefix); isCaptured {
			if value, ok = metadata[captured]; !ok {
				return "", false, nil
			}
		}
		if match[0] == 0 {
			i := slices.IndexFunc(m.Capture, func(rule CaptureRule) bool { return metadataPrefix+rule.Name == name })
			if i < 0 {
				return "", false, stack.Wrap(fmt.Errorf("{%s}: only a captured value with host_suffixes can be the whole origin", name))
			}
			if value, err = httpsUnder(value, m.Capture[i].HostSuffixes, false); err != nil {
				return "", false, stack.Wrap(fmt.Errorf("{%s}: %w", name, err))
			}
		} else if !unreserved.MatchString(value) {
			return "", false, stack.Wrap(fmt.Errorf("{%s}: %q has characters outside RFC 3986 unreserved", name, redactedNonUnreserved(value)))
		} else if isDotSegment(value) {
			return "", false, stack.Wrap(fmt.Errorf("{%s}: %q is a dot segment (RFC 3986 section 3.3), which removes part of the path", name, value))
		}
		b.WriteString(value)
	}
	b.WriteString(template[last:])
	rendered = b.String()
	// The same shape the egress check accepts (internal/egress): https, a host, no
	// userinfo, no fragment, and no query except on credential_check (which may carry a
	// fixed query string that vars must not add to or alter).
	var fixedQuery string
	if allowQuery {
		_, fixedQuery, _ = strings.Cut(template, "?")
	}
	parsed, err := url.Parse(rendered)
	if err != nil || parsed.Scheme != "https" || parsed.Host == "" || parsed.User != nil ||
		parsed.Fragment != "" || strings.Contains(rendered, "#") || parsed.ForceQuery {
		if allowQuery {
			return "", false, stack.Wrap(fmt.Errorf("%q is not an https URL without userinfo or fragment", hostOnlyURL(rendered)))
		}
		return "", false, stack.Wrap(fmt.Errorf("%q is not an https URL without userinfo, query or fragment", hostOnlyURL(rendered)))
	}
	if parsed.RawQuery != fixedQuery {
		if allowQuery {
			return "", false, stack.Wrap(fmt.Errorf("%q changed the template's query string", hostOnlyURL(rendered)))
		}
		return "", false, stack.Wrap(fmt.Errorf("%q is not an https URL without userinfo, query or fragment", hostOnlyURL(rendered)))
	}
	return rendered, true, nil
}

// httpsUnder is value as scheme://host when it is an https origin on a DNS name ending in
// one of suffixes, with no port, path, query or fragment. With keepPath the value may also
// carry a path, kept as written but for dot segments, which are refused; it is returned as
// scheme://host/path. An IP literal is refused: a provider's API host is a name, and egress
// checks the address the name resolves to.
func httpsUnder(value string, suffixes []string, keepPath bool) (string, error) {
	parsed, err := url.Parse(value)
	if err != nil || parsed.Scheme != "https" || parsed.Opaque != "" || parsed.User != nil ||
		parsed.Host == "" || parsed.Port() != "" || parsed.RawQuery != "" || parsed.ForceQuery ||
		strings.Contains(value, "#") {
		return "", stack.Wrap(fmt.Errorf("%q is not an https URL without userinfo, port, query or fragment", hostOnlyURL(value)))
	}
	path := strings.TrimSuffix(parsed.EscapedPath(), "/")
	if !keepPath && path != "" {
		return "", stack.Wrap(fmt.Errorf("%q is not an https origin of a host alone", hostOnlyURL(value)))
	}
	// Checked on the decoded path, since %2e%2e is a dot segment too (RFC 3986 section 6.2.2.2).
	if slices.ContainsFunc(strings.Split(parsed.Path, "/"), isDotSegment) {
		return "", stack.Wrap(fmt.Errorf("%q has a dot segment in its path (RFC 3986 section 3.3)", hostOnlyURL(value)))
	}
	host := strings.ToLower(parsed.Hostname())
	if _, err := netip.ParseAddr(host); err == nil {
		return "", stack.Wrap(fmt.Errorf("%q is an IP address, not a host name", hostOnlyURL(value)))
	}
	for _, suffix := range suffixes {
		if strings.HasSuffix(host, suffix) && len(host) > len(suffix) {
			return "https://" + host + path, nil
		}
	}
	return "", stack.Wrap(fmt.Errorf("%q is not under %v", hostOnlyURL(value), suffixes))
}

// isDotSegment is whether a value is a path segment that moves up or stays put when a path
// is normalized (RFC 3986 section 5.2.4), so it would change which path a request hits.
func isDotSegment(value string) bool {
	return value == "." || value == ".."
}

// redactedNonUnreserved reduces URL-shaped values to scheme://host or "<url>" because
// KeepHosts misses spaced hosts, relative paths, and opaque schemes.
func redactedNonUnreserved(value string) string {
	if isURLShaped(value) {
		return hostOnlyURL(value)
	}
	return quote.Value(value)
}

// urlSchemePrefix matches the RFC 3986 section 3.1 scheme grammar, so opaque or single-slash
// URIs are still redacted as URLs.
var urlSchemePrefix = regexp.MustCompile(`^[A-Za-z][A-Za-z0-9+.-]*:`)

func isURLShaped(value string) bool {
	trimmed := strings.TrimSpace(value)
	return strings.Contains(value, "://") || strings.HasPrefix(trimmed, "/") || urlSchemePrefix.MatchString(trimmed)
}

// aliasLine is the line of the first anchor or alias in a YAML tree, or 0 when there is none.
func aliasLine(node *yaml.Node) int {
	if node.Kind == yaml.AliasNode || node.Anchor != "" {
		return node.Line
	}
	for _, child := range node.Content {
		if line := aliasLine(child); line > 0 {
			return line
		}
	}
	return 0
}

// decodeObject reads a JSON object, keeping numbers as written so an id is not rounded.
func decodeObject(raw json.RawMessage) (map[string]any, error) {
	decoder := json.NewDecoder(bytes.NewReader(raw))
	decoder.UseNumber()
	var object map[string]any
	if err := decoder.Decode(&object); err != nil {
		return nil, fmt.Errorf("token response is not a JSON object: %w", err)
	}
	return object, nil
}

// idTokenClaims decodes the payload of the token response's id_token without checking its
// signature; see ResolvedManifest.Apply for why that is enough.
func idTokenClaims(token map[string]any) (map[string]any, error) {
	raw, ok := token["id_token"].(string)
	if !ok {
		return nil, errors.New("token response has no id_token")
	}
	segments := strings.Split(raw, ".")
	if len(segments) != 3 {
		return nil, errors.New("id_token is not a compact JWS of three segments")
	}
	payload, err := base64.RawURLEncoding.DecodeString(segments[1])
	if err != nil {
		return nil, fmt.Errorf("id_token payload: %w", err)
	}
	claims, err := decodeObject(payload)
	if err != nil {
		return nil, fmt.Errorf("id_token payload: %w", err)
	}
	return claims, nil
}

// lookup follows a JSON path of member names to a string, a number or a boolean. found is
// false when a member is missing or null.
func lookup(object map[string]any, path string) (value string, found bool, err error) {
	var current any = object
	for _, member := range strings.Split(strings.TrimPrefix(path, "$."), ".") {
		parent, ok := current.(map[string]any)
		if !ok {
			return "", false, fmt.Errorf("%s: %s is not inside an object", path, member)
		}
		if current, ok = parent[member]; !ok || current == nil {
			return "", false, nil
		}
	}
	switch scalar := current.(type) {
	case string:
		return scalar, scalar != "", nil
	case json.Number:
		return scalar.String(), true, nil
	case bool:
		return strconv.FormatBool(scalar), true, nil
	default:
		return "", false, fmt.Errorf("%s is an object or an array, not a value", path)
	}
}

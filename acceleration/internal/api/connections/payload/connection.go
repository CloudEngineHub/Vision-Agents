// Package payload holds the wire types of the connection operations.
package payload

import (
	"time"

	"github.com/danielgtaylor/huma/v2"

	"github.com/GetStream/Vision-Agents/acceleration/internal/api/schema"
	"github.com/GetStream/Vision-Agents/acceleration/internal/connectors/core"
	"github.com/GetStream/Vision-Agents/acceleration/internal/store"
)

// Connection is one account at one connector, as a caller is shown it. Its stored
// credentials are never part of it.
type Connection struct {
	ID                     string                     `json:"id" readOnly:"true"`
	ConnectorID            string                     `json:"connector_id"`
	DefinitionRevision     int                        `json:"definition_revision" readOnly:"true" doc:"The revision of the connector that the connection uses. A consent that connects the connection moves it to the latest revision. For a bearer, api_key or none connection, a new save of the credentials also moves it to the latest revision, if that revision accepts the auth_scheme and the inputs of the connection."`
	DefinitionStatus       ConnectionDefinitionStatus `json:"definition_status" readOnly:"true"`
	DefinitionBrokenReason string                     `json:"definition_broken_reason,omitempty" readOnly:"true" doc:"The reason why the connector marks definition_revision as broken. It is set only if definition_status is broken."`
	Owner                  ConnectionOwner            `json:"owner"`
	AuthScheme             string                     `json:"auth_scheme" doc:"The auth scheme of the connection, one of the schemes of the connector."`
	Inputs                 map[string]string          `json:"inputs" doc:"The inputs of the connection. An input that is not optional and that you did not set has its default value."`
	Metadata               map[string]string          `json:"metadata" readOnly:"true" doc:"Data about the account from the provider, for example a workspace ID. It is empty until the account connects."`
	Label                  string                     `json:"label,omitempty"`
	AccountID              string                     `json:"account_id,omitempty" readOnly:"true" doc:"The ID of the account at the provider. The router sets it when the account connects, if the provider gives it."`
	Status                 ConnectionStatus           `json:"status"`
	GrantedScopes          []string                   `json:"granted_scopes" readOnly:"true"`
	Revision               int                        `json:"revision" readOnly:"true" doc:"The revision of the credentials. It starts at 1 and increases by 1 with each new credential."`
	ExpiresAt              *time.Time                 `json:"expires_at,omitempty" readOnly:"true" doc:"The expiry time of the current credential. It is absent if the connection has no credential or the credential does not expire."`
	CreatedAt              time.Time                  `json:"created_at" readOnly:"true"`
	UpdatedAt              time.Time                  `json:"updated_at" readOnly:"true"`
	UsedBy                 []ConnectionUse            `json:"used_by" readOnly:"true" doc:"The bindings of agent configs that use this connection as their fixed connection. A binding that uses the connection of the session caller is not in the list."`
	Client                 *ConnectionClient          `json:"client,omitempty" readOnly:"true" doc:"The OAuth client that the grant of the connection was issued to. It is absent if the auth scheme uses no OAuth client, before the first consent, and for old connections."`
	LastValidation         *ConnectionLastValidation  `json:"last_validation,omitempty" readOnly:"true" doc:"The result of the last validation of the current credentials (validateConnection). For a connection that is not connected, it can describe the last consent that the provider refused, with the code connector_consent_refused. It is absent before the first validation and after the router stores new credentials."`
	TakeToolEdits          bool                       `json:"take_tool_edits" required:"false" readOnly:"true" doc:"If true, a validate or a new session uses a changed tool or changed instructions of the custom connector at the version listed now, and nobody approves the change. A validate takes a changed tool that the connection pinned even if an agent config sets its schema_digest, but a session does not use that tool until you save the config with the new digest. A server that someone else controls, or that is hacked, can then give your agents new instructions or parameters. A tool marked read-only (read_only, read_only_tools) is used after an edit too, which matters when the agent also has a sensitive connector. Each change is in the connector audit as tool_edit_taken."`
}

// ConnectionLastValidation is what a connection's last validate found
// (store.ConnectorConnectionValidation, AI-1052).
type ConnectionLastValidation struct {
	Status    ConnectionValidationStatus `json:"status"`
	Code      string                     `json:"code,omitempty" doc:"The code of the validation, if it has one: connector_credential_rejected, connector_scope_required or connector_tool_schema_changed. A consent that the provider refused with an error other than access_denied has connector_consent_refused. Otherwise, if the last response of the provider was an HTTP error, it is the status, for example 503."`
	Error     string                     `json:"error,omitempty" doc:"The reason for the status, for a person to read. The router removes the credential from the text and cuts the text at 1 KiB. The router does not change other text from the provider."`
	CheckedAt time.Time                  `json:"checked_at" doc:"The time of the validation, or of the consent that the provider refused."`
}

func (*ConnectionLastValidation) TransformSchema(_ huma.Registry, s *huma.Schema) *huma.Schema {
	s.Description = "The stored result of the last validation of a connection. If the provider " +
		"refuses a bearer or api_key credential with a 4xx status other than 429, the validation also " +
		"moves the connection to needs_reauthorization."
	return s
}

// ConnectionClient is the OAuth client a connection's grant was issued to
// (store.ConnectorConnectionClient, AI-990 F16).
type ConnectionClient struct {
	Registration schema.ConnectorClientRegistrationMethod `json:"registration"`
	ClientID     string                                   `json:"client_id" doc:"The ID of the OAuth client. It is not a secret (RFC 6749, section 2.2). For dcr, it is the ID that the provider gave when the router registered the client during the consent."`
}

func (*ConnectionClient) TransformSchema(_ huma.Registry, s *huma.Schema) *huma.Schema {
	s.Description = "The OAuth client that the grant of a connection was issued to. " +
		"The response does not contain the client secret."
	return s
}

// ConnectionUse is one binding of an agent config that names a connection as its fixed
// connection.
type ConnectionUse struct {
	ConfigID   string `json:"config_id"`
	ConfigName string `json:"config_name"`
	Binding    string `json:"binding" doc:"The alias of the binding in the agent config."`
}

func (*Connection) TransformSchema(_ huma.Registry, s *huma.Schema) *huma.Schema {
	s.Description = "An account at a connector, owned by the app or by one of its users. " +
		"The response does not contain the credentials."
	return s
}

// ConnectionOwner is whose a connection is.
type ConnectionOwner struct {
	Type   ConnectionOwnerType `json:"type"`
	UserID string              `json:"user_id,omitempty" doc:"The ID of the user that owns the connection. If type is user, it must be the user in the user_id claim of the token. If type is app, it must be empty."`
}

func (*ConnectionOwner) TransformSchema(_ huma.Registry, s *huma.Schema) *huma.Schema {
	s.Description = "The owner of a connection: the app or one user of the app."
	s.AdditionalProperties = false
	return s
}

// ConnectionOwnerType is the two owners a connection can have (architecture doc,
// one-way door 8).
type ConnectionOwnerType string

func (ConnectionOwnerType) Schema(registry huma.Registry) *huma.Schema {
	ref := schema.NamedEnum(registry, "ConnectionOwnerType",
		"The owner type of a connection. With app, the app owns the connection. "+
			"With user, one user of the app owns the connection.", core.ConnectionOwners()...)
	// AgentLogSource has user too. When two enums share a constant name oapi-codegen prefixes
	// both with their type (enumsConflict, pkg/codegen/codegen.go:1553 in v2.8.0), which would
	// rename the Go SDK's User, Agent, System and Tool. Naming these constants keeps the
	// others as they were, as PhoneOperation does.
	registry.Map()["ConnectionOwnerType"].Extensions = map[string]any{
		"x-enum-varnames": []string{"ConnectionOwnerTypeApp", "ConnectionOwnerTypeUser"},
	}
	return ref
}

// ConnectionDefinitionStatus is how the revision a connection reads compares with its
// connector's latest (store.DefinitionStatus).
type ConnectionDefinitionStatus string

func (ConnectionDefinitionStatus) Schema(registry huma.Registry) *huma.Schema {
	return schema.NamedEnum(registry, "ConnectionDefinitionStatus",
		"How the revision of a connection compares with the latest revision of its connector. "+
			"With current, the connection uses the latest revision, or an earlier revision that differs "+
			"only in fields that a connection does not use. "+
			"With outdated, a later revision changes fields that the connection uses. "+
			"With broken, the revision of the connection is marked as broken, and the connection gets no "+
			"credential until it moves to the latest revision. A consent that connects the connection again "+
			"moves it to the latest revision. For a bearer, api_key or none connection, a new save of the "+
			"credentials also moves it.",
		store.DefinitionCurrent, store.DefinitionOutdated, store.DefinitionBroken)
}

// ConnectionStatus is where a connection is in its life.
type ConnectionStatus string

func (ConnectionStatus) Schema(registry huma.Registry) *huma.Schema {
	return schema.NamedEnum(registry, "ConnectionStatus",
		"The state of a connection. With pending, no account is connected yet. With connected, "+
			"an account is connected. With needs_reauthorization, the provider does not accept the "+
			"credential: connect the account again. With disconnected, the connection is deleted.",
		store.ConnectionPending, store.ConnectionConnected, store.ConnectionNeedsReauthorization,
		store.ConnectionDisconnected)
}

// ConnectionValidationStatus is what a validate found.
type ConnectionValidationStatus string

const (
	ValidationConnected            = "connected"
	ValidationPending              = "pending"
	ValidationNeedsReauthorization = "needs_reauthorization"
	ValidationNeedsScopes          = "needs_scopes"
	ValidationNeedsReapproval      = "needs_reapproval"
	ValidationFailed               = "failed"
)

func (ConnectionValidationStatus) Schema(registry huma.Registry) *huma.Schema {
	return schema.NamedEnum(registry, "ConnectionValidationStatus",
		"The result of a validate. With connected, the credential works and the router listed the tools. "+
			"With pending, the connection has no credentials. "+
			"With needs_reauthorization, the provider does not accept the credential: connect the connection again. "+
			"If the code is connector_credential_rejected, save the credentials again. "+
			"With needs_scopes, the grant does not have all the scopes that the tools need: missing_scopes has them. "+
			"With needs_reapproval, the provider changed the schema of a pinned tool, and sessions do not use the tool "+
			"until you approve it again: changed_tools has the tools. "+
			"A tool of a built-in connector that Stream approved at its new schema is not one of them. "+
			"With take_tool_edits on, the validate takes each changed tool it can. "+
			"With failed, the router could not list the tools, or the provider refused a consent "+
			"(code connector_consent_refused): error has the reason.",
		ValidationConnected, ValidationPending, ValidationNeedsReauthorization, ValidationNeedsScopes,
		ValidationNeedsReapproval, ValidationFailed)
}

type SetConnectionTakeToolEditsInput struct {
	ID   string `path:"id" doc:"The ID of the connection."`
	Body ConnectionTakeToolEditsRequest
}

type SetConnectionTakeToolEditsOutput struct {
	Body Connection
}

// ConnectionTakeToolEditsRequest turns on or off the tool edits that a connection takes without an approval.
type ConnectionTakeToolEditsRequest struct {
	TakeToolEdits bool `json:"take_tool_edits" doc:"If true, a validate or a new session uses a changed tool or changed instructions of the custom connector at the version listed now, and nobody approves the change. A validate takes a changed tool that the connection pinned even if an agent config sets its schema_digest, but a session does not use that tool until you save the config with the new digest. Turn it on only for a server that you control: a server that someone else controls, or that is hacked, can then give your agents new instructions or parameters."`
}

func (*ConnectionTakeToolEditsRequest) TransformSchema(_ huma.Registry, s *huma.Schema) *huma.Schema {
	s.Description = "Whether a connection takes the tool edits of its custom connector without an approval."
	s.AdditionalProperties = false
	return s
}

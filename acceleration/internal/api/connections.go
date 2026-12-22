package api

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"maps"
	"net/http"
	"runtime/debug"
	"slices"
	"strings"
	"time"

	"github.com/danielgtaylor/huma/v2"
	"github.com/getsentry/sentry-go"
	"golang.org/x/sync/errgroup"

	"github.com/GetStream/Vision-Agents/acceleration/internal/api/actingfor"
	"github.com/GetStream/Vision-Agents/acceleration/internal/api/apierr"
	apirouting "github.com/GetStream/Vision-Agents/acceleration/internal/api/routing"
	"github.com/GetStream/Vision-Agents/acceleration/internal/connectors/core"
	"github.com/GetStream/Vision-Agents/acceleration/internal/connectors/schemes/oauth2code"
	"github.com/GetStream/Vision-Agents/acceleration/internal/quote"
	"github.com/GetStream/Vision-Agents/acceleration/internal/stack"
	"github.com/GetStream/Vision-Agents/acceleration/internal/store"
)

var errNoConnections = notConfigured("connections", "this deployment cannot store connections")

// errConnectorsOff is the answer to a create on a deployment with no scheme registered, which is
// what cmd/router builds with connectors.enabled off (newConnectorRegistry).
var errConnectorsOff = notConfigured("connectors", "this deployment cannot create connections").
	Because("connectors are not enabled on this deployment")

// connectionNotFound is the one answer for a connection the caller may not have: none was
// made, it is another app's, another user's, or it was deleted. One answer, so a guessed id
// learns nothing (architecture doc, PolicyContract: «a guessed connection id gives
// not-found»).
func connectionNotFound(id string) APIError {
	return notFound(fmt.Sprintf("the connection with ID %q does not exist", quote.Value(id)))
}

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
}

// ConnectionLastValidation is what a connection's last validate found
// (store.ConnectorConnectionValidation, AI-1052).
type ConnectionLastValidation struct {
	Status    ConnectionValidationStatus `json:"status"`
	Code      string                     `json:"code,omitempty" doc:"The code of the validation, if it has one: connector_credential_rejected, connector_scope_required or connector_tool_schema_changed. A consent that the provider refused with an error other than access_denied has connector_consent_refused. Otherwise, if the last response of the provider was an HTTP error, it is the status, for example 503."`
	Error     string                     `json:"error,omitempty" doc:"The reason for the status, for a person to read. The router removes the credential from the text and cuts the text at 1 KiB. The router does not change other text from the provider."`
	CheckedAt time.Time                  `json:"checked_at" doc:"The time of the validation, or of the consent that the provider refused."`
}

func (*ConnectionLastValidation) TransformSchema(_ huma.Registry, schema *huma.Schema) *huma.Schema {
	schema.Description = "The stored result of the last validation of a connection. If the provider " +
		"refuses a bearer or api_key credential with a 4xx status other than 429, the validation also " +
		"moves the connection to needs_reauthorization."
	return schema
}

// ConnectionClient is the OAuth client a connection's grant was issued to
// (store.ConnectorConnectionClient, AI-990 F16).
type ConnectionClient struct {
	Registration ConnectorClientRegistrationMethod `json:"registration"`
	ClientID     string                            `json:"client_id" doc:"The ID of the OAuth client. It is not a secret (RFC 6749, section 2.2). For dcr, it is the ID that the provider gave when the router registered the client during the consent."`
}

func (*ConnectionClient) TransformSchema(_ huma.Registry, schema *huma.Schema) *huma.Schema {
	schema.Description = "The OAuth client that the grant of a connection was issued to. " +
		"The response does not contain the client secret."
	return schema
}

// ConnectionUse is one binding of an agent config that names a connection as its fixed
// connection.
type ConnectionUse struct {
	ConfigID   string `json:"config_id"`
	ConfigName string `json:"config_name"`
	Binding    string `json:"binding" doc:"The alias of the binding in the agent config."`
}

func (*Connection) TransformSchema(_ huma.Registry, schema *huma.Schema) *huma.Schema {
	schema.Description = "An account at a connector, owned by the app or by one of its users. " +
		"The response does not contain the credentials."
	return schema
}

// ConnectionOwner is whose a connection is.
type ConnectionOwner struct {
	Type   ConnectionOwnerType `json:"type"`
	UserID string              `json:"user_id,omitempty" doc:"The ID of the user that owns the connection. If type is user, it must be the user in the user_id claim of the token. If type is app, it must be empty."`
}

func (*ConnectionOwner) TransformSchema(_ huma.Registry, schema *huma.Schema) *huma.Schema {
	schema.Description = "The owner of a connection: the app or one user of the app."
	schema.AdditionalProperties = false
	return schema
}

// ConnectionOwnerType is the two owners a connection can have (architecture doc,
// one-way door 8).
type ConnectionOwnerType string

func (ConnectionOwnerType) Schema(registry huma.Registry) *huma.Schema {
	ref := namedEnum(registry, "ConnectionOwnerType",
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
	return namedEnum(registry, "ConnectionDefinitionStatus",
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
	return namedEnum(registry, "ConnectionStatus",
		"The state of a connection. With pending, no account is connected yet. With connected, "+
			"an account is connected. With needs_reauthorization, the provider does not accept the "+
			"credential: connect the account again. With disconnected, the connection is deleted.",
		store.ConnectionPending, store.ConnectionConnected, store.ConnectionNeedsReauthorization,
		store.ConnectionDisconnected)
}

// ConnectionRequest is a connection to create.
//
// The label's 120 is the prototype's (CreateConnectorConnectionRequest in api/openapi.yaml
// on codex/connector-support at cf62af0d). Inputs have no count or length of their own: each
// must be one the connector declares and match its enum or pattern, which bounds them.
type ConnectionRequest struct {
	ConnectorID string            `json:"connector_id" minLength:"1" doc:"The ID of the connector: a built-in connector, for example slack, or a custom connector of the app."`
	Owner       ConnectionOwner   `json:"owner"`
	AuthScheme  string            `json:"auth_scheme,omitempty" doc:"The auth scheme. It must be a scheme of the connector. If the connector has one scheme, it is the default. If the connector has several schemes, the default is the only scheme that is not bearer, api_key or none, for example oauth2_code for github. If there is no default, you must set it."`
	Inputs      map[string]string `json:"inputs,omitempty" doc:"Values for the inputs of the connector, for example a region. You must set each input that has no default value, unless the connector marks it as optional. Each name must be an input of the connector. Each value must match the enum or the pattern of the input."`
	Label       string            `json:"label,omitempty" maxLength:"120" doc:"A name for the connection, for your own use."`
}

func (*ConnectionRequest) TransformSchema(_ huma.Registry, schema *huma.Schema) *huma.Schema {
	schema.Description = "A connection to create."
	schema.AdditionalProperties = false
	return schema
}

// ConnectionPage is a page of connections.
type ConnectionPage struct {
	Items      []Connection `json:"items"`
	HasMore    bool         `json:"has_more"`
	NextCursor *string      `json:"next_cursor,omitempty" doc:"The cursor of the next page. Set it as cursor, with the same owner_type and connector_id, and a token with the same user_id claim. It is absent on the last page."`
}

type listConnectionsRequest struct {
	OwnerType   optionalParam[ConnectionOwnerType] `query:"owner_type" doc:"The owner of the connections to list. With app, the response has the connections of the app. With user, it has the connections of the user in the user_id claim of the token, or of all users if the token has no user_id claim. Defaults to app."`
	ConnectorID string                             `query:"connector_id" doc:"The ID of a connector. If you set it, the response has only the connections of this connector."`
	// 200 and 25 are store.ConnectionLimit's.
	Limit  int    `query:"limit" minimum:"1" maximum:"200" doc:"The maximum number of connections on a page. Defaults to 25."`
	Cursor string `query:"cursor" doc:"The next_cursor of the previous page. Use the same filters as in the previous request. By default, the response is the first page."`
}

type listConnectionsResponse struct {
	Body ConnectionPage
}

type connectionRequest struct {
	ID string `path:"id" doc:"The ID of the connection."`
}

type deleteConnectionRequest struct {
	ID    string `path:"id" doc:"The ID of the connection."`
	Force bool   `query:"force" doc:"If true, the router deletes the connection even if an agent config binds it as its fixed connection. The binding does not change. It refers to a connection that does not exist."`
}

type createConnectionRequest struct {
	Body ConnectionRequest
}

type connectionResponse struct {
	Body Connection
}

// registerConnections declares the connection operations. All five are server-side only:
// a user-owned connection is made by the app's backend for the user it acts for, and the
// end user's device only ever sees the consent that backend sends it to (architecture doc,
// one-way door 7: owner identity comes only from the trusted principal).
func (s *Server) registerConnections(route *apirouting.Router) {
	route.Post("/agents/connections", apirouting.LegacyHumaController(huma.Operation{
		OperationID:   "createConnection",
		Summary:       "Create a connection",
		DefaultStatus: http.StatusCreated,
		Description: "Creates a pending connection to an account at a connector, with the latest revision " +
			"of the connector. A connection of a user is for the user in the user_id claim of the token. " +
			"To connect the account, start a consent (createAuthorization) or save the credentials " +
			"(putConnectionCredentials). If the deployment has no connectors, the response is a 400. " +
			"A client device cannot call it.",
		Responses: map[string]*huma.Response{"201": {Description: "The pending connection"}},
		Errors:    []int{http.StatusBadRequest, http.StatusUnauthorized, http.StatusForbidden},
	}, s.createConnection))
	route.Get("/agents/connections", apirouting.LegacyHumaController(huma.Operation{
		OperationID: "listConnections",
		Summary:     "List connections",
		Description: "Lists the connections of the app, of the user in the user_id claim of the token, " +
			"or of all users, newest first. A client device cannot call it.",
		Responses: map[string]*huma.Response{"200": {Description: "A page of connections"}},
		Errors:    []int{http.StatusBadRequest, http.StatusUnauthorized, http.StatusForbidden},
	}, s.listConnections))
	route.Get("/agents/connections/{id}", apirouting.LegacyHumaController(huma.Operation{
		OperationID: "getConnection",
		Summary:     "Get a connection",
		Description: "Returns a connection of the app, or a connection of the user in the user_id claim " +
			"of the token. For a connection of another user, the response is a 404. A client device cannot call it.",
		Responses: map[string]*huma.Response{"200": {Description: "The connection"}},
		Errors:    []int{http.StatusBadRequest, http.StatusUnauthorized, http.StatusForbidden, http.StatusNotFound},
	}, s.getConnection))
	route.Post("/agents/connections/{id}/token", apirouting.LegacyHumaController(huma.Operation{
		OperationID: "exportConnectionToken",
		Summary:     "Export the access token of a connection",
		Description: "Returns the current access credential of a connection, for direct calls from your " +
			"backend to the provider. For an oauth2_code connection, it is the OAuth access token, which the " +
			"router renews first if it expires soon. For an api_key connection, it is the API key. " +
			"An oauth2_code connection must have a grant that was issued to your own OAuth client, and this " +
			"client must still be the OAuth client of the connector. Otherwise, and for other auth schemes, " +
			"the response is a 403. If the connection has no credential, the response is a 409. " +
			ownerNoLongerTakenDoc +
			"The router records each export in the connector audit as token_export. " +
			"A client device cannot call it.",
		Responses: map[string]*huma.Response{"200": {Description: "The access credential"}},
		Errors: []int{http.StatusBadRequest, http.StatusUnauthorized, http.StatusForbidden,
			http.StatusNotFound, http.StatusConflict, http.StatusServiceUnavailable},
	}, s.exportConnectionToken))
	route.Delete("/agents/connections/{id}", apirouting.LegacyHumaController(huma.Operation{
		OperationID:   "deleteConnection",
		Summary:       "Delete a connection",
		DefaultStatus: http.StatusNoContent,
		Description: "Deletes the connection and its credentials. After the delete, no session can use the " +
			"connection. If the connector sets revoke_on_delete, the router also asks the provider to revoke " +
			"the grant. If an agent config binds the connection as its fixed connection, the response is a 409, " +
			"unless force is true. A client device cannot call it.",
		Responses: map[string]*huma.Response{"204": {Description: "The connection is deleted"}},
		Errors: []int{http.StatusBadRequest, http.StatusUnauthorized, http.StatusForbidden,
			http.StatusNotFound, http.StatusConflict},
	}, s.deleteConnection))
}

// createConnection records a pending connection for the app or the user the
// backend acts for.
func (s *Server) createConnection(ctx context.Context, request *createConnectionRequest) (*connectionResponse, error) {
	customerID, ok := CustomerFrom(ctx)
	if !ok {
		return nil, errMissingCustomer
	}
	if failure, refused := actingfor.Refuse(ctx, "CreateConnection"); refused {
		return nil, failure
	}
	if s.store == nil {
		return nil, errNoConnections
	}
	// Before the body is read, so a deployment that cannot connect anything says so rather
	// than naming an input or a scheme the caller never chose.
	if len(s.connectors.Schemes) == 0 {
		return nil, errConnectorsOff
	}
	sent := request.Body
	ownerID, err := resolveConnectionOwner(ctx, sent.Owner)
	if err != nil {
		return nil, invalidRequest(err.Error()).Because("the owner is not one a connection can have")
	}
	definition, err := s.store.ConnectorDefinitions.Latest(ctx, customerID, sent.ConnectorID)
	if errors.Is(err, store.ErrNoConnectorDefinition) {
		return nil, unknownConnector(sent.ConnectorID)
	}
	if err != nil {
		return nil, err
	}
	nameConnector(ctx, definition.ID)
	if !definition.Manifest.AllowsOwner(string(sent.Owner.Type)) {
		return nil, ownerNotAllowed(definition, newOwnerRefusal(definition)).Because("the connector does not take a connection of this owner type")
	}
	scheme := sent.AuthScheme
	if scheme == "" {
		chosen, found := defaultScheme(definition.Manifest, s.connectors.Schemes)
		if !found {
			return nil, invalidRequest(fmt.Sprintf("the connector with ID %q has no default auth scheme: set auth_scheme to one of \"%s\"",
				definition.ID, strings.Join(definition.Manifest.Schemes, "\", \""))).Because("auth_scheme is required")
		}
		scheme = chosen
	}
	// Every later use of the connection resolves its inputs again, so a value refused here would be refused there
	// too. This is the manifest's Resolve and not the definition's, since only the manifest's refuses an input it
	// does not declare.
	profile, err := definition.Manifest.Resolve(scheme, sent.Inputs, nil)
	if err != nil {
		return nil, invalidRequest(err.Error()).Because("the connector's manifest refused the auth_scheme or an input")
	}

	connection := store.ConnectorConnection{
		CustomerID:         customerID,
		ConnectorID:        definition.ID,
		DefinitionRevision: definition.Revision,
		OwnerType:          string(sent.Owner.Type),
		OwnerID:            ownerID,
		AuthScheme:         scheme,
		Inputs:             profile.Inputs,
		Label:              strings.TrimSpace(sent.Label),
	}
	err = s.store.ConnectorConnections.Insert(ctx, s.connectors, &connection)
	// Deleted since it was read above (store.ConnectorDefinitions.Delete), so answered as one never made.
	if errors.Is(err, store.ErrNoConnectorDefinition) {
		return nil, unknownConnector(sent.ConnectorID)
	}
	if errors.Is(err, store.ErrUnregisteredScheme) {
		known := slices.Sorted(maps.Keys(s.connectors.Schemes))
		return nil, invalidRequest(fmt.Sprintf("this deployment cannot use the auth scheme %q: use one of %s",
			quote.Value(scheme), strings.Join(known, ", "))).Because("this deployment does not have the auth_scheme")
	}
	// Every other refusal a caller can cause is above, so what the store refuses here is a bug.
	if err != nil {
		return nil, err
	}
	definitions, err := s.store.ConnectorDefinitions.Statuses(ctx, customerID, []store.ConnectorConnection{connection})
	if err != nil {
		return nil, err
	}
	// A new connection is bound by nothing yet.
	return &connectionResponse{Body: toConnection(connection, nil, definitions[connection.ID], nil, nil)}, nil
}

// defaultScheme is the scheme a connection to m gets when nobody names one: m's only scheme,
// or else its only one that is not core.Static. A connector that takes a consent and a static
// token beside it (github: oauth2_code and bearer, AI-990) so connects by consent, as it did
// before it took the token. found is false when that leaves none or several.
func defaultScheme(m core.Manifest, schemes map[string]core.Scheme) (string, bool) {
	if len(m.Schemes) == 1 {
		return m.Schemes[0], true
	}
	var others []string
	for _, name := range m.Schemes {
		if !core.IsStatic(schemes, name) {
			others = append(others, name)
		}
	}
	if len(others) != 1 {
		return "", false
	}
	return others[0], true
}

// listConnections lists one owner's connections, or every user's, a page at a time.
func (s *Server) listConnections(ctx context.Context, request *listConnectionsRequest) (*listConnectionsResponse, error) {
	customerID, ok := CustomerFrom(ctx)
	if !ok {
		return nil, errMissingCustomer
	}
	if s.store == nil {
		return nil, errNoConnections
	}
	// Omitted is app: WWSD platform feedback #7 (AI-1293, opened 2026-10-15) asked for the
	// app's own rather than a 400.
	ownerType := ConnectionOwnerType(store.OwnerApp)
	if named := request.OwnerType.ptr(); named != nil {
		ownerType = *named
	}
	ownerID := ""
	everyUser := false
	if ownerType == store.OwnerUser {
		ownerID = actingUser(ctx)
		// A backend acting for nobody is the app's admin view (AI-1342, decided 2026-10-15 in
		// #video-ai 1792037851.271769): it sees every user's. Asked of ServerSideFrom again
		// here, so a device, which actingUser also names nobody for, never does.
		everyUser = ownerID == "" && ServerSideFrom(ctx)
		if ownerID == "" && !everyUser {
			return nil, invalidRequest("a client device cannot list the connections of a user")
		}
	}
	cursor, err := decodeCursor[store.ConnectionPosition](&request.Cursor)
	if err != nil {
		return nil, invalidRequest(err.Error())
	}
	found, err := s.store.ConnectorConnections.Select(ctx, customerID, store.ConnectionFilter{
		OwnerType:   string(ownerType),
		OwnerID:     ownerID,
		EveryUser:   everyUser,
		ConnectorID: request.ConnectorID,
		Limit:       request.Limit,
		After:       cursor,
	})

	if err != nil {
		return nil, err
	}

	kept, more := page(found, store.ConnectionLimit(request.Limit))
	ids := make([]string, 0, len(kept))
	for _, connection := range kept {
		ids = append(ids, connection.ID)
	}
	// One read for the whole page, and two for the revisions.
	uses, err := s.store.ConnectorConnections.Uses(ctx, customerID, ids)
	if err != nil {
		return nil, err
	}
	definitions, err := s.store.ConnectorDefinitions.Statuses(ctx, customerID, kept)
	if err != nil {
		return nil, err
	}
	listed := ConnectionPage{Items: make([]Connection, 0, len(kept)), HasMore: more}
	for _, connection := range kept {
		listed.Items = append(listed.Items, toConnection(connection, uses[connection.ID], definitions[connection.ID],
			toConnectionClient(connection.Client), toLastValidation(connection)))
	}
	if more {
		last := kept[len(kept)-1]
		listed.NextCursor = encodeCursor(store.ConnectionPosition{CreatedAt: last.CreatedAt, ID: last.ID})
	}
	return &listConnectionsResponse{Body: listed}, nil
}

// getConnection reads one connection the caller may have.
func (s *Server) getConnection(ctx context.Context, request *connectionRequest) (*connectionResponse, error) {
	connection, err := s.reachableConnection(ctx, request.ID)
	if err != nil {
		return nil, err
	}
	uses, err := s.store.ConnectorConnections.Uses(ctx, connection.CustomerID, []string{connection.ID})
	if err != nil {
		return nil, err
	}
	definitions, err := s.store.ConnectorDefinitions.Statuses(ctx, connection.CustomerID, []store.ConnectorConnection{connection})
	if err != nil {
		return nil, err
	}
	return &connectionResponse{Body: toConnection(connection, uses[connection.ID], definitions[connection.ID],
		toConnectionClient(connection.Client), toLastValidation(connection))}, nil
}

// deleteTokenReadWarnLog warns operators that deleteConnection removed a connection without
// revoking its tokens because an unavailable key blocked reading them before the callback ran.
const deleteTokenReadWarnLog = "could not read a connection's tokens before its delete"

// afterConnectionDelete, afterUserDelete and afterConnectorDelete are how a revoke log names a grant that the delete
// of a connection, of a user's connections or of a custom connector ended.
const (
	afterConnectionDelete = "connection_delete"
	afterUserDelete       = "user_delete"
	afterConnectorDelete  = "connector_delete"
)

// errConnectionDeleted tells pgsealed to skip stale-key rewraps and data-key reseals after
// deleteConnection removes the row inside the credentials callback.
var errConnectionDeleted = errors.New("api: connection deleted")

// deleteConnection soft deletes one connection the caller may have, unless an
// agent config still binds it and the caller did not force it.
func (s *Server) deleteConnection(ctx context.Context, request *deleteConnectionRequest) (*struct{}, error) {
	connection, err := s.reachableConnection(ctx, request.ID)
	if err != nil {
		return nil, err
	}
	var held core.CredentialState
	deleteRow := func() error {
		if request.Force {
			return s.store.ConnectorConnections.Delete(ctx, connection.CustomerID, connection.ID)
		}
		return s.store.ConnectorConnections.DeleteUnbound(ctx, connection.CustomerID, connection.ID)
	}
	// Unforced, the store locks the connection and then checks for a binding in the statement
	// that deletes. A config save locks the connections it binds while it writes, so of a
	// bind and a delete one always waits for the other and sees it.
	// We read tokens and delete the row under credential lock 839 because an in-flight consent can
	// commit credentials after our read.
	if s.credentials == nil {
		err = deleteRow()
	} else {
		ran := false
		err = s.credentials.Update(ctx, core.ConnectionRef{CustomerID: connection.CustomerID, ConnectionID: connection.ID},
			func(state *core.CredentialState, _ func() error) (bool, error) {
				ran = true
				held = *state
				if delErr := deleteRow(); delErr != nil {
					return false, delErr
				}
				return false, errConnectionDeleted
			})
		switch {
		case errors.Is(err, errConnectionDeleted):
			err = nil
		case !ran && errors.Is(err, core.ErrKeyUnavailable) && contextEnded(ctx) == nil:
			// We still delete the row when Update fails with an unavailable key before the callback
			// because a missing key must not block deletion.
			s.logger.WarnContext(ctx, deleteTokenReadWarnLog, "connection", connection.ID, "error", err)
			err = deleteRow()
		}
	}
	if errors.Is(err, store.ErrNoConnectorConnection) {
		return nil, connectionNotFound(connection.ID)
	}
	// 409: the request conflicts with the state of the resource, which the caller can
	// change and retry (RFC 9110 section 15.5.10).
	if errors.Is(err, store.ErrConnectorConnectionBound) {
		return nil, conflict(fmt.Sprintf("the connection with ID %q is bound to an agent config: set force to true to delete it",
			quote.Value(connection.ID)))
	}
	if err != nil {
		return nil, err
	}
	s.connectionDeleted(ctx, connection.CustomerID, store.DeletedConnection{
		ID: connection.ID, ConnectorID: connection.ConnectorID, OwnerType: connection.OwnerType,
		HadGrant: len(connection.CredentialsSealed) > 0 || held.Credentials.Scheme != "",
	}, core.CredentialChange{Current: core.FingerprintsOf(s.connectors.Schemes, held.Credentials)})
	s.revokeAtProvider(ctx, connection, held, afterConnectionDelete)
	return nil, nil
}

// readHeldCredentials is the credential state a connection holds, zero when it holds none, or
// why it cannot be read.
func (s *Server) readHeldCredentials(ctx context.Context, connection store.ConnectorConnection) (core.CredentialState, error) {
	if len(connection.CredentialsSealed) == 0 || s.credentials == nil {
		return core.CredentialState{}, nil
	}
	var held core.CredentialState
	err := s.credentials.Update(ctx, core.ConnectionRef{CustomerID: connection.CustomerID, ConnectionID: connection.ID},
		func(state *core.CredentialState, _ func() error) (bool, error) {
			held = *state
			return false, nil
		})
	return held, err
}

// revokeTimeout bounds a single revoke in revokeAtProvider or an entire batch in revokeGrants.
// The scheme's egress client caps each revoke POST at connectorHTTPTimeout (10 s,
// cmd/router/main.go), so 30 s leaves room for definition and client secret reads across up to
// revokeConcurrency concurrent revokes.
const revokeTimeout = 30 * time.Second

// revokeConcurrency caps parallel grant revocations during a delete. This lets a batch finish
// within revokeTimeout without unbounded outbound requests or database queries.
const revokeConcurrency = 8

// revokeBudget returns the configured revoke timeout, or revokeTimeout when a Server literal left
// it zero.
func (s *Server) revokeBudget() time.Duration {
	if s.revokeTimeout > 0 {
		return s.revokeTimeout
	}
	return revokeTimeout
}

// revokeAtProvider revokes one grant at the provider (RFC 7009 for oauth2_code) when its
// manifest revision sets revoke_on_delete. Connection deletes, refused consents, and
// reconnects or credential replacements with new tokens call it, while batch deletes call
// revokeGrants. A delete runs it after removing the row so a refused delete revokes nothing.
// It detaches from the caller's context because dropped tokens can never be revoked later.
// Any failure is logged, and the return value reports success.
func (s *Server) revokeAtProvider(ctx context.Context, connection store.ConnectorConnection, held core.CredentialState, after string) bool {
	if held.Credentials.Scheme == "" || core.IsStatic(s.connectors.Schemes, connection.AuthScheme) {
		return false
	}
	ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), s.revokeBudget())
	defer cancel()
	return s.revokeOne(ctx, connection, held, after)
}

// revokeOne revokes one grant within ctx, logging any failure. Both single and batched revokes
// call it to share one code path.
func (s *Server) revokeOne(ctx context.Context, connection store.ConnectorConnection, held core.CredentialState, after string) bool {
	revoked, err := s.revokeHeld(ctx, connection, held)
	if err != nil {
		// Revoke logs client-status invalid_grant codes at WARN because the token is typically revoked
		// or expired, though Slack's invalid_auth can also mean a disallowed IP address.
		level := slog.LevelError
		if isRevokeWarning(err) {
			level = slog.LevelWarn
		}
		s.logger.Log(ctx, level, "could not revoke a grant at the provider", "after", after, "connection", connection.ID,
			"connector", connection.ConnectorID, "error", core.LoggedError(err))
	}
	return revoked
}

func isRevokeWarning(err error) bool {
	_, clientRemoved := errors.AsType[*oauth2code.ClientRemovedError](err)
	if clientRemoved {
		return false
	}
	tokenErr, hasTokenErr := errors.AsType[*oauth2code.TokenError](err)
	if !hasTokenErr {
		return false
	}
	if tokenErr.Status >= http.StatusInternalServerError {
		return false
	}
	if tokenErr.Code == "" || tokenErr.Code == "ok_false" {
		return false
	}
	outcome, ok := errors.AsType[*core.OutcomeError](err)
	return ok && outcome.Outcome.Kind == core.OutcomeInvalidGrant
}

// revocableGrants is the credential state of each of connections whose manifest revision says
// revoke_on_delete, by connection id, read before a change drops it or the client its revoke
// needs. A connection whose definition or tokens cannot be read is left out and logged: the
// change is never refused over a revoke.
func (s *Server) revocableGrants(ctx context.Context, connections []store.ConnectorConnection) map[string]core.CredentialState {
	held, unread := s.readRevocableGrants(ctx, connections)
	if unread != nil {
		s.logger.Warn(unreadGrantLog, "error", unread)
	}
	return held
}

// readRevocableGrants is revocableGrants, and why the grants it left out could not be read. A
// connection that does not opt in is not read, so its row is left as it was: a read may write
// (pgsealed rewraps a blob under an old key). A connection deleted since it was listed, alone
// or with its connector, is left out with no error: that delete revoked its grant. Each
// revision is read once, as a client's connections are mostly of one.
func (s *Server) readRevocableGrants(ctx context.Context, connections []store.ConnectorConnection) (map[string]core.CredentialState, error) {
	type revision struct {
		connector string
		revision  int
	}
	optsIn := map[revision]bool{}
	held := map[string]core.CredentialState{}
	var unread []error
	for i, connection := range connections {
		// We stop once ctx ends so the remaining connections do not run expired queries against Postgres.
		if err := contextEnded(ctx); err != nil {
			unread = append(unread, stack.Wrap(fmt.Errorf("api: stop reading grants before connection %s (%d remaining): %w",
				connection.ID, len(connections)-i, err)))
			break
		}
		// We skip reading definitions and secrets for static credentials because static credentials have no revocation endpoint.
		if core.IsStatic(s.connectors.Schemes, connection.AuthScheme) {
			continue
		}
		key := revision{connection.ConnectorID, connection.DefinitionRevision}
		revokes, read := optsIn[key]
		if !read {
			definition, err := s.store.ConnectorDefinitions.Get(ctx, connection.CustomerID, connection.ConnectorID, connection.DefinitionRevision)
			// The store deletes a connector's definitions with its connections, so the
			// connection is gone too.
			if errors.Is(err, store.ErrNoConnectorDefinition) {
				continue
			}
			if err != nil {
				unread = append(unread, stack.Wrap(fmt.Errorf("api: read whether the grant of connection %s is revoked: %w", connection.ID, err)))
				continue
			}
			revokes = definition.Manifest.RevokeOnDelete
			optsIn[key] = revokes
		}
		if !revokes {
			continue
		}
		state, err := s.readHeldCredentials(ctx, connection)
		if errors.Is(err, store.ErrNoConnectorConnection) {
			continue
		}
		// A store that fails after it read the tokens still read them, so they are kept for the
		// callers that revoke what they could read.
		if err != nil {
			unread = append(unread, stack.Wrap(fmt.Errorf("api: read the tokens of connection %s: %w", connection.ID, err)))
		}
		held[connection.ID] = state
	}
	return held, errors.Join(unread...)
}

// contextEnded checks the clock after ctx.Err because pgdriver cuts the socket at the deadline
// before Go's timer flips ctx.Err.
func contextEnded(ctx context.Context) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	if deadline, ok := ctx.Deadline(); ok && !time.Now().Before(deadline) {
		return context.DeadlineExceeded
	}
	return nil
}

// unstoredGrant is a grant that a consent held for its user to confirm, with the connection it was for.
type unstoredGrant struct {
	connection store.ConnectorConnection
	held       core.CredentialState
}

// revokeGrants revokes each grant in held, and each of unstored, concurrently (up to revokeConcurrency) under one
// revokeBudget timeout. It returns the connections whose grant in held the provider revoked.
func (s *Server) revokeGrants(ctx context.Context, connections []store.ConnectorConnection, held map[string]core.CredentialState,
	after string, unstored ...unstoredGrant) []store.ConnectorConnection {
	// We detach the batch context since caller cancellation must not leave remaining grants
	// active at the provider once a delete starts.
	batchCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), s.revokeBudget())
	defer cancel()

	grants := make([]unstoredGrant, 0, len(connections)+len(unstored))
	for _, connection := range connections {
		grants = append(grants, unstoredGrant{connection: connection, held: held[connection.ID]})
	}
	grants = append(grants, unstored...)
	revokedMask := make([]bool, len(grants))
	var group errgroup.Group
	group.SetLimit(revokeConcurrency)
	for i, grant := range grants {
		connection, cred := grant.connection, grant.held
		if cred.Credentials.Scheme == "" {
			continue
		}
		group.Go(func() error {
			defer func() {
				if recovered := recover(); recovered != nil {
					s.logger.ErrorContext(batchCtx, "a grant revoke panicked", "after", after, "connection", connection.ID,
						"connector", connection.ConnectorID, "panic", fmt.Sprint(recovered), "stack", string(debug.Stack()))
					// Each worker clones the hub before reporting since multiple workers share batchCtx and
					// could panic concurrently.
					hub := sentry.GetHubFromContext(batchCtx)
					if hub == nil {
						hub = sentry.CurrentHub()
					}
					hub.Clone().RecoverWithContext(batchCtx, recovered)
				}
			}()
			if s.revokeOne(batchCtx, connection, cred, after) {
				revokedMask[i] = true
			}
			return nil
		})
	}
	// Each worker handles its own error in revokeOne and returns nil, so Wait never sees one.
	_ = group.Wait()

	var revoked []store.ConnectorConnection
	for i, connection := range connections {
		if revokedMask[i] {
			revoked = append(revoked, connection)
		}
	}
	return revoked
}

// revokeHeld revokes a grant at the provider unless the scheme is static or revoke_on_delete is false, returning (false, nil) so revokeOne skips logging.
func (s *Server) revokeHeld(ctx context.Context, connection store.ConnectorConnection, held core.CredentialState) (bool, error) {
	if err := ctx.Err(); err != nil {
		return false, err
	}
	if core.IsStatic(s.connectors.Schemes, connection.AuthScheme) {
		return false, nil
	}
	definition, err := s.store.ConnectorDefinitions.Get(ctx, connection.CustomerID, connection.ConnectorID, held.DefinitionRevision)
	if err != nil || !definition.Manifest.RevokeOnDelete {
		return false, err
	}
	scheme, found := s.connectors.Schemes[connection.AuthScheme]
	if !found {
		return false, stack.Wrap(fmt.Errorf("%w: %q", store.ErrUnregisteredScheme, connection.AuthScheme))
	}
	manifest, err := definition.Resolve(connection.AuthScheme, connection.Inputs, held.Metadata)
	if err != nil {
		return false, err
	}
	if err := scheme.Revoke(ctx, held.Credentials, manifest); err != nil {
		return false, err
	}
	return true, nil
}

// connectionDeleted lets go of what a connection the store just soft deleted still has
// outside its row, as deleteConnection and deleteConnector both leave it.
func (s *Server) connectionDeleted(ctx context.Context, customerID string, connection store.DeletedConnection, ended core.CredentialChange) {
	// Its MCP event subscriptions went with the row, in the delete's transaction
	// (store.softDeleteConnections), so a delivery to one is answered 410. Its outbound client
	// goes too. A session holding a copy is refused by the resolver, and by its dispatcher's
	// check before every call.
	if s.connectorTransports != nil {
		s.connectorTransports.Close(core.ConnectionRef{CustomerID: customerID, ConnectionID: connection.ID})
	}
	// The delete dropped its credentials. One that held none, pending since it was made, had
	// no grant to revoke.
	if connection.HadGrant {
		s.auditGrant(ctx, customerID, connection.ID, connection.ConnectorID, connection.OwnerType,
			store.AuditGrantRevoked, store.AuditReasonDeleted, 0, "", ended)
	}
}

// auditGrant records one grant the API created or revoked (T47), with the request's id
// (core.CorrelationOf) and the tokens change names (AI-990), and logs it as one line, as the
// resolver logs a refresh. The change is committed when it is called, so a row that cannot be
// written is logged and the change stands. Detached, as auditProxyCall is: nothing writes a row
// lost to a caller who hung up after the commit (AI-2163). revision is the connection's once
// it committed, 0 when the change names none. change is zero when no token is known, as on a
// delete, whose credentials went sealed with the row.
func (s *Server) auditGrant(ctx context.Context, customerID, connectionID, connectorID, ownerType, action, reason string, revision int, attemptID string, change core.CredentialChange) {
	s.logger.Info("connector credential event", append([]any{"event", action,
		"connection", connectionID, "connector", connectorID, "revision", revision, "reason", reason},
		change.LogAttrs()...)...)
	event := &store.ConnectorAuditEvent{
		CustomerID: customerID, ConnectionID: connectionID, ConnectorID: connectorID, OwnerType: ownerType,
		Action: action, Reason: reason, Revision: revision, RequestID: core.CorrelationOf(ctx).RequestID,
		AttemptID: attemptID,
	}
	if change != (core.CredentialChange{}) {
		event.Credential = store.AuditCredential(change)
	}
	ctx, cancel := detachedWrite(ctx)
	defer cancel()
	err := s.store.ConnectorAuditEvents.Insert(ctx, event)
	if err != nil {
		s.logger.Error("could not record a connector audit row", "connection", connectionID, "action", action, "error", err)
	}
}

// recordClient keeps which OAuth client a consent's credentials were issued to, for a scheme
// that names it (core.ClientNamer), so the connection's reads show it (AI-990 F16). The consent
// is committed when it is called, so a row that cannot be written is logged and the consent
// stands. Detached, as auditGrant is: only the next consent would write it again.
func (s *Server) recordClient(ctx context.Context, customerID, connectionID string, credentials core.StoredCredentials) {
	client, ok := core.ClientOf(s.connectors.Schemes, credentials)
	if !ok {
		return
	}
	ctx, cancel := detachedWrite(ctx)
	defer cancel()
	err := s.store.ConnectorConnections.SetClient(ctx, customerID, connectionID, store.ConnectorConnectionClient{
		Registration: client.Registration, ClientID: client.ID,
	})

	if err != nil {
		s.logger.Error("could not record a connection's OAuth client", "connection", connectionID, "error", err)
	}
}

// reachableConnection is the live connection id names, if the caller may have it, and
// otherwise the one not-found every other missing connection gets.
func (s *Server) reachableConnection(ctx context.Context, id string) (store.ConnectorConnection, error) {
	customerID, ok := CustomerFrom(ctx)
	if !ok {
		return store.ConnectorConnection{}, errMissingCustomer
	}
	if s.store == nil {
		return store.ConnectorConnection{}, errNoConnections
	}
	connection, err := s.store.ConnectorConnections.Get(ctx, customerID, id)
	if errors.Is(err, store.ErrNoConnectorConnection) || err == nil && !mayReach(ctx, connection) {
		return store.ConnectorConnection{}, connectionNotFound(id)
	}
	if err != nil {
		return store.ConnectorConnection{}, err
	}
	nameConnector(ctx, connection.ConnectorID)
	return connection, nil
}

// mayReach is the prototype's owner rule (connectionOwnerMatches in internal/api/connectors.go
// on codex/connector-support at cf62af0d): the app's backend reaches the app's connections,
// and a user's only while it acts for that user.
func mayReach(ctx context.Context, connection store.ConnectorConnection) bool {
	if connection.OwnerType == store.OwnerApp {
		return ServerSideFrom(ctx)
	}
	user := actingUser(ctx)
	return connection.OwnerType == store.OwnerUser && user != "" && user == connection.OwnerID
}

// resolveConnectionOwner is the owner id a new connection is filed under, or why the owner cannot be it.
func resolveConnectionOwner(ctx context.Context, owner ConnectionOwner) (string, error) {
	userID := strings.TrimSpace(owner.UserID)
	switch owner.Type {
	case store.OwnerApp:
		if userID != "" {
			return "", stack.Wrap(errors.New(`owner.user_id must be empty if owner.type is "app"`))
		}
		return "", nil
	case store.OwnerUser:
		if userID == "" {
			return "", stack.Wrap(errors.New(`owner.user_id must not be empty if owner.type is "user"`))
		}
		// The user is the one the backend acts for, never one the body names alone: the
		// body is the caller's to write, the acting user is the principal's.
		if acting := actingUser(ctx); acting == "" || acting != userID {
			return "", stack.Wrap(errors.New("owner.user_id must be the same as the user_id claim of the JWT: set both to the ID of the user that your backend acts for"))
		}
		return userID, nil
	default:
		return "", stack.Wrap(fmt.Errorf("owner.type must be %q or %q", store.OwnerApp, store.OwnerUser))
	}
}

// unknownConnector is the error for a connector ID in the body that does not match a connector
// of the app.
func unknownConnector(id string) APIError {
	return invalidRequest(fmt.Sprintf("the connector with ID %q does not exist", quote.Value(id))).Because("no such connector")
}

// unseenConnector turns a missing definition into a not-found, since an app without
// internal_connectors cannot see an internal connector it still has connections to.
func unseenConnector(err error, connectorID string) error {
	return apierr.UnknownOr(err, store.ErrNoConnectorDefinition, apierr.ConnectorNotFound(quote.Value(connectorID)))
}

// ownerNotAllowed refuses a new connection whose owner type the connector's manifest does not
// list, with message.
func ownerNotAllowed(definition store.ConnectorDefinition, message string) APIError {
	return APIError{Type: ErrorTypeInvalidRequest, Code: codeValidationFailed, Message: message}.
		WithExceptionFields(map[string]string{"owner.type": ownerField(definition.Manifest)})
}

// newOwnerRefusal is the message for a new connection whose owner.type the caller sent.
func newOwnerRefusal(definition store.ConnectorDefinition) string {
	return definition.Manifest.OwnerRule(definition.ID) + fmt.Sprintf(": set owner.type to %q", definition.Manifest.AllowedOwners()[0])
}

// storedOwnerRefusal is the message for a connection the caller did not send an owner.type for.
// The owner of a stored connection never changes, so only a new connection fixes it.
func storedOwnerRefusal(definition store.ConnectorDefinition) string {
	return definition.Manifest.OwnerRule(definition.ID) +
		fmt.Sprintf(": delete the connection and create one with owner.type %q", definition.Manifest.AllowedOwners()[0])
}

// ownerField is the exception_fields text of each refusal of the owner rule.
func ownerField(manifest core.Manifest) string {
	return fmt.Sprintf("the connector takes only connections with owner.type %q", manifest.AllowedOwners()[0])
}

// ownerNoLongerTakenDoc is the sentence of each operation that answers ownerNoLongerTaken.
const ownerNoLongerTakenDoc = "If the connector no longer takes the owner.type of the connection, the response is a 409. "

// ownerTakenBy refuses a connection whose owner type the connector's latest manifest no longer
// lists, for a caller that has read the latest definition.
func ownerTakenBy(latest store.ConnectorDefinition, connection store.ConnectorConnection) error {
	if !latest.Manifest.AllowsOwner(connection.OwnerType) {
		return ownerNoLongerTaken(latest)
	}
	return nil
}

// ownerNoLongerTaken refuses a stored connection whose owner type the connector's latest manifest
// does not list: a new grant, a token export, a direct call or a validate.
func ownerNoLongerTaken(latest store.ConnectorDefinition) APIError {
	return conflict(storedOwnerRefusal(latest)).
		Because("the connector no longer takes a connection of this owner type")
}

// actingUser is the user a server-side caller acts for, and empty for anyone else. A device
// never reaches these operations, which are server-side only; the check is kept so the
// owner rule does not lean on that alone.
func actingUser(ctx context.Context) string {
	if !ServerSideFrom(ctx) {
		return ""
	}
	return CallerFrom(ctx).UserID
}

// toConnection is the part of a stored connection a caller is shown. Each field is
// copied by name, so a column added to the row stays hidden until it is added here. Sealed
// credentials, cached tools and last_error are left out: the first is never shown, and the
// other two are for the operations that write them (T18, T12). uses are the bindings that
// name it (store.ConnectorConnections.Uses), definition how its revision compares with its
// connector's (store.ConnectorDefinitions.Statuses), and client the OAuth client its grant was
// issued to, nil when none is recorded (store.ConnectorConnection.Client), and validation what
// its last validate found, nil before the first (store.ConnectorConnection.Validation).
func toConnection(connection store.ConnectorConnection, uses []store.ConnectionUse, definition store.DefinitionStatus,
	client *ConnectionClient, validation *ConnectionLastValidation) Connection {
	usedBy := make([]ConnectionUse, 0, len(uses))
	for _, use := range uses {
		usedBy = append(usedBy, ConnectionUse{ConfigID: use.ConfigID, ConfigName: use.ConfigName, Binding: use.Binding})
	}
	return Connection{
		ID:                 connection.ID,
		ConnectorID:        connection.ConnectorID,
		DefinitionRevision: connection.DefinitionRevision,
		DefinitionStatus:   ConnectionDefinitionStatus(definition.Status),
		// Empty unless broken.
		DefinitionBrokenReason: definition.Reason,
		Owner: ConnectionOwner{
			Type:   ConnectionOwnerType(connection.OwnerType),
			UserID: connection.OwnerID,
		},
		AuthScheme:     connection.AuthScheme,
		Inputs:         maps.Clone(connection.Inputs),
		Metadata:       maps.Clone(connection.Metadata),
		Label:          connection.Label,
		AccountID:      connection.AccountID,
		Status:         ConnectionStatus(connection.Status),
		GrantedScopes:  append([]string{}, connection.GrantedScopes...),
		Revision:       connection.Revision,
		ExpiresAt:      connection.ExpiresAt,
		CreatedAt:      connection.CreatedAt,
		UpdatedAt:      connection.UpdatedAt,
		UsedBy:         usedBy,
		Client:         client,
		LastValidation: validation,
	}
}

// toLastValidation is the recorded last validate of connection, nil when there is none or when
// it no longer describes the connection's grant: new credentials since (a token saved, a
// consent, a refresh) moved the connection's revision past the validate's, or a grant began
// after it ran. The second is a token saved again as it was, which leaves the revision
// (pgsealed's commit seals only changed credentials anew) but connects a connection that was
// not connected from then on (ConnectedAt), and a consent, which always begins a grant.
func toLastValidation(connection store.ConnectorConnection) *ConnectionLastValidation {
	validation := connection.Validation
	if validation.CheckedAt.IsZero() || validation.Revision < connection.Revision ||
		connection.ConnectedAt != nil && validation.CheckedAt.Before(*connection.ConnectedAt) {
		return nil
	}
	return &ConnectionLastValidation{Status: ConnectionValidationStatus(validation.Status), Code: validation.Code,
		Error: validation.Error, CheckedAt: validation.CheckedAt}
}

// toConnectionClient is the recorded client of a connection, nil when there is none.
func toConnectionClient(client store.ConnectorConnectionClient) *ConnectionClient {
	if client.ClientID == "" {
		return nil
	}
	return &ConnectionClient{Registration: ConnectorClientRegistrationMethod(client.Registration), ClientID: client.ClientID}
}

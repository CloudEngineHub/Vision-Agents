package api

import (
	"context"
	"net/http"
	"time"

	"github.com/danielgtaylor/huma/v2"

	apirouting "github.com/GetStream/Vision-Agents/acceleration/internal/api/routing"
	"github.com/GetStream/Vision-Agents/acceleration/internal/connectors/core"
	"github.com/GetStream/Vision-Agents/acceleration/internal/store"
)

// ConnectionInvocation is one connector tool call a session ran through a connection. It
// holds no argument and no result, for any session.
type ConnectionInvocation struct {
	ID           string               `json:"id"`
	ConnectionID string               `json:"connection_id"`
	ConnectorID  string               `json:"connector_id"`
	ConfigID     string               `json:"config_id" doc:"The ID of the agent config whose binding the call used."`
	Binding      string               `json:"binding" doc:"The alias of the binding in the agent config."`
	Tool         string               `json:"tool" doc:"The name of the tool at the provider, without the alias."`
	SessionID    string               `json:"session_id,omitempty" doc:"The ID of the session that called the tool. It is absent for an incognito session."`
	StartedAt    time.Time            `json:"started_at"`
	LatencyMs    int64                `json:"latency_ms" doc:"The time in milliseconds from when the router got the call until the answer, including the checks of the router. For a call that needs approval, the time starts when the person allows the call."`
	ErrorType    *InvocationErrorType `json:"error_type,omitempty" doc:"The type of the failure. It is absent if the call succeeded."`
	// The row's provider_status and error_message.
	ProviderStatus *int                 `json:"provider_status,omitempty" doc:"The HTTP status of the last response of the provider to the call. It is absent if the call succeeded, and if the provider did not answer: the router refused or held the call, or could not reach the provider."`
	ErrorMessage   string               `json:"error_message,omitempty" doc:"The reason for the failure. For a call that the router held, it is a text of the router, for example \"the person declined the call\" or \"the provider limits the rate of calls: try again after 5 seconds\". For other failures, it has the form: the call failed with the error_type \"<value>\". It is absent if the call succeeded, and for old calls."`
	Arguments      []InvocationArgument `json:"arguments,omitempty" doc:"The shape of the arguments of the call, sorted by name, without the values. It is absent if the call had no arguments, for an incognito session, if the arguments were not a JSON object, and for old calls."`
}

func (*ConnectionInvocation) TransformSchema(_ huma.Registry, schema *huma.Schema) *huma.Schema {
	schema.Description = "A connector tool call that a session made through a connection. " +
		"It does not contain the argument values or the result of the call."
	return schema
}

// InvocationArgument is one top-level argument of a connector tool call without its value
// (store.ArgumentShape, AI-990 F40).
type InvocationArgument struct {
	Name string `json:"name" doc:"The name of the argument, if the input schema of the tool declares it in properties. All arguments that the schema does not declare are one item with the name \"(undeclared)\", the type object and their count as length."`
	// RFC 8259 section 3's six types of a JSON value.
	Type   string `json:"type" enum:"object,array,string,number,boolean,null" doc:"The JSON type of the argument."`
	Length *int   `json:"length,omitempty" doc:"For a string, the number of characters (Unicode code points). For an array, the number of items. For \"(undeclared)\", the number of undeclared arguments. It is absent for other types."`
}

func (*InvocationArgument) TransformSchema(_ huma.Registry, schema *huma.Schema) *huma.Schema {
	schema.Description = "An argument of a connector tool call, without its value."
	return schema
}

// InvocationErrorType is how a connector tool call failed.
type InvocationErrorType string

func (InvocationErrorType) Schema(registry huma.Registry) *huma.Schema {
	return namedEnum(registry, "InvocationErrorType",
		"The failure type of a connector tool call. "+
			"With customer_auth, the provider refused the credential of the connection, or the connection "+
			"had no credential: connect the account again. "+
			"With external_server, the provider answered with a failure, or the router could not reach the provider. "+
			"With client_timeout, the router stopped the call before the provider answered: the HTTP client of the "+
			"connection timed out, or the turn was interrupted before the router sent the call. "+
			"With outcome_unknown, the router sent the call, and the timeout of the binding or an interrupted "+
			"turn stopped it. The provider possibly did the action. "+
			"With denied, the router refused the call before it sent anything.",
		store.InvocationCustomerAuth, store.InvocationExternalServer, store.InvocationClientTimeout,
		store.InvocationOutcomeUnknown, store.InvocationDenied)
}

// ConnectionInvocationPage is a page of a connection's calls.
type ConnectionInvocationPage struct {
	Items      []ConnectionInvocation `json:"items"`
	HasMore    bool                   `json:"has_more"`
	NextCursor *string                `json:"next_cursor,omitempty" doc:"The cursor of the next page. Set it as cursor. It is absent on the last page."`
}

// ConnectorAuditEvent is one grant a connection got, renewed or lost, one export of its access
// credential, or one direct call sent through it, as an operator reads it.
type ConnectorAuditEvent struct {
	ID           string                    `json:"id"`
	ConnectionID string                    `json:"connection_id" doc:"The ID of the connection. The connection possibly no longer exists."`
	ConnectorID  string                    `json:"connector_id"`
	OwnerType    ConnectionOwnerType       `json:"owner_type"`
	Action       ConnectorAuditAction      `json:"action"`
	Reason       string                    `json:"reason,omitempty" doc:"The reason for the event. For grant_created, the reason is consent or credentials. For a delete, it is deleted or user_deleted. For a grant that the provider ended, it is the reason from the provider, for example invalid_grant or revoked."`
	Revision     int                       `json:"revision,omitempty" doc:"The revision of the credentials after the change. It is absent if the change has no revision, for example a delete."`
	RequestID    string                    `json:"request_id,omitempty" doc:"The X-Request-Id of the API request that caused the event. For an event from a tool call of a session, it is the request that created the session. It is absent for an incognito session, and after a delete of the connections of the user."`
	SessionID    string                    `json:"session_id,omitempty" doc:"The ID of the session whose tool call caused the event. For tool_edit_taken, it is the session that took the edit when it opened, and it is absent for a validate. It is absent for an incognito session, and after a delete of the connections of the user."`
	AttemptID    string                    `json:"attempt_id,omitempty" doc:"The ID of the authorization attempt of the consent. It is absent after a delete of the connections of the user."`
	StatusCode   *int                      `json:"status_code,omitempty" doc:"For proxy_call, the HTTP status of the response of the provider. It is absent if the provider did not answer."`
	LatencyMs    *int64                    `json:"latency_ms,omitempty" doc:"For proxy_call, the time in milliseconds until the response of the provider."`
	Target       string                    `json:"target,omitempty" doc:"For proxy_call, the host that the call went to."`
	CreatedAt    time.Time                 `json:"created_at"`
	Tools        []ApprovedConnectionTool  `json:"tools,omitempty" doc:"For tool_reapproved, the approved tools, sorted by name. Each tool has the approved schema digest and the digest from before the approval. For tool_edit_taken, the tools that a validate or a session pinned without an approval, sorted by name. Each tool also has its text before and after the edit."`
	Credential   *ConnectorAuditCredential `json:"credential,omitempty" doc:"The token fingerprints of a grant event. For grant_revoked, the tokens that ended. It is absent for proxy_call, token_export, tool_reapproved, tool_edit_taken, a delete of the connections of a user, a delete of a connector, and an auth scheme that has no token fingerprints."`
}

// ConnectorAuditCredential is a grant row's tokens by fingerprint (store.ConnectorAuditCredential).
type ConnectorAuditCredential struct {
	AccessFingerprint          string     `json:"access_fingerprint,omitempty" doc:"The fingerprint of the access token after the grant event. For grant_revoked, of the access token that ended."`
	PreviousAccessFingerprint  string     `json:"previous_access_fingerprint,omitempty" doc:"The fingerprint of the access token before the event. It is absent for a first grant."`
	RefreshFingerprint         string     `json:"refresh_fingerprint,omitempty" doc:"The fingerprint of the refresh token after the grant event. For grant_revoked, of the refresh token that ended. It is absent if there is no refresh token."`
	PreviousRefreshFingerprint string     `json:"previous_refresh_fingerprint,omitempty" doc:"The fingerprint of the refresh token before the event. It is absent for a first grant, and if there was no refresh token."`
	Rotated                    bool       `json:"rotated" doc:"If true, the event replaced the refresh token that the connection had."`
	AccessExpiresAt            *time.Time `json:"access_expires_at,omitempty" doc:"The expiry time of the access token. It is absent if the provider gave no expiry time."`
	RefreshExpiresAt           *time.Time `json:"refresh_expires_at,omitempty" doc:"The expiry time of the refresh token, from refresh_ttl of the connector. It is absent if the connector has no refresh_ttl."`
}

func (*ConnectorAuditCredential) TransformSchema(_ huma.Registry, schema *huma.Schema) *huma.Schema {
	schema.Description = "The token fingerprints of a grant event. A fingerprint is the first 4 bytes of the " +
		"SHA-256 of the token, as 8 lowercase hex characters. Two equal fingerprints are the same token."
	return schema
}

func (*ConnectorAuditEvent) TransformSchema(_ huma.Registry, schema *huma.Schema) *huma.Schema {
	schema.Description = "An event in the connector audit: a grant of a connection, a token export, a direct " +
		"call to the provider, a tool approval or a tool edit that a validate or a session took. It does not contain a user ID or a provider account ID."
	return schema
}

// ConnectorAuditAction is what an audit row records.
type ConnectorAuditAction string

func (ConnectorAuditAction) Schema(registry huma.Registry) *huma.Schema {
	return namedEnum(registry, "ConnectorAuditAction",
		"The action of a connector audit event. "+
			"With grant_created, a consent or a save of credentials gave the connection a grant. "+
			"With grant_refreshed, the router renewed the credential. "+
			"With grant_revoked, the grant ended: the provider refused or revoked it, or the connection was deleted. "+
			"With token_export, your backend exported the access credential. "+
			"With proxy_call, a direct call went to the provider through the connection. "+
			"With tool_reapproved, your backend approved tools with their current schemas (approveConnectionTools). "+
			"The tools field has these tools. "+
			"With tool_edit_taken, a validate or a session pinned the changed tools of a custom connector at their new schema "+
			"without an approval. The tools field has these tools, with their text before and after the edit. "+
			"A tool whose text is longer than 64 KiB has its digests only.",
		store.AuditGrantCreated, store.AuditGrantRefreshed, store.AuditGrantRevoked, store.AuditTokenExport, store.AuditProxyCall,
		store.AuditToolReapproved, store.AuditToolEditTaken)
}

// ConnectorAuditPage is a page of audit rows.
type ConnectorAuditPage struct {
	Items      []ConnectorAuditEvent `json:"items"`
	HasMore    bool                  `json:"has_more"`
	NextCursor *string               `json:"next_cursor,omitempty" doc:"The cursor of the next page. Set it as cursor, with the same connection_id. It is absent on the last page."`
}

type listConnectionInvocationsRequest struct {
	ID string `path:"id" doc:"The ID of the connection."`
	// 200 and 25 are store.InvocationLimit's.
	Limit  int                   `query:"limit" minimum:"1" maximum:"200" doc:"The maximum number of calls on a page. Defaults to 25."`
	Cursor string                `query:"cursor" doc:"The next_cursor of the previous page. By default, the response is the first page."`
	Region optionalParam[string] `query:"region" doc:"The region of the calls. Each region stores the calls of the sessions that ran in it. Use the value of the X-Shard header or the region of a session. By default, the router uses its own region."`
}

type listConnectionInvocationsResponse struct {
	Shard string `header:"X-Shard" doc:"The region of the router that answered. It is absent on a deployment with one region."`
	Body  ConnectionInvocationPage
}

type listConnectorAuditRequest struct {
	ConnectionID string `query:"connection_id" doc:"The ID of a connection. If you set it, the response has only the events of this connection, even if it is deleted."`
	// 200 and 25 are store.AuditLimit's.
	Limit  int    `query:"limit" minimum:"1" maximum:"200" doc:"The maximum number of events on a page. Defaults to 25."`
	Cursor string `query:"cursor" doc:"The next_cursor of the previous page. Use the same connection_id as in the previous request. By default, the response is the first page."`
}

type listConnectorAuditResponse struct {
	Body ConnectorAuditPage
}

type deleteUserConnectionsRequest struct {
	UserID string `path:"user_id" minLength:"1" doc:"The ID of the user, as in owner.user_id of the connections."`
}

// registerConnectionRecords declares what the router keeps about connections' use: the
// invocation log (T29), the audit (T47), and the user delete that takes a user's connections
// and their log with it. All three are server-side only: a connection's use is the app's
// business, and a device never reaches a connection (registerConnections).
func (s *Server) registerConnectionRecords(route *apirouting.Router) {
	route.Get("/agents/connections/{id}/invocations", apirouting.LegacyHumaController(huma.Operation{
		OperationID: "listConnectionInvocations",
		Summary:     "List the tool calls of a connection",
		Description: "Lists the tool calls that sessions made through the connection, newest first, with the " +
			"binding, the tool, the latency and the failure. The response does not contain the argument values " +
			"or the results of the calls. A client device cannot call it.",
		Responses: map[string]*huma.Response{"200": {Description: "A page of tool calls"}},
		Errors:    []int{http.StatusBadRequest, http.StatusUnauthorized, http.StatusForbidden, http.StatusNotFound, http.StatusServiceUnavailable},
	}, s.listConnectionInvocations))
	route.Get("/agents/connector-audit", apirouting.LegacyHumaController(huma.Operation{
		OperationID: "listConnectorAudit",
		Summary:     "List the connector audit",
		Description: "Lists the connector audit events of the app, newest first: grants, token exports, direct " +
			"calls to providers, tool approvals and tool edits that a validate or a session took. The router does not delete the events of a deleted connection from the audit. " +
			"A client device cannot call it.",
		Responses: map[string]*huma.Response{"200": {Description: "A page of audit rows"}},
		Errors:    []int{http.StatusBadRequest, http.StatusUnauthorized, http.StatusForbidden},
	}, s.listConnectorAudit))
	route.Delete("/agents/users/{user_id}/connections", apirouting.LegacyHumaController(huma.Operation{
		OperationID:   "deleteUserConnections",
		Summary:       "Delete all connections of a user",
		DefaultStatus: http.StatusNoContent,
		Description: "Deletes all connections of a user permanently, for example for an erasure request. " +
			"The delete includes connections that were deleted before, their credentials, their pending consents " +
			"and their tool call records. If the connector sets revoke_on_delete, the router also asks the " +
			"provider to revoke the grant. For each connection with a grant, the router adds a grant_revoked " +
			"event to the audit. The audit events of these connections lose their request, session and attempt IDs, " +
			"and the text of the tool edits that a validate or a session took. " +
			"The operation does not delete sessions. The tool calls and audit events of the connections of the app " +
			"still contain the IDs of the sessions of the user. If the user has no connections, the response is a 204. " +
			"A client device cannot call it.",
		Responses: map[string]*huma.Response{"204": {Description: "The user's connections are deleted"}},
		Errors:    []int{http.StatusBadRequest, http.StatusUnauthorized, http.StatusForbidden},
	}, s.deleteUserConnections))
}

// listConnectionInvocations lists one connection's calls, a page at a time.
func (s *Server) listConnectionInvocations(ctx context.Context, request *listConnectionInvocationsRequest) (*listConnectionInvocationsResponse, error) {
	connection, err := s.reachableConnection(ctx, request.ID)
	if err != nil {
		return nil, err
	}
	cursor, err := decodeCursor[store.InvocationPosition](&request.Cursor)
	if err != nil {
		return nil, invalidRequest(err.Error())
	}
	found, err := s.store.ConnectorInvocations.Select(ctx, connection.CustomerID, store.InvocationFilter{ConnectionID: connection.ID, Limit: request.Limit, After: cursor})
	if err != nil {
		return nil, err
	}
	kept, more := page(found, store.InvocationLimit(request.Limit))
	listed := ConnectionInvocationPage{Items: make([]ConnectionInvocation, 0, len(kept)), HasMore: more}
	for _, row := range kept {
		item := ConnectionInvocation{
			ID: row.ID, ConnectionID: row.ConnectionID, ConnectorID: row.ConnectorID, ConfigID: row.ConfigID,
			Binding: row.Binding, Tool: row.Tool, SessionID: row.SessionID, StartedAt: row.StartedAt,
			LatencyMs: row.LatencyMs, ProviderStatus: row.ProviderStatus, ErrorMessage: row.ErrorMessage,
		}
		if row.ErrorType != "" {
			failure := InvocationErrorType(row.ErrorType)
			item.ErrorType = &failure
		}
		for _, argument := range row.Arguments {
			item.Arguments = append(item.Arguments, InvocationArgument{Name: argument.Name, Type: argument.Type, Length: argument.Length})
		}
		listed.Items = append(listed.Items, item)
	}
	if more {
		last := kept[len(kept)-1]
		listed.NextCursor = encodeCursor(store.InvocationPosition{StartedAt: last.StartedAt, ID: last.ID})
	}
	return &listConnectionInvocationsResponse{Shard: s.answeringShard(), Body: listed}, nil
}

// listConnectorAudit lists the customer's audit rows, a page at a time.
func (s *Server) listConnectorAudit(ctx context.Context, request *listConnectorAuditRequest) (*listConnectorAuditResponse, error) {
	customerID, ok := CustomerFrom(ctx)
	if !ok {
		return nil, errMissingCustomer
	}
	if s.store == nil {
		return nil, errNoConnections
	}
	cursor, err := decodeCursor[store.AuditPosition](&request.Cursor)
	if err != nil {
		return nil, invalidRequest(err.Error())
	}
	found, err := s.store.ConnectorAuditEvents.Select(ctx, customerID, store.AuditFilter{
		ConnectionID: request.ConnectionID, Limit: request.Limit, After: cursor,
	})

	if err != nil {
		return nil, err
	}
	kept, more := page(found, store.AuditLimit(request.Limit))
	listed := ConnectorAuditPage{Items: make([]ConnectorAuditEvent, 0, len(kept)), HasMore: more}
	for _, row := range kept {
		listed.Items = append(listed.Items, ConnectorAuditEvent{
			ID: row.ID, ConnectionID: row.ConnectionID, ConnectorID: row.ConnectorID,
			OwnerType: ConnectionOwnerType(row.OwnerType), Action: ConnectorAuditAction(row.Action),
			Reason: row.Reason, Revision: row.Revision, RequestID: row.RequestID, SessionID: row.SessionID,
			AttemptID: row.AttemptID, StatusCode: row.StatusCode, LatencyMs: row.LatencyMs, Target: row.Target,
			CreatedAt: row.CreatedAt, Credential: auditCredential(row.Credential), Tools: approvedTools(row.Tools),
		})
	}
	if more {
		last := kept[len(kept)-1]
		listed.NextCursor = encodeCursor(store.AuditPosition{CreatedAt: last.CreatedAt, ID: last.ID})
	}
	return &listConnectorAuditResponse{Body: listed}, nil
}

// auditCredential is c as the API shows it, nil for nil.
func auditCredential(c *store.ConnectorAuditCredential) *ConnectorAuditCredential {
	if c == nil {
		return nil
	}
	out := &ConnectorAuditCredential{
		AccessFingerprint: c.AccessFingerprint, PreviousAccessFingerprint: c.PreviousAccessFingerprint,
		RefreshFingerprint: c.RefreshFingerprint, PreviousRefreshFingerprint: c.PreviousRefreshFingerprint,
		Rotated: c.Rotated,
	}
	if !c.AccessExpiresAt.IsZero() {
		out.AccessExpiresAt = &c.AccessExpiresAt
	}
	if !c.RefreshExpiresAt.IsZero() {
		out.RefreshExpiresAt = &c.RefreshExpiresAt
	}
	return out
}

// deleteUserConnections hard deletes every connection of one user of the caller's app, drops
// their outbound clients, audits each grant it revoked and revokes at the provider those whose
// manifest opts in.
func (s *Server) deleteUserConnections(ctx context.Context, request *deleteUserConnectionsRequest) (*struct{}, error) {
	customerID, ok := CustomerFrom(ctx)
	if !ok {
		return nil, errMissingCustomer
	}
	if s.store == nil {
		return nil, errNoConnections
	}
	// The grants the delete drops are revoked after it, for a manifest that opts in; their
	// tokens are read before it, since the delete removes them.
	reads, cancel := context.WithTimeout(ctx, s.forcedDeleteBudget())
	granted, err := s.store.ConnectorConnections.SelectGrantedOfUser(reads, customerID, request.UserID)
	if err != nil {
		cancel()
		return nil, err
	}
	held := s.revocableGrants(reads, granted)
	cancel()
	deleted, err := s.store.ConnectorConnections.DeleteUser(ctx, customerID, request.UserID)
	if err != nil {
		return nil, err
	}
	// The revocations name no request either: this one's access log line has the user's id
	// in its path.
	ctx = core.WithCorrelation(ctx, core.Correlation{})
	var unstored []unstoredGrant
	for _, connection := range deleted {
		// The delete removed the user's consents, so a grant one held for the user to confirm can never be stored.
		for _, consent := range connection.Consents {
			unstored = append(unstored, unstoredGrant{held: s.unconfirmedGrant(context.WithoutCancel(ctx), consent),
				connection: connection.Connection(customerID)})
		}
		if s.connectorTransports != nil {
			s.connectorTransports.Close(core.ConnectionRef{CustomerID: customerID, ConnectionID: connection.ID})
		}
		if connection.HadGrant {
			s.auditGrant(ctx, customerID, connection.ID, connection.ConnectorID, store.OwnerUser,
				store.AuditGrantRevoked, store.AuditReasonUserDeleted, 0, "", core.CredentialChange{})
		}
	}
	s.revokeGrants(ctx, granted, held, afterUserDelete, unstored...)
	return nil, nil
}

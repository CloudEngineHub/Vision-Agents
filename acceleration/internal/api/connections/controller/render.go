package controller

import (
	"context"
	"maps"

	"github.com/GetStream/Vision-Agents/acceleration/internal/api/connections/payload"
	"github.com/GetStream/Vision-Agents/acceleration/internal/api/schema"
	"github.com/GetStream/Vision-Agents/acceleration/internal/store"
)

// ReadConnection is connection as a caller is shown it, with the bindings that use it and how
// its revision compares with its connector's.
func ReadConnection(ctx context.Context, st *store.Store, connection store.ConnectorConnection) (payload.Connection, error) {
	uses, err := st.ConnectorConnections.Uses(ctx, connection.CustomerID, []string{connection.ID})
	if err != nil {
		return payload.Connection{}, err
	}
	definitions, err := st.ConnectorDefinitions.Statuses(ctx, connection.CustomerID, []store.ConnectorConnection{connection})
	if err != nil {
		return payload.Connection{}, err
	}
	return RenderConnection(connection, uses[connection.ID], definitions[connection.ID],
		RenderClient(connection.Client), RenderLastValidation(connection)), nil
}

// RenderConnection is the part of a stored connection a caller is shown. Each field is
// copied by name, so a column added to the row stays hidden until it is added here. Sealed
// credentials, cached tools and last_error are left out: the first is never shown, and the
// other two are for the operations that write them (T18, T12). uses are the bindings that
// name it (store.ConnectorConnections.Uses), definition how its revision compares with its
// connector's (store.ConnectorDefinitions.Statuses), and client the OAuth client its grant was
// issued to, nil when none is recorded (store.ConnectorConnection.Client), and validation what
// its last validate found, nil before the first (store.ConnectorConnection.Validation).
func RenderConnection(connection store.ConnectorConnection, uses []store.ConnectionUse, definition store.DefinitionStatus,
	client *payload.ConnectionClient, validation *payload.ConnectionLastValidation) payload.Connection {
	usedBy := make([]payload.ConnectionUse, 0, len(uses))
	for _, use := range uses {
		usedBy = append(usedBy, payload.ConnectionUse{ConfigID: use.ConfigID, ConfigName: use.ConfigName, Binding: use.Binding})
	}
	return payload.Connection{
		ID:                 connection.ID,
		ConnectorID:        connection.ConnectorID,
		DefinitionRevision: connection.DefinitionRevision,
		DefinitionStatus:   payload.ConnectionDefinitionStatus(definition.Status),
		// Empty unless broken.
		DefinitionBrokenReason: definition.Reason,
		Owner: payload.ConnectionOwner{
			Type:   payload.ConnectionOwnerType(connection.OwnerType),
			UserID: connection.OwnerID,
		},
		AuthScheme:     connection.AuthScheme,
		Inputs:         maps.Clone(connection.Inputs),
		Metadata:       maps.Clone(connection.Metadata),
		Label:          connection.Label,
		AccountID:      connection.AccountID,
		Status:         payload.ConnectionStatus(connection.Status),
		GrantedScopes:  append([]string{}, connection.GrantedScopes...),
		Revision:       connection.Revision,
		ExpiresAt:      connection.ExpiresAt,
		CreatedAt:      connection.CreatedAt,
		UpdatedAt:      connection.UpdatedAt,
		UsedBy:         usedBy,
		Client:         client,
		LastValidation: validation,
		TakeToolEdits:  connection.TakeToolEdits,
	}
}

// RenderLastValidation is the recorded last validate of connection, nil when there is none or when
// it no longer describes the connection's grant: new credentials since (a token saved, a
// consent, a refresh) moved the connection's revision past the validate's, or a grant began
// after it ran. The second is a token saved again as it was, which leaves the revision
// (pgsealed's commit seals only changed credentials anew) but connects a connection that was
// not connected from then on (ConnectedAt), and a consent, which always begins a grant.
func RenderLastValidation(connection store.ConnectorConnection) *payload.ConnectionLastValidation {
	validation := connection.Validation
	if validation.CheckedAt.IsZero() || validation.Revision < connection.Revision ||
		connection.ConnectedAt != nil && validation.CheckedAt.Before(*connection.ConnectedAt) {
		return nil
	}
	return &payload.ConnectionLastValidation{Status: payload.ConnectionValidationStatus(validation.Status), Code: validation.Code,
		Error: validation.Error, CheckedAt: validation.CheckedAt}
}

// RenderClient is the recorded client of a connection, nil when there is none.
func RenderClient(client store.ConnectorConnectionClient) *payload.ConnectionClient {
	if client.ClientID == "" {
		return nil
	}
	return &payload.ConnectionClient{Registration: schema.ConnectorClientRegistrationMethod(client.Registration), ClientID: client.ClientID}
}

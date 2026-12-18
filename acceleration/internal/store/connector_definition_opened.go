package store

import (
	"context"
	"database/sql"
	"errors"
	"fmt"

	"github.com/uptrace/bun"

	"github.com/GetStream/Vision-Agents/acceleration/internal/stack"
)

// OpenedDefinitions reads the connector definitions a binding can open: the latest one, and the
// one its connection is on. A session opens the binding at that second revision.
type OpenedDefinitions interface {
	Definitions
	// Get returns one revision of a definition the customer can see (ConnectorDefinitions.Get).
	// The store's reader returns none for a revision marked broken; the session's reader leaves
	// that to Opens.
	Get(ctx context.Context, customerID, id string, revision int) (ConnectorDefinition, error)
	// BindingConnection returns the connection binding of config opens, and false when none is known
	// yet or it is not connected or usable here. The session's reader still returns true for a
	// connection its own binding holds; Opens judges the rest.
	BindingConnection(ctx context.Context, customerID string, config AgentConfig, binding ConnectorBinding) (ConnectorConnection, bool, error)
	// Opens reports whether a session opens binding on connection, which is on an older revision
	// than latest, the connector's latest definition. It reads nothing for a connection on the
	// latest revision, since the caller does not ask then.
	Opens(ctx context.Context, config AgentConfig, binding ConnectorBinding, connection ConnectorConnection, latest ConnectorDefinition) (bool, error)
}

// OpenedDefinitions reads the connector definitions and connections of the store.
func (s *Store) OpenedDefinitions() OpenedDefinitions { return definitionsOn{s.global} }

// Get returns no definition for a revision marked broken, since a session opens no connection
// on it.
func (d definitionsOn) Get(ctx context.Context, customerID, id string, revision int) (ConnectorDefinition, error) {
	_, broken, err := brokenRevision(ctx, d.db, id, revision)
	if err != nil {
		return ConnectorDefinition{}, err
	}
	if broken {
		return ConnectorDefinition{}, ErrNoConnectorDefinition
	}
	return connectorDefinition(ctx, d.db, customerID, id, revision)
}

// BindingConnection reads a fixed binding's live connection on d.db, and only a connected one
// that belongs to the app, since a session opens no other. A session binding has no connection
// here, since the session picks it.
func (d definitionsOn) BindingConnection(ctx context.Context, customerID string, _ AgentConfig, binding ConnectorBinding) (ConnectorConnection, bool, error) {
	if binding.Connection.Type != ConnectionFixed {
		return ConnectorConnection{}, false, nil
	}
	connection, found, err := liveConnection(ctx, d.db, customerID, binding.Connection.ConnectionID)
	if err != nil {
		return ConnectorConnection{}, false, stack.Wrap(fmt.Errorf("store: connector connection of a binding: %w", err))
	}
	if !found || connection.Status != ConnectionConnected || connection.OwnerType != OwnerApp {
		return connection, false, nil
	}
	return connection, true, nil
}

// Opens reports whether the connector's latest revision takes the connection's owner, since a
// session refuses at its start a connection it does not take. It reads nothing.
func (d definitionsOn) Opens(_ context.Context, _ AgentConfig, _ ConnectorBinding, connection ConnectorConnection, latest ConnectorDefinition) (bool, error) {
	return latest.Manifest.AllowsOwner(connection.OwnerType), nil
}

// liveConnection reads the connector, the revision, the status, the owner type and the id of the customer's
// connection with id, and false when no live connection has it.
func liveConnection(ctx context.Context, db bun.IDB, customerID, id string) (ConnectorConnection, bool, error) {
	var connection ConnectorConnection
	err := db.NewSelect().Model(&connection).Column("id", "connector_id", "definition_revision", "status", "owner_type").
		Where("customer_id = ?", customerID).
		Where("id = ?", id).
		Where("deleted_at IS NULL").
		Scan(ctx)
	if errors.Is(err, sql.ErrNoRows) {
		return ConnectorConnection{}, false, nil
	}
	return connection, err == nil, err
}

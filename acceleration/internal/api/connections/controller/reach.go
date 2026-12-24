package controller

import (
	"context"
	"errors"

	"github.com/GetStream/Vision-Agents/acceleration/internal/activity"
	"github.com/GetStream/Vision-Agents/acceleration/internal/api/apierr"
	"github.com/GetStream/Vision-Agents/acceleration/internal/api/reqctx"
	"github.com/GetStream/Vision-Agents/acceleration/internal/quote"
	"github.com/GetStream/Vision-Agents/acceleration/internal/store"
)

// ReachableConnection is the live connection id names, if the caller may have it, and
// otherwise the one not-found every other missing connection gets. It names the connector of
// the connection it returns on the request's access line.
func ReachableConnection(ctx context.Context, st *store.Store, identity reqctx.Identity, id string) (store.ConnectorConnection, error) {
	if st == nil {
		return store.ConnectorConnection{}, apierr.ErrNoConnections
	}
	connection, err := st.ConnectorConnections.Get(ctx, identity.AppID, id)
	if errors.Is(err, store.ErrNoConnectorConnection) || err == nil && !mayReach(identity, connection) {
		return store.ConnectorConnection{}, apierr.ConnectionNotFound(quote.Value(id))
	}
	if err != nil {
		return store.ConnectorConnection{}, err
	}
	activity.NoteConnector(ctx, connection.ConnectorID)
	return connection, nil
}

// mayReach is the prototype's owner rule (connectionOwnerMatches in internal/api/connectors.go
// on codex/connector-support at cf62af0d): the app's backend reaches the app's connections,
// and a user's only while it acts for that user.
func mayReach(identity reqctx.Identity, connection store.ConnectorConnection) bool {
	if connection.OwnerType == store.OwnerApp {
		return identity.ServerSide
	}
	user := identity.Caller.UserID
	return connection.OwnerType == store.OwnerUser && identity.ServerSide && user != "" && user == connection.OwnerID
}

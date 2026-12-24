// Package controller holds the connection operations, and how a connection is reached and shown.
package controller

import (
	"context"

	"github.com/GetStream/Vision-Agents/acceleration/internal/api/reqctx"
	"github.com/GetStream/Vision-Agents/acceleration/internal/store"
)

// Deps is what the connection controllers use, and deps.Container implements it. Store is nil
// without a database, so routes.go refuses those requests before a handler runs.
type Deps interface {
	Identity(ctx context.Context) (reqctx.Identity, error)

	Store() *store.Store
}

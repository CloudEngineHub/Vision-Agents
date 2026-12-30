// Package controller serves the agent Stream Moderation status and test operations.
package controller

import (
	"context"
	"log/slog"

	"github.com/GetStream/Vision-Agents/acceleration/internal/api/apierr"
	"github.com/GetStream/Vision-Agents/acceleration/internal/api/reqctx"
	"github.com/GetStream/Vision-Agents/acceleration/internal/store"
	"github.com/GetStream/Vision-Agents/acceleration/internal/streamapp"
)

// Deps is the slice of deps.Container the agent moderation controllers read.
type Deps interface {
	Identity(ctx context.Context) (reqctx.Identity, error)
	Store() *store.Store
	Stream() *streamapp.Clients
	Logger() *slog.Logger
}

var errModerationUnavailable = apierr.Unavailable("the router cannot check Stream Moderation now: try again later")

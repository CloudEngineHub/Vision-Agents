// Package connections mounts the connection operations that are controllers. The others are
// still in package api, and they read connections through this package's controller.
package connections

import (
	"github.com/GetStream/Vision-Agents/acceleration/internal/api/apierr"
	"github.com/GetStream/Vision-Agents/acceleration/internal/api/connections/controller"
	"github.com/GetStream/Vision-Agents/acceleration/internal/api/deps"
	"github.com/GetStream/Vision-Agents/acceleration/internal/api/humabind"
	"github.com/GetStream/Vision-Agents/acceleration/internal/api/routing"
)

// Register mounts the connection operations on route (under /v1/agents).
func Register(route *routing.Router, d deps.Container) {
	connections := route.With(humabind.Require(d.Store() != nil, apierr.ErrNoConnections)).Prefix("/connections/{id}")
	connections.Put("/take-tool-edits", controller.SetConnectionTakeToolEdits{Deps: d})
}

var _ controller.Deps = deps.Container{}

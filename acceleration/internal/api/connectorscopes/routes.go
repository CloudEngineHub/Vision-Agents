// Package connectorscopes mounts the operations that choose which of a connector's scopes an
// app asks its users for.
package connectorscopes

import (
	"github.com/GetStream/Vision-Agents/acceleration/internal/api/apierr"
	"github.com/GetStream/Vision-Agents/acceleration/internal/api/connectorscopes/controller"
	"github.com/GetStream/Vision-Agents/acceleration/internal/api/deps"
	"github.com/GetStream/Vision-Agents/acceleration/internal/api/humabind"
	"github.com/GetStream/Vision-Agents/acceleration/internal/api/routing"
)

// Register mounts the scope subset operations on route (under /v1/agents).
func Register(route *routing.Router, d deps.Container) {
	scopes := route.With(humabind.Require(d.Store() != nil, apierr.ErrNoConnectors)).Prefix("/connectors/{id}/scopes")
	scopes.Put("/", controller.SetConnectorScopeSubset{Deps: d})
	scopes.Delete("/", controller.DeleteConnectorScopeSubset{Deps: d})
}

var _ controller.Deps = deps.Container{}

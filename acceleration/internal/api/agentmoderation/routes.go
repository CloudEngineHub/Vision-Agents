// Package agentmoderation mounts the agent config Stream Moderation status and test operations.
package agentmoderation

import (
	"github.com/GetStream/Vision-Agents/acceleration/internal/api/agentmoderation/controller"
	"github.com/GetStream/Vision-Agents/acceleration/internal/api/apierr"
	"github.com/GetStream/Vision-Agents/acceleration/internal/api/deps"
	"github.com/GetStream/Vision-Agents/acceleration/internal/api/humabind"
	"github.com/GetStream/Vision-Agents/acceleration/internal/api/routing"
)

// Register mounts the agent moderation operations on route (under /v1/agents).
func Register(route *routing.Router, d deps.Container) {
	moderation := route.With(humabind.Require(d.Store() != nil, apierr.ErrNoConfigs)).Prefix("/configs/{id}/moderation")
	moderation.Get("/status", controller.GetStatus{Deps: d})
	moderation.Post("/test", controller.Test{Deps: d})
}

var _ controller.Deps = deps.Container{}

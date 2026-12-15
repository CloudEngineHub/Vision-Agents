// Package usagereport mounts the operations that report the usage of every organization to Stream staff.
package usagereport

import (
	"github.com/danielgtaylor/huma/v2"

	apiauth "github.com/GetStream/Vision-Agents/acceleration/internal/api/auth"
	"github.com/GetStream/Vision-Agents/acceleration/internal/api/humabind"
	"github.com/GetStream/Vision-Agents/acceleration/internal/api/routing"
	"github.com/GetStream/Vision-Agents/acceleration/internal/api/usagereport/controller"
)

// Register mounts the usage report operations on route (under /v1/manage).
func Register(route *routing.Router, d Deps) {
	reads := route.With(humabind.Require(d.Policies().ReadsUsage(), controller.ErrNoUsageReport))
	reads.Get("/usage", controller.ListUsageByDay{Deps: d}, activityRead)
	reads.Get("/credits", controller.ListCreditsByDay{Deps: d}, activityRead)
}

// activityRead marks in the spec that a management JWT with the scope activity:read may call the
// operation. The route group that mounts Register grants the scope, so this mark only documents it.
func activityRead(operation *huma.Operation) {
	operation.Security = apiauth.ActivitySecurity
}

package routes

import (
	"github.com/GetStream/Vision-Agents/acceleration/internal/api/routing"
	"github.com/GetStream/Vision-Agents/acceleration/internal/api/usagereport"
	"github.com/GetStream/Vision-Agents/acceleration/internal/auth"
)

// Manage registers Stream staff Management API routes under /manage with
// scope-checked HS256 JWT authentication middleware from Deps.
func Manage(route *routing.Router, d *Deps) {
	manage := route.Prefix("/manage")

	manage.Middleware(d.RequireManage(auth.ScopeManage, auth.ScopeActivityRead)).Group(func(route *routing.Router) {
		if d.RegisterLegacyActivity != nil {
			d.RegisterLegacyActivity(route)
		}
		usagereport.Register(route, d.UsageReport)
	})

	manage.Middleware(d.RequireManage(auth.ScopeManage)).Group(func(route *routing.Router) {
		if d.RegisterLegacyAdmin != nil {
			d.RegisterLegacyAdmin(route)
		}
	})
}

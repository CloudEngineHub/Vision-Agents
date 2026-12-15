package routes

import (
	"net/http"

	"github.com/danielgtaylor/huma/v2"

	apiauth "github.com/GetStream/Vision-Agents/acceleration/internal/api/auth"
	"github.com/GetStream/Vision-Agents/acceleration/internal/api/deps"
	"github.com/GetStream/Vision-Agents/acceleration/internal/api/routing"
	"github.com/GetStream/Vision-Agents/acceleration/internal/api/sessions"
	"github.com/GetStream/Vision-Agents/acceleration/internal/api/simulations"
	"github.com/GetStream/Vision-Agents/acceleration/internal/api/usagereport"
)

// Deps holds the process dependencies, auth middleware, and route handlers
// built from application config. Route files attach auth and logging middleware
// directly from Deps so route wiring stays declarative and server-agnostic.
type Deps struct {
	deps.Container

	// Auth middleware configurations loaded from config.
	AppAuth    *apiauth.AppAuth
	ManageAuth *apiauth.ManageAuth

	// Request logging middleware for unauthenticated route surfaces.
	RequestLog    routing.Middleware
	NameOperation func(ctx huma.Context, next func(huma.Context))

	// Typed controller feature dependencies mounted under /v1/agents.
	Sessions    sessions.Deps
	Simulations simulations.Deps
	UsageReport usagereport.Deps

	// Public routes.
	Health routing.Handler

	// Customer Router API routes.
	CreateGuest         routing.Handler
	WatchSession        http.HandlerFunc
	OpenSocketSession   http.HandlerFunc
	ListAgentLogs       http.HandlerFunc
	StreamAgentLogs     http.HandlerFunc
	GetAgentLog         http.HandlerFunc
	UploadKnowledgeFile http.HandlerFunc
	ExportData          http.HandlerFunc
	ImportData          http.HandlerFunc
	ListDataChanges     http.HandlerFunc
	StreamModality      http.HandlerFunc
	DispatchCalls       http.HandlerFunc
	ProxyConnection     http.HandlerFunc

	// Legacy Huma bulk registration hooks awaiting refactoring into individual
	// endpoint.Controller or routing.LegacyHumaController registrations.
	RegisterLegacyApp      func(route *routing.Router)
	RegisterLegacyActivity func(route *routing.Router)
	RegisterLegacyAdmin    func(route *routing.Router)

	// Inbound vendor and platform webhooks.
	Webhooks WebhookHandlers

	// Browser OAuth consent and metadata endpoints.
	Consent ConsentHandlers

	// Node-to-node internal peer forwarding endpoints.
	Peers PeerHandlers
}

// RequireApp returns the Router API authentication middleware wired in Deps.
func (d *Deps) RequireApp() routing.Middleware {
	return apiauth.RequireApp{Auth: d.AppAuth}
}

// AllowAnonymous returns the anonymous-allowed Router API auth middleware wired in Deps.
func (d *Deps) AllowAnonymous() routing.Middleware {
	return apiauth.AllowAnonymous{Auth: d.AppAuth}
}

// ServerOnly returns the server-side-only authorization middleware wired in Deps.
func (d *Deps) ServerOnly() routing.Middleware {
	return apiauth.ServerOnly{Auth: d.AppAuth}
}

// Permitted returns the middleware that refuses an end-user device without the permissions of
// operation, for a route served by hand.
func (d *Deps) Permitted(operation string) routing.Middleware {
	return apiauth.Permitted{Auth: d.AppAuth, Operation: operation}
}

// RequireManage returns the Management API JWT auth middleware requiring one of scopes.
func (d *Deps) RequireManage(scopes ...string) routing.Middleware {
	if d == nil {
		return apiauth.RequireManage{Scopes: scopes}
	}
	return apiauth.RequireManage{Auth: d.ManageAuth, Scopes: scopes}
}

// All registers every route surface (Public, API, Manage, Webhooks, Consent,
// Peers) onto route. API, Manage and Webhooks register paths without a version, and
// All puts them under /v1. A v2 is a second group here, with only the routes that changed.
func All(route *routing.Router, d *Deps) {
	Public(route, d)
	Consent(route, d)
	Peers(route, d)

	v1 := route.Prefix("/v1")
	API(v1, d)
	Manage(v1, d)
	Webhooks(v1, d)
}

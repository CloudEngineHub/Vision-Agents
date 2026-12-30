package routes

import (
	"net/http"
	"strings"

	"github.com/GetStream/Vision-Agents/acceleration/internal/api/agentmoderation"
	"github.com/GetStream/Vision-Agents/acceleration/internal/api/connections"
	"github.com/GetStream/Vision-Agents/acceleration/internal/api/connectorscopes"
	"github.com/GetStream/Vision-Agents/acceleration/internal/api/routing"
	"github.com/GetStream/Vision-Agents/acceleration/internal/api/sessions"
	"github.com/GetStream/Vision-Agents/acceleration/internal/api/simulations"
	"github.com/GetStream/Vision-Agents/acceleration/internal/permission"
)

var proxyMethods = []string{
	http.MethodGet,
	http.MethodPost,
	http.MethodPut,
	http.MethodPatch,
	http.MethodDelete,
}

// API registers the customer-facing Router API: anonymous guest minting,
// authenticated client WebSockets, server-only streams, and Huma operations.
func API(route *routing.Router, d *Deps) {
	// Anonymous-allowed routes (credentials verified when present; guest minting allowed without).
	route.Middleware(d.AllowAnonymous()).Group(func(route *routing.Router) {
		route.Post("/agents/guests", d.CreateGuest)
	})

	// Authenticated Router API routes.
	route.Middleware(d.RequireApp()).Group(func(route *routing.Router) {
		// Client-accessible WebSockets and controller-based agent resources.
		route.Prefix("/agents").Group(func(route *routing.Router) {
			route.Get("/sessions/{id}/events", routing.HTTP(d.WatchSession)).Name("WatchSession").
				Middleware(d.Permitted(permission.WatchSession))
			route.Get("/socket", routing.HTTP(d.OpenSocketSession)).Name("OpenSocketSession").
				Middleware(d.Permitted(permission.OpenSocketSession))

			sessions.Register(route, d.Sessions)
			simulations.Register(route, d.Simulations)
			connectorscopes.Register(route, d.Container)
			connections.Register(route, d.Container)
			agentmoderation.Register(route, d.Container)
		})

		// Server-only streaming HTTP and WebSocket routes.
		route.Middleware(d.ServerOnly()).Group(func(route *routing.Router) {
			route.Prefix("/agents/logs").Group(func(route *routing.Router) {
				route.Get("/", routing.HTTP(d.ListAgentLogs)).Name("ListAgentLogs")
				route.Get("/stream", routing.HTTP(d.StreamAgentLogs)).Name("StreamAgentLogs")
				route.Get("/{id}", routing.HTTP(d.GetAgentLog)).Name("GetAgentLog")
			})

			route.Post("/agents/knowledge/files", routing.HTTP(d.UploadKnowledgeFile)).Name("UploadKnowledgeFile")

			route.Prefix("/data").Group(func(route *routing.Router) {
				route.Get("/export", routing.HTTP(d.ExportData)).Name("ExportData")
				route.Post("/import", routing.HTTP(d.ImportData)).Name("ImportData")
				route.Get("/changes", routing.HTTP(d.ListDataChanges)).Name("ListDataChanges")
			})

			route.Get("/{modality}/stream", routing.HTTP(d.StreamModality)).Name("StreamModality")
			route.Get("/dispatch", routing.HTTP(d.DispatchCalls)).Name("DispatchCalls")

			// With connectors off (no transports) the proxy is no route at all.
			if d.ProxyConnection != nil {
				proxy := route.Prefix("/agents/connections/{id}/proxy")
				for _, method := range proxyMethods {
					name := "ProxyConnection" + method[:1] + strings.ToLower(method[1:])
					proxy.Match([]string{method}, "/*", routing.HTTP(d.ProxyConnection)).Name(name)
				}
			}
		})

		if d.RegisterLegacyApp != nil {
			d.RegisterLegacyApp(route)
		}
	})
}

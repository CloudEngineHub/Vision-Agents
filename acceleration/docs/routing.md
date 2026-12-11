# Routing

The Agents router organizes its HTTP, WebSocket, and OpenAPI (Huma) surface around a composable `*routing.Router` (`internal/api/routing`) and one route file per routing surface (`internal/api/routes/`).

- [Architecture](#architecture)
- [Route files](#route-files)
- [Unified `route.<Method>` API](#unified-routemethod-api)
  - [Typed controllers](#typed-controllers)
  - [Raw `net/http` handlers (`routing.HTTP`)](#raw-nethttp-handlers-routinghttp)
  - [Legacy Huma operations (`routing.LegacyHumaController`)](#legacy-huma-operations-routinglegacyhumacontroller)
- [Route parameters and named routes](#route-parameters-and-named-routes)
- [Route groups](#route-groups)
  - [Prefixes](#prefixes)
  - [Middleware](#middleware)
  - [Excluding middleware](#excluding-middleware)
  - [Route name prefixes](#route-name-prefixes)
- [Dependencies and auth as middleware](#dependencies-and-auth-as-middleware)
- [Binding routers to servers](#binding-routers-to-servers)
- [Listing registered routes and OpenAPI](#listing-registered-routes-and-openapi)

---

## Architecture

1. **`cmd/router/main.go`** builds dependencies (including auth) from `config.Config`, constructs `*api.Server`, obtains `routeDeps := server.RouteDeps()`, creates the HTTP server(s) (public API listener, optional peer listener), mounts the route files from `internal/api/routes/` onto a `*routing.Router`, and binds the router to each `*http.Server` via `router.Bind(srv, ...)`.
2. **`internal/api/deps` + `internal/api/routes/deps.go`** hold the process-wide dependencies and auth middleware built from config (`Container` carries `Auth`, `ManageAuth`, `AuthMode`, `Sessions`, `Store`, `Stream`, `Tasks`, `Logger`; `routes.Deps` embeds `Container` and exposes `RequireApp()`, `AllowAnonymous()`, `ServerOnly()`, `RequireManage(scopes...)`, and `RequestLog`).
3. **`internal/api/routes/*.go`** declare every route surface using one unified `route.Get / Post / Put / Patch / Delete / Options / Match / Any` API and attach auth middleware directly from `*routes.Deps`.

---

## Route files

Every distinct routing surface has its own file under `acceleration/internal/api/routes/`:

| File | Function | Prefix / Auth (from `d *routes.Deps`) | Purpose |
| --- | --- | --- | --- |
| `routes/public.go` | `routes.Public(route, d)` | `d.RequestLog` (no auth) | Unauthenticated liveness routes (`GET /health`) |
| `routes/api.go` | `routes.API(route, d)` | `d.AllowAnonymous()`, `d.RequireApp()`, `d.ServerOnly()` | Customer-facing Router API: Huma operations, client WebSockets, server-only streams, connector proxy |
| `routes/manage.go` | `routes.Manage(route, d)` | `/manage` + `d.RequireManage(...)` | Stream staff Management API (`manage` and `activity:read` scopes) |
| `routes/webhooks.go` | `routes.Webhooks(route, d)` | `d.RequestLog` (no JWT middleware) | Inbound vendor/platform webhooks (Stream, Twilio, Telnyx, channels, connectors, MCP events, 10DLC) |
| `routes/consent.go` | `routes.Consent(route, d)` | `d.RequestLog` (no JWT middleware) | Browser-facing OAuth consent launch, callback, and `/.well-known/oauth-client-metadata` |
| `routes/peers.go` | `routes.Peers(route, d)` | `/internal` + `d.RequestLog` | Node-to-node peer forwarding routes (authenticated at the transport layer by `node.Serve`) |

`routes.All(route, d)` mounts all six surfaces onto one router. It puts `API`, `Manage` and `Webhooks` under `/v1`, so their files and the operations in `package api` register paths without a version. `Public` and `Peers` have no version. `Consent` keeps `/v1` in its own path, because the OAuth callback is a redirect URI each provider has on file. Because `api.Spec()` (`go run ./cmd/openapi`) runs the exact same `routes.All(router, s.RouteDeps())` wiring, OpenAPI documentation and runtime routing cannot drift apart.

---

## Unified `route.<Method>` API

Every HTTP verb on `*routing.Router` takes a path and an `endpoint.Controller[*In, *Out]` (Go 1.27 parameterized methods infer `In` and `Out` automatically):

```go
route.Get(uri, controller)
route.Post(uri, controller)
route.Put(uri, controller)
route.Patch(uri, controller)
route.Delete(uri, controller)
route.Options(uri, controller)
route.Match(methods, uri, controller)
route.Any(uri, controller)
```

Every call returns `*routing.Route`, supporting `.Name(...)`, `.Middleware(...)`, and `.Without(...)` uniformly across controllers, raw HTTP handlers, and legacy Huma operations.

### Typed controllers

New endpoints implement `endpoint.Controller[*Input, *Output]` and pass straight to `route.Get`, `route.Post`, etc. with no wrapper:

```go
// internal/api/simulations/routes.go
func Register(route *routing.Router, d Deps) {
	store := route.With(humabind.Require(d.Store() != nil, controller.ErrNoSimulations))
	run := store.With(humabind.Require(d.Runner() != nil, controller.ErrCannotRunSimulations))

	store.Prefix("/simulations").Group(func(route *routing.Router) {
		route.Get("/", controller.ListSimulations{Deps: d})
		route.Post("/", controller.CreateSimulation{Deps: d})
		route.Get("/{id}", controller.GetSimulation{Deps: d})
		route.Put("/{id}", controller.UpdateSimulation{Deps: d})
		route.Delete("/{id}", controller.DeleteSimulation{Deps: d})
	})
	store.Prefix("/simulation-runs").Group(func(route *routing.Router) {
		route.Get("/", controller.ListSimulationRuns{Deps: d})
		route.Get("/{id}", controller.GetSimulationRun{Deps: d})
	})

	run.Post("/simulations/{id}/run", controller.RunSimulation{Deps: d})
	run.Post("/simulation-runs/{id}/cancel", controller.CancelSimulationRun{Deps: d})
}
```

### Raw `net/http` handlers (`routing.HTTP`)

For raw `net/http` handlers (WebSockets, streaming responses, webhooks, OAuth consent pages, peer RPCs), wrap the `http.HandlerFunc` with `routing.HTTP(...)` (or `routing.HTTPHandler(...)` for an `http.Handler`):

```go
route.Get("/sessions/{id}/events", routing.HTTP(d.WatchSession)).Name("WatchSession")
route.Get("/socket", routing.HTTP(d.OpenSocketSession)).Name("OpenSocketSession")
route.Match([]string{http.MethodGet, http.MethodPost}, "/answer/{token}", routing.HTTP(h.AnswerPhoneCall)).Name("PhoneAnswer")
```

Routes wrapped with `routing.HTTP` mount directly onto the underlying `chi.Mux` without Huma JSON decoding overhead, while inheriting group prefixes, middleware, exclusions, and route names.

### Legacy Huma operations (`routing.LegacyHumaController`)

For legacy `(huma.Operation, handler)` pairs awaiting refactoring into transport-free `endpoint.Controller` structs, wrap them with `routing.LegacyHumaController`:

```go
health := routing.LegacyHumaController(huma.Operation{
	OperationID: "getHealth",
	Summary:     "Liveness and dependency check",
	Security:    []map[string][]string{},
	Responses:   ...,
}, s.getHealth)

route.Get("/health", health)
```

The method and path declared on `route.<Method>(uri, ...)` take precedence over `op.Method` and `op.Path` so route files stay the single source of truth. The `LegacyHumaController` name is deliberate so remaining call sites are easy to grep and refactor into `endpoint.Controller` implementations.

---

## Route parameters and named routes

Capture path segments in braces (`{id}`, `{modality}`, `{token}`) or capture a trailing subtree with `/*`:

```go
route.Get("/sessions/{id}/events", routing.HTTP(d.WatchSession)).Name("WatchSession")
route.Get("/{modality}/stream", routing.HTTP(d.StreamModality)).Name("StreamModality")
route.Match([]string{http.MethodGet}, "/agents/connections/{id}/proxy/*", routing.HTTP(d.ProxyConnection)).Name("ProxyConnectionGet")
```

Chain `.Name("...")` onto any route:

- On raw HTTP routes (when `routing.WithOperationNamer` is configured), the name records `operation_type` in the request context before executing and populates `router.OperationNames()` so access logs still carry `operation_type` even when auth middleware rejects a request before the handler runs.
- On Huma routes, `.Name("...")` overrides the operation's `OperationID`.

---

## Route groups

Builder methods on `*routing.Router`—`Prefix`, `Middleware`, `Without`, `Name`, and `With`—are **immutable**: each returns a new derived `*routing.Router` without mutating the parent, so settings never leak into sibling routes.

```go
// Variable form
manage := route.Prefix("/manage")
manage.Middleware(d.RequireManage(auth.ScopeManage)).Group(...)

// Group form
route.Prefix("/data").Middleware(d.ServerOnly()).Group(func(route *routing.Router) {
	route.Get("/export", routing.HTTP(d.ExportData)).Name("ExportData")
	route.Post("/import", routing.HTTP(d.ImportData)).Name("ImportData")
	route.Get("/changes", routing.HTTP(d.ListDataChanges)).Name("ListDataChanges")
})
```

### Prefixes

`Prefix` prepends a path segment to every route in the group (both HTTP routes and Huma operations). Leading and trailing slashes are normalized so `route.Prefix("/agents/logs").Get("/", ...)` answers `/agents/logs` (no trailing slash).

### Middleware

Any type implementing `routing.Middleware` (`Handle(next http.Handler) http.Handler`) can be attached to a group or a single route. Middlewares run in the order listed—outer group middleware first, then inner group middleware, then per-route middleware.

A middleware attached to a group automatically applies to **both** raw HTTP routes and Huma operations registered on that group. If a middleware needs to inspect the matched `*huma.Operation` (for example, checking `x-client-accessible` or naming the operation), it also implements `routing.HumaMiddleware`.

### Excluding middleware

Define reusable middleware as a struct type so a subgroup or individual route can opt out with `.Without(...)`—matching by concrete type regardless of field values:

```go
admin := route.Prefix("/agents").Middleware(d.RequireApp(), d.ServerOnly())

admin.Get("/logs", routing.HTTP(d.ListAgentLogs))                                  // app + server-side
admin.Get("/socket", routing.HTTP(d.OpenSocketSession)).Without(apiauth.ServerOnly{}) // app only
```

### Versions

The version is the first path segment, and `routes.All` is the only place that sets it. To change an operation in a way that breaks its callers, write a new controller with its own `Spec.Name` (`createSessionV2`) and register it in a `/v2` group there. Repeat the middleware of the group the `/v1` operation is in, since auth belongs to the group:

```go
v2 := route.Prefix("/v2")
v2.Middleware(d.RequireApp()).Prefix("/agents").Group(func(route *routing.Router) {
	sessions.RegisterV2(route, d.Sessions)
})
```

The `/v1` operation stays as it is until its callers have moved. Webhooks and the OAuth callback never move to a new version: vendors and providers have those URLs on file.

### Route name prefixes

Use `.Name("prefix.")` on a group to prepend a prefix to every route name inside it.

---

## Dependencies and auth as middleware

Auth authenticators (`auth.Authenticator`, `auth.ManageAuthenticator`, `auth.Mode`) are built in `cmd/router/main.go` from `config.Config`, loaded into `deps.Container`, and exposed as middleware helpers on `*routes.Deps`:

| Helper on `*routes.Deps` | Concrete middleware (`internal/api/auth`) | Behavior |
| --- | --- | --- |
| `d.RequireApp()` | `apiauth.RequireApp` | Verifies caller JWT (`api_key`, `proxy`, or dev `noauth`), sets tenant context, refuses unauthenticated with `401`, and (on Huma routes) enforces `403 server_side_only` unless `x-client-accessible: true`. |
| `d.AllowAnonymous()` | `apiauth.AllowAnonymous` | Verifies credentials when present; falls back to `AuthenticateAnonymous` when absent (`POST /v1/agents/guests`). |
| `d.ServerOnly()` | `apiauth.ServerOnly` | Rejects authenticated non-server-side callers with `403 server_side_only` on raw HTTP/WebSocket routes. |
| `d.RequireManage(scopes...)` | `apiauth.RequireManage` | Verifies Management API HS256 JWT (`ROUTER_AUTH_MANAGE_KEYS`, max 15m TTL, required `actor_id`) and enforces `Scopes` (`manage` vs `activity:read`). Returns `400 not_configured` when no manage keys are set. |

Example from `internal/api/routes/manage.go`:

```go
func Manage(route *routing.Router, d *Deps) {
	manage := route.Prefix("/manage")

	manage.Middleware(d.RequireManage(auth.ScopeManage, auth.ScopeActivityRead)).Group(func(route *routing.Router) {
		if d.RegisterLegacyActivity != nil {
			d.RegisterLegacyActivity(route)
		}
	})

	manage.Middleware(d.RequireManage(auth.ScopeManage)).Group(func(route *routing.Router) {
		if d.RegisterLegacyAdmin != nil {
			d.RegisterLegacyAdmin(route)
		}
	})
}
```

Webhooks (`routes/webhooks.go`), OAuth consent (`routes/consent.go`), and internal peers (`routes/peers.go`) deliberately omit Router/Manage JWT middleware; they attach `d.RequestLog` and verify vendor signatures, capability tokens, or peer transport credentials themselves.

---

## Binding routers to servers

In `cmd/router/main.go`, `main` constructs each `*http.Server`, mounts the routes it wants onto a `*routing.Router`, and binds the router to the server with `router.Bind(srv, wrappers...)`:

```go
routeDeps := server.RouteDeps()
apiRouter := server.NewRouter()
routes.All(apiRouter, routeDeps)

httpServer := &http.Server{ReadHeaderTimeout: readHeaderTimeout, IdleTimeout: idleTimeout}
apiRouter.Bind(httpServer, server.WrapHTTP(apiRouter), wrapUnread)

if settings.Node.Listen != "" {
	peerServer = &http.Server{ReadHeaderTimeout: readHeaderTimeout, IdleTimeout: idleTimeout}
	apiRouter.Bind(peerServer, server.WrapHTTP(apiRouter), wrapUnread)
}
```

Because `routes.API` and `routes.Manage` are independent, a dedicated server (for example, an internal-only management listener) can create its own `server.NewRouter()`, mount only `routes.Public` and `routes.Manage`, and call `manageRouter.Bind(manageServer, server.WrapHTTP(manageRouter))`.

---

## Listing registered routes and OpenAPI

- Call `router.Routes()` to inspect every registered HTTP, controller, and legacy Huma route (method, full path, name, middleware stack, and whether it is Huma-backed).
- Call `router.OpenAPI()` to obtain the `*huma.OpenAPI` document for all Huma routes registered on that router.
- After adding or changing any Huma route, verify OpenAPI parity from `acceleration/`:

```bash
go run ./cmd/openapi && git diff --exit-code -- api/openapi.yaml
```

# Routes

High-level index and patterns for HTTP, WebSocket, and Huma/OpenAPI routing in `acceleration/`. Full reference: `acceleration/docs/routing.md`.

## Architecture

```text
cmd/router/main.go
  ├─ builds deps + auth from config -> server.RouteDeps() (*routes.Deps)
  ├─ creates *routing.Router        -> server.NewRouter()
  ├─ mounts route surfaces          -> routes.All (Public, Consent, Peers; API, Manage, Webhooks under /v1)
  └─ binds router to *http.Server   -> apiRouter.Bind(httpServer, server.WrapHTTP(apiRouter), ...)
```

## Packages & Route Files

| Path | Owns |
| --- | --- |
| `internal/api/routing/` | `*routing.Router`, `Route`, `Middleware`, `HumaMiddleware`, `HTTP`, `LegacyHumaController` |
| `internal/api/routes/deps.go` | `routes.Deps` (embeds `deps.Container`, auth middleware helpers, handlers), `routes.All` |
| `internal/api/routes/public.go` | `routes.Public` — `GET /health` (`d.RequestLog`, no auth) |
| `internal/api/routes/api.go` | `routes.API` — customer Router API (`d.AllowAnonymous()`, `d.RequireApp()`, `d.ServerOnly()`) |
| `internal/api/routes/manage.go` | `routes.Manage` — `/manage/*` under `/v1` (`d.RequireManage(scopes...)`) |
| `internal/api/routes/webhooks.go` | `routes.Webhooks` — `/v1/{phone,chat,agents,connectors}/*` (`d.RequestLog`, vendor-verified) |
| `internal/api/routes/consent.go` | `routes.Consent` — OAuth consent & `/.well-known/oauth-client-metadata` (`d.RequestLog`) |
| `internal/api/routes/peers.go` | `routes.Peers` — `/internal/*` (`d.RequestLog`, transport-authenticated by `node.Serve`) |
| `internal/api/<resource>/routes.go` | Per-resource controller mounting (`sessions/`, `simulations/`) |

## Unified `route.<Method>` API

All verb methods on `*routing.Router` take `(uri, controller, opts...)` and return `*routing.Route`:

- Verbs: `Get`, `Post`, `Put`, `Patch`, `Delete`, `Options`, `Match(methods, uri, c)`, `Any(uri, c)`
- Group builders (immutable — never mutate receiver): `Prefix`, `Middleware`, `Without`, `Name`, `With(validators...)`, `Group(fn)`
- Per-route chaining on `*routing.Route`: `.Name(name)`, `.Middleware(mw...)`, `.Without(mw...)`
- Server & spec API: `Bind(srv, wraps...)`, `Handler(wraps...)`, `OpenAPI()`, `Routes()`, `OperationNames()`, `Mux()`

### Three supported handler forms

| Kind | How to pass | Use for |
| --- | --- | --- |
| Typed controller | `route.Post("/", controller.CreateSession{Deps: d})` | **All new API endpoints** (`endpoint.Controller[*In, *Out]`) |
| Raw `net/http` | `route.Get("/socket", routing.HTTP(d.OpenSocketSession)).Name("OpenSocketSession")` | WebSockets, streaming HTTP, webhooks, consent, peer RPCs (`HTTPHandler` for `http.Handler`) |
| Legacy Huma | `route.Get("/health", routing.LegacyHumaController(op, s.getHealth))` | Existing `(huma.Operation, fn)` awaiting controller refactor (do not add new ones) |

## Examples

### Resource `routes.go` (preferred pattern)

```go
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

	run.Post("/simulations/{id}/run", controller.RunSimulation{Deps: d})
}
```

### Route surface (`internal/api/routes/api.go`)

```go
func API(route *routing.Router, d *Deps) {
	route.Middleware(d.AllowAnonymous()).Group(func(route *routing.Router) {
		route.Post("/agents/guests", d.CreateGuest)
	})

	route.Middleware(d.RequireApp()).Group(func(route *routing.Router) {
		route.Prefix("/agents").Group(func(route *routing.Router) {
			route.Get("/socket", routing.HTTP(d.OpenSocketSession)).Name("OpenSocketSession")
			sessions.Register(route, d.Sessions)
		})

		route.Middleware(d.ServerOnly()).Group(func(route *routing.Router) {
			route.Get("/data/export", routing.HTTP(d.ExportData)).Name("ExportData")
		})
	})
}
```

### Binding to servers (`cmd/router/main.go`)

```go
routeDeps := server.RouteDeps()
apiRouter := server.NewRouter()
routes.All(apiRouter, routeDeps)

httpServer := &http.Server{ReadHeaderTimeout: readHeaderTimeout, IdleTimeout: idleTimeout}
apiRouter.Bind(httpServer, server.WrapHTTP(apiRouter), wrapUnread)
```

## Rules

- Keep route files declarative (prefixes, groups, middleware, handlers). No business logic.
- Never write the version in a route path: `routes.All` puts API, Manage and Webhooks under `/v1`. A breaking change is a new controller in a `/v2` group there (`acceleration/docs/routing.md`, «Versions»).
- Always `.Name("...")` raw `routing.HTTP` routes so access logs record `operation_type`.
- Never mutate `huma.Operation` in-place inside a modifier; Huma calls modifiers twice per op.
- After adding or changing any Huma route, regenerate and verify OpenAPI parity from `acceleration/`:
  `go run ./cmd/openapi && git diff --exit-code -- api/openapi.yaml`

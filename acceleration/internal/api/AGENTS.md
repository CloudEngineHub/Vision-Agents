# internal/api

New HTTP operations are controllers grouped by resource. The operations still in `package api` are
mounted with `route.<Method>` and `routing.LegacyHumaController`; do not add new ones that way.

```text
<resource>/
├── deps.go                   feature Deps embedding deps.Container + feature services (when needed)
├── routes.go                 paths, verbs and dependency wiring
├── controller/<operation>.go Spec and Handle for one operation
└── payload/<resource>.go     wire request and response types
```

`sessions/` is the reference. Shared controller infrastructure has one home:

- `endpoint/`: the transport-free `Controller`, `Spec` and `Access` types.
- `humabind/`: turns a controller into a Huma operation and runs the validators.
- `routing/`: composable `*routing.Router` with immutable `Prefix`, `Middleware`, `Without`, `Name`, `With`, and `Group` (see `docs/routing.md`).
- `routes/`: one route file per routing surface (`public.go`, `api.go`, `manage.go`, `webhooks.go`, `consent.go`, `peers.go`).
- `auth/`: `routing.Middleware` implementations (`RequireApp`, `AllowAnonymous`, `ServerOnly`, `RequireManage`).
- `deps/`: `Container`, which holds what one process runs on and implements the `Deps` a resource's controllers read.
- `schema/`: wire types used by more than one resource, and helpers for their optional fields (`ptr.go`).
- `reqctx/`: who a request is from, read from its context.
- `apierr/`: the `APIError` type, its constructors, and shared codes and `ErrX` values.
- `refusal/`: turns an error returned by a session, a turn or routing into the answer the caller reads.
- `callapp/`: which Stream app a call is in, and whether a session acting in an app may name that call.
- `userteams/`: reads an end user's teams from Stream, and says which agent configs those teams let them open.
- `agentconfig/`: finds the agent config a request names, and reads config fields from a request.
- `validation/`: transport-free rules for values that more than one request names, such as a user id Stream keeps for itself (`!anon`).
- `validation/field/`: the transport-free field refusals a request type's `Validate` method returns.
- `actingfor/`: refuses a backend that acts for a user id Stream keeps for itself.
- `returnurl/`: checks the `return_url` a consent or a session goes back to, and matches a device's `return_url` against the `allowed_return_urls` of the app policy.
- `serverside/`: refuses the fields only a backend may send (`serverside:"true"`) when a device sends them.
- `jsonkeys/`: finds two keys of a JSON body that fill one struct field, such as `name` and `NAME`.
- `valuerule/`: the router's own value rules for a request body field (`validate:"notblank"`), added to the schema Huma checks.

## Controllers

The contract is:

```go
type Controller[Input, Output any] interface {
	Spec() Spec
	Handle(ctx context.Context, in Input) (Output, error)
}
```

`Input` and `Output` are the exact types passed to the handler, including pointers. `Spec`
describes the operation and is read while routes and OpenAPI are built; it must not perform
work or need runtime dependencies. `Handle` runs per request after decoding, schema validation,
resolvers and validators. Returning an error lets the common API error handling choose
the HTTP response.

- One operation is a struct implementing
  `endpoint.Controller[*payload.<Operation>Input, *payload.<Operation>Output]`.
  Keep the compile-time interface assertion beside the struct.
- `Spec` is plain data and needs no runtime dependencies. It is the single declaration of
  the operation id, documentation, success status (`0` is 200), access and documented errors.
  `Spec.Events` is declared but nothing reads it yet.
  Write its summary and description as "Descriptions" in `.claude/skills/go/api.md` tells.
- `Spec.Name` is the operationId: camelCase verb and noun (`createSession`). The SDKs and the
  CLI key on it; the access log uses the PascalCased form (`CreateSession`). Never rename it.
- Access is server-side by default; set `endpoint.AccessClientAccessible` explicitly when an
  end user's device may call the operation.
- What `Spec` cannot say (security, a staff-only or customer-less operation) goes in a
  `humabind.Option`, which edits the `huma.Operation` after `Spec` is applied.
  `humabind.ErrorResponse` describes a failure in the shared error shape.
- `Handle` orchestrates the operation in domain language. It does not register routes, build
  Huma operations or depend on `api.Server`.
- Huma reads the body from `Input.Body` and writes `Output.Body`. Path, query and header
  fields live beside `Body` on the input.
- `routes.go` contains no behavior. Register each controller directly on `*routing.Router` with
  `route.Get`, `Post`, `Put`, `Patch` or `Delete` (using `Prefix`, `Group`, and `With`). Raw
  `net/http` handlers use `routing.HTTP(fn)` and legacy Huma `(operation, handler)` pairs use
  `routing.LegacyHumaController(op, fn)`.

`sessions/controller/create_session.go` is the reference implementation; read it rather than
copying a summary. Its shape:

```go
type CreateSession struct {
	Deps Deps
}

var _ endpoint.Controller[*payload.CreateSessionInput, *payload.CreateSessionOutput] = CreateSession{}
```

```go
// sessions/deps.go
type Deps struct {
	deps.Container
	audioFloor *audiofloor.Client
}

func NewDeps(container deps.Container, audioFloor *audiofloor.Client) Deps {
	return Deps{Container: container, audioFloor: audioFloor}
}

func (d Deps) AudioFloor() *audiofloor.Client { return d.audioFloor }

var _ controller.Deps = Deps{}

// sessions/routes.go
func Register(route *routing.Router, d Deps) {
	sessions := route.Prefix("/sessions").With(humabind.Require(d.Sessions() != nil, apierr.ErrNoSessions))
	sessions.Post("/", controller.CreateSession{Deps: d})
}
```

`*routing.Router` is immutable: `Prefix`, `Middleware`, `Without`, `Name`, and `With` return a derived
copy without mutating the parent router. `humabind.Require` refuses every request with the error it is
given when its condition is false. Sessions passes `apierr.ErrNoSessions` on `sessions`, so guarded
controllers read `Sessions()` without a nil check while leaving the unguarded `route` available for
routes that tolerate a missing layer (such as `querySessions`). When operations in one resource need
different layers, derive a named router per route group with `route.With` rather than shadowing `route`
or guarding the whole resource with every layer.

A new resource's `Register` is mounted in the appropriate route file under `internal/api/routes/` (for
customer endpoints, `routes/api.go`; for management endpoints, `routes/manage.go`), wired from
`Server.RouteDeps()` in `openapi.go` and bound to `*http.Server` instances in `cmd/router/main.go`.
See `acceleration/docs/routing.md`.

## Errors

Return an `apierr.APIError`, so the failure is sent as the `{"error": ...}` envelope with its own
status and code. Any other error is a 500. A controller imports `internal/api/apierr` for the type,
the constructors (`apierr.InvalidRequest`, `apierr.NotFound`) and the shared values
(`apierr.ErrUnknownSession`). Some `errX` values are still unexported in `internal/api`, so a controller
cannot import them. Move the one you need to `apierr`, or to the package that owns the refusal.
Never return `errors.New` for a client error, and never import `internal/api`.

Write the message and select the code as "Messages for a caller" in `.claude/skills/go/errors.md`
tells. An existing error keeps its code and status unless the task says to change them. One code
has one status. A resource in the path that does not exist is a 404 `not_found`. A 404 has no other code.
A feature that the deployment does not have is a 400 `not_configured`, and it sets the feature
(`apierr.NotConfigured("telephony", message)`). A wrong state is a 409:
`conflict`, or a code of its own when the caller must act first. A refusal about one field sets
`exception_fields` with `WithExceptionFields`. The context of one code is a field of
`context` in `ErrorDetail` (`limit`, `feature`, `uses`). The description of the field states the code.
`exception_fields` copies Stream Chat. Do not change the envelope to the shape of the Chat error.
Declare a new code in `internal/errcode`, and give it a short alias name in `apierror.go`.
`TestA404HasOnlyTheCodeNotFound`, `TestACodeHasOneType` and `TestACodeIsDeclaredInErrcode` in `apierr` check these rules.
An ID in the request body that refers to nothing is a 400 `validation_failed`.

## Dependencies and package direction

- Construct dependencies at registration and pass them into the controller. `Server.deps`
  (`openapi.go`) builds `deps.Container` via `deps.New(deps.Options{...})` from the core process-wide layers (the
  session manager, the store, the Stream clients, the user-teams resolver, the logger), and `Server.newAPI` passes it
  to each resource's `Register`. `Container`'s fields are unexported so callers always go through its getters and
  facades.
- Keep `deps.Container` limited to core process-wide components (`TestContainerImportsOnlyCorePackages`
  enforces its import allowlist). A resource that needs only core layers takes `deps.Container` directly.
  A resource that also needs feature- or resource-specific services (such as audio floor, DLC, voices,
  knowledge, campaigns, simulations, connectors, phone, or channels) defines a concrete `<feature>.Deps`
  struct in `<feature>/deps.go` embedding `deps.Container` with getters for those services, and takes
  that struct in `Register` (as `sessions/deps.go` and `sessions/routes.go` do).
- `Deps` in the controller package (`sessions/controller/deps.go`) is the narrow interface that declares
  the controller's contract and serves as the entry point for what its operations may use. Logic of one
  operation stays beside its controller, as an unexported method of it.
- Keep `var _ controller.Deps = Deps{}` (or `deps.Container{}` for core-only resources) in `<feature>/deps.go`
  or `<feature>/routes.go` so a missing method fails the build.
- Where a feature service is built depends on its lifecycle: a service that is stateful, shared with
  workers (`cmd/router/async_worker.go`), has `Close()`/background work, or takes external keys/config
  is built in `cmd/router/main.go` and passed into `<feature>.Deps`; a pure stateless facade over
  `deps.Container` with no other consumers may be built inside `<feature>/routes.go`.
- `Logger()` returns `slog.Default()` when no logger was wired, the same fallback `NewServer` uses.
  `openapi.yaml` is rendered from an empty `Server`, so building a `Container` never requires one.
- Deployment layers (`Sessions`, `Store`, `Stream`, `AudioFloor`) return nil on a deployment without
  them, since optionality is per-operation rather than per-layer. Operations that require a layer guard
  their route in `routes.go` with `humabind.Require` (and pin the refusal with a test on a deployment
  lacking the layer); operations that tolerate a missing layer handle nil.
- A resource controller must not import its parent `internal/api` package. Session-only logic
  belongs in `sessions/controller`; behavior shared across resources belongs in the domain or
  a focused leaf package under `internal/api`.
- Keep one implementation of a behavior. While legacy handlers remain in `package api`, they
  may delegate to the new owner; never copy the implementation into both packages.
- Payload packages contain transport shapes and their schema validation. They do not import
  controllers or the parent `api` package.
- A controller gets background work through a `tasks.Manager` (`internal/tasks`) in its `Deps`,
  never the task dispatcher. It publishes a task itself only when publishing is all the step
  does. When the task sits inside business logic (a condition, an error path, a transaction,
  undoing a write when the publish fails), the domain service holds the `tasks.Manager` and
  publishes it itself (`simulation.Runner` holds `Tasks` and publishes in `Start`). The task,
  its handler and `Register` live in `<domain>/tasks/` (named `package <domain>tasks`, e.g.
  `package simtasks`); the handler's dependencies are its `Deps`, never the controller's (see
  `.claude/skills/go/async.md`, «Task Dependencies»).

## Validation

Validate input in a fixed order before `Handle`, with no check repeated in a later layer:

1. **Struct tags** (`minLength`, `minimum`, `enum`, `pattern`, `maxItems`, ...): Huma validates
   the decoded body against the OpenAPI schema (`400 validation_failed`). A rule on one value that
   Huma has no tag for is a `validate:"..."` tag (`valuerule/`, today only `notblank`), which
   `valuerule.ApplyToOperation` adds to the body's schema, so Huma checks it in the same answer.
   A body with two keys that fill one struct field, such as `name` and `NAME`, is refused next with the same answer
   (`jsonFormat` in `openapi.go`), since encoding/json would fill the field from the key the schema did not check.
2. **`validateServerSideFields`** (`serverside:"true"`): refuses fields only a backend may send
   when a device sends them (`403 server_side_only`).
3. **`validateInput`**: runs `Validate(ctx context.Context) error` for rules a tag cannot express,
   returning `field.Errors` (`400 validation_failed`) or an `apierr.APIError` when the refusal needs
   its own status or code (such as `400 invalid_timezone`). It runs the method of the `Body` type
   first and writes `body.` before its field names. Only when the body had no errors does it run
   the method of the input struct, whose field names are written in full (`query.limit`).
4. **Route validators** (`route.With(humabind.Require(...))`): deployment-layer availability checks.

A field only a backend may send is tagged `serverside:"true"`; never write a per-caller check for
it. New controllers implement `Validate` with no `huma/v2` dependency. Put it on the body type
(`CreateSessionRequest` in `sessions/payload/session.go`, `SimulationRequest` in
`simulations/payload/simulation.go`) and write its field names without `body.`. Put it on the
input struct only for a rule that needs a path or query parameter too, and do not forward to
the body from there, since `validateInput` has run the body already.

`TestRequestStructsFollowTheValidationRules` walks every subpackage, payloads included, and
`TestRequestsFollowTheValidationRules` checks every operation `newAPI` mounts. Neither needs
extending for a new controller.

## Testing

Never stub the `Deps` interface or a layer to unit-test `Handle`. Test a controller's behavior over HTTP through
`RouterSuite` (`//go:build integration`, real Postgres and Redis), as `session_create_test.go`
does; unit tests are for pure helpers, as in `session_create_unit_test.go`.

The HTTP test lives in `internal/api` as `<resource>_<operation>_test.go`
(`session_create_test.go` tests `sessions/controller/create_session.go`): `RouterSuite` is
declared in `package api` (`router_suite_test.go`) and cannot be embedded from a subpackage.

A unit test in the controller package may call `Handle`, or an unexported method of the controller,
with a `deps.Container` (or a small carrier struct embedding `deps.Container` for feature-specific
layers) that holds only the layers the path needs, to pin a refusal. A stub of the `Deps` interface,
or a fake or stub of a layer, is never allowed. `sessions/controller/create_session_test.go` does this.

See the `go-testing` skill.

After changing an operation, regenerate `api/openapi.yaml` and the generated clients as
described in the repository root `AGENTS.md`.

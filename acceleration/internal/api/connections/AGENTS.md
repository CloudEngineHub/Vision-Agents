# internal/api/connections

The connection operations that are controllers, and what every connection operation shares:
the `Connection` wire type (`payload/`), who may reach a connection (`controller.ReachableConnection`)
and how a connection is shown (`controller.ReadConnection`, `controller.RenderConnection`).

Most connection operations are still in `package api`. They call this package and keep type
aliases for the wire types, so `openapi.yaml` names the same schemas. A new connection operation
is a controller here, with its HTTP test in `internal/api` on `ConnectionToolsSuite`.

Run the unit tests with `go test ./internal/api/connections/...` from `acceleration/`.

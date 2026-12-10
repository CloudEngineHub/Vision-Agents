# internal/connectors/internaltest

An internal connector for tests: `internal_data.yaml`, a manifest with `internal: true` that no router build ships. It is `internal` and `sensitive`, uses `oauth2_code` with an `id_token` `sub` as its `identity`, and has a read-only MCP source. Its hosts are under `example.com` and nothing calls them. `owner_email` and `revoke_on_delete` are tested on custom connectors in `internal/api`. A rotating refresh is tested in `internal/connectors/schemes/oauth2code/credential_test.go`, and the per-user rate limit key in `internal/connectors/core/limiter_test.go`.

## Use

Seed it beside the built-ins, and use an app whose settings say `internal_connectors`, since no other app sees it:

```go
s.Require().NoError(s.store.ConnectorDefinitions.Seed(ctx, providers.FS))
s.Require().NoError(s.store.ConnectorDefinitions.Seed(ctx, internaltest.FS))
```

A unit test reads it with `fs.ReadFile(internaltest.FS, internaltest.ID+".yaml")`.

## Rules

- **Test code only.** Import it only from `_test.go` files. The router seeds `providers.FS` alone (`cmd/router/main.go`, `openStore`).
- **One internal connector, here.** A test that needs an internal or sensitive built-in reads this one; do not add another to a test file or to `providers/`.
- **A change is a new `revision`**, as for a built-in (`internal/connectors/providers/AGENTS.md`): suites in one test database seed it, and the seeder refuses a changed manifest at a stored revision.

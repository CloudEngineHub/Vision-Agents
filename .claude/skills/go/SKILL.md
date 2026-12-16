---
name: go
description: How Go is written in this repo - errors, state, logging, goroutines, request input, spans, context, comments. Read before you write or change Go code. For a change to an error or its text, also read errors.md beside this file.
---

# Go

These rules are the choices this repo makes. General Go style is not repeated here.

Before any change to Go code or Go tests, read the file for what you change, by its full path:

- An error, or the text of one (an `APIError`, a socket error frame, a tool result that a model
  reads, an error stored for a later read): `.claude/skills/go/errors.md`.
- A table, a column, a query, a model, a repository or a Redis key: `.claude/skills/go/store.md`.
- A log line, or a value that you log: `.claude/skills/go/logging.md`.
- A goroutine or background work: `.claude/skills/go/async.md`.
- Routes, route groups, controllers, or server binding: `.claude/skills/go/routes.md`.
- Authentication, authorization middleware, scopes, or caller identity: `.claude/skills/go/auth.md`.
- What an HTTP request accepts (a request field, a struct tag, a `Validate` rule), or a
  description of the API (a `doc:` tag, the summary of an operation): `.claude/skills/go/api.md`.
- A test: `.claude/skills/go-testing/SKILL.md`, and also the file above for what the test checks.

## Rules

- Check the `go` directive of the nearest `go.mod` before you use a newer feature. The modules pin different versions: `acceleration` is on 1.27, `tui` on 1.26.
- Errors: read `errors.md` beside this file before you make, wrap, log or answer one. In short: `stack.Wrap` once where it enters, handle it once, and never send its text to a caller.
- Log with `log/slog`. Put the data in key-value fields, not in the message: `logger.Warn("could not store an MCP event subscription", "subscription", sub.ID, "error", err)`.
- An HTTP handler returns its error and does not log it. `withRequestLog` (`internal/api/server.go`) logs the error with its stack, and a 5xx at error level (see `errors.md` and "HTTP API" in AGENTS.md).
- Name a span in lowercase dotted words, the area then the step: `appconfig.read`, `quota.allow`, `turn.llm`.
- Pass `ctx context.Context` as the first parameter. A service may hold a lifetime context made in `New`, with its cancel function, as `channels.Service` does.
- Pass the caller's context on; never start from `context.Background()` where one is reachable. A new root drops the trace span and the attribution, so the work shows up in no trace and bills no one. Work that outlives the caller (a goroutine, a deferred cleanup) takes `context.WithoutCancel(ctx)` and its own timeout. An object that outlives the request that made it keeps `context.WithoutCancel(ctx)` in a `ctx` field, as `agent.Agent` and `session.Session` do; never the request's context itself, which is cancelled. `Background` is right only at a root: `main`, a lifetime context in `New` or `Start`, a queue worker. Tests use `t.Context()`; a `Cleanup` runs after it is cancelled, so it uses `context.WithoutCancel(t.Context())`.
- Start no goroutine in `init()` or in a constructor. Start it in `Start(ctx)` or `Run(ctx)`, as `chatlog.Log.Start` does.
- In the code of a call (the agent, the floor control, the harness, the speech and model providers and their routers, the campaign runner), start a goroutine with `goroutine.Go(ctx, fn)` (`internal/goroutine`), not with `go`. Give it the context of the call. Then a panic in the goroutine stops only that call, not the router and all its calls. `TestEveryGoroutineOfACallStartsThroughGo` (`internal/goroutine/guard_test.go`) fails on a `go` statement in these packages.
- Only the goroutine that owns a channel closes it, and it closes it once. A goroutine that can still send after the owner stops does not send on that channel: it selects on the owner's done channel or `ctx.Done()`. A send on a closed channel and a second close both panic. The backend tests run with `-race`, which finds the races that lead to these panics.
- Return a nil slice for "none". A JSON response is the exception: it sends `[]`, not `null`.
- Query Postgres through bun's builders (`NewSelect`, `NewInsert ... On("CONFLICT ...")`, `NewUpdate`, `NewDelete`) on a model, not `NewRaw` or `ExecContext` with a SQL string. A table without a model gets a small unexported one. An insert lists `.Column(...)` so database defaults still apply. Keep SQL raw only where the builder cannot write it or would change what it does: advisory locks, `SET LOCAL`, DDL and catalog reads, `INSERT ... SELECT`, `WITH RECURSIVE`, window and `GROUPING SETS` queries, a statement whose SQL text a test matches, and jsonb that must refuse `\u0000` (bun stores it as text).
- Defensive code (a retry, a fallback, a second check) gets a comment that names the concrete threat: concurrent writers, a network failure the caller retries, malformed input. If you cannot name one, do not add it (see "Code style" in AGENTS.md).

## Goroutines and async work

- Do not start a fire-and-forget goroutine for work that an HTTP request, webhook or session callback triggers: the work is lost when the pod stops.
- `async.md` says what to use instead, how to add a background task and how to test it.

## Tests

Full rules live in `.claude/skills/go-testing/SKILL.md` (`store.md`, `controllers.md`). Key pointers when adding a new test:

- Store-backed integration tests: embed `storetest.SeededSuite` (preloaded immutable baseline `Org`/`App`/`Agent`/`User` guarded by Postgres triggers), `storetest.Suite` (empty dirty-tracked DB), or `storetest.ShardedSuite`, and run via `storetest.RunParallel` (`internal/store/storetest`).
- HTTP integration tests in `internal/api`: embed `RouterSuite` and launch with `runSuite`.
- Parallel safety (enforced by `internal/testenv/conventions_test.go`): stay on Redis DB `0` with `store.Redis.KeyPrefix` + prefix-scoped `UNLINK` (never `FLUSHDB`/`FLUSHALL`, bare `KEYS *`, or non-zero Redis DBs), keep `MaxIdleConns >= MaxOpenConns`, and never mutate `slog.SetDefault` or read `runtime.NumGoroutine` in parallel test files.

## Comments

- A comment says why, once, in one full sentence: subject first, then verb, the reason joined with "since", "so" or "because". Do not narrate what the code does.
- Short does not mean compressed. Do not open with a participle ("Omitted, ...") or end with a clause that turns the sentence around ("which its minimum refuses"). Write `// A cap that was never set stays out of the response, since a 0 there is below the field's minimum and a client that sends the config back would get a 400.`, not `// A cap never set is left out rather than rendered as 0, which its minimum refuses.`
- Write no new ticket, PR or plan reference in a comment: it belongs in the commit and the PR. Leave the ones already there.
- A link to a public, stable source (an RFC, an engine's documented limits) is fine. The comment still states the fact.

## Other skills

- Validating what an HTTP request sends (struct tags, `validate`, `serverside`, `Validate`): "HTTP API" in `AGENTS.md` and `acceleration/internal/api/validate.go`.
- Tests: the `go-testing` skill (`.claude/skills/go-testing/SKILL.md`).
- Timeouts on outbound calls and streams: the `security` skill (`.claude/skills/security/go.md`, "Abuse limits").
- N+1 queries and batch sizes: the `loop_performance_bench` skill (`.claude/skills/loop_performance_bench/SKILL.md`).


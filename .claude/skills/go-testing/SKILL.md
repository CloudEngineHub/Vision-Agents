---
name: go-testing
description: How Go tests are written in acceleration/. Read before adding a test or a test suite.
---

# Go testing

## Rules

- Group tests in a testify suite (`suite.Suite`). Shared setup lives in the suite, in one place.
- Never mock. A provider is a stub registered in its router's registry, or the real one behind an integration build tag; everything else is real.
- Test behaviour through the outside. Assert on outputs and state, never on which method was called.
- Name a test as the sentence it proves: `TestAnIdAnotherSessionHasIsRefused`.
- Avoid table tests, common as they are in Go. Write one test per behaviour, each named for what it proves, and put what they share in the suite or a helper.
- Anything that needs Postgres, Redis or a provider's API starts with `//go:build integration` and skips, rather than fails, when what it needs is not configured.
- Outside a suite, check with `require`, never `testify/assert`: a failed check stops the test there.
- A unit test that waits on a real timer runs in a `testing/synctest` bubble, where the timer fires at once (`AgentSuite.onFakeClock` in `internal/agent`). Make the goroutines and channels the test waits on inside the bubble: a goroutine that waits on something from outside stops the fake clock. A test that waits on network I/O stays on the real clock, with or without a build tag (an integration test, or a unit test on a local socket): a wait on network I/O stops the fake clock. A test that needs real time between two events also stays on the real clock: on the fake clock, work that does not wait takes no time.
- Every skip says what keeps the test from running: the env var or tool that is missing, or what the provider cannot do. A skip with no such reason ("pending fixture") is a test to fix or delete.

## Which kind of test

Read the file for what you are testing:

- [controllers.md](controllers.md): HTTP operations in `internal/api`, run against the whole router with `RouterSuite`. Who may call an endpoint, whose a resource is, fixtures, parallel suites.
- [store.md](store.md): the models and queries in `internal/store`, run against Postgres with `StoreSuite`, or any store-backed suite in other packages using `storetest.Suite`, `storetest.SeededSuite`, and `storetest.ShardedSuite`.
- [ai-routing.md](ai-routing.md): STT, TTS, STS, LLM, search and the other AI providers and their routers. One shared suite per kind of AI that every provider embeds.

## Parallel safety & guardrails

Integration packages run in parallel (`go test -tags integration -p 4 -parallel 12 ./...`) against one shared Postgres server and one shared Redis server. Every new test suite must follow these rules (enforced automatically by `internal/testenv/conventions_test.go`):

- **Database isolation**: never share a mutable database across suites or packages. Embed `storetest.Suite`, `storetest.SeededSuite`, or `storetest.ShardedSuite` (or clone a template via `storetest.*Database`) so each suite/worker gets its own cloned `_test` database (~15ms) with dirty-table cleanup instead of truncating all ~120 tables.
- **Immutable seed data**: when tests need baseline organizations, apps, agent configs, or users, embed `storetest.SeededSuite` instead of inserting the same records in every test. Seed rows are inserted once into the template DB and locked with Postgres `BEFORE UPDATE/DELETE/TRUNCATE` triggers; read-only tests dirty zero tables, and child rows are cleaned between tests while seed rows remain intact.
- **Redis DB 0 + key prefixes**: stay on Redis database `0` everywhere. Never select a non-zero Redis DB (`SelectDB`, `asynq.RedisClientOpt.DB`), never call `FLUSHDB`/`FLUSHALL`, and never scan with bare `KEYS *`. Isolate keys with `store.Redis.KeyPrefix` (and unique Asynq queue names per suite/process) and clean only your own prefix with `UNLINK`.
- **Connection pool caps**: cap test Postgres pools (`MaxOpenConns: 5`, `MaxLockConns: 4` — handled automatically by `storetest.Suite`) and never set `SetMaxIdleConns(M)` lower than `SetMaxOpenConns(N)`, which causes TCP `TIME_WAIT` / `EOF` churn under parallel bursts.
- **No process-global mutations in parallel tests**: never call `slog.SetDefault` or assert on `runtime.NumGoroutine` in a file that runs tests in parallel; pass an explicit `*slog.Logger` to the component under test instead.
- **No global caches mutated per test**: keep batchers, retry trackers, and loggers per-instance (never package globals), and share read-only compilation caches (e.g. `wazero.NewCompilationCache`) across parallel tests.

## Before you push

Checks a reviewer runs and an author often skips:

- Mutate every rule you added, at every call site, in a scratch copy: delete the clause, make the condition `true`, empty a migration's Down. A mutant no test fails is a missing test.
- Run the touched suites on the merge with current `origin/main`. CI's green is from the `main` it ran on.
- An entry added to a shared list (`dataTables`, `importedModels`, `usageIndexes`) changes every reader of that list: read each one.
- Round-trip an id that moves, is derived or is replayed: A to B to A, and a second run, each end as one row.
- A shipped migration never runs again: change it in a new one.
- A new migration is expand-only: it drops or renames nothing the release before still reads or writes.
- A migration's lock timeout is in the `go` skill's `store.md` ("Which database"). Its version slot is in the `parallel-agents` skill ("Migration versions").
- Work moved onto `context.WithoutCancel` takes its follow-on calls (billing, the cache drop) with it.
- A fix covers every path to the same data: each writer, and each copy of it (a cache, `data_changes`).

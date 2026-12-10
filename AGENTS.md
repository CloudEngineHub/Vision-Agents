# AGENTS.md

When running an agent using @acceleration/ or an example using @acceleration/ refer to the skill acceleration/development_skills/dashboard_skill.md to setup the dashboard and launch the example. Make sure you restart any routers or binaries to avoid running old builds.

Work happens on the `main` branch here, and the agents docs live in getstream.io's `content/docs` (see the `docs` skill).

## What is here

| Path              | What it is                                                              |
| ----------------- | ----------------------------------------------------------------------- |
| `acceleration/`   | Go model router: STT, TTS, LLM and search behind one API, plus the agent that joins a call. `cmd/router` serves it |
| `sdks/python/`    | The Python SDK: `Agent`, `Runner`, the plugin contracts                  |
| `sdks/js/`        | The JavaScript SDK, one package for Node and the browser: every endpoint typed from the spec, sessions, tools, agent dispatch |
| `sdks/react/`     | `@stream-io/stream-agents-react`: the React views of a conversation (`AgentSessionView`, `MessageComposer`, the voice views in `./voice`), on the core's `AgentSessionState`, as Swift's `StreamAgentsUI`/`StreamAgentsVoice`. What it shares with React Native is the core's `./react` and `./react/a2ui` |
| `sdks/react-native/` | `@stream-io/stream-agents-react-native`: the React Native views of a conversation (`AgentSessionView`, `MessageComposer`, `VoiceView` (a voice call over Stream Video) and `VoiceGlow`/`VoiceWave` in `./voice`, A2UI in `./a2ui`), on the core's `AgentSessionState`, with its native modules (dictation, sign-in, install id) and an Expo config plugin. What it shares with the web views is the core's `./react` and `./react/a2ui` |
| `plugins/`        | 44 Python packages, one per provider. `plugins/stream` is the client for `acceleration/` |
| `sdks/swift/`     | One iOS package: `StreamAgentsCore` (`core`: state and API, the chat channel, `AIAppearance`), `StreamAgentsVoice` (`voice`: voice over Stream Video and the voice views, the only one that depends on it) and `StreamAgentsUI` (`ui`: the views, Stream Chat's AI components on the SDK's own types, without Stream Video), with `StreamAgentsOpenUI` and `StreamAgentsA2UI` for generated UI |
| `examples/voice_agents/` | Runnable agents. `simple_voice_ai` is the smallest one                  |
| `tui/`            | Go terminal UI for a conversation with an agent: the terminal counterpart of the Volt dashboard (`GetStream/volt-dashboard`) |
| `sdks/kotlin/` | Client-side SDK for Android: one module, `core`; its views are Stream Chat's AI components |
| `sdks/dart/` | Client-side SDK for Flutter: one package, `stream_agents`, with core, chat and rtc kept apart inside it; its views are Stream Chat's AI components (`stream_chat_flutter_ai`) |
| `sdks/dotnet/`, `sdks/ruby/`, `sdks/rust/`, `sdks/php/` | Server-side SDKs: agents, dispatch, folder sync and the router. Built and tested in Docker; each has an `sdk-<lang>` skill |
| `sdks/go/` | The Go SDK, released from `main` as `sdks/go/vX.Y.Z`. `go.work` ties the Go modules together. See the `sdk-go` skill |
| `performance_benchmark/` | Load benchmark: ramps real WebRTC callers against the router's mock models until it breaks |

## Go

For any change to Go code or Go tests in this repository, use the `go` skill
(`.claude/skills/go/SKILL.md`) first. Also read the file for what you change, by its full path:

- An error, or the text of one (an `APIError`, a socket error frame, a tool result that a model
  reads, an error stored for a later read): `.claude/skills/go/errors.md`.
- A table, a column, a query, a model, a repository or a Redis key: `.claude/skills/go/store.md`.
- A log line, or a value that you log: `.claude/skills/go/logging.md`.
- A goroutine or background work: `.claude/skills/go/async.md`.
- What an HTTP request accepts (a request field, a struct tag, a `Validate` rule), or a
  description of the API (a `doc:` tag, the summary of an operation): `.claude/skills/go/api.md`.
- A test: `.claude/skills/go-testing/SKILL.md`, and also the file above for what the test checks.

## SDK changes

When you need to make an SDK change start by only changing Go
Leave a note that the other SDKs also need to update, as a new file in `.claude/skills/sdk/notes/`
(see «SDK updates» in the sdk skill). Never add it to the end of the skill itself.
We run this periodically, you don't need to change all SDKs at once.
Go goes first, and later on we update the others.
Generated code that CI checks is the exception. Regenerate it for every SDK in the same PR, with the commands in «Regenerate the HTTP layer» in `acceleration/README.md`. The note is for hand-written code only.

To publish every SDK at once, or one of them, read the `release-sdks` skill
(`.claude/skills/release-sdks/SKILL.md`). A release of the whole repo publishes them all.

## Local dev

Everything reads the repo-root `.env` for provider credentials.

Run the router in Docker, with the Volt dashboard's override (see the `dashboard` skill):

```bash
docker compose -f compose.yaml -f ../volt-dashboard/docs/local-agents/compose.volt.yaml up -d --build router
```

That serves the router on `:8080`, with Postgres 19 on `:55432` and Redis on `:56379`, its data
in the `vision-agents_pgdata19` volume. Rerun it after router changes so you never test an old
build. Those two ports are also what the standalone `va-pg` and `va-redis` containers use, so
stop those first if they are running.

Never rename the default project: the data lives in `vision-agents_pgdata19`. For a second,
isolated stack (its own containers, volume and `<name>-router` image), use
`docker compose -p <name>` with `ROUTER_PUBLISH_PORT`, `USAGE_PUBLISH_PORT`,
`POSTGRES_PUBLISH_PORT` and `REDIS_PUBLISH_PORT` set in the shell; see DEVELOPMENT.md.

Postgres 16 data in the old `vision-agents_pgdata` volume is not read by the 19 image. To keep
it, dump it with a 16 server and restore it into the new one before starting the router:

```bash
docker run -d --name va-pg16 -e POSTGRES_PASSWORD=postgres -v vision-agents_pgdata:/var/lib/postgresql/data postgres:16-alpine
docker exec va-pg16 pg_dumpall -U postgres > /tmp/pg16.sql && docker rm -f va-pg16
docker compose up -d postgres
docker compose exec -T postgres psql -U postgres -f - < /tmp/pg16.sql
```

`.env` must set `ROUTER_DEV_KEK` (`openssl rand -hex 32`; single-quote a value with a `$`, which compose expands) and
`ROUTER_PUBLIC_URL=http://localhost:8080`. Without the KEK no connector client secret can be
saved, and changing it leaves the stored ones unreadable. The router refuses the old
`ROUTER_AUTH_KEK`: rename it to `ROUTER_DEV_KEK` and keep its value.

In the default `api_key` auth mode, or with connectors on, the router refuses to start without
the KEK. compose runs it with `ROUTER_LIMITS_MODE=off` unless `.env` sets
it, since a local organization has no credit; set `enforce` there to work on limits.

Logs: `docker compose logs -f router`.

An agent, once the router is up:

```bash
cd examples/voice_agents/simple_voice_ai
uv sync && uv run simple_voice_ai.py
```

It stores the agent's directory on the router, then opens a demo call in the browser; talk into it.

The client generators (`plugins/stream/generate.py`, `sdks/swift/generate.py`) are standalone uv scripts with inline metadata: `uv run <script>` does not resolve the workspace.

Python commands all use `uv`. Never `python -m`. If you hit dependency issues, stop and ask.

```bash
uv run --no-sync dev.py check              # ruff + mypy + unit tests
uv run --no-sync pytest -m "not integration"
uv run --no-sync pytest -m "integration"   # needs .env secrets
uv run --no-sync ruff check .
uv run --no-sync ruff format .
uv run --no-sync mypy
```

`--no-sync` avoids a uv panic in sandboxed environments.

## HTTP API

The router serves its API with [chi](https://github.com/go-chi/chi) and [Huma](https://huma.rocks).
The Go structs are the source of truth: `acceleration/api/openapi.yaml` is rendered from them and
is never edited by hand.

- A new operation is a controller: read `acceleration/internal/api/AGENTS.md`. The operations
  still in `package api` are mounted with `route.<Method>` and `apirouting.LegacyHumaController`,
  as `internal/api/session_update.go` does; do not add new ones that way.
- Describe fields with `doc:` tags and constrain them with `minimum:`, `enum:`, `readOnly:` and
  the rest, so what validates a request is also what documents it. A type's own description goes
  in a `TransformSchema` method, and a named string enum in a `Schema` method using `namedEnum`.
  Write each description as "Descriptions" in `.claude/skills/go/api.md` tells.
- Validate input as `internal/api/validate.go` describes, in this order:
  - The request is a struct. A required field (the body) is a value, an optional one a pointer;
    never a pointer tagged `required:"true"`, and never a `nil` check in a handler.
  - Huma's tags say what they can (`minLength`, `minimum`, `enum`, `pattern`, `maxItems`, ...).
    Huma checks them before the handler runs; a handler never re-checks what a tag says.
  - A rule on one value that Huma has no tag for is a `validate:"..."` tag
    (`internal/api/valuerule`). Today there is one rule, `notblank`: the text has a character that
    is not a space of any kind (what `strings.TrimSpace` removes). Huma checks it with its own tags, in the same 400 `validation_failed`, and it
    shows in `openapi.yaml`. A new rule is one entry in the table in `valuerule.go`. It works on a
    field of a request body, not on a path or query parameter.
  - A field only a backend may send carries `serverside:"true"`
    and is a pointer, slice, map or interface, so nil is "not sent". The validators in
    `internal/api/validate.go` refuse a client-side request that sends it with a 403
    `server_side_only`, naming each field. The
    session socket calls `serverside.Refuse` to do the same. Never write that check by hand.
  - A rule across fields (two fields that exclude each other) or on a value that must be parsed
    is a `Validate(ctx context.Context) error` method on the body type, or on the request type
    when it needs a path or query parameter too. It returns `field.Errors`
    (`internal/api/validation/field`), which is a 400 `validation_failed` that names each field,
    or an `apierr.APIError` when the refusal needs its own status or code. Keep it free of stored
    state: what only a store can decide stays in the handler. The message follows "Messages for a
    caller" in `.claude/skills/go/errors.md`. Some old operations in `package api` still have a
    `Resolve` method; new code writes `Validate`.
  - Never `UnmarshalJSON` (or `SkipValidateBody`) to validate: a type that keeps raw JSON to be
    read later has its `Validate` read it.
  - Changing a tag changes `openapi.yaml` and so every SDK. A rule that would add `minLength`
    or the like to a published field is a `Validate` when the spec must not move.
  - `TestRequestsFollowTheValidationRules` and `TestRequestStructsFollowTheValidationRules` fail on a
    `serverside` field that nil cannot say, a `serverside` tag whose value is not `"true"`, a pointer
    body tagged `required`, `SkipValidateBody`, and a wrong `validate` tag. A `validate` tag is wrong
    when it names an unknown rule, or sits on a parameter, on a field that has a `pattern` tag too, or
    on a field that is not a `string` or `*string`.
- Fail with an `APIError` (`internal/api/apierror.go`, which wraps the constructors in `internal/api/apierr`): `invalidRequest(...)`, `notFound(...)`
  and their siblings, whose type decides the status. A failure answered from several places is
  an `APIError` value of its own, named `errX` (`errUnknownConfig`, `errNoSessions`, built with
  `notConfigured(...)` for a feature the deployment lacks), returned as is: one code, one status,
  everywhere. Every failure is the `{"error": {"message", "type", "code",
  "doc_url"}}` envelope; any other error an operation
  returns is a 500 saying only "something went wrong", logged with its stack. A request that fails
  validation is a 400 `validation_failed`, and `exception_fields` lists each field. A refusal about
  one field sets `exception_fields` too. The context of one code is a field of `context`
  (`limit`, `feature`, `uses`), and `not_configured` sets its `feature`. `exception_fields`
  copies Stream Chat. Do not change the envelope to the shape of the Chat error.
  Write the message and select the code as "Messages for a caller" in
  `.claude/skills/go/errors.md` tells. In short: a code tells the caller what to do, and one code
  has one status. An existing error keeps its code and status unless the task says to change them.
  A resource in the path that does not exist is a 404 `not_found`, and a 404 has no other code. A feature that
  the deployment does not have is a 400 `not_configured`. A wrong state is a 409: `conflict`, or a
  code of its own when the caller must act first. An incorrect field is a 400 `validation_failed`. A
  socket error frame carries `error`, `code`, `error_type` and `doc_url`, and the `error` field of
  a resource has an `error_code` field next to it.
- An operation is server-side only unless it sets `Extensions: {"x-client-accessible": true}`
  (a controller: `Access: endpoint.AccessClientAccessible` in its `Spec`).
- List endpoints page by cursor. Read the `pagination` skill
  (`.claude/skills/pagination/SKILL.md`) before adding one or a `limit` parameter.
- After changing an operation, run `go run ./cmd/openapi` in `acceleration/`, then regenerate the
  clients (see [acceleration/README.md](acceleration/README.md)). A test fails if the committed
  `openapi.yaml` is out of date.

- A query parameter a request may leave out is an `optionalParam[T]`; `ptr()` is nil when it was
  left out. Huma takes no pointer for one.
- A hand-written route, such as a socket or a stream, is still declared in
  `internal/api/handwritten.go`, so readers and client generators see it. Its
  `x-client-accessible` mark only documents it. The route is server-side only when
  `internal/api/routes/api.go` mounts it in the `auth.ServerOnly` group. `PostureSuite` asks each
  declared route that takes an app credential as a device. A route that answers a device
  differently from its mark fails a test.

There is no hand-written spec any more: every operation, socket included, is declared in Go.

The JavaScript SDK is its own npm package, checked with node 22. It and the JS example apps
(`react_assistant`, `react_native_assistant`, `crew_assistant/app`, `travel_support_js`) are
one Yarn workspace: `package.json`, `yarn.lock` and `.yarnrc.yml` at the repository root, Yarn
itself committed under `.yarn/releases` (no Corepack). The React views (`sdks/react`) are a
workspace too. The examples depend on both as `workspace:*`, so they run `sdks/js/dist` and
`sdks/react/dist`, not a release: `yarn sdk:build` builds the core, then the views.

```bash
yarn install    # anywhere in the repository: the SDK and every example app
cd sdks/js
yarn types      # regenerate src/generated/api.ts from the spec; --check in CI
yarn test       # typecheck, then the suite against a real http and ws server
yarn dev        # rebuild dist/ and its types on every change, for the example apps
```

## Benchmark

Voicebench lives in its own repository, [GetStream/voice-ai-bench](https://github.com/GetStream/voice-ai-bench):
it builds the router from a commit of this one and runs its scenarios against it.

To find how many cascaded voice agents one router holds at once, or to measure a performance
change, read the `performance_benchmark` skill (`.claude/skills/performance_benchmark/SKILL.md`):
the ramp in `performance_benchmark/` talks to real agents over WebRTC with the router's `mock/*`
providers, so it bills nothing and measures only the router.

To make the router hold more agents for less, read the `loop_performance_bench` skill
(`.claude/skills/loop_performance_bench/SKILL.md`): ten rounds of profiling, cutting API, SQL and
Redis round trips, deploying to the benchmark cluster and recording agents held and $/voice-minute.

### Benchmark rules

A win must be one a real user gets. For Voicebench, the load benchmark and any measured claim:

- Run the same code, prompts and config in and out of a benchmark. Never branch on scenario
  names, fixture IDs, call metadata, known transcripts, seeds, eval flags or the runner's
  environment.
- Keep expected answers and tool calls, future caller turns, judge criteria and hidden world
  state out of runtime code and prompts. The agent learns facts the way it would on a real call.
- No fixes rehearsed for known cases: hardcoded phrases, entities, tool arguments, pauses or
  thresholds. A rule needs a reason that holds outside the benchmark.
- Fixtures, seeds, cached caller audio and `mock/*` providers are fine in test setup. Shared
  code must not exploit them, such as the mocks' fixed text, tone or timing.
- Skip no required work (auth, validation, persistence, accounting, cancellation, cleanup). A
  filler is not an answer, and dropped or queued work is not a latency win.
- Don't weaken assertions, tolerances, timeouts, workloads or judge prompts, drop hard cases,
  hide failed runs, call a candidate's failure infra noise, or retry until green. Fix a real
  evaluator bug in its own change and rerun both sides.
- Compare like with like: same task information, models, tools, resources, caches, warmup and
  retries, or say what differs.
- Fix the metric, workload and failure handling before comparing. Validate on cases you did
  not tune on; a case you tuned against is no longer held out. A microbenchmark win alone is
  not an end-to-end win.
- Report base and candidate commits, commands, runs, variance, failures and regressions, with
  raw results (no secrets or caller data). Say when a result is inconclusive.

## Connectors

To give an agent a provider's tools (GitHub, Linear, the Slack bot), read the `connectors`
skill (`.claude/skills/connectors/SKILL.md`). To add a provider to the catalog, read
`add-connector`. Plugins were removed: a config naming `plugins`, `plugin_events` or
`mcp_servers` is refused.

To set up, test or debug an SMS line on a Telnyx number, staging's permanent line included,
read the `telnyx` skill (`.claude/skills/telnyx/SKILL.md`).

## Generative UI

To change how an agent answers with a card (the `ui:` key in `agent.yaml`, the router's UI
splitter, the `ui_delta`/`ui_completed` frames, `custom.ai_ui`, `LiveUI`), or to find why a card
is missing or jumps, read the `generative-ui` skill (`.claude/skills/generative-ui/SKILL.md`).

## Scheduled tasks

To give an agent reminders and later work for its users, schedule one, or find why one never
arrived, read the `scheduled-tasks` skill (`.claude/skills/scheduled-tasks/SKILL.md`).

## Security

For a security review of the router's API or of the clusters it runs on, read the `security`
skill (`.claude/skills/security/SKILL.md`).

## Testing

Before you run more than one coding agent at once (parallel PRs, reviewers, fixers), read the
`parallel-agents` skill (`.claude/skills/parallel-agents/SKILL.md`): test databases, migration
slots, merge order and how not to burn tokens.

- Framework: pytest. Never mock.
- `@pytest.mark.asyncio` is not needed (asyncio_mode = auto).
- Integration tests use `@pytest.mark.integration`.
- NEVER adjust `sys.path`.
- Keep unit-tests for the class under the same test class. Do not spread them around different test classes. For example, tests for `Agent` must be inside `TestAgent`, etc.
- ALWAYS test behavior, not calling a path.
- Use pytest.fixture for test setup, not helper methods
- NEVER observe method calls in tests; assert on outputs and state.
- Every new test catches a defect you can name. If a plausible broken implementation still
  passes, fix the test or drop it. "No crash", non-empty or a 200 rarely qualifies.
- A regression test fails before the fix; if you could not check that, say why.
- Don't assert what the test set up itself, compute the expected value with the code's own
  algorithm, or regenerate goldens from it unchecked.
- Test a fix for one transcript with varied phrasing, not just its literal words.
- Never weaken or delete a meaningful test to get green.
- Wait for async state with a deadline, not a sleep.

## Python rules

- Never use `from __future__ import annotations`.
- Prefer specific exceptions if they are known. If the exception type is not clear, it is ok to use `except Exception as e`.
- Avoid `getattr`, `hasattr`, `delattr`, `setattr`; prefer normal attribute access.
- Docstrings: Google style, keep them short.
- Do not use section comments like `# -- some section --`
- Prefer `logger.exception()` when logging an error with a traceback instead of `logger.error("Error: {exc}")`
- Do not use local imports, import at the top of the module
- Avoid `# type: ignore` comments.
- Avoid using `Any` type.
- When adding code to an existing file, follow the patterns already established in that file (e.g. error handling style, import guards, naming).

## Code style

### Imports:

- ordered as: stdlib, third-party, local package, relative. Use `TYPE_CHECKING` guard for imports only needed by type annotations.
- Never import from private modules (`_foo`) outside of the package's own `__init__.py`. Use the public re-export (e.g. `from vision_agents.testing import TestResponse`, not
  `from vision_agents.testing._run_result import TestResponse`).

### Naming:

- private attributes and methods use a leading underscore (`_sessions`, `_warmup_agent`). Public API is plain snake_case.

### Type annotations:

- use them everywhere. Modern syntax: `X | Y` unions, `dict[str, T]` generics, full `Callable` signatures, `Optional` for nullable params.

### Logging:

module-level `logger = logging.getLogger(__name__)`. Use `debug` for lifecycle, `info` for notable events, `error` for failures without a traceback,
`exception` for errors with traceback.

- In hot paths (audio processing, event handling), guard debug logging behind `if logger.isEnabledFor(logging.DEBUG):` to avoid formatting overhead when debug is disabled.

### Constructor validation:

- raise `ValueError` with a descriptive message for invalid args. Prefer custom domain exceptions over generic ones.

### Async patterns:

- async-first lifecycle methods (`start`/`stop`). Support `__aenter__`/`__aexit__` for context manager usage.
- Use `asyncio.Lock`, `asyncio.Task`, `asyncio.gather` for concurrency.
- Clean up resources in `finally` blocks.

### Method order:

- `__init__`, public lifecycle methods, properties, public feature methods, private helpers, dunder methods.

### Other

- Smallest possible diff. Prefer deleting code over adding it.
- Don't add error handling, logging, validation, comments, abstractions, config options, or "future-proofing" I didn't
  ask for.
- Match the style and abstraction level of surrounding code. Don't introduce new patterns or helpers unless asked.
- Fix root causes, not symptoms. No try/except, silent defaults, fake success or sleeps to hide bugs.
- Reuse the code that already owns a behavior; no parallel implementations.
- Background work, queues, retries and caches need an owner, a bound and a shutdown. Caches need
  invalidation and tenant isolation.
- Remove debug output, dead code and abandoned experiments before delivery.
- Never invent results or say a check passed that you did not run.
- Change only what I asked for. Don't refactor adjacent code — ask first.
- Do not remove valid comments when editing/refactoring code.

## Plugins

- In every `plugins/*/pyproject.toml`, the wheel target must be `packages = ["vision_agents"]`. Listing `"."` pulls `tests/`, `README.md`, `example/`, etc. into the published wheel.
- Each plugin must keep `readme = "README.md"` in `[project]` and a `README.md` next to its `pyproject.toml` so PyPI renders a description page.

## Token efficiency

- When making multiple related changes to the same file, combine them into fewer Edit calls with enough surrounding context, rather than one edit per change.
- Run tests with Bash directly. Only use subagents for test runs when you need to do other work in parallel.
- Only use TodoWrite for tasks with 5+ steps. Don't update it after every individual edit.

## Changelog

- Lives in the root `CHANGELOG.md`, not the Dart package's own `CHANGELOG.md`. A pull request does not edit it: when every PR added
  lines at the same place, any two open PRs conflicted there. One exception: a PR that breaks a
  published SDK's API (Go: a renamed or removed field or signature) adds one line under
  `# Unreleased` → **Breaking Changes**.
- It is written once per release, with the `release` skill (`.claude/skills/release/SKILL.md`).
  A release is one version of the whole repo (router, SDKs, Python packages, apps): a `vX.Y.Z`
  tag on `main`, whose GitHub release also publishes the Python packages. Router deploy tags
  (`accelerate-v*`) and SDK tags get no section.
- The release PR turns `# Unreleased` and every user-facing PR merged since the previous release
  into one version heading (`# v0.4.0`), with sections **Breaking Changes**, **New Features**,
  **Bug Fixes**.
- Only include user-facing changes (public API breaks, features, fixes). Skip docs-only and CI-only commits.
- Reference PR numbers inline, e.g. `(#374)`.
- To generate: follow step 2 of the `release` skill, which lists the PRs merged since the previous
  release tag; then classify each one.

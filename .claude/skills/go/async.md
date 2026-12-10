# Async Processing & Event Dispatching Guide

Read this when you need to run work in the background, for example after an HTTP request or a
webhook. It says when to use an `asynq` task (`internal/tasks`) and when another tool fits, how
to add a task, and how to test a task and the code that enqueues it.

## 1. Decision Guide: When to Use `asynq` vs. When Not To

Choose the concurrency mechanism based on durability, latency, and coupling:

| Pattern                                         | When to use it                                                                                                                    | When NOT to use it                                                                           |
|-------------------------------------------------|-----------------------------------------------------------------------------------------------------------------------------------|----------------------------------------------------------------------------------------------|
| **`asynq` task** (`internal/tasks`)             | Work that an HTTP request, webhook, or session callback starts, when it writes to the database or calls an external API and needs retries or backoff. On `asynq` (Redis), work survives pod restarts and can be offloaded to `router async-worker`. | Sub-second audio/video streaming, live WebRTC/WebSocket I/O, or high-rate (>1,000/s) telemetry batching. |
| **Periodic task** (`tasks.RegisterPeriodic`)    | Recurring maintenance, pruning, sweeps, or polling external APIs every few minutes or hours. On `asynq` (Redis), runs are deduplicated across replicas via unique windows; on `in_process`, each process runs its own ticks. | Sub-minute liveness heartbeats or process-local cache refreshes. |
| **Bounded channel + single writer goroutine**   | High-throughput ordered or batched writers where in-memory aggregation is intentional, with fixed buffer capacity, explicit drop/backpressure metrics, and deterministic `Close(ctx)` drain. | Durable user-facing work or arbitrary background fan-out. |
| **Live-connection goroutines** (`goroutine.Go`) | Driving an active real-time media or WebSocket session, or process-local heartbeats/caches tied to this process's lifetime. | Anything triggered by an HTTP request or webhook that outlives the request. |
| **Fire-and-forget `go func()`**                 | **Never** for work with side effects, DB writes, or network I/O triggered from HTTP handlers, webhooks, or session callbacks. | Always forbidden: drops work on crash, bypasses concurrency limits and shutdown drain, leaks goroutines in tests, and hides errors. |

Examples by pattern:
- **`asynq` tasks:** `message.new` dispatch, channel bridge replies, webhook forwarding, image draw/post, knowledge crawl/OCR, episode summaries and cards, call-site stats, simulations.
- **Periodic tasks:** data-change pruning, tool output redaction, 10DLC poll, Daytona secret sweep, phone sweeps, cost anomaly checks, idle episode sweeps.
- **Bounded channels:** `routing.Writer`, `session.sessionRecorder`, `session.logRecorder`, `activity.Recorder`, `chatlog` (ephemeral streaming updates).
- **Live-connection goroutines:** `internal/agent`, `internal/stt`, `internal/tts`, `internal/sts`, `node.Directory`, `pricing.Active`, `relay.Bus`.

### Rules for Direct Go Channels and Goroutines

1. Channels are only for **intra-process streaming and bounded batching**, never as a
   replacement for a durable work queue.
2. Every channel-backed worker MUST define:
   - a fixed buffer capacity constant,
   - explicit backpressure behavior (drop with Prometheus counter, or context-bounded send),
   - deterministic `Close(ctx)` drain wired into `cmd/router/main.go`.
3. Never spawn an unbounded `go func()` per channel message or HTTP request.
4. Always `recover()` in a deferred function with logging and cleanup.
5. When you start several goroutines, use `errgroup` or a `sync.WaitGroup` and wait for all of them.

### Rules for `asynq` Task Payloads & Handlers

1. **No secrets or large binary blobs in payloads.** Payloads are stored in Redis and visible
   in monitoring tools. Store blobs in object storage and secrets in sealed DB columns; pass
   only IDs / object keys in the task struct.
2. **Forward/backward compatible JSON.** Always tag every exported field with explicit `json`
   tags; newly added fields must have safe zero values during rolling deploys.
3. **Handlers must be idempotent.** `asynq` guarantees at-least-once delivery. Use
   `tasks.WithTaskID(...)` / `tasks.WithUnique(...)` plus durable idempotency keys
   (deterministic message IDs, `deliveries_seen`, Redis `SET NX` markers, `ON CONFLICT DO NOTHING`).
4. **Distinguish permanent vs. retryable errors.** Wrap permanent failures (invalid input,
   4xx HTTP errors) in `tasks.SkipRetry(err)`. Use `tasks.RetryAfter(err, d)` when you need
   a custom backoff (e.g. per-destination fairness or per-thread FIFO lock).
5. **Respect shard isolation.** Any task touching shard Postgres or a shard bucket MUST declare
   `Scope() tasks.Scope { return tasks.ScopeShard }` and be enqueued on the owning shard's
   Redis, so publish it from a router of that shard. A router cannot queue a task in another
   shard: with `tasks.InShards(...)` naming another shard, a task that is not strict is queued
   here, and a strict one fails with `tasks.ErrShardUnavailable` unless one of its shards is
   this router's own.
6. **Expect deleted or changed rows at write time.** A handler that writes after a long step
   (crawl, OCR, LLM call) can find its rows deleted or changed since it read them, for
   example a knowledge base deleted during a crawl.
   - Load rows by the IDs in the payload. Other payload fields show the row at enqueue time.
   - Make the last write conditional on the row the handler read
     (`UPDATE ... WHERE id = ? AND object_key = ?`). `Update(ctx, *X)` returns `ErrNoX` for a
     deleted row, but overwrites changed columns.
   - If no row matches, return `nil`. A deleted row is not a failure: `tasks.SkipRetry` logs
     it as "failed permanently".

---

## 2. Configuration & Worker Topologies

Background processing is configured under `async:` in `config.Config` (`ROUTER_ASYNC_*`):

```yaml
async:
  backend: asynq           # "asynq" (Redis, default when Redis is configured) or "in_process"
  scope: both              # "both", "shard", or "global"
  worker:
    enabled: true          # false on HTTP-only pods when queues run on router async-worker
    queues: ["all"]        # ["all"], ["events", "media"], or ["events:10", "media:4"]
    concurrency: 32        # general pool concurrency
    queue_concurrency:     # dedicated pools with hard per-queue concurrency caps
      events: 64
      knowledge: 4
      knowledge-files: 2
      image-draw: 2
      simulations: 4
    strict_priority: false
    shutdown_timeout: 30s
  scheduler:
    enabled: true          # periodic cron jobs (deduplicated across replicas on asynq)
```

- **Default / hosted routers:** `Defaults()` (and `local.yaml` / `staging.yaml`) select
  `backend: asynq` with all queues running embedded in `router serve` whenever Redis is
  configured. If no Redis address is set (`redis.addr` empty), `router serve` falls back to
  `backend: in_process` automatically (zero extra processes required for local development).
  Note that `in_process` keeps pending and retrying tasks only in process memory (they do not
  survive restarts) and runs periodic tasks independently in each process.
- **Dedicated `router async-worker` pods (optional):** Run `router async-worker` against Redis
  (`in_process` is refused) to offload non-session queues (`webhooks`, `media`, `image-post`,
  `image-draw`, `knowledge`, `knowledge-files`, `simulations`, `maintenance`) with independent
  HPA scaling. The `events` queue stays on `router serve` because its handlers can open live
  sessions that require a peer listener.
- **Testing (`ROUTER_ENV=testing`):** Defaults to `backend: in_process` with `scheduler.enabled: false`.

---

## 3. Code Organization & Task-as-Struct Pattern

Every domain package that owns async work places its tasks in a dedicated `tasks/` subpackage
named `package <domain>tasks` (one `.go` file per task plus `register.go`):

```
internal/<domain>/
  service.go              # Enqueues tasks by importing internal/<domain>/tasks
  tasks/
    do_something.go       # package <domain>tasks: Task struct + Handler struct + Handle(ctx, task)
    register.go           # Register(reg *tasks.Registry, deps Deps)
```

Keep `<domain>/tasks` free of import cycles by defining narrow dependency interfaces in
`tasks/` and wiring them in `cmd/router` via `<domain>tasks.Register(reg, deps)`.

### Task Dependencies

A task and its handler get what they need in different ways:

- The task struct carries only IDs and small values. It travels through Redis.
- The handler gets its dependencies once, at startup, through `<domain>tasks.Deps`.
  `registerAsyncTasks` in `cmd/router/async_worker.go` builds them and calls
  `<domain>tasks.Register(reg, <domain>tasks.Deps{...})`.
- Each field of `Deps` is a narrow interface declared in `tasks/`, with only the methods the
  handler calls (`Executor`, `Processor`, `Closer`). Wire it with the domain service that owns
  the work. The handler holds no business logic and does not reach past that service into
  `*store.Store`.
- The code that publishes the task never sees the handler's dependencies. It holds a
  `tasks.Manager` and nothing else.

`internal/tasks/task_deps_integration_test.go` shows the whole path against Postgres: a
handler is registered with what it writes through, a task is published through
`tasks.Manager`, and the row it wrote is read back.

### Defining a Task (`internal/omnichannel/tasks/tasks.go`)

```go
package omnitasks

import (
    "context"
    "time"

    "github.com/GetStream/Vision-Agents/acceleration/internal/routing"
    "github.com/GetStream/Vision-Agents/acceleration/internal/store"
    "github.com/GetStream/Vision-Agents/acceleration/internal/tasks"
)

type SummarizeEpisode struct {
    Episode     store.ClosedEpisode `json:"episode"`
    Author      string              `json:"author"`
    Attribution routing.Attribution `json:"attribution,omitempty"`
}

func (SummarizeEpisode) TaskType() tasks.TaskType { return "omnichannel:summarize_episode" }
func (SummarizeEpisode) Queue() tasks.Queue       { return tasks.QueueMaintenance }
func (SummarizeEpisode) Scope() tasks.Scope       { return tasks.ScopeGlobal }
func (SummarizeEpisode) TaskOptions() []tasks.Option {
    return []tasks.Option{
        tasks.WithTimeout(2 * time.Minute),
        tasks.WithMaxRetry(3),
    }
}

type SummarizeEpisodeHandler struct {
    Closer Closer
}

func (h *SummarizeEpisodeHandler) Handle(ctx context.Context, task SummarizeEpisode) error {
    if task.Attribution.APIKey != "" || task.Attribution.UserID != "" || task.Attribution.CallerKind != "" {
        ctx = routing.WithAttribution(ctx, task.Attribution)
    }
    return h.Closer.SummarizeAsyncEpisode(ctx, task.Episode, task.Author)
}
```

### Registering & Enqueueing

```go
// In internal/omnichannel/tasks/register.go:
func Register(reg *tasks.Registry, deps Deps) {
    tasks.Register(reg, &SummarizeEpisodeHandler{Closer: deps.Closer})
}

// In caller F(), which holds a tasks.Manager:
_, err := c.tasks.Publish(ctx, omnitasks.SummarizeEpisode{
    Episode:     episode,
    Author:      author,
    Attribution: routing.AttributionFrom(ctx),
}, tasks.WithTaskID("omnichannel:summarize:"+episode.ID))
```

New and existing domain services publish, inspect, and cancel tasks through `tasks.Manager`
(`asyncRuntime.Manager()` or `tasks.NewManager(dispatcher)`). To queue a task in the shard it
belongs in, publish it with `tasks.InShards(shards, strict)`. The router's manager is wrapped
by `internal/tasks/shardroute`, which sends the task to a router of that shard.
`tasks.RawEnqueuer` is used only by the router that receives such a task
(`shardroute.Receiver`, served on `/internal/tasks/enqueue` and `/internal/events/dispatch`).
`internal/tasks` does not import asynq: the Redis backend and `Runtime` live in
`internal/tasks/asynqbackend`, which only `cmd/router` and tests build.

---

## 4. Testing Tasks and Callers (`internal/tasks/taskstest`)

Use `internal/tasks/taskstest` instead of spawning Redis servers, polling, or `time.Sleep`.

### Testing Caller `F()` (Awaited by Default)

`taskstest.New(t)` runs in **Eager mode** by default: when `F()` enqueues task `T()`, the
runner JSON-round-trips `T()`, runs its registered handler inline on a detached context,
awaits completion before `Enqueue` returns (unless the task is delayed via `WithProcessIn` /
`WithProcessAt`), and records the typed arguments, options, error, and optional result.

```go
func TestSummarizeEpisodeEnqueuesAndRuns(t *testing.T) {
    tr := taskstest.New(t)
    omnitasks.Register(tr.Registry(), omnitasks.Deps{Closer: fakeCloser})

    _, err := tasks.Enqueue(ctx, tr, omnitasks.SummarizeEpisode{
        Episode: store.ClosedEpisode{Episode: store.Episode{ID: "ep-1"}},
        Author:  "agent-1",
    })
    require.NoError(t, err)

    recs := taskstest.Recorded[omnitasks.SummarizeEpisode](tr)
    require.Len(t, recs, 1)
    assert.Equal(t, "ep-1", recs[0].Args.Episode.ID)
    assert.Equal(t, tasks.QueueMaintenance, recs[0].Queue)
    assert.True(t, recs[0].Ran)
    assert.NoError(t, recs[0].Err)
}
```

### Testing Delays, Retries, and Failure Ordering (`Manual` Mode)

```go
func TestTaskRetriesOnTransientError(t *testing.T) {
    tr := taskstest.New(t, taskstest.Manual())
    omnitasks.Register(tr.Registry(), omnitasks.Deps{Closer: flakyCloser})

    _, err := tasks.Enqueue(ctx, tr, omnitasks.SummarizeEpisode{
        Episode: store.ClosedEpisode{Episode: store.Episode{ID: "ep-1"}},
    })
    require.NoError(t, err)
    assert.Equal(t, 1, tr.PendingCount())

    rec, ran := tr.RunNext(ctx)
    require.True(t, ran)
    require.Error(t, rec.Err) // re-queued with retry delay

    tr.Advance(30 * time.Second)
    require.NoError(t, tr.Drain(ctx))

    recs := taskstest.Recorded[omnitasks.SummarizeEpisode](tr)
    require.Len(t, recs, 2)
    assert.NoError(t, recs[1].Err)
}
```

### Isolating Caller Unit Tests (`RecordOnly`)

When a unit test only wants to assert that `F()` enqueued `T()` with the right arguments
without running `T()`:

```go
tr := taskstest.New(t, taskstest.RecordOnly(omnitasks.SummarizeEpisode{}))
```

### Redis Integration Tests

Tests of real `asynq` behavior (Redis Cluster `MOVED`, `TaskID` uniqueness, shutdown drain)
live beside the backend, in `internal/tasks/asynqbackend/asynq_integration_test.go`. Its
`startRedisBackend(t, addr, reg)` isolates every test with a unique queue prefix rather than
colliding on Redis DB numbers, and deletes the queues on `t.Cleanup`.

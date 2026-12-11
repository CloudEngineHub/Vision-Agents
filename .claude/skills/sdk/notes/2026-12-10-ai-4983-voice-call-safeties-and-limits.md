Agent configs (`AgentConfigRequest`, `AgentConfigPatch`, `SyncAgentRequest` and `AgentConfig`) gain an optional `limits` object (`AgentLimits`). Omitted or `null` leaves stored limits untouched; sent, it replaces stored limits whole, and an empty object (`{}`) resets every limit back to the router defaults:

- `max_concurrent` (integer, minimum 0): maximum concurrent active sessions for the agent. Omitted uses the default (`100`); `0` disables the cap (unlimited). Reaching the cap returns HTTP `429 Too Many Requests` with error code `concurrency_limited` on `POST /v1/agents/sessions`, `POST /v1/agents/runs`, session forks, and WebSocket session openings.
- `max_duration_seconds` (integer, minimum 0): maximum duration in seconds of a voice session before the agent ends the call (`end_reason: "max_duration"`). Omitted uses the default (`1800`, 30 minutes); `0` disables the limit (unlimited).
- `max_idle_timeout_seconds` (integer, minimum 1): maximum idle time in seconds on a voice session while participants are connected before the agent ends the call (`end_reason: "idle"`). Omitted uses the default (`60`); `0` is refused (`400 validation_failed` naming `limits.max_idle_timeout_seconds`).

Per-session voice duration override:
- `CreateSessionRequest`, `StartSessionVoiceRequest` (`POST /v1/agents/sessions/{id}/voice`), and `UpdateSessionRequest` (`PATCH /v1/agents/sessions/{id}`) gain a server-side-only `max_duration_seconds` (integer, minimum 0; `0` disables the limit). Devices sending it receive `403`.
- `Session` returns `max_duration_seconds` when configured on the session.
- Three new session end reasons exist: `alone` (automatically ends a Stream call when only the agent is connected for 2 minutes straight, verified against Stream's `QueryCallParticipants` API), `max_duration`, and `idle`.

In `agent.yaml`, limits are written under `limits:` (hyphenated or `snake_case` keys; durations use Go duration strings such as `30m`, `60s`, or `0` for `max-duration`; `max-idle-timeout` cannot be `0`):

```yaml
limits:
  max-concurrent: 100
  max-duration: 30m
  max-idle-timeout: 60s
```

Go reads and syncs `limits:` (`agents.LimitsSettings` in `sdks/go/agents/folder.go`), and `client.SessionOptions.MaxDurationSeconds` / `Session.Update` expose the per-call duration override.

Other SDKs need to update: JavaScript (`sdks/js/src/folder.ts`), Python (`plugins/stream`), .NET, Ruby, Rust, and PHP need to parse `limits:` in `agent.yaml` folder sync and expose `max_duration_seconds` on session create/start-voice/update helpers. `GetStream/cli` (`internal/agentrc`) also needs `limits:` added to its `agent.yaml` reader/writer.

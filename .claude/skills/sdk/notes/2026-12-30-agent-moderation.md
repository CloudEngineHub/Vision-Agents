# Opt-in Stream Moderation for agents

Agents can now opt into Stream Moderation for server-side Chat writes via a new `moderation`
boolean field (`default: false`) on `AgentConfig`, `CreateAgentConfigRequest`,
`UpdateAgentConfigRequest`, `PatchAgentConfigRequest`, and `SyncAgentRequest`. When omitted on
`PUT /v1/agents/configs/{id}`, `PATCH /v1/agents/configs/{id}`, or `POST /v1/agents/sync`, the
stored value is preserved.

Two server-side-only HTTP operations inspect and test the Stream Moderation setup of an agent
config (both return 403 `server_side_only` to client devices):

- `GET /v1/agents/configs/{id}/moderation/status` (`getAgentModerationStatus`) — returns
  `AgentModerationStatus` (`enabled`, `active`, `policy_key`, `engines`, `async`, `warnings`,
  `reason`).
- `POST /v1/agents/configs/{id}/moderation/test` (`testAgentModeration`) — accepts an optional
  `text` body (defaults to a canonical test phrase) and returns `TestAgentModerationResult`
  (`active`, `policy_key`, `action`, `labels`, `reason`).

`POST /v1/agents/sync` (`SyncAgentResult.warnings`) now emits actionable warnings when
`moderation: true` is set on a Stream app whose Moderation setup is inactive, missing a policy,
missing active text rules, or configured `async: true`, as well as when an explicit `chat:agent`
policy has active rules while `moderation` is `false`.

Persistent text sessions also emit a new `moderation_blocked` WebSocket frame on
`/v1/agents/sessions/{id}/events` whenever Stream Moderation blocks a user message or an agent's
final reply (`conversation_id`, `message_id`, `role`, and optional `request_id`, `action`, and
`labels`).

- Server SDKs (Go, Python, JavaScript, .NET, Ruby, Rust, PHP): regenerate from `openapi.yaml` so
  agent config/sync models include `moderation` and the two new moderation operations are exposed.
- Client SDKs (Swift, Kotlin, Dart): handle the `moderation_blocked` session WebSocket frame;
  the status and test endpoints are server-side only.

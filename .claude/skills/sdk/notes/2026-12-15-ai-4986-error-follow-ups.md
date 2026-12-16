`TtsOptions.chunk_schedule` is removed from `acceleration/api/openapi.yaml`. No model used it, and a request that set it got no model. The router now ignores the field. An SDK that has the field on its TTS options removes it when it regenerates its client. The SDK also removes it from a helper that sets it.

These descriptions changed, with no change to a field, a type or a status:

- The description of `CommandReceipt.state` has the states of a command: `queued`, `thinking`, `writing`, `tools`, `completed`, `failed`, `cancelled` and `interrupted`.
- The descriptions of `AgentConnectorBinding.require_approval`, `Campaign.paused_reason` and `ModelCallTiming.error_code` changed. Some of their facts are now in the descriptions of the types `AgentConnectorBinding`, `Campaign` and `ModelCallTiming`.
- The descriptions of `createSession`, `updateUser`, `createGuestUser` and `createConnectorEventDestination` changed. The facts are the same.

import type { AIToolCall } from "../../agent-session-state.js";
import { useNow } from "../internal/hooks.js";
import { isToolCallFinished, isToolCallWaiting } from "../internal/status.js";
import type { CoreAgentStrings } from "../strings.js";

/** What a tool call's row says under its title: its own detail, else its status in words. */
export function toolCallDetail(
  call: AIToolCall,
  strings: Pick<
    CoreAgentStrings,
    | "toolCallAwaitingApproval"
    | "toolCallAwaitingAuthorization"
    | "toolCallCancelled"
    | "toolCallDeclined"
    | "toolCallFailed"
  >,
): string | undefined {
  if (call.approval?.decision === "declined") {
    return call.detail ?? strings.toolCallDeclined;
  }
  switch (call.status) {
    case "awaiting_approval":
      return call.detail ?? strings.toolCallAwaitingApproval;
    case "awaiting_authorization":
      return call.detail ?? strings.toolCallAwaitingAuthorization;
    case "failed":
      return call.detail ?? strings.toolCallFailed;
    case "cancelled":
      return call.detail ?? strings.toolCallCancelled;
    default:
      return call.detail;
  }
}

/**
 * How long a tool call has run, in milliseconds, for its row: ticking every second while it runs,
 * fixed at the time it took once it is done, and undefined while it waits for the person or when
 * neither is known.
 */
export function useToolCallElapsed(call: AIToolCall): number | undefined {
  const waiting = isToolCallWaiting(call);
  const running = !isToolCallFinished(call) && !waiting;
  const now = useNow(running && call.startedAt !== undefined);
  if (waiting) {
    return undefined;
  }
  return call.durationMs ?? (running && call.startedAt !== undefined ? Math.max(0, now - call.startedAt) : undefined);
}

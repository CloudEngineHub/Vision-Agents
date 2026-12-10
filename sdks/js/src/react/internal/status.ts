import { isAnswering, isFinished, waitsForPerson } from "../../agent-messages.js";
import type { AIToolCall } from "../../agent-session-state.js";

export { isAnswering };

/** Whether a tool call is over, one way or another. */
export function isToolCallFinished(call: AIToolCall): boolean {
  return isFinished(call.status);
}

/** Whether a tool call waits for the person to allow it or to sign in. */
export function isToolCallWaiting(call: AIToolCall): boolean {
  return waitsForPerson(call.status);
}

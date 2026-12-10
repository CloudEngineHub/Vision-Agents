import { useStateStore } from "@stream-io/state-store/react-bindings";

import type {
  AgentSessionState,
  AgentSessionStateValue,
  AIMessage,
  AIToolCall,
  ThinkingStatus,
} from "../../agent-session-state.js";

/**
 * The live tool calls not yet on the latest reply. With `showToolCalls` false, only the sign-ins
 * that can be retried, which the person has to act on.
 */
export const unrenderedActiveToolCalls = (
  activeToolCalls: readonly AIToolCall[],
  messages: readonly AIMessage[],
  showToolCalls: boolean,
): AIToolCall[] => {
  const latest = messages[messages.length - 1];
  const rendered = new Set<string>();
  if (latest?.role === "assistant") {
    for (const part of latest.parts) {
      if (part.type === "tool") {
        rendered.add(part.call.id);
      }
    }
  }
  const pending = activeToolCalls.filter((call) => !rendered.has(call.id));
  return showToolCalls ? pending : pending.filter((call) => call.authorization?.canRetry);
};

/** What the session's footer reads of the state, for `useStateStore`. */
export const footerShown = ({ activeToolCalls, messages, status }: AgentSessionStateValue) => ({
  activeToolCalls,
  messages,
  status,
});

/** What shows under the latest turn: what `useSessionFooter` answers while there is any. */
export type SessionFooter = {
  /** What the agent says it is working on, while it thinks. */
  readonly label: string | undefined;
  /** Its live tool calls not yet on its reply (`unrenderedActiveToolCalls`). */
  readonly toolCalls: AIToolCall[];
  /** Why the latest answer failed, to retry (when `canRetry`) or dismiss. */
  readonly error: Extract<ThinkingStatus, { kind: "error" }> | undefined;
};

/**
 * What shows under the latest turn of `state`: what the agent is working on, its tool calls not
 * yet on its reply, and an error with a way to retry or dismiss it. Undefined while there is none
 * of them, so the footer shows nothing.
 */
export const useSessionFooter = (state: AgentSessionState, showToolCalls: boolean): SessionFooter | undefined => {
  const { activeToolCalls, messages, status } = useStateStore(state.state, footerShown);
  const toolCalls = unrenderedActiveToolCalls(activeToolCalls, messages, showToolCalls);
  const label = status.kind === "thinking" ? status.label : undefined;
  const error = status.kind === "error" ? status : undefined;
  if (!label && !toolCalls.length && !error) {
    return undefined;
  }
  return { error, label, toolCalls };
};

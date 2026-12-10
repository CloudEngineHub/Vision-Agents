import { useEffect, useState } from "react";

import { AgentSessionState, type AgentSessionStateOptions } from "../../agent-session-state.js";
import type { AgentHandle } from "../../handle.js";

/**
 * A conversation with `agent` for as long as the component is mounted: made in an effect and
 * closed when the component goes, so React's Strict Mode, which runs effects twice, leaves no
 * session open behind it. Undefined until it is made, and while `agent` is.
 *
 * ```tsx
 * function Conversation() {
 *   const state = useAgentSessionState(client.agent("support"));
 *   return state ? <AgentSessionView state={state} /> : null;
 * }
 * ```
 *
 * A new conversation starts when the agent's name or `options.sessionId` changes, the old one
 * closed: `client.agent()` makes a new handle on every call, so the handle itself doesn't count.
 * The other options are read when the conversation is made. To start over for something else,
 * such as another signed-in user, give the component a new React `key`.
 */
export function useAgentSessionState(
  agent: AgentHandle | undefined,
  options: AgentSessionStateOptions = {},
): AgentSessionState | undefined {
  const [state, setState] = useState<AgentSessionState>();
  const name = agent?.name;
  const { sessionId } = options;
  useEffect(() => {
    if (!agent) return;
    const created = AgentSessionState.create(agent, options);
    setState(created);
    return () => {
      // Shows nothing of a closed conversation while the next one is made.
      setState((shown) => (shown === created ? undefined : shown));
      void created.close();
    };
    // Only what names the conversation makes another: the handle and the options are new objects
    // on every render.
  }, [name, sessionId]);
  return state;
}

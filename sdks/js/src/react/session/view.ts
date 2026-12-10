import { useStateStore } from "@stream-io/state-store/react-bindings";

import type { AgentSessionState, AgentSessionStateValue } from "../../agent-session-state.js";
import type { MessageComposerState } from "../composer/state.js";

const sessionShown = ({ connection, hasMessages, isOffline }: AgentSessionStateValue) => ({
  connection,
  hasMessages,
  isOffline,
});

/** What a whole conversation's view shows, and what its buttons and starters do. */
export type AgentSessionView = ReturnType<typeof sessionShown> & {
  /**
   * What fills the view: the session opening with nothing to show yet, the session that could not
   * open, or the conversation, with the composer.
   */
  readonly body: "connecting" | "failed" | "conversation";
  /** Whether the session is opening, over a conversation that already shows. */
  readonly connecting: boolean;
  /** Asks a starter as the composer would ask it: with the reasoning effort picked there. */
  readonly askSuggestion: (suggestion: string) => void;
  /** Tries the session again after it failed or went offline. */
  readonly retry: () => void;
};

/**
 * What `AgentSessionView` decides for `state`, whatever the platform draws: which body shows, and
 * the starters asked with `composerState`'s way to ask.
 */
export function useAgentSessionView(
  state: AgentSessionState,
  composerState: MessageComposerState<{ id: string }>,
): AgentSessionView {
  const shown = useStateStore(state.state, sessionShown);
  const connecting = shown.connection.kind === "connecting";
  return {
    ...shown,
    body: connecting && !shown.hasMessages ? "connecting" : shown.connection.kind === "failed" ? "failed" : "conversation",
    connecting,
    askSuggestion: (suggestion) => {
      const { selectedChatOption } = composerState.getSnapshot();
      state.createResponse(suggestion, { reasoningEffort: selectedChatOption?.reasoningEffort });
    },
    retry: () => state.retry(),
  };
}

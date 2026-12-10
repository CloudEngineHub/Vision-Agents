import type { AgentSessionState } from "@stream-io/stream-agents/chat";
import { type MessageListActions, useAgentSessionView } from "@stream-io/stream-agents/react";
import { useState } from "react";

import { MessageComposerState } from "../composer/MessageComposerState.js";
import type { AIUIHost } from "../generative-ui/AIUIHost.js";
import { cx } from "../internal/utils.js";
import { type AgentSessionComponentFactory, ComponentFactoryProvider, useComponentFactory } from "./AgentSessionComponentFactory.js";

export type AgentSessionViewProps = {
  /** The conversation it shows and writes in. */
  readonly state: AgentSessionState;
  /**
   * Shows the UI the agent writes for its replies in place of their text, with the renderers of
   * the formats it writes. Keep one host per conversation, for as long as it shows.
   */
  readonly ui?: AIUIHost | undefined;
  /** Starters offered while the conversation is empty. Picking one asks it with the way to ask picked in the composer. */
  readonly suggestions?: readonly string[] | undefined;
  /** Whether passive tool call rows show. Approvals and sign-ins show either way. True by default. */
  readonly showToolCalls?: boolean | undefined;
  /** What the person can do with the messages, such as `["regenerate", "rate", "edit"]`: none by default. */
  readonly actions?: MessageListActions | undefined;
  /** The views to change. The rest are `DefaultAgentSessionComponentFactory`'s. */
  readonly componentFactory?: Partial<AgentSessionComponentFactory> | undefined;
  readonly className?: string | undefined;
};

const SessionBody = ({ actions, className, showToolCalls = true, state, suggestions = [], ui }: AgentSessionViewProps) => {
  const factory = useComponentFactory();
  // The composer's, so a suggestion is asked as the composer would ask it: with the reasoning
  // effort of the way to ask picked there.
  const [composerState] = useState(() => new MessageComposerState());
  const { askSuggestion, body: shows, connecting, connection, hasMessages, isOffline, retry } = useAgentSessionView(
    state,
    composerState,
  );
  const body = (() => {
    if (shows === "connecting") {
      return <factory.ConnectingView />;
    }
    if (connection.kind === "failed") {
      return <factory.ConnectionFailedView failed={connection} onRetry={retry} />;
    }
    return (
      <>
        {isOffline && <factory.OfflineBanner onRetry={retry} />}
        <div className="str-agents__session__content">
          <factory.MessageList actions={actions} showToolCalls={showToolCalls} state={state} ui={ui} />
          {connecting && (
            <div className="str-agents__session__overlay">
              <factory.ConnectingView />
            </div>
          )}
        </div>
        {suggestions.length > 0 && !hasMessages && (
          <factory.SuggestionsView onSuggestionTap={askSuggestion} suggestions={suggestions} />
        )}
        <factory.MessageComposer composerState={composerState} state={state} />
      </>
    );
  })();
  return (
    <div className={cx("str-agents", "str-agents__session", className)}>
      <factory.TopBar hasMessages={hasMessages} />
      {body}
    </div>
  );
};

/**
 * A conversation with an agent, whole: its messages, the composer, and what shows while the
 * session opens, fails or is offline. The counterpart of iOS's `AgentSessionView`.
 *
 * ```tsx
 * const state = AgentSessionState.create(agent);
 * <AgentSessionView state={state} />
 * ```
 */
export const AgentSessionView = ({ componentFactory, ...props }: AgentSessionViewProps) => (
  <ComponentFactoryProvider componentFactory={componentFactory}>
    <SessionBody {...props} />
  </ComponentFactoryProvider>
);

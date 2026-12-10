import type { AgentSessionState } from "@stream-io/stream-agents/chat";
import { type MessageListActions, useAgentSessionView } from "@stream-io/stream-agents/react";
import { useState } from "react";
import { type StyleProp, StyleSheet, View, type ViewStyle } from "react-native";

import { MessageComposerState } from "../composer/MessageComposerState";
import type { AIUIHost } from "../generative-ui/AIUIHost";
import type { ReplyMarkdownOptions } from "../message/ReplyMarkdown";
import { type AgentSessionComponentFactory, ComponentFactoryProvider, useComponentFactory } from "./AgentSessionComponentFactory";

export type AgentSessionViewProps = {
  /** The conversation it shows and writes in. */
  readonly state: AgentSessionState;
  /**
   * Shows the UI the agent writes for its replies in place of their text, with the renderers of
   * the formats it writes. Keep one host per conversation, for as long as it shows.
   */
  readonly ui?: AIUIHost | undefined;
  /**
   * Starters offered above the composer, riding the keyboard with it, while the conversation is
   * empty. Picking one asks it with the way to ask picked in the composer. A custom
   * `MessageComposer` shows them where it puts its `header`.
   */
  readonly suggestions?: readonly string[] | undefined;
  /** Whether passive tool call rows show. Approvals and sign-ins show either way. True by default. */
  readonly showToolCalls?: boolean | undefined;
  /** What the person can do with the messages, such as `["regenerate", "rate", "edit"]`: none by default. */
  readonly actions?: MessageListActions | undefined;
  /** How replies show their Markdown, such as what a link pressed opens. */
  readonly markdown?: ReplyMarkdownOptions | undefined;
  /** The views to change. The rest are `DefaultAgentSessionComponentFactory`'s. */
  readonly componentFactory?: Partial<AgentSessionComponentFactory> | undefined;
  readonly style?: StyleProp<ViewStyle> | undefined;
};

const SessionBody = ({ actions, markdown, showToolCalls = true, state, style, suggestions = [], ui }: AgentSessionViewProps) => {
  const factory = useComponentFactory();
  // One composer for the list and the composer: editing a question fills it, and a starter is
  // asked with the way to ask picked there.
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
        {isOffline ? <factory.OfflineBanner onRetry={retry} /> : null}
        <View style={styles.content}>
          <factory.MessageList
            actions={actions}
            composerState={composerState}
            markdown={markdown}
            showToolCalls={showToolCalls}
            state={state}
            ui={ui}
          />
          {connecting ? (
            <View style={StyleSheet.absoluteFill}>
              <factory.ConnectingView />
            </View>
          ) : null}
        </View>
        {/* In the composer's header, so they ride the keyboard with it rather than sit under it. */}
        <factory.MessageComposer
          composerState={composerState}
          header={
            suggestions.length > 0 && !hasMessages ? (
              <factory.SuggestionsView onSuggestionTap={askSuggestion} suggestions={suggestions} />
            ) : undefined
          }
          state={state}
        />
      </>
    );
  })();
  return (
    <View style={[styles.session, style]} testID="ai-session">
      <factory.TopBar hasMessages={hasMessages} />
      {body}
    </View>
  );
};

/**
 * A conversation with an agent, whole: its messages, the composer, and what shows while the
 * session opens, fails or is offline. The counterpart of iOS's `AgentSessionView`. It needs
 * react-native-keyboard-controller's `KeyboardProvider` above it: the list makes room for the
 * keyboard, and the composer rides it.
 *
 * ```tsx
 * const state = useAgentSessionState(agent);
 * return state ? <AgentSessionView state={state} /> : null;
 * ```
 */
export const AgentSessionView = ({ componentFactory, ...props }: AgentSessionViewProps) => (
  <ComponentFactoryProvider componentFactory={componentFactory}>
    <SessionBody {...props} />
  </ComponentFactoryProvider>
);

const styles = StyleSheet.create({
  content: { flex: 1 },
  session: { flex: 1 },
});

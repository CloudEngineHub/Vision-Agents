import type { AgentSessionState, AgentSessionStateValue, AIMessage } from "@stream-io/stream-agents/chat";
import {
  AIThinkingClock,
  AIThinkingTurnContext,
  aiUIDocumentOf,
  AIUIErrorBoundary,
  branchSwitchOf,
  hasOtherReplyVersions,
  isAnswering,
  messageListShown,
  type MessageListActions,
  type MessageListEntry,
  type MessageListRow,
  NO_MESSAGE_LIST_ACTIONS,
  type MessageListOffers,
  replyActionsOf,
  type RowPosition,
  uiPartOf,
  useAIUIHostRefresh,
  useMessageListRows,
  useReplyWriting,
  useStateStore,
} from "@stream-io/stream-agents/react";
import type { LegendListRenderItemProps } from "@legendapp/list/react-native";
import { createContext, memo, useCallback, useContext, useMemo, useState } from "react";
import { type LayoutChangeEvent, StyleSheet, View } from "react-native";
import Animated, { Easing, FadeIn } from "react-native-reanimated";

import type { MessageComposerState } from "../composer/MessageComposerState";
import type { AIUIHost } from "../generative-ui/AIUIHost";
import { AIUIGenerated } from "../generative-ui/AIUIView";
import { primitives } from "../internal/tokens";
import { ReplyMarkdownProvider, type ReplyMarkdownOptions } from "../message/ReplyMarkdown";
import { AIThinkingView } from "../reasoning/StreamingReasoningView";
import { useAgentTheme } from "../theme";
import {
  type AgentSessionComponentFactory,
  ComponentFactoryProvider,
  DefaultAgentSessionComponentFactory,
  useComponentFactory,
} from "./AgentSessionComponentFactory";
import { EditingComposerContext } from "./editing";
import { AIChatList } from "./list/AIChatList";

export type MessageListProps = {
  readonly state: AgentSessionState;
  /**
   * Shows the UI the agent writes for its replies in place of their text, with the renderers of
   * the formats it writes. Keep one host per conversation, for as long as it shows.
   *
   * The list reuses its rows for the UI too: an app's component keeping state of its own has to
   * start afresh for a new `context.messageId`.
   */
  readonly ui?: AIUIHost | undefined;
  /** What the person can do with the messages: none by default. */
  readonly actions?: MessageListActions | undefined;
  /**
   * The composer the person edits their questions in: `edit` puts a question's text there, and
   * sending it saves the edit. `AgentSessionView` passes its composer's. Without it, the default
   * `UserMessage` offers no edit button.
   */
  readonly composerState?: MessageComposerState | undefined;
  /** Whether passive tool call rows show. Approvals and sign-ins show either way. True by default. */
  readonly showToolCalls?: boolean | undefined;
  /**
   * The slots to change, over those of the `AgentSessionView` around it.
   *
   * The list reuses its rows: a view scrolled out of sight renders another message next, so state
   * a view keeps of its own has to start afresh for a new `message.id` (such as with a `key`).
   */
  readonly componentFactory?: Partial<AgentSessionComponentFactory> | undefined;
  /**
   * Room left under the latest turn, for a composer floating over the bottom of the list. A new
   * question pins to the top of what is visible above it.
   */
  readonly bottomInset?: number | undefined;
  /**
   * How far above the bottom of the screen the composer sits, such as above a tab bar. The
   * keyboard comes up over the list, which makes room for it below the latest turn (the room the
   * pinned question leaves takes it first), and covers it only as far as it rises past this. The
   * bottom safe area by default.
   */
  readonly keyboardOffset?: number | undefined;
  /**
   * How replies show their Markdown: what a link pressed opens, `simple-markdown` rules over the
   * defaults, and the most lines a paragraph shows. A custom `AssistantMessage` that shows its
   * text with `StreamingMessageView` gets them too.
   */
  readonly markdown?: ReplyMarkdownOptions | undefined;
};

// The tallest each row of the latest turn has been, by row key. The turn never shrinks while it is
// the latest: the room the list leaves under it to keep its question at the top follows a row that
// shrinks (a sign-in going, reasoning folding, the thinking going) only a frame later, and in that
// frame the question would be pulled down. Below a pinned turn there is room anyway, so it looks
// the same, and the room stays the list's, which the keyboard takes before it lifts anything.
// The person's own message is left free: something folding in it would leave a gap above the reply.
type TurnFloor = { heights: Map<string, number>; turnKey: string | undefined };

// What every row reads, rather than each row's item carrying it: a row renders again only when
// its item is a new object, or when this changes.
type ListContextValue = {
  readonly clock: AIThinkingClock;
  readonly offers: MessageListOffers;
  readonly showToolCalls: boolean;
  readonly turnFloor: TurnFloor;
  readonly ui: AIUIHost | undefined;
  /** Changes each time the host says what a reply shows changed, so the rows render again. */
  readonly uiVersion: number;
};

const ListContext = createContext<ListContextValue | undefined>(undefined);

// From the design tokens: turns 8 apart, each with 16 above it, its messages 16 apart, and 16
// around the whole.
const ROW_GAPS: Record<RowPosition, number> = {
  message: primitives.spacingMd,
  turn: primitives.spacingXs + primitives.spacingMd,
};

const REPLY_ACTIONS_IN = FadeIn.duration(200).easing(Easing.out(Easing.ease));
const THINKING_IN = REPLY_ACTIONS_IN;

type EntryViewProps = {
  readonly entry: MessageListEntry;
  readonly offers: MessageListOffers;
  readonly showToolCalls: boolean;
  readonly thinkingSince: number | undefined;
  readonly ui: AIUIHost | undefined;
};

const EntryView = ({ entry, offers, showToolCalls, thinkingSince, ui }: EntryViewProps) => {
  const { AssistantMessage, ReplyActions, UserMessage } = useComponentFactory();
  const { message, pending } = entry;
  const isReply = !!message && message.role !== "user";
  const { isWriting, onWritingChange, wasWatched } = useReplyWriting(isReply ? message.id : undefined, !!message?.isGenerating);
  if (!message) {
    return pending ? <UserMessage attachments={pending.attachments} message={pending.message} text={pending.text} /> : null;
  }
  const { answering, state } = offers;
  if (message.role === "user") {
    const canEdit = offers.actions.includes("edit") && !answering && state.canEdit(message);
    return (
      <UserMessage
        attachments={entry.sentAttachments.length ? entry.sentAttachments : message.attachments}
        branch={branchSwitchOf(offers, message, "question")}
        message={message}
        onEdit={canEdit ? (text) => state.edit(message, text) : undefined}
        text={message.text}
      />
    );
  }
  // The UI the agent wrote for the reply, when one of the host's renderers shows it: in place of
  // the reply's text, where its parts have it.
  const part = uiPartOf(message);
  const document = part && aiUIDocumentOf(part);
  const content = ui && document ? ui.content(document, message.id) : null;
  const showsUI = !!document && content !== null && content !== undefined;
  const generatedUI = showsUI ? (
    <AIUIGenerated
      isStreaming={document.isStreaming || wasWatched}
      messageId={message.id}
      onError={(error) => ui?.fail(message.id, error)}
    >
      {content}
    </AIUIGenerated>
  ) : undefined;
  // A finished reply has its actions under it whether it answers in text or in UI, once written,
  // and a version with neither for its switcher.
  const hasAnswer = message.text !== "" || message.attachments.length > 0 || showsUI || hasOtherReplyVersions(message);
  const isWritingUI = showsUI && document.isStreaming;
  const showsActions =
    ReplyActions !== DefaultAgentSessionComponentFactory.ReplyActions &&
    !message.isGenerating &&
    !isWriting &&
    hasAnswer &&
    !isWritingUI;
  return (
    <View style={styles.reply}>
      <AssistantMessage
        attachments={message.attachments}
        generatedUI={generatedUI}
        isGenerating={message.isGenerating}
        message={message}
        onWritingChange={onWritingChange}
        parts={message.parts}
        showToolCalls={showToolCalls}
        state={state}
        text={showsUI ? "" : message.text}
      />
      {thinkingSince !== undefined ? (
        <Animated.View entering={THINKING_IN}>
          <AIThinkingView since={thinkingSince} />
        </Animated.View>
      ) : null}
      {showsActions ? (
        <Animated.View {...(wasWatched ? { entering: REPLY_ACTIONS_IN } : {})}>
          <ReplyActions
            actions={replyActionsOf(offers, message)}
            isLatestReply={entry.isLatestReply}
            message={message}
            text={message.text}
          />
        </Animated.View>
      ) : null}
    </View>
  );
};

const reportRowError = (error: unknown) => {
  if (__DEV__) console.error("A message failed to show, so it is left out", error);
};

const Row = memo(({ row }: { row: MessageListRow }) => {
  const context = useContext(ListContext);
  const { Footer } = useComponentFactory();
  const { conversation } = useAgentTheme();
  const clock = context?.clock;
  const turn = useMemo(
    () => (clock ? { clock, firstStepId: row.firstStepId, key: row.turnKey } : undefined),
    [clock, row.firstStepId, row.turnKey],
  );
  // Only the latest turn's rows keep a floor, read here so a row reused for another starts from
  // that row's floor. A plain view and state rather than an animated style: every row of a list
  // that scrolls fast mounts and is reused all the time, and an animated style costs each of them
  // a worklet sent to the UI thread. The floor only rises, long before a row shrinks, so it can
  // follow a frame after the row grows.
  const turnFloor = context?.turnFloor;
  const isHeld = !!turnFloor && row.turnKey === turnFloor.turnKey && !(row.kind === "entry" && row.entry.isFromUser);
  const floor = isHeld ? (turnFloor?.heights.get(row.key) ?? 0) : 0;
  const [, setFloorRaised] = useState(0);
  const onLayout = isHeld
    ? ({ nativeEvent }: LayoutChangeEvent) => {
        const height = nativeEvent.layout.height;
        if (height <= (turnFloor?.heights.get(row.key) ?? 0)) return;
        turnFloor?.heights.set(row.key, height);
        setFloorRaised((count) => count + 1);
      }
    : undefined;
  // The same element while only the floor changes, so raising it renders nothing inside.
  const content = useMemo(
    () =>
      context ? (
        <AIThinkingTurnContext.Provider value={turn}>
          {/* A row that throws while it renders, such as an app's message view given what it
              didn't expect, leaves only itself out rather than unmounting the conversation. It
              tries again when its row changes. */}
          <AIUIErrorBoundary onError={reportRowError} resetKey={row}>
            {row.kind === "entry" ? (
              <EntryView
                entry={row.entry}
                offers={context.offers}
                showToolCalls={context.showToolCalls}
                thinkingSince={row.thinkingSince}
                ui={context.ui}
              />
            ) : (
              <View style={styles.tail}>
                <View />
                {row.isThinking ? (
                  <Animated.View entering={THINKING_IN}>
                    <AIThinkingView />
                  </Animated.View>
                ) : null}
                <Footer showToolCalls={context.showToolCalls} state={context.offers.state} />
              </View>
            )}
          </AIUIErrorBoundary>
        </AIThinkingTurnContext.Provider>
      ) : null,
    [Footer, context, row, turn],
  );
  if (!context) return null;
  return (
    <View
      {...(onLayout ? { onLayout } : {})}
      style={[
        styles.row,
        row.kind === "entry" ? { paddingTop: ROW_GAPS[row.position] } : null,
        floor > 0 ? { minHeight: floor } : null,
        conversation?.row,
      ]}
    >
      {content}
    </View>
  );
});
Row.displayName = "MessageListRow";

const renderRow = ({ item }: LegendListRenderItemProps<MessageListRow>) => <Row row={item} />;

const keyOf = (row: MessageListRow) => row.key;

// A row reused for another takes one of its kind, which renders the same views, and the list
// estimates a row it hasn't measured from the others of its kind. A person's message with photos
// or files is a kind of its own, several times taller than one with only text. A row never
// changes kind, which would remount it: a reply gains steps and UI as it is written, so replies
// are one kind.
const typeOf = (row: MessageListRow) => {
  if (row.kind === "tail") return "tail";
  const { entry } = row;
  if (!entry.isFromUser) return "assistant";
  const hasAttachments =
    entry.sentAttachments.length > 0 || !!entry.pending?.attachments.length || !!entry.message?.attachments.length;
  return hasAttachments ? "user-attachments" : "user";
};

/**
 * The conversation, laid out by turn: each of the person's questions starts a turn, with the
 * agent's reply under it.
 *
 * - A new question pins to the top of what is visible, and the reply writes out below it without
 *   moving what is on screen. The latest turn is at least as tall as the list.
 * - It opens at its end; older messages load as the person scrolls to its start, and what is on
 *   screen stays in place as they arrive.
 * - A button scrolls back to the latest message when the end is out of view.
 * - The person's question shows at once, and the agent thinks under it until its reply shows
 *   something. The `Footer` slot follows the latest turn.
 *
 * It needs react-native-keyboard-controller, with its `KeyboardProvider` above it.
 */
export const MessageList = (props: MessageListProps) =>
  props.componentFactory ? (
    <ComponentFactoryProvider componentFactory={props.componentFactory}>
      <MessageListContent {...props} />
    </ComponentFactoryProvider>
  ) : (
    <MessageListContent {...props} />
  );

const MessageListContent = ({
  actions = NO_MESSAGE_LIST_ACTIONS,
  bottomInset = 0,
  composerState,
  keyboardOffset,
  markdown,
  showToolCalls = true,
  state,
  ui,
}: MessageListProps) => {
  const { EmptyView, Footer } = useComponentFactory();
  const { hasOlderMessages, isSwitchingBranch, messages: all, ratings, status } = useStateStore(state.state, messageListShown);

  // Every reply's UI reaches its renderer before any row asks for its view, oldest first, whether
  // or not the row is on screen. The rows show again when the host says what one shows changed.
  const uiVersion = useAIUIHostRefresh(ui);
  ui?.receive(all);
  const canShowUI = useMemo(() => (ui ? ui.canShow.bind(ui) : undefined), [ui]);
  const [clock] = useState(() => new AIThinkingClock());
  const { anchorKey, rows } = useMessageListRows({ canShowUI, clock, messages: all, status });
  const answering = isAnswering(status);
  const busy = answering || isSwitchingBranch;

  const latestTurnKey = useMemo(() => rows.find((row) => row.key === anchorKey)?.turnKey, [anchorKey, rows]);
  const turnFloor = useMemo<TurnFloor>(() => ({ heights: new Map(), turnKey: latestTurnKey }), [latestTurnKey]);

  const contextValue = useMemo<ListContextValue>(
    () => ({ clock, offers: { actions, answering, busy, ratings, state }, showToolCalls, turnFloor, ui, uiVersion }),
    [actions, answering, busy, clock, ratings, showToolCalls, state, turnFloor, ui, uiVersion],
  );
  const loadOlder = useCallback(() => state.loadOlderMessages(), [state]);

  return (
    <EditingComposerContext.Provider value={composerState}>
      <ReplyMarkdownProvider options={markdown}>
        <ListContext.Provider value={contextValue}>
          <AIChatList
            anchorKey={anchorKey}
            bottomInset={bottomInset}
            data={rows}
            emptyContent={
              // The footer can say why a first message isn't there, such as an error to retry.
              <>
                <EmptyView />
                <Footer showToolCalls={showToolCalls} state={state} />
              </>
            }
            getItemType={typeOf}
            keyboardOffset={keyboardOffset}
            keyExtractor={keyOf}
            loadOlderMessages={hasOlderMessages ? loadOlder : undefined}
            renderItem={renderRow}
            testID="ai-message-list"
          />
        </ListContext.Provider>
      </ReplyMarkdownProvider>
    </EditingComposerContext.Provider>
  );
};

const styles = StyleSheet.create({
  reply: { gap: 8 },
  row: { paddingHorizontal: primitives.spacingMd },
  tail: { gap: primitives.spacingMd },
});

import type { AIMessage, AIToolCall, MessagePart } from "@stream-io/stream-agents/chat";
import { type ToolCallActions, toolPartView } from "@stream-io/stream-agents/react";
import { StyleSheet, Text, View } from "react-native";

import { useAIIcons } from "../icons";
import { primitives } from "../internal/tokens";
import { StreamingReasoningView } from "../reasoning/StreamingReasoningView";
import { type OtherPartParams, useComponentFactory } from "../session/AgentSessionComponentFactory";
import { useAgentStrings } from "../strings";
import { useAgentTheme } from "../theme";
import { AIToolCallView } from "../tools/AIToolCallView";
import { ToolApprovalCard } from "../tools/ToolApprovalCard";
import { ToolCallsPanel } from "../tools/ToolCallsPanel";
import { SourcesRow } from "./SourcesRow";
import { StreamingMessageView } from "./StreamingMessageView";

export type AIToolCallPartViewProps = {
  readonly call: AIToolCall;
  readonly actions: ToolCallActions;
  /** Whether the call's row shows. Its question, sign-in and a sign-in to retry show either way. */
  readonly showToolCalls?: boolean | undefined;
};

/**
 * A tool call of a reply: its row, then, while it waits for the person here, its question
 * (`ToolApprovalCard`, only with an `approval`) or its sign-in (the `ToolAuthorization` slot).
 */
export const AIToolCallPartView = ({ actions, call, showToolCalls }: AIToolCallPartViewProps) => {
  const { ToolAuthorization } = useComponentFactory();
  const { question, retry, showsRow, signIn } = toolPartView(call, actions, showToolCalls);
  return (
    <View style={styles.tool}>
      {retry ? (
        <ToolCallsPanel onRetryAuthorization={retry} toolCalls={[call]} />
      ) : showsRow ? (
        <AIToolCallView part={call} />
      ) : null}
      {question ? <ToolApprovalCard approval={question.approval} onDecide={question.decide} /> : null}
      {signIn ? (
        <ToolAuthorization
          authorization={signIn.authorization}
          call={call}
          onConnect={signIn.connect}
          onDecline={signIn.decline}
        />
      ) : null}
    </View>
  );
};

/**
 * A part of a reply this version can't show, as a neutral line: the `OtherPart` slot's default,
 * as iOS's `UnsupportedPartView`.
 */
export const UnsupportedPartView = (_: OtherPartParams) => {
  const strings = useAgentStrings();
  const { colors, messageParts } = useAgentTheme();
  const { Info } = useAIIcons();
  return (
    <View style={[styles.unsupported, messageParts?.unsupported?.container]}>
      <Info color={colors.grey} />
      <Text style={[styles.unsupportedText, { color: colors.grey }, messageParts?.unsupported?.text]}>
        {strings.unsupportedStep}
      </Text>
    </View>
  );
};

export type AIMessagePartViewProps = {
  readonly part: MessagePart;
  readonly message: AIMessage;
  readonly actions: ToolCallActions;
  readonly showToolCalls?: boolean | undefined;
  /** Called when the part's text starts or stops being typed out. */
  readonly onWritingChange?: ((isWriting: boolean) => void) | undefined;
};

/**
 * One part of a reply: a round of thinking, a tool call with its question or sign-in, its text,
 * or a page it cites. Its UI is the list's to show, and a part this package does not read goes to
 * the `OtherPart` slot, which says it can't be shown by default.
 */
export const AIMessagePartView = ({ actions, message, onWritingChange, part, showToolCalls }: AIMessagePartViewProps) => {
  const { OtherPart } = useComponentFactory();
  switch (part.type) {
    case "reasoning":
      // A round's id is only unique within its message: a row reused for another reply starts afresh.
      return <StreamingReasoningView part={part} stepKey={`${message.id}:${part.id}`} />;
    case "tool":
      return <AIToolCallPartView actions={actions} call={part.call} showToolCalls={showToolCalls} />;
    case "text":
      return part.text === "" ? null : (
        <StreamingMessageView text={part.text} {...(onWritingChange ? { onWritingChange } : {})} />
      );
    case "source":
      return <SourcesRow sources={[part]} />;
    case "other":
      return <OtherPart message={message} part={part} />;
    default:
      return null;
  }
};

const styles = StyleSheet.create({
  tool: { gap: 8 },
  unsupported: { alignItems: "center", flexDirection: "row", gap: 8 },
  unsupportedText: { flexShrink: 1, fontSize: primitives.typographyFontSizeSm },
});

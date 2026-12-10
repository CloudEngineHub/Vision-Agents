import type { AIMessage, AIToolCall, MessagePart } from "@stream-io/stream-agents/chat";
import { type ToolCallActions, toolPartView } from "@stream-io/stream-agents/react";

import { StreamingReasoningView } from "../reasoning/StreamingReasoningView.js";
import { useComponentFactory } from "../session/AgentSessionComponentFactory.js";
import { AIToolCallView } from "../tools/AIToolCallView.js";
import { ToolApprovalCard } from "../tools/ToolApprovalCard.js";
import { ToolCallsPanel } from "../tools/ToolCallsPanel.js";
import { SourcesRow } from "./SourcesRow.js";
import { StreamingMessageView } from "./StreamingMessageView.js";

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
    <div className="str-agents__message-part__tool">
      {retry ? <ToolCallsPanel onRetryAuthorization={retry} toolCalls={[call]} /> : showsRow && <AIToolCallView part={call} />}
      {question && <ToolApprovalCard approval={question.approval} onDecide={question.decide} />}
      {signIn && (
        <ToolAuthorization authorization={signIn.authorization} call={call} onConnect={signIn.connect} onDecline={signIn.decline} />
      )}
    </div>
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
 * the `OtherPart` slot, which shows nothing by default.
 */
export const AIMessagePartView = ({ actions, message, onWritingChange, part, showToolCalls }: AIMessagePartViewProps) => {
  const { OtherPart } = useComponentFactory();
  switch (part.type) {
    case "reasoning":
      return <StreamingReasoningView part={part} />;
    case "tool":
      return <AIToolCallPartView actions={actions} call={part.call} showToolCalls={showToolCalls} />;
    case "text":
      return part.text === "" ? null : <StreamingMessageView onWritingChange={onWritingChange} text={part.text} />;
    case "source":
      return <SourcesRow sources={[part]} />;
    case "other":
      return <OtherPart message={message} part={part} />;
    default:
      return null;
  }
};

import type { MessagePart } from "@stream-io/stream-agents/chat";
import type { ReactNode } from "react";
import { shownParts, toolCallActions, visibleToolParts } from "@stream-io/stream-agents/react";

import { cx } from "../internal/utils.js";
import { type AssistantMessageParams, useComponentFactory } from "../session/AgentSessionComponentFactory.js";
import { AIMessagePartView } from "./AIMessagePartView.js";
import { SourcesRow } from "./SourcesRow.js";
import { StreamingMessageView } from "./StreamingMessageView.js";

export type AssistantMessageItemProps = AssistantMessageParams & { readonly className?: string | undefined };

/**
 * A reply of the agent's: its parts in the order it has them, rounds of thinking, tool calls with
 * their questions and sign-ins, its text, typed out as it streams in, the UI it wrote, in place of
 * its text when the list shows it, and the pages it cites, then what it sent with it.
 */
export const AssistantMessageItem = ({
  attachments,
  className,
  generatedUI,
  isGenerating,
  message,
  onConnectTool,
  onDecideTool,
  onDeclineAuthorization,
  onRetryAuthorization,
  onWritingChange,
  parts,
  showToolCalls,
  state,
  text,
}: AssistantMessageItemProps) => {
  const { Attachment } = useComponentFactory();
  const actions = toolCallActions(state, { onConnectTool, onDecideTool, onDeclineAuthorization, onRetryAuthorization });
  const showsUI = generatedUI !== undefined && generatedUI !== null;
  // The list holds the reply's actions until its last text is typed out: the last that shows, as
  // an empty one draws nothing.
  let lastText: MessagePart | undefined;
  for (const part of parts) {
    if (part.type === "text" && part.text !== "") {
      lastText = part;
    }
  }
  // Once the reply has words, its calls that are over have done their part: only those still under
  // way, a sign-in to retry, and a failure, which stays in the history to say what went wrong, keep
  // their rows.
  const visibleTools = visibleToolParts(parts, text);
  let hasText = false;
  let hasUI = false;
  const rendered: ReactNode[] = shownParts(parts).map((shown) => {
    if ("sources" in shown) {
      return <SourcesRow key={shown.key} sources={shown.sources} />;
    }
    const { part } = shown;
    if (part.type === "text") {
      hasText = true;
      // The UI the agent wrote shows in place of its words.
      if (showsUI) {
        return null;
      }
    }
    if (part.type === "ui") {
      hasUI = true;
      return showsUI ? (
        <div className="str-agents__assistant-message__ui" key={shown.key}>
          {generatedUI}
        </div>
      ) : null;
    }
    return (
      <div className="str-agents__message-part" data-type={part.type} key={shown.key}>
        <AIMessagePartView
          actions={actions}
          message={message}
          onWritingChange={part === lastText ? onWritingChange : undefined}
          part={part}
          showToolCalls={part.type === "tool" && !visibleTools.has(part) ? false : showToolCalls}
        />
      </div>
    );
  });
  return (
    <div
      aria-busy={isGenerating}
      className={cx("str-agents__assistant-message", isGenerating && "str-agents__assistant-message--generating", className)}
    >
      {rendered}
      {/* A reply whose text is not among its parts shows it after them. */}
      {!hasText && !showsUI && text !== "" && <StreamingMessageView onWritingChange={onWritingChange} text={text} />}
      {showsUI && !hasUI && <div className="str-agents__assistant-message__ui">{generatedUI}</div>}
      {attachments.length > 0 && (
        <div className="str-agents__assistant-message__attachments">
          {attachments.map((attachment, index) => (
            <Attachment attachment={attachment} key={`${index}-${attachment.url ?? ""}`} role="assistant" />
          ))}
        </div>
      )}
    </div>
  );
};

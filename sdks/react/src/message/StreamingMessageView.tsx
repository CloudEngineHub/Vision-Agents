import { useEffect } from "react";
import { useStableCallback, useStreamingMessage } from "@stream-io/stream-agents/react";

import type { AIUIMediaURL } from "../generative-ui/AIUIMedia.js";
import { cx } from "../internal/utils.js";
import { AIMarkdown, type AIMarkdownCodeBlocks } from "../markdown/AIMarkdown.js";

export type StreamingMessageViewProps = {
  /** The text in Markdown. What it gains after it first shows is typed out. */
  readonly text: string;
  readonly codeBlocks?: AIMarkdownCodeBlocks | undefined;
  /** Which images load, as `AIMarkdown`'s `imageUrl`. None by default: each shows as a link. */
  readonly imageUrl?: AIUIMediaURL | undefined;
  /** Called when the text starts or stops being typed out, such as to show what follows it once it is. */
  readonly onWritingChange?: ((isWriting: boolean) => void) | undefined;
  readonly className?: string | undefined;
};

/** A reply's text as Markdown, typed out as it streams in. */
export const StreamingMessageView = ({ className, codeBlocks, imageUrl, onWritingChange, text }: StreamingMessageViewProps) => {
  const { isWriting, streamedMessageText } = useStreamingMessage({ text });
  const reportWriting = useStableCallback((writing: boolean) => onWritingChange?.(writing));
  useEffect(() => {
    reportWriting(isWriting);
  }, [isWriting, reportWriting]);
  // A view that goes while it types, as the reply's UI takes the place of its text, is done.
  useEffect(() => () => reportWriting(false), [reportWriting]);
  return (
    <div className={cx("str-agents__streaming-message", className)}>
      <AIMarkdown codeBlocks={codeBlocks} imageUrl={imageUrl}>
        {streamedMessageText}
      </AIMarkdown>
    </div>
  );
};

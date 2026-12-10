import React, { forwardRef, useEffect, useImperativeHandle, useMemo } from "react";
import { useStableCallback, useStreamingMessage } from "@stream-io/stream-agents/react";

import { AIMarkdown } from "../markdown/AIMarkdown";
import type { MarkdownRules } from "../markdown/types";
import { generateMarkdownText } from "../markdown/utils/generate-markdown-text";
import { useReplyLinkHandler, useReplyMarkdown } from "./ReplyMarkdown";

/** What a `StreamingMessageView`'s ref offers. */
export type StreamingMessageViewRef = {
  /** Shows the whole text at once, such as when the person doesn't want to wait for it. */
  skipAnimation: () => void;
};

export type StreamingMessageViewProps = {
  /** The text in Markdown. What it gains after it first shows is typed out. */
  text: string;
  /** The most lines a paragraph shows. */
  paragraphNumberOfLines?: number;
  /** Rules of `simple-markdown` over the defaults, by name. */
  rules?: MarkdownRules;
  /**
   * Opens a link the person pressed. By default `Linking` opens a web or email link, when the
   * device can, and no other: the agent wrote it, so it must not open another app.
   */
  onLink?: (url: string) => void | Promise<void>;
  /**
   * The milliseconds between steps, for a fixed pace. Without it and `renderingLetterCount`, the
   * text keeps up with what arrives: each new part is typed out within about 0.4 seconds.
   */
  letterInterval?: number;
  /** Called when the text starts or stops being typed out, such as to show what follows it once it is. */
  onWritingChange?: (isWriting: boolean) => void;
  /** The letters typed each step, for a fixed pace. */
  renderingLetterCount?: number;
};

/** A reply's text as Markdown, typed out as it streams in. */
export const StreamingMessageView = forwardRef<StreamingMessageViewRef, StreamingMessageViewProps>(
  (
    {
      text,
      paragraphNumberOfLines: paragraphNumberOfLinesParam,
      rules: rulesParam,
      onLink: onLinkParam,
      letterInterval,
      onWritingChange,
      renderingLetterCount,
    },
    ref,
  ) => {
    // What the `MessageList` around was given, where these props don't say.
    const listMarkdown = useReplyMarkdown();
    const rules = rulesParam ?? listMarkdown?.rules;
    const paragraphNumberOfLines = paragraphNumberOfLinesParam ?? listMarkdown?.paragraphNumberOfLines;
    const markdownText = useMemo(() => generateMarkdownText(text), [text]);

    const { isWriting, skipAnimation, streamedMessageText } = useStreamingMessage({
      text: markdownText ?? "",
      letterInterval,
      renderingLetterCount,
    });
    useImperativeHandle(ref, () => ({ skipAnimation }), [skipAnimation]);
    const reportWriting = useStableCallback((writing: boolean) => onWritingChange?.(writing));
    useEffect(() => {
      reportWriting(isWriting);
    }, [isWriting, reportWriting]);
    // A view that goes while it types, as the reply's UI takes the place of its text, is done.
    useEffect(() => () => reportWriting(false), [reportWriting]);

    const onLink = useReplyLinkHandler(onLinkParam);

    return (
      <AIMarkdown
        onLink={onLink}
        {...(rules ? { rules } : {})}
        {...(paragraphNumberOfLines === undefined ? {} : { paragraphNumberOfLines })}
      >
        {streamedMessageText}
      </AIMarkdown>
    );
  },
);

StreamingMessageView.displayName = "StreamingMessageView";

import { useEffect, useRef, useState } from "react";

import { useStableCallback } from "../internal/hooks.js";

export type UseStreamingMessageProps = {
  readonly text: string;
  /**
   * The milliseconds between steps, for a fixed pace. Without it and `renderingLetterCount`, the
   * text keeps up with what arrives: each new part is typed out within about 0.4 seconds.
   */
  readonly letterInterval?: number | undefined;
  /** The letters typed each step, for a fixed pace. */
  readonly renderingLetterCount?: number | undefined;
};

export type StreamingMessage = {
  /** Whether text is still being typed out, such as to show what follows a reply only once it is. */
  readonly isWriting: boolean;
  /** Shows the whole text at once, such as when the person doesn't want to wait for it. */
  readonly skipAnimation: () => void;
  /** The text typed out so far, with a code fence it is inside closed, so it shows as code. */
  readonly streamedMessageText: string;
};

// How long text that arrives takes to type out, when no fixed pace is given.
const CATCH_UP_MS = 400;
// How often the text steps on when it keeps up with what arrives: about one frame.
const FRAME_MS = 16;

/**
 * `text` typed out as it streams in. Text there from the start, such as a reply loaded from
 * history, shows at once, and so does another text, such as another message's when a list reuses
 * the view: only text added to the end is typed out.
 */
export function useStreamingMessage({ letterInterval, renderingLetterCount, text }: UseStreamingMessageProps): StreamingMessage {
  const [streamedMessageText, setStreamedMessageText] = useState<string>(text);
  const textCursor = useRef<number>(text.length);
  // How much of the text is typed out, to say whether it still is.
  const [typedLength, setTypedLength] = useState(text.length);

  // Another text shows at once, from this render rather than after the old text's.
  const [lastText, setLastText] = useState(text);
  if (text !== lastText) {
    setLastText(text);
    if (!text.startsWith(lastText)) {
      setStreamedMessageText(text);
      setTypedLength(text.length);
    }
  }
  const typedToward = useRef(text);
  const isFixedPace = letterInterval !== undefined || renderingLetterCount !== undefined;

  useEffect(() => {
    const textLength = text.length;
    if (!text.startsWith(typedToward.current)) {
      textCursor.current = textLength;
    }
    typedToward.current = text;
    const step = isFixedPace
      ? (renderingLetterCount ?? 2)
      : Math.max(1, Math.ceil(((textLength - textCursor.current) * FRAME_MS) / CATCH_UP_MS));
    const interval = setInterval(
      () => {
        if (!text || textCursor.current >= textLength) {
          clearInterval(interval);
        }
        const newCursorValue = textCursor.current + step;
        const newText = text.substring(0, newCursorValue);
        textCursor.current += newText.length - textCursor.current;
        // While part of it shows, a fence opened and not yet closed is closed on a line of its own,
        // which is where every Markdown reads a closing fence. All of it shows as written.
        const fences = newText.length < textLength ? (newText.match(/```/g) || []).length : 0;
        const closed = fences % 2 > 0 ? `${newText}${newText.endsWith("\n") ? "" : "\n"}\`\`\`` : newText;
        setStreamedMessageText(closed);
        setTypedLength(textCursor.current);
      },
      isFixedPace ? (letterInterval ?? 0) : FRAME_MS,
    );

    return () => {
      clearInterval(interval);
    };
  }, [isFixedPace, letterInterval, renderingLetterCount, text]);

  const skipAnimation = useStableCallback(() => {
    textCursor.current = text.length;
    setStreamedMessageText(text);
    setTypedLength(text.length);
  });

  return { isWriting: typedLength < text.length, skipAnimation, streamedMessageText };
}

import { useEffect, useRef, useState } from "react";

/** Whether a reply's text was just copied, and what says it was. */
export type CopiedFlag = {
  /** Whether the copy button shows that it copied, for `ms` after the last copy. */
  readonly isCopied: boolean;
  /** Says the text was copied, once the platform's clipboard has it. */
  readonly markCopied: () => void;
};

/**
 * The "copied" state of a reply's copy button: set when the text is copied, cleared `ms` later,
 * and cleared at once when the text changes, as when a list reuses the view for another reply,
 * whose text was not the one copied. The copying itself is the platform's.
 */
export function useCopiedFlag(text: string, ms = 1500): CopiedFlag {
  const [isCopied, setIsCopied] = useState(false);
  const timer = useRef<ReturnType<typeof setTimeout>>(undefined);
  useEffect(() => () => clearTimeout(timer.current), []);
  const [copiedText, setCopiedText] = useState(text);
  if (copiedText !== text) {
    setCopiedText(text);
    setIsCopied(false);
  }
  return {
    isCopied,
    markCopied: () => {
      setIsCopied(true);
      clearTimeout(timer.current);
      timer.current = setTimeout(() => setIsCopied(false), ms);
    },
  };
}

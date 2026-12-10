import { memo, type ReactNode, useEffect, useId, useRef, useState } from "react";
import {
  headingsAsBold,
  type ReasoningStateProps,
  splitReasoningParagraphs,
  useAIThinkingTurn,
  useReasoningState,
  useTextReveal,
} from "@stream-io/stream-agents/react";

import { IconAIReasoning, IconChevronRight } from "../icons.js";
import { cx } from "../internal/utils.js";
import { AIMarkdown } from "../markdown/AIMarkdown.js";
import { useAgentStrings } from "../strings.js";

const ReasoningParagraph = memo(({ text }: { text: string }) => (
  <div className="str-agents__reasoning__paragraph">
    <AIMarkdown>{headingsAsBold(text)}</AIMarkdown>
  </div>
));
ReasoningParagraph.displayName = "ReasoningParagraph";

const ReasoningPanel = ({ id, isLive, maxHeight, text }: { id: string; isLive: boolean; maxHeight: number; text: string }) => {
  const shown = useTextReveal(text, isLive);
  const scrollerRef = useRef<HTMLDivElement>(null);
  // Whether the reader is at the end, so new thoughts keep them there. A finished trace opens at its start.
  const following = useRef(isLive);
  const [overflowing, setOverflowing] = useState(false);
  useEffect(() => {
    const scroller = scrollerRef.current;
    if (!scroller) {
      return;
    }
    setOverflowing(scroller.scrollHeight > scroller.clientHeight + 1);
    if (following.current) {
      scroller.scrollTop = scroller.scrollHeight;
    }
  }, [shown]);
  return (
    <div
      className={cx("str-agents__reasoning__scroller", overflowing && "str-agents__reasoning__scroller--overflowing")}
      id={id}
      onScroll={(event) => {
        const scroller = event.currentTarget;
        following.current = scroller.scrollTop + scroller.clientHeight >= scroller.scrollHeight - 24;
      }}
      ref={scrollerRef}
      style={{ maxHeight }}
      tabIndex={overflowing ? 0 : undefined}
    >
      {splitReasoningParagraphs(shown).map((paragraph, index) => (
        <ReasoningParagraph key={index} text={paragraph} />
      ))}
    </div>
  );
};

/** A round of the model's thinking, as `ReasoningStateProps` takes it; blank lines in its text separate paragraphs. */
export type StreamingReasoningViewProps = Omit<ReasoningStateProps, "stepKey"> & {
  /** How tall the reasoning grows, in pixels, before it scrolls. 260 by default. */
  readonly maxExpandedHeight?: number | undefined;
  /** A note under the open reasoning, such as how long it is kept. */
  readonly footnote?: ReactNode | undefined;
  readonly className?: string | undefined;
};

/**
 * A round of the model's thinking: a header that counts the seconds while it thinks ("Thinking…
 * 7s") and says how long it thought once done ("Thought for 12s"), over the thinking itself,
 * which streams into view while the model thinks and folds away when it is done. Clicking the
 * header opens or folds it. In a `MessageList` that showed the agent thinking, the reply's first
 * round takes over that thinking: its seconds count from when the question was asked.
 */
export const StreamingReasoningView = ({
  className,
  footnote,
  maxExpandedHeight = 260,
  ...props
}: StreamingReasoningViewProps) => {
  const strings = useAgentStrings();
  const panelId = `str-agents__reasoning-${useId()}`;
  const { expanded, isThinking, showsFootnote, summary, text, title, toggle } = useReasoningState(props, strings);

  return (
    <div
      className={cx(
        "str-agents__reasoning",
        isThinking && "str-agents__reasoning--thinking",
        expanded && "str-agents__reasoning--expanded",
        className,
      )}
    >
      <button
        aria-controls={text ? panelId : undefined}
        aria-expanded={expanded}
        className="str-agents__reasoning__header"
        onClick={toggle}
        type="button"
      >
        <span className="str-agents__reasoning__icon">
          <IconAIReasoning />
        </span>
        <span className={cx("str-agents__reasoning__title", isThinking && "str-agents__shimmer")}>{title}</span>
        {summary && !isThinking && !expanded && <span className="str-agents__reasoning__summary">{summary}</span>}
        <span className="str-agents__reasoning__disclosure">
          <IconChevronRight />
        </span>
      </button>
      {text !== "" && (
        // Folding shrinks the panel in place, so what sits below glides up with it.
        <div aria-hidden={!expanded} className="str-agents__reasoning__fold" data-open={expanded}>
          <div className="str-agents__reasoning__fold-inner">
            <ReasoningPanel id={panelId} isLive={isThinking} maxHeight={maxExpandedHeight} text={text} />
            {footnote && showsFootnote && <div className="str-agents__reasoning__footnote">{footnote}</div>}
          </div>
        </div>
      )}
    </div>
  );
};

export type AIThinkingViewProps = {
  /** When the thinking began (`Date.now()`). In a `MessageList`, when the question was asked. */
  readonly since?: number | undefined;
  readonly className?: string | undefined;
};

/**
 * The agent thinking before its reply shows anything: a header that counts the seconds. In a
 * `MessageList`, the reply's first round of thinking takes over its seconds.
 */
export const AIThinkingView = ({ className, since }: AIThinkingViewProps) => {
  const turn = useAIThinkingTurn();
  return (
    <StreamingReasoningView
      className={cx("str-agents__thinking", className)}
      isThinking
      since={since ?? (turn ? turn.clock.start(turn.key) : undefined)}
      text=""
    />
  );
};

import { useEffect, useRef, useState } from "react";

import type { ReasoningPart } from "../../agent-session-state.js";
import { formatMinutesAndSeconds } from "../internal/format.js";
import { useNow } from "../internal/hooks.js";
import type { CoreAgentStrings } from "../strings.js";
import { FINISHED_REASONING_SHOWN_MS, useAIThinkingTurn } from "./thinkingClock.js";

/** Splits reasoning at blank lines. It only grows at its end, so a paragraph's position is a stable identity. */
export function splitReasoningParagraphs(text: string): string[] {
  return text
    .split("\n\n")
    .map((paragraph) => paragraph.trim())
    .filter(Boolean);
}

/** A paragraph of reasoning with its headings as bold lines, since a paragraph of thinking has no document to structure. */
export function headingsAsBold(paragraph: string): string {
  return paragraph
    .split("\n")
    .map((line) => {
      const heading = /^ *#+\s*(.*)$/.exec(line)?.[1]?.trim();
      return heading ? `**${heading}**` : line;
    })
    .join("\n");
}

/** Whether reasoning is open before its reader chooses: while the model thinks, as live reasoning shows; once done, as it starts. */
export function opensByDefault(isThinking: boolean, showsLiveReasoning: boolean, initiallyExpanded: boolean): boolean {
  return isThinking ? showsLiveReasoning : initiallyExpanded;
}

/** The words a reasoning header reads in. */
export type ReasoningTitleStrings = Pick<CoreAgentStrings, "thinking" | "thinkingFor" | "thoughtFor" | "thoughtProcess">;

/**
 * A reasoning header: "Thinking…" for its first second, then the seconds it has thought
 * ("Thinking… 7s"); once done, how long it thought ("Thought for 12s", never under a second), or
 * "Thought process" when that is not known.
 *
 * @param elapsed The seconds the model has been thinking, while it is.
 * @param thought The seconds it thought, once done, if known.
 * @param locale The language the seconds' units are written in: English by default.
 */
export function reasoningTitle(
  strings: ReasoningTitleStrings,
  {
    elapsed,
    isThinking,
    locale,
    thought,
  }: { isThinking: boolean; elapsed: number; thought: number | undefined; locale?: string | undefined },
): string {
  if (isThinking) {
    return elapsed >= 1 ? strings.thinkingFor(formatMinutesAndSeconds(elapsed, locale)) : strings.thinking;
  }
  return thought === undefined
    ? strings.thoughtProcess
    : strings.thoughtFor(formatMinutesAndSeconds(Math.max(1, thought), locale));
}

/**
 * `text` revealed a little at a time as it grows, a sixth of the backlog every frame at 30 fps, as
 * new thoughts arrive about that often. Text that is replaced, or not `animated`, shows at once.
 */
export function useTextReveal(text: string, animated: boolean): string {
  const [shown, setShown] = useState(text);
  const shownRef = useRef(text);
  const targetRef = useRef(text);
  useEffect(() => {
    const grows = animated && text.startsWith(shownRef.current);
    targetRef.current = text;
    if (!grows) {
      shownRef.current = text;
      setShown(text);
      return;
    }
    const timer = setInterval(() => {
      const target = targetRef.current;
      const current = shownRef.current;
      if (current.length >= target.length) {
        clearInterval(timer);
        return;
      }
      let end = current.length + Math.max(1, Math.floor((target.length - current.length) / 6));
      // Never split a surrogate pair.
      const code = target.charCodeAt(end - 1);
      if (code >= 0xd800 && code <= 0xdbff) {
        end += 1;
      }
      shownRef.current = target.slice(0, end);
      setShown(shownRef.current);
    }, 1000 / 30);
    return () => clearInterval(timer);
  }, [animated, text]);
  return shown;
}

/** What a reasoning view is given: a round of the model's thinking, or its parts one by one. */
export type ReasoningStateProps = {
  /** A round of the model's thinking, whose text, summary and duration it shows. */
  readonly part?: ReasoningPart | undefined;
  /** The thinking so far, in place of `part.text`. */
  readonly text?: string | undefined;
  /** Whether the model is still thinking. `part.isStreaming` by default. */
  readonly isThinking?: boolean | undefined;
  /** How long the model thought, in seconds, in place of `part.durationMs`. */
  readonly duration?: number | undefined;
  /** A one-line summary beside the header once done, in place of `part.summary`. */
  readonly summary?: string | undefined;
  /** When the thinking began (`Date.now()`), for a header that counts from before it showed. */
  readonly since?: number | undefined;
  /** Whether the reasoning is open once the model is done. False by default. */
  readonly initiallyExpanded?: boolean | undefined;
  /** Whether the reasoning is open while the model thinks. True by default. */
  readonly showsLiveReasoning?: boolean | undefined;
  /**
   * Which round this is, across a conversation: when it changes, the state starts afresh, as for
   * another reply's round when a list reuses the view. `part.id` by default.
   */
  readonly stepKey?: string | undefined;
};

/** What a reasoning view shows, and what its header does. */
export type ReasoningState = {
  /** The thinking, from the props or the round. */
  readonly text: string;
  readonly isThinking: boolean;
  /** The one-line summary, if any. */
  readonly summary: string | undefined;
  /** The header's words, as `reasoningTitle` writes them. */
  readonly title: string;
  /**
   * Whether the reasoning is open. Live reasoning is open before any of it arrives, but there is
   * nothing to show until then, so this is false while the text is empty.
   */
  readonly expanded: boolean;
  /** Opens or folds the reasoning, as the reader chose by pressing the header. */
  readonly toggle: () => void;
  /** Whether a footnote shows under the open reasoning: once done, when the reader opened it or it opens by itself. */
  readonly showsFootnote: boolean;
  /** Whether a view mounted for the round now would start open, with something to show. */
  readonly opensAtFirst: boolean;
  /** The round this state is for, to key effects that start again with each round. */
  readonly step: string | undefined;
  /**
   * Whether this render is still for the round shown before: the state has started afresh for the
   * new one and renders again at once, so nothing should follow from this render's values.
   */
  readonly isNewStep: boolean;
};

/**
 * The state of a reasoning view: its header's words, which count the seconds while the model
 * thinks and say how long it thought once done, and whether the thinking is open, which it is
 * while the model thinks and is not once done, until the reader chooses.
 *
 * In a `MessageList` that showed the agent thinking, the reply's first round takes over that
 * thinking (`useAIThinkingTurn`): its seconds count from when the question was asked, and a
 * first round that arrived done, with the answer, opens for a moment to show its thinking before
 * it folds, since the model sent none of it while it thought.
 *
 * Another round (`stepKey`) starts everything afresh, as a view mounted for it would.
 *
 * @param locale The language the header's seconds are written in: English by default.
 */
export function useReasoningState(
  props: ReasoningStateProps,
  strings: ReasoningTitleStrings,
  locale?: string,
): ReasoningState {
  const { initiallyExpanded = false, part, showsLiveReasoning = true, since } = props;
  const turn = useAIThinkingTurn();
  const text = props.text ?? part?.text ?? part?.summary ?? "";
  const isThinking = props.isThinking ?? part?.isStreaming ?? false;
  const ownDuration = props.duration ?? (part?.durationMs !== undefined ? part.durationMs / 1000 : undefined);
  const summary = props.summary ?? part?.summary;

  // The turn whose thinking this round takes over, when it is the first round of a turn that was
  // seen thinking.
  const thinkingTurn =
    part && turn && turn.firstStepId === part.id && turn.clock.start(turn.key) !== undefined ? turn : undefined;
  const clock = thinkingTurn?.clock;
  const turnKey = thinkingTurn?.key;
  useEffect(() => {
    if (isThinking && clock && turnKey !== undefined) {
      clock.firstStepStreams(turnKey);
    }
  }, [clock, isThinking, turnKey]);

  const opensFirst = () => opensByDefault(isThinking, showsLiveReasoning, initiallyExpanded);
  const showsWhenFinished = () =>
    !isThinking && text !== "" && !!thinkingTurn && thinkingTurn.clock.showsFirstStep(thinkingTurn.key);

  // What the reader chose by pressing the header. Until they do, the reasoning is open while the
  // model thinks and folded once it is done.
  const [choice, setChoice] = useState<boolean | null>(null);
  const [open, setOpen] = useState(opensFirst);
  const [thinkingSince, setThinkingSince] = useState(() => since ?? Date.now());
  const [thoughtFor, setThoughtFor] = useState<number>();
  const [showsFinished, setShowsFinished] = useState(showsWhenFinished);
  const wasThinking = useRef(isThinking);

  // Another round: everything above starts again from it, as a view mounted for it would.
  const stepKey = props.stepKey ?? part?.id;
  const [shownStep, setShownStep] = useState(stepKey);
  const isNewStep = shownStep !== stepKey;
  if (isNewStep) {
    setShownStep(stepKey);
    setChoice(null);
    setOpen(opensFirst());
    setThinkingSince(since ?? Date.now());
    setThoughtFor(undefined);
    setShowsFinished(showsWhenFinished());
    wasThinking.current = isThinking;
  }

  useEffect(() => {
    if (!showsFinished) {
      return;
    }
    setOpen(true);
    const timer = setTimeout(() => setOpen(false), FINISHED_REASONING_SHOWN_MS);
    return () => clearTimeout(timer);
  }, [showsFinished, shownStep]);

  useEffect(() => {
    if (wasThinking.current === isThinking) {
      return;
    }
    wasThinking.current = isThinking;
    if (isThinking) {
      setThinkingSince(Date.now());
    } else {
      if (clock && turnKey !== undefined) {
        clock.firstStepDone(turnKey, ownDuration);
      }
      setThoughtFor(Math.max(ownDuration ?? 0, (Date.now() - thinkingSince) / 1000));
    }
    setOpen(choice ?? opensByDefault(isThinking, showsLiveReasoning, initiallyExpanded));
  }, [choice, clock, initiallyExpanded, isThinking, ownDuration, showsLiveReasoning, thinkingSince, turnKey]);

  const start = since ?? (thinkingTurn ? thinkingTurn.clock.start(thinkingTurn.key) : undefined);
  const now = useNow(isThinking);
  const elapsed = Math.max(ownDuration ?? 0, (now - (start ?? thinkingSince)) / 1000);
  const measured =
    !isThinking && thinkingTurn ? thinkingTurn.clock.durationOfFirstStep(thinkingTurn.key, ownDuration) : undefined;
  const expanded = open && text !== "";

  return {
    text,
    isThinking,
    summary,
    title: reasoningTitle(strings, { elapsed, isThinking, locale, thought: measured ?? ownDuration ?? thoughtFor }),
    expanded,
    toggle: () => {
      setChoice(!expanded);
      setOpen(!expanded);
    },
    showsFootnote: !isThinking && (choice === true || initiallyExpanded),
    opensAtFirst: opensFirst() && text !== "",
    step: shownStep,
    isNewStep,
  };
}

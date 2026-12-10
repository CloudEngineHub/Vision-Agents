import assert from "node:assert/strict";
import { afterEach, beforeEach, describe, it, mock } from "node:test";
import { act } from "react";

import type { ReasoningPart } from "../src/agent-session-state.js";
import {
  AIThinkingClock,
  AIThinkingTurnContext,
  coreAgentStrings,
  headingsAsBold,
  type ReasoningState,
  type ReasoningStateProps,
  splitReasoningParagraphs,
  useReasoningState,
  useTextReveal,
} from "../src/react.js";
import { opensByDefault, reasoningTitle } from "../src/react/reasoning/reasoning.js";
import { hooked } from "./hooked.js";
import { mounted } from "./mounted.js";

/** Runs `change` and what React does for it, at once. */
const acting = (change: () => void): void => {
  const globals = globalThis as Record<string, unknown>;
  globals["IS_REACT_ACT_ENVIRONMENT"] = true;
  try {
    act(change);
  } finally {
    globals["IS_REACT_ACT_ENVIRONMENT"] = false;
  }
};

/** Moves the clock on by `ms`, with what React does for the timers that fire, at once. */
const tick = (ms: number): void => acting(() => mock.timers.tick(ms));

const round = (fields: Partial<ReasoningPart> = {}): ReasoningPart => ({
  type: "reasoning",
  id: "r1",
  text: "The whole thought",
  summary: undefined,
  isStreaming: false,
  durationMs: 2_000,
  ...fields,
});

const thoughts = "First thought.\n\n## Plan\nSecond thought.";

describe("reasoning text", () => {
  it("splits at blank lines, trimmed, without empty paragraphs", () => {
    assert.deepEqual(splitReasoningParagraphs(" One.\n\n\n\nTwo\nlines. \n\n"), ["One.", "Two\nlines."]);
    assert.deepEqual(splitReasoningParagraphs(""), []);
  });

  it("shows a heading as a bold line, and leaves other lines alone", () => {
    assert.equal(headingsAsBold("## Plan\nSecond thought.\n  ### Then \n#"), "**Plan**\nSecond thought.\n**Then**\n#");
  });

  it("is open while the model thinks as live reasoning shows, and once done as it starts", () => {
    assert.deepEqual(
      [opensByDefault(true, true, false), opensByDefault(true, false, true), opensByDefault(false, true, false), opensByDefault(false, false, true)],
      [true, false, false, true],
    );
  });

  it("titles the header by how long the model has thought or thought, in short", () => {
    const title = (isThinking: boolean, elapsed: number, thought?: number) =>
      reasoningTitle(coreAgentStrings, { elapsed, isThinking, thought });
    assert.deepEqual(
      [title(true, 0.4), title(true, 7.2), title(true, 65), title(false, 0, 12), title(false, 0, 0.2), title(false, 3)],
      ["Thinking…", "Thinking… 7s", "Thinking… 1m 5s", "Thought for 12s", "Thought for 1s", "Thought process"],
    );
  });

  it("writes the header's seconds in the locale it is given, and in English without one", () => {
    assert.deepEqual(
      [
        reasoningTitle(coreAgentStrings, { elapsed: 65, isThinking: true, locale: "de-DE", thought: undefined }),
        reasoningTitle(coreAgentStrings, { elapsed: 0, isThinking: false, locale: "de-DE", thought: 12 }),
        reasoningTitle(coreAgentStrings, { elapsed: 0, isThinking: false, locale: undefined, thought: 12 }),
      ],
      ["Thinking… 1 Min. 5 Sek.", "Thought for 12 Sek.", "Thought for 12s"],
    );
  });
});

describe("useTextReveal", () => {
  beforeEach(() => mock.timers.enable({ apis: ["setInterval"] }));
  afterEach(() => mock.timers.reset());

  it("reveals text that grows a sixth of the backlog a frame, and shows other text at once", async () => {
    const view = hooked(({ text, animated }: { text: string; animated: boolean }) => useTextReveal(text, animated), {
      text: "",
      animated: true,
    });
    view.rerender({ text: "x".repeat(60), animated: true });
    tick(1000 / 30);
    assert.equal(view.current.length, 10);
    tick(1000);
    assert.equal(view.current, "x".repeat(60));

    view.rerender({ text: "Replaced", animated: true });
    assert.equal(view.current, "Replaced");
    view.rerender({ text: "Replaced, and more", animated: false });
    assert.equal(view.current, "Replaced, and more");
    await view.unmount();
  });

  it("never splits a surrogate pair", async () => {
    const view = hooked(({ text }: { text: string }) => useTextReveal(text, true), { text: "" });
    view.rerender({ text: "a😀bcdefghij" });
    tick(1000 / 30);
    // A sixth of 12 code units is 2, which would end inside the emoji.
    assert.equal(view.current, "a😀");
    await view.unmount();
  });
});

describe("useReasoningState", () => {
  beforeEach(() => mock.timers.enable({ apis: ["setInterval", "setTimeout", "Date"], now: 100_000 }));
  afterEach(() => mock.timers.reset());

  const reasoning = (props: ReasoningStateProps) =>
    hooked((given: ReasoningStateProps) => useReasoningState(given, coreAgentStrings), props);
  const toggle = (view: { current: ReasoningState }) => acting(() => view.current.toggle());

  it("counts the seconds while thinking, open, then folds when done, saying for how long", async () => {
    const view = reasoning({ isThinking: true, text: thoughts });
    assert.deepEqual([view.current.title, view.current.expanded], ["Thinking…", true]);
    tick(7_000);
    assert.equal(view.current.title, "Thinking… 7s");

    view.rerender({ duration: 12, isThinking: false, summary: "Planned the day", text: thoughts });
    assert.deepEqual([view.current.title, view.current.expanded, view.current.summary], ["Thought for 12s", false, "Planned the day"]);
    await view.unmount();
  });

  it("is folded, with nothing to show, while live reasoning has no text yet", async () => {
    const view = reasoning({ isThinking: true, text: "" });
    assert.equal(view.current.expanded, false);
    view.rerender({ isThinking: true, text: "Hm." });
    assert.equal(view.current.expanded, true);
    await view.unmount();
  });

  it("opens and folds as its reader chooses, and keeps their choice once the model is done", async () => {
    const view = reasoning({ isThinking: false, text: thoughts });
    assert.equal(view.current.expanded, false);
    toggle(view);
    assert.equal(view.current.expanded, true);

    view.rerender({ isThinking: true, text: `${thoughts}\n\nMore.` });
    view.rerender({ isThinking: false, text: `${thoughts}\n\nMore.` });
    assert.equal(view.current.expanded, true);
    toggle(view);
    assert.equal(view.current.expanded, false);
    await view.unmount();
  });

  it("says how long it watched the model think when the reply gives no duration", async () => {
    const view = reasoning({ isThinking: true, text: thoughts });
    tick(4_000);
    view.rerender({ isThinking: false, text: thoughts });
    assert.equal(view.current.title, "Thought for 4s");
    await view.unmount();
  });

  it("reads a round of a reply: its text, how long it thought, and its summary, under what it is handed", async () => {
    const view = reasoning({ part: round({ summary: "Checked fares" }) });
    assert.deepEqual([view.current.text, view.current.title, view.current.summary], ["The whole thought", "Thought for 2s", "Checked fares"]);
    view.rerender({ part: round({ isStreaming: true, text: "" }), text: "The live thought" });
    assert.deepEqual([view.current.text, view.current.isThinking], ["The live thought", true]);
    await view.unmount();
  });

  it("counts from when the thinking began, not from when it showed, and says Thought process for an unknown length", async () => {
    const view = reasoning({ isThinking: true, since: Date.now() - 5_000, text: "" });
    assert.equal(view.current.title, "Thinking… 5s");
    view.rerender({ part: round({ id: "r2", durationMs: undefined }) });
    assert.equal(view.current.title, "Thought process");
    await view.unmount();
  });

  it("shows a footnote once done, only when its reader opened it or it starts open", async () => {
    const view = reasoning({ isThinking: false, text: thoughts });
    assert.equal(view.current.showsFootnote, false);
    toggle(view);
    assert.equal(view.current.showsFootnote, true);
    const open = reasoning({ initiallyExpanded: true, isThinking: false, text: thoughts });
    assert.deepEqual([open.current.showsFootnote, open.current.expanded, open.current.opensAtFirst], [true, true, true]);
    // Taken down in the reverse order, as each puts back the document it found.
    await open.unmount();
    await view.unmount();
  });

  it("starts afresh for another round, as when a list reuses the view, and keeps its reader's choice within one", async () => {
    const view = reasoning({ part: round({ text: "First", durationMs: 3_000 }), stepKey: "m1:r1" });
    toggle(view);
    assert.equal(view.current.expanded, true);

    // The same round id in another message is another round: folded until its reader opens it.
    view.rerender({ part: round({ text: "Second", durationMs: 3_000 }), stepKey: "m2:r1" });
    assert.deepEqual([view.current.expanded, view.current.step, view.current.isNewStep], [false, "m2:r1", false]);
    // The render for the round shown before said so, and nothing followed from it.
    assert.ok(view.results.some((result) => result.isNewStep && result.step === "m1:r1"));

    toggle(view);
    view.rerender({ part: round({ text: "Second, longer", durationMs: 3_000 }), stepKey: "m2:r1" });
    assert.equal(view.current.expanded, true);

    // Without a key, the round's id tells rounds apart.
    view.rerender({ part: round({ id: "r2", text: "Third", durationMs: 3_000 }) });
    assert.equal(view.current.expanded, false);
    await view.unmount();
  });

  it("takes over the turn's thinking: a first round that arrived done shows its thinking, then folds", async () => {
    const clock = new AIThinkingClock();
    clock.update("q1", true, false, false, Date.now() - 9_000);
    const states: ReasoningState[] = [];
    function Round({ part }: { part: ReasoningPart }) {
      states.push(useReasoningState({ part }, coreAgentStrings));
      return null;
    }
    const view = mounted(
      <AIThinkingTurnContext.Provider value={{ clock, firstStepId: "r1", key: "q1" }}>
        <Round part={round({ durationMs: 1_000 })} />
      </AIThinkingTurnContext.Provider>,
    );
    const current = () => states[states.length - 1] as ReasoningState;
    // It thought for as long as the turn was seen thinking, not for its own second.
    assert.deepEqual([current().title, current().expanded], ["Thought for 9s", true]);
    tick(1_600);
    assert.equal(current().expanded, false);
    await view.unmount();
  });
});

describe("AIThinkingClock", () => {
  it("times a turn from when it is first seen thinking, and the first round that streamed until it is done", () => {
    const clock = new AIThinkingClock();
    clock.update(undefined, true, false, false, 0);
    clock.update("q1", false, false, false, 0);
    assert.equal(clock.start("q1"), undefined);
    clock.update("q1", true, false, false, 1_000);
    clock.update("q1", true, false, false, 2_000);
    assert.equal(clock.start("q1"), 1_000);

    clock.firstStepStreams("q1");
    assert.equal(clock.durationOfFirstStep("q1", 3, 9_000), 3);
    assert.equal(clock.showsFirstStep("q1"), false);
    clock.firstStepDone("q1", 2, 6_000);
    assert.equal(clock.durationOfFirstStep("q1", 2, 9_000), 5);
  });

  it("lets a first round that arrives done with the reply show its thinking, only right after the turn stops", () => {
    const clock = new AIThinkingClock();
    clock.update("q1", true, false, false, 0);
    assert.equal(clock.showsFirstStep("q1", 4_000), true);
    clock.update("q1", false, true, true, 4_000);
    assert.equal(clock.durationOfFirstStep("q1", undefined, 9_000), 4);
    assert.equal(clock.showsFirstStep("q1", 4_500), true);
    assert.equal(clock.showsFirstStep("q1", 5_000), false);
    assert.equal(clock.showsFirstStep("q2", 4_500), false);
  });

  it("starts a turn afresh when its replies were taken away and it thinks again", () => {
    const clock = new AIThinkingClock();
    clock.update("q1", true, false, false, 0);
    clock.update("q1", false, true, true, 1_000);
    clock.update("q1", true, false, false, 5_000);
    assert.equal(clock.start("q1"), 5_000);
  });
});

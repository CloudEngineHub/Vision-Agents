import type { ReasoningPart } from "@stream-io/stream-agents/chat";
import { act } from "react";
import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";

import { AIThinkingView, StreamingReasoningView } from "../src/index.js";
import { click, render } from "./render.js";

const header = (container: HTMLElement) => container.querySelector<HTMLButtonElement>(".str-agents__reasoning__header")!;
const title = (container: HTMLElement) => container.querySelector(".str-agents__reasoning__title")?.textContent;
const summary = (container: HTMLElement) => container.querySelector(".str-agents__reasoning__summary")?.textContent;

const thoughts = "First thought.\n\n## Plan\nSecond thought.";

const round = (fields: Partial<ReasoningPart> = {}): ReasoningPart => ({
  type: "reasoning",
  id: "r1",
  text: "The whole thought",
  summary: undefined,
  isStreaming: false,
  durationMs: 2_000,
  ...fields,
});

describe("StreamingReasoningView", () => {
  beforeEach(() => {
    vi.useFakeTimers();
  });
  afterEach(() => {
    vi.useRealTimers();
  });

  it("counts the seconds while thinking, open, then folds when done, saying for how long and in short", () => {
    const { container, rerender } = render(<StreamingReasoningView isThinking text={thoughts} />);
    expect(header(container).getAttribute("aria-expanded")).toBe("true");
    expect(title(container)).toBe("Thinking…");

    act(() => vi.advanceTimersByTime(7_000));
    expect(title(container)).toBe("Thinking… 7s");

    rerender(<StreamingReasoningView duration={12} isThinking={false} summary="Planned the day" text={thoughts} />);
    expect(title(container)).toBe("Thought for 12s");
    expect(header(container).getAttribute("aria-expanded")).toBe("false");
    expect(summary(container)).toBe("Planned the day");
  });

  it("opens and folds on the header, hiding the summary while open", () => {
    const { container } = render(<StreamingReasoningView duration={3} isThinking={false} summary="Checked fares" text={thoughts} />);

    click(header(container));
    expect(header(container).getAttribute("aria-expanded")).toBe("true");
    expect(summary(container)).toBeUndefined();
    const panel = document.getElementById(header(container).getAttribute("aria-controls")!);
    expect(panel?.textContent).toContain("Second thought.");

    click(header(container));
    expect(header(container).getAttribute("aria-expanded")).toBe("false");
    expect(summary(container)).toBe("Checked fares");
  });

  it("keeps the reader's choice to keep it open once the model is done", () => {
    const { container, rerender } = render(<StreamingReasoningView isThinking={false} text={thoughts} />);
    click(header(container));

    rerender(<StreamingReasoningView isThinking text={`${thoughts}\n\nMore.`} />);
    rerender(<StreamingReasoningView isThinking={false} text={`${thoughts}\n\nMore.`} />);
    expect(header(container).getAttribute("aria-expanded")).toBe("true");
  });

  it("says how long it watched the model think when the reply gives no duration", () => {
    const { container, rerender } = render(<StreamingReasoningView isThinking text={thoughts} />);
    act(() => vi.advanceTimersByTime(3_000));

    rerender(<StreamingReasoningView isThinking={false} text={thoughts} />);
    expect(title(container)).toBe("Thought for 3s");
  });

  it("shows a heading in the thinking as a bold line", () => {
    const { container } = render(<StreamingReasoningView isThinking text={thoughts} />);

    expect([...container.querySelectorAll("strong")].map((bold) => bold.textContent)).toEqual(["Plan"]);
    expect(container.querySelector("h1, h2, h3")).toBeNull();
  });

  it("shows a round of a reply: its text, and how long it thought", () => {
    const { container } = render(<StreamingReasoningView initiallyExpanded part={round()} />);

    expect(title(container)).toBe("Thought for 2s");
    expect(header(container).getAttribute("aria-expanded")).toBe("true");
    expect(container.querySelector(".str-agents__reasoning__scroller")?.textContent).toBe("The whole thought");
  });

  it("prefers the text it is handed over the round's own", () => {
    const { container } = render(<StreamingReasoningView initiallyExpanded part={round()} text="The live thought" />);

    expect(container.querySelector(".str-agents__reasoning__scroller")?.textContent).toBe("The live thought");
  });

  it("counts from when the thinking began, not from when it showed", () => {
    const { container } = render(<StreamingReasoningView isThinking since={Date.now() - 5_000} text="" />);

    expect(title(container)).toBe("Thinking… 5s");
  });

  it("says Thought process for a finished round of unknown length", () => {
    const { container } = render(<StreamingReasoningView part={round({ durationMs: undefined })} />);

    expect(title(container)).toBe("Thought process");
  });

  it("shows the footnote only once the reader opens the finished thinking", () => {
    const { container } = render(<StreamingReasoningView footnote="Kept for 30 days" isThinking={false} text={thoughts} />);
    expect(container.textContent).not.toContain("Kept for 30 days");

    click(header(container));
    expect(container.querySelector(".str-agents__reasoning__footnote")?.textContent).toBe("Kept for 30 days");
  });

  it("starts afresh for another round, as when a list reuses the view", () => {
    const { container, rerender } = render(<StreamingReasoningView part={round({ text: "First", durationMs: 3_000 })} />);
    click(header(container));
    expect(header(container).getAttribute("aria-expanded")).toBe("true");

    // Another round: folded until its reader opens it.
    rerender(<StreamingReasoningView part={round({ id: "r2", text: "Second", durationMs: 3_000 })} />);
    expect(header(container).getAttribute("aria-expanded")).toBe("false");

    // While the round stays the same, what its reader chose stays too.
    click(header(container));
    rerender(<StreamingReasoningView part={round({ id: "r2", text: "Second, longer", durationMs: 3_000 })} />);
    expect(header(container).getAttribute("aria-expanded")).toBe("true");
  });
});

describe("AIThinkingView", () => {
  it("says Thinking… with nothing to open", () => {
    const { container } = render(<AIThinkingView />);

    expect(title(container)).toBe("Thinking…");
    expect(header(container).getAttribute("aria-expanded")).toBe("false");
    expect(header(container).hasAttribute("aria-controls")).toBe(false);
    expect(container.querySelector(".str-agents__reasoning__fold")).toBeNull();
  });
});

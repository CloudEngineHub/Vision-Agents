import { act } from "react";
import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";

import { StreamingMessageView } from "../src/index.js";
import { render } from "./render.js";

const shown = (container: HTMLElement) => container.querySelector(".str-agents__streaming-message")?.textContent ?? "";

const advance = (ms: number) => act(() => vi.advanceTimersByTime(ms));

describe("StreamingMessageView", () => {
  beforeEach(() => {
    vi.useFakeTimers();
  });
  afterEach(() => {
    vi.useRealTimers();
  });

  it("shows text there from the start at once", () => {
    const { container } = render(<StreamingMessageView text="A reply loaded from history" />);

    expect(shown(container)).toBe("A reply loaded from history");
  });

  it("types a trickle of appended text a letter a frame", () => {
    const { container, rerender } = render(<StreamingMessageView text="Hello" />);
    rerender(<StreamingMessageView text="Hello world" />);

    advance(16 * 2);
    expect(shown(container)).toBe("Hello w");
    advance(16 * 4);
    expect(shown(container)).toBe("Hello world");
  });

  it("writes a long chunk in about 400ms, however long it is", () => {
    const chunk = "word ".repeat(300);
    const { container, rerender } = render(<StreamingMessageView text="" />);
    rerender(<StreamingMessageView text={chunk} />);

    advance(16);
    // The first frame writes a share of the backlog, not a fixed few letters.
    expect(shown(container).length).toBeGreaterThan(30);
    expect(shown(container).length).toBeLessThan(chunk.trimEnd().length);
    advance(400);
    expect(shown(container)).toBe(chunk.trimEnd());
  });

  it("speeds up to catch up with text that keeps arriving while it types", () => {
    const { container, rerender } = render(<StreamingMessageView text="" />);
    rerender(<StreamingMessageView text={"a".repeat(100)} />);
    advance(16 * 5);
    rerender(<StreamingMessageView text={"a".repeat(1100)} />);

    advance(400);
    expect(shown(container)).toBe("a".repeat(1100));
  });

  it("shows a shorter text that replaces it at once, in full", () => {
    const { container, rerender } = render(<StreamingMessageView text="A long answer that was cut off" />);
    rerender(<StreamingMessageView text="Retry" />);

    expect(shown(container)).toBe("Retry");
    rerender(<StreamingMessageView text="Retry it" />);
    advance(16 * 3);
    expect(shown(container)).toBe("Retry it");
  });

  it("reports when it starts and stops typing", () => {
    const writing: boolean[] = [];
    const onWritingChange = (isWriting: boolean) => void writing.push(isWriting);
    const { rerender } = render(<StreamingMessageView onWritingChange={onWritingChange} text="Hi" />);
    rerender(<StreamingMessageView onWritingChange={onWritingChange} text="Hi there, friend" />);
    advance(400);

    expect(writing).toEqual([false, true, false]);
  });

  it("reports it stopped typing when it goes while it types", () => {
    const writing: boolean[] = [];
    const onWritingChange = (isWriting: boolean) => void writing.push(isWriting);
    const { rerender, unmount } = render(<StreamingMessageView onWritingChange={onWritingChange} text="Hi" />);
    rerender(<StreamingMessageView onWritingChange={onWritingChange} text="Hi there, friend" />);
    unmount();

    expect(writing).toEqual([false, true, false]);
  });

  it("shows another text of the same length at once, rather than typing it from where the last stopped", () => {
    const { container, rerender } = render(<StreamingMessageView text="" />);
    rerender(<StreamingMessageView text="First answer" />);
    advance(16 * 3);
    rerender(<StreamingMessageView text="Other answer" />);

    expect(shown(container)).toBe("Other answer");
  });

  it("renders what it typed as Markdown", () => {
    const { container } = render(<StreamingMessageView text={"**Ohrid** first, then `Struga`"} />);

    expect(container.querySelector("strong")?.textContent).toBe("Ohrid");
    expect(container.querySelector("code.str-agents__code")?.textContent).toBe("Struga");
  });
});

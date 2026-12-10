import type { MessageRating } from "@stream-io/stream-agents/chat";
import { act, useState } from "react";
import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";

import { type AIReplyActions, AIReplyActionsView } from "../src/index.js";
import { reply } from "./fixtures.js";
import { byLabel, click, queryByLabel, render } from "./render.js";

const message = reply("r1", "The answer");

const actions = (fields: Partial<AIReplyActions> = {}): AIReplyActions => ({
  rating: undefined,
  onRegenerate: undefined,
  onRate: undefined,
  branch: undefined,
  ...fields,
});

const view = (replyActions: AIReplyActions | undefined = undefined, text = "The answer") => (
  <AIReplyActionsView actions={replyActions} isLatestReply message={message} text={text} />
);

const flush = () => act(() => vi.advanceTimersByTimeAsync(0));

// The browser's share sheet, as a fixture: it records what it was handed, and ends as told.
const installShare = (ending: () => Promise<void> = () => Promise.resolve()) => {
  const shared: ShareData[] = [];
  Object.defineProperty(navigator, "share", {
    configurable: true,
    value: (data: ShareData) => {
      shared.push(data);
      return ending();
    },
  });
  return shared;
};

describe("AIReplyActionsView", () => {
  beforeEach(async () => {
    vi.useFakeTimers();
    await navigator.clipboard.writeText("before");
  });
  afterEach(() => {
    vi.useRealTimers();
    Reflect.deleteProperty(navigator, "share");
  });

  it("copies the reply, says so for a moment, then offers to copy again", async () => {
    const { container } = render(view());

    click(byLabel(container, "Copy"));
    await flush();
    expect(await navigator.clipboard.readText()).toBe("The answer");
    expect(queryByLabel(container, "Copied")).toBeDefined();

    await act(() => vi.advanceTimersByTimeAsync(1_500));
    expect(queryByLabel(container, "Copied")).toBeUndefined();
    expect(queryByLabel(container, "Copy")).toBeDefined();
  });

  it("forgets it copied once the view shows another reply", async () => {
    const { container, rerender } = render(view());
    click(byLabel(container, "Copy"));
    await flush();
    expect(queryByLabel(container, "Copied")).toBeDefined();

    rerender(view(undefined, "Another answer"));
    expect(queryByLabel(container, "Copied")).toBeUndefined();
    expect(queryByLabel(container, "Copy")).toBeDefined();
  });

  it("offers no Copy or Share for a reply without text, and nothing at all with nothing to offer", () => {
    const { container, rerender } = render(view(actions({ onRegenerate: () => undefined }), " "));
    expect(queryByLabel(container, "Copy")).toBeUndefined();
    expect(queryByLabel(container, "Share")).toBeUndefined();
    expect(queryByLabel(container, "Regenerate")).toBeDefined();

    rerender(view(undefined, ""));
    expect(container.querySelector('[role="toolbar"]')).toBeNull();
  });

  it("copies through a selection where the browser has no clipboard API, leaving nothing behind", async () => {
    const copied: (string | undefined)[] = [];
    // Shadows the page's clipboard until deleted.
    Object.defineProperty(navigator, "clipboard", { configurable: true, value: undefined });
    Object.defineProperty(document, "execCommand", {
      configurable: true,
      value: (command: string) => {
        copied.push(command === "copy" ? document.querySelector<HTMLTextAreaElement>("textarea[readonly]")?.value : undefined);
        return true;
      },
    });
    try {
      const { container } = render(view());
      click(byLabel(container, "Copy"));
      await flush();

      expect(copied).toEqual(["The answer"]);
      expect(document.querySelector("textarea[readonly]")).toBeNull();
      expect(queryByLabel(container, "Copied")).toBeDefined();
    } finally {
      Reflect.deleteProperty(navigator, "clipboard");
      Reflect.deleteProperty(document, "execCommand");
    }
  });

  it("shares with the system share sheet, without copying", async () => {
    const shared = installShare();
    const { container } = render(view());

    click(byLabel(container, "Share"));
    await flush();

    expect(shared).toEqual([{ text: "The answer" }]);
    expect(await navigator.clipboard.readText()).toBe("before");
  });

  it("copies when the browser has no share sheet", async () => {
    const { container } = render(view());

    click(byLabel(container, "Share"));
    await flush();

    expect(await navigator.clipboard.readText()).toBe("The answer");
  });

  it("does not copy when the person closes the share sheet, but does when sharing fails", async () => {
    installShare(() => Promise.reject(new DOMException("Share canceled", "AbortError")));
    const { container } = render(view());
    click(byLabel(container, "Share"));
    await flush();
    expect(await navigator.clipboard.readText()).toBe("before");

    installShare(() => Promise.reject(new DOMException("Not allowed", "NotAllowedError")));
    click(byLabel(container, "Share"));
    await flush();
    expect(await navigator.clipboard.readText()).toBe("The answer");
  });

  it("rates, and takes a rating back", () => {
    const Rated = () => {
      const [rating, setRating] = useState<MessageRating | undefined>(undefined);
      return view(actions({ rating, onRate: (next) => setRating(next ?? undefined) }));
    };
    const { container } = render(<Rated />);
    const pressed = () => [byLabel(container, "Good response"), byLabel(container, "Bad response")].map((button) => button.getAttribute("aria-pressed"));
    expect(pressed()).toEqual(["false", "false"]);

    click(byLabel(container, "Bad response"));
    expect(pressed()).toEqual(["false", "true"]);
    click(byLabel(container, "Good response"));
    expect(pressed()).toEqual(["true", "false"]);
    click(byLabel(container, "Good response"));
    expect(pressed()).toEqual(["false", "false"]);
  });

  it("offers to regenerate and rate only as its actions do", () => {
    const regenerated: string[] = [];
    const { container, rerender } = render(view());
    expect(queryByLabel(container, "Regenerate")).toBeUndefined();
    expect(queryByLabel(container, "Good response")).toBeUndefined();

    rerender(view(actions({ onRegenerate: () => regenerated.push("r1") })));
    click(byLabel(container, "Regenerate"));
    expect(regenerated).toEqual(["r1"]);
    expect(queryByLabel(container, "Good response")).toBeUndefined();
  });

  it("leads with the switcher when the reply has several versions, in a toolbar named for it", () => {
    const { container, rerender } = render(
      view(actions({ branch: { count: 2, index: 2, onNext: undefined, onPrevious: () => undefined } })),
    );
    const toolbar = container.querySelector('[role="toolbar"]');
    expect(toolbar?.getAttribute("aria-label")).toBe("Reply actions");
    expect(toolbar?.firstElementChild?.getAttribute("aria-label")).toBe("Version 2 of 2");
    expect(byLabel(container, "Next version")).toHaveProperty("disabled", true);
    expect(byLabel(container, "Previous version")).toHaveProperty("disabled", false);

    rerender(view(actions({ branch: { count: 1, index: 1, onNext: undefined, onPrevious: undefined } })));
    expect(container.querySelector('[role="group"]')).toBeNull();
  });
});

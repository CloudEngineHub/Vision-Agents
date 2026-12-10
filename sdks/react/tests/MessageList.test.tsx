import { AgentSessionState, type MessagePart, previewMessage } from "@stream-io/stream-agents/chat";
import { act, useEffect } from "react";
import { afterEach, describe, expect, it, vi } from "vitest";

import {
  AIMarkdown,
  type AIMarkdownCodeBlockProps,
  AIReplyActionsView,
  type AssistantMessageParams,
  AssistantMessageItem,
  MessageList,
} from "../src/index.js";
import { question, reply } from "./fixtures.js";
import { render } from "./render.js";

afterEach(() => {
  vi.useRealTimers();
  vi.unstubAllGlobals();
  vi.restoreAllMocks();
});

describe("MessageList", () => {
  it("shows the agent thinking under a reply being written whose steps are all over", () => {
    const steps: MessagePart[] = [
      { durationMs: 2000, id: "r1", isStreaming: false, summary: "Checked the forecast", text: "Looking.", type: "reasoning" },
    ];
    const writing = previewMessage({ id: "a1", isGenerating: true, parts: steps, role: "assistant", text: "" });
    const state = AgentSessionState.preview({
      messages: [question("q1", "Weather?"), writing],
      reply: null,
      status: { kind: "streaming" },
    });
    const { container } = render(<MessageList state={state} />);

    // Its backend writes a round of reasoning only once it is done: nothing would show meanwhile.
    expect(container.querySelector(".str-agents__message-list__reply .str-agents__thinking")).not.toBeNull();

    act(() =>
      state.state.partialNext({
        messages: [question("q1", "Weather?"), previewMessage({ ...writing, parts: [...steps, { text: "Sunny.", type: "text" }], text: "Sunny." })],
      }),
    );
    expect(container.querySelector(".str-agents__thinking")).toBeNull();
  });

  it("keeps a reply version with nothing in it that has others, with its switcher", () => {
    const empty = previewMessage({ branch: { count: 2, index: 1, of: "reply" }, id: "a1", role: "assistant", text: "" });
    const state = AgentSessionState.preview({ messages: [question("q1", "Hi"), empty], reply: null });
    const { container } = render(<MessageList componentFactory={{ ReplyActions: AIReplyActionsView }} state={state} />);

    // A version the agent couldn't write is the only way back to the others.
    const switcher = container.querySelector(".str-agents__branch-switcher");
    expect(switcher).not.toBeNull();
    expect(switcher?.querySelector(".str-agents__branch-switcher__position")?.textContent).toMatch(/1\s*\/\s*2/);
  });

  it("shows a reply's actions only once its view has typed its text out", () => {
    let report: ((isWriting: boolean) => void) | undefined;
    const Typing = (params: AssistantMessageParams) => {
      report = params.onWritingChange;
      useEffect(() => params.onWritingChange?.(true), [params.onWritingChange]);
      return <p>{params.text}</p>;
    };
    const Actions = () => <span className="actions">Actions</span>;
    const state = AgentSessionState.preview({ messages: [question("q1", "Hi"), reply("a1", "Hello there.")], reply: null });
    const { container } = render(<MessageList componentFactory={{ AssistantMessage: Typing, ReplyActions: Actions }} state={state} />);

    // Finished, and still typing out what arrived last: actions now would jump as it grows.
    expect(container.querySelector(".actions")).toBeNull();
    act(() => report?.(false));
    expect(container.querySelector(".actions")).not.toBeNull();
  });

  it("loads older messages again 3 s after a load that failed, while the spinner stays in view", async () => {
    vi.useFakeTimers();
    // The spinner is in view as soon as it is watched.
    vi.stubGlobal(
      "IntersectionObserver",
      class {
        constructor(private readonly seen: (entries: { isIntersecting: boolean }[]) => void) {}
        observe() {
          this.seen([{ isIntersecting: true }]);
        }
        disconnect() {}
      },
    );
    const state = AgentSessionState.preview({ messages: [question("q1", "Hi"), reply("a1", "Hello.")], reply: null });
    act(() => state.state.partialNext({ hasOlderMessages: true }));
    const loads: string[] = [];
    // As `AgentSessionState` settles a load: `false` when it failed, never a rejection.
    vi.spyOn(state, "loadOlderMessages").mockImplementation(() => {
      loads.push(loads.length === 0 ? "failed" : "loaded");
      return Promise.resolve(loads.length > 1);
    });
    render(<MessageList state={state} />);

    await act(() => vi.advanceTimersByTimeAsync(300));
    expect(loads).toEqual(["failed"]);
    await act(() => vi.advanceTimersByTimeAsync(2999));
    // Asking at once again would hammer a backend that's down.
    expect(loads).toEqual(["failed"]);
    await act(() => vi.advanceTimersByTimeAsync(1));
    expect(loads).toEqual(["failed", "loaded"]);
  });

  it("draws only the reply that changed when the conversation updates, not those before it", () => {
    const drawn = new Map<string, number>();
    const CountedReply = (params: AssistantMessageParams) => {
      drawn.set(params.message.id, (drawn.get(params.message.id) ?? 0) + 1);
      return <AssistantMessageItem {...params} />;
    };
    const earlier = [question("q1", "Plan a weekend"), reply("r1", "Two days by the lake.")];
    const state = AgentSessionState.preview({ messages: [...earlier, question("q2", "And food?"), reply("r2", "Try")], reply: null });
    const { container } = render(<MessageList componentFactory={{ AssistantMessage: CountedReply }} state={state} />);
    const before = { r1: drawn.get("r1"), r2: drawn.get("r2") };

    // The state keeps the messages that didn't change the same objects.
    for (const text of ["Try the trout", "Try the trout and the burek."]) {
      act(() => state.state.partialNext({ messages: [...state.state.getLatestValue().messages.slice(0, -1), reply("r2", text)] }));
    }

    expect(drawn.get("r1")).toBe(before.r1);
    expect(drawn.get("r2")).toBe((before.r2 ?? 0) + 2);
    expect(container.textContent).toContain("Two days by the lake.");
  });
});

describe("AIMarkdown", () => {
  it("doesn't parse its Markdown again when what it shows didn't change", () => {
    let drawn = 0;
    const codeBlocks = {
      weather: ({ data }: AIMarkdownCodeBlockProps) => {
        drawn += 1;
        return <p>{data}</p>;
      },
    };
    const markdown = "```weather\n21\n```";
    const { container, rerender } = render(<AIMarkdown codeBlocks={codeBlocks}>{markdown}</AIMarkdown>);
    rerender(<AIMarkdown codeBlocks={codeBlocks}>{markdown}</AIMarkdown>);
    rerender(<AIMarkdown codeBlocks={codeBlocks}>{markdown}</AIMarkdown>);

    expect(drawn).toBe(1);
    expect(container.textContent).toBe("21");
  });
});

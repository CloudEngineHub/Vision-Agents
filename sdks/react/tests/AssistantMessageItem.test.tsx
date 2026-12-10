import { AgentSessionState, type AIMessage, type MessagePart, previewMessage } from "@stream-io/stream-agents/chat";
import { describe, expect, it, vi } from "vitest";

import { AgentSessionView, AssistantMessageItem, type OtherPartParams } from "../src/index.js";
import { approval, question, toolCall } from "./fixtures.js";
import { buttonsNamed, cleanup, render } from "./render.js";

const replyWith = (parts: readonly MessagePart[], fields: Partial<AIMessage> = {}) =>
  previewMessage({ id: "r1", role: "assistant", text: "", parts, ...fields });

const show = (message: AIMessage, componentFactory?: Parameters<typeof AgentSessionView>[0]["componentFactory"]) => {
  const state = AgentSessionState.preview({ messages: [question("q1", "Book me a flight"), message], reply: null });
  const { container } = render(<AgentSessionView componentFactory={componentFactory} state={state} />);
  const element = container.querySelector(".str-agents__assistant-message");
  if (!element) {
    throw new Error("No reply shows");
  }
  return element;
};

describe("AssistantMessageItem", () => {
  it("renders a reply's parts in their order", () => {
    const reply = show(
      replyWith([
        { type: "reasoning", id: "think-1", text: "They want the cheapest.", summary: undefined, isStreaming: false, durationMs: 4000 },
        { type: "tool", call: toolCall({ status: "running", title: "Searching flights" }) },
        { type: "text", text: "The cheapest is on Tuesday." },
        { type: "source", id: "s1", title: "Fares", url: "https://example.com/fares", citation: undefined },
        { type: "text", text: "Shall I book it?" },
      ]),
    );

    // Each part's root, in the order the reply shows them. A view that grouped parts by kind (all
    // text first, say) or dropped one fails here.
    const order = [...reply.querySelectorAll(".str-agents__reasoning, .str-agents__tool-call, .str-agents__streaming-message, .str-agents__sources")].map(
      (element) => [...element.classList].find((name) => !name.includes("--")) ?? "",
    );
    expect(order).toEqual([
      "str-agents__reasoning",
      "str-agents__tool-call",
      "str-agents__streaming-message",
      "str-agents__sources",
      "str-agents__streaming-message",
    ]);
    const texts = [...reply.querySelectorAll(".str-agents__streaming-message")].map((element) => element.textContent);
    expect(texts).toEqual(["The cheapest is on Tuesday.", "Shall I book it?"]);
  });

  it("drops the rows of the calls that are over once the reply has words, but keeps those under way and failures", () => {
    const calls: MessagePart[] = [
      { type: "tool", call: toolCall({ id: "c1", status: "completed", title: "Searched flights" }) },
      { type: "tool", call: toolCall({ id: "c2", status: "running", title: "Checking seats" }) },
      { type: "tool", call: toolCall({ id: "c3", status: "failed", title: "Checked hotels" }) },
    ];
    const rows = (reply: Element) =>
      [...reply.querySelectorAll(".str-agents__tool-call__title")].map((title) => title.textContent);

    expect(rows(show(replyWith(calls)))).toEqual(["Searched flights", "Checking seats", "Checked hotels"]);
    cleanup();
    expect(rows(show(replyWith([...calls, { type: "text", text: "Tuesday is cheapest." }])))).toEqual([
      "Checking seats",
      "Checked hotels",
    ]);
    cleanup();
    expect(rows(show(replyWith(calls, { text: "Tuesday is cheapest." }))), "the reply's text without a text part").toEqual([
      "Checking seats",
      "Checked hotels",
    ]);
  });

  it("hears that the reply is typing from its last text that shows, past an empty one after it", () => {
    const writing: boolean[] = [];
    const item = (text: string) => {
      const parts: MessagePart[] = [{ type: "text", text }, { type: "text", text: "" }];
      return (
        <AssistantMessageItem
          attachments={[]}
          isGenerating={false}
          message={replyWith(parts)}
          onWritingChange={(isWriting) => void writing.push(isWriting)}
          parts={parts}
          state={undefined}
          text={text}
        />
      );
    };
    const { rerender } = render(item("Hi"));
    rerender(item("Hi there, friend"));

    // The empty part draws nothing, so the one before it is what types.
    expect(writing).toContain(true);
  });

  it("shows nothing for a part it does not read, and the reply's other parts around it", () => {
    const message = replyWith([
      { type: "text", text: "Here's your boarding pass." },
      { type: "other", id: "o1", kind: "boarding_pass", payload: { seat: "12A", gate: { id: "B7" } } },
    ]);
    const reply = show(message);

    // The `other` part's payload must not leak into the reply, nor take the reply down with it.
    expect(reply.textContent).toBe("Here's your boarding pass.");
  });

  it("hands a part it does not read to the OtherPart slot", () => {
    const BoardingPass = ({ part }: OtherPartParams) => <p className="boarding-pass">Seat {String(part.payload.seat)}</p>;
    const reply = show(
      replyWith([{ type: "other", id: "o1", kind: "boarding_pass", payload: { seat: "12A" } }]),
      { OtherPart: BoardingPass },
    );

    expect(reply.querySelector(".boarding-pass")?.textContent).toBe("Seat 12A");
  });

  it("offers Allow and Don't Allow only for a tool call that has an approval", () => {
    const asking = show(
      replyWith([{ type: "tool", call: toolCall({ status: "awaiting_approval", approval: approval() }) }]),
    );
    expect(asking.querySelector(".str-agents__tool-approval-card__title")?.textContent).toBe("Book the flight?");
    expect(buttonsNamed(asking, "Allow")).toHaveLength(1);
    expect(buttonsNamed(asking, "Don't Allow")).toHaveLength(1);
    cleanup();

    // Waiting for approval, but with nothing to ask: no buttons that would answer nothing.
    const waiting = show(replyWith([{ type: "tool", call: toolCall({ status: "awaiting_approval" }) }]));
    expect(buttonsNamed(waiting, "Allow")).toHaveLength(0);
    expect(buttonsNamed(waiting, "Don't Allow")).toHaveLength(0);
    cleanup();

    // An approval already answered, its call running: no buttons either.
    const running = show(
      replyWith([{ type: "tool", call: toolCall({ status: "running", approval: approval({ decision: "allowed" }) }) }]),
    );
    expect(buttonsNamed(running, "Allow")).toHaveLength(0);
  });

  it("names the approval's own buttons when it has titles for them", () => {
    const reply = show(
      replyWith([
        {
          type: "tool",
          call: toolCall({ status: "awaiting_approval", approval: approval({ allowTitle: "Book it", declineTitle: "Not now" }) }),
        },
      ]),
    );

    expect(buttonsNamed(reply, "Book it")).toHaveLength(1);
    expect(buttonsNamed(reply, "Not now")).toHaveLength(1);
    expect(buttonsNamed(reply, "Allow")).toHaveLength(0);
  });

  it("shows every attachment, two of the same address or one with none among them, without mixing them up", () => {
    const errors = vi.spyOn(console, "error").mockImplementation(() => undefined);
    try {
      const file = (url: string | undefined, name: string) =>
        ({ kind: "file", url, name, size: undefined, mimeType: "application/pdf", extraData: {} }) as const;
      const reply = show(
        replyWith([{ type: "text", text: "Here they are." }], {
          text: "Here they are.",
          attachments: [file("https://cdn.example.com/a.pdf", "a.pdf"), file("https://cdn.example.com/a.pdf", "again.pdf"), file("3", "three.pdf"), file(undefined, "none.pdf")],
        }),
      );

      expect(reply.querySelector(".str-agents__assistant-message__attachments")?.children).toHaveLength(4);
      expect(errors.mock.calls.flat().join(" ")).not.toContain("same key");
    } finally {
      errors.mockRestore();
    }
  });
});

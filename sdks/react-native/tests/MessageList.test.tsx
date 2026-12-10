import { AgentSessionState, type AIMessage, type ThinkingStatus } from "@stream-io/stream-agents/chat";
import type { MessageListRow } from "@stream-io/stream-agents/react";
import { act, fireEvent, screen, waitFor, within } from "@testing-library/react-native";
import { useEffect } from "react";
import { StyleSheet, Text } from "react-native";

import { MessageComposerState } from "../src/composer/MessageComposerState";
import { AIReplyActionsView } from "../src/message/AIReplyActionsView";
import type { AssistantMessageParams, UserMessageParams } from "../src/session/AgentSessionComponentFactory";
import { MessageList, type MessageListProps } from "../src/session/MessageList";
import { approval, toolCall } from "./fixtures";
import { layoutOf, layOut, pending, renderList, reply, update, user } from "./list";

const THINKING: ThinkingStatus = { kind: "thinking", label: undefined };
const STREAMING: ThinkingStatus = { kind: "streaming" };
const IDLE: ThinkingStatus = { kind: "idle" };

const preview = (messages: readonly AIMessage[], status: ThinkingStatus = IDLE) =>
  AgentSessionState.preview({ messages, reply: null, status });

const thinking = () => screen.queryByRole("button", { name: "Thinking…" });

// The list's row a text shows in, as the list keeps it.
const listRowOf = (text: string): MessageListRow | undefined => {
  let node = screen.getByText(text).parent;
  while (node && !(typeof node.type !== "string" && node.props.row)) node = node.parent;
  return node?.props.row;
};

const show = (state: AgentSessionState, props: Partial<MessageListProps> = {}) =>
  renderList(<MessageList state={state} {...props} />);

describe("MessageList", () => {
  it("shows the empty view while there are no messages, with the list mounted under it", async () => {
    await show(preview([]));
    expect(screen.getByText("How can I help?")).toBeTruthy();
    // The list stays mounted, so it follows a keyboard opened before the first question.
    expect(screen.getByTestId("ai-message-list-list")).toBeTruthy();
  });

  it("shows an error before the first message with the empty view, from the footer", async () => {
    const state = AgentSessionState.preview({
      messages: [],
      reply: null,
      status: { cause: undefined, canRetry: false, kind: "error", message: "The agent is offline" },
    });
    await show(state);
    // With nowhere to show it, the person would not know why nothing happened.
    expect(screen.getByText("The agent is offline")).toBeTruthy();
    fireEvent.press(screen.getByRole("button", { name: "Dismiss" }));
    expect(state.state.getLatestValue().status.kind).toBe("idle");
    expect(screen.queryByText("The agent is offline")).toBeNull();
  });

  it("hides the empty view once there are messages", async () => {
    const state = preview([]);
    await show(state);
    await update(() => state.state.partialNext({ messages: [user("u1", "Is 7 prime?")], hasMessages: true }));
    expect(screen.queryByText("How can I help?")).toBeNull();
    expect(screen.getByText("Is 7 prime?")).toBeTruthy();
  });

  it("shows every message by turn, with the footer once, under the latest turn", async () => {
    const messages = [
      reply("a0", "Hi, I am your assistant."),
      user("u1", "What time is it?"),
      reply("a1", "It is noon."),
      user("u2", "And the weather?"),
      reply("a2", "Sunny."),
    ];
    await show(preview(messages), { componentFactory: { Footer: () => <Text>footer</Text> } });
    for (const { text } of messages) expect(screen.getByText(text)).toBeTruthy();
    // A footer per turn, or none, fails here.
    expect(screen.getAllByText("footer")).toHaveLength(1);
    // In the row after the latest turn's messages, not in one of them nor above the list.
    expect(listRowOf("footer")).toMatchObject({ kind: "tail", turnKey: listRowOf("Sunny.")?.turnKey });
  });

  // Regression: nothing caught a message that threw while it rendered, so one bad reply unmounted
  // the whole conversation, and did so again every time it was opened.
  it("leaves out a message that throws while it renders, showing the rest", async () => {
    const errors = jest.spyOn(console, "error").mockImplementation(() => undefined);
    try {
      const messages = [user("u1", "First?"), reply("a1", "Fine."), user("u2", "Second?"), reply("a2", "Broken.")];
      await show(preview(messages), {
        componentFactory: {
          AssistantMessage: ({ text }: AssistantMessageParams) => {
            if (text === "Broken.") throw new Error("broken message view");
            return <Text>{text}</Text>;
          },
        },
      });
      expect(screen.getByText("First?")).toBeTruthy();
      expect(screen.getByText("Fine.")).toBeTruthy();
      expect(screen.getByText("Second?")).toBeTruthy();
      expect(screen.queryByText("Broken.")).toBeNull();
      expect(errors.mock.calls.some(([message]) => String(message).includes("A message failed to show"))).toBe(true);
    } finally {
      errors.mockRestore();
    }
  });

  it("leaves out a message that throws without logging it in a release build", async () => {
    const errors = jest.spyOn(console, "error").mockImplementation(() => undefined);
    Object.assign(globalThis, { __DEV__: false });
    try {
      await show(preview([user("u1", "First?"), reply("a1", "Broken.")]), {
        componentFactory: {
          AssistantMessage: () => {
            throw new Error("broken message view");
          },
        },
      });
      expect(screen.getByText("First?")).toBeTruthy();
      expect(errors.mock.calls.some(([message]) => String(message).includes("A message failed to show"))).toBe(false);
    } finally {
      Object.assign(globalThis, { __DEV__: true });
      errors.mockRestore();
    }
  });

  it("shows the Footer slot with the empty view", async () => {
    await show(preview([]), { componentFactory: { Footer: () => <Text>footer</Text> } });
    expect(screen.getByText("How can I help?")).toBeTruthy();
    // Where an error before the first message shows: one left out there has nowhere to show.
    expect(screen.getAllByText("footer")).toHaveLength(1);
  });

  it("shows the question on its way with the agent thinking, until its reply starts, in one row", async () => {
    const mounts: string[] = [];
    const UserMessage = ({ text }: UserMessageParams) => {
      useEffect(() => {
        mounts.push(text);
      }, [text]);
      return <Text>{text}</Text>;
    };
    const history = [user("u1", "Hello"), reply("a1", "Hi!")];
    const state = preview([...history, pending("p", "Plan my day")], THINKING);
    await show(state, { componentFactory: { UserMessage } });
    expect(screen.getByText("Plan my day")).toBeTruthy();
    expect(thinking()).toBeTruthy();

    // The channel's copy arrives with another id: it takes over the row, under its key.
    await update(() => state.state.partialNext({ messages: [...history, user("stream-u2", "Plan my day")] }));
    expect(screen.getAllByText("Plan my day")).toHaveLength(1);
    expect(thinking()).toBeTruthy();

    // A reply being written that shows nothing yet: still thinking.
    await update(() =>
      state.state.partialNext({
        messages: [...history, user("stream-u2", "Plan my day"), reply("a2", "", { isGenerating: true })],
        status: STREAMING,
      }),
    );
    expect(thinking()).toBeTruthy();

    await update(() =>
      state.state.partialNext({
        messages: [...history, user("stream-u2", "Plan my day"), reply("a2", "Here is your plan.", { isGenerating: true })],
      }),
    );
    expect(thinking()).toBeNull();
    expect(screen.getByText(/Here is your plan/)).toBeTruthy();
    // The row the question on its way showed in was never mounted again.
    expect(mounts.filter((text) => text === "Plan my day")).toHaveLength(1);
  });

  it("stops showing the agent thinking once it is stopped, with the question still there", async () => {
    const state = preview([user("u1", "Hello"), reply("a1", "Hi!"), user("u2", "Plan my day")], THINKING);
    await show(state);
    expect(thinking()).toBeTruthy();

    await update(() => state.interrupt());
    expect(screen.getByText("Plan my day")).toBeTruthy();
    expect(thinking()).toBeNull();
  });

  it("asks a question and shows the preview's answer as it is written", async () => {
    const state = AgentSessionState.preview({ messages: [], reply: () => Promise.resolve("Seven is prime.") });
    await show(state);
    await update(() => state.createResponse("Is 7 prime?"));
    expect(screen.getByText("Is 7 prime?")).toBeTruthy();
    await waitFor(
      async () => {
        await layOut();
        expect(screen.getByText(/Seven is prime\./)).toBeTruthy();
      },
      { timeout: 5000 },
    );
    expect(thinking()).toBeNull();
  });

  it("opens a link pressed in a reply with the list's markdown onLink", async () => {
    const opened: string[] = [];
    await show(preview([user("u1", "Where are the docs?"), reply("a1", "See [the docs](https://getstream.io/agents/).")]), {
      markdown: { onLink: (url) => void opened.push(url) },
    });
    fireEvent.press(await screen.findByText("the docs"));
    // A list with no say over its replies' Markdown opened the link the default way, past the app.
    expect(opened).toEqual(["https://getstream.io/agents/"]);
  });

  it("opens a link pressed in a reply's reasoning with the list's markdown onLink", async () => {
    const opened: string[] = [];
    const thought = { durationMs: 3000, id: "r1", isStreaming: false, summary: undefined, text: "Per [the guide](https://getstream.io/guide/).", type: "reasoning" } as const;
    await show(preview([user("u1", "How?"), reply("a1", "Like this.", { parts: [thought, { text: "Like this.", type: "text" }] })]), {
      markdown: { onLink: (url) => void opened.push(url) },
    });
    fireEvent.press(screen.getByRole("button", { name: /Thought for 3s/ }));
    fireEvent.press(await screen.findByText("the guide"));
    // Reasoning shown with no onLink of its own opened nothing at all.
    expect(opened).toEqual(["https://getstream.io/guide/"]);
  });

  it("shows no reply actions by default, and those of the slot under finished replies only", async () => {
    const messages = [user("u1", "One"), reply("a1", "Done."), user("u2", "Two"), reply("a2", "Writing", { isGenerating: true })];
    const plain = await show(preview(messages, STREAMING));
    // iOS's default shows none: a default with copy and rate under every reply fails here.
    expect(screen.queryByTestId("ai-reply-actions")).toBeNull();
    plain.unmount();

    await show(preview(messages, STREAMING), { componentFactory: { ReplyActions: AIReplyActionsView } });
    await waitFor(() => expect(screen.getAllByTestId("ai-reply-actions")).toHaveLength(1));
    expect(screen.getByText("Done.")).toBeTruthy();
  });

  it("rates a reply, kept in the state, and shows the rating", async () => {
    const state = preview([user("u1", "One"), reply("a1", "Done.")]);
    await show(state, { actions: ["rate"], componentFactory: { ReplyActions: AIReplyActionsView } });
    const good = await screen.findByRole("button", { name: "Good response" });
    expect(good.props.accessibilityState).toMatchObject({ selected: false });

    fireEvent.press(good);
    expect(state.state.getLatestValue().ratings).toEqual({ a1: "positive" });
    // The messages did not change: a row that renders again only for new messages fails here.
    await waitFor(() =>
      expect(screen.getByRole("button", { name: "Good response" }).props.accessibilityState).toMatchObject({ selected: true }),
    );

    fireEvent.press(screen.getByRole("button", { name: "Good response" }));
    expect(state.state.getLatestValue().ratings).toEqual({});
  });

  it("offers no rating without the rate action", async () => {
    await show(preview([user("u1", "One"), reply("a1", "Done.")]), { componentFactory: { ReplyActions: AIReplyActionsView } });
    await screen.findByTestId("ai-reply-actions");
    expect(screen.queryByRole("button", { name: "Good response" })).toBeNull();
  });

  it("offers to write a reply again only where the state can, and never while the agent answers", async () => {
    const messages = [user("u1", "Lisbon"), reply("a1", "Lisbon it is")];
    const state = preview(messages);
    // A session that can write the reply again, which the preview can't.
    state.canRegenerate = () => true;
    await show(state, { actions: ["regenerate"], componentFactory: { ReplyActions: AIReplyActionsView } });
    expect(await screen.findByRole("button", { name: "Regenerate" })).toBeTruthy();

    await update(() => state.state.partialNext({ messages: [...messages, user("u2", "Porto")], status: THINKING }));
    expect(screen.queryByRole("button", { name: "Regenerate" })).toBeNull();
  });

  it("offers no regenerate the state refuses, though the list offers the action", async () => {
    await show(preview([user("u1", "Lisbon"), reply("a1", "Lisbon it is")]), {
      actions: ["regenerate"],
      componentFactory: { ReplyActions: AIReplyActionsView },
    });
    await screen.findByTestId("ai-reply-actions");
    expect(screen.queryByRole("button", { name: "Regenerate" })).toBeNull();
  });

  it("edits a question in the composer it was handed, only while the agent isn't answering", async () => {
    const messages = [user("u1", "Lisbon"), reply("a1", "Lisbon it is"), user("u2", "Porto"), reply("a2", "Porto it is")];
    const state = preview(messages);
    // A session that can edit them, which the preview can't.
    state.canEdit = () => true;
    const composerState = new MessageComposerState();
    await show(state, { actions: ["edit"], composerState });
    expect(screen.getAllByRole("button", { name: "Edit" })).toHaveLength(2);

    // The list's containers are recycled, so the buttons come in no set order: press Porto's.
    const porto = screen.getAllByTestId("ai-user-message").find((row) => within(row).queryByText("Porto"));
    fireEvent.press(within(porto!).getByRole("button", { name: "Edit" }));
    expect(composerState.getSnapshot().text).toBe("Porto");
    expect(composerState.getSnapshot().editing).toBeDefined();

    await update(() => state.state.partialNext({ status: THINKING }));
    expect(screen.queryByRole("button", { name: "Edit" })).toBeNull();
  });

  it("offers no edit button without a composer to edit in, or when the state refuses", async () => {
    const messages = [user("u1", "Lisbon"), reply("a1", "Lisbon it is")];
    const editable = preview(messages);
    editable.canEdit = () => true;
    const noComposer = await show(editable, { actions: ["edit"] });
    expect(screen.queryByRole("button", { name: "Edit" })).toBeNull();
    noComposer.unmount();

    await show(preview(messages), { actions: ["edit"], composerState: new MessageComposerState() });
    expect(screen.queryByRole("button", { name: "Edit" })).toBeNull();
  });

  it("shows the actions under a reply once its answer is typed out", async () => {
    const answer = "word ".repeat(200).trim();
    const state = preview([user("u1", "One"), reply("a1", "word", { isGenerating: true })], STREAMING);
    await show(state, { componentFactory: { ReplyActions: AIReplyActionsView } });
    await update(() => state.state.partialNext({ messages: [user("u1", "One"), reply("a1", answer)], status: IDLE }));
    // Finished, and still typing out what arrived last: actions now would jump as it grows.
    expect(screen.queryByTestId("ai-reply-actions")).toBeNull();
    await waitFor(() => expect(screen.getByTestId("ai-reply-actions")).toBeTruthy(), { timeout: 5000 });
  });

  it("renders messages through the factory's slots", async () => {
    const UserMessage = ({ text }: UserMessageParams) => <Text>user:{text}</Text>;
    const AssistantMessage = ({ message, text }: AssistantMessageParams) => (
      <Text>
        agent:{message.id}:{text}
      </Text>
    );
    await show(preview([user("u1", "Hi"), reply("a1", "Hello")]), {
      componentFactory: { AssistantMessage, ReplyActions: () => <Text>actions</Text>, UserMessage },
    });
    expect(screen.getByText("user:Hi")).toBeTruthy();
    expect(screen.getByText("agent:a1:Hello")).toBeTruthy();
    expect(screen.getByText("actions")).toBeTruthy();
  });

  it("renders again only the messages that changed", async () => {
    const renders: string[] = [];
    const AssistantMessage = ({ message, text }: AssistantMessageParams) => {
      renders.push(message.id);
      return <Text>{text}</Text>;
    };
    const first = reply("a1", "Done.");
    const messages = (latest: AIMessage) => [user("u1", "One"), first, user("u2", "Two"), latest];
    const state = preview(messages(reply("a2", "Wri", { isGenerating: true })), STREAMING);
    await show(state, { componentFactory: { AssistantMessage } });
    renders.length = 0;
    await update(() => state.state.partialNext({ messages: messages(reply("a2", "Writing", { isGenerating: true })) }));
    expect(screen.getByText("Writing")).toBeTruthy();
    expect(renders).toEqual(["a2"]);
  });

  it("keeps the latest reply at its tallest, and lets the person's message shrink", async () => {
    const UserMessage = ({ text }: UserMessageParams) => <Text>{text}</Text>;
    const AssistantMessage = ({ text }: AssistantMessageParams) => <Text>{text}</Text>;
    await show(preview([user("u1", "Hi"), reply("a1", "Hello")]), { componentFactory: { AssistantMessage, UserMessage } });
    // The row is the view around the message with the list's side and top gaps.
    const rowOf = (text: string) => {
      let node = screen.getByText(text).parent;
      while (node) {
        const style = typeof node.type === "string" ? StyleSheet.flatten(node.props.style) : null;
        if (style?.paddingHorizontal !== undefined && style.paddingTop !== undefined) return node;
        node = node.parent;
      }
      return null;
    };
    const minHeightOf = (text: string) => StyleSheet.flatten(rowOf(text)?.props.style)?.minHeight ?? 0;
    const layOutRow = (text: string, height: number) =>
      act(() => {
        rowOf(text)?.props.onLayout?.(layoutOf(height));
      });

    // A turn that shrinks a frame before the room under it grows pulls its question down.
    layOutRow("Hello", 120);
    layOutRow("Hello", 60);
    expect(minHeightOf("Hello")).toBe(120);

    layOutRow("Hi", 120);
    layOutRow("Hi", 60);
    expect(rowOf("Hi")?.props.onLayout).toBeUndefined();
    expect(minHeightOf("Hi")).toBe(0);
  });

  it("shows a reply's reasoning, tool calls and the question a call asks", async () => {
    const call = toolCall({ approval: approval(), id: "call_1", status: "awaiting_approval", title: "Checking your location" });
    await show(
      preview([
        user("u1", "Weather?"),
        reply("a1", "", {
          isGenerating: true,
          parts: [
            { durationMs: 3000, id: "r1", isStreaming: false, summary: undefined, text: "Thinking about the weather.", type: "reasoning" },
            { call, type: "tool" },
          ],
        }),
      ], STREAMING),
    );
    expect(screen.getByRole("button", { name: /Thought for 3s/ })).toBeTruthy();
    expect(screen.getByText("Checking your location")).toBeTruthy();
    expect(screen.getByText("Book the flight?")).toBeTruthy();
    expect(screen.getByRole("button", { name: "Allow" })).toBeTruthy();
  });

  it("shows the tool calls not yet on the latest reply in the footer", async () => {
    const state = AgentSessionState.preview({
      activeToolCalls: [toolCall({ id: "c1", title: "Searching flights" })],
      messages: [user("u1", "Flights to Amsterdam?")],
      reply: null,
      status: { kind: "thinking", label: "Working on flights" },
    });
    await show(state);
    expect(screen.getByText("Searching flights")).toBeTruthy();
    expect(screen.getByText("Working on flights")).toBeTruthy();

    // Once the reply has the call, it shows there, and only there.
    await update(() =>
      state.state.partialNext({
        messages: [user("u1", "Flights to Amsterdam?"), reply("a1", "", { isGenerating: true, parts: [{ call: toolCall({ id: "c1", title: "Searching flights" }), type: "tool" }] })],
        status: STREAMING,
      }),
    );
    expect(screen.getAllByText("Searching flights")).toHaveLength(1);
  });

  it("shows a spinner above the turns while there are older messages", async () => {
    const state = preview([user("u1", "Hi"), reply("a1", "Hello")]);
    await show(state);
    expect(screen.queryByRole("progressbar", { name: "Loading older messages" })).toBeNull();

    await update(() => state.state.partialNext({ hasOlderMessages: true }));
    expect(screen.getByRole("progressbar", { name: "Loading older messages" })).toBeTruthy();

    await update(() => state.state.partialNext({ hasOlderMessages: false }));
    expect(screen.queryByRole("progressbar", { name: "Loading older messages" })).toBeNull();
  });

  it("keeps the actions of rows it reuses for other replies", async () => {
    const history = Array.from({ length: 40 }, (_, turn) => [user(`u${turn}`, `Question ${turn}`), reply(`a${turn}`, `Answer ${turn}.`)]).flat();
    const state = preview([...history, user("ul", "Latest"), reply("al", "Latest.")]);
    await show(state, { componentFactory: { ReplyActions: AIReplyActionsView } });
    // Every reply on screen has its actions once each one is laid out.
    await waitFor(() => expect(screen.getAllByTestId("ai-reply-actions")).toHaveLength(screen.getAllByTestId("ai-assistant-message").length));
    const before = screen.getAllByTestId("ai-reply-actions");
    expect(screen.getByText("Latest.")).toBeTruthy();
    expect(screen.queryByText("Answer 0.")).toBeNull();

    // Scrolled to the start, the rows at the end show the oldest replies.
    act(() => {
      fireEvent.scroll(screen.getByTestId("ai-message-list-list"), {
        nativeEvent: {
          contentInset: { bottom: 0, left: 0, right: 0, top: 0 },
          contentOffset: { x: 0, y: 0 },
          contentSize: { height: 5000, width: 400 },
          layoutMeasurement: { height: 800, width: 400 },
        },
      });
    });
    await layOut();
    expect(screen.getByText("Answer 0.")).toBeTruthy();
    // The rows that showed the latest replies now show the oldest: a list that only mounted more rows would still show them.
    expect(screen.queryByText("Answer 39.")).toBeNull();
    const shown = screen.getAllByTestId("ai-reply-actions");
    // A reused row that mounted its actions again would show new views here.
    expect(before.filter((actions) => !shown.includes(actions))).toEqual([]);
  }, 30000);
});

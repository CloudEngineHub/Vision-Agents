import { AgentSessionState, type AIMessage, type ThinkingStatus, type UIPart } from "@stream-io/stream-agents/chat";
import { act, fireEvent, screen, waitFor } from "@testing-library/react-native";
import { StyleSheet, Text } from "react-native";
import { getAnimatedStyle as reanimatedStyleOf } from "react-native-reanimated";

import { AIUIHost, type AIUIRenderer } from "../src";
import { AIReplyActionsView } from "../src/message/AIReplyActionsView";
import type { AssistantMessageParams } from "../src/session/AgentSessionComponentFactory";
import { MessageList, type MessageListProps } from "../src/session/MessageList";
import { layOut, renderList, reply, update, user, withLoggedErrors } from "./list";

const THINKING: ThinkingStatus = { kind: "thinking", label: undefined };
const STREAMING: ThinkingStatus = { kind: "streaming" };
const IDLE: ThinkingStatus = { kind: "idle" };

const preview = (messages: readonly AIMessage[], status: ThinkingStatus = IDLE) =>
  AgentSessionState.preview({ messages, reply: null, status });

const show = (state: AgentSessionState, props: Partial<MessageListProps> = {}) =>
  renderList(<MessageList state={state} {...props} />);

/** A reply with UI the agent wrote, after its text when it has any. An A2UI 1.0 document by default. */
const uiReply = (id: string, text: string, ui: Partial<UIPart> & { content: string }, fields: Partial<AIMessage> = {}) =>
  reply(id, text, {
    parts: [
      ...(text ? [{ text, type: "text" as const }] : []),
      { format: "a2ui", isStreaming: false, type: "ui", version: undefined, ...ui },
    ],
    ...fields,
  });

// Shows a document's text as a card, or nothing for the content `nothing`.
const cardRenderer: AIUIRenderer = {
  createEngine: () => ({
    view: (document) => (document.content === "nothing" ? null : <Text testID="card">{String(document.content)}</Text>),
  }),
  format: "a2ui",
  supports: (version) => version === undefined || version === "1.0",
};

const makeHost = (fields: Partial<ConstructorParameters<typeof AIUIHost>[0]> = {}) =>
  new AIUIHost({ renderers: [cardRenderer], send: () => undefined, ...fields });

const thinking = () => screen.queryByRole("button", { name: "Thinking…" });

// Reanimated types this as its web stub, which takes nothing; under Jest it reads the style a view's
// animation last set.
const animatedStyleOf = reanimatedStyleOf as unknown as (view: { props: Record<string, unknown> }) => {
  opacity?: number;
};

// How far a reply's UI has come in: the opacity of the stage it enters on. Its spring runs on Jest's
// clock, 700 ms: the tests that read it fake the clock, so laying the list out takes the same time
// on every run.
const stageOpacityOf = (text: string) => {
  let node = screen.getByText(text).parent;
  while (node) {
    const style = StyleSheet.flatten(node.props.style);
    if (style && style.transformOrigin === "top") return animatedStyleOf(node).opacity ?? 1;
    node = node.parent;
  }
  return undefined;
};

const Throws = ({ message }: { message: string }) => {
  throw new Error(message);
};

describe("MessageList with generated UI", () => {
  afterEach(() => {
    jest.useRealTimers();
  });

  it("shows a reply's UI in place of its text", async () => {
    await show(
      preview([user("u1", "Plan a weekend in Ohrid"), uiReply("a1", "Here's a weekend in Ohrid.", { content: "Ohrid plan" })]),
      { ui: makeHost() },
    );
    expect(screen.getByTestId("card")).toHaveTextContent("Ohrid plan");
    expect(screen.queryByText("Here's a weekend in Ohrid.")).toBeNull();
  });

  it("shows the text of a reply whose UI no renderer shows", async () => {
    await show(
      preview([
        user("u1", "Plan"),
        uiReply("a1", "In OpenUI", { content: "root = Card()", format: "openui" }),
        user("u2", "Again"),
        uiReply("a2", "A newer A2UI", { content: "x", version: "2.0" }),
        user("u3", "And"),
        uiReply("a3", "Shows nothing of its own", { content: "nothing" }),
      ]),
      { ui: makeHost() },
    );
    for (const text of ["In OpenUI", "A newer A2UI", "Shows nothing of its own"]) {
      expect(screen.getByText(text)).toBeTruthy();
    }
    expect(screen.queryByTestId("card")).toBeNull();
  });

  it("shows the text without a host", async () => {
    await show(preview([user("u1", "Plan"), uiReply("a1", "The words", { content: "Ohrid plan" })]));
    expect(screen.getByText("The words")).toBeTruthy();
  });

  it("stops thinking once a reply has UI to show, and keeps thinking while it has none", async () => {
    const question = user("u1", "Plan");
    const writing = (ui: Partial<UIPart> & { content: string }) =>
      uiReply("a1", "", { isStreaming: true, ...ui }, { isGenerating: true });
    const state = preview([question, writing({ content: "x", format: "openui" })], STREAMING);
    await show(state, { ui: makeHost() });
    // Nothing reads the reply's UI: it shows nothing, and the agent is still at it.
    expect(thinking()).toBeTruthy();

    await update(() => state.state.partialNext({ messages: [question, writing({ content: "Ohrid" })] }));
    expect(thinking()).toBeNull();
    expect(screen.getByTestId("card")).toHaveTextContent("Ohrid");
  });

  it("shows a reply that shows only its UI rather than the agent thinking, before the status says it writes", async () => {
    await show(
      preview([user("u1", "Plan"), uiReply("a1", "", { content: "Ohrid", isStreaming: true }, { isGenerating: true })], THINKING),
      { ui: makeHost() },
    );
    expect(thinking()).toBeNull();
    expect(screen.getByTestId("card")).toHaveTextContent("Ohrid");
  });

  it("has the reply's actions under a finished UI-only reply, not while its UI is written", async () => {
    const question = user("u1", "Plan");
    const ReplyActions = () => <Text>Rate this plan</Text>;
    const state = preview([question, uiReply("a1", "", { content: "Ohrid", isStreaming: true })]);
    await show(state, { componentFactory: { ReplyActions }, ui: makeHost() });
    expect(screen.getByTestId("card")).toBeTruthy();
    expect(screen.queryByText("Rate this plan")).toBeNull();

    await update(() => state.state.partialNext({ messages: [question, uiReply("a1", "", { content: "Ohrid" })] }));
    expect(await screen.findByText("Rate this plan")).toBeTruthy();
  });

  it("offers no Copy or Share under a reply that answers only in UI", async () => {
    await show(preview([user("u1", "Plan"), uiReply("a1", "", { content: "Ohrid" })]), {
      actions: ["rate"],
      componentFactory: { ReplyActions: AIReplyActionsView },
      ui: makeHost(),
    });
    // The toolbar shows, for the rating; its document is no text to share.
    expect(await screen.findByRole("button", { name: "Good response" })).toBeTruthy();
    expect(screen.getByTestId("card")).toBeTruthy();
    expect(screen.queryByRole("button", { name: "Copy" })).toBeNull();
    expect(screen.queryByRole("button", { name: "Share" })).toBeNull();
  });

  it("keeps the UI views of rows it reuses for other replies", async () => {
    const history = Array.from({ length: 40 }, (_, turn) => [
      user(`u${turn}`, `Question ${turn}`),
      uiReply(`a${turn}`, "", { content: `Card ${turn}` }),
    ]).flat();
    await show(preview([...history, user("ul", "Latest"), reply("al", "Latest.")]), { ui: makeHost() });
    const cards = screen.getAllByTestId("card");
    expect(screen.queryByText("Card 0")).toBeNull();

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
    expect(screen.getByText("Card 0")).toBeTruthy();
    // The rows that showed the latest cards now show the oldest: a list that only mounted more rows would still show them.
    expect(screen.queryByText("Card 39")).toBeNull();
    const shown = screen.getAllByTestId("card");
    // A reused row that made its UI's views again would show new views here.
    expect(cards.filter((card) => !shown.includes(card))).toEqual([]);
  }, 30000);

  it("shows a UI from history at once, and brings one being written in", async () => {
    jest.useFakeTimers();
    await show(
      preview([
        user("u1", "Earlier"),
        uiReply("a1", "", { content: "From history" }),
        user("u2", "Plan"),
        uiReply("a2", "", { content: "Being written", isStreaming: true }),
      ]),
      { ui: makeHost() },
    );
    expect(stageOpacityOf("From history")).toBe(1);
    expect(stageOpacityOf("Being written")).toBeLessThan(0.5);
  });

  it("brings in a UI that arrives whole once a reply seen being written finishes", async () => {
    const question = user("u1", "Plan");
    const state = preview([question, reply("a1", "Planning", { isGenerating: true })], STREAMING);
    jest.useFakeTimers();
    await show(state, { ui: makeHost() });
    await update(() =>
      state.state.partialNext({ messages: [question, uiReply("a1", "", { content: "Arrived whole" })], status: IDLE }),
    );
    expect(stageOpacityOf("Arrived whole")).toBeLessThan(0.5);
  });

  it("hands the replies' documents to the host's engine as they arrive, once each", async () => {
    const received: [string, string][] = [];
    const recording: AIUIRenderer = {
      createEngine: () => ({
        receive: (document, messageId) => received.push([messageId, document.content]),
        view: (document) => <Text testID="card">{document.content}</Text>,
      }),
      format: "a2ui",
    };
    const history = [user("u1", "Plan"), uiReply("a1", "", { content: "Ohrid" })];
    const state = preview(history);
    await show(state, { ui: makeHost({ renderers: [recording] }) });
    expect(received).toEqual([["a1", "Ohrid"]]);

    await update(() => state.state.partialNext({ messages: [...history, user("u2", "And Struga?"), uiReply("a2", "", { content: "Struga" })] }));
    expect(received).toEqual([
      ["a1", "Ohrid"],
      ["a2", "Struga"],
    ]);
  });

  it("shows a reply's text when its UI throws, and keeps the rest of the conversation", async () => {
    const throwing: AIUIRenderer = {
      createEngine: () => ({
        view: (document) =>
          document.content === "boom" ? <Throws message="The map had no places" /> : <Text testID="card">{document.content}</Text>,
      }),
      format: "a2ui",
    };
    const failures: [string, string][] = [];
    const ui = makeHost({
      onRenderError: (error, messageId) => failures.push([messageId, (error as Error).message]),
      renderers: [throwing],
    });
    await withLoggedErrors(async () => {
      await show(
        preview([
          user("u1", "Plan"),
          uiReply("a1", "A weekend by the lake", { content: "boom" }),
          user("u2", "Again"),
          uiReply("a2", "Another", { content: "Ohrid plan" }),
        ]),
        { ui },
      );
      // The boundary catches it, and the host has the row show the text instead.
      await waitFor(() => expect(screen.getByText("A weekend by the lake")).toBeTruthy());
    });
    expect(screen.getByTestId("card")).toHaveTextContent("Ohrid plan");
    expect(failures).toEqual([["a1", "The map had no places"]]);
    expect(ui.hasFailed("a1")).toBe(true);
    expect(ui.hasFailed("a2")).toBe(false);
  });

  it("tries a reply's UI that failed while it was written again once it is written", async () => {
    const throwing: AIUIRenderer = {
      createEngine: () => ({
        view: (document) => (document.isStreaming ? <Throws message="Half a map" /> : <Text testID="card">{document.content}</Text>),
      }),
      format: "a2ui",
    };
    const failures: string[] = [];
    const ui = makeHost({ onRenderError: (_, messageId) => failures.push(messageId), renderers: [throwing] });
    const question = user("u1", "Plan");
    const state = preview([question, uiReply("a1", "A weekend by the lake", { content: "Ohrid", isStreaming: true })]);
    await withLoggedErrors(async () => {
      await show(state, { ui });
      await waitFor(() => expect(screen.getByText("A weekend by the lake")).toBeTruthy());

      await update(() =>
        state.state.partialNext({ messages: [question, uiReply("a1", "A weekend by the lake", { content: "Ohrid plan" })] }),
      );
      await waitFor(() => expect(screen.getByTestId("card")).toHaveTextContent("Ohrid plan"));
    });
    expect(failures).toEqual(["a1"]);
  });

  it("shows the rows again when the host says what a reply shows changed", async () => {
    let shows = false;
    const late: AIUIRenderer = {
      createEngine: () => ({ view: (document) => (shows ? <Text testID="card">{document.content}</Text> : null) }),
      format: "a2ui",
    };
    const ui = makeHost({ renderers: [late] });
    await show(preview([user("u1", "Plan"), uiReply("a1", "The words", { content: "Ohrid" })]), { ui });
    expect(screen.getByText("The words")).toBeTruthy();

    shows = true;
    act(() => ui.refresh());
    await waitFor(() => expect(screen.getByTestId("card")).toHaveTextContent("Ohrid"));
    expect(screen.queryByText("The words")).toBeNull();
  });

  it("hands a custom AssistantMessage the reply's UI, with no text in its place", async () => {
    const seen = new Map<string, { hasUI: boolean; text: string }>();
    const AssistantMessage = ({ generatedUI, message, text }: AssistantMessageParams) => {
      seen.set(message.id, { hasUI: generatedUI !== undefined, text });
      return <>{generatedUI ?? <Text>{text}</Text>}</>;
    };
    await show(
      preview([
        user("u1", "Plan"),
        uiReply("a1", "A weekend by the lake", { content: "Ohrid plan" }),
        user("u2", "Just text"),
        reply("a2", "Plain words"),
      ]),
      { componentFactory: { AssistantMessage }, ui: makeHost() },
    );
    expect(seen.get("a1")).toEqual({ hasUI: true, text: "" });
    expect(seen.get("a2")).toEqual({ hasUI: false, text: "Plain words" });
    expect(screen.getByTestId("card")).toHaveTextContent("Ohrid plan");
  });
});

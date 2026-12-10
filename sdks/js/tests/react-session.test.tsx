import assert from "node:assert/strict";
import { afterEach, beforeEach, describe, it, mock } from "node:test";
import { StateStore } from "@stream-io/state-store";
import { StrictMode } from "react";

import {
  AgentSessionState,
  type AgentSessionStateOptions,
  type AgentSessionStateValue,
  type AIMessage,
  type AIToolCall,
  type MessagePart,
  previewMessage,
  type ThinkingStatus,
} from "../src/agent-session-state.js";
import type { AgentHandle } from "../src/handle.js";
import {
  branchSwitchOf,
  type ChatOption,
  MessageComposerState,
  type LoadOlderSchedulerOptions,
  type MessageListRow,
  type MessageListOffers,
  replyActionsOf,
  sessionFailureText,
  turnsOf,
  type TurnThinkingClock,
  useAgentSessionState,
  useAgentSessionView,
  useLoadOlderScheduler,
  useMessageListRows,
  useReplyWriting,
  useSessionFooter,
} from "../src/react.js";
import { coreAgentStrings } from "../src/react/strings.js";
import { AIPendingMessageTracker } from "../src/react/session/entries.js";
import { unrenderedActiveToolCalls } from "../src/react/session/footer.js";
import { hooked } from "./hooked.js";
import { mounted } from "./mounted.js";

/** The person's message. */
const user = (id: string, text: string, fields: Partial<AIMessage> = {}) =>
  previewMessage({ id, role: "user", text, ...fields });

/** A reply of the agent's. Its text is its one text part unless `fields` gives its parts. */
const reply = (id: string, text: string, fields: Partial<AIMessage> = {}) =>
  previewMessage({ id, role: "assistant", text, ...fields });

/** The person's question on its way, as the state shows it until it has its copy. */
const pending = (id: string, text: string) => previewMessage({ id, role: "user", text, isPending: true });

const toolCall = (fields: Partial<AIToolCall> = {}): AIToolCall => ({
  id: "call-1",
  name: "search_flights",
  title: "Searching flights",
  status: "running",
  detail: undefined,
  startedAt: undefined,
  durationMs: undefined,
  executor: "server",
  approval: undefined,
  authorization: undefined,
  ...fields,
});

/** Lets the promises a timer's callback awaits settle, which a mocked clock does not run. */
const flush = () => new Promise((resolve) => setImmediate(resolve));

describe("AIPendingMessageTracker", () => {
  // The rows a tracker shows for the conversation as the state has it, the question on its way last.
  const entriesOf = (tracker: AIPendingMessageTracker, all: readonly AIMessage[]) => {
    const { messages, pending: onItsWay } = tracker.split(all);
    return tracker.entries(messages, onItsWay);
  };

  /** What `tracker` keeps of the person's messages for the questions it follows. */
  const kept = (tracker: AIPendingMessageTracker) => (tracker as unknown as { seen: Map<string, Set<string>> }).seen;

  it("groups the rows into turns, each starting with a question, and marks only the last reply latest", () => {
    const entries = entriesOf(new AIPendingMessageTracker(), [
      reply("a0", "Hi, I am your assistant."),
      user("u1", "What time is it?"),
      reply("a1", "It is noon."),
      user("u2", "And the weather?"),
      reply("a2", "Sunny."),
    ]);
    const turns = turnsOf(entries);
    // A turn that lost its question, or a reply read as starting one, fails here.
    assert.deepEqual(
      turns.map((turn) => turn.entries.map((entry) => entry.id)),
      [["a0"], ["u1", "a1"], ["u2", "a2"]],
    );
    assert.deepEqual(
      entries.filter((entry) => entry.isLatestReply).map((entry) => entry.id),
      ["a2"],
    );
  });

  it("keeps a turn that starts with a reply when older messages load above it", () => {
    const starts = new Set<string>();
    const tracker = new AIPendingMessageTracker();
    const page = [reply("a1", "It is noon."), user("u2", "And the weather?"), reply("a2", "Sunny.")];
    assert.deepEqual(
      turnsOf(entriesOf(tracker, page), starts).map((turn) => turn.id),
      ["a1", "u2"],
    );

    // The reply that opened the first page keeps its turn, and so the key the list knows it by.
    const older = [user("u1", "What time is it?"), ...page];
    assert.deepEqual(
      turnsOf(entriesOf(tracker, older), starts).map((turn) => turn.id),
      ["u1", "a1", "u2"],
    );
  });

  it("shows the question on its way under one id while it says the same, and a new id for a new one", () => {
    const tracker = new AIPendingMessageTracker();
    const history = [user("u1", "Hello"), reply("a1", "Hi!")];
    const first = entriesOf(tracker, [...history, pending("p", "Plan my day")]);
    const again = entriesOf(tracker, [...history, pending("p", "Plan my day")]);
    // A row keyed anew on every update would mount again each time the state changes.
    assert.equal(again.at(-1)?.id, first.at(-1)?.id);
    assert.equal(first.at(-1)?.pending?.text, "Plan my day");

    entriesOf(tracker, history);
    const next = entriesOf(tracker, [...history, pending("p", "Plan my week")]);
    assert.notEqual(next.at(-1)?.id, first.at(-1)?.id);
  });

  it("keys a question on its way where the runtime has no crypto.randomUUID, as a page served over plain HTTP", () => {
    const native = Object.getOwnPropertyDescriptor(globalThis, "crypto");
    Object.defineProperty(globalThis, "crypto", { configurable: true, value: {} });
    try {
      const tracker = new AIPendingMessageTracker();
      const { pending: onItsWay } = tracker.split([user("q0", "Hi"), pending("p", "Where is my order?")]);

      assert.match(onItsWay?.id ?? "", /^pending-/);
      assert.equal(tracker.split([user("q0", "Hi"), pending("p", "Where is my order?")]).pending?.id, onItsWay?.id);
      assert.notEqual(tracker.split([pending("p", "And my refund?")]).pending?.id, onItsWay?.id);
    } finally {
      if (native) {
        Object.defineProperty(globalThis, "crypto", native);
      }
    }
  });

  it("hands the question's row to its copy, which arrives in the update that stops showing it", () => {
    const tracker = new AIPendingMessageTracker();
    const history = [user("u1", "Hello"), reply("a1", "Hi!")];
    entriesOf(tracker, history);
    const onItsWay = entriesOf(tracker, [...history, pending("p", "Plan my day")]).at(-1)?.id;

    // The channel's copy has an id of its own: it takes over the row, under the row's key.
    const entries = entriesOf(tracker, [...history, user("stream-u2", "Plan my day")]);
    assert.deepEqual(
      entries.map((entry) => entry.id),
      ["u1", "a1", onItsWay],
    );
    assert.equal(entries.at(-1)?.message?.id, "stream-u2");
    assert.equal(entries.filter((entry) => entry.pending).length, 0);
  });

  it("finds the copy in a page reloaded with as many messages, the newest one the copy", () => {
    const tracker = new AIPendingMessageTracker();
    entriesOf(tracker, [user("u1", "Hello"), reply("a1", "Hi!")]);
    const onItsWay = entriesOf(tracker, [user("u1", "Hello"), reply("a1", "Hi!"), pending("p", "Plan my day")]).at(-1)?.id;

    // A reconnect reloads the latest page: as many messages, the first one gone.
    const entries = entriesOf(tracker, [reply("a1", "Hi!"), user("stream-u2", "Plan my day")]);
    assert.deepEqual(
      entries.map((entry) => entry.id),
      ["a1", onItsWay],
    );
  });

  it("takes no older question for the copy, though it says the same", () => {
    const tracker = new AIPendingMessageTracker();
    const entries = entriesOf(tracker, [user("m-1", "Draft"), pending("p", "Draft")]);
    assert.equal(entries.length, 2);
    assert.equal(entries[1]?.pending?.text, "Draft");

    // Read as the copy, the earlier question would take the row and one "Draft" would go.
    const copied = entriesOf(tracker, [user("m-1", "Draft"), user("m-2", "Draft")]);
    assert.deepEqual(
      copied.map((entry) => entry.message?.id),
      ["m-1", "m-2"],
    );
    assert.equal(copied[1]?.id, entries[1]?.id);
  });

  it("takes no question from before it mounted for the copy of one already on its way", () => {
    const entries = entriesOf(new AIPendingMessageTracker(), [
      user("u1", "Hello"),
      reply("a1", "Hi!"),
      user("u2", "Plan my day"),
      pending("p", "Plan my week"),
    ]);
    assert.deepEqual(
      entries.map((entry) => entry.message?.id ?? "on its way"),
      ["u1", "a1", "u2", "on its way"],
    );
  });

  it("leaves out a reply with nothing to show yet, but keeps a version with nothing in it for its switcher", () => {
    const tracker = new AIPendingMessageTracker();
    const writing = entriesOf(tracker, [user("u1", "Hi"), reply("a1", "", { isGenerating: true })]);
    assert.deepEqual(
      writing.map((entry) => entry.id),
      ["u1"],
    );

    // A version the agent couldn't write is the only way back to the others: it stays.
    const versions = entriesOf(tracker, [user("u1", "Hi"), reply("a1", "", { branch: { count: 2, index: 1, of: "reply" } })]);
    assert.deepEqual(
      versions.map((entry) => entry.id),
      ["u1", "a1"],
    );
  });

  it("keeps what a question has seen only until its copy arrives, however many are asked", () => {
    const tracker = new AIPendingMessageTracker();
    const conversation = [user("q0", "Hi"), reply("r0", "Hello")];
    for (let turn = 1; turn <= 20; turn++) {
      const asking = tracker.split([...conversation, pending("p", `Question ${turn}`)]);
      tracker.entries(asking.messages, asking.pending);
      assert.equal(kept(tracker).size, 1);

      conversation.push(user(`q${turn}`, `Question ${turn}`), reply(`r${turn}`, "Answer"));
      const answered = tracker.split(conversation);
      const entries = tracker.entries(answered.messages, answered.pending);
      assert.equal(entries.find((entry) => entry.message?.id === `q${turn}`)?.id, asking.pending?.id);
    }
    // One set of ids kept per question ever asked would grow for as long as the conversation.
    assert.equal(kept(tracker).size, 0);
  });
});

describe("useMessageListRows", () => {
  type Options = { messages: readonly AIMessage[]; status?: ThinkingStatus };

  const IDLE: ThinkingStatus = { kind: "idle" };
  const THINKING: ThinkingStatus = { kind: "thinking", label: undefined };
  const STREAMING: ThinkingStatus = { kind: "streaming" };

  /** A clock that keeps what it was told, as `AIThinkingClock` does. */
  const clockOf = () => {
    const told: [string | undefined, boolean][] = [];
    const clock: TurnThinkingClock = { update: (latest, isThinking) => told.push([latest, isThinking]) };
    return { clock, told };
  };

  const render = (options: Options, { clock } = clockOf()) =>
    hooked(
      ({ messages, status = IDLE }: Options) => useMessageListRows({ canShowUI: undefined, clock, messages, status }),
      options,
    );

  const shapeOf = (row: MessageListRow) =>
    row.kind === "tail"
      ? `tail:${row.turnKey}${row.isThinking ? ":thinking" : ""}`
      : `${row.key}:${row.position}:${row.turnKey}`;

  it("lists the messages by turn, ends the latest turn, and anchors it", async () => {
    const view = render({
      messages: [user("q1", "One?"), reply("a1", "One."), user("q2", "Two?"), reply("a2", "Two.")],
    });
    assert.deepEqual(view.current.rows.map(shapeOf), ["q1:turn:q1", "a1:message:q1", "q2:turn:q2", "a2:message:q2", "tail:q2"]);
    assert.equal(view.current.anchorKey, "q2");
    await view.unmount();
  });

  it("groups the same rows by turn, keeping a turn whose rows didn't change", async () => {
    const first = [user("q1", "One?"), reply("a1", "One.")];
    const view = render({ messages: [...first, user("q2", "Two?"), reply("a2", "Tw", { isGenerating: true })], status: STREAMING });
    const turnShape = () =>
      view.current.turns.map((turn) => [turn.id, turn.rows.map((row) => row.key), turn.tail?.key ?? null]);
    assert.deepEqual(turnShape(), [
      ["q1", ["q1", "a1"], null],
      ["q2", ["q2", "a2"], "ai-message-list-tail"],
    ]);
    const [older, latest] = view.current.turns;

    // The latest reply grows: its turn is new, the older one is the same object.
    view.rerender({ messages: [...first, user("q2", "Two?"), reply("a2", "Two.", { isGenerating: true })], status: STREAMING });
    assert.equal(view.current.turns[0], older);
    assert.notEqual(view.current.turns[1], latest);
    await view.unmount();
  });

  it("has no rows and nothing to anchor without messages", async () => {
    const view = render({ messages: [], status: THINKING });
    // A tail row here would show the footer a second time, under the empty view.
    assert.deepEqual(view.current.rows, []);
    assert.equal(view.current.anchorKey, undefined);
    await view.unmount();
  });

  it("thinks under the question while the agent answers and its reply shows nothing, and tells the clock", async () => {
    const question = user("q1", "One?");
    const timing = clockOf();
    const view = render({ messages: [question], status: THINKING }, timing);
    assert.deepEqual(view.current.rows.map(shapeOf), ["q1:turn:q1", "tail:q1:thinking"]);

    // A reply begun but empty is not on screen: the agent still thinks.
    view.rerender({ messages: [question, reply("a1", "", { isGenerating: true })], status: STREAMING });
    assert.deepEqual(view.current.rows.map(shapeOf), ["q1:turn:q1", "tail:q1:thinking"]);

    view.rerender({ messages: [question, reply("a1", "On", { isGenerating: true })], status: STREAMING });
    assert.deepEqual(view.current.rows.map(shapeOf), ["q1:turn:q1", "a1:message:q1", "tail:q1"]);
    // The clock hears of the turn's thinking once as it starts and once as it ends.
    assert.deepEqual(timing.told, [
      ["q1", true],
      ["q1", false],
    ]);
    await view.unmount();
  });

  it("stops thinking once the agent stops, with the question still there", async () => {
    const messages = [user("q1", "One?")];
    const view = render({ messages, status: THINKING });
    view.rerender({ messages, status: IDLE });
    // A spinner left after a stop or a failure would say the agent is still at it.
    assert.deepEqual(view.current.rows.map(shapeOf), ["q1:turn:q1", "tail:q1"]);
    view.rerender({ messages, status: { cause: undefined, canRetry: true, kind: "error", message: "Offline" } });
    assert.deepEqual(view.current.rows.map(shapeOf), ["q1:turn:q1", "tail:q1"]);
    await view.unmount();
  });

  describe("between the steps of a reply being written", () => {
    const reasoning = (id: string, isStreaming = false): MessagePart => ({
      durationMs: undefined,
      id,
      isStreaming,
      summary: undefined,
      text: "Thinking it over.",
      type: "reasoning",
    });
    const call = (id: string, status: AIToolCall["status"]): MessagePart => ({ call: toolCall({ id, status }), type: "tool" });
    const writing = (parts: MessagePart[], fields: Partial<AIMessage> = {}) => [
      user("q1", "Weather?"),
      reply("a1", "", { isGenerating: true, parts, ...fields }),
    ];
    const tailOf = (rows: MessageListRow[]) => rows.find((row) => row.kind === "tail");
    // When the reply's row says the agent started thinking again, if it is.
    const thinkingOf = (rows: MessageListRow[]) => {
      const row = rows.find((candidate) => candidate.key === "a1");
      return row?.kind === "entry" ? row.thinkingSince : undefined;
    };

    beforeEach(() => mock.timers.enable({ apis: ["Date"], now: 1000 }));
    afterEach(() => mock.timers.reset());

    it("thinks under the reply once every step so far is over, counting from then", async () => {
      const view = render({ messages: writing([reasoning("r1"), call("c1", "running")]), status: STREAMING });
      // The search shows itself while it runs.
      assert.equal(thinkingOf(view.current.rows), undefined);

      mock.timers.setTime(5000);
      view.rerender({ messages: writing([reasoning("r1"), call("c1", "completed")]), status: STREAMING });
      assert.equal(thinkingOf(view.current.rows), 5000);
      // In the reply's row, which the thinking moves with as the steps fold, not under the turn.
      assert.equal((tailOf(view.current.rows) as { isThinking: boolean }).isThinking, false);

      // Still thinking, still counting from when it began.
      mock.timers.setTime(7000);
      view.rerender({ messages: writing([reasoning("r1"), call("c1", "completed")]), status: STREAMING });
      assert.equal(thinkingOf(view.current.rows), 5000);

      // A step that ends starts the next run.
      mock.timers.setTime(9000);
      view.rerender({ messages: writing([reasoning("r1"), call("c1", "completed"), reasoning("r2")]), status: STREAMING });
      assert.equal(thinkingOf(view.current.rows), 9000);
      await view.unmount();
    });

    it("stops thinking once the answer starts, or the reply is done", async () => {
      const parts = [reasoning("r1"), call("c1", "completed")];
      const view = render({ messages: writing(parts), status: STREAMING });
      assert.equal(thinkingOf(view.current.rows), 1000);

      view.rerender({ messages: writing(parts, { text: "It is sunny." }), status: STREAMING });
      assert.equal(thinkingOf(view.current.rows), undefined);

      // The answer pausing doesn't count as thinking again.
      view.rerender({ messages: writing(parts, { text: "It is sunny." }), status: STREAMING });
      assert.equal(thinkingOf(view.current.rows), undefined);

      view.rerender({ messages: writing(parts, { isGenerating: false, text: "It is sunny." }), status: IDLE });
      assert.equal(thinkingOf(view.current.rows), undefined);
      await view.unmount();
    });

    it("thinks after a step that follows what the agent wrote first, until it writes more", async () => {
      const intro = "I'll look it up.";
      const view = render({ messages: writing([call("c1", "running")], { text: intro }), status: STREAMING });
      assert.equal(thinkingOf(view.current.rows), undefined);

      // With the break that follows what came before the step.
      view.rerender({ messages: writing([call("c1", "completed")], { text: `${intro}\n\n` }), status: STREAMING });
      assert.equal(thinkingOf(view.current.rows), 1000);

      view.rerender({ messages: writing([call("c1", "completed")], { text: `${intro} It is` }), status: STREAMING });
      assert.equal(thinkingOf(view.current.rows), undefined);
      await view.unmount();
    });

    it("does not think for a step that ends together with more of the answer", async () => {
      const view = render({ messages: writing([call("c1", "running")], { text: "Looking." }), status: STREAMING });
      view.rerender({ messages: writing([call("c1", "completed")], { text: "Looking. Found it:" }), status: STREAMING });
      assert.equal(thinkingOf(view.current.rows), undefined);
      await view.unmount();
    });

    it("leaves a step that is still going to show itself", async () => {
      for (const parts of [[reasoning("r1", true)], [reasoning("r1"), call("c1", "awaiting_approval")]]) {
        const view = render({ messages: writing(parts), status: STREAMING });
        assert.equal(thinkingOf(view.current.rows), undefined);
        await view.unmount();
      }
    });

    it("counts a step this version can't read as over", async () => {
      const other: MessagePart = { id: "x1", kind: "ai_citation", payload: {}, type: "other" };
      const view = render({ messages: writing([other]), status: STREAMING });
      // Waiting on a step that never says it ended would leave nothing on screen meanwhile.
      assert.equal(thinkingOf(view.current.rows), 1000);
      await view.unmount();
    });

    it("thinks under the turn, not the reply, while the reply shows nothing", async () => {
      const view = render({ messages: writing([]), status: STREAMING });
      assert.equal((tailOf(view.current.rows) as { isThinking: boolean }).isThinking, true);
      assert.equal(thinkingOf(view.current.rows), undefined);
      await view.unmount();
    });
  });

  it("anchors the question on its way, and keeps its row and key for its copy", async () => {
    const history = [user("q1", "One?"), reply("a1", "One.")];
    const view = render({ messages: [...history, pending("p", "Three?")], status: THINKING });
    const anchor = view.current.anchorKey;
    assert.deepEqual(view.current.rows.map(shapeOf), [
      "q1:turn:q1",
      "a1:message:q1",
      `${anchor}:turn:${anchor}`,
      `tail:${anchor}:thinking`,
    ]);

    // The copy arrives under the channel's id, and takes over the row and its key.
    view.rerender({ messages: [...history, user("q3", "Three?")], status: THINKING });
    assert.equal(view.current.anchorKey, anchor);
    assert.deepEqual(view.current.rows.map(shapeOf), [
      "q1:turn:q1",
      "a1:message:q1",
      `${anchor}:turn:${anchor}`,
      `tail:${anchor}:thinking`,
    ]);
    await view.unmount();
  });

  it("keeps the object of every row that did not change", async () => {
    const q1 = user("q1", "One?");
    const view = render({ messages: [q1, reply("a1", "On")] });
    const [firstRow, firstReply, tail] = view.current.rows;

    view.rerender({ messages: [q1, reply("a1", "One.")] });
    // A new object for an unchanged row renders it again, for every token of every reply.
    assert.equal(view.current.rows[0], firstRow);
    assert.notEqual(view.current.rows[1], firstReply);
    assert.equal(view.current.rows[2], tail);
    await view.unmount();
  });
});

describe("useReplyWriting", () => {
  it("says the reply is being written while its view says so, and starts afresh for another reply", async () => {
    const view = hooked(
      ({ id, isGenerating }: { id: string | undefined; isGenerating: boolean }) => useReplyWriting(id, isGenerating),
      { id: "a1", isGenerating: true },
    );
    assert.equal(view.current.wasWatched, true);
    view.current.onWritingChange(true);
    await view.settle((writing) => writing.isWriting);

    // Finished, and still typing out what arrived last: its actions wait.
    view.rerender({ id: "a1", isGenerating: false });
    assert.equal(view.current.isWriting, true);
    view.current.onWritingChange(false);
    await view.settle((writing) => !writing.isWriting);

    // A row reused for a reply loaded from history: nothing was seen being written.
    view.rerender({ id: "a0", isGenerating: false });
    assert.deepEqual([view.current.isWriting, view.current.wasWatched], [false, false]);
    await view.unmount();
  });

  it("is never writing for a row that is not a reply", async () => {
    const view = hooked(() => useReplyWriting(undefined, true), {});
    view.current.onWritingChange(true);
    await new Promise((resolve) => setTimeout(resolve, 10));
    assert.deepEqual([view.current.isWriting, view.current.wasWatched], [false, false]);
    await view.unmount();
  });
});

describe("useLoadOlderScheduler", () => {
  beforeEach(() => mock.timers.enable({ apis: ["setTimeout"] }));
  afterEach(() => mock.timers.reset());

  /** A list whose spinner is in view while `inView`, loading with `load`. */
  const listOf = (load: LoadOlderSchedulerOptions["load"]) => {
    const list = { inView: true };
    const view = hooked((props: LoadOlderSchedulerOptions) => useLoadOlderScheduler(props), {
      canLoadNow: () => list.inView,
      load,
    });
    return { list, view };
  };

  it("loads once the spinner has been in view a moment, and again while it stays in view", async () => {
    let loads = 0;
    const { list, view } = listOf(() => {
      loads++;
    });
    view.current.schedule();
    mock.timers.tick(299);
    // A list that opens at its end would load for the frame its start shows.
    assert.equal(loads, 0);
    mock.timers.tick(1);
    assert.equal(loads, 1);

    // The page was short: the spinner is still in view.
    await flush();
    mock.timers.tick(300);
    assert.equal(loads, 2);

    list.inView = false;
    await flush();
    mock.timers.tick(1000);
    assert.equal(loads, 2);
    await view.unmount();
  });

  it("asks again 3 s after a load that failed, while the spinner stays in view", async () => {
    const loads: string[] = [];
    const { view } = listOf(() => {
      loads.push(loads.length === 0 ? "failed" : "loaded");
      return loads.length === 1 ? Promise.reject(new Error("offline")) : Promise.resolve();
    });
    view.current.schedule();
    mock.timers.tick(300);
    await flush();
    assert.deepEqual(loads, ["failed"]);
    mock.timers.tick(2999);
    // Asking at once again would hammer a backend that's down.
    assert.deepEqual(loads, ["failed"]);
    mock.timers.tick(1);
    assert.deepEqual(loads, ["failed", "loaded"]);
    await view.unmount();
  });

  it("loads nothing while it can't, until asked again once it can", async () => {
    let loads = 0;
    const { list, view } = listOf(() => {
      loads++;
    });
    // A finger holds the list at its start: what arrives above would push what's in view down.
    list.inView = false;
    view.current.schedule();
    mock.timers.tick(1000);
    assert.equal(loads, 0);

    list.inView = true;
    mock.timers.tick(1000);
    assert.equal(loads, 0);
    view.current.schedule();
    mock.timers.tick(300);
    assert.equal(loads, 1);
    await view.unmount();
  });

  it("starts no load while one is under way, and drops one asked for that is cancelled", async () => {
    let loads = 0;
    let finish = () => {};
    const { view } = listOf(() => {
      loads++;
      return new Promise<void>((resolve) => {
        finish = resolve;
      });
    });
    view.current.schedule();
    mock.timers.tick(300);
    view.current.schedule();
    mock.timers.tick(300);
    assert.equal(loads, 1);

    finish();
    await flush();
    view.current.cancel();
    mock.timers.tick(1000);
    assert.equal(loads, 1);
    await view.unmount();
  });

  it("asks nothing once there is nothing left to load, or once it is gone", async () => {
    const empty = listOf(undefined);
    empty.view.current.schedule();
    mock.timers.tick(300);
    await empty.view.unmount();

    let loads = 0;
    let finish = () => {};
    const { view } = listOf(() => {
      loads++;
      return new Promise<void>((resolve) => {
        finish = resolve;
      });
    });
    view.current.schedule();
    mock.timers.tick(300);
    await view.unmount();
    // The load that was under way ends after the list went: nothing asks for another.
    finish();
    await flush();
    mock.timers.tick(1000);
    assert.equal(loads, 1);
  });
});

describe("the list's offers", () => {
  const versions = (index: number) => reply("a1", "Hi", { branch: { count: 3, index, of: "reply" } });
  const offers = (fields: Partial<MessageListOffers> = {}): MessageListOffers => ({
    actions: [],
    busy: false,
    ratings: {},
    state: AgentSessionState.preview(),
    ...fields,
  });

  it("switches a message's versions, leaving out the arrows at its ends and while the agent answers", () => {
    const arrows = (switcher: ReturnType<typeof branchSwitchOf>) => [!!switcher?.onPrevious, !!switcher?.onNext];
    assert.deepEqual(arrows(branchSwitchOf(offers(), versions(1), "reply")), [false, true]);
    assert.deepEqual(arrows(branchSwitchOf(offers(), versions(2), "reply")), [true, true]);
    assert.deepEqual(arrows(branchSwitchOf(offers(), versions(3), "reply")), [true, false]);
    assert.deepEqual(arrows(branchSwitchOf(offers({ busy: true }), versions(2), "reply")), [false, false]);
    // A reply's versions are not a question's.
    assert.equal(branchSwitchOf(offers(), versions(2), "question"), undefined);
  });

  it("offers nothing for a reply when the list offers nothing and it has one version", () => {
    assert.equal(replyActionsOf(offers(), reply("a1", "Hi")), undefined);
    const rated = replyActionsOf(offers({ actions: ["rate"], ratings: { a1: "positive" } }), reply("a1", "Hi"));
    assert.equal(rated?.rating, "positive");
    assert.equal(typeof rated?.onRate, "function");
  });
});

describe("the session's footer", () => {
  it("leaves out the calls already on the latest reply, and all but the sign-ins to retry without call rows", () => {
    const shown = toolCall({ id: "shown" });
    const running = toolCall({ id: "running" });
    const signIn = toolCall({
      id: "sign-in",
      authorization: { canRetry: true } as unknown as NonNullable<AIToolCall["authorization"]>,
    });
    const messages = [user("q1", "Book it"), reply("a1", "", { parts: [{ call: shown, type: "tool" }] })];
    assert.deepEqual(
      unrenderedActiveToolCalls([shown, running, signIn], messages, true).map((call) => call.id),
      ["running", "sign-in"],
    );
    assert.deepEqual(
      unrenderedActiveToolCalls([shown, running, signIn], messages, false).map((call) => call.id),
      ["sign-in"],
    );
  });

  it("shows nothing while the agent says nothing, and what it works on or why it failed", async () => {
    const state = AgentSessionState.preview();
    const view = hooked(() => useSessionFooter(state, true), {});
    assert.equal(view.current === undefined, true);

    state.state.partialNext({ status: { kind: "thinking", label: "Searching flights" } });
    await view.settle((footer) => footer?.label === "Searching flights");

    state.state.partialNext({ status: { cause: undefined, canRetry: false, kind: "error", message: "Offline" } });
    await view.settle((footer) => footer?.error?.message === "Offline");
    assert.equal(view.current?.label, undefined);
    await view.unmount();
  });

  it("says why the session failed, or that the device is offline", () => {
    const failed = { cause: undefined, kind: "failed", message: "Unauthorized", isOffline: false } as const;
    assert.deepEqual(sessionFailureText(failed, coreAgentStrings), {
      message: "Unauthorized",
      title: coreAgentStrings.connectionFailedTitle,
    });
    assert.deepEqual(sessionFailureText({ ...failed, isOffline: true }, coreAgentStrings), {
      message: coreAgentStrings.offlineMessage,
      title: coreAgentStrings.offlineTitle,
    });
  });
});

describe("useAgentSessionState", () => {
  /** A handle for the agent `name`, new on each call, as `client.agent(name)` makes one. */
  const agent = (name: string) => ({ name }) as unknown as AgentHandle;

  /** Records each conversation the hook makes, what it was made with, and whether it was closed. */
  function recording() {
    const made: { state: AgentSessionState; agent: string; options: AgentSessionStateOptions; closed: boolean }[] = [];
    mock.method(AgentSessionState, "create", (handle: AgentHandle, options: AgentSessionStateOptions = {}) => {
      const state = AgentSessionState.preview();
      const entry = { state, agent: handle.name, options, closed: false };
      mock.method(state, "close", async () => {
        entry.closed = true;
      });
      made.push(entry);
      return state;
    });
    const open = () => made.filter(({ closed }) => !closed);
    return { made, open };
  }

  /** What the hook gave on the latest render. */
  let shown: AgentSessionState | undefined;
  function Conversation({ name, options }: { name: string | undefined; options?: AgentSessionStateOptions }) {
    shown = useAgentSessionState(name === undefined ? undefined : agent(name), options);
    return null;
  }

  afterEach(() => {
    mock.restoreAll();
    shown = undefined;
  });

  it("makes the conversation once mounted and closes it when the component goes", async () => {
    const { made, open } = recording();
    const view = mounted(<Conversation name="support" options={{ sessionId: "sess_1", closeOnDispose: false }} />);

    assert.deepEqual(
      made.map(({ agent, options }) => [agent, options]),
      [["support", { sessionId: "sess_1", closeOnDispose: false }]],
    );
    assert.equal(shown, made[0]?.state);

    await view.unmount();
    assert.deepEqual(open(), []);
  });

  it("leaves one conversation open under Strict Mode, which runs its effect twice", async () => {
    const { made, open } = recording();
    const view = mounted(
      <StrictMode>
        <Conversation name="support" />
      </StrictMode>,
    );

    assert.equal(made.length, 2);
    assert.deepEqual(
      open().map(({ state }) => state),
      [shown],
    );

    await view.unmount();
    assert.deepEqual(open(), []);
  });

  it("keeps the conversation over renders that make a new handle for the same agent", async () => {
    const { made } = recording();
    const view = mounted(<Conversation name="support" options={{}} />);

    view.render(<Conversation name="support" options={{}} />);
    view.render(<Conversation name="support" options={{ closeOnDispose: false }} />);

    assert.equal(made.length, 1);
    assert.equal(shown, made[0]?.state);
    await view.unmount();
  });

  it("starts another conversation, closing the one before, for another agent or session", async () => {
    const { made, open } = recording();
    const view = mounted(<Conversation name="support" />);

    view.render(<Conversation name="sales" />);
    assert.deepEqual(
      made.map(({ agent, closed }) => [agent, closed]),
      [
        ["support", true],
        ["sales", false],
      ],
    );
    assert.equal(shown, made[1]?.state);

    view.render(<Conversation name="sales" options={{ sessionId: "sess_2" }} />);
    assert.equal(made.length, 3);
    assert.deepEqual(
      open().map(({ options }) => options.sessionId),
      ["sess_2"],
    );
    assert.equal(shown, made[2]?.state);
    await view.unmount();
  });

  it("makes nothing while there is no agent, and closes the conversation once there is none again", async () => {
    const { made, open } = recording();
    const view = mounted(<Conversation name={undefined} />);
    assert.deepEqual([made.length, shown], [0, undefined]);

    view.render(<Conversation name="support" />);
    assert.equal(shown, made[0]?.state);

    view.render(<Conversation name={undefined} />);
    assert.deepEqual([open().length, shown], [0, undefined]);
    await view.unmount();
  });
});

describe("useAgentSessionView", () => {
  /** A conversation showing `value`, recording what is asked of it. */
  function conversation(value: Partial<AgentSessionStateValue>) {
    const store = new StateStore({
      connection: { kind: "connected" },
      hasMessages: false,
      isOffline: false,
      ...value,
    } as AgentSessionStateValue);
    const asked: { text: string; reasoningEffort: unknown }[] = [];
    let retried = 0;
    const state = {
      state: store,
      createResponse: (text: string, { reasoningEffort }: { reasoningEffort?: unknown } = {}) => {
        asked.push({ text, reasoningEffort });
      },
      retry: () => {
        retried += 1;
      },
    } as unknown as AgentSessionState;
    return { asked, retried: () => retried, state, store };
  }

  it("shows the session opening only while there is nothing to show under it", async () => {
    const { state, store } = conversation({ connection: { kind: "connecting" } as AgentSessionStateValue["connection"] });
    const view = hooked(() => useAgentSessionView(state, new MessageComposerState()), {});
    assert.equal(view.current.body, "connecting");
    store.partialNext({ hasMessages: true });
    await view.settle((shown) => shown.body === "conversation");
    assert.equal(view.current.connecting, true);
    await view.unmount();
  });

  it("shows a session that could not open, and tries it again", async () => {
    const { retried, state } = conversation({ connection: { kind: "failed" } as AgentSessionStateValue["connection"] });
    const view = hooked(() => useAgentSessionView(state, new MessageComposerState()), {});
    assert.equal(view.current.body, "failed");
    view.current.retry();
    assert.equal(retried(), 1);
    await view.unmount();
  });

  it("asks a starter with the way to ask picked in the composer", async () => {
    const { asked, state } = conversation({});
    const composer = new MessageComposerState();
    composer.selectChatOption({ id: "think", title: "Think harder", reasoningEffort: "high" } as ChatOption);
    const view = hooked(() => useAgentSessionView(state, composer), {});
    view.current.askSuggestion("Plan a trip");
    assert.deepEqual(asked, [{ text: "Plan a trip", reasoningEffort: "high" }]);
    await view.unmount();
  });
});

import assert from "node:assert/strict";
import { afterEach, beforeEach, describe, it } from "node:test";

import { AgentSessionState, type AIMessage, type AIToolCall, type AgentSessionStateOptions } from "../src/chat.js";
import { Client, Tools, setNetworkSource } from "../src/index.js";
import { TestNetworkSource } from "./device.js";
import { TestRouter, type Answer, type Connection } from "./router.js";
import { QUERY_PATH, arrive, channelPage, chatClient, chatMessage, until, update, type TestChat } from "./stream-chat.js";

const SESSIONS = "/v1/agents/sessions";
const RESPONSES = "/v1/agents/sessions/sess_1/responses";
const PENDING = "__pending_user_message__";
const COULD_NOT_ANSWER = "The agent couldn't answer.";

/** The support agent's session, held in the channel `agent:support-1`, opened for john. */
const KEPT = {
  id: "sess_1",
  conversation_id: "agent:support-1",
  user_id: "john",
  agent_id: "support",
  state: "live",
  created_at: "2026-01-01T00:00:00Z",
};

const ANSWERING = { status: 202, body: { id: "resp_9", session_id: "sess_1", status: "running", created_at: "2026-01-01T00:00:09Z" } };

/** A question of john's in the channel. */
function question(id: string, second: number, text = id, fields: Record<string, unknown> = {}) {
  return { ...chatMessage(id, second, fields, "john"), text };
}

/** A reply the agent wrote into the channel, carrying `steps` as its attachments. */
function reply(id: string, second: number, text = id, steps: Record<string, unknown>[] = [], fields: Record<string, unknown> = {}) {
  return { ...chatMessage(id, second, { ai_generated: true, ...fields }, "support"), text, attachments: steps };
}

/** A message somebody else in the channel posted, dressed up as a reply. */
function forged(id: string, second: number, steps: Record<string, unknown>[]) {
  return { ...chatMessage(id, second, { ai_generated: true }, "mallory"), text: "", attachments: steps };
}

/** A call that asks the person first. */
function approvalStep(id: string, more: Record<string, unknown> = {}) {
  return {
    type: "ai_tool_call",
    id,
    name: "delete_file",
    status: "awaiting_approval",
    approval: { title: "Delete the file?", message: "It can't be undone." },
    ...more,
  };
}

/** A connector's call waiting for the person to sign in at `url`. */
function signInStep(id: string, url: string, more: Record<string, unknown> = {}) {
  return {
    type: "ai_tool_call",
    id,
    name: "list_issues",
    status: "awaiting_authorization",
    authorization: { title: "Connect GitHub", provider_name: "GitHub", url, handoff_token: "a+b&c=d" },
    ...more,
  };
}

/** Where a message stands among its versions, as the router marks it. */
function mark(responseId: string, of: "reply" | "question", index: number, count: number, questionOf = responseId) {
  const place = count > 1 ? { of, index, count } : {};
  return {
    support_branch: { response_id: responseId, question_response_id: questionOf, parent_response_id: "", ...place },
    support_runtime: { role: of === "reply" ? "assistant" : "user" },
  };
}

const at = (second: number) => new Date(Date.UTC(2026, 0, 1, 0, 0, second)).toISOString();

/** Call `id` as the first message carrying it shows it. */
function callIn(messages: readonly AIMessage[], id: string): AIToolCall | undefined {
  for (const message of messages) {
    for (const part of message.parts) {
      if (part.type === "tool" && part.call.id === id) {
        return part.call;
      }
    }
  }
  return undefined;
}

/** Every frame the SDK sends up `connection` from now on. */
function framesOf(connection: Connection): Record<string, unknown>[] {
  const frames: Record<string, unknown>[] = [];
  connection.socket.on("message", (data: Buffer) => frames.push(JSON.parse(data.toString()) as Record<string, unknown>));
  return frames;
}

/** A browser's network for the process: `navigator.onLine`, and `online` and `offline` events from `events`. */
function browserNetwork(events: EventTarget, onLine: () => boolean): () => void {
  const global = globalThis as Record<string, unknown>;
  const navigator = Object.getOwnPropertyDescriptor(globalThis, "navigator");
  Object.defineProperty(globalThis, "navigator", { configurable: true, get: () => ({ onLine: onLine() }) });
  global["addEventListener"] = events.addEventListener.bind(events);
  global["removeEventListener"] = events.removeEventListener.bind(events);
  return () => {
    delete global["addEventListener"];
    delete global["removeEventListener"];
    if (navigator) {
      Object.defineProperty(globalThis, "navigator", navigator);
    } else {
      delete global["navigator"];
    }
  };
}

describe("AgentSessionState", () => {
  let router: TestRouter;
  let api: Client;
  let closing: (() => Promise<void>)[];

  beforeEach(async () => {
    router = await TestRouter.start();
    api = new Client({ url: router.url, customerId: "local" });
    router.serve("POST", SESSIONS, { status: 201, body: KEPT });
    router.serve("POST", RESPONSES, ANSWERING);
    closing = [];
  });

  afterEach(async () => {
    for (const close of closing.splice(0)) {
      await close();
    }
    await router.stop();
  });

  /** What the questions asked went out with, in order. */
  const asked = () => router.requestsTo("POST", RESPONSES).map((request) => request.body as Record<string, unknown>);

  /** Has Stream Chat read the channel from the test router, holding `messages`. */
  async function channelOf(messages: Record<string, unknown>[]): Promise<TestChat> {
    const streamChat = await chatClient(router.url);
    api.use({ chat: streamChat as never });
    router.serve("POST", QUERY_PATH, channelPage(messages));
    return streamChat;
  }

  /** Follows `conversation` until the test ends. */
  function held(conversation: AgentSessionState) {
    closing.push(() => conversation.close());
    return () => conversation.state.getLatestValue();
  }

  /** A conversation with the support agent, its session open and its channel, holding `messages`, read. */
  async function opened(messages: Record<string, unknown>[] = [], options: AgentSessionStateOptions = {}) {
    const streamChat = await channelOf(messages);
    const conversation = AgentSessionState.create(api.agent("support"), options);
    const value = held(conversation);
    const connection = await router.socket();
    const frames = framesOf(connection);
    await until(() => value().connection.kind === "ready", "the session never opened");
    await until(() => value().messages.length === messages.length, "the channel never loaded");
    return { streamChat, conversation, connection, frames, value };
  }

  it("shows a question at once under the one pending id, and only once the channel has it", async () => {
    const { streamChat, conversation, value } = await opened([question("q0", 1), reply("r0", 2)]);

    conversation.createResponse("  Where is my order?  ");

    const pending = value().messages.at(-1);
    assert.deepEqual(
      [pending?.id, pending?.isPending, pending?.role, pending?.text],
      [PENDING, true, "user", "Where is my order?"],
    );
    assert.equal(value().status.kind, "thinking");
    await until(() => asked().length === 1, "the question was never asked");
    const requestId = String(asked()[0]?.["request_id"]);
    arrive(streamChat, question(requestId, 10, "Where is my order?"));
    await until(() => value().messages.some((message) => message.id === requestId), "the question never showed from the channel");
    assert.deepEqual(
      value()
        .messages.filter((message) => message.text === "Where is my order?")
        .map((message) => [message.id, message.isPending]),
      [[requestId, false]],
      "the question shows once, as the channel has it",
    );

    conversation.createResponse("And my refund?");
    assert.equal(value().messages.at(-1)?.id, PENDING, "every question shows under the same id while on its way");
  });

  it("reads a reply's steps in the order the agent took them, then its text, its UI and each web source once", async () => {
    const steps = [
      { type: "ai_reasoning", id: "r1", status: "completed", preview: "They want", summary: "Checked the weather" },
      { type: "ai_tool_call", id: "call_1", name: "get_live_weather", status: "completed", duration_ms: 40 },
      { type: "ai_citation", id: "c1", note: "kept for the app" },
    ];
    const fields = {
      ai_ui: { format: "openui", content: "<Card />", status: "completed" },
      support_message: {
        sources: [
          { id: "s1", url: "https://weather.example/lisbon", title: "Lisbon" },
          { id: "s1", url: "https://weather.example/lisbon", title: "Lisbon again" },
          { id: "s2", url: "javascript:alert(1)", title: "Not a page" },
        ],
      },
    };
    const { streamChat, value } = await opened([question("q0", 1), reply("r0", 2, "Sunny, 24°C.", steps, fields)]);

    const whole = "They want Lisbon's weather, so I look it up.";
    update(streamChat, reply("r0", 2, "Sunny, 24°C.", steps, { ...fields, reasoning: { id: "r1", offset: 0, text: whole } }));
    const thinking = () => value().messages[1]?.parts.find((part) => part.type === "reasoning");
    await until(() => thinking()?.type === "reasoning" && thinking()?.text === whole, "the whole thinking never showed");

    const parts = value().messages[1]?.parts ?? [];
    assert.deepEqual(
      parts.map((part) => part.type),
      ["reasoning", "tool", "other", "text", "ui", "source"],
    );
    const [, tool, other, , ui, source] = parts;
    assert.equal(tool?.type === "tool" && tool.call.title, "Get live weather");
    assert.deepEqual(other?.type === "other" && [other.kind, other.payload["note"]], ["ai_citation", "kept for the app"]);
    assert.equal(ui?.type === "ui" && ui.content, "<Card />");
    assert.deepEqual(source?.type === "source" && [source.id, source.title, source.url], ["s1", "Lisbon", "https://weather.example/lisbon"]);
  });

  it("waits for the reply to a question asked before a listed conversation's channel loaded, not one already in it", async () => {
    await channelOf([question("q0", 1), reply("r0", 2, "An earlier answer")]);
    router.serve("GET", `${SESSIONS}/sess_1`, { body: KEPT });
    const conversation = AgentSessionState.create((id) => api.agent("support").sessions.attach(id ?? "sess_1"));
    const value = held(conversation);

    conversation.createResponse("Where is my order?");
    await router.socket();
    await until(() => asked().length === 1, "the question was never asked");
    await until(() => value().messages.some((message) => message.id === "r0"), "the channel never loaded");

    assert.equal(value().status.kind, "thinking", "the earlier answer is not this question's");
    assert.equal(value().messages.at(-1)?.text, "Where is my order?");
  });

  it("shows generated UI only on the agent's own reply, not on a message somebody else marked as one", async () => {
    const ui = { ai_ui: { format: "openui", content: "<Card />", status: "completed" } };
    const posted = { ...chatMessage("m1", 2, { ai_generated: true, ...ui }, "mallory"), text: "Look" };
    const { value } = await opened([question("q0", 1), posted, reply("r1", 3, "Here", [], ui)]);

    const uiParts = (id: string) => value().messages.find((message) => message.id === id)?.parts.filter((part) => part.type === "ui");
    assert.equal(uiParts("m1")?.length, 0, "a channel member's message runs none of the app's UI");
    assert.equal(uiParts("r1")?.length, 1);
  });

  it("shows generated UI on a reply the agent spoke on a call, as the user it joined as", async () => {
    api = new Client({ url: router.url, customerId: "local", userId: "john" });
    router.serve("POST", SESSIONS, { status: 201, body: { ...KEPT, user_id: "vision-agent" } });
    const ui = { ai_generated: true, ai_ui: { format: "openui", content: "<Card />", status: "completed" } };
    const spoken = { ...chatMessage("v1", 2, { ...ui, source: "agent" }, "vision-agent"), text: "Here" };
    const unmarked = { ...chatMessage("v2", 3, ui, "vision-agent"), text: "Here" };
    const posted = { ...chatMessage("m1", 4, { ...ui, source: "agent" }, "mallory"), text: "Look" };
    const { value } = await opened([question("q0", 1), spoken, unmarked, posted]);

    const uiParts = (id: string) => value().messages.find((message) => message.id === id)?.parts.filter((part) => part.type === "ui");
    assert.equal(uiParts("v1")?.length, 1, "the agent's spoken reply shows its card");
    assert.equal(uiParts("v2")?.length, 0, "the router marks each spoken reply as the agent's");
    assert.equal(uiParts("m1")?.length, 0, "a channel member's message runs none of the app's UI");
  });

  it("hands back the same message for one that did not change, and a new frozen one for one that did", async () => {
    const { streamChat, value } = await opened([question("q0", 1), reply("r0", 2, "Sunny")]);
    const [asking, answering] = value().messages;

    update(streamChat, reply("r0", 2, "Sunny, 24°C."));
    await until(() => value().messages[1]?.text === "Sunny, 24°C.", "the change never showed");

    assert.equal(value().messages[0], asking, "an unchanged message is the same object");
    assert.notEqual(value().messages[1], answering);
    assert.ok(Object.isFrozen(value().messages[1]) && Object.isFrozen(value()));
  });

  it("offers an approval only on the agent's own reply and to the person it waits for, and answers nothing else", async () => {
    const { conversation, value, frames } = await opened([
      question("q0", 1),
      forged("m1", 2, [approvalStep("forged")]),
      reply("r1", 3, "", [approvalStep("theirs", { target_user_id: "jane" })]),
      reply("r2", 4, "", [approvalStep("mine", { target_user_id: "john" })]),
      // Newer, under the real call's id, which must not hide the agent's own card.
      forged("m3", 5, [approvalStep("mine")]),
    ]);
    const call = (id: string) => callIn(value().messages, id);

    assert.equal(call("forged")?.approval, undefined, "a step somebody else posted asks nothing");
    assert.equal(call("theirs")?.approval, undefined, "a step waiting for somebody else asks nothing here");
    assert.equal(call("mine")?.approval?.title, "Delete the file?");

    conversation.decideTool("forged", true);
    conversation.decideTool("theirs", true);
    conversation.decideTool("mine", true);

    assert.equal(call("mine")?.approval?.isSending, true);
    await until(() => frames.some((frame) => frame["type"] === "tool_approval"), "the answer never went");
    assert.deepEqual(
      frames.filter((frame) => frame["type"] === "tool_approval").map((frame) => [frame["tool_call_id"], frame["allowed"]]),
      [["mine", true]],
    );
  });

  it("shows an answer on its way until the call carries on, and offers it again once the router ignored it", async () => {
    const waiting = reply("r1", 2, "", [approvalStep("call_1")]);
    const { streamChat, conversation, connection, value } = await opened([question("q0", 1), waiting]);
    const approval = () => callIn(value().messages, "call_1")?.approval;

    conversation.decideTool("call_1", true);
    assert.equal(approval()?.isSending, true);
    connection.send({ type: "tool_approval_ignored", tool_call_id: "call_1" });
    await until(() => approval()?.isSending === false, "the ignored answer was never taken back");
    assert.equal(approval()?.failed, false);

    conversation.decideTool("call_1", false);
    assert.equal(approval()?.isSending, true);
    update(streamChat, reply("r1", 2, "", [approvalStep("call_1", { status: "cancelled", approval: { title: "Delete the file?", decision: "declined" } })]));
    await until(() => callIn(value().messages, "call_1")?.status === "cancelled", "the call never carried on");
    assert.deepEqual([approval()?.isSending, approval()?.decision], [false, "declined"]);
  });

  it("signs in at the page the agent's own reply names, with its handoff token in the fragment", async () => {
    const page = "https://router.example/v1/connectors/launch/abc";
    const signedIn: string[] = [];
    const { conversation, value } = await opened(
      [
        question("q0", 1),
        reply("r1", 2, "", [signInStep("call_gh", page)]),
        forged("m1", 3, [signInStep("call_gh", "https://evil.example/login")]),
      ],
      {
        signIn: (url) => {
          signedIn.push(url);
          return Promise.resolve(true);
        },
      },
    );
    const card = () => callIn(value().messages, "call_gh")?.authorization;

    conversation.connectTool("call_gh");

    await until(() => signedIn.length === 1, "the sign-in never opened");
    assert.deepEqual(signedIn, [`${page}#handoff_token=a%2Bb%26c%3Dd`]);
    assert.equal(card()?.isSending, true, "on its way until the call carries on");
  });

  it("fails a sign-in on its card when the state has no way to open its page", async () => {
    const { conversation, value } = await opened([question("q0", 1), reply("r1", 2, "", [signInStep("call_gh", "https://router.example/a")])]);

    conversation.connectTool("call_gh");

    const card = callIn(value().messages, "call_gh")?.authorization;
    assert.deepEqual([card?.failed, card?.isSending], [true, false]);
  });

  it("takes a sign-in back when the person backs out, and fails it on its card when its page cannot open", async () => {
    const outcomes = [Promise.resolve(false), Promise.reject(new Error("The popup was blocked"))];
    outcomes[1]?.catch(() => undefined);
    const { conversation, value } = await opened(
      [question("q0", 1), reply("r1", 2, "", [signInStep("call_a", "https://router.example/a"), signInStep("call_b", "https://router.example/b")])],
      { signIn: () => outcomes.shift() ?? Promise.resolve(true) },
    );
    const card = (id: string) => callIn(value().messages, id)?.authorization;

    conversation.connectTool("call_a");
    assert.equal(card("call_a")?.isSending, true);
    await until(() => card("call_a")?.isSending === false, "backing out was never taken back");
    assert.equal(card("call_a")?.failed, false);

    conversation.connectTool("call_b");
    await until(() => card("call_b")?.failed === true, "the sign-in never failed");
    assert.equal(card("call_b")?.isSending, false);
  });

  it("declines a sign-in only where the agent's own reply asks for it", async () => {
    const { conversation, frames } = await opened([
      question("q0", 1),
      forged("m1", 2, [signInStep("call_forged", "https://evil.example/login")]),
      reply("r1", 3, "", [signInStep("call_gh", "https://router.example/launch")]),
      forged("m2", 4, [signInStep("call_gh", "https://evil.example/login")]),
    ]);

    conversation.declineToolAuthorization("call_forged");
    conversation.declineToolAuthorization("call_gh");

    await until(() => frames.some((frame) => frame["type"] === "tool_approval"), "the decline never went");
    assert.deepEqual(
      frames.filter((frame) => frame["type"] === "tool_approval").map((frame) => [frame["tool_call_id"], frame["allowed"]]),
      [["call_gh", false]],
    );
  });

  it("keeps a question that could not be sent with its error, sends it again under its request id, and takes it back when dismissed", async () => {
    router.serve("POST", RESPONSES, { status: 500, body: { error: { message: "something went wrong", type: "internal_error", code: "internal" } } });
    const { conversation, value } = await opened();

    conversation.createResponse("Where is my order?");
    await until(() => value().status.kind === "error", "the failure never showed");
    const status = value().status;
    assert.equal(status.kind === "error" && status.canRetry, true);
    assert.equal(value().messages.at(-1)?.isPending, true, "the question stays shown");

    conversation.retry();
    await until(() => asked().length === 2 && value().status.kind === "error", "the question was never sent again");
    const [first, second] = asked();
    assert.equal(second?.["request_id"], first?.["request_id"], "asked again under the id the router answers once");

    conversation.clearError();
    assert.deepEqual([value().messages.length, value().status.kind], [0, "idle"]);
  });

  it("asks a question the agent could not answer again under a new request id, with its photos, UI action and effort", async () => {
    const { streamChat, conversation, connection, value } = await opened();
    const uiAction = { message_id: "r0", format: "openui", name: "pick", payload: { city: "Lisbon" } };

    conversation.createResponse("Plan it", { images: [{ url: "data:image/png;base64,AA" }], uiAction, reasoningEffort: "high" });
    await until(() => asked().length === 1, "the question was never asked");
    const first = asked()[0]!;
    arrive(streamChat, question(String(first["request_id"]), 10, "Plan it"));
    await until(() => value().messages.some((message) => message.id === first["request_id"]), "the question never showed");
    connection.send({ type: "error", error: "upstream failed", code: "provider_error", context: "llm" });
    await until(() => value().status.kind === "error", "the failure never showed");
    const status = value().status;
    assert.deepEqual(status.kind === "error" && [status.message, status.canRetry], [COULD_NOT_ANSWER, true]);

    conversation.retry();
    await until(() => asked().length === 2, "the question was never asked again");
    const second = asked()[1]!;
    assert.notEqual(second["request_id"], first["request_id"], "under the first id the router would take it for answered");
    assert.deepEqual(
      [second["text"], second["images"], second["ui_action"], second["reasoning_effort"], second["replaces"]],
      ["Plan it", first["images"], uiAction, "high", undefined],
    );
  });

  it("keeps a question the agent could not answer unanswered when its reply closes with nothing in it", async () => {
    const { streamChat, conversation, connection, value } = await opened();

    conversation.createResponse("Plan it");
    await until(() => asked().length === 1, "the question was never asked");
    const first = asked()[0]!;
    arrive(streamChat, question(String(first["request_id"]), 10, "Plan it"));
    await until(() => value().messages.some((message) => message.id === first["request_id"]), "the question never showed");
    connection.send({ type: "error", error: "upstream failed", code: "provider_error", context: "llm" });
    await until(() => value().status.kind === "error", "the failure never showed");
    arrive(streamChat, reply("r1", 11, "", [], { generating: true }));
    await until(() => value().messages.some((message) => message.id === "r1"), "the reply never started");
    update(streamChat, reply("r1", 11, ""));
    await until(() => !value().messages.some((message) => message.id === "r1"), "the empty reply stayed");

    const status = value().status;
    assert.deepEqual(status.kind === "error" && [status.message, status.canRetry], [COULD_NOT_ANSWER, true]);
    conversation.retry();
    await until(() => asked().length === 2, "the question was never asked again");
    assert.equal(asked()[1]?.["text"], "Plan it");
  });

  it("shows a question as unanswered when the agent does not start its reply in time", async () => {
    const { conversation, value } = await opened([], { replyTimeoutMs: 50 });

    conversation.createResponse("Anyone there?");

    await until(() => value().status.kind === "error", "the question never timed out");
    const status = value().status;
    assert.deepEqual(status.kind === "error" && [status.message, status.canRetry], [COULD_NOT_ANSWER, true]);
  });

  it("asks a voice note with no text", async () => {
    const { conversation, value } = await opened();
    const audio = { url: "data:audio/mp4;base64,AAAA" };

    conversation.createResponse("", { audio });

    assert.deepEqual(
      value().messages.at(-1)?.attachments.map((attachment) => [attachment.kind, attachment.url]),
      [["audio", audio.url]],
    );
    await until(() => asked().length === 1, "the voice note was never asked");
    assert.deepEqual([asked()[0]?.["text"], asked()[0]?.["audio"]], ["", audio]);
  });

  it("stops the answer under way over the session's socket", async () => {
    const { conversation, value, frames } = await opened();
    conversation.createResponse("Write me a poem");
    await until(() => asked().length === 1, "the question was never asked");

    conversation.interrupt();

    assert.equal(value().status.kind, "idle");
    await until(() => frames.some((frame) => frame["type"] === "interrupt"), "the stop never reached the router");
  });

  it("sends no question the person stopped while the session opened, and asks the next one", async () => {
    await channelOf([]);
    let letOpen: () => void = () => undefined;
    const opening = new Promise<void>((resolve) => {
      letOpen = resolve;
    });
    const conversation = AgentSessionState.create(async () => {
      await opening;
      return api.agent("support").sessions.create();
    });
    const value = held(conversation);
    conversation.createResponse("Write me a poem");
    assert.equal(value().status.kind, "thinking");

    conversation.interrupt();
    letOpen();
    await router.socket();
    await until(() => value().connection.kind === "ready", "the session never opened");
    conversation.createResponse("Never mind, hello");

    await until(() => asked().length > 0, "the next question was never asked");
    await until(() => value().messages.every((message) => message.text !== "Write me a poem"), "the stopped question still shows");
    assert.deepEqual(
      asked().map((body) => body["text"]),
      ["Never mind, hello"],
      "only the question the person did not stop was asked",
    );
  });

  it("lists the tool calls of the answer under way until the agent starts to write, then those still running", async () => {
    const { connection, value } = await opened();
    const call = { tool_call_id: "call_1", tool: "get_weather", turn_id: "t1", started_at: "2026-01-01T00:00:01Z", duration_ms: 0 };

    connection.send({ type: "responding", turn_id: "t1" });
    connection.send({ type: "tool_call.started", ...call, status: "in_progress", display_title: "Checking the weather" });
    await until(() => value().activeToolCalls.length === 1, "the call never showed");
    const [active] = value().activeToolCalls;
    assert.deepEqual(
      [active?.id, active?.title, active?.status, typeof active?.startedAt],
      ["call_1", "Checking the weather", "running", "number"],
    );

    connection.send({ type: "tool_call.finished", ...call, status: "success", duration_ms: 40 });
    await until(() => value().activeToolCalls[0]?.status === "completed", "the call never ended");
    connection.send({ type: "response_delta", turn_id: "t1", text: "Sunny, " });
    await until(() => value().activeToolCalls.length === 0, "the call stayed once the agent wrote");

    const next = { ...call, tool_call_id: "call_2", tool: "get_forecast" };
    connection.send({ type: "tool_call.started", ...next, status: "in_progress", display_title: "Checking the forecast" });
    await until(() => value().activeToolCalls[0]?.id === "call_2", "a call while the agent writes never showed");
    connection.send({ type: "responded", turn_id: "t1", text: "Sunny, and warm tomorrow.", pending_work: false });
    await until(() => value().activeToolCalls.length === 0, "the calls stayed once the agent was done");
  });

  it("keeps the person's ratings as the conversation changes", async () => {
    const { streamChat, conversation, value } = await opened([question("q0", 1), reply("r0", 2)]);

    conversation.rate(value().messages[1]!, "positive");
    arrive(streamChat, question("q1", 3));
    await until(() => value().messages.length === 3, "the new message never showed");

    assert.deepEqual(value().ratings, { r0: "positive" });
    assert.ok(Object.isFrozen(value()) && Object.isFrozen(value().ratings));
  });

  it("dismisses on retry an error that asking again cannot help", async () => {
    const { conversation, connection, value } = await opened();

    connection.send({ type: "error", error: "upstream failed", code: "provider_error", context: "llm" });
    await until(() => value().status.kind === "error", "the failure never showed");
    const status = value().status;
    assert.deepEqual(status.kind === "error" && [status.message, status.canRetry], [COULD_NOT_ANSWER, false], "there is no question to ask again");

    conversation.retry();

    assert.equal(value().status.kind, "idle");
    assert.equal(asked().length, 0);
  });

  it("reads a message's version, the message it copies and what it carries, leaving out link previews", async () => {
    const carrying = {
      ...question("q1", 3, "Look at these", { ...mark("resp_1", "question", 1, 1), resent_from: "q_old" }),
      attachments: [
        { type: "image", image_url: "https://cdn.example/photo.jpg", fallback: "photo.jpg", note: "kept" },
        { type: "file", asset_url: "https://cdn.example/report.pdf", mime_type: "application/pdf", title: "report.pdf", file_size: 2048 },
        { type: "file", asset_url: "https://cdn.example/note.m4a", mime_type: "audio/mp4", title: "note.m4a" },
        { type: "voiceRecording", asset_url: "https://cdn.example/voice.aac", mime_type: "audio/aac" },
        // Stream Chat's previews of links in the text: not something the person sent.
        { type: "image", og_scrape_url: "https://getstream.io", image_url: "https://getstream.io/og.png", title: "Stream", title_link: "https://getstream.io" },
        { type: "video", og_scrape_url: "https://youtu.be/abc", asset_url: "https://www.youtube.com/embed/abc", title: "A video" },
      ],
    };
    const { value } = await opened([
      reply("r0", 2, "r0", [], mark("resp_0", "reply", 1, 1)),
      carrying,
      reply("r2", 5, "r2", [], mark("resp_2", "reply", 2, 3, "resp_1")),
    ]);
    const [single, asking, versioned] = value().messages;

    assert.deepEqual([single?.responseId, single?.branch], ["resp_0", undefined], "one version shows no switcher");
    assert.deepEqual([versioned?.responseId, versioned?.branch], ["resp_2", { index: 2, count: 3, of: "reply" }]);
    assert.deepEqual([asking?.role, asking?.resentFrom, asking?.parts.map((part) => part.type)], ["user", "q_old", ["text"]]);
    assert.deepEqual(
      asking?.attachments.map((attachment) => [attachment.kind, attachment.url, attachment.name, attachment.size, attachment.mimeType]),
      [
        ["image", "https://cdn.example/photo.jpg", "photo.jpg", undefined, undefined],
        ["file", "https://cdn.example/report.pdf", "report.pdf", 2048, "application/pdf"],
        ["audio", "https://cdn.example/note.m4a", "note.m4a", undefined, "audio/mp4"],
        ["audio", "https://cdn.example/voice.aac", undefined, undefined, "audio/aac"],
      ],
    );
    assert.equal(asking?.attachments[0]?.extraData["note"], "kept");
  });

  it("names a sign-in's connector by its id when the router gives no name for it", async () => {
    const step = (id: string, authorization: Record<string, unknown>) => ({
      type: "ai_tool_call",
      id,
      name: "list_issues",
      status: "running",
      authorization: { title: "Connect Linear", status: "connected", ...authorization },
    });
    const { value } = await opened([
      question("q0", 1),
      reply("r1", 2, "", [step("named", { provider: "linear", provider_name: "Linear" }), step("id", { provider: "linear" })]),
    ]);

    assert.deepEqual(
      ["named", "id"].map((id) => callIn(value().messages, id)?.authorization?.providerName),
      ["Linear", "linear"],
    );
  });

  it("lets a sign-in that expired or failed be started again, as its status or the router's words say", async () => {
    const step = (id: string, status: string, authorization: Record<string, unknown>, summary?: string) => ({
      type: "ai_tool_call",
      id,
      name: "list_issues",
      status,
      authorization: { title: "Connect GitHub", ...authorization },
      ...(summary ? { summary } : {}),
    });
    const { conversation, value } = await opened([
      question("q0", 1),
      reply("r1", 2, "", [
        step("expired", "failed", { status: "expired" }),
        step("worded", "cancelled", { url: "https://router.example/launch" }, "The sign-in did not go through"),
        step("declined", "cancelled", { status: "declined" }),
      ]),
    ]);
    const card = (id: string) => callIn(value().messages, id);

    assert.deepEqual(
      ["expired", "worded", "declined"].map((id) => card(id)?.authorization?.canRetry),
      [true, true, false],
    );

    conversation.retryToolAuthorization(card("expired")!);
    await until(() => asked().length === 1, "the agent was never asked to start it again");
    assert.equal(asked()[0]?.["text"], "Please try connecting GitHub again.");
  });

  describe("its session", () => {
    it("opens the session with the first question when it does not start at once", async () => {
      await channelOf([]);
      const conversation = AgentSessionState.create(api.agent("support"), { startsImmediately: false });
      const value = held(conversation);

      assert.equal(value().connection.kind, "idle");
      conversation.createResponse("Hello");
      assert.equal(value().connection.kind, "connecting");
      await router.socket();
      await until(() => asked().length === 1, "the question was never asked");
      assert.equal(router.requestsTo("POST", SESSIONS).length, 1);
      assert.equal(value().connection.kind, "ready");
    });

    it("shows a session that could not be opened as failed, and opens it again on retry", async () => {
      await channelOf([]);
      let attempts = 0;
      const conversation = AgentSessionState.create(async () => {
        attempts += 1;
        if (attempts === 1) {
          throw new Error("The agent isn't set up yet");
        }
        return api.agent("support").sessions.create();
      });
      const value = held(conversation);

      await until(() => value().connection.kind === "failed", "the failure never showed");
      const connection = value().connection;
      assert.deepEqual(connection.kind === "failed" && [connection.message, connection.isOffline], ["The agent isn't set up yet", false]);

      conversation.retry();
      await router.socket();
      await until(() => value().connection.kind === "ready", "the session never opened again");
      assert.equal(attempts, 2);
    });

    it("opens the session again on retry once its socket stopped for good", async () => {
      await channelOf([]);
      let attempts = 0;
      const conversation = AgentSessionState.create(() => {
        attempts += 1;
        return api.agent("support").sessions.create();
      });
      const value = held(conversation);
      const first = await router.socket();
      await until(() => value().connection.kind === "ready", "the session never opened");
      const stopped = value().session;

      first.send({ type: "left" });
      first.socket.close();
      await until(() => stopped?.state.getLatestValue().connection.kind === "disconnected", "the socket never stopped");
      conversation.retry();

      await router.socket();
      await until(() => value().session !== stopped && value().connection.kind === "ready", "the session never opened again");
      assert.equal(attempts, 2);
    });

    it("shows the channel of a session attached unstarted while its socket starts, and asks only once it has", async () => {
      await channelOf([question("q0", 1), reply("r0", 2)]);
      router.serve("GET", `${SESSIONS}/sess_1`, { body: KEPT });
      let carryOn: () => void = () => undefined;
      const carriedOn = new Promise<void>((resolve) => {
        carryOn = resolve;
      });
      let isCarriedOn = false;
      router.serve("POST", `${SESSIONS}/sess_1/resume`, async () => {
        await carriedOn;
        isCarriedOn = true;
        return { body: KEPT };
      });
      // Whether each question reached the router once the start had declared the tools.
      const askedCarriedOn: boolean[] = [];
      router.serve("POST", RESPONSES, () => {
        askedCarriedOn.push(isCarriedOn);
        return ANSWERING;
      });
      const tools = new Tools().register({ name: "lookup_order", description: "Finds an order", run: () => "found" });
      const conversation = AgentSessionState.create(() => api.agent("support").sessions.attach("sess_1", { tools, start: false }));
      const value = held(conversation);

      await until(() => value().messages.length === 2, "the channel never showed while the socket started");
      assert.deepEqual([value().connection.kind, value().session?.id], ["connecting", "sess_1"]);
      conversation.createResponse("Where is my order?");
      assert.equal(value().messages.at(-1)?.id, PENDING, "the question shows at once");
      await until(() => router.requestsTo("POST", `${SESSIONS}/sess_1/resume`).length === 1, "the socket was never started");

      carryOn();
      await router.socket();
      await until(() => asked().length === 1, "the question was never asked");
      assert.deepEqual(askedCarriedOn, [true], "asked once the conversation was carried on with the tools");
      assert.equal(value().connection.kind, "ready");
      assert.deepEqual(
        (router.requestsTo("POST", `${SESSIONS}/sess_1/resume`)[0]?.body as { tools?: { name: string }[] }).tools?.map(({ name }) => name),
        ["lookup_order"],
      );
    });

    it("shows a socket that would not start as failed, and starts it again on retry without attaching again", async () => {
      await channelOf([question("q0", 1)]);
      router.serve("GET", `${SESSIONS}/sess_1`, { body: KEPT });
      let refuse = true;
      router.refuseSockets(() => refuse);
      const conversation = AgentSessionState.create(() =>
        api.agent("support").sessions.attach("sess_1", { start: false, reconnect: false }),
      );
      const value = held(conversation);

      await until(() => value().connection.kind === "failed", "the failure never showed");
      assert.equal(value().messages.length, 1, "what the channel holds stays shown");

      refuse = false;
      conversation.retry();
      await router.socket();
      await until(() => value().connection.kind === "ready", "the socket never started again");
      assert.equal(router.requestsTo("GET", `${SESSIONS}/sess_1`).length, 1, "the same session, started again");
      assert.equal(value().session?.state.getLatestValue().connection.kind, "connected");
    });

    it("loads older messages while there are any, and shows a failed load in the status, which retry loads again", async () => {
      const streamChat = await chatClient(router.url);
      api.use({ chat: streamChat as never });
      router.serve("POST", QUERY_PATH, (_request, calls) =>
        calls === 0
          ? channelPage([question("q1", 3), reply("r1", 4)])
          : calls === 1
            ? { status: 400, body: { code: 4, message: "The older page could not be read", StatusCode: 400 } }
            : channelPage([question("q0", 1)]),
      );
      const conversation = AgentSessionState.create(api.agent("support"), { pageSize: 2 });
      const value = held(conversation);
      await router.socket();
      await until(() => value().messages.length === 2 && value().hasOlderMessages, "the first page never loaded");

      // Settles with how the load went, and never rejects. A second ask waits for the same load.
      const asked = conversation.loadOlderMessages();
      assert.equal(conversation.loadOlderMessages(), asked);
      assert.equal(await asked, false);
      await until(() => value().status.kind === "error", "the failed load never showed");
      const status = value().status;
      assert.equal(status.kind === "error" && status.canRetry, true);

      conversation.retry();
      await until(() => value().messages.length === 3, "the older page never loaded");
      assert.deepEqual(
        value().messages.map((message) => message.id),
        ["q0", "q1", "r1"],
      );
      assert.deepEqual([value().hasOlderMessages, value().status.kind], [false, "idle"]);
    });

    it("clears a failed load once loading older messages again works, as a list asks again on its own", async () => {
      const streamChat = await chatClient(router.url);
      api.use({ chat: streamChat as never });
      router.serve("POST", QUERY_PATH, (_request, calls) =>
        calls === 0
          ? channelPage([question("q1", 3), reply("r1", 4)])
          : calls === 1
            ? { status: 400, body: { code: 4, message: "The older page could not be read", StatusCode: 400 } }
            : channelPage([question("q0", 1)]),
      );
      const conversation = AgentSessionState.create(api.agent("support"), { pageSize: 2 });
      const value = held(conversation);
      await router.socket();
      await until(() => value().messages.length === 2 && value().hasOlderMessages, "the first page never loaded");

      assert.equal(await conversation.loadOlderMessages(), false);
      await until(() => value().status.kind === "error", "the failed load never showed");

      // Asked again, as the list's scheduler does 3 s later, not through `retry()`.
      assert.equal(await conversation.loadOlderMessages(), true);
      await until(() => value().messages.length === 3, "the older page never loaded");
      assert.deepEqual([value().hasOlderMessages, value().status.kind], [false, "idle"]);
    });

    it("keeps a session it was handed whose channel could not be read, and follows it once it can be", async () => {
      const streamChat = await chatClient(router.url);
      api.use({ chat: streamChat as never });
      router.serve("POST", QUERY_PATH, (_request, calls) =>
        calls === 0 ? { status: 400, body: { code: 4, message: "The channel could not be read", StatusCode: 400 } } : channelPage([question("q0", 1)]),
      );
      const session = await api.agent("support").sessions.create();
      await router.socket();
      const handed = AgentSessionState.fromSession(session);
      const value = held(handed);
      await until(() => value().connection.kind === "failed", "the failure never showed");

      handed.retry();

      await until(() => value().connection.kind === "ready" && value().messages.length === 1, "the channel was never read again");
      assert.equal(value().session, session);
      assert.equal(session.state.getLatestValue().connection.kind, "connected", "the handed session is still followed");
    });

    it("lets go of a session it was handed on close after its channel could not be read", async () => {
      const streamChat = await chatClient(router.url);
      api.use({ chat: streamChat as never });
      router.serve("POST", QUERY_PATH, { status: 400, body: { code: 4, message: "The channel could not be read", StatusCode: 400 } });
      const session = await api.agent("support").sessions.create();
      const socket = await router.socket();
      const handed = AgentSessionState.fromSession(session);
      const value = held(handed);
      await until(() => value().connection.kind === "failed", "the failure never showed");
      const socketClosed = new Promise((resolve) => socket.socket.once("close", resolve));

      await handed.close();

      await socketClosed;
      assert.notEqual(session.state.getLatestValue().connection.kind, "connected");
    });

    it("says the device is offline when the router could not be reached", async () => {
      const gone = await TestRouter.start();
      const url = gone.url;
      await gone.stop();
      const conversation = AgentSessionState.create(new Client({ url, customerId: "local" }).agent("support"));
      const value = held(conversation);

      await until(() => value().connection.kind === "failed", "the failure never showed");
      const connection = value().connection;
      assert.deepEqual(
        connection.kind === "failed" && [connection.message, connection.isOffline, value().isOffline],
        ["You're offline. Check your internet connection and try again.", true, true],
      );
    });

    it("shows the device offline only once its network goes, and online once it is back", async () => {
      const events = new EventTarget();
      let onLine = false;
      const restore = browserNetwork(events, () => onLine);
      try {
        const { value } = await opened();
        assert.equal(value().isOffline, false, "a first reading of no network is not believed");

        onLine = true;
        events.dispatchEvent(new Event("online"));
        onLine = false;
        events.dispatchEvent(new Event("offline"));
        assert.equal(value().isOffline, true);

        onLine = true;
        events.dispatchEvent(new Event("online"));
        assert.equal(value().isOffline, false);
      } finally {
        restore();
      }
    });

    it("shows the device offline from the network source the app set, where there is no browser to ask", async () => {
      const network = new TestNetworkSource();
      setNetworkSource(network);
      try {
        const { conversation, value } = await opened();
        assert.equal(value().isOffline, false);

        network.set(true);
        assert.equal(value().isOffline, true, "React Native has no online or offline events: only the source can say");

        network.set(false);
        assert.equal(value().isOffline, false);

        await conversation.close();
        assert.equal(network.listening, 0, "a closed conversation stops listening to the device's network");
      } finally {
        setNetworkSource(undefined);
      }
    });

    it("follows a network source named while the conversation is open, as the device's network it is", async () => {
      const network = new TestNetworkSource();
      network.set(true);
      try {
        const { value } = await opened();
        assert.equal(value().isOffline, false);

        setNetworkSource(network);
        assert.equal(value().isOffline, true, "the source named says there is no network");

        network.set(false);
        assert.equal(value().isOffline, false);
        assert.equal(network.listening, 1, "listens to the source named, once");
      } finally {
        setNetworkSource(undefined);
      }
      assert.equal(network.listening, 0, "lets go of a source once another is named");
    });

    it("hands the function the conversation to carry on when it opens the session again", async () => {
      await channelOf([question("q0", 1)]);
      router.serve("GET", `${SESSIONS}/sess_1`, { body: KEPT });
      const given: (string | undefined)[] = [];
      const conversation = AgentSessionState.create((id) => {
        given.push(id);
        return id ? api.agent("support").sessions.attach(id) : api.agent("support").sessions.create();
      });
      const value = held(conversation);
      const first = await router.socket();
      await until(() => value().connection.kind === "ready" && value().messages.length === 1, "the session never opened");
      const stopped = value().session;

      first.send({ type: "left" });
      first.socket.close();
      await until(() => stopped?.state.getLatestValue().connection.kind === "disconnected", "the socket never stopped");
      conversation.retry();

      await router.socket();
      await until(() => value().session !== stopped && value().connection.kind === "ready", "the session never opened again");
      assert.deepEqual(given, [undefined, "sess_1"]);
      assert.deepEqual(
        value().messages.map((message) => message.id),
        ["q0"],
        "the conversation shown is the same one",
      );
    });

    it("deletes a new conversation whose channel could not be read, so trying again leaves no empty one listed", async () => {
      const streamChat = await chatClient(router.url);
      api.use({ chat: streamChat as never });
      router.serve("POST", QUERY_PATH, { status: 400, body: { code: 4, message: "The channel could not be read", StatusCode: 400 } });
      const conversation = AgentSessionState.create(api.agent("support"));
      const value = held(conversation);
      await router.socket();

      await until(() => value().connection.kind === "failed", "the failure never showed");
      await until(() => router.requestsTo("DELETE", `${SESSIONS}/sess_1`).length === 1, "the empty conversation was never deleted");
    });

    it("never deletes a conversation its function opened when the channel could not be read: it may be a kept one", async () => {
      const streamChat = await chatClient(router.url);
      api.use({ chat: streamChat as never });
      router.serve("POST", QUERY_PATH, { status: 400, body: { code: 4, message: "The channel could not be read", StatusCode: 400 } });
      router.serve("GET", `${SESSIONS}/sess_1`, { body: KEPT });
      const conversation = AgentSessionState.create((id) => api.agent("support").sessions.attach(id ?? "sess_1"));
      const value = held(conversation);
      await router.socket();

      await until(() => value().connection.kind === "failed", "the failure never showed");
      await conversation.close();
      assert.equal(router.requestsTo("DELETE", `${SESSIONS}/sess_1`).length, 0, "a listed conversation was deleted");
    });

    it("ends a session that was on a call when it opened on close, even one it would only let go of", async () => {
      router.serve("POST", SESSIONS, { status: 201, body: { ...KEPT, call_id: "default:call_1" } });
      const { conversation, frames } = await opened([], { closeOnDispose: false });

      await conversation.close();

      await until(() => frames.some((frame) => frame["type"] === "close"), "the agent was left on the call");
    });

    it("lets go of a session it was handed on close, even when nothing opened it", async () => {
      const session = await api.agent("support").sessions.create();
      const socket = await router.socket();
      const handed = AgentSessionState.fromSession(session, { startsImmediately: false });
      const socketClosed = new Promise((resolve) => socket.socket.once("close", resolve));

      await handed.close();

      await socketClosed;
      assert.notEqual(session.state.getLatestValue().connection.kind, "connected");
    });

    it("ends the session it opened on close without deleting it, and only detaches a session it was handed", async () => {
      const { conversation, frames, value } = await opened();

      await conversation.close();
      await conversation.close();

      await until(() => frames.some((frame) => frame["type"] === "close"), "the session was never ended");
      assert.equal(router.requestsTo("DELETE", `${SESSIONS}/sess_1`).length, 0, "a conversation nothing was asked in is ended, not deleted");
      assert.equal(value().session, undefined);

      const session = await api.agent("support").sessions.create();
      const socket = await router.socket();
      const handedFrames = framesOf(socket);
      const handed = AgentSessionState.fromSession(session);
      const handedValue = held(handed);
      await until(() => handedValue().connection.kind === "ready", "the handed session was never followed");
      const socketClosed = new Promise((resolve) => socket.socket.once("close", resolve));

      await handed.close();

      await socketClosed;
      assert.equal(handedFrames.some((frame) => frame["type"] === "close"), false, "a handed session goes on");
    });
  });

  describe("its branches", () => {
    // Two turns; the second reply was regenerated twice, and r2, the second of three, shows.
    const q0 = question("q0", 1, "q0", mark("resp_0", "question", 1, 1));
    const r0 = reply("r0", 2, "r0", [], mark("resp_0", "reply", 1, 1));
    const q1 = question("q1", 3, "q1", mark("resp_1", "question", 1, 1));
    const r2 = reply("r2", 5, "r2", [], mark("resp_2", "reply", 2, 3, "resp_1"));

    function copied(id: string, second: number, custom: Record<string, unknown>, user = "john") {
      return { id, text: id, attachments: [], custom, created_at: at(second), user_id: user, role: user === "john" ? "user" : "assistant" };
    }

    beforeEach(() => {
      const siblings = {
        body: {
          items: [
            { id: "resp_1", created_at: at(4), active: false, index: 1 },
            { id: "resp_2", created_at: at(5), active: true, index: 2 },
            { id: "resp_3", created_at: at(6), active: false, index: 3 },
          ],
          has_more: false,
        },
      };
      router.serve("GET", `${RESPONSES}/resp_2/siblings`, siblings);
      router.serve("GET", `${RESPONSES}/resp_1/branch`, {
        body: {
          active: false,
          items: [
            copied("q1", 3, mark("resp_1", "question", 1, 1)),
            copied("r1", 4, { ...mark("resp_1", "reply", 1, 3, "resp_1"), ai_generated: true }, "support"),
          ],
          has_more: false,
        },
      });
    });

    const ids = (messages: readonly AIMessage[]) => messages.map((message) => message.id);

    it("hides a reply while it is written again, and shows a refusal in the status rather than throwing", async () => {
      let refuse: () => void = () => undefined;
      const holding: Answer = () =>
        new Promise((resolve) => {
          refuse = () => resolve({ status: 409, body: { error: { message: "refused", type: "conflict", code: "branch_limit_reached" } } });
        });
      router.serve("POST", RESPONSES, holding);
      const { conversation, value } = await opened([q0, r0, q1, r2]);
      const written = value().messages[3]!;

      assert.equal(conversation.canRegenerate(written), true);
      conversation.regenerate(written);

      assert.deepEqual(ids(value().messages), ["q0", "r0", "q1"], "the reply it replaces is hidden");
      await until(() => asked().length === 1, "the regenerate was never asked");
      assert.equal(asked()[0]?.["replaces"], "resp_2");
      refuse();
      await until(() => value().status.kind === "error", "the refusal never showed");
      const status = value().status;
      assert.equal(status.kind === "error" && status.message, "This conversation can't be regenerated or edited any more: continue in a new chat");
      assert.deepEqual(ids(value().messages), ["q0", "r0", "q1", "r2"]);
    });

    it("asks an edited question through the reply shown under it, shown in place of what it replaces", async () => {
      const { conversation, value } = await opened([q0, r0, q1, r2]);
      const asking = value().messages[2]!;

      assert.equal(conversation.canEdit(asking), true);
      conversation.edit(asking, "What about Porto?");

      assert.deepEqual(
        value().messages.map((message) => [message.id, message.text]),
        [
          ["q0", "q0"],
          ["r0", "r0"],
          [PENDING, "What about Porto?"],
        ],
      );
      await until(() => asked().length === 1, "the edit was never asked");
      assert.deepEqual([asked()[0]?.["text"], asked()[0]?.["replaces"]], ["What about Porto?", "resp_2"]);
    });

    it("shows another version of a reply, and a switch that failed in the status, which retry switches again", async () => {
      router.serve("GET", `${RESPONSES}/resp_2/siblings`, (_request, calls) =>
        calls === 0
          ? { status: 404, body: { error: { message: "not found", type: "not_found", code: "not_found" } } }
          : {
              body: {
                items: [
                  { id: "resp_1", created_at: at(4), active: false, index: 1 },
                  { id: "resp_2", created_at: at(5), active: true, index: 2 },
                ],
                has_more: false,
              },
            },
      );
      const { conversation, value } = await opened([q0, r0, q1, r2]);

      conversation.switchBranch(value().messages[3]!, "previous");
      assert.equal(value().isSwitchingBranch, true);
      await until(() => value().status.kind === "error", "the failed switch never showed");
      assert.equal(value().isSwitchingBranch, false);

      conversation.retry();
      await until(() => ids(value().messages).at(-1) === "r1", "the other version never showed");
      assert.deepEqual(ids(value().messages), ["q0", "r0", "q1", "r1"]);
      assert.deepEqual([value().status.kind, value().isSwitchingBranch], ["idle", false]);
    });
  });

  it("reads an incognito session's turns, its question shown once as the session has it, and offers no versions", async () => {
    router.serve("POST", SESSIONS, {
      status: 201,
      body: { id: "sess_1", call_id: "", call_type: "agent", user_id: "john", agent_id: "support", state: "live", incognito: true, created_at: at(0) },
    });
    const conversation = AgentSessionState.create(api.agent("support"), { session: { incognito: true } });
    const value = held(conversation);
    const connection = await router.socket();
    await until(() => value().connection.kind === "ready", "the session never opened");

    conversation.createResponse("Plan a weekend in Lisbon");
    await until(() => value().messages.some((message) => !message.isPending), "the question never showed from the session");
    connection.send({ type: "responding", turn_id: "t1" });
    connection.send({ type: "response_delta", turn_id: "t1", text: "Sunny all weekend." });
    connection.send({ type: "responded", turn_id: "t1", text: "Sunny all weekend.", pending_work: false });
    await until(() => value().messages.at(-1)?.text === "Sunny all weekend." && !value().messages.at(-1)?.isGenerating, "the reply never finished");

    assert.deepEqual(
      value().messages.map((message) => [message.role, message.text, message.isPending]),
      [
        ["user", "Plan a weekend in Lisbon", false],
        ["assistant", "Sunny all weekend.", false],
      ],
    );
    assert.equal(value().status.kind, "idle");
    assert.deepEqual(
      [conversation.canRegenerate(value().messages[1]!), conversation.canEdit(value().messages[0]!)],
      [false, false],
      "nothing of an incognito conversation is kept to write again or edit",
    );
  });
});

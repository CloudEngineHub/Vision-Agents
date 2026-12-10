import assert from "node:assert/strict";
import { afterEach, beforeEach, describe, it } from "node:test";
import { createElement } from "react";
import { AgentChat } from "../src/chat.js";
import {
  Client,
  ConfigurationError,
  Dispatch,
  Session,
  SocketClosedError,
  SocketSilentError,
  Tools,
  type ConnectionState,
  type ReconnectOptions,
  type SessionOptions,
  isLive,
  setNetworkSource,
} from "../src/index.js";
import {
  HEALTHCHECK_INTERVAL_MS,
  RECONNECT_DEFAULTS,
  reconnectOptionsOf,
  Watchdog,
  type Network,
} from "../src/reconnect.js";
import { useAgentChatSessionState, useStateStore } from "../src/react.js";
import { TestNetworkSource } from "./device.js";
import { captureLogs, messages, quiet } from "./logs.js";
import { mounted } from "./mounted.js";
import { TestRouter, type Connection } from "./router.js";
import { until } from "./stream-chat.js";

/** Fast enough for a test, slow enough that a wait is still a wait. */
const QUICK: ReconnectOptions = { baseDelayMs: 10, maxDelayMs: 40, windowMs: 2_000, steadyMs: 60_000 };

const LIVE = {
  id: "sess_1",
  call_id: "",
  call_type: "agent",
  user_id: "john",
  agent_id: "john",
  state: "live",
  created_at: "2026-01-01T00:00:00Z",
};

/** A device's network a test says the state of. */
class TestNetwork implements Network {
  down = false;
  private readonly wakes = new Set<() => void>();

  offline(): boolean {
    return this.down;
  }

  watch(wake: () => void): () => void {
    this.wakes.add(wake);
    return () => this.wakes.delete(wake);
  }

  /** The device is back online, as a browser's `online` event says. */
  online(): void {
    this.down = false;
    for (const wake of [...this.wakes]) wake();
  }
}

/** A WebSocket dialled into a network that answers nothing: no open, no error, no close. */
function hanging(): unknown {
  return {
    binaryType: "arraybuffer",
    readyState: 0,
    addEventListener() {},
    removeEventListener() {},
    send() {},
    close() {},
  };
}

/** A WebSocket the router refuses at once, which a browser reports as an error and a close. */
function refused(): unknown {
  const listeners = new Map<string, (event: Event) => void>();
  queueMicrotask(() => listeners.get("close")?.(Object.assign(new Event("close"), { code: 1006 })));
  return {
    binaryType: "arraybuffer",
    readyState: 3,
    addEventListener(type: string, listener: (event: Event) => void) {
      listeners.set(type, listener);
    },
    removeEventListener(type: string) {
      listeners.delete(type);
    },
    send() {},
    close() {},
  };
}

/** Every state a worker's connection moves through from now on. */
function record(dispatch: Dispatch): ConnectionState[] {
  const seen: ConnectionState[] = [];
  dispatch.state.subscribeWithSelector(
    ({ connection }) => ({ connection }),
    ({ connection }, before) => {
      if (before) {
        seen.push(connection);
      }
    },
  );
  return seen;
}

/** Every state a session's connection moves through from now on. */
function connections(session: Session): ConnectionState[] {
  const seen: ConnectionState[] = [];
  session.state.subscribeWithSelector(
    ({ connection }) => ({ connection }),
    ({ connection }, before) => {
      if (before) {
        seen.push(connection);
      }
    },
  );
  return seen;
}

describe("Session reconnecting", () => {
  let router: TestRouter;
  let api: Client;

  beforeEach(async () => {
    router = await TestRouter.start();
    api = new Client({ url: router.url, customerId: "local", maxRetries: 0 });
    router.serve("POST", "/v1/agents/sessions", { status: 201, body: LIVE });
    router.serve("GET", "/v1/agents/sessions/sess_1", { body: LIVE });
    router.serve("POST", "/v1/agents/sessions/sess_1/stop", { status: 204 });
  });

  afterEach(async () => {
    quiet();
    await router.stop();
  });

  async function opened(options: SessionOptions = {}): Promise<[Session, Connection]> {
    const opening = Session.open(api, {}, { reconnect: QUICK, ...options });
    const connection = await router.socket();
    const session = await opening;
    session.healthcheckFloorMs = 10;
    return [session, connection];
  }

  it("stops asking after the last question once its reply is over, and not when the question is written", async () => {
    router.serve("POST", "/v1/agents/sessions/sess_1/responses", { body: { id: "resp_1" } });
    const [session, first] = await opened();
    await session.responses.create("What's on today?");
    const asked = (router.requestsTo("POST", "/v1/agents/sessions/sess_1/responses")[0]?.body as { request_id: string })
      .request_id;

    // The person's message is written complete at once: the question is not over.
    first.send({ type: "conversation_updated", message: { request_id: asked, role: "user", state: "completed" }, cursor: "c1" });
    first.socket.terminate();
    const second = await router.socket();
    assert.equal(second.query.get("request_id"), asked);

    second.send({ type: "conversation_updated", message: { request_id: asked, role: "assistant", state: "completed" }, cursor: "c2" });
    second.send({ type: "heard", text: "marker", cursor: "c3" });
    await until(() => session.state.getLatestValue().turns.length === 1);
    second.socket.terminate();
    const third = await router.socket();
    assert.equal(third.query.get("request_id"), null, "a receipt of a question answered long ago is no use");
    await session.close();
  });

  it("dials a dropped socket again after the last frame it read, and carries on reading", async () => {
    router.serve("POST", "/v1/agents/sessions/sess_1/responses", { body: { id: "resp_1" } });
    const [session, first] = await opened();
    assert.equal(first.query.get("resumable"), "true", "asked for a socket that can be resumed");
    const seen = connections(session);
    const kinds: string[] = [];
    const reading = (async () => {
      for await (const event of session.events()) {
        kinds.push(event.kind);
        if (event.kind === "responded") return;
      }
    })();

    await session.responses.create("What's on today?");
    const asked = (router.requestsTo("POST", "/v1/agents/sessions/sess_1/responses")[0]?.body as { request_id: string })
      .request_id;
    first.send({ type: "resumed", cursor: "c0", complete: true });
    first.send({ type: "responding", turn_id: "t1", cursor: "c1" });
    first.send({ type: "hearing", text: "uh" });
    await until(() => kinds.includes("hearing"));
    first.socket.terminate();

    const second = await router.socket();
    assert.equal(second.query.get("cursor"), "c1", "after the last frame that carried a cursor");
    assert.equal(second.query.get("request_id"), asked, "asks after the last question");
    assert.equal(second.query.get("resumable"), "true");
    second.send({ type: "resumed", cursor: "c1", complete: true });
    second.send({ type: "responded", turn_id: "t1", text: "Lunch at noon.", cursor: "c2" });
    await reading;

    assert.deepEqual(kinds, ["responding", "hearing", "resumed", "responded"], "the first resumed is not an event");
    assert.equal(isLive(session.state.getLatestValue()), true);
    assert.deepEqual(
      seen.map((state) => state.kind),
      ["reconnecting", "connected", "connected"],
    );
    assert.deepEqual(session.state.getLatestValue().connection, { kind: "connected", resumed: { complete: true } });
    await session.close();
  });

  it("keeps the cursor it asked with when a resumed names the newest frame, so a second drop loses nothing", async () => {
    const [session, first] = await opened();
    let heard = 0;
    void (async () => {
      for await (const event of session.events()) if (event.kind === "hearing") heard += 1;
    })();
    // The first socket's resumed says where the stream starts: there is no cursor before it.
    first.send({ type: "resumed", cursor: "c0", complete: true });
    first.send({ type: "hearing", text: "uh" });
    await until(() => heard === 1);
    first.socket.terminate();

    const second = await router.socket();
    assert.equal(second.query.get("cursor"), "c0");
    // Back at c0, with c1 to c5 still to come after it: the drop comes first.
    second.send({ type: "resumed", cursor: "c5", complete: true });
    second.send({ type: "hearing", text: "uh" });
    await until(() => heard === 2);
    second.socket.terminate();

    const third = await router.socket();
    assert.equal(third.query.get("cursor"), "c0", "what was missed is asked for again, not skipped");
    // A router that restarted numbers afresh: the old cursor means nothing to it.
    third.send({ type: "resumed", cursor: "e1", complete: false });
    third.send({ type: "hearing", text: "uh" });
    await until(() => heard === 3);
    third.socket.terminate();

    const fourth = await router.socket();
    assert.equal(fourth.query.get("cursor"), "e1", "the new stream's, once the old cursor is no good");
    await session.close();
  });

  it("dials again after a router restart or a relay ending, and not after a normal close", async () => {
    for (const code of [1012, 1011]) {
      const [session, first] = await opened();
      first.socket.close(code, "going away");
      const again = await router.socketWithin(1_000);
      assert.ok(again, `dialled again after ${code}`);
      await session.close();
    }

    const [ended, socket] = await opened();
    socket.socket.close(1000);
    await ended.wait();
    assert.deepEqual(ended.state.getLatestValue().connection, { kind: "disconnected", reason: "ended" });
    assert.equal(await router.socketWithin(100), undefined, "a conversation the router ended is not dialled");
  });

  it("stops dialling once the router says the conversation is gone, or the caller may not watch it", async () => {
    for (const [status, reason] of [
      [404, "ended"],
      [401, "refused"],
      [422, "refused"],
    ] as const) {
      const [session, first] = await opened({ reconnect: { ...QUICK, windowMs: 60_000 } });
      router.refuseSockets(() => true);
      router.serve("GET", "/v1/agents/sessions/sess_1", {
        status,
        body: { error: { message: "no", type: "not_found", code: "not_found" } },
      });
      first.socket.terminate();
      await session.wait();

      const state = session.state.getLatestValue().connection;
      assert.equal(state.kind === "disconnected" && state.reason, reason);
      assert.equal(isLive(session.state.getLatestValue()), false);
      router.refuseSockets(() => false);
      router.serve("GET", "/v1/agents/sessions/sess_1", { body: LIVE });
    }
  });

  it("dials on after a look-up that timed out, which the next one may get past", async () => {
    const [session, first] = await opened({ reconnect: { ...QUICK, windowMs: 60_000 } });
    router.refuseSockets(() => true);
    router.serve("GET", "/v1/agents/sessions/sess_1", { status: 408, body: { error: { message: "later" } } });
    first.socket.terminate();
    await until(() => router.requestsTo("GET", "/v1/agents/sessions/sess_1").length >= 2, "stopped at a 408");

    assert.equal(session.state.getLatestValue().connection.kind, "reconnecting");
    router.refuseSockets(() => false);
    await until(() => session.state.getLatestValue().connection.kind === "connected", "never came back");
    await session.close();
  });

  it("dials on for a session in a state it has never heard of, rather than take it for ended", async () => {
    const [session, first] = await opened({ reconnect: { ...QUICK, windowMs: 60_000 } });
    router.refuseSockets(() => true);
    router.serve("GET", "/v1/agents/sessions/sess_1", { body: { ...LIVE, state: "paused" } });
    first.socket.terminate();
    await until(() => router.requestsTo("GET", "/v1/agents/sessions/sess_1").length >= 2, "never looked the session up");

    assert.equal(session.state.getLatestValue().connection.kind, "reconnecting");
    router.refuseSockets(() => false);
    await until(() => session.state.getLatestValue().connection.kind === "connected", "never came back");
    await session.close();
  });

  it("gives up once the window is out, saying why", async () => {
    const [session, first] = await opened({ reconnect: { ...QUICK, windowMs: 150 } });
    router.refuseSockets(() => true);
    first.socket.terminate();
    await session.wait();

    const state = session.state.getLatestValue().connection;
    assert.equal(state.kind === "disconnected" && state.reason, "gave_up");
    assert.match((state.kind === "disconnected" && state.cause?.message) || "", /refused the socket/, "the last dial's failure");
    assert.equal(isLive(session.state.getLatestValue()), false);
    assert.equal(session.state.getLatestValue().activity.kind, "idle");
  });

  it("logs a dropped socket, the attempt that dials it again and what the socket that came back missed", async () => {
    const [session, first] = await opened();
    const logged = captureLogs();
    first.socket.terminate();
    const second = await router.socket();
    second.send({ type: "resumed", cursor: "c1", complete: false });
    await until(() => messages(logged).some((line) => line.includes("resumed")), "never said it resumed");

    const lines = logged.map(({ level, message }) => `${level} ${message}`);
    assert.match(lines[0] ?? "", /^info \[agents:session\]\(sess_1\): socket dropped: .+$/);
    assert.match(lines[1] ?? "", /^debug \[agents:session\]\(sess_1\): reconnect attempt 1 in \d+ ms$/);
    assert.equal(lines.at(-1), "info [agents:session](sess_1): resumed, complete=false");
    const host = new URL(router.url).host;
    assert.ok(lines.every((line) => !line.includes(host)), `no line names the router: ${lines.join("\n")}`);
    await session.close();
  });

  it("logs each dial that failed and why it stopped dialling, without the router's address", async () => {
    const [session, first] = await opened({ reconnect: { ...QUICK, windowMs: 150 } });
    const logged = captureLogs();
    router.refuseSockets(() => true);
    first.socket.terminate();
    await session.wait();

    const lines = messages(logged);
    assert.ok(
      lines.includes("[agents:session](sess_1): reconnect attempt 1 failed (SocketClosedError)"),
      `the refused dial, by name alone: ${lines.join("\n")}`,
    );
    const warned = logged.filter(({ level }) => level === "warn");
    assert.deepEqual(messages(warned), [
      "[agents:session](sess_1): stopped reconnecting, no attempt got through within 150 ms (SocketClosedError)",
    ]);
    const host = new URL(router.url).host;
    assert.ok(lines.every((line) => !line.includes(host)), `no line names the router: ${lines.join("\n")}`);
  });

  it("logs that it stopped dialling once the router says the conversation ended", async () => {
    const [session, first] = await opened({ reconnect: { ...QUICK, windowMs: 60_000 } });
    const logged = captureLogs();
    router.refuseSockets(() => true);
    router.serve("GET", "/v1/agents/sessions/sess_1", {
      status: 404,
      body: { error: { message: "no", type: "not_found", code: "not_found" } },
    });
    first.socket.terminate();
    await session.wait();

    const warned = logged.filter(({ level }) => level === "warn");
    assert.deepEqual(messages(warned), ["[agents:session](sess_1): stopped reconnecting, the router says the conversation ended"]);
  });

  it("logs that it lets a socket go when detached, and nothing of a drop", async () => {
    const [session] = await opened();
    const logged = captureLogs();
    await session.detach();

    assert.deepEqual(messages(logged), ["[agents:session](sess_1): letting the socket go, as detached"]);
  });

  it("waits longer each time a link accepts and drops at once, rather than dialling at the first wait", async () => {
    const [session, first] = await opened();
    const seen = connections(session);
    first.socket.terminate();
    for (let drops = 0; drops < 3; drops++) {
      (await router.socket()).socket.terminate();
    }
    await until(() => seen.filter((state) => state.kind === "reconnecting").length >= 4);

    const attempts = seen.flatMap((state) => (state.kind === "reconnecting" ? [state.attempt] : []));
    assert.deepEqual(attempts.slice(0, 4), [1, 2, 3, 4], "a connection that did not last carries the waits on");
    await session.close();
  });

  it("gives up on a link that takes the socket and drops it at once, counting the window from the first drop", async () => {
    const [session, first] = await opened({ reconnect: { ...QUICK, windowMs: 300 } });
    const seen = connections(session);
    let flapping = true;
    void (async () => {
      while (flapping) (await router.socketWithin(50))?.socket.terminate();
    })();
    first.socket.terminate();
    try {
      await until(() => session.state.getLatestValue().connection.kind === "disconnected", "never gave up");
    } finally {
      flapping = false;
      await session.close().catch(() => undefined);
    }

    const state = session.state.getLatestValue().connection;
    assert.equal(state.kind === "disconnected" && state.reason, "gave_up");
    const since = new Set(seen.flatMap((state) => (state.kind === "reconnecting" ? [state.since] : [])));
    assert.ok(seen.filter((state) => state.kind === "connected").length >= 2, "the link did take the socket");
    assert.equal(since.size, 1, "since is the first drop's, not each one's");
  });

  it("starts the waits over once a connection lasted", async () => {
    const [session, first] = await opened({ reconnect: { ...QUICK, steadyMs: 20 } });
    const seen = connections(session);
    first.socket.terminate();
    const second = await router.socket();
    await new Promise((resolve) => setTimeout(resolve, 60));
    second.socket.terminate();
    await router.socket();

    const attempts = seen.flatMap((state) => (state.kind === "reconnecting" ? [state.attempt] : []));
    assert.deepEqual(attempts, [1, 1]);
    await session.close();
  });

  it("stops dialling at once when closed while it waits, and stops the conversation over HTTP", async () => {
    const [session, first] = await opened({ reconnect: { ...QUICK, baseDelayMs: 60_000, maxDelayMs: 60_000 } });
    first.socket.terminate();
    await until(() => session.state.getLatestValue().connection.kind === "reconnecting");

    const started = Date.now();
    await session.close();
    assert.ok(Date.now() - started < 1_000, "close waited out the wait before the next dial");
    assert.deepEqual(session.state.getLatestValue().connection, { kind: "disconnected", reason: "closed" });
    assert.equal(router.requestsTo("POST", "/v1/agents/sessions/sess_1/stop").length, 1);
    assert.equal(await router.socketWithin(100), undefined);
  });

  it("dials at once when asked, rather than waiting out the wait", async () => {
    const [session, first] = await opened({ reconnect: { ...QUICK, baseDelayMs: 60_000, maxDelayMs: 60_000 } });
    first.socket.terminate();
    await until(() => session.state.getLatestValue().connection.kind === "reconnecting");

    session.reconnect();
    assert.ok(await router.socketWithin(1_000), "Retry dials now");
    await session.close();
  });

  it("sends a tool's result on the socket that came back when it finished while the socket was away", async () => {
    let finish: ((value: string) => void) | undefined;
    const tools = new Tools().register({
      name: "slow",
      description: "Takes a while.",
      run: () => new Promise<string>((resolve) => (finish = resolve)),
    });
    const [session, first] = await opened({ tools, reconnect: { ...QUICK, baseDelayMs: 60_000, maxDelayMs: 60_000 } });
    first.send({ type: "tool_call", id: "call_1", name: "slow", arguments: "{}" });
    await until(() => finish !== undefined, "the tool never started");
    first.socket.terminate();
    await until(() => session.state.getLatestValue().connection.kind === "reconnecting");

    finish?.("done");
    await new Promise((resolve) => setTimeout(resolve, 10));
    session.reconnect();
    const second = await router.socket();
    const sent = await second.next();
    assert.equal(sent["type"], "tool_result");
    assert.equal(sent["tool_call_id"], "call_1");
    assert.equal(sent["output"], "done");
    await session.close();
  });

  it("sends an answer again on the next socket until the router says the call settled", async () => {
    const tools = new Tools().register({
      name: "quick",
      description: "Answers at once.",
      run: () => "fine",
    });
    const [session, first] = await opened({ tools });
    first.send({ type: "tool_call", id: "lost", name: "quick", arguments: "{}" });
    first.send({ type: "tool_call", id: "kept", name: "quick", arguments: "{}" });
    const answered = [await first.next(), await first.next()].map((frame) => frame["tool_call_id"]);
    assert.deepEqual(answered.sort(), ["kept", "lost"]);
    // The router took one of them; the other went into a socket that was dropping.
    first.send({ type: "tool_call.finished", tool_call_id: "kept", status: "success" });
    await until(() => session.state.getLatestValue().toolCalls.has("kept"));
    first.socket.terminate();

    const second = await router.socket();
    const resent = await second.next();
    assert.equal(resent["tool_call_id"], "lost");
    assert.equal(resent["output"], "fine");
    // Delivered again on attach, as the router does to a call still waiting: not run again.
    second.send({ type: "tool_call", id: "lost", name: "quick", arguments: "{}" });
    second.send({ type: "say", text: "marker" });
    for await (const event of session.events()) {
      if (event.kind === "say") break;
    }
    await session.close();
    const more = await Promise.race([second.next(), new Promise((resolve) => setTimeout(() => resolve("none"), 50))]);
    assert.notEqual((more as Record<string, unknown>)["tool_call_id"], "lost", "already sent on this socket");
  });

  it("keeps an answer another device's ignored one names, and sends it again once the socket is back", async () => {
    const tools = new Tools().register({ name: "quick", description: "Answers at once.", run: () => "fine" });
    const [session, first] = await opened({ tools });
    first.send({ type: "tool_call", id: "call_1", name: "quick", arguments: "{}" });
    assert.equal((await first.next())["tool_call_id"], "call_1");
    // Every watcher is sent this for any watcher's late answer: it says nothing of this one's.
    first.send({ type: "tool_result_ignored", tool_call_id: "call_1", reason: "answered already" });
    first.send({ type: "tool_approval_ignored", tool_call_id: "call_1", reason: "answered already" });
    first.send({ type: "say", text: "marker" });
    for await (const event of session.events()) {
      if (event.kind === "say") break;
    }
    first.socket.terminate();

    const second = await router.socket();
    const resent = await second.next();
    assert.equal(resent["tool_call_id"], "call_1", "the answer the dying socket may have lost goes again");
    assert.equal(resent["output"], "fine");
    await session.close();
  });

  it("leaves a call the router ended on its way down ended, rather than reopen it in writing without the agent", async () => {
    const onCall = { ...LIVE, call_id: "demo" };
    router.serve("POST", "/v1/agents/sessions", { status: 201, body: onCall });
    router.serve("GET", "/v1/agents/sessions/sess_1", { body: onCall });

    const [restarted, first] = await opened();
    first.socket.close(1012, "router restarting");
    await restarted.wait();
    assert.deepEqual(
      [restarted.state.getLatestValue().connection.kind, (restarted.state.getLatestValue().connection as { reason?: string }).reason],
      ["disconnected", "ended"],
    );
    assert.equal(await router.socketWithin(100), undefined, "a restart took the agent off the call: not dialled");

    // Dropped by the network while the router went down: looked up first, and not dialled.
    const [dropped, second] = await opened();
    router.serve("GET", "/v1/agents/sessions/sess_1", { body: { ...onCall, state: "ended" } });
    second.socket.terminate();
    await dropped.wait();
    assert.equal((dropped.state.getLatestValue().connection as { reason?: string }).reason, "ended");
    assert.equal(await router.socketWithin(100), undefined, "dialling would have reopened it without the call");
  });

  it("says a call the router ended was ended, not lost: no socket failure is kept with it", async () => {
    const onCall = { ...LIVE, call_id: "demo" };
    router.serve("POST", "/v1/agents/sessions", { status: 201, body: onCall });

    // Taken off the call by a restart.
    const [restarted, first] = await opened();
    first.socket.close(1012, "router restarting");
    await restarted.wait();
    assert.deepEqual(restarted.state.getLatestValue().connection, { kind: "disconnected", reason: "ended" });

    // Looked up after a drop, and found over: answered with the session, or with a 404.
    for (const answer of [{ body: { ...onCall, state: "ended" } }, { status: 404, body: { error: { message: "gone" } } }]) {
      router.serve("GET", "/v1/agents/sessions/sess_1", answer);
      const [dropped, second] = await opened();
      second.socket.terminate();
      await dropped.wait();
      assert.deepEqual(dropped.state.getLatestValue().connection, { kind: "disconnected", reason: "ended" });
    }
  });

  it("carries on in writing after a restart when the chat was moved onto a call after it opened", async () => {
    const [session, first] = await opened();
    first.send({ type: "joined", on_call: true });
    await until(() => session.state.getLatestValue().isOnCall, "never heard the agent was on the call");

    first.socket.close(1012, "router restarting");

    assert.ok(await router.socketWithin(1_000), "a chat moved onto a call is resumed in writing, as on Swift and Kotlin");
    await session.close();
  });

  it("carries on in writing after a restart once the call it opened on has stopped", async () => {
    const onCall = { ...LIVE, call_id: "demo" };
    router.serve("POST", "/v1/agents/sessions", { status: 201, body: onCall });
    const [session, first] = await opened();
    first.send({ type: "joined", on_call: false });
    await until(() => !session.state.getLatestValue().isOnCall, "never heard voice was stopped");

    first.socket.close(1012, "router restarting");

    assert.ok(await router.socketWithin(1_000), "a conversation in writing again is resumed, not ended");
    await session.close();
  });

  it("still knows it started a call when the router's older word that the agent left comes after", async () => {
    router.serve("POST", "/v1/agents/sessions/sess_1/voice", { body: { ...LIVE, call_id: "demo" } });
    const [session, first] = await opened();

    await session.voice.start();
    // Sent before the router put the agent on for this start, and read only after its answer.
    first.send({ type: "joined", on_call: false });
    await until(() => !session.state.getLatestValue().isOnCall, "never read the older word");
    first.send({ type: "joined", on_call: true });
    await until(() => session.state.getLatestValue().isOnCall, "never heard the agent joined");

    assert.equal(session.voice.startedHere, true, "this page started the call and is the one to end it");
    await session.detach();
  });

  it("forgets it put the agent on the call once another device took it off", async () => {
    const onCall = { ...LIVE, call_id: "demo" };
    router.serve("POST", "/v1/agents/sessions", { status: 201, body: onCall });
    const [session, first] = await opened();
    assert.equal(session.voice.startedHere, true);

    // Stopped on the phone, then started there again: the phone's call now, not this page's.
    first.send({ type: "joined", on_call: false });
    await until(() => !session.state.getLatestValue().isOnCall, "never heard voice was stopped");
    first.send({ type: "joined", on_call: true });
    await until(() => session.state.getLatestValue().isOnCall, "never heard voice was started again");

    assert.equal(session.voice.startedHere, false);
    await session.detach();
  });

  it("dials a call again once the router says it is still live", async () => {
    const onCall = { ...LIVE, call_id: "demo" };
    router.serve("POST", "/v1/agents/sessions", { status: 201, body: onCall });
    router.serve("GET", "/v1/agents/sessions/sess_1", { body: onCall });
    const [session, first] = await opened();
    first.socket.terminate();
    assert.ok(await router.socketWithin(1_000), "a network blip on a live call comes back");
    assert.ok(router.requestsTo("GET", "/v1/agents/sessions/sess_1").length >= 1, "looked up before dialling");
    await session.close();
  });

  it("throws at once, as it always did, for a session that is not watched or has ended", async () => {
    const unwatched = await Session.open(api, {}, { watch: false });
    assert.throws(() => unwatched.say("anything"), /not being watched/);
    assert.throws(() => unwatched.interrupt(), /not being watched/);
    await unwatched.close();

    const [ended, socket] = await opened({ reconnect: false });
    socket.socket.close(1000);
    await ended.wait();
    assert.throws(() => ended.say("anything"), SocketClosedError);
    assert.throws(() => ended.interrupt(), SocketClosedError);
  });

  it("refuses say from a page before sending anything, since the router lets only a backend put words in the agent's mouth", async () => {
    const page = new Client({ url: router.url, customerId: "local", maxRetries: 0 });
    await page.setUser({ id: "ada" }, "token-for-ada");
    const session = await Session.open(page, {}, { watch: false });

    assert.throws(() => session.say("anything"), ConfigurationError);
    assert.throws(() => session.say("anything", { interrupt: true }), /server side only/);
    assert.equal(router.requestsTo("POST", "/v1/agents/sessions/sess_1/say").length, 0);
    assert.equal(router.requestsTo("POST", "/v1/agents/sessions/sess_1/interrupt").length, 0);
    await session.close();
  });

  it("refuses reconnect options that would dial with no wait or never give up, before dialling", async () => {
    for (const reconnect of [{ baseDelayMs: 0 }, { windowMs: Number.NaN }, { maxDelayMs: -1 }, { baseDelayMs: 50, maxDelayMs: 10 }]) {
      await assert.rejects(() => Session.open(api, {}, { reconnect }), ConfigurationError);
    }
    assert.equal(await router.socketWithin(50), undefined, "no socket was opened for options that cannot work");
  });

  it("takes an option given as undefined to be the default", () => {
    assert.deepEqual(reconnectOptionsOf({ windowMs: undefined as unknown as number }), RECONNECT_DEFAULTS);
    assert.equal(reconnectOptionsOf(false), undefined);
  });

  it("interrupts and speaks over HTTP while the socket is away", async () => {
    router.serve("POST", "/v1/agents/sessions/sess_1/interrupt", { status: 204 });
    router.serve("POST", "/v1/agents/sessions/sess_1/say", { body: LIVE });
    router.serve("POST", "/v1/agents/sessions/sess_1/commands/req_1/interrupt", { body: {} });
    const [session, first] = await opened({ reconnect: { ...QUICK, baseDelayMs: 60_000, maxDelayMs: 60_000 } });
    first.socket.terminate();
    await until(() => session.state.getLatestValue().connection.kind === "reconnecting");

    await session.interrupt();
    await session.interrupt({ requestId: "req_1" });
    await session.say("One moment.", { interrupt: true });

    assert.equal(router.requestsTo("POST", "/v1/agents/sessions/sess_1/interrupt").length, 2);
    assert.equal(router.requestsTo("POST", "/v1/agents/sessions/sess_1/commands/req_1/interrupt").length, 1);
    assert.deepEqual(router.requestsTo("POST", "/v1/agents/sessions/sess_1/say")[0]?.body, { text: "One moment." });
    await session.close();
  });

  it("forgets what moved the stores when it came back without all it missed, and asks again what still waits", async () => {
    const tools = new Tools().register({
      name: "refund",
      description: "Refunds an order.",
      approval: { title: "Refund it?" },
      run: () => "refunded",
    });
    const [session, first] = await opened({ tools });
    first.send({ type: "responding", turn_id: "t1", cursor: "c1" });
    first.send({ type: "tool_call", id: "call_1", name: "refund", arguments: "{}", cursor: "c2" });
    await until(() => session.state.getLatestValue().approvals.length === 1);
    assert.equal(session.state.getLatestValue().activity.kind, "responding");
    first.socket.terminate();

    const second = await router.socket();
    second.send({ type: "resumed", cursor: "c9", complete: false, command: { request_id: "r", state: "interrupted" } });
    await until(() => session.state.getLatestValue().connection.kind === "connected" && session.state.getLatestValue().approvals.length === 0);
    assert.equal(session.state.getLatestValue().activity.kind, "idle", "the responded that would have moved it may be gone");
    const state = session.state.getLatestValue().connection;
    assert.equal(state.kind === "connected" && state.resumed?.complete, false);
    assert.equal(state.kind === "connected" && state.resumed?.command?.state, "interrupted");

    second.send({ type: "tool_call", id: "call_1", name: "refund", arguments: "{}" });
    await until(() => session.state.getLatestValue().approvals.length === 1, "the call still waiting is asked again");
    await session.close();
  });

  it("asks a question the router lost in a restart once more, under a new request id and with what it went with", async () => {
    router.serve("POST", "/v1/agents/sessions/sess_1/responses", { body: { id: "resp_1" } });
    const [session, first] = await opened();
    await session.responses.create("Book the 9:40", { reasoningEffort: "low" });
    const [asked] = router.requestsTo("POST", "/v1/agents/sessions/sess_1/responses");
    const askedId = (asked?.body as { request_id: string }).request_id;
    first.socket.terminate();

    // The router never reruns an interrupted command itself: left alone, the question is
    // shown asked and never answered.
    const second = await router.socket();
    second.send({ type: "resumed", cursor: "c9", complete: false, command: { request_id: askedId, state: "interrupted" } });
    await until(() => router.requestsTo("POST", "/v1/agents/sessions/sess_1/responses").length === 2, "the question was never asked again");
    const again = router.requestsTo("POST", "/v1/agents/sessions/sess_1/responses")[1]?.body as Record<string, unknown>;
    assert.equal(again["text"], "Book the 9:40");
    assert.equal(again["reasoning_effort"], "low");
    assert.notEqual(again["request_id"], askedId, "the old id is answered once, and was");
    assert.deepEqual(
      session.state.getLatestValue().turns.filter((turn) => turn.speaker === "participant").map((turn) => turn.text),
      ["Book the 9:40"],
      "the question already shows",
    );

    // The next socket asks after the question as asked again, and a second loss asks nothing more.
    second.socket.terminate();
    const third = await router.socket();
    assert.equal(third.query.get("request_id"), again["request_id"]);
    // Even a receipt naming the first ask again, as a router that restarted twice may send.
    third.send({ type: "resumed", cursor: "c10", complete: false, command: { request_id: askedId, state: "interrupted" } });
    third.send({ type: "heard", text: "marker", cursor: "c11" });
    await until(() => session.state.getLatestValue().turns.length === 2);
    assert.equal(router.requestsTo("POST", "/v1/agents/sessions/sess_1/responses").length, 2, "asked again once only");
    await session.close();
  });

  it("asks nothing again when the socket missed nothing, or the question lost was not this one's", async () => {
    router.serve("POST", "/v1/agents/sessions/sess_1/responses", { body: { id: "resp_1" } });
    const [session, first] = await opened();
    await session.responses.create("Book the 9:40");
    const askedId = (router.requestsTo("POST", "/v1/agents/sessions/sess_1/responses")[0]?.body as { request_id: string }).request_id;
    first.socket.terminate();
    const second = await router.socket();
    second.send({ type: "resumed", cursor: "c1", complete: true, command: { request_id: askedId, state: "interrupted" } });
    second.socket.terminate();
    const third = await router.socket();
    third.send({ type: "resumed", cursor: "c2", complete: false, command: { request_id: "another", state: "interrupted" } });
    third.send({ type: "heard", text: "marker", cursor: "c3" });
    await until(() => session.state.getLatestValue().turns.length === 2);
    assert.equal(router.requestsTo("POST", "/v1/agents/sessions/sess_1/responses").length, 1);
    await session.close();
  });

  it("closes only once the question asked again has reached the router, so the conversation it carries on is the one ended", async () => {
    let answer: (reply: { body: unknown }) => void = () => undefined;
    router.serve("POST", "/v1/agents/sessions/sess_1/responses", (_, calls) =>
      calls === 0 ? { body: { id: "resp_1" } } : new Promise((resolve) => (answer = resolve)),
    );
    const [session, first] = await opened();
    await session.responses.create("Book the 9:40");
    const askedId = (router.requestsTo("POST", "/v1/agents/sessions/sess_1/responses")[0]?.body as { request_id: string }).request_id;
    first.socket.terminate();
    const second = await router.socket();
    second.send({ type: "resumed", cursor: "c9", complete: false, command: { request_id: askedId, state: "interrupted" } });
    await until(() => router.requestsTo("POST", "/v1/agents/sessions/sess_1/responses").length === 2);

    let closed = false;
    const closing = session.close().then(() => (closed = true));
    const told = second.next();
    await new Promise((resolve) => setTimeout(resolve, 50));
    assert.equal(closed, false, "closed while the question was still on its way");
    answer({ body: { id: "resp_2" } });
    assert.deepEqual(await told, { type: "close" });
    await closing;
  });

  it("closes without waiting out a question asked again that the router never answers", async () => {
    router.serve("POST", "/v1/agents/sessions/sess_1/responses", (_, calls) =>
      calls === 0 ? { body: { id: "resp_1" } } : new Promise(() => undefined),
    );
    const [session, first] = await opened();
    session.askAgainCloseWaitMs = 100;
    await session.responses.create("Book the 9:40");
    const askedId = (router.requestsTo("POST", "/v1/agents/sessions/sess_1/responses")[0]?.body as { request_id: string }).request_id;
    first.socket.terminate();
    const second = await router.socket();
    second.send({ type: "resumed", cursor: "c9", complete: false, command: { request_id: askedId, state: "interrupted" } });
    await until(() => router.requestsTo("POST", "/v1/agents/sessions/sess_1/responses").length === 2);

    // A router still down after its restart would otherwise hold close() for every retry.
    const started = Date.now();
    const told = second.next();
    await session.close();
    assert.ok(Date.now() - started < 2_000, "close() waited out the unanswered question");
    assert.deepEqual(await told, { type: "close" });
  });

  it("waits for the network rather than dialling without one, and dials as soon as it is back", async () => {
    const network = new TestNetwork();
    const [session, first] = await opened({ reconnect: { ...QUICK, baseDelayMs: 60_000, maxDelayMs: 60_000 } });
    session.network = network;
    network.down = true;
    first.socket.terminate();
    await until(() => session.state.getLatestValue().connection.kind === "offline");
    assert.equal(await router.socketWithin(100), undefined, "nothing dialled while offline");

    network.online();
    assert.ok(await router.socketWithin(1_000), "dialled once the network was back, not after the wait");
    await until(() => session.state.getLatestValue().connection.kind === "connected");
    await session.close();
  });

  it("holds a reconnect while the network source the app set says there is none, and dials once it is back", async () => {
    const network = new TestNetworkSource();
    setNetworkSource(network);
    try {
      const [session, first] = await opened({ reconnect: { ...QUICK, baseDelayMs: 60_000, maxDelayMs: 60_000 } });
      network.set(true);
      first.socket.terminate();
      await until(() => session.state.getLatestValue().connection.kind === "offline");
      assert.equal(await router.socketWithin(100), undefined, "nothing dialled while offline");

      network.set(false);
      assert.ok(await router.socketWithin(1_000), "dialled once the network was back, not after the wait");
      await until(() => session.state.getLatestValue().connection.kind === "connected");
      await session.close();
    } finally {
      setNetworkSource(undefined);
    }
  });

  it("keeps to its waits when the network source calls with nothing changed, as NetInfo does all the time", async () => {
    const network = new TestNetworkSource();
    setNetworkSource(network);
    try {
      const [session, first] = await opened({ reconnect: { ...QUICK, baseDelayMs: 60_000, maxDelayMs: 60_000 } });
      first.socket.terminate();
      await until(() => session.state.getLatestValue().connection.kind === "reconnecting");

      network.poke();
      network.poke();
      assert.equal(await router.socketWithin(200), undefined, "a call that changed nothing does not hurry the dial");
      await session.close();
    } finally {
      setNetworkSource(undefined);
    }
  });

  it("reads a network source named while it waits to dial again", async () => {
    const network = new TestNetworkSource();
    network.set(true);
    try {
      const [session, first] = await opened({ reconnect: { ...QUICK, baseDelayMs: 60_000, maxDelayMs: 60_000 } });
      first.socket.terminate();
      await until(() => session.state.getLatestValue().connection.kind === "reconnecting");

      setNetworkSource(network);
      await until(() => session.state.getLatestValue().connection.kind === "offline");
      assert.equal(await router.socketWithin(100), undefined, "nothing dialled while the source says there is no network");
      await session.close();
    } finally {
      setNetworkSource(undefined);
    }
  });

  it("ends with the socket, as before, when told not to reconnect", async () => {
    const [session, first] = await opened({ reconnect: false });
    assert.equal(first.query.get("resumable"), null);
    first.socket.terminate();
    await session.wait();
    assert.equal(session.state.getLatestValue().connection.kind, "disconnected");
    assert.equal(await router.socketWithin(100), undefined);
  });

  it("takes a socket that went quiet past the router's healthchecks for dropped, and resumes it", async () => {
    const [session, first] = await opened();
    assert.equal(first.query.get("healthcheck"), "true", "asks for healthchecks");
    const seen = connections(session);
    const kinds: string[] = [];
    void (async () => {
      for await (const event of session.events()) kinds.push(event.kind);
    })();
    first.send({ type: "resumed", cursor: "c0", complete: true });
    first.send({ type: "responding", turn_id: "t1", cursor: "c1" });
    first.send({ type: "healthcheck", interval_ms: 40 });
    // Then nothing, and no close: a network that went away.

    const second = await router.socketWithin(1_000);
    assert.ok(second, "dialled again once the socket went quiet");
    assert.equal(second.query.get("cursor"), "c1", "after the last frame that carried one: a healthcheck carries none");
    assert.equal(second.query.get("healthcheck"), "true");
    const reconnecting = seen.find((state) => state.kind === "reconnecting");
    assert.ok(reconnecting?.kind === "reconnecting" && reconnecting.cause instanceof SocketSilentError, "says why");
    assert.ok(reconnecting.cause.silentForMs >= 100, "after two and a half intervals");
    await until(() => first.socket.readyState === first.socket.CLOSED, "the quiet socket was closed");
    assert.equal(kinds.includes("healthcheck"), false, "a healthcheck is no event");
    await session.close();
  });

  it("keeps a socket that carries anything, healthchecks or not", async () => {
    const [session, first] = await opened();
    first.send({ type: "healthcheck", interval_ms: 40 });
    // Four intervals of words alone.
    for (let beat = 0; beat < 7; beat++) {
      await new Promise((resolve) => setTimeout(resolve, 25));
      first.send({ type: "hearing", text: "uh" });
    }
    assert.equal(await router.socketWithin(0), undefined, "a socket that carries words is kept");
    assert.equal(session.state.getLatestValue().connection.kind, "connected");
    await session.close();
  });

  it("watches each socket from its own first healthcheck, so a node without them keeps its quiet sockets", async () => {
    const [session, first] = await opened();
    first.send({ type: "healthcheck", interval_ms: 40 });
    await new Promise((resolve) => setTimeout(resolve, 10));
    first.socket.terminate();

    // Dialled again onto a node from before healthchecks: quiet, and healthy.
    const second = await router.socket();
    assert.equal(await router.socketWithin(300), undefined, "a quiet socket that never sent a healthcheck is kept");
    assert.equal(session.state.getLatestValue().connection.kind, "connected");

    second.send({ type: "healthcheck", interval_ms: 40 });
    assert.ok(await router.socketWithin(1_000), "watched once it sent one, and dropped when it went quiet");
    await session.close();
  });

  it("takes the router's interval only within reason", async () => {
    const [session, first] = await opened();
    session.healthcheckFloorMs = HEALTHCHECK_INTERVAL_MS.min;
    // A router that says it checks every millisecond, and then says nothing.
    first.send({ type: "healthcheck", interval_ms: 1 });
    assert.equal(await router.socketWithin(300), undefined, "not dropped within milliseconds");
    assert.equal(session.state.getLatestValue().connection.kind, "connected");
    await session.close();
  });

  it("tells the router over HTTP when closed on a socket that went quiet", async () => {
    const [session, first] = await opened();
    first.send({ type: "healthcheck", interval_ms: 200 });
    await new Promise((resolve) => setTimeout(resolve, 10));
    assert.equal(session.state.getLatestValue().connection.kind, "connected");
    // Longer than an interval with nothing, short of the two and a half that drop it.
    await new Promise((resolve) => setTimeout(resolve, 300));
    await session.close();
    assert.equal(router.requestsTo("POST", "/v1/agents/sessions/sess_1/stop").length, 1, "the close a dead socket would lose");
  });

  it("closes over the socket while it is heard from", async () => {
    const [session, first] = await opened();
    first.send({ type: "healthcheck", interval_ms: 200 });
    await new Promise((resolve) => setTimeout(resolve, 20));
    await session.close();
    assert.equal(router.requestsTo("POST", "/v1/agents/sessions/sess_1/stop").length, 0);
  });

  it("interrupts and speaks over HTTP on a socket that went quiet, where a frame would be lost", async () => {
    router.serve("POST", "/v1/agents/sessions/sess_1/interrupt", { status: 204 });
    router.serve("POST", "/v1/agents/sessions/sess_1/say", { body: LIVE });
    const [session, first] = await opened();
    const written: string[] = [];
    first.socket.on("message", (data) => written.push(String(data)));
    first.send({ type: "healthcheck", interval_ms: 200 });
    await new Promise((resolve) => setTimeout(resolve, 10));
    // Longer than an interval with nothing, short of the two and a half that drop it.
    await new Promise((resolve) => setTimeout(resolve, 300));
    assert.equal(session.state.getLatestValue().connection.kind, "connected");

    await session.interrupt();
    await session.say("One moment.");
    assert.equal(router.requestsTo("POST", "/v1/agents/sessions/sess_1/interrupt").length, 1);
    assert.deepEqual(router.requestsTo("POST", "/v1/agents/sessions/sess_1/say")[0]?.body, { text: "One moment." });
    assert.deepEqual(written, [], "nothing written into the quiet socket");
    await session.close();
  });

  it("opens, and dials again, where the runtime has no AbortSignal.timeout or AbortSignal.any, as Hermes", async () => {
    const { timeout, any } = AbortSignal;
    const statics = AbortSignal as unknown as Record<string, unknown>;
    statics["timeout"] = undefined;
    statics["any"] = undefined;
    try {
      const [session, first] = await opened();
      first.socket.terminate();
      assert.ok(await router.socketWithin(1_000), "dialled again");
      await until(() => session.state.getLatestValue().connection.kind === "connected");
      await session.close();
    } finally {
      statics["timeout"] = timeout;
      statics["any"] = any;
    }
  });

  it("gives up on a dial nothing answers, and dials again", async () => {
    const [session, first] = await opened({ reconnect: { ...QUICK, dialTimeoutMs: 50 } });
    const seen = connections(session);
    // The next dial goes into a network that answers nothing.
    const backend = api.backend;
    const openSocket = backend.openSocket.bind(backend);
    let hung = 0;
    backend.openSocket = (url, headers) => (hung++ > 0 ? openSocket(url, headers) : (hanging() as ReturnType<typeof openSocket>));
    first.socket.terminate();

    assert.ok(await router.socketWithin(1_000), "dialled again once the hung dial timed out");
    await until(() => session.state.getLatestValue().connection.kind === "connected");
    const timedOut = seen.find(
      (state) => state.kind === "reconnecting" && /did not open the socket within 50 ms/.test(state.cause.message),
    );
    assert.ok(timedOut, "says the dial timed out");
    await session.close();
  });

  it("does not wait on a look-up nothing answers before dialling again", async () => {
    const [session, first] = await opened({ reconnect: { ...QUICK, dialTimeoutMs: 50 } });
    router.serve("GET", "/v1/agents/sessions/sess_1", () => new Promise((answer) => setTimeout(() => answer({ body: LIVE }), 2_000)));
    const backend = api.backend;
    const openSocket = backend.openSocket.bind(backend);
    let hung = 0;
    backend.openSocket = (url, headers) => (hung++ > 0 ? openSocket(url, headers) : (hanging() as ReturnType<typeof openSocket>));
    first.socket.terminate();

    assert.ok(await router.socketWithin(1_000), "dialled again without waiting out the look-up");
    await session.close();
  });

  it("stops watching when closed while away, even when the router could not be told", async () => {
    router.serve("POST", "/v1/agents/sessions/sess_1/stop", (_, calls) => (calls === 0 ? { status: 503 } : { status: 204 }));
    const [session, first] = await opened({
      reconnect: { ...QUICK, windowMs: 60_000, baseDelayMs: 300, maxDelayMs: 300 },
    });
    first.socket.terminate();
    await until(() => session.state.getLatestValue().connection.kind === "reconnecting");

    await assert.rejects(session.close(), "says the router was not told");
    await until(() => session.state.getLatestValue().connection.kind === "disconnected", "stopped watching");
    // The conversation may still be going for everyone else: only this client let go of it.
    assert.deepEqual(session.state.getLatestValue().connection, { kind: "disconnected", reason: "detached" });
    assert.equal(await router.socketWithin(500), undefined, "nothing dialled after it was closed");

    await session.close();
    assert.equal(router.requestsTo("POST", "/v1/agents/sessions/sess_1/stop").length, 2, "closing again asks again");
    assert.deepEqual(session.state.getLatestValue().connection, { kind: "disconnected", reason: "closed" });
  });

  it("never fires before the router named its interval", async () => {
    const silent: number[] = [];
    const watchdog = new Watchdog((ms) => silent.push(ms));
    watchdog.heard();
    await new Promise((resolve) => setTimeout(resolve, 60));
    assert.deepEqual(silent, [], "no interval named, nothing to miss");
    watchdog.heard(10);
    await until(() => silent.length === 1, "fired once an interval was named and missed");
    await new Promise((resolve) => setTimeout(resolve, 60));
    assert.equal(silent.length, 1, "once");
    watchdog.stop();
  });

  it("takes a timer that fired long after it was due for this side held up, not the socket gone", async () => {
    const silent: number[] = [];
    const watchdog = new Watchdog((ms) => silent.push(ms));
    watchdog.heard(40);
    // The event loop is held up past the limit, as a busy handler or a frozen tab holds it.
    const end = Date.now() + 250;
    while (Date.now() < end) {
      // busy
    }
    // What arrived meanwhile is read only after the late timer ran: a timer set now is due later
    // than the watchdog's, so it runs after it, whatever phase of the loop this is.
    await new Promise((resolve) => setTimeout(resolve, 0));
    watchdog.heard();
    await new Promise((resolve) => setTimeout(resolve, 40));
    assert.deepEqual(silent, [], "not dropped for a stall of its own");
    await until(() => silent.length === 1, "still dropped once it really goes quiet");
    watchdog.stop();
  });

  it("reads what waited behind a stall shorter than an interval before taking the socket for dead", async () => {
    const silent: number[] = [];
    const watchdog = new Watchdog((ms) => silent.push(ms));
    watchdog.heard(400);
    // Held past the limit (1 s), so the check fires 300 ms late: less than an interval, which a
    // busy event loop holding up a 10 s interval's check by 9.8 s looks like.
    const end = Date.now() + 1_300;
    while (Date.now() < end) {
      // busy
    }
    await new Promise((resolve) => setTimeout(resolve, 0));
    watchdog.heard();
    await new Promise((resolve) => setTimeout(resolve, 200));
    assert.deepEqual(silent, [], "what arrived during the stall was read first");
    watchdog.stop();
  });

  it("ends a quiet socket's session, rather than hang, when told not to reconnect", async () => {
    const [session, first] = await opened({ reconnect: false });
    assert.equal(first.query.get("healthcheck"), "true");
    first.send({ type: "healthcheck", interval_ms: 40 });
    await session.wait();
    const ended = session.state.getLatestValue().connection;
    assert.ok(ended.kind === "disconnected" && ended.reason === "ended" && ended.cause instanceof SocketSilentError);
    assert.equal(await router.socketWithin(100), undefined);
  });

  it("gives up on a first dial nothing answers", async () => {
    const backend = api.backend;
    const openSocket = backend.openSocket.bind(backend);
    backend.openSocket = () => hanging() as ReturnType<typeof openSocket>;
    await assert.rejects(
      Session.open(api, {}, { reconnect: { ...QUICK, dialTimeoutMs: 50 } }),
      (error: unknown) => error instanceof SocketClosedError && /did not open the socket within 50 ms/.test(error.message),
    );
  });

  it("says why a dial failed before it looks the session up", async () => {
    const [session, first] = await opened({ reconnect: { ...QUICK, dialTimeoutMs: 1_000 } });
    router.serve("GET", "/v1/agents/sessions/sess_1", () => new Promise((answer) => setTimeout(() => answer({ body: LIVE }), 2_000)));
    const backend = api.backend;
    const openSocket = backend.openSocket.bind(backend);
    let dials = 0;
    backend.openSocket = (url, headers) => (dials++ > 0 ? openSocket(url, headers) : (refused() as ReturnType<typeof openSocket>));
    first.socket.terminate();

    await until(() => dials > 0, "dialled");
    await new Promise((resolve) => setTimeout(resolve, 100));
    const state = session.state.getLatestValue().connection;
    assert.ok(state.kind === "reconnecting" && /refused the socket/.test(state.cause.message), "the refusal, while the look-up waits");
    await session.close();
  });

  it("takes reconnect options through sessions.create, attach and fork, and sends them nowhere", async () => {
    router.serve("POST", "/v1/agents/sessions/sess_1/fork", { status: 201, body: LIVE });
    const agent = api.agent("support");
    const asked = [
      () => agent.sessions.create({ reconnect: false }),
      () => agent.sessions.attach("sess_1", { reconnect: false }),
      () => agent.sessions.fork("sess_1", { reconnect: false }),
    ];
    for (const open of asked) {
      const opening = open();
      const socket = await router.socket();
      const session = await opening;
      assert.equal(socket.query.get("resumable"), null, "not asked to resume: reconnect: false was kept");
      socket.socket.terminate();
      await session.wait();
      assert.equal(await router.socketWithin(100), undefined, "not dialled again");
    }
    for (const sent of [
      ...router.requestsTo("POST", "/v1/agents/sessions"),
      ...router.requestsTo("POST", "/v1/agents/sessions/sess_1/fork"),
    ]) {
      assert.equal(Object.hasOwn(sent.body as object, "reconnect"), false, "not sent to the router");
    }
  });

  it("is unwatched when nothing watches it", async () => {
    const session = await Session.open(api, {}, { watch: false });
    assert.deepEqual(session.state.getLatestValue().connection, { kind: "disconnected", reason: "unwatched" });
    await session.close();
  });
});

describe("AgentChat reconnecting", () => {
  let router: TestRouter;
  let api: Client;

  beforeEach(async () => {
    router = await TestRouter.start();
    api = new Client({ url: router.url, customerId: "local", maxRetries: 0 });
    router.serve("POST", "/v1/agents/sessions", { status: 201, body: { ...LIVE, conversation_id: "" } });
    router.serve("GET", "/v1/agents/sessions/sess_1", { body: LIVE });
    router.serve("POST", "/v1/agents/sessions/sess_1/stop", { status: 204 });
  });

  afterEach(async () => {
    await router.stop();
  });

  it("answers a call that arrived in what a socket that came back missed, before that shows", async () => {
    let opened: Session | undefined;
    const tools = new Tools().register({
      name: "refund",
      description: "Refund an order",
      approval: { title: "Refund it?" },
      run: () => "refunded",
    });
    const chat = new AgentChat({
      open: async () => (opened = await Session.open(api, {}, { reconnect: QUICK, tools })),
    });
    const preparing = chat.prepare();
    const first = await router.socket();
    await preparing;
    first.send({ type: "resumed", cursor: "e1.0", complete: true });
    first.send({ type: "responding", turn_id: "t1", cursor: "e1.1" });
    await until(() => opened!.state.getLatestValue().activity.kind === "responding");
    first.socket.terminate();
    const second = await router.socket();
    await until(() => opened!.state.getLatestValue().connection.kind === "connected");

    // What it missed is still arriving, so none of it shows yet.
    second.send({ type: "resumed", cursor: "e1.9", complete: true });
    second.send({ type: "tool_call", id: "call_1", name: "refund", arguments: "{}", turn_id: "t1", cursor: "e1.2" });
    await until(() => opened!.asks("call_1"));
    assert.deepEqual(opened!.state.getLatestValue().approvals, []);

    await chat.decide("call_1", { allowed: true });
    assert.deepEqual(
      [await second.next()].map((frame) => [frame["type"], frame["tool_call_id"], frame["allowed"]]),
      [["tool_approval", "call_1", true]],
    );
    await chat.close();
  });

  it("reads the session's state through the conversation in React, and nothing before it opens", async () => {
    const chat = new AgentChat({ open: () => Session.open(api, {}, { reconnect: QUICK }) });
    const connected = ({ connection }: { connection: ConnectionState }) => ({ connection });
    function Banner() {
      const shown = useAgentChatSessionState(chat, connected);
      return createElement("p", null, shown?.connection.kind ?? "no session");
    }
    const shown = mounted(createElement(Banner));
    try {
      assert.equal(shown.html(), "<p>no session</p>");

      const preparing = chat.prepare();
      await router.socket();
      await preparing;
      await shown.settle(() => shown.html() === "<p>connected</p>");
    } finally {
      await shown.unmount();
    }
    await chat.close();
  });

  it("says where the session's socket is, for a banner", async () => {
    const chat = new AgentChat({ open: () => Session.open(api, {}, { reconnect: QUICK }) });
    const preparing = chat.prepare();
    const first = await router.socket();
    await preparing;
    // The session's own, followed through the conversation: it is kept nowhere else.
    const kinds: string[] = [];
    chat.subscribeToSession(
      ({ connection }) => ({ connection }),
      ({ connection }) => kinds.push(connection.kind),
    );
    assert.deepEqual(kinds, ["connected"]);

    first.socket.terminate();
    await until(() => kinds.at(-1) === "reconnecting");
    await router.socket();
    await until(() => kinds.at(-1) === "connected");
    await chat.close();
  });
});

describe("Dispatch reconnecting", () => {
  let router: TestRouter;
  let api: Client;

  beforeEach(async () => {
    router = await TestRouter.start();
    api = new Client({ url: router.url, customerId: "local" });
  });

  afterEach(async () => {
    await router.stop();
  });

  it("says it is connecting, connected, reconnecting and connected again, and why it stopped", async () => {
    const dispatch = new Dispatch({ client: api, maxReconnects: 1 }).onCall(() => undefined);
    const seen = record(dispatch);
    const running = dispatch.run();
    const first = await router.socket();
    first.socket.close(1011, "router restarting");
    const second = await router.socket();
    second.send({ type: "ready", worker_id: "w" });
    await until(() => seen.at(-1)?.kind === "connected" && seen.length > 3);

    router.refuseSockets(() => true);
    second.socket.close(1011, "router restarting");
    await assert.rejects(running);

    assert.deepEqual(
      seen.map((state) => state.kind),
      ["connecting", "connected", "reconnecting", "connected", "reconnecting", "disconnected"],
    );
    const last = dispatch.state.getLatestValue().connection;
    assert.equal(last.kind === "disconnected" && last.reason, "gave_up");
  });

  it("is closed once stopped", async () => {
    const dispatch = new Dispatch({ client: api }).onCall(() => undefined);
    const running = dispatch.run();
    await router.socket();
    dispatch.stop();
    await running;
    assert.deepEqual(dispatch.state.getLatestValue().connection, { kind: "disconnected", reason: "closed" });
  });
});

/**
 * Rendered in a happy-dom document with `mounted`: what it checks is that a hook reads where
 * the socket is now, from the state it is given, and shows it again when that changes.
 */
describe("a state read with useStateStore", () => {
  let router: TestRouter;

  beforeEach(async () => {
    router = await TestRouter.start();
  });

  afterEach(async () => {
    await router.stop();
  });

  const connected = ({ connection }: { connection: ConnectionState }) => ({ connection });

  it("reads where a worker's socket is", async () => {
    const api = new Client({ url: router.url, customerId: "local" });
    const dispatch = new Dispatch({ client: api }).onCall(() => undefined);
    function Banner() {
      const { connection } = useStateStore(dispatch.state, connected);
      return createElement("p", null, connection.kind);
    }
    const shown = mounted(createElement(Banner));
    let running: Promise<void>;
    try {
      assert.equal(shown.html(), "<p>disconnected</p>");

      running = dispatch.run();
      await router.socket();
      await shown.settle(() => shown.html() === "<p>connected</p>");
    } finally {
      await shown.unmount();
    }
    dispatch.stop();
    await running;
  });

  it("reads where a session's socket is", async () => {
    const api = new Client({ url: router.url, customerId: "local", maxRetries: 0 });
    router.serve("POST", "/v1/agents/sessions", { status: 201, body: LIVE });
    router.serve("GET", "/v1/agents/sessions/sess_1", { body: LIVE });
    const opening = Session.open(api, {}, { reconnect: { ...QUICK, baseDelayMs: 60_000, maxDelayMs: 60_000 } });
    const first = await router.socket();
    const session = await opening;
    function Banner() {
      const { connection } = useStateStore(session.state, connected);
      return createElement("p", null, connection.kind === "reconnecting" ? `Reconnecting, attempt ${connection.attempt}` : connection.kind);
    }
    const shown = mounted(createElement(Banner));
    try {
      assert.equal(shown.html(), "<p>connected</p>");

      first.socket.terminate();
      await shown.settle(() => shown.html() === "<p>Reconnecting, attempt 1</p>");
    } finally {
      await shown.unmount();
    }
    await session.detach();
  });
});

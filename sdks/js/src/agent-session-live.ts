import type { StateStore } from "@stream-io/state-store";

import { AgentChat, type OpenAgentSession } from "./agent-chat.js";
import {
  AGENT_ACTIVITY_STATES,
  agentChatTransport,
  type AgentTransport,
  type AgentTransportActivity,
  type AgentTransportRequest,
} from "./agent-chat-transport.js";
import { PENDING_MESSAGE_ID, activeToolCalls, aiMessageOf, isAnswering, isFinished, signInPageOf, waitsForPerson } from "./agent-messages.js";
import type {
  AIMessage,
  AIToolCall,
  AIToolCallStatus,
  AgentSessionStateOptions,
  AgentSessionStateValue,
  AgentSessionResponseOptions,
  Driver,
  MessageAttachment,
  MessagePart,
  SessionConnectionState,
  ThinkingStatus,
} from "./agent-session-state.js";
import { ConfigurationError, RouterError } from "./errors/index.js";
import { publishChanged, sameItems } from "./publish.js";
import { followNetwork } from "./reconnect.js";
import { type AudioSource, type ImageSource, randomUUID } from "./responses.js";
import type { Session } from "./session.js";
import { isLive } from "./session-state.js";
import { text } from "./socket.js";
import type { SessionState, ToolCall } from "./state-types.js";

/** @internal Where a live `AgentSessionState` gets its session from, and how it lets go of it. */
export interface LiveSource {
  /** Opens the session: carries `sessionId` on, or opens a new one without. */
  readonly open: OpenAgentSession;
  /** The conversation carried on, or undefined for a new one. */
  readonly sessionId: string | undefined;
  /** Whether `close()` ends the session, rather than detaching it. */
  readonly closeOnDispose: boolean;
  /**
   * Whether a session `open` makes without an id is one it created here, a new conversation that
   * may be deleted when it can't be used, rather than one the app's function attached to.
   */
  readonly createsSession?: boolean;
  /**
   * Whether `open` hands back the same session each time, as `fromSession`'s does: it is let go
   * of only on `close()`, never because its channel could not be read, which opening it again
   * would then hand back detached.
   */
  readonly keepsSession?: boolean;
}

/** A question as the transport takes it: its photos as attachments, the effort as the composer's option. */
type Request = AgentTransportRequest<AIMessage>;

/** What the person reads while the device has no network. */
const OFFLINE_MESSAGE = "You're offline. Check your internet connection and try again.";
/** What the person reads when the agent could not write its reply, or did not start it in time. */
const COULD_NOT_ANSWER = "The agent couldn't answer.";
/** What a skill working on the answer says when the router names none. */
const CHECKING_SOURCES = "Checking sources…";

/** How long a switch to another version may take before it shows as failed: the kit's own. */
const SWITCH_TIMEOUT_MS = 30_000;
/** How long the agent may take to start its reply unless `replyTimeoutMs` says otherwise. */
const REPLY_TIMEOUT_MS = 5 * 60_000;
/** The longest `setTimeout` waits: anything longer fires at once. */
const MAX_TIMEOUT_MS = 2 ** 31 - 1;

const IDLE: ThinkingStatus = Object.freeze({ kind: "idle" });
const STREAMING: ThinkingStatus = Object.freeze({ kind: "streaming" });
const CONNECTING: SessionConnectionState = Object.freeze({ kind: "connecting" });
const READY: SessionConnectionState = Object.freeze({ kind: "ready" });
const NO_CALLS: readonly AIToolCall[] = Object.freeze([]);

/** How an answer to a tool call is going: on its way, or failed so the person can answer again. */
interface Decision {
  readonly isSending: boolean;
  readonly failed: boolean;
}

const SENDING: Decision = Object.freeze({ isSending: true, failed: false });
const DECISION_FAILED: Decision = Object.freeze({ isSending: false, failed: true });

/** What a failure shows as, for a person, and what caused it. */
interface Failure {
  readonly message: string;
  readonly cause: Error | undefined;
}

/**
 * @internal An `AgentSessionState` following a session: its conversation through a private
 * `AgentChat` and the transport Stream's AI components read (`agentChatTransport`), the question
 * on its way and what the agent is doing as the kit's `AIConversationController` keeps them, and
 * the connection, the network and the answers to tool calls as Swift's `LiveChat` does.
 */
export class LiveDriver implements Driver {
  private readonly chat: AgentChat;
  private readonly transport: Required<AgentTransport<AIMessage>>;
  private readonly signIn: ((url: string) => Promise<boolean>) | undefined;
  private readonly replyTimeoutMs: number | null;
  private readonly stops: (() => void)[] = [];
  /** The session the chat was last given, which reading its messages takes who is who from. */
  private opened: Session | undefined;
  private closed = false;
  private closing: Promise<void> | undefined;
  /** Lets go of a session handed over (`fromSession`) that `close()` finds never opened. */
  private releaseUnopened: (() => Promise<void>) | undefined;

  // What the transport last fed.
  private received: readonly AIMessage[] = [];
  private hasOlderMessages = false;
  private activity: AgentTransportActivity | undefined;
  /** Whether what the agent is doing is ignored, from the person stopping it until it is quiet. */
  private ignoresActivity = false;
  /**
   * Whether the chat's change is still being fed, by the transport, which publishes once it is
   * all in: one value for the messages, what the agent is doing and whether there are older.
   */
  private batching = false;

  // The latest question, as the kit's controller keeps it.
  private exchange: Exchange | undefined;
  private generation = 0;
  /** The replies the person stopped, which no longer count as being written. */
  private stopped = new Set<string>();
  private error: Failure | undefined;
  private stopping: Promise<void> | undefined;
  private replyTimer: ReturnType<typeof setTimeout> | undefined;
  private switching: { readonly controller: AbortController; readonly message: AIMessage } | undefined;
  private failedSwitch: { readonly failure: Failure; readonly message: AIMessage; readonly to: "previous" | "next" } | undefined;
  private failedLoad: Failure | undefined;
  /** The load of older messages under way, which another ask waits for. */
  private loadingOlder: Promise<boolean> | undefined;

  /** The answers to tool calls on their way, or that failed, by the call's id. */
  private decisions = new Map<string, Decision>();

  private connection: SessionConnectionState = Object.freeze({ kind: "idle" });
  /** The chat's opening that `connecting` follows. */
  private chatOpening: Promise<Session> | undefined;
  /** The opening the connection shows: the chat's, then the session's socket, when it was handed over unstarted. */
  private connecting: Promise<Session> | undefined;
  /** Whether the device's network went, as only a change to none says. */
  private networkGone = false;

  /** When each tool call began, on this device's clock, by its id. */
  private readonly startedAt = new Map<string, number>();
  /** Each tool call under way as last made, so one that did not change is the same object. */
  private readonly made = new Map<string, { readonly from: ToolCall; readonly call: AIToolCall }>();
  /** Each message as last shown with its answers or its stop laid over it. */
  private readonly overlaid = new WeakMap<AIMessage, { readonly key: string; readonly message: AIMessage }>();
  /** The question on its way as last shown, kept while it is the same question. */
  private pendingShown: { readonly exchange: Exchange; readonly message: AIMessage } | undefined;

  constructor(
    private readonly state: StateStore<AgentSessionStateValue>,
    source: LiveSource,
    options: AgentSessionStateOptions,
  ) {
    this.signIn = options.signIn;
    this.replyTimeoutMs = options.replyTimeoutMs === undefined ? REPLY_TIMEOUT_MS : options.replyTimeoutMs;
    const release = async (session: Session, done: boolean, created: boolean) => {
      if (done) {
        await (source.closeOnDispose ? session.close() : session.detach());
      } else if (!source.keepsSession) {
        // A new conversation whose channel could not be read is deleted, so opening again
        // doesn't leave an empty one listed for each try.
        await (created && source.createsSession ? session.delete() : session.detach());
      }
    };
    if (source.keepsSession) {
      // The session handed over is let go of on `close()` even when nothing opened it here.
      this.releaseUnopened = async () => release(await source.open(undefined), true, false);
    }
    this.chat = new AgentChat({
      sessionId: source.sessionId,
      open: async (id) => {
        const session = await source.open(id);
        // Before its channel is followed, so its messages read with who is who in it.
        this.opened = session;
        return session;
      },
      release,
      ...(options.pageSize === undefined ? {} : { pageSize: options.pageSize }),
    });
    this.transport = agentChatTransport(this.chat, {
      adapt: (message, reasoningText) => {
        const session = this.opened;
        const described = session?.state.getLatestValue().session;
        return aiMessageOf(message, {
          agentId: described?.agent_id ?? "",
          voiceAgentId: described?.user_id ?? "",
          person: session?.openedAs || described?.user_id || "",
          isTurn: session !== undefined && !session.conversationId,
          reasoningText,
          began: (id, status, durationMs) => this.began(id, status, durationMs),
        });
      },
      // A question's photos travel as its attachments, already as the model takes them.
      images: (attachments) => Promise.resolve(attachments as ImageSource[]),
      reasoningEffort: (option) => option?.id,
    });
    // Fed in the middle of the chat's change: published once the transport has fed all of it.
    this.stops.push(
      this.chat.state.subscribe(() => {
        this.batching = true;
      }),
    );
    const closed = () => this.closed;
    this.stops.push(
      this.transport.connect({
        get isConnected() {
          return !closed();
        },
        updateMessages: (messages) => this.receiveMessages(messages),
        updateHasOlderMessages: (hasOlderMessages) => {
          this.hasOlderMessages = hasOlderMessages;
          this.refresh();
        },
        updateActivity: (activity) => this.receiveActivity(activity),
      }),
    );
    this.stops.push(
      this.chat.state.subscribe(() => {
        this.batching = false;
        this.refresh();
      }),
    );
    // What the agent is doing on the session's socket, for the calls of the answer under way.
    this.stops.push(this.chat.subscribeToSession(followed, () => this.refresh()));
    let unheard: (() => void) | undefined;
    this.stops.push(
      this.chat.state.subscribeWithSelector(
        ({ session }) => ({ session }),
        ({ session }) => {
          unheard?.();
          // The router took no answer for the call, as for one it no longer waits on, so its
          // card offers to answer again.
          unheard = session?.on("tool_approval_ignored", (event) => this.forget(text(event.frame, "tool_call_id")));
        },
      ),
      () => unheard?.(),
    );
    this.stops.push(
      followNetwork((gone) => {
        this.networkGone = gone;
        this.refresh();
      }),
    );
    if (options.startsImmediately ?? true) {
      this.open();
    }
  }

  send(question: string, options: AgentSessionResponseOptions): void {
    if (this.closed) {
      return;
    }
    const custom = {
      ...(options.uiAction ? { uiAction: options.uiAction } : {}),
      ...(options.audio ? { audio: options.audio } : {}),
    };
    this.start({
      kind: "message",
      messageId: randomUUID(),
      text: question,
      attachments: options.images ?? [],
      ...effortOf(options.reasoningEffort),
      ...(Object.keys(custom).length > 0 ? { custom } : {}),
    });
  }

  open(): void {
    if (!this.closed) {
      this.connect().catch(() => undefined);
    }
  }

  /** Stops the reply under way, as the kit's `stop` does. What was written so far stays. */
  interrupt(): void {
    if (this.closed || !isAnswering(this.state.getLatestValue().status)) {
      return;
    }
    const id = ++this.generation;
    this.activity = undefined;
    this.ignoresActivity = true;
    if (this.exchange?.state === "waiting") {
      this.exchange.state = "stopped";
    }
    const writing = this.writingReply;
    if (writing) {
      this.stopped.add(writing);
    }
    this.refresh();
    this.stopping = (async () => {
      try {
        await this.transport.stop();
      } catch (error) {
        this.stopFailed(id, writing, error);
      }
    })();
  }

  retry(): void {
    if (this.closed) {
      return;
    }
    const { failedSwitch, exchange } = this;
    if (failedSwitch) {
      this.failedSwitch = undefined;
      this.switchBranch(failedSwitch.message, failedSwitch.to);
      return;
    }
    if (this.failedLoad) {
      this.failedLoad = undefined;
      this.refresh();
      this.loadOlderMessages();
      return;
    }
    if (exchange?.hasFailed) {
      // Sent again under its id after it could not be, under a new one once the agent had it
      // and could not answer; the session is opened again first when it has to be.
      this.start(exchange.retryRequest(this.received));
      return;
    }
    const session = this.chat.state.getLatestValue().session;
    if (this.connection.kind === "failed" || (session && !isLive(session.state.getLatestValue()))) {
      this.open();
      return;
    }
    // An error asking again cannot help, as with no question to ask, is dismissed.
    if (this.error) {
      this.error = undefined;
      this.refresh();
    }
  }

  clearError(): void {
    if (this.failedSwitch) {
      this.failedSwitch = undefined;
    } else if (this.failedLoad) {
      this.failedLoad = undefined;
    } else {
      this.error = undefined;
      // A question that could not be sent is taken back with its error.
      if (this.exchange?.hasFailed) {
        this.exchange = undefined;
      }
    }
    this.refresh();
  }

  loadOlderMessages(): Promise<boolean> {
    if (this.loadingOlder) {
      return this.loadingOlder;
    }
    if (this.closed || !this.hasOlderMessages) {
      return Promise.resolve(true);
    }
    this.loadingOlder = this.transport
      .loadOlderMessages()
      .then(
        () => {
          // A load that worked, as one asked again after a failure, ends that failure.
          this.failedLoad = undefined;
          return true;
        },
        (error: unknown) => {
          if (!this.closed) {
            this.failedLoad = failureOf(error);
          }
          return false;
        },
      )
      .finally(() => {
        this.loadingOlder = undefined;
        this.refresh();
      });
    return this.loadingOlder;
  }

  decideTool(toolCallId: string, allowed: boolean): void {
    if (this.closed || !this.offered(toolCallId, "awaiting_approval") || !this.deciding(toolCallId)) {
      return;
    }
    this.answer(toolCallId, async () => {
      await this.connect();
      await this.chat.decide(toolCallId, { allowed });
      return true;
    });
  }

  connectTool(toolCallId: string): void {
    if (this.closed || this.decisions.get(toolCallId)?.isSending) {
      return;
    }
    // Only the page the agent's own reply names: a card is the app's to hand over, and anybody in
    // the channel can post a step with a page of their own under a real call's id.
    const page = signInPageOf(this.received, toolCallId);
    const signIn = this.signIn;
    if (!signIn || !page) {
      this.decisions.set(toolCallId, DECISION_FAILED);
      this.refresh();
      return;
    }
    this.deciding(toolCallId);
    this.answer(toolCallId, () => signIn(page));
  }

  declineToolAuthorization(toolCallId: string): void {
    if (this.closed || !this.offered(toolCallId, "awaiting_authorization") || !this.deciding(toolCallId)) {
      return;
    }
    this.answer(toolCallId, async () => {
      const session = await this.connect();
      session.declineLogin(toolCallId);
      return true;
    });
  }

  /**
   * Whether `reply` can be written again, as the kit offers it: a finished reply while the agent
   * is not answering, the latest one or any with a version mark.
   */
  canRegenerate(reply: AIMessage): boolean {
    const source = this.find(reply);
    if (!source || source.role !== "assistant" || source.isGenerating || !this.canAnswerAgain(source)) {
      return false;
    }
    return source.responseId !== undefined || this.received.findLast((message) => message.role === "assistant") === source;
  }

  /** Whether the person's `message` can be asked again, as the kit offers it: their latest, or any with a version mark. */
  canEdit(message: AIMessage): boolean {
    const source = this.find(message);
    if (!source || source.role !== "user" || !this.canAnswerAgain(source)) {
      return false;
    }
    return source.responseId !== undefined || this.received.findLast((one) => one.role === "user") === source;
  }

  regenerate(reply: AIMessage, options: Pick<AgentSessionResponseOptions, "reasoningEffort">): void {
    const index = this.received.findIndex((message) => message.id === reply.id);
    if (this.closed || index < 0 || !this.canRegenerate(reply)) {
      return;
    }
    const prompt = this.received
      .slice(0, index)
      .reverse()
      .find((message) => message.role === "user");
    this.start({
      kind: "regenerate",
      message: this.received[index],
      messageId: randomUUID(),
      text: prompt?.text ?? "",
      attachments: [],
      ...effortOf(options.reasoningEffort),
    });
  }

  edit(message: AIMessage, question: string, options: Pick<AgentSessionResponseOptions, "reasoningEffort">): void {
    const source = this.find(message);
    if (this.closed || !source || !this.canEdit(source)) {
      return;
    }
    this.start({
      kind: "edit",
      message: source,
      messageId: randomUUID(),
      text: question,
      attachments: [],
      ...effortOf(options.reasoningEffort),
    });
  }

  /**
   * Shows the previous or next version of `message`'s branch, as the kit's `switchBranch` does:
   * not while the agent answers or another switch is on its way, and shown as failed when it
   * fails or takes longer than half a minute.
   */
  switchBranch(message: AIMessage, to: "previous" | "next"): void {
    const source = this.find(message);
    const branch = source?.branch;
    if (
      this.closed ||
      !source ||
      !branch ||
      this.switching ||
      isAnswering(this.state.getLatestValue().status) ||
      (to === "previous" && branch.index <= 1)
    ) {
      return;
    }
    const switching = { controller: new AbortController(), message: source };
    this.switching = switching;
    this.failedSwitch = undefined;
    this.refresh();
    const timer = setTimeout(() => {
      if (this.closed || this.switching !== switching) {
        return;
      }
      this.switching = undefined;
      switching.controller.abort();
      this.failedSwitch = { failure: { message: "The other version didn't load in time", cause: undefined }, message: source, to };
      this.refresh();
    }, SWITCH_TIMEOUT_MS);
    void (async () => {
      try {
        await this.connect();
        await this.transport.switchBranch(source, to, switching.controller.signal);
      } catch (error) {
        if (this.closed || this.switching !== switching || isAbortError(error)) {
          return;
        }
        this.failedSwitch = { failure: this.failureOf(error), message: source, to };
      } finally {
        clearTimeout(timer);
        if (this.switching === switching) {
          this.switching = undefined;
          this.refresh();
        }
      }
    })();
  }

  close(): Promise<void> {
    if (this.closing) {
      return this.closing;
    }
    this.closed = true;
    this.clearReplyTimer();
    this.switching?.controller.abort();
    this.switching = undefined;
    this.closing = (async () => {
      for (const stop of this.stops.splice(0)) {
        stop();
      }
      // A session whose channel could not be read was handed to the chat but never opened by
      // it, so the chat's close lets go of nothing.
      const chatOpened = this.chat.state.getLatestValue().session !== undefined;
      // Ends the session, or detaches it, as `closeOnDispose` says (`release`).
      await this.chat.close();
      if (!chatOpened) {
        await this.releaseUnopened?.().catch(() => undefined);
      }
      publishChanged(this.state, { ...this.state.getLatestValue(), session: undefined, isSwitchingBranch: false });
    })();
    return this.closing;
  }

  async sessionOnCall(): Promise<Session> {
    if (this.closed) {
      throw new ConfigurationError("this conversation was closed, so there is no session to put on a call");
    }
    const session = await this.connect();
    if (!session.state.getLatestValue().isOnCall) {
      await session.voice.start();
    }
    return session;
  }

  async callLeft(): Promise<void> {
    const session = this.opened;
    if (!session?.state.getLatestValue().isOnCall) {
      return;
    }
    // A session that ended meanwhile has no call to stop.
    await session.voice.stop().catch(() => undefined);
  }

  /**
   * Opens the session through the chat, unless it is open with its socket going, and shows how
   * that goes in `connection`: a socket that dropped keeps it ready, as on Swift, until something
   * needs the session and opens it again. A session handed over unstarted (`attach` with
   * `start: false`) has its channel shown while its socket starts, and is ready once it has:
   * a question waits for it, so it is asked with the tools the start declares.
   */
  private connect(): Promise<Session> {
    const chatOpening = this.chat.session();
    if (chatOpening === this.chatOpening && this.connecting) {
      return this.connecting;
    }
    this.chatOpening = chatOpening;
    const opening = chatOpening.then(started);
    this.connecting = opening;
    this.connection = CONNECTING;
    this.refresh();
    opening.then(
      () => {
        if (this.connecting === opening && !this.closed) {
          this.connection = READY;
          this.refresh();
        }
      },
      (error: unknown) => {
        if (this.connecting === opening && !this.closed) {
          // Opened again by the next `connect`: a socket that would not start is started again.
          this.connecting = undefined;
          const failure = failureOf(error);
          const offline = this.networkGone || reachedNothing(error);
          this.connection = Object.freeze({
            kind: "failed",
            message: offline ? OFFLINE_MESSAGE : failure.message,
            cause: failure.cause,
            isOffline: offline,
          });
          this.refresh();
        }
      },
    );
    return opening;
  }

  /** Asks what `request` asks, as the kit's controller starts an exchange. */
  private start(request: Request): void {
    const id = ++this.generation;
    this.switching?.controller.abort();
    this.switching = undefined;
    this.failedSwitch = undefined;
    this.failedLoad = undefined;
    this.error = undefined;
    this.activity = undefined;
    this.ignoresActivity = false;
    this.stopped = new Set();
    this.clearReplyTimer();
    const exchange = new Exchange(id, request, this.received);
    this.exchange = exchange;
    // Opened at once when it is not, as the question shows, while a stop still under way lands.
    this.connect().catch(() => undefined);
    this.refresh();
    const previousStop = this.stopping;
    void (async () => {
      await previousStop;
      if (this.closed) {
        return;
      }
      try {
        await this.connect();
        if (exchange.state === "stopped") {
          // Stopped while the session opened: the question was never sent, so there is no reply
          // to stop, and none is waited for.
          if (this.exchange === exchange) {
            this.exchange = undefined;
            this.refresh();
          }
          return;
        }
        exchange.isOut = true;
        await this.transport.send(request);
        this.requestSent(id);
      } catch (error) {
        this.requestFailed(id, error);
      }
    })();
  }

  private receiveMessages(messages: readonly AIMessage[]): void {
    this.received = messages;
    const { exchange } = this;
    // What shows before the question goes out, such as a listed conversation's history arriving
    // after it was asked, answers none of it.
    if (exchange && (this.switching || !exchange.isOut)) {
      for (const message of messages) {
        exchange.known.add(message.id);
      }
    }
    const reply = exchange?.reply(messages);
    if (exchange && reply) {
      this.receiveReply(reply, exchange);
    }
    // An answer shows on its way until the call it answers no longer waits for the person.
    if (this.decisions.size > 0) {
      const waiting = new Set<string>();
      for (const message of messages) {
        for (const part of message.parts) {
          if (part.type === "tool" && waitsForPerson(part.call.status)) {
            waiting.add(part.call.id);
          }
        }
      }
      for (const id of [...this.decisions.keys()]) {
        if (!waiting.has(id)) {
          this.decisions.delete(id);
        }
      }
    }
    this.refresh();
  }

  private receiveActivity(activity: AgentTransportActivity | undefined): void {
    if (!activity) {
      this.ignoresActivity = false;
      this.activity = undefined;
      if (this.exchange?.state === "waiting") {
        this.waitForReply(this.exchange.id);
      }
      this.refresh();
      return;
    }
    if (this.ignoresActivity) {
      return;
    }
    this.activity = activity;
    if (activity.state === AGENT_ACTIVITY_STATES.error) {
      this.agentCouldNotAnswer();
    } else {
      this.clearReplyTimer();
    }
    this.refresh();
  }

  private receiveReply(reply: AIMessage, exchange: Exchange): void {
    if (exchange.state === "stopped") {
      if (reply.isGenerating) {
        this.stopped.add(reply.id);
      }
      this.exchange = undefined;
    } else if (!hasEmptyContent(reply) || !reply.isGenerating) {
      this.exchange = undefined;
      this.clearReplyTimer();
      if (exchange.hasFailed) {
        this.error = undefined;
        this.stopped.delete(reply.id);
      }
    }
  }

  private requestSent(id: number): void {
    const { exchange } = this;
    if (this.closed || exchange?.id !== id || exchange.state !== "waiting" || this.activity) {
      return;
    }
    this.waitForReply(id);
  }

  private requestFailed(id: number, error: unknown): void {
    const { exchange } = this;
    if (this.closed || exchange?.id !== id || exchange.hasFailed) {
      return;
    }
    if (isAbortError(error)) {
      this.exchange = undefined;
    } else {
      exchange.state = "failed";
      this.error = this.failureOf(error);
    }
    this.refresh();
  }

  private stopFailed(id: number, writing: string | undefined, error: unknown): void {
    if (this.closed || id !== this.generation || isAbortError(error)) {
      return;
    }
    if (writing) {
      this.stopped.delete(writing);
    }
    const { exchange } = this;
    if (exchange?.state === "stopped") {
      exchange.state = "waiting";
      this.waitForReply(exchange.id);
    }
    this.ignoresActivity = false;
    this.refresh();
  }

  /**
   * The agent could not write its reply, or did not start it in time: the question is
   * unanswered, and asking again asks it as a new question, under a new request id.
   */
  private agentCouldNotAnswer(): void {
    const writing = this.writingReply;
    if (writing) {
      this.stopped.add(writing);
    }
    const request = this.exchange ? undefined : this.answerAgainRequest();
    if (request) {
      this.exchange = new Exchange(++this.generation, request, this.received);
    }
    if (this.exchange) {
      this.exchange.state = "unanswered";
    }
    this.clearReplyTimer();
    this.error = { message: COULD_NOT_ANSWER, cause: undefined };
  }

  /** What asks the agent again for the latest reply, or the latest question, when no question of this device's failed. */
  private answerAgainRequest(): Request | undefined {
    const last = this.received.at(-1);
    if (!last) {
      return undefined;
    }
    if (last.role !== "user") {
      const index = this.received.length - 1;
      const prompt = this.received
        .slice(0, index)
        .reverse()
        .find((message) => message.role === "user");
      return { kind: "regenerate", message: last, messageId: randomUUID(), text: prompt?.text ?? "", attachments: [] };
    }
    return { kind: "regenerate", messageId: randomUUID(), text: last.text, attachments: [] };
  }

  private waitForReply(id: number): void {
    this.clearReplyTimer();
    const timeout = this.replyTimeoutMs;
    if (timeout === null || !Number.isFinite(timeout) || timeout > MAX_TIMEOUT_MS) {
      return;
    }
    this.replyTimer = setTimeout(() => {
      this.replyTimer = undefined;
      const { exchange } = this;
      if (this.closed || exchange?.id !== id || exchange.state !== "waiting") {
        return;
      }
      this.agentCouldNotAnswer();
      this.refresh();
    }, Math.max(timeout, 0));
  }

  private clearReplyTimer(): void {
    if (this.replyTimer !== undefined) {
      clearTimeout(this.replyTimer);
    }
    this.replyTimer = undefined;
  }

  /** The reply being written, as the channel last showed it. */
  private get writingReply(): string | undefined {
    const last = this.received.at(-1);
    return last && last.role !== "user" && last.isGenerating ? last.id : undefined;
  }

  /** The message the transport fed under the id of `message`, which may be one shown with answers laid over it. */
  private find(message: AIMessage): AIMessage | undefined {
    return this.received.find((one) => one.id === message.id);
  }

  /**
   * Whether `message` can be answered again: the agent is not answering, nor switching it, and the
   * conversation is kept, as an incognito session's is not, so it has versions to go through.
   */
  private canAnswerAgain(message: AIMessage): boolean {
    const keeps = this.opened === undefined || this.opened.conversationId !== "";
    return keeps && !this.closed && !isAnswering(this.state.getLatestValue().status) && this.switching?.message.id !== message.id;
  }

  /**
   * Whether the agent's own reply asks the person to answer call `id`, as `status` says: only a
   * card that offers the answer, which `asksPerson` decided, can be answered. A step somebody
   * else posted under the call's id offers nothing, and is passed over.
   */
  private offered(id: string, status: "awaiting_approval" | "awaiting_authorization"): boolean {
    return this.received.some((message) =>
      message.parts.some(
        (part) =>
          part.type === "tool" &&
          part.call.id === id &&
          part.call.status === status &&
          (status === "awaiting_approval" ? part.call.approval : part.call.authorization) !== undefined,
      ),
    );
  }

  /** Starts sending an answer to call `id`, unless one is on its way already. */
  private deciding(id: string): boolean {
    if (this.decisions.get(id)?.isSending) {
      return false;
    }
    this.decisions.set(id, SENDING);
    this.refresh();
    return true;
  }

  /** Forgets the answer to call `id`: the router ignored it, or the person backed out. */
  private forget(id: string): void {
    if (this.decisions.delete(id)) {
      this.refresh();
    }
  }

  /**
   * Sends the person's answer to call `id` with `work`, which says whether it went: one that did
   * not, such as a sign-in the person backed out of, is forgotten, so they can answer again. One
   * that went shows on its way until the conversation shows the call carried on.
   */
  private answer(id: string, work: () => Promise<boolean>): void {
    void (async () => {
      try {
        if (!(await work())) {
          this.forget(id);
        }
      } catch {
        if (!this.closed) {
          this.decisions.set(id, DECISION_FAILED);
          this.refresh();
        }
      }
    })();
  }

  /** When call `id` began: when it was first seen, less how long it had run by then. */
  private began(id: string, status: AIToolCallStatus, durationMs: number | undefined): number | undefined {
    const known = this.startedAt.get(id);
    if (known !== undefined) {
      return known;
    }
    if (isFinished(status)) {
      return undefined;
    }
    const start = Date.now() - (durationMs ?? 0);
    this.startedAt.set(id, start);
    return start;
  }

  /** Why something failed, for a person: the connection's words when the session could not open. */
  private failureOf(error: unknown): Failure {
    const failure = failureOf(error);
    const { connection } = this;
    if (connection.kind === "failed" && connection.cause === failure.cause) {
      return { message: connection.message, cause: failure.cause };
    }
    return reachedNothing(error) ? { message: OFFLINE_MESSAGE, cause: failure.cause } : failure;
  }

  /** Publishes what the conversation shows now, as one frozen value, unless nothing in it moved. */
  private refresh(): void {
    if (this.batching || this.closed) {
      return;
    }
    const current = this.state.getLatestValue();
    const exchange = this.exchange;
    const hidden = exchange?.state === "waiting" ? exchange.hiddenIn(this.received) : undefined;
    const shown = this.received
      .filter((message) => !hidden?.has(message.id) && !(this.stopped.has(message.id) && hasEmptyContent(message)))
      .map((message) => this.overlay(message));
    const status = this.currentStatus(shown);
    const pending = this.pendingMessage();
    if (pending) {
      shown.push(pending);
    }
    const messages = sameItems(shown, current.messages) ? current.messages : Object.freeze(shown);
    const session = this.chat.state.getLatestValue().session;
    const sessionState = session?.state.getLatestValue();
    const calls = sessionState ? activeToolCalls(sessionState, this.startedAt, this.made, Date.now()) : NO_CALLS;
    const isOffline =
      this.networkGone ||
      sessionState?.connection.kind === "offline" ||
      (this.connection.kind === "failed" && this.connection.isOffline);
    publishChanged(this.state, {
      connection: this.connection,
      messages,
      hasMessages: messages.length > 0,
      status: sameStatus(status, current.status) ? current.status : status,
      hasOlderMessages: this.hasOlderMessages,
      isOffline,
      activeToolCalls: sameItems(calls, current.activeToolCalls) ? current.activeToolCalls : Object.freeze(calls),
      session,
      isSwitchingBranch: this.switching !== undefined,
      ratings: current.ratings,
    });
  }

  /** What the agent is doing about the latest question, as the kit's controller reads it. */
  private currentStatus(messages: readonly AIMessage[]): ThinkingStatus {
    const activity = this.activity;
    const label =
      activity?.state === AGENT_ACTIVITY_STATES.checkingExternalSources ? (activity.text ?? CHECKING_SOURCES) : undefined;
    if (this.exchange?.state === "waiting") {
      return thinking(label);
    }
    const last = messages.at(-1);
    if (last && last.role !== "user" && last.isGenerating && !this.stopped.has(last.id)) {
      return hasEmptyContent(last) ? thinking(label) : STREAMING;
    }
    if (activity && activity.state !== AGENT_ACTIVITY_STATES.error && (!last || last.role === "user")) {
      return thinking(label);
    }
    if (this.failedSwitch) {
      return failed(this.failedSwitch.failure, true);
    }
    if (this.failedLoad) {
      return failed(this.failedLoad, true);
    }
    if (this.error) {
      // Asking again helps a question that failed; an error with nothing to ask again is dismissed.
      return failed(this.error, this.exchange?.hasFailed === true);
    }
    return IDLE;
  }

  /** The question on its way, shown last under the same id until the conversation shows it. */
  private pendingMessage(): AIMessage | undefined {
    const exchange = this.exchange;
    const pending = exchange?.shownPending;
    if (!exchange || !pending || exchange.hasMessageArrived(this.received)) {
      return undefined;
    }
    if (this.pendingShown?.exchange === exchange) {
      return this.pendingShown.message;
    }
    const message: AIMessage = Object.freeze({
      id: PENDING_MESSAGE_ID,
      role: "user",
      text: pending.text,
      isGenerating: false,
      isPending: true,
      parts: Object.freeze(pending.text ? [Object.freeze({ type: "text", text: pending.text } as const)] : []),
      attachments: pending.attachments,
      responseId: undefined,
      branch: undefined,
      resentFrom: undefined,
      createdAt: new Date(exchange.at),
    });
    this.pendingShown = { exchange, message };
    return message;
  }

  /** `message` with each answer on its way, or failed, on its call's card, and stopped once the person stopped it. */
  private overlay(message: AIMessage): AIMessage {
    const halted = message.isGenerating && this.stopped.has(message.id);
    let key = halted ? "stopped" : "";
    for (const part of message.parts) {
      const decision = part.type === "tool" ? this.decisions.get(part.call.id) : undefined;
      if (decision && part.type === "tool") {
        key += `|${part.call.id}:${decision.isSending ? "sending" : ""}${decision.failed ? "failed" : ""}`;
      }
    }
    if (!key) {
      return message;
    }
    const known = this.overlaid.get(message);
    if (known?.key === key) {
      return known.message;
    }
    const parts = message.parts.map((part): MessagePart => {
      const decision = part.type === "tool" ? this.decisions.get(part.call.id) : undefined;
      if (!decision || part.type !== "tool") {
        return part;
      }
      const { call } = part;
      return Object.freeze({
        type: "tool",
        call: Object.freeze({
          ...call,
          approval: call.approval && Object.freeze({ ...call.approval, ...decision }),
          authorization: call.authorization && Object.freeze({ ...call.authorization, ...decision }),
        }),
      });
    });
    const made: AIMessage = Object.freeze({ ...message, parts: Object.freeze(parts), ...(halted ? { isGenerating: false } : {}) });
    this.overlaid.set(message, { key, message: made });
    return made;
  }
}

/**
 * One question to the agent and its answer, as the kit's `AIConversationExchange` keeps it: the
 * messages it replaces while it is answered again, the question shown until the conversation
 * shows it, and how asking again goes after it failed.
 */
class Exchange {
  state: "waiting" | "stopped" | "failed" | "unanswered" = "waiting";
  /** The messages there were when it was asked: a newer one is its question, or its reply. */
  readonly known: Set<string>;
  /** When it was asked, on this device's clock. */
  readonly at = Date.now();
  /** Whether it is on its way to the router, or went: a reply can only follow that. */
  isOut = false;
  readonly pending: { readonly text: string; readonly attachments: readonly MessageAttachment[] } | undefined;
  /** The messages a regenerate or an edit answers again, from its message to the end, as they were. */
  private readonly replaced: Map<string, AIMessage>;
  /** Of those, the ones up to the next question, which its new reply can be written over. */
  private readonly rewritable: Set<string> | undefined;
  /** Where its message stood, by the one before it, so its replies are known by where they show. */
  private readonly target: { readonly before: string | undefined; readonly index: number } | undefined;

  constructor(
    readonly id: number,
    readonly request: Request,
    conversation: readonly AIMessage[],
  ) {
    this.known = new Set(conversation.map((message) => message.id));
    const target = request.message ? conversation.findIndex((message) => message.id === request.message?.id) : -1;
    this.replaced = new Map(
      target >= 0 && (request.kind === "regenerate" || request.kind === "edit")
        ? conversation.slice(target).map((message) => [message.id, message])
        : [],
    );
    const nextQuestion = conversation.findIndex((message, index) => target >= 0 && index > target && message.role === "user");
    this.target = this.replaced.size > 0 ? { before: conversation[target - 1]?.id, index: target } : undefined;
    this.rewritable = new Set([...this.replaced.keys()].slice(0, nextQuestion >= 0 ? nextQuestion - target : undefined));
    if (request.kind === "regenerate") {
      this.pending = undefined;
    } else {
      const edited = request.kind === "edit" ? (request.message?.attachments ?? []) : [];
      this.pending = Object.freeze({
        text: request.text,
        attachments: Object.freeze([...edited, ...attachmentsOf(request)]),
      });
    }
  }

  get hasFailed(): boolean {
    return this.state === "failed" || this.state === "unanswered";
  }

  /** The question to show while it is on its way, or kept when it could not be sent. */
  get shownPending(): Exchange["pending"] {
    return this.state === "waiting" || this.request.kind === "message" ? this.pending : undefined;
  }

  /** The messages hidden while it is answered: what it replaces, and anything shown after where its message was. */
  hiddenIn(conversation: readonly AIMessage[]): ReadonlySet<string> {
    if (!this.target) {
      return new Set(this.replaced.keys());
    }
    const from = this.targetIndexIn(conversation);
    return new Set([...this.replaced.keys(), ...conversation.slice(from).map(({ id }) => id)]);
  }

  /** Its reply, once the conversation shows it: a new message of the agent's, or one it replaces written anew. */
  reply(conversation: readonly AIMessage[]): AIMessage | undefined {
    const index = conversation.length - 1;
    const last = conversation[index];
    if (!last || last.role === "user" || last.resentFrom !== undefined) {
      return undefined;
    }
    const original = (this.rewritable?.has(last.id) ?? true) ? this.replaced.get(last.id) : undefined;
    if (original) {
      return isRewritten(last, original) ? last : undefined;
    }
    if (this.known.has(last.id)) {
      return undefined;
    }
    if (!this.target) {
      return last;
    }
    const target = this.targetIndexIn(conversation);
    return (this.request.kind === "edit" ? index > target : index >= target) ? last : undefined;
  }

  /**
   * Whether the conversation shows its question: under its request id, which the router stores
   * the person's message under, or as a new message of the person's after the known ones.
   */
  hasMessageArrived(conversation: readonly AIMessage[]): boolean {
    if (conversation.some((message) => message.id === this.request.messageId)) {
      return true;
    }
    let lastKnown = -1;
    conversation.forEach((message, index) => {
      if (this.known.has(message.id)) {
        lastKnown = index;
      }
    });
    return conversation.slice(lastKnown + 1).some((message) => message.role === "user" && message.resentFrom === undefined);
  }

  /**
   * What asking again sends: the same request, under the same id, after it could not be sent;
   * once the agent had it and could not answer, a new question under a new id, or, once its
   * question shows, a regenerate without a message, which the transport asks as a new question.
   */
  retryRequest(conversation: readonly AIMessage[]): Request {
    if (this.state !== "unanswered") {
      return this.request;
    }
    if (this.request.kind === "message" && this.hasMessageArrived(conversation)) {
      // The transport asks it with what the question went out with: its photos, its voice note,
      // what the person did in a reply's UI and the effort.
      return { kind: "regenerate", messageId: randomUUID(), text: this.request.text, attachments: [] };
    }
    return { ...this.request, messageId: randomUUID() };
  }

  private targetIndexIn(conversation: readonly AIMessage[]): number {
    if (!this.target) {
      return -1;
    }
    const { before, index } = this.target;
    if (before === undefined) {
      return 0;
    }
    const at = conversation.findIndex((message) => message.id === before);
    return at >= 0 ? at + 1 : index;
  }
}

/**
 * `session`, with its socket started when it was handed over unstarted (`attach` with
 * `start: false`). One opened with `watch: false` has no socket to start and is as it is.
 */
async function started(session: Session): Promise<Session> {
  const { connection } = session.state.getLatestValue();
  if (connection.kind === "disconnected" && connection.reason === "unwatched") {
    try {
      await session.start();
    } catch (error) {
      if (!(error instanceof ConfigurationError)) {
        throw error;
      }
    }
  }
  return session;
}

/** What a conversation reads of its session's state for the calls of the answer under way. */
const followed =({ turns, toolCalls, activity, connection }: SessionState) => ({ turns, toolCalls, activity, connection });

/** A reply with nothing in it yet. */
function hasEmptyContent(message: AIMessage): boolean {
  return message.role !== "user" && message.text === "" && message.parts.length === 0 && message.attachments.length === 0;
}

/** Whether a reply that was there is written anew: generating again, or changed. */
function isRewritten(message: AIMessage, original: AIMessage): boolean {
  if (message === original) {
    return false;
  }
  return (
    (message.isGenerating && !original.isGenerating) ||
    message.text !== original.text ||
    JSON.stringify(message.parts) !== JSON.stringify(original.parts) ||
    JSON.stringify(message.attachments) !== JSON.stringify(original.attachments)
  );
}

/** The photos and voice note a question goes out with, as its message shows them. */
function attachmentsOf(request: Request): MessageAttachment[] {
  const images = (request.attachments as readonly ImageSource[]).map((image) =>
    Object.freeze({ kind: "image" as const, url: image.url, name: undefined, size: undefined, mimeType: undefined, extraData: {} }),
  );
  const audio = request.custom?.["audio"] as AudioSource | undefined;
  return audio
    ? [...images, Object.freeze({ kind: "audio" as const, url: audio.url, name: undefined, size: undefined, mimeType: undefined, extraData: {} })]
    : images;
}

/** The composer option a reasoning effort travels as. */
function effortOf(effort: string | undefined): Pick<Request, "chatOption"> {
  return effort ? { chatOption: { id: effort } } : {};
}

function thinking(label: string | undefined): ThinkingStatus {
  return Object.freeze({ kind: "thinking", label });
}

function failed({ message, cause }: Failure, canRetry: boolean): ThinkingStatus {
  return Object.freeze({ kind: "error", message, cause, canRetry });
}

function sameStatus(a: ThinkingStatus, b: ThinkingStatus): boolean {
  if (a.kind !== b.kind) {
    return false;
  }
  if (a.kind === "thinking" && b.kind === "thinking") {
    return a.label === b.label;
  }
  if (a.kind === "error" && b.kind === "error") {
    return a.message === b.message && a.cause === b.cause && a.canRetry === b.canRetry;
  }
  return true;
}

function failureOf(error: unknown): Failure {
  const cause = error instanceof Error ? error : new Error(String(error));
  return { message: cause.message, cause };
}

/** Whether a request never reached the router: the device's network, or the router, could not be reached. */
function reachedNothing(error: unknown): boolean {
  return error instanceof RouterError && error.status === 0;
}

function isAbortError(error: unknown): boolean {
  return (error as { name?: unknown } | undefined)?.name === "AbortError";
}

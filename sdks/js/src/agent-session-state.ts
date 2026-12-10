import { StateStore } from "@stream-io/state-store";

import { LiveDriver, type LiveSource } from "./agent-session-live.js";
import { ConfigurationError } from "./errors/index.js";
import type { AgentHandle } from "./handle.js";
import type { AudioSource, ImageSource, UIAction } from "./responses.js";
import type { AttachOptions, Session } from "./session.js";
import type { CreateSessionOptions } from "./sessions.js";
import type { Tools } from "./tools.js";

/**
 * A conversation with an agent as a screen shows it, the counterpart of `AgentSessionState` in
 * Swift's `StreamAgentsCore` and Kotlin's `stream-agents-android-ui`: what Stream Agents' React
 * components (`@stream-io/stream-agents-react`) read, and what an app's own views read too.
 *
 * The names follow Swift's, but for the tool call's: `ToolCall`, `ToolCallStatus` and
 * `ToolApproval` are already this package's (a session's socket state, and a tool's own
 * question), so a reply's tool call is an `AIToolCall`, as its message is an `AIMessage`.
 */

/** Who wrote an `AIMessage`. */
export type MessageRole = "user" | "assistant";

/** What a message carries besides its text: a photo, an audio note, a video or a file. */
export type MessageAttachment = {
  readonly kind: "image" | "audio" | "video" | "file";
  /** Where it is: a web URL, or a data or object URL of something the device holds. */
  readonly url: string | undefined;
  readonly name: string | undefined;
  /** Its size, in bytes. */
  readonly size: number | undefined;
  /** Its media type, such as `application/pdf`. */
  readonly mimeType: string | undefined;
  /** What else Stream Chat keeps for it. */
  readonly extraData: Readonly<Record<string, unknown>>;
};

/**
 * Where a tool call is, as a reply shows it. A status the router added after this SDK shipped
 * is kept as it came and counts as still running, so a `switch` on it needs a `default`. A call
 * waiting for its device to run it (`awaiting_client`) is, for the person, `running`.
 */
export type AIToolCallStatus =
  | "running"
  | "awaiting_approval"
  | "awaiting_authorization"
  | "completed"
  | "failed"
  | "cancelled"
  | (string & {});

/**
 * A tool's question to the person before its call runs, for an approval card. `isSending` is
 * true while their answer is on its way, and `failed` once it could not be sent, so they can
 * answer again. Only on the agent's own reply, and only for the person the step waits for.
 */
export type AIToolApproval = {
  /** The call's id, which `decideTool` answers. */
  readonly id: string;
  readonly title: string;
  readonly message: string;
  /** The model's own words for why it wants the call. */
  readonly reason: string | undefined;
  /** The router's label for the button that allows it, or undefined for the view's own. */
  readonly allowTitle: string | undefined;
  /** The router's label for the button that declines it, or undefined for the view's own. */
  readonly declineTitle: string | undefined;
  /** How the person answered, once the reply says they did. An open set. */
  readonly decision: "allowed" | "declined" | (string & {}) | undefined;
  readonly isSending: boolean;
  readonly failed: boolean;
};

/**
 * A sign-in a connector's call waits for, for a card that offers it. Only on the agent's own
 * reply, and only for the person the step waits for: `connectTool` opens the page that reply
 * names, never one a card hands it.
 */
export type AIToolAuthorization = {
  /** The call's id, which `connectTool` and `declineToolAuthorization` answer. */
  readonly id: string;
  readonly title: string;
  /** The connector's name for people, such as `GitHub`, else its id, such as `github`, when the router gives either. */
  readonly providerName: string | undefined;
  readonly message: string;
  /** The page to sign in at, or undefined while the reply shows none. */
  readonly url: string | undefined;
  /** The router's label for the connect button, or undefined for the view's own. */
  readonly connectTitle: string | undefined;
  /** The router's label for the decline button, or undefined for the view's own. */
  readonly declineTitle: string | undefined;
  /** How the sign-in ended, once it did: `connected`, `declined`, `expired` or `failed`. An open set. */
  readonly status: string | undefined;
  readonly isSending: boolean;
  readonly failed: boolean;
  /** Whether a sign-in that expired or failed can be started again: `retryToolAuthorization`. */
  readonly canRetry: boolean;
};

/**
 * A tool call, as a reply's part or while the agent works on an answer
 * (`AgentSessionStateValue.activeToolCalls`).
 */
export type AIToolCall = {
  readonly id: string;
  /** The tool's name. */
  readonly name: string;
  /** What to call it for a person: the title its tool was declared with, or its name in words. */
  readonly title: string;
  readonly status: AIToolCallStatus;
  /** More about it, such as how it is going. */
  readonly detail: string | undefined;
  /** When it began, as this device saw it, in milliseconds since the epoch. */
  readonly startedAt: number | undefined;
  /** How long it took once it ended, or how long it had run when last reported. */
  readonly durationMs: number | undefined;
  /** Who runs it: the agent's backend (`server`) or a device (`client`). An open set. */
  readonly executor: "server" | "client" | (string & {});
  readonly approval: AIToolApproval | undefined;
  readonly authorization: AIToolAuthorization | undefined;
};

/** A round of the model's thinking on a reply. */
export type ReasoningPart = {
  readonly type: "reasoning";
  /** `r1`, `r2` and on, numbered across the reply. */
  readonly id: string;
  /** The thinking: whole once the live updates brought it, else the reply's own excerpt. */
  readonly text: string;
  /** A one-line summary, once the round is done. */
  readonly summary: string | undefined;
  readonly isStreaming: boolean;
  /** How long the model thought, once it is done. */
  readonly durationMs: number | undefined;
};

/** A tool call the reply made, in the order it made it. */
export type ToolPart = { readonly type: "tool"; readonly call: AIToolCall };

/** The reply's text, in Markdown. */
export type TextPart = { readonly type: "text"; readonly text: string };

/** The interactive UI the agent wrote for the reply. */
export type UIPart = {
  readonly type: "ui";
  /** `openui` or `a2ui`. An open set. */
  readonly format: string;
  /** A program's text as it is, or JSON as JSON text. */
  readonly content: string;
  /** Whether the agent is still writing it. */
  readonly isStreaming: boolean;
  readonly version: string | undefined;
};

/** A page the reply cites, such as a search result: only an `http` or `https` one. */
export type SourcePart = {
  readonly type: "source";
  readonly id: string;
  readonly title: string;
  readonly url: string;
  /** What the reply took from it. */
  readonly citation: string | undefined;
};

/**
 * A step of the reply this SDK does not read, such as an attachment kind `ai_*` added after it
 * shipped: kept with its fields, for a view of the app's own.
 */
export type OtherPart = {
  readonly type: "other";
  readonly id: string;
  /** The attachment's type, such as `ai_citation`. */
  readonly kind: string;
  readonly payload: Readonly<Record<string, unknown>>;
};

/**
 * One part of an `AIMessage`, in the order the reply has them: its rounds of thinking, tool
 * calls and other steps, then its text, its UI and the sources it cites. A union that can grow,
 * so a `switch` on `type` needs a `default`.
 */
export type MessagePart = ReasoningPart | ToolPart | TextPart | UIPart | SourcePart | OtherPart;

/**
 * Which version of a message shows, when the reply was written again (`reply`) or the person's
 * question edited (`question`). `index` runs from 1 to `count`; `switchBranch` shows another.
 */
export type MessageBranch = {
  readonly index: number;
  readonly count: number;
  readonly of: "reply" | "question";
};

/** How the person rated a reply. */
export type MessageRating = "positive" | "negative";

/** One message of an `AgentSessionState`'s conversation. */
export type AIMessage = {
  /** What a list keys the message by. */
  readonly id: string;
  readonly role: MessageRole;
  readonly text: string;
  /** Whether the agent is still writing it. */
  readonly isGenerating: boolean;
  /**
   * Whether it is the person's question on its way, shown until its channel has it. Every
   * question shows under the same id while it is on its way.
   */
  readonly isPending: boolean;
  readonly parts: readonly MessagePart[];
  readonly attachments: readonly MessageAttachment[];
  /** The agent response it belongs to, which branches go through. */
  readonly responseId: string | undefined;
  /** Which of its versions it is, when it has several. */
  readonly branch: MessageBranch | undefined;
  /** The id of the message it copies, when the router sent it again bringing a version back. */
  readonly resentFrom: string | undefined;
  readonly createdAt: Date | undefined;
};

/**
 * What the agent is doing about the latest question, for an indicator. A union that can grow,
 * so a `switch` on `kind` needs a `default`.
 *
 * - `thinking`: the agent works on the answer before any of it shows; `label` says on what,
 *   such as "Working on web search".
 * - `streaming`: the reply is being written.
 * - `error`: the question did not get through, or the agent could not answer it. `canRetry`
 *   says whether asking again can help: a question that failed to send is sent again as it was,
 *   and one the agent could not answer, or did not start answering in time, is asked again as
 *   a new question. An error with nothing to ask again is only dismissed.
 */
export type ThinkingStatus =
  | { readonly kind: "idle" }
  | { readonly kind: "thinking"; readonly label: string | undefined }
  | { readonly kind: "streaming" }
  | { readonly kind: "error"; readonly message: string; readonly cause: Error | undefined; readonly canRetry: boolean };

/**
 * Where an `AgentSessionState` is with its session. A union that can grow, so a `switch` on
 * `kind` needs a `default`.
 *
 * - `idle`: nothing is open yet; the first question, `open()` or voice opens the session.
 * - `failed`: the session could not be opened. `message` is for a person, `isOffline` says the
 *   device could not reach the network, and `retry()` tries again.
 */
export type SessionConnectionState =
  | { readonly kind: "idle" }
  | { readonly kind: "connecting" }
  | { readonly kind: "ready" }
  | { readonly kind: "failed"; readonly message: string; readonly cause: Error | undefined; readonly isOffline: boolean };

/** What an `AgentSessionState` shows: `state.state`. */
export type AgentSessionStateValue = {
  readonly connection: SessionConnectionState;
  /**
   * The conversation, oldest first: the question being sent last (`isPending`), and each tool
   * call's answer on its way, or failed, on its card. While a reply is written again, or an
   * edited question answered again, what it replaces is left out until the new reply starts.
   */
  readonly messages: readonly AIMessage[];
  /** Whether the conversation has any message. */
  readonly hasMessages: boolean;
  readonly status: ThinkingStatus;
  /** Whether the channel holds messages before the oldest one loaded: `loadOlderMessages()`. */
  readonly hasOlderMessages: boolean;
  /** Whether the device lost the network, or the session failed for want of it. */
  readonly isOffline: boolean;
  /**
   * The tool calls of the answer the agent is working on, every one since the person last
   * spoke, before they show on its reply: all of them until the agent starts to talk; then only
   * those running, waiting on the person, or failed; none once the answer is done.
   */
  readonly activeToolCalls: readonly AIToolCall[];
  /** The session, once it is open. */
  readonly session: Session | undefined;
  /** Whether another version of a message is on its way (`switchBranch`). */
  readonly isSwitchingBranch: boolean;
  /** How the person rated replies on this device, by the reply's id. */
  readonly ratings: Readonly<Record<string, MessageRating>>;
};

/**
 * Opens the session an `AgentSessionState` follows, and opens it again when it could not be or
 * its socket stopped for good. `sessionId` is the conversation to carry on, once there is one:
 * attach to it (`agent.sessions.attach`) rather than creating another, or the conversation shown
 * starts over.
 */
export type CreateAgentSession = (sessionId: string | undefined) => Promise<Session>;

/** What an `AgentSessionState` is made with. */
export type AgentSessionStateOptions = {
  /**
   * The conversation to carry on, by its session's id, when made from an agent: the session is
   * attached rather than created. Undefined starts a new one.
   */
  sessionId?: string | undefined;
  /** The app's tools, which a session made from an agent is opened with. */
  tools?: Tools | undefined;
  /** What a session made from an agent is created with beside `tools`, such as `{ incognito: true }`. */
  session?: Omit<CreateSessionOptions, "tools"> | undefined;
  /**
   * Whether `close()` ends the session. False detaches it instead, for a conversation the person
   * comes back to. True by default, false for `fromSession`.
   */
  closeOnDispose?: boolean | undefined;
  /**
   * Whether the session opens at once. False leaves `connection` `idle` until the first
   * question, `open()`, or voice opens it. True by default.
   */
  startsImmediately?: boolean | undefined;
  /**
   * Opens a connector's sign-in page and says whether the person signed in, such as a popup
   * that comes back to the session's `returnUrl`. Without it, a sign-in fails on its card. The
   * page carries its handoff token in its fragment (`#handoff_token=`), which no server sees: a
   * native app's web authentication session opens it as it is, and a page's popup hands the
   * token to the launch page once that asks for it. False takes the answer back, so the card
   * offers it again.
   */
  signIn?: ((url: string) => Promise<boolean>) | undefined;
  /** How many of the channel's messages are read at a time. */
  pageSize?: number | undefined;
  /**
   * How long, once the agent has a question, it may take to start its reply or say what it is
   * doing before the question shows as failed, in milliseconds. Five minutes by default; null
   * waits as long as it takes.
   */
  replyTimeoutMs?: number | null | undefined;
};

/** What a question is asked with beside its text. */
export type AgentSessionResponseOptions = {
  /** Photos for the model, such as data URIs of shrunk pictures. */
  images?: readonly ImageSource[] | undefined;
  /** A voice note for the model to answer, such as a data URI of a recording: the text may then be empty. */
  audio?: AudioSource | undefined;
  /** How long the model may think first, one of the efforts the session's model accepts. */
  reasoningEffort?: string | undefined;
  /** What the person did in the UI an earlier reply showed, which the text says in their words. */
  uiAction?: UIAction | undefined;
};

/** What a preview shows and how it answers: `AgentSessionState.preview`. */
export type AgentSessionPreviewOptions = {
  messages?: readonly AIMessage[] | undefined;
  status?: ThinkingStatus | undefined;
  activeToolCalls?: readonly AIToolCall[] | undefined;
  connection?: SessionConnectionState | undefined;
  isOffline?: boolean | undefined;
  /**
   * How the agent answers a question: its reply is written a word at a time after a moment's
   * thinking, and `interrupt()` stops it. Null answers nothing.
   */
  reply?: ((question: string) => Promise<string>) | null | undefined;
};

/**
 * A conversation with an agent as a screen shows it: its messages, what the agent is doing,
 * whether the session is open and the device online, and the tool calls of the answer under way.
 * It opens the session itself and follows it: the Stream Chat channel the conversation is kept
 * in, or, for an incognito session, its socket. Import `@stream-io/stream-agents/chat` once.
 *
 * ```ts
 * const conversation = AgentSessionState.create(client.agent("support"), { tools });
 * const { messages, status } = conversation.state.getLatestValue();
 * conversation.createResponse("Where is my order?");
 * await conversation.close();
 * ```
 *
 * What the person asks shows at once, as a message of theirs (`isPending`), until the
 * conversation shows it. Every action answers at once and reports a failure through `status`,
 * `connection` or the tool call's card, never by throwing.
 */
export class AgentSessionState {
  /** Everything it shows, as one value. */
  readonly state: StateStore<AgentSessionStateValue>;
  private readonly driver: Driver;
  /** @internal The voice that carries this conversation on over a call, closed with it. */
  voiceSlot: { readonly voice: object; readonly close: () => Promise<void> } | undefined;

  private constructor(state: StateStore<AgentSessionStateValue>, driver: (state: StateStore<AgentSessionStateValue>) => Driver) {
    this.state = state;
    this.driver = driver(state);
  }

  /**
   * Opens a session and follows its conversation: one `agent` creates, or attaches to
   * `options.sessionId`, or the session `createSession` makes, which `retry()` calls again when
   * it could not be opened or its socket stopped.
   */
  static create(agent: AgentHandle | CreateAgentSession, options: AgentSessionStateOptions = {}): AgentSessionState {
    const closeOnDispose = options.closeOnDispose ?? true;
    if (typeof agent === "function") {
      return AgentSessionState.live({ open: (id) => agent(id), sessionId: undefined, closeOnDispose }, options);
    }
    const tools = options.tools ? { tools: options.tools } : {};
    return AgentSessionState.live(
      {
        // As `useAgentConversation` opens it: carried on by its id, which a session that dropped
        // is carried on by too, or created.
        open: (id) =>
          id
            ? agent.sessions.attach(id, { ...attachOptionsOf(options.session), ...tools })
            : agent.sessions.create({ ...options.session, ...tools }),
        sessionId: options.sessionId,
        closeOnDispose,
        createsSession: true,
      },
      options,
    );
  }

  /** Follows `session`, already open. `close()` detaches it unless `closeOnDispose` says otherwise. */
  static fromSession(
    session: Session,
    options: Omit<AgentSessionStateOptions, "sessionId" | "tools" | "session"> = {},
  ): AgentSessionState {
    return AgentSessionState.live(
      // The same session each time, as on Swift: it is the app's, opened already.
      {
        open: () => Promise.resolve(session),
        sessionId: session.id,
        closeOnDispose: options.closeOnDispose ?? false,
        keepsSession: true,
      },
      options,
    );
  }

  /** A state following the session `source` opens. */
  private static live(source: LiveSource, options: AgentSessionStateOptions): AgentSessionState {
    const store = new StateStore<AgentSessionStateValue>(
      Object.freeze({
        connection: Object.freeze({ kind: "idle" }),
        messages: Object.freeze([]),
        hasMessages: false,
        status: IDLE,
        hasOlderMessages: false,
        isOffline: false,
        activeToolCalls: Object.freeze([]),
        session: undefined,
        isSwitchingBranch: false,
        ratings: Object.freeze({}),
      }),
    );
    return new AgentSessionState(store, (state) => new LiveDriver(state, source, options));
  }

  /**
   * A state with no session behind it, for a component's story, a test or a design review: what
   * the person asks shows, and `reply` answers it a word at a time.
   */
  static preview(options: AgentSessionPreviewOptions = {}): AgentSessionState {
    const messages = options.messages ?? PREVIEW_MESSAGES;
    const connection = options.connection ?? READY;
    const store = new StateStore<AgentSessionStateValue>(
      Object.freeze({
        connection,
        messages,
        hasMessages: messages.length > 0,
        status: options.status ?? IDLE,
        hasOlderMessages: false,
        isOffline: options.isOffline ?? (connection.kind === "failed" && connection.isOffline),
        activeToolCalls: options.activeToolCalls ?? [],
        session: undefined,
        isSwitchingBranch: false,
        ratings: {},
      }),
    );
    const reply = options.reply === undefined ? previewReply : options.reply;
    return new AgentSessionState(store, (state) => new PreviewDriver(state, reply));
  }

  /**
   * Asks the agent `text`, with what `options` adds. A question with no text and nothing attached
   * is not asked. A session not opened yet, or that could not be, is opened first.
   */
  createResponse(text: string, options: AgentSessionResponseOptions = {}): void {
    const trimmed = text.trim();
    if (!trimmed && !options.images?.length && !options.audio) {
      return;
    }
    this.driver.send(trimmed, options);
  }

  /** Opens the session of a state made with `startsImmediately` false, before a question needs it. */
  open(): void {
    this.driver.open();
  }

  /** Stops the answer under way. What was written so far stays. */
  interrupt(): void {
    this.driver.interrupt();
  }

  /**
   * Opens the session again when it could not be opened or its socket stopped. Otherwise, after an
   * error, asks the question again, or dismisses an error asking again cannot help. Without an
   * error it does nothing.
   */
  retry(): void {
    this.driver.retry();
  }

  /** Dismisses the error. A question that could not be sent is taken back with it. */
  clearError(): void {
    this.driver.clearError();
  }

  /**
   * Loads the channel's messages before the oldest one loaded. Settles once the load is over:
   * `true` when it loaded or there was nothing to load, `false` when it failed, which `status`
   * says. It never rejects, so it needs no `catch` when nothing waits for it.
   */
  loadOlderMessages(): Promise<boolean> {
    return this.driver.loadOlderMessages();
  }

  /** Allows or declines the tool call `toolCallId`, which waits for the person. */
  decideTool(toolCallId: string, allowed: boolean): void {
    this.driver.decideTool(toolCallId, allowed);
  }

  /**
   * Signs the person in for the connector call `toolCallId` waits on, at the page the agent's own
   * reply names, with the `signIn` the state was made with.
   */
  connectTool(toolCallId: string): void {
    this.driver.connectTool(toolCallId);
  }

  /** Declines the sign-in the connector call `toolCallId` waits on. */
  declineToolAuthorization(toolCallId: string): void {
    this.driver.declineToolAuthorization(toolCallId);
  }

  /**
   * Retries a connector sign-in that expired or failed: opens it again while the call still waits
   * on it, and otherwise asks the agent to start a fresh one for the connector.
   */
  retryToolAuthorization(call: AIToolCall): void {
    const authorization = call.authorization;
    if (call.status === "awaiting_authorization" && authorization?.url) {
      this.connectTool(call.id);
      return;
    }
    if (!authorization?.canRetry) {
      return;
    }
    this.createResponse(`Please try connecting ${retryTarget(call)} again.`);
  }

  /** Whether `reply` can be written again: `regenerate`. */
  canRegenerate(reply: AIMessage): boolean {
    return this.driver.canRegenerate(reply);
  }

  /** Whether the person's `message` can be asked differently: `edit`. */
  canEdit(message: AIMessage): boolean {
    return this.driver.canEdit(message);
  }

  /** Asks for a new reply in place of `reply`, beside the earlier version. */
  regenerate(reply: AIMessage, options: Pick<AgentSessionResponseOptions, "reasoningEffort"> = {}): void {
    this.driver.regenerate(reply, options);
  }

  /** Asks the person's `message` again as `text`, answered beside the earlier version. */
  edit(message: AIMessage, text: string, options: Pick<AgentSessionResponseOptions, "reasoningEffort"> = {}): void {
    const trimmed = text.trim();
    if (!trimmed) {
      return;
    }
    this.driver.edit(message, trimmed, options);
  }

  /** Shows the previous or next version of `message`'s branch. */
  switchBranch(message: AIMessage, to: "previous" | "next"): void {
    this.driver.switchBranch(message, to);
  }

  /** Rates `reply`, or takes the rating back with null. Kept on this device. */
  rate(reply: AIMessage, rating: MessageRating | null): void {
    const { ratings } = this.state.getLatestValue();
    if ((ratings[reply.id] ?? null) === rating) {
      return;
    }
    const next: Record<string, MessageRating> = { ...ratings };
    if (rating) {
      next[reply.id] = rating;
    } else {
      delete next[reply.id];
    }
    this.state.next(Object.freeze({ ...this.state.getLatestValue(), ratings: Object.freeze(next) }));
  }

  /**
   * Stops following the conversation and closes the session, or with `closeOnDispose` false
   * detaches it, leaving it running for whoever else follows it.
   */
  close(): Promise<void> {
    const voice = this.voiceSlot;
    return voice ? voice.close().catch(() => undefined).then(() => this.driver.close()) : this.driver.close();
  }

  /**
   * @internal The session, open and with the agent on its call: opened first when it is not
   * yet, and voice started on it when it is in writing.
   */
  sessionOnCall(): Promise<Session> {
    return this.driver.sessionOnCall();
  }

  /** @internal Whether this state is a `preview`, with no session behind it. */
  get isPreview(): boolean {
    return this.driver instanceof PreviewDriver;
  }

  /** @internal The call was hung up: the agent goes back to writing. */
  callLeft(): Promise<void> {
    return this.driver.callLeft();
  }
}

/** @internal What answers an `AgentSessionState`'s actions: a session, or for a preview, a script. */
export interface Driver {
  send(text: string, options: AgentSessionResponseOptions): void;
  open(): void;
  interrupt(): void;
  retry(): void;
  clearError(): void;
  loadOlderMessages(): Promise<boolean>;
  decideTool(toolCallId: string, allowed: boolean): void;
  connectTool(toolCallId: string): void;
  declineToolAuthorization(toolCallId: string): void;
  canRegenerate(reply: AIMessage): boolean;
  canEdit(message: AIMessage): boolean;
  regenerate(reply: AIMessage, options: Pick<AgentSessionResponseOptions, "reasoningEffort">): void;
  edit(message: AIMessage, text: string, options: Pick<AgentSessionResponseOptions, "reasoningEffort">): void;
  switchBranch(message: AIMessage, to: "previous" | "next"): void;
  sessionOnCall(): Promise<Session>;
  callLeft(): Promise<void>;
  close(): Promise<void>;
}

const IDLE: ThinkingStatus = Object.freeze({ kind: "idle" });
const STREAMING: ThinkingStatus = Object.freeze({ kind: "streaming" });
const READY: SessionConnectionState = Object.freeze({ kind: "ready" });

/** A message as a preview writes it: everything it does not say left out. */
export function previewMessage(
  fields: Pick<AIMessage, "id" | "role"> & Partial<Omit<AIMessage, "id" | "role">>,
): AIMessage {
  const text = fields.text ?? "";
  return Object.freeze({
    text,
    isGenerating: false,
    isPending: false,
    parts: text ? [Object.freeze({ type: "text", text } as const)] : [],
    attachments: [],
    responseId: undefined,
    branch: undefined,
    resentFrom: undefined,
    createdAt: undefined,
    ...fields,
  });
}

/** The conversation a preview shows unless told another. */
const PREVIEW_MESSAGES: readonly AIMessage[] = Object.freeze([
  previewMessage({ id: "preview-1", role: "user", text: "How do I show a conversation with an agent in React?" }),
  previewMessage({
    id: "preview-2",
    role: "assistant",
    text: "Make an `AgentSessionState` and hand it to `AgentSessionView`:\n\n```tsx\nconst state = AgentSessionState.create(client.agent(\"support\"));\n<AgentSessionView state={state} />\n```",
  }),
]);

/** How a preview answers unless told otherwise. */
const previewReply = (question: string): Promise<string> =>
  Promise.resolve(`Preview reply to "${question}". Connect a client to talk to a live agent.`);

/** How long a preview thinks before it writes, and how long each word takes, in milliseconds. */
const PREVIEW_THINKING_MS = 350;
const PREVIEW_WORD_MS = 28;

/** An `AgentSessionState` with no session behind it: what the person asks shows, and `reply` answers it. */
class PreviewDriver implements Driver {
  private replying: AbortController | undefined;
  private lastQuestion: string | undefined;
  private count = 0;

  constructor(
    private readonly state: StateStore<AgentSessionStateValue>,
    private readonly reply: ((question: string) => Promise<string>) | null,
  ) {}

  send(text: string, options: AgentSessionResponseOptions): void {
    const images = options.images ?? [];
    this.append(
      previewMessage({
        id: this.nextId(),
        role: "user",
        text,
        attachments: images.map((image) =>
          Object.freeze({
            kind: "image" as const,
            url: image.url,
            name: undefined,
            size: undefined,
            mimeType: "image/*",
            extraData: {},
          }),
        ),
      }),
    );
    this.state.partialNext({ status: IDLE });
    this.answer(text || "attachment");
  }

  open(): void {
    // A preview has nothing to open.
  }

  interrupt(): void {
    this.replying?.abort();
    this.replying = undefined;
    const { messages } = this.state.getLatestValue();
    const last = messages.at(-1);
    this.state.partialNext({
      status: IDLE,
      ...(last?.isGenerating ? { messages: [...messages.slice(0, -1), Object.freeze({ ...last, isGenerating: false })] } : {}),
    });
  }

  retry(): void {
    this.state.partialNext({ status: IDLE });
    if (this.lastQuestion !== undefined) {
      this.answer(this.lastQuestion);
    }
  }

  clearError(): void {
    if (this.state.getLatestValue().status.kind === "error") {
      this.state.partialNext({ status: IDLE });
    }
  }

  loadOlderMessages(): Promise<boolean> {
    return Promise.resolve(true);
  }
  decideTool(): void {}
  connectTool(): void {}
  declineToolAuthorization(): void {}

  canRegenerate(): boolean {
    return false;
  }

  canEdit(): boolean {
    return false;
  }

  regenerate(): void {}
  edit(): void {}
  switchBranch(): void {}

  sessionOnCall(): Promise<Session> {
    return Promise.reject(new ConfigurationError("a preview has no session to put on a call"));
  }

  callLeft(): Promise<void> {
    // A preview has no call.
    return Promise.resolve();
  }

  close(): Promise<void> {
    this.replying?.abort();
    this.replying = undefined;
    return Promise.resolve();
  }

  private nextId(): string {
    this.count += 1;
    return `preview-${this.state.getLatestValue().messages.length + this.count}`;
  }

  private append(message: AIMessage): void {
    const messages = [...this.state.getLatestValue().messages, message];
    this.state.partialNext({ messages, hasMessages: true });
  }

  /** Thinks a moment, then writes `reply`'s answer a word at a time. */
  private answer(question: string): void {
    const reply = this.reply;
    if (!reply) {
      return;
    }
    this.lastQuestion = question;
    this.replying?.abort();
    const replying = new AbortController();
    this.replying = replying;
    const { signal } = replying;
    void (async () => {
      try {
        this.state.partialNext({ status: Object.freeze({ kind: "thinking", label: undefined }) });
        await delay(PREVIEW_THINKING_MS, signal);
        const words = (await reply(question)).split(" ");
        if (signal.aborted) {
          return;
        }
        const id = this.nextId();
        this.append(previewMessage({ id, role: "assistant", isGenerating: true }));
        this.state.partialNext({ status: STREAMING });
        let text = "";
        for (const [index, word] of words.entries()) {
          if (signal.aborted) {
            return;
          }
          text += (index === 0 ? "" : " ") + word;
          const { messages } = this.state.getLatestValue();
          const last = messages.at(-1);
          if (last?.id !== id) {
            return;
          }
          const written = previewMessage({ id, role: "assistant", text, isGenerating: index < words.length - 1 });
          this.state.partialNext({ messages: [...messages.slice(0, -1), written] });
          await delay(PREVIEW_WORD_MS, signal);
        }
        this.state.partialNext({ status: IDLE });
      } catch (error) {
        if (signal.aborted) {
          return;
        }
        const cause = error instanceof Error ? error : new Error(String(error));
        this.state.partialNext({ status: Object.freeze({ kind: "error", message: cause.message, cause, canRetry: true }) });
      }
    })();
  }
}

/** Resolves after `ms`, or at once once `signal` aborts. */
function delay(ms: number, signal: AbortSignal): Promise<void> {
  return new Promise((resolve) => {
    if (signal.aborted) {
      resolve();
      return;
    }
    const timer = setTimeout(resolve, ms);
    signal.addEventListener(
      "abort",
      () => {
        clearTimeout(timer);
        resolve();
      },
      { once: true },
    );
  });
}

/** Who a sign-in that expired or failed is for, in words: the connector, else its card's title. */
function retryTarget(call: AIToolCall): string {
  const provider = call.authorization?.providerName?.trim();
  if (provider) {
    return provider;
  }
  const title = call.authorization?.title.trim();
  if (title) {
    const stripped = title.toLowerCase().startsWith("connect ") ? title.slice("connect ".length).trim() : "";
    return stripped || title;
  }
  return call.title;
}

/** What of `session` attaching to a conversation takes too: how its socket is followed, and its tool timeout. */
function attachOptionsOf(session: AgentSessionStateOptions["session"]): AttachOptions {
  if (!session) {
    return {};
  }
  const { interim, decisions, watch, reconnect, tool_timeout_ms } = session;
  return {
    ...(interim === undefined ? {} : { interim }),
    ...(decisions === undefined ? {} : { decisions }),
    ...(watch === undefined ? {} : { watch }),
    ...(reconnect === undefined ? {} : { reconnect }),
    ...(tool_timeout_ms === undefined ? {} : { tool_timeout_ms }),
  };
}

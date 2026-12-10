/**
 * React hooks over a session, opted into by importing this entry:
 *
 * ```ts
 * import { useStateStore, useTool, useToolCall } from "@stream-io/stream-agents/react";
 * ```
 *
 * Its own entry point so `react` is resolved only for an app that asked for it. A `state` is
 * read with `useStateStore`, as the hooks here do:
 *
 * ```ts
 * const { turns, activity } = useStateStore(session.state, shown);
 * ```
 *
 * Without a selector it answers the whole state, shown again on every change. It is the hook
 * of `@stream-io/state-store/react-bindings`, handed on so an app need not
 * depend on that package itself: the function only, never a copy of it. It needs
 * `use-sync-external-store` installed, reads a store in the browser only, and takes a selector
 * declared outside the component or memoised.
 */

import { useStateStore } from "@stream-io/state-store/react-bindings";
import { useCallback, useEffect, useMemo, useRef, useState } from "react";

import { AgentChat, type AgentChatMessage, type OpenAgentSession } from "./agent-chat.js";
import { agentChatTransport, type AgentChatTransportOptions, type AgentTransport } from "./agent-chat-transport.js";
import type { Turn } from "./conversation.js";
import type { AgentHandle } from "./handle.js";
import type { Session, SessionEvent } from "./session.js";
import type { CreateSessionOptions } from "./sessions.js";
import type { SessionState, ToolCall } from "./state-types.js";
import { Tools, type Tool } from "./tools.js";

export { useStateStore };

// What the React and React Native views share, one barrel per area of them.
export * from "./react/internal/index.js";
export * from "./react/strings.js";
export * from "./react/session/index.js";
export * from "./react/reasoning/index.js";
export * from "./react/message/index.js";
export * from "./react/tools/index.js";
export * from "./react/generative-ui/index.js";
export * from "./react/composer/index.js";
export * from "./react/voice/index.js";

const EMPTY_TURNS: readonly Turn[] = Object.freeze([]);
const turnsOf = ({ turns }: SessionState) => ({ turns });

/**
 * The live conversation transcript — both the caller's speech as it arrives (`interim: true`,
 * then settled) and the agent's streaming replies — in chronological order.
 */
export function useTranscript(session: Session | undefined): readonly Turn[] {
  return useStateStore(session?.state, turnsOf)?.turns ?? EMPTY_TURNS;
}

/** What a selector picks: an object or an array of values, each compared by identity. */
type Selection = Readonly<Record<string, unknown>> | readonly unknown[];

/**
 * What `selector` picks of the state of the session a written conversation is held in,
 * re-rendering only when that changed, or undefined while it has none. It moves to the next
 * session when the conversation does, as after a drop the first did not come back from: for a
 * connection banner beside the AI components.
 *
 * ```tsx
 * const connected = ({ connection }: SessionState) => ({ connection });
 * const shown = useAgentChatSessionState(chat, connected);
 * ```
 */
export function useAgentChatSessionState<M extends AgentChatMessage, O extends Selection>(
  chat: AgentChat<M>,
  selector: (state: SessionState) => O,
): O | undefined {
  const { session } = useStateStore(chat.state, heldIn);
  return useStateStore(session?.state, selector);
}

/** The session a written conversation is held in. */
const heldIn = ({ session }: { session: Session | undefined }) => ({ session });

/** Who answers a tool that asks before it runs, as Stream's AI components take it. */
export interface AgentConversationApprover {
  userId: string;
  clientId: string;
  decide(call: { readonly id: string }, allowed: boolean): Promise<void>;
}

/** What `useAgentConversation` makes a conversation from. */
export interface AgentConversationOptions<M extends AgentChatMessage, Message, Conversation> {
  /**
   * The conversation to carry on, or undefined for a new one. Another id makes another
   * conversation, but not the id a new conversation was given: passing that back keeps it.
   */
  sessionId?: string | undefined;
  /** The app's tools, which the session is opened with. */
  tools?: Tools;
  /**
   * What a new session is created with beside `tools`, such as `{ incognito: true }` or the
   * `returnUrl` a connector's sign-in comes back to.
   */
  session?: Omit<CreateSessionOptions, "tools">;
  /**
   * Opens the session in place of the agent's `sessions.attach` for an id and `sessions.create`
   * for none, which `tools` and `session` are then not used for: for an app that does something
   * first, or opens it in a way of its own.
   */
  open?: OpenAgentSession;
  /** How many messages are read at a time. */
  pageSize?: number;
  /**
   * The rest of `agentChatTransport`'s options: the photos the person picked as `images`, the
   * `reasoningEffort` a composer option asks for, and what the conversation says while skills run
   * (`workingText`) or when a reply fails (`failedText`).
   */
  transport?: Omit<AgentChatTransportOptions<M, Message>, "adapt">;
  /**
   * Makes a Stream message the kit's message: `fromStreamMessage<LocalMessage>` of
   * `stream-chat-react` or `stream-chat-expo`. Name the message type, since TypeScript reads none
   * off a generic function: it is the type of the chat's messages. A kit whose
   * `fromStreamMessage` is not generic, such as stream-chat-react 14, takes it as it is, or
   * wrapped to name `LocalMessage`. `reasoningText` is each reply's whole thinking.
   */
  adapt: (message: M, options: { reasoningText: (messageId: string, stepId: string) => string | undefined }) => Message;
  /**
   * Makes the kit's controller from the transport, and the approver when `approver` is given:
   * `(options) => new AIConversationController(options)`, with options of the app's own spread in.
   * `chat` is the conversation's, for what the app adds to them, such as an approver's
   * `authorizer` declining a sign-in on the chat's session.
   */
  controller: (
    options: { transport: AgentTransport<Message>; approver?: AgentConversationApprover },
    chat: AgentChat<M>,
  ) => Conversation;
  /**
   * Who answers a tool that asks first: the signed-in user, and this install
   * (`AIClientIdentity.installId()`). The answer goes through `chat.decide`.
   */
  approver?: { userId: string; clientId: string };
}

/**
 * What `useAgentConversation` answers: the `AgentChat` and the kit's controller over it. A
 * function that takes the hook's answer names the message type only, as
 * `AgentConversation<LocalMessage>`.
 */
export interface AgentConversation<M extends AgentChatMessage = AgentChatMessage, Conversation = unknown> {
  readonly chat: AgentChat<M>;
  readonly conversation: Conversation;
}

/** A conversation the hook made, and what it was made for. */
interface Made<M extends AgentChatMessage, Conversation> {
  readonly agent: string;
  readonly sessionId: string | undefined;
  readonly value: AgentConversation<M, Conversation>;
}

/**
 * A conversation with an agent for Stream's AI components: an `AgentChat` that opens a session
 * of `agent` when it is first needed, and the kit's controller over it, made once the component
 * mounts and let go of when it unmounts, or when it is given another agent or session id.
 * Answers undefined until then. Import `@stream-io/stream-agents/chat` once in the app, which is
 * what reads the channel.
 *
 * Only the agent's name and `sessionId` make another conversation: the other options are read
 * when one is made, so they need not be memoised. A new conversation keeps going when the app
 * passes back the id its session was given, as one that puts it in the URL does.
 *
 * The hook closes the chat and disposes of the controller: an app ends a conversation by passing
 * another `sessionId`, or by unmounting the component, as with a React `key`. A chat the app
 * closes itself is not made again: the hook answers undefined until the agent or id changes.
 *
 * ```tsx
 * const agent = useAgentConversation(api.agent("my-agent"), {
 *   adapt: fromStreamMessage<LocalMessage>,
 *   controller: (options) => new AIConversationController(options),
 * });
 * return agent ? <AIConversation conversation={agent.conversation} /> : null;
 * ```
 */
export function useAgentConversation<M extends AgentChatMessage, Message, Conversation extends { dispose(): void }>(
  agent: AgentHandle,
  options: AgentConversationOptions<M, Message, Conversation>,
): AgentConversation<M, Conversation> | undefined {
  const latest = useRef({ agent, options });
  latest.current = { agent, options };
  const { name } = agent;
  const { sessionId } = options;
  const held = useRef<Made<M, Conversation>>(undefined);
  const [made, setMade] = useState<Made<M, Conversation>>();
  useEffect(() => {
    const current = held.current;
    if (current && !current.value.chat.isClosed && current.agent === name && answersTo(current, sessionId)) {
      if (current.sessionId !== sessionId) {
        held.current = { ...current, sessionId };
        setMade(held.current);
      }
      return;
    }
    if (current) {
      letGo(current);
    }
    const { agent, options } = latest.current;
    const { tools, session, open, pageSize, transport: carried, adapt, approver } = options;
    const opening = tools ? { tools } : {};
    const chat = new AgentChat<M>({
      sessionId,
      open:
        open ?? ((id) => (id ? agent.sessions.attach(id, opening) : agent.sessions.create({ ...session, ...opening }))),
      ...(pageSize === undefined ? {} : { pageSize }),
    });
    const transport = agentChatTransport(chat, {
      ...carried,
      adapt: (message, reasoningText) => adapt(message, { reasoningText }),
    });
    const conversation = options.controller(
      approver
        ? { transport, approver: { ...approver, decide: (call, allowed) => chat.decide(call.id, { allowed }) } }
        : { transport },
      chat,
    );
    held.current = { agent: name, sessionId, value: { chat, conversation } };
    setMade(held.current);
  }, [name, sessionId]);
  // Let go of on unmount only: another agent or id lets go of it above, unless it is kept. Once
  // let go of it is forgotten, so StrictMode's second mount makes a fresh one without letting
  // go of this one twice.
  useEffect(
    () => () => {
      if (held.current) {
        letGo(held.current);
        held.current = undefined;
      }
    },
    [],
  );
  // Until the effect has made the next one, the last conversation is another's, and let go of.
  return made && !made.value.chat.isClosed && made.agent === name && answersTo(made, sessionId) ? made.value : undefined;
}

/** One tool call as it was last reported, or undefined before the session said anything of it. */
export function useToolCall(session: Session, id: string): ToolCall | undefined {
  const selector = useCallback((state: SessionState) => [state.toolCalls.get(id)] as const, [id]);
  return useStateStore(session.state, selector)[0];
}

/**
 * The tool calls one agent turn made, in the order they started, re-rendering as one of them
 * changes: the ones to show under that turn's message.
 */
export function useTurnToolCalls(session: Session, turnId: string): readonly ToolCall[] {
  const selector = useMemo(() => {
    let from: SessionState["toolCalls"] | undefined;
    let calls: readonly ToolCall[] = [];
    return (state: SessionState): readonly ToolCall[] => {
      // Asked on every change of the state, a delta of a reply included: only a change of
      // the calls is worth going through them for.
      if (state.toolCalls !== from) {
        from = state.toolCalls;
        calls = [...from.values()].filter((call) => call.turn_id === turnId);
      }
      return calls;
    };
  }, [turnId]);
  return useStateStore(session.state, selector);
}

/**
 * Calls `handler` with every event of `kind` while the component is mounted. The latest
 * `handler` is the one called, so it need not be memoised.
 */
export function useSessionEvent(session: Session, kind: string, handler: (event: SessionEvent) => void): void {
  const latest = useRef(handler);
  latest.current = handler;
  useEffect(() => session.on(kind, (event) => latest.current(event)), [session, kind]);
}

/**
 * Offers `tool` to the session's agent while the component is mounted, with `addTools`, and
 * withdraws it with `removeTool` on unmount or when `session` or `tool.name` changes. What the
 * model is told of it is read once per session and name; the latest `run` is the one called,
 * so a re-render with new state does not offer it again. Answers why the last add or removal
 * failed, such as the 409 for a name the session already has, or undefined once one after it
 * worked: a failure that was put right is not still shown.
 */
export function useTool<In>(session: Session | undefined, tool: Tool<In>): Error | undefined {
  const latest = useRef(tool);
  latest.current = tool;
  const queue = useRef(Promise.resolve());
  const given = useRef(session);
  given.current = session;
  const [failure, setFailure] = useState<Error>();
  useEffect(() => {
    if (!session) {
      // What failed was on a session that is no longer the one given.
      setFailure(undefined);
      return undefined;
    }
    return offerTool(session, latest, queue, (reported) => {
      // A removal that settles once no session is given is of a session that is gone.
      if (given.current) {
        setFailure(reported);
      }
    });
  }, [session, tool.name]);
  return failure;
}

/**
 * @internal What `useTool` does when it mounts, returning what it does when it unmounts. Each
 * change waits in `queue` for the one before, so a tool is withdrawn only once it was added:
 * withdrawn after a refused add, it would be the session's own of the same name that went.
 * `reported` is told each outcome: the error, or undefined for one that worked.
 */
export function offerTool<In>(
  session: Session,
  latest: { readonly current: Tool<In> },
  queue: { current: Promise<void> },
  reported: (failure: Error | undefined) => void,
): () => void {
  const { name } = latest.current;
  const report = (cause: unknown): void => reported(cause instanceof Error ? cause : new Error(String(cause)));
  const added = queue.current
    .then(() =>
      session.addTools(
        new Tools().register<In>({ ...latest.current, run: (input, context) => latest.current.run(input, context) }),
      ),
    )
    .then(
      () => {
        reported(undefined);
        return true;
      },
      (cause: unknown) => {
        report(cause);
        return false;
      },
    );
  queue.current = added.then(() => undefined);
  return () => {
    queue.current = added
      .then(async (offered) => {
        if (offered) {
          await session.removeTool(name);
          reported(undefined);
        }
      })
      .catch(report);
  };
}

/** Whether `made` is the conversation `sessionId` asks for: the one it was made for, or a new one's own. */
function answersTo<M extends AgentChatMessage>(made: Made<M, unknown>, sessionId: string | undefined): boolean {
  return made.sessionId === sessionId || (sessionId !== undefined && made.value.chat.id === sessionId);
}

/**
 * Disposes of the controller and closes the chat, as leaving a conversation does. A chat the app
 * closed already is not closed again, but its controller is still disposed of.
 */
function letGo<M extends AgentChatMessage>(made: Made<M, { dispose(): void }>): void {
  made.value.conversation.dispose();
  if (!made.value.chat.isClosed) {
    void made.value.chat.close();
  }
}

// What a conversation is tested against: a router and Stream Chat that do what a test says,
// recording what they were asked. react_assistant's fakes, as far as this app goes.
import { StateStore } from '@stream-io/state-store';
import type { Schemas, Session, SessionState } from '@stream-io/stream-agents';

import type { ConversationDeps } from '../agent/conversation';

export type Message = { id: string; text: string; custom: Record<string, unknown> };

/** A stream-chat 10 channel: its messages are its paginator's. */
export class FakeChannel {
  readonly messagePaginator = {
    pageSize: 0,
    state: new StateStore<{ items: Message[] | undefined; hasMoreTail: boolean }>({
      hasMoreTail: false,
      items: undefined,
    }),
    get hasMoreTail() {
      return this.state.getLatestValue().hasMoreTail;
    },
    toTail: async () => undefined,
  };

  constructor(private readonly latest: Message[] = []) {}

  on() {
    return { unsubscribe: () => undefined };
  }
  activate() {
    return () => undefined;
  }
  async watch() {
    this.messagePaginator.state.next({ hasMoreTail: false, items: [...this.latest] });
    return this;
  }
  async reload() {
    return this;
  }
}

/** A session on the router, recording what it was asked and how it was let go. */
export class FakeSession {
  closed = 0;
  detached = 0;
  deleted = 0;
  /** Who the app opened it as. */
  readonly openedAs = 'rn-ai-sample-user';
  readonly asked: { text: string; options: Record<string, unknown> }[] = [];
  /** What a session publishes, here as it is when nothing has happened yet. */
  readonly state: StateStore<SessionState>;
  readonly responses = {
    create: async (text: string, options: Record<string, unknown> = {}) => {
      this.asked.push({ options, text });
      return {};
    },
  };
  /** This app never starts voice on a session: voice mode is dictation. */
  readonly voice = { startedHere: false };

  /**
   * @param starting What the socket of a session handed back unstarted waits for to open, as
   *   `attach` with `start: false` hands it back; undefined for one created with its socket open.
   */
  constructor(
    readonly id: string,
    private readonly channel: FakeChannel,
    readonly conversationId: string,
    private readonly starting: Promise<void> | undefined,
  ) {
    this.state = new StateStore<SessionState>({
      activity: { kind: 'idle', skills: [] },
      approvals: [],
      connection: starting ? { kind: 'disconnected', reason: 'unwatched' } : { kind: 'connected' },
      failure: undefined,
      isAwaitingSpeech: false,
      isOnCall: false,
      session: { agent_id: 'assistant', call_id: '', id, user_id: 'vision-agent' } as Schemas['Session'],
      speech: undefined,
      toolCalls: new Map(),
      turns: [],
    } as unknown as SessionState);
  }

  /** Opens the socket of a session handed back unstarted. */
  async start() {
    await this.starting;
    this.state.partialNext({ connection: { kind: 'connected' } } as Partial<SessionState>);
  }

  /** Drops the socket, as the network going or the app being in the background a while does. */
  drop() {
    this.state.partialNext({ connection: { kind: 'disconnected', reason: 'closed' } } as Partial<SessionState>);
  }

  async chat() {
    return { channel: this.channel, client: {} };
  }
  on() {
    return () => undefined;
  }
  interrupt() {}
  decide() {}
  asks() {
    return false;
  }
  prunes() {
    return () => undefined;
  }
  declineLogin() {}
  async close() {
    this.closed += 1;
  }
  async detach() {
    this.detached += 1;
  }
  async delete() {
    this.deleted += 1;
  }
}

/**
 * A router whose sessions open when the test says (`open()`): a new one is created then, and a
 * listed one, handed back at once, opens its socket then. Each is kept in `channel`.
 */
export function router(channel = new FakeChannel()) {
  const sessions: FakeSession[] = [];
  const asked: (string | undefined)[] = [];
  let release: () => void = () => undefined;
  const opened = new Promise<void>((resolve) => (release = resolve));
  const deps: ConversationDeps = {
    open: async (sessionId) => {
      asked.push(sessionId);
      // Creating a session takes the router a while; reading one it has does not.
      if (sessionId === undefined) await opened;
      const id = sessionId ?? `new-${sessions.length + 1}`;
      const session = new FakeSession(
        id,
        channel,
        `agent:${id}`,
        sessionId === undefined ? undefined : opened,
      );
      sessions.push(session);
      return session as unknown as Session;
    },
    signIn: async () => true,
  };
  return { asked, deps, open: () => release(), sessions };
}

export const settle = () => new Promise((resolve) => setTimeout(resolve, 0));

/** Waits until `condition` holds, failing the test after a second. */
export async function until(condition: () => boolean): Promise<void> {
  const deadline = Date.now() + 1000;
  while (!condition()) {
    if (Date.now() > deadline) throw new Error('timed out waiting');
    await settle();
  }
}

/** A listed conversation's channel: a question and its reply. */
export const EARLIER: Message[] = [
  { custom: {}, id: 'q1', text: 'Plan a weekend in Lisbon' },
  { custom: { ai_generated: true }, id: 'r1', text: 'Here is a plan' },
];

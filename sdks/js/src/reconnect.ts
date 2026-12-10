import type { Schemas } from "./client.js";
import { ConfigurationError, reportListenerError } from "./errors/index.js";

/**
 * What a socket that came back was told: `resumed`.
 *
 * `complete` is false when some of what was said while the socket was away is gone, because the
 * router restarted, the conversation was reopened, or more was missed than the router keeps: read
 * it back from the conversation (`responses.items`, or `chat.readLatest()` for a written one).
 * `command` is the receipt of the last question asked, when the router knows it. One whose state
 * is `interrupted` was stopped by the router going away and is never answered: ask it again.
 */
export interface Resumption {
  readonly complete: boolean;
  readonly command?: Schemas["CommandReceipt"];
}

/**
 * Where a socket to the router is, for a page to show.
 *
 * - `connecting`: the first dial is under way.
 * - `connected`: carrying the conversation. `resumed` is set once it came back after a drop.
 * - `reconnecting`: it dropped and is being dialled again. `attempt` counts from 1, `retryAt` is
 *   when the next dial goes (milliseconds since the epoch), `since` when it dropped (the first of
 *   drops in a row, none of whose sockets lasted `steadyMs`), and `cause` what dropped it or what
 *   the last dial failed with.
 * - `offline`: it dropped while the device has no network. Nothing is dialled until it has.
 * - `disconnected`: it will not come back by itself. `reason` says why: `closed` by this side,
 *   which ended the conversation, `detached`, this client let go of a conversation that goes
 *   on, `ended` by the router (or the conversation is over), `refused` by the router,
 *   `gave_up` after trying for as long as it was allowed to, or `unwatched`, a session opened
 *   with `watch: false`. `cause` is the error behind it, when there was one. One more is named
 *   and not yet given: `signed_out`, the person the session was opened as signed out.
 *
 * More kinds and reasons can be added in a minor release: a `switch` over either needs a
 * `default`.
 */
export type ConnectionState =
  | { readonly kind: "connecting" }
  | { readonly kind: "connected"; readonly resumed?: Resumption }
  | {
      readonly kind: "reconnecting";
      readonly attempt: number;
      readonly retryAt: number;
      readonly since: number;
      readonly cause: Error;
    }
  | { readonly kind: "offline"; readonly since: number; readonly cause: Error }
  | {
      readonly kind: "disconnected";
      readonly reason: "closed" | "ended" | "refused" | "gave_up" | "unwatched" | "detached" | "signed_out";
      readonly cause?: Error;
    };

/**
 * How a dropped socket is dialled again.
 *
 * Each wait doubles from `baseDelayMs` up to `maxDelayMs`, half of it random so a router that
 * restarts is not dialled by every client at once. A connection that stayed up `steadyMs` starts
 * the waits over; one that drops sooner carries on from where they were, so a link that accepts
 * and drops at once is not dialled twice a second.
 */
export interface ReconnectOptions {
  /**
   * How long to keep trying before giving up, in milliseconds. Five minutes by default. Counted
   * from the first of drops in a row: a link that takes the socket and drops it at once is not
   * given the whole window again on each.
   */
  windowMs?: number;
  /** The first wait. 500 ms by default. */
  baseDelayMs?: number;
  /** The longest wait. 30 s by default. */
  maxDelayMs?: number;
  /** How long a connection must last for its drop to start the waits over. 10 s by default. */
  steadyMs?: number;
  /**
   * How long one dial may take before it counts as failed, and the next is waited for. 10 s by
   * default. A network that went away without a word takes a dial as long as the device's own
   * connect timeout, minutes, and the page would say `attempt 1` all that while.
   */
  dialTimeoutMs?: number;
}

/** The defaults of `ReconnectOptions`. The window is how long the router holds a text session nobody watches. */
export const RECONNECT_DEFAULTS: Required<ReconnectOptions> = Object.freeze({
  windowMs: 5 * 60_000,
  baseDelayMs: 500,
  maxDelayMs: 30_000,
  steadyMs: 10_000,
  dialTimeoutMs: 10_000,
});

/**
 * @internal The options a session reconnects with, its defaults in place of what was left out or
 * given as undefined, or undefined for `false`. Throws for a wait or a window that is not a number
 * of milliseconds above zero, which would dial in a loop with no wait between, or never give up.
 */
export function reconnectOptionsOf(given: false | ReconnectOptions | undefined): Required<ReconnectOptions> | undefined {
  if (given === false) {
    return undefined;
  }
  const resolved: Required<ReconnectOptions> = { ...RECONNECT_DEFAULTS };
  for (const key of Object.keys(RECONNECT_DEFAULTS) as (keyof ReconnectOptions)[]) {
    const value: unknown = given?.[key];
    if (value === undefined) {
      continue;
    }
    if (typeof value !== "number" || !Number.isFinite(value) || value <= 0) {
      throw new ConfigurationError(`reconnect.${key} is a number of milliseconds above zero, not ${String(value)}`);
    }
    resolved[key] = value;
  }
  if (resolved.maxDelayMs < resolved.baseDelayMs) {
    throw new ConfigurationError(
      `reconnect.maxDelayMs (${resolved.maxDelayMs}) is shorter than reconnect.baseDelayMs (${resolved.baseDelayMs})`,
    );
  }
  return resolved;
}

/**
 * What says whether the device has a network, for a runtime with no browser to ask: React
 * Native's, which `@stream-io/stream-agents-react-native` reads from
 * `@react-native-community/netinfo` when the app has it, or an app's own. Handed to
 * `setNetworkSource`.
 *
 * A session that drops while it says there is none shows `offline` and dials nothing until it
 * says there is again, so it should say none only when it knows: a reachability check that a
 * firewall can fail would hold every reconnect.
 */
export interface NetworkSource {
  /** Whether the device has no network now. False where it cannot tell yet. */
  offline(): boolean;
  /**
   * Calls `changed` each time what `offline()` says may have changed. Returns what stops it.
   * Calling it when nothing changed is harmless: only a change is acted on.
   */
  subscribe(changed: () => void): () => void;
}

/**
 * A browser's network: `navigator.onLine`, and its `online` and `offline` events. Where there is
 * none, as in Node, it is always online and never calls anybody.
 */
const browserNetwork: NetworkSource = {
  offline() {
    const navigator = (globalThis as { navigator?: { onLine?: unknown } }).navigator;
    return navigator?.onLine === false;
  },
  subscribe(changed) {
    const target = globalThis as {
      addEventListener?: (type: string, listener: () => void) => void;
      removeEventListener?: (type: string, listener: () => void) => void;
    };
    if (typeof target.addEventListener !== "function") {
      return () => undefined;
    }
    target.addEventListener("online", changed);
    target.addEventListener("offline", changed);
    return () => {
      target.removeEventListener?.("online", changed);
      target.removeEventListener?.("offline", changed);
    };
  },
};

/** What every session and conversation reads the device's network from. */
let networkSource: NetworkSource = browserNetwork;

/** What each follower of the network does when `setNetworkSource` names another source. */
const switching = new Set<() => void>();

/**
 * Says where the device's network is read from, for every session and conversation, the ones
 * already open included: the network is the device's, not one client's. Undefined goes back to
 * the browser's. `@stream-io/stream-agents-react-native` sets one from
 * `@react-native-community/netinfo` when the app has it; an app with another way to tell sets
 * its own.
 *
 * ```ts
 * setNetworkSource({
 *   offline: () => !connected,
 *   subscribe: (changed) => onConnectivityChange(changed),
 * });
 * ```
 */
export function setNetworkSource(source: NetworkSource | undefined): void {
  networkSource = source ?? browserNetwork;
  for (const follower of [...switching]) follower();
}

/**
 * @internal What a session's reconnect reads: whether the device has a network, and a call when
 * it comes back or the page is shown again, so it dials at once rather than wait.
 */
export interface Network {
  /** Whether the device says it has no network. Never true where it cannot tell. */
  offline(): boolean;
  /** Calls `wake` when the network comes back or the page is shown again. Returns what stops it. */
  watch(wake: () => void): () => void;
}

/**
 * @internal The device's, from the source `setNetworkSource` named, else the browser's. A watch
 * wakes only when the network comes back from none, not on every call of its source, which may
 * call when nothing changed: a reconnect woken each time would dial with no wait between. It
 * also wakes when another source is named, so the reconnect reads that one.
 */
export const deviceNetwork: Network = {
  offline() {
    return networkSource.offline();
  },
  watch(wake) {
    const page = (globalThis as { document?: EventTarget & { visibilityState?: string } }).document;
    const visible = () => {
      if (page?.visibilityState === "visible") {
        wake();
      }
    };
    const stopFollowing = followNetwork((gone) => {
      if (!gone) {
        wake();
      }
    }, wake);
    page?.addEventListener("visibilitychange", visible);
    return () => {
      stopFollowing();
      page?.removeEventListener("visibilitychange", visible);
    };
  },
};

/**
 * @internal Calls `changed` with whether the device has gone offline, each time its network
 * source says it went or came back. Only a change counts: a first reading of none is not believed
 * as a change, since a router on this device can still be reached. When `setNetworkSource` names
 * another source it follows that one, and a reading of it that differs is a change; `switched`
 * is called after. Where there is nothing to read it never calls. Returns what stops it.
 */
export function followNetwork(changed: (gone: boolean) => void, switched?: () => void): () => void {
  let online = !networkSource.offline();
  let stop: () => void = () => undefined;
  const follow = () => {
    const source = networkSource;
    const read = () => {
      const now = !source.offline();
      if (now === online) {
        return;
      }
      online = now;
      changed(!now);
    };
    stop = source.subscribe(read);
    return read;
  };
  follow();
  const onSwitch = () => {
    stop();
    follow()();
    switched?.();
  };
  switching.add(onSwitch);
  return () => {
    switching.delete(onSwitch);
    stop();
  };
}

/**
 * How many of the router's healthcheck intervals may pass with nothing read before a socket is
 * taken for dead: two would drop one that a busy event loop or a slow hop held up for a moment,
 * and three is as long as the router's spec gives.
 */
export const HEALTHCHECKS_MISSED = 2.5;

/**
 * @internal The healthcheck intervals a router is taken at its word for. Outside them a router is wrong,
 * and its word would drop every socket the moment it opens, or never notice a dead one.
 */
export const HEALTHCHECK_INTERVAL_MS = Object.freeze({ min: 1_000, max: 5 * 60_000 });

/**
 * @internal Notices a socket that went quiet. Once the router named its healthcheck interval,
 * `silent` is called when nothing was `heard` for `HEALTHCHECKS_MISSED` of them. Until then, as on
 * a router that sends no healthcheck, it never fires: one from before healthchecks would have its
 * healthy, quiet sockets dropped every half minute.
 *
 * One timer, moved on only when it fires: a socket reads several frames a second on a call, and
 * each of them only notes the time.
 */
/** How late a check may fire and still be taken at its word, rather than for this side stalling. */
const STALL_MS = 1_000;

export class Watchdog {
  private last = Date.now();
  private interval: number | undefined;
  private timer: ReturnType<typeof setTimeout> | undefined;
  /** When the timer was meant to fire. */
  private due = 0;
  /** Set while a check that fired late lets what arrived meanwhile be read before it decides. */
  private settling = false;

  constructor(private readonly silent: (silentForMs: number) => void) {}

  /** Something arrived. `intervalMs` is the healthcheck interval, when the router named it. */
  heard(intervalMs?: number): void {
    this.last = Date.now();
    if (intervalMs === undefined || !(intervalMs > 0)) {
      return;
    }
    if (intervalMs !== this.interval) {
      this.interval = intervalMs;
      this.schedule();
    }
  }

  /**
   * Whether nothing arrived for a whole interval, so the socket may be gone though it has not
   * been taken for dead yet. False until the router named its interval.
   */
  quiet(): boolean {
    return this.interval !== undefined && Date.now() - this.last > this.interval;
  }

  /** Stops watching for good. */
  stop(): void {
    clearTimeout(this.timer);
    this.timer = undefined;
    this.interval = undefined;
  }

  private get limit(): number {
    return (this.interval ?? 0) * HEALTHCHECKS_MISSED;
  }

  private schedule(): void {
    clearTimeout(this.timer);
    if (this.interval === undefined) {
      return;
    }
    this.due = this.last + this.limit;
    this.timer = setTimeout(this.check, Math.max(0, this.due - Date.now()));
    (this.timer as { unref?: () => void }).unref?.();
  }

  private readonly check = (): void => {
    this.timer = undefined;
    if (this.interval === undefined) {
      return;
    }
    const now = Date.now();
    // Fired late: this side was held up (a busy event loop, a laptop asleep, a tab the browser
    // froze), and what arrived meanwhile has not been read yet, since Node runs a late timer before
    // the socket's waiting reads. They get their turn first, and it decides after them.
    const slack = Math.min(STALL_MS, this.interval / 4);
    if (!this.settling && now - this.due > slack) {
      this.settling = true;
      this.timer = setTimeout(this.check, slack);
      (this.timer as { unref?: () => void }).unref?.();
      return;
    }
    this.settling = false;
    const quiet = now - this.last;
    if (quiet >= this.limit) {
      this.interval = undefined;
      this.silent(quiet);
      return;
    }
    this.schedule();
  };
}

/** How long to wait before reconnect attempt `attempt` (from 1), half of it random. */
export function reconnectDelay(
  attempt: number,
  baseMs: number = RECONNECT_DEFAULTS.baseDelayMs,
  maxMs: number = RECONNECT_DEFAULTS.maxDelayMs,
): number {
  const ceiling = Math.min(maxMs, baseMs * 2 ** (attempt - 1));
  return ceiling / 2 + Math.random() * (ceiling / 2);
}

/**
 * @internal A signal that aborts after `ms`, as `AbortSignal.timeout`, which some runtimes the
 * package runs in, such as React Native's Hermes, do not have. `clear` lets go of its timer once
 * what it bounds is over.
 */
export function timeoutSignal(ms: number): { readonly signal: AbortSignal; clear(): void } {
  const controller = new AbortController();
  const timer = setTimeout(() => controller.abort(), ms);
  (timer as { unref?: () => void }).unref?.();
  return { signal: controller.signal, clear: () => clearTimeout(timer) };
}

/** Waits, or stops waiting as soon as `signal` aborts. */
export function wait(ms: number, signal: AbortSignal): Promise<void> {
  return new Promise((resolve) => {
    if (signal.aborted) {
      resolve();
      return;
    }
    const done = () => {
      clearTimeout(timer);
      signal.removeEventListener("abort", done);
      resolve();
    };
    const timer = setTimeout(done, Math.max(0, ms));
    signal.addEventListener("abort", done, { once: true });
  });
}

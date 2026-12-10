// A connector's sign-in in a popup, for `AgentSessionState`'s `signIn`: the web counterpart of
// iOS's `AIWebAuthentication.signIn`.
//
// The state hands over the router's launch page with the sign-in's handoff token in its fragment.
// The popup opens the page without it; the page asks this window for the token, then leaves for
// the provider, clearing its opener on the way. So the page the router finally sends the popup
// back to (the session's `returnUrl`, which runs `completeConnectorSignIn`) reports how it ended
// over a BroadcastChannel instead.

import {
  ConnectorSignInError,
  type ConnectorSignInResult,
  isConnectorSignInStatus,
  readConnectorSignInResult,
} from "@stream-io/stream-agents/react";

/** The BroadcastChannel the return page reports a sign-in's outcome on. */
export const CONNECTOR_SIGN_IN_CHANNEL = "stream-agents-connector-sign-in";

const READY = "va.connector.oauth.ready";
const HANDOFF = "va.connector.oauth.handoff";
const RESULT = "va.connector.oauth.result";

export type PopupSignInOptions = {
  /** The BroadcastChannel name, the return page's too. `CONNECTOR_SIGN_IN_CHANNEL` by default. */
  readonly channelName?: string | undefined;
  /** How often to check whether the person closed the popup, in milliseconds. 500 by default. */
  readonly closedPollIntervalMs?: number | undefined;
  /** The popup's window features. A 520 × 720 popup by default. */
  readonly popupFeatures?: string | undefined;
  readonly popupName?: string | undefined;
  /** How long the launch page has to ask for the token, in milliseconds. 15 s by default. */
  readonly readyTimeoutMs?: number | undefined;
  /** How long to wait for the outcome once the token is handed over, in milliseconds. 10 minutes, the router's consent lifetime, by default. */
  readonly timeoutMs?: number | undefined;
};

// A sign-in waiting for its outcome, in this page.
type PendingSignIn = {
  readonly popup: Window;
  readonly channelName: string;
  handedOff: boolean;
  readonly finish: (connected: boolean) => void;
};

// An outcome that came while several sign-ins of this page waited on its channel. The return
// page closes its own popup once it reports, so it is the one of `candidates`, open when it came,
// whose popup closes next.
type HeldOutcome = { readonly connected: boolean; readonly candidates: Set<PendingSignIn> };

type Listening = { readonly channel: BroadcastChannel | undefined; held: HeldOutcome | undefined };

const pending = new Set<PendingSignIn>();
const listening = new Map<string, Listening>();

// The outcome names the connection, not the sign-in: neither the launch page nor the token says
// which connection a sign-in is for. So an outcome goes to the one sign-in waiting on its channel,
// never to several, and while several wait, to the one whose popup the return page closes.
const deliver = (channelName: string, connected: boolean) => {
  const waiting = [...pending].filter((signIn) => signIn.channelName === channelName && signIn.handedOff);
  const only = waiting.length === 1 ? waiting[0] : undefined;
  if (only) {
    only.finish(connected);
    return;
  }
  const on = listening.get(channelName);
  if (on && waiting.length > 1) {
    on.held = { candidates: new Set(waiting.filter((signIn) => !signIn.popup.closed)), connected };
  }
};

const listen = (signIn: PendingSignIn) => {
  pending.add(signIn);
  if (listening.has(signIn.channelName)) {
    return;
  }
  let channel: BroadcastChannel | undefined;
  if (typeof BroadcastChannel !== "undefined") {
    channel = new BroadcastChannel(signIn.channelName);
    channel.onmessage = (event: MessageEvent) => {
      const data = event.data as { status?: unknown; type?: unknown } | null;
      if (data?.type !== RESULT || !isConnectorSignInStatus(data.status)) {
        return;
      }
      deliver(signIn.channelName, data.status === "connected");
    };
  }
  listening.set(signIn.channelName, { channel, held: undefined });
};

const stopListening = (signIn: PendingSignIn) => {
  pending.delete(signIn);
  const on = listening.get(signIn.channelName);
  on?.held?.candidates.delete(signIn);
  if (on && ![...pending].some((other) => other.channelName === signIn.channelName)) {
    on.channel?.close();
    listening.delete(signIn.channelName);
  }
};

// The outcome held for `signIn`, now that its popup closed, taken so no other sign-in gets it.
const takeHeld = (signIn: PendingSignIn) => {
  const on = listening.get(signIn.channelName);
  if (!on?.held?.candidates.has(signIn)) {
    return undefined;
  }
  const { connected } = on.held;
  on.held = undefined;
  return connected;
};

/**
 * Opens a connector's sign-in in a popup and says whether the person signed in: give it to
 * `AgentSessionState.create` as `signIn`, with the sessions' `returnUrl` a page of this origin
 * that runs `completeConnectorSignIn()`.
 *
 * ```ts
 * const state = AgentSessionState.create(agent, { session: { returnUrl }, signIn: popupSignIn() });
 * ```
 *
 * The popup opens from the click itself, at the launch page without its token, which this
 * window posts to the page's origin once the page asks. It resolves `true` once the return page
 * reports the account connected, and `false` when the popup was closed or the sign-in ended
 * otherwise. It rejects with a `ConnectorSignInError` when it could not be opened. A sign-in
 * opened in the popup another one is waiting in takes its place: the other resolves `false`.
 */
export const popupSignIn = ({
  channelName = CONNECTOR_SIGN_IN_CHANNEL,
  closedPollIntervalMs = 500,
  popupFeatures = "popup,width=520,height=720",
  popupName = "stream-agents-sign-in",
  readyTimeoutMs = 15_000,
  timeoutMs = 10 * 60_000,
}: PopupSignInOptions = {}): ((url: string) => Promise<boolean>) => {
  return (url: string) => {
    const target = new URL(url);
    const handoffToken = new URLSearchParams(target.hash.slice(1)).get("handoff_token");
    if (!handoffToken) {
      return Promise.reject(new ConnectorSignInError("unavailable"));
    }
    // Handed over by message, so it never sits in the popup's address or history.
    target.hash = "";
    // Opened before anything is awaited, so the click still counts as the person's gesture.
    const popup = window.open(target.href, popupName, popupFeatures);
    if (!popup) {
      return Promise.reject(new ConnectorSignInError("blocked"));
    }
    // A popup of the same name is the same window: the sign-in that was in it can't end any more.
    for (const other of pending) {
      if (other.popup === popup) {
        other.finish(false);
      }
    }
    return new Promise<boolean>((resolve, reject) => {
      let done = false;
      const stops: (() => void)[] = [];
      const finish = (outcome: boolean | ConnectorSignInError) => {
        if (done) {
          return;
        }
        done = true;
        stops.forEach((stop) => stop());
        if (outcome instanceof ConnectorSignInError) {
          reject(outcome);
        } else {
          resolve(outcome);
        }
      };

      // Outcomes reported before the token was handed over are another sign-in's.
      const signIn: PendingSignIn = { channelName, finish, handedOff: false, popup };
      listen(signIn);
      stops.push(() => stopListening(signIn));

      const onMessage = (event: MessageEvent) => {
        if (event.source !== popup) {
          return;
        }
        const data = event.data as { status?: unknown; type?: unknown } | null;
        // The return page tells this window, its opener, alone: no other tab's sign-in hears it.
        if (event.origin === window.location.origin && data?.type === RESULT && signIn.handedOff) {
          if (isConnectorSignInStatus(data.status)) {
            finish(data.status === "connected");
          }
          return;
        }
        if (signIn.handedOff || event.origin !== target.origin || data?.type !== READY) {
          return;
        }
        signIn.handedOff = true;
        popup.postMessage({ handoff_token: handoffToken, type: HANDOFF }, target.origin);
      };
      window.addEventListener("message", onMessage);
      stops.push(() => window.removeEventListener("message", onMessage));

      // A launch page that never asks refused this origin as its opener.
      const readyTimer = setTimeout(() => {
        if (!signIn.handedOff) {
          popup.close();
          finish(new ConnectorSignInError("unreachable"));
        }
      }, readyTimeoutMs);
      stops.push(() => clearTimeout(readyTimer));
      const expiryTimer = setTimeout(() => finish(false), Math.max(timeoutMs, readyTimeoutMs));
      stops.push(() => clearTimeout(expiryTimer));

      // A provider's page can sever the popup from this window (Google's consent does), which
      // then looks closed while the person still decides there. So once the token is handed
      // over, a closed popup ends the sign-in only when the person is back on this page.
      const closedTimer = setInterval(() => {
        if (!popup.closed) {
          return;
        }
        const held = takeHeld(signIn);
        if (held !== undefined) {
          finish(held);
        } else if (!signIn.handedOff || document.hasFocus()) {
          finish(false);
        }
      }, closedPollIntervalMs);
      stops.push(() => clearInterval(closedTimer));
    });
  };
};

export type CompleteConnectorSignInOptions = {
  /** The BroadcastChannel name, the same as `popupSignIn`'s. `CONNECTOR_SIGN_IN_CHANNEL` by default. */
  readonly channelName?: string | undefined;
  /** Whether to close the popup once the outcome is reported. True by default. */
  readonly close?: boolean | undefined;
  /** The query to read. `window.location.search` by default. */
  readonly search?: string | undefined;
};

/**
 * Runs on the page a sign-in comes back to, the sessions' `returnUrl`: reads `connection_id` and
 * `status` from its query, reports them to the page that opened the sign-in, and closes the
 * popup. Returns what it read, or null when the query holds no outcome.
 *
 * ```ts
 * // connected.html
 * import { completeConnectorSignIn } from "@stream-io/stream-agents-react";
 * completeConnectorSignIn();
 * ```
 */
export const completeConnectorSignIn = ({
  channelName = CONNECTOR_SIGN_IN_CHANNEL,
  close = true,
  search = typeof window === "undefined" ? "" : window.location.search,
}: CompleteConnectorSignInOptions = {}): ConnectorSignInResult | null => {
  const result = readConnectorSignInResult(search);
  if (!result) {
    return null;
  }
  const outcome = { connection_id: result.connectionId, status: result.status, type: RESULT };
  // The window that opened the sign-in, when the popup still knows it: told alone, so a sign-in
  // waiting in another tab doesn't take this one's outcome. A provider's page can sever the
  // popup from it, and then every tab of this origin listening on the channel is told.
  const opener = typeof window === "undefined" ? null : (window.opener as Window | null);
  if (opener && !opener.closed) {
    opener.postMessage(outcome, window.location.origin);
  } else if (typeof BroadcastChannel !== "undefined") {
    const channel = new BroadcastChannel(channelName);
    channel.postMessage(outcome);
    channel.close();
  }
  if (close && typeof window !== "undefined") {
    window.close();
  }
  return result;
};

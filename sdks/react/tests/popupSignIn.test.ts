import { afterEach, describe, expect, it } from "vitest";

import {
  completeConnectorSignIn,
  CONNECTOR_SIGN_IN_CHANNEL,
  ConnectorSignInError,
  popupSignIn,
} from "../src/index.js";

const LAUNCH = "https://router.example/v1/connectors/attempts/a1/launch";
const TOKEN = "a+b&c=d";

/** The launch page as the state hands it over: the token percent-encoded in its fragment. */
const handedOver = `${LAUNCH}#handoff_token=${encodeURIComponent(TOKEN)}`;

/** A popup window, recording what this page posts it. */
class Popup {
  closed = false;
  readonly posted: { data: unknown; origin: string }[] = [];
  postMessage(data: unknown, origin: string) {
    this.posted.push({ data, origin });
  }
  close() {
    this.closed = true;
  }
}

const { open } = window;

/**
 * The browser's `window.open`, as a fixture that records what it was asked to open and opens
 * `popup`, or nothing, as when the browser blocks it.
 */
function opening(popup: Popup | null) {
  const opened: string[] = [];
  window.open = (url?: string | URL) => {
    opened.push(String(url));
    return popup as unknown as Window;
  };
  return opened;
}

/** As `opening`, a popup for each sign-in in turn. */
function openingEach(...popups: Popup[]) {
  window.open = () => (popups.shift() ?? null) as unknown as Window;
}

/**
 * Settles once the next outcome is reported on the channel: after every sign-in that was already
 * listening has read it, since a channel's message reaches its listeners in the order they began.
 */
const nextOutcome = () =>
  new Promise<void>((resolve) => {
    const channel = new BroadcastChannel(CONNECTOR_SIGN_IN_CHANNEL);
    channel.onmessage = () => {
      channel.close();
      resolve();
    };
  });

const PENDING = Symbol("pending");

/** What `promise` settled with by now, or `PENDING`. */
const settledYet = <T>(promise: Promise<T>) => Promise.race([promise, Promise.resolve(PENDING)]);

/** The launch page asking its opener for the token, from `origin`. */
const ready = (source: unknown, origin: string) =>
  window.dispatchEvent(new MessageEvent("message", { data: { type: "va.connector.oauth.ready" }, origin, source: source as Window }));

afterEach(() => {
  window.open = open;
});

describe("popupSignIn", () => {
  it("opens the launch page without its token, and hands the token only to the popup at the page's origin once it asks", async () => {
    const popup = new Popup();
    const opened = opening(popup);

    const signingIn = popupSignIn({ closedPollIntervalMs: 5 })(handedOver);
    expect(opened).toEqual([LAUNCH]);

    ready(popup, "https://evil.example");
    ready(new Popup(), "https://router.example");
    expect(popup.posted).toEqual([]);

    ready(popup, "https://router.example");
    expect(popup.posted).toEqual([
      { data: { handoff_token: TOKEN, type: "va.connector.oauth.handoff" }, origin: "https://router.example" },
    ]);

    completeConnectorSignIn({ close: false, search: "?connection_id=conn_1&status=connected" });
    await expect(signingIn).resolves.toBe(true);
  });

  it("says the person did not sign in when the return page reports anything but connected", async () => {
    const popup = new Popup();
    opening(popup);
    const signingIn = popupSignIn()(handedOver);
    ready(popup, "https://router.example");

    completeConnectorSignIn({ close: false, search: "?connection_id=conn_1&status=denied" });

    await expect(signingIn).resolves.toBe(false);
  });

  it("ignores an outcome reported before the token was handed over", async () => {
    const popup = new Popup();
    opening(popup);
    const signingIn = popupSignIn({ closedPollIntervalMs: 5 })(handedOver);

    const reported = nextOutcome();
    completeConnectorSignIn({ close: false, search: "?connection_id=conn_1&status=connected" });
    await reported;
    expect(await settledYet(signingIn)).toBe(PENDING);

    popup.closed = true;
    await expect(signingIn).resolves.toBe(false);
  });

  it("gives an outcome only to the sign-in whose popup reported it, while another waits", async () => {
    const [first, second] = [new Popup(), new Popup()];
    openingEach(first, second);
    const signingInFirst = popupSignIn({ closedPollIntervalMs: 5, popupName: "first" })(handedOver);
    const signingInSecond = popupSignIn({ closedPollIntervalMs: 5, popupName: "second" })(handedOver);
    ready(first, "https://router.example");
    ready(second, "https://router.example");

    // The second's return page reports, then closes its popup.
    let reported = nextOutcome();
    completeConnectorSignIn({ close: false, search: "?connection_id=conn_2&status=denied" });
    await reported;
    second.closed = true;

    await expect(signingInSecond).resolves.toBe(false);
    expect(await settledYet(signingInFirst)).toBe(PENDING);

    reported = nextOutcome();
    completeConnectorSignIn({ close: false, search: "?connection_id=conn_1&status=connected" });
    await reported;
    await expect(signingInFirst).resolves.toBe(true);
  });

  it("takes an outcome told to this window only from its own popup, so another tab's never ends it", async () => {
    const [first, second] = [new Popup(), new Popup()];
    openingEach(first, second);
    const signingInFirst = popupSignIn({ closedPollIntervalMs: 5, popupName: "first" })(handedOver);
    const signingInSecond = popupSignIn({ closedPollIntervalMs: 5, popupName: "second" })(handedOver);
    ready(first, "https://router.example");
    ready(second, "https://router.example");
    const told = (source: unknown, status: string) =>
      window.dispatchEvent(
        new MessageEvent("message", {
          data: { connection_id: "conn_1", status, type: "va.connector.oauth.result" },
          origin: window.location.origin,
          source: source as Window,
        }),
      );

    told(new Popup(), "connected");
    told(second, "denied");

    await expect(signingInSecond).resolves.toBe(false);
    expect(await settledYet(signingInFirst)).toBe(PENDING);
    told(first, "connected");
    await expect(signingInFirst).resolves.toBe(true);
  });

  it("ends a sign-in whose popup another one opens in, and gives the outcome to the newer only", async () => {
    const popup = new Popup();
    opening(popup);
    const earlier = popupSignIn({ closedPollIntervalMs: 5 })(handedOver);
    ready(popup, "https://router.example");

    const later = popupSignIn({ closedPollIntervalMs: 5 })(handedOver);
    await expect(earlier).resolves.toBe(false);

    ready(popup, "https://router.example");
    completeConnectorSignIn({ close: false, search: "?connection_id=conn_1&status=connected" });
    await expect(later).resolves.toBe(true);
  });

  it("says the person did not sign in when they close the popup before the page asks", async () => {
    const popup = new Popup();
    opening(popup);
    const signingIn = popupSignIn({ closedPollIntervalMs: 5 })(handedOver);

    popup.closed = true;

    await expect(signingIn).resolves.toBe(false);
  });

  it("fails when the browser blocks the popup, or the page carries no token to hand over", async () => {
    opening(null);

    await expect(popupSignIn()(handedOver)).rejects.toMatchObject({ reason: "blocked" });
    await expect(popupSignIn()(LAUNCH)).rejects.toBeInstanceOf(ConnectorSignInError);
  });

  it("fails, closing the popup, when the launch page never asks for the token", async () => {
    const popup = new Popup();
    opening(popup);

    await expect(popupSignIn({ readyTimeoutMs: 10 })(handedOver)).rejects.toMatchObject({ reason: "unreachable" });
    expect(popup.closed).toBe(true);
  });
});

describe("completeConnectorSignIn", () => {
  it("tells the window that opened the sign-in alone, and every tab only when the popup lost it", async () => {
    const opener = new Popup();
    Object.defineProperty(window, "opener", { configurable: true, value: opener });
    const heard: unknown[] = [];
    const channel = new BroadcastChannel(CONNECTOR_SIGN_IN_CHANNEL);
    channel.onmessage = (event) => heard.push(event.data);
    try {
      completeConnectorSignIn({ close: false, search: "?connection_id=conn_1&status=connected" });
      expect(opener.posted).toEqual([
        { data: { connection_id: "conn_1", status: "connected", type: "va.connector.oauth.result" }, origin: window.location.origin },
      ]);

      Object.defineProperty(window, "opener", { configurable: true, value: null });
      const reported = nextOutcome();
      completeConnectorSignIn({ close: false, search: "?connection_id=conn_2&status=denied" });
      await reported;
      expect(heard).toEqual([{ connection_id: "conn_2", status: "denied", type: "va.connector.oauth.result" }]);
    } finally {
      channel.close();
      Object.defineProperty(window, "opener", { configurable: true, value: null });
    }
  });


  it("reports nothing for a query without an outcome", () => {
    expect(completeConnectorSignIn({ close: false, search: "" })).toBeNull();
    expect(completeConnectorSignIn({ close: false, search: "?connection_id=conn_1&status=hacked" })).toBeNull();
  });
});

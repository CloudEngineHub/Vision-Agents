// A connector's sign-in as both views see it come back: the outcome the router sends to the
// sessions' return URL, and why a sign-in couldn't open. How it opens is each platform's own:
// `popupSignIn` on the web, `authSessionSignIn` on React Native.

/** How the router says a sign-in ended, in the return URL's `status` query parameter. */
export type ConnectorSignInStatus = "connected" | "denied" | "failed" | "account_mismatch";

const OUTCOMES: readonly string[] = ["connected", "denied", "failed", "account_mismatch"] satisfies ConnectorSignInStatus[];

const CONNECTION_ID = /^[\w-]{1,128}$/;

/** Whether `value` is a status the router ends a sign-in with. */
export function isConnectorSignInStatus(value: unknown): value is ConnectorSignInStatus {
  return typeof value === "string" && OUTCOMES.includes(value);
}

/** A sign-in's outcome, as the return URL says it. */
export type ConnectorSignInResult = {
  readonly connectionId: string;
  readonly status: ConnectorSignInStatus;
};

/**
 * Why a sign-in could not be opened. On the web: the browser blocked the popup (`blocked`), the
 * launch page never asked for the token, as when it does not take it from this origin
 * (`unreachable`), or the page carries no token to hand it (`unavailable`). On React Native: the
 * app was built without the package's native code (`unavailable`), or the platform's session
 * failed to open (`failed`). The card then says the sign-in couldn't open.
 */
export class ConnectorSignInError extends Error {
  readonly reason: "blocked" | "unreachable" | "unavailable" | "failed";

  constructor(reason: ConnectorSignInError["reason"], message?: string) {
    super(message ?? `The sign-in couldn't be opened (${reason}).`);
    this.name = "ConnectorSignInError";
    this.reason = reason;
  }
}

/**
 * Reads the router's redirect to the return URL, `…?connection_id=…&status=…`, from the whole URL
 * or from its query alone, as `location.search` gives it. Null when it holds no outcome the router
 * sends. Read without `URL`, whose parts throw on React Native before 0.80.
 */
export const readConnectorSignInResult = (returned: string): ConnectorSignInResult | null => {
  const address = returned.split("#")[0] ?? "";
  const start = address.indexOf("?");
  const query = start === -1 ? address : address.slice(start + 1);
  const params: Record<string, string> = {};
  for (const pair of query.split("&")) {
    // A value is what follows the first `=`, whatever it holds.
    const split = pair.indexOf("=");
    const name = split === -1 ? pair : pair.slice(0, split);
    const value = split === -1 ? "" : pair.slice(split + 1);
    if (!name) continue;
    try {
      params[decodeURIComponent(name)] = decodeURIComponent(value.replace(/\+/g, " "));
    } catch {
      // A parameter that isn't valid percent-encoding is left out.
    }
  }
  const connectionId = params.connection_id ?? "";
  const status = params.status;
  if (!CONNECTION_ID.test(connectionId) || !isConnectorSignInStatus(status)) return null;
  return { connectionId, status };
};

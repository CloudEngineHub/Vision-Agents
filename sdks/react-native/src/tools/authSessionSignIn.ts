import { ConnectorSignInError, readConnectorSignInResult } from "@stream-io/stream-agents/react";

import NativeStreamAgentsAgent from "../native-specs/NativeStreamAgentsAgent";

// A connector's sign-in in the platform's web authentication session, for `AgentSessionState`'s
// `signIn`: the counterpart of iOS's `AIWebAuthentication.signIn`, and of `popupSignIn` on the web.
//
// The state hands over the router's launch page with the handoff token in its fragment, which no
// server sees, and the session opens it as it is (`ASWebAuthenticationSession` on iOS, an Auth Tab
// or a Custom Tab on Android). The page goes to the provider, which sends the person back through
// the router to the session's return URL, on this app's scheme, with how it ended in the query.

export type AuthSessionSignInOptions = {
  /**
   * Your app's own URL scheme, such as `com.example.app`. It is the scheme of the return URL your
   * sessions give their sign-ins (`returnUrl`), which the sign-in comes back to. Written as a
   * URL's start, such as `myapp://`, it is read as `myapp`.
   */
  readonly callbackScheme: string;
};

/**
 * Opens a connector's sign-in in the platform's web authentication session and says whether the
 * person signed in: give it to `AgentSessionState.create` as `signIn`, with the sessions'
 * `returnUrl` on `callbackScheme`.
 *
 * ```ts
 * const state = AgentSessionState.create(agent, {
 *   session: { returnUrl: 'myapp://signed-in' },
 *   signIn: authSessionSignIn({ callbackScheme: 'myapp' }),
 * });
 * ```
 *
 * It resolves `true` when the return URL says the account is connected, and `false` when the
 * person closed the sign-in or it ended otherwise, so the card offers it again. It rejects with a
 * `ConnectorSignInError` when the sign-in couldn't be opened.
 */
export const authSessionSignIn = ({
  callbackScheme: written,
}: AuthSessionSignInOptions): ((url: string) => Promise<boolean>) => {
  // The scheme alone, as iOS's web authentication session takes it: `myapp://` would never match
  // the return URL there, or be refused.
  const callbackScheme = written.trim().replace(/:\/*$/, "");
  return async (url: string) => {
    if (!NativeStreamAgentsAgent) throw new ConnectorSignInError("unavailable");
    let returned: string;
    try {
      returned = await NativeStreamAgentsAgent.openAuthSession(url, callbackScheme);
    } catch (error) {
      throw new ConnectorSignInError(
        "failed",
        error instanceof Error ? error.message : undefined,
      );
    }
    // Nothing comes back when the person closed the sheet or the tab.
    if (returned === "") return false;
    return readConnectorSignInResult(returned)?.status === "connected";
  };
};

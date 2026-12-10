import type { AgentSessionStateValue } from "../../agent-session-state.js";
import type { CoreAgentStrings } from "../strings.js";

/** Why a session could not be opened: `SessionConnectionState` when it is `failed`. */
export type SessionFailure = Extract<AgentSessionStateValue["connection"], { kind: "failed" }>;

/** What a failed session says: offline or not, the title and the message under it. */
export const sessionFailureText = (
  failure: SessionFailure,
  strings: Pick<CoreAgentStrings, "connectionFailedTitle" | "offlineMessage" | "offlineTitle">,
): { readonly title: string; readonly message: string } =>
  failure.isOffline
    ? { message: strings.offlineMessage, title: strings.offlineTitle }
    : { message: failure.message, title: strings.connectionFailedTitle };

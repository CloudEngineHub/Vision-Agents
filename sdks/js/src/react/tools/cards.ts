import type { AIToolApproval, AIToolAuthorization } from "../../agent-session-state.js";
import type { CoreAgentStrings } from "../strings.js";

/** What an approval card says under its title: the agent's reason, as a sentence, then what allowing the call shares. */
export function approvalLines(approval: AIToolApproval): string[] {
  const lines: string[] = [];
  const reason = approval.reason?.trim();
  if (reason) {
    const sentence = reason.charAt(0).toUpperCase() + reason.slice(1);
    lines.push(/[.!?…]$/.test(sentence) ? sentence : `${sentence}.`);
  }
  if (approval.message) {
    lines.push(approval.message);
  }
  return lines;
}

/**
 * What a sign-in card says once the sign-in is over: connected, declined, expired, or that it
 * didn't complete. Undefined while it is still open.
 */
export function toolAuthorizationOutcome(
  authorization: AIToolAuthorization,
  strings: Pick<CoreAgentStrings, "connectedTo" | "notConnected" | "signInDidntComplete" | "signInExpired">,
): string | undefined {
  switch (authorization.status) {
    case undefined:
      return undefined;
    case "connected":
      return strings.connectedTo(authorization.providerName ?? authorization.title);
    case "declined":
      return strings.notConnected;
    case "expired":
      return strings.signInExpired;
    default:
      return strings.signInDidntComplete;
  }
}

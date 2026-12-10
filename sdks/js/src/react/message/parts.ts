import type {
  AgentSessionState,
  AIToolApproval,
  AIToolAuthorization,
  AIToolCall,
  MessagePart,
  SourcePart,
  ToolPart,
} from "../../agent-session-state.js";
import { isToolCallFinished } from "../internal/status.js";

/**
 * What a reply shows, in order: each part, but its sources next to each other in one row. `key`
 * names the part across renders (a round, a call or a source by its id, the rest by position), for
 * a list that keys by part; one that keeps its views by position, to reuse them, can ignore it.
 */
export type ShownPart =
  | { readonly key: string; readonly part: MessagePart }
  | { readonly key: string; readonly sources: SourcePart[] };

function partKey(part: MessagePart, index: number): string {
  switch (part.type) {
    case "reasoning":
    case "other":
      return `${part.type}-${part.id}`;
    case "tool":
      return `tool-${part.call.id}`;
    default:
      return `${part.type}-${index}`;
  }
}

/** The parts of a reply in their order, the sources next to each other in one row. */
export function shownParts(parts: readonly MessagePart[]): ShownPart[] {
  const shown: ShownPart[] = [];
  parts.forEach((part, index) => {
    if (part.type !== "source") {
      shown.push({ key: partKey(part, index), part });
      return;
    }
    const last = shown[shown.length - 1];
    if (last && "sources" in last) {
      last.sources.push(part);
    } else {
      shown.push({ key: `sources-${part.id}`, sources: [part] });
    }
  });
  return shown;
}

/**
 * The tool calls of a reply whose rows show. Once the reply has words, in `text` or a text part,
 * its calls that are over have done their part: only those still under way and a failure, which
 * stays in the history to say what went wrong, keep their rows. A sign-in to retry shows in place
 * of a row either way (`toolPartView`).
 */
export function visibleToolParts(parts: readonly MessagePart[], text: string): ReadonlySet<ToolPart> {
  const said = text.trim() !== "" || parts.some((part) => part.type === "text" && part.text.trim() !== "");
  const visible = new Set<ToolPart>();
  for (const part of parts) {
    if (part.type === "tool" && !(said && isToolCallFinished(part.call) && part.call.status !== "failed")) {
      visible.add(part);
    }
  }
  return visible;
}

/** What answers a tool call's question or sign-in: a conversation's actions, or the app's own. */
export type ToolCallActions = {
  readonly onDecideTool: ((toolCallId: string, allowed: boolean) => void) | undefined;
  readonly onConnectTool: ((toolCallId: string) => void) | undefined;
  readonly onDeclineAuthorization: ((toolCallId: string) => void) | undefined;
  readonly onRetryAuthorization: ((call: AIToolCall) => void) | undefined;
};

/** The actions of `state`, where `actions` names none of its own. */
export function toolCallActions(
  state: AgentSessionState | undefined,
  actions: Partial<ToolCallActions> = {},
): ToolCallActions {
  return {
    onDecideTool: actions.onDecideTool ?? (state ? (id, allowed) => state.decideTool(id, allowed) : undefined),
    onConnectTool: actions.onConnectTool ?? (state ? (id) => state.connectTool(id) : undefined),
    onDeclineAuthorization:
      actions.onDeclineAuthorization ?? (state ? (id) => state.declineToolAuthorization(id) : undefined),
    onRetryAuthorization:
      actions.onRetryAuthorization ?? (state ? (call) => state.retryToolAuthorization(call) : undefined),
  };
}

/**
 * What a tool call of a reply shows. A call can show its row and its question at once, so each
 * piece is decided on its own, with what answers it.
 */
export type ToolPartView = {
  /** In place of its row, a sign-in that expired or failed, to start again with this. */
  readonly retry: ((call: AIToolCall) => void) | undefined;
  /** Whether its row shows. */
  readonly showsRow: boolean;
  /** Its question, while it waits for one with an approval to show, and what answers it. */
  readonly question: { readonly approval: AIToolApproval; readonly decide: (allowed: boolean) => void } | undefined;
  /** Its sign-in, while it waits for one with a page to sign in at, and what answers it. */
  readonly signIn:
    | { readonly authorization: AIToolAuthorization; readonly connect: () => void; readonly decline: () => void }
    | undefined;
};

/**
 * What a tool call of a reply shows: its row (unless `showToolCalls` is false), or a sign-in to
 * retry in its place, then, while it waits for the person here, its question or its sign-in. Each
 * shows only when `actions` can answer it.
 */
export function toolPartView(call: AIToolCall, actions: ToolCallActions, showToolCalls = true): ToolPartView {
  const { onConnectTool, onDecideTool, onDeclineAuthorization, onRetryAuthorization } = actions;
  const { approval, authorization } = call;
  const retry = authorization?.canRetry ? onRetryAuthorization : undefined;
  return {
    retry,
    showsRow: !retry && showToolCalls,
    question:
      call.status === "awaiting_approval" && approval && onDecideTool
        ? { approval, decide: (allowed) => onDecideTool(call.id, allowed) }
        : undefined,
    signIn:
      call.status === "awaiting_authorization" && authorization?.url && onConnectTool && onDeclineAuthorization
        ? { authorization, connect: () => onConnectTool(call.id), decline: () => onDeclineAuthorization(call.id) }
        : undefined,
  };
}

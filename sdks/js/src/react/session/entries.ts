import type { AIMessage, MessageAttachment, MessagePart, UIPart } from "../../agent-session-state.js";
import { randomUUID } from "../../responses.js";
import { isToolCallFinished } from "../internal/status.js";

/** The person's question on its way, shown until the conversation has its copy. */
export type AIPendingMessage = {
  /** The id its row shows under: a new one for each question, which the state shows under one id. */
  readonly id: string;
  readonly text: string;
  readonly attachments: readonly MessageAttachment[];
  /** The question as the state shows it, `isPending`. */
  readonly message: AIMessage;
};

/** A row of the list: a message, or the person's question on its way. */
export type MessageListEntry = {
  /** The message's id, or, for the copy of a question that was on its way, that question's. */
  readonly id: string;
  readonly isFromUser: boolean;
  /** Whether it is a reply that ends the conversation. */
  isLatestReply: boolean;
  /** The message, or undefined for a question on its way. */
  readonly message: AIMessage | undefined;
  /** The question on its way, until its copy arrives. */
  readonly pending: AIPendingMessage | undefined;
  /** What the person sent with a question on its way, which its copy shows rather than load it again. */
  readonly sentAttachments: readonly MessageAttachment[];
};

/** The person's question and the replies to it. */
export type MessageListTurn = { readonly entries: MessageListEntry[]; readonly id: string };

/** Whether a reply's generated UI shows, such as `AIUIHost.canShow`. */
export type CanShowUI = (part: UIPart) => boolean;

const showsNoUI: CanShowUI = () => false;

/** The UI the agent wrote for a reply, if any. */
export const uiPartOf = (message: AIMessage): UIPart | undefined => {
  for (const part of message.parts) {
    if (part.type === "ui") {
      return part;
    }
  }
  return undefined;
};

// A reply the agent has started but that has nothing to show yet: no text, steps or attachments,
// and no UI that `canShowUI` says shows.
const showsNothing = (message: AIMessage, canShowUI: CanShowUI) =>
  message.role !== "user" &&
  message.text === "" &&
  !message.attachments.length &&
  message.parts.every((part) =>
    part.type === "text" ? part.text === "" : part.type === "ui" ? !canShowUI(part) : false,
  );

/**
 * Whether a finished reply has other versions to switch to. One with nothing in it, as a version
 * the agent couldn't write, still shows, for its switcher: the only way back to the others.
 */
export const hasOtherReplyVersions = (message: AIMessage) =>
  message.role !== "user" && !message.isGenerating && message.branch?.of === "reply" && message.branch.count > 1;

// Whether a step is over: a round of reasoning that stopped streaming, or a call that finished.
// Text, UI and the pages it cites are the answer, not steps.
const isStepOver = (part: MessagePart) =>
  part.type === "reasoning" ? !part.isStreaming : part.type === "tool" ? isToolCallFinished(part.call) : true;

const isStep = (part: MessagePart) => part.type === "reasoning" || part.type === "tool" || part.type === "other";

/**
 * Whether the reply is being written, took steps that are all over, and shows no UI: once its
 * answer stops growing, the agent is thinking again, between its steps. An agent's backend can
 * write a round of reasoning as a step only once it is done, so nothing would show meanwhile. A
 * step still going, such as a call waiting for the person, shows itself instead.
 */
export const hasFinishedSteps = (message: AIMessage | undefined, canShowUI: CanShowUI = showsNoUI): message is AIMessage =>
  !!message &&
  message.role !== "user" &&
  message.isGenerating &&
  message.parts.some(isStep) &&
  message.parts.every(isStepOver) &&
  !message.parts.some((part) => part.type === "ui" && canShowUI(part));

/**
 * Groups the rows into turns, each starting with one of the person's messages. A row that started
 * a turn, kept in `starts`, keeps starting one: a reply that opened the first page loaded stays the
 * start of its turn when older messages load above it, so the turn keeps its key.
 */
export const turnsOf = (entries: readonly MessageListEntry[], starts = new Set<string>()): MessageListTurn[] =>
  entries.reduce<MessageListTurn[]>((turns, entry) => {
    const last = turns[turns.length - 1];
    if (!last || entry.isFromUser || starts.has(entry.id)) {
      starts.add(entry.id);
      turns.push({ entries: [entry], id: entry.id });
    } else {
      last.entries.push(entry);
    }
    return turns;
  }, []);

/**
 * Follows the person's question on its way until its copy arrives in the messages, so the copy
 * takes over its row, and its key, without a flicker. The counterpart of iOS's
 * `AIPendingMessageTracker`.
 */
export class AIPendingMessageTracker {
  // The person's messages each question's copy cannot be: those there were when it was first
  // seen, and those that arrived since without being its copy, such as older ones.
  private seen = new Map<string, Set<string>>();
  // The question each copy took over, by the copy's id.
  private copies = new Map<string, AIPendingMessage>();
  // The question of the last update, whose copy can arrive in the update that stops showing it.
  private lastPending: AIPendingMessage | undefined;
  // The person's messages as of the last update, null before the first one.
  private lastSent: Set<string> | null = null;
  // The id the question on its way shows under, a new one for each question.
  private pendingId: { text: string; id: string } | undefined;

  /** A conversation's messages apart from the person's question on its way, and that question. */
  split(messages: readonly AIMessage[]): { messages: readonly AIMessage[]; pending: AIPendingMessage | undefined } {
    const last = messages[messages.length - 1];
    if (!last?.isPending) {
      this.pendingId = undefined;
      return { messages, pending: undefined };
    }
    const id = this.pendingId?.text === last.text ? this.pendingId.id : `pending-${randomUUID()}`;
    this.pendingId = { text: last.text, id };
    return { messages: messages.slice(0, -1), pending: { id, text: last.text, attachments: last.attachments, message: last } };
  }

  /**
   * The rows of a conversation: its messages, apart from replies with nothing to show yet, and a
   * question on its way until its copy arrives. A reply's UI shows when `canShowUI` says.
   */
  entries(
    messages: readonly AIMessage[],
    pending: AIPendingMessage | undefined,
    canShowUI: CanShowUI = showsNoUI,
  ): MessageListEntry[] {
    let showsPending = !!pending;
    const sent = messages.filter((message) => message.role === "user");
    const ids = new Set(sent.map((message) => message.id));
    // A copy that arrives in the update that stops showing its question still takes over its
    // row. Only then: a question asked later is not the copy of one that failed.
    const awaited = pending ?? this.lastPending;
    if (awaited) {
      let known = this.seen.get(awaited.id);
      if (!known) {
        known = new Set(ids);
        // The person's message that arrived with this update can be the copy.
        const newestFromUser = sent[sent.length - 1]?.id;
        if (this.lastSent !== null && newestFromUser !== undefined && !this.lastSent.has(newestFromUser)) {
          known.delete(newestFromUser);
        }
      }
      const matched = [...this.copies].find(([copyId, original]) => original.id === awaited.id && ids.has(copyId))?.[0];
      const copy = matched ?? this.copyOf(awaited, sent, known);
      if (copy !== undefined) {
        if (!this.copies.has(copy)) {
          this.copies.set(copy, awaited);
        }
        showsPending = false;
      } else if (pending) {
        this.seen.set(awaited.id, new Set([...known, ...ids]));
      }
    }
    // Only the question still on its way, whose copy hasn't arrived, needs what it has seen.
    for (const id of this.seen.keys()) {
      if (id !== pending?.id || !showsPending) {
        this.seen.delete(id);
      }
    }
    this.lastPending = pending;
    this.lastSent = ids;

    const entries: MessageListEntry[] = messages
      .filter((message) => !showsNothing(message, canShowUI) || hasOtherReplyVersions(message))
      .map((message) => {
        const taken = this.copies.get(message.id);
        return {
          id: taken?.id ?? message.id,
          isFromUser: message.role === "user",
          isLatestReply: false,
          message,
          pending: undefined,
          sentAttachments: taken?.attachments ?? [],
        };
      });
    if (showsPending && pending) {
      entries.push({
        id: pending.id,
        isFromUser: true,
        isLatestReply: false,
        message: undefined,
        pending,
        sentAttachments: [],
      });
    }
    const last = entries[entries.length - 1];
    if (last && !last.isFromUser) {
      last.isLatestReply = true;
    }
    return entries;
  }

  // The copy of a question that was on its way: the person's first message after those known,
  // which older messages loading above cannot be. With none of theirs known, it is their latest,
  // when that is the only new one or says the same.
  private copyOf(pending: AIPendingMessage, sent: readonly AIMessage[], known: Set<string>): string | undefined {
    const ids = sent.map((message) => message.id);
    if (ids.includes(pending.id)) {
      return pending.id;
    }
    let lastKnown = -1;
    ids.forEach((id, index) => {
      if (known.has(id)) {
        lastKnown = index;
      }
    });
    if (lastKnown >= 0) {
      return ids[lastKnown + 1];
    }
    const fresh = sent.filter((message) => !known.has(message.id));
    const latest = fresh[fresh.length - 1];
    if (!latest || (fresh.length !== 1 && latest.text !== pending.text)) {
      return undefined;
    }
    return latest.id;
  }
}


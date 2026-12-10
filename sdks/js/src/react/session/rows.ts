import { useMemo, useRef, useState } from "react";

import type { AIMessage, ThinkingStatus } from "../../agent-session-state.js";
import { useIsomorphicLayoutEffect } from "../internal/hooks.js";
import { isAnswering } from "../internal/status.js";
import {
  AIPendingMessageTracker,
  type CanShowUI,
  hasFinishedSteps,
  type MessageListEntry,
  type MessageListTurn,
  turnsOf,
} from "./entries.js";
import { firstStepOf, sameMessageAttachments } from "./list.js";

/**
 * Where a row is: the first of a turn, or within one. The first turn has the same room above it as
 * the others, so older messages arriving above it leave it where it is.
 */
export type RowPosition = "turn" | "message";

/** A row of the list: one message, with the turn it belongs to. */
export type EntryRow = {
  readonly entry: MessageListEntry;
  readonly key: string;
  readonly kind: "entry";
  readonly position: RowPosition;
  readonly turnKey: string;
  /** The turn's first round of thinking, which takes over the seconds the turn was seen thinking. */
  readonly firstStepId: string | undefined;
  /**
   * When the agent started thinking again between the steps of this reply, which is being
   * written, and which its seconds count from. It thinks under the reply, in the reply's row, so
   * it moves with the reply's steps as they fold.
   */
  readonly thinkingSince: number | undefined;
};

/**
 * What ends the latest turn: the agent thinking, and the `Footer` slot. A row of its own rather
 * than the list's footer: a list that lays its rows out itself keeps the room it leaves under the
 * latest turn, while a footer that goes away shrinks the content at once, which moves the view.
 */
export type TailRow = {
  readonly isThinking: boolean;
  readonly key: string;
  readonly kind: "tail";
  readonly turnKey: string;
  readonly firstStepId: string | undefined;
};

export type MessageListRow = EntryRow | TailRow;

/**
 * A turn as a list that lays turns out as blocks shows it, such as the web's, which pins a new
 * question to the top of what is visible: its messages' rows, then, for the latest, what ends it.
 */
export type MessageListTurnRows = {
  readonly id: string;
  readonly rows: readonly EntryRow[];
  readonly tail: TailRow | undefined;
};

/**
 * What `useMessageListRows` tells of the latest turn's thinking, so its first round of reasoning
 * can take over the seconds it was seen thinking: the views' `AIThinkingClock`.
 */
export type TurnThinkingClock = {
  update(latest: string | undefined, isThinking: boolean, hasReplies: boolean, hasFirstStep: boolean): void;
};

const TAIL_KEY = "ai-message-list-tail";

// What the latest message was at the last render, to tell whether its answer grew since, and when
// the agent started thinking between its steps, if it is.
type BetweenSteps = {
  messageId: string | undefined;
  textLength: number;
  since: number | undefined;
  stepsKey: string | undefined;
};

// Whether a row can be kept as it was: a list renders a row again only for a new item.
const isSameRow = (row: EntryRow, next: Omit<EntryRow, "key">) =>
  row.entry.message === next.entry.message &&
  row.entry.pending === next.entry.pending &&
  row.entry.isLatestReply === next.entry.isLatestReply &&
  sameMessageAttachments(row.entry.sentAttachments, next.entry.sentAttachments) &&
  row.firstStepId === next.firstStepId &&
  row.thinkingSince === next.thinkingSince &&
  row.position === next.position &&
  row.turnKey === next.turnKey;

export type MessageListRows = {
  /** The key of the latest turn's first row, which pins to the top: `undefined` with no turns. */
  readonly anchorKey: string | undefined;
  /** The rows to list: each message, then what ends the latest turn while there is any. */
  readonly rows: MessageListRow[];
  /** The same rows by turn, oldest first. A turn whose rows are unchanged keeps its object. */
  readonly turns: MessageListTurnRows[];
};

// Whether a turn can be kept as it was: its rows and what ends it are the same objects.
const isSameTurn = (turn: MessageListTurnRows, rows: readonly EntryRow[], tail: TailRow | undefined) =>
  turn.tail === tail && turn.rows.length === rows.length && turn.rows.every((row, index) => row === rows[index]);

/**
 * The conversation as rows for a list: its messages grouped into turns, the person's question on
 * its way until its copy arrives, the agent thinking under the latest turn, or under its reply
 * between the reply's steps, and what ends the latest turn. Each unchanged row keeps its object, so
 * the list renders only the rows that changed. Knows nothing about the list itself.
 *
 * `clock` is told, before the views below read it, when the latest turn starts and stops thinking.
 */
export const useMessageListRows = ({
  canShowUI,
  clock,
  messages: all,
  status,
}: {
  /** Whether a reply's generated UI shows, such as `AIUIHost.canShow`. None shows without it. */
  readonly canShowUI: CanShowUI | undefined;
  readonly clock: TurnThinkingClock;
  readonly messages: readonly AIMessage[];
  readonly status: ThinkingStatus;
}): MessageListRows => {
  const [tracker] = useState(() => new AIPendingMessageTracker());

  const { entries, messages, pending } = useMemo(() => {
    const { messages, pending } = tracker.split(all);
    return { entries: tracker.entries(messages, pending, canShowUI), messages, pending };
  }, [all, canShowUI, tracker]);
  // The agent thinks under the person's question until its reply shows something.
  const thinking = isAnswering(status) && (entries[entries.length - 1]?.isFromUser ?? !!pending);

  // The agent thinking again between the latest reply's steps: from the update in which a step
  // ended without the answer growing, until the answer grows. A step that ends together with more
  // of the answer means the answer is under way.
  const lastMessage = messages[messages.length - 1];
  const stepsKey = hasFinishedSteps(lastMessage, canShowUI) ? `${lastMessage.id}:${lastMessage.parts.length}` : undefined;
  // A break the agent's backend adds after what came before a step isn't more of the answer.
  const textLength = lastMessage?.text.trimEnd().length ?? 0;
  const [gap, setGap] = useState<BetweenSteps>();
  if (gap?.messageId !== lastMessage?.id || gap?.stepsKey !== stepsKey || gap?.textLength !== textLength) {
    const grew = gap?.messageId === lastMessage?.id && textLength > (gap?.textLength ?? 0);
    setGap({
      messageId: lastMessage?.id,
      since: grew || stepsKey === undefined ? undefined : stepsKey === gap?.stepsKey ? gap.since : Date.now(),
      stepsKey,
      textLength,
    });
  }
  const thinkingSince = !thinking && stepsKey !== undefined ? gap?.since : undefined;
  const thinkingReplyId = thinkingSince !== undefined ? lastMessage?.id : undefined;

  // The rows that started a turn keep starting one, so a turn keeps its key as older messages load.
  const turnStarts = useRef(new Set<string>());
  const turns = useMemo(() => turnsOf(entries, turnStarts.current), [entries]);
  const latest = turns[turns.length - 1];
  const latestHasReplies = (latest?.entries.length ?? 0) > 1;
  const latestFirstStepId = firstStepOf(latest);
  const latestHasFirstStep = latestFirstStepId !== undefined;
  // Before the views below read it in their effects and next renders: a turn's thinking starts
  // and ends once.
  useIsomorphicLayoutEffect(() => {
    clock.update(latest?.id, thinking, latestHasReplies, latestHasFirstStep);
  }, [clock, latest?.id, latestHasFirstStep, latestHasReplies, thinking]);

  // The rows, keeping each unchanged one's object, so the list renders only the rows that changed.
  const rowCache = useRef(new Map<string, EntryRow>());
  const entryRows = useMemo(() => {
    const cache = new Map<string, EntryRow>();
    const next: EntryRow[] = [];
    for (const turn of turns) {
      const firstStepId = firstStepOf(turn);
      turn.entries.forEach((entry, index) => {
        const fields = {
          entry,
          firstStepId,
          kind: "entry" as const,
          position: (index > 0 ? "message" : "turn") as RowPosition,
          thinkingSince: thinkingReplyId !== undefined && entry.message?.id === thinkingReplyId ? thinkingSince : undefined,
          turnKey: turn.id,
        };
        const previous = rowCache.current.get(entry.id);
        const row = previous && isSameRow(previous, fields) ? previous : { ...fields, key: entry.id };
        cache.set(entry.id, row);
        next.push(row);
      });
    }
    rowCache.current = cache;
    return next;
  }, [thinkingReplyId, thinkingSince, turns]);

  // A turn's id is its first entry's, so the latest turn's first row has its key.
  const lastTurnKey = latest?.id;
  const tailRow = useMemo<TailRow | undefined>(
    () =>
      lastTurnKey !== undefined
        ? { firstStepId: latestFirstStepId, isThinking: thinking, key: TAIL_KEY, kind: "tail", turnKey: lastTurnKey }
        : undefined,
    [lastTurnKey, latestFirstStepId, thinking],
  );
  const rows = useMemo<MessageListRow[]>(() => (tailRow ? [...entryRows, tailRow] : entryRows), [entryRows, tailRow]);

  // The rows by turn, from the same walk: entry rows come in turn order.
  const turnCache = useRef(new Map<string, MessageListTurnRows>());
  const turnRows = useMemo(() => {
    const grouped: { id: string; rows: EntryRow[] }[] = [];
    for (const row of entryRows) {
      const turn = grouped[grouped.length - 1];
      if (turn?.id === row.turnKey) turn.rows.push(row);
      else grouped.push({ id: row.turnKey, rows: [row] });
    }
    const cache = new Map<string, MessageListTurnRows>();
    const next = grouped.map(({ id, rows: turnRows }) => {
      const tail = id === tailRow?.turnKey ? tailRow : undefined;
      const previous = turnCache.current.get(id);
      const turn = previous && isSameTurn(previous, turnRows, tail) ? previous : { id, rows: turnRows, tail };
      cache.set(id, turn);
      return turn;
    });
    turnCache.current = cache;
    return next;
  }, [entryRows, tailRow]);

  return { anchorKey: lastTurnKey, rows, turns: turnRows };
};

/** Whether a reply is being written out, and how its view says so: what `useReplyWriting` answers. */
export type ReplyWriting = {
  /** Whether the reply's text is being typed out, which its actions wait for. */
  readonly isWriting: boolean;
  /** For the `AssistantMessage` slot's `onWritingChange`. */
  readonly onWritingChange: (isWriting: boolean) => void;
  /** Whether the reply was seen being written, so its actions and UI come in rather than just show. */
  readonly wasWatched: boolean;
};

/**
 * Whether the reply `messageId` is being typed out, as its view reports through `onWritingChange`,
 * and whether it was seen being written. A row reused for another reply starts afresh. Pass
 * `undefined` for a row that is not a reply.
 */
export const useReplyWriting = (messageId: string | undefined, isGenerating: boolean): ReplyWriting => {
  const [writing, setWriting] = useState<string>();
  const [watched, setWatched] = useState<string>();
  const isWriting = !!messageId && writing === messageId;
  if (messageId && (isGenerating || isWriting) && watched !== messageId) {
    setWatched(messageId);
  }
  const onWritingChange = useMemo(
    () => (value: boolean) => setWriting((current) => (value ? messageId : current === messageId ? undefined : current)),
    [messageId],
  );
  return { isWriting, onWritingChange, wasWatched: !!messageId && watched === messageId };
};

import type { AgentSessionState, AgentSessionStateValue, AIMessage, MessageAttachment } from "../../agent-session-state.js";
import type { MessageListTurn } from "./entries.js";
import type { AIReplyActions, BranchSwitch } from "./slots.js";

/**
 * What a `MessageList` offers the person to do with its messages, besides copying and sharing
 * replies: write a reply again, rate replies (kept on this device), and edit their questions.
 * Each is offered only where the state says it can be done, and never while the agent answers.
 */
export type MessageListAction = "regenerate" | "rate" | "edit";

/** The actions a `MessageList` offers: none by default. `["regenerate", "rate", "edit"]` for all. */
export type MessageListActions = readonly MessageListAction[];

/** No actions: a `MessageList`'s default, the same array on every render. */
export const NO_MESSAGE_LIST_ACTIONS: MessageListActions = Object.freeze([]);

/** What a `MessageList` reads of the state, for `useStateStore`. */
export const messageListShown = ({ hasOlderMessages, isSwitchingBranch, messages, ratings, status }: AgentSessionStateValue) => ({
  hasOlderMessages,
  isSwitchingBranch,
  messages,
  ratings,
  status,
});

/** What a `MessageList` offers for its messages, and what it needs to tell what it can offer now. */
export type MessageListOffers = {
  readonly state: AgentSessionState;
  readonly actions: MessageListActions;
  /** Whether the agent answers or another version is on its way, when nothing is offered. */
  readonly busy: boolean;
  /**
   * Whether the agent answers, when no reply is written again. Left out, `busy` decides, so a
   * version on its way stops every reply being written again, not only its own.
   */
  readonly answering?: boolean | undefined;
  readonly ratings: AgentSessionStateValue["ratings"];
};

/**
 * The ‹ i/n › switcher of a message with several versions of the kind `of`. Its arrows are left
 * out at their ends, and while the agent answers or another version is on its way.
 */
export const branchSwitchOf = ({ busy, state }: MessageListOffers, message: AIMessage, of: "reply" | "question"): BranchSwitch | undefined => {
  const { branch } = message;
  if (branch?.of !== of || !(branch.count > 1)) {
    return undefined;
  }
  return {
    count: branch.count,
    index: branch.index,
    onNext: !busy && branch.index < branch.count ? () => state.switchBranch(message, "next") : undefined,
    onPrevious: !busy && branch.index > 1 ? () => state.switchBranch(message, "previous") : undefined,
  };
};

/** What the person can do with a finished reply: rate it, write it again, and switch between its versions. */
export const replyActionsOf = (offers: MessageListOffers, reply: AIMessage): AIReplyActions | undefined => {
  const { actions, answering = offers.busy, ratings, state } = offers;
  const branch = branchSwitchOf(offers, reply, "reply");
  const onRate = actions.includes("rate") ? (rating: "positive" | "negative" | null) => state.rate(reply, rating) : undefined;
  const onRegenerate =
    actions.includes("regenerate") && !answering && state.canRegenerate(reply) ? () => state.regenerate(reply) : undefined;
  if (!branch && !onRate && !onRegenerate && !actions.length) {
    return undefined;
  }
  return { branch, onRate, onRegenerate, rating: ratings[reply.id] };
};

/** The turn's first round of thinking, which takes over the seconds the turn was seen thinking. */
export const firstStepOf = (turn: MessageListTurn | undefined): string | undefined => {
  for (const { message } of turn?.entries ?? []) {
    if (!message || message.role === "user") {
      continue;
    }
    const step = message.parts.find((part) => part.type === "reasoning");
    if (step) {
      return step.id;
    }
  }
  return undefined;
};

/** Whether two rows' sent attachments show the same: the same list, or none either time. */
export const sameMessageAttachments = (a: readonly MessageAttachment[], b: readonly MessageAttachment[]): boolean =>
  a === b || (a.length === 0 && b.length === 0);

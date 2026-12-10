// What the React views share for session: the rows of a conversation, what a list offers for them,
// its footer, its failure, and when it loads older messages.
export {
  type AIPendingMessage,
  type CanShowUI,
  hasOtherReplyVersions,
  type MessageListEntry,
  type MessageListTurn,
  turnsOf,
  uiPartOf,
} from "./entries.js";
export { type SessionFailure, sessionFailureText } from "./failure.js";
export { type SessionFooter, useSessionFooter } from "./footer.js";
export {
  branchSwitchOf,
  messageListShown,
  type MessageListAction,
  type MessageListActions,
  NO_MESSAGE_LIST_ACTIONS,
  type MessageListOffers,
  replyActionsOf,
  sameMessageAttachments,
} from "./list.js";
export {
  type LoadOlderScheduler,
  type LoadOlderSchedulerOptions,
  useLoadOlderScheduler,
} from "./loadOlder.js";
export {
  type EntryRow,
  type MessageListRow,
  type MessageListRows,
  type MessageListTurnRows,
  type ReplyWriting,
  type RowPosition,
  type TailRow,
  type TurnThinkingClock,
  useMessageListRows,
  useReplyWriting,
} from "./rows.js";
export type {
  AIReplyActions,
  AssistantMessageParams,
  AttachmentParams,
  BranchSwitch,
  OtherPartParams,
  ReplyActionsParams,
  ToolAuthorizationParams,
  UserMessageParams,
} from "./slots.js";
export { useAgentSessionState } from "./useAgentSessionState.js";
export { type AgentSessionView, useAgentSessionView } from "./view.js";

// What the slots of `AgentSessionComponentFactory` render. The factory, and the views it defaults
// to, are each platform's own.
import type { ReactNode } from "react";

import type {
  AgentSessionState,
  AIMessage,
  AIToolAuthorization,
  AIToolCall,
  MessageAttachment,
  MessagePart,
  MessageRating,
  MessageRole,
  OtherPart,
} from "../../agent-session-state.js";

/** Which of a question's or a reply's versions shows, with how to show the others. */
export type BranchSwitch = {
  /** The version shown, from 1. */
  readonly index: number;
  readonly count: number;
  /** Shows the version before, or undefined at the first and while it can't. */
  readonly onPrevious: (() => void) | undefined;
  /** Shows the version after, or undefined at the last and while it can't. */
  readonly onNext: (() => void) | undefined;
};

/** What the `UserMessage` slot renders: a message the person sent, or their question on its way. */
export type UserMessageParams = {
  /** The message. For a question on its way, its `isPending` is true. */
  readonly message: AIMessage;
  readonly text: string;
  readonly attachments: readonly MessageAttachment[];
  /** Which of the question's versions shows, when the person edited it. */
  readonly branch?: BranchSwitch | undefined;
  /**
   * Asks the question again as the person's new text: there while the message can be edited
   * (`MessageListActions` with `edit`). `UserMessageItem` edits it in place on the web, and in the
   * list's composer on React Native.
   */
  readonly onEdit?: ((text: string) => void) | undefined;
};

/** What the `AssistantMessage` slot renders: a reply of the agent's. */
export type AssistantMessageParams = {
  readonly message: AIMessage;
  /** The reply's words, or `""` while the UI the agent wrote shows in their place. */
  readonly text: string;
  readonly isGenerating: boolean;
  /** Its parts, in order: rounds of thinking, tool calls, its text, its UI and its sources. */
  readonly parts: readonly MessagePart[];
  readonly attachments: readonly MessageAttachment[];
  /** The conversation, which answers the questions of its tool calls. */
  readonly state: AgentSessionState | undefined;
  /** The UI the agent wrote for the reply, when the list's `ui` host shows it, in place of its text. */
  readonly generatedUI?: ReactNode | undefined;
  /** Whether passive tool call rows show. Approvals and sign-ins show either way. */
  readonly showToolCalls?: boolean | undefined;
  /** Answers a tool call's question. `state.decideTool` by default. */
  readonly onDecideTool?: ((toolCallId: string, allowed: boolean) => void) | undefined;
  /** Starts a connector's sign-in. `state.connectTool` by default. */
  readonly onConnectTool?: ((toolCallId: string) => void) | undefined;
  /** Declines a connector's sign-in. `state.declineToolAuthorization` by default. */
  readonly onDeclineAuthorization?: ((toolCallId: string) => void) | undefined;
  /** Retries a sign-in that expired or failed. `state.retryToolAuthorization` by default. */
  readonly onRetryAuthorization?: ((call: AIToolCall) => void) | undefined;
  /**
   * Called when the reply's text starts or stops being typed out: its actions wait until it is
   * done. A view that never calls it has its actions shown once the reply is finished.
   */
  readonly onWritingChange?: ((isWriting: boolean) => void) | undefined;
};

/** What the `Attachment` slot renders: one of a message's attachments. */
export type AttachmentParams = {
  readonly attachment: MessageAttachment;
  readonly role: MessageRole;
};

/** What a reply offers besides copying and sharing it, for `AIReplyActionsView`. */
export type AIReplyActions = {
  /** How the person rated the reply, if they did. */
  readonly rating: MessageRating | undefined;
  /** Asks the agent for a new reply in its place. */
  readonly onRegenerate: (() => void) | undefined;
  /** Rates the reply, or takes the rating back with null. */
  readonly onRate: ((rating: MessageRating | null) => void) | undefined;
  /** Which of the reply's versions shows, when it was written again. */
  readonly branch: BranchSwitch | undefined;
};

/** What the `ReplyActions` slot renders: the actions under a finished reply. */
export type ReplyActionsParams = {
  readonly message: AIMessage;
  readonly text: string;
  /** Whether it is the reply that ends the conversation. */
  readonly isLatestReply: boolean;
  /** What the list offers for it, from its `actions`, or undefined when it offers nothing. */
  readonly actions: AIReplyActions | undefined;
};

/** What the `ToolAuthorization` slot renders: the sign-in a connector's call waits for. */
export type ToolAuthorizationParams = {
  readonly call: AIToolCall;
  readonly authorization: AIToolAuthorization;
  readonly onConnect: () => void;
  readonly onDecline: () => void;
};

/** What the `OtherPart` slot renders: a part of a reply this package does not read. */
export type OtherPartParams = {
  readonly part: OtherPart;
  readonly message: AIMessage;
};

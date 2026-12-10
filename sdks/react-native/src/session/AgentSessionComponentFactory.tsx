import type {
  AIReplyActions,
  AssistantMessageParams,
  AttachmentParams,
  BranchSwitch,
  OtherPartParams,
  ReplyActionsParams,
  ToolAuthorizationParams,
  SuggestionsViewProps,
  UserMessageParams,
} from "@stream-io/stream-agents/react";
import { type ComponentType, createContext, type ReactNode, useContext, useMemo } from "react";

import { MessageComposer, type MessageComposerProps } from "../composer/MessageComposer";
import { SuggestionsView } from "../composer/SuggestionsView";
import { AIMessageAttachmentView } from "../message/AIMessageAttachmentView";
import { UnsupportedPartView } from "../message/AIMessagePartView";
import { AssistantMessageItem } from "../message/AssistantMessageItem";
import { UserMessageItem } from "../message/UserMessageItem";
import { ToolAuthorizationCard } from "../tools/ToolAuthorizationCard";
import { MessageList, type MessageListProps } from "./MessageList";
import {
  DefaultSessionConnectingState,
  DefaultSessionEmptyState,
  DefaultSessionFooter,
  type DefaultSessionFooterProps,
  OfflineBanner,
  type OfflineBannerProps,
  SessionErrorState,
  type SessionErrorStateProps,
} from "./SessionStates";

// What the slots render, from the views' shared core, for the views here that read them.
export type {
  AIReplyActions,
  AssistantMessageParams,
  AttachmentParams,
  BranchSwitch,
  OtherPartParams,
  ReplyActionsParams,
  ToolAuthorizationParams,
  UserMessageParams,
};

/** What the `ConnectionFailedView` slot renders: why the session could not be opened. */
export type ConnectionFailedParams = SessionErrorStateProps;

/**
 * The views of `AgentSessionView` and `MessageList`, one per slot: the counterpart of iOS's
 * `AgentSessionComponentFactory`. Pass the slots to change as `componentFactory`; the rest are
 * `DefaultAgentSessionComponentFactory`'s. `ReplyActions` renders nothing by default: pass
 * `AIReplyActionsView`, or your own, to show actions under replies.
 *
 * ```tsx
 * <AgentSessionView state={state} componentFactory={{ ReplyActions: AIReplyActionsView }} />
 * ```
 */
export type AgentSessionComponentFactory = {
  readonly TopBar: ComponentType<{ readonly hasMessages: boolean }>;
  readonly EmptyView: ComponentType;
  readonly ConnectingView: ComponentType;
  readonly ConnectionFailedView: ComponentType<ConnectionFailedParams>;
  readonly OfflineBanner: ComponentType<OfflineBannerProps>;
  readonly Footer: ComponentType<DefaultSessionFooterProps>;
  readonly SuggestionsView: ComponentType<SuggestionsViewProps>;
  readonly MessageList: ComponentType<MessageListProps>;
  /**
   * Where the person writes. `AgentSessionView` hands it the suggestions as its `header`, to ride
   * the keyboard with it: one of your own shows them only where it renders `header`.
   */
  readonly MessageComposer: ComponentType<MessageComposerProps>;
  readonly UserMessage: ComponentType<UserMessageParams>;
  readonly AssistantMessage: ComponentType<AssistantMessageParams>;
  readonly Attachment: ComponentType<AttachmentParams>;
  readonly ReplyActions: ComponentType<ReplyActionsParams>;
  readonly ToolAuthorization: ComponentType<ToolAuthorizationParams>;
  readonly OtherPart: ComponentType<OtherPartParams>;
};

const Nothing = () => null;

// Each default is a function that names its view when it renders, not when this module loads:
// the views read the factory too, so they import this module, and it them.
/** The views `AgentSessionView` and `MessageList` show unless told otherwise. */
export const DefaultAgentSessionComponentFactory: AgentSessionComponentFactory = Object.freeze({
  TopBar: Nothing,
  EmptyView: () => <DefaultSessionEmptyState />,
  ConnectingView: () => <DefaultSessionConnectingState />,
  ConnectionFailedView: (props: ConnectionFailedParams) => <SessionErrorState {...props} />,
  OfflineBanner: (props: OfflineBannerProps) => <OfflineBanner {...props} />,
  Footer: (props: DefaultSessionFooterProps) => <DefaultSessionFooter {...props} />,
  SuggestionsView: (props: SuggestionsViewProps) => <SuggestionsView {...props} />,
  MessageList: (props: MessageListProps) => <MessageList {...props} />,
  MessageComposer: (props: MessageComposerProps) => <MessageComposer {...props} />,
  UserMessage: (props: UserMessageParams) => <UserMessageItem {...props} />,
  AssistantMessage: (props: AssistantMessageParams) => <AssistantMessageItem {...props} />,
  Attachment: (props: AttachmentParams) => <AIMessageAttachmentView {...props} />,
  ReplyActions: Nothing,
  ToolAuthorization: ({ authorization, onConnect, onDecline }: ToolAuthorizationParams) => (
    <ToolAuthorizationCard authorization={authorization} onConnect={onConnect} onDecline={onDecline} />
  ),
  OtherPart: (props: OtherPartParams) => <UnsupportedPartView {...props} />,
});

const ComponentFactoryContext = createContext<AgentSessionComponentFactory | undefined>(undefined);

/** The views of the nearest `AgentSessionView` or `MessageList`, else the defaults. */
export const useComponentFactory = (): AgentSessionComponentFactory =>
  useContext(ComponentFactoryContext) ?? DefaultAgentSessionComponentFactory;

/** Hands the views inside it `componentFactory`'s slots, over those of the factory above. */
export const ComponentFactoryProvider = ({
  children,
  componentFactory,
}: {
  children?: ReactNode;
  componentFactory: Partial<AgentSessionComponentFactory> | undefined;
}) => {
  const outer = useComponentFactory();
  const merged = useMemo(
    () => (componentFactory ? { ...outer, ...componentFactory } : outer),
    [outer, componentFactory],
  );
  return <ComponentFactoryContext.Provider value={merged}>{children}</ComponentFactoryContext.Provider>;
};

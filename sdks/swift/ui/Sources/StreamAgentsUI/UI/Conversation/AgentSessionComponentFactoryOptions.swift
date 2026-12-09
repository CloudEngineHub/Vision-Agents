//
// Copyright © 2026 Stream.io Inc. All rights reserved.
//

import SwiftUI

/// Options passed to ``AgentSessionComponentFactory/makeTopBar(options:)``.
@available(iOS 15.0, macOS 12.0, *)
public final class TopBarOptions {
    /// Whether the conversation has any messages yet.
    public let hasMessages: Bool

    public init(hasMessages: Bool) {
        self.hasMessages = hasMessages
    }
}

/// Options passed to ``AgentSessionComponentFactory/makeEmptyView(options:)``.
@available(iOS 15.0, macOS 12.0, *)
public final class EmptyViewOptions {
    public init() {}
}

/// Options passed to ``AgentSessionComponentFactory/makeConnectingView(options:)``.
@available(iOS 15.0, macOS 12.0, *)
public final class ConnectingViewOptions {
    public init() {}
}

/// Options passed to ``AgentSessionComponentFactory/makeConnectionFailedView(options:)``.
@available(iOS 15.0, macOS 12.0, *)
public final class ConnectionFailedViewOptions {
    /// Why the session could not connect.
    public let failed: SessionConnectionState.Failed
    /// Tries to connect again.
    public let onRetry: @MainActor () -> Void

    public init(failed: SessionConnectionState.Failed, onRetry: @escaping @MainActor () -> Void) {
        self.failed = failed
        self.onRetry = onRetry
    }
}

/// Options passed to ``AgentSessionComponentFactory/makeOfflineBanner(options:)``.
@available(iOS 15.0, macOS 12.0, *)
public final class OfflineBannerOptions {
    /// Tries to connect again.
    public let onRetry: @MainActor () -> Void

    public init(onRetry: @escaping @MainActor () -> Void) {
        self.onRetry = onRetry
    }
}

/// Options passed to ``AgentSessionComponentFactory/makeFooter(options:)``.
@available(iOS 15.0, macOS 12.0, *)
public final class FooterOptions {
    public let state: AgentSessionState
    /// Whether tool calls are shown, or `nil` to follow the environment.
    public let showToolCalls: Bool?

    public init(state: AgentSessionState, showToolCalls: Bool?) {
        self.state = state
        self.showToolCalls = showToolCalls
    }
}

/// Options passed to ``AgentSessionComponentFactory/makeSuggestionsView(options:)``.
@available(iOS 15.0, macOS 12.0, *)
public final class SuggestionsViewOptions {
    public let suggestions: [String]
    /// Asks the agent the suggestion that was tapped.
    public let onSuggestionTap: @MainActor (String) -> Void

    public init(suggestions: [String], onSuggestionTap: @escaping @MainActor (String) -> Void) {
        self.suggestions = suggestions
        self.onSuggestionTap = onSuggestionTap
    }
}

/// Options passed to ``AgentSessionComponentFactory/makeMessageList(options:)``.
@available(iOS 15.0, macOS 12.0, *)
public final class MessageListOptions<Renderers: AIUIRendererList> {
    public let state: AgentSessionState
    /// Draws a reply's generated UI, or `nil` to draw none.
    public let ui: AIUIHost<Renderers>?
    /// Whether tool calls are shown, or `nil` to follow the environment.
    public let showToolCalls: Bool?

    public init(state: AgentSessionState, ui: AIUIHost<Renderers>?, showToolCalls: Bool?) {
        self.state = state
        self.ui = ui
        self.showToolCalls = showToolCalls
    }
}

/// Options passed to ``AgentSessionComponentFactory/makeMessageComposer(options:)``.
@available(iOS 15.0, macOS 12.0, *)
public final class MessageComposerOptions {
    public let state: AgentSessionState

    public init(state: AgentSessionState) {
        self.state = state
    }
}

/// Options passed to ``AgentSessionComponentFactory/makeUserMessage(options:)``.
@available(iOS 15.0, macOS 12.0, *)
public final class UserMessageOptions {
    public let message: AIMessage?
    public let text: String
    public let attachments: [MessageAttachment]

    public init(message: AIMessage?, text: String, attachments: [MessageAttachment] = []) {
        self.message = message
        self.text = text
        self.attachments = attachments
    }

    public convenience init(message: AIMessage) {
        self.init(message: message, text: message.text, attachments: message.attachments)
    }
}

/// Options passed to ``AgentSessionComponentFactory/makeAssistantMessage(options:)`` and
/// ``AssistantMessageItem``.
@available(iOS 15.0, macOS 12.0, *)
public final class AssistantMessageOptions {
    public let message: AIMessage
    public let text: String
    public let isGenerating: Bool
    public let parts: [MessagePart]
    public let attachments: [MessageAttachment]
    public let state: AgentSessionState?
    public let onDecideTool: @MainActor @Sendable (_ toolCallID: String, _ allowed: Bool) -> Void
    public let onConnectTool: @MainActor @Sendable (_ toolCallID: String, _ url: URL) -> Void
    public let onDeclineAuthorization: @MainActor @Sendable (_ toolCallID: String) -> Void
    public let onRetryAuthorization: @MainActor @Sendable (_ call: ToolCall) -> Void
    /// Asks the person's last question again, which a call of the reply that failed offers. Nil
    /// offers nothing, as on a reply before the latest one.
    public let onTryAgain: (@MainActor @Sendable () -> Void)?

    public init(
        message: AIMessage,
        text: String? = nil,
        isGenerating: Bool? = nil,
        parts: [MessagePart]? = nil,
        attachments: [MessageAttachment]? = nil,
        state: AgentSessionState? = nil,
        onDecideTool: (@MainActor @Sendable (_ toolCallID: String, _ allowed: Bool) -> Void)? = nil,
        onConnectTool: (@MainActor @Sendable (_ toolCallID: String, _ url: URL) -> Void)? = nil,
        onDeclineAuthorization: (@MainActor @Sendable (_ toolCallID: String) -> Void)? = nil,
        onRetryAuthorization: (@MainActor @Sendable (_ call: ToolCall) -> Void)? = nil,
        onTryAgain: (@MainActor @Sendable () -> Void)? = nil
    ) {
        self.message = message
        self.text = text ?? message.text
        self.isGenerating = isGenerating ?? message.isGenerating
        self.parts = parts ?? message.parts
        self.attachments = attachments ?? message.attachments
        self.state = state
        self.onDecideTool = onDecideTool ?? { id, allowed in state?.decideTool(id, allowed: allowed) }
        self.onConnectTool = onConnectTool ?? { id, url in state?.connectTool(id, url: url) }
        self.onDeclineAuthorization = onDeclineAuthorization ?? { id in state?.declineToolAuthorization(id) }
        self.onRetryAuthorization = onRetryAuthorization ?? { call in state?.retryToolAuthorization(call) }
        self.onTryAgain = onTryAgain
    }
}

/// Options passed to ``AgentSessionComponentFactory/makeAttachment(options:)``.
@available(iOS 15.0, macOS 12.0, *)
public final class AttachmentOptions {
    public let attachment: MessageAttachment
    public let role: MessageRole

    public init(attachment: MessageAttachment, role: MessageRole) {
        self.attachment = attachment
        self.role = role
    }
}

/// Options passed to ``AgentSessionComponentFactory/makeReplyActions(options:)``.
@available(iOS 15.0, macOS 12.0, *)
public final class ReplyActionsOptions {
    public let message: AIMessage
    public let text: String
    public let isLatestReply: Bool
    public let actions: AIReplyActions?

    public init(message: AIMessage, text: String? = nil, isLatestReply: Bool = false, actions: AIReplyActions? = nil) {
        self.message = message
        self.text = text ?? message.text
        self.isLatestReply = isLatestReply
        self.actions = actions
    }
}

/// Options passed to ``AgentSessionComponentFactory/makeToolAuthorization(options:)``.
@available(iOS 15.0, macOS 12.0, *)
public final class ToolAuthorizationOptions {
    public let call: ToolCall
    public let authorization: ToolAuthorization
    public let onConnect: @MainActor @Sendable () -> Void
    public let onDecline: @MainActor @Sendable () -> Void

    public init(
        call: ToolCall,
        authorization: ToolAuthorization,
        onConnect: @escaping @MainActor @Sendable () -> Void,
        onDecline: @escaping @MainActor @Sendable () -> Void
    ) {
        self.call = call
        self.authorization = authorization
        self.onConnect = onConnect
        self.onDecline = onDecline
    }
}

//
// Copyright © 2026 Stream.io Inc. All rights reserved.
//

import StreamCore
import SwiftUI

/// Renders an assistant message with reasoning blocks, passive tool call status rows
/// (``ToolCallsPanel``), streaming Markdown (``StreamingMessageView``), source citation chips
/// (``SourcesRow``), interactive ``ToolApprovalCard`` and ``ToolAuthorizationCard`` prompts, and
/// attachments.
///
/// Interactive approval, authorization, and sign-in retry prompts remain visible even when
/// `showToolCalls` is `false`.
@available(iOS 15.0, macOS 12.0, *)
public struct AssistantMessageItem<Factory: AgentSessionComponentFactory>: View {
    public let options: AssistantMessageOptions
    public let showToolCalls: Bool?
    private let factory: Factory

    @State private var writing: Bool

    @Environment(\.showToolCalls) private var envShowToolCalls
    @Injected(\.aiAppearance.colors) private var colors
    @Injected(\.aiAppearance.tokens.layout) private var layout

    public init(
        options: AssistantMessageOptions,
        showToolCalls: Bool? = nil,
        factory: Factory = DefaultAgentSessionComponentFactory<NoAIUIRenderers>.shared
    ) {
        self.options = options
        self.showToolCalls = showToolCalls
        self.factory = factory
        _writing = State(initialValue: options.isGenerating)
    }

    public var body: some View {
        let shouldShowToolCalls = showToolCalls ?? envShowToolCalls
        let reasonings = options.parts.compactMap { part -> MessagePart.Reasoning? in
            guard case .reasoning(let reasoning) = part else { return nil }
            return reasoning
        }
        let toolCalls = options.parts.compactMap { part -> ToolCall? in
            guard case .tool(let call) = part else { return nil }
            return call
        }
        let sources = options.parts.compactMap { part -> MessagePart.Source? in
            guard case .source(let source) = part else { return nil }
            return source
        }
        // Keep retryable failed/expired sign-in prompts visible even when passive tool calls are hidden.
        // Once the reply has words, its calls that are over go, but a failure stays in its history.
        let visibleToolCalls = shouldShowToolCalls
            ? ToolCall.shown(toolCalls, saying: options.text, keepingFailures: true)
            : toolCalls.filter { $0.authorization?.canRetry == true }
        let actionRequiredCalls = toolCalls.filter { $0.status.requiresUserAction }

        VStack(alignment: .leading, spacing: layout.spacingXs) {
            ForEach(reasonings) { reasoning in
                StreamingReasoningView(part: reasoning)
            }

            if !visibleToolCalls.isEmpty {
                ToolCallsPanel(
                    toolCalls: visibleToolCalls,
                    showToolCalls: true,
                    onRetryAuthorization: { call in
                        options.onRetryAuthorization(call)
                    },
                    onTryAgain: options.onTryAgain
                )
            }

            if !options.text.isEmpty {
                StreamingMessageView(content: options.text, isGenerating: writing)
                    .foregroundStyle(Color(colors.assistantMessageText))
                    .tint(Color(colors.assistantMessageLink))
            }

            if !sources.isEmpty {
                SourcesRow(sources: sources)
            }

            // Action-required cards always render even when showToolCalls is false.
            ForEach(actionRequiredCalls) { call in
                if call.status == .awaitingApproval, let approval = call.approval {
                    ToolApprovalCard(approval: approval) { allowed in
                        options.onDecideTool(call.id, allowed)
                    }
                }
                if call.status == .awaitingAuthorization,
                    let authorization = call.authorization,
                    let url = authorization.url
                {
                    factory.makeToolAuthorization(
                        options: ToolAuthorizationOptions(
                            call: call,
                            authorization: authorization,
                            onConnect: { options.onConnectTool(call.id, url) },
                            onDecline: { options.onDeclineAuthorization(call.id) }
                        )
                    )
                }
            }

            ForEach(options.attachments.indices, id: \.self) { index in
                factory.makeAttachment(
                    options: AttachmentOptions(attachment: options.attachments[index], role: .assistant)
                )
            }
        }
        .frame(maxWidth: .infinity, alignment: .leading)
        .transformPreference(AnswerWritingKey.self) { answerWriting in
            answerWriting = (answerWriting ?? false) || options.isGenerating || writing
        }
        .task(id: options.isGenerating) {
            guard !options.isGenerating else {
                writing = true
                return
            }
            try? await Task.sleep(nanoseconds: 100_000_000)
            guard !Task.isCancelled else { return }
            writing = false
        }
    }
}

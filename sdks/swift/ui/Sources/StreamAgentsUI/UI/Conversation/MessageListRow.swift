//
// Copyright © 2026 Stream.io Inc. All rights reserved.
//

import StreamCore
import SwiftUI

// What a row of a ``MessageList`` shows, made by its component factory: a
// person's message, or a reply and the actions under it. A reply with generated UI shows it, in
// its type, after its steps in place of its text.
@available(iOS 15.0, macOS 12.0, *)
struct MessageListRow<Factory: AgentSessionComponentFactory, Generated: View>: View {
    let entry: MessageListEntry
    let factory: Factory
    // The conversation the list shows, which answers tool calls' questions and offers what the
    // person can do with the message.
    let state: AgentSessionState
    let actions: MessageListActions
    let generated: Generated?

    // Whether the reply's answer is still being written out, which its actions wait for so they
    // do not move down with it. `nil` when its view does not say.
    @State private var isWriting: Bool?

    @Environment(\.accessibilityReduceMotion) private var reduceMotion
    @EnvironmentObject private var ratings: AIRatings
    @Injected(\.aiAppearance.tokens.layout) private var layout

    var body: some View {
        if let message = entry.message {
            if message.role == .user {
                factory.makeUserMessage(
                    options: UserMessageOptions(
                        message: message,
                        text: message.text,
                        attachments: entry.sentAttachments.isEmpty ? message.attachments : entry.sentAttachments
                    )
                )
            } else {
                VStack(alignment: .leading, spacing: layout.spacingXs) {
                    factory.makeAssistantMessage(
                        options: AssistantMessageOptions(
                            message: message,
                            text: generated == nil ? message.text : "",
                            isGenerating: message.isGenerating,
                            parts: message.steps + message.sources.map(MessagePart.source),
                            attachments: message.attachments,
                            state: state,
                            onTryAgain: askAgain
                        )
                    )
                    if let generated {
                        generated
                    }
                    if showsActions(under: message) {
                        factory.makeReplyActions(
                            options: ReplyActionsOptions(
                                message: message,
                                text: message.text,
                                isLatestReply: entry.isLatestReply,
                                actions: replyActions(for: message)
                            )
                        )
                        .transition(.opacity)
                    }
                }
                .onPreferenceChange(AnswerWritingKey.self) { writing in
                    guard writing != isWriting else { return }
                    withAnimation(reduceMotion ? nil : .easeOut(duration: 0.2)) {
                        isWriting = writing
                    }
                }
            }
        } else if let pending = entry.pending {
            factory.makeUserMessage(
                options: UserMessageOptions(message: nil, text: pending.text, attachments: pending.attachments)
            )
        }
    }

    // Whether a reply is finished and its answer, its text, attachments or generated UI, is
    // written out.
    private func showsActions(under message: AIMessage) -> Bool {
        let hasAnswer = !message.text.isEmpty || !message.attachments.isEmpty || generated != nil
        return !message.isGenerating && hasAnswer && isWriting != true
    }

    // Asks the latest reply's question again, which the agent answers after it: the router writes
    // no reply in place of another. Nil for an earlier reply, or while the agent is busy.
    private var askAgain: (@MainActor @Sendable () -> Void)? {
        guard entry.isLatestReply, !state.status.isBusy,
            let question = state.messages.last(where: { $0.role == .user })
        else { return nil }
        let state = state
        return { state.createResponse(question.text) }
    }

    // What the person can do with a finished reply: rate it, and ask the latest one's question
    // again.
    private func replyActions(for reply: AIMessage) -> AIReplyActions? {
        guard !actions.isEmpty else { return nil }
        var onRegenerate: (@MainActor () -> Void)?
        if actions.contains(.regenerate) {
            onRegenerate = askAgain
        }
        var onRate: (@MainActor (AIMessageRating?) -> Void)?
        if actions.contains(.rate) {
            onRate = { [ratings] rating in ratings.rate(reply.id, rating) }
        }
        return AIReplyActions(rating: ratings[reply.id], onRegenerate: onRegenerate, onRate: onRate)
    }
}

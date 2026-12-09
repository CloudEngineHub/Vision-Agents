//
// Copyright © 2026 Stream.io Inc. All rights reserved.
//

import StreamCore
import SwiftUI

/// One tool call: what it is doing, where it runs, and how it went.
@available(iOS 15.0, macOS 12.0, *)
public struct AIToolCallView: View {
    var part: ToolCall
    var font: Font?

    @Injected(\.aiAppearance.colors) private var colors
    @Injected(\.aiAppearance.images) private var images
    @Injected(\.aiAppearance.fonts) private var fonts
    @Injected(\.aiAppearance.tokens.layout) private var layout

    /// - Parameter font: The font of the call, `AIAppearance.fonts.messagePart` by default.
    public init(part: ToolCall, font: Font? = nil) {
        self.part = part
        self.font = font
    }

    public var body: some View {
        HStack(alignment: .firstTextBaseline, spacing: layout.spacingXs) {
            icon
                .frame(width: layout.iconSizeSm)
            VStack(alignment: .leading, spacing: layout.spacingXxxs) {
                Text(title)
                    .foregroundStyle(Color(colors.toolCallTitle))
                if part.deadline != nil {
                    TimelineView(.periodic(from: .now, by: 1)) { context in
                        detail(at: context.date)
                    }
                } else {
                    detail(at: Date())
                }
            }
            Spacer(minLength: layout.spacingXs)
            if let duration = part.duration, part.status.isFinished {
                Text(Self.format(duration))
                    .font(fonts.toolCallDetail.monospacedDigit())
                    .foregroundStyle(Color(colors.toolCallDetail))
            }
        }
        .font(font ?? fonts.messagePart)
        .accessibilityElement(children: .combine)
    }

    private var title: String {
        part.title
    }

    @ViewBuilder private func detail(at now: Date) -> some View {
        if let line = part.statusLine(at: now) {
            Text(line)
                .font(fonts.toolCallDetail.monospacedDigit())
                .foregroundStyle(Color(colors.toolCallDetail))
                .lineLimit(2)
        }
    }

    /// A status this SDK doesn't know reads as still in progress.
    @ViewBuilder private var icon: some View {
        switch part.status {
        case .awaitingApproval:
            images.toolCallAwaitingApproval
                .foregroundStyle(Color(colors.toolCallAccent))
                .modifier(Shimmer(isActive: true, highlight: Color(colors.toolCallTitle)))
        case .awaitingAuthorization:
            images.toolCallAwaitingAuthorization
                .foregroundStyle(Color(colors.toolCallAccent))
                .modifier(Shimmer(isActive: true, highlight: Color(colors.toolCallTitle)))
        case .completed:
            images.toolCallCompleted.font(fonts.toolCallDetail.weight(.bold)).foregroundStyle(Color(colors.toolCallSuccess))
        case .failed:
            images.toolCallFailed.font(fonts.toolCallDetail.weight(.bold)).foregroundStyle(Color(colors.toolCallFailure))
        case .cancelled:
            images.toolCallCancelled.font(fonts.toolCallDetail.weight(.bold)).foregroundStyle(Color(colors.toolCallDetail))
        default:
            ProgressView().controlSize(.mini).tint(Color(colors.toolCallAccent))
        }
    }

    static func format(_ duration: TimeInterval) -> String {
        duration < 1 ? String(format: "%.1fs", duration) : DurationFormatting.minutesAndSeconds(Int(duration.rounded()))
    }
}

@available(iOS 15.0, macOS 12.0, *)
extension ToolCall {
    /// What a call's row says under its title at `now`. A call waiting for the person says so,
    /// with the seconds left when its `deadline` is known, rather than a time that counts up. A
    /// failed one says so in plain words, whatever the error the agent was given, except a
    /// sign-in that can be tried again, which says why.
    func statusLine(at now: Date) -> String? {
        switch status {
        case .awaitingApproval, .awaitingAuthorization:
            let waiting =
                status == .awaitingApproval ? L10n.ToolCall.waitingForYou : detail ?? L10n.ToolCall.awaitingAuthorization
            guard let seconds = deadline?.secondsLeft(at: now) else { return waiting }
            return L10n.ToolCall.secondsLeft(waiting, seconds)
        case .failed:
            return authorization?.canRetry == true ? detail ?? L10n.ToolCall.failed : L10n.ToolCall.failed
        case .cancelled:
            return detail ?? L10n.ToolCall.cancelled
        default:
            return detail
        }
    }
}

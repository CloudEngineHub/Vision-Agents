//
// Copyright © 2026 Stream.io Inc. All rights reserved.
//

import StreamCore
import SwiftUI

@available(iOS 15.0, macOS 12.0, *)
private struct ShowToolCallsKey: EnvironmentKey {
    static let defaultValue: Bool = true
}

@available(iOS 15.0, macOS 12.0, *)
public extension EnvironmentValues {
    /// Controls visibility of passive tool call status rows inside ``AgentSessionView``,
    /// ``MessageList``, ``AssistantMessageItem``, and ``ToolCallsPanel``. Defaults to `true`.
    /// Interactive approval, authorization, and sign-in retry prompts remain visible even when
    /// `false`.
    var showToolCalls: Bool {
        get { self[ShowToolCallsKey.self] }
        set { self[ShowToolCallsKey.self] = newValue }
    }
}

/// Renders tool call status rows, each a raised card, with live ticking elapsed timers for running
/// calls, frozen final durations once finished, "Waiting for you" for a call that waits for the
/// person, with the seconds left when its `ToolCall.deadline` is known, and Try again in place of
/// the duration when a connector sign-in expired or failed, or when a call failed and `onTryAgain`
/// is given.
///
/// Visibility follows `showToolCalls` (defaulting to `@Environment(\.showToolCalls)`).
@available(iOS 15.0, macOS 12.0, *)
public struct ToolCallsPanel: View {
    public let toolCalls: [ToolCall]
    public let showToolCalls: Bool?
    public let containerColor: Color?
    /// The outline of each row, or nil for none.
    public let borderColor: Color?
    public let onRetryAuthorization: (@MainActor (ToolCall) -> Void)?
    /// Asks the person's last question again, offered on a call that failed. Nil offers nothing.
    public let onTryAgain: (@MainActor () -> Void)?

    @Environment(\.showToolCalls) private var envShowToolCalls
    @Injected(\.aiAppearance.tokens.colors) private var tokenColors
    @Injected(\.aiAppearance.tokens.layout) private var layout

    public init(
        toolCalls: [ToolCall],
        showToolCalls: Bool? = nil,
        containerColor: Color? = nil,
        borderColor: Color? = nil,
        onRetryAuthorization: (@MainActor (ToolCall) -> Void)? = nil,
        onTryAgain: (@MainActor () -> Void)? = nil
    ) {
        self.toolCalls = toolCalls
        self.showToolCalls = showToolCalls
        self.containerColor = containerColor
        self.borderColor = borderColor
        self.onRetryAuthorization = onRetryAuthorization
        self.onTryAgain = onTryAgain
    }

    public var body: some View {
        let visible = showToolCalls ?? envShowToolCalls
        if visible, !toolCalls.isEmpty {
            let bg = containerColor ?? Color(tokenColors.backgroundCoreElevation1)
            VStack(alignment: .leading, spacing: layout.spacingXs) {
                ForEach(toolCalls) { call in
                    ToolCallStatusRow(
                        call: call,
                        containerColor: bg,
                        borderColor: borderColor,
                        cornerRadius: layout.radiusLg,
                        onRetryAuthorization: onRetryAuthorization,
                        onTryAgain: onTryAgain
                    )
                }
            }
        }
    }
}

@available(iOS 15.0, macOS 12.0, *)
private struct ToolCallStatusRow: View {
    let call: ToolCall
    let containerColor: Color
    let borderColor: Color?
    let cornerRadius: CGFloat
    let onRetryAuthorization: (@MainActor (ToolCall) -> Void)?
    let onTryAgain: (@MainActor () -> Void)?

    @Injected(\.aiAppearance.colors) private var colors
    @Injected(\.aiAppearance.fonts) private var fonts
    @Injected(\.aiAppearance.tokens.colors) private var tokenColors
    @Injected(\.aiAppearance.tokens.fonts) private var tokenFonts
    @Injected(\.aiAppearance.tokens.layout) private var layout

    var body: some View {
        HStack(alignment: .center, spacing: layout.spacingXs) {
            statusIcon
                .frame(width: layout.iconSizeSm, height: layout.iconSizeSm)
            VStack(alignment: .leading, spacing: layout.spacingXxxs) {
                Text(call.title)
                    .font(tokenFonts.footnote.weight(.medium))
                    .foregroundStyle(Color(colors.toolCallTitle))
                    .lineLimit(2)
                    .fixedSize(horizontal: false, vertical: true)
                if call.deadline != nil {
                    TimelineView(.periodic(from: .now, by: 1)) { context in
                        statusLine(at: context.date)
                    }
                } else {
                    statusLine(at: Date())
                }
            }
            Spacer(minLength: layout.spacingXs)
            // Try again takes the place of the time the call took, so the title keeps its room, and
            // a call waiting for the person shows no time counting up, as if the agent still worked.
            if let retry {
                Button(L10n.ToolCall.tryAgain, action: retry)
                    .font(fonts.toolCallDetail.weight(.semibold))
                    .foregroundStyle(Color(colors.toolCallAccent))
            } else if !call.status.requiresUserAction {
                ToolCallElapsedLabel(
                    call: call,
                    font: fonts.toolCallDetail.monospacedDigit(),
                    color: Color(colors.toolCallDetail)
                )
            }
        }
        .padding(.horizontal, layout.spacingSm)
        .padding(.vertical, layout.spacingXs)
        .background(containerColor, in: RoundedRectangle(cornerRadius: cornerRadius, style: .continuous))
        .overlay {
            if let borderColor {
                RoundedRectangle(cornerRadius: cornerRadius, style: .continuous)
                    .strokeBorder(borderColor, lineWidth: 1)
            }
        }
        .elevation(light: layout.lightElevation1, dark: layout.darkElevation1)
    }

    @ViewBuilder private func statusLine(at now: Date) -> some View {
        if let line = call.statusLine(at: now) {
            Text(line)
                .font(fonts.toolCallDetail.monospacedDigit())
                .foregroundStyle(detailColor)
                .lineLimit(2)
        }
    }

    // What Try again does on the row: a sign-in that expired or failed signs in again, and a call
    // that failed asks the question again. Nil offers nothing.
    private var retry: (@MainActor () -> Void)? {
        if call.authorization?.canRetry == true {
            guard let onRetryAuthorization else { return nil }
            let call = call
            return { onRetryAuthorization(call) }
        }
        return call.status == .failed ? onTryAgain : nil
    }

    private var detailColor: Color {
        switch call.status {
        case .failed: Color(colors.toolCallFailure)
        default: Color(colors.toolCallDetail)
        }
    }

    @ViewBuilder
    private var statusIcon: some View {
        switch call.status {
        case .completed:
            Image(systemName: "checkmark.circle.fill")
                .font(fonts.toolCallDetail.weight(.semibold))
                .foregroundStyle(Color(colors.toolCallSuccess))
        case .failed:
            Image(systemName: "xmark.circle.fill")
                .font(fonts.toolCallDetail.weight(.semibold))
                .foregroundStyle(Color(colors.toolCallFailure))
        case .cancelled:
            Image(systemName: "minus.circle.fill")
                .font(fonts.toolCallDetail.weight(.semibold))
                .foregroundStyle(Color(colors.toolCallDetail))
        case .awaitingApproval, .awaitingAuthorization:
            Circle()
                .fill(Color(tokenColors.accentWarning))
                .frame(width: layout.spacingXs, height: layout.spacingXs)
        default:
            ProgressView()
                .controlSize(.mini)
                .tint(Color(colors.toolCallAccent))
        }
    }
}

/// Isolated ticking timer subview so only the elapsed text re-renders every 100 ms while a tool
/// call is running.
@available(iOS 15.0, macOS 12.0, *)
private struct ToolCallElapsedLabel: View {
    let call: ToolCall
    let font: Font
    let color: Color

    var body: some View {
        if call.isRunning, call.startedAt != nil {
            TimelineView(.periodic(from: .now, by: 0.1)) { context in
                let elapsed = call.elapsed(at: context.date)
                Text(formatToolCallDuration(elapsed, isRunning: true))
                    .font(font)
                    .foregroundStyle(color)
            }
        } else if let duration = call.duration, duration > 0 {
            Text(formatToolCallDuration(duration, isRunning: false))
                .font(font)
                .foregroundStyle(color)
        }
    }
}

/// Formats a tool call duration for display: `"42ms"` for sub-100ms finished calls, `"0.4s"` /
/// `"2.7s"` under a minute, and `"1m 04s"` for a minute or longer.
public func formatToolCallDuration(_ duration: TimeInterval, isRunning: Bool = false) -> String {
    let clamped = max(0, duration)
    if !isRunning, clamped < 0.1 {
        let ms = max(1, Int((clamped * 1000).rounded()))
        return "\(ms)ms"
    }
    if clamped < 60 {
        return String(format: "%.1fs", clamped)
    }
    let totalSeconds = Int(clamped.rounded(.down))
    let minutes = totalSeconds / 60
    let seconds = totalSeconds % 60
    return String(format: "%dm %02ds", minutes, seconds)
}

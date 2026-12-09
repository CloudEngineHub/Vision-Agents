//
// Copyright © 2026 Stream.io Inc. All rights reserved.
//

import StreamCore
import SwiftUI

/// A tool call's question: what it asks, the agent's reason and what allowing it shares, and
/// buttons to allow or decline it, with whether the answer is on its way or could not be sent.
@available(iOS 15.0, macOS 12.0, *)
public struct ToolApprovalCard: View {
    public var approval: ToolApproval
    public var font: Font?
    public var onDecide: @MainActor @Sendable (_ allowed: Bool) -> Void

    @Injected(\.aiAppearance.colors) private var colors
    @Injected(\.aiAppearance.fonts) private var fonts
    @Injected(\.aiAppearance.tokens.layout) private var layout

    /// - Parameters:
    ///   - approval: Approval metadata describing the tool action.
    ///   - font: The font of the question, `AIAppearance.fonts.messagePart` by default.
    ///   - onDecide: Called with `true` (allow) or `false` (decline).
    public init(
        approval: ToolApproval,
        font: Font? = nil,
        onDecide: @escaping @MainActor @Sendable (_ allowed: Bool) -> Void
    ) {
        self.approval = approval
        self.font = font
        self.onDecide = onDecide
    }

    public var body: some View {
        VStack(alignment: .leading, spacing: layout.spacingSm) {
            VStack(alignment: .leading, spacing: layout.spacingXxs) {
                Text(approval.title)
                    .fontWeight(.semibold)
                    .foregroundStyle(Color(colors.toolApprovalTitle))
                ForEach(Self.lines(of: approval), id: \.self) { line in
                    Text(line)
                        .font(fonts.toolApprovalMessage)
                        .foregroundStyle(Color(colors.toolApprovalMessage))
                        .fixedSize(horizontal: false, vertical: true)
                }
            }
            HStack(spacing: layout.spacingXs) {
                Button(approval.allowTitle) { onDecide(true) }
                    .buttonStyle(.borderedProminent)
                Button(approval.declineTitle) { onDecide(false) }
                    .buttonStyle(.bordered)
                if approval.isSending {
                    ProgressView().controlSize(.small)
                }
            }
            .controlSize(.small)
            .tint(Color(colors.toolApprovalAccent))
            .disabled(approval.isSending)
            if approval.failed {
                Text(AIAppearance.localizationProvider("tool_approval.error.not_sent", "Localizable"))
                    .font(fonts.toolApprovalFailure)
                    .foregroundStyle(Color(colors.toolApprovalFailure))
            }
        }
        .font(font ?? fonts.messagePart)
        .padding(layout.spacingSm)
        .frame(maxWidth: .infinity, alignment: .leading)
        .background(Color(colors.toolApprovalBackground), in: RoundedRectangle(cornerRadius: layout.radiusLg, style: .continuous))
        .elevation(light: layout.lightElevation1, dark: layout.darkElevation1)
        .accessibilityElement(children: .contain)
    }

    /// The agent's reason, as a sentence, then what allowing it shares.
    static func lines(of approval: ToolApproval) -> [String] {
        var lines: [String] = []
        if let reason = approval.reason?.trimmingCharacters(in: .whitespacesAndNewlines), let first = reason.first {
            let sentence = first.uppercased() + reason.dropFirst()
            lines.append(sentence.last.map { ".!?…".contains($0) } == true ? sentence : sentence + ".")
        }
        if !approval.message.isEmpty {
            lines.append(approval.message)
        }
        return lines
    }
}

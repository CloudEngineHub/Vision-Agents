//
// Copyright © 2026 Stream.io Inc. All rights reserved.
//

import StreamAgentsCore
import StreamCore
import SwiftUI

/// Tool approval card displayed inside ``VoiceView`` when a tool call asks for permission.
@available(iOS 15.0, macOS 12.0, *)
public struct VoiceToolApprovalCard: View {
    public var approval: ToolApproval
    public var onDecide: @MainActor @Sendable (_ allowed: Bool) -> Void

    @Injected(\.aiAppearance.colors) private var colors
    @Injected(\.aiAppearance.fonts) private var fonts
    @Injected(\.aiAppearance.tokens.layout) private var layout

    public init(
        approval: ToolApproval,
        onDecide: @escaping @MainActor @Sendable (_ allowed: Bool) -> Void
    ) {
        self.approval = approval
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
        .font(fonts.messagePart)
        .padding(layout.spacingSm)
        .frame(maxWidth: .infinity, alignment: .leading)
        .background(Color(colors.toolApprovalBackground), in: RoundedRectangle(cornerRadius: layout.radiusLg, style: .continuous))
        .modifier(VoiceCardElevation())
        .accessibilityElement(children: .contain)
    }

    private static func lines(of approval: ToolApproval) -> [String] {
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

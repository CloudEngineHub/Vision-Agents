//
// Copyright © 2026 Stream.io Inc. All rights reserved.
//

import StreamCore
import SwiftUI

/// Asks for a tool call's sign-in, saying which provider it needs and what signing in means,
/// with buttons to connect or to say not now, and whether the answer is on its way or failed.
@available(iOS 15.0, macOS 12.0, *)
public struct ToolAuthorizationCard: View {
    public var authorization: ToolAuthorization
    public var onConnect: @MainActor @Sendable () -> Void
    public var onDecline: @MainActor @Sendable () -> Void

    @Injected(\.aiAppearance.colors) private var colors
    @Injected(\.aiAppearance.fonts) private var fonts
    @Injected(\.aiAppearance.tokens.layout) private var layout

    public init(
        authorization: ToolAuthorization,
        onConnect: @escaping @MainActor @Sendable () -> Void,
        onDecline: @escaping @MainActor @Sendable () -> Void
    ) {
        self.authorization = authorization
        self.onConnect = onConnect
        self.onDecline = onDecline
    }

    public var body: some View {
        let connectLabel = authorization.isSending
            ? L10n.ToolAuthorization.connecting
            : (authorization.connectTitle?.nonBlank ?? L10n.ToolAuthorization.connect)
        let declineLabel = authorization.declineTitle?.nonBlank ?? L10n.ToolAuthorization.decline
        VStack(alignment: .leading, spacing: layout.spacingSm) {
            VStack(alignment: .leading, spacing: layout.spacingXxs) {
                Text(authorization.title)
                    .fontWeight(.semibold)
                    .foregroundStyle(Color(colors.toolApprovalTitle))
                if !authorization.message.isEmpty {
                    Text(authorization.message)
                        .font(fonts.toolApprovalMessage)
                        .foregroundStyle(Color(colors.toolApprovalMessage))
                        .fixedSize(horizontal: false, vertical: true)
                }
            }
            HStack(spacing: layout.spacingXs) {
                Button(connectLabel) { onConnect() }
                    .buttonStyle(.borderedProminent)
                Button(declineLabel) { onDecline() }
                    .buttonStyle(.bordered)
                if authorization.isSending {
                    ProgressView().controlSize(.small)
                }
            }
            .controlSize(.small)
            .tint(Color(colors.toolApprovalAccent))
            .disabled(authorization.isSending)
            if authorization.failed {
                Text(L10n.ToolApproval.notSent)
                    .font(fonts.toolApprovalFailure)
                    .foregroundStyle(Color(colors.toolApprovalFailure))
            }
        }
        .font(fonts.messagePart)
        .padding(layout.spacingSm)
        .frame(maxWidth: .infinity, alignment: .leading)
        .background(Color(colors.toolApprovalBackground), in: RoundedRectangle(cornerRadius: layout.radiusLg, style: .continuous))
        .elevation(light: layout.lightElevation1, dark: layout.darkElevation1)
        .accessibilityElement(children: .contain)
    }
}

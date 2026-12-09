//
// Copyright © 2026 Stream.io Inc. All rights reserved.
//

import StreamAgentsUI
import SwiftUI

/// Renders the limited Markdown subset that A2UI `Text` components may contain.
///
/// The basic catalog only exposes `caption` and `body` text variants, so agents
/// express emphasis and hierarchy with Markdown. HTML, images and links are not
/// part of the supported subset.
@available(iOS 15.0, macOS 12.0, *)
struct A2UIMarkdownText: View {
    let text: String
    let isCaption: Bool

    @Environment(\.a2uiTheme) private var theme

    var body: some View {
        let markdown = SharedMarkdownView(
            text,
            style: SharedMarkdownStyle(
                font: isCaption ? theme.caption : theme.body,
                headingFonts: theme.headings,
                foregroundColor: isCaption ? theme.secondaryText : nil,
                secondaryForegroundColor: theme.secondaryText,
                borderColor: theme.border,
                blockSpacing: theme.spacing.xs
            ),
            isLinkAllowed: { _ in false }
        )
        // One paragraph keeps the width of its text, so the row or column it is in can justify
        // and align it. Longer Markdown fills the width, its blocks along the leading edge.
        if SharedMarkdownView.isAtMostOneParagraph(text) {
            markdown
        } else {
            markdown.frame(maxWidth: .infinity, alignment: .leading)
        }
    }
}

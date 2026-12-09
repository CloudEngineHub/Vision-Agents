//
// Copyright © 2026 Stream.io Inc. All rights reserved.
//

import StreamCore
import SwiftUI

/// A table in a message, on a raised card, with its columns at their natural width. A table
/// wider than the message scrolls sideways, and its trailing edge fades while more of it is to
/// the right.
@available(iOS 16.0, macOS 13.0, *)
struct TableBlockView: View {
    let configuration: BlockConfiguration

    @Injected(\.aiAppearance.colors) private var colors
    @Injected(\.aiAppearance.tokens.colors) private var tokenColors
    @Injected(\.aiAppearance.tokens.layout) private var layout

    private static let viewport = "table.viewport"

    var body: some View {
        let card = Color(tokenColors.backgroundCoreElevation1)
        ViewThatFits(in: .horizontal) {
            table
            ScrollView(.horizontal, showsIndicators: false) {
                table.background {
                    GeometryReader { proxy in
                        Color.clear.preference(
                            key: TableTrailingEdgeKey.self,
                            value: proxy.frame(in: .named(Self.viewport)).maxX
                        )
                    }
                }
            }
            .coordinateSpace(name: Self.viewport)
            .overlayPreferenceValue(TableTrailingEdgeKey.self) { trailingEdge in
                GeometryReader { proxy in
                    if Self.hasMoreToTheRight(trailingEdge: trailingEdge, viewportWidth: proxy.size.width) {
                        LinearGradient(colors: [card.opacity(0), card], startPoint: .leading, endPoint: .trailing)
                            .frame(width: layout.spacing2xl)
                            .frame(maxWidth: .infinity, alignment: .trailing)
                    }
                }
                .allowsHitTesting(false)
            }
        }
        .clipShape(RoundedRectangle(cornerRadius: layout.radiusLg, style: .continuous))
        .background(
            RoundedRectangle(cornerRadius: layout.radiusLg, style: .continuous)
                .fill(card)
                .elevation(light: layout.lightElevation1, dark: layout.darkElevation1)
        )
        .markdownMargin(top: .zero, bottom: .em(1))
    }

    // The rows divided by lines, with no border around them: the card is the table's edge.
    private var table: some View {
        configuration.label
            .fixedSize(horizontal: false, vertical: true)
            .markdownTableBorderStyle(
                TableBorderStyle(.insideHorizontalBorders, color: Color(colors.assistantMessageTableBorder))
            )
    }

    /// Whether a table whose trailing edge is at `trailingEdge` in a viewport `viewportWidth`
    /// wide goes on past its right side. Half a point past it is rounding, not more table.
    static func hasMoreToTheRight(trailingEdge: CGFloat, viewportWidth: CGFloat) -> Bool {
        trailingEdge - viewportWidth > 0.5
    }
}

// Where the table's trailing edge is in its viewport, as the person scrolls it.
@available(iOS 16.0, macOS 13.0, *)
private struct TableTrailingEdgeKey: PreferenceKey {
    static let defaultValue: CGFloat = 0
    static func reduce(value: inout CGFloat, nextValue: () -> CGFloat) {
        value = max(value, nextValue())
    }
}

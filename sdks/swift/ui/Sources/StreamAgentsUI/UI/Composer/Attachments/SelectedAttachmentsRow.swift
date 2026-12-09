//
// Copyright © 2026 Stream.io Inc. All rights reserved.
//

import StreamCore
import SwiftUI

/// The attachments picked for the next message, each with a button that removes it. The row runs
/// to the composer's edges and fades at one while a photo is hidden past it.
@available(iOS 15.0, macOS 12.0, *)
struct SelectedAttachmentsRow: View {
    @ObservedObject var composerState: MessageComposerState
    /// How far inside the composer's edges the row is placed. It runs out to them, and its first
    /// and last photos stay this far in.
    let edgeInset: CGFloat

    @State private var overflow = Overflow()

    @Environment(\.accessibilityReduceMotion) private var reduceMotion
    @Injected(\.aiAppearance.tokens.layout) private var layout

    var body: some View {
        ScrollView(.horizontal, showsIndicators: false) {
            HStack(spacing: layout.spacingSm) {
                ForEach(composerState.attachments, id: \.self) { url in
                    SelectedAttachmentThumbnail(url: url) {
                        withAnimation {
                            composerState.removeAttachment(url)
                        }
                    }
                }
            }
            .padding(.horizontal, edgeInset)
            .background {
                GeometryReader { content in
                    Color.clear.preference(
                        key: RowGeometryKey.self,
                        value: RowGeometry(content: content.frame(in: .named(Self.space)))
                    )
                }
            }
        }
        .coordinateSpace(name: Self.space)
        .background {
            GeometryReader { row in
                Color.clear.preference(key: RowGeometryKey.self, value: RowGeometry(width: row.size.width))
            }
        }
        .onPreferenceChange(RowGeometryKey.self) { geometry in
            guard let content = geometry.content, let width = geometry.width else { return }
            let overflow = Overflow(content: content, width: width, inset: edgeInset)
            guard overflow != self.overflow else { return }
            withAnimation(reduceMotion ? nil : .easeInOut(duration: 0.2)) {
                self.overflow = overflow
            }
        }
        .mask {
            // Left to right in any layout direction, as the overflow is measured.
            HStack(spacing: 0) {
                edgeFade(.leading, shown: overflow.left)
                Color.black
                edgeFade(.trailing, shown: overflow.right)
            }
            .environment(\.layoutDirection, .leftToRight)
        }
        .padding(.horizontal, -edgeInset)
    }

    // Clear at the edge, as an alpha mask, so it works on any background; opaque while no photo
    // is hidden past it.
    private func edgeFade(_ edge: HorizontalEdge, shown: Bool) -> some View {
        LinearGradient(
            colors: [.black, .clear],
            startPoint: edge == .leading ? .trailing : .leading,
            endPoint: edge == .leading ? .leading : .trailing
        )
        .overlay(Color.black.opacity(shown ? 0 : 1))
        .frame(width: layout.spacing2xl)
    }

    private static let space = "SelectedAttachmentsRow.scroll"
}

@available(iOS 15.0, macOS 12.0, *)
extension SelectedAttachmentsRow {
    /// The ends of the row, left and right on screen in any layout direction, that a photo is
    /// hidden past, wholly or in part.
    struct Overflow: Equatable {
        var left = false
        var right = false
    }
}

@available(iOS 15.0, macOS 12.0, *)
extension SelectedAttachmentsRow.Overflow {
    /// - Parameters:
    ///   - content: The photos and the room at each end of them, in the row's coordinates.
    ///   - width: The row's width.
    ///   - inset: The room at each end, which scrolls out of view without hiding a photo.
    init(content: CGRect, width: CGFloat, inset: CGFloat) {
        // Less than half a point is rounding, not a hidden photo.
        left = content.minX + inset < -0.5
        right = content.maxX - inset > width + 0.5
    }
}

// What the row measures of itself: its content's frame, from inside the scroll view, and its
// width, from outside it.
@available(iOS 15.0, macOS 12.0, *)
private struct RowGeometry: Equatable {
    var content: CGRect?
    var width: CGFloat?
}

@available(iOS 15.0, macOS 12.0, *)
private struct RowGeometryKey: PreferenceKey {
    static let defaultValue = RowGeometry()

    // Each reading fills in its own half, and a view that reports neither changes nothing.
    static func reduce(value: inout RowGeometry, nextValue: () -> RowGeometry) {
        let next = nextValue()
        value.content = next.content ?? value.content
        value.width = next.width ?? value.width
    }
}

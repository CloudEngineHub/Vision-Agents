//
// Copyright © 2026 Stream.io Inc. All rights reserved.
//

import StreamAgentsCore
import StreamCore
import SwiftUI

/// Fixed-height subtitle band that renders live speech captions without shifting the
/// surrounding voice layout. A caption grows to about four lines; a longer one scrolls, keeping
/// the newest words in view, so a reply is never cut off while it is spoken. User speech is
/// italicized.
@available(iOS 15.0, macOS 12.0, *)
public struct VoiceCaptions: View {
    public let caption: VoiceCaption?

    @Injected(\.aiAppearance.tokens.colors) private var tokenColors
    @Injected(\.aiAppearance.tokens.fonts) private var tokenFonts
    @Injected(\.aiAppearance.tokens.layout) private var layout

    /// The most of a caption that shows at once: about four lines of its font.
    @ScaledMetric(relativeTo: .subheadline) private var maxTextHeight: CGFloat = 84

    public init(caption: VoiceCaption?) {
        self.caption = caption
    }

    public var body: some View {
        let isVisible = caption?.isVisible == true && !(caption?.text.isEmpty ?? true)

        ZStack(alignment: .bottom) {
            if let caption, !caption.text.isEmpty {
                let text = caption.isUser ? Text(caption.text).italic() : Text(caption.text)
                let label =
                    text
                    .font(tokenFonts.subheadline)
                    .foregroundStyle(Color(tokenColors.textPrimary))
                    .multilineTextAlignment(.center)
                Group {
                    if #available(iOS 16.0, macOS 13.0, *) {
                        ViewThatFits(in: .vertical) {
                            label.fixedSize(horizontal: false, vertical: true)
                            ScrollingCaption(label: label, text: caption.text, height: maxTextHeight)
                        }
                    } else {
                        ScrollingCaption(label: label, text: caption.text, height: maxTextHeight)
                    }
                }
                .padding(.horizontal, layout.spacingMd)
                .padding(.vertical, layout.spacingXs)
                .background(
                    Color(tokenColors.backgroundCoreSurfaceDefault).opacity(0.9),
                    in: RoundedRectangle(cornerRadius: layout.radiusLg, style: .continuous)
                )
                .opacity(isVisible ? 1 : 0)
                .animation(.easeInOut(duration: 0.25), value: isVisible)
            }
        }
        .frame(maxWidth: .infinity)
        .frame(height: maxTextHeight + 2 * layout.spacingXs, alignment: .bottom)
        .padding(.horizontal, layout.spacingXl)
    }
}

/// A caption longer than its band: it scrolls to its newest words as they come, and the lines
/// above fade out at the top edge.
@available(iOS 15.0, macOS 12.0, *)
private struct ScrollingCaption<Label: View>: View {
    let label: Label
    let text: String
    let height: CGFloat

    private static var end: String { "caption-end" }

    var body: some View {
        ScrollViewReader { proxy in
            ScrollView(.vertical, showsIndicators: false) {
                label
                    .fixedSize(horizontal: false, vertical: true)
                    .frame(maxWidth: .infinity, minHeight: height)
                    .id(Self.end)
            }
            .frame(height: height)
            .mask(
                LinearGradient(
                    stops: [.init(color: .clear, location: 0), .init(color: .black, location: 0.25)],
                    startPoint: .top, endPoint: .bottom
                )
            )
            .onAppear { proxy.scrollTo(Self.end, anchor: .bottom) }
            .onChange(of: text) { _ in proxy.scrollTo(Self.end, anchor: .bottom) }
        }
    }
}

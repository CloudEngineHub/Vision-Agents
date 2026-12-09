//
// Copyright © 2026 Stream.io Inc. All rights reserved.
//

import SwiftUI

// Values by their text, keeping those used lately: a value used again moves to the current
// generation, and the older one is dropped once the current one holds `limit` values.
@available(iOS 15.0, macOS 12.0, *)
package struct RecentValues<Value> {
    package let limit: Int
    private var current: [String: Value] = [:]
    private var previous: [String: Value] = [:]

    package init(limit: Int) {
        self.limit = max(limit, 1)
    }

    package var count: Int { current.count + previous.count }

    package mutating func value(for key: String, make: (String) -> Value) -> Value {
        if let value = current[key] { return value }
        let value = previous.removeValue(forKey: key) ?? make(key)
        if current.count >= limit {
            previous = current
            current = [:]
        }
        current[key] = value
        return value
    }
}

@available(iOS 15.0, macOS 12.0, *)
@MainActor
private enum SharedMarkdownCache {
    private static var parsed = RecentValues<MarkdownContent>(limit: 256)

    static func content(for text: String) -> MarkdownContent {
        parsed.value(for: text) { MarkdownContent($0) }
    }
}

/// Visual tokens for `SharedMarkdownView`, used by OpenUI and A2UI components so they reuse
/// `StreamMarkdownUI` without duplicating Markdown parsers or block renderers.
@available(iOS 15.0, macOS 12.0, *)
package struct SharedMarkdownStyle: Sendable {
    /// The font of the text, such as a theme's body font.
    package var font: Font
    /// The fonts of headings, from level 1. A level past the last uses the last.
    package var headingFonts: [Font]
    package var foregroundColor: Color?
    package var secondaryForegroundColor: Color
    package var borderColor: Color
    package var subtleFillColor: Color
    package var blockSpacing: CGFloat
    package var cornerRadius: CGFloat
    /// Whether a single newline in a paragraph starts a new line, rather than reading as a space.
    package var preservesLineBreaks: Bool

    package init(
        font: Font = .body,
        headingFonts: [Font] = [],
        foregroundColor: Color? = nil,
        secondaryForegroundColor: Color = .secondary,
        borderColor: Color = .secondary.opacity(0.3),
        subtleFillColor: Color = .secondary.opacity(0.08),
        blockSpacing: CGFloat = 10,
        cornerRadius: CGFloat = 8,
        preservesLineBreaks: Bool = false
    ) {
        self.font = font
        self.headingFonts = headingFonts
        self.foregroundColor = foregroundColor
        self.secondaryForegroundColor = secondaryForegroundColor
        self.borderColor = borderColor
        self.subtleFillColor = subtleFillColor
        self.blockSpacing = blockSpacing
        self.cornerRadius = cornerRadius
        self.preservesLineBreaks = preservesLineBreaks
    }

    // The font of a heading of `level`, from 1; the text's font when there are no heading fonts.
    func headingFont(_ level: Int) -> Font {
        guard !headingFonts.isEmpty else { return font }
        return headingFonts[min(max(level, 1), headingFonts.count) - 1]
    }
}

/// Renders Markdown using `StreamMarkdownUI` with cached parsing, disabled remote image fetching,
/// and link filtering. It is as wide as its text needs: a caller that fills the width it is offered
/// adds a frame.
@available(iOS 15.0, macOS 12.0, *)
package struct SharedMarkdownView: View {
    private let text: String
    private let style: SharedMarkdownStyle
    private let isLinkAllowed: @Sendable (URL) -> Bool
    private let codeBlock: (@MainActor @Sendable (_ language: String?, _ content: String) -> AnyView)?

    package init(
        _ text: String,
        style: SharedMarkdownStyle = SharedMarkdownStyle(),
        isLinkAllowed: @escaping @Sendable (URL) -> Bool = { _ in false },
        codeBlock: (@MainActor @Sendable (_ language: String?, _ content: String) -> AnyView)? = nil
    ) {
        self.text = text
        self.style = style
        self.isLinkAllowed = isLinkAllowed
        self.codeBlock = codeBlock
    }

    package var body: some View {
        let content = SharedMarkdownCache.content(for: text)
            .loadingImages(.never)
            .filteringLinks(isLinkAllowed)
        Markdown(content)
            .markdownTheme(markdownTheme)
            .markdownSoftBreakMode(style.preservesLineBreaks ? .lineBreak : .space)
    }

    /// Whether `text` is one paragraph or none, which a caller may show at its natural width
    /// rather than the width it is offered.
    @MainActor
    package static func isAtMostOneParagraph(_ text: String) -> Bool {
        let blocks = SharedMarkdownCache.content(for: text).blocks
        guard let block = blocks.first else { return true }
        guard blocks.count == 1, case .paragraph = block else { return false }
        return true
    }

    private var markdownTheme: Theme {
        let style = self.style
        var theme = Theme.basic
            .text {
                FontFamily(.font(style.font))
                if let color = style.foregroundColor {
                    ForegroundColor(color)
                }
            }
            .paragraph { configuration in
                configuration.label
                    .fixedSize(horizontal: false, vertical: true)
                    .markdownMargin(top: .zero, bottom: style.blockSpacing)
            }
            .heading1 { Self.heading($0, level: 1, style: style) }
            .heading2 { Self.heading($0, level: 2, style: style) }
            .heading3 { Self.heading($0, level: 3, style: style) }
            .heading4 { Self.heading($0, level: 4, style: style) }
            .heading5 { Self.heading($0, level: 5, style: style) }
            .heading6 { Self.heading($0, level: 6, style: style) }
            .blockquote { configuration in
                HStack(alignment: .top, spacing: 12) {
                    RoundedRectangle(cornerRadius: 2)
                        .fill(style.borderColor)
                        .frame(width: 3)
                    configuration.label
                        .markdownTextStyle {
                            ForegroundColor(style.secondaryForegroundColor)
                        }
                }
                .fixedSize(horizontal: false, vertical: true)
                .markdownMargin(top: .zero, bottom: style.blockSpacing)
            }
            .table { configuration in
                ScrollView(.horizontal, showsIndicators: false) {
                    configuration.label
                        .overlay(
                            RoundedRectangle(cornerRadius: style.cornerRadius)
                                .stroke(style.borderColor, lineWidth: 0.5)
                        )
                        .clipShape(RoundedRectangle(cornerRadius: style.cornerRadius))
                }
                .markdownMargin(top: .zero, bottom: style.blockSpacing)
            }
            .tableCell { configuration in
                configuration.label
                    .markdownTextStyle {
                        if configuration.row == 0 {
                            FontWeight(.semibold)
                        }
                    }
                    .fixedSize(horizontal: false, vertical: true)
                    .padding(.horizontal, 12)
                    .padding(.vertical, 8)
                    .background(configuration.row == 0 ? style.subtleFillColor : .clear)
            }
            .thematicBreak {
                Divider().markdownMargin(top: style.blockSpacing * 0.5, bottom: style.blockSpacing)
            }

        if let codeBlock {
            theme = theme.codeBlock { configuration in
                codeBlock(configuration.language, configuration.content)
                    .markdownMargin(top: .zero, bottom: style.blockSpacing)
            }
        }
        return theme
    }

    // A heading in its level's font, with less room above it the deeper it is.
    @MainActor
    private static func heading(_ configuration: BlockConfiguration, level: Int, style: SharedMarkdownStyle) -> some View {
        configuration.label
            .markdownMargin(top: style.blockSpacing * max(0.6 - 0.1 * CGFloat(level), 0.3), bottom: style.blockSpacing)
            .markdownTextStyle {
                FontFamily(.font(style.headingFont(level)))
            }
    }
}

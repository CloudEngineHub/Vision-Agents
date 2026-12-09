//
// Copyright © 2026 Stream.io Inc. All rights reserved.
//

import StreamAgentsUI
import SwiftUI
#if canImport(UIKit)
import UIKit
#elseif canImport(AppKit)
import AppKit
#endif

/// Renders Markdown using `StreamAgentsUI`'s shared Markdown engine (headings, paragraphs, lists,
/// task lists, quotes, fenced code, tables and rules; inline emphasis, code and links).
@available(iOS 17.0, macOS 14.0, *)
struct MarkdownView: View {
    let text: String
    let baseFont: Font?
    let foreground: Color?
    @Environment(\.openUITheme) private var theme

    init(_ text: String, font: Font? = nil, foreground: Color? = nil) {
        self.text = text
        self.baseFont = font
        self.foreground = foreground
    }

    var body: some View {
        SharedMarkdownView(
            text,
            style: SharedMarkdownStyle(
                font: baseFont ?? theme.fonts.body,
                headingFonts: [
                    theme.fonts.titleLarge,
                    theme.fonts.title,
                    theme.fonts.heading,
                    theme.fonts.bodySmall.weight(.semibold),
                ],
                foregroundColor: foreground ?? theme.colors.textPrimary,
                secondaryForegroundColor: theme.colors.textSecondary,
                borderColor: theme.colors.border,
                subtleFillColor: theme.colors.subtleFill,
                blockSpacing: theme.spacing.s + 2,
                cornerRadius: theme.radius.small,
                preservesLineBreaks: true
            ),
            isLinkAllowed: OpenUILink.isOpenable,
            codeBlock: { language, code in
                AnyView(CodeBlockView(language: language, code: code))
            }
        )
        .frame(maxWidth: .infinity, alignment: .leading)
    }
}

// Parsed inline Markdown for texts shown recently, so views rebuilt while other parts of a reply
// stream in don't re-parse it.
@available(iOS 17.0, macOS 14.0, *)
@MainActor
enum MarkdownCache {
    private static var parsedInline = RecentValues<AttributedString>(limit: 256)

    static func inline(for text: String) -> AttributedString {
        parsedInline.value(for: text, make: InlineMarkdown.attributed)
    }
}

/// Inline Markdown → `AttributedString` (falls back to plain text when parsing fails).
@available(iOS 17.0, macOS 14.0, *)
enum InlineMarkdown {
    @MainActor
    static func cached(_ text: String) -> AttributedString {
        MarkdownCache.inline(for: text)
    }

    static func attributed(_ text: String) -> AttributedString {
        let options = AttributedString.MarkdownParsingOptions(
            allowsExtendedAttributes: false,
            interpretedSyntax: .inlineOnlyPreservingWhitespace,
            failurePolicy: .returnPartiallyParsedIfPossible
        )
        var string = (try? AttributedString(markdown: text, options: options)) ?? AttributedString(text)
        let unsafeLinks = string.runs.filter { run in
            guard let link = run.link else { return false }
            return !OpenUILink.isOpenable(link)
        }.map(\.range)
        for range in unsafeLinks {
            string[range].link = nil
        }
        return string
    }
}

/// A monospaced code block with an optional language label and copy button.
@available(iOS 17.0, macOS 14.0, *)
struct CodeBlockView: View {
    let language: String?
    let code: String
    @Environment(\.openUITheme) private var theme
    @State private var copied = false

    init(language: String?, code: String) {
        self.language = language
        self.code = code
    }

    var body: some View {
        VStack(alignment: .leading, spacing: 0) {
            HStack(spacing: theme.spacing.s) {
                Text(language?.isEmpty == false ? language! : L10n.CodeBlock.languageFallback)
                    .font(theme.fonts.caption.weight(.medium))
                    .foregroundStyle(theme.colors.textSecondary)
                Spacer()
                Button {
                    Pasteboard.copy(code)
                    copied = true
                    Task { @MainActor in
                        try? await Task.sleep(nanoseconds: 1_500_000_000)
                        copied = false
                    }
                } label: {
                    Label(copied ? L10n.CodeBlock.copied : L10n.CodeBlock.copy, systemImage: copied ? "checkmark" : "doc.on.doc")
                        .font(theme.fonts.caption)
                }
                .buttonStyle(.borderless)
                .foregroundStyle(theme.colors.textSecondary)
            }
            .padding(.horizontal, theme.spacing.m)
            .padding(.vertical, theme.spacing.s)
            Divider()
            ScrollView(.horizontal, showsIndicators: false) {
                Text(code)
                    .font(theme.fonts.code)
                    .foregroundStyle(theme.colors.textPrimary)
                    .textSelection(.enabled)
                    .padding(theme.spacing.m)
                    .fixedSize(horizontal: true, vertical: true)
            }
        }
        .background(theme.colors.sunkenSurface, in: RoundedRectangle(cornerRadius: theme.radius.small))
    }
}

/// Clipboard access across platforms.
@available(iOS 17.0, macOS 14.0, *)
enum Pasteboard {
    @MainActor
    static func copy(_ string: String) {
        #if canImport(UIKit)
        UIPasteboard.general.string = string
        #elseif canImport(AppKit)
        NSPasteboard.general.clearContents()
        NSPasteboard.general.setString(string, forType: .string)
        #endif
    }
}

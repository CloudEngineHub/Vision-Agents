import SwiftUI
import Testing
import UIKit

@testable import StreamAgentsA2UI
@testable import StreamAgentsOpenUI

// The size `view` takes when it is offered `width`, and as much height as it wants.
@MainActor
private func size(of view: some View, width: CGFloat = 300) -> CGSize {
    UIHostingController(rootView: view).sizeThatFits(in: CGSize(width: width, height: .greatestFiniteMagnitude))
}

/// The Markdown of an A2UI `Text` component.
@MainActor
@Suite struct A2UIMarkdownTextTests {
    /// One paragraph is as wide as its words, so a row can put it at its end and a column can
    /// center it. A heading with text under it fills the width.
    @Test func oneParagraphKeepsTheWidthOfItsTextAndLongerMarkdownFillsTheWidth() {
        #expect(size(of: A2UIMarkdownText(text: "Total", isCaption: false)).width < 150)
        #expect(size(of: A2UIMarkdownText(text: "**Order** shipped", isCaption: true)).width < 150)
        #expect(size(of: A2UIMarkdownText(text: "", isCaption: false)).width < 150)
        #expect(size(of: A2UIMarkdownText(text: "## Order\n\nShipped today", isCaption: false)).width == 300)
    }

    /// The text and its headings are in the theme's fonts, such as the app's own.
    @Test func textAndHeadingsAreInTheThemesFonts() {
        let small = A2UITheme(body: .system(size: 10), headings: [.system(size: 10)])
        let large = A2UITheme(body: .system(size: 40), headings: [.system(size: 40)])
        for text in ["Shipped today", "# Order"] {
            let view = A2UIMarkdownText(text: text, isCaption: false)
            let smallHeight = size(of: view.environment(\.a2uiTheme, small)).height
            let largeHeight = size(of: view.environment(\.a2uiTheme, large)).height
            #expect(largeHeight > smallHeight * 2, "\(text)")
        }
    }
}

/// The Markdown of an OpenUI component's text.
@MainActor
@Suite struct OpenUIMarkdownViewTests {
    /// The text and its headings are in the theme's fonts, which `OpenUITheme(appearance:)` takes
    /// from the app's design tokens.
    @Test func textAndHeadingsAreInTheThemesFonts() {
        guard #available(iOS 17.0, macOS 14.0, *) else { return }
        var small = OpenUITheme()
        small.fonts.body = .system(size: 10)
        small.fonts.titleLarge = .system(size: 10)
        var large = OpenUITheme()
        large.fonts.body = .system(size: 40)
        large.fonts.titleLarge = .system(size: 40)
        for text in ["Shipped today", "# Order"] {
            let view = MarkdownView(text)
            let smallHeight = size(of: view.environment(\.openUITheme, small)).height
            let largeHeight = size(of: view.environment(\.openUITheme, large)).height
            #expect(largeHeight > smallHeight * 2, "\(text)")
        }
    }

    /// A single newline starts a new line, as in an address, rather than reading as a space.
    @Test func aSingleNewlineStartsANewLine() {
        guard #available(iOS 17.0, macOS 14.0, *) else { return }
        let broken = size(of: MarkdownView("Jane Doe\n221B Baker St")).height
        let joined = size(of: MarkdownView("Jane Doe 221B Baker St")).height
        #expect(broken > joined * 1.5)
    }
}

import CoreGraphics
import Testing

@testable import StreamAgentsOpenUI

/// An OpenUI table wider than the card, which scrolls sideways.
@Suite struct OpenUITableTests {
    /// The trailing edge fades while more of the table is past it, so the person can tell it
    /// scrolls, and stops fading once its end is in view, where a fade would hide its last column.
    @Test func theTrailingEdgeFadesOnlyWhileMoreOfTheTableIsPastIt() {
        guard #available(iOS 17.0, macOS 14.0, *) else { return }
        let fade: (CGRect) -> CGFloat = { TableView.trailingFade(of: $0, in: 300, over: 24) }

        #expect(fade(CGRect(x: 0, y: 0, width: 520, height: 200)) == 1)
        #expect(fade(CGRect(x: -100, y: 0, width: 520, height: 200)) == 1)
        #expect(fade(CGRect(x: -208, y: 0, width: 520, height: 200)) == 0.5)
        #expect(fade(CGRect(x: -220, y: 0, width: 520, height: 200)) == 0)
        // Scrolled a fraction of a point past the end, as a scroll view settles.
        #expect(fade(CGRect(x: -220.5, y: 0, width: 520, height: 200)) == 0)
    }
}

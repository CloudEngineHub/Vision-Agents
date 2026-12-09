import SwiftUI
import Testing

@testable import StreamAgentsUI

/// How a table in a reply sizes its columns and shows that it scrolls.
@MainActor
@Suite struct MarkdownTableTests {
    /// In a scroll view a cell is offered no width, and it wraps at its maximum rather than
    /// running on one line. A narrower column keeps the width it was given.
    @available(iOS 16.0, *)
    @Test func aCellWrapsAtItsMaximumWidthWhenOfferedAnyWidth() {
        let limit = CellWidthLimit(maxWidth: 238)
        #expect(limit.limited(.unspecified).width == 238)
        #expect(limit.limited(.infinity).width == 238)
        #expect(limit.limited(ProposedViewSize(width: 400, height: 60)) == ProposedViewSize(width: 238, height: 60))
        #expect(limit.limited(ProposedViewSize(width: 120, height: nil)).width == 120)
    }

    /// The trailing edge fades only while part of the table is past the right side: not on a
    /// table that fits, not before it is measured, and not at the end, where layout can leave
    /// the edge a fraction of a point out.
    @available(iOS 16.0, *)
    @Test func theTrailingEdgeFadesOnlyWhileMoreOfTheTableIsToTheRight() {
        #expect(TableBlockView.hasMoreToTheRight(trailingEdge: 712, viewportWidth: 370))
        #expect(TableBlockView.hasMoreToTheRight(trailingEdge: 371, viewportWidth: 370))
        #expect(!TableBlockView.hasMoreToTheRight(trailingEdge: 370.33, viewportWidth: 370))
        #expect(!TableBlockView.hasMoreToTheRight(trailingEdge: 370, viewportWidth: 370))
        #expect(!TableBlockView.hasMoreToTheRight(trailingEdge: 0, viewportWidth: 370))
    }
}

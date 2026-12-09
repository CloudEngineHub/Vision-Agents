import CoreGraphics
import Testing

@testable import StreamAgentsUI

/// Which ends of the composer's row of picked photos fade: those a photo is hidden past.
@Suite struct SelectedAttachmentsRowTests {
    // Photos 100pt wide and 12pt apart, with 12pt of room at each end of the row.
    let inset: CGFloat = 12

    func photos(_ count: Int, scrolledBy offset: CGFloat = 0) -> CGRect {
        let photos = CGFloat(count) * 100 + CGFloat(count - 1) * 12
        return CGRect(x: -offset, y: 0, width: photos + 2 * inset, height: 100)
    }

    func overflow(_ content: CGRect, width: CGFloat = 314) -> SelectedAttachmentsRow.Overflow {
        SelectedAttachmentsRow.Overflow(content: content, width: width, inset: inset)
    }

    @Test func photosThatAllFitFadeNowhere() {
        #expect(overflow(photos(1)) == .init(left: false, right: false))
        #expect(overflow(photos(2)) == .init(left: false, right: false))
    }

    @Test func photosPastTheRightEdgeFadeItUntilScrolledToTheEnd() {
        let content = photos(5)
        #expect(overflow(content) == .init(left: false, right: true))
        #expect(overflow(photos(5, scrolledBy: 30)) == .init(left: true, right: true))
        #expect(overflow(photos(5, scrolledBy: content.width - 314)) == .init(left: true, right: false))
    }

    // Two photos and the room at their ends are 6pt wider than a 230pt row, so it scrolls, but
    // both photos show whole.
    @Test func onlyTheRoomAtTheEndsOutOfViewFadesNothing() {
        #expect(overflow(photos(2), width: 230) == .init(left: false, right: false))
        #expect(overflow(photos(2, scrolledBy: 6), width: 230) == .init(left: false, right: false))
    }

    @Test func lessThanHalfAPointOutOfViewIsRounding() {
        let end = photos(5).width - 314
        #expect(overflow(photos(5, scrolledBy: end - inset - 0.4)).right == false)
        #expect(overflow(photos(5, scrolledBy: end - inset - 1)).right)
        #expect(overflow(photos(5, scrolledBy: inset + 0.4)).left == false)
        #expect(overflow(photos(5, scrolledBy: inset + 1)).left)
    }
}

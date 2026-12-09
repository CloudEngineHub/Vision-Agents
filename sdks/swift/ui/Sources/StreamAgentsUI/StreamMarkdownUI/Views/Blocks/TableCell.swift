import SwiftUI

@available(iOS 16.0, macOS 13.0, tvOS 16.0, watchOS 9.0, *)
struct TableCell: View {
  @Environment(\.theme.tableCell) private var tableCell

  private let row: Int
  private let column: Int
  private let cell: RawTableCell

  init(row: Int, column: Int, cell: RawTableCell) {
    self.row = row
    self.column = column
    self.cell = cell
  }

  var body: some View {
    self.tableCell.makeBody(
      configuration: .init(
        row: self.row,
        column: self.column,
        label: .init(self.cappedLabel),
        content: .init(block: .paragraph(content: cell.content))
      )
    )
    .tableCellBounds(forRow: self.row, column: self.column)
  }

  // A table as wide as it likes, such as one that scrolls sideways, keeps each cell to its
  // natural width up to `maxWidth`, where a long cell wraps between words.
  private var cappedLabel: some View {
    TextStyleAttributesReader { attributes in
      CellWidthLimit(maxWidth: Self.maxWidth.points(relativeTo: attributes.fontProperties)) {
        self.label
      }
    }
  }

  private static let maxWidth = RelativeSize.em(14)

  @ViewBuilder private var label: some View {
    if let imageFlow = ImageFlow(self.cell.content) {
      imageFlow
    } else {
      InlineText(self.cell.content)
    }
  }
}

// Offers its content the width it is offered, but no more than `maxWidth`. A view offered no
// width, as in a scroll view, gets `maxWidth`, which text wraps within.
@available(iOS 16.0, macOS 13.0, tvOS 16.0, watchOS 9.0, *)
struct CellWidthLimit: Layout {
  let maxWidth: CGFloat

  func sizeThatFits(proposal: ProposedViewSize, subviews: Subviews, cache: inout ()) -> CGSize {
    subviews.first?.sizeThatFits(self.limited(proposal)) ?? .zero
  }

  func placeSubviews(in bounds: CGRect, proposal: ProposedViewSize, subviews: Subviews, cache: inout ()) {
    subviews.first?.place(at: bounds.origin, proposal: self.limited(ProposedViewSize(bounds.size)))
  }

  func limited(_ proposal: ProposedViewSize) -> ProposedViewSize {
    ProposedViewSize(width: min(proposal.width ?? self.maxWidth, self.maxWidth), height: proposal.height)
  }
}

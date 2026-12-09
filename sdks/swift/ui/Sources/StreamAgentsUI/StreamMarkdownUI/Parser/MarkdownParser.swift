import Foundation
@preconcurrency internal import StreamAgentsCMark

// Markdown can come from a model or another person, so it mustn't be able to crash or freeze the
// app. This conversion and the views that show its result recurse once per level of nesting:
// content nested deeper than `maxDepth` shows as plain text. Each table cell is a view, and
// cmark-gfm fills short rows with empty cells, so that a 2 KB table can have 90,000 of them: a
// table shows at most `maxTableColumns` columns, and the rows that fit in `maxTableCells`.
@available(iOS 15.0, macOS 12.0, *)
enum MarkdownLimits {
  static let maxDepth = 32
  static let maxTableColumns = 32
  static let maxTableCells = 2000
}

@available(iOS 15.0, macOS 12.0, *)
extension Array where Element == BlockNode {
  init(markdown: String) {
    let blocks = UnsafeNode.parseMarkdown(markdown) { document in
      document.blockChildren(depth: 0)
    }
    self.init(blocks ?? .init())
  }
}

@available(iOS 15.0, macOS 12.0, *)
extension BlockNode {
  fileprivate init?(unsafeNode: UnsafeNode, depth: Int) {
    guard depth < MarkdownLimits.maxDepth else {
      self = .paragraph(content: [.text(unsafeNode.plainText)])
      return
    }
    switch unsafeNode.nodeType {
    case .blockquote:
      self = .blockquote(children: unsafeNode.blockChildren(depth: depth + 1))
    case .list:
      if unsafeNode.children.contains(where: \.isTaskListItem) {
        self = .taskList(
          isTight: unsafeNode.isTightList,
          items: unsafeNode.children.map { RawTaskListItem(unsafeNode: $0, depth: depth + 1) }
        )
      } else {
        switch unsafeNode.listType {
        case CMARK_BULLET_LIST:
          self = .bulletedList(
            isTight: unsafeNode.isTightList,
            items: unsafeNode.children.map { RawListItem(unsafeNode: $0, depth: depth + 1) }
          )
        case CMARK_ORDERED_LIST:
          self = .numberedList(
            isTight: unsafeNode.isTightList,
            start: unsafeNode.listStart,
            items: unsafeNode.children.map { RawListItem(unsafeNode: $0, depth: depth + 1) }
          )
        default:
          fatalError("cmark reported a list node without a list type.")
        }
      }
    case .codeBlock:
      self = .codeBlock(fenceInfo: unsafeNode.fenceInfo, content: unsafeNode.literal ?? "")
    case .htmlBlock:
      self = .htmlBlock(content: unsafeNode.literal ?? "")
    case .paragraph:
      self = .paragraph(content: unsafeNode.inlineChildren(depth: depth + 1))
    case .heading:
      self = .heading(
        level: unsafeNode.headingLevel,
        content: unsafeNode.inlineChildren(depth: depth + 1)
      )
    case .table:
      let columns = min(unsafeNode.tableColumns, MarkdownLimits.maxTableColumns)
      let rows = MarkdownLimits.maxTableCells / max(columns, 1)
      self = .table(
        columnAlignments: Array(unsafeNode.tableAlignments.prefix(columns)),
        rows: unsafeNode.children.prefix(rows).map {
          RawTableRow(unsafeNode: $0, columns: columns, depth: depth + 1)
        }
      )
    case .thematicBreak:
      self = .thematicBreak
    default:
      assertionFailure("Unhandled node type '\(unsafeNode.nodeType)' in BlockNode.")
      return nil
    }
  }
}

@available(iOS 15.0, macOS 12.0, *)
extension RawListItem {
  fileprivate init(unsafeNode: UnsafeNode, depth: Int) {
    guard unsafeNode.nodeType == .item else {
      fatalError("Expected a list item but got a '\(unsafeNode.nodeType)' instead.")
    }
    self.init(children: unsafeNode.blockChildren(depth: depth))
  }
}

@available(iOS 15.0, macOS 12.0, *)
extension RawTaskListItem {
  fileprivate init(unsafeNode: UnsafeNode, depth: Int) {
    guard unsafeNode.nodeType == .taskListItem || unsafeNode.nodeType == .item else {
      fatalError("Expected a list item but got a '\(unsafeNode.nodeType)' instead.")
    }
    self.init(
      isCompleted: unsafeNode.isTaskListItemChecked,
      children: unsafeNode.blockChildren(depth: depth)
    )
  }
}

@available(iOS 15.0, macOS 12.0, *)
extension RawTableRow {
  fileprivate init(unsafeNode: UnsafeNode, columns: Int, depth: Int) {
    guard unsafeNode.nodeType == .tableRow || unsafeNode.nodeType == .tableHead else {
      fatalError("Expected a table row but got a '\(unsafeNode.nodeType)' instead.")
    }
    self.init(cells: unsafeNode.children.prefix(columns).map { RawTableCell(unsafeNode: $0, depth: depth) })
  }
}

@available(iOS 15.0, macOS 12.0, *)
extension RawTableCell {
  fileprivate init(unsafeNode: UnsafeNode, depth: Int) {
    guard unsafeNode.nodeType == .tableCell else {
      fatalError("Expected a table cell but got a '\(unsafeNode.nodeType)' instead.")
    }
    self.init(content: unsafeNode.inlineChildren(depth: depth))
  }
}

@available(iOS 15.0, macOS 12.0, *)
extension InlineNode {
  fileprivate init?(unsafeNode: UnsafeNode, depth: Int) {
    guard depth < MarkdownLimits.maxDepth else {
      self = .text(unsafeNode.plainText)
      return
    }
    switch unsafeNode.nodeType {
    case .text:
      self = .text(unsafeNode.literal ?? "")
    case .softBreak:
      self = .softBreak
    case .lineBreak:
      self = .lineBreak
    case .code:
      self = .code(unsafeNode.literal ?? "")
    case .html:
      self = .html(unsafeNode.literal ?? "")
    case .emphasis:
      self = .emphasis(children: unsafeNode.inlineChildren(depth: depth + 1))
    case .strong:
      self = .strong(children: unsafeNode.inlineChildren(depth: depth + 1))
    case .strikethrough:
      self = .strikethrough(children: unsafeNode.inlineChildren(depth: depth + 1))
    case .link:
      self = .link(
        destination: unsafeNode.url ?? "",
        children: unsafeNode.inlineChildren(depth: depth + 1)
      )
    case .image:
      self = .image(
        source: unsafeNode.url ?? "",
        children: unsafeNode.inlineChildren(depth: depth + 1)
      )
    default:
      assertionFailure("Unhandled node type '\(unsafeNode.nodeType)' in InlineNode.")
      return nil
    }
  }
}

@available(iOS 15.0, macOS 12.0, *)
private typealias UnsafeNode = UnsafeMutablePointer<cmark_node>

@available(iOS 15.0, macOS 12.0, *)
extension UnsafeNode {
  fileprivate var nodeType: NodeType {
    let typeString = String(cString: stream_agents_cmark_node_get_type_string(self))
    guard let nodeType = NodeType(rawValue: typeString) else {
      fatalError("Unknown node type '\(typeString)' found.")
    }
    return nodeType
  }

  fileprivate var children: UnsafeNodeSequence {
    .init(stream_agents_cmark_node_first_child(self))
  }

  fileprivate func blockChildren(depth: Int) -> [BlockNode] {
    self.children.compactMap { BlockNode(unsafeNode: $0, depth: depth) }
  }

  fileprivate func inlineChildren(depth: Int) -> [InlineNode] {
    self.children.compactMap { InlineNode(unsafeNode: $0, depth: depth) }
  }

  // The text in the node, without its formatting. It walks the node with cmark's iterator rather
  // than recursion, and its length is at most the node's: cmark's plain text renderer indents
  // each line by every list around it.
  fileprivate var plainText: String {
    guard let iterator = stream_agents_cmark_iter_new(self) else { return "" }
    defer { stream_agents_cmark_iter_free(iterator) }
    var text = ""
    var event = stream_agents_cmark_iter_next(iterator)
    while event != CMARK_EVENT_DONE {
      if let node = stream_agents_cmark_iter_get_node(iterator) {
        let type = stream_agents_cmark_node_get_type(node)
        if event == CMARK_EVENT_ENTER, let literal = stream_agents_cmark_node_get_literal(node) {
          text += String(cString: literal)
        } else if event == CMARK_EVENT_ENTER, type == CMARK_NODE_SOFTBREAK {
          text += " "
        } else if (event == CMARK_EVENT_ENTER && type == CMARK_NODE_LINEBREAK)
          || (event == CMARK_EVENT_EXIT && (type == CMARK_NODE_PARAGRAPH || type == CMARK_NODE_HEADING))
        {
          text += "\n"
        }
      }
      event = stream_agents_cmark_iter_next(iterator)
    }
    return text.trimmingCharacters(in: .whitespacesAndNewlines)
  }

  fileprivate var literal: String? {
    stream_agents_cmark_node_get_literal(self).map(String.init(cString:))
  }

  fileprivate var url: String? {
    stream_agents_cmark_node_get_url(self).map(String.init(cString:))
  }

  fileprivate var isTaskListItem: Bool {
    self.nodeType == .taskListItem
  }

  fileprivate var listType: cmark_list_type {
    stream_agents_cmark_node_get_list_type(self)
  }

  fileprivate var listStart: Int {
    Int(stream_agents_cmark_node_get_list_start(self))
  }

  fileprivate var isTaskListItemChecked: Bool {
    stream_agents_cmark_gfm_extensions_get_tasklist_item_checked(self)
  }

  fileprivate var isTightList: Bool {
    stream_agents_cmark_node_get_list_tight(self) != 0
  }

  fileprivate var fenceInfo: String? {
    stream_agents_cmark_node_get_fence_info(self).map(String.init(cString:))
  }

  fileprivate var headingLevel: Int {
    Int(stream_agents_cmark_node_get_heading_level(self))
  }

  fileprivate var tableColumns: Int {
    Int(stream_agents_cmark_gfm_extensions_get_table_columns(self))
  }

  fileprivate var tableAlignments: [RawTableColumnAlignment] {
    (0..<self.tableColumns).map { column in
      let ascii = stream_agents_cmark_gfm_extensions_get_table_alignments(self)[column]
      let scalar = UnicodeScalar(ascii)
      let character = Character(scalar)
      return .init(rawValue: character) ?? .none
    }
  }

  fileprivate static func parseMarkdown<ResultType>(
    _ markdown: String,
    body: (UnsafeNode) throws -> ResultType
  ) rethrows -> ResultType? {
    stream_agents_cmark_gfm_core_extensions_ensure_registered()

    // Create a Markdown parser and attach the GitHub syntax extensions

    let parser = stream_agents_cmark_parser_new(CMARK_OPT_DEFAULT)
    defer { stream_agents_cmark_parser_free(parser) }

    let extensionNames: Set<String>

    if #available(iOS 16.0, macOS 13.0, tvOS 16.0, watchOS 9.0, *) {
      extensionNames = ["autolink", "strikethrough", "tasklist", "table"]
    } else {
      extensionNames = ["autolink", "strikethrough", "tasklist"]
    }

    for extensionName in extensionNames {
      guard let syntaxExtension = stream_agents_cmark_find_syntax_extension(extensionName) else {
        continue
      }
      stream_agents_cmark_parser_attach_syntax_extension(parser, syntaxExtension)
    }

    // Parse the Markdown document

    stream_agents_cmark_parser_feed(parser, markdown, markdown.utf8.count)

    guard let document = stream_agents_cmark_parser_finish(parser) else {
      return nil
    }

    defer { stream_agents_cmark_node_free(document) }
    return try body(document)
  }
}

@available(iOS 15.0, macOS 12.0, *)
private enum NodeType: String {
  case document
  case blockquote = "block_quote"
  case list
  case item
  case codeBlock = "code_block"
  case htmlBlock = "html_block"
  case customBlock = "custom_block"
  case paragraph
  case heading
  case thematicBreak = "thematic_break"
  case text
  case softBreak = "softbreak"
  case lineBreak = "linebreak"
  case code
  case html = "html_inline"
  case customInline = "custom_inline"
  case emphasis = "emph"
  case strong
  case link
  case image
  case inlineAttributes = "attribute"
  case none = "NONE"
  case unknown = "<unknown>"

  // Extensions

  case strikethrough
  case table
  case tableHead = "table_header"
  case tableRow = "table_row"
  case tableCell = "table_cell"
  case taskListItem = "tasklist"
}

@available(iOS 15.0, macOS 12.0, *)
private struct UnsafeNodeSequence: Sequence {
  struct Iterator: IteratorProtocol {
    private var node: UnsafeNode?

    init(_ node: UnsafeNode?) {
      self.node = node
    }

    mutating func next() -> UnsafeNode? {
      guard let node else { return nil }
      defer { self.node = stream_agents_cmark_node_next(node) }
      return node
    }
  }

  private let node: UnsafeNode?

  init(_ node: UnsafeNode?) {
    self.node = node
  }

  func makeIterator() -> Iterator {
    .init(self.node)
  }
}

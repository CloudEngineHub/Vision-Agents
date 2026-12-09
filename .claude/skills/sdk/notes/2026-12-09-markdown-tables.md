A table in a reply keeps its natural column widths and scrolls sideways when it is wider than the message, instead of squeezing into the screen and breaking words mid-word ("Eleme / nt"). A long cell still wraps between words, at a maximum column width of 14 em, so it follows Dynamic Type and one long cell does not make the table enormous. While more of the table is to the right, its trailing edge fades into the card. A table that fits is not scrollable and its card hugs it. The table sits on a raised card: the `backgroundCoreElevation1` fill and the `elevation1` shadow, with no outer border and a line between rows in `assistantMessageTableBorder`. The header row stays a plain semibold row.

Swift does this in `TableBlockView` (StreamAgentsUI, the reply's table block style in `StreamingMessageView`), with the column width cap in `TableCell`'s `CellWidthLimit`.

Other SDKs need to update how a reply's markdown table renders the same way: Kotlin, Dart, React and React Native.

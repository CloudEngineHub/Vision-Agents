package extract

import (
	"context"
	"errors"
	"fmt"
	"math"
	"strings"
)

// maxDocumentTables is the most text, in bytes, that all the tables of one Word, OpenDocument or
// RTF document may be written to. A table pads every row to its widest, so one wide row over many
// short ones is far longer than its file, and this limit stops that. An ordinary table is far
// shorter than this.
const maxDocumentTables = maxUnzipped

// writer builds pages of Markdown out of what a word processor's file says, in order:
// headings, paragraphs, list items and tables, and where its pages break.
type writer struct {
	// numbered says the file records where its pages break, so its pages are numbered.
	numbered bool
	// format names the document in the error of a table that is too long.
	format Format

	// ctx is the read's, so a table is written only until its deadline.
	ctx context.Context
	// left is how much more text the document's tables may be written to.
	left int
	// err is why a table could not be written. pages returns it.
	err error

	done   []Page
	blocks []string
	// listing says the last block is a list, so the next item is added to it.
	listing bool
	// tables are the tables being read, innermost last: a table inside a cell is written
	// into that cell as text.
	tables [][][]string
	// pictures are the pictures placed so far, each written as its marker.
	pictures pictures
}

// paragraph writes a paragraph, or adds it to the cell being read.
func (w *writer) paragraph(text string) {
	text = oneLine(text)
	if text == "" {
		return
	}
	if len(w.tables) > 0 {
		w.appendCell(text)
		return
	}
	w.listing = false
	w.blocks = append(w.blocks, text)
}

// line writes a paragraph whose text says whether it is a list item, by the bullet or
// number it opens with, as a format that keeps lists as formatting writes it out as text.
func (w *writer) line(text string) {
	if mark, item, ok := listItem(oneLine(text)); ok {
		w.item(0, mark == "-", item)
		return
	}
	w.paragraph(text)
}

func (w *writer) heading(level int, text string) {
	text = oneLine(text)
	if text == "" {
		return
	}
	if len(w.tables) > 0 {
		w.appendCell(text)
		return
	}
	w.listing = false
	w.blocks = append(w.blocks, strings.Repeat("#", min(max(level, 1), 6))+" "+text)
}

// item writes a list item at a depth from 0, under the item before it when that was one.
func (w *writer) item(depth int, bulleted bool, text string) {
	text = oneLine(text)
	if text == "" {
		return
	}
	if len(w.tables) > 0 {
		w.appendCell(text)
		return
	}
	mark := "1."
	if bulleted {
		mark = "-"
	}
	item := strings.Repeat("  ", min(max(depth, 0), 8)) + mark + " " + text
	if n := len(w.blocks); n > 0 && w.listing {
		w.blocks[n-1] += "\n" + item
		return
	}
	w.blocks = append(w.blocks, item)
	w.listing = true
}

// picture writes a picture's marker in the cell being read, or as a block of its own.
func (w *writer) picture(marker string) {
	if marker == "" {
		return
	}
	if len(w.tables) > 0 {
		w.appendCell(marker)
		return
	}
	w.listing = false
	w.blocks = append(w.blocks, marker)
}

func (w *writer) startTable() { w.tables = append(w.tables, nil) }

func (w *writer) startRow() {
	if n := len(w.tables); n > 0 {
		w.tables[n-1] = append(w.tables[n-1], nil)
	}
}

func (w *writer) startCell() {
	n := len(w.tables)
	if n == 0 {
		return
	}
	rows := w.tables[n-1]
	if len(rows) == 0 {
		rows = append(rows, nil)
		w.tables[n-1] = rows
	}
	rows[len(rows)-1] = append(rows[len(rows)-1], "")
}

func (w *writer) appendCell(text string) {
	rows := w.tables[len(w.tables)-1]
	if len(rows) == 0 {
		rows = append(rows, nil)
		w.tables[len(w.tables)-1] = rows
	}
	row := rows[len(rows)-1]
	if len(row) == 0 {
		rows[len(rows)-1] = append(row, text)
		return
	}
	row[len(row)-1] = strings.TrimSpace(row[len(row)-1] + " " + text)
}

// endTable writes the innermost table: as a table, or as text in the cell of the table
// it is inside.
func (w *writer) endTable() {
	n := len(w.tables)
	if n == 0 {
		return
	}
	rows := trimRows(w.tables[n-1])
	w.tables = w.tables[:n-1]
	if len(rows) == 0 {
		return
	}
	if len(w.tables) > 0 {
		for _, row := range rows {
			w.appendCell(strings.Join(row, " "))
		}
		return
	}
	w.listing = false
	if w.err != nil {
		return
	}
	text, err := tableWithin(w.ctx, rows, w.left)
	if err != nil {
		w.err = err
		return
	}
	w.left -= len(text)
	w.blocks = append(w.blocks, text)
}

// pageBreak ends the page, unless nothing is on it yet: a file can record where a page
// break was laid as well as the break that made it, and the two are one page. A break
// inside a table is left for the table to end, so a table is not cut in two.
func (w *writer) pageBreak() {
	if !w.numbered || len(w.tables) > 0 || len(w.blocks) == 0 {
		return
	}
	w.flushPage()
}

func (w *writer) flushPage() {
	for len(w.tables) > 0 {
		w.endTable()
	}
	w.done = append(w.done, Page{Text: strings.Join(w.blocks, "\n\n")})
	w.blocks = nil
	w.listing = false
}

// newWriter is a writer for a document of this format. Its tables are written within the read's
// deadline, and within maxDocumentTables in all.
func newWriter(ctx context.Context, format Format) writer {
	return writer{format: format, ctx: ctx, left: maxDocumentTables}
}

// pages ends the last page and numbers them, when the file recorded its pages. It fails when a
// table could not be written.
func (w *writer) pages() ([]Page, error) {
	w.flushPage()
	if errors.Is(w.err, errTableTooLong) {
		return nil, fail(TooLarge, w.format, fmt.Errorf("the tables of the document have more than the %d bytes of text allowed", maxDocumentTables))
	}
	if w.err != nil {
		return nil, unreadable(w.ctx, w.format, w.err)
	}
	if w.numbered {
		for i := range w.done {
			w.done[i].Number = i + 1
		}
	}
	return w.done, nil
}

func oneLine(text string) string {
	return strings.Join(strings.Fields(text), " ")
}

// table writes rows as a Markdown table, the first row as its header. Every row is padded
// to the widest, and columns empty in every row are dropped: a spreadsheet's formatting
// often reaches well past its data.
func table(rows [][]string) string {
	// With no deadline and no limit, the table is always written.
	text, _ := tableWithin(context.Background(), rows, math.MaxInt)
	return text
}

// errTableTooLong is a table longer than its limit.
var errTableTooLong = errors.New("the table is longer than allowed")

// tableWithin is table, stopped at the deadline between rows and refused with errTableTooLong
// once it is longer than limit bytes.
func tableWithin(ctx context.Context, rows [][]string, limit int) (string, error) {
	width := 0
	for _, row := range rows {
		width = max(width, len(row))
	}
	used := make([]bool, width)
	for _, row := range rows {
		for i, cell := range row {
			if strings.TrimSpace(cell) != "" {
				used[i] = true
			}
		}
	}
	var kept []int
	for i := range width {
		if used[i] {
			kept = append(kept, i)
		}
	}
	columns := len(kept)
	// Each row takes at least three bytes for every kept column, plus a pipe and a line break. A table
	// padded far past its cells is refused by this count, before any of it is written.
	if len(rows)*(3*columns+2)-1 > limit {
		return "", errTableTooLong
	}

	var b strings.Builder
	write := func(cells []string) {
		b.WriteString("|")
		for _, i := range kept {
			cell := ""
			if i < len(cells) {
				cell = cells[i]
			}
			b.WriteString(" " + tableCell(cell) + " |")
		}
		b.WriteString("\n")
	}
	write(rows[0])
	b.WriteString("|")
	for range kept {
		b.WriteString(" --- |")
	}
	b.WriteString("\n")
	// Every line ends in a line break, and the table is written without its last.
	long := func() bool { return b.Len()-1 > limit }
	for _, row := range rows[1:] {
		if err := ctx.Err(); err != nil {
			return "", err
		}
		if long() {
			return "", errTableTooLong
		}
		write(row)
	}
	if long() {
		return "", errTableTooLong
	}
	return strings.TrimSuffix(b.String(), "\n"), nil
}

// tableCell is a cell's text as one line, since a Markdown table row cannot break, with
// the pipes that would end the cell escaped.
func tableCell(text string) string {
	return strings.ReplaceAll(oneLine(text), "|", `\|`)
}

// trimRows drops the empty rows at the end of a table and the empty cells at the end of
// each row.
func trimRows(rows [][]string) [][]string {
	for i, row := range rows {
		end := len(row)
		for end > 0 && strings.TrimSpace(row[end-1]) == "" {
			end--
		}
		rows[i] = row[:end]
	}
	end := len(rows)
	for end > 0 && len(rows[end-1]) == 0 {
		end--
	}
	return rows[:end]
}

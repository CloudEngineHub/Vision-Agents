package extract

import (
	"archive/zip"
	"bufio"
	"bytes"
	"context"
	"encoding/xml"
	"errors"
	"fmt"
	"io"
	"strconv"
	"strings"
	"unicode/utf8"

	"github.com/xuri/excelize/v2"
	"github.com/xuri/nfp"
	"golang.org/x/net/html/charset"
)

// maxWorkbook is the most a workbook may unpack to in all. A sheet's XML is several
// times the size of the values in it, so this is far more than a sheet anybody reads.
const maxWorkbook = 4 * maxUnzipped

// maxSheetColumns is the widest a row may be, counted to its last value. Excel's sheet is
// 16,384 columns wide, but a table a person reads is far narrower, and a row is held as wide
// as its last value's column: one value in the last column of a few thousand rows is millions
// of cells from a file of a few kilobytes. 1,024 is sixteen times the 64 columns the ODT
// reader (odt.go) keeps of a repeated or spanned cell.
const maxSheetColumns = 1024

// maxWorkbookCells is the most cells one workbook may hold, the empty ones in a row counted and
// a row with no cells counted as one. The iterator returns every row up to a sheet's last, so
// one value in a sheet's last row is a million rows. A cell is a 16-byte string header, so a
// million is 16 MiB before its text, and a table of that many cells is more than a conversation
// or a knowledge passage can take in. It is counted for the whole workbook, not for each sheet:
// excelize keeps every sheet it has read for its pictures (GetPictureCells) until the workbook
// is closed, padded as the iterator pads it.
const maxWorkbookCells = 1_000_000

// maxWorkbookText is the most text one workbook may be read to, counted once as its cells are
// read and once more as its tables are written, since a sheet's cells and its table are held at
// once. A cell's text is its own copy, so one long shared string in many cells is that string
// many times over. Twice maxUnzipped, so a workbook's tables may be about as long as one part of
// an Office file may unpack to.
const maxWorkbookText = 2 * maxUnzipped

// maxFormatCode is the longest number format a workbook may define, in characters: Excel's own
// limit for one ([MS-XLS] 2.4.126 Format: stFormat "MUST be greater than or equal to 1 character
// and less than or equal to 255 characters"). excelize writes a format's quoted text into a cell's
// value one character at a time, each a new copy of the value so far, so a longer one takes time
// that grows with the square of its length for each cell it is on.
const maxFormatCode = 255

// maxXMLDepth is the deepest an element of a workbook, Word or OpenDocument part may be nested. encoding/xml keeps every
// element that is still open, so a part nested deep enough holds far more memory than it is long.
// 256 is libxml2's default limit (xmlParserMaxDepth), set for the same reason.
const maxXMLDepth = 256

// maxWorkbookElements is the most XML elements all the parts of a workbook may hold together.
// excelize decodes each element it knows into a struct that takes many times the bytes of the
// element, so the number of elements bounds the memory and the size of the part does not.
// An ordinary cell is at most five elements: its row (when it is the row's only cell), the cell, its
// value, its shared string and that string's text. We allow six for each of the maxWorkbookCells
// cells a workbook may hold, which leaves room for formulas, styles and the other parts.
const maxWorkbookElements = 6 * maxWorkbookCells

// maxPartElements is the most XML elements one part may hold outside its cells. It leaves out
// sheetData (a sheet's cells), sst (the shared strings) and pivotCacheRecords (a pivot table's copy
// of its source cells, which excelize never decodes), since maxWorkbookElements bounds those.
// excelize decodes the styles, the workbook, and a sheet's merged cells and formats into structs far
// larger than a cell's, when it opens the workbook or reads a sheet. A spreadsheet program writes far
// fewer elements than this limit there, except in the calculation chain, which has one element for
// each cell with a formula and so can reach maxWorkbookCells.
const maxPartElements = maxWorkbookCells

// maxStringRuns is the most runs one shared or inline string may hold, and also the most phonetic
// runs it may hold. excelize keeps every run of a string, even a run with no text. A cell shows at
// most 32,767 characters (Excel's specifications and limits) and an empty run adds none, so a string
// written by Excel has no more runs than that. Its phonetic runs spell out how to read that text, so
// there are at most as many of them, and they are counted apart from the runs.
const maxStringRuns = 32767

// budget is what is left of a workbook's limits as its sheets are read.
type budget struct {
	cells int
	text  int
}

// readXLSX reads a workbook as a table per sheet, each under its sheet's name, with its
// values as the sheet shows them: a price formatted as money reads as money. A hidden
// sheet is left out, since nobody reading the workbook sees it. A sheet's pictures follow
// its table. Its charts are Excel's own drawings, which nothing here draws.
func readXLSX(ctx context.Context, data []byte) (Document, error) {
	// The workbook is counted before excelize opens it, since excelize decodes the workbook, styles,
	// theme, calculation chain and relationships parts as it opens a file (excelize.go, openReaderAt).
	// The count reads XML the way excelize does (excelize.go, newFile).
	count := cellCount{ctx: ctx}
	if err := count.workbook(data); err != nil {
		var over overLimit
		switch {
		case ctx.Err() != nil:
			return Document{}, unreadable(ctx, XLSX, err)
		case errors.As(err, &over):
			return Document{}, fail(TooLarge, XLSX, err)
		}
		return Document{}, fail(Corrupt, XLSX, fmt.Errorf("the router cannot read the workbook: %w", err))
	}
	if count.longest > maxFormatCode {
		return Document{}, fail(TooLarge, XLSX, fmt.Errorf("the workbook has a number format of %d characters, more than the %d allowed", count.longest, maxFormatCode))
	}
	if count.overBudget() {
		return Document{}, fail(TooLarge, XLSX, fmt.Errorf("the text of the workbook's cells, its shared strings and the rest as its number formats write them, is more than the %d bytes of text allowed", maxWorkbookText))
	}

	book, err := excelize.OpenReader(bytes.NewReader(data), excelize.Options{UnzipSizeLimit: maxWorkbook})
	if err != nil {
		if strings.Contains(err.Error(), "unzip size") {
			return Document{}, fail(TooLarge, XLSX, fmt.Errorf("the workbook unpacks to more than the %d bytes allowed", maxWorkbook))
		}
		return Document{}, fail(Corrupt, XLSX, fmt.Errorf("the router cannot open the workbook: %w", err))
	}
	defer book.Close()

	var sections []string
	var kept pictures
	left := budget{cells: maxWorkbookCells, text: maxWorkbookText}
	for _, sheet := range book.GetSheetList() {
		if ctx.Err() != nil {
			return Document{}, unreadable(ctx, XLSX, ctx.Err())
		}
		if visible, err := book.GetSheetVisible(sheet); err == nil && !visible {
			continue
		}
		rows, err := sheetRows(ctx, book, sheet, &left)
		if err != nil {
			return Document{}, err
		}
		start := 0
		for start < len(rows) && strings.TrimSpace(strings.Join(rows[start], "")) == "" {
			start++
		}
		rows = trimRows(rows[start:])
		var blocks []string
		if len(rows) > 0 {
			text, err := tableWithin(ctx, rows, left.text)
			if errors.Is(err, errTableTooLong) {
				return Document{}, fail(TooLarge, XLSX, fmt.Errorf("sheet %q takes the workbook past the %d bytes of text allowed", sheet, maxWorkbookText))
			}
			if err != nil {
				return Document{}, unreadable(ctx, XLSX, err)
			}
			left.text -= len(text)
			blocks = append(blocks, text)
		}
		markers, err := sheetPictures(book, sheet, &kept)
		if err != nil {
			return Document{}, err
		}
		blocks = append(blocks, markers...)
		if len(blocks) == 0 {
			continue
		}
		sections = append(sections, "## "+oneLine(sheet)+"\n\n"+strings.Join(blocks, "\n\n"))
	}
	return Document{Pages: []Page{{Text: strings.Join(sections, "\n\n")}}, Pictures: kept.kept}, nil
}

// sheetRows reads a sheet row by row, as excelize's GetRows does, but refuses it as too large
// when a row is wider than maxSheetColumns or the workbook's cells or text so far are more
// than left, and stops at the deadline between rows. The iterator pads a row with empty
// strings up to its last value (excelize rows.go, appendSpace), so a row is at most 16,384
// cells before it is checked, and is dropped when it is refused.
func sheetRows(ctx context.Context, book *excelize.File, sheet string, left *budget) ([][]string, error) {
	iterator, err := book.Rows(sheet)
	if err != nil {
		return nil, fail(Corrupt, XLSX, fmt.Errorf("the router cannot read the sheet %q: %w", sheet, err))
	}
	var rows [][]string
	for iterator.Next() {
		if ctx.Err() != nil {
			iterator.Close()
			return nil, unreadable(ctx, XLSX, ctx.Err())
		}
		row, err := iterator.Columns()
		if err != nil {
			// As in GetRows, a row that cannot be read ends the sheet there.
			break
		}
		if len(row) > maxSheetColumns {
			iterator.Close()
			return nil, fail(TooLarge, XLSX, fmt.Errorf("sheet %q has a row of %d columns, more than the %d allowed", sheet, len(row), maxSheetColumns))
		}
		// A row with no cells, one between two rows of values, is still a line of the table.
		if left.cells -= max(len(row), 1); left.cells < 0 {
			iterator.Close()
			return nil, fail(TooLarge, XLSX, fmt.Errorf("sheet %q takes the workbook past the %d cells allowed", sheet, maxWorkbookCells))
		}
		for _, cell := range row {
			left.text -= len(cell)
		}
		if left.text < 0 {
			iterator.Close()
			return nil, fail(TooLarge, XLSX, fmt.Errorf("sheet %q takes the workbook past the %d bytes of text allowed", sheet, maxWorkbookText))
		}
		rows = append(rows, row)
	}
	if err := iterator.Close(); err != nil {
		return nil, fail(Corrupt, XLSX, fmt.Errorf("the router cannot read the sheet %q: %w", sheet, err))
	}
	return rows, nil
}

// sheetPictures keeps the pictures of a sheet, by the cells they are placed at, and
// returns their markers.
func sheetPictures(book *excelize.File, sheet string, kept *pictures) ([]string, error) {
	cells, err := book.GetPictureCells(sheet)
	if err != nil {
		return nil, fail(Corrupt, XLSX, fmt.Errorf("the router cannot read the pictures of the sheet %q: %w", sheet, err))
	}
	var markers []string
	for _, cell := range cells {
		placed, err := book.GetPictures(sheet, cell)
		if err != nil {
			return nil, fail(Corrupt, XLSX, fmt.Errorf("the router cannot read the pictures of the sheet %q: %w", sheet, err))
		}
		for _, picture := range placed {
			if marker := kept.keep(picture.File); marker != "" {
				markers = append(markers, marker)
			}
		}
	}
	return markers, nil
}

// cellCount counts the text of the shared strings a workbook's cells name, before excelize reads
// any cell. excelize builds a row's cells at once (rows.go, Columns), each its own copy of its
// text, so one long shared string in every cell of a row is that string many times over before
// the row can be counted. The workbook is refused when the shared strings its cells name are more
// than the text budget, so no row is built past it. Every part is read as a sheet, since a sheet
// may be any part the workbook names, so a hidden sheet's cells count as well. A number format
// writes a cell's text once for each text placeholder in it (numfmt.go, textHandler), so a cell's
// text is counted that many times over, for the format of the most placeholders the workbook
// defines.
type cellCount struct {
	ctx     context.Context
	archive *zip.Reader
	// shared is the length of each shared string, read at the first cell that names one.
	shared []int32
	read   bool
	// text is the length of the shared strings the cells name.
	text int
	// stored is the length of the cells' own text, which a number format may write more than once.
	stored int
	// longest is the length of the longest number format, in characters.
	longest int
	// repeat is the most times a number format writes a cell's text.
	repeat int
	// tokens is how many XML tokens have been read, of every part.
	tokens int
	// styles is whether the part being read is the one of the number formats.
	styles bool
	// counts is the workbook's running total of elements, rows and cells. Each part adds to it once.
	counts tally
}

// tally holds the totals that are limited across all the parts of a workbook: elements, rows and cells.
type tally struct {
	elements int
	// rows is the number of row elements and cells is the number of c elements that are a row's
	// children. excelize decodes a whole sheet when it reads its pictures (GetPictureCells), into one
	// struct for each row and cell, even one that repeats a position, while the iterator keeps one cell
	// for each position. A sheet that is read holds at most maxWorkbookCells of either (sheetRows), so
	// the whole workbook may not hold more, hidden sheets included.
	rows, cells int
}

// tokensPerDeadlineCheck is how many XML tokens are read between two checks of the deadline, so a
// part of elements that are no row, cell or string is not read to its end past it. A token is at
// least a few bytes and costs more to read than a check, so this is a few tens of kilobytes of a
// part between checks, at a cost too small to measure.
const tokensPerDeadlineCheck = 4096

// tick counts one token read, and is the deadline's error at every tokensPerDeadlineCheck tokens.
func (c *cellCount) tick() error {
	if c.tokens++; c.tokens%tokensPerDeadlineCheck != 0 {
		return nil
	}
	return c.ctx.Err()
}

// overBudget is whether the workbook's cells are more text, as excelize reads them, than the text
// budget. A cell's own text is in the file as often as the cell is, so it is counted only when a
// number format writes it more than once.
func (c *cellCount) overBudget() bool {
	if c.repeat <= 1 {
		return c.text > maxWorkbookText
	}
	return c.text+c.stored > maxWorkbookText/c.repeat
}

// workbook counts the cells of every part of a workbook.
func (c *cellCount) workbook(data []byte) error {
	archive, err := zip.NewReader(bytes.NewReader(data), int64(len(data)))
	if err != nil {
		return err
	}
	c.archive = archive
	// excelize refuses a workbook that unpacks to more than maxWorkbook (lib.go, checkFileSize), and
	// archive/zip reads no part past the size the archive declares for it, so the count never reads more.
	size := uint64(0)
	for _, file := range archive.File {
		if file.UncompressedSize64 > maxWorkbook-size {
			return overLimit{fmt.Errorf("the workbook unpacks to more than the %d bytes allowed", maxWorkbook)}
		}
		size += file.UncompressedSize64
	}
	for _, file := range archive.File {
		// excelize reads the number formats from this part only (styles.go, stylesReader).
		c.styles = strings.ReplaceAll(file.Name, `\`, "/") == "xl/styles.xml"
		if err := c.part(file, &c.counts, c.cells); err != nil {
			return err
		}
	}
	return nil
}

// numFmt reads a number format of the styles part, as excelize reads one (xlsxNumFmt): its code,
// and the code that takes its place when there is one.
func (c *cellCount) numFmt(start xml.StartElement) {
	for _, attr := range start.Attr {
		if attr.Name.Local == "formatCode" || attr.Name.Local == "formatCode16" {
			c.format(attr.Value)
		}
	}
}

// format notes the length of a number format and how many times it writes a cell's text: once for
// each text or zero placeholder of a text section, parsed as excelize parses it (numfmt.go, format).
func (c *cellCount) format(code string) {
	length := utf8.RuneCountInString(code)
	c.longest = max(c.longest, length)
	if length > maxFormatCode {
		return
	}
	parser := nfp.NumberFormatParser()
	for _, section := range parser.Parse(code) {
		if section.Type != nfp.TokenSectionText {
			continue
		}
		placeholders := 0
		for _, item := range section.Items {
			if item.TType == nfp.TokenTypeTextPlaceHolder || item.TType == nfp.TokenTypeZeroPlaceHolder {
				placeholders++
			}
		}
		c.repeat = max(c.repeat, placeholders)
	}
}

// part reads one part of the workbook, passes each element to read and adds what the part holds to
// counts. It stops at the first error, or at content that is not XML, as excelize does. If the part
// passes a limit of limitedTokens, it returns that limit's error.
func (c *cellCount) part(file *zip.File, counts *tally, read func(*xml.Decoder) error) error {
	r, err := file.Open()
	if err != nil {
		return err
	}
	defer r.Close()
	tokens := &limitedTokens{guard: newTagGuard(r, workbookKind), counts: counts, tick: c.tick, nesting: nesting{kind: workbookKind}}
	tokens.raw = xml.NewDecoder(tokens.guard)
	tokens.raw.CharsetReader = func(label string, input io.Reader) (io.Reader, error) {
		// The decoder reads the decoded text from here on, so a new guard reads that text: a byte in
		// another encoding can look like a quote or a bracket when it is not one in the text.
		tokens.guard.off = true
		decoded, err := charset.NewReaderLabel(label, input)
		if err != nil {
			return nil, err
		}
		tokens.guard = newTagGuard(decoded, workbookKind)
		return tokens.guard, nil
	}
	if err := read(xml.NewTokenDecoder(tokens)); err != nil {
		return err
	}
	return tokens.err
}

// overLimit is the error for a document that went past a limit, which callers report as too large.
// A workbook can pass any limit (size, elements, cells, nesting, runs, tag length, attributes). A
// Word or OpenDocument file can pass only the nesting, tag length and attributes limits.
type overLimit struct{ error }

// limitedTokens hands a part's tokens to the decoder and stops after the first element that passes
// a limit. The limits are nesting deeper than maxXMLDepth, more than maxWorkbookElements or
// maxPartElements elements, more than maxWorkbookCells rows or cells, more than maxStringRuns runs in
// one string, and the deadline. Every token the decoder reads goes through it, including the tokens
// inside an element the decoder decodes or skips whole. It reads raw tokens, so only the decoder
// keeps the open elements, and at most maxXMLDepth of them. Once a limit or the deadline is passed it
// returns only that error, because a decoder that went on after an error would read the rest of the part.
type limitedTokens struct {
	raw *xml.Decoder
	// guard checks the tags of the part before the decoder reads them.
	guard *tagGuard
	// tick is called for every token read, including the tokens inside an element the decoder decodes
	// or skips whole. It returns the deadline's error once the deadline has passed, checked every
	// tokensPerDeadlineCheck tokens.
	tick func() error
	// counts is the count this part adds to.
	counts *tally
	nesting
	// rows is, for each open element, whether it is a row.
	rows []bool
	// inCells is the depth of the outermost element holding cells being read (a sheet's cells, the
	// shared strings or a pivot table's cells), or 0 when none is. others counts the elements under the
	// root that are outside of those.
	inCells int
	others  int
	// inString is the depth of the outermost string (si or is) being read, or 0 when none is. runs and
	// phonetic count the runs and the phonetic runs among that string's children.
	inString int
	runs     int
	phonetic int
	err      error
}

func (l *limitedTokens) Token() (xml.Token, error) {
	if l.err != nil {
		return nil, l.err
	}
	if l.err = l.tick(); l.err != nil {
		return nil, l.err
	}
	token, err := l.raw.RawToken()
	if l.guard.err != nil {
		// Keep this error: the decoder may report it as the syntax error of a character it cut, and a
		// reader that went on after an error would take that for the end of the part.
		l.err = l.guard.err
		return nil, l.err
	}
	switch element := token.(type) {
	case xml.StartElement:
		l.err = l.enter()
		l.counts.elements++
		name := element.Name.Local
		if name == "c" && len(l.rows) > 0 && l.rows[len(l.rows)-1] {
			l.counts.cells++
		}
		if name == "row" {
			l.counts.rows++
		}
		l.rows = append(l.rows, name == "row")
		if l.inCells == 0 && (name == "sheetData" || name == "sst" || name == "pivotCacheRecords") {
			l.inCells = l.depth
		}
		if l.inCells == 0 && l.depth > 1 {
			l.others++
		}
		switch {
		case l.inString == 0 && (name == "si" || name == "is"):
			l.inString, l.runs, l.phonetic = l.depth, 0, 0
		case l.inString != 0 && l.depth == l.inString+1 && name == "r":
			l.runs++
		case l.inString != 0 && l.depth == l.inString+1 && name == "rPh":
			l.phonetic++
		}
		if l.err == nil {
			l.err = l.limit()
		}
	case xml.EndElement:
		if l.depth == l.inString {
			l.inString = 0
		}
		if l.depth == l.inCells {
			l.inCells = 0
		}
		l.rows = l.rows[:max(len(l.rows)-1, 0)]
		l.leave()
	}
	return token, err
}

// limit is the error of the first limit the part is past, or nil.
func (l *limitedTokens) limit() error {
	switch {
	case l.counts.elements > maxWorkbookElements:
		return overLimit{fmt.Errorf("the workbook has more than the %d XML elements allowed", maxWorkbookElements)}
	case l.counts.rows > maxWorkbookCells || l.counts.cells > maxWorkbookCells:
		return overLimit{fmt.Errorf("the sheets of the workbook, hidden sheets included, have more than the %d rows or cells allowed", maxWorkbookCells)}
	case l.others > maxPartElements:
		return overLimit{fmt.Errorf("a part of the workbook has more than the %d XML elements allowed outside its cells and strings", maxPartElements)}
	case l.runs > maxStringRuns || l.phonetic > maxStringRuns:
		return overLimit{fmt.Errorf("the workbook has a string of more than %d runs: clear the formatting of its text", maxStringRuns)}
	}
	return nil
}

// cells counts the cells of a part, and notes the number formats of the styles part, checking the
// deadline at each row, as the rows are read, and every tokensPerDeadlineCheck tokens.
func (c *cellCount) cells(decoder *xml.Decoder) error {
	for {
		token, err := decoder.Token()
		if err != nil {
			return nil
		}
		start, ok := token.(xml.StartElement)
		switch {
		case !ok:
		case start.Name.Local == "row":
			if err := c.ctx.Err(); err != nil {
				return err
			}
		case start.Name.Local == "c":
			shared, stored, err := c.cell(decoder, start)
			if err != nil {
				return err
			}
			c.text += shared
			c.stored += stored
		case c.styles && start.Name.Local == "numFmt":
			c.numFmt(start)
		}
	}
}

// cell is the length of the shared string a cell names and of the cell's own text, read as excelize
// reads a cell (rows.go, cellXMLHandler; cell.go, getValueFrom): an inline string's text, or the
// cell's value. Every kind of cell but a formula's string goes through its number format.
func (c *cellCount) cell(decoder *xml.Decoder, start xml.StartElement) (int, int, error) {
	kind := ""
	for _, attr := range start.Attr {
		if attr.Name.Local == "t" {
			kind = attr.Value
		}
	}
	var value string
	inline, hasInline := 0, false
	for done := false; !done; {
		token, err := decoder.Token()
		if err != nil {
			break
		}
		switch element := token.(type) {
		case xml.StartElement:
			switch element.Name.Local {
			case "v":
				err = decoder.DecodeElement(&value, &element)
			case "is":
				// Read whole, so a value inside it is not the cell's.
				var text sharedString
				err = decoder.DecodeElement(&text, &element)
				inline, hasInline = inline+text.length(), true
			case "f":
				// Read whole, so a value inside it is not the cell's.
				err = decoder.Skip()
			}
		case xml.EndElement:
			done = element == start.End()
		}
		if err != nil {
			break
		}
	}
	switch {
	case kind == "str":
		return 0, 0, nil
	case kind == "inlineStr" && hasInline:
		return 0, inline, nil
	case kind != "s" || value == "":
		return 0, len(value), nil
	}
	if err := c.readShared(); err != nil {
		return 0, 0, err
	}
	// As in excelize, an index that is not a number is the first string.
	index, _ := strconv.Atoi(strings.TrimSpace(value))
	if index < 0 || index >= len(c.shared) {
		return 0, 0, nil
	}
	return int(c.shared[index]), 0, nil
}

// readShared reads the length of every shared string, once. excelize reads the strings that are
// the root's children when the part is small enough to hold (rows.go, sharedStringsReader), and
// every one in the part when it is not (rows.go, getFromStringItem): both are read, and a string
// is counted as the longer of the two at its index, so a cell is never counted shorter than it
// is read.
func (c *cellCount) readShared() error {
	if c.read {
		return nil
	}
	c.read = true
	for _, file := range c.archive.File {
		if !strings.EqualFold(strings.ReplaceAll(file.Name, `\`, "/"), "xl/sharedStrings.xml") {
			continue
		}
		for _, everyOne := range []bool{false, true} {
			// The loop over every part already adds this part's elements to the workbook's total, so these two
			// reads only compare the part's own count with the limit.
			var counts tally
			if err := c.part(file, &counts, func(decoder *xml.Decoder) error { return c.sharedStrings(decoder, everyOne) }); err != nil {
				return err
			}
		}
	}
	return nil
}

// sharedStrings reads the length of the shared strings of a part: of every one in it, or of the
// root's children only.
func (c *cellCount) sharedStrings(decoder *xml.Decoder, everyOne bool) error {
	depth, index := 0, 0
	for {
		token, err := decoder.Token()
		if err != nil {
			return nil
		}
		switch element := token.(type) {
		case xml.StartElement:
			if element.Name.Local != "si" || !everyOne && depth != 1 {
				depth++
				continue
			}
			if err := c.ctx.Err(); err != nil {
				return err
			}
			var text sharedString
			err := decoder.DecodeElement(&text, &element)
			if index == len(c.shared) {
				c.shared = append(c.shared, 0)
			}
			// A string is at most the part it is in, a few hundred megabytes.
			c.shared[index] = max(c.shared[index], int32(text.length()))
			index++
			if err != nil {
				return nil
			}
		case xml.EndElement:
			depth--
		}
	}
}

// sharedString is a shared string as excelize reads it (xlsxSI): its text, and the text of its
// runs.
// excelize then only shortens it, when it unescapes characters (lib.go, bstrUnmarshal).
type sharedString struct {
	T *sharedText `xml:"t"`
	R []struct {
		T *sharedText `xml:"t"`
	} `xml:"r"`
}

// sharedText is the text of a string or of one of its runs (xlsxT).
type sharedText struct {
	Val string `xml:",chardata"`
}

func (s *sharedString) length() int {
	n := 0
	if s.T != nil {
		n += len(s.T.Val)
	}
	for _, run := range s.R {
		if run.T != nil {
			n += len(run.T.Val)
		}
	}
	return n
}

// maxTagBytes is the longest a single tag of a workbook, Word or OpenDocument part may be, in bytes.
// encoding/xml reads a whole tag, its name and every attribute, into memory before anything can
// check it, so one huge tag costs far more memory than its size. excelize reads a workbook's tags a
// second time, so the tag is decoded twice. The longest tags real programs write, such as a data
// connection's settings, are a few kilobytes.
const maxTagBytes = 1 << 20

// maxAttributes is the most attributes one element of a workbook, Word or OpenDocument part may have,
// namespace declarations included. encoding/xml allocates a value for every attribute and keeps each
// declared namespace while the element is open, so memory grows with maxXMLDepth times maxAttributes.
// The elements Excel, Word and LibreOffice write have a few dozen attributes at most.
const maxAttributes = 256

// tagGuard passes a part's bytes to the decoder and returns an overLimit error at the first tag
// that is longer than maxTagBytes or has more than maxAttributes attributes, before the decoder
// reads that tag whole. It counts an attribute at each = of an element's tag outside quoted values.
// It ends each tag where encoding/xml's Decoder.rawToken ends it: a comment at -->, a processing
// instruction at ?>, a CDATA section at ]]>, and a declaration (<!DOCTYPE) at the first > outside
// its quotes, its comments and the <> pairs it nests. So a > or a quote inside one of them never
// ends a tag or opens a value. The decoder reads the guard one byte at a time, so the guard never
// sees a byte the decoder does not read. A part that is not XML fails long before its bytes could
// look like a tag.
type tagGuard struct {
	r    *bufio.Reader
	kind fileKind
	// off is set when the decoder switches to another guard that reads the decoded text.
	off bool
	// state is the part of the XML that the last byte read belongs to.
	state guardState
	// quote is the quote character of the value being read, or 0 when outside a value.
	quote byte
	// last holds the two bytes read before the current one in a comment, an instruction or a CDATA
	// section. Each of those ends at a >, so last needs no reset when the next one begins.
	last [2]byte
	// matched counts the bytes read so far of CDATA[ after a <![, or of !-- after a < inside a
	// declaration.
	matched int
	// depth counts the < inside a declaration that no > has closed yet. A < that starts a comment
	// inside a declaration is not counted.
	depth int
	// bytes and attributes are how many the tag being read holds so far.
	bytes, attributes int
	err               error
}

// guardState is the part of the XML a byte belongs to, as Decoder.rawToken reads it.
type guardState uint8

const (
	inText            guardState = iota
	inOpened                     // <
	inElement                    // <x or </x
	inInstruction                // <?
	inBang                       // <!
	inCommentOpened              // <!-
	inComment                    // <!--
	inCDATAOpened                // <![
	inCDATA                      // <![CDATA[
	inDeclaration                // <!x
	inDeclarationLt              // < inside a declaration
	inDeclaredComment            // <!-- inside a declaration
)

func newTagGuard(r io.Reader, kind fileKind) *tagGuard {
	return &tagGuard{r: bufio.NewReader(r), kind: kind}
}

// Read lets a charset reader read the part directly once the guard is off.
func (g *tagGuard) Read(p []byte) (int, error) {
	if g.off {
		return g.r.Read(p)
	}
	for i := range p {
		b, err := g.ReadByte()
		if err != nil {
			return i, err
		}
		p[i] = b
	}
	return len(p), nil
}

func (g *tagGuard) ReadByte() (byte, error) {
	if g.err != nil {
		return 0, g.err
	}
	b, err := g.r.ReadByte()
	if err != nil || g.off {
		return b, err
	}
	if g.state == inText {
		if b == '<' {
			g.state, g.quote, g.bytes, g.attributes = inOpened, 0, 0, 0
		}
		return b, nil
	}
	g.bytes++
	g.lex(b)
	switch {
	case g.bytes > maxTagBytes:
		g.err = overLimit{fmt.Errorf("the %s has an XML tag of more than %d bytes, longer than %s writes one", g.kind.noun, maxTagBytes, g.kind.writer)}
	case g.attributes > maxAttributes:
		g.err = overLimit{fmt.Errorf("the %s has an XML element of more than %d attributes, more than %s writes", g.kind.noun, maxAttributes, g.kind.writer)}
	}
	if g.err != nil {
		return 0, g.err
	}
	return b, nil
}

// lex moves the guard past b, a byte of a tag, as Decoder.rawToken reads it.
func (g *tagGuard) lex(b byte) {
	switch g.state {
	case inOpened:
		switch b {
		case '?':
			g.state = inInstruction
		case '!':
			g.state = inBang
		default:
			g.state = inElement
		}
	case inElement:
		switch {
		case g.quote != 0:
			if b == g.quote {
				g.quote = 0
			}
		case b == '>':
			g.state = inText
		case b == '"' || b == '\'':
			g.quote = b
		case b == '=':
			g.attributes++
		}
	case inInstruction:
		if g.last[1] == '?' && b == '>' {
			g.state = inText
		}
		g.last = [2]byte{g.last[1], b}
	case inBang:
		switch b {
		case '-':
			g.state = inCommentOpened
		case '[':
			g.state, g.matched = inCDATAOpened, 0
		default:
			// The decoder keeps the byte after <! as the declaration's first and reads it as nothing
			// else: not as a quote, a < or its end.
			g.state = inDeclaration
		}
	case inCommentOpened:
		// Anything but a second - is the decoder's syntax error.
		g.state = inComment
	case inComment:
		// A -- not followed by > is the decoder's syntax error.
		if g.last == [2]byte{'-', '-'} {
			g.state = inText
		}
		g.last = [2]byte{g.last[1], b}
	case inCDATAOpened:
		// A byte that is not the next of CDATA[ is the decoder's syntax error.
		if g.matched++; g.matched == len("CDATA[") {
			g.state = inCDATA
		}
	case inCDATA:
		if g.last == [2]byte{']', ']'} && b == '>' {
			g.state = inText
		}
		g.last = [2]byte{g.last[1], b}
	case inDeclaration:
		if g.quote == 0 && b == '>' && g.depth == 0 {
			g.state = inText
			return
		}
		g.declare(b)
	case inDeclarationLt:
		if b == "!--"[g.matched] {
			if g.matched++; g.matched == len("!--") {
				g.state = inDeclaredComment
			}
			return
		}
		g.state = inDeclaration
		g.depth++
		g.declare(b)
	case inDeclaredComment:
		if g.last == [2]byte{'-', '-'} && b == '>' {
			g.state = inDeclaration
		}
		g.last = [2]byte{g.last[1], b}
	}
}

// declare moves the guard past b, a byte of a declaration that does not end it.
func (g *tagGuard) declare(b byte) {
	switch {
	case b == g.quote:
		g.quote = 0
	case g.quote != 0:
	case b == '"' || b == '\'':
		g.quote = b
	case b == '>':
		g.depth--
	case b == '<':
		g.state, g.matched = inDeclarationLt, 0
	}
}

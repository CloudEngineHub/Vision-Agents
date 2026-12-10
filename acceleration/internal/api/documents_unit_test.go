package api

import (
	"archive/zip"
	"bytes"
	"context"
	"os"
	"strings"
	"testing"

	"github.com/stretchr/testify/suite"

	"github.com/GetStream/Vision-Agents/acceleration/internal/knowledge/extract"
)

// DocumentFailureSuite covers how a refused file is answered to the person who sent it.
type DocumentFailureSuite struct {
	suite.Suite
}

func TestDocumentFailureSuite(t *testing.T) {
	suite.Run(t, new(DocumentFailureSuite))
}

// Defect: every too-large refusal said the file had too many pages, so a Word file refused for its
// nesting told the sender to cut pages that were not the problem.
func (s *DocumentFailureSuite) TestAFileRefusedForItsNestingIsNotToldItHasTooManyPages() {
	var archive bytes.Buffer
	writer := zip.NewWriter(&archive)
	part, err := writer.Create("word/document.xml")
	s.Require().NoError(err)
	_, err = part.Write([]byte(`<w:document xmlns:w="http://schemas.openxmlformats.org/wordprocessingml/2006/main"><w:body>` +
		strings.Repeat("<x>", 1<<12) + strings.Repeat("</x>", 1<<12) + `</w:body></w:document>`))
	s.Require().NoError(err)
	s.Require().NoError(writer.Close())
	_, err = NewDocumentReader(extract.Options{}).Extract(context.Background(), "a.docx", archive.Bytes())
	s.Require().Error(err)

	failure := documentFailure(context.Background(), err)

	var refused APIError
	s.Require().ErrorAs(failure, &refused)
	s.Equal(codeDocumentTooLarge, refused.Code)
	s.Contains(refused.Message, "nested")
	s.NotContains(refused.Message, "pages")
}

// A Word file refused for a table padded past the budget of its tables is told so, not that it has
// too many pages.
func (s *DocumentFailureSuite) TestAWordFileWithATablePaddedPastItsBudgetIsTooLarge() {
	var archive bytes.Buffer
	writer := zip.NewWriter(&archive)
	part, err := writer.Create("word/document.xml")
	s.Require().NoError(err)
	cell := `<w:tc><w:p><w:r><w:t>h</w:t></w:r></w:p></w:tc>`
	_, err = part.Write([]byte(`<w:document xmlns:w="http://schemas.openxmlformats.org/wordprocessingml/2006/main"><w:body><w:tbl>` +
		`<w:tr>` + strings.Repeat(cell, 4096) + `</w:tr>` + strings.Repeat(`<w:tr></w:tr>`, 8000) + `<w:tr>` + cell + `</w:tr>` +
		`</w:tbl></w:body></w:document>`))
	s.Require().NoError(err)
	s.Require().NoError(writer.Close())
	_, err = NewDocumentReader(extract.Options{}).Extract(context.Background(), "a.docx", archive.Bytes())
	s.Require().Error(err)

	failure := documentFailure(context.Background(), err)

	var refused APIError
	s.Require().ErrorAs(failure, &refused)
	s.Equal(codeDocumentTooLarge, refused.Code)
	s.Contains(refused.Message, "the tables of the document have more than")
	s.NotContains(refused.Message, "pages")
}

// A damaged file gets a fixed message. The error of the reader contains the names of our packages.
// For a PDF, the error also contains the text from PDFium.
func (s *DocumentFailureSuite) TestADamagedFileGetsAFixedMessage() {
	pdf, err := os.ReadFile("../knowledge/extract/testdata/corrupt.pdf")
	s.Require().NoError(err)
	_, pdfErr := extract.New(extract.Options{}).Extract(s.T().Context(), "corrupt.pdf", pdf)
	_, zipErr := extract.Detect([]byte("PK\x03\x04 this is no archive"))

	for _, damaged := range []error{pdfErr, zipErr} {
		s.Require().Error(damaged)
		var refused APIError
		s.Require().ErrorAs(documentFailure(s.T().Context(), damaged), &refused)
		s.Equal(codeDocumentUnreadable, refused.Code)
		s.Equal("the file is damaged: export it again and send the new copy", refused.Message)
	}
}

func (s *DocumentFailureSuite) TestAFileOverThePageLimitIsToldHowManyPagesAreRead() {
	data, err := os.ReadFile("../knowledge/extract/testdata/manual.pdf")
	s.Require().NoError(err)
	_, err = extract.New(extract.Options{MaxPages: 1}).Extract(context.Background(), "manual.pdf", data)
	s.Require().Error(err)

	failure := documentFailure(context.Background(), err)

	var refused APIError
	s.Require().ErrorAs(failure, &refused)
	s.Equal(codeDocumentTooLarge, refused.Code)
	s.Contains(refused.Message, "the file must have 100 pages or fewer")
}

// Defect: a Word file with more pages than the limit was refused by the generic too-large wording,
// so the sender was not told how many pages are read.
func (s *DocumentFailureSuite) TestAWordFileOverThePageLimitIsToldHowManyPagesAreRead() {
	var archive bytes.Buffer
	writer := zip.NewWriter(&archive)
	part, err := writer.Create("word/document.xml")
	s.Require().NoError(err)
	_, err = part.Write([]byte(`<w:document xmlns:w="http://schemas.openxmlformats.org/wordprocessingml/2006/main"><w:body>` +
		`<w:p><w:r><w:t>one</w:t></w:r></w:p>` +
		`<w:p><w:r><w:lastRenderedPageBreak/><w:t>two</w:t></w:r></w:p>` +
		`<w:p><w:r><w:lastRenderedPageBreak/><w:t>three</w:t></w:r></w:p>` +
		`</w:body></w:document>`))
	s.Require().NoError(err)
	s.Require().NoError(writer.Close())
	_, err = extract.New(extract.Options{MaxPages: 1}).Extract(context.Background(), "a.docx", archive.Bytes())
	s.Require().Error(err)

	failure := documentFailure(context.Background(), err)

	var refused APIError
	s.Require().ErrorAs(failure, &refused)
	s.Equal(codeDocumentTooLarge, refused.Code)
	s.Contains(refused.Message, "the file must have 100 pages or fewer")
}

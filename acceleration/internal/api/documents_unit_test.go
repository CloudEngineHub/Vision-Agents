package api

import (
	"archive/zip"
	"bytes"
	"context"
	"image"
	"image/png"
	"log/slog"
	"os"
	"strings"
	"testing"

	"github.com/stretchr/testify/suite"

	"github.com/GetStream/Vision-Agents/acceleration/internal/knowledge/extract"
	"github.com/GetStream/Vision-Agents/acceleration/internal/knowledge/files"
	"github.com/GetStream/Vision-Agents/acceleration/internal/ocr"
	"github.com/GetStream/Vision-Agents/acceleration/internal/ocrrouter"
	"github.com/GetStream/Vision-Agents/acceleration/internal/pricing"
	"github.com/GetStream/Vision-Agents/acceleration/internal/routing"
	"github.com/GetStream/Vision-Agents/acceleration/internal/session"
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

type documentOCRStub struct {
	provider string
	model    string
	region   string
	called   *[]string
}

func (d *documentOCRStub) Provider() string            { return d.provider }
func (d *documentOCRStub) Model() string               { return d.model }
func (d *documentOCRStub) Start(context.Context) error { return nil }
func (d *documentOCRStub) Close() error                { return nil }
func (d *documentOCRStub) Read(context.Context, ocr.Request) (ocr.Result, error) {
	*d.called = append(*d.called, d.provider+"/"+d.model+"@"+d.region)
	return ocr.Result{Markdown: "read by " + d.provider + "@" + d.region}, nil
}

func (s *DocumentFailureSuite) TestReadDocumentPicturesHonoursSessionRegionAndHIPAA() {
	var called []string
	registry := ocrrouter.NewRegistry()
	for _, name := range []string{"unsigned", "signed"} {
		provider := name
		registry.Register(provider, func(spec routing.Spec) (ocr.Provider, error) {
			return &documentOCRStub{provider: provider, model: spec.Model, region: spec.Region, called: &called}, nil
		}, routing.OverrideRegion)
	}
	router, err := ocrrouter.New(ocrrouter.Options{
		Config: routing.ModalityConfig{
			Providers: []routing.ProviderConfig{
				{Provider: "unsigned", Model: "m", Region: pricing.RegionUS, Languages: []string{"en"}, InputModalities: []string{"image"}},
				{Provider: "unsigned", Model: "m", Region: pricing.RegionEU, Languages: []string{"en"}, InputModalities: []string{"image"}},
				{Provider: "signed", Model: "m", Region: pricing.RegionUS, Languages: []string{"en"}, InputModalities: []string{"image"}, BAA: true},
				{Provider: "signed", Model: "m", Region: pricing.RegionEU, Languages: []string{"en"}, InputModalities: []string{"image"}, BAA: true},
			},
			Aliases: map[string]routing.Alias{
				files.FiguresTarget: {Only: []string{"unsigned/m", "signed/m"}, Prefer: "unsigned/m"},
			},
		},
		Registry: registry,
		Logger:   slog.New(slog.DiscardHandler),
	})
	s.Require().NoError(err)
	s.T().Cleanup(router.Close)

	var encoded bytes.Buffer
	s.Require().NoError(png.Encode(&encoded, image.NewRGBA(image.Rect(0, 0, 1, 1))))
	server := &Server{streams: &Streams{OCR: router}, logger: slog.New(slog.DiscardHandler)}

	doc := extract.Document{
		Format:   extract.DOCX,
		Pictures: []extract.Picture{{MIME: "image/png", Data: encoded.Bytes()}},
	}
	err = server.readDocumentPictures(s.T().Context(), session.Spec{
		CustomerID: "acme",
		AgentID:    "agent-eu",
		CallID:     "call-1",
		Region:     pricing.RegionEU,
		HIPAA:      true,
	}, &doc)
	s.Require().NoError(err)
	s.Equal([]string{"signed/m@eu"}, called)
	s.Equal("read by signed@eu", doc.Pictures[0].Text)

	called = nil
	nonHIPAADoc := extract.Document{
		Format:   extract.DOCX,
		Pictures: []extract.Picture{{MIME: "image/png", Data: encoded.Bytes()}},
	}
	err = server.readDocumentPictures(s.T().Context(), session.Spec{
		CustomerID: "acme",
		AgentID:    "agent-eu",
		CallID:     "call-2",
		Region:     pricing.RegionEU,
	}, &nonHIPAADoc)
	s.Require().NoError(err)
	s.Equal([]string{"unsigned/m@eu"}, called)
	s.Equal("read by unsigned@eu", nonHIPAADoc.Pictures[0].Text)
}

func (s *DocumentFailureSuite) TestReadDocumentPicturesRefusesScannedPDFWhenSessionRegionHasNoOCR() {
	var called []string
	registry := ocrrouter.NewRegistry()
	registry.Register("usonly", func(spec routing.Spec) (ocr.Provider, error) {
		return &documentOCRStub{provider: "usonly", model: spec.Model, region: spec.Region, called: &called}, nil
	}, routing.OverrideRegion)
	router, err := ocrrouter.New(ocrrouter.Options{
		Config: routing.ModalityConfig{
			Providers: []routing.ProviderConfig{
				{Provider: "usonly", Model: "m", Region: pricing.RegionUS, Languages: []string{"en"}, InputModalities: []string{"image"}, BAA: true},
			},
			Aliases: map[string]routing.Alias{
				files.FiguresTarget: {Only: []string{"usonly/m"}, Prefer: "usonly/m"},
			},
		},
		Registry: registry,
		Logger:   slog.New(slog.DiscardHandler),
	})
	s.Require().NoError(err)
	s.T().Cleanup(router.Close)

	pdf, err := os.ReadFile("../knowledge/extract/testdata/scanned.pdf")
	s.Require().NoError(err)
	doc, err := NewDocumentReader(extract.Options{}).Extract(s.T().Context(), "scanned.pdf", pdf)
	s.Require().NoError(err)

	server := &Server{streams: &Streams{OCR: router}, logger: slog.New(slog.DiscardHandler)}
	err = server.readDocumentPictures(s.T().Context(), session.Spec{
		CustomerID: "acme",
		AgentID:    "agent-eu",
		CallID:     "call-3",
		Region:     pricing.RegionEU,
		HIPAA:      true,
	}, &doc)
	s.Require().Error(err)
	s.Empty(called, "an EU agent's scanned PDF must never fall back to a US OCR provider")
}

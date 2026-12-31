package files

import (
	"bytes"
	"context"
	"image"
	"image/png"
	"log/slog"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/GetStream/Vision-Agents/acceleration/internal/knowledge/extract"
	"github.com/GetStream/Vision-Agents/acceleration/internal/ocr"
	"github.com/GetStream/Vision-Agents/acceleration/internal/ocrrouter"
	"github.com/GetStream/Vision-Agents/acceleration/internal/pricing"
	"github.com/GetStream/Vision-Agents/acceleration/internal/routing"
)

func TestAFileWithMoreScansThanAreReadIsRefusedBeforeAnyIsRead(t *testing.T) {
	read := extract.Document{Format: extract.PDF}
	for number := 1; number <= 11; number++ {
		read.Pages = append(read.Pages, extract.Page{Number: number, Scanned: true})
	}

	// No reader: a file refused for its scans must not have any of them read and billed.
	err := ReadPictures(context.Background(), nil, ocrrouter.Request{}, &read,
		PictureLimits{Scanned: 10, Reads: 10}, func(error) bool { return false }, slog.Default())

	var tooMany *TooManyScansError
	require.ErrorAs(t, err, &tooMany)
	require.Equal(t, TooManyScansError{Scanned: 11, Limit: 10}, *tooMany)
}

type stubOCR struct {
	provider string
	model    string
	region   string
	called   *[]string
}

func (s *stubOCR) Provider() string       { return s.provider }
func (s *stubOCR) Model() string          { return s.model }
func (s *stubOCR) Start(context.Context) error { return nil }
func (s *stubOCR) Close() error           { return nil }
func (s *stubOCR) Read(context.Context, ocr.Request) (ocr.Result, error) {
	*s.called = append(*s.called, s.provider+"/"+s.model+"@"+s.region)
	return ocr.Result{Markdown: "read by " + s.provider + "@" + s.region}, nil
}

func TestReadPicturesForwardsOwnerRegionAndHIPAAAttribution(t *testing.T) {
	var called []string
	registry := ocrrouter.NewRegistry()
	for _, name := range []string{"unsigned", "signed"} {
		provider := name
		registry.Register(provider, func(spec routing.Spec) (ocr.Provider, error) {
			return &stubOCR{provider: provider, model: spec.Model, region: spec.Region, called: &called}, nil
		}, routing.OverrideRegion)
	}
	router, err := ocrrouter.New(ocrrouter.Options{
		Config: routing.ModalityConfig{
			Providers: []routing.ProviderConfig{
				{Provider: "unsigned", Model: "m", Region: pricing.RegionEU, Languages: []string{"en"}, InputModalities: []string{"image"}},
				{Provider: "signed", Model: "m", Region: pricing.RegionUS, Languages: []string{"en"}, InputModalities: []string{"image"}, BAA: true},
				{Provider: "signed", Model: "m", Region: pricing.RegionEU, Languages: []string{"en"}, InputModalities: []string{"image"}, BAA: true},
			},
			Aliases: map[string]routing.Alias{
				FiguresTarget: {Only: []string{"unsigned/m", "signed/m"}, Prefer: "unsigned/m"},
			},
		},
		Registry: registry,
		Logger:   slog.New(slog.DiscardHandler),
	})
	require.NoError(t, err)
	t.Cleanup(router.Close)

	var encoded bytes.Buffer
	require.NoError(t, png.Encode(&encoded, image.NewRGBA(image.Rect(0, 0, 1, 1))))
	service := &Service{ocr: router, logger: slog.New(slog.DiscardHandler)}
	doc := extract.Document{
		Format:   extract.DOCX,
		Pictures: []extract.Picture{{MIME: "image/png", Data: encoded.Bytes()}},
	}
	owner := routing.Owner{
		CustomerID:  "acme",
		Region:      pricing.RegionEU,
		Attribution: routing.Attribution{HIPAA: true},
	}
	ctx := routing.WithAttribution(context.Background(), owner.Attribution)

	require.NoError(t, service.readPictures(ctx, owner, &doc))
	require.Equal(t, []string{"signed/m@eu"}, called)
	require.Equal(t, "read by signed@eu", doc.Pictures[0].Text)
}

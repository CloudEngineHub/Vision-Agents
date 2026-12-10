package api

import (
	"context"
	"errors"
	"net/http"
	"time"

	"github.com/danielgtaylor/huma/v2"
	"github.com/google/uuid"

	apirouting "github.com/GetStream/Vision-Agents/acceleration/internal/api/routing"
	"github.com/GetStream/Vision-Agents/acceleration/internal/ocr"
	"github.com/GetStream/Vision-Agents/acceleration/internal/ocrrouter"
	"github.com/GetStream/Vision-Agents/acceleration/internal/stack"
)

// ocrDeadline bounds one page, failover included: each candidate has
// ocrrouter.DefaultAttemptTimeout, so this is enough for the first to time out and two more
// to answer.
const ocrDeadline = 150 * time.Second

// maxOCRBody is the largest page, base64, and room for the rest of the request.
const maxOCRBody = ocr.MaxBytes*4/3 + 64<<10

// errNoOCR is what the OCR path says on a deployment that does not read pages.
var errNoOCR = notConfigured("ocr", "this deployment cannot read pages")

// readPage reads the text of one page and returns it as Markdown.
//
// It is answered inline and nothing is kept. A reading that reached a provider is a 200
// whether or not it read anything, the way a detection is, since a failure is part of the
// answer rather than something wrong with the request.
func (s *Server) readPage(ctx context.Context, request *readPageRequest) (*readPageResponse, error) {
	customerID, ok := CustomerFrom(ctx)
	if !ok {
		return nil, errMissingCustomer
	}
	if s.streams == nil || s.streams.OCR == nil {
		return nil, errNoOCR
	}
	body := request.Body
	page := body.resolved
	tags := tagsSent(body.Tags)

	sent := value(body.Options)
	if value(sent.Figures) {
		page.Mode = ocr.TextAndFigures
	}
	ctx, cancel := context.WithTimeout(ctx, ocrDeadline)
	defer cancel()
	reading, err := s.streams.OCR.Read(ctx, ocrrouter.Request{
		CustomerID: customerID,
		Tags:       tags,
		DataPolicy: toDataPolicy(sent.DataPolicy),
		Target:     value(sent.Target),
		Providers:  value(sent.Providers),
		Page:       page,
	})
	// Every candidate refused for money is a refusal, not a page that failed.
	if answer, refused := moneyError(err); refused {
		return nil, answer
	}
	var failure *ocr.Error
	if err != nil && !errors.As(err, &failure) {
		return nil, invalidRequest(err.Error())
	}
	if err != nil {
		recordFailure(ctx, err, stack.Trace(err))
	}
	return &readPageResponse{Body: toOCRResult(reading, err)}, nil
}

// ocrFailures is what a failed reading says, by its code. What the provider said names its
// URL and its body, so it is left for the request log.
var ocrFailures = map[ocr.Code]string{
	ocr.ProviderFailed: "all models failed to read the page",
	ocr.Timeout:        "the page was not read in time",
	ocr.Cancelled:      "the caller stopped the request",
}

// toOCRResult renders a reading for the wire, and why nothing was read when it failed.
func toOCRResult(reading ocrrouter.Reading, failure error) OcrResult {
	rendered := OcrResult{
		Id:         "ocr_" + uuid.NewString(),
		Status:     OcrStatusCompleted,
		Provider:   optional(reading.Provider),
		Model:      optional(reading.Model),
		Markdown:   reading.Markdown,
		CostMicros: reading.CostMicros,
	}
	if failure != nil {
		code := OcrErrorCode(ocr.CodeOf(failure))
		rendered.Status = OcrStatusFailed
		rendered.ErrorCode = &code
		rendered.Error = optional(ocrFailures[ocr.Code(code)])
		rendered.Markdown = ""
	}
	return rendered
}

// registerOCR declares the operations served in ocr.go.
func (s *Server) registerOCR(route *apirouting.Router) {
	route.Post("/ocr", apirouting.LegacyHumaController(huma.Operation{
		OperationID: "readPage",
		Summary:     "Read a page",
		Description: "Reads the text of one page and returns it as Markdown. " +
			"The router selects the model from options.target or options.providers. " +
			"If a model fails or takes more than 45 seconds, the router tries the next model. " +
			"With ocr-default, an OCR model reads the page, with vision language models as fallbacks. " +
			"With ocr-vision, only vision language models read the page. " +
			"With ocr-figures, the models that summarize figures best read the page. " +
			"If the reading fails, the response is a 200 with the status failed. " +
			"The router does not store the result. A client device cannot call it.",
		Responses: map[string]*huma.Response{
			"200": {Description: "The text of the page, or the reason for the failure"},
		},
		MaxBodyBytes: maxOCRBody,
		Errors:       []int{http.StatusBadRequest, http.StatusUnauthorized, http.StatusForbidden, http.StatusNotFound},
	}, s.readPage))
}

type readPageRequest struct {
	Body OcrRequest
}

type readPageResponse struct {
	Body OcrResult
}

// OcrRequest is the OcrRequest schema.
type OcrRequest struct {
	Image   []byte             `json:"image" doc:"The page, base64 encoded. It must be a JPEG or a PNG of 10 MiB or smaller. Each side must be 10000 pixels or fewer." format:"byte" nullable:"false"`
	Options *OcrOptions        `json:"options,omitempty"`
	Tags    *map[string]string `json:"tags,omitempty"`

	// Model is never accepted: it is read only to refuse it (topLevelModelProblem).
	Model any `json:"model,omitempty" hidden:"true"`

	// resolved is checked and given its MediaType by Resolve.
	resolved ocr.Request
}

// Resolve refuses what a reading request may not hold, before the page is read.
func (r *OcrRequest) Resolve(_ huma.Context, prefix *huma.PathBuffer) []error {
	r.resolved = ocr.Request{Image: r.Image}
	return problems(topLevelModelProblem(prefix, r.Model), errorDetailFrom(prefix, "", r.resolved.Validate()), tagsProblem(prefix, r.Tags))
}

// OcrOptions is the OcrOptions schema.
type OcrOptions struct {
	DataPolicy *DataPolicy `json:"data_policy,omitempty"`
	Figures    *bool       `json:"figures,omitempty" doc:"If true, the Markdown also has a summary of each chart, diagram and picture of the page, at its position. Only a vision language model can make these summaries, so the router tries these models first. An OCR model, tried last, returns only the text."`
	Providers  *[]string   `json:"providers,omitempty" doc:"Models to try, in order. Each item is a provider name, a provider/model name or a shortcut. If the list is not empty, the router ignores target. The list must have 16 items or fewer."`
	Target     *string     `json:"target,omitempty" doc:"A provider/model name or a shortcut. Defaults to ocr-default." example:"ocr-vision"`
}

func (*OcrOptions) TransformSchema(_ huma.Registry, schema *huma.Schema) *huma.Schema {
	schema.Description = "The model, the data policy and the options of a reading."
	return schema
}

// OcrResult is the OcrResult schema.
type OcrResult struct {
	CostMicros int64         `json:"cost_micros" doc:"The cost of the reading, in millionths of a US dollar. It is 0 if the reading failed."`
	Error      *string       `json:"error,omitempty" doc:"Why the reading failed."`
	ErrorCode  *OcrErrorCode `json:"error_code,omitempty"`
	Id         string        `json:"id" doc:"The ID of the response, for your logs. The router does not store the response." example:"ocr_1b9d6bcd-bbfd-4b2d-9b5d-ab8dfbbd4bed"`
	Markdown   string        `json:"markdown" doc:"The text of the page as Markdown, with its headings, lists and tables. It is empty if the page has no text or the reading failed."`
	Model      *string       `json:"model,omitempty" example:"mistral-ocr-4-1"`
	Provider   *string       `json:"provider,omitempty" doc:"The provider of the model that read the page or that failed. It is absent if all models failed." example:"mistral"`
	Status     OcrStatus     `json:"status"`
}

// OcrStatus is the OcrStatus schema.
type OcrStatus string

// Defines values for OcrStatus.
const (
	OcrStatusCompleted OcrStatus = "completed"
	OcrStatusFailed    OcrStatus = "failed"
)

func (OcrStatus) Schema(registry huma.Registry) *huma.Schema {
	return namedEnum(registry, "OcrStatus", "The status of the reading. With completed, the reading is done. With failed, error_code and error contain the reason.", "completed", "failed")
}

// OcrErrorCode is the OcrErrorCode schema.
type OcrErrorCode string

func (OcrErrorCode) Schema(registry huma.Registry) *huma.Schema {
	return namedEnum(registry, "OcrErrorCode", "The reason why a reading failed. With provider_failed, all models failed or did not end in time. Each model has a limit of 45 seconds. With timeout, the reading did not end in time. A reading has a limit of 150 seconds. With cancelled, the caller stopped the request.", "provider_failed", "timeout", "cancelled")
}

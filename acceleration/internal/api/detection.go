package api

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"time"

	"github.com/danielgtaylor/huma/v2"
	"github.com/google/uuid"

	apirouting "github.com/GetStream/Vision-Agents/acceleration/internal/api/routing"
	"github.com/GetStream/Vision-Agents/acceleration/internal/detection"
	"github.com/GetStream/Vision-Agents/acceleration/internal/detectionrouter"
	"github.com/GetStream/Vision-Agents/acceleration/internal/stack"
)

// detectionDeadline bounds one detection. A worker sampling a camera sends the next frame
// a second later, so an answer that took longer than this is one nobody is waiting for.
const detectionDeadline = 30 * time.Second

// errNoDetection is what the detection path says on a deployment that does not detect.
var errNoDetection = notConfigured("detection", "this deployment cannot detect objects")

// detect finds objects in one image and returns their boxes.
//
// It is answered inline and nothing is kept. A detection that reached a provider is a 200
// whether or not it found anything, the way an image generation is, since a failure is
// part of the answer rather than something wrong with the request.
func (s *Server) detect(ctx context.Context, request *detectRequest) (*detectResponse, error) {
	customerID, ok := CustomerFrom(ctx)
	if !ok {
		return nil, errMissingCustomer
	}
	if s.streams == nil || s.streams.Detection == nil {
		return nil, errNoDetection
	}
	body := request.Body
	sent := value(body.Options)
	looking := body.resolved
	tags := tagsSent(body.Tags)

	ctx, cancel := context.WithTimeout(ctx, detectionDeadline)
	defer cancel()
	found, err := s.streams.Detection.Detect(ctx, detectionrouter.Request{
		CustomerID: customerID,
		Tags:       tags,
		Target:     value(sent.Target),
		Providers:  value(sent.Providers),
		Overwrites: value(sent.Overwrites),
		Detection:  looking,
	})
	// Every candidate refused for money is a refusal, not a detection that failed.
	if answer, refused := moneyError(err); refused {
		return nil, answer
	}
	var failure *detection.Error
	if err != nil && !errors.As(err, &failure) {
		return nil, invalidRequest(err.Error())
	}
	// A request no candidate could honour is the caller's to change, so it is a 400 like
	// any other the router refused before asking anybody.
	if err != nil && found.Provider == "" && detection.CodeOf(err) == detection.UnsupportedOption {
		return nil, invalidRequest(err.Error())
	}
	if err != nil {
		recordFailure(ctx, err, stack.Trace(err))
	}
	return &detectResponse{Body: toDetectionResult(found, err)}, nil
}

// detectionFailures is what a failed detection says, by its code. What the provider said
// names its URL and its body, so it is left for the request log.
var detectionFailures = map[detection.Code]string{
	detection.UnsupportedOption: "no model of options.target or options.providers supports the options of the request",
	detection.ProviderFailed:    "the provider failed to do the detection",
	detection.Timeout:           "the detection did not end in time",
	detection.Cancelled:         "the caller stopped the request",
}

// toDetectionResult renders what was found for the wire, and why nothing was when it failed.
func toDetectionResult(found detectionrouter.Found, failure error) DetectionResult {
	rendered := DetectionResult{
		Id:         "det_" + uuid.NewString(),
		Status:     DetectionStatusCompleted,
		Provider:   optional(found.Provider),
		Model:      optional(found.Model),
		Detections: make([]DetectedObject, 0, len(found.Detections)),
		CostMicros: found.CostMicros,
	}
	for _, detected := range found.Detections {
		object := DetectedObject{
			Label:      detected.Label,
			Confidence: detected.Confidence,
			Box: DetectionBox{
				XMin: detected.Box.XMin, YMin: detected.Box.YMin, XMax: detected.Box.XMax, YMax: detected.Box.YMax,
			},
		}
		if detected.Embedding != nil {
			embedding := detected.Embedding
			object.Embedding = &embedding
		}
		rendered.Detections = append(rendered.Detections, object)
	}
	if failure != nil {
		code := DetectionErrorCode(detection.CodeOf(failure))
		rendered.Status = DetectionStatusFailed
		rendered.ErrorCode = &code
		rendered.Error = optional(detectionFailures[detection.Code(code)])
	}
	return rendered
}

// registerDetection declares the operations served in detection.go.
func (s *Server) registerDetection(route *apirouting.Router) {
	route.Post("/detection", apirouting.LegacyHumaController(huma.Operation{
		OperationID: "detect",
		Summary:     "Detect objects in an image",
		Description: "Detects objects in one image and returns a box for each object. " +
			"The router selects the model from options.target or options.providers. If a model fails, the router tries the next one. " +
			"With detection-fast, the model finds the 80 COCO classes. With detection-open, the model finds the classes that you set. " +
			"With detection-faces, the model finds faces. If embeddings is true, each face has an embedding. " +
			"If no model can use the options of the request, the response is a 400. " +
			"If the detection fails at the provider, the response is a 200 with the status failed. " +
			"The router does not store the result. A client device cannot call it.",
		Responses: map[string]*huma.Response{
			"200": {Description: "The objects found, or the reason for the failure"},
		},
		Errors: []int{http.StatusBadRequest, http.StatusUnauthorized, http.StatusForbidden, http.StatusNotFound},
	}, s.detect))
}

type detectRequest struct {
	Body DetectionRequest
}

type detectResponse struct {
	Body DetectionResult
}

// DetectionRequest is the DetectionRequest schema.
type DetectionRequest struct {
	Image   []byte             `json:"image" doc:"The image, base64 encoded. It must be a JPEG or a PNG of 4 MiB or smaller. Each side must be 4096 pixels or fewer." format:"byte" nullable:"false"`
	Options *DetectionOptions  `json:"options,omitempty"`
	Tags    *map[string]string `json:"tags,omitempty"`

	// Model is never accepted: it is read only to refuse it (topLevelModelProblem).
	Model any `json:"model,omitempty" hidden:"true"`

	// resolved is built and measured (MediaType, Width, Height) by Resolve.
	resolved detection.Request
}

// looking is what the request asks a detection model to find.
func (r DetectionRequest) looking() detection.Request {
	sent := value(r.Options)
	return detection.Request{
		Image:         r.Image,
		Classes:       value(sent.Classes),
		MinConfidence: sent.MinConfidence,
		Embeddings:    value(sent.Embeddings),
	}
}

// Resolve refuses what a detection request may not hold, before the model is asked.
func (r *DetectionRequest) Resolve(_ huma.Context, prefix *huma.PathBuffer) []error {
	r.resolved = r.looking()
	return problems(topLevelModelProblem(prefix, r.Model), errorDetailFrom(prefix, "", r.resolved.Validate()), tagsProblem(prefix, r.Tags))
}

// DetectionOptions is the DetectionOptions schema.
type DetectionOptions struct {
	Classes       *[]string                   `json:"classes,omitempty" doc:"Labels of the objects to find, not case-sensitive. An open-vocabulary model, such as the models of detection-open, finds these objects and needs at least one label. A model with fixed classes returns only the objects with these labels. A label must not be empty." maxItems:"8"`
	Embeddings    *bool                       `json:"embeddings,omitempty" doc:"If true, each box has an embedding, for a comparison with objects found before. The router uses only a model that returns embeddings."`
	MinConfidence *float64                    `json:"min_confidence,omitempty" doc:"Minimum confidence of a box. The response has no box with a lower confidence. The router uses only a model that returns a confidence." minimum:"0" maximum:"1"`
	Overwrites    *map[string]json.RawMessage `json:"overwrites,omitempty" doc:"Settings of providers, keyed by the name of the provider. Each key must be a provider of options.target or options.providers. If a provider cannot use its settings, the router tries the next model."`
	Providers     *[]string                   `json:"providers,omitempty" doc:"Models to try, in order. Each item is a provider name, a provider/model name or a shortcut. If the list is not empty, the router ignores target. The list must have 16 items or fewer."`
	Target        *string                     `json:"target,omitempty" doc:"A provider/model name or a shortcut. Defaults to detection-fast." example:"detection-open"`
}

func (*DetectionOptions) TransformSchema(_ huma.Registry, schema *huma.Schema) *huma.Schema {
	schema.Description = "The model and the options of a detection."
	return schema
}

// DetectionResult is the DetectionResult schema.
type DetectionResult struct {
	CostMicros int64               `json:"cost_micros" doc:"The cost of the detection, in millionths of a US dollar. It is 0 if the detection failed."`
	Detections []DetectedObject    `json:"detections" doc:"The objects found. The list is empty if the model found no objects or the detection failed." nullable:"false"`
	Error      *string             `json:"error,omitempty" doc:"Why the detection failed."`
	ErrorCode  *DetectionErrorCode `json:"error_code,omitempty"`
	Id         string              `json:"id" doc:"The ID of the response, for your logs. The router does not store the response." example:"det_1b9d6bcd-bbfd-4b2d-9b5d-ab8dfbbd4bed"`
	Model      *string             `json:"model,omitempty" example:"moondream3-preview"`
	Provider   *string             `json:"provider,omitempty" doc:"The provider of the model that did the detection or that failed. It is absent if all models failed." example:"moondream"`
	Status     DetectionStatus     `json:"status"`
}

// DetectedObject is the DetectedObject schema.
type DetectedObject struct {
	Box        DetectionBox `json:"box"`
	Confidence float64      `json:"confidence" doc:"The confidence of the model, from 0 to 1. It is 1 for a model that returns no confidence."`
	Embedding  *[]float32   `json:"embedding,omitempty" doc:"An embedding of the object in the box. It is present only if embeddings is true in the request."`
	Label      string       `json:"label" example:"person"`
}

// DetectionBox is the DetectionBox schema.
type DetectionBox struct {
	XMax float64 `json:"x_max" minimum:"0" maximum:"1"`
	XMin float64 `json:"x_min" minimum:"0" maximum:"1"`
	YMax float64 `json:"y_max" minimum:"0" maximum:"1"`
	YMin float64 `json:"y_min" minimum:"0" maximum:"1"`
}

func (*DetectionBox) TransformSchema(_ huma.Registry, schema *huma.Schema) *huma.Schema {
	schema.Description = "A rectangle, in fractions of the image size. The point 0,0 is the top-left corner of the image. The point 1,1 is the bottom-right corner."
	return schema
}

// DetectionStatus is the DetectionStatus schema.
type DetectionStatus string

// Defines values for DetectionStatus.
const (
	DetectionStatusCompleted DetectionStatus = "completed"
	DetectionStatusFailed    DetectionStatus = "failed"
)

func (DetectionStatus) Schema(registry huma.Registry) *huma.Schema {
	return namedEnum(registry, "DetectionStatus", "The status of the detection. With completed, the detection is done. With failed, error_code and error contain the reason.", "completed", "failed")
}

// DetectionErrorCode is the DetectionErrorCode schema.
type DetectionErrorCode string

func (DetectionErrorCode) Schema(registry huma.Registry) *huma.Schema {
	return namedEnum(registry, "DetectionErrorCode", "The reason why a detection failed. With unsupported_option, no model can use the options of the request. With provider_failed, the provider failed. With timeout, the detection did not end in time. A detection has a limit of 30 seconds. With cancelled, the caller stopped the request.", "unsupported_option", "provider_failed", "timeout", "cancelled")
}

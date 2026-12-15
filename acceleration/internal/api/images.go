package api

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"strconv"
	"strings"

	"github.com/danielgtaylor/huma/v2"
	"github.com/google/uuid"

	apirouting "github.com/GetStream/Vision-Agents/acceleration/internal/api/routing"
	"github.com/GetStream/Vision-Agents/acceleration/internal/errcode"
	"github.com/GetStream/Vision-Agents/acceleration/internal/imagegen"
	"github.com/GetStream/Vision-Agents/acceleration/internal/imagerouter"
	"github.com/GetStream/Vision-Agents/acceleration/internal/stack"
)

// errNoImages is what the image path says on a deployment that does not generate images.
var errNoImages = notConfigured("images", "this deployment cannot generate images")

// generateImage draws pictures from a prompt and returns them.
//
// It is answered inline and nothing is kept: the pictures are in the response and the
// only thing written down is what they cost. A generation that reached a provider is a 200
// whether or not it drew, the way an inline recording is a 202 whether or not it spoke,
// since the failure is part of the answer rather than something wrong with the request.
// A caller that hangs up cancels the job at the provider, because the request's context
// is what the provider waits on.
func (s *Server) generateImage(ctx context.Context, request *generateImageRequest) (*generateImageResponse, error) {
	customerID, ok := CustomerFrom(ctx)
	if !ok {
		return nil, errMissingCustomer
	}
	if s.streams == nil || s.streams.Image == nil {
		return nil, errNoImages
	}

	drawing, err := buildImageRequest(request.Body)
	if err != nil {
		return nil, err
	}
	tags := tagsSent(request.Body.Tags)

	sent := value(request.Body.Options)
	generation, err := s.streams.Image.Generate(ctx, imagerouter.Request{
		CustomerID: customerID,
		Tags:       tags,
		Target:     value(sent.Target),
		Providers:  value(sent.Providers),
		Image:      drawing,
	})
	// Every candidate refused for money is a refusal, not a picture that failed.
	if answer, refused := moneyError(err); refused {
		return nil, answer
	}
	var failure *imagegen.Error
	if err != nil && !errors.As(err, &failure) {
		return nil, invalidRequest(err.Error())
	}
	if err != nil {
		recordFailure(ctx, err, stack.Trace(err))
	}
	return &generateImageResponse{Body: toImageGeneration(generation, err)}, nil
}

// Resolve refuses what an image request may not hold, before anything is drawn.
func (r *ImageGenerationRequest) Resolve(_ huma.Context, prefix *huma.PathBuffer) []error {
	drawing, err := buildImageRequest(*r)
	if err == nil {
		err = drawing.Validate()
	}
	return problems(topLevelModelProblem(prefix, r.Model), errorDetailFrom(prefix, "", err), tagsProblem(prefix, r.Tags))
}

// buildImageRequest reads what to draw out of the request.
func buildImageRequest(body ImageGenerationRequest) (imagegen.Request, error) {
	sent := value(body.Options)
	if sent.N != nil && *sent.N < 1 {
		return imagegen.Request{}, stack.Wrap(fmt.Errorf("options.n must be 1 or higher and %d or lower", imagegen.MaxImages))
	}
	drawing := imagegen.Request{
		Prompt:         body.Prompt,
		NegativePrompt: value(sent.NegativePrompt),
		AspectRatio:    value(sent.AspectRatio),
		N:              count(sent.N),
		Seed:           sent.Seed,
		Format:         string(value(sent.OutputFormat)),
	}
	if size := value(sent.Size); size != "" {
		width, height, _ := strings.Cut(size, "x")
		w, widthErr := strconv.Atoi(width)
		h, heightErr := strconv.Atoi(height)
		if widthErr != nil || heightErr != nil {
			return imagegen.Request{}, stack.Wrap(errors.New("options.size must have the format WIDTHxHEIGHT, such as 1024x1024"))
		}
		if w < 1 || h < 1 {
			return imagegen.Request{}, stack.Wrap(errors.New("each side of options.size must be 1 pixel or more"))
		}
		drawing.Width, drawing.Height = w, h
	}
	return drawing, nil
}

// imageFailures is what a failed generation says, by its code. What the provider said names
// its URL and its body, so it is left for the request log.
var imageFailures = map[imagegen.Code]string{
	imagegen.ContentFiltered:   "the safety filter of the provider blocked the prompt or the image",
	imagegen.UnsupportedOption: "no model of options.target or options.providers supports the options of the request",
	imagegen.ProviderFailed:    "the provider failed to make the images",
	imagegen.Timeout:           "the image generation did not end in time",
	imagegen.Cancelled:         "the caller stopped the request",
}

// toImageGeneration renders a generation for the wire, and why it failed when it did.
func toImageGeneration(generation imagerouter.Generation, failure error) ImageGeneration {
	rendered := ImageGeneration{
		Id:         "img_" + uuid.NewString(),
		Status:     ImageGenerationStatusCompleted,
		Provider:   optional(generation.Provider),
		Model:      optional(generation.Model),
		Images:     make([]GeneratedImage, 0, len(generation.Images)),
		CostMicros: generation.CostMicros,
	}
	for _, picture := range generation.Images {
		rendered.Images = append(rendered.Images, GeneratedImage{
			Data:      picture.Data,
			MediaType: GeneratedImageMediaType(picture.MediaType),
			Width:     picture.Width,
			Height:    picture.Height,
			Seed:      picture.Seed,
		})
	}
	if failure != nil {
		code := ImageErrorCode(imagegen.CodeOf(failure))
		rendered.Status = ImageGenerationStatusFailed
		rendered.ErrorCode = &code
		rendered.Error = optional(imageFailures[imagegen.Code(code)])
	}
	return rendered
}

// registerImages declares the operations served in images.go.
func (s *Server) registerImages(route *apirouting.Router) {
	route.Post("/image/generations", apirouting.LegacyHumaController(huma.Operation{
		OperationID: "generateImage",
		Summary:     "Generate images",
		Description: "Generates images from a prompt and returns them in the response. " +
			"The router selects the model from options.target or options.providers. " +
			"If a provider fails before it accepts the job, the router tries the next model. " +
			"After a safety filter blocks the prompt or the image, the router does not try another model. " +
			"A generation has a limit of 240 seconds. If the caller stops the request, the router stops the job at the provider. " +
			"If the generation fails, the response is a 200 with the status failed. " +
			"The router does not store the images. A client device cannot call it.",
		Responses: map[string]*huma.Response{
			"200": {Description: "The images, or the reason for the failure"},
		},
		Errors: []int{http.StatusBadRequest, http.StatusUnauthorized, http.StatusForbidden, http.StatusNotFound},
	}, s.generateImage))
}

type generateImageRequest struct {
	Body ImageGenerationRequest
}

type generateImageResponse struct {
	Body ImageGeneration
}

// GeneratedImage is the GeneratedImage schema.
type GeneratedImage struct {
	Data      []byte                  `json:"data" doc:"The image, base64 encoded. It is 10 MiB or smaller." format:"byte" nullable:"false"`
	Height    int                     `json:"height"`
	MediaType GeneratedImageMediaType `json:"media_type" doc:"The media type of the image. The router finds it from the image data." enum:"image/png,image/jpeg"`
	Seed      *int64                  `json:"seed,omitempty" doc:"The seed from the provider. With the same prompt and seed, the model makes the same image."`
	Width     int                     `json:"width"`
}

func (*GeneratedImage) TransformSchema(_ huma.Registry, schema *huma.Schema) *huma.Schema {
	schema.Properties["height"].Format = ""
	schema.Properties["width"].Format = ""
	return schema
}

// GeneratedImageMediaType is the GeneratedImageMediaType schema.
type GeneratedImageMediaType string

// Defines values for GeneratedImageMediaType.
const (
	Imagejpeg GeneratedImageMediaType = "image/jpeg"
	Imagepng  GeneratedImageMediaType = "image/png"
)

// Valid indicates whether the value is a known member of the GeneratedImageMediaType enum.
func (e GeneratedImageMediaType) Valid() bool {
	switch e {
	case Imagejpeg:
		return true
	case Imagepng:
		return true
	default:
		return false
	}
}

// ImageErrorCode is the reason why an image generation failed.
type ImageErrorCode string

// Defines values for ImageErrorCode.
const (
	ImageErrorCodeCancelled         ImageErrorCode = errcode.Cancelled
	ImageErrorCodeContentFiltered   ImageErrorCode = errcode.ContentFiltered
	ImageErrorCodeProviderFailed    ImageErrorCode = errcode.ProviderFailed
	ImageErrorCodeTimeout           ImageErrorCode = errcode.Timeout
	ImageErrorCodeUnsupportedOption ImageErrorCode = errcode.UnsupportedOption
)

// Valid indicates whether the value is a known member of the ImageErrorCode enum.
func (e ImageErrorCode) Valid() bool {
	switch e {
	case ImageErrorCodeCancelled:
		return true
	case ImageErrorCodeContentFiltered:
		return true
	case ImageErrorCodeProviderFailed:
		return true
	case ImageErrorCodeTimeout:
		return true
	case ImageErrorCodeUnsupportedOption:
		return true
	default:
		return false
	}
}

func (ImageErrorCode) Schema(registry huma.Registry) *huma.Schema {
	return namedEnum(registry, "ImageErrorCode", "The reason why an image generation failed. With content_filtered, a safety filter blocked the prompt or the image. With unsupported_option, no model can use the options of the request. With provider_failed, the provider failed. With timeout, the generation did not end in time. A generation has a limit of 240 seconds. With cancelled, the caller stopped the request.", "content_filtered", "unsupported_option", "provider_failed", "timeout", "cancelled")
}

// ImageGeneration is the ImageGeneration schema.
type ImageGeneration struct {
	CostMicros int64                 `json:"cost_micros" doc:"The cost of the image generation, in millionths of a US dollar. It is 0 if the generation failed."`
	Error      *string               `json:"error,omitempty" doc:"Why the image generation failed."`
	ErrorCode  *ImageErrorCode       `json:"error_code,omitempty"`
	Id         string                `json:"id" doc:"The ID of the response, for your logs. The router does not store the response." example:"img_1b9d6bcd-bbfd-4b2d-9b5d-ab8dfbbd4bed"`
	Images     []GeneratedImage      `json:"images" doc:"The images. The list is empty if the generation failed." nullable:"false"`
	Model      *string               `json:"model,omitempty" example:"alibaba/qwen-image-3/text-to-image"`
	Provider   *string               `json:"provider,omitempty" doc:"The provider of the model that made the images. If a safety filter blocked the prompt or the image, it is the provider of that filter. It is absent if no provider got the request." example:"fal"`
	Status     ImageGenerationStatus `json:"status"`
}

// ImageGenerationRequest is the ImageGenerationRequest schema.
type ImageGenerationRequest struct {
	Options *ImageOptions      `json:"options,omitempty"`
	Prompt  string             `json:"prompt" doc:"A description of the images to generate." example:"A yellow watering can beside a seedling, flat illustration, no text"`
	Tags    *map[string]string `json:"tags,omitempty"`

	// Model is never accepted: it is read only to refuse it (topLevelModelProblem).
	Model any `json:"model,omitempty" hidden:"true"`
}

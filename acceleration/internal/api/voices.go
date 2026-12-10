package api

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"slices"
	"strings"
	"time"

	apirouting "github.com/GetStream/Vision-Agents/acceleration/internal/api/routing"
	"github.com/GetStream/Vision-Agents/acceleration/internal/quote"
	"github.com/GetStream/Vision-Agents/acceleration/internal/routing"
	"github.com/GetStream/Vision-Agents/acceleration/internal/store"
	"github.com/GetStream/Vision-Agents/acceleration/internal/tts/voiceid"
	"github.com/GetStream/Vision-Agents/acceleration/internal/tts/voices"
	"github.com/danielgtaylor/huma/v2"
)

// errNoVoices is what the voice paths say on a deployment that cannot hold a recording.
// maxVoiceSampleBody is the most a recording's upload reads. It rides base64 in the body, a
// third larger than the audio, so this holds 20 MB of audio with room for its fields, where
// Huma's 1 MB default would refuse half a minute of WAV.
const maxVoiceSampleBody = 28 << 20

var errNoVoices = notConfigured("voices", "this deployment does not support your own voices")

// errNoLibrary is what the library path says where no provider publishes a catalogue here.
var errNoLibrary = notConfigured("voice_library", "this deployment has no speech provider with a voice library")

// voiceNotFound is the error for a voice that the caller does not own or that does not exist.
func voiceNotFound(id string) APIError {
	return notFound(fmt.Sprintf("the voice with ID %q does not exist", quote.Value(id)))
}

// errVoiceNameTaken is a create or a rename to a name another of the customer's voices has.
var errVoiceNameTaken = APIError{
	Type: ErrorTypeConflict, Code: codeNameTaken,
	Message: "a voice with this name already exists",
}.WithExceptionFields(map[string]string{"name": "a voice with this name already exists"})

// previewLine is what a voice says when the caller did not choose a line.
const previewLine = "Hi there! This is how I will sound when I answer your calls."

// listVoices returns the calling customer's own voices, newest first.
func (s *Server) listVoices(ctx context.Context, _ *listVoicesRequest) (*listVoicesResponse, error) {
	customerID, ok := CustomerFrom(ctx)
	if !ok {
		return nil, errMissingCustomer
	}
	if s.voices == nil {
		return nil, errNoVoices
	}

	stored, err := s.store.Voices.Select(ctx, customerID)
	if err != nil {
		return nil, err
	}

	listed := make([]Voice, 0, len(stored))
	for _, voice := range stored {
		described, err := s.describeVoice(ctx, voice)
		if err != nil {
			return nil, err
		}
		listed = append(listed, described)
	}
	return &listVoicesResponse{Body: listed}, nil
}

// createVoice names a new, empty voice.
func (s *Server) createVoice(ctx context.Context, request *createVoiceRequest) (*createVoiceResponse, error) {
	customerID, ok := CustomerFrom(ctx)
	if !ok {
		return nil, errMissingCustomer
	}
	if s.voices == nil {
		return nil, errNoVoices
	}

	voice, err := s.voices.Create(ctx, customerID, request.Body.Name, text(request.Body.Description))
	if err != nil {
		return nil, storeFailure(err, errVoiceNameTaken)
	}

	described, err := s.describeVoice(ctx, voice)
	if err != nil {
		return nil, err
	}
	return &createVoiceResponse{Body: described}, nil
}

// getVoice returns one voice with its recordings and provider bindings.
func (s *Server) getVoice(ctx context.Context, request *getVoiceRequest) (*getVoiceResponse, error) {
	customerID, ok := CustomerFrom(ctx)
	if !ok {
		return nil, errMissingCustomer
	}
	if s.voices == nil {
		return nil, errNoVoices
	}

	voice, err := s.store.Voices.Get(ctx, customerID, request.Id)
	if err != nil {
		return nil, unknownOr(err, store.ErrNoVoice, voiceNotFound(request.Id))
	}

	described, err := s.describeVoice(ctx, voice)
	if err != nil {
		return nil, err
	}
	return &getVoiceResponse{Body: described}, nil
}

// updateVoice renames a voice.
func (s *Server) updateVoice(ctx context.Context, request *updateVoiceRequest) (*updateVoiceResponse, error) {
	customerID, ok := CustomerFrom(ctx)
	if !ok {
		return nil, errMissingCustomer
	}
	if s.voices == nil {
		return nil, errNoVoices
	}

	voice := store.Voice{
		ID:          request.Id,
		CustomerID:  customerID,
		Name:        request.Body.Name,
		Description: text(request.Body.Description),
	}
	if err := s.store.Voices.Update(ctx, &voice); err != nil {
		if errors.Is(err, store.ErrNoVoice) {
			return nil, voiceNotFound(request.Id)
		}
		return nil, storeFailure(err, errVoiceNameTaken)
	}

	described, err := s.describeVoice(ctx, voice)
	if err != nil {
		return nil, err
	}
	return &updateVoiceResponse{Body: described}, nil
}

// deleteVoice takes the voice off every provider and then forgets it.
func (s *Server) deleteVoice(ctx context.Context, request *deleteVoiceRequest) (*struct{}, error) {
	customerID, ok := CustomerFrom(ctx)
	if !ok {
		return nil, errMissingCustomer
	}
	if s.voices == nil {
		return nil, errNoVoices
	}

	if err := s.voices.Delete(ctx, customerID, request.Id); err != nil {
		return nil, unknownOr(err, store.ErrNoVoice, voiceNotFound(request.Id))
	}
	return nil, nil
}

// addVoiceSample stores a recording against a voice.
func (s *Server) addVoiceSample(ctx context.Context, request *addVoiceSampleRequest) (*addVoiceSampleResponse, error) {
	customerID, ok := CustomerFrom(ctx)
	if !ok {
		return nil, errMissingCustomer
	}
	if s.voices == nil {
		return nil, errNoVoices
	}

	sample := voices.Sample{
		Name:        text(request.Body.Filename),
		ContentType: text(request.Body.ContentType),
		Content:     request.Body.Audio,
		Transcript:  text(request.Body.Transcript),
	}
	if err := s.voices.AddSample(ctx, customerID, request.Id, sample); err != nil {
		return nil, unknownOr(err, store.ErrNoVoice, voiceNotFound(request.Id))
	}

	voice, err := s.store.Voices.Get(ctx, customerID, request.Id)
	if err != nil {
		return nil, err
	}
	described, err := s.describeVoice(ctx, voice)
	if err != nil {
		return nil, err
	}
	return &addVoiceSampleResponse{Body: described}, nil
}

// prepareVoice teaches the voice to the text-to-speech providers.
func (s *Server) prepareVoice(ctx context.Context, request *prepareVoiceRequest) (*prepareVoiceResponse, error) {
	customerID, ok := CustomerFrom(ctx)
	if !ok {
		return nil, errMissingCustomer
	}
	if s.voices == nil {
		return nil, errNoVoices
	}

	for _, provider := range value(request.Body.Providers) {
		if !slices.Contains(s.voices.Providers(), provider) {
			return nil, invalidRequest(fmt.Sprintf("the provider %q cannot prepare your own voices", quote.Value(provider)))
		}
	}
	voice, err := s.store.Voices.Get(ctx, customerID, request.Id)
	if err != nil {
		return nil, unknownOr(err, store.ErrNoVoice, voiceNotFound(request.Id))
	}
	samples, err := s.voices.Samples(ctx, voice.ID)
	if err != nil {
		return nil, err
	}
	if len(samples) == 0 {
		return nil, invalidRequest(fmt.Sprintf("the voice with ID %q has no recordings: add a recording first", quote.Value(request.Id)))
	}

	if err := s.voices.Prepare(ctx, customerID, request.Id, value(request.Body.Providers)); err != nil {
		return nil, unknownOr(refusedVoice(err), store.ErrNoVoice, voiceNotFound(request.Id))
	}

	described, err := s.describeVoice(ctx, voice)
	if err != nil {
		return nil, err
	}
	return &prepareVoiceResponse{Body: described}, nil
}

// listVoiceProviders reports which providers a voice can be prepared with.
func (s *Server) listVoiceProviders(ctx context.Context, _ *listVoiceProvidersRequest) (*listVoiceProvidersResponse, error) {
	if _, ok := CustomerFrom(ctx); !ok {
		return nil, errMissingCustomer
	}
	if s.voices == nil {
		return nil, errNoVoices
	}
	return &listVoiceProvidersResponse{Body: VoiceProviders{Providers: s.voices.Providers()}}, nil
}

// listLibraryVoices returns the voices the speech providers themselves offer.
//
// The deployment's provider accounts hold every customer's clones, and a provider lists them
// all as its account's own, so of those only the caller's are listed.
func (s *Server) listLibraryVoices(ctx context.Context, request *listLibraryVoicesRequest) (*listLibraryVoicesResponse, error) {
	customerID, ok := CustomerFrom(ctx)
	if !ok {
		return nil, errMissingCustomer
	}
	if s.library == nil {
		return nil, errNoLibrary
	}

	provider := text(request.Provider.ptr())
	found, err := s.library.List(ctx, provider)
	// Some providers answering is enough to fill a picker, so a failure only refuses the
	// request when it left nothing to show. The catalogue logs each provider it could not
	// read.
	if len(found) == 0 && err != nil {
		if provider != "" && !slices.Contains(s.library.Providers(), provider) {
			// The catalogue's own refusal of a provider that publishes no library here.
			return nil, invalidRequest(err.Error())
		}
		return nil, unavailable("no voice library is available now: try again later")
	}

	var mine map[string]bool
	if s.store != nil {
		bindings, err := s.store.VoiceBindings.SelectByCustomer(ctx, customerID)
		if err != nil {
			return nil, err
		}
		mine = make(map[string]bool, len(bindings))
		for _, binding := range bindings {
			mine[binding.Provider+"/"+binding.ExternalID] = true
		}
	}

	listed := make([]LibraryVoice, 0, len(found))
	for _, voice := range found {
		if voice.Own && mine != nil && !mine[voice.Provider+"/"+voice.ID] {
			continue
		}
		listed = append(listed, LibraryVoice{
			Provider:    voice.Provider,
			Id:          voice.ID,
			Name:        voice.Name,
			Description: optional(voice.Description),
			Gender:      optional(voice.Gender),
			Accent:      optional(voice.Accent),
			Language:    optional(voice.Language),
			Tags:        &voice.Tags,
			Own:         &voice.Own,
			Preview:     &voice.Preview,
		})
	}
	answered := map[string]struct{}{}
	for _, voice := range found {
		answered[voice.Provider] = struct{}{}
	}
	providers := s.library.Providers()
	var unavailable []string
	for _, name := range providers {
		if _, ok := answered[name]; !ok && (provider == "" || provider == name) {
			unavailable = append(unavailable, name)
		}
	}
	return &listLibraryVoicesResponse{Body: LibraryVoices{Voices: listed,
		Providers:   providers,
		Unavailable: &unavailable}}, nil
}

// previewLibraryVoice hands back the sample a provider published for one of its voices.
func (s *Server) previewLibraryVoice(ctx context.Context, request *previewLibraryVoiceRequest) (*previewLibraryVoiceResponse, error) {
	customerID, ok := CustomerFrom(ctx)
	if !ok {
		return nil, errMissingCustomer
	}
	if s.library == nil {
		return nil, errNoLibrary
	}
	// Refused before the ownership check, so the id it compares is the one sent to the vendor.
	voice, err := voiceid.Canonical(request.Provider, request.Voice)
	if err != nil {
		return nil, invalidRequest(fmt.Sprintf("the voice ID %q has an incorrect format for the provider %q",
			quote.Value(request.Voice), quote.Value(request.Provider)))
	}
	if s.store != nil {
		elsewhere, err := s.store.VoiceBindings.Elsewhere(ctx, customerID, request.Provider, voice)
		if err != nil {
			return nil, err
		}
		if elsewhere {
			return nil, notFound(fmt.Sprintf("the voice with ID %q of the provider %q does not exist",
				quote.Value(request.Voice), quote.Value(request.Provider)))
		}
	}

	spoken, err := s.library.Preview(ctx, request.Provider, voice)
	if err != nil && !slices.Contains(s.library.Providers(), request.Provider) {
		// The catalogue's own refusal of a provider that publishes no library here.
		return nil, notFound(err.Error())
	}
	if errors.Is(err, voices.ErrUnknownVoice) {
		return nil, notFound(fmt.Sprintf("the voice with ID %q of the provider %q does not exist",
			quote.Value(request.Voice), quote.Value(request.Provider)))
	}
	if errors.Is(err, voices.ErrNoSample) {
		return nil, notFound(fmt.Sprintf("the voice with ID %q of the provider %q has no sample",
			quote.Value(request.Voice), quote.Value(request.Provider)))
	}
	if err != nil {
		return nil, err
	}
	return &previewLibraryVoiceResponse{Body: VoicePreview{Provider: request.Provider,
		ContentType: spoken.ContentType,
		Audio:       spoken.Audio}}, nil
}

// previewVoice says a short line in the voice through one provider.
func (s *Server) previewVoice(ctx context.Context, request *previewVoiceRequest) (*previewVoiceResponse, error) {
	customerID, ok := CustomerFrom(ctx)
	if !ok {
		return nil, errMissingCustomer
	}
	if s.voices == nil {
		return nil, errNoVoices
	}
	if _, err := s.store.Voices.Get(ctx, customerID, request.Id); err != nil {
		return nil, unknownOr(err, store.ErrNoVoice, voiceNotFound(request.Id))
	}

	provider := request.Body.Provider
	if !slices.Contains(s.voices.Providers(), provider) {
		return nil, invalidRequest(fmt.Sprintf("the provider %q cannot prepare your own voices", quote.Value(provider)))
	}
	line := text(request.Body.Text)
	if strings.TrimSpace(line) == "" {
		line = previewLine
	}
	speech, err := s.voices.Speak(ctx, customerID, request.Id, provider, line)
	if errors.Is(err, store.ErrNoVoice) {
		return nil, invalidRequest(fmt.Sprintf("the voice with ID %q is not ready with the provider %q",
			quote.Value(request.Id), quote.Value(provider)))
	}
	if errors.Is(err, voices.ErrLineTooLong) {
		return nil, invalidRequest(fmt.Sprintf("text must have %d characters or fewer", voices.MaxLine))
	}
	if err != nil {
		return nil, refusedVoice(err)
	}
	return &previewVoiceResponse{Body: VoicePreview{Provider: provider,
		ContentType: speech.ContentType,
		Audio:       speech.Audio}}, nil
}

// refusedVoice is a voice's failure as the caller is told it: what the customer's policies do not
// allow is theirs to change, and anything else goes on as it is.
func refusedVoice(err error) error {
	if errors.Is(err, routing.ErrRequest) || errors.Is(err, routing.ErrModelNotAllowed) {
		return refusedRequest(err)
	}
	return err
}

// describeVoice reads a voice back with its recordings and bindings, which is what every
// voice path answers with. The audio itself is never sent back: the caller uploaded it.
func (s *Server) describeVoice(ctx context.Context, voice store.Voice) (Voice, error) {
	samples, err := s.voices.Samples(ctx, voice.ID)
	if err != nil {
		return Voice{}, err
	}
	bindings, err := s.voices.Bindings(ctx, voice.ID)
	if err != nil {
		return Voice{}, err
	}

	described := make([]VoiceSample, 0, len(samples))
	for _, sample := range samples {
		described = append(described, VoiceSample{
			Id:          sample.ID,
			Filename:    optional(lastSegment(sample.ObjectKey)),
			ContentType: optional(sample.ContentType),
			Bytes:       &sample.Bytes,
			Transcript:  optional(sample.Transcript),
			CreatedAt:   sample.CreatedAt,
		})
	}

	bound := make([]VoiceBinding, 0, len(bindings))
	for _, binding := range bindings {
		bound = append(bound, VoiceBinding{
			Provider:   binding.Provider,
			ExternalId: optional(binding.ExternalID),
			State:      VoiceBindingState(binding.State),
			Error:      optional(binding.Error),
			ErrorCode:  optional(binding.ErrorCode),
			UpdatedAt:  &binding.UpdatedAt,
			SyncedAt:   binding.SyncedAt,
		})
	}

	return Voice{
		Id:          voice.ID,
		Name:        voice.Name,
		Description: optional(voice.Description),
		Samples:     &described,
		Bindings:    &bound,
		CreatedAt:   voice.CreatedAt,
		UpdatedAt:   voice.UpdatedAt,
	}, nil
}

// lastSegment is the filename part of an object key.
func lastSegment(key string) string {
	if index := strings.LastIndex(key, "/"); index >= 0 {
		return key[index+1:]
	}
	return key
}

// text reads an optional string a caller may have left out.
func text(value *string) string {
	if value == nil {
		return ""
	}
	return *value
}

// registerVoices declares the operations served in voices.go.
func (s *Server) registerVoices(route *apirouting.Router) {
	route.Get("/agents/voices", apirouting.LegacyHumaController(huma.Operation{
		OperationID: "listVoices",
		Summary:     "List the voices",
		Description: "Lists your own voices. The newest voice is first. A client device cannot call it.",
		Responses: map[string]*huma.Response{
			"200": {Description: "Your voices. The newest voice is first"},
		},
		Errors: []int{http.StatusBadRequest, http.StatusUnauthorized, http.StatusForbidden},
	}, s.listVoices))
	route.Post("/agents/voices", apirouting.LegacyHumaController(huma.Operation{
		OperationID: "createVoice",
		Summary:     "Create a voice",
		Description: "Creates one of your own voices with no recordings. Add recordings to it. Then prepare it " +
			"with the text-to-speech providers. A client device cannot call it.",
		DefaultStatus: http.StatusCreated,
		Responses: map[string]*huma.Response{
			"201": {Description: "The new voice"},
		},
		Errors: []int{http.StatusBadRequest, http.StatusUnauthorized, http.StatusForbidden,
			http.StatusConflict},
	}, s.createVoice))
	route.Get("/agents/voices/{id}", apirouting.LegacyHumaController(huma.Operation{
		OperationID: "getVoice",
		Summary:     "Get a voice",
		Description: "Returns the voice with its recordings and the binding of each provider. " +
			"A client device cannot call it.",
		Responses: map[string]*huma.Response{
			"200": {Description: "The voice"},
		},
		Errors: []int{http.StatusBadRequest, http.StatusUnauthorized, http.StatusForbidden, http.StatusNotFound},
	}, s.getVoice))
	route.Put("/agents/voices/{id}", apirouting.LegacyHumaController(huma.Operation{
		OperationID: "updateVoice",
		Summary:     "Update a voice",
		Description: "Changes the name and the description of the voice. The recordings and the provider " +
			"bindings do not change. A client device cannot call it.",
		Responses: map[string]*huma.Response{
			"200": {Description: "The updated voice"},
		},
		Errors: []int{http.StatusBadRequest, http.StatusUnauthorized, http.StatusForbidden,
			http.StatusNotFound, http.StatusConflict},
	}, s.updateVoice))
	route.Delete("/agents/voices/{id}", apirouting.LegacyHumaController(huma.Operation{
		OperationID: "deleteVoice",
		Summary:     "Delete a voice",
		Description: "Deletes the voice. The router also asks each provider that prepared the voice to remove it. " +
			"A client device cannot call it.",
		DefaultStatus: http.StatusNoContent,
		Responses: map[string]*huma.Response{
			"204": {Description: "The voice is deleted"},
		},
		Errors: []int{http.StatusBadRequest, http.StatusUnauthorized, http.StatusForbidden, http.StatusNotFound},
	}, s.deleteVoice))
	route.Post("/agents/voices/{id}/samples", apirouting.LegacyHumaController(huma.Operation{
		OperationID:     "addVoiceSample",
		MaxBodyBytes:    maxVoiceSampleBody,
		BodyReadTimeout: uploadReadTimeout,
		Summary:         "Add a recording to a voice",
		Description: "Adds a recording to the voice. It does not prepare the voice again. " +
			"A client device cannot call it.",
		DefaultStatus: http.StatusCreated,
		Responses: map[string]*huma.Response{
			"201": {Description: "The voice with the new recording"},
		},
		Errors: []int{http.StatusBadRequest, http.StatusUnauthorized, http.StatusForbidden, http.StatusNotFound},
	}, s.addVoiceSample))
	route.Post("/agents/voices/{id}/prepare", apirouting.LegacyHumaController(huma.Operation{
		OperationID: "prepareVoice",
		Summary:     "Prepare a voice",
		Description: "Sends the recordings to each text-to-speech provider, so a session can use the voice " +
			"by its name. Cartesia uses only the first recording. If the preparation with a provider fails, " +
			"the binding of that provider shows the error. The other providers are not affected. " +
			"A client device cannot call it.",
		Responses: map[string]*huma.Response{
			"200": {Description: "The voice with a binding for each provider"},
		},
		Errors: []int{http.StatusBadRequest, http.StatusUnauthorized, http.StatusForbidden, http.StatusNotFound},
	}, s.prepareVoice))
	route.Post("/agents/voices/{id}/preview", apirouting.LegacyHumaController(huma.Operation{
		OperationID: "previewVoice",
		Summary:     "Preview a voice",
		Description: "Speaks a short line in the voice through one provider, so you can hear the voice before " +
			"an agent uses it. The voice must be ready with that provider. A client device cannot call it.",
		Responses: map[string]*huma.Response{
			"200": {Description: "The spoken line"},
		},
		Errors: []int{http.StatusBadRequest, http.StatusUnauthorized, http.StatusForbidden, http.StatusNotFound},
	}, s.previewVoice))
	route.Get("/agents/voices/providers", apirouting.LegacyHumaController(huma.Operation{
		OperationID: "listVoiceProviders",
		Summary:     "List the voice providers",
		Description: "Lists the providers that this deployment can prepare a voice with. A client device " +
			"cannot call it.",
		Responses: map[string]*huma.Response{
			"200": {Description: "The providers, sorted by name"},
		},
		Errors: []int{http.StatusBadRequest, http.StatusUnauthorized, http.StatusForbidden},
	}, s.listVoiceProviders))
	route.Get("/agents/voices/library", apirouting.LegacyHumaController(huma.Operation{
		OperationID: "listLibraryVoices",
		Summary:     "List the library voices",
		Description: "Lists the voices in the voice library of each provider that has one, so you can find " +
			"the ID of a voice. A provider whose library the router cannot read now is in `unavailable`. " +
			"If the router can read no library, the response is a 503. A client device cannot call it.",
		Responses: map[string]*huma.Response{
			"200": {Description: "The voices, sorted by provider and then by name"},
		},
		Errors: []int{http.StatusBadRequest, http.StatusUnauthorized, http.StatusForbidden, http.StatusServiceUnavailable},
	}, s.listLibraryVoices))
	route.Get("/agents/voices/library/{provider}/{voice}/preview", apirouting.LegacyHumaController(huma.Operation{
		OperationID: "previewLibraryVoice",
		Summary:     "Preview a library voice",
		Description: "Returns a short sample of the voice from the provider. It uses no credits. " +
			"A client device cannot call it.",
		Responses: map[string]*huma.Response{
			"200": {Description: "The sample"},
		},
		Errors: []int{http.StatusBadRequest, http.StatusUnauthorized, http.StatusForbidden, http.StatusNotFound},
	}, s.previewLibraryVoice))
}

type listVoicesRequest struct{}

type listVoicesResponse struct {
	Body []Voice `nullable:"false"`
}

type createVoiceRequest struct {
	Body VoiceRequest
}

type createVoiceResponse struct {
	Body Voice
}

type getVoiceRequest struct {
	Id string `path:"id" doc:"The ID of the voice."`
}

type getVoiceResponse struct {
	Body Voice
}

type updateVoiceRequest struct {
	Id   string `path:"id" doc:"The ID of the voice."`
	Body VoiceRequest
}

type updateVoiceResponse struct {
	Body Voice
}

type deleteVoiceRequest struct {
	Id string `path:"id" doc:"The ID of the voice."`
}

type addVoiceSampleRequest struct {
	Id   string `path:"id" doc:"The ID of the voice."`
	Body VoiceSampleRequest
}

type addVoiceSampleResponse struct {
	Body Voice
}

type prepareVoiceRequest struct {
	Id   string `path:"id" doc:"The ID of the voice."`
	Body PrepareVoiceRequest
}

type prepareVoiceResponse struct {
	Body Voice
}

type previewVoiceRequest struct {
	Id   string `path:"id" doc:"The ID of the voice."`
	Body VoicePreviewRequest
}

type previewVoiceResponse struct {
	Body VoicePreview
}

type listVoiceProvidersRequest struct{}

type listVoiceProvidersResponse struct {
	Body VoiceProviders
}

type listLibraryVoicesRequest struct {
	Provider optionalParam[string] `query:"provider" doc:"The provider of the voices to list. By default, the router lists the voices of all providers."`
}

type listLibraryVoicesResponse struct {
	Body LibraryVoices
}

type previewLibraryVoiceRequest struct {
	Provider string `path:"provider" doc:"The provider of the voice."`
	Voice    string `path:"voice" doc:"The ID that the provider uses for the voice."`
}

type previewLibraryVoiceResponse struct {
	Body VoicePreview
}

// LibraryVoice A voice from the voice library of a provider.
type LibraryVoice struct {
	Accent      *string   `json:"accent,omitempty"`
	Description *string   `json:"description,omitempty"`
	Gender      *string   `json:"gender,omitempty"`
	Id          string    `json:"id" doc:"The ID that the provider uses for the voice. Use it as the value of the voice field."`
	Language    *string   `json:"language,omitempty"`
	Name        string    `json:"name"`
	Own         *bool     `json:"own,omitempty" doc:"If true, the voice is one of your own voices."`
	Preview     *bool     `json:"preview,omitempty" doc:"If true, the voice has a sample that you can hear."`
	Provider    string    `json:"provider"`
	Tags        *[]string `json:"tags,omitempty"`
}

func (*LibraryVoice) TransformSchema(_ huma.Registry, schema *huma.Schema) *huma.Schema {
	schema.Description = "A voice from the voice library of a provider."
	return schema
}

// LibraryVoices is the LibraryVoices schema.
type LibraryVoices struct {
	Providers   []string       `json:"providers" doc:"The providers that have a voice library. The list is in name order." nullable:"false"`
	Unavailable *[]string      `json:"unavailable,omitempty" doc:"The providers whose library the router cannot read now."`
	Voices      []LibraryVoice `json:"voices" nullable:"false"`
}

// PrepareVoiceRequest is the PrepareVoiceRequest schema.
type PrepareVoiceRequest struct {
	Providers *[]string `json:"providers,omitempty" doc:"The providers to prepare the voice with. By default, or with an empty list, the router uses all providers that can prepare a voice and that your policies allow."`
}

// VoiceBinding is the VoiceBinding schema.
type VoiceBinding struct {
	Error      *string           `json:"error,omitempty" doc:"The error. It is present if the preparation with this provider failed. error_code gives the cause."`
	ErrorCode  *string           `json:"error_code,omitempty" doc:"The code of the error. A caller can use it to select an action. It is a code of the error envelope, for example model_failed or insufficient_credits. The field is absent when error is absent. An older binding can have error and no error_code."`
	ExternalId *string           `json:"external_id,omitempty" doc:"The ID that the provider uses for the voice."`
	Provider   string            `json:"provider"`
	State      VoiceBindingState `json:"state" enum:"pending,ready,failed"`
	SyncedAt   *time.Time        `json:"synced_at,omitempty" doc:"The last time that the provider made the voice ready. It is absent until the voice is ready for the first time."`
	UpdatedAt  *time.Time        `json:"updated_at,omitempty"`
}

// VoiceBindingState is the VoiceBindingState schema.
type VoiceBindingState string

// Defines values for VoiceBindingState.
const (
	VoiceBindingStateFailed  VoiceBindingState = "failed"
	VoiceBindingStatePending VoiceBindingState = "pending"
	VoiceBindingStateReady   VoiceBindingState = "ready"
)

// Valid indicates whether the value is a known member of the VoiceBindingState enum.
func (e VoiceBindingState) Valid() bool {
	switch e {
	case VoiceBindingStateFailed:
		return true
	case VoiceBindingStatePending:
		return true
	case VoiceBindingStateReady:
		return true
	default:
		return false
	}
}

// VoicePreview is the VoicePreview schema.
type VoicePreview struct {
	Audio       []byte `json:"audio" doc:"The audio, base64 encoded." format:"byte" nullable:"false"`
	ContentType string `json:"content_type" example:"audio/mpeg"`
	Provider    string `json:"provider"`
}

// VoicePreviewRequest is the VoicePreviewRequest schema.
type VoicePreviewRequest struct {
	Provider string  `json:"provider" doc:"The provider that speaks the line."`
	Text     *string `json:"text,omitempty" doc:"The line to speak. By default, the voice speaks a short greeting. It must have 500 characters or fewer."`
}

// Resolve refuses a preview that names no provider.
func (r *VoicePreviewRequest) Resolve(_ huma.Context, prefix *huma.PathBuffer) []error {
	if strings.TrimSpace(r.Provider) == "" {
		return problems(invalid(prefix, "provider", "must not be empty", nil))
	}
	return nil
}

// VoiceProviders is the VoiceProviders schema.
type VoiceProviders struct {
	Providers []string `json:"providers" nullable:"false"`
}

// VoiceRequest is the VoiceRequest schema.
type VoiceRequest struct {
	Description *string `json:"description,omitempty" doc:"A note about the voice. The router sends the note to the providers when it prepares the voice. By default, the voice has no note."`
	Name        string  `json:"name" doc:"The name that an agent config uses to select the voice. It must be unique among your voices."`
}

// Resolve refuses a voice with no name.
func (r *VoiceRequest) Resolve(_ huma.Context, prefix *huma.PathBuffer) []error {
	return problems(blankProblem(prefix, "name", r.Name, "must not be empty"))
}

// VoiceSample is the VoiceSample schema.
type VoiceSample struct {
	Bytes       *int64    `json:"bytes,omitempty"`
	ContentType *string   `json:"content_type,omitempty"`
	CreatedAt   time.Time `json:"created_at"`
	Filename    *string   `json:"filename,omitempty"`
	Id          string    `json:"id"`
	Transcript  *string   `json:"transcript,omitempty"`
}

// VoiceSampleRequest is the VoiceSampleRequest schema.
type VoiceSampleRequest struct {
	Audio       []byte  `json:"audio" doc:"The recording, base64 encoded." format:"byte" nullable:"false"`
	ContentType *string `json:"content_type,omitempty"`
	Filename    *string `json:"filename,omitempty" doc:"The file name of the recording, with an extension. A provider uses the extension to find the audio format. Defaults to sample.wav."`
	Transcript  *string `json:"transcript,omitempty" doc:"The words that are spoken in the recording. Some providers make a more accurate voice with it."`
}

// Resolve refuses an empty recording.
func (r *VoiceSampleRequest) Resolve(_ huma.Context, prefix *huma.PathBuffer) []error {
	if len(r.Audio) == 0 {
		return problems(invalid(prefix, "audio", "must not be empty", nil))
	}
	return nil
}

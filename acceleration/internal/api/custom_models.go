package api

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"time"

	apirouting "github.com/GetStream/Vision-Agents/acceleration/internal/api/routing"
	"github.com/GetStream/Vision-Agents/acceleration/internal/egress"
	"github.com/GetStream/Vision-Agents/acceleration/internal/llmrouter"
	"github.com/GetStream/Vision-Agents/acceleration/internal/options"
	"github.com/GetStream/Vision-Agents/acceleration/internal/providerkeys"
	"github.com/GetStream/Vision-Agents/acceleration/internal/quote"
	"github.com/GetStream/Vision-Agents/acceleration/internal/routing"
	"github.com/GetStream/Vision-Agents/acceleration/internal/store"
	"github.com/danielgtaylor/huma/v2"
)

// errNoCustomModels is what the model paths say on a deployment without a database.
var errNoCustomModels = notConfigured("custom_models", "this deployment cannot store custom models")

// errNoModelKeys is a model given an api key on a deployment that could only store it in
// the clear.
var errNoModelKeys = notConfigured("model_keys", "this deployment cannot encrypt the api_key of a custom model")

// customModelNotFound is the error for a model that does not exist or that belongs to another customer.
func customModelNotFound(id string) APIError {
	return notFound(fmt.Sprintf("the custom model with ID %q does not exist", quote.Value(id)))
}

// errModelNameTaken is a create or a rename to a name another of the customer's models has.
var errModelNameTaken = APIError{
	Type: ErrorTypeConflict, Code: codeNameTaken,
	Message: "a custom model with this name already exists",
}.WithExceptionFields(map[string]string{"name": "a custom model with this name already exists"})

// listCustomModels returns a page of the calling customer's own models, newest first.
func (s *Server) listCustomModels(ctx context.Context, request *listCustomModelsRequest) (*listCustomModelsResponse, error) {
	customerID, ok := CustomerFrom(ctx)
	if !ok {
		return nil, errMissingCustomer
	}
	if s.store == nil {
		return nil, errNoCustomModels
	}

	after, err := decodeCursor[store.CustomModelPosition](request.Cursor.ptr())
	if err != nil {
		return nil, invalidRequest(err.Error())
	}
	limit := store.CustomModelLimit(value(request.Limit.ptr()))
	rows, err := s.store.CustomModels.Select(ctx, customerID, store.CustomModelFilter{Limit: limit, After: after})
	if err != nil {
		return nil, err
	}

	rows, more := page(rows, limit)
	listed := CustomModelPage{Items: make([]CustomModel, 0, len(rows)), HasMore: more}
	for _, row := range rows {
		listed.Items = append(listed.Items, toCustomModel(row))
	}
	if more {
		last := rows[len(rows)-1]
		listed.NextCursor = encodeCursor(store.CustomModelPosition{CreatedAt: last.CreatedAt, ID: last.ID})
	}
	return &listCustomModelsResponse{Body: listed}, nil
}

// createCustomModel stores a model the customer serves themselves.
func (s *Server) createCustomModel(ctx context.Context, request *createCustomModelRequest) (*createCustomModelResponse, error) {
	customerID, ok := CustomerFrom(ctx)
	if !ok {
		return nil, errMissingCustomer
	}
	if s.store == nil {
		return nil, errNoCustomModels
	}

	// The id is made here rather than by Insert, since a key sealed under the app's data key is
	// bound to it.
	model := store.CustomModel{ID: store.NewID(), CustomerID: customerID}
	if failure := s.fillCustomModel(ctx, &model, request.Body); failure != nil {
		return nil, failure
	}
	if err := s.store.CustomModels.Insert(ctx, &model); err != nil {
		return nil, storeFailure(err, errModelNameTaken)
	}
	return &createCustomModelResponse{Body: toCustomModel(model)}, nil
}

// getCustomModel returns one of the customer's models.
func (s *Server) getCustomModel(ctx context.Context, request *getCustomModelRequest) (*getCustomModelResponse, error) {
	customerID, ok := CustomerFrom(ctx)
	if !ok {
		return nil, errMissingCustomer
	}
	if s.store == nil {
		return nil, errNoCustomModels
	}

	model, err := s.store.CustomModels.Get(ctx, customerID, request.Id)
	if errors.Is(err, store.ErrNoCustomModel) {
		return nil, customModelNotFound(request.Id)
	}
	if err != nil {
		return nil, err
	}
	return &getCustomModelResponse{Body: toCustomModel(model)}, nil
}

// updateCustomModel replaces a model. An api key left out is kept.
func (s *Server) updateCustomModel(ctx context.Context, request *updateCustomModelRequest) (*updateCustomModelResponse, error) {
	customerID, ok := CustomerFrom(ctx)
	if !ok {
		return nil, errMissingCustomer
	}
	if s.store == nil {
		return nil, errNoCustomModels
	}

	model, err := s.store.CustomModels.Get(ctx, customerID, request.Id)
	if errors.Is(err, store.ErrNoCustomModel) {
		return nil, customModelNotFound(request.Id)
	}
	if err != nil {
		return nil, err
	}
	if failure := s.fillCustomModel(ctx, &model, request.Body); failure != nil {
		return nil, failure
	}
	if err := s.store.CustomModels.Update(ctx, &model); err != nil {
		if errors.Is(err, store.ErrNoCustomModel) {
			return nil, customModelNotFound(request.Id)
		}
		return nil, storeFailure(err, errModelNameTaken)
	}
	return &updateCustomModelResponse{Body: toCustomModel(model)}, nil
}

// deleteCustomModel forgets a model. Sessions naming it are refused from then on.
func (s *Server) deleteCustomModel(ctx context.Context, request *deleteCustomModelRequest) (*struct{}, error) {
	customerID, ok := CustomerFrom(ctx)
	if !ok {
		return nil, errMissingCustomer
	}
	if s.store == nil {
		return nil, errNoCustomModels
	}

	if err := s.store.CustomModels.Delete(ctx, customerID, request.Id); err != nil {
		if errors.Is(err, store.ErrNoCustomModel) {
			return nil, customModelNotFound(request.Id)
		}
		return nil, err
	}
	return nil, nil
}

// fillCustomModel writes a request over a model, checking what Huma's tags cannot: where
// the endpoint is, and what the data policy says.
func (s *Server) fillCustomModel(ctx context.Context, model *store.CustomModel, request CustomModelRequest) error {
	if failure := s.endpointComplaint(ctx, request.BaseUrl); failure != nil {
		return failure
	}
	handling := options.DataHandling{
		TrainsOnData: options.Claim(text(request.TrainsOnData)),
		Retention:    options.Retention(text(request.Retention)),
	}
	if (handling.TrainsOnData != "" || handling.Retention != "") && !handling.Valid() {
		return invalidRequest(`you must set both trains_on_data and retention: set trains_on_data to "yes", "no" or ` +
			`"unknown", and retention to "none" or a duration such as 30d`)
	}

	if request.ApiKey != nil {
		model.APIKeySealed, model.KEKVersion, model.DataKeyVersion = nil, 0, nil
		if *request.ApiKey != "" {
			if s.secrets == nil {
				return errNoModelKeys
			}
			if err := llmrouter.SealKey(ctx, s.secrets, s.dataKeys, model, *request.ApiKey); err != nil {
				return err
			}
		}
	}
	model.Name = request.Name
	model.BaseURL = request.BaseUrl
	model.Model = request.Model
	model.ContextWindow = value(request.ContextWindow)
	model.InputModalities = value(request.InputModalities)
	model.PerMillionInputTokens = value(request.PerMillionInputTokens)
	model.PerMillionOutputTokens = value(request.PerMillionOutputTokens)
	model.TrainsOnData = string(handling.TrainsOnData)
	model.Retention = string(handling.Retention)
	return nil
}

// endpointComplaint refuses an endpoint the router should not be dialing. A shared router
// only reaches public https addresses, so one tenant cannot point it at another's network;
// a self-hosted one that allows private endpoints takes any http or https URL.
func (s *Server) endpointComplaint(ctx context.Context, raw string) error {
	if !s.privateModels {
		// One answer for every refusal: egress's own errors tell a name that does not resolve
		// from one that resolves to a private address.
		if err := egress.ValidatePublicHTTPSURL(ctx, raw); err != nil {
			return invalidRequest("base_url must be a public https URL without userinfo, query or fragment")
		}
		return nil
	}
	parsed, err := url.Parse(raw)
	if err != nil || (parsed.Scheme != "http" && parsed.Scheme != "https") || parsed.Host == "" {
		return invalidRequest("base_url must be an http or https URL")
	}
	return nil
}

// toCustomModel renders a model for the wire. The api key never goes back out.
func toCustomModel(model store.CustomModel) CustomModel {
	return CustomModel{
		Id:                     model.ID,
		Name:                   model.Name,
		Target:                 routing.CustomProvider + "/" + model.Name,
		BaseUrl:                model.BaseURL,
		Model:                  model.Model,
		HasApiKey:              len(model.APIKeySealed) > 0,
		ContextWindow:          model.ContextWindow,
		InputModalities:        append([]string{}, model.InputModalities...),
		PerMillionInputTokens:  model.PerMillionInputTokens,
		PerMillionOutputTokens: model.PerMillionOutputTokens,
		TrainsOnData:           optional(model.TrainsOnData),
		Retention:              optional(model.Retention),
		CreatedAt:              model.CreatedAt,
		UpdatedAt:              model.UpdatedAt,
	}
}

// registerCustomModels declares the operations served in custom_models.go.
func (s *Server) registerCustomModels(route *apirouting.Router) {
	route.Get("/agents/models", apirouting.LegacyHumaController(huma.Operation{
		OperationID: "listCustomModels",
		Summary:     "List the custom models",
		Description: "Lists the language models that the calling customer serves, newest first. A client device cannot call it.",
		Responses: map[string]*huma.Response{
			"200": {Description: "The models of the customer, newest first"},
		},
		Errors: []int{http.StatusBadRequest, http.StatusUnauthorized, http.StatusForbidden},
	}, s.listCustomModels))
	route.Post("/agents/models", apirouting.LegacyHumaController(huma.Operation{
		OperationID: "createCustomModel",
		Summary:     "Create a custom model",
		Description: "Stores a model that the customer serves. The model has an endpoint that is compatible with " +
			"OpenAI chat completions, for example a fine-tuned model on Baseten, a vLLM or SGLang deployment, or a " +
			"provider that the router does not route. A router config or a session uses it as `custom/<name>`, and " +
			"the router calls it in the same way as the models that it routes. A shared router calls only public https endpoints. A client device cannot call it.",
		DefaultStatus: http.StatusCreated,
		Responses: map[string]*huma.Response{
			"201": {Description: "The stored model"},
		},
		Errors: []int{http.StatusBadRequest, http.StatusUnauthorized, http.StatusForbidden,
			http.StatusConflict, http.StatusNotImplemented},
	}, s.createCustomModel))
	route.Get("/agents/models/{id}", apirouting.LegacyHumaController(huma.Operation{
		OperationID: "getCustomModel",
		Summary:     "Get a custom model",
		Description: "Gets a custom model of the customer. A client device cannot call it.",
		Responses: map[string]*huma.Response{
			"200": {Description: "The model"},
		},
		Errors: []int{http.StatusBadRequest, http.StatusUnauthorized, http.StatusForbidden, http.StatusNotFound},
	}, s.getCustomModel))
	route.Put("/agents/models/{id}", apirouting.LegacyHumaController(huma.Operation{
		OperationID: "updateCustomModel",
		Summary:     "Replace a custom model",
		Description: "Replaces a custom model. A field that you do not set gets its default value, unless its " +
			"description says otherwise. After a rename, the configs that use the old name cannot use the model. " +
			"A client device cannot call it.",
		Responses: map[string]*huma.Response{
			"200": {Description: "The updated model"},
		},
		Errors: []int{http.StatusBadRequest, http.StatusUnauthorized, http.StatusForbidden,
			http.StatusNotFound, http.StatusConflict, http.StatusNotImplemented},
	}, s.updateCustomModel))
	route.Delete("/agents/models/{id}", apirouting.LegacyHumaController(huma.Operation{
		OperationID: "deleteCustomModel",
		Summary:     "Delete a custom model",
		Description: "Deletes a custom model. After this, the router refuses the sessions that use it. A client " +
			"device cannot call it.",
		DefaultStatus: http.StatusNoContent,
		Responses: map[string]*huma.Response{
			"204": {Description: "The model is deleted"},
		},
		Errors: []int{http.StatusBadRequest, http.StatusUnauthorized, http.StatusForbidden, http.StatusNotFound},
	}, s.deleteCustomModel))
}

type listCustomModelsRequest struct {
	Limit  optionalParam[int]    `query:"limit" doc:"The maximum number of models on a page. Defaults to 25." minimum:"1" maximum:"200"`
	Cursor optionalParam[string] "query:\"cursor\" doc:\"The `next_cursor` of the previous page. By default, the response has the first page.\""
}

type listCustomModelsResponse struct {
	Body CustomModelPage
}

type createCustomModelRequest struct {
	Body CustomModelRequest
}

type createCustomModelResponse struct {
	Body CustomModel
}

type getCustomModelRequest struct {
	Id string `path:"id" doc:"The ID of the custom model."`
}

type getCustomModelResponse struct {
	Body CustomModel
}

type updateCustomModelRequest struct {
	Id   string `path:"id" doc:"The ID of the custom model."`
	Body CustomModelRequest
}

type updateCustomModelResponse struct {
	Body CustomModel
}

type deleteCustomModelRequest struct {
	Id string `path:"id" doc:"The ID of the custom model."`
}

// CustomModelRequest is the CustomModelRequest schema.
type CustomModelRequest struct {
	Name                   string    "json:\"name\" doc:\"The name of the model. A config uses it as `custom/<name>`. It must be unique among the models of the customer.\" pattern:\"^[a-z0-9][a-z0-9._-]{0,63}$\" example:\"support-qwen\""
	BaseUrl                string    `json:"base_url" doc:"The root of the endpoint, up to and including /v1. The router posts chat completions under it." minLength:"1" example:"https://model-abc123.api.baseten.co/environments/production/sync/v1"`
	Model                  string    `json:"model" doc:"The model ID at the endpoint." minLength:"1" example:"Qwen/Qwen3.8-27B"`
	ApiKey                 *string   `json:"api_key,omitempty" doc:"The key that the router sends as a bearer token. The router stores it encrypted and never returns it. If you do not set it in an update, the stored value does not change. With an empty string, the router removes the stored key." writeOnly:"true"`
	ContextWindow          *int64    `json:"context_window,omitempty" doc:"The number of tokens that the model accepts. The router uses it to compact the conversation. It also uses it to limit the text of the files in the conversation and to keep the default reply limit of the model inside the context window. It is unknown by default." minimum:"0"`
	InputModalities        *[]string `json:"input_modalities,omitempty" doc:"The input types other than text that the model accepts, for example image."`
	PerMillionInputTokens  *float64  `json:"per_million_input_tokens,omitempty" doc:"The price of the host for one million input tokens, in USD. Usage uses it to show the cost of a conversation. Defaults to 0." minimum:"0"`
	PerMillionOutputTokens *float64  `json:"per_million_output_tokens,omitempty" doc:"The price of the host for one million output tokens, in USD. Defaults to 0." minimum:"0"`
	TrainsOnData           *string   `json:"trains_on_data,omitempty" doc:"Whether the host trains on the data. Set it together with retention. If you set neither, the router never routes a session with a data policy to this model." enum:"yes,no,unknown"`
	Retention              *string   `json:"retention,omitempty" doc:"The time that the host stores the data: none, or a duration such as 30d or 24h. Set it together with trains_on_data." example:"none"`
}

// Resolve refuses a key that no vendor issues, as a provider key is refused. An empty key
// removes the stored one, so it is not checked. The answer leaves the key out, since it is a
// secret.
func (r *CustomModelRequest) Resolve(_ huma.Context, prefix *huma.PathBuffer) []error {
	if r.ApiKey == nil || *r.ApiKey == "" || providerkeys.Valid(*r.ApiKey) {
		return nil
	}
	return problems(invalid(prefix, "api_key", "must have "+providerkeys.KeyShape, nil))
}

// CustomModel is the CustomModel schema.
type CustomModel struct {
	Id                     string    `json:"id"`
	Name                   string    `json:"name"`
	Target                 string    `json:"target" doc:"The name that a router config or a session uses for the model." example:"custom/support-qwen"`
	BaseUrl                string    `json:"base_url"`
	Model                  string    `json:"model"`
	HasApiKey              bool      `json:"has_api_key" doc:"If true, the model has a stored key. The response never contains the key."`
	ContextWindow          int64     `json:"context_window"`
	InputModalities        []string  `json:"input_modalities" nullable:"false"`
	PerMillionInputTokens  float64   `json:"per_million_input_tokens"`
	PerMillionOutputTokens float64   `json:"per_million_output_tokens"`
	TrainsOnData           *string   `json:"trains_on_data,omitempty"`
	Retention              *string   `json:"retention,omitempty"`
	CreatedAt              time.Time `json:"created_at"`
	UpdatedAt              time.Time `json:"updated_at"`
}

// CustomModelPage is the CustomModelPage schema.
type CustomModelPage struct {
	HasMore    bool          `json:"has_more"`
	Items      []CustomModel `json:"items" nullable:"false"`
	NextCursor *string       "json:\"next_cursor,omitempty\" doc:\"The cursor of the next page. Set it in `cursor`. It is absent on the last page.\""
}

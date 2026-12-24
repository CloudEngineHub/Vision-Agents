package humabind_test

import (
	"bytes"
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"slices"
	"testing"

	"github.com/danielgtaylor/huma/v2"
	"github.com/danielgtaylor/huma/v2/adapters/humachi"
	"github.com/go-chi/chi/v5"
	"github.com/stretchr/testify/suite"

	"github.com/GetStream/Vision-Agents/acceleration/internal/api/endpoint"
	"github.com/GetStream/Vision-Agents/acceleration/internal/api/humabind"
	"github.com/GetStream/Vision-Agents/acceleration/internal/api/routing/routingtest"
)

type HumabindSuite struct {
	suite.Suite
	router chi.Router
	api    *humabind.API
}

func TestHumabindSuite(t *testing.T) {
	suite.Run(t, new(HumabindSuite))
}

func (s *HumabindSuite) SetupTest() {
	s.router = chi.NewRouter()
	s.api = humabind.New(humachi.New(s.router, routingtest.Config()))
}

type sampleRequest struct {
	Name string `json:"name"`
}

type sampleResponse struct {
	ID   string `json:"id"`
	Name string `json:"name"`
}

type echoInput struct {
	Body sampleRequest
}

type echoOutput struct {
	Body sampleResponse
}

type bodyEchoController struct {
	spec endpoint.Spec
	err  error
}

func (c bodyEchoController) Spec() endpoint.Spec { return c.spec }

func (c bodyEchoController) Handle(_ context.Context, in *echoInput) (*echoOutput, error) {
	if c.err != nil {
		return nil, c.err
	}
	return &echoOutput{Body: sampleResponse{ID: "item-1", Name: in.Body.Name}}, nil
}

type pathInput struct {
	ID string `path:"id"`
}

type pathOutput struct {
	Body sampleResponse
}

type pathLookupController struct{}

func (pathLookupController) Spec() endpoint.Spec {
	return endpoint.Spec{
		Name:   "getItem",
		Status: http.StatusOK,
	}
}

func (pathLookupController) Handle(_ context.Context, in *pathInput) (*pathOutput, error) {
	return &pathOutput{Body: sampleResponse{ID: in.ID, Name: "found"}}, nil
}

func (s *HumabindSuite) TestBodyControllerDecodesRequestAndWritesStatusAndResponse() {
	humabind.Post(s.api, "/v1/items", bodyEchoController{
		spec: endpoint.Spec{
			Name:              "createItem",
			Summary:           "Create an item",
			Status:            http.StatusCreated,
			StatusDescription: "Item created",
			Access:            endpoint.AccessClientAccessible,
		},
	})

	req := httptest.NewRequest(http.MethodPost, "/v1/items", bytes.NewBufferString(`{"name":"alpha"}`))
	req.Header.Set("Content-Type", "application/json")
	rec := httptest.NewRecorder()
	s.router.ServeHTTP(rec, req)

	s.Equal(http.StatusCreated, rec.Code)
	var got sampleResponse
	s.Require().NoError(json.Unmarshal(rec.Body.Bytes(), &got))
	s.Equal(sampleResponse{ID: "item-1", Name: "alpha"}, got)
}

func (s *HumabindSuite) TestValidatorsRefuseInOrderBeforeTheController() {
	refuse := func(name string, failure error) humabind.ValidateFunc {
		return func(_ context.Context, input any) error {
			if sent := input.(*echoInput).Body.Name; sent == name || sent == "both" {
				return failure
			}
			return nil
		}
	}
	api := humabind.New(
		s.api.API,
		refuse("first", huma.Error403Forbidden("not yours")),
		refuse("second", huma.Error409Conflict("taken")),
	)
	humabind.Post(api, "/v1/items", bodyEchoController{
		spec: endpoint.Spec{
			Name:   "createItem",
			Status: http.StatusCreated,
		},
	})

	for name, status := range map[string]int{
		"first":  http.StatusForbidden,
		"second": http.StatusConflict,
		"both":   http.StatusForbidden,
		"alpha":  http.StatusCreated,
	} {
		req := httptest.NewRequest(http.MethodPost, "/v1/items", bytes.NewBufferString(`{"name":"`+name+`"}`))
		req.Header.Set("Content-Type", "application/json")
		rec := httptest.NewRecorder()
		s.router.ServeHTTP(rec, req)
		s.Equal(status, rec.Code, name)
	}
}

// echoes registers the echo controller on api at path.
func (s *HumabindSuite) echoes(api *humabind.API, path string) {
	humabind.Post(api, path, bodyEchoController{spec: endpoint.Spec{Name: "echo" + path, Status: http.StatusCreated}})
}

// refuses is a validator that answers failure to a request that sends one of names.
func (s *HumabindSuite) refuses(failure error, names ...string) humabind.ValidateFunc {
	return func(_ context.Context, input any) error {
		if slices.Contains(names, input.(*echoInput).Body.Name) {
			return failure
		}
		return nil
	}
}

// answers is the status a request that sends name is answered with at path.
func (s *HumabindSuite) answers(path, name string) int {
	req := httptest.NewRequest(http.MethodPost, path, bytes.NewBufferString(`{"name":"`+name+`"}`))
	req.Header.Set("Content-Type", "application/json")
	rec := httptest.NewRecorder()
	s.router.ServeHTTP(rec, req)
	return rec.Code
}

// A validator that ran before the API's own would answer a device's request before its server-side fields are checked.
func (s *HumabindSuite) TestValidatorsOfACopyRunInOrderAfterTheOnesOfTheAPI() {
	base := humabind.New(s.api.API, s.refuses(huma.Error403Forbidden("not yours"), "all"))
	s.echoes(base.With(
		s.refuses(huma.Error409Conflict("taken"), "all", "copy"),
		s.refuses(huma.Error410Gone("gone"), "all", "copy", "last"),
	), "/copy")

	s.Equal(http.StatusForbidden, s.answers("/copy", "all"))
	s.Equal(http.StatusConflict, s.answers("/copy", "copy"))
	s.Equal(http.StatusGone, s.answers("/copy", "last"))
	s.Equal(http.StatusCreated, s.answers("/copy", "alpha"))
}

// A validator that leaked would refuse the requests of another resource. Passing a slice with spare capacity into New
// would let a copy that shares its backing array overwrite a sibling's validator, or let caller mutations leak in.
// The base has five validators because slices.Clone of five leaves capacity for six. An append in With writes into
// that spare slot, so a second copy overwrites the first copy's validator. One validator leaves no spare capacity on
// 64-bit platforms, so the append would copy the slice and hide the leak.
func (s *HumabindSuite) TestValidatorsOfACopyRunOnlyForTheCopy() {
	shared := make([]humabind.ValidateFunc, 5, 8)
	for i := range shared {
		shared[i] = s.refuses(nil)
	}
	base := humabind.New(s.api.API, shared...)
	shared[0] = s.refuses(huma.Error403Forbidden("mutated"), "alpha")

	first := base.With(s.refuses(huma.Error409Conflict("taken"), "first"))
	second := base.With(s.refuses(huma.Error410Gone("gone"), "second"))
	s.echoes(base, "/original")
	s.echoes(first, "/first")
	s.echoes(second, "/second")

	for path, refused := range map[string]string{"/original": "", "/first": "first", "/second": "second"} {
		for name, status := range map[string]int{
			"alpha": http.StatusCreated, "first": http.StatusConflict, "second": http.StatusGone,
		} {
			if name != refused {
				status = http.StatusCreated
			}
			s.Equal(status, s.answers(path, name), "%s sent to %s", name, path)
		}
	}
}

// A copy that lost the API it wraps would register its operations where no request reaches them.
func (s *HumabindSuite) TestACopyRegistersOnTheSameAPI() {
	grouped := humabind.New(huma.NewGroup(s.api.API, "/v1"))

	humabind.Get(grouped.With(), "/items/{id}", pathLookupController{})

	s.NotNil(s.api.OpenAPI().Paths["/v1/items/{id}"])
}

// Catches a Require that lets a request through when its condition is false: a deployment without
// the layer would reach a controller whose session manager is nil, and the controller would fail on its first call to the manager.
func (s *HumabindSuite) TestRequireRefusesRequestsWhenConditionIsFalse() {
	s.echoes(s.api.With(humabind.Require(false, huma.Error400BadRequest("not configured"))), "/missing")

	req := httptest.NewRequest(http.MethodPost, "/missing", bytes.NewBufferString(`{"name":"alpha"}`))
	req.Header.Set("Content-Type", "application/json")
	rec := httptest.NewRecorder()
	s.router.ServeHTTP(rec, req)

	s.Equal(http.StatusBadRequest, rec.Code)
	s.Contains(rec.Body.String(), "not configured")
}

// Catches a Require that refuses every request, so a deployment with the layer answers nothing.
func (s *HumabindSuite) TestRequireAllowsRequestsWhenConditionIsTrue() {
	s.echoes(s.api.With(humabind.Require(true, huma.Error400BadRequest("not configured"))), "/present")

	s.Equal(http.StatusCreated, s.answers("/present", "alpha"))
}

func (s *HumabindSuite) TestBodyControllerRefusesMissingRequestBody() {
	humabind.Post(s.api, "/v1/items", bodyEchoController{
		spec: endpoint.Spec{
			Name:   "createItem",
			Status: http.StatusCreated,
		},
	})

	req := httptest.NewRequest(http.MethodPost, "/v1/items", nil)
	req.Header.Set("Content-Type", "application/json")
	rec := httptest.NewRecorder()
	s.router.ServeHTTP(rec, req)

	s.Equal(http.StatusBadRequest, rec.Code)
}

func (s *HumabindSuite) TestBodyControllerUsesWireDTOComponentsInOpenAPI() {
	humabind.Post(s.api, "/v1/items", bodyEchoController{
		spec: endpoint.Spec{
			Name:              "createItem",
			Status:            http.StatusCreated,
			StatusDescription: "Item created",
			Errors: map[int]string{
				http.StatusBadRequest: "",
				http.StatusConflict:   "An item with that name already exists",
			},
		},
	})

	op := s.api.OpenAPI().Paths["/v1/items"].Post
	s.Require().NotNil(op)
	s.Equal("createItem", op.OperationID)
	s.Equal("#/components/schemas/SampleRequest", op.RequestBody.Content["application/json"].Schema.Ref)
	s.Equal("Item created", op.Responses["201"].Description)
	s.Equal("#/components/schemas/SampleResponse", op.Responses["201"].Content["application/json"].Schema.Ref)
	s.Contains(op.Responses, "400")
	s.Equal("An item with that name already exists", op.Responses["409"].Description)
	s.Equal("#/components/schemas/ErrorResponse", op.Responses["409"].Content["application/json"].Schema.Ref)
}

func (s *HumabindSuite) TestAccessControlsClientAccessibleOpenAPIExtension() {
	humabind.Post(s.api, "/v1/server-only", bodyEchoController{
		spec: endpoint.Spec{
			Name:   "serverOnly",
			Access: endpoint.AccessServerOnly,
		},
	})
	humabind.Post(s.api, "/v1/client-ok", bodyEchoController{
		spec: endpoint.Spec{
			Name:   "clientAccessible",
			Access: endpoint.AccessClientAccessible,
		},
	})

	serverOp := s.api.OpenAPI().Paths["/v1/server-only"].Post
	s.NotContains(serverOp.Extensions, humabind.ClientAccessibleExtension)

	clientOp := s.api.OpenAPI().Paths["/v1/client-ok"].Post
	s.Equal(true, clientOp.Extensions[humabind.ClientAccessibleExtension])
}

func (s *HumabindSuite) TestUnknownAccessPanicsAtRegistration() {
	s.Panics(func() {
		humabind.Post(s.api, "/v1/bad", bodyEchoController{
			spec: endpoint.Spec{
				Name:   "badAccess",
				Access: endpoint.Access("bogus"),
			},
		})
	})
}

func (s *HumabindSuite) TestControllerErrorSetsHTTPStatus() {
	humabind.Post(s.api, "/v1/items", bodyEchoController{
		spec: endpoint.Spec{Name: "createItem", Status: http.StatusCreated},
		err:  huma.Error409Conflict("already exists"),
	})

	req := httptest.NewRequest(http.MethodPost, "/v1/items", bytes.NewBufferString(`{"name":"dup"}`))
	req.Header.Set("Content-Type", "application/json")
	rec := httptest.NewRecorder()
	s.router.ServeHTTP(rec, req)

	s.Equal(http.StatusConflict, rec.Code)
}

func (s *HumabindSuite) TestNonBodyControllerReceivesPathParametersDirectly() {
	humabind.Get(s.api, "/v1/items/{id}", pathLookupController{})

	req := httptest.NewRequest(http.MethodGet, "/v1/items/abc-123", nil)
	rec := httptest.NewRecorder()
	s.router.ServeHTTP(rec, req)

	s.Equal(http.StatusOK, rec.Code)
	var got sampleResponse
	s.Require().NoError(json.Unmarshal(rec.Body.Bytes(), &got))
	s.Equal(sampleResponse{ID: "abc-123", Name: "found"}, got)
}

func (s *HumabindSuite) TestGroupPrefixAppliesThroughWrappedAPI() {
	grouped := humabind.New(huma.NewGroup(s.api.API, "/v1"))
	humabind.Get(grouped, "/items/{id}", pathLookupController{})

	s.Require().NotNil(s.api.OpenAPI().Paths["/v1/items/{id}"])
	req := httptest.NewRequest(http.MethodGet, "/v1/items/abc-123", nil)
	rec := httptest.NewRecorder()
	s.router.ServeHTTP(rec, req)

	s.Equal(http.StatusOK, rec.Code)
	var got sampleResponse
	s.Require().NoError(json.Unmarshal(rec.Body.Bytes(), &got))
	s.Equal(sampleResponse{ID: "abc-123", Name: "found"}, got)
}

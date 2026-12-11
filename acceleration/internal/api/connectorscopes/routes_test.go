package connectorscopes

import (
	"bytes"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/danielgtaylor/huma/v2"
	"github.com/stretchr/testify/suite"

	"github.com/GetStream/Vision-Agents/acceleration/internal/api/deps"
	"github.com/GetStream/Vision-Agents/acceleration/internal/api/routing"
)

type RoutesSuite struct {
	suite.Suite
}

func TestRoutesSuite(t *testing.T) {
	suite.Run(t, new(RoutesSuite))
}

// A deployment without a database must refuse both operations before a controller reads the
// nil Store.
func (s *RoutesSuite) TestADeploymentWithoutADatabaseRefusesBothOperations() {
	cfg := huma.Config{
		OpenAPI: &huma.OpenAPI{
			OpenAPI:    "3.1.0",
			Info:       &huma.Info{Title: "test", Version: "0"},
			Components: &huma.Components{Schemas: huma.NewMapRegistry("#/components/schemas/", huma.DefaultSchemaNamer)},
		},
		Formats:       huma.DefaultFormats,
		DefaultFormat: "application/json",
	}
	r := routing.New(routing.WithOpenAPI(cfg))
	Register(r.Prefix("/v1/agents"), deps.Container{})

	for _, call := range []struct{ method, body string }{
		{http.MethodPut, `{"scopes":["chat:write"]}`},
		{http.MethodDelete, ""},
	} {
		request := httptest.NewRequest(call.method, "/v1/agents/connectors/slack/scopes", bytes.NewBufferString(call.body))
		if call.body != "" {
			request.Header.Set("Content-Type", "application/json")
		}
		recorder := httptest.NewRecorder()
		r.Handler().ServeHTTP(recorder, request)

		s.Equal(http.StatusBadRequest, recorder.Code, call.method)
		s.Contains(recorder.Body.String(), "this deployment cannot store connectors", call.method)
	}
}

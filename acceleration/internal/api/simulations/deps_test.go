package simulations

import (
	"bytes"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/stretchr/testify/suite"

	"github.com/GetStream/Vision-Agents/acceleration/internal/api/deps"
	"github.com/GetStream/Vision-Agents/acceleration/internal/api/routing"
	"github.com/GetStream/Vision-Agents/acceleration/internal/api/routing/routingtest"
	"github.com/GetStream/Vision-Agents/acceleration/internal/api/simulations/controller"
	"github.com/GetStream/Vision-Agents/acceleration/internal/simulation"
	"github.com/GetStream/Vision-Agents/acceleration/internal/store"
)

type DepsSuite struct {
	suite.Suite
}

func TestDepsSuite(t *testing.T) {
	suite.Run(t, new(DepsSuite))
}

// A deployment without a simulation runner still stores and reads simulations. A panic would break it.
func (s *DepsSuite) TestAnUnwiredRunnerIsNil() {
	s.Nil(Deps{}.Runner())
}

// A getter that answered nothing would disable running simulations on a deployment that has a runner.
func (s *DepsSuite) TestRunnerIsTheOneThatWasWired() {
	runner := new(simulation.Runner)

	s.Same(runner, NewDeps(deps.Container{}, runner).Runner())
}

// A deployment with no database must refuse simulation routes before reaching a controller that dereferences Store.
func (s *DepsSuite) TestRoutesRefuseRequestsWhenDatabaseIsMissing() {
	router := s.mount(Deps{})

	for _, call := range []struct {
		method, path, body string
	}{
		{http.MethodGet, "/v1/agents/simulations", ""},
		{http.MethodPost, "/v1/agents/simulations", `{"name":"orders","config_id":"cfg-1","scenario":"hi","assertion":"ok"}`},
		{http.MethodGet, "/v1/agents/simulations/sim-1", ""},
		{http.MethodPut, "/v1/agents/simulations/sim-1", `{"name":"orders","config_id":"cfg-1","scenario":"hi","assertion":"ok"}`},
		{http.MethodDelete, "/v1/agents/simulations/sim-1", ""},
		{http.MethodPost, "/v1/agents/simulations/sim-1/run", ""},
		{http.MethodGet, "/v1/agents/simulation-runs", ""},
		{http.MethodGet, "/v1/agents/simulation-runs/run-1", ""},
		{http.MethodPost, "/v1/agents/simulation-runs/run-1/cancel", ""},
	} {
		rec := s.send(router, call.method, call.path, call.body)
		s.Equal(http.StatusBadRequest, rec.Code, "%s %s", call.method, call.path)
		s.Contains(rec.Body.String(), controller.ErrNoSimulations.Message, "%s %s", call.method, call.path)
	}
}

// A deployment with a database but no runner must refuse run and cancel routes before reaching Runner.
func (s *DepsSuite) TestRunRoutesRefuseRequestsWhenRunnerIsMissing() {
	router := s.mount(NewDeps(deps.New(deps.Options{Store: new(store.Store)}), nil))

	for _, path := range []string{
		"/v1/agents/simulations/sim-1/run",
		"/v1/agents/simulation-runs/run-1/cancel",
	} {
		rec := s.send(router, http.MethodPost, path, "")
		s.Equal(http.StatusBadRequest, rec.Code, path)
		s.Contains(rec.Body.String(), controller.ErrCannotRunSimulations.Message, path)
	}
}

func (s *DepsSuite) mount(d Deps) http.Handler {
	r := routing.New(routing.WithOpenAPI(routingtest.Config()))
	Register(r.Prefix("/v1/agents"), d)
	return r.Handler()
}

func (s *DepsSuite) send(router http.Handler, method, path, body string) *httptest.ResponseRecorder {
	req := httptest.NewRequest(method, path, bytes.NewBufferString(body))
	if body != "" {
		req.Header.Set("Content-Type", "application/json")
	}
	rec := httptest.NewRecorder()
	router.ServeHTTP(rec, req)
	return rec
}

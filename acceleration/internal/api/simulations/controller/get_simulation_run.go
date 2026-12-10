package controller

import (
	"context"
	"net/http"

	"github.com/GetStream/Vision-Agents/acceleration/internal/api/apierr"
	"github.com/GetStream/Vision-Agents/acceleration/internal/api/endpoint"
	"github.com/GetStream/Vision-Agents/acceleration/internal/api/simulations/payload"
	"github.com/GetStream/Vision-Agents/acceleration/internal/store"
)

// GetSimulationRun returns one run and the conversations it had.
type GetSimulationRun struct {
	Deps Deps
}

var _ endpoint.Controller[*payload.GetSimulationRunInput, *payload.GetSimulationRunOutput] = GetSimulationRun{}

func (GetSimulationRun) Spec() endpoint.Spec {
	return endpoint.Spec{
		Name:              "getSimulationRun",
		Summary:           "Get a simulation run",
		Description:       "Returns a simulation run with its conversations. A client device cannot call it.",
		StatusDescription: "The run and its conversations",
		Errors: map[int]string{
			http.StatusBadRequest:   "",
			http.StatusUnauthorized: "",
			http.StatusForbidden:    "",
			http.StatusNotFound:     "",
		},
	}
}

func (c GetSimulationRun) Handle(ctx context.Context, in *payload.GetSimulationRunInput) (*payload.GetSimulationRunOutput, error) {
	identity, err := c.Deps.Identity(ctx)
	if err != nil {
		return nil, err
	}

	run, err := c.Deps.Store().SimulationRuns.Get(ctx, identity.AppID, in.Id)
	if err != nil {
		return nil, apierr.UnknownOr(err, store.ErrNoSimulationRun, simulationRunNotFound(in.Id))
	}
	cases, err := c.Deps.Store().SimulationCases.Select(ctx, run.ID)
	if err != nil {
		return nil, err
	}
	return &payload.GetSimulationRunOutput{Body: payload.SimulationRunFromStore(run, cases)}, nil
}

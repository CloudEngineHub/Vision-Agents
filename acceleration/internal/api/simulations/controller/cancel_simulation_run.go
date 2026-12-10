package controller

import (
	"context"
	"net/http"

	"github.com/GetStream/Vision-Agents/acceleration/internal/api/apierr"
	"github.com/GetStream/Vision-Agents/acceleration/internal/api/endpoint"
	"github.com/GetStream/Vision-Agents/acceleration/internal/api/simulations/payload"
	"github.com/GetStream/Vision-Agents/acceleration/internal/store"
)

// CancelSimulationRun stops a run, including the conversations already going.
type CancelSimulationRun struct {
	Deps Deps
}

var _ endpoint.Controller[*payload.CancelSimulationRunInput, *payload.CancelSimulationRunOutput] = CancelSimulationRun{}

func (CancelSimulationRun) Spec() endpoint.Spec {
	return endpoint.Spec{
		Name:    "cancelSimulationRun",
		Summary: "Cancel a simulation run",
		Description: "Stops a running simulation run and ends its conversations that are in progress. " +
			"A client device cannot call it.",
		StatusDescription: "The simulation run. It shows the state before the run stops.",
		Errors: map[int]string{
			http.StatusBadRequest:   "",
			http.StatusUnauthorized: "",
			http.StatusForbidden:    "",
			http.StatusNotFound:     "",
		},
	}
}

func (c CancelSimulationRun) Handle(ctx context.Context, in *payload.CancelSimulationRunInput) (*payload.CancelSimulationRunOutput, error) {
	identity, err := c.Deps.Identity(ctx)
	if err != nil {
		return nil, err
	}

	run, err := c.Deps.Runner().Cancel(ctx, identity.AppID, in.Id)
	if err != nil {
		return nil, apierr.UnknownOr(err, store.ErrNoSimulationRun, simulationRunNotFound(in.Id))
	}
	return &payload.CancelSimulationRunOutput{Body: payload.SimulationRunFromStore(run, nil)}, nil
}

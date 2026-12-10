package controller

import (
	"context"
	"net/http"

	"github.com/GetStream/Vision-Agents/acceleration/internal/api/apierr"
	"github.com/GetStream/Vision-Agents/acceleration/internal/api/endpoint"
	"github.com/GetStream/Vision-Agents/acceleration/internal/api/simulations/payload"
	"github.com/GetStream/Vision-Agents/acceleration/internal/store"
)

// GetSimulation returns one simulation.
type GetSimulation struct {
	Deps Deps
}

var _ endpoint.Controller[*payload.GetSimulationInput, *payload.GetSimulationOutput] = GetSimulation{}

func (GetSimulation) Spec() endpoint.Spec {
	return endpoint.Spec{
		Name:              "getSimulation",
		Summary:           "Get a simulation",
		Description:       "Returns a simulation of the customer. A client device cannot call it.",
		StatusDescription: "The simulation",
		Errors: map[int]string{
			http.StatusBadRequest:   "",
			http.StatusUnauthorized: "",
			http.StatusForbidden:    "",
			http.StatusNotFound:     "",
		},
	}
}

func (c GetSimulation) Handle(ctx context.Context, in *payload.GetSimulationInput) (*payload.GetSimulationOutput, error) {
	identity, err := c.Deps.Identity(ctx)
	if err != nil {
		return nil, err
	}

	simulation, err := c.Deps.Store().Simulations.Get(ctx, identity.AppID, in.Id)
	if err != nil {
		return nil, apierr.UnknownOr(err, store.ErrNoSimulation, simulationNotFound(in.Id))
	}
	return &payload.GetSimulationOutput{Body: payload.SimulationFromStore(simulation)}, nil
}

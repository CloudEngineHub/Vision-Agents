package controller

import (
	"context"
	"net/http"

	"github.com/GetStream/Vision-Agents/acceleration/internal/api/apierr"
	"github.com/GetStream/Vision-Agents/acceleration/internal/api/endpoint"
	"github.com/GetStream/Vision-Agents/acceleration/internal/api/simulations/payload"
	"github.com/GetStream/Vision-Agents/acceleration/internal/store"
)

// DeleteSimulation stops a simulation being runnable. The runs that named it are kept.
type DeleteSimulation struct {
	Deps Deps
}

var _ endpoint.Controller[*payload.DeleteSimulationInput, *payload.DeleteSimulationOutput] = DeleteSimulation{}

func (DeleteSimulation) Spec() endpoint.Spec {
	return endpoint.Spec{
		Name:              "deleteSimulation",
		Summary:           "Delete a simulation",
		Description:       "Deletes a simulation. The router does not delete the runs of the simulation. A client device cannot call it.",
		Status:            http.StatusNoContent,
		StatusDescription: "The simulation was deleted",
		Errors: map[int]string{
			http.StatusBadRequest:   "",
			http.StatusUnauthorized: "",
			http.StatusForbidden:    "",
			http.StatusNotFound:     "",
		},
	}
}

func (c DeleteSimulation) Handle(ctx context.Context, in *payload.DeleteSimulationInput) (*payload.DeleteSimulationOutput, error) {
	identity, err := c.Deps.Identity(ctx)
	if err != nil {
		return nil, err
	}

	if err := c.Deps.Store().Simulations.Delete(ctx, identity.AppID, in.Id); err != nil {
		return nil, apierr.UnknownOr(err, store.ErrNoSimulation, simulationNotFound(in.Id))
	}
	return nil, nil
}

package controller

import (
	"context"
	"net/http"

	"github.com/GetStream/Vision-Agents/acceleration/internal/api/endpoint"
	"github.com/GetStream/Vision-Agents/acceleration/internal/api/simulations/payload"
)

// CreateSimulation writes down a conversation to have with an agent.
type CreateSimulation struct {
	Deps Deps
}

var _ endpoint.Controller[*payload.CreateSimulationInput, *payload.CreateSimulationOutput] = CreateSimulation{}

func (CreateSimulation) Spec() endpoint.Spec {
	return endpoint.Spec{
		Name:    "createSimulation",
		Summary: "Create a simulation",
		Description: "Creates a simulation: a scenario for a conversation with an agent, and an assertion that must be true at the end. " +
			"A model plays the caller from the scenario and replies to what the agent says. " +
			"This operation does not start a run. A client device cannot call it.",
		Status:            http.StatusCreated,
		StatusDescription: "The simulation",
		Errors: map[int]string{
			http.StatusBadRequest:   "",
			http.StatusUnauthorized: "",
			http.StatusForbidden:    "",
			http.StatusNotFound:     "",
		},
	}
}

func (c CreateSimulation) Handle(ctx context.Context, in *payload.CreateSimulationInput) (*payload.CreateSimulationOutput, error) {
	identity, err := c.Deps.Identity(ctx)
	if err != nil {
		return nil, err
	}
	simulation := in.Body.Stored(identity.AppID)
	if failure := complaint(ctx, c.Deps.Store(), identity.AppID, simulation); failure != nil {
		return nil, failure
	}
	if err := c.Deps.Store().Simulations.Insert(ctx, &simulation); err != nil {
		return nil, err
	}
	return &payload.CreateSimulationOutput{Body: payload.SimulationFromStore(simulation)}, nil
}

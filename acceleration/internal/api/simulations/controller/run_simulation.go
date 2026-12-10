package controller

import (
	"context"
	"errors"
	"net/http"

	"github.com/GetStream/Vision-Agents/acceleration/internal/api/apierr"
	"github.com/GetStream/Vision-Agents/acceleration/internal/api/endpoint"
	"github.com/GetStream/Vision-Agents/acceleration/internal/api/simulations/payload"
	"github.com/GetStream/Vision-Agents/acceleration/internal/quote"
	"github.com/GetStream/Vision-Agents/acceleration/internal/simulation"
	"github.com/GetStream/Vision-Agents/acceleration/internal/store"
)

// RunSimulation has the conversations. It returns once the run is written rather than once
// it is over.
type RunSimulation struct {
	Deps Deps
}

var _ endpoint.Controller[*payload.RunSimulationInput, *payload.RunSimulationOutput] = RunSimulation{}

func (RunSimulation) Spec() endpoint.Spec {
	return endpoint.Spec{
		Name:    "runSimulation",
		Summary: "Run a simulation",
		Description: "Starts a run of the simulation, with one conversation for each wording of the scenario. " +
			"The response comes when the router stores the run, before the conversations end: " +
			"get the run to see its progress. " +
			"If the router runs the maximum number of simulation runs now, the response is a 429. " +
			"A client device cannot call it.",
		Status:            http.StatusAccepted,
		StatusDescription: "The run started",
		Errors: map[int]string{
			http.StatusBadRequest:         "",
			http.StatusUnauthorized:       "",
			http.StatusForbidden:          "",
			http.StatusNotFound:           "",
			http.StatusTooManyRequests:    "",
			http.StatusServiceUnavailable: "",
		},
	}
}

func (c RunSimulation) Handle(ctx context.Context, in *payload.RunSimulationInput) (*payload.RunSimulationOutput, error) {
	identity, err := c.Deps.Identity(ctx)
	if err != nil {
		return nil, err
	}

	stored, err := c.Deps.Store().Simulations.Get(ctx, identity.AppID, in.Id)
	if err != nil {
		return nil, apierr.UnknownOr(err, store.ErrNoSimulation, simulationNotFound(in.Id))
	}
	run, err := c.Deps.Runner().Start(ctx, identity.AppID, in.Id)
	switch {
	case errors.Is(err, store.ErrNoAgentConfig):
		return nil, apierr.AgentConfigNotFound(quote.Value(stored.ConfigID))
	case errors.Is(err, simulation.ErrNoAudio):
		return nil, ErrNoAudioSimulations
	case errors.Is(err, simulation.ErrBusy):
		return nil, ErrSimulationsBusy
	case errors.Is(err, simulation.ErrClosed):
		return nil, ErrSimulationsClosed
	case err != nil:
		return nil, apierr.UnknownOr(err, store.ErrNoSimulation, simulationNotFound(in.Id))
	}
	return &payload.RunSimulationOutput{Body: payload.SimulationRunFromStore(run, nil)}, nil
}

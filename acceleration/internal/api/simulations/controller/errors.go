package controller

import (
	"fmt"

	"github.com/GetStream/Vision-Agents/acceleration/internal/api/apierr"
	"github.com/GetStream/Vision-Agents/acceleration/internal/quote"
)

// What the simulation paths say on a deployment that cannot run one. Writing a simulation
// down only needs a database; having the conversations needs an agent to talk to and a
// model to play the caller and judge them.
var (
	ErrNoSimulations        = apierr.NotConfigured("simulations", "this deployment cannot store simulations")
	ErrCannotRunSimulations = apierr.NotConfigured("simulations", "this deployment cannot run simulations")
	ErrNoAudioSimulations   = apierr.NotConfigured("audio_simulations", "this deployment cannot run audio simulations")
	ErrSimulationsBusy      = apierr.RateLimited("the router runs the maximum number of simulation runs now: try again later")
	ErrSimulationsClosed    = apierr.Unavailable("the router is stopping: try again")
)

func simulationNotFound(id string) apierr.APIError {
	return apierr.NotFound(fmt.Sprintf("the simulation with ID %q does not exist", quote.Value(id)))
}

func simulationRunNotFound(id string) apierr.APIError {
	return apierr.NotFound(fmt.Sprintf("the simulation run with ID %q does not exist", quote.Value(id)))
}

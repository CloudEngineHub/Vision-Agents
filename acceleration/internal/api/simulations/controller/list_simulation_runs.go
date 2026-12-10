package controller

import (
	"context"
	"net/http"

	"github.com/GetStream/Vision-Agents/acceleration/internal/api/endpoint"
	"github.com/GetStream/Vision-Agents/acceleration/internal/api/simulations/payload"
	"github.com/GetStream/Vision-Agents/acceleration/internal/store"
)

// ListSimulationRuns returns what the simulations have come to, newest first.
type ListSimulationRuns struct {
	Deps Deps
}

var _ endpoint.Controller[*payload.ListSimulationRunsInput, *payload.ListSimulationRunsOutput] = ListSimulationRuns{}

func (ListSimulationRuns) Spec() endpoint.Spec {
	return endpoint.Spec{
		Name:    "listSimulationRuns",
		Summary: "List the simulation runs",
		Description: "Lists the simulation runs of the customer, the newest first, without their conversations. " +
			"A client device cannot call it.",
		StatusDescription: "The runs, the newest first",
		Errors: map[int]string{
			http.StatusBadRequest:   "",
			http.StatusUnauthorized: "",
			http.StatusForbidden:    "",
		},
	}
}

func (c ListSimulationRuns) Handle(ctx context.Context, in *payload.ListSimulationRunsInput) (*payload.ListSimulationRunsOutput, error) {
	identity, err := c.Deps.Identity(ctx)
	if err != nil {
		return nil, err
	}

	filter := store.SimulationRunFilter{}
	if id := in.SimulationId.Ptr(); id != nil {
		filter.SimulationID = *id
	}
	if limit := in.Limit.Ptr(); limit != nil {
		filter.Limit = *limit
	}
	if state := in.State.Ptr(); state != nil {
		filter.State = string(*state)
	}

	stored, err := c.Deps.Store().SimulationRuns.Select(ctx, identity.AppID, filter)
	if err != nil {
		return nil, err
	}

	// The conversations are left out of a list: a log of fifty runs is not fifty
	// transcripts, and the one being read is asked for by itself.
	listed := make([]payload.SimulationRun, 0, len(stored))
	for _, run := range stored {
		listed = append(listed, payload.SimulationRunFromStore(run, nil))
	}
	return &payload.ListSimulationRunsOutput{Body: listed}, nil
}

package controller

import (
	"context"

	"github.com/GetStream/Vision-Agents/acceleration/internal/api/apierr"
	"github.com/GetStream/Vision-Agents/acceleration/internal/quote"
	"github.com/GetStream/Vision-Agents/acceleration/internal/store"
)

// complaint checks the one thing about a simulation that only the store can tell: that the agent
// config it runs against exists. It runs when the simulation is saved, so a missing agent is
// reported then and not in every conversation that later tries to run it.
func complaint(ctx context.Context, stored *store.Store, customerID string, simulation store.Simulation) error {
	if _, err := stored.AgentConfigs.Get(ctx, customerID, simulation.ConfigID); err != nil {
		return apierr.UnknownOr(err, store.ErrNoAgentConfig, apierr.AgentConfigNotFound(quote.Value(simulation.ConfigID)))
	}
	return nil
}

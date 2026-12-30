package controller

import (
	"context"
	"errors"
	"net/http"

	"github.com/GetStream/Vision-Agents/acceleration/internal/api/agentmoderation/payload"
	"github.com/GetStream/Vision-Agents/acceleration/internal/api/apierr"
	"github.com/GetStream/Vision-Agents/acceleration/internal/api/endpoint"
	"github.com/GetStream/Vision-Agents/acceleration/internal/moderator"
	"github.com/GetStream/Vision-Agents/acceleration/internal/quote"
	"github.com/GetStream/Vision-Agents/acceleration/internal/store"
)

// GetStatus reports whether Stream Moderation actively evaluates text for an agent config.
type GetStatus struct {
	Deps Deps
}

var _ endpoint.Controller[*payload.GetStatusInput, *payload.GetStatusOutput] = GetStatus{}

func (GetStatus) Spec() endpoint.Spec {
	return endpoint.Spec{
		Name:    "getAgentModerationStatus",
		Summary: "Get Stream Moderation status for an agent config",
		Description: "Reports whether Stream Moderation actively evaluates text for the agent config, which policy " +
			"and text engines apply, and any warnings about the setup. A client device cannot call it.",
		StatusDescription: "The Stream Moderation status of the agent config",
		Errors: map[int]string{
			http.StatusBadRequest:         "",
			http.StatusUnauthorized:       "",
			http.StatusForbidden:          "",
			http.StatusNotFound:           "",
			http.StatusServiceUnavailable: "",
		},
	}
}

func (c GetStatus) Handle(ctx context.Context, in *payload.GetStatusInput) (*payload.GetStatusOutput, error) {
	identity, err := c.Deps.Identity(ctx)
	if err != nil {
		return nil, err
	}
	config, err := c.Deps.Store().AgentConfigs.Get(ctx, identity.AppID, in.ID)
	if errors.Is(err, store.ErrNoAgentConfig) {
		return nil, apierr.AgentConfigNotFound(quote.Value(in.ID))
	}
	if err != nil {
		return nil, err
	}
	status, err := moderator.Inspect(ctx, c.Deps.Stream(), identity.AppID, config.Moderation)
	if err != nil {
		c.Deps.Logger().WarnContext(ctx, "could not inspect Stream Moderation status",
			"app_id", identity.AppID, "config_id", config.ID, "error", err)
		return nil, errModerationUnavailable
	}
	return &payload.GetStatusOutput{Body: payload.FromStatus(status)}, nil
}

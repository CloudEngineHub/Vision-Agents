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

// Test runs a synchronous Stream Moderation test check against the agent config's chat:agent policy.
type Test struct {
	Deps Deps
}

var _ endpoint.Controller[*payload.TestInput, *payload.TestOutput] = Test{}

func (Test) Spec() endpoint.Spec {
	return endpoint.Spec{
		Name:    "testAgentModeration",
		Summary: "Test Stream Moderation for an agent config",
		Description: "Runs a synchronous test-mode Stream Moderation check against the chat:agent policy of your " +
			"Stream app and returns the recommended action and triggered labels. A client device cannot call it.",
		StatusDescription: "The result of the Stream Moderation test check",
		Errors: map[int]string{
			http.StatusBadRequest:         "",
			http.StatusUnauthorized:       "",
			http.StatusForbidden:          "",
			http.StatusNotFound:           "",
			http.StatusServiceUnavailable: "",
		},
	}
}

func (c Test) Handle(ctx context.Context, in *payload.TestInput) (*payload.TestOutput, error) {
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
	var text string
	if in.Body.Text != nil {
		text = *in.Body.Text
	}
	result, err := moderator.Test(ctx, c.Deps.Stream(), identity.AppID, config.Moderation, text)
	if err != nil {
		c.Deps.Logger().WarnContext(ctx, "could not run Stream Moderation test check",
			"app_id", identity.AppID, "config_id", config.ID, "error", err)
		return nil, errModerationUnavailable
	}
	return &payload.TestOutput{Body: payload.FromTestResult(result)}, nil
}

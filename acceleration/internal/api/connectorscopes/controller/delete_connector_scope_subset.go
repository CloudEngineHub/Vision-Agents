package controller

import (
	"context"
	"net/http"

	"github.com/GetStream/Vision-Agents/acceleration/internal/api/apierr"
	"github.com/GetStream/Vision-Agents/acceleration/internal/api/connectorscopes/payload"
	"github.com/GetStream/Vision-Agents/acceleration/internal/api/endpoint"
	"github.com/GetStream/Vision-Agents/acceleration/internal/quote"
	"github.com/GetStream/Vision-Agents/acceleration/internal/store"
)

// DeleteConnectorScopeSubset removes the app's subset, so its users are asked for every scope
// again.
type DeleteConnectorScopeSubset struct {
	Deps Deps
}

var _ endpoint.Controller[*payload.DeleteConnectorScopeSubsetInput, *payload.DeleteConnectorScopeSubsetOutput] = DeleteConnectorScopeSubset{}

func (DeleteConnectorScopeSubset) Spec() endpoint.Spec {
	return endpoint.Spec{
		Name:    "deleteConnectorScopeSubset",
		Summary: "Reset the scopes that a connector asks for",
		Description: "Removes the scopes that PUT /v1/agents/connectors/{id}/scopes set. A consent asks for all the scopes " +
			"of the connector again. A connection keeps its grant until the user connects again. A client device cannot call it.",
		Status:            http.StatusNoContent,
		StatusDescription: "A consent asks for all the scopes",
		Errors: map[int]string{
			http.StatusBadRequest:   "",
			http.StatusUnauthorized: "",
			http.StatusForbidden:    "",
			http.StatusNotFound:     "",
		},
	}
}

func (c DeleteConnectorScopeSubset) Handle(ctx context.Context, in *payload.DeleteConnectorScopeSubsetInput) (*payload.DeleteConnectorScopeSubsetOutput, error) {
	identity, err := c.Deps.Identity(ctx)
	if err != nil {
		return nil, err
	}
	definition, err := c.Deps.Store().ConnectorDefinitions.Latest(ctx, identity.AppID, in.ID)
	if err != nil {
		return nil, apierr.UnknownOr(err, store.ErrNoConnectorDefinition, apierr.ConnectorNotFound(quote.Value(in.ID)))
	}
	if err := c.Deps.Store().ConnectorScopeSubsets.Delete(ctx, identity.AppID, definition.ID); err != nil {
		return nil, err
	}
	return nil, nil
}

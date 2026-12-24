package controller

import (
	"context"
	"fmt"
	"net/http"
	"slices"

	"github.com/GetStream/Vision-Agents/acceleration/internal/api/apierr"
	"github.com/GetStream/Vision-Agents/acceleration/internal/api/connectorscopes/payload"
	"github.com/GetStream/Vision-Agents/acceleration/internal/api/endpoint"
	"github.com/GetStream/Vision-Agents/acceleration/internal/api/validation/field"
	"github.com/GetStream/Vision-Agents/acceleration/internal/quote"
	"github.com/GetStream/Vision-Agents/acceleration/internal/store"
)

// scopesField is the name of the body field that holds the scopes.
const scopesField = "scopes"

// SetConnectorScopeSubset stores the scopes an app asks its users for at a connector.
type SetConnectorScopeSubset struct {
	Deps Deps
}

var _ endpoint.Controller[*payload.SetConnectorScopeSubsetInput, *payload.SetConnectorScopeSubsetOutput] = SetConnectorScopeSubset{}

func (SetConnectorScopeSubset) Spec() endpoint.Spec {
	return endpoint.Spec{
		Name:    "setConnectorScopeSubset",
		Summary: "Set the scopes that a connector asks for",
		Description: "Sets the scopes that a consent at the connector asks each user for. By default, a consent asks for all the " +
			"scopes of the connector. A connection gets only the tools whose scopes are in this list and in its grant. " +
			"A connection keeps its grant until the user connects again. If scopes_narrowable of the connector is false, " +
			"or a scope is not a scope of the connector, the response is a 400. A client device cannot call it.",
		StatusDescription: "The scopes that a consent asks for",
		Errors: map[int]string{
			http.StatusBadRequest:   "",
			http.StatusUnauthorized: "",
			http.StatusForbidden:    "",
			http.StatusNotFound:     "",
		},
	}
}

func (c SetConnectorScopeSubset) Handle(ctx context.Context, in *payload.SetConnectorScopeSubsetInput) (*payload.SetConnectorScopeSubsetOutput, error) {
	identity, err := c.Deps.Identity(ctx)
	if err != nil {
		return nil, err
	}
	definition, err := c.Deps.Store().ConnectorDefinitions.Latest(ctx, identity.AppID, in.ID)
	if err != nil {
		return nil, apierr.UnknownOr(err, store.ErrNoConnectorDefinition, apierr.ConnectorNotFound(quote.Value(in.ID)))
	}
	scopes := definition.Manifest.Scopes
	if !scopes.Narrowable {
		return nil, apierr.BodyFieldRefused(field.Invalid(scopesField, fmt.Sprintf("the connector with ID %q does not take a subset of its scopes",
			quote.Value(in.ID)), nil), scopesField)
	}
	for i, scope := range in.Body.Scopes {
		if !slices.Contains(scopes.List, scope) {
			return nil, apierr.BodyFieldRefused(field.Invalid(fmt.Sprintf("scopes[%d]", i),
				"must be a scope that the connector lists", scope), fmt.Sprintf("scopes.%d", i))
		}
	}
	// The scopes are stored in the connector's order, so a consent lists them as the full list
	// does.
	subset := &store.ConnectorScopeSubset{CustomerID: identity.AppID, ConnectorID: definition.ID,
		Scopes: scopes.Narrowed(in.Body.Scopes).List}
	if err := c.Deps.Store().ConnectorScopeSubsets.Upsert(ctx, subset); err != nil {
		return nil, err
	}
	return &payload.SetConnectorScopeSubsetOutput{Body: payload.ConnectorScopeSubset{Scopes: subset.Scopes}}, nil
}

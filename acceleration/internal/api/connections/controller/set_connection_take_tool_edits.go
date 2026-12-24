package controller

import (
	"context"
	"errors"
	"fmt"
	"net/http"

	"github.com/GetStream/Vision-Agents/acceleration/internal/api/apierr"
	"github.com/GetStream/Vision-Agents/acceleration/internal/api/connections/payload"
	"github.com/GetStream/Vision-Agents/acceleration/internal/api/endpoint"
	"github.com/GetStream/Vision-Agents/acceleration/internal/api/validation/field"
	"github.com/GetStream/Vision-Agents/acceleration/internal/quote"
	"github.com/GetStream/Vision-Agents/acceleration/internal/store"
)

// takeToolEditsField is the name of the body field that holds the setting.
const takeToolEditsField = "take_tool_edits"

// SetConnectionTakeToolEdits turns on or off the tool edits that a custom connection takes
// without an approval.
type SetConnectionTakeToolEdits struct {
	Deps Deps
}

var _ endpoint.Controller[*payload.SetConnectionTakeToolEditsInput, *payload.SetConnectionTakeToolEditsOutput] = SetConnectionTakeToolEdits{}

func (SetConnectionTakeToolEdits) Spec() endpoint.Spec {
	return endpoint.Spec{
		Name:    "setConnectionTakeToolEdits",
		Summary: "Set whether a connection takes tool edits",
		Description: "Sets whether a connection of a custom connector takes tool edits with no approval. " +
			"An edit is a tool or the instructions that the MCP server changed. " +
			"If take_tool_edits is true, the next validate or session uses a changed tool or changed instructions, " +
			"and nobody checks the change first. A validate takes a changed tool that the connection pinned even if an agent config sets its " +
			"schema_digest, but a session does not use that tool until you save the config with the new digest. " +
			"A server that someone else controls, or that is hacked, can then give your agents new instructions " +
			"or parameters. A tool marked read-only (read_only, read_only_tools) is used after an edit too, " +
			"which matters when the agent also has a sensitive connector. Each change that the router takes is in the " +
			"connector audit as tool_edit_taken. If the connection uses a built-in connector, the response is a 400. " +
			"If the caller cannot read the connection, the response is a 404. A client device cannot call it.",
		StatusDescription: "The connection",
		Errors: map[int]string{
			http.StatusBadRequest:   "",
			http.StatusUnauthorized: "",
			http.StatusForbidden:    "",
			http.StatusNotFound:     "",
		},
	}
}

func (c SetConnectionTakeToolEdits) Handle(ctx context.Context, in *payload.SetConnectionTakeToolEditsInput) (*payload.SetConnectionTakeToolEditsOutput, error) {
	identity, err := c.Deps.Identity(ctx)
	if err != nil {
		return nil, err
	}
	connection, err := ReachableConnection(ctx, c.Deps.Store(), identity, in.ID)
	if err != nil {
		return nil, err
	}
	// Validate and sessions take only a custom connector's edits, so a built-in connection never uses the setting.
	if !connection.IsCustom() {
		refused := field.Invalid(takeToolEditsField,
			fmt.Sprintf("the built-in connector with ID %q does not take tool edits", quote.Value(connection.ConnectorID)), nil)
		return nil, apierr.BodyFieldRefused(refused, takeToolEditsField)
	}
	connection, err = c.Deps.Store().ConnectorConnections.SetTakeToolEdits(ctx, connection.CustomerID, connection.ID, in.Body.TakeToolEdits)
	if errors.Is(err, store.ErrNoConnectorConnection) {
		return nil, apierr.ConnectionNotFound(quote.Value(in.ID))
	}
	if err != nil {
		return nil, err
	}
	shown, err := ReadConnection(ctx, c.Deps.Store(), connection)
	if err != nil {
		return nil, err
	}
	return &payload.SetConnectionTakeToolEditsOutput{Body: shown}, nil
}

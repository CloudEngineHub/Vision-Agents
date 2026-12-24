package api

import (
	"context"
	"errors"
	"fmt"
	"maps"
	"net/http"
	"slices"
	"strings"

	"github.com/danielgtaylor/huma/v2"

	apirouting "github.com/GetStream/Vision-Agents/acceleration/internal/api/routing"
	"github.com/GetStream/Vision-Agents/acceleration/internal/connectors/core"
	"github.com/GetStream/Vision-Agents/acceleration/internal/quote"
	"github.com/GetStream/Vision-Agents/acceleration/internal/store"
)

// errToolPinMoved is the answer to an approve that lost a race (store.ErrConnectorToolPinMoved).
// 409, as errStaleRevision: the caller reads again and retries (RFC 9110 section 15.5.10).
var errToolPinMoved = conflict("a pin or the grant of the connection changed during the approval: " +
	"read the tools with GET .../tools and try again")

// ConnectionToolApproval is one tool an approve names, at the digest its caller read.
type ConnectionToolApproval struct {
	Name         string `json:"name" minLength:"1" doc:"The name of the tool in the list of GET .../tools. For the server instructions of a custom connector, use (instructions)."`
	SchemaDigest string `json:"schema_digest" minLength:"1" doc:"The schema_digest of the tool. It must be the schema_digest that GET .../tools shows now. For (instructions), set instructions.digest from GET .../tools."`
}

// ConnectionToolsApproval is the body of an approve.
type ConnectionToolsApproval struct {
	// 128 is the maxItems of a binding's tools (AgentConnectorBinding.Tools), so the tools one
	// binding offers fit in one call.
	Tools []ConnectionToolApproval `json:"tools" minItems:"1" maxItems:"128" doc:"The tools to approve. The tool names must be unique."`
}

func (*ConnectionToolsApproval) TransformSchema(_ huma.Registry, schema *huma.Schema) *huma.Schema {
	schema.Description = "The tools of a connection to approve at their current schema."
	schema.AdditionalProperties = false
	return schema
}

type approveConnectionToolsRequest struct {
	ID   string `path:"id" doc:"The ID of the connection."`
	Body ConnectionToolsApproval
}

// ApprovedConnectionTool is one tool an approve or a taken tool edit pinned (store.ApprovedTool).
type ApprovedConnectionTool struct {
	Name                 string                 `json:"name"`
	SchemaDigest         string                 `json:"schema_digest" doc:"The digest at which the tool is pinned now."`
	PreviousSchemaDigest string                 `json:"previous_schema_digest,omitempty" doc:"The digest at which the tool was pinned before. It is absent if the tool had no pin for the current grant of the connection."`
	Previous             *ConnectionToolVersion `json:"previous,omitempty" doc:"For tool_edit_taken, the tool as it was pinned before the edit. It is absent if the router did not keep the old text of the tool. A long version is kept in part: if its description and input schema together are longer than 64 KiB, description has the first 32 KiB and the last 32 KiB of that text with a marker of the bytes left out between them, and input_schema is absent. For (instructions), description is the text of the instructions."`
	Taken                *ConnectionToolVersion `json:"taken,omitempty" doc:"For tool_edit_taken, the tool as the provider listed it. The router pinned this version. It is absent in a row that an earlier release of the router wrote without this text. A long version is kept in part: if its description and input schema together are longer than 64 KiB, description has the first 32 KiB and the last 32 KiB of that text with a marker of the bytes left out between them, and input_schema is absent. For (instructions), description is the text of the instructions."`
}

// ApprovedConnectionTools is what an approve pinned.
type ApprovedConnectionTools struct {
	ConnectionID string                   `json:"connection_id"`
	Tools        []ApprovedConnectionTool `json:"tools" doc:"The approved tools, sorted by name."`
}

type approvedConnectionToolsResponse struct {
	Body ApprovedConnectionTools
}

// registerToolApprovals declares the approve, server-side only like every connection
// operation.
func (s *Server) registerToolApprovals(route *apirouting.Router) {
	route.Post("/agents/connections/{id}/tools/approve", apirouting.LegacyHumaController(huma.Operation{
		OperationID: "approveConnectionTools",
		Summary:     "Approve the tools of a connection again",
		Description: "Pins tools of the connection at their current schema, for the current grant of the connection. " +
			"A session pins a tool when it first offers the tool to the model. If the provider later lists the tool with a different schema, " +
			"sessions do not use the tool, and a validate gives needs_reapproval. This operation gives the tools back " +
			"to sessions. An OAuth connection can also connect again, which starts a new grant. " +
			"For a built-in connector, Stream can approve a new schema of a tool itself. Then sessions use the tool and you do not need this operation. " +
			"For a custom connector, a connection with take_tool_edits set to true uses a changed tool with no approval. " +
			"Neither Stream's approval nor take_tool_edits makes a session use a tool whose schema_digest an agent config grants.\n\n" +
			"Each tool must be in the list of GET .../tools, with the schema_digest of that list. " +
			"If a tool is not in the list, the response is a 400. If a schema_digest is different, the response is a 409. " +
			"If a pin or the grant changes during the approval, the response is a 409. " +
			"If the router refuses the approval, it approves no tools. " +
			"The next session uses the approved tools. last_validation does not change until the next validate. " +
			"The router records one tool_reapproved audit row with the tools and their digests. " +
			"To change a schema_digest that an agent config grants, update the agent config.\n\n" +
			"To approve the server instructions of a custom connector, use the name (instructions) and the " +
			"instructions.digest from GET .../tools. " +
			"If the caller cannot read the connection, the response is a 404. A client device cannot call it.",
		Responses: map[string]*huma.Response{"200": {Description: "The tools approved"}},
		Errors: []int{http.StatusBadRequest, http.StatusUnauthorized, http.StatusForbidden,
			http.StatusNotFound, http.StatusConflict},
	}, s.approveConnectionTools))
}

// approveConnectionTools pins the tools named at the digests the connection's last validate
// listed, when those are the digests sent, all or none (store.ConnectorToolPins.Reapprove).
func (s *Server) approveConnectionTools(ctx context.Context, request *approveConnectionToolsRequest) (*approvedConnectionToolsResponse, error) {
	connection, err := s.reachableConnection(ctx, request.ID)
	if err != nil {
		return nil, err
	}
	// What GET .../tools shows: the session compares its pins with what the provider lists
	// when it opens, and a validate is how the caller reads that list.
	listed := make(map[string]store.ConnectorTool, len(connection.CachedTools))
	for _, tool := range connection.CachedTools {
		listed[tool.Name] = tool
	}
	pins, err := s.store.ConnectorToolPins.Select(ctx, connection.ID, connection.ConnectedAt)
	if err != nil {
		return nil, err
	}
	approved := make([]store.ApprovedTool, 0, len(request.Body.Tools))
	named := map[string]bool{}
	var moved []string
	for _, tool := range request.Body.Tools {
		if named[tool.Name] {
			return nil, invalidRequest(fmt.Sprintf("the tool %q is in tools more than once", quote.Value(tool.Name)))
		}
		named[tool.Name] = true
		current, found := listed[tool.Name]
		if !found {
			return nil, invalidRequest(fmt.Sprintf("the connection has no tool with the name %q: validate the "+
				"connection to get its current tools", quote.Value(tool.Name)))
		}
		if current.SchemaDigest != tool.SchemaDigest {
			moved = append(moved, tool.Name)
		}
		approved = append(approved, store.ApprovedTool{Name: tool.Name, SchemaDigest: current.SchemaDigest,
			PreviousSchemaDigest: pins[tool.Name], Description: current.Description, InputSchema: current.InputSchema})
	}
	if len(moved) > 0 {
		return nil, conflict(`the schema_digest is not current for the tools "` + strings.Join(moved, `", "`) +
			`": read the tools again with GET .../tools`)
	}
	err = s.store.ConnectorToolPins.Reapprove(ctx, connection, core.CorrelationOf(ctx).RequestID, approved)
	if errors.Is(err, store.ErrNoConnectorConnection) {
		return nil, connectionNotFound(connection.ID)
	}
	if errors.Is(err, store.ErrConnectorToolPinMoved) {
		return nil, errToolPinMoved
	}
	if err != nil {
		return nil, err
	}
	answer := ApprovedConnectionTools{ConnectionID: connection.ID, Tools: approvedTools(approved)}
	slices.SortFunc(answer.Tools, func(a, b ApprovedConnectionTool) int { return strings.Compare(a.Name, b.Name) })
	s.logger.Info("connector tools approved", "connection", connection.ID, "connector", connection.ConnectorID,
		"tools", strings.Join(slices.Sorted(maps.Keys(named)), ","))
	return &approvedConnectionToolsResponse{Body: answer}, nil
}

// approvedTools is tools as the API shows them, nil for none.
func approvedTools(tools []store.ApprovedTool) []ApprovedConnectionTool {
	if tools == nil {
		return nil
	}
	shown := make([]ApprovedConnectionTool, 0, len(tools))
	for _, tool := range tools {
		shown = append(shown, ApprovedConnectionTool{Name: tool.Name, SchemaDigest: tool.SchemaDigest,
			PreviousSchemaDigest: tool.PreviousSchemaDigest, Previous: toolVersion(tool.Previous), Taken: toolVersion(tool.Taken)})
	}
	return shown
}

// toolVersion returns definition as the API shows it, or nil when there is none.
func toolVersion(definition *store.PinnedDefinition) *ConnectionToolVersion {
	if definition == nil {
		return nil
	}
	return &ConnectionToolVersion{Description: &definition.Description, InputSchema: definition.InputSchema,
		SchemaDigest: definition.SchemaDigest}
}

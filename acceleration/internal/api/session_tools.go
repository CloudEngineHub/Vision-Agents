package api

import (
	"context"
	"errors"
	"fmt"
	"net/http"

	"github.com/danielgtaylor/huma/v2"

	"github.com/GetStream/Vision-Agents/acceleration/internal/agent"
	"github.com/GetStream/Vision-Agents/acceleration/internal/api/apierr"
	apirouting "github.com/GetStream/Vision-Agents/acceleration/internal/api/routing"
	"github.com/GetStream/Vision-Agents/acceleration/internal/api/sessions/controller"
	"github.com/GetStream/Vision-Agents/acceleration/internal/harness"
	"github.com/GetStream/Vision-Agents/acceleration/internal/llm"
	"github.com/GetStream/Vision-Agents/acceleration/internal/quote"
	"github.com/GetStream/Vision-Agents/acceleration/internal/session"
	"github.com/GetStream/Vision-Agents/acceleration/internal/store"
	"github.com/GetStream/Vision-Agents/acceleration/internal/sts"
)

// errOthersTools refuses a change to a session's tools by a caller of another kind than the one
// that opened it. Its tools are run on that side (session.Seat), so a backend's would go
// unanswered by a device, and a device's by the backend.
var errOthersTools = forbidden("only the kind of caller that opened the session can change its tools")

var errNoCallerTool = notFound("the caller of the session has no tool with this name")

// errToolsFixed refuses a change to the tools of a session on a speech-to-speech model that
// takes them only when it opens, such as Gemini Live.
var errToolsFixed = invalidRequest("the speech-to-speech model of the session cannot change its tools during the call")

type addSessionToolsRequest struct {
	ID   string `path:"id" doc:"The ID of the session."`
	Body AddSessionToolsRequest
}

// AddSessionToolsRequest is tools to give a running session's caller.
type AddSessionToolsRequest struct {
	Tools []SessionTool `json:"tools" minItems:"1" doc:"The tools, in the same format as in createSession. The caller must not already have a tool with the same name. For a client device, the session must have 64 caller tools or fewer. For a client device, the total size must be 64 KiB or less."`
}

func (*AddSessionToolsRequest) TransformSchema(_ huma.Registry, schema *huma.Schema) *huma.Schema {
	schema.Description = "Tools to add to the caller of a running session."
	return schema
}

type removeSessionToolRequest struct {
	ID   string `path:"id" doc:"The ID of the session."`
	Name string `path:"name" doc:"The name of the tool, as the caller declared it."`
}

type listSessionToolsRequest struct {
	Id string `path:"id" doc:"The ID of the session."`
}

type listSessionToolsResponse struct {
	Body OfferedTools
}

// OfferedTools The tools a session's conversation model is offered, as they are sent to it.
type OfferedTools struct {
	Tools                []OfferedTool `json:"tools" doc:"All tools, in the order that the model gets them."`
	Tokens               int64         `json:"tokens" doc:"The approximate number of tokens that all tools add to each request."`
	UngroupedWorkerTools *[]string     `json:"ungrouped_worker_tools,omitempty" doc:"The names of the tools of a connected worker that the model does not get, because no tool group of the agent has them. The list is from the time when the session opened. It is absent if the session does not run on this router now."`
}

func (*OfferedTools) TransformSchema(_ huma.Registry, schema *huma.Schema) *huma.Schema {
	schema.Description = "The tools that the router sends to the model of a session."
	return schema
}

// OfferedTool One tool as the model sees it.
type OfferedTool struct {
	Name        string         `json:"name" doc:"The name that the model uses to call the tool."`
	Description string         `json:"description" doc:"The description of the tool for the model."`
	Parameters  map[string]any `json:"parameters,omitempty" doc:"The JSON Schema of the arguments."`
	Tokens      int64          `json:"tokens" doc:"The approximate number of tokens that the tool adds to each request."`
	Source      string         `json:"source,omitempty" enum:"session,worker,connector,builtin" doc:"The source of the tool. With session, the caller that opened the session declared it. With worker, a worker that was connected when the session opened has it. With connector, a connector binding of the agent gives it. With builtin, the router gives it. It is absent for old sessions."`
	Loading     *ToolLoading   `json:"loading,omitempty" doc:"How the model gets the tool. The tool group or the connector binding sets it. A built-in tool has the value full. A deferred tool is in the list only after the model loads it. It is absent for a session that ended."`
}

func (*OfferedTool) TransformSchema(_ huma.Registry, schema *huma.Schema) *huma.Schema {
	schema.Description = "A tool that the model gets."
	return schema
}

func (s *Server) registerSessionTools(route *apirouting.Router) {
	route.Get("/agents/sessions/{id}/tools", apirouting.LegacyHumaController(huma.Operation{
		OperationID: "listSessionTools",
		Summary:     "List the tools of a session",
		Description: "Lists the tools that the model gets on each request, with their descriptions, schemas and sources. " +
			"The list has the tools of a worker only if a tool group of the agent config has them. " +
			"Also, the worker must have been connected when the session opened. ungrouped_worker_tools has the names of the worker tools that no " +
			"tool group has. " +
			"For a session that does not run, the list is the tools from when it last opened. " +
			"If the router recorded no tools for the session, the response is a 404. " +
			"A client device cannot call it.",
		Responses: map[string]*huma.Response{"200": {Description: "The tools"}},
		Errors:    []int{http.StatusBadRequest, http.StatusUnauthorized, http.StatusNotFound},
	}, s.listSessionTools))
	route.Post("/agents/sessions/{id}/tools", apirouting.LegacyHumaController(huma.Operation{
		OperationID:   "addSessionTools",
		Summary:       "Add tools to a session",
		DefaultStatus: http.StatusNoContent,
		Description: "Adds tools of the caller to a running session, as if the caller declared them when it created the session. " +
			"The router sends calls of these tools over the events socket to the watchers that run the tools of " +
			"the caller. A watcher of the caller that set the tools query parameter also gets them. " +
			"The model gets the tools from the next turn. A call uses the tools as they were when the call was made. " +
			"This operation waits for the current turn and all tool calls to end. Do not wait for this operation " +
			"inside a tool call of this session. " +
			"Only the kind of caller that opened the session can add tools. Otherwise, the response is a 403. " +
			"If the caller or the session " +
			"already has a tool with this name, the response is a 409: to change a tool, remove it first. " +
			"If the session does not run, the response is a 404. If the speech-to-speech model of the session " +
			"sets its tools at start, the response is a 400. If the speech-to-speech connection ends during the " +
			"change, the response is a 503: send the request again. " +
			"A client device can call it.",
		Responses: map[string]*huma.Response{"204": {Description: "The model gets the tools from the next turn"}},
		Errors: []int{http.StatusBadRequest, http.StatusUnauthorized, http.StatusForbidden,
			http.StatusNotFound, http.StatusConflict},
		Extensions: map[string]any{clientAccessibleExtension: true},
	}, s.addSessionTools))
	route.Delete("/agents/sessions/{id}/tools/{name}", apirouting.LegacyHumaController(huma.Operation{
		OperationID:   "removeSessionTool",
		Summary:       "Remove a tool from a session",
		DefaultStatus: http.StatusNoContent,
		Description: "Removes a tool of the caller from a running session. The change applies from the next turn. " +
			"After the response, no call of the tool runs. " +
			"This operation waits for the current turn and all tool calls to end. Do not wait for this operation " +
			"inside a tool call of this session. Only the kind of caller that " +
			"opened the session can remove tools. Otherwise, the response is a 403. If the caller has no tool with this name, the response " +
			"is a 404. If the session does not run, the response is a 404. A client device can call it.",
		Responses: map[string]*huma.Response{"204": {Description: "No call of the tool runs, and the model does not get the tool"}},
		Errors: []int{http.StatusBadRequest, http.StatusUnauthorized, http.StatusForbidden,
			http.StatusNotFound},
		Extensions: map[string]any{clientAccessibleExtension: true},
	}, s.removeSessionTool))
}

// addSessionTools gives a running session's caller more tools.
func (s *Server) addSessionTools(ctx context.Context, request *addSessionToolsRequest) (*struct{}, error) {
	live, failure := s.declaringSession(ctx, request.ID)
	if failure != nil {
		return nil, failure
	}
	tools := make([]harness.Tool, 0, len(request.Body.Tools))
	for _, tool := range request.Body.Tools {
		tools = append(tools, controller.ToHarnessTool(tool))
	}
	return nil, toolsChanged(live.AddTools(ctx, tools))
}

// removeSessionTool withdraws one of a running session's caller's tools.
func (s *Server) removeSessionTool(ctx context.Context, request *removeSessionToolRequest) (*struct{}, error) {
	live, failure := s.declaringSession(ctx, request.ID)
	if failure != nil {
		return nil, failure
	}
	return nil, toolsChanged(live.RemoveTool(ctx, request.Name))
}

// declaringSession is a running session of the caller's whose tools it may change.
func (s *Server) declaringSession(ctx context.Context, id string) (*session.Session, error) {
	live, failure := s.session(ctx, id)
	if failure != nil {
		return nil, failure
	}
	if live.Spec().CallerKind != KindFrom(ctx) {
		return nil, errOthersTools
	}
	return live, nil
}

// toolsChanged answers a change to a session's tools that ended in err.
func toolsChanged(err error) error {
	if limit, ok := errors.AsType[*session.CallerToolsLimitError](err); ok {
		return apierr.InvalidBodyField(limit.Field, limit.Reason)
	}
	switch {
	case err == nil:
		return nil
	case errors.Is(err, session.ErrToolTaken), errors.Is(err, session.ErrCallerHasTool):
		return conflict(err.Error())
	case errors.Is(err, session.ErrNoCallerTool):
		return errNoCallerTool
	case errors.Is(err, session.ErrToolNotConfigured):
		return toolNotConfigured(err)
	case errors.Is(err, sts.ErrToolsFixed):
		return errToolsFixed
	case errors.Is(err, agent.ErrSpeechEnded):
		return unavailable("the speech-to-speech connection of the session ended during the change: try again")
	case session.DependencyFailed(err):
		// A speech-to-speech model given its tools over its connection, which failed.
		return err
	default:
		// What is left is the tools themselves, such as one with no description.
		return invalidRequest(err.Error())
	}
}

// listSessionTools answers what a session's conversation model is offered: from the session
// while the router holds it, and from what was recorded when it opened once it does not.
func (s *Server) listSessionTools(ctx context.Context, request *listSessionToolsRequest) (*listSessionToolsResponse, error) {
	found, failure := s.storedOrLiveSession(ctx, request.Id)
	if failure != nil {
		return nil, failure
	}
	var tools []llm.Tool
	sources := map[string]string{}
	loadings := map[string]ToolLoading{}
	if found.Live != nil {
		tools = found.Live.ToolDefinitions()
		for _, tool := range tools {
			sources[tool.Name] = string(found.Live.ToolSource(tool.Name))
			loadings[tool.Name] = ToolLoading(found.Live.ToolLoading(tool.Name))
		}
	} else {
		stored, err := s.store.SessionTools.Get(ctx, found.Stored.CustomerID, request.Id)
		if errors.Is(err, store.ErrNoSessionTools) {
			return nil, notFound(fmt.Sprintf("the session with ID %q has no recorded tools", quote.Value(request.Id)))
		}
		if err != nil {
			return nil, err
		}
		for _, tool := range stored {
			tools = append(tools, llm.Tool{Name: tool.Name, Description: tool.Description, Parameters: tool.Parameters})
			sources[tool.Name] = tool.Source
		}
	}

	offered := OfferedTools{Tools: []OfferedTool{}}
	if found.Live != nil {
		ungrouped := append([]string{}, found.Live.UngroupedWorkerTools()...)
		offered.UngroupedWorkerTools = &ungrouped
	}
	for _, tool := range tools {
		tokens := llm.ToolTokens(tool)
		one := OfferedTool{
			Name: tool.Name, Description: tool.Description, Parameters: tool.Parameters, Tokens: tokens,
			Source: sources[tool.Name],
		}
		if loading, known := loadings[tool.Name]; known {
			one.Loading = &loading
		}
		offered.Tools = append(offered.Tools, one)
		offered.Tokens += tokens
	}
	return &listSessionToolsResponse{Body: offered}, nil
}

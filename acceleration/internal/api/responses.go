package api

import (
	"context"
	"errors"
	"fmt"
	"io/fs"
	"net/http"
	"strings"
	"time"

	"github.com/GetStream/Vision-Agents/acceleration/internal/agent"
	apirouting "github.com/GetStream/Vision-Agents/acceleration/internal/api/routing"
	"github.com/GetStream/Vision-Agents/acceleration/internal/conversation"
	"github.com/GetStream/Vision-Agents/acceleration/internal/options"
	"github.com/GetStream/Vision-Agents/acceleration/internal/permission"
	"github.com/GetStream/Vision-Agents/acceleration/internal/sandbox"
	"github.com/GetStream/Vision-Agents/acceleration/internal/session"
	"github.com/GetStream/Vision-Agents/acceleration/internal/store"
	"github.com/GetStream/Vision-Agents/acceleration/internal/video"
	"github.com/danielgtaylor/huma/v2"
)

// errNoStore is what the response paths say where nothing was written down. A turn's items are
// read back from Postgres, so a deployment without one can start a response but has nothing
// to show afterwards.
var errNoStore = notConfigured("responses", "this deployment cannot store responses")

// errRequestIDTaken is the error for a request_id that a different request already used.
var errRequestIDTaken = conflict("the request_id is already in use: set a different request_id")

// maxVideos bounds the clips on one response, so that at video.MaxFrames each a turn stays
// inside the hundred images the strictest vision provider takes in one request.
const maxVideos = 2

// size is the bytes of the text, images and videos a response carries, and of its files but
// the first when that is inline: an inline file is held to its own limit (fetchDocument), which
// the route's body limit makes room for, and the rest of the request to the usual one.
func (r CreateResponseRequest) size() int {
	size := len(r.Text)
	for _, image := range value(r.Images) {
		size += len(image.Url)
	}
	for _, clip := range value(r.Videos) {
		size += len(clip.Url)
	}
	files := value(r.Files)
	for _, file := range files {
		size += len(file.Url)
	}
	if len(files) > 0 && strings.HasPrefix(files[0].Url, "data:") {
		size -= len(files[0].Url)
	}
	return size
}

// Resolve refuses a response request that asks nothing, mixes what cannot go together or is
// over the limit a body with no voice note is held to, before the session is looked for.
func (r *CreateResponseRequest) Resolve(_ huma.Context, prefix *huma.PathBuffer) []error {
	files := value(r.Files)
	if len(files) > 0 && r.Audio != nil {
		// Keeps a request within its body limit: a file and a voice note as data URIs would
		// not fit together.
		return problems(invalid(prefix, "files", "you cannot set both files and audio", nil))
	}
	if err := refuseOversizeWithoutAudio(r.Audio, r.size()); err != nil {
		return []error{err}
	}
	if r.Replaces != nil {
		return r.replacesProblems(prefix)
	}
	var question, action *huma.ErrorDetail
	if r.Text == "" && r.Audio == nil && len(value(r.Images)) == 0 && len(files) == 0 {
		question = invalid(prefix, "text", "must have a value if you do not set audio, images or files", nil)
	}
	if !conversation.ValidUIAction(value(r.UiAction)) {
		action = invalid(prefix, "ui_action",
			fmt.Sprintf("must have message_id, format and name, and must be %d bytes or fewer as JSON", conversation.MaxUIAction), nil)
	}
	return problems(question, action)
}

// replacesProblems is what is wrong with a request that regenerates or edits a response, which
// takes text alone and says which turn and which request.
func (r *CreateResponseRequest) replacesProblems(prefix *huma.PathBuffer) []error {
	var replaces, requestID, text *huma.ErrorDetail
	if *r.Replaces == "" {
		replaces = invalid(prefix, "replaces", "must not be empty", nil)
	}
	if value(r.RequestId) == "" {
		requestID = invalid(prefix, "request_id", "must be set if you set replaces", nil)
	}
	if r.Audio != nil || len(value(r.Images)) > 0 || len(value(r.Videos)) > 0 || len(value(r.Files)) > 0 || r.UiAction != nil {
		text = invalid(prefix, "replaces", "you cannot set replaces with images, audio, videos, files or ui_action", nil)
	}
	return problems(replaces, requestID, text)
}

// createResponse asks the agent something and names the turn it answers as.
//
// It is respond with an id back, which is the whole of the difference. Without one a caller
// following a particular answer has to watch every event on the socket and work out which
// belong to the turn it asked for; with one it can ask for that turn's items instead.
func (s *Server) createResponse(ctx context.Context, request *createResponseRequest) (*createResponseResponse, error) {
	// A response is asked of a running session rather than a stored one: a call that ended
	// can be read and forked, but not talked to. A chat that ended is reopened.
	leaveUncosted(ctx)
	files := value(request.Body.Files)
	if request.Body.MaxOutputTokens != nil || request.Body.ReasoningEffort != nil {
		if refusal, refused := s.requestRefusal(ctx, permission.ResponseSettings); refused {
			return nil, refusal
		}
	}
	if len(files) > 0 {
		if refusal, refused := s.requestRefusal(ctx, permission.ResponseFiles); refused {
			return nil, refusal
		}
	}
	if request.Body.Replaces != nil {
		if refusal, refused := s.requestRefusal(ctx, permission.ReplaceResponse); refused {
			return nil, refusal
		}
		return s.branchResponse(ctx, request.Id, request.Body)
	}
	if len(value(request.Body.Videos)) > 0 {
		if refusal, refused := s.requestRefusal(ctx, permission.ResponseVideos); refused {
			return nil, refusal
		}
	}
	if request.Body.Audio != nil {
		if refusal, refused := s.requestRefusal(ctx, permission.ResponseAudio); refused {
			return nil, refusal
		}
	}
	found, sent, failure := s.sessionToAnswer(ctx, request.Id)
	if failure != nil {
		return nil, failure
	}
	defer sent()

	images := make([]wireImage, 0, len(value(request.Body.Images)))
	for _, sent := range value(request.Body.Images) {
		images = append(images, wireImage{URL: sent.Url, Detail: string(value(sent.Detail))})
	}
	parts, err := imagesFromWire(images)
	if err != nil {
		return nil, invalidContent(err)
	}
	action := value(request.Body.UiAction)
	// The file is read once the request is otherwise known to be good, and before anything
	// else is fetched: screening it may be billed, and a request refused after it would be.
	var document *sentDocument
	if len(files) > 0 {
		retry := found.Durable() && found.Taken(value(request.Body.RequestId))
		if !retry {
			// Whatever would refuse the question is asked first, as before hearing a voice
			// note: reading the file pays for its pictures and its screen.
			if len(value(request.Body.Videos)) > maxVideos {
				return nil, invalidRequest(fmt.Sprintf("videos must have %d items or fewer", maxVideos))
			}
			asked := options.LLM{MaxOutputTokens: request.Body.MaxOutputTokens, ReasoningEffort: value(request.Body.ReasoningEffort)}
			if _, err := found.CheckRespond(ctx, value(request.Body.RequestId), request.Body.Text, len(parts) > 0, asked); err != nil {
				return nil, refusedResponse(err)
			}
		}
		sent, failure := s.readDocument(ctx, found, files[0], retry)
		if failure != nil {
			return nil, failure
		}
		document = &sent
		if !retry {
			ctx = agent.WithDocument(ctx, sent.read)
		}
	}

	videos := value(request.Body.Videos)
	if len(videos) > maxVideos {
		return nil, invalidRequest(fmt.Sprintf("videos must have %d items or fewer", maxVideos))
	}
	if len(videos) > 0 {
		if request.Body.Audio != nil {
			// With a voice note the question is checked as it is before the note is heard
			// (withHeardNote), the agent's refusal first, so the order of refusals is the same
			// whether or not videos go with it.
			asked := options.LLM{MaxOutputTokens: request.Body.MaxOutputTokens, ReasoningEffort: value(request.Body.ReasoningEffort)}
			if _, err := found.CheckRespond(ctx, value(request.Body.RequestId), request.Body.Text, true, asked); err != nil {
				return nil, refusedResponse(err)
			}
		}
		sample, err := found.SampleVideos(ctx, value(request.Body.RequestId), request.Body.Text)
		if err != nil {
			return nil, refusedResponse(err)
		}
		if !sample {
			// The retry of a question already taken is answered with its receipt, so its
			// videos are not fetched again.
			videos = nil
		}
	}
	for index, sent := range videos {
		frames, length, err := video.Frames(ctx, sent.Url, value(sent.MaxFrames))
		if errors.Is(err, video.ErrFetch) {
			// The failure names the URL, and the addresses and DNS server it was dialled with.
			recordFailure(ctx, withoutURL(err), "")
			return nil, invalidRequest(fmt.Sprintf("the router cannot get video %d", index+1))
		}
		if _, local := errors.AsType[*fs.PathError](err); local {
			return nil, err
		}
		if errors.Is(err, video.ErrDecode) {
			recordFailure(ctx, err, "")
			return nil, invalidRequest(fmt.Sprintf("the router cannot read video %d", index+1))
		}
		if err != nil {
			return nil, invalidRequest(err.Error())
		}
		for _, frame := range frames {
			frame.Image.Caption = fmt.Sprintf("video %d, %.1fs of %.1fs", index+1, frame.At.Seconds(), length.Seconds())
			parts = append(parts, frame.Image)
		}
	}

	asked := options.LLM{MaxOutputTokens: request.Body.MaxOutputTokens, ReasoningEffort: value(request.Body.ReasoningEffort)}
	commandID := value(request.Body.RequestId)
	text, notes, failure := s.withHeardNote(ctx, found, commandID, request.Body.Text, request.Body.Audio, len(parts) > 0, asked)
	if failure != nil {
		return nil, failure
	}

	var (
		responseID string
		blocked    bool
	)
	if commandID != "" && found.Durable() {
		var file *sandbox.File
		if document != nil {
			file = &document.file
		}
		var receipt conversation.CommandReceipt
		receipt, responseID, err = found.RespondCommandWithAction(ctx, commandID, text, "", parts, asked, action, file, notes...)
		blocked = receipt.Blocked
	} else {
		told := text
		// A session not kept in Stream Chat has no reply to read the words of.
		if note := conversation.DescribeUIAction(action, ""); note != "" {
			told += "\n\n" + note
		}
		responseID, err = found.Respond(ctx, told, parts, asked, parts[:len(images)]...)
		if errors.Is(err, session.ErrModerationBlocked) {
			blocked = true
			err = nil
		}
	}
	if err != nil {
		return nil, refusedResponse(err)
	}
	if len(videos) > 0 {
		found.SawVideo()
	}
	if document != nil {
		s.keepDocument(ctx, found, responseID, *document)
	}
	if blocked {
		return &createResponseResponse{Body: AgentResponse{SessionId: found.ID(), Status: AgentResponseStatusFailed,
			CreatedAt: time.Now().UTC()}}, nil
	}
	if responseID == "" {
		// The turn is being answered, it just has no name. A session that records nothing
		// has no row to hand back, and a native one lets the model decide what a turn is.
		// Refusing would be wrong -- the agent is answering -- so the id is empty and the
		// caller reads the socket, which is what it would have done before this existed.
		return &createResponseResponse{Body: AgentResponse{SessionId: found.ID(), Status: AgentResponseStatusRunning,
			CreatedAt: found.CreatedAt()}}, nil
	}

	return &createResponseResponse{Body: AgentResponse{Id: responseID, SessionId: found.ID(), Said: &text,
		Status: AgentResponseStatusRunning, CreatedAt: time.Now().UTC()}}, nil
}

// branchResponse is createResponse with replaces: a regenerate of the replaced response's
// reply without text, an edit of its question with it.
func (s *Server) branchResponse(ctx context.Context, id string, body CreateResponseRequest) (*createResponseResponse, error) {
	replaces, commandID := *body.Replaces, value(body.RequestId)
	found, sent, failure := s.sessionToAnswer(ctx, id)
	if failure != nil {
		return nil, failure
	}
	defer sent()

	asked := options.LLM{MaxOutputTokens: body.MaxOutputTokens, ReasoningEffort: value(body.ReasoningEffort)}
	said := body.Text
	var branched session.Branched
	var err error
	if body.Text == "" {
		// The question is asked again as it was.
		if s.store != nil {
			if replaced, err := s.store.Responses.Get(ctx, OwnerFrom(ctx).CustomerID, found.ID(), replaces); err == nil {
				said = replaced.Said
			}
		}
		branched, err = found.Regenerate(ctx, commandID, replaces, asked)
	} else {
		branched, err = found.Edit(ctx, commandID, replaces, body.Text, "", asked)
	}
	if err != nil {
		if errors.Is(err, store.ErrUnknownResponse) {
			return nil, responseNotFound(replaces)
		}
		if refused := branchRefused(err); refused != nil {
			return nil, refused
		}
		return nil, refusedResponse(err)
	}
	if branched.Blocked {
		return &createResponseResponse{Body: AgentResponse{SessionId: found.ID(), Status: AgentResponseStatusFailed,
			CreatedAt: time.Now().UTC()}}, nil
	}
	if branched.ResponseID == "" {
		// A retry of a request already taken, or a turn with no name: answered as a duplicate
		// request id is, with no id.
		return &createResponseResponse{Body: AgentResponse{SessionId: found.ID(), Status: AgentResponseStatusRunning,
			CreatedAt: found.CreatedAt()}}, nil
	}

	answer := AgentResponse{Id: branched.ResponseID, SessionId: found.ID(), Status: AgentResponseStatusRunning,
		CreatedAt: time.Now().UTC()}
	if said != "" {
		answer.Said = &said
	}
	if branched.ParentResponseID != "" {
		answer.ParentResponseId = &branched.ParentResponseID
	}
	if branched.Count > 1 {
		answer.Branch = &ResponseBranch{Of: branched.Of, Index: branched.Index, Count: branched.Count}
	}
	if branched.Rewound {
		answer.RewoundTo = &RewoundTo{MessageId: branched.RewoundTo.MessageID, Inclusive: branched.RewoundTo.Inclusive}
	}
	return &createResponseResponse{Body: answer}, nil
}

// refusedResponse is the answer to a question its session refused before the turn started. A
// failure that is not the caller's mistake goes on as is, a 500 that names nothing of ours.
func refusedResponse(err error) error {
	switch {
	case errors.Is(err, session.ErrSwitchUnfinished):
		return errSwitchUnfinished
	case errors.Is(err, conversation.ErrCommandConflict):
		return errRequestIDTaken
	case errors.Is(err, agent.ErrCannotSeeImages):
		return notConfigured("images_in", "the agent cannot read images: add a vision skill or use an LLM that accepts images")
	case errors.Is(err, agent.ErrNoRoomForDocument):
		return documentTooLarge("the conversation has no space for the file: another file was sent at the same time")
	case session.CallerMistake(err):
		return invalidRequest(session.CallerText(err))
	default:
		return err
	}
}

// listResponses returns a session's turns, oldest first.
func (s *Server) listResponses(ctx context.Context, request *listResponsesRequest) (*listResponsesResponse, error) {
	found, failure := s.storedOrLiveSession(ctx, request.Id)
	if failure != nil {
		return nil, failure
	}
	if s.store == nil {
		return nil, errNoStore
	}

	after, err := decodeCursor[store.ResponsePosition](request.Cursor.ptr())
	if err != nil {
		return nil, invalidRequest(err.Error())
	}
	limit := store.SessionLimit(value(request.Limit.ptr()))
	rows, err := s.store.Responses.Select(ctx, OwnerFrom(ctx).CustomerID, found.ID(),
		store.ResponseFilter{Limit: limit, After: after})
	if err != nil {
		return nil, err
	}

	rows, more := page(rows, limit)
	listed := AgentResponsePage{Items: make([]AgentResponse, 0, len(rows)), HasMore: more}
	for _, row := range rows {
		listed.Items = append(listed.Items, toAgentResponse(row))
	}
	if more {
		last := rows[len(rows)-1]
		listed.NextCursor = encodeCursor(store.ResponsePosition{CreatedAt: last.CreatedAt, ID: last.ID})
	}
	return &listResponsesResponse{Body: listed}, nil
}

// listResponseItems returns what the agent did, in the order it happened.
//
// Flat across turns rather than a list per turn, because that is how a conversation reads
// and how it gets rendered: the question, what the agent did about it, what it said, then
// the next question. Naming a response narrows it to that one turn.
func (s *Server) listResponseItems(ctx context.Context, request *listResponseItemsRequest) (*listResponseItemsResponse, error) {
	found, failure := s.storedOrLiveSession(ctx, request.Id)
	if failure != nil {
		return nil, failure
	}
	if s.store == nil {
		return nil, errNoStore
	}

	after, err := decodeCursor[store.ItemPosition](request.Cursor.ptr())
	if err != nil {
		return nil, invalidRequest(err.Error())
	}
	limit := store.ItemLimit(value(request.Limit.ptr()))
	rows, err := s.store.ResponseItems.Select(ctx, OwnerFrom(ctx).CustomerID, found.ID(),
		store.ItemFilter{ResponseID: value(request.ResponseId.ptr()), Limit: limit, After: after})
	if err != nil {
		return nil, err
	}

	rows, more := page(rows, limit)
	listed := AgentResponseItemPage{Items: make([]AgentResponseItem, 0, len(rows)), HasMore: more}
	for _, row := range rows {
		listed.Items = append(listed.Items, toAgentResponseItem(row))
	}
	if more {
		last := rows[len(rows)-1]
		listed.NextCursor = encodeCursor(store.ItemPosition{
			At: last.At, ResponseID: last.ResponseID, Ordinal: last.Ordinal,
		})
	}
	return &listResponseItemsResponse{Body: listed}, nil
}

// toAgentResponse renders one turn.
func toAgentResponse(row store.AgentResponse) AgentResponse {
	rendered := AgentResponse{
		Id: row.ID, SessionId: row.SessionID,
		Status: AgentResponseStatus(row.Status), CreatedAt: row.CreatedAt,
		FinishedAt: row.FinishedAt,
	}
	if row.ParentResponseID != "" {
		rendered.ParentResponseId = &row.ParentResponseID
	}
	if row.Said != "" {
		rendered.Said = &row.Said
	}
	if row.Error != "" {
		rendered.Error = &row.Error
	}
	if row.ErrorCode != "" {
		rendered.ErrorCode = &row.ErrorCode
	}
	return rendered
}

// toAgentResponseItem renders one thing the agent did.
func toAgentResponseItem(row store.AgentResponseItem) AgentResponseItem {
	rendered := AgentResponseItem{
		ResponseId: row.ResponseID, Ordinal: row.Ordinal,
		Kind: AgentResponseItemKind(row.Kind), At: row.At,
	}
	if row.SessionID != "" {
		rendered.SessionId = &row.SessionID
	}
	if row.Text != "" {
		rendered.Text = &row.Text
	}
	if row.ToolName != "" {
		rendered.ToolName = &row.ToolName
	}
	if len(row.Payload) > 0 {
		payload := row.Payload
		rendered.Payload = &payload
	}
	return rendered
}

// registerResponses declares the operations served in responses.go.
func (s *Server) registerResponses(route *apirouting.Router) {
	route.Get("/agents/sessions/{id}/responses", apirouting.LegacyHumaController(huma.Operation{
		OperationID: "listResponses",
		Summary:     "List the responses of a session",
		Description: "Lists the responses of the session, oldest first. Each response has the question, the status and the times of the turn. " +
			"To get the items of a response, use listResponseItems. A client device can call it.",
		Extensions: map[string]any{clientAccessibleExtension: true},
		Responses: map[string]*huma.Response{
			"200": {Description: "The responses, oldest first"},
		},
		Errors: []int{http.StatusBadRequest, http.StatusUnauthorized, http.StatusForbidden, http.StatusNotFound},
	}, s.listResponses))
	route.Post("/agents/sessions/{id}/responses", apirouting.LegacyHumaController(huma.Operation{
		OperationID:     permission.CreateResponse,
		MaxBodyBytes:    maxInlineAudioBody,
		BodyReadTimeout: uploadReadTimeout,
		Summary:         "Create a response",
		Description: "Sends a question to the agent and starts a turn. The response returns when the turn starts. " +
			"Use its ID to get the items of the turn. The ID is empty if the request is a retry of a request_id. " +
			"In a session in Stream Chat, images must be data URIs if you set request_id or if text is empty. " +
			"The list of images must then have 8 items or fewer. " +
			"If you set audio, the router transcribes the voice note before the turn starts. " +
			"A file in files must have 100 pages or fewer. " +
			"All files of a conversation must have 120,000 characters of text or fewer. " +
			"For an LLM with a small context window, the limit is lower. " +
			"A speech-to-speech session, a session in a thread and a session that a dispatch worker opened cannot read files: " +
			"the response is a 400 invalid_request. " +
			"If a client device sets files and does not have the turn.files permission, the response is a 403. " +
			"If you set replaces, the operation regenerates or edits an earlier response of a conversation in Stream Chat. " +
			"Stream Chat then hides the later messages, and the router stores them as a branch. " +
			"If the conversation has the maximum number of branches, the response is a 409 branch_limit_reached. " +
			"A client device can call it.",
		Extensions:    map[string]any{clientAccessibleExtension: true},
		DefaultStatus: http.StatusAccepted,
		Responses: map[string]*huma.Response{
			"202": {Description: "The turn started"},
			"409": errorResponse("The request_id is already in use, or the conversation cannot have a regenerate or an edit now"),
			"503": errorResponse("The router cannot write the queued messages of the conversation to Stream Chat now"),
		},
		Errors: []int{http.StatusBadRequest, http.StatusUnauthorized, http.StatusForbidden, http.StatusNotFound, http.StatusGone},
	}, s.createResponse))
	route.Get("/agents/sessions/{id}/responses/items", apirouting.LegacyHumaController(huma.Operation{
		OperationID: "listResponseItems",
		Summary:     "List the response items of a session",
		Description: "Lists the items of all responses of the session, in order, for example the questions, thoughts, tool calls, tool results and answers. " +
			"Set response_id to get the items of one response. The list has no deltas: to see a turn while it runs, use the events socket. " +
			"For an incognito session, the list is empty. " +
			"If a tool output retention removed the output of a tool item, the item has no text. " +
			"Its payload has redacted: true and no arguments. If the tool of that item failed, the payload has error: redacted. " +
			"A client device can call it.",
		Extensions: map[string]any{clientAccessibleExtension: true},
		Responses: map[string]*huma.Response{
			"200": {Description: "The items, oldest first"},
		},
		Errors: []int{http.StatusBadRequest, http.StatusUnauthorized, http.StatusForbidden, http.StatusNotFound},
	}, s.listResponseItems))
}

type listResponsesRequest struct {
	Id     string                `path:"id" doc:"The ID of the session."`
	Limit  optionalParam[int]    `query:"limit" doc:"The maximum number of responses on the page. Defaults to 25." minimum:"1" maximum:"200"`
	Cursor optionalParam[string] `query:"cursor" doc:"The next_cursor value of the previous page."`
}

type listResponsesResponse struct {
	Body AgentResponsePage
}

type createResponseRequest struct {
	Id   string `path:"id" doc:"The ID of the session."`
	Body CreateResponseRequest
}

type createResponseResponse struct {
	Body AgentResponse
}

type listResponseItemsRequest struct {
	Id         string                `path:"id" doc:"The ID of the session."`
	ResponseId optionalParam[string] `query:"response_id" doc:"The ID of a response. If you set it, the list has only the items of this response."`
	Limit      optionalParam[int]    `query:"limit" doc:"The maximum number of items on the page. Defaults to 200." minimum:"1" maximum:"1000"`
	Cursor     optionalParam[string] `query:"cursor" doc:"The next_cursor value of the previous page. Set the same filters as for the previous page."`
}

type listResponseItemsResponse struct {
	Body AgentResponseItemPage
}

// AgentResponse is the AgentResponse schema.
type AgentResponse struct {
	CreatedAt        time.Time           `json:"created_at"`
	Error            *string             `json:"error,omitempty"`
	ErrorCode        *string             `json:"error_code,omitempty" doc:"The code of the error. A caller can use it to select an action. It is a code of the error envelope, for example model_failed or insufficient_credits. The field is absent when error is absent. An older turn can have error and no error_code."`
	FinishedAt       *time.Time          `json:"finished_at,omitempty"`
	Id               string              `json:"id"`
	ParentResponseId *string             `json:"parent_response_id,omitempty" doc:"The ID of the previous response. It is absent for the first response of a session, and in the createResponse answer if you do not set replaces."`
	Branch           *ResponseBranch     `json:"branch,omitempty" doc:"In the answer to a regenerate or an edit, the position of the new response among its alternatives. It is absent if the response has no other alternatives."`
	RewoundTo        *RewoundTo          `json:"rewound_to,omitempty" doc:"The message that the channel was rewound to. Only the answer to a regenerate or an edit that hid messages has it."`
	Said             *string             `json:"said,omitempty" doc:"The question of the response."`
	SessionId        string              `json:"session_id"`
	Status           AgentResponseStatus `json:"status" doc:"The status of the turn. With cancelled, the caller interrupted the turn. The text that the agent said before the interruption still counts. With refused, the prompt injection screen refused the question." enum:"running,completed,failed,cancelled,refused"`
}

// AgentResponseStatus is the AgentResponseStatus schema.
type AgentResponseStatus string

// Defines values for AgentResponseStatus.
const (
	AgentResponseStatusCancelled AgentResponseStatus = "cancelled"
	AgentResponseStatusCompleted AgentResponseStatus = "completed"
	AgentResponseStatusFailed    AgentResponseStatus = "failed"
	AgentResponseStatusRefused   AgentResponseStatus = "refused"
	AgentResponseStatusRunning   AgentResponseStatus = "running"
)

// Valid indicates whether the value is a known member of the AgentResponseStatus enum.
func (e AgentResponseStatus) Valid() bool {
	switch e {
	case AgentResponseStatusCancelled:
		return true
	case AgentResponseStatusCompleted:
		return true
	case AgentResponseStatusFailed:
		return true
	case AgentResponseStatusRefused:
		return true
	case AgentResponseStatusRunning:
		return true
	default:
		return false
	}
}

// AgentResponseItem is the AgentResponseItem schema.
type AgentResponseItem struct {
	At         time.Time               `json:"at"`
	Kind       AgentResponseItemKind   `json:"kind" enum:"said,thought,tool_call,tool_result,answer,blocked,error"`
	Ordinal    int                     `json:"ordinal" doc:"The position of the item in the response."`
	Payload    *map[string]interface{} `json:"payload,omitempty" doc:"The data of the item that the text field cannot contain, for example the arguments of a tool, the reason of a guardrail, the ID that connects a tool call to its result, or the incomplete_reason of an answer that the model did not finish. For a call that an inline subagent made, parent_call_id is the ID of the call to the subagent."`
	ResponseId string                  `json:"response_id"`
	SessionId  *string                 `json:"session_id,omitempty"`
	Text       *string                 `json:"text,omitempty"`
	ToolName   *string                 `json:"tool_name,omitempty"`
}

func (*AgentResponseItem) TransformSchema(_ huma.Registry, schema *huma.Schema) *huma.Schema {
	schema.Properties["ordinal"].Format = ""
	return schema
}

// AgentResponseItemKind is the AgentResponseItemKind schema.
type AgentResponseItemKind string

// Defines values for AgentResponseItemKind.
const (
	AgentResponseItemKindAnswer     AgentResponseItemKind = "answer"
	AgentResponseItemKindBlocked    AgentResponseItemKind = "blocked"
	AgentResponseItemKindError      AgentResponseItemKind = "error"
	AgentResponseItemKindSaid       AgentResponseItemKind = "said"
	AgentResponseItemKindThought    AgentResponseItemKind = "thought"
	AgentResponseItemKindToolCall   AgentResponseItemKind = "tool_call"
	AgentResponseItemKindToolResult AgentResponseItemKind = "tool_result"
)

// Valid indicates whether the value is a known member of the AgentResponseItemKind enum.
func (e AgentResponseItemKind) Valid() bool {
	switch e {
	case AgentResponseItemKindAnswer:
		return true
	case AgentResponseItemKindBlocked:
		return true
	case AgentResponseItemKindError:
		return true
	case AgentResponseItemKindSaid:
		return true
	case AgentResponseItemKindThought:
		return true
	case AgentResponseItemKindToolCall:
		return true
	case AgentResponseItemKindToolResult:
		return true
	default:
		return false
	}
}

// AgentResponseItemPage is the AgentResponseItemPage schema.
type AgentResponseItemPage struct {
	HasMore    bool                `json:"has_more"`
	Items      []AgentResponseItem `json:"items" nullable:"false"`
	NextCursor *string             "json:\"next_cursor,omitempty\" doc:\"Pass as `cursor` for the next page. Absent on the last one.\""
}

// AgentResponsePage is the AgentResponsePage schema.
type AgentResponsePage struct {
	HasMore    bool            `json:"has_more"`
	Items      []AgentResponse `json:"items" nullable:"false"`
	NextCursor *string         "json:\"next_cursor,omitempty\" doc:\"Pass as `cursor` for the next page. Absent on the last one.\""
}

// CreateResponseRequest is the CreateResponseRequest schema.
type CreateResponseRequest struct {
	RequestId       *string         `json:"request_id,omitempty" doc:"A unique ID for each question. The SDKs make it. A retry with the same ID and content starts no new turn. You must set it in a conversation of an end user in Stream Chat. A session that is not stored in Stream Chat ignores it." pattern:"^[A-Za-z0-9_-]{1,128}$"`
	Files           *[]FileSource   `json:"files,omitempty" doc:"A file for the agent to read: a PDF or a Word document. The router reads the text of the file before the turn starts. The agent can use the file in this turn and in later turns of the conversation. You cannot set both files and audio." maxItems:"1"`
	Audio           *AudioSource    `json:"audio,omitempty" doc:"A voice note. The router transcribes it before the turn starts. The question is the text followed by the transcript. If the router cannot transcribe the voice note, no turn starts. You cannot set both files and audio. If a client device does not have the session.voice permission, the response is a 403."`
	Images          *[]ImageSource  `json:"images,omitempty"`
	Replaces        *string         `json:"replaces,omitempty" doc:"The ID of an earlier response to regenerate or edit, in a conversation in Stream Chat. With an empty text, the agent answers the question of that response again. With text, the text replaces the question. If you set replaces, you must set request_id. You cannot set replaces with images, audio, videos, files or ui_action."`
	MaxOutputTokens *int            `json:"max_output_tokens,omitempty" doc:"The maximum number of output tokens for this answer, reasoning included, and for the replies after its tool calls. By default, the session value applies. If a client device does not have the turn.settings permission, the response is a 403." minimum:"1"`
	ReasoningEffort *string         `json:"reasoning_effort,omitempty" doc:"The reasoning effort for this answer and for the replies after its tool calls. It must be an effort that the LLM of the session accepts, for example \"none\", \"minimal\", \"low\", \"medium\", \"high\" or \"max\". By default, the session value applies. If a client device does not have the turn.settings permission, the response is a 403."`
	Text            string          `json:"text" doc:"The text of the question. The agent answers it as if the person said it. It can be empty if you set audio, images, files or replaces."`
	UiAction        *map[string]any `json:"ui_action,omitempty" doc:"The action of the person in the generated UI of an earlier reply, for example a tap or a form submit. It is an object with the reply (message_id), the format of the UI (format), the action (name) and its data (payload). It must be 8 KB or smaller as JSON. The message of the person has it in custom.ai_ui_action. The model gets it after the text."`
	Videos          *[]VideoSource  `json:"videos,omitempty" doc:"Video clips for the agent. The router takes frames at equal intervals from each clip and gives them to the vision skill with their timestamps. If a client device does not have the session.video permission, the response is a 403." maxItems:"2"`
}

func (*CreateResponseRequest) TransformSchema(_ huma.Registry, schema *huma.Schema) *huma.Schema {
	schema.Properties["max_output_tokens"].Format = ""
	return schema
}

// ItemLimit is the ItemLimit schema.
type ItemLimit = int

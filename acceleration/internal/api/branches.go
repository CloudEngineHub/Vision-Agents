package api

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"net/http"
	"slices"
	"strings"
	"time"

	"github.com/danielgtaylor/huma/v2"

	apirouting "github.com/GetStream/Vision-Agents/acceleration/internal/api/routing"
	"github.com/GetStream/Vision-Agents/acceleration/internal/conversation"
	"github.com/GetStream/Vision-Agents/acceleration/internal/quote"
	"github.com/GetStream/Vision-Agents/acceleration/internal/session"
	"github.com/GetStream/Vision-Agents/acceleration/internal/store"
)

// Sibling and branch pages: a response has a handful of alternatives and a branch at most
// what an activation sends again, so both are read whole and cut here.
const (
	defaultSiblingLimit = 25
	maxSiblingLimit     = 100
	defaultBranchLimit  = 100
	maxBranchLimit      = 200
)

// errBranchLimit is a regenerate or an edit refused because the conversation has as many
// edit and regenerate points as Chat keeps for its channel.
var errBranchLimit = APIError{Type: ErrorTypeConflict, Code: codeBranchLimitReached,
	Message: "the conversation has the maximum number of branches: continue in a new conversation"}

// errBranchTooLong is an activation that would send more messages again than one may.
var errBranchTooLong = APIError{Type: ErrorTypeConflict, Code: codeBranchTooLong,
	Message: "the branch has more than 100 messages: continue in a new conversation"}

// errBranchGone is a hidden branch whose copies were deleted.
var errBranchGone = APIError{Type: ErrorTypeGone, Code: codeBranchUnavailable,
	Message: "the messages of the branch were deleted"}

// errSwitchUnfinished is a turn refused while a regenerate, an edit or an activation the
// session began after Chat may have rewound cannot be finished yet.
var errSwitchUnfinished = APIError{Type: ErrorTypeConflict, Code: codeSwitchUnfinished,
	Message: "the last regenerate, edit or branch switch of the conversation is not complete: try again later"}

// responseNotFound is the error for a response that the session does not have.
func responseNotFound(id string) APIError {
	return notFound(fmt.Sprintf("the response with ID %q does not exist", quote.Value(id)))
}

// unsupportedBranches says why a conversation cannot have branches, by the session's reason.
var unsupportedBranches = map[string]string{
	conversation.UnsupportedThread:     "a conversation in a thread cannot be regenerated or edited",
	conversation.UnsupportedDispatched: "a conversation that a dispatch worker answers cannot be regenerated or edited",
	conversation.UnsupportedChannel:    "a conversation in a channel that does not belong to the session cannot be regenerated or edited",
	conversation.UnsupportedShared:     "a conversation that all members of its channel share cannot be regenerated or edited",
	conversation.UnsupportedNotKept:    "a conversation that is not stored in Stream Chat cannot be regenerated or edited",
	conversation.UnsupportedCall:       "a conversation cannot be regenerated or edited during a call",
	conversation.UnsupportedNative:     "a session with a speech-to-speech model cannot be regenerated or edited",
	conversation.UnsupportedUnmarked:   "a response with no branch mark on its messages cannot be regenerated or edited",
}

// branchRefused is the answer to a regenerate, an edit or an activation the session refused,
// nil for an error that is none of those.
func branchRefused(err error) error {
	if unsupported, ok := errors.AsType[*conversation.BranchesUnsupportedError](err); ok {
		message, known := unsupportedBranches[unsupported.Reason]
		if !known {
			message = unsupported.Error()
		}
		return invalidRequest(message)
	}
	switch {
	case errors.Is(err, session.ErrSwitchUnfinished):
		return errSwitchUnfinished
	case errors.Is(err, conversation.ErrConversationUnwritable):
		return unavailable("the router cannot write the queued messages of the conversation to Stream Chat now: try again later")
	case errors.Is(err, conversation.ErrBranchLimit):
		return errBranchLimit
	case errors.Is(err, conversation.ErrBranchTooLong):
		return errBranchTooLong
	case errors.Is(err, session.ErrBranchGone):
		return errBranchGone
	case errors.Is(err, conversation.ErrBranchUnavailable):
		return notConfigured("branches", "this deployment or its Stream Chat app cannot regenerate or edit conversations")
	case errors.Is(err, conversation.ErrBranchConflict):
		return conflict("the conversation changed during the request: read the conversation again, then send the request again")
	case errors.Is(err, conversation.ErrCommandConflict), errors.Is(err, store.ErrIDTaken):
		// An ID that another customer uses gets the same answer as an ID used with other content.
		return errRequestIDTaken
	case errors.Is(err, conversation.ErrCommandNotFound):
		// The conversation is not the caller's: they are told it does not exist.
		return errUnknownSession
	}
	return nil
}

// listResponseSiblings returns the alternatives to one response: the other answers to its
// question, or the other questions asked in its place.
func (s *Server) listResponseSiblings(ctx context.Context, request *listResponseSiblingsRequest) (*listResponseSiblingsResponse, error) {
	found, failure := s.branchedSession(ctx, request.Id)
	if failure != nil {
		return nil, failure
	}
	of := value(request.Of.ptr())
	if of == "" {
		of = store.SiblingsOfReply
	}
	after, err := decodeCursor[store.ResponsePosition](request.Cursor.ptr())
	if err != nil {
		return nil, invalidRequest(err.Error())
	}
	customer := OwnerFrom(ctx).CustomerID
	siblings, err := s.store.Responses.Siblings(ctx, customer, found.ID(), request.ResponseId, of)
	if errors.Is(err, store.ErrUnknownResponse) {
		return nil, responseNotFound(request.ResponseId)
	}
	if err != nil {
		return nil, err
	}

	start := 0
	if after != nil {
		start = len(siblings)
		for i, sibling := range siblings {
			if positionAfter(sibling.CreatedAt, sibling.ID, after.CreatedAt, after.ID) {
				start = i
				break
			}
		}
	}
	rows, more := page(siblings[start:], store.ClampLimit(value(request.Limit.ptr()), defaultSiblingLimit, maxSiblingLimit))
	listed := ResponseSiblingPage{Items: make([]ResponseSibling, 0, len(rows)), HasMore: more}
	for i, row := range rows {
		active, err := s.siblingActive(ctx, customer, found.ID(), row, of)
		if err != nil {
			return nil, err
		}
		sibling := ResponseSibling{Id: row.ID, CreatedAt: row.CreatedAt, Active: active, Index: start + i + 1}
		if row.Said != "" {
			sibling.Said = &row.Said
		}
		listed.Items = append(listed.Items, sibling)
	}
	if more {
		last := rows[len(rows)-1]
		listed.NextCursor = encodeCursor(store.ResponsePosition{CreatedAt: last.CreatedAt, ID: last.ID})
	}
	return &listResponseSiblingsResponse{Body: listed}, nil
}

// siblingActive is whether the conversation goes through a sibling: the response itself for
// an answer, and any answer to it for a question, which may have been regenerated since.
func (s *Server) siblingActive(ctx context.Context, customer, sessionID string, sibling store.AgentResponse, of string) (bool, error) {
	if sibling.RewoundAt == nil || of == store.SiblingsOfReply {
		return sibling.RewoundAt == nil, nil
	}
	answers, err := s.store.Responses.Siblings(ctx, customer, sessionID, sibling.ID, store.SiblingsOfReply)
	if err != nil {
		return false, err
	}
	return slices.ContainsFunc(answers, func(answer store.AgentResponse) bool { return answer.RewoundAt == nil }), nil
}

// getResponseBranch returns the messages a hidden branch would show, from where it leaves the
// conversation down to its newest response.
func (s *Server) getResponseBranch(ctx context.Context, request *getResponseBranchRequest) (*getResponseBranchResponse, error) {
	found, failure := s.branchedSession(ctx, request.Id)
	if failure != nil {
		return nil, failure
	}
	after, err := decodeCursor[branchPosition](request.Cursor.ptr())
	if err != nil {
		return nil, invalidRequest(err.Error())
	}
	active, shown, err := session.BranchShown(ctx, s.store, OwnerFrom(ctx).CustomerID, found.ID(), request.ResponseId)
	if err != nil {
		if errors.Is(err, store.ErrUnknownResponse) {
			return nil, responseNotFound(request.ResponseId)
		}
		if refused := branchRefused(err); refused != nil {
			return nil, refused
		}
		return nil, err
	}
	listed := BranchMessagePage{Active: active, Items: []BranchMessage{}}
	if active {
		return &getResponseBranchResponse{Body: listed}, nil
	}

	rows, more := page(shown[branchFrom(shown, after):], store.ClampLimit(value(request.Limit.ptr()), defaultBranchLimit, maxBranchLimit))
	listed.HasMore = more
	for _, row := range rows {
		listed.Items = append(listed.Items, toBranchMessage(row))
	}
	if more {
		last := rows[len(rows)-1]
		listed.NextCursor = encodeCursor(branchPosition{At: last.ChatCreatedAt, ID: last.OriginalMessageID})
	}
	return &getResponseBranchResponse{Body: listed}, nil
}

// branchFrom is where the next page of a branch starts, after the cursor's message. A branch is
// in the tree's order, not its copies' times, which a message an earlier activation sent again
// breaks, so the cursor's message is found by id; one no longer shown falls back to time.
func branchFrom(shown []store.AgentBranchMessage, after *branchPosition) int {
	if after == nil {
		return 0
	}
	for i, m := range shown {
		if m.OriginalMessageID == after.ID {
			return i + 1
		}
	}
	for i, m := range shown {
		if positionAfter(m.ChatCreatedAt, m.OriginalMessageID, after.At, after.ID) {
			return i
		}
	}
	return len(shown)
}

// activateResponse brings a hidden branch back onto the conversation.
func (s *Server) activateResponse(ctx context.Context, request *activateResponseRequest) (*activateResponseResponse, error) {
	leaveUncosted(ctx)
	found, sent, failure := s.sessionToAnswer(ctx, request.Id)
	if failure != nil {
		return nil, failure
	}
	defer sent()

	activated, err := found.Activate(ctx, request.ResponseId)
	if err != nil {
		if errors.Is(err, store.ErrUnknownResponse) {
			return nil, responseNotFound(request.ResponseId)
		}
		if refused := branchRefused(err); refused != nil {
			return nil, refused
		}
		return nil, err
	}
	answer := ActivatedBranch{LeafResponseId: activated.LeafResponseID, AlreadyActive: activated.AlreadyActive,
		Resent: activated.Resent}
	if !activated.AlreadyActive && activated.RewoundTo.MessageID != "" {
		answer.RewoundTo = &RewoundTo{MessageId: activated.RewoundTo.MessageID, Inclusive: activated.RewoundTo.Inclusive}
	}
	return &activateResponseResponse{Body: answer}, nil
}

// branchedSession is a session whose branches are read: one the caller may read, on a
// deployment that keeps responses.
func (s *Server) branchedSession(ctx context.Context, id string) (session.Found, error) {
	found, failure := s.storedOrLiveSession(ctx, id)
	if failure != nil {
		return session.Found{}, failure
	}
	// A conversation kept in Chat is its owner's alone, as it is to every other operation
	// on a running session.
	if found.Live != nil && !canReadSession(ctx, found.Live.Spec()) {
		return session.Found{}, sessionNotFound(id)
	}
	if s.store == nil {
		return session.Found{}, errNoStore
	}
	return found, nil
}

// positionAfter is whether (at, id) sorts after the cursor's (afterAt, afterID).
func positionAfter(at time.Time, id string, afterAt time.Time, afterID string) bool {
	return cmp.Or(at.Compare(afterAt), strings.Compare(id, afterID)) > 0
}

// branchPosition is the last message of a branch page.
type branchPosition struct {
	At time.Time `json:"t"`
	ID string    `json:"id"`
}

// toBranchMessage renders a copy of a hidden message as Chat would show it.
func toBranchMessage(row store.AgentBranchMessage) BranchMessage {
	rendered := BranchMessage{Id: row.OriginalMessageID, CreatedAt: row.ChatCreatedAt, UserId: row.AuthorID,
		Attachments: []map[string]any{}, Custom: map[string]any{}}
	rendered.Text, _ = row.Message["text"].(string)
	if custom, ok := row.Message["custom"].(map[string]any); ok {
		rendered.Custom = custom
		runtime, _ := custom["support_runtime"].(map[string]any)
		if role, _ := runtime["role"].(string); role != "" {
			rendered.Role = &role
		}
	}
	if attachments, ok := row.Message["attachments"].([]any); ok {
		for _, attachment := range attachments {
			if typed, ok := attachment.(map[string]any); ok {
				rendered.Attachments = append(rendered.Attachments, typed)
			}
		}
	}
	return rendered
}

// registerBranches declares the operations served in branches.go.
func (s *Server) registerBranches(route *apirouting.Router) {
	route.Get("/agents/sessions/{id}/responses/{response_id}/siblings", apirouting.LegacyHumaController(huma.Operation{
		OperationID: "listResponseSiblings",
		Summary:     "List the alternatives of a response",
		Description: "Lists the alternatives of a response, oldest first: the regenerates of its answer or the edits of its question. " +
			"To get the messages of an alternative, use getResponseBranch. To make it the conversation, use activateResponse. " +
			"A client device can call it.",
		Extensions: map[string]any{clientAccessibleExtension: true},
		Responses: map[string]*huma.Response{
			"200": {Description: "The alternatives, oldest first"},
		},
		Errors: []int{http.StatusBadRequest, http.StatusUnauthorized, http.StatusForbidden, http.StatusNotFound},
	}, s.listResponseSiblings))
	route.Get("/agents/sessions/{id}/responses/{response_id}/branch", apirouting.LegacyHumaController(huma.Operation{
		OperationID: "getResponseBranch",
		Summary:     "Get the messages of a hidden branch",
		Description: "Gets the messages of a hidden branch, oldest first, in the format of Stream Chat messages. " +
			"A regenerate or an edit hides the later part of the conversation in Stream Chat. The router stores this part as a branch. " +
			"This operation does not change the conversation. If the response is on the conversation, active is true and the list is empty. " +
			"If the messages of the branch were deleted, the response is a 410 branch_unavailable. A client device can call it.",
		Extensions: map[string]any{clientAccessibleExtension: true},
		Responses: map[string]*huma.Response{
			"200": {Description: "The messages of the branch, oldest first"},
			"410": errorResponse("The messages of the branch were deleted"),
		},
		Errors: []int{http.StatusBadRequest, http.StatusUnauthorized, http.StatusForbidden, http.StatusNotFound},
	}, s.getResponseBranch))
	route.Post("/agents/sessions/{id}/responses/{response_id}/activate", apirouting.LegacyHumaController(huma.Operation{
		OperationID: "activateResponse",
		Summary:     "Activate a hidden branch",
		Description: "Makes a hidden branch the conversation again. Stream Chat hides the current conversation from the point where the branch starts. " +
			"The router stores the hidden part as a branch. The router then sends the messages of the branch again as new messages, " +
			"with skip_push. Each new message has the ID of its original message in custom.resent_from. The model then answers from this branch. " +
			"If the branch is already the conversation, nothing changes and already_active is true. " +
			"If the branch has more than 100 messages, the response is a 409 branch_too_long. " +
			"If the conversation has the maximum number of branches, the response is a 409 branch_limit_reached. A client device can call it.",
		Extensions: map[string]any{clientAccessibleExtension: true},
		Responses: map[string]*huma.Response{
			"200": {Description: "The branch is the conversation"},
			"409": errorResponse("The conversation changed, the branch is too long, or the conversation has the maximum number of branches"),
			"410": errorResponse("The conversation expired or the messages of the branch were deleted"),
			"503": errorResponse("The router cannot write the queued messages of the conversation to Stream Chat now"),
		},
		Errors: []int{http.StatusBadRequest, http.StatusUnauthorized, http.StatusForbidden, http.StatusNotFound},
	}, s.activateResponse))
}

type listResponseSiblingsRequest struct {
	Id         string                `path:"id" doc:"The ID of the session."`
	ResponseId string                `path:"response_id" doc:"The ID of the response."`
	Of         optionalParam[string] `query:"of" enum:"reply,question" doc:"The kind of alternatives. With reply, the list has the answers to the question of the response, the response included. With question, the list has the original question and its edits. Defaults to reply."`
	Limit      optionalParam[int]    `query:"limit" doc:"The maximum number of alternatives on the page. Defaults to 25." minimum:"1" maximum:"100"`
	Cursor     optionalParam[string] `query:"cursor" doc:"The next_cursor value of the previous page. Set the same filters as for the previous page."`
}

type listResponseSiblingsResponse struct {
	Body ResponseSiblingPage
}

type getResponseBranchRequest struct {
	Id         string                `path:"id" doc:"The ID of the session."`
	ResponseId string                `path:"response_id" doc:"The ID of a response of the branch, from listResponseSiblings."`
	Limit      optionalParam[int]    `query:"limit" doc:"The maximum number of messages on the page. Defaults to 100." minimum:"1" maximum:"200"`
	Cursor     optionalParam[string] `query:"cursor" doc:"The next_cursor value of the previous page."`
}

type getResponseBranchResponse struct {
	Body BranchMessagePage
}

type activateResponseRequest struct {
	Id         string `path:"id" doc:"The ID of the session."`
	ResponseId string `path:"response_id" doc:"The ID of a response of the branch. The branch ends at the newest response that follows it."`
}

type activateResponseResponse struct {
	Body ActivatedBranch
}

// ResponseSibling is one alternative to a response.
type ResponseSibling struct {
	Id        string    `json:"id" doc:"The ID of the response."`
	Said      *string   `json:"said,omitempty" doc:"The question of the response."`
	CreatedAt time.Time `json:"created_at"`
	Active    bool      `json:"active" doc:"If true, the conversation uses this alternative now. For a question, the conversation uses one of its answers."`
	Index     int       `json:"index" doc:"The position among the alternatives, from 1, oldest first."`
}

func (*ResponseSibling) TransformSchema(_ huma.Registry, schema *huma.Schema) *huma.Schema {
	schema.Properties["index"].Format = ""
	return schema
}

// ResponseSiblingPage is a page of a response's siblings.
type ResponseSiblingPage struct {
	HasMore    bool              `json:"has_more"`
	Items      []ResponseSibling `json:"items" nullable:"false"`
	NextCursor *string           `json:"next_cursor,omitempty" doc:"The value to set as cursor for the next page. It is absent on the last page."`
}

// BranchMessage is a message of a hidden branch, as Stream Chat showed it.
type BranchMessage struct {
	Id          string           `json:"id" doc:"The ID of the message in Stream Chat."`
	Text        string           `json:"text"`
	Attachments []map[string]any `json:"attachments" nullable:"false"`
	Custom      map[string]any   `json:"custom" doc:"The custom data of the message in Stream Chat. support_branch is the current position of the message among its alternatives."`
	CreatedAt   time.Time        `json:"created_at"`
	UserId      string           `json:"user_id" doc:"The ID of the user who wrote the message: the person, or the Stream user of the agent."`
	Role        *string          `json:"role,omitempty" doc:"The role of the message. Available values: \"user\", \"assistant\". It is absent for a message that the router did not write."`
}

// BranchMessagePage is a page of a branch's messages.
type BranchMessagePage struct {
	Active     bool            `json:"active" doc:"If true, the response is on the conversation and the list is empty."`
	HasMore    bool            `json:"has_more"`
	Items      []BranchMessage `json:"items" nullable:"false"`
	NextCursor *string         `json:"next_cursor,omitempty" doc:"The value to set as cursor for the next page. It is absent on the last page."`
}

// ActivatedBranch is what bringing a branch back did.
type ActivatedBranch struct {
	LeafResponseId string     `json:"leaf_response_id" doc:"The ID of the newest response of the branch. The next answer follows this response."`
	AlreadyActive  bool       `json:"already_active" doc:"If true, the branch was already the conversation and nothing changed."`
	Resent         int        `json:"resent" doc:"The number of messages that the router sent again."`
	RewoundTo      *RewoundTo `json:"rewound_to,omitempty" doc:"The message that the channel was rewound to. It is absent if the channel did not change."`
}

func (*ActivatedBranch) TransformSchema(_ huma.Registry, schema *huma.Schema) *huma.Schema {
	schema.Properties["resent"].Format = ""
	return schema
}

// RewoundTo is where a switch rewound a conversation's channel to.
type RewoundTo struct {
	MessageId string `json:"message_id" doc:"The ID of the message that the channel was rewound to. All messages after it are hidden."`
	Inclusive bool   `json:"inclusive" doc:"If true, the message itself is hidden too."`
}

// ResponseBranch is where a response stands among its alternatives.
type ResponseBranch struct {
	Of    string `json:"of" enum:"reply,question" doc:"The kind of alternatives. With reply, they are the answers to one question, from regenerates. With question, they are the questions at one point of the conversation, from edits."`
	Index int    `json:"index" doc:"The position of the response among the alternatives, from 1, oldest first."`
	Count int    `json:"count" doc:"The number of alternatives."`
}

func (*ResponseBranch) TransformSchema(_ huma.Registry, schema *huma.Schema) *huma.Schema {
	schema.Properties["index"].Format = ""
	schema.Properties["count"].Format = ""
	return schema
}

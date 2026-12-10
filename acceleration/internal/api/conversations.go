package api

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"

	"github.com/danielgtaylor/huma/v2"

	apirouting "github.com/GetStream/Vision-Agents/acceleration/internal/api/routing"
	"github.com/GetStream/Vision-Agents/acceleration/internal/conversation"
	"github.com/GetStream/Vision-Agents/acceleration/internal/permission"
	"github.com/GetStream/Vision-Agents/acceleration/internal/quote"
	"github.com/GetStream/Vision-Agents/acceleration/internal/session"
	"github.com/GetStream/Vision-Agents/acceleration/internal/stack"
)

func (s *Server) getConversationMessages(ctx context.Context, req *getConversationMessagesRequest) (*getConversationMessagesResponse, error) {
	owner, ok := CustomerFrom(ctx)
	if !ok {
		return nil, errMissingCustomer
	}
	if s.sessions == nil {
		return nil, errNoSessions
	}
	service, err := s.sessions.Conversations()
	if err != nil {
		return nil, invalidRequest(err.Error())
	}
	page, err := service.HistoryForCaller(conversation.WithCallerKind(ctx, KindFrom(ctx)), owner, req.AgentId, req.Cid, value(req.Before.ptr()), CallerFrom(ctx).UserID)
	if errors.Is(err, conversation.ErrNotYours) {
		return nil, notFound(fmt.Sprintf("the conversation with CID %q does not exist", quote.Value(req.Cid)))
	}
	if refused, ok := errors.AsType[conversation.RefusedRead](err); ok {
		return nil, invalidRequest(refused.Error())
	}
	if err != nil {
		return nil, err
	}
	b, err := json.Marshal(page)
	if err != nil {
		return nil, stack.Wrap(err)
	}
	var result map[string]any
	if err := json.Unmarshal(b, &result); err != nil {
		return nil, stack.Wrap(err)
	}
	return &getConversationMessagesResponse{Body: result}, nil
}

// getConversationCommand answers for a command whose session is gone, without opening one.
func (s *Server) getConversationCommand(ctx context.Context, req *getConversationCommandRequest) (*getConversationCommandResponse, error) {
	owner, ok := CustomerFrom(ctx)
	if !ok {
		return nil, errMissingCustomer
	}
	if s.sessions == nil {
		return nil, errNoSessions
	}
	service, err := s.sessions.Conversations()
	if err != nil {
		return nil, commandNotFound(req.RequestId)
	}
	receipt, err := service.CommandForCaller(conversation.WithCallerKind(ctx, KindFrom(ctx)), owner, req.AgentId, req.Cid, CallerFrom(ctx).UserID, req.RequestId)
	if err != nil {
		return nil, unknownOr(err, conversation.ErrCommandNotFound, commandNotFound(req.RequestId))
	}
	return &getConversationCommandResponse{Body: toCommandReceipt(receipt)}, nil
}

// errNoApprovalHeld answers an approval no call of a running session waits for.
var errNoApprovalHeld = conflict("no call in this conversation waits for this approval: it was answered or " +
	"stopped already, its tool_call_id or request_id names none, or the channel is not one the caller is in")

// errApprovalAskedOfAnother answers a person answering a call held for another to allow.
var errApprovalAskedOfAnother = forbidden("this call waits for another person to allow it")

// errApprovalNeedsPerson answers an approval from a caller whose user id nobody vouched for.
var errApprovalNeedsPerson = forbidden("only a signed-in person or the app's backend may answer an approval")

// answerToolApproval hands a person's answer to a connector call held for their approval in
// the conversation cid, as a tool_approval on the session's socket does
// (Session.AnswerConnectorApproval). It is how the writer of a message in a channel of a type
// an agent config answers in (chat_channels) answers the call their message asked for: the
// Router's own session there is no socket of theirs. A person must still be a member of the
// channel; the customer's backend answers any.
func (s *Server) answerToolApproval(ctx context.Context, req *answerToolApprovalRequest) (*struct{}, error) {
	customer, ok := CustomerFrom(ctx)
	if !ok {
		return nil, errMissingCustomer
	}
	if s.sessions == nil {
		return nil, errNoSessions
	}
	by := OwnerFrom(ctx)
	backend := by.Kind.IsServer()
	if !backend && !by.Kind.Verified() {
		return nil, errApprovalNeedsPerson
	}
	found, running := s.sessions.ByConversationWhere(req.Cid, func(owner string, _ int64) bool { return owner == customer })
	if !running {
		return nil, errNoApprovalHeld
	}
	if !backend {
		service, err := s.sessions.Conversations()
		if err != nil {
			return nil, err
		}
		member, err := service.Member(ctx, customer, req.Cid, by.UserID)
		if err != nil {
			return nil, err
		}
		if !member {
			return nil, errNoApprovalHeld
		}
		// A session of theirs, which a message of theirs is carried on in, is answered only while
		// they are in its config's team, as carryOn asks: an answer lets its agent's connector call
		// go. A channel's session the Router opened is answered as its messages are, by member.
		if by.Reaches(session.OwnerOf(found.Spec())) {
			if err := s.refuseOutsideTeam(ctx, customer, found.Spec().ConfigID); err != nil {
				return nil, unknownOr(err, errUnknownConfig, errNoApprovalHeld)
			}
		}
	}
	answer := req.Body
	err := found.AnswerConnectorApproval(answer.ToolCallId, answer.RequestId, answer.Allowed, answer.Summary, by)
	switch {
	case errors.Is(err, session.ErrApprovalAskedOfAnother):
		return nil, errApprovalAskedOfAnother
	case err != nil:
		return nil, errNoApprovalHeld
	}
	return nil, nil
}

// registerConversations declares the operations served in conversations.go.
func (s *Server) registerConversations(route *apirouting.Router) {
	route.Get("/agents/conversations/{cid}/messages", apirouting.LegacyHumaController(huma.Operation{
		OperationID: "getConversationMessages",
		Summary:     "Read a persistent text conversation",
		Responses: map[string]*huma.Response{
			"200": {Description: "Conversation messages, oldest first, with an older-page cursor"},
		},
		Errors: []int{http.StatusBadRequest, http.StatusUnauthorized, http.StatusForbidden, http.StatusNotFound},
	}, s.getConversationMessages))
	route.Get("/agents/conversations/{cid}/commands/{request_id}", apirouting.LegacyHumaController(huma.Operation{
		OperationID: "getConversationCommand",
		Summary:     "What a command in this conversation ended as",
		Description: "Reads one command's receipt from the conversation's own durable record. It opens " +
			"nothing and starts nothing, so a client whose stop found no session left to reach " +
			"reconciles that command here rather than reopening a session to ask about it.\n" +
			"A command still running is reported as it stands; the session holding it is where it " +
			"can be stopped.",
		Responses: map[string]*huma.Response{
			"200": {Description: "The command's current receipt"},
		},
		Errors: []int{http.StatusBadRequest, http.StatusUnauthorized, http.StatusNotFound},
	}, s.getConversationCommand))
	route.Post("/agents/conversations/{cid}/tool_approvals", apirouting.LegacyHumaController(huma.Operation{
		OperationID: permission.AnswerConversationToolApproval,
		Summary:     "Answer a call waiting for a person's approval",
		Description: "Allows or declines a connector call whose binding sets `require_approval`. The router " +
			"keeps the call in the `awaiting_approval` state on its `ai_tool_call` step. The step is in the " +
			"channel of the conversation. The `tool_approval` frame on the session socket does the same.\n\n" +
			"The `target_user_id` of the step is the person who can answer. Usually this person is the user of " +
			"the session. A channel can be of a type in `chat_channels`. In such a channel, the person who wrote " +
			"the message is the target. That person uses their own user token. That person must be a member of " +
			"the channel. The backend of the app can answer each call.\n\n" +
			"If the answer allows the call, the router sends the call. If the answer declines the call, the " +
			"router does not send it. The router tells the model that the call was declined.\n\n" +
			"In such a channel, the router opens a session for the message. The writer can answer for two " +
			"minutes. After two minutes the router closes the session and stops the call.\n\n" +
			"If the call waits for another person, the router answers 403. If no call waits for this approval, " +
			"the router answers 409 `conflict`. The router gives the same answer for a call that is answered " +
			"or stopped. It gives the same answer when the caller is not a member of the channel.",
		DefaultStatus: http.StatusNoContent,
		Extensions:    map[string]any{clientAccessibleExtension: true},
		Responses: map[string]*huma.Response{
			"204": {Description: "The answer reached the call"},
		},
		Errors: []int{http.StatusBadRequest, http.StatusUnauthorized, http.StatusForbidden, http.StatusConflict},
	}, s.answerToolApproval))
}

// ToolApprovalAnswer is a person's answer to a connector call waiting for their approval.
type ToolApprovalAnswer struct {
	ToolCallId string `json:"tool_call_id" minLength:"1" doc:"The call's id, the id of its ai_tool_call step."`
	RequestId  string `json:"request_id" minLength:"1" doc:"The command the reply answers: support_runtime.command_id on the reply's message."`
	Allowed    bool   `json:"allowed" doc:"Whether the person allows the call."`
	Summary    string `json:"summary,omitempty" maxLength:"120" doc:"Shown on the declined call, such as \"Not now\"."`
}

func (*ToolApprovalAnswer) TransformSchema(_ huma.Registry, schema *huma.Schema) *huma.Schema {
	schema.Description = "A person's answer to a connector call waiting for their approval. An unknown field is " +
		"refused rather than ignored."
	schema.AdditionalProperties = false
	return schema
}

type answerToolApprovalRequest struct {
	Cid  string `path:"cid" doc:"The conversation's channel, type:id."`
	Body ToolApprovalAnswer
}

type getConversationMessagesRequest struct {
	Cid     string                `path:"cid"`
	AgentId string                `query:"agent_id" required:"true"`
	Before  optionalParam[string] `query:"before"`
}

type getConversationCommandRequest struct {
	Cid       string `path:"cid"`
	RequestId string `path:"request_id" doc:"The request id the question was sent with."`
	AgentId   string `query:"agent_id" required:"true"`
}

type getConversationCommandResponse struct {
	Body CommandReceipt
}

type getConversationMessagesResponse struct {
	Body map[string]any
}
